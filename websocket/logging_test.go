package websocket

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	coderwebsocket "github.com/coder/websocket"

	"github.com/credo-go/credo"
)

func TestConnectionAndAccessLogContract(t *testing.T) {
	capture := &conformanceLogCapture{}
	logger := slog.New(&conformanceLogHandler{capture: capture})
	app, err := credo.New(credo.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	app.UseRequestID()
	app.UseAccessLog()
	server := useTestServer(app, Config{Subprotocols: []string{"events.v1"}})
	app.GET("/events", server.Handler(func(_ *credo.Context, conn *Conn) error {
		_, _, readErr := conn.Read(conn.Context())
		return readErr
	})).Name("events")
	startTestApp(t, app)
	httpServer := httptest.NewServer(app)
	defer httpServer.Close()
	// coder/websocket owns and closes the HTTP response body on every path.
	client, _, err := coderwebsocket.Dial( //nolint:bodyclose
		t.Context(),
		"ws"+strings.TrimPrefix(httpServer.URL, "http")+"/events",
		&coderwebsocket.DialOptions{Subprotocols: []string{"events.v1"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(coderwebsocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}

	access := waitCapturedLog(t, capture, "request completed")
	if access.level != slog.LevelInfo {
		t.Errorf("access level = %v, want INFO", access.level)
	}
	assertLogInt64(t, access, "status", http.StatusSwitchingProtocols)
	assertLogInt64(t, access, "bytes", 0)
	assertLogAttrCount(t, access, "duration", 1)
	assertLogAttrCount(t, access, "request_id", 1)

	opened := waitCapturedLog(t, capture, "websocket: connection opened")
	if opened.level != slog.LevelDebug {
		t.Errorf("open level = %v, want DEBUG", opened.level)
	}
	assertLogString(t, opened, "classification", "open")
	assertLogString(t, opened, "route", "events")
	assertLogString(t, opened, "subprotocol", "events.v1")
	assertLogAttrCount(t, opened, "connection_id", 1)
	assertLogAttrCount(t, opened, "request_id", 1)

	closed := waitCapturedLog(t, capture, "websocket: connection closed")
	if closed.level != slog.LevelDebug {
		t.Errorf("normal close level = %v, want DEBUG", closed.level)
	}
	assertLogString(t, closed, "classification", "peer_normal")
	assertLogInt64(t, closed, "close_code", int64(StatusNormalClosure))
	assertLogPositiveDuration(t, closed, "lifetime")
	assertLogAttrCount(t, closed, "connection_id", 1)
	assertLogAttrCount(t, closed, "request_id", 1)

	var packageInfo int
	for _, entry := range capture.snapshot() {
		if strings.HasPrefix(entry.message, "websocket:") && entry.level == slog.LevelInfo {
			packageInfo++
		}
	}
	if packageInfo != 0 {
		t.Errorf("normal connection emitted %d package Info logs, want 0", packageInfo)
	}
}

func TestConnectionFailureLogsAreStructuredAndSecretSafe(t *testing.T) {
	for _, tc := range []struct {
		name           string
		classification string
		handler        Handler
	}{
		{
			name:           "application error",
			classification: "application_error",
			handler: func(_ *credo.Context, conn *Conn) error {
				_, _, err := conn.Read(conn.Context())
				if err != nil {
					return err
				}
				return errors.New("application-secret")
			},
		},
		{
			name:           "panic",
			classification: "panic",
			handler: func(*credo.Context, *Conn) error {
				panic("panic-secret")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &conformanceLogCapture{}
			logger := slog.New(&conformanceLogHandler{capture: capture})
			app, err := credo.New(credo.WithLogger(logger))
			if err != nil {
				t.Fatal(err)
			}
			app.UseRequestID()
			server := useTestServer(app, Config{AllowedOrigins: []string{"https://allowed.example"}})
			app.GET("/ws", server.Handler(tc.handler)).Name("secret-route")
			startTestApp(t, app)
			httpServer := httptest.NewServer(app)
			defer httpServer.Close()
			headers := make(http.Header)
			headers.Set("Origin", "https://allowed.example")
			headers.Set("Authorization", "Bearer authorization-secret")
			headers.Set("Cookie", "session=cookie-secret")
			// coder/websocket owns and closes the HTTP response body on every path.
			client, _, err := coderwebsocket.Dial( //nolint:bodyclose
				t.Context(),
				"ws"+strings.TrimPrefix(httpServer.URL, "http")+"/ws?token=query-secret",
				&coderwebsocket.DialOptions{HTTPHeader: headers},
			)
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseNow()
			if tc.classification == "application_error" {
				if writeErr := client.Write(
					t.Context(), coderwebsocket.MessageText, []byte("payload-secret"),
				); writeErr != nil {
					t.Fatal(writeErr)
				}
			}
			_, _, err = client.Read(t.Context())
			if got := coderwebsocket.CloseStatus(err); got != coderwebsocket.StatusInternalError {
				t.Fatalf("close status = %d, want 1011; error=%v", got, err)
			}

			entry := waitCapturedLog(t, capture, "websocket: connection failed")
			if entry.level != slog.LevelError {
				t.Errorf("failure level = %v, want ERROR", entry.level)
			}
			assertLogString(t, entry, "classification", tc.classification)
			assertLogString(t, entry, "route", "secret-route")
			assertLogInt64(t, entry, "close_code", int64(StatusInternalError))
			assertLogAttrCount(t, entry, "connection_id", 1)
			assertLogAttrCount(t, entry, "request_id", 1)

			serialized := capturedLogsText(capture.snapshot())
			for _, secret := range []string{
				"application-secret", "panic-secret", "authorization-secret",
				"cookie-secret", "query-secret", "payload-secret", "https://allowed.example",
			} {
				if strings.Contains(serialized, secret) {
					t.Errorf("logs leaked %q: %s", secret, serialized)
				}
			}
		})
	}
}

func TestReadLimitLogsWarnWithoutPayload(t *testing.T) {
	capture := &conformanceLogCapture{}
	logger := slog.New(&conformanceLogHandler{capture: capture})
	app, err := credo.New(credo.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	server := useTestServer(app, Config{ReadLimit: 8})
	app.GET("/ws", server.Handler(func(_ *credo.Context, conn *Conn) error {
		_, _, readErr := conn.Read(conn.Context())
		return readErr
	}))
	startTestApp(t, app)
	httpServer := httptest.NewServer(app)
	defer httpServer.Close()
	// coder/websocket owns and closes the HTTP response body on every path.
	client, _, err := coderwebsocket.Dial( //nolint:bodyclose
		t.Context(), "ws"+strings.TrimPrefix(httpServer.URL, "http")+"/ws", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()
	if writeErr := client.Write(
		t.Context(), coderwebsocket.MessageText, []byte("payload-secret-too-large"),
	); writeErr != nil {
		t.Fatal(writeErr)
	}
	_, _, err = client.Read(t.Context())
	if got := coderwebsocket.CloseStatus(err); got != coderwebsocket.StatusMessageTooBig {
		t.Fatalf("close status = %d, want 1009; error=%v", got, err)
	}
	entry := waitCapturedLog(t, capture, "websocket: connection closed")
	if entry.level != slog.LevelWarn {
		t.Errorf("read-limit level = %v, want WARN", entry.level)
	}
	assertLogString(t, entry, "classification", "read_limit")
	assertLogInt64(t, entry, "close_code", int64(StatusMessageTooBig))
	if strings.Contains(capturedLogsText(capture.snapshot()), "payload-secret-too-large") {
		t.Fatal("read-limit logs leaked payload")
	}
}

func TestPeerPolicyCloseLogsWarnWithoutRawReason(t *testing.T) {
	capture := &conformanceLogCapture{}
	logger := slog.New(&conformanceLogHandler{capture: capture})
	app, err := credo.New(credo.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	server := useTestServer(app)
	app.GET("/ws", server.Handler(func(_ *credo.Context, conn *Conn) error {
		_, _, readErr := conn.Read(conn.Context())
		return readErr
	}))
	startTestApp(t, app)
	httpServer := httptest.NewServer(app)
	defer httpServer.Close()
	// coder/websocket owns and closes the HTTP response body on every path.
	client, _, err := coderwebsocket.Dial( //nolint:bodyclose
		t.Context(), "ws"+strings.TrimPrefix(httpServer.URL, "http")+"/ws", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()
	if err := client.Close(coderwebsocket.StatusPolicyViolation, "peer-reason-secret"); err != nil {
		t.Fatal(err)
	}
	entry := waitCapturedLog(t, capture, "websocket: connection closed")
	if entry.level != slog.LevelWarn {
		t.Errorf("peer-policy level = %v, want WARN", entry.level)
	}
	assertLogString(t, entry, "classification", "peer_policy")
	assertLogInt64(t, entry, "close_code", int64(StatusPolicyViolation))
	if strings.Contains(capturedLogsText(capture.snapshot()), "peer-reason-secret") {
		t.Fatal("peer policy log leaked raw close reason")
	}
}

func TestOperationErrorClassificationPreservesCause(t *testing.T) {
	cause := errors.New("transport")
	err := normalizeOperationError("read", cause)
	if !isOperationError(err) || !errors.Is(err, cause) {
		t.Fatalf("operation error = %v, want wrapped transport cause", err)
	}
	if got := safeErrorType(err); got == "" || strings.Contains(got, cause.Error()) {
		t.Errorf("safeErrorType() = %q, want a non-secret type name", got)
	}
}

func waitCapturedLog(
	t *testing.T,
	capture *conformanceLogCapture,
	message string,
) conformanceCapturedLog {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if entry, ok := capture.find(message); ok {
			return entry
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("log %q was not captured", message)
	return conformanceCapturedLog{}
}

func assertLogAttrCount(t *testing.T, entry conformanceCapturedLog, key string, want int) {
	t.Helper()
	var count int
	for _, attr := range entry.attrs {
		if attr.Key == key {
			count++
		}
	}
	if count != want {
		t.Errorf("log attr %q count = %d, want %d; attrs=%v", key, count, want, entry.attrs)
	}
}

func assertLogString(t *testing.T, entry conformanceCapturedLog, key, want string) {
	t.Helper()
	for _, attr := range entry.attrs {
		if attr.Key == key {
			if got := attr.Value.String(); got != want {
				t.Errorf("log attr %q = %q, want %q", key, got, want)
			}
			return
		}
	}
	t.Errorf("log attr %q missing; attrs=%v", key, entry.attrs)
}

func assertLogInt64(t *testing.T, entry conformanceCapturedLog, key string, want int64) {
	t.Helper()
	for _, attr := range entry.attrs {
		if attr.Key == key {
			if got := attr.Value.Int64(); got != want {
				t.Errorf("log attr %q = %d, want %d", key, got, want)
			}
			return
		}
	}
	t.Errorf("log attr %q missing", key)
}

func assertLogPositiveDuration(t *testing.T, entry conformanceCapturedLog, key string) {
	t.Helper()
	for _, attr := range entry.attrs {
		if attr.Key == key {
			if attr.Value.Duration() <= 0 {
				t.Errorf("log attr %q = %v, want positive", key, attr.Value.Duration())
			}
			return
		}
	}
	t.Errorf("log attr %q missing", key)
}

func capturedLogsText(entries []conformanceCapturedLog) string {
	var builder strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&builder, "%s %s ", entry.level, entry.message)
		for _, attr := range entry.attrs {
			fmt.Fprintf(&builder, "%s=%v ", attr.Key, attr.Value.Any())
		}
	}
	return builder.String()
}

type requestSpanKey struct{}

// ctxValueHandler records, by message, the requestSpanKey value of each
// record's context.
type ctxValueHandler struct {
	mu   *sync.Mutex
	seen map[string]any
}

func (h ctxValueHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h ctxValueHandler) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	h.seen[r.Message] = ctx.Value(requestSpanKey{})
	h.mu.Unlock()
	return nil
}

func (h ctxValueHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h ctxValueHandler) WithGroup(string) slog.Handler      { return h }

// TestConnectionRecordsCarryTheRequestContext: the connection's records are
// written with the upgrade request's context, so they carry what a request
// tracer put there.
func TestConnectionRecordsCarryTheRequestContext(t *testing.T) {
	h := ctxValueHandler{mu: new(sync.Mutex), seen: map[string]any{}}
	app, err := credo.New(credo.WithLogger(slog.New(h)))
	if err != nil {
		t.Fatal(err)
	}
	app.UseRequestTracer(func(r *http.Request) (context.Context, func(*credo.Exchange)) {
		return context.WithValue(r.Context(), requestSpanKey{}, "span-1"), nil
	})
	server := useTestServer(app, Config{})
	app.GET("/events", server.Handler(func(_ *credo.Context, conn *Conn) error {
		_, _, readErr := conn.Read(conn.Context())
		return readErr
	}))
	startTestApp(t, app)
	httpServer := httptest.NewServer(app)
	defer httpServer.Close()
	// coder/websocket owns and closes the HTTP response body on every path.
	client, _, err := coderwebsocket.Dial(t.Context(), "ws"+strings.TrimPrefix(httpServer.URL, "http")+"/events", nil) //nolint:bodyclose
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(coderwebsocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.mu.Lock()
		opened, closed := h.seen["websocket: connection opened"], h.seen["websocket: connection closed"]
		_, done := h.seen["websocket: connection closed"]
		h.mu.Unlock()
		if done {
			if opened != "span-1" || closed != "span-1" {
				t.Fatalf("records carried %v and %v, want the request's span", opened, closed)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no connection closed record")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
