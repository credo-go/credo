package credo_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// noopResponseWriter discards all output. Avoids httptest.ResponseRecorder
// allocation noise in benchmarks.
type noopResponseWriter struct {
	h http.Header
}

func newNoopResponseWriter() *noopResponseWriter {
	return &noopResponseWriter{h: make(http.Header)}
}

func (w *noopResponseWriter) Header() http.Header         { return w.h }
func (w *noopResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *noopResponseWriter) WriteString(s string) (int, error) {
	return len(s), nil
}
func (w *noopResponseWriter) WriteHeader(int) {}

// benchExpect serves r once through a recorder, outside the measured loop,
// and fails the benchmark unless the response carries wantStatus and wantBody.
// It catches a benchmark that silently measures the wrong path (a 404 instead
// of the handler, a missing translation instead of the translated message).
func benchExpect(b *testing.B, app *credo.App, r *http.Request, wantStatus int, wantBody string) {
	b.Helper()
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	if rec.Code != wantStatus {
		b.Fatalf("benchmark request %s %s: status = %d, want %d (body %q)", r.Method, r.URL, rec.Code, wantStatus, rec.Body.String())
	}
	if wantBody != "" && !strings.Contains(rec.Body.String(), wantBody) {
		b.Fatalf("benchmark request %s %s: body %q does not contain %q", r.Method, r.URL, rec.Body.String(), wantBody)
	}
}

// benchMiddleware creates a minimal passthrough middleware that sets one header.
func benchMiddleware(name string) credo.Middleware {
	return func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			ctx.Response().Header().Set(name, "1")
			return next(ctx)
		}
	}
}

type benchPayload struct {
	Message string `json:"message"`
	Count   int    `json:"count"`
}

func mustNewBench(b *testing.B, opts ...credo.Option) *credo.App {
	b.Helper()
	// The App logs through a text handler on io.Discard: a record a benchmark
	// causes is formatted, as a deployment formats it, and terminal I/O stays
	// out of every number. slog.DiscardHandler is deliberately NOT used — its
	// disabled levels would skip that formatting. The helper installs no
	// feature: request ID and access log are off unless the benchmark calls
	// UseRequestID or UseAccessLog itself.
	app, err := credo.New(append(
		[]credo.Option{credo.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))},
		opts...)...)
	if err != nil {
		b.Fatal(err)
	}
	return app
}

// ---------------------------------------------------------------------------
// Benchmarks
// ---------------------------------------------------------------------------

// BenchmarkServeHTTP_Static measures the full request cycle for a static route:
// sync.Pool get/put, radix tree static match, text response write.
func BenchmarkServeHTTP_Static(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, "ok")
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/", nil)

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_Param measures the overhead of param extraction
// (map[string]string allocation in dispatch.go).
func BenchmarkServeHTTP_Param(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/users/{id}", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, ctx.Request().RouteParam("id"))
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/users/42", nil)

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_JSON measures JSON encoding overhead on the hot path.
func BenchmarkServeHTTP_JSON(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/json", func(ctx *credo.Context) error {
		return ctx.Response().JSON(http.StatusOK, benchPayload{
			Message: "hello",
			Count:   42,
		})
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/json", nil)

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_Middleware measures middleware chain overhead scaling.
func BenchmarkServeHTTP_Middleware(b *testing.B) {
	for _, n := range []int{0, 1, 5, 10} {
		b.Run(fmt.Sprintf("MW_%d", n), func(b *testing.B) {
			app := mustNewBench(b)

			mws := make([]credo.Middleware, n)
			for i := range n {
				mws[i] = benchMiddleware(fmt.Sprintf("X-Bench-%d", i))
			}
			if len(mws) > 0 {
				app.PreRouting(mws...)
			}

			app.GET("/", func(ctx *credo.Context) error {
				return ctx.Response().Text(http.StatusOK, "ok")
			})

			w := newNoopResponseWriter()
			r := httptest.NewRequest(http.MethodGet, "/", nil)

			b.ReportAllocs()
			for b.Loop() {
				clear(w.h)
				app.ServeHTTP(w, r)
			}
		})
	}
}

// BenchmarkServeHTTP_Parallel measures a request under concurrent load: the
// Context's allocation and the route context pool.
func BenchmarkServeHTTP_Parallel(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, "ok")
	})

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		w := newNoopResponseWriter()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		for pb.Next() {
			clear(w.h)
			app.ServeHTTP(w, r)
		}
	})
}

// BenchmarkServeHTTP_ParallelJSON measures concurrent load with JSON encoding
// under concurrent load.
func BenchmarkServeHTTP_ParallelJSON(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/json", func(ctx *credo.Context) error {
		return ctx.Response().JSON(http.StatusOK, benchPayload{
			Message: "hello",
			Count:   42,
		})
	})

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		w := newNoopResponseWriter()
		r := httptest.NewRequest(http.MethodGet, "/json", nil)
		for pb.Next() {
			clear(w.h)
			app.ServeHTTP(w, r)
		}
	})
}

// BenchmarkServeHTTP_NotFound measures the 404 path through
// the error handling pipeline + default ErrorResponse JSON encoding.
func BenchmarkServeHTTP_NotFound(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/exists", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, "ok")
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/notfound", nil)

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_RequestTracer measures the request tracer seam: none
// installed, a tracer that keeps the request's context and returns no end
// function, and one that derives a context and ends with the Exchange.
func BenchmarkServeHTTP_RequestTracer(b *testing.B) {
	type spanKey struct{}
	for _, tc := range []struct {
		name   string
		tracer credo.RequestTracer
	}{
		{"none", nil},
		{"noop", func(r *http.Request) (context.Context, func(*credo.Exchange)) { return r.Context(), nil }},
		{"span", func(r *http.Request) (context.Context, func(*credo.Exchange)) {
			return context.WithValue(r.Context(), spanKey{}, 1), func(ex *credo.Exchange) { _ = ex.Status() }
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			app := mustNewBench(b)
			if tc.tracer != nil {
				app.UseRequestTracer(tc.tracer)
			}
			app.GET("/users/{id}", func(ctx *credo.Context) error {
				return ctx.Response().Text(http.StatusOK, ctx.Request().RouteParam("id"))
			})
			w := newNoopResponseWriter()
			r := httptest.NewRequest(http.MethodGet, "/users/42", nil)
			b.ReportAllocs()
			for b.Loop() {
				clear(w.h)
				app.ServeHTTP(w, r)
			}
		})
	}
}

// BenchmarkServeHTTP_Text measures Text() response with io.WriteString
// optimization (avoids []byte conversion).
func BenchmarkServeHTTP_Text(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/text", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, "hello world benchmark")
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/text", nil)

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_HTML measures HTML() response with io.WriteString
// optimization (avoids []byte conversion).
func BenchmarkServeHTTP_HTML(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/html", func(ctx *credo.Context) error {
		return ctx.Response().HTML(http.StatusOK, "<h1>Hello</h1>")
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/html", nil)

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_QueryParam measures single QueryParam() call with
// cached query parameter parsing.
func BenchmarkServeHTTP_QueryParam(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/q", func(ctx *credo.Context) error {
		_ = ctx.Request().QueryParam("page")
		return ctx.Response().Text(http.StatusOK, "ok")
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/q?page=1&sort=name&order=asc", nil)
	benchExpect(b, app, r, http.StatusOK, "ok")

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_QueryParamMulti measures 3 QueryParam() calls on the
// same request, exercising the cached query parameter parsing (second and
// third calls reuse the parsed url.Values).
func BenchmarkServeHTTP_QueryParamMulti(b *testing.B) {
	app := mustNewBench(b)
	app.GET("/q", func(ctx *credo.Context) error {
		_ = ctx.Request().QueryParam("page")
		_ = ctx.Request().QueryParam("sort")
		_ = ctx.Request().QueryParam("order")
		return ctx.Response().Text(http.StatusOK, "ok")
	})

	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/q?page=1&sort=name&order=asc", nil)
	benchExpect(b, app, r, http.StatusOK, "ok")

	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}

// BenchmarkServeHTTP_AccessLog measures a request whose access record is
// written through the App's logger, a text handler that discards.
func BenchmarkServeHTTP_AccessLog(b *testing.B) {
	app := mustNewBench(b)
	app.UseAccessLog()
	app.GET("/users/{id}", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, ctx.Request().RouteParam("id"))
	})
	w := newNoopResponseWriter()
	r := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	b.ReportAllocs()
	for b.Loop() {
		clear(w.h)
		app.ServeHTTP(w, r)
	}
}
