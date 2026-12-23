package websocket

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// rawClient is a WebSocket client that sends exactly the bytes a test gives
// it and answers nothing by itself.
type rawClient struct {
	net.Conn
	r *bufio.Reader
}

func dialRaw(t *testing.T, address string) *rawClient {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := &rawClient{Conn: conn, r: bufio.NewReader(conn)}
	c.send(t, []byte("GET /ws HTTP/1.1\r\nHost: "+address+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: MDEyMzQ1Njc4OWFiY2RlZg==\r\n\r\n"))
	resp, err := http.ReadResponse(c.r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", resp.StatusCode)
	}
	return c
}

func (c *rawClient) send(t *testing.T, b []byte) {
	t.Helper()
	if _, err := c.Write(b); err != nil {
		t.Fatal(err)
	}
}

// frame is a final client frame that announces size payload bytes, masked with
// zeros, and carries payload.
func frame(opcode byte, size int, payload []byte) []byte {
	b := []byte{0x80 | opcode, 0x80 | 126, byte(size >> 8), byte(size), 0, 0, 0, 0}
	if opcode == 8 { // a control frame's length is in the first byte
		b = []byte{0x88, 0x80 | byte(size), 0, 0, 0, 0}
	}
	return append(b, payload...)
}

func closeFrame(code StatusCode, reason string) []byte {
	payload := append(binary.BigEndian.AppendUint16(nil, uint16(code)), reason...)
	return frame(8, len(payload), payload)
}

// readClose reads server frames up to the close frame and returns its code (0
// for an empty one) and reason.
func (c *rawClient) readClose(t *testing.T) (StatusCode, string) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var head [2]byte
		if _, err := io.ReadFull(c.r, head[:]); err != nil {
			t.Fatalf("no close frame: %v", err)
		}
		payload := make([]byte, head[1])
		if _, err := io.ReadFull(c.r, payload); err != nil {
			t.Fatal(err)
		}
		if head[0]&0xf != 8 {
			continue
		}
		if len(payload) == 0 {
			return 0, ""
		}
		return StatusCode(binary.BigEndian.Uint16(payload)), string(payload[2:])
	}
}

// waitEnd waits for the server to end the connection and fails when it sends
// another close frame or keeps the socket open past limit.
func (c *rawClient) waitEnd(t *testing.T, limit time.Duration) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(limit))
	rest, err := io.ReadAll(c.r)
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		t.Errorf("the socket was open %v later", limit)
	}
	if len(rest) != 0 {
		t.Errorf("the server sent %x after its close frame", rest)
	}
}

// serveRaw serves handler and returns the server's address, the WebSocket
// server, its log, and a channel closed when the adapter has finished.
func serveRaw(t *testing.T, handler Handler) (string, *Server, *conformanceLogCapture, <-chan struct{}) {
	t.Helper()
	capture := &conformanceLogCapture{}
	app, server := newHandlerTestApp(t, Config{ReadLimit: 512, Logger: slog.New(&conformanceLogHandler{capture: capture})})
	finished := make(chan struct{})
	h := server.Handler(handler)
	app.GET("/ws", func(c *credo.Context) error {
		defer close(finished)
		return h(c)
	})
	startTestApp(t, app)
	httpServer := httptest.NewServer(app)
	t.Cleanup(httpServer.Close)
	return httpServer.Listener.Addr().String(), server, capture, finished
}

func readOnce(_ *credo.Context, conn *Conn) error {
	_, _, err := conn.Read(conn.Context())
	return err
}

// Whatever its peer leaves undone, a connection ends within the close limit
// once its handler has returned.
func TestHandlerReturnEndsTheConnection(t *testing.T) {
	// The reader is given the first half of a message and then stops.
	readHalf := func(_ *credo.Context, conn *Conn) error {
		ctx, cancel := context.WithTimeout(conn.Context(), 200*time.Millisecond)
		defer cancel()
		<-ctx.Done()
		return nil
	}
	tests := []struct {
		name    string
		handler Handler
		send    []byte
		want    StatusCode
	}{
		{"the peer never answers the close", func(*credo.Context, *Conn) error { return nil }, nil, StatusNormalClosure},
		{"half a message", readHalf, frame(2, 400, make([]byte, 10)), StatusNormalClosure},
		{"half a message under CloseRead", func(c *credo.Context, conn *Conn) error {
			conn.CloseRead(conn.Context())
			return readHalf(c, conn)
		}, frame(1, 400, make([]byte, 10)), 0},
		{"half a message and an application error", func(c *credo.Context, conn *Conn) error {
			_ = readHalf(c, conn)
			return errors.New("failed")
		}, frame(2, 400, make([]byte, 10)), StatusInternalError},
		{"a message over the read limit", readOnce, frame(2, 600, make([]byte, 600)), StatusMessageTooBig},
		{"the handler's own CloseError", func(*credo.Context, *Conn) error {
			return CloseError{Code: 4001, Reason: "bye"}
		}, nil, 4001},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			address, _, _, finished := serveRaw(t, tt.handler)
			client := dialRaw(t, address)
			if tt.send != nil {
				client.send(t, tt.send)
			}
			if tt.want != 0 {
				if code, _ := client.readClose(t); code != tt.want {
					t.Errorf("close code = %d, want %d", code, tt.want)
				}
				client.waitEnd(t, closeLimit+2*time.Second)
			} else {
				_ = client.SetReadDeadline(time.Now().Add(closeLimit + 2*time.Second))
				if _, err := io.Copy(io.Discard, client.r); errors.Is(err, os.ErrDeadlineExceeded) {
					t.Error("the socket stayed open")
				}
			}
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Error("the adapter still runs after the socket ended")
			}
		})
	}
}

// A CloseError tells the peer the code and the reason the handler states,
// unless a server cannot send the code; the peer's own close is answered, not
// replaced.
func TestCloseErrorOutcomes(t *testing.T) {
	returns := func(err error) Handler {
		return func(*credo.Context, *Conn) error { return err }
	}
	tests := []struct {
		name           string
		handler        Handler
		send           []byte
		code           StatusCode
		reason         string
		classification string
		unsendable     int64
	}{
		{name: "own", handler: returns(CloseError{Code: 4001, Reason: "session replaced"}),
			code: 4001, reason: "session replaced", classification: "handler_close"},
		{name: "own, wrapped", handler: returns(fmt.Errorf("chat: %w", CloseError{Code: StatusPolicyViolation, Reason: "slow down"})),
			code: StatusPolicyViolation, reason: "slow down", classification: "handler_close"},
		{name: "own, too large by its own rule", handler: returns(CloseError{Code: StatusMessageTooBig}),
			code: StatusMessageTooBig, classification: "handler_close"},
		{name: "own, reason too long", handler: returns(CloseError{Code: 4001, Reason: strings.Repeat("r", 200)}),
			code: 4001, reason: strings.Repeat("r", maxCloseReasonBytes), classification: "handler_close"},
		{name: "own, a code no frame carries", handler: returns(CloseError{Code: StatusNoStatusReceived, Reason: "secret"}),
			code: StatusInternalError, reason: "internal error", classification: "application_error", unsendable: 1005},
		{name: "own, an unassigned code", handler: returns(CloseError{Code: 2000, Reason: "secret"}),
			code: StatusInternalError, reason: "internal error", classification: "application_error", unsendable: 2000},
		{name: "the peer's", handler: readOnce, send: closeFrame(StatusNormalClosure, "done"),
			code: StatusNormalClosure, reason: "done", classification: "peer_normal"},
		{name: "the peer's, a code a server does not send", handler: readOnce, send: closeFrame(1010, ""),
			code: 1010, classification: "peer_policy"},
		{name: "the peer's, without a code", handler: readOnce, send: frame(8, 0, nil),
			classification: "peer_normal"},
		{name: "own, after the peer's", handler: func(c *credo.Context, conn *Conn) error {
			_ = readOnce(c, conn)
			time.Sleep(100 * time.Millisecond) // the engine has answered the peer
			return CloseError{Code: 4001, Reason: "late"}
		}, send: closeFrame(StatusGoingAway, ""), code: StatusGoingAway, classification: "handler_close"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			address, _, capture, finished := serveRaw(t, tt.handler)
			client := dialRaw(t, address)
			if tt.send != nil {
				client.send(t, tt.send)
			}
			code, reason := client.readClose(t)
			if code != tt.code || reason != tt.reason {
				t.Errorf("close = %d %q, want %d %q", code, reason, tt.code, tt.reason)
			}
			if tt.send == nil {
				client.send(t, closeFrame(code, ""))
			}
			client.waitEnd(t, 2*time.Second)
			<-finished

			message := "websocket: connection closed"
			if tt.classification == "application_error" {
				message = "websocket: connection failed"
			}
			entry := waitCapturedLog(t, capture, message)
			assertLogString(t, entry, "classification", tt.classification)
			if tt.unsendable != 0 {
				assertLogInt64(t, entry, "unsendable_close_code", tt.unsendable)
			}
		})
	}
}

// A peer that never finishes the close does not spend the drain's budget, and
// closing its connection is no failure of the drain, whether its handler still
// ran or had returned when the drain began.
func TestDrainDoesNotWaitForAStalledPeer(t *testing.T) {
	for name, handler := range map[string]Handler{
		"handler running": readOnce,
		"CloseRead": func(_ *credo.Context, conn *Conn) error {
			<-conn.CloseRead(conn.Context()).Done()
			return nil
		},
		"handler returned": func(*credo.Context, *Conn) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entered := make(chan struct{})
			address, server, _, finished := serveRaw(t, func(c *credo.Context, conn *Conn) error {
				close(entered)
				return handler(c, conn)
			})
			client := dialRaw(t, address)
			client.send(t, frame(2, 400, make([]byte, 10)))
			<-entered
			time.Sleep(50 * time.Millisecond)

			const budget = 2 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			began := time.Now()
			if err := server.Shutdown(ctx); err != nil {
				t.Errorf("Shutdown = %v, want nil", err)
			}
			if took := time.Since(began); took > budget*3/4 {
				t.Errorf("the drain took %v of its %v", took, budget)
			}
			<-finished
		})
	}
}
