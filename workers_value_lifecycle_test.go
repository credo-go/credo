package credo_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// lifeWorker is a worker with every lifecycle method: it counts its starts,
// readiness checks and teardowns, and records whether Run saw it started.
type lifeWorker struct {
	starts, readies, shutdowns atomic.Int32
	startedAtRun               atomic.Bool
	ran                        chan struct{}
	once                       sync.Once
	mu                         sync.Mutex
	order                      []string
}

func (w *lifeWorker) note(s string) {
	w.mu.Lock()
	w.order = append(w.order, s)
	w.mu.Unlock()
}

func (w *lifeWorker) Start(context.Context) error { w.starts.Add(1); return nil }
func (w *lifeWorker) Ready(context.Context) error { w.readies.Add(1); return nil }
func (w *lifeWorker) Shutdown(context.Context) error {
	w.shutdowns.Add(1)
	w.note("shutdown")
	return nil
}

func (w *lifeWorker) Run(ctx context.Context) error {
	w.startedAtRun.Store(w.starts.Load() == 1)
	w.once.Do(func() { close(w.ran) })
	<-ctx.Done()
	w.note("run returned")
	return nil
}

// startWorker has Start and Shutdown, readyWorker Ready and Shutdown.
type (
	startWorker struct{}
	readyWorker struct{}
)

func (startWorker) Run(context.Context) error      { return nil }
func (startWorker) Start(context.Context) error    { return nil }
func (startWorker) Shutdown(context.Context) error { return nil }
func (*readyWorker) Run(context.Context) error     { return nil }
func (*readyWorker) Ready(context.Context) error   { return nil }
func (*readyWorker) Shutdown(context.Context) error {
	return nil
}

// shutdownWorker has Shutdown alone; startOnlyWorker Start without Shutdown.
type (
	shutdownWorker  struct{ shutdowns atomic.Int32 }
	startOnlyWorker struct{}
)

func (*shutdownWorker) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (w *shutdownWorker) Shutdown(context.Context) error {
	w.shutdowns.Add(1)
	return nil
}
func (startOnlyWorker) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (startOnlyWorker) Start(context.Context) error   { return nil }

// A worker value handed in stays the caller's, so the App would run it and
// never call its Start or Ready: a value that is a component with either is
// refused, naming both remedies, which start it.
func TestWorkers_ValueWithStartOrReadyIsRefused(t *testing.T) {
	const remedy = "which the App calls only on a component it owns, and a worker value handed in stays " +
		"the caller's; bind it and register its run function "
	tests := []struct {
		name string
		w    any
		want string
	}{
		{"start and ready", &lifeWorker{}, "*credo_test.lifeWorker has Start and Ready, " + remedy +
			"(*credo_test.lifeWorker).Run, or register a constructor that returns it"},
		{"start", startWorker{}, "credo_test.startWorker has Start, " + remedy +
			"credo_test.startWorker.Run, or register a constructor that returns it"},
		{"ready", &readyWorker{}, "*credo_test.readyWorker has Ready, " + remedy +
			"(*credo_test.readyWorker).Run, or register a constructor that returns it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			msg := mustPanicMessage(t, func() { app.Workers().Continuous("relay", tt.w) })
			registerWant(t, msg, `credo: Workers.Continuous("relay"): `+tt.want)
			msg = mustPanicMessage(t, func() { app.Workers().Scheduled("relay", "@every 1s", tt.w) })
			registerWant(t, msg, `credo: Workers.Scheduled("relay"): `+tt.want)
			if _, ok := app.Workers().Lookup("relay"); ok {
				t.Error("a refused worker was registered")
			}
		})
	}
}

// A worker value with Shutdown alone is accepted and its Shutdown stays the
// caller's; a value with Start and no Shutdown is no component anywhere in
// the App, so it is accepted as well.
func TestWorkers_ValueWithoutStartOrReadyIsAccepted(t *testing.T) {
	app := mustNew(t)
	w := &shutdownWorker{}
	app.Workers().Continuous("relay", w)
	app.Workers().Continuous("plain", startOnlyWorker{})
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	if n := w.shutdowns.Load(); n != 0 {
		t.Errorf("the caller's Shutdown was called %d times, want 0", n)
	}
}

// Both remedies start the value before its loop, ask it for readiness, and
// stop the loop before tearing the value down.
func TestWorkers_ValueRemediesStartTheValue(t *testing.T) {
	tests := []struct {
		name     string
		register func(app *credo.App, w *lifeWorker)
	}{
		{"bound with its run function", func(app *credo.App, w *lifeWorker) {
			app.ProvideValue(w)
			app.Workers().Continuous("relay", (*lifeWorker).Run)
		}},
		{"a constructor", func(app *credo.App, w *lifeWorker) {
			app.Workers().Continuous("relay", func() *lifeWorker { return w })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t)
			app.UseHealth()
			w := &lifeWorker{ran: make(chan struct{})}
			tt.register(app, w)
			if err := app.Start(t.Context()); err != nil {
				t.Fatalf("Start = %v", err)
			}
			select {
			case <-w.ran:
			case <-time.After(5 * time.Second):
				t.Fatal("Run was not called")
			}
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
			if rec.Code != http.StatusOK || w.readies.Load() == 0 {
				t.Errorf("/ready = %d with %d readiness checks, want 200 after asking the value", rec.Code,
					w.readies.Load())
			}
			if err := app.Shutdown(t.Context()); err != nil {
				t.Fatalf("Shutdown = %v", err)
			}
			if w.starts.Load() != 1 || !w.startedAtRun.Load() || w.shutdowns.Load() != 1 {
				t.Errorf("starts %d, started at run %v, shutdowns %d; want 1, true, 1", w.starts.Load(),
					w.startedAtRun.Load(), w.shutdowns.Load())
			}
			if len(w.order) != 2 || w.order[0] != "run returned" {
				t.Errorf("order = %v, want the run to return before the teardown", w.order)
			}
		})
	}
}
