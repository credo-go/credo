package credo_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// TestKey_From: From reads the value a context carries under the key, and
// reports false for a nil context, an absent key, a nil interface value and a
// value of another type stored under the key.
func TestKey_From(t *testing.T) {
	k := credo.NewKey[string]("tenant")
	sameName := credo.NewKey[string]("tenant")
	errKey := credo.NewKey[error]("err")

	t.Run("nil context", func(t *testing.T) {
		var nilCtx context.Context
		if v, ok := k.From(nilCtx); ok || v != "" {
			t.Fatalf("From(nil) = %q, %v; want the zero value and false", v, ok)
		}
	})
	t.Run("absent key", func(t *testing.T) {
		if v, ok := k.From(t.Context()); ok || v != "" {
			t.Fatalf("From = %q, %v; want the zero value and false", v, ok)
		}
	})
	t.Run("present", func(t *testing.T) {
		if v, ok := k.From(k.With(t.Context(), "acme")); !ok || v != "acme" {
			t.Fatalf("From = %q, %v; want acme and true", v, ok)
		}
	})
	t.Run("another key with the same name", func(t *testing.T) {
		if v, ok := sameName.From(k.With(t.Context(), "acme")); ok {
			t.Fatalf("From read another key's value %q", v)
		}
	})
	t.Run("nil interface value", func(t *testing.T) {
		if v, ok := errKey.From(errKey.With(t.Context(), nil)); ok || v != nil {
			t.Fatalf("From = %v, %v; want nil and false", v, ok)
		}
		cause := errors.New("cause")
		if v, ok := errKey.From(errKey.With(t.Context(), cause)); !ok || !errors.Is(v, cause) {
			t.Fatalf("From = %v, %v; want the error and true", v, ok)
		}
	})
	t.Run("a value of another type under the key", func(t *testing.T) {
		ctx := context.WithValue(t.Context(), k, 42)
		if v, ok := k.From(ctx); ok || v != "" {
			t.Fatalf("From = %q, %v; want the zero value and false", v, ok)
		}
	})
}

// TestKey_With: With returns a context that carries the value and leaves its
// parent unchanged; a later With of the key wins; and a request whose
// context carries a value set with With hands it to Context.Get.
func TestKey_With(t *testing.T) {
	k := credo.NewKey[string]("tenant")

	parent := t.Context()
	ctx := k.With(parent, "acme")
	if _, ok := k.From(parent); ok {
		t.Fatal("With changed its parent")
	}
	if v, _ := k.From(k.With(ctx, "globex")); v != "globex" {
		t.Fatalf("From after a second With = %q, want globex", v)
	}
	if v, _ := k.From(ctx); v != "acme" {
		t.Fatalf("From of the first context = %q, want acme", v)
	}

	app := mustNew(t)
	var got []string
	app.PreRouting(credo.WrapStdMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v, _ := k.From(r.Context())
			got = append(got, "stdlib read "+v)
			next.ServeHTTP(w, r.WithContext(k.With(r.Context(), "set-by-stdlib")))
		})
	}))
	app.GET("/x", func(c *credo.Context) error {
		v, _ := c.Get(k)
		got = append(got, "handler read "+v)
		return c.Response().NoContent(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(k.With(req.Context(), "set-by-test"))
	app.ServeHTTP(httptest.NewRecorder(), req)
	want := "stdlib read set-by-test|handler read set-by-stdlib"
	if s := strings.Join(got, "|"); s != want {
		t.Fatalf("reads = %q, want %q", s, want)
	}
}

func TestKey_WithNilContextPanics(t *testing.T) {
	k := credo.NewKey[string]("tenant")
	defer func() {
		s, _ := recover().(string)
		if want := "credo: Key.With: nil context.Context"; !strings.HasPrefix(s, want) {
			t.Fatalf("panic = %q, want it to begin with %q", s, want)
		}
	}()
	var nilCtx context.Context
	_ = k.With(nilCtx, "acme")
}

// TestKey_FromReadsContextSet: a value Context.Set stored is read by From on
// c.Context() before a scope, inside it, in a nested scope and after it,
// together with a value set inside the scope; From agrees with Get, the
// standard request carries both, and so does the observers' context.
func TestKey_FromReadsContextSet(t *testing.T) {
	outer := credo.NewKey[string]("outer")
	inner := credo.NewKey[string]("inner")
	errKey := credo.NewKey[error]("err")
	app := mustNew(t)
	var problems []string
	check := func(where string, ctx context.Context, wantInner bool) {
		if v, ok := outer.From(ctx); !ok || v != "o" {
			problems = append(problems, where+": outer = "+v)
		}
		if v, ok := inner.From(ctx); ok != wantInner || (wantInner && v != "i") {
			problems = append(problems, where+": inner = "+v)
		}
	}
	app.AddObserver(observerFunc(func(ex *credo.Exchange) {
		check("observer", ex.Context(), true)
	}))
	app.GET("/x", func(c *credo.Context) error {
		c.Set(outer, "o")
		c.Set(errKey, nil)
		if _, ok := errKey.From(c.Context()); ok {
			problems = append(problems, "a nil interface value read as present")
		}
		check("before the scope", c.Context(), false)
		scoped := context.WithValue(c.Context(), withinKey{}, "scoped")
		_ = c.Within(scoped, func(c *credo.Context) error {
			check("inside the scope", c.Context(), false)
			c.Set(inner, "i")
			check("inside, after Set", c.Context(), true)
			return c.Within(context.WithValue(c.Context(), withinKey{}, "nested"), func(c *credo.Context) error {
				check("nested scope", c.Context(), true)
				return nil
			})
		})
		check("after the scope", c.Context(), true)
		check("standard request", c.Request().Std().Context(), true)
		v, _ := c.Get(inner)
		w, _ := inner.From(c.Context())
		if v != w {
			problems = append(problems, "Get and From disagree")
		}
		return c.Response().NoContent(http.StatusNoContent)
	})
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	for _, p := range problems {
		t.Error(p)
	}
}
