package credo_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/credo-go/credo"
)

// exchangeRecorder keeps the status and the error code an observer saw.
type exchangeRecorder struct {
	status int
	code   string
}

func (r *exchangeRecorder) Observe(ex *credo.Exchange) {
	r.status = ex.Status()
	r.code = ex.ErrorCode()
}

// serveDisconnected serves GET /gone with handler on a request whose client
// has gone away: its context is cancelled before the handler runs, as net/http
// cancels it when the connection closes. It returns the response, what the
// observers saw, whether the ErrorRenderer ran, and the App's log records.
func serveDisconnected(t *testing.T, handler credo.Handler) (*httptest.ResponseRecorder, *exchangeRecorder, bool, []map[string]any) {
	t.Helper()
	logger, buf := newTestLogger(t)
	app := mustNew(t, credo.WithLogger(logger))
	app.UseAccessLog()
	seen := &exchangeRecorder{}
	app.AddObserver(seen)
	rendered := false
	app.UseErrorRenderer(func(*credo.Context, *credo.ErrorInfo) any {
		rendered = true
		return nil
	})
	app.GET("/gone", handler)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gone", nil).WithContext(ctx))
	return w, seen, rendered, parseJSONLines(t, buf.Bytes())
}

// TestClientDisconnect_Is499AtInfo: a handler that returns the cancellation of
// a request whose client went away — directly, or wrapped as a query returns
// it — answers 499 client_closed_request with no body, writes no pipeline
// record, and is recorded at Info.
func TestClientDisconnect_Is499AtInfo(t *testing.T) {
	cases := map[string]credo.Handler{
		"the context's error": func(c *credo.Context) error {
			<-c.Context().Done()
			return c.Context().Err()
		},
		"a store error wrapping it": func(c *credo.Context) error {
			driverErr := errors.New("driver: operation interrupted")
			return fmt.Errorf("orders: list: %w", errors.Join(c.Context().Err(), driverErr))
		},
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			w, seen, rendered, records := serveDisconnected(t, handler)

			if w.Code != 499 || w.Body.Len() != 0 {
				t.Errorf("response = %d %q, want 499 with no body", w.Code, w.Body.String())
			}
			if rendered {
				t.Error("the ErrorRenderer ran; a response nobody reads has no body to shape")
			}
			if seen.status != 499 || seen.code != credo.CodeClientClosedRequest {
				t.Errorf("Exchange = %d %q, want 499 %q", seen.status, seen.code, credo.CodeClientClosedRequest)
			}
			access := 0
			for _, r := range records {
				if r["level"] == "ERROR" {
					t.Errorf("record at Error: %v; a client that went away is no server failure", r)
				}
				if r["msg"] == "request completed" {
					access++
					if r["level"] != "INFO" || r["status"] != float64(499) {
						t.Errorf("access record = %v, want status 499 at Info", r)
					}
				}
			}
			if access != 1 {
				t.Errorf("%d access records, want 1", access)
			}
		})
	}
}

// TestClientDisconnect_OwnCancellationIsAFailure: a handler that returns the
// cancellation of a context of its own while the request's is live is still a
// 500 — an errgroup that cancels its siblings, for example.
func TestClientDisconnect_OwnCancellationIsAFailure(t *testing.T) {
	app := mustNew(t)
	app.GET("/own", func(c *credo.Context) error {
		ctx, cancel := context.WithCancel(c.Context())
		cancel()
		return ctx.Err()
	})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/own", nil))
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
}
