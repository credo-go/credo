package credo_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

type tracerKey struct{}

// traced is what a test tracer saw at the end of one request.
type traced struct {
	method, route, requestID, errorCode string
	status                              int
	observerSaw                         bool
}

// testTracer puts a value in the request's starting context and records each
// exchange its end function sees.
func testTracer(got *[]traced) credo.RequestTracer {
	return func(r *http.Request) (context.Context, func(*credo.Exchange)) {
		ctx := context.WithValue(r.Context(), tracerKey{}, "span")
		return ctx, func(ex *credo.Exchange) {
			*got = append(*got, traced{
				method: ex.Method(), route: ex.Route().Pattern, requestID: ex.RequestID(),
				errorCode: ex.ErrorCode(), status: ex.Status(),
			})
		}
	}
}

func TestRequestTracer_EnclosesTheRequest(t *testing.T) {
	var got []traced
	logger, logs := newTestLogger(t)
	app := mustNew(t, credo.WithLogger(logger))
	app.UseRequestID()
	app.UseHealth()
	app.UseRequestTracer(testTracer(&got))
	var observerSaw []bool
	app.AddObserver(observerFunc(func(ex *credo.Exchange) {
		observerSaw = append(observerSaw, ex.Context().Value(tracerKey{}) == "span")
	}))
	var handlerSaw any
	app.GET("/users/{id}", func(c *credo.Context) error {
		handlerSaw = c.Context().Value(tracerKey{})
		return c.Response().NoContent(http.StatusNoContent)
	})
	app.GET("/boom", func(*credo.Context) error { panic("boom") })
	app.GET("/ctx", func(c *credo.Context) error { return c.Context().Err() })

	cancelled := func(cause error) *http.Request {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		return httptest.NewRequest(http.MethodGet, "/ctx", nil).WithContext(ctx)
	}
	for _, tc := range []struct {
		name   string
		req    *http.Request
		status int
		route  string
	}{
		{"matched route", httptest.NewRequest(http.MethodGet, "/users/7", nil), 204, "/users/{id}"},
		{"unmatched path", httptest.NewRequest(http.MethodGet, "/nope", nil), 404, ""},
		{"method not allowed", httptest.NewRequest(http.MethodDelete, "/users/7", nil), 405, ""},
		{"recovered panic", httptest.NewRequest(http.MethodGet, "/boom", nil), 500, "/boom"},
		{"client went away", cancelled(context.Canceled), 499, "/ctx"},
		{"drain deadline", cancelled(credo.ErrShutdownDeadline), 503, "/ctx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, observerSaw = nil, nil
			w := observeOne(app, tc.req)
			if len(got) != 1 {
				t.Fatalf("end called %d times", len(got))
			}
			e := got[0]
			if e.status != tc.status || w.Code != tc.status || e.route != tc.route {
				t.Fatalf("end saw %+v (response %d), want status %d route %q", e, w.Code, tc.status, tc.route)
			}
			if e.requestID == "" || e.requestID != w.Header().Get("X-Request-ID") {
				t.Fatalf("end saw request ID %q, response carries %q", e.requestID, w.Header().Get("X-Request-ID"))
			}
			if len(observerSaw) != 1 || !observerSaw[0] {
				t.Fatalf("observer saw the tracer's context: %v", observerSaw)
			}
		})
	}
	if handlerSaw != "span" {
		t.Fatalf("handler saw %v in its context, want the tracer's value", handlerSaw)
	}
	// The recovery record is written with the request's context, which
	// starts from the tracer's.
	if !strings.Contains(logs.String(), "panic recovered") {
		t.Fatalf("no recovery record: %s", logs)
	}
}

func TestRequestTracer_ProbesAreNotTraced(t *testing.T) {
	t.Run("root", func(t *testing.T) {
		var got []traced
		app := mustNew(t)
		app.UseHealth()
		app.UseRequestTracer(testTracer(&got))
		for _, p := range []string{"/health", "/ready"} {
			observeOne(app, httptest.NewRequest(http.MethodGet, p, nil))
			observeOne(app, httptest.NewRequest(http.MethodHead, p, nil))
		}
		if len(got) != 0 {
			t.Fatalf("probes traced: %+v", got)
		}
		observeOne(app, httptest.NewRequest(http.MethodPost, "/health", nil))
		if len(got) != 1 {
			t.Fatalf("a POST to a probe path is not a probe: traced %d", len(got))
		}
	})
	t.Run("group", func(t *testing.T) {
		var got []traced
		app := mustNew(t)
		app.UseHealth(credo.HealthConfig{Group: app.Group("/internal")})
		app.UseRequestTracer(testTracer(&got))
		observeOne(app, httptest.NewRequest(http.MethodGet, "/internal/health", nil))
		observeOne(app, httptest.NewRequest(http.MethodGet, "/health", nil))
		if len(got) != 1 || got[0].status != 404 {
			t.Fatalf("traced %+v, want only the 404 for /health", got)
		}
	})
}

func TestRequestTracer_DecompressionRefusalIsTraced(t *testing.T) {
	var got []traced
	app := mustNew(t)
	app.UseDecompress()
	app.UseRequestTracer(testTracer(&got))
	app.POST("/upload", func(c *credo.Context) error { return c.Response().NoContent(204) })
	r := httptest.NewRequest(http.MethodPost, "/upload", bytes.NewBufferString("not gzip"))
	r.Header.Set("Content-Encoding", "gzip")
	w := observeOne(app, r)
	if len(got) != 1 || got[0].status != w.Code || got[0].route != "" {
		t.Fatalf("traced %+v, response %d", got, w.Code)
	}
}

func TestRequestTracer_PanicIsContained(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tracer credo.RequestTracer
	}{
		{"tracer", func(*http.Request) (context.Context, func(*credo.Exchange)) { panic("tracer") }},
		{"end", func(r *http.Request) (context.Context, func(*credo.Exchange)) {
			return r.Context(), func(*credo.Exchange) { panic("end") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, logs := newTestLogger(t)
			app := mustNew(t, credo.WithLogger(logger))
			app.UseRequestTracer(tc.tracer)
			app.GET("/x", func(c *credo.Context) error { return c.Response().Text(200, "ok") })
			w := observeOne(app, httptest.NewRequest(http.MethodGet, "/x", nil))
			if w.Code != 200 || w.Body.String() != "ok" {
				t.Fatalf("response %d %q", w.Code, w.Body.String())
			}
			if !strings.Contains(logs.String(), "credo: request tracer panicked") {
				t.Fatalf("panic not logged: %s", logs)
			}
		})
	}
	t.Run("WithoutRecover propagates", func(t *testing.T) {
		app := mustNew(t, credo.WithoutRecover())
		app.UseRequestTracer(func(*http.Request) (context.Context, func(*credo.Exchange)) { panic("tracer") })
		app.GET("/x", func(c *credo.Context) error { return nil })
		defer func() {
			if recover() == nil {
				t.Fatal("the panic did not propagate")
			}
		}()
		observeOne(app, httptest.NewRequest(http.MethodGet, "/x", nil))
	})
}

func TestUseRequestTracer_Misuse(t *testing.T) {
	noop := func(*http.Request) (context.Context, func(*credo.Exchange)) { return nil, nil }
	expectPanicContaining(t, "credo: App.UseRequestTracer: nil tracer", func() {
		mustNew(t).UseRequestTracer(nil)
	})
	expectPanicContaining(t, "credo: App.UseRequestTracer called twice; install one tracer", func() {
		app := mustNew(t)
		app.UseRequestTracer(noop)
		app.UseRequestTracer(noop)
	})
	app := mustNew(t)
	app.GET("/x", func(*credo.Context) error { return nil })
	observeOne(app, httptest.NewRequest(http.MethodGet, "/x", nil))
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "App.UseRequestTracer") {
			t.Fatalf("after preparation: recovered %v", r)
		}
	}()
	app.UseRequestTracer(noop)
}

// A tracer that returns no context and no end function leaves the request
// as it was.
func TestRequestTracer_NilContextAndEnd(t *testing.T) {
	app := mustNew(t)
	app.UseRequestTracer(func(*http.Request) (context.Context, func(*credo.Exchange)) { return nil, nil })
	app.GET("/x", func(c *credo.Context) error { return c.Response().Text(200, "ok") })
	if w := observeOne(app, httptest.NewRequest(http.MethodGet, "/x", nil)); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
}
