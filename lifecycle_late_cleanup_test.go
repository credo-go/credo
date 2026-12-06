package credo_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// lateComp is a component whose construction the test holds until the
// shutdown's deadline has passed, and which counts its teardowns.
type lateComp struct{ shutdowns *atomic.Int32 }

func (c *lateComp) Shutdown(context.Context) error {
	c.shutdowns.Add(1)
	return nil
}

// lateApp returns an App whose *lateComp constructor signals started and
// then returns once release is closed.
func lateApp(t *testing.T, started chan<- struct{}, release <-chan struct{}, shutdowns *atomic.Int32) *credo.App {
	t.Helper()
	app := mustNew(t)
	app.Provide(func() *lateComp {
		close(started)
		<-release
		return &lateComp{shutdowns: shutdowns}
	})
	return app
}

// checkLateReport checks the error of a shutdown whose deadline passed while
// the *lateComp construction was in flight: the construction is reported
// abandoned with the deadline as the cause, and the value, built after the
// deadline, is torn down once by the late cleanup.
func checkLateReport(t *testing.T, err error, shutdowns *atomic.Int32) {
	t.Helper()
	le, ok := errors.AsType[*credo.LifecycleError](err)
	if !ok {
		t.Fatalf("error = %v, want a *LifecycleError for the construction left behind", err)
	}
	if !errors.Is(le.Cause, context.DeadlineExceeded) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cause = %v, want the deadline", le.Cause)
	}
	var found bool
	for _, e := range le.Entries {
		if e.Name != "*credo_test.lateComp" {
			continue
		}
		found = true
		if e.Outcome != credo.OutcomeAbandoned || e.Phase != credo.PhaseShutdown {
			t.Errorf("entry = %+v, want an abandoned shutdown", e)
		}
	}
	if !found {
		t.Errorf("entries %v name no *credo_test.lateComp", le.Entries)
	}
	deadline := time.Now().Add(2 * time.Second)
	for shutdowns.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if n := shutdowns.Load(); n != 1 {
		t.Errorf("late teardowns = %d, want 1", n)
	}
}

// A construction that completes after the drain deadline is reported as
// abandoned, with the deadline as the cause, whether the report is taken
// while it runs or after its late cleanup began: a bootstrap shutdown never
// reports a graceful success for it.
func TestShutdown_LateConstructionIsReported(t *testing.T) {
	for range 20 {
		t.Run("bootstrap", func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var shutdowns atomic.Int32
			app := lateApp(t, started, release, &shutdowns)
			go func() { _, _ = app.Resolve[*lateComp]() }()
			<-started

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			defer cancel()
			context.AfterFunc(ctx, func() { close(release) })
			checkLateReport(t, app.Shutdown(ctx), &shutdowns)
		})
	}
}

// The rollback of an interrupted start reports a construction in flight past
// its deadline the same way, through the entry point that started the App:
// an OnStart hook starts the construction on another goroutine and waits for
// the interruption, so the rollback finds it running.
func TestShutdown_LateConstructionInRollbackIsReported(t *testing.T) {
	for range 20 {
		t.Run("rollback", func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var shutdowns atomic.Int32
			app := lateApp(t, started, release, &shutdowns)
			app.OnStart(func(ctx context.Context) error {
				go func() { _, _ = app.Resolve[*lateComp]() }()
				<-started
				<-ctx.Done()
				return ctx.Err()
			})
			startErr := make(chan error, 1)
			go func() { startErr <- app.Start(t.Context()) }()
			<-started

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			defer cancel()
			context.AfterFunc(ctx, func() { close(release) })
			if err := app.Shutdown(ctx); err == nil {
				t.Error("Shutdown = nil, want the rollback's failure or its deadline")
			}
			checkLateReport(t, <-startErr, &shutdowns)
		})
	}
}
