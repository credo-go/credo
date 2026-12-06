package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
	"github.com/credo-go/credo/store"
)

// waitDeadline waits for the request's deadline and returns err.
func waitDeadline(err error) credo.Handler {
	return func(c *credo.Context) error {
		<-c.Context().Done()
		return err
	}
}

func serveTimeout(t *testing.T, h credo.Handler, mws ...credo.Middleware) (int, string) {
	t.Helper()
	app := mustNew(t)
	app.GET("/", h).Middleware(mws...)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body.Error.Code
}

// Timeout answers for its own deadline only: an error the chain returns
// while that deadline has not expired keeps its own classification, and once
// it has expired the default handler maps a deadline error and leaves any
// other error alone.
func TestTimeout_AnswersForItsOwnDeadline(t *testing.T) {
	long := middleware.Timeout(middleware.TimeoutConfig{Timeout: time.Second})
	short := middleware.Timeout(middleware.TimeoutConfig{Timeout: 20 * time.Millisecond})
	tests := []struct {
		name       string
		h          credo.Handler
		mw         credo.Middleware
		wantStatus int
		wantCode   string
	}{
		{
			name: "store timeout before the deadline",
			h: func(*credo.Context) error {
				return fmt.Errorf("select invoices: %w: %w", store.ErrTimeout, context.DeadlineExceeded)
			},
			mw: long, wantStatus: http.StatusGatewayTimeout, wantCode: "timeout",
		},
		{
			name: "the handler's shorter deadline",
			h: func(c *credo.Context) error {
				ctx, cancel := context.WithTimeout(c.Context(), time.Millisecond)
				defer cancel()
				<-ctx.Done()
				return ctx.Err()
			},
			mw: long, wantStatus: http.StatusInternalServerError, wantCode: "internal_server_error",
		},
		{
			name: "the middleware's deadline",
			h:    func(c *credo.Context) error { <-c.Context().Done(); return c.Context().Err() },
			mw:   short, wantStatus: http.StatusServiceUnavailable, wantCode: "request_timeout",
		},
		{
			name: "the middleware's cause",
			h:    func(c *credo.Context) error { <-c.Context().Done(); return context.Cause(c.Context()) },
			mw:   short, wantStatus: http.StatusServiceUnavailable, wantCode: "request_timeout",
		},
		{
			name: "a 403 returned as the deadline fires",
			h:    waitDeadline(credo.ErrForbidden),
			mw:   short, wantStatus: http.StatusForbidden, wantCode: "forbidden",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, code := serveTimeout(t, tt.h, tt.mw)
			if status != tt.wantStatus || code != tt.wantCode {
				t.Errorf("response = %d %q, want %d %q", status, code, tt.wantStatus, tt.wantCode)
			}
		})
	}
}

// The deadline cause is DeadlineExceeded to errors.Is, so code that returns
// context.Cause still reads as a deadline.
func TestTimeout_CauseIsDeadlineExceeded(t *testing.T) {
	var cause error
	serveTimeout(t, func(c *credo.Context) error {
		<-c.Context().Done()
		cause = context.Cause(c.Context())
		return nil
	}, middleware.Timeout(middleware.TimeoutConfig{Timeout: 10 * time.Millisecond}))
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Errorf("context.Cause = %v, want an error that is context.DeadlineExceeded", cause)
	}
	if cause == context.DeadlineExceeded { //nolint:errorlint // the middleware's own cause, not the sentinel
		t.Error("context.Cause is context.DeadlineExceeded itself, want the middleware's own cause")
	}
}

// countingTimeout is a Timeout whose ErrorHandler counts its calls and
// answers with status.
func countingTimeout(d time.Duration, status int, calls *atomic.Int32) credo.Middleware {
	return middleware.Timeout(middleware.TimeoutConfig{
		Timeout: d,
		ErrorHandler: func(_ *credo.Context, err error) error {
			calls.Add(1)
			return credo.NewHTTPError(status).WithInternal(err)
		},
	})
}

// Nested Timeout middleware with different handlers answer for their own
// deadlines: the deadline that expires reaches its own handler only.
func TestTimeout_NestedHandlersAnswerForTheirOwnDeadline(t *testing.T) {
	tests := []struct {
		name                 string
		outer, inner         time.Duration
		wantOuter, wantInner int32
		wantStatus           int
	}{
		{"outer deadline first", 20 * time.Millisecond, time.Second, 1, 0, http.StatusGatewayTimeout},
		{"inner deadline first", time.Second, 20 * time.Millisecond, 0, 1, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var outerCalls, innerCalls atomic.Int32
			status, _ := serveTimeout(t,
				func(c *credo.Context) error { <-c.Context().Done(); return c.Context().Err() },
				countingTimeout(tt.outer, http.StatusGatewayTimeout, &outerCalls),
				countingTimeout(tt.inner, http.StatusServiceUnavailable, &innerCalls),
			)
			if status != tt.wantStatus {
				t.Errorf("status = %d, want %d", status, tt.wantStatus)
			}
			if outerCalls.Load() != tt.wantOuter || innerCalls.Load() != tt.wantInner {
				t.Errorf("handler calls: outer %d inner %d, want outer %d inner %d",
					outerCalls.Load(), innerCalls.Load(), tt.wantOuter, tt.wantInner)
			}
		})
	}
}

// A custom ErrorHandler is called once, for its deadline only: an error
// returned before the deadline reaches the pipeline unchanged.
func TestTimeout_CustomHandlerOnlyForItsDeadline(t *testing.T) {
	var calls atomic.Int32
	mw := countingTimeout(20*time.Millisecond, http.StatusGatewayTimeout, &calls)

	status, code := serveTimeout(t, func(*credo.Context) error { return credo.ErrConflict }, mw)
	if status != http.StatusConflict || code != "conflict" || calls.Load() != 0 {
		t.Errorf("before the deadline: response %d %q, %d handler calls; want 409 conflict, 0 calls", status, code, calls.Load())
	}

	status, _ = serveTimeout(t, func(c *credo.Context) error { <-c.Context().Done(); return c.Context().Err() }, mw)
	if status != http.StatusGatewayTimeout || calls.Load() != 1 {
		t.Errorf("at the deadline: status %d, %d handler calls; want 504, 1 call", status, calls.Load())
	}
}
