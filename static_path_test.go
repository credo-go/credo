package credo_test

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/credo-go/credo"
)

// guardedTree registers a public static tree and guards a subtree and a file
// of it with routes of their own.
func guardedTree(cfg credo.StaticConfig) (fsys fstest.MapFS, register func(g *credo.Group)) {
	fsys = fstest.MapFS{
		"index.html":        {Data: []byte("shell")},
		"a.txt":             {Data: []byte("public")},
		"secret.txt":        {Data: []byte("SECRET")},
		"private/x.txt":     {Data: []byte("SECRET")},
		"private/page.html": {Data: []byte("SECRET")},
		"css/app.css":       {Data: []byte("body{}")},
	}
	deny := func(credo.Handler) credo.Handler {
		return func(*credo.Context) error { return credo.ErrForbidden }
	}
	return fsys, func(g *credo.Group) {
		g.Static("/files", fsys, cfg)
		g.GET("/files/private/{rest...}", nilHandler).Middleware(deny)
		g.GET("/files/secret.txt", nilHandler).Middleware(deny)
	}
}

func nilHandler(*credo.Context) error { return nil }

// The middleware that guards a route is judged by the path as received, so no
// other spelling of that path may reach the file through the public route.
func TestStatic_NoSecondSpelling(t *testing.T) {
	spellings := []struct {
		path string
		want int
	}{
		{"/files/private/x.txt", http.StatusForbidden},
		{"/files/secret.txt", http.StatusForbidden},
		{"/files//private/x.txt", http.StatusNotFound},
		{"/files/./private/x.txt", http.StatusNotFound},
		{"/files/%2E/private/x.txt", http.StatusNotFound},
		{"/files/private%2Fx.txt", http.StatusNotFound},
		{"/files/private%2fx.txt", http.StatusNotFound},
		{"/files/%2Fprivate/x.txt", http.StatusNotFound},
		{"/files//private%2Fpage", http.StatusNotFound},
		{"/files//private/page", http.StatusNotFound},
		{"/files/./private/page", http.StatusNotFound},
		{"/files//private", http.StatusNotFound},
		{"/files//private/", http.StatusNotFound},
		{"/files/secret.txt/", http.StatusNotFound},
		{"/files/secret.txt%2F", http.StatusNotFound},
		{"/files/css/../private/x.txt", http.StatusBadRequest},
		{"/files//", http.StatusNotFound},
		{"/files/.", http.StatusNotFound},
	}
	for name, cfg := range map[string]credo.StaticConfig{
		"plain": {}, "browse": {Browse: true}, "spa": {SPA: true}, "spa+browse": {SPA: true, Browse: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, register := guardedTree(cfg)
			app := mustNew(t)
			register(app.Group("/"))
			register(app.Group("/g"))
			child := mustNew(t)
			register(child.Group("/"))
			app.Mount("/m", child)
			root := mustNew(t)
			root.Mount("/", child)

			for _, tt := range spellings {
				for _, target := range []struct {
					app    *credo.App
					prefix string
				}{{app, ""}, {app, "/g"}, {app, "/m"}, {root, ""}} {
					for _, method := range []string{http.MethodGet, http.MethodHead} {
						w := serve(t, target.app, method, target.prefix+tt.path)
						if w.Code != tt.want {
							t.Errorf("%s %s%s = %d, want %d", method, target.prefix, tt.path, w.Code, tt.want)
						}
						if strings.Contains(w.Body.String(), "SECRET") {
							t.Errorf("%s %s%s serves the guarded file", method, target.prefix, tt.path)
						}
					}
				}
			}
			for _, path := range []string{"/files/a.txt", "/files", "/files/", "/files/css/app.css"} {
				if w := serve(t, app, http.MethodGet, path); w.Code != http.StatusOK {
					t.Errorf("GET %s = %d, want 200", path, w.Code)
				}
			}
		})
	}
}

// A directory is served with and without its trailing slash.
func TestStatic_DirectoryTrailingSlash(t *testing.T) {
	app := mustNew(t)
	app.Static("/files", fstest.MapFS{
		"docs/index.html": {Data: []byte("docs")},
		"list/a.txt":      {Data: []byte("a")},
	}, credo.StaticConfig{Browse: true})
	for path, want := range map[string]string{
		"/files/docs": "docs", "/files/docs/": "docs", "/files/list": "a.txt", "/files/list/": "a.txt",
	} {
		w := serve(t, app, http.MethodGet, path)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s = %d %q, want 200 with %q", path, w.Code, w.Body.String(), want)
		}
	}
}
