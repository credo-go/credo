package credo_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
)

func TestReloadTracer(t *testing.T) {
	logs := newCtxRecords()
	f := newReloadFixture(t, "a: 1\n", credo.WithLogger(slog.New(logs)))
	type end struct {
		res    config.ReloadResult
		err    error
		logged bool
	}
	var ends []end
	f.app.UseReloadTracer(func(ctx context.Context) (context.Context, func(config.ReloadResult, error)) {
		if ctx.Value(runSpanKey{}) != nil {
			t.Error("the tracer's context already holds a span")
		}
		return context.WithValue(ctx, runSpanKey{}, "span"), func(res config.ReloadResult, err error) {
			_, logged := logs.find("credo: reload complete")
			ends = append(ends, end{res, err, logged})
		}
	})
	fail := errors.New("callback")
	var callbackSpan any
	f.onChange(t, func(ctx context.Context) error {
		callbackSpan = ctx.Value(runSpanKey{})
		credo.Logger(ctx).InfoContext(ctx, "applied")
		return fail
	})

	if _, err := f.app.Reload(t.Context()); err == nil || len(ends) != 0 {
		t.Fatalf("a reload of an App that does not run: %v, traced %d times", err, len(ends))
	}
	f.start(t)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.app.Reload(ended); err == nil || len(ends) != 0 {
		t.Fatalf("a reload whose context has ended: %v, traced %d times", err, len(ends))
	}

	res, err := f.app.Reload(t.Context())
	if !errors.Is(err, fail) || len(ends) != 1 {
		t.Fatalf("Reload = %v, traced %d times", err, len(ends))
	}
	if e := ends[0]; !e.res.Published || len(e.res.Replaced) != len(res.Replaced) || !errors.Is(e.err, fail) || !e.logged {
		t.Errorf("end saw %+v", e)
	}
	if callbackSpan != "span" {
		t.Errorf("the callback's context holds %v", callbackSpan)
	}
	for _, msg := range []string{"applied", "credo: reload callback failed", "credo: reload complete"} {
		if rec, ok := logs.find(msg); !ok || rec.span != "span" {
			t.Errorf("record %q: found %v, span %q", msg, ok, rec.span)
		}
	}

	f.rewrite(t, "a: not a number\n")
	if _, err := f.app.Reload(t.Context()); err == nil || len(ends) != 2 || ends[1].res.Published || ends[1].err == nil {
		t.Errorf("an aborted reload: %v, end saw %+v", err, ends[1:])
	}
}

func TestReloadTracer_NilContextAndEnd(t *testing.T) {
	f := newReloadFixture(t, "a: 1\n")
	calls := 0
	f.app.UseReloadTracer(func(context.Context) (context.Context, func(config.ReloadResult, error)) {
		calls++
		return nil, nil
	})
	ran := false
	f.onChange(t, func(ctx context.Context) error {
		ran = ctx != nil && ctx.Err() == nil
		return nil
	})
	f.start(t)
	if _, err := f.app.Reload(t.Context()); err != nil || !ran || calls != 1 {
		t.Fatalf("Reload = %v, callback ran with a context: %v, tracer called %d times", err, ran, calls)
	}
}

func TestReloadTracer_PanicIsContained(t *testing.T) {
	for name, tracer := range map[string]credo.ReloadTracer{
		"tracer": func(context.Context) (context.Context, func(config.ReloadResult, error)) { panic("tracer") },
		"end": func(ctx context.Context) (context.Context, func(config.ReloadResult, error)) {
			return ctx, func(config.ReloadResult, error) { panic("end") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReloadFixture(t, "a: 1\n")
			f.app.UseReloadTracer(tracer)
			ran := false
			f.onChange(t, func(context.Context) error { ran = true; return nil })
			f.start(t)
			if res, err := f.app.Reload(t.Context()); err != nil || !res.Published || !ran {
				t.Errorf("Reload = %+v, %v; callback ran: %v", res, err, ran)
			}
			if log := f.logs.String(); !strings.Contains(log, `msg="credo: reload tracer panicked" panic=`+name) {
				t.Errorf("no record of the panic: %s", log)
			}
		})
	}
}

func TestUseReloadTracer_Misuse(t *testing.T) {
	noop := func(ctx context.Context) (context.Context, func(config.ReloadResult, error)) { return ctx, nil }
	expectPanicContaining(t, "credo: App.UseReloadTracer: nil tracer", func() { mustNew(t).UseReloadTracer(nil) })
	expectPanicContaining(t, "credo: App.UseReloadTracer called twice; install one tracer", func() {
		app := mustNew(t)
		app.UseReloadTracer(noop)
		app.UseReloadTracer(noop)
	})
	app := mustNew(t)
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	expectPanicContaining(t, "credo: App.UseReloadTracer called after app was compiled or shut down", func() {
		app.UseReloadTracer(noop)
	})
}
