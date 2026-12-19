package middleware_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

func TestCORS_SimpleRequest_AllowedOrigin(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins: []string{"https://example.com"},
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://example.com")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want https://example.com", got)
	}
}

// TestCORS_MultipleOrigins locks the multi-origin contract: the matched
// origin (and only that origin) is echoed back per request, unmatched
// origins get no allow header, and every response — matched or not —
// carries Vary: Origin so shared caches never serve one origin's response
// to another.
func TestCORS_MultipleOrigins(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins: []string{"https://app.example.com", "https://admin.example.com"},
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	tests := []struct {
		name   string
		origin string
		want   string // expected Access-Control-Allow-Origin ("" = absent)
	}{
		{"first origin matched", "https://app.example.com", "https://app.example.com"},
		{"second origin matched", "https://admin.example.com", "https://admin.example.com"},
		{"unlisted origin rejected", "https://evil.example.com", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Origin", tt.origin)
			app.ServeHTTP(w, r)

			if got := w.Header().Get("Access-Control-Allow-Origin"); got != tt.want {
				t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, tt.want)
			}
			if got := w.Header().Values("Vary"); !slices.Contains(got, "Origin") {
				t.Errorf("Vary = %v, want it to contain Origin", got)
			}
		})
	}
}

func TestCORS_Preflight_Allowed(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins: []string{"https://example.com"},
		AllowMethods: []string{http.MethodGet, http.MethodPost},
		AllowHeaders: []string{"Authorization", "Content-Type"},
		MaxAge:       600,
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodOptions, "/", nil)
	r.Header.Set("Origin", "https://example.com")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", "Authorization")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want https://example.com", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); got != "GET,POST" {
		t.Fatalf("Access-Control-Allow-Methods = %q, want GET,POST", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Authorization,Content-Type" {
		t.Fatalf("Access-Control-Allow-Headers = %q, want Authorization,Content-Type", got)
	}
	if got := w.Header().Get("Access-Control-Max-Age"); got != "600" {
		t.Fatalf("Access-Control-Max-Age = %q, want 600", got)
	}
}

func TestCORS_DefaultPreflight_AllowsQUERY(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS())
	app.QUERY("/search", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusNoContent)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodOptions, "/search", nil)
	r.Header.Set("Origin", "https://example.com")
	r.Header.Set("Access-Control-Request-Method", "QUERY")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusNoContent)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !slices.Contains(strings.Split(got, ","), "QUERY") {
		t.Fatalf("Access-Control-Allow-Methods = %q, want QUERY", got)
	}
}

func TestCORS_Preflight_DisallowedOrigin(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins: []string{"https://example.com"},
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodOptions, "/", nil)
	r.Header.Set("Origin", "https://evil.com")
	r.Header.Set("Access-Control-Request-Method", "GET")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want empty", got)
	}
}

// Credentials beside the "*" origin would let every site send requests that
// carry the user's cookies, so the configuration is refused at construction,
// whether "*" is written or is AllowOrigins' default.
func TestCORS_CredentialsWithWildcardOrigin_Panics(t *testing.T) {
	tests := []struct {
		name    string
		origins []string
	}{
		{name: "explicit", origins: []string{"*"}},
		{name: "default", origins: nil},
		{name: "beside a named origin", origins: []string{"https://example.com", "*"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("CORS did not panic")
				}
				msg, _ := r.(string)
				if !strings.Contains(msg, "credo: middleware.CORS: AllowCredentials") ||
					!strings.Contains(msg, "AllowOrigins") || !strings.Contains(msg, "AllowOriginFunc") {
					t.Fatalf("panic = %v, want it to name AllowCredentials and both remedies", r)
				}
			}()
			middleware.CORS(middleware.CORSConfig{AllowOrigins: tt.origins, AllowCredentials: true})
		})
	}
}

func TestCORS_CredentialsWithNamedOrigin_EchoesTheOrigin(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins:     []string{"https://*.example.com"},
		AllowCredentials: true,
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://tenant.example.com")
	app.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://tenant.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want request origin", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("Access-Control-Allow-Credentials = %q, want true", got)
	}
}

// AllowOriginFunc cannot be checked at construction; a "*" it returns beside
// AllowCredentials is treated as a refusal, never as the request's origin.
func TestCORS_CredentialsWithOriginFuncWildcard_IsNotAllowed(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOriginFunc: func(_ *credo.Context, _ string) (string, bool, error) {
			return "*", true, nil
		},
		AllowCredentials: true,
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	simple := httptest.NewRequest(http.MethodGet, "/", nil)
	simple.Header.Set("Origin", "https://evil.example")
	preflight := httptest.NewRequest(http.MethodOptions, "/", nil)
	preflight.Header.Set("Origin", "https://evil.example")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodPost)

	for _, r := range []*http.Request{simple, preflight} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("%s: Access-Control-Allow-Origin = %q, want none", r.Method, got)
		}
		if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "" {
			t.Fatalf("%s: Access-Control-Allow-Credentials = %q, want none", r.Method, got)
		}
	}
}

func TestCORS_CredentialsWithOriginFunc_EchoesWhatItReturns(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOriginFunc: func(_ *credo.Context, origin string) (string, bool, error) {
			return origin, origin == "https://app.example.com", nil
		},
		AllowCredentials: true,
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://app.example.com")
	app.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want the origin", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("Access-Control-Allow-Credentials = %q, want true", got)
	}
}

func TestCORS_DefaultConstructor(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS())
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://any-origin.example")
	app.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
}

func TestCORS_WildcardPattern(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins: []string{"https://*.tenant.example.com"},
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://foo.tenant.example.com")
	app.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://foo.tenant.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want request origin", got)
	}
}

func TestCORS_WildcardPattern_CaseInsensitive(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOrigins: []string{"https://*.Example.COM"},
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://foo.example.com")
	app.ServeHTTP(w, r)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://foo.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want request origin (case-insensitive wildcard match)", got)
	}
}

func TestCORS_AllowOriginFuncError(t *testing.T) {
	app := mustNew(t)
	app.PreRouting(middleware.CORS(middleware.CORSConfig{
		AllowOriginFunc: func(_ *credo.Context, _ string) (string, bool, error) {
			return "", false, errors.New("lookup failed")
		},
	}))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().NoContent(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://example.com")
	app.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}
