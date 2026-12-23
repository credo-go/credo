package credo_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/credo-go/credo"
)

// Windows opens "private." and "private " as "private". CI runs on Linux, so
// this test runs by hand.
func TestStatic_NoSecondSpelling_Windows(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "private"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private", "x.txt"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	rooted, closer, err := credo.DirFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })

	app := mustNew(t)
	app.Static("/root", rooted)
	sr := app.Static("/dir", os.DirFS(dir))
	for _, prefix := range []string{"/root", "/dir"} {
		if w := serve(t, app, http.MethodGet, prefix+"/private/x.txt"); w.Code != http.StatusOK {
			t.Fatalf("GET %s/private/x.txt = %d, want 200", prefix, w.Code)
		}
		for _, path := range []string{
			"/private./x.txt", "/private%20/x.txt", "/private.%20./x.txt", "/private/x.txt.", "/private/x.txt%20",
			"/private/x.txt::$DATA", "/private::$INDEX_ALLOCATION/x.txt",
		} {
			if w := serve(t, app, http.MethodGet, prefix+path); w.Code != http.StatusNotFound {
				t.Errorf("GET %s%s = %d %q, want 404", prefix, path, w.Code, w.Body.String())
			}
		}
	}

	const want = `credo: StaticRoute.BuildURI("private./x.txt"): the segment "private." ends in a dot or a space, which Windows drops; static serving refuses it`
	if _, err := sr.BuildURI("private./x.txt"); err == nil || err.Error() != want {
		t.Errorf("BuildURI error = %v, want %q", err, want)
	}
}
