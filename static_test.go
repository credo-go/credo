package credo_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

// testFS creates a minimal in-memory filesystem for static serving tests.
func testFS() fs.FS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<html>index</html>")},
		"app.js":               {Data: []byte("console.log('hello')")},
		"css/style.css":        {Data: []byte("body{}")},
		"images/logo.png":      {Data: []byte("PNG-DATA")},
		"sub/index.html":       {Data: []byte("<html>sub index</html>")},
		"sub/page.html":        {Data: []byte("<html>sub page</html>")},
		"robots.txt":           {Data: []byte("User-agent: *")},
		"downloads/report.pdf": {Data: []byte("PDF-DATA")},
	}
}

func serve(t *testing.T, app *credo.App, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, nil)
	app.ServeHTTP(w, r)
	return w
}

// --- Static: basic file serving ---

func TestStatic_ServesFile(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "console.log('hello')" {
		t.Errorf("body = %q, want %q", got, "console.log('hello')")
	}
}

func TestStatic_ServesNestedFile(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static/css/style.css")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "body{}" {
		t.Errorf("body = %q, want %q", got, "body{}")
	}
}

func TestStatic_ServesIndexForPrefix(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "index") {
		t.Errorf("body = %q, want to contain 'index'", got)
	}
}

func TestStatic_ServesIndexForTrailingSlash(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	// "/static/" is the catch-all with an empty rest: the index is served
	// directly, not through a redirect to "/static".
	w := serve(t, app, "GET", "/static/")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<html>index</html>") {
		t.Fatalf("GET /static/ = %d %q, want 200 with the index", w.Code, w.Body.String())
	}
}

func TestStatic_ServesSubdirectoryIndex(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static/sub/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "sub index") {
		t.Errorf("body = %q, want to contain 'sub index'", got)
	}
}

func TestStatic_NotFound(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static/nonexistent.txt")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

func TestStatic_HeadRequest(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "HEAD", "/static/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if w.Body.Len() != 0 {
		t.Errorf("HEAD body should be empty, got %d bytes", w.Body.Len())
	}
}

// --- Static: nosniff header ---

func TestStatic_NosniffHeader(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static/app.js")
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}
}

// --- Static: SPA mode ---

func TestStatic_SPA_NavigationFallback(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/dashboard")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (SPA fallback)", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "index") {
		t.Errorf("body = %q, want SPA index", got)
	}
}

func TestStatic_SPA_DeepNavigation(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/users/123/profile")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (SPA fallback)", w.Code)
	}
}

func TestStatic_SPA_AssetNotFound(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/nonexistent.js")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (missing asset)", w.Code)
	}
}

func TestStatic_SPA_CSSNotFound(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/missing.css")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (missing CSS)", w.Code)
	}
}

func TestStatic_SPA_EncodedAssetDotNotFallback(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/missing%2Ejs")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (encoded asset path)", w.Code)
	}
}

func TestStatic_SPA_ExistingFileServed(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "console.log('hello')" {
		t.Errorf("body = %q, want actual file", got)
	}
}

func TestStatic_SPA_POSTNotFallback(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{SPA: true})

	// POST to a path under the static prefix matches the catch-all
	// route pattern but finds no POST handler — the router must return
	// 405 Method Not Allowed, not 404 and not the SPA shell.
	w := serve(t, app, "POST", "/api/data")
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405 (Method Not Allowed)", w.Code)
	}
	if allow := w.Header().Get("Allow"); allow == "" {
		t.Error("Allow header missing on 405 response")
	}
}

// Static registers two routes, the prefix itself and the catch-all under it,
// and the pair answers as one route. A request with a method neither serves
// gets the router's 405 on the prefix as it does on a path under it, with the
// same Allow header, and SPA mode does not turn it into the index.
func TestStatic_OtherMethodOnPrefix_Is405(t *testing.T) {
	tests := []struct {
		name     string
		register func(app *credo.App, cfg credo.StaticConfig)
		prefix   string // the path of the exact-prefix route
		under    string // a path the catch-all route matches
	}{
		{
			name:     "app",
			register: func(app *credo.App, cfg credo.StaticConfig) { app.Static("/static", testFS(), cfg) },
			prefix:   "/static",
			under:    "/static/app.js",
		},
		{
			name:     "app root prefix",
			register: func(app *credo.App, cfg credo.StaticConfig) { app.Static("/", testFS(), cfg) },
			prefix:   "/",
			under:    "/app.js",
		},
		{
			name: "group",
			register: func(app *credo.App, cfg credo.StaticConfig) {
				app.Group("/assets").Static("/files", testFS(), cfg)
			},
			prefix: "/assets/files",
			under:  "/assets/files/app.js",
		},
		{
			name: "group prefix",
			register: func(app *credo.App, cfg credo.StaticConfig) {
				app.Group("/assets").Static("/", testFS(), cfg)
			},
			prefix: "/assets",
			under:  "/assets/app.js",
		},
	}
	modes := []struct {
		name string
		cfg  credo.StaticConfig
	}{
		{"plain", credo.StaticConfig{}},
		{"spa", credo.StaticConfig{SPA: true}},
	}
	const wantAllow = "GET, HEAD"

	for _, tt := range tests {
		for _, mode := range modes {
			t.Run(tt.name+"/"+mode.name, func(t *testing.T) {
				app := mustNew(t)
				tt.register(app, mode.cfg)

				// The prefix serves the index to GET, so the 405 below is the
				// router's answer for the method and not a missing route.
				if w := serve(t, app, "GET", tt.prefix); w.Code != http.StatusOK {
					t.Fatalf("GET %s = %d, want 200", tt.prefix, w.Code)
				}

				for _, method := range []string{"POST", "PUT", "DELETE"} {
					for _, path := range []string{tt.prefix, tt.under} {
						w := serve(t, app, method, path)
						if w.Code != http.StatusMethodNotAllowed {
							t.Errorf("%s %s = %d, want 405", method, path, w.Code)
						}
						if got := w.Header().Get("Allow"); got != wantAllow {
							t.Errorf("%s %s: Allow = %q, want %q", method, path, got, wantAllow)
						}
						if strings.Contains(w.Body.String(), "<html>") {
							t.Errorf("%s %s served a file: %q", method, path, w.Body.String())
						}
					}
				}
			})
		}
	}
}

// --- Static: Browse mode ---

func TestStatic_Browse_DirectoryListing(t *testing.T) {
	// Use a directory WITHOUT index.html so Browse listing is triggered.
	fsys := fstest.MapFS{
		"docs/readme.txt":  {Data: []byte("readme")},
		"docs/changes.txt": {Data: []byte("changes")},
	}
	app := mustNew(t)
	app.Static("/files", fsys, credo.StaticConfig{Browse: true})

	w := serve(t, app, "GET", "/files/docs/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "readme.txt") {
		t.Errorf("listing should contain 'readme.txt', got: %s", body)
	}
	if !strings.Contains(body, "changes.txt") {
		t.Errorf("listing should contain 'changes.txt', got: %s", body)
	}
}

func TestStatic_Browse_AppliesHeaders(t *testing.T) {
	fsys := fstest.MapFS{
		"docs/readme.txt": {Data: []byte("readme")},
	}
	app := mustNew(t)
	app.Static("/files", fsys, credo.StaticConfig{
		Browse:       true,
		Download:     true,
		CacheControl: credo.StaticCacheMaxAge(time.Hour),
	})

	w := serve(t, app, "GET", "/files/docs/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q, want %q", got, "public, max-age=3600")
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", cd)
	}
	if !strings.Contains(cd, "docs.html") {
		t.Errorf("Content-Disposition = %q, want docs.html filename", cd)
	}
}

func TestStatic_Browse_NoListingByDefault(t *testing.T) {
	app := mustNew(t)
	fsys := fstest.MapFS{
		"dir/file.txt": {Data: []byte("hello")},
	}
	app.Static("/files", fsys)

	// Requesting a directory without index and without Browse → 404
	w := serve(t, app, "GET", "/files/dir/")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (Browse disabled)", w.Code)
	}
}

// --- Static: Download mode ---

func TestStatic_Download_ContentDisposition(t *testing.T) {
	app := mustNew(t)
	app.Static("/dl", testFS(), credo.StaticConfig{Download: true})

	w := serve(t, app, "GET", "/dl/robots.txt")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", cd)
	}
	if !strings.Contains(cd, "robots.txt") {
		t.Errorf("Content-Disposition = %q, want filename", cd)
	}
}

func TestStatic_Download_ContentDispositionEncoding(t *testing.T) {
	tests := []struct {
		name     string
		fileName string
		wantCD   string
	}{
		{
			name:     "quote cannot break out of the parameter",
			fileName: `eviL".txt`,
			wantCD:   `attachment; filename="eviL\".txt"`,
		},
		{
			name:     "non-ASCII uses RFC 2231 filename*",
			fileName: "rapor ğü.pdf",
			wantCD:   `attachment; filename*=utf-8''rapor%20%C4%9F%C3%BC.pdf`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			fsys := fstest.MapFS{
				tt.fileName: {Data: []byte("data")},
			}
			app.Static("/dl", fsys, credo.StaticConfig{Download: true})

			w := serve(t, app, "GET", "/dl/"+url.PathEscape(tt.fileName))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			if cd := w.Header().Get("Content-Disposition"); cd != tt.wantCD {
				t.Errorf("Content-Disposition = %q, want %q", cd, tt.wantCD)
			}
		})
	}
}

// --- Static: CacheControl hook & presets ---

func TestStatic_CacheMaxAgePreset_SetsHeader(t *testing.T) {
	app := mustNew(t)
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: credo.StaticCacheMaxAge(24 * time.Hour),
	})

	w := serve(t, app, "GET", "/assets/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	cc := w.Header().Get("Cache-Control")
	if cc != "public, max-age=86400" {
		t.Errorf("Cache-Control = %q, want %q", cc, "public, max-age=86400")
	}
}

func TestStatic_NilCacheControl_NoHeader(t *testing.T) {
	app := mustNew(t)
	app.Static("/assets", testFS())

	w := serve(t, app, "GET", "/assets/app.js")
	if cc := w.Header().Get("Cache-Control"); cc != "" {
		t.Errorf("Cache-Control = %q, want empty (no CacheControl hook)", cc)
	}
}

func TestStatic_CacheMaxAgePreset_ZeroNoHeader(t *testing.T) {
	app := mustNew(t)
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: credo.StaticCacheMaxAge(0),
	})

	w := serve(t, app, "GET", "/assets/app.js")
	if cc := w.Header().Get("Cache-Control"); cc != "" {
		t.Errorf("Cache-Control = %q, want empty (maxAge 0 floors to no header)", cc)
	}
}

func TestStatic_CacheMaxAgePreset_SubSecondFloor(t *testing.T) {
	app := mustNew(t)
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: credo.StaticCacheMaxAge(1500 * time.Millisecond),
	})

	w := serve(t, app, "GET", "/assets/app.js")
	cc := w.Header().Get("Cache-Control")
	if cc != "public, max-age=1" {
		t.Errorf("Cache-Control = %q, want %q", cc, "public, max-age=1")
	}
}

func TestStatic_ImmutableAssetsPreset_SetsHeaderForAssets(t *testing.T) {
	app := mustNew(t)
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: credo.StaticCacheImmutableAssets(365 * 24 * time.Hour),
	})

	w := serve(t, app, "GET", "/assets/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	cc := w.Header().Get("Cache-Control")
	want := "public, max-age=31536000, immutable"
	if cc != want {
		t.Errorf("Cache-Control = %q, want %q", cc, want)
	}
}

func TestStatic_ImmutableAssetsPreset_NoCacheForHTMLResponses(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS(), credo.StaticConfig{
		SPA:          true,
		CacheControl: credo.StaticCacheImmutableAssets(365 * 24 * time.Hour),
	})

	w := serve(t, app, "GET", "/dashboard")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache, must-revalidate" {
		t.Errorf("Cache-Control for SPA HTML = %q, want no-cache", cc)
	}

	w = serve(t, app, "GET", "/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("asset status = %d, want 200", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("asset Cache-Control = %q, want immutable", cc)
	}
}

func TestStatic_ImmutableAssetsPreset_NoCacheForPrerenderedHTML(t *testing.T) {
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{
		SPA:          true,
		CacheControl: credo.StaticCacheImmutableAssets(365 * 24 * time.Hour),
	})

	w := serve(t, app, "GET", "/admin/users")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache, must-revalidate" {
		t.Errorf("Cache-Control for prerendered HTML = %q, want no-cache", cc)
	}
}

func TestStatic_ImmutableAssetsPreset_NoCacheForDirectoryListing(t *testing.T) {
	app := mustNew(t)
	app.Static("/files", testFS(), credo.StaticConfig{
		Browse:       true,
		CacheControl: credo.StaticCacheImmutableAssets(time.Hour),
	})

	w := serve(t, app, "GET", "/files/css")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache, must-revalidate" {
		t.Errorf("Cache-Control for listing = %q, want no-cache", cc)
	}
}

func TestStatic_CacheControlHook_ReceivesResolvedContext(t *testing.T) {
	app := mustNew(t)
	fsys := fstest.MapFS{
		"index.html":                {Data: []byte("<html>spa</html>")},
		"_app/immutable/app.abc.js": {Data: []byte("console.log('hashed')")},
		"version.json":              {Data: []byte(`{"version":"1"}`)},
	}
	var seen []credo.StaticCacheContext
	app.Static("/", fsys, credo.StaticConfig{
		SPA: true,
		CacheControl: func(c credo.StaticCacheContext) string {
			seen = append(seen, c)
			if !c.IsHTML && strings.HasPrefix(c.FilePath, "_app/immutable/") {
				return "public, max-age=31536000, immutable"
			}
			return "no-cache, must-revalidate"
		},
	})

	w := serve(t, app, "GET", "/_app/immutable/app.abc.js")
	if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("hashed asset Cache-Control = %q, want immutable", cc)
	}

	w = serve(t, app, "GET", "/version.json")
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache, must-revalidate" {
		t.Errorf("version Cache-Control = %q, want no-cache", cc)
	}

	w = serve(t, app, "GET", "/dashboard")
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache, must-revalidate" {
		t.Errorf("SPA HTML Cache-Control = %q, want no-cache", cc)
	}

	if len(seen) != 3 {
		t.Fatalf("hook calls = %d, want 3 (every successful response)", len(seen))
	}
	if got := seen[0].RequestPath; got != "/_app/immutable/app.abc.js" {
		t.Errorf("first RequestPath = %q, want hashed request path", got)
	}
	if got := seen[0].FilePath; got != "_app/immutable/app.abc.js" {
		t.Errorf("first FilePath = %q, want resolved hashed file", got)
	}
	if got := seen[0].FileName; got != "app.abc.js" {
		t.Errorf("first FileName = %q, want app.abc.js", got)
	}
	if seen[0].IsHTML || seen[1].IsHTML {
		t.Errorf("asset contexts must not be flagged HTML, got %+v", seen[:2])
	}
	if !seen[2].IsHTML {
		t.Errorf("SPA fallback context must be flagged HTML, got %+v", seen[2])
	}
}

func TestStatic_CacheControlHook_NotCalledForErrorStatus(t *testing.T) {
	app := mustNew(t)
	calls := 0
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: func(credo.StaticCacheContext) string {
			calls++
			return "public, max-age=3600"
		},
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/assets/app.js", nil)
	r.Header.Set("Range", "bytes=999-1000")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusRequestedRangeNotSatisfiable)
	}
	if calls != 0 {
		t.Errorf("hook calls = %d, want 0 for error status", calls)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "" {
		t.Errorf("Cache-Control = %q, want empty", cc)
	}
}

func TestStatic_CacheControlHook_CalledForPartialContent(t *testing.T) {
	app := mustNew(t)
	calls := 0
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: func(c credo.StaticCacheContext) string {
			calls++
			if c.FilePath == "app.js" {
				return "public, max-age=3600, immutable"
			}
			return ""
		},
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/assets/app.js", nil)
	r.Header.Set("Range", "bytes=0-6")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusPartialContent)
	}
	if calls != 1 {
		t.Errorf("hook calls = %d, want 1", calls)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=3600, immutable" {
		t.Errorf("Cache-Control = %q, want immutable", cc)
	}
}

func TestStatic_CacheControlHook_VerbatimValueAndEmptySkip(t *testing.T) {
	app := mustNew(t)
	fsys := fstest.MapFS{
		"index.html":   {Data: []byte("<html>spa</html>")},
		"version.json": {Data: []byte(`{"version":"1"}`)},
	}
	app.Static("/", fsys, credo.StaticConfig{
		SPA: true,
		CacheControl: func(c credo.StaticCacheContext) string {
			if c.IsHTML {
				return "private, no-cache"
			}
			return "" // explicit skip: no header for non-HTML
		},
	})

	w := serve(t, app, "GET", "/dashboard")
	if cc := w.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("HTML Cache-Control = %q, want verbatim hook value", cc)
	}

	w = serve(t, app, "GET", "/version.json")
	if cc := w.Header().Get("Cache-Control"); cc != "" {
		t.Errorf("Cache-Control = %q, want empty (hook returned \"\")", cc)
	}
}

func TestStatic_CacheControl_NotFoundNoHeader(t *testing.T) {
	app := mustNew(t)
	app.Static("/assets", testFS(), credo.StaticConfig{
		CacheControl: credo.StaticCacheImmutableAssets(time.Hour),
	})

	w := serve(t, app, "GET", "/assets/missing.js")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "" {
		t.Errorf("Cache-Control = %q, want empty", cc)
	}
}

// --- Static: Custom Index ---

func TestStatic_CustomIndex(t *testing.T) {
	fsys := fstest.MapFS{
		"home.html": {Data: []byte("<html>custom home</html>")},
	}
	app := mustNew(t)
	app.Static("/site", fsys, credo.StaticConfig{Index: "home.html"})

	w := serve(t, app, "GET", "/site")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "custom home") {
		t.Errorf("body = %q, want custom index", got)
	}
}

// --- Static: path traversal security ---

func TestStatic_PathTraversal_DotDot(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := serve(t, app, "GET", "/static/../../../etc/passwd")
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestStatic_PathTraversal_Backslash(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := httptest.NewRecorder()
	// Manually craft a request with backslash in path.
	r := httptest.NewRequest("GET", "/static/..%5C..%5Cetc%5Cpasswd", nil)
	app.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestStatic_PathTraversal_NullByte(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", testFS())

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/static/app.js%00.html", nil)
	app.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

// --- Static: the captured path is decoded once, by the router ---

func TestStatic_DecodesCapturedPathOnce(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", fstest.MapFS{
		"100%.txt":     {Data: []byte("percent")},
		"a%2Fb.txt":    {Data: []byte("literal")},
		"a/b.txt":      {Data: []byte("nested")},
		"sub/file.txt": {Data: []byte("sub")},
	})

	tests := []struct {
		path     string
		wantCode int
		wantBody string
	}{
		{"/static/100%25.txt", http.StatusOK, "percent"},
		// Two files, different content: the body shows which one was chosen.
		{"/static/a%252Fb.txt", http.StatusOK, "literal"},
		// An encoded slash is data inside a segment, and no file name holds one.
		{"/static/a%2Fb.txt", http.StatusNotFound, ""},
		{"/static/a/b.txt", http.StatusOK, "nested"},
		// Reachable only through a second decode, which no longer happens.
		{"/static/sub%252Ffile.txt", http.StatusNotFound, ""},
		{"/static/%252e%252e/secret", http.StatusNotFound, ""},
		// Decoded once to "..": still rejected.
		{"/static/%2e%2e/secret", http.StatusBadRequest, ""},
		{"/static/..%2Fsecret", http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			w := serve(t, app, http.MethodGet, tt.path)
			if w.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d", w.Code, tt.wantCode)
			}
			if tt.wantBody != "" && w.Body.String() != tt.wantBody {
				t.Errorf("body = %q, want %q", w.Body.String(), tt.wantBody)
			}
		})
	}
}

func TestStatic_RewriteToEncodedPathServesSameFile(t *testing.T) {
	app := mustNew(t)
	app.Static("/static", fstest.MapFS{"100%.txt": {Data: []byte("percent")}})
	app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{{From: "/alias", To: "/static/100%25.txt"}}}))

	w := serve(t, app, http.MethodGet, "/alias")
	if w.Code != http.StatusOK || w.Body.String() != "percent" {
		t.Errorf("status = %d, body = %q, want 200 %q", w.Code, w.Body.String(), "percent")
	}
}

// --- File: basic ---

func TestFile_ServesFile(t *testing.T) {
	app := mustNew(t)
	app.File("/favicon.ico", testFS(), "images/logo.png")

	w := serve(t, app, "GET", "/favicon.ico")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "PNG-DATA" {
		t.Errorf("body = %q, want %q", got, "PNG-DATA")
	}
}

func TestFile_NotFound(t *testing.T) {
	app := mustNew(t)
	app.File("/missing.txt", testFS(), "nonexistent.txt")

	w := serve(t, app, "GET", "/missing.txt")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

func TestFile_NosniffHeader(t *testing.T) {
	app := mustNew(t)
	app.File("/robots.txt", testFS(), "robots.txt")

	w := serve(t, app, "GET", "/robots.txt")
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}
}

func TestFile_Download(t *testing.T) {
	app := mustNew(t)
	app.File("/report", testFS(), "downloads/report.pdf", credo.StaticConfig{
		Download: true,
	})

	w := serve(t, app, "GET", "/report")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", cd)
	}
}

func TestFile_CacheMaxAgePreset(t *testing.T) {
	app := mustNew(t)
	app.File("/logo", testFS(), "images/logo.png", credo.StaticConfig{
		CacheControl: credo.StaticCacheMaxAge(7 * 24 * time.Hour),
	})

	w := serve(t, app, "GET", "/logo")
	cc := w.Header().Get("Cache-Control")
	if cc != "public, max-age=604800" {
		t.Errorf("Cache-Control = %q, want %q", cc, "public, max-age=604800")
	}
}

func TestFile_ImmutableAssetsPreset(t *testing.T) {
	app := mustNew(t)
	app.File("/logo", testFS(), "images/logo.png", credo.StaticConfig{
		CacheControl: credo.StaticCacheImmutableAssets(7 * 24 * time.Hour),
	})

	w := serve(t, app, "GET", "/logo")
	cc := w.Header().Get("Cache-Control")
	if cc != "public, max-age=604800, immutable" {
		t.Errorf("Cache-Control = %q, want %q", cc, "public, max-age=604800, immutable")
	}
}

func TestFile_ImmutableAssetsPreset_NoCacheForHTML(t *testing.T) {
	app := mustNew(t)
	app.File("/home", testFS(), "index.html", credo.StaticConfig{
		CacheControl: credo.StaticCacheImmutableAssets(7 * 24 * time.Hour),
	})

	w := serve(t, app, "GET", "/home")
	cc := w.Header().Get("Cache-Control")
	if cc != "no-cache, must-revalidate" {
		t.Errorf("Cache-Control = %q, want %q", cc, "no-cache, must-revalidate")
	}
}

func TestFile_HeadRequest(t *testing.T) {
	app := mustNew(t)
	app.File("/robots.txt", testFS(), "robots.txt")

	w := serve(t, app, "HEAD", "/robots.txt")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if w.Body.Len() != 0 {
		t.Errorf("HEAD body should be empty, got %d bytes", w.Body.Len())
	}
}

// --- StaticRoute fluent API ---

func TestStaticRoute_Name(t *testing.T) {
	app := mustNew(t)
	sr := app.Static("/assets", testFS())
	sr.Name("assets")

	route, ok := app.GetRoute("assets")
	if !ok {
		t.Fatal("named route 'assets' not found")
	}
	if route.Pattern != "/assets/{_static...}" || route.Method != "GET" {
		t.Errorf("GetRoute(assets) = %s %s, want the catch-all GET route", route.Method, route.Pattern)
	}
}

func TestStaticRoute_SetMeta(t *testing.T) {
	app := mustNew(t)
	called := 0
	authMW := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			if public, _ := ctx.Route().GetMeta(keyPublic); public {
				called++
			}
			return next(ctx)
		}
	}

	sr := app.Static("/assets", testFS())
	sr.SetMeta(keyPublic, true).Middleware(authMW)

	// Test catch-all route
	serve(t, app, "GET", "/assets/app.js")
	// Test exact match route
	serve(t, app, "GET", "/assets")

	if called != 2 {
		t.Errorf("middleware called %d times, want 2 (both routes)", called)
	}
}

func TestStaticRoute_BuildURI(t *testing.T) {
	app := mustNew(t)
	sr := app.Static("/assets", testFS())

	tests := []struct{ path, want string }{
		{"", "/assets/"},
		{"/", "/assets/"},
		{"css/app.css", "/assets/css/app.css"},
		{"logo.png", "/assets/logo.png"},
		{"/css/style.css", "/assets/css/style.css"},
		{"a b/ü.txt", "/assets/a%20b/%C3%BC.txt"},
		{"100%.txt", "/assets/100%25.txt"},
		{"q?x#y;z.txt", "/assets/q%3Fx%23y%3Bz.txt"},
		{"..x/..y", "/assets/..x/..y"},
	}
	for _, tt := range tests {
		got, err := sr.BuildURI(tt.path)
		if err != nil || got != tt.want {
			t.Errorf("BuildURI(%q) = %q, %v; want %q", tt.path, got, err, tt.want)
		}
	}
}

func TestStaticRoute_BuildURI_RootPrefix(t *testing.T) {
	app := mustNew(t)
	sr := app.Static("/", testFS())

	tests := []struct{ path, want string }{
		{"", "/"},
		{"app.js", "/app.js"},
		{"/css/style.css", "/css/style.css"},
		{"a b.txt", "/a%20b.txt"},
	}
	for _, tt := range tests {
		got, err := sr.BuildURI(tt.path)
		if err != nil || got != tt.want {
			t.Errorf("BuildURI(%q) = %q, %v; want %q", tt.path, got, err, tt.want)
		}
	}
}

// The URL BuildURI returns serves the file it names, whatever its name needs
// escaped.
func TestStaticRoute_BuildURI_ServesTheFile(t *testing.T) {
	app := mustNew(t)
	files := fstest.MapFS{
		"a b/ü.txt":   {Data: []byte("spaced")},
		"100%.txt":    {Data: []byte("percent")},
		"q?x#y;z.txt": {Data: []byte("reserved")},
	}
	sr := app.Static("/files", files)
	for name, f := range files {
		uri, err := sr.BuildURI(name)
		if err != nil {
			t.Fatalf("BuildURI(%q): %v", name, err)
		}
		w := serve(t, app, http.MethodGet, uri)
		if w.Code != http.StatusOK || w.Body.String() != string(f.Data) {
			t.Errorf("GET %s (%q) = %d %q, want 200 %q", uri, name, w.Code, w.Body.String(), f.Data)
		}
	}
}

// A path no URL can represent is an error naming the path and the reason.
func TestStaticRoute_BuildURI_Unrepresentable(t *testing.T) {
	app := mustNew(t)
	sr := app.Static("/assets", testFS())

	tests := []struct{ path, want string }{
		{"bad\xff.txt", `credo: StaticRoute.BuildURI("bad\xff.txt"): the path is not valid UTF-8, which the router answers with 400`},
		{"../secret.txt", `credo: StaticRoute.BuildURI("../secret.txt"): the segment ".." is a dot-segment, which a client removes before sending (RFC 3986, section 5.2.4), so the URL would not name this file`},
		{"css/./app.css", `credo: StaticRoute.BuildURI("css/./app.css"): the segment "." is a dot-segment, which a client removes before sending (RFC 3986, section 5.2.4), so the URL would not name this file`},
		{"css/..", `credo: StaticRoute.BuildURI("css/.."): the segment ".." is a dot-segment, which a client removes before sending (RFC 3986, section 5.2.4), so the URL would not name this file`},
		{"css//app.css", `credo: StaticRoute.BuildURI("css//app.css"): the path has an empty segment; static serving refuses it`},
		{`css\app.css`, `credo: StaticRoute.BuildURI("css\\app.css"): the path holds a backslash; static serving refuses it`},
		{"css/a\x00.css", `credo: StaticRoute.BuildURI("css/a\x00.css"): the path holds a NUL byte; static serving refuses it`},
	}
	for _, tt := range tests {
		got, err := sr.BuildURI(tt.path)
		if err == nil || err.Error() != tt.want || got != "" {
			t.Errorf("BuildURI(%q) = %q, %v; want the error %q", tt.path, got, err, tt.want)
		}
	}
}

// --- Group.Static ---

func TestGroup_Static(t *testing.T) {
	app := mustNew(t)
	admin := app.Group("/admin")
	admin.Static("/assets", testFS())

	w := serve(t, app, "GET", "/admin/assets/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "console.log('hello')" {
		t.Errorf("body = %q, want %q", got, "console.log('hello')")
	}
}

func TestGroup_File(t *testing.T) {
	app := mustNew(t)
	api := app.Group("/api")
	api.File("/spec.json", fstest.MapFS{
		"openapi.json": {Data: []byte(`{"openapi":"3.1"}`)},
	}, "openapi.json")

	w := serve(t, app, "GET", "/api/spec.json")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

// --- Browse: URL-encoding special characters ---

func TestStatic_Browse_URLEncodesSpecialChars(t *testing.T) {
	fsys := fstest.MapFS{
		"docs/my file.txt":  {Data: []byte("space")},
		"docs/test#1.txt":   {Data: []byte("hash")},
		"docs/data?v=1.csv": {Data: []byte("question")},
		"docs/100%.txt":     {Data: []byte("percent")},

		"docs/javascript:alert(1)": {Data: []byte("scheme")},
		"docs/https:x.txt":         {Data: []byte("host")},
		"docs/a\"'b.txt":           {Data: []byte("quotes")},
	}
	app := mustNew(t)
	app.Static("/files", fsys, credo.StaticConfig{Browse: true})

	w := serve(t, app, "GET", "/files/docs/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()

	// Verify that href attributes use percent-encoding for URL-unsafe chars.
	// Space → %20 (or +), # → %23, ? → %3F, % → %25
	tests := []struct {
		rawName    string
		wantInHref string // percent-encoded form expected in href
		wantInText string // raw display name expected in link text
	}{
		{"my file.txt", "./my%20file.txt", "my file.txt"},
		{"test#1.txt", "./test%231.txt", "test#1.txt"},
		{"data?v=1.csv", "./data%3Fv=1.csv", "data?v=1.csv"},
		{"100%.txt", "./100%25.txt", "100%.txt"},
		// A name that reads as a URL with a scheme stays a link to the file.
		{"javascript:alert(1)", "./javascript:alert%281%29", "javascript:alert(1)"},
		{"https:x.txt", "./https:x.txt", "https:x.txt"},
		{`a"'b.txt`, "./a%22%27b.txt", "a&#34;&#39;b.txt"},
	}

	for _, tt := range tests {
		if !strings.Contains(body, "href=\""+tt.wantInHref+"\"") {
			t.Errorf("href for %q: want %q in body, got:\n%s", tt.rawName, tt.wantInHref, body)
		}
		if !strings.Contains(body, ">"+tt.wantInText+"<") {
			t.Errorf("display name for %q: want %q in body", tt.rawName, tt.wantInText)
		}
		// Following the link reaches the listed file.
		ref, err := (&url.URL{Path: "/files/docs/"}).Parse(tt.wantInHref)
		if err != nil {
			t.Fatal(err)
		}
		link := serve(t, app, http.MethodGet, ref.String())
		if want := string(fsys["docs/"+tt.rawName].Data); link.Code != http.StatusOK || link.Body.String() != want {
			t.Errorf("link %q: status = %d, body = %q, want 200 %q", tt.wantInHref, link.Code, link.Body.String(), want)
		}
	}
}

// --- Registration-time panics ---

func TestStatic_PanicsOnBraceInPrefix(t *testing.T) {
	app := mustNew(t)
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for prefix with {}")
		}
	}()
	app.Static("/files/{id}", testFS())
}

// Static captures the file path under the name _static. A group prefix
// parameter of that name came first among the captures, so its value was
// served as the file path; the name is reserved, and the fault is reported
// against the prefix, before anything is registered.
func TestStatic_PanicsOnReservedNameInGroupPrefix(t *testing.T) {
	app := mustNew(t)
	func() {
		want := `credo: Static "/t/{_static}/files": the parameter name "_static" is reserved`
		defer func() {
			if r := recover(); r != want {
				t.Fatalf("panic = %v, want %q", r, want)
			}
		}()
		app.Group("/t/{_static}").Static("/files", testFS())
	}()
	app.Group("/t/{tenant}").Static("/files", testFS())
}

func TestStaticCacheMaxAge_PanicsOnNegative(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for negative maxAge")
		}
	}()
	credo.StaticCacheMaxAge(-1 * time.Second)
}

func TestStaticCacheImmutableAssets_PanicsOnZero(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for maxAge of zero")
		}
	}()
	credo.StaticCacheImmutableAssets(0)
}

func TestStaticCacheImmutableAssets_PanicsOnSubSecond(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for sub-second maxAge")
		}
	}()
	credo.StaticCacheImmutableAssets(500 * time.Millisecond)
}

func TestFile_PanicsOnBrowse(t *testing.T) {
	app := mustNew(t)
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for Browse on File()")
		}
	}()
	app.File("/x", testFS(), "app.js", credo.StaticConfig{Browse: true})
}

func TestFile_PanicsOnSPA(t *testing.T) {
	app := mustNew(t)
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for SPA on File()")
		}
	}()
	app.File("/x", testFS(), "app.js", credo.StaticConfig{SPA: true})
}

func TestFile_PanicsOnIndex(t *testing.T) {
	app := mustNew(t)
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for Index on File()")
		}
	}()
	app.File("/x", testFS(), "app.js", credo.StaticConfig{Index: "home.html"})
}

// --- Static: root prefix ---

func TestStatic_RootPrefix(t *testing.T) {
	app := mustNew(t)
	app.Static("/", testFS())

	w := serve(t, app, "GET", "/app.js")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "console.log('hello')" {
		t.Errorf("body = %q, want %q", got, "console.log('hello')")
	}
}

func TestStatic_RootPrefix_Index(t *testing.T) {
	app := mustNew(t, credo.WithRedirectTrailingSlash(false))
	app.Static("/", testFS())

	w := serve(t, app, "GET", "/")
	// / should serve index.html
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "index") {
		t.Errorf("body = %q, want to contain 'index'", got)
	}
}

// --- SPA: sibling .html prerender support (SvelteKit / Astro / Next.js export) ---

// spaPrerenderFS mirrors a typical static-adapter export tree: a SPA shell
// at the root, a prerendered "users" page as a sibling .html file, and a
// "reports" parent route living next to its child-routes directory.
func spaPrerenderFS() fs.FS {
	return fstest.MapFS{
		"index.html":       {Data: []byte("<html>spa shell</html>")},
		"admin/users.html": {Data: []byte("<html>users prerender</html>")},
		"reports.html":     {Data: []byte("<html>reports parent</html>")},
		"reports/crm.html": {Data: []byte("<html>crm child</html>")},
		"plain/file.txt":   {Data: []byte("just a file, no .html sibling")},
		"app.js":           {Data: []byte("console.log('hi')")},
	}
}

func TestStatic_SPA_SiblingHTMLForMissingFile(t *testing.T) {
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/admin/users")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (sibling .html fallback)", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "users prerender") {
		t.Errorf("body = %q, want sibling .html content (not SPA shell)", got)
	}
}

func TestStatic_SPA_SiblingHTMLForDirWithoutIndex(t *testing.T) {
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	// /reports is a directory (contains crm.html) with no index.html.
	// The prerendered reports.html sibling must take precedence over the
	// SPA root index, so the parent route renders correctly.
	w := serve(t, app, "GET", "/reports")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "reports parent") {
		t.Errorf("body = %q, want parent route content (not SPA shell)", got)
	}

	// Child routes inside the directory still resolve via sibling .html.
	w = serve(t, app, "GET", "/reports/crm")
	if w.Code != http.StatusOK {
		t.Fatalf("child route status = %d, want 200", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "crm child") {
		t.Errorf("child body = %q, want crm child content", got)
	}
}

func TestStatic_SPA_DirWithoutIndexFallsToRoot(t *testing.T) {
	// Regression: prior to the dir-branch SPA fallback, a directory with no
	// index.html returned 404 even in SPA mode. Now it must fall through to
	// the root index when no sibling .html is available either.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/plain")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (SPA root-index fallback)", w.Code)
	}
	if got := w.Body.String(); !strings.Contains(got, "spa shell") {
		t.Errorf("body = %q, want SPA root index", got)
	}
}

func TestStatic_NoSPA_SiblingHTMLNotServed(t *testing.T) {
	// Without SPA mode the sibling .html behavior must NOT trigger;
	// /admin/users with no exact match returns 404 even though
	// admin/users.html exists.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS())

	w := serve(t, app, "GET", "/admin/users")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (sibling fallback only when SPA=true)", w.Code)
	}
}

func TestStatic_SPA_ExtensionedPathSkipsSibling(t *testing.T) {
	// Paths whose last segment contains a dot (asset-like) must return 404
	// rather than the sibling .html — preserves the dot-heuristic guarantee.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "GET", "/admin/users.json")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (asset path must not trigger sibling)", w.Code)
	}
}

// --- HEAD propagation: Route.headTwin auto-inherits Middleware/SetMeta ---

func TestStaticRoute_HEAD_AppliesMiddleware(t *testing.T) {
	app := mustNew(t)
	var calls []string
	sr := app.Static("/assets", testFS())
	sr.Middleware(func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			calls = append(calls, ctx.Request().Method+" "+ctx.Request().URL.Path)
			return next(ctx)
		}
	})

	serve(t, app, "GET", "/assets/app.js")
	serve(t, app, "HEAD", "/assets/app.js")
	serve(t, app, "GET", "/assets")
	serve(t, app, "HEAD", "/assets")

	want := []string{
		"GET /assets/app.js",
		"HEAD /assets/app.js",
		"GET /assets",
		"HEAD /assets",
	}
	if len(calls) != len(want) {
		t.Fatalf("middleware calls = %v, want %v", calls, want)
	}
	for i, c := range calls {
		if c != want[i] {
			t.Errorf("call[%d] = %q, want %q", i, c, want[i])
		}
	}
}

func TestStaticRoute_HEAD_AppliesMeta(t *testing.T) {
	app := mustNew(t)
	var seen []string
	metaCheck := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			if val, ok := ctx.Route().GetMeta(keyZone); ok {
				seen = append(seen, ctx.Request().Method+":"+val)
			}
			return next(ctx)
		}
	}

	sr := app.Static("/assets", testFS())
	sr.SetMeta(keyZone, "public").Middleware(metaCheck)

	serve(t, app, "GET", "/assets/app.js")
	serve(t, app, "HEAD", "/assets/app.js")
	serve(t, app, "GET", "/assets")
	serve(t, app, "HEAD", "/assets")

	want := []string{"GET:public", "HEAD:public", "GET:public", "HEAD:public"}
	if len(seen) != len(want) {
		t.Fatalf("seen = %v, want %v", seen, want)
	}
	for i, s := range seen {
		if s != want[i] {
			t.Errorf("seen[%d] = %q, want %q", i, s, want[i])
		}
	}
}

func TestRoute_GET_HEADTwinInheritsMiddleware(t *testing.T) {
	// Universal: middleware appended via Route.Middleware on a GET route
	// must also run for HEAD requests so auth and rate-limiting can never be
	// silently bypassed via HEAD.
	app := mustNew(t)
	var calls []string
	mw := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			calls = append(calls, ctx.Request().Method)
			return next(ctx)
		}
	}
	app.GET("/users", func(c *credo.Context) error { return nil }).Middleware(mw)

	serve(t, app, "GET", "/users")
	serve(t, app, "HEAD", "/users")

	want := []string{"GET", "HEAD"}
	if len(calls) != len(want) || calls[0] != want[0] || calls[1] != want[1] {
		t.Errorf("middleware calls = %v, want %v", calls, want)
	}
}

func TestRoute_GET_HEADTwinInheritsMeta(t *testing.T) {
	app := mustNew(t)
	var seen []string
	mw := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			if val, ok := ctx.Route().GetMeta(keyScope); ok {
				seen = append(seen, ctx.Request().Method+":"+val)
			}
			return next(ctx)
		}
	}
	app.GET("/users", func(c *credo.Context) error { return nil }).
		SetMeta(keyScope, "list").
		Middleware(mw)

	serve(t, app, "GET", "/users")
	serve(t, app, "HEAD", "/users")

	want := []string{"GET:list", "HEAD:list"}
	if len(seen) != len(want) || seen[0] != want[0] || seen[1] != want[1] {
		t.Errorf("seen = %v, want %v", seen, want)
	}
}

func TestGroup_GET_HEADTwinInheritsMiddleware(t *testing.T) {
	app := mustNew(t)
	var calls []string
	mw := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			calls = append(calls, ctx.Request().Method)
			return next(ctx)
		}
	}
	api := app.Group("/api")
	api.GET("/users", func(c *credo.Context) error { return nil }).Middleware(mw)

	serve(t, app, "GET", "/api/users")
	serve(t, app, "HEAD", "/api/users")

	want := []string{"GET", "HEAD"}
	if len(calls) != len(want) || calls[0] != want[0] || calls[1] != want[1] {
		t.Errorf("middleware calls = %v, want %v", calls, want)
	}
}

func TestFile_HEADTwinInheritsMiddleware(t *testing.T) {
	app := mustNew(t)
	var calls []string
	mw := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			calls = append(calls, ctx.Request().Method)
			return next(ctx)
		}
	}
	app.File("/robots.txt", testFS(), "robots.txt").Middleware(mw)

	serve(t, app, "GET", "/robots.txt")
	serve(t, app, "HEAD", "/robots.txt")

	want := []string{"GET", "HEAD"}
	if len(calls) != len(want) || calls[0] != want[0] || calls[1] != want[1] {
		t.Errorf("middleware calls = %v, want %v", calls, want)
	}
}

func TestRoute_ExplicitHEADBlocksAutoTwin(t *testing.T) {
	// When an explicit HEAD route exists, the GET route's auto-HEAD-twin
	// is silently skipped (addHeadRoute returns nil). Middleware appended
	// to the GET route must NOT leak to the unrelated explicit HEAD route.
	app := mustNew(t)
	var (
		getMW         []string
		explicitCalls int
	)
	mw := func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			getMW = append(getMW, ctx.Request().Method)
			return next(ctx)
		}
	}

	app.HEAD("/x", func(c *credo.Context) error {
		explicitCalls++
		return nil
	})
	app.GET("/x", func(c *credo.Context) error { return nil }).Middleware(mw)

	serve(t, app, "HEAD", "/x")
	if explicitCalls != 1 {
		t.Errorf("explicit HEAD calls = %d, want 1", explicitCalls)
	}
	if len(getMW) != 0 {
		t.Errorf("GET middleware should not run on explicit HEAD route, got %v", getMW)
	}

	serve(t, app, "GET", "/x")
	if len(getMW) != 1 || getMW[0] != "GET" {
		t.Errorf("GET middleware = %v, want [GET]", getMW)
	}
}

// --- SPA: HEAD requests must resolve sibling .html the same way GET does ---

func TestStatic_SPA_HEAD_SiblingHTMLForMissingFile(t *testing.T) {
	// HEAD must walk the same file-branch fallback as GET: missing path with
	// a sibling .html resolves to that sibling so HEAD responses for
	// prerendered routes still report the correct Content-Type / size.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "HEAD", "/admin/users")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (HEAD sibling .html fallback)", w.Code)
	}
	if got := w.Body.Len(); got != 0 {
		t.Errorf("HEAD body length = %d, want 0", got)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html (sibling .html, not SPA shell fallthrough)", ct)
	}
	wantLength := strconv.Itoa(len("<html>users prerender</html>"))
	if got := w.Header().Get("Content-Length"); got != wantLength {
		t.Errorf("Content-Length = %q, want %q (sibling .html size, not SPA shell)", got, wantLength)
	}
}

func TestStatic_SPA_HEAD_SiblingHTMLForDirWithoutIndex(t *testing.T) {
	// Same contract for the directory branch: HEAD on /reports (a directory
	// without index.html but with a sibling reports.html) must serve the
	// sibling — not 404, not the SPA shell.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "HEAD", "/reports")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (HEAD dir-branch sibling .html)", w.Code)
	}
	if got := w.Body.Len(); got != 0 {
		t.Errorf("HEAD body length = %d, want 0", got)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	wantLength := strconv.Itoa(len("<html>reports parent</html>"))
	if got := w.Header().Get("Content-Length"); got != wantLength {
		t.Errorf("Content-Length = %q, want %q (dir-branch sibling .html size, not SPA shell)", got, wantLength)
	}
}

func TestStatic_SPA_HEAD_DirWithoutIndexFallsToRoot(t *testing.T) {
	// Dir with no index AND no sibling .html falls through to the SPA shell;
	// HEAD must observe the same fallthrough as GET.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{SPA: true})

	w := serve(t, app, "HEAD", "/plain")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (HEAD SPA root-index fallback)", w.Code)
	}
	if got := w.Body.Len(); got != 0 {
		t.Errorf("HEAD body length = %d, want 0", got)
	}
}

// --- SPA + Browse precedence: SPA wins for SPA-candidate requests ---

func TestStatic_SPABrowse_DirWithoutIndexServesSPAShell(t *testing.T) {
	// When both SPA and Browse are enabled, an SPA-candidate request
	// (GET, no dot in last segment) must serve the SPA shell rather than
	// expose a browseable file index for a route the SPA owns. This locks
	// the documented precedence so a future refactor can't silently flip
	// the order.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{
		SPA:    true,
		Browse: true,
	})

	w := serve(t, app, "GET", "/plain")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "spa shell") {
		t.Errorf("body = %q, want SPA shell content (Browse listing must be suppressed)", body)
	}
	// A directory listing would mention the contained file name.
	if strings.Contains(body, "file.txt") {
		t.Errorf("body contains directory-listing entry %q; SPA must suppress Browse for SPA-candidate paths", "file.txt")
	}
}

func TestStatic_BrowseOnly_DirWithoutIndexServesListing(t *testing.T) {
	// Control case: with Browse on but SPA off, the same directory must
	// render a directory listing — proves the previous test's assertion
	// is locking the SPA-wins precedence rather than just observing that
	// listings happen to be off.
	app := mustNew(t)
	app.Static("/", spaPrerenderFS(), credo.StaticConfig{Browse: true})

	w := serve(t, app, "GET", "/plain")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "file.txt") {
		t.Errorf("body = %q, want directory listing containing %q", body, "file.txt")
	}
	if strings.Contains(body, "spa shell") {
		t.Errorf("body contains SPA shell content; Browse-only mode must list the directory")
	}
}
