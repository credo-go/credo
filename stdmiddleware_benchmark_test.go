package credo_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/credo-go/credo"
)

// BenchmarkWrapStdMiddleware prices the adapter around middleware that passes
// the request on as it is, and around one that replaces its context.
func BenchmarkWrapStdMiddleware(b *testing.B) {
	type spanKey struct{}
	pass := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r) })
	}
	span := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), spanKey{}, "span")))
		})
	}
	for _, bm := range []struct {
		name  string
		chain []credo.StdMiddleware
	}{
		{"Pass", []credo.StdMiddleware{pass}},
		{"Pass3", []credo.StdMiddleware{pass, pass, pass}},
		{"Span", []credo.StdMiddleware{span}},
	} {
		b.Run(bm.name, func(b *testing.B) {
			app := mustNewBench(b)
			rt := app.GET("/x", func(c *credo.Context) error {
				return c.Response().NoContent(http.StatusNoContent)
			})
			for _, m := range bm.chain {
				rt.Middleware(credo.WrapStdMiddleware(m))
			}
			r := httptest.NewRequest(http.MethodGet, "/x", nil)
			r = r.WithContext(credo.ManagedRequestContext(r.Context(), app))
			benchExpect(b, app, r, http.StatusNoContent, "")
			w := newNoopResponseWriter()
			b.ReportAllocs()
			for b.Loop() {
				clear(w.h)
				app.ServeHTTP(w, r)
			}
		})
	}
}
