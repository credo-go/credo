package di_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/credo-go/credo/internal/di"
)

// events records lifecycle calls in order across components.
type events struct {
	mu  sync.Mutex
	log []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	e.log = append(e.log, s)
	e.mu.Unlock()
}

func (e *events) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.log)
}

// unitPool is a resource with Shutdown.
type unitPool struct {
	ev   *events
	name string
}

func (p *unitPool) Shutdown(context.Context) error { p.ev.add("shutdown " + p.name); return nil }

// unitRepo holds a pool and names it as its resource.
type unitRepo struct{ pool *unitPool }

func (r unitRepo) ResourceIdentity() any { return r.pool }

// unitRepoComp holds a pool, names it, and has its own Shutdown.
type unitRepoComp struct{ pool *unitPool }

func (r unitRepoComp) ResourceIdentity() any          { return r.pool }
func (r unitRepoComp) Shutdown(context.Context) error { return r.pool.Shutdown(context.Background()) }

// closeErrConn, closeVoidConn and closeCtxConn have the three Close shapes.
type closeErrConn struct{ ev *events }

func (c *closeErrConn) Close() error { c.ev.add("close err"); return nil }

type closeVoidConn struct{ ev *events }

func (c *closeVoidConn) Close() { c.ev.add("close void") }

type closeCtxConn struct{ ev *events }

func (c *closeCtxConn) Close(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	c.ev.add("close ctx")
	return nil
}

// noClose has no Close method.
type noClose struct{}

func misuseReason(t *testing.T, err error) string {
	t.Helper()
	m, ok := errors.AsType[*di.MisuseError](err)
	if !ok {
		t.Fatalf("err = %v, want *MisuseError", err)
	}
	return m.Reason
}

// TestTeardown_SharedResourceRunsOnceThroughItsOwner: a holder that keeps
// the pool in a named field and forwards its identity, with no Shutdown of
// its own, leaves the one teardown to the owner, in either registration
// order.
func TestTeardown_SharedResourceRunsOnceThroughItsOwner(t *testing.T) {
	for _, holderFirst := range []bool{false, true} {
		ev := &events{}
		pool := &unitPool{ev: ev, name: "pool"}
		c := di.New()
		holder := func() {
			if err := c.ProvideValue[unitRepo](unitRepo{pool: pool}); err != nil {
				t.Fatal(err)
			}
		}
		if holderFirst {
			holder()
		}
		if err := c.ProvideValue[*unitPool](pool); err != nil {
			t.Fatal(err)
		}
		if !holderFirst {
			holder()
		}
		seal(t, c)
		if err := c.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if got := ev.list(); !slices.Equal(got, []string{"shutdown pool"}) {
			t.Fatalf("holder first %v: events = %v, want one shutdown", holderFirst, got)
		}
	}
}

// TestTeardown_SecondOwnerIsRefused: a wrapper with a Shutdown of its own
// that forwards the pool's identity claims the pool a second time and is
// refused, naming the remedies; the pool is torn down once.
func TestTeardown_SecondOwnerIsRefused(t *testing.T) {
	ev := &events{}
	pool := &unitPool{ev: ev, name: "pool"}
	c := di.New()
	if err := c.ProvideValue[*unitPool](pool); err != nil {
		t.Fatal(err)
	}
	err := c.ProvideValue[unitRepoComp](unitRepoComp{pool: pool})
	const want = "di_test.unitRepoComp holds the resource that the ProvideValue binding of *di_test.unitPool owns, " +
		"and a resource has one owner; bind one of the two, or hold the *di_test.unitPool in a named field of " +
		"di_test.unitRepoComp, and order the di_test.unitRepoComp after the *di_test.unitPool: make it a resource " +
		"of its own, built by a constructor that takes the *di_test.unitPool, or, when it releases no state of " +
		"its own, a holder that forwards the identity of the *di_test.unitPool with a ResourceIdentity method"
	if reason := misuseReason(t, err); reason != want {
		t.Fatalf("reason = %q\nwant      %q", reason, want)
	}
	seal(t, c)
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if got := ev.list(); !slices.Equal(got, []string{"shutdown pool"}) {
		t.Fatalf("events = %v, want one shutdown", got)
	}
}

func TestTeardown_HolderWithoutTeardownKeepsResourceUntilRetired(t *testing.T) {
	// unitRepo carries the pool's identity and has no teardown: the pool is
	// torn down once, through its own binding.
	ev := &events{}
	pool := &unitPool{ev: ev, name: "pool"}
	c := di.New()
	c.MustProvideValue[*unitPool](pool)
	c.MustProvide(func(p *unitPool) unitRepo { return unitRepo{pool: p} })
	seal(t, c)
	if _, err := c.Resolve[unitRepo](); err != nil {
		t.Fatal(err)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if got := ev.list(); !slices.Equal(got, []string{"shutdown pool"}) {
		t.Fatalf("events = %v", got)
	}
}

func TestCloser_DistinctResourcesDoNotConflict(t *testing.T) {
	ev := &events{}
	c := di.New()
	c.MustProvideValue[*unitPool](&unitPool{ev: ev})
	if err := c.ProvideValueWith[*closeErrConn](&closeErrConn{ev: ev}, di.Options{CloseOnShutdown: true}); err != nil {
		t.Fatalf("distinct resources must not conflict: %v", err)
	}
}

type identifiedCloser struct {
	pool *unitPool
	ev   *events
}

func (c *identifiedCloser) ResourceIdentity() any { return c.pool }
func (c *identifiedCloser) Close() error          { c.ev.add("close"); return nil }

// TestProvideValue_SecondClaimIsRefused: each kind of claim — a teardown
// through credo.CloseOnShutdown(), a borrowed binding — is refused beside an
// owner, naming the option to drop, through which alone the value claims the
// resource; a borrowed owner is named as one.
func TestProvideValue_SecondClaimIsRefused(t *testing.T) {
	ev := &events{}
	pool := &unitPool{ev: ev}

	c := di.New()
	c.MustProvideValue[*unitPool](pool)
	err := c.ProvideValueWith[*identifiedCloser](&identifiedCloser{pool: pool, ev: ev}, di.Options{CloseOnShutdown: true})
	const wantClose = "*di_test.identifiedCloser holds the resource that the ProvideValue binding of " +
		"*di_test.unitPool owns, and a resource has one owner; drop credo.CloseOnShutdown() from " +
		"*di_test.identifiedCloser, so that it holds the resource without claiming it, or bind one of the two, " +
		"or hold the *di_test.unitPool in a named field of *di_test.identifiedCloser, and order the " +
		"*di_test.identifiedCloser after the *di_test.unitPool: make it a resource of its own, built by a " +
		"constructor that takes the *di_test.unitPool"
	if reason := misuseReason(t, err); reason != wantClose {
		t.Fatalf("reason = %q\nwant      %q", reason, wantClose)
	}

	c = di.New()
	c.MustProvideValue[*unitPool](pool)
	err = c.ProvideValueWith[unitRepo](unitRepo{pool: pool}, di.Options{Borrowed: true})
	const wantBorrowed = "di_test.unitRepo holds the resource that the ProvideValue binding of *di_test.unitPool " +
		"owns, and a resource has one owner; drop credo.Borrowed() from di_test.unitRepo, so that it holds the " +
		"resource without claiming it, or bind one of the two, or hold the *di_test.unitPool in a named field of " +
		"di_test.unitRepo, and order the di_test.unitRepo after the *di_test.unitPool: make it a resource of its " +
		"own, built by a constructor that takes the *di_test.unitPool"
	if reason := misuseReason(t, err); reason != wantBorrowed {
		t.Fatalf("reason = %q\nwant      %q", reason, wantBorrowed)
	}

	c = di.New()
	if err = c.ProvideValueWith[*unitPool](pool, di.Options{Borrowed: true}); err != nil {
		t.Fatal(err)
	}
	err = c.ProvideValue[unitRepoComp](unitRepoComp{pool: pool})
	const wantOfBorrowed = "di_test.unitRepoComp holds the resource that the ProvideValue binding of " +
		"*di_test.unitPool owns for its caller (credo.Borrowed()), and a resource has one owner; bind one of the two"
	if reason := misuseReason(t, err); !strings.HasPrefix(reason, wantOfBorrowed) {
		t.Fatalf("reason = %q\nwant it to start %q", reason, wantOfBorrowed)
	}
}

// TestProvideValue_PlainHolderBesideAnOwner: a binding that claims nothing
// — no Shutdown on its value, no option — beside the credo.CloseOnShutdown()
// owner of its value declares nothing, in either order, and the value is
// closed once.
func TestProvideValue_PlainHolderBesideAnOwner(t *testing.T) {
	for _, holderFirst := range []bool{false, true} {
		ev := &events{}
		conn := &closeErrConn{ev: ev}
		c := di.New()
		holder := func() {
			if err := c.ProvideValue[errCloser](conn); err != nil {
				t.Fatal(err)
			}
		}
		if holderFirst {
			holder()
		}
		if err := c.ProvideValueWith[*closeErrConn](conn, di.Options{CloseOnShutdown: true}); err != nil {
			t.Fatal(err)
		}
		if !holderFirst {
			holder()
		}
		seal(t, c)
		if err := c.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := ev.list(); !slices.Equal(got, []string{"close err"}) {
			t.Fatalf("holder first %v: events = %v, want one close", holderFirst, got)
		}
	}
}

// errCloser is an interface over a connection that shows Close.
type errCloser interface{ Close() error }

func TestProvideValue_BorrowedIsNeverShutDown(t *testing.T) {
	ev := &events{}
	c := di.New()
	if err := c.ProvideValueWith[*unitPool](&unitPool{ev: ev, name: "b"}, di.Options{Borrowed: true}); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ev.list(); len(got) != 0 {
		t.Fatalf("events = %v, want none", got)
	}
}

func TestCloser_Shapes(t *testing.T) {
	ev := &events{}
	c := di.New()
	if err := c.ProvideValueWith[*closeErrConn](&closeErrConn{ev: ev}, di.Options{CloseOnShutdown: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.ProvideValueWith[*closeVoidConn](&closeVoidConn{ev: ev}, di.Options{CloseOnShutdown: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.ProvideValueWith[*closeCtxConn](&closeCtxConn{ev: ev}, di.Options{CloseOnShutdown: true}); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Internal tier: reverse registration order.
	want := []string{"close ctx", "close void", "close err"}
	if got := ev.list(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestCloser_Misuse(t *testing.T) {
	tests := []struct {
		name string
		call func(c *di.Container) error
		want string
	}{
		{"no Close", func(c *di.Container) error {
			return c.ProvideValueWith[*noClose](&noClose{}, di.Options{CloseOnShutdown: true})
		}, "has no Close"},
		{"already a component", func(c *di.Container) error {
			return c.ProvideValueWith[*unitPool](&unitPool{}, di.Options{CloseOnShutdown: true})
		}, "already a component"},
		{"with Borrowed", func(c *di.Container) error {
			return c.ProvideValueWith[*closeErrConn](&closeErrConn{}, di.Options{CloseOnShutdown: true, Borrowed: true})
		}, "contradict"},
		{"Ingress on a non-component", func(c *di.Container) error {
			return c.ProvideValueWith[*noClose](&noClose{}, di.Options{Ingress: true})
		}, "not a component"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason := misuseReason(t, tt.call(di.New()))
			if !strings.Contains(reason, tt.want) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tt.want)
			}
		})
	}
}

func TestOverride(t *testing.T) {
	ev := &events{}
	c := di.New()
	if err := c.ProvideValueWith[*unitPool](&unitPool{ev: ev}, di.Options{Override: true}); err == nil ||
		!strings.Contains(err.Error(), "has none") {
		t.Fatalf("override without a binding: err = %v", err)
	}
	c.MustProvideValue[*unitPool](&unitPool{ev: ev, name: "old"})
	if err := c.ProvideValue[*unitPool](&unitPool{ev: ev}); err == nil {
		t.Fatal("duplicate without Override must fail")
	}
	if err := c.ProvideValueWith[*unitPool](&unitPool{ev: ev, name: "new"}, di.Options{Override: true}); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	if got := c.MustResolve[*unitPool](); got.name != "new" {
		t.Fatalf("resolved %q, want the override", got.name)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ev.list(); !slices.Equal(got, []string{"shutdown new"}) {
		t.Fatalf("events = %v; the replaced value is never the App's", got)
	}
}

func TestManage_Misuse(t *testing.T) {
	ev := &events{}
	pool := &unitPool{ev: ev}
	tests := []struct {
		name  string
		setup func(c *di.Container)
		v     any
		o     di.Options
		want  string
	}{
		{"nil", nil, nil, di.Options{}, "must not be nil"},
		{"not a component", nil, &noClose{}, di.Options{}, "no Shutdown"},
		{"twice", func(c *di.Container) {
			if _, err := c.Manage(pool, di.Options{Name: "a"}); err != nil {
				t.Fatal(err)
			}
		}, pool, di.Options{Name: "b"}, "Manage(b) holds the resource that the value handed to Manage as a owns, " +
			"and a resource has one owner; hand each resource to Manage once"},
		{"held by ProvideValue", func(c *di.Container) { c.MustProvideValue[*unitPool](pool) },
			pool, di.Options{}, "Manage(*di_test.unitPool) holds the resource that the ProvideValue binding of " +
				"*di_test.unitPool owns, and a resource has one owner; drop the Manage call, since that binding " +
				"already owns it"},
		{"wrapper of a binding", func(c *di.Container) { c.MustProvideValue[*unitPool](pool) },
			unitRepoComp{pool: pool}, di.Options{}, "Manage(di_test.unitRepoComp) holds the resource that the " +
				"ProvideValue binding of *di_test.unitPool owns, and a resource has one owner; hold the " +
				"*di_test.unitPool in a named field of di_test.unitRepoComp, and order the di_test.unitRepoComp " +
				"after the *di_test.unitPool: make it a resource of its own, built by a constructor that takes the " +
				"*di_test.unitPool, or drop the Manage call"},
		{"duplicate name", func(c *di.Container) {
			if _, err := c.Manage(&unitPool{ev: ev}, di.Options{Name: "x"}); err != nil {
				t.Fatal(err)
			}
		}, &unitPool{ev: ev}, di.Options{Name: "x"}, "a component named \"x\" is already registered, as Manage(x); give each component its own name with credo.ComponentName"},
		{"bad constructor", nil, func() {}, di.Options{}, "return 1 or 2 values"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := di.New()
			if tt.setup != nil {
				tt.setup(c)
			}
			_, err := c.Manage(tt.v, tt.o)
			reason := misuseReason(t, err)
			if !strings.Contains(reason, tt.want) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tt.want)
			}
		})
	}
}

func TestManage_ConstructorIsBuiltByTheStartWalk(t *testing.T) {
	ev := &events{}
	c := di.New()
	c.MustProvideValue[*events](ev)
	if _, err := c.Manage(func(e *events) *unitPool { return &unitPool{ev: e, name: "managed"} },
		di.Options{Name: "managed"}); err != nil {
		t.Fatal(err)
	}
	if !c.HasStartWork() {
		t.Fatal("a managed constructor is start work")
	}
	seal(t, c)
	plan := startPlan(t, c, di.TierInternal)
	if len(plan) != 1 || plan[0].Name() != "managed" {
		t.Fatalf("plan = %v", plan)
	}
	if _, err := c.BuildUnit(plan[0]); err != nil {
		t.Fatal(err)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ev.list(); !slices.Equal(got, []string{"shutdown managed"}) {
		t.Fatalf("events = %v", got)
	}
}

// Tiered teardown fixtures: an ingress server over an internal store.
type tierStore struct{ ev *events }

func (s *tierStore) Shutdown(context.Context) error { s.ev.add("store"); return nil }

type tierServer struct {
	ev    *events
	name  string
	gate  chan struct{}
	enter chan struct{}
}

func (s *tierServer) Shutdown(context.Context) error {
	if s.enter != nil {
		s.enter <- struct{}{}
		<-s.gate
	}
	s.ev.add(s.name)
	return nil
}

type tierServerB struct{ *tierServer }

func TestTeardown_IngressBeforeInternalAndConcurrent(t *testing.T) {
	ev := &events{}
	gate := make(chan struct{})
	enter := make(chan struct{}, 2)
	c := di.New()
	c.MustProvideValue[*events](ev)
	c.MustProvide(func(e *events) *tierStore { return &tierStore{ev: e} })
	if err := c.ProvideWith(func(e *events, _ *tierStore) *tierServer {
		return &tierServer{ev: e, name: "a", gate: gate, enter: enter}
	}, di.Options{Ingress: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.ProvideWith(func(e *events, _ *tierStore) tierServerB {
		return tierServerB{&tierServer{ev: e, name: "b", gate: gate, enter: enter}}
	}, di.Options{Ingress: true}); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	c.MustResolve[*tierServer]()
	c.MustResolve[tierServerB]()

	done := make(chan error, 1)
	go func() { done <- c.Shutdown(t.Context()) }()
	// Both ingress teardowns must be running at once.
	for range 2 {
		select {
		case <-enter:
		case <-time.After(5 * time.Second):
			t.Fatal("ingress components did not stop concurrently")
		}
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := ev.list()
	if len(got) != 3 || got[2] != "store" {
		t.Fatalf("events = %v, want both servers then the store", got)
	}
}

func TestSeal_InternalComponentDependsOnIngress(t *testing.T) {
	ev := &events{}
	c := di.New()
	c.MustProvideValue[*events](ev)
	if err := c.ProvideWith(func(e *events) *tierServer { return &tierServer{ev: e} },
		di.Options{Ingress: true}); err != nil {
		t.Fatal(err)
	}
	c.MustProvide(func(*tierServer) unitRepo { return unitRepo{} })
	c.MustProvide(func(e *events, _ unitRepo) *tierStore { return &tierStore{ev: e} })
	err := c.Seal()
	if err == nil || !strings.Contains(err.Error(), "internal component *di_test.tierStore depends on the ingress "+
		"component *di_test.tierServer: *di_test.tierStore → di_test.unitRepo → *di_test.tierServer") {
		t.Fatalf("Seal = %v", err)
	}
}

type hiddenComponent interface{ Name() string }

type hiddenImpl struct{ ev *events }

func (h *hiddenImpl) Name() string                   { return "hidden" }
func (h *hiddenImpl) Shutdown(context.Context) error { return nil }

func TestResolve_ComponentFoundOnValueMustNotDependOnIngress(t *testing.T) {
	ev := &events{}
	c := di.New()
	c.MustProvideValue[*events](ev)
	if err := c.ProvideWith(func(e *events) *tierServer { return &tierServer{ev: e} },
		di.Options{Ingress: true}); err != nil {
		t.Fatal(err)
	}
	c.MustProvide(func(e *events, _ *tierServer) hiddenComponent { return &hiddenImpl{ev: e} })
	seal(t, c)
	_, err := c.Resolve[hiddenComponent]()
	if err == nil || !strings.Contains(err.Error(), "found only on its built value") {
		t.Fatalf("Resolve = %v", err)
	}
}

type startable struct{ *unitPool }

func (startable) Start(context.Context) error { return nil }

type startableB struct{ *unitPool }

func (startableB) Start(context.Context) error { return nil }

func TestStartPlan_DependencyOrder(t *testing.T) {
	ev := &events{}
	c := di.New()
	c.MustProvideValue[*events](ev)
	// B is registered first but depends on A through a non-component.
	c.MustProvide(func(e *events, _ unitRepo) startableB { return startableB{&unitPool{ev: e}} })
	c.MustProvide(func(s startable) unitRepo { return unitRepo{pool: s.unitPool} })
	c.MustProvide(func(e *events) startable { return startable{&unitPool{ev: e}} })
	seal(t, c)
	var names []string
	for _, u := range startPlan(t, c, di.TierInternal) {
		names = append(names, u.Name())
	}
	want := []string{"di_test.startable", "di_test.startableB"}
	if !slices.Equal(names, want) {
		t.Fatalf("plan = %v, want %v", names, want)
	}
}

// unitMetrics is a component a holder of the pool uses.
type unitMetrics struct{ ev *events }

func (m *unitMetrics) Shutdown(context.Context) error { m.ev.add("shutdown metrics"); return nil }

// unitRepoWith holds the pool, names it, and uses metrics.
type unitRepoWith struct {
	pool *unitPool
	m    *unitMetrics
}

func (r unitRepoWith) ResourceIdentity() any { return r.pool }

func TestTeardown_SharedResourceKeepsAHoldersOtherDependencies(t *testing.T) {
	// Only an edge that closes a cycle is a holder's route to the resource;
	// the metrics a holder uses stay open until the resource is shut down.
	ev := &events{}
	pool := &unitPool{ev: ev, name: "pool"}
	c := di.New()
	c.MustProvideValue[*unitPool](pool)
	c.MustProvide(func() *unitMetrics { return &unitMetrics{ev: ev} })
	c.MustProvide(func(p *unitPool, m *unitMetrics) unitRepoWith { return unitRepoWith{pool: p, m: m} })
	seal(t, c)
	if _, err := c.Resolve[unitRepoWith](); err != nil {
		t.Fatal(err)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if got := ev.list(); !slices.Equal(got, []string{"shutdown pool", "shutdown metrics"}) {
		t.Fatalf("events = %v, want the pool before the metrics it may use", got)
	}
}
