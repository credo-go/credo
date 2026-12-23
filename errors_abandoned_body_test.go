package credo_test

import (
	"net/http"
	"testing"

	"github.com/credo-go/credo"
)

// The headers of the body a handler gave up do not describe the error body;
// the ones that state a policy or a challenge stay.
func TestError_AbandonedBodyHeaders(t *testing.T) {
	abandoned := []string{"Content-Length", "Content-Encoding", "Content-Disposition", "Content-Language",
		"Content-Location", "Content-Range", "ETag", "Last-Modified"}
	const ownType = "application/vnd.example+json"
	for _, tt := range []struct {
		name     string
		renderer credo.ErrorRenderer
		want     string
	}{
		{"default envelope", nil, "application/json; charset=utf-8"},
		{"custom renderer", func(_ *credo.Context, i *credo.ErrorInfo) any { return i.Details }, "application/json; charset=utf-8"},
		{"renderer that returns nil", func(*credo.Context, *credo.ErrorInfo) any { return nil }, "application/json; charset=utf-8"},
		{"RFC 9457", credo.RFC9457ErrorRenderer(), "application/problem+json"},
		{"renderer with its own type", func(c *credo.Context, _ *credo.ErrorInfo) any {
			c.Response().Header().Set("Content-Type", ownType)
			return map[string]string{"a": "b"}
		}, ownType},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			if tt.renderer != nil {
				app.UseErrorRenderer(tt.renderer)
			}
			app.GET("/x", func(c *credo.Context) error {
				h := c.Response().Header()
				h.Set("Content-Type", "text/html; charset=utf-8")
				for _, name := range abandoned {
					h.Set(name, "1")
				}
				h.Set("Cache-Control", "no-store")
				h.Set("Retry-After", "3")
				return credo.NewHTTPError(http.StatusConflict).WithDetails(map[string]any{"name": "<script>"})
			})
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := serve(t, app, method, "/x")
				if got := w.Header().Get("Content-Type"); method == http.MethodGet && got != tt.want || got == "text/html; charset=utf-8" {
					t.Errorf("%s: Content-Type = %q, want %q", method, got, tt.want)
				}
				for _, name := range abandoned {
					if got := w.Header().Get(name); got != "" {
						t.Errorf("%s: %s = %q, want none", method, name, got)
					}
				}
				if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Retry-After") != "3" {
					t.Errorf("%s: a policy header is gone: %v", method, w.Header())
				}
			}
		})
	}
}
