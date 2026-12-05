package credo_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// showParam answers with the named route parameter.
func showParam(name string) credo.Handler {
	return func(c *credo.Context) error {
		return c.Response().Text(http.StatusOK, name+"="+c.Request().RouteParam(name))
	}
}

// serveTail serves a GET request through app and returns the status and body.
func serveTail(app *credo.App, path string) (int, string) {
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

// TestRouting_ParameterTailConflictPanics: a parameter at one path level ends
// at one delimiter in every route. A route whose parameter ends at another —
// the end of the segment beside '.', or '.' beside '-' — panics at
// registration in either order, naming both routes and the remedy, for a
// parameter and for a regexp-constrained one alike. The tree shared one node
// and ended the value at the first route's delimiter, so /files/a.json reached
// /files/{name} as "a.json", or /files/v1.2 answered 404 beside
// /files/{name}.json. The route registered first keeps routing.
func TestRouting_ParameterTailConflictPanics(t *testing.T) {
	const remedy = "a parameter at one path level ends at the same delimiter in every route: register one route " +
		"whose parameter takes the whole segment, or put a static segment before one route's parameter"
	const segmentEnd = "the end of the segment"
	tests := []struct {
		name            string
		first, second   string
		firstAt, nextAt string
		param           string
		path, want      string
	}{
		{"parameter then suffix", "/files/{name}", "/files/{name}.json", segmentEnd, "'.'",
			"name", "/files/v1.2", "name=v1.2"},
		{"suffix then parameter", "/files/{name}.json", "/files/{name}", "'.'", segmentEnd,
			"name", "/files/a.json", "name=a"},
		{"two suffixes", "/files/{name}.json", "/files/{name}-x", "'.'", "'-'",
			"name", "/files/a.json", "name=a"},
		{"segment beside suffix", "/users/{id}/posts", "/users/{id}.json", segmentEnd, "'.'",
			"id", "/users/v1.2/posts", "id=v1.2"},
		{"regexp then suffix", "/r/{name:[a-z0-9.]+}", "/r/{name:[a-z0-9.]+}.json", segmentEnd, "'.'",
			"name", "/r/v1.2", "name=v1.2"},
		{"suffix then regexp", "/r/{name:[a-z0-9.]+}.json", "/r/{name:[a-z0-9.]+}", "'.'", segmentEnd,
			"name", "/r/a.json", "name=a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			app.GET(tt.first, showParam(tt.param))
			want := `credo: radix: route "` + tt.second + `" ends the parameter at ` + tt.nextAt +
				`, where route "` + tt.first + `" ends it at ` + tt.firstAt + "; " + remedy
			expectPanicContaining(t, want, func() { app.GET(tt.second, showParam(tt.param)) })
			if code, body := serveTail(app, tt.path); code != http.StatusOK || body != tt.want {
				t.Errorf("GET %s = %d %q, want 200 %q", tt.path, code, body, tt.want)
			}
		})
	}
}

// TestRouting_ParameterTailsOfOneClassShareTheirNode: a parameter that ends
// at the end of its segment and one followed by '/' end at the same place, so
// such routes register in either order and each routes its own requests, for
// a parameter and for a regexp-constrained one; so do two routes whose
// parameter ends at the same byte.
func TestRouting_ParameterTailsOfOneClassShareTheirNode(t *testing.T) {
	tests := []struct {
		name  string
		pairs [2]string
		param string
		reqs  map[string]string
	}{
		{"parameter and slash", [2]string{"/users/{id}", "/users/{id}/posts"}, "id",
			map[string]string{"/users/v1.2": "id=v1.2", "/users/v1.2/posts": "id=v1.2"}},
		{"regexp and slash", [2]string{"/items/{id:[0-9]+}", "/items/{id:[0-9]+}/orders"}, "id",
			map[string]string{"/items/42": "id=42", "/items/42/orders": "id=42"}},
		{"one suffix twice", [2]string{"/files/{name}.json", "/files/{name}.json/meta"}, "name",
			map[string]string{"/files/a.json": "name=a", "/files/a.json/meta": "name=a"}},
	}
	for _, tt := range tests {
		for _, order := range [][2]int{{0, 1}, {1, 0}} {
			t.Run(tt.name+"/"+tt.pairs[order[0]], func(t *testing.T) {
				app := mustNew(t)
				app.GET(tt.pairs[order[0]], showParam(tt.param))
				app.GET(tt.pairs[order[1]], showParam(tt.param))
				for path, want := range tt.reqs {
					if code, body := serveTail(app, path); code != http.StatusOK || body != want {
						t.Errorf("GET %s = %d %q, want 200 %q", path, code, body, want)
					}
				}
			})
		}
	}
}

// TestRouting_MountOverEscapedRoutePanicsBeforeRegistering: the mount's
// preflight finds a route registered at its prefix in the canonical form the
// tree stores, so Mount("/a%b") beside GET /a%b panics before it registers
// anything. The preflight looked the raw prefix up, found nothing, and the
// panic came from the second registration batch, after the first had made
// the mount's catch-all routes live.
func TestRouting_MountOverEscapedRoutePanicsBeforeRegistering(t *testing.T) {
	app := mustNew(t)
	app.GET("/a%b", func(c *credo.Context) error { return c.Response().Text(http.StatusOK, "route") })
	child := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("child")) })
	msg := mustPanicMessage(t, func() { app.Mount("/a%b", child) })
	if !strings.Contains(msg, "/a%b") {
		t.Errorf("panic = %q, want the duplicate route named", msg)
	}
	if code, body := serveTail(app, "/a%25b/x"); code != http.StatusNotFound {
		t.Errorf("GET /a%%25b/x = %d %q, want 404: no mount route is registered", code, body)
	}
	if code, body := serveTail(app, "/a%25b"); code != http.StatusOK || body != "route" {
		t.Errorf("GET /a%%25b = %d %q, want 200 \"route\"", code, body)
	}
	for _, r := range app.Routes() {
		if r.Kind == credo.RouteKindMount {
			t.Errorf("Routes() holds the mount %s after its panic", r.Pattern)
		}
	}
}
