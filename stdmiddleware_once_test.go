package credo_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/credo-go/credo"
)

// hiddenWriter wraps a writer without an Unwrap method.
type hiddenWriter struct{ http.ResponseWriter }

// openWriter wraps a writer and says so.
type openWriter struct{ http.ResponseWriter }

func (w openWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// The middleware is built once, so the state in its closure outlives a request
// and is shared by every route the value is attached to.
func TestWrapStdMiddleware_BuiltOnce(t *testing.T) {
	built := 0
	limit := credo.WrapStdMiddleware(func(next http.Handler) http.Handler {
		built++
		allowed := 3
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if allowed == 0 {
				http.Error(w, "limited", http.StatusTooManyRequests)
				return
			}
			allowed--
			next.ServeHTTP(w, r)
		})
	})
	if built != 1 {
		t.Fatalf("built %d times when wrapped, want 1", built)
	}

	app := mustNew(t)
	app.GET("/a", nilHandler).Middleware(limit)
	app.GET("/b", nilHandler).Middleware(limit)
	var passed int
	for i := range 20 {
		if w := serve(t, app, http.MethodGet, []string{"/a", "/b"}[i%2]); w.Code == http.StatusOK {
			passed++
		}
	}
	if built != 1 || passed != 3 {
		t.Errorf("built %d times and passed %d of 20, want 1 and 3", built, passed)
	}
}

// Every concurrent request keeps its own Context, chain, writer and error,
// whatever the middleware replaces on the way, in one App and in a mounted one.
func TestWrapStdMiddleware_ConcurrentRequests(t *testing.T) {
	type spanKey struct{}
	replace := map[string]credo.StdMiddleware{
		"nothing": func(next http.Handler) http.Handler { return next },
		"context": func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), spanKey{}, 1)))
			})
		},
		"writer": func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(hiddenWriter{w}, r) })
		},
		"context and writer": func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(hiddenWriter{w}, r.WithContext(context.WithValue(r.Context(), spanKey{}, 1)))
			})
		},
		"unrelated context": func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(context.Background()))
			})
		},
		"unrelated context, open writer": func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(openWriter{openWriter{w}}, r.WithContext(context.Background()))
			})
		},
	}
	for name, m := range replace {
		t.Run(name, func(t *testing.T) {
			wrapped := credo.WrapStdMiddleware(m)
			handler := func(c *credo.Context) error {
				id := c.Request().RouteParam("id")
				if strings.HasSuffix(id, "7") {
					return credo.NewHTTPError(http.StatusConflict).WithMessage("no " + id)
				}
				return c.Response().Text(http.StatusOK, "ok "+id)
			}
			child := mustNew(t)
			child.Middleware(wrapped, wrapped)
			child.GET("/{id}", handler)
			app := mustNew(t)
			app.PreRouting(wrapped) // the same value twice in one chain, and in the child
			app.Middleware(wrapped)
			app.GET("/{id}", handler)
			app.Mount("/m", child)

			var wg sync.WaitGroup
			for i := range 200 {
				wg.Go(func() {
					id := fmt.Sprint(i)
					path := []string{"/", "/m/"}[i%2] + id
					w := httptest.NewRecorder()
					app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
					want, body := http.StatusOK, "ok "+id
					if strings.HasSuffix(id, "7") {
						want, body = http.StatusConflict, `"message":"no `+id+`"`
					}
					if w.Code != want || !strings.Contains(w.Body.String(), body) {
						t.Errorf("GET %s = %d %q, want %d with %q", path, w.Code, w.Body.String(), want, body)
					}
				})
			}
			wg.Wait()
		})
	}
}

func hideRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(hiddenWriter{w}, r.WithContext(context.Background()))
	})
}

// A middleware that hides the request it runs for fails the request by name;
// the handlers after it never run on another request's state.
func TestWrapStdMiddleware_HiddenRequestFails(t *testing.T) {
	const want = "credo_test.hideRequest passed on a request whose context does not derive from the one it was given, " +
		"and a ResponseWriter whose Unwrap method does not lead to the one it was given, so the handlers after it cannot be found; " +
		"derive the context from r.Context(), or give the writer an Unwrap method"
	outer := credo.WrapStdMiddleware(func(next http.Handler) http.Handler { return next })
	var panicked atomic.Value
	app := mustNew(t)
	app.GET("/x", func(*credo.Context) error {
		t.Error("the handler ran")
		return nil
	}).Middleware(outer, func(next credo.Handler) credo.Handler {
		return func(c *credo.Context) error {
			defer func() {
				v := recover()
				panicked.Store(fmt.Sprint(v))
				panic(v)
			}()
			return next(c)
		}
	}, credo.WrapStdMiddleware(hideRequest))

	if w := serve(t, app, http.MethodGet, "/x"); w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if got, _ := panicked.Load().(string); !strings.HasSuffix(got, want) {
		t.Errorf("panic = %q, want it to end with %q", got, want)
	}
}

func TestWrapStdMiddleware_NilPanics(t *testing.T) {
	defer func() {
		if got := recover(); got != "credo: WrapStdMiddleware: nil middleware" {
			t.Errorf("panic = %v", got)
		}
	}()
	credo.WrapStdMiddleware(nil)
}

// A middleware that calls next again, as a retry does, runs the chain again.
func TestWrapStdMiddleware_NextTwice(t *testing.T) {
	twice := credo.WrapStdMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			next.ServeHTTP(w, r.WithContext(context.WithoutCancel(r.Context())))
		})
	})
	runs := 0
	app := mustNew(t)
	app.GET("/x", func(c *credo.Context) error {
		runs++
		if runs == 1 {
			return nil
		}
		return c.Response().Text(http.StatusOK, "second")
	}).Middleware(twice, twice)
	if w := serve(t, app, http.MethodGet, "/x"); runs != 4 || w.Code != http.StatusOK {
		t.Errorf("runs = %d, status = %d", runs, w.Code)
	}
}

// What a middleware changes on the request it was given, as one that sets
// RemoteAddr does, stays on the request for the layers outside it.
func TestWrapStdMiddleware_InPlaceChangeStays(t *testing.T) {
	app := mustNew(t)
	var peer string
	app.AddObserver(observerFunc(func(ex *credo.Exchange) { peer = ex.PeerAddr() }))
	app.PreRouting(credo.WrapStdMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = "192.0.2.77:1"
			next.ServeHTTP(w, r)
		})
	}))
	app.GET("/x", func(c *credo.Context) error {
		return c.Response().Text(http.StatusOK, c.Request().RealIP())
	})
	if w := serve(t, app, http.MethodGet, "/x"); w.Body.String() != "192.0.2.77" || !strings.HasPrefix(peer, "192.0.2.77") {
		t.Errorf("the handler saw %q and the observer %q, want the changed address", w.Body.String(), peer)
	}
}
