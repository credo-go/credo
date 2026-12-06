package credo_test

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/credo-go/credo"
)

// panickingFS is an fs.FS whose Open panics.
type panickingFS struct{}

func (panickingFS) Open(string) (fs.File, error) { panic("locale source broke") }

// stepRollbackComp counts its teardowns, to show the rollback ran.
type stepRollbackComp struct{ shutdowns *atomic.Int32 }

func (c *stepRollbackComp) Shutdown(context.Context) error { c.shutdowns.Add(1); return nil }

// A framework start step that panics — the i18n catalogs read from an fs.FS
// whose Open panics — fails the start with the step's entry, panicked, and
// the rollback runs, where the panic ended the process.
func TestStart_FrameworkStepPanicFailsTheStart(t *testing.T) {
	logs := &syncBuffer{}
	app := mustNew(t, credo.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	app.UseI18n(credo.I18nConfig{DirFS: panickingFS{}})
	var shutdowns, stops atomic.Int32
	app.ProvideValue(&stepRollbackComp{shutdowns: &shutdowns})
	app.OnStop(func(context.Context) error { stops.Add(1); return nil })

	err := callRecovering(t, "Start", func() error { return app.Start(t.Context()) })
	le, ok := errors.AsType[*credo.LifecycleError](err)
	if !ok {
		t.Fatalf("Start = %v, want a *LifecycleError", err)
	}
	if len(le.Entries) != 1 {
		t.Fatalf("entries = %v, want the step's alone", le.Entries)
	}
	e := le.Entries[0]
	if e.Name != "i18n" || e.Outcome != credo.OutcomePanicked || e.Phase != credo.PhaseStart ||
		e.Tier != credo.TierInternal {
		t.Errorf("entry = %+v, want i18n (internal) start panicked", e)
	}
	if e.Err == nil || e.Err.Error() != "panic: locale source broke" {
		t.Errorf("entry error = %v, want %q", e.Err, "panic: locale source broke")
	}
	if strings.Contains(err.Error(), "<nil>") {
		t.Errorf("Start error %q names a nil type", err)
	}
	if shutdowns.Load() != 1 || stops.Load() != 1 {
		t.Errorf("rollback: %d teardowns, %d stop hooks; want 1 and 1", shutdowns.Load(), stops.Load())
	}
	if got := app.State(); got != credo.StateStopped {
		t.Errorf("State = %s, want stopped", got)
	}

	recs := hookPanicRecords(t, logs, "credo: framework start step panic")
	if len(recs) != 1 {
		t.Fatalf("got %d step panic records, want 1:\n%s", len(recs), logs.String())
	}
	rec := recs[0]
	if rec["level"] != "ERROR" || rec["step"] != "i18n" || rec["panic"] != "locale source broke" {
		t.Errorf("record = %v, want an ERROR naming the step and the panic", rec)
	}
	if stack, _ := rec["stack"].(string); !strings.Contains(stack, "goroutine") {
		t.Errorf("stack = %q, want a goroutine stack", stack)
	}
}
