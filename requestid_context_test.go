package credo_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

// TestRequestID_Context: credo.RequestID reads the ID UseRequestID issued from
// every context the request's derives from — from the first PreRouting
// middleware on, in a wrapped stdlib middleware, in a scope, on the standard
// request, in a detached context and in the observers' — and returns "" for a
// nil context, a context no request made and an App without the feature.
func TestRequestID_Context(t *testing.T) {
	t.Run("no request", func(t *testing.T) {
		var nilCtx context.Context
		if id := credo.RequestID(nilCtx); id != "" {
			t.Fatalf("RequestID(nil) = %q, want \"\"", id)
		}
		if id := credo.RequestID(t.Context()); id != "" {
			t.Fatalf("RequestID(a context no request made) = %q, want \"\"", id)
		}
	})

	t.Run("feature off", func(t *testing.T) {
		app := mustNew(t)
		id := "unset"
		app.GET("/x", func(c *credo.Context) error {
			id = credo.RequestID(c.Context())
			return c.Response().NoContent(http.StatusNoContent)
		})
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
		if id != "" {
			t.Fatalf("RequestID without UseRequestID = %q, want \"\"", id)
		}
	})

	t.Run("every layer", func(t *testing.T) {
		app := mustNew(t)
		app.UseRequestID()
		seen := map[string]string{}
		record := func(where string, ctx context.Context) { seen[where] = credo.RequestID(ctx) }
		app.AddObserver(observerFunc(func(ex *credo.Exchange) {
			record("observer", ex.Context())
			seen["Exchange.RequestID"] = ex.RequestID()
		}))
		app.PreRouting(func(next credo.Handler) credo.Handler {
			return func(c *credo.Context) error {
				record("first PreRouting middleware", c.Context())
				return next(c)
			}
		})
		app.Middleware(
			credo.WrapStdMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					record("wrapped stdlib middleware", r.Context())
					next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), withinKey{}, "std")))
				})
			}),
			middleware.Timeout(middleware.TimeoutConfig{Timeout: time.Minute}),
		)
		app.GET("/x", func(c *credo.Context) error {
			seen["Context.RequestID"] = c.RequestID()
			record("handler", c.Context())
			ctx, cancel := context.WithCancel(c.Context())
			defer cancel()
			_ = c.Within(ctx, func(c *credo.Context) error {
				record("scope", c.Context())
				return nil
			})
			record("standard request", c.Request().Std().Context())
			record("detached", context.WithoutCancel(c.Context()))
			return c.Response().NoContent(http.StatusNoContent)
		})
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		want := w.Header().Get("X-Request-Id")
		if want == "" {
			t.Fatal("the response carries no request ID")
		}
		for _, where := range []string{
			"first PreRouting middleware", "wrapped stdlib middleware", "Context.RequestID", "handler",
			"scope", "standard request", "detached", "observer", "Exchange.RequestID",
		} {
			if got := seen[where]; got != want {
				t.Errorf("%s: RequestID = %q, want the response's %q", where, got, want)
			}
		}
	})

	t.Run("the router's own 404", func(t *testing.T) {
		app := mustNew(t)
		app.UseRequestID()
		var got string
		app.PreRouting(func(next credo.Handler) credo.Handler {
			return func(c *credo.Context) error {
				got = credo.RequestID(c.Context())
				return next(c)
			}
		})
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/none", nil))
		if w.Code != http.StatusNotFound || got == "" || got != w.Header().Get("X-Request-Id") {
			t.Fatalf("status %d, PreRouting read %q, response header %q", w.Code, got, w.Header().Get("X-Request-Id"))
		}
	})

	t.Run("the client's ID", func(t *testing.T) {
		app := mustNew(t)
		app.UseRequestID()
		var got string
		app.GET("/x", func(c *credo.Context) error {
			got = credo.RequestID(c.Context())
			return c.Response().NoContent(http.StatusNoContent)
		})
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("X-Request-Id", "client-id-1")
		app.ServeHTTP(httptest.NewRecorder(), req)
		if got != "client-id-1" {
			t.Fatalf("RequestID = %q, want the client's client-id-1", got)
		}
	})
}

// TestRequestID_MountedApp: a mounted Credo App reads its parent's request ID
// through RequestID and Context.RequestID alike; one that installs the feature
// itself issues its own, which both accessors read.
func TestRequestID_MountedApp(t *testing.T) {
	for _, own := range []bool{false, true} {
		name := "child without the feature"
		if own {
			name = "child with its own feature"
		}
		t.Run(name, func(t *testing.T) {
			child := mustNew(t)
			if own {
				child.UseRequestID()
			}
			var fromCtx, fromMethod string
			child.GET("/x", func(c *credo.Context) error {
				fromCtx = credo.RequestID(c.Context())
				fromMethod = c.RequestID()
				return c.Response().NoContent(http.StatusNoContent)
			})
			parent := mustNew(t)
			parent.UseRequestID()
			var parentID string
			parent.Middleware(func(next credo.Handler) credo.Handler {
				return func(c *credo.Context) error {
					parentID = c.RequestID()
					return next(c)
				}
			})
			parent.Mount("/child", child)
			w := httptest.NewRecorder()
			parent.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/child/x", nil))
			if w.Code != http.StatusNoContent || parentID == "" {
				t.Fatalf("status %d, parent ID %q", w.Code, parentID)
			}
			if fromCtx != fromMethod {
				t.Fatalf("the child's RequestID(ctx) %q and c.RequestID() %q disagree", fromCtx, fromMethod)
			}
			if own != (fromCtx != parentID) {
				t.Fatalf("own feature %v: the child read %q, the parent issued %q", own, fromCtx, parentID)
			}
		})
	}
}
