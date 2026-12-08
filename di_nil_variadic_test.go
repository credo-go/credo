package credo_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

type nilBuilt struct{}

type nilComponent struct{}

func (*nilComponent) Shutdown(context.Context) error { return nil }

// ProvideValue refuses a nil that no consumer can use — an interface, a
// pointer, a func, a chan — and accepts a nil slice or map, an empty value.
func TestProvideValue_RefusesUnusableNil(t *testing.T) {
	const remedy = ", which no consumer can use; pass a value, or bind a constructor that builds one"
	tests := []struct {
		name string
		bind func(app *credo.App)
		want string
	}{
		{"interface", func(app *credo.App) { app.ProvideValue[io.Reader](nil) },
			"credo: App.ProvideValue[io.Reader]: the value is a nil io.Reader" + remedy},
		{"pointer", func(app *credo.App) { app.ProvideValue((*nilBuilt)(nil)) },
			"credo: App.ProvideValue[*credo_test.nilBuilt]: the value is a nil *credo_test.nilBuilt" + remedy},
		{"func", func(app *credo.App) { app.ProvideValue((func() string)(nil)) },
			"credo: App.ProvideValue[func() string]: the value is a nil func() string" + remedy},
		{"chan", func(app *credo.App) { app.ProvideValue((chan int)(nil)) },
			"credo: App.ProvideValue[chan int]: the value is a nil chan int" + remedy},
		{"component handed to Manage", func(app *credo.App) { app.Manage((*nilComponent)(nil)) },
			"credo: App.Manage[*credo_test.nilComponent]: the component is a nil " +
				"*credo_test.nilComponent; pass the value, or a constructor that builds it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			if got := mustPanicMessage(t, func() { tt.bind(app) }); got != tt.want {
				t.Errorf("panic = %q\nwant    %q", got, tt.want)
			}
		})
	}

	t.Run("slice and map", func(t *testing.T) {
		app := mustNew(t)
		app.ProvideValue([]string(nil))
		app.ProvideValue(map[string]int(nil))
		if s, err := app.Resolve[[]string](); err != nil || s != nil {
			t.Errorf("Resolve[[]string] = %v, %v; want the nil slice", s, err)
		}
		if m, err := app.Resolve[map[string]int](); err != nil || m != nil {
			t.Errorf("Resolve[map[string]int] = %v, %v; want the nil map", m, err)
		}
	})
}

// A typed nil constructor is refused at the call, as an untyped nil is,
// rather than failing when the start or the first Resolve calls it.
func TestProvideAndManage_RefuseTypedNilConstructor(t *testing.T) {
	tests := []struct {
		name string
		bind func(app *credo.App)
		want string
	}{
		{"Provide", func(app *credo.App) { app.Provide((func() *nilBuilt)(nil)) },
			"credo: App.Provide[*credo_test.nilBuilt]: constructor must not be nil; " +
				"want func(dependencies...) T or func(dependencies...) (T, error), which binds T"},
		{"Manage", func(app *credo.App) { app.Manage((func() (*nilComponent, error))(nil)) },
			"credo: App.Manage[func() (*credo_test.nilComponent, error)]: constructor must not be nil; " +
				"want a component value, or func(dependencies...) C or func(dependencies...) (C, error) " +
				"for a component type C"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			if got := mustPanicMessage(t, func() { tt.bind(app) }); got != tt.want {
				t.Errorf("panic = %q\nwant    %q", got, tt.want)
			}
		})
	}
}

type runSlice []string

func (runSlice) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// A worker follows the binding's rule: a nil slice whose type has Run is an
// empty value and is accepted, and a nil pointer is refused.
func TestWorkers_NilRuleMatchesBindings(t *testing.T) {
	app := mustNew(t)
	app.Workers().Continuous("slice", runSlice(nil))
	const want = `credo: Workers.Continuous("ptr"): the worker is nil; pass a value with a Run method`
	if got := mustPanicMessage(t, func() {
		app.Workers().Continuous("ptr", (*testWorkerPtr)(nil))
	}); got != want {
		t.Errorf("panic = %q\nwant    %q", got, want)
	}
}

type testWorkerPtr struct{}

func (*testWorkerPtr) Run(context.Context) error { return nil }

type nilConsumer struct{ r io.Reader }

// A constructor that returns a nil fails its build, naming the binding, for
// its own Resolve and for a consumer's, where the consumer's build panicked.
func TestProvide_NilConstructorResultFailsTheBuild(t *testing.T) {
	t.Run("pointer", func(t *testing.T) {
		app := mustNew(t)
		app.Provide(func() *nilBuilt { return nil })
		_, err := app.Resolve[*nilBuilt]()
		const want = "di: constructing *credo_test.nilBuilt: the constructor returned a nil *credo_test.nilBuilt; " +
			"return a value, or an error"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Resolve = %v, want %q", err, want)
		}
	})
	t.Run("interface, through a consumer", func(t *testing.T) {
		app := mustNew(t)
		app.Provide(func() io.Reader { return nil })
		app.Provide(func(r io.Reader) *nilConsumer { return &nilConsumer{r: r} })
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("Resolve panicked: %v", r)
				}
			}()
			_, err = app.Resolve[*nilConsumer]()
		}()
		const want = "the constructor returned a nil io.Reader; return a value, or an error"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Resolve = %v, want %q", err, want)
		}
	})
	t.Run("a constructor handed to Manage", func(t *testing.T) {
		app := mustNew(t)
		app.Manage(func() *nilComponent { return nil })
		err := app.Start(t.Context())
		le, ok := errors.AsType[*credo.LifecycleError](err)
		if !ok || len(le.Entries) != 1 || le.Entries[0].Name != "*credo_test.nilComponent" ||
			le.Entries[0].Outcome != credo.OutcomeFailed ||
			!strings.Contains(err.Error(), "the constructor returned a nil *credo_test.nilComponent") {
			t.Errorf("Start = %v, want the managed constructor's nil result", err)
		}
	})
}

type (
	variadicHandler interface{ Handle() string }
	variadicA       struct{}
	variadicB       struct{}
	variadicSet     struct{ names []string }
	anyHolder       struct{ n int }
)

func (*variadicA) Handle() string { return "a" }
func (*variadicB) Handle() string { return "b" }

func newVariadicSet(hs ...variadicHandler) *variadicSet {
	s := &variadicSet{}
	for _, h := range hs {
		s.names = append(s.names, h.Handle())
	}
	return s
}

// A variadic constructor is called with its last parameter the collection,
// as the worker forms call it: ...I receives the BindMany entries of I, or
// none, and ...any receives no element.
func TestProvide_VariadicConstructor(t *testing.T) {
	t.Run("with entries", func(t *testing.T) {
		app := mustNew(t)
		app.ProvideValue(&variadicA{})
		app.ProvideValue(&variadicB{})
		app.BindMany[variadicHandler, *variadicA]()
		app.BindMany[variadicHandler, *variadicB]()
		app.Provide(newVariadicSet)
		s, err := app.Resolve[*variadicSet]()
		if err != nil || strings.Join(s.names, ",") != "a,b" {
			t.Fatalf("Resolve = %+v, %v; want a,b", s, err)
		}
	})
	t.Run("without entries", func(t *testing.T) {
		app := mustNew(t)
		app.Provide(newVariadicSet)
		s, err := app.Resolve[*variadicSet]()
		if err != nil || len(s.names) != 0 {
			t.Fatalf("Resolve = %+v, %v; want no handler", s, err)
		}
	})
	t.Run("any", func(t *testing.T) {
		app := mustNew(t)
		app.Provide(func(xs ...any) *anyHolder { return &anyHolder{n: len(xs)} })
		h, err := app.Resolve[*anyHolder]()
		if err != nil || h.n != 0 {
			t.Fatalf("Resolve = %+v, %v; want no element", h, err)
		}
	})
}
