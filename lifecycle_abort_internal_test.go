package credo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// abortPart is a component handed to the App before the start phase; it
// counts its teardowns.
type abortPart struct{ stops *atomic.Int32 }

func (p *abortPart) Shutdown(context.Context) error {
	p.stops.Add(1)
	return nil
}

// abortMissing is provided by nothing, so a constructor that takes it fails
// Finalize.
type abortMissing struct{}

type abortNeedsMissing struct{}

// abortPosition is where a start phase fails before anything started. serve
// registers what the failure needs and runs the entry point; block holds it at
// the position until the test releases it.
type abortPosition struct {
	name  string
	serve func(app *App, block func()) error
	isErr func(error) bool
}

func abortPositions() []abortPosition {
	errPreflight := errors.New("preflight failed")
	errListen := errors.New("listen failed")
	return []abortPosition{
		{
			name: "preparation",
			serve: func(app *App, block func()) error {
				app.Provide(func(*abortMissing) *abortNeedsMissing { return &abortNeedsMissing{} })
				prepare := app.lifecycle.deps.prepare
				app.lifecycle.deps.prepare = func(entry string) *preparation {
					block()
					return prepare(entry)
				}
				return app.Start(context.Background())
			},
			isErr: func(err error) bool { return err != nil && strings.Contains(err.Error(), "missing dependency") },
		},
		{
			name: "preflight",
			serve: func(app *App, block func()) error {
				return app.lifecycle.serve(context.Background(), "RunContext",
					func() error { block(); return errPreflight }, nil, nil, "")
			},
			isErr: func(err error) bool { return errors.Is(err, errPreflight) },
		},
		{
			name: "listen",
			serve: func(app *App, block func()) error {
				return app.lifecycle.serve(context.Background(), "RunContext", nil,
					func(*http.Server) (net.Listener, error) { block(); return nil, errListen }, nil, "")
			},
			isErr: func(err error) bool { return errors.Is(err, errListen) },
		},
	}
}

// TestAbortClaim_ShutdownDuringFailingStart: a Shutdown that interrupts the
// start phase before a preparation, preflight or listen failure ends the App
// stopped. The rollback stops what bootstrap built and runs the stop hooks
// once, Shutdown returns nil after the clean rollback, the entry point returns
// its failure, and a start requested while the rollback runs or after it is
// refused.
func TestAbortClaim_ShutdownDuringFailingStart(t *testing.T) {
	for _, pos := range abortPositions() {
		t.Run(pos.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				app, err := New()
				if err != nil {
					t.Fatal(err)
				}
				var stops, hooks atomic.Int32
				var duringRollback error
				app.ProvideValue(&abortPart{stops: &stops})
				app.OnStop(func(context.Context) error {
					hooks.Add(1)
					duringRollback = app.Start(context.Background())
					return nil
				})

				release := make(chan struct{})
				served := make(chan error, 1)
				go func() { served <- pos.serve(app, func() { <-release }) }()
				synctest.Wait()

				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				shutdown := make(chan error, 1)
				go func() { shutdown <- app.Shutdown(ctx) }()
				synctest.Wait()
				close(release)

				if err := <-served; !pos.isErr(err) {
					t.Errorf("entry point = %v, want its %s failure", err, pos.name)
				}
				if err := <-shutdown; err != nil {
					t.Errorf("Shutdown() = %v, want nil after a clean rollback", err)
				}
				if got := app.State(); got != StateStopped {
					t.Errorf("State() = %q, want %q", got, StateStopped)
				}
				if got := stops.Load(); got != 1 {
					t.Errorf("component torn down %d times, want 1", got)
				}
				if got := hooks.Load(); got != 1 {
					t.Errorf("stop hook ran %d times, want 1", got)
				}
				if duringRollback == nil || !strings.Contains(duringRollback.Error(), "after shutdown") {
					t.Errorf("App.Start() during the rollback = %v, want the refusal after shutdown", duringRollback)
				}
				if err := app.Start(context.Background()); err == nil ||
					!strings.Contains(err.Error(), "after shutdown") {
					t.Errorf("App.Start() after the rollback = %v, want the refusal after shutdown", err)
				}
			})
		})
	}
}

// TestAbortClaim_FailingStartWithoutShutdown: the same failures with no
// shutdown requested give the slot back to building and stop nothing.
func TestAbortClaim_FailingStartWithoutShutdown(t *testing.T) {
	for _, pos := range abortPositions() {
		t.Run(pos.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				app, err := New()
				if err != nil {
					t.Fatal(err)
				}
				var stops, hooks atomic.Int32
				app.ProvideValue(&abortPart{stops: &stops})
				app.OnStop(func(context.Context) error {
					hooks.Add(1)
					return nil
				})

				if err := pos.serve(app, func() {}); !pos.isErr(err) {
					t.Errorf("entry point = %v, want its %s failure", err, pos.name)
				}
				if got := app.State(); got != StateBuilding {
					t.Errorf("State() = %q, want %q", got, StateBuilding)
				}
				if stops.Load() != 0 || hooks.Load() != 0 {
					t.Errorf("teardowns = %d, stop hooks = %d, want none before Shutdown", stops.Load(), hooks.Load())
				}
				if err := app.Shutdown(context.Background()); err != nil {
					t.Errorf("bootstrap Shutdown() = %v", err)
				}
				if stops.Load() != 1 || hooks.Load() != 1 {
					t.Errorf("after Shutdown: teardowns = %d, stop hooks = %d, want 1 each", stops.Load(), hooks.Load())
				}
			})
		})
	}
}
