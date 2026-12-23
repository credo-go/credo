package credo_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/credo-go/credo"
)

// A mount hands its child the path the parent's middleware judged, empty
// segments included, at every kind of prefix.
func TestMount_KeepsEmptySegments(t *testing.T) {
	tests := []struct {
		prefix, path, want string
	}{
		{"/", "/admin/x", "/admin/x"},
		{"/", "//admin/x", "//admin/x"},
		{"/", "///admin", "///admin"},
		{"/", "/admin//x", "/admin//x"},
		{"/", "/admin/x//", "/admin/x//"},
		{"/", "//a%2Fb", "//a%2Fb"},
		{"/", "/", "/"},
		{"/sub", "/sub//admin/x", "//admin/x"},
		{"/sub", "/sub/admin//x/", "/admin//x/"},
		{"/t/{id}", "/t/7//admin/x", "//admin/x"},
		{"/t/{id}", "/t/7/admin//x/", "/admin//x/"},
	}
	for _, tt := range tests {
		t.Run(tt.prefix+" "+tt.path, func(t *testing.T) {
			serve := func(child http.Handler) *httptest.ResponseRecorder {
				app := mustNew(t)
				app.Mount(tt.prefix, child)
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://example.com"+tt.path, nil))
				return rec
			}

			std := serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(r.URL.EscapedPath()))
			}))
			if got := std.Body.String(); got != tt.want {
				t.Errorf("stdlib child saw %q, want %q", got, tt.want)
			}

			sub := mustNew(t)
			guarded := func(c *credo.Context) error { return c.Response().Text(http.StatusOK, "served") }
			sub.GET("/admin/x", guarded)
			if rec := serve(sub); (rec.Code == http.StatusOK) != (tt.want == "/admin/x") {
				t.Errorf("Credo child answered %d for %q; it serves /admin/x alone", rec.Code, tt.want)
			}
		})
	}
}
