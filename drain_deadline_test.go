package credo_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// serveDraining serves app on a loopback listener through ServeContext and
// returns its address, the function that starts the drain, and the channel
// ServeContext's result arrives on.
func serveDraining(t *testing.T, app *credo.App) (addr string, drain func(), done <-chan error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() { result <- app.ServeContext(ctx, l) }()
	waitFor(t, "the App to run", app.IsRunning)
	return l.Addr().String(), cancel, result
}

// drainResult waits for ServeContext to return within limit.
func drainResult(t *testing.T, done <-chan error, limit time.Duration) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("ServeContext did not return within %v of the drain", limit)
		return nil
	}
}

type drainResponse struct {
	status int
	body   string
	err    error
}

// within receives from ch, failing the test when nothing arrives within
// limit.
func within[T any](t *testing.T, what string, ch <-chan T, limit time.Duration) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(limit):
		t.Fatalf("%s: nothing within %v", what, limit)
		var zero T
		return zero
	}
}

// getAsync sends GET url and delivers the response on the returned channel.
func getAsync(url string) <-chan drainResponse {
	out := make(chan drainResponse, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			out <- drainResponse{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		out <- drainResponse{status: resp.StatusCode, body: string(body), err: err}
	}()
	return out
}

// TestDrainDeadline_CancelsRunningRequests: a request still running when the
// drain deadline passes has its context cancelled with ErrShutdownDeadline,
// and a handler that returns the cancellation before committing answers 503
// shutting_down. The drain's error counts it and matches ErrShutdownDeadline.
func TestDrainDeadline_CancelsRunningRequests(t *testing.T) {
	app := mustNew(t, credo.WithShutdownTimeout(300*time.Millisecond))
	entered := make(chan struct{})
	cause := make(chan error, 1)
	app.GET("/wait", func(c *credo.Context) error {
		close(entered)
		<-c.Context().Done()
		cause <- context.Cause(c.Context())
		return c.Context().Err()
	})
	addr, drain, done := serveDraining(t, app)

	resp := getAsync("http://" + addr + "/wait")
	<-entered
	drain()

	r := within(t, "the response to GET /wait", resp, 5*time.Second)
	if r.err != nil {
		t.Fatalf("GET /wait: %v", r.err)
	}
	if r.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", r.status)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.body), &env); err != nil || env.Error.Code != credo.CodeShuttingDown {
		t.Errorf("body = %s, want the %q code", r.body, credo.CodeShuttingDown)
	}
	if got := within(t, "the handler's context cause", cause, time.Second); !errors.Is(got, credo.ErrShutdownDeadline) {
		t.Errorf("context.Cause = %v, want ErrShutdownDeadline", got)
	}

	err := drainResult(t, done, 5*time.Second)
	if !errors.Is(err, credo.ErrShutdownDeadline) {
		t.Fatalf("ServeContext = %v, want an error matching ErrShutdownDeadline", err)
	}
	if !strings.Contains(err.Error(), "1 request cancelled") {
		t.Errorf("ServeContext = %q, want it to count the cancelled request", err)
	}
}

// TestDrainDeadline_ClosesWhatIgnoresItsContext: a handler that ignores its
// context has its connection closed one grace period after the deadline, and
// the drain says so; the drain does not wait for the handler.
func TestDrainDeadline_ClosesWhatIgnoresItsContext(t *testing.T) {
	app := mustNew(t, credo.WithShutdownTimeout(200*time.Millisecond))
	entered := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	app.GET("/stuck", func(c *credo.Context) error {
		close(entered)
		<-release
		return c.Response().NoContent(http.StatusNoContent)
	})
	addr, drain, done := serveDraining(t, app)

	resp := getAsync("http://" + addr + "/stuck")
	<-entered
	began := time.Now()
	drain()

	err := drainResult(t, done, 5*time.Second)
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the drain took %v, want the deadline plus the one-second grace", took)
	}
	if !errors.Is(err, credo.ErrShutdownDeadline) || !strings.Contains(err.Error(), "closed after the 1s grace") {
		t.Errorf("ServeContext = %v, want it to report the connections closed after the grace", err)
	}
	if r := within(t, "the response to GET /stuck", resp, 5*time.Second); r.err == nil {
		t.Errorf("GET /stuck = %d, want the connection closed", r.status)
	}
}

type baseKey struct{}

// TestDrainDeadline_KeepsTheCallbacksBaseContext: a BaseContext set through
// WithHTTPServer still reaches the handler's context, and the drain deadline
// still cancels it.
func TestDrainDeadline_KeepsTheCallbacksBaseContext(t *testing.T) {
	app := mustNew(t,
		credo.WithShutdownTimeout(200*time.Millisecond),
		credo.WithHTTPServer(func(s *http.Server) {
			s.BaseContext = func(net.Listener) context.Context {
				return context.WithValue(context.Background(), baseKey{}, "from the callback")
			}
		}))
	entered := make(chan struct{})
	seen := make(chan any, 2)
	app.GET("/base", func(c *credo.Context) error {
		seen <- c.Context().Value(baseKey{})
		close(entered)
		<-c.Context().Done()
		seen <- context.Cause(c.Context())
		return c.Context().Err()
	})
	addr, drain, done := serveDraining(t, app)

	resp := getAsync("http://" + addr + "/base")
	<-entered
	drain()
	within(t, "the response to GET /base", resp, 5*time.Second)
	_ = drainResult(t, done, 5*time.Second)

	if got := <-seen; got != "from the callback" {
		t.Errorf("value from the callback's BaseContext = %v, want it in the handler's context", got)
	}
	if got, _ := within(t, "the handler's context cause", seen, time.Second).(error); !errors.Is(got, credo.ErrShutdownDeadline) {
		t.Errorf("context.Cause = %v, want ErrShutdownDeadline", got)
	}
}

// TestDrainDeadline_LeavesARequestWithinTheBudget: a request that completes
// within the drain's budget is not cancelled, and the drain reports nothing.
func TestDrainDeadline_LeavesARequestWithinTheBudget(t *testing.T) {
	app := mustNew(t, credo.WithShutdownTimeout(5*time.Second))
	entered := make(chan struct{})
	app.GET("/quick", func(c *credo.Context) error {
		close(entered)
		select {
		case <-time.After(100 * time.Millisecond):
		case <-c.Context().Done():
			return c.Context().Err()
		}
		return c.Response().Text(http.StatusOK, "done")
	})
	addr, drain, done := serveDraining(t, app)

	resp := getAsync("http://" + addr + "/quick")
	<-entered
	drain()

	if r := within(t, "the response to GET /quick", resp, 5*time.Second); r.err != nil || r.status != http.StatusOK || r.body != "done" {
		t.Errorf("GET /quick = %d %q %v, want 200 done", r.status, r.body, r.err)
	}
	if err := drainResult(t, done, 5*time.Second); err != nil {
		t.Errorf("ServeContext = %v, want nil", err)
	}
}
