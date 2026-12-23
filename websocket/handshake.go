package websocket

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	coderwebsocket "github.com/coder/websocket"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/internal/httpwriter"
	"github.com/credo-go/credo/internal/lognode"
)

var protocolErrorHeaders = []string{
	"Allow",
	"Connection",
	"Upgrade",
	"Sec-WebSocket-Version",
}

// Handler adapts h into a Credo route handler. It panics for a nil handler.
// The application handler runs synchronously for the full connection lifetime.
func (s *Server) Handler(h Handler) credo.Handler {
	if h == nil {
		panic("credo/websocket: Server.Handler called with a nil Handler")
	}
	return func(ctx *credo.Context) error {
		return s.handle(ctx, h)
	}
}

func (s *Server) handle(ctx *credo.Context, handler Handler) error {
	selectedProtocol, err := s.negotiate(ctx)
	if err != nil {
		return err
	}
	if admitErr := s.acquireToken(); admitErr != nil {
		return admitErr
	}
	tokenAttached := false
	defer func() {
		if !tokenAttached {
			s.releaseToken()
		}
	}()

	record, err := s.acceptConn(ctx, selectedProtocol)
	if err != nil || record == nil {
		return err
	}
	tokenAttached = true
	if !s.attach(record) {
		s.finish(record)
		logConnectionTerminal(record, nil, nil)
		return nil
	}
	logConnectionOpen(record)

	handlerErr, panicInfo := invokeHandler(handler, ctx, record.conn)
	code, reason, cause, classification := classifyTerminal(record.conn, handlerErr, panicInfo)
	s.startTerminal(record, code, reason, cause, false, classification)
	s.finish(record)
	logConnectionTerminal(record, handlerErr, panicInfo)
	return nil
}

// negotiate validates the mechanical handshake, authorizes the Origin, and
// selects the subprotocol. It returns the selected subprotocol ("" for none)
// or the HTTP error to render.
func (s *Server) negotiate(ctx *credo.Context) (string, error) {
	if err := validateMechanicalHandshake(ctx); err != nil {
		return "", err
	}
	if err := s.config.origins.authorize(
		ctx.Request().Header.Values("Origin"),
		ctx.Request().Scheme(),
		ctx.Request().Host,
	); err != nil {
		return "", credo.NewHTTPError(http.StatusForbidden).WithInternal(err)
	}
	clientProtocols, err := parseClientSubprotocols(
		ctx.Request().Header.Values("Sec-WebSocket-Protocol"),
	)
	if err != nil {
		return "", credo.NewHTTPError(http.StatusBadRequest).WithInternal(err)
	}
	selectedProtocol, err := selectSubprotocol(
		clientProtocols,
		s.config.subprotocols,
		s.config.requireSubprotocol,
	)
	if err != nil {
		return "", credo.NewHTTPError(http.StatusBadRequest).WithInternal(err)
	}
	return selectedProtocol, nil
}

// acceptConn performs the upgrade and builds the connection record. A nil
// record with a nil error means the handshake failed after the response was
// committed: the failure was logged and nothing more can be rendered.
func (s *Server) acceptConn(ctx *credo.Context, selectedProtocol string) (*connectionRecord, error) {
	if _, resolveErr := httpwriter.ResolveHijacker(ctx.Response()); resolveErr != nil {
		return nil, credo.NewHTTPError(http.StatusNotImplemented).WithInternal(resolveErr)
	}
	connectionID := rand.Text()
	matched := ctx.Route()
	route := matched.Name
	if route == "" {
		route = matched.Pattern
	}
	logger := s.connectionLogger(ctx, connectionID)

	request := ctx.Request().Request.Clone(ctx.Context())
	request.Header = ctx.Request().Header.Clone()
	if selectedProtocol == "" {
		request.Header.Del("Sec-WebSocket-Protocol")
	} else {
		request.Header.Set("Sec-WebSocket-Protocol", selectedProtocol)
	}
	opts := s.config.acceptOptions()
	if selectedProtocol == "" {
		opts.Subprotocols = nil
	} else {
		opts.Subprotocols = []string{selectedProtocol}
	}
	capture := newHandshakeWriter(ctx.Response())
	raw, err := coderwebsocket.Accept(capture, request, opts)
	if err != nil {
		if ctx.Response().Committed() {
			attrs := []slog.Attr{
				slog.String("classification", "handshake_transport_error"),
				slog.String("error_type", fmt.Sprintf("%T", err)),
			}
			if route != "" {
				attrs = append(attrs, slog.String("route", route))
			}
			if selectedProtocol != "" {
				attrs = append(attrs, slog.String("subprotocol", selectedProtocol))
			}
			logger.LogAttrs(ctx.Context(), slog.LevelError,
				"websocket: handshake transport failure",
				attrs...,
			)
			return nil, nil
		}
		capture.publishErrorHeaders()
		status := capture.status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		return nil, credo.NewHTTPError(status).WithInternal(err)
	}

	// The connection outlives the upgrade request's cancellation but keeps
	// its values, a span among them, which its records are written with.
	logCtx := context.WithoutCancel(ctx.Context())
	connectionCtx, cancel := context.WithCancelCause(logCtx)
	conn := newConn(raw, connectionCtx, s.config.readLimit)
	return &connectionRecord{
		conn: conn, close: conn.finish, closeNow: capture.conn.Close,
		cancel: cancel, logger: logger, logCtx: logCtx,
		connectionID: connectionID, requestID: ctx.RequestID(), route: route,
		subprotocol: conn.Subprotocol(), startedAt: time.Now(), closeDone: make(chan struct{}),
	}, nil
}

// classifyTerminal maps the handler outcome to the close code, reason,
// terminal cause, and log classification passed to startTerminal.
func classifyTerminal(conn *Conn, handlerErr error, panicInfo *handlerPanic) (StatusCode, string, error, string) {
	closeErr, isClose := errors.AsType[CloseError](handlerErr)
	switch {
	case panicInfo != nil:
		return StatusInternalError, "internal error", context.Canceled, "panic"
	case handlerErr == nil:
		return StatusNormalClosure, "", context.Canceled, "normal"
	case isClose:
		if ended := conn.ended.Load(); ended != nil && ended.Code == closeErr.Code {
			return closeErr.Code, closeErr.Reason, handlerErr, classifyPeerClose(closeErr.Code)
		}
		if _, err := statusCodeToUpstream(closeErr.Code); err != nil {
			return StatusInternalError, "internal error", handlerErr, "application_error"
		}
		return closeErr.Code, closeErr.Reason, handlerErr, "handler_close"
	case isOperationError(handlerErr):
		return StatusInternalError, "internal error", handlerErr, "transport_error"
	default:
		return StatusInternalError, "internal error", handlerErr, "application_error"
	}
}

type handlerPanic struct {
	typeName string
	stack    string
}

func invokeHandler(
	handler Handler,
	ctx *credo.Context,
	conn *Conn,
) (err error, panicInfo *handlerPanic) {
	defer func() {
		if recovered := recover(); recovered != nil {
			panicInfo = &handlerPanic{
				typeName: fmt.Sprintf("%T", recovered),
				stack:    string(debug.Stack()),
			}
		}
	}()
	return handler(ctx, conn), nil
}

func validateMechanicalHandshake(ctx *credo.Context) error {
	r := ctx.Request().Request
	fail := func(status int, err error) error {
		return credo.NewHTTPError(status).WithInternal(err)
	}
	if !r.ProtoAtLeast(1, 1) {
		ctx.Response().Header().Set("Connection", "Upgrade")
		ctx.Response().Header().Set("Upgrade", "websocket")
		return fail(http.StatusUpgradeRequired, errors.New("WebSocket handshake requires HTTP/1.1"))
	}
	if !headerContainsToken(r.Header, "Connection", "Upgrade") ||
		!headerContainsToken(r.Header, "Upgrade", "websocket") {
		ctx.Response().Header().Set("Connection", "Upgrade")
		ctx.Response().Header().Set("Upgrade", "websocket")
		return fail(http.StatusUpgradeRequired, errors.New("missing WebSocket Upgrade headers"))
	}
	if r.Method != http.MethodGet {
		ctx.Response().Header().Set("Allow", http.MethodGet)
		return fail(http.StatusMethodNotAllowed, fmt.Errorf("WebSocket handshake method is %s", r.Method))
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		ctx.Response().Header().Set("Sec-WebSocket-Version", "13")
		return fail(http.StatusBadRequest, errors.New("unsupported WebSocket version"))
	}
	keys := r.Header.Values("Sec-WebSocket-Key")
	if len(keys) != 1 {
		return fail(http.StatusBadRequest, errors.New("WebSocket handshake requires one key"))
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keys[0]))
	if err != nil || len(key) != 16 {
		return fail(http.StatusBadRequest, errors.New("invalid WebSocket handshake key"))
	}
	return nil
}

func headerContainsToken(header http.Header, name, token string) bool {
	for _, value := range header.Values(name) {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

type handshakeWriter struct {
	response *credo.Response
	conn     net.Conn // the hijacked connection
	header   http.Header
	status   int
	body     bytes.Buffer
}

func newHandshakeWriter(response *credo.Response) *handshakeWriter {
	return &handshakeWriter{response: response, header: response.Header().Clone()}
}

func (w *handshakeWriter) Header() http.Header { return w.header }

func (w *handshakeWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *handshakeWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(data)
}

func (w *handshakeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.publishSuccessHeaders()
	w.response.WriteHeader(http.StatusSwitchingProtocols)
	conn, rw, err := w.response.Hijack()
	w.conn = conn
	return conn, rw, err
}

func (w *handshakeWriter) publishSuccessHeaders() {
	destination := w.response.Header()
	clear(destination)
	for key, values := range w.header {
		destination[key] = slices.Clone(values)
	}
}

func (w *handshakeWriter) publishErrorHeaders() {
	destination := w.response.Header()
	for _, key := range protocolErrorHeaders {
		if values, ok := w.header[http.CanonicalHeaderKey(key)]; ok {
			destination[http.CanonicalHeaderKey(key)] = slices.Clone(values)
		}
	}
}

// connectionLogger returns the logger of one connection, in the access
// record's target order. With Config.Logger it is the server's logger with
// connection_id and, when the request ID feature is active, request_id.
// Otherwise it is a logger a middleware attached to the upgrade request with
// Context.SetLogger, with module=websocket and connection_id and no
// component, else the server's logger settled in Start, with connection_id.
// The connection's records are written with the upgrade request's values,
// so the last two carry the request's request_id and attributes.
func (s *Server) connectionLogger(ctx *credo.Context, connectionID string) *slog.Logger {
	if s.config.logger != nil {
		logger := s.logger.With("connection_id", connectionID)
		if id := ctx.RequestID(); id != "" {
			logger = logger.With("request_id", id)
		}
		return logger
	}
	if lognode.Attached(ctx.Context()) != nil {
		return credo.Logger(ctx.Context()).With("module", "websocket", "connection_id", connectionID)
	}
	return s.logger.With("connection_id", connectionID)
}
