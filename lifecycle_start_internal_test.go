package credo

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/credo-go/credo/internal/di"
)

// planPart is a component that counts its builds and its Start calls.
type planPart struct{ starts *atomic.Int32 }

func (p *planPart) Start(context.Context) error {
	p.starts.Add(1)
	return nil
}

func (*planPart) Shutdown(context.Context) error { return nil }

// TestStartWalk_UnplacedUnitsFailTheStart: a start plan that cannot place a
// unit fails the start before the tier's first build, with one entry named
// for the earliest registered unit it cannot place, whose error names them
// all; nothing is built or started, and the App is stopped. No registration
// made through the App reaches it, so the units and the edges that close the
// cycle are added to the container directly.
func TestStartWalk_UnplacedUnitsFailTheStart(t *testing.T) {
	app, err := New()
	if err != nil {
		t.Fatal(err)
	}
	var builds, starts atomic.Int32
	part := func() *planPart {
		builds.Add(1)
		return &planPart{starts: &starts}
	}
	a, err := app.container.Manage(part, di.Options{Name: "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := app.container.Manage(part, di.Options{Name: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.container.AddEdge(a, b); err != nil {
		t.Fatal(err)
	}
	if err := app.container.AddEdge(b, a); err != nil {
		t.Fatal(err)
	}
	le, ok := errors.AsType[*LifecycleError](app.Start(t.Context()))
	if !ok {
		t.Fatal("Start() did not return a *LifecycleError")
	}
	const want = "di: the start plan cannot place Manage(a) and Manage(b): each depends on another of them, so " +
		"none of them can start first; remove one of the dependencies between them"
	if len(le.Entries) != 1 {
		t.Fatalf("entries = %v, want one", le.Entries)
	}
	e := le.Entries[0]
	if e.Name != "a" || e.Tier != TierInternal || e.Phase != PhaseStart || e.Outcome != OutcomeFailed ||
		e.Err == nil || e.Err.Error() != want {
		t.Fatalf("entry = %+v\nwant a, internal, a start failure %q", e, want)
	}
	if builds.Load() != 0 || starts.Load() != 0 {
		t.Errorf("builds = %d, starts = %d, want none", builds.Load(), starts.Load())
	}
	if got := app.State(); got != StateStopped {
		t.Errorf("State() = %s, want %s", got, StateStopped)
	}
}
