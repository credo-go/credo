package middleware_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

func contractOK(ctx *credo.Context) error {
	return ctx.Response().Text(http.StatusOK, "ok")
}

// contractGroup builds an app with a "/g" group guarded by ContractGuard.
// ContractGuard reads matched-route metadata, so it is registered at the group
// level (group/route middleware run after the route match; PreRouting
// middleware runs before it).
func contractGroup(t *testing.T, cfg ...middleware.ContractConfig) (*credo.App, *credo.Group) {
	t.Helper()
	app := mustNew(t)
	g := app.Group("/g")
	g.Middleware(middleware.ContractGuard(cfg...))
	return app, g
}

func TestContractGuard_Accept(t *testing.T) {
	tests := []struct {
		name        string
		accept      []string
		contentType string
		want        int
	}{
		{"exact match", []string{"application/json"}, "application/json", http.StatusOK},
		{"match ignores params", []string{"application/json"}, "application/json; charset=utf-8", http.StatusOK},
		{"mismatch", []string{"application/json"}, "text/plain", http.StatusUnsupportedMediaType},
		{"subtype wildcard", []string{"image/*"}, "image/png", http.StatusOK},
		{"wildcard all", []string{"*/*"}, "application/x-thing", http.StatusOK},
		{"missing content type on a body", []string{"application/json"}, "", http.StatusUnsupportedMediaType},
		{"slice match", []string{"application/json", "application/xml"}, "application/xml", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, g := contractGroup(t)
			g.POST("/x", contractOK).SetMeta(middleware.MetaContentType, tt.accept)

			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/g/x", strings.NewReader("{}"))
			if tt.contentType != "" {
				r.Header.Set("Content-Type", tt.contentType)
			}
			app.ServeHTTP(w, r)

			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestContractGuard_MaxBody(t *testing.T) {
	t.Run("oversize content-length rejected eagerly", func(t *testing.T) {
		app, g := contractGroup(t)
		g.POST("/x", contractOK).SetMeta(middleware.MetaMaxBody, int64(10))

		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/g/x", strings.NewReader(strings.Repeat("x", 50)))
		app.ServeHTTP(w, r)

		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
	})

	t.Run("untyped constant", func(t *testing.T) {
		app, g := contractGroup(t)
		g.POST("/x", contractOK).SetMeta(middleware.MetaMaxBody, 10) // an int64 by the key

		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/g/x", strings.NewReader(strings.Repeat("x", 50)))
		app.ServeHTTP(w, r)

		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
	})

	t.Run("within limit passes (body readable)", func(t *testing.T) {
		app, g := contractGroup(t)
		g.POST("/x", func(ctx *credo.Context) error {
			if _, err := io.ReadAll(ctx.Request().Body); err != nil {
				return err
			}
			return ctx.Response().Text(http.StatusOK, "ok")
		}).SetMeta(middleware.MetaMaxBody, int64(64))

		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/g/x", strings.NewReader("small body"))
		app.ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})

	t.Run("negative disables the per-route cap", func(t *testing.T) {
		app, g := contractGroup(t)
		g.POST("/x", contractOK).SetMeta(middleware.MetaMaxBody, int64(-1))

		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/g/x", strings.NewReader(strings.Repeat("x", 5000)))
		app.ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})
}

func TestContractGuard_RequireHeaders(t *testing.T) {
	app, g := contractGroup(t)
	g.GET("/x", contractOK).SetMeta(middleware.MetaRequireHeaders, []string{"X-Tenant-Id"})

	t.Run("missing header rejected", func(t *testing.T) {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})

	t.Run("present header passes", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/g/x", nil)
		r.Header.Set("X-Tenant-Id", "acme")
		app.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})
}

func TestContractGuard_RequireQuery(t *testing.T) {
	app, g := contractGroup(t)
	g.GET("/list", contractOK).SetMeta(middleware.MetaRequireQuery, []string{"page"})

	t.Run("missing query rejected", func(t *testing.T) {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/list", nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})

	t.Run("present query passes", func(t *testing.T) {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/list?page=1", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})
}

func TestContractGuard_APIVersion(t *testing.T) {
	app, g := contractGroup(t)
	g.GET("/data", contractOK).SetMeta(middleware.MetaAPIVersion, []string{"1", "2"})
	g.GET("/v{version}/data", contractOK).SetMeta(middleware.MetaAPIVersion, []string{"1"})

	tests := []struct {
		name   string
		path   string
		header string
		want   int
	}{
		{"header allowed", "/g/data", "2", http.StatusOK},
		{"header not allowed", "/g/data", "3", http.StatusBadRequest},
		{"header missing", "/g/data", "", http.StatusBadRequest},
		{"path param allowed", "/g/v1/data", "", http.StatusOK},
		{"path param not allowed", "/g/v9/data", "", http.StatusBadRequest},
		{"header vouches for another path", "/g/v9/data", "1", http.StatusBadRequest},
		{"header names another version", "/g/v1/data", "2", http.StatusBadRequest},
		{"header and path agree", "/g/v1/data", "1", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.header != "" {
				r.Header.Set("X-API-Version", tt.header)
			}
			app.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestContractGuard_Scope(t *testing.T) {
	t.Run("no checker denies", func(t *testing.T) {
		app, g := contractGroup(t)
		g.GET("/x", contractOK).SetMeta(middleware.MetaScope, []string{"admin"})

		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", w.Code)
		}
	})

	t.Run("checker allows", func(t *testing.T) {
		app, g := contractGroup(t, middleware.ContractConfig{
			ScopeChecker: func(_ *credo.Context, s string) bool { return s == "admin" },
		})
		g.GET("/x", contractOK).SetMeta(middleware.MetaScope, []string{"admin"})

		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})

	t.Run("checker denies", func(t *testing.T) {
		app, g := contractGroup(t, middleware.ContractConfig{
			ScopeChecker: func(_ *credo.Context, _ string) bool { return false },
		})
		g.GET("/x", contractOK).SetMeta(middleware.MetaScope, []string{"a", "b"})

		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", w.Code)
		}
	})
}

func TestContractGuard_CustomCheck(t *testing.T) {
	app, g := contractGroup(t, middleware.ContractConfig{
		CustomChecks: []func(*credo.Context) error{
			func(ctx *credo.Context) error {
				if ctx.Request().Header.Get("X-Block") != "" {
					return credo.NewHTTPError(http.StatusTeapot).
						WithMessage("blocked by custom check")
				}
				return nil
			},
		},
	})
	g.GET("/x", contractOK)

	t.Run("custom check rejects", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/g/x", nil)
		r.Header.Set("X-Block", "1")
		app.ServeHTTP(w, r)
		if w.Code != http.StatusTeapot {
			t.Fatalf("status = %d, want 418", w.Code)
		}
	})

	t.Run("custom check passes", func(t *testing.T) {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})
}

func TestContractGuard_GroupMetaInheritance(t *testing.T) {
	app, g := contractGroup(t)
	g.SetMeta(middleware.MetaContentType, []string{"application/json"}) // group-wide contract
	g.POST("/users", contractOK)

	t.Run("inherited contract enforced", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/g/users", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "text/plain")
		app.ServeHTTP(w, r)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d, want 415", w.Code)
		}
	})

	t.Run("inherited contract satisfied", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/g/users", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		app.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})
}

func TestContractGuard_NoMetaPasses(t *testing.T) {
	app, g := contractGroup(t)
	g.GET("/x", contractOK)

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

func TestContractGuard_Skipper(t *testing.T) {
	app, g := contractGroup(t, middleware.ContractConfig{
		Skipper: func(_ *credo.Context) bool { return true },
	})
	g.POST("/x", contractOK).SetMeta(middleware.MetaContentType, []string{"application/json"})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/g/x", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "text/plain") // would be 415 if not skipped
	app.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

// TestContractGuard_MissingContentType covers the body-present signal for the
// Content-Type a MetaContentType contract requires by default: Content-Length > 0
// or unknown (-1, chunked / HTTP/2) means "has body"; 0 or no body passes; a
// present-but-empty header counts as absent; only a declared MetaContentType
// contract requires it; AllowMissingContentType lets such a body pass.
func TestContractGuard_MissingContentType(t *testing.T) {
	type tc struct {
		name    string
		allow   bool
		method  string
		body    io.Reader
		chunked bool
		header  *string // nil = no header; "" = present but empty
		accept  bool    // route declares MetaContentType
		want    int
	}
	empty := ""
	tests := []tc{
		{"POST body no header", false, http.MethodPost, strings.NewReader("{}"), false, nil, true, http.StatusUnsupportedMediaType},
		{"POST NoBody no header", false, http.MethodPost, http.NoBody, false, nil, true, http.StatusOK},
		{"GET no header", false, http.MethodGet, nil, false, nil, true, http.StatusOK},
		{"chunked POST no header", false, http.MethodPost, strings.NewReader("{}"), true, nil, true, http.StatusUnsupportedMediaType},
		{"POST body empty header", false, http.MethodPost, strings.NewReader("{}"), false, &empty, true, http.StatusUnsupportedMediaType},
		{"no MetaContentType contract", false, http.MethodPost, strings.NewReader("{}"), false, nil, false, http.StatusOK},
		{"allowed: POST body no header", true, http.MethodPost, strings.NewReader("{}"), false, nil, true, http.StatusOK},
		{"allowed: chunked no header", true, http.MethodPost, strings.NewReader("{}"), true, nil, true, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, g := contractGroup(t, middleware.ContractConfig{AllowMissingContentType: tt.allow})
			var route *credo.Route
			if tt.method == http.MethodGet {
				route = g.GET("/x", contractOK)
			} else {
				route = g.POST("/x", contractOK)
			}
			if tt.accept {
				route.SetMeta(middleware.MetaContentType, []string{"application/json"})
			}

			w := httptest.NewRecorder()
			r := httptest.NewRequest(tt.method, "/g/x", tt.body)
			if tt.chunked {
				r.ContentLength = -1
				r.TransferEncoding = []string{"chunked"}
			}
			if tt.header != nil {
				r.Header.Set("Content-Type", *tt.header)
			}
			app.ServeHTTP(w, r)

			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tt.want, w.Body.String())
			}
		})
	}
}

// scopeNames is what an application reaches for when it models scopes as
// constants.
type scopeNames []string

// TestContractGuard_NamedTypeConverts: a contract value has the key's type, so
// a named type no longer reaches the guard as a value it cannot read; it is
// converted where the contract is declared, and the guard enforces it.
func TestContractGuard_NamedTypeConverts(t *testing.T) {
	app, g := contractGroup(t, middleware.ContractConfig{
		ScopeChecker: func(_ *credo.Context, s string) bool { return s == "read" },
	})
	g.GET("/x", contractOK).SetMeta(middleware.MetaScope, []string(scopeNames{"read", "admin"}))

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (the admin scope is enforced)", w.Code)
	}
}

// TestContractGuard_LiftingAnInheritedScope: a route lifts a group's scope
// requirement with an explicit empty list, or a nil one, which is the same
// list.
func TestContractGuard_LiftingAnInheritedScope(t *testing.T) {
	tests := []struct {
		name string
		set  func(*credo.Route)
		want int
	}{
		{"inherited requirement applies", func(*credo.Route) {}, http.StatusForbidden},
		{"empty list lifts it", func(r *credo.Route) {
			r.SetMeta(middleware.MetaScope, []string{})
		}, http.StatusOK},
		{"nil lifts it too", func(r *credo.Route) {
			r.SetMeta(middleware.MetaScope, nil)
		}, http.StatusOK},
		{"removing the route's value restores it", func(r *credo.Route) {
			r.SetMeta(middleware.MetaScope, []string{}).RemoveMeta(middleware.MetaScope)
		}, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, g := contractGroup(t, middleware.ContractConfig{
				ScopeChecker: func(*credo.Context, string) bool { return false },
			})
			g.SetMeta(middleware.MetaScope, []string{"admin"})
			tt.set(g.GET("/x", contractOK))

			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/g/x", nil))
			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

type scopeSpanKey struct{}

// spanOfRecord is a slog.Handler that keeps the scopeSpanKey value of the
// context of the last record with the given message.
type spanOfRecord struct {
	msg  string
	span *any
}

func (h spanOfRecord) Enabled(context.Context, slog.Level) bool { return true }

func (h spanOfRecord) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, h.msg) {
		*h.span = ctx.Value(scopeSpanKey{})
	}
	return nil
}

func (h spanOfRecord) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h spanOfRecord) WithGroup(string) slog.Handler      { return h }

// TestContractGuard_ScopeWarningCarriesTheRequestContext: the warning for a
// scope contract without a checker is written with the request's context.
func TestContractGuard_ScopeWarningCarriesTheRequestContext(t *testing.T) {
	var span any = "unset"
	app := mustNew(t, credo.WithLogger(slog.New(spanOfRecord{msg: "contractguard: route declares a scope contract", span: &span})))
	app.UseRequestTracer(func(r *http.Request) (context.Context, func(*credo.Exchange)) {
		return context.WithValue(r.Context(), scopeSpanKey{}, "span-1"), nil
	})
	app.Middleware(middleware.ContractGuard())
	app.GET("/x", contractOK).SetMeta(middleware.MetaScope, []string{"admin"})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	if w.Code != http.StatusForbidden || span != "span-1" {
		t.Fatalf("status %d, the warning carried %v, want 403 and the request's span", w.Code, span)
	}
}
