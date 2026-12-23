package credo_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
	"github.com/credo-go/credo/testutil"
)

// A request target without a path ("GET http://host") names the root.
func TestDispatch_TargetWithoutAPathIsTheRoot(t *testing.T) {
	text := func(s string) credo.Handler {
		return func(c *credo.Context) error { return c.Response().Text(http.StatusOK, s) }
	}
	tests := []struct {
		name string
		wire func(*credo.App)
		code int
		body string
	}{
		{"no route", func(app *credo.App) { app.GET("/x", text("x")) }, http.StatusNotFound, ""},
		{"root route", func(app *credo.App) { app.GET("/", text("root")) }, http.StatusOK, "root"},
		{"catch-all", func(app *credo.App) { app.GET("/{p...}", text("all")) }, http.StatusOK, "all"},
		{"mount", func(app *credo.App) {
			app.Mount("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.URL.Path)) }))
		}, http.StatusOK, "/"},
		{"static", func(app *credo.App) {
			app.Static("/", fstest.MapFS{"index.html": {Data: []byte("index")}})
		}, http.StatusOK, "index"},
		{"rewrite", func(app *credo.App) {
			app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{{From: "/", To: "/home"}}}))
			app.GET("/home", text("home"))
		}, http.StatusOK, "home"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := testutil.NewApp(t)
			tt.wire(app)
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "http://example.com", nil)
			if r.URL.Path != "" {
				t.Fatalf("the request has the path %q", r.URL.Path)
			}
			app.ServeHTTP(rec, r)
			if rec.Code != tt.code || tt.body != "" && rec.Body.String() != tt.body {
				t.Errorf("answer = %d %q, want %d %q", rec.Code, rec.Body, tt.code, tt.body)
			}
		})
	}
}

func TestBuildURI_RefusesDotSegments(t *testing.T) {
	tests := []struct {
		pattern string
		values  []string
		want    string // "" for an error
	}{
		{"/wiki/{path...}", []string{"../account/delete"}, ""},
		{"/wiki/{path...}", []string{"a/./b"}, ""},
		{"/wiki/{path...}", []string{"a/.."}, ""},
		{"/u/{id}", []string{".."}, ""},
		{"/u/{id}/edit", []string{"."}, ""},
		{"/u/{id}.", []string{"%"}, "/u/%25."},
		{"/u/.{id}", []string{"."}, ""},
		{"/u/{id}", []string{"..."}, "/u/..."},
		{"/wiki/{path...}", []string{"a..b/.c"}, "/wiki/a..b/.c"},
	}
	for _, tt := range tests {
		app := testutil.NewApp(t)
		app.GET(tt.pattern, func(*credo.Context) error { return nil }).Name("r")
		route, _ := app.GetRoute("r")
		for name, build := range map[string]func(...string) (string, error){"BuildURI": route.BuildURI, "BuildURL": route.BuildURL} {
			got, err := build(tt.values...)
			if got != tt.want || (err == nil) != (tt.want != "") {
				t.Errorf("%s(%q, %q) = %q, %v", name, tt.pattern, tt.values, got, err)
			}
		}
	}
}
