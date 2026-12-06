package di_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/credo-go/credo/internal/di"
)

// holderRes is a resource with Ready and a Shutdown that fails, so a
// teardown report names the holder that ran it.
type holderRes struct{ ev *events }

func (*holderRes) Ready(context.Context) error { return nil }

func (r *holderRes) Shutdown(context.Context) error {
	r.ev.add("shutdown")
	return errors.New("release failed")
}

// holderWrap embeds the resource: one resource with it.
type holderWrap struct{ *holderRes }

func (w holderWrap) ResourceIdentity() any { return w.holderRes }

// failedTeardowns returns the names of the units whose teardown failed.
func failedTeardowns(t *testing.T, err error) []string {
	t.Helper()
	report, ok := errors.AsType[*di.ShutdownError](err)
	if !ok {
		t.Fatalf("Shutdown() = %v, want a *ShutdownError", err)
	}
	var names []string
	for _, e := range report.Entries {
		if e.State == di.ShutdownFailed {
			names = append(names, e.Name)
		}
	}
	return names
}

// buildAll builds every unit of the start plan, in order.
func buildAll(t *testing.T, c *di.Container) error {
	t.Helper()
	for _, tier := range []di.Tier{di.TierInternal, di.TierIngress} {
		for _, u := range startPlan(t, c, tier) {
			if _, err := c.BuildUnit(u); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildError builds every unit of the start plan and returns the first
// build's failure, failing the test when nothing fails.
func buildError(t *testing.T, c *di.Container) string {
	t.Helper()
	err := buildAll(t, c)
	if err == nil {
		t.Fatal("build = nil, want the refusal of a second owner")
	}
	return err.Error()
}

// TestOwner_ManageConstructorReturningTheBindingsValue: a constructor handed
// to Manage that returns the value a binding owns, under a result type
// nothing binds, fails its build, whatever the registration order, naming
// the call, the built type, the owner and the remedy; the binding keeps the
// one entry and the one teardown.
func TestOwner_ManageConstructorReturningTheBindingsValue(t *testing.T) {
	ev := &events{}
	res := &holderRes{ev: ev}
	c := di.New()
	if _, err := c.Manage(func(r *holderRes) storage { return r }, di.Options{}); err != nil {
		t.Fatal(err)
	}
	if err := c.ProvideWith(func() *holderRes { return res }, di.Options{Name: "res"}); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	const want = "the value the constructor handed to Manage(di_test.storage) builds, a *di_test.holderRes, " +
		"holds the resource that the Provide binding of *di_test.holderRes owns, and a resource has one owner; " +
		"drop the Manage call, since that binding already owns the value"
	if got := buildError(t, c); !strings.Contains(got, want) {
		t.Fatalf("build = %v\nwant it to contain %q", got, want)
	}
	entries := c.ReadinessEntries()
	if len(entries) != 1 || entries[0].Name != "res" || entries[0].Unit.Managed() {
		t.Fatalf("ReadinessEntries() = %+v, want the binding's one entry, res", entries)
	}
	if got := failedTeardowns(t, c.Shutdown(t.Context())); !slices.Equal(got, []string{"res"}) {
		t.Errorf("teardowns = %q, want the owner's alone", got)
	}
	if got := ev.list(); len(got) != 1 {
		t.Errorf("events = %v, want one teardown", got)
	}
}

// TestOwner_FirstBuiltValueOwnsWithoutARegistration: of two constructors
// that return one resource no registration holds, the first built owns it,
// and the second, a wrapper, fails its build naming the named field, the
// constructor that orders it, and the binding of the handle that constructor
// takes.
func TestOwner_FirstBuiltValueOwnsWithoutARegistration(t *testing.T) {
	ev := &events{}
	res := &holderRes{ev: ev}
	c := di.New()
	if _, err := c.Manage(func() *holderRes { return res }, di.Options{Name: "first"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Manage(func() holderWrap { return holderWrap{res} }, di.Options{}); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	const want = "the value the constructor handed to Manage(di_test.holderWrap) builds, a di_test.holderWrap, " +
		"holds the resource that the value the constructor handed to Manage as first builds owns, and a resource " +
		"has one owner; hold the *di_test.holderRes in a named field of di_test.holderWrap, and order the " +
		"di_test.holderWrap after the *di_test.holderRes: make it a resource of its own, built by its " +
		"constructor, which takes the *di_test.holderRes, bound in place of the value the constructor handed to " +
		"Manage as first builds"
	if got := buildError(t, c); !strings.Contains(got, want) {
		t.Fatalf("build = %v\nwant it to contain %q", got, want)
	}
	if entries := c.ReadinessEntries(); len(entries) != 1 || entries[0].Name != "first" {
		t.Fatalf("ReadinessEntries() = %+v, want one entry, first", entries)
	}
	if got := failedTeardowns(t, c.Shutdown(t.Context())); !slices.Equal(got, []string{"first"}) {
		t.Errorf("teardowns = %q, want the owner's alone", got)
	}
}

// TestOwner_ManageConstructorOverABoundHandle: a constructor handed to Manage
// that returns a wrapper over a bound handle fails its build, with or without
// options, naming the named field and the constructor that orders it; no
// option lifts the refusal.
func TestOwner_ManageConstructorOverABoundHandle(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    di.Options
	}{
		{"without options", di.Options{}},
		{"with options", di.Options{Name: "wrap", Ingress: true, OptionalReadiness: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := di.New()
			c.MustProvideValue[*holderRes](&holderRes{ev: &events{}})
			if _, err := c.Manage(func(r *holderRes) holderWrap { return holderWrap{r} }, tc.o); err != nil {
				t.Fatal(err)
			}
			seal(t, c)
			want := "a di_test.holderWrap, holds the resource that the ProvideValue binding of *di_test.holderRes " +
				"owns, and a resource has one owner; hold the *di_test.holderRes in a named field of " +
				"di_test.holderWrap, and order the di_test.holderWrap after the *di_test.holderRes: make it a " +
				"resource of its own, built by its constructor, which takes the *di_test.holderRes"
			if got := buildError(t, c); !strings.Contains(got, want) {
				t.Fatalf("build = %v\nwant it to contain %q", got, want)
			}
		})
	}
}

// TestOwner_TheTierIsTheOwners: a second value handed in that claims a
// resource is refused whatever tier it asks for, naming the remedies of a
// wrapper beside its handle; a holder, which claims nothing, is not a
// component, so it cannot ask for the ingress tier, which is its owner's;
// and a holder of a borrowed owner is accepted, with the owner's one entry.
func TestOwner_TheTierIsTheOwners(t *testing.T) {
	res := &holderRes{ev: &events{}}
	c := di.New()
	c.MustProvideValue[*holderRes](res)
	err := c.ProvideValueWith[holderWrap](holderWrap{res}, di.Options{Ingress: true})
	const want = "di_test.holderWrap holds the resource that the ProvideValue binding of *di_test.holderRes owns, " +
		"and a resource has one owner; bind one of the two, or hold the *di_test.holderRes in a named field of " +
		"di_test.holderWrap, and order the di_test.holderWrap after the *di_test.holderRes: make it a resource " +
		"of its own, built by a constructor that takes the *di_test.holderRes, or, when it releases no state of " +
		"its own, a holder that forwards the identity of the *di_test.holderRes with a ResourceIdentity method"
	if reason := misuseReason(t, err); reason != want {
		t.Fatalf("reason = %q\nwant      %q", reason, want)
	}
	err = c.ProvideValueWith[holderIndex](holderIndex{res}, di.Options{Ingress: true})
	const wantHolder = "credo.Ingress() on di_test.holderIndex, which is not a component: it shows no Shutdown " +
		"method and has no credo.CloseOnShutdown(), and the tier is planned before the value exists; give " +
		"di_test.holderIndex a Shutdown method, or provide the concrete type that has one"
	if reason := misuseReason(t, err); reason != wantHolder {
		t.Fatalf("reason = %q\nwant      %q", reason, wantHolder)
	}

	c = di.New()
	if err := c.ProvideValueWith[*holderRes](res, di.Options{Borrowed: true, Name: "res"}); err != nil {
		t.Fatal(err)
	}
	c.MustProvide(func(r *holderRes) holderIndex { return holderIndex{r} })
	seal(t, c)
	if _, err := c.Resolve[holderIndex](); err != nil {
		t.Fatalf("a holder of a borrowed resource: %v", err)
	}
	if entries := c.ReadinessEntries(); len(entries) != 1 || entries[0].Name != "res" {
		t.Fatalf("ReadinessEntries() = %+v, want the borrowed owner's one entry, res", entries)
	}
}

// TestOwner_WrapperAndItsHandle: a wrapper that embeds the handle and is
// bound alone owns the resource, with one entry and one teardown; a handle a
// constructor builds beside it, or derives from it, claims the resource a
// second time and fails its build, naming the remedies, and the drain still
// releases the resource once, through the wrapper; a wrapper that holds the
// handle in a named field and forwards its identity is a holder, accepted
// beside an owner handed to Manage, in either order.
func TestOwner_WrapperAndItsHandle(t *testing.T) {
	t.Run("bound alone", func(t *testing.T) {
		ev := &events{}
		c := di.New()
		c.MustProvideValue[holderWrap](holderWrap{&holderRes{ev: ev}})
		seal(t, c)
		if entries := c.ReadinessEntries(); len(entries) != 1 || entries[0].Name != "di_test.holderWrap" {
			t.Fatalf("ReadinessEntries() = %+v, want the wrapper's one entry", entries)
		}
		if got := failedTeardowns(t, c.Shutdown(t.Context())); !slices.Equal(got, []string{"di_test.holderWrap"}) {
			t.Errorf("teardowns = %q, want the wrapper's alone", got)
		}
		if got := ev.list(); !slices.Equal(got, []string{"shutdown"}) {
			t.Errorf("events = %v, want one teardown", got)
		}
	})
	const want = "di: constructing *di_test.holderRes: *di_test.holderRes holds the resource that the " +
		"ProvideValue binding of di_test.holderWrap owns, and a resource has one owner; bind one of the two, or " +
		"hold the *di_test.holderRes in a named field of di_test.holderWrap, and order the di_test.holderWrap " +
		"after the *di_test.holderRes: make it a resource of its own, built by a constructor that takes the " +
		"*di_test.holderRes"
	for _, tc := range []struct {
		name   string
		handle func(res *holderRes) any
	}{
		{"a handle built beside it", func(res *holderRes) any { return func() *holderRes { return res } }},
		{"the handle derived from it", func(*holderRes) any {
			return func(w holderWrap) *holderRes { return w.holderRes }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := &events{}
			res := &holderRes{ev: ev}
			c := di.New()
			c.MustProvideValue[holderWrap](holderWrap{res})
			c.MustProvide(tc.handle(res))
			seal(t, c)
			if _, err := c.Resolve[*holderRes](); err == nil || err.Error() != want {
				t.Fatalf("Resolve() = %v\nwant %q", err, want)
			}
			if got := failedTeardowns(t, c.Shutdown(t.Context())); !slices.Equal(got, []string{"di_test.holderWrap"}) {
				t.Errorf("teardowns = %q, want the wrapper's alone", got)
			}
			if got := ev.list(); !slices.Equal(got, []string{"shutdown"}) {
				t.Errorf("events = %v, want one teardown", got)
			}
		})
	}
	for _, order := range []string{"owner first", "holder first"} {
		t.Run("a holder in a named field, "+order, func(t *testing.T) {
			ev := &events{}
			res := &holderRes{ev: ev}
			c := di.New()
			owner := func() {
				if _, err := c.Manage(res, di.Options{Name: "res"}); err != nil {
					t.Fatal(err)
				}
			}
			if order == "owner first" {
				owner()
			}
			c.MustProvideValue[holderIndex](holderIndex{res})
			if order == "holder first" {
				owner()
			}
			seal(t, c)
			if err := buildAll(t, c); err != nil {
				t.Fatalf("build = %v", err)
			}
			if got := failedTeardowns(t, c.Shutdown(t.Context())); !slices.Equal(got, []string{"res"}) {
				t.Errorf("teardowns = %q, want the owner's alone", got)
			}
			if got := ev.list(); !slices.Equal(got, []string{"shutdown"}) {
				t.Errorf("events = %v, want one teardown", got)
			}
		})
	}
}

// holderReady is an interface over the resource itself.
type holderReady interface{ Ready(context.Context) error }

// holderStopper is a second interface over the resource, which holderReady
// does not contain.
type holderStopper interface{ Shutdown(context.Context) error }

// holderReadyStopper contains both.
type holderReadyStopper interface {
	holderReady
	holderStopper
}

// TestOwner_InterfaceOverTheOwnersValue: an interface over the owner's own
// value is an Alias. A constructor that returns the owner's value as an
// interface, and a second interface bound with ProvideValue, claim the
// resource a second time and are refused, naming the Alias to bind: of the
// owner's type when it implements the interface, else of the concrete type,
// with each interface an Alias of it. An interface bound alone owns the
// value, and an Alias of the owner's type resolves to it, with the owner's
// one entry.
func TestOwner_InterfaceOverTheOwnersValue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		register func(c *di.Container, res *holderRes) error
		resolve  func(c *di.Container) error
		want     string
	}{
		{"an adapter constructor", func(c *di.Container, res *holderRes) error {
			c.MustProvideValue[*holderRes](res)
			return c.ProvideWith(func(r *holderRes) holderReady { return r }, di.Options{})
		}, func(c *di.Container) error {
			_, err := c.Resolve[holderReady]()
			return err
		}, "di: constructing di_test.holderReady: di_test.holderReady holds the resource that the ProvideValue " +
			"binding of *di_test.holderRes owns, and a resource has one owner; bind it with " +
			"app.Alias[di_test.holderReady, *di_test.holderRes]() in place of its constructor"},
		{"a second interface the first contains", func(c *di.Container, res *holderRes) error {
			c.MustProvideValue[holderReadyStopper](res)
			return c.ProvideValue[holderReady](res)
		}, nil, "di_test.holderReady holds the resource that the ProvideValue binding of " +
			"di_test.holderReadyStopper owns, and a resource has one owner; bind it with " +
			"app.Alias[di_test.holderReady, di_test.holderReadyStopper]() in place of ProvideValue"},
		{"a second interface the first does not contain", func(c *di.Container, res *holderRes) error {
			c.MustProvideValue[holderReady](res)
			return c.ProvideValue[holderStopper](res)
		}, nil, "di_test.holderStopper holds the resource that the ProvideValue binding of di_test.holderReady " +
			"owns, and a resource has one owner; bind the concrete type, *di_test.holderRes, in place of the " +
			"ProvideValue binding of di_test.holderReady, and each interface with app.Alias: " +
			"app.Alias[di_test.holderReady, *di_test.holderRes]() and " +
			"app.Alias[di_test.holderStopper, *di_test.holderRes]()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := di.New()
			err := tc.register(c, &holderRes{ev: &events{}})
			if tc.resolve == nil {
				if reason := misuseReason(t, err); reason != tc.want {
					t.Fatalf("reason = %q\nwant      %q", reason, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			seal(t, c)
			if err := tc.resolve(c); err == nil || err.Error() != tc.want {
				t.Fatalf("Resolve() = %v\nwant %q", err, tc.want)
			}
		})
	}
	t.Run("bound alone", func(t *testing.T) {
		res := &holderRes{ev: &events{}}
		c := di.New()
		c.MustProvide(func() holderReady { return res })
		seal(t, c)
		if _, err := c.Resolve[holderReady](); err != nil {
			t.Fatalf("Resolve() = %v", err)
		}
		if entries := c.ReadinessEntries(); len(entries) != 1 || entries[0].Name != "di_test.holderReady" {
			t.Fatalf("ReadinessEntries() = %+v, want the interface's one entry", entries)
		}
	})
	for _, tc := range []struct {
		name  string
		owner func(c *di.Container, res *holderRes)
		alias func(c *di.Container) error
		entry string
	}{
		{"an Alias of the concrete type", func(c *di.Container, res *holderRes) {
			c.MustProvideValue[*holderRes](res)
		}, func(c *di.Container) error { return c.Alias[holderReady, *holderRes]() }, "*di_test.holderRes"},
		{"an Alias of an interface that contains it", func(c *di.Container, res *holderRes) {
			c.MustProvideValue[holderReadyStopper](res)
		}, func(c *di.Container) error { return c.Alias[holderReady, holderReadyStopper]() },
			"di_test.holderReadyStopper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := &holderRes{ev: &events{}}
			c := di.New()
			tc.owner(c, res)
			if err := tc.alias(c); err != nil {
				t.Fatal(err)
			}
			seal(t, c)
			got, err := c.Resolve[holderReady]()
			if err != nil || got != holderReady(res) {
				t.Fatalf("Resolve() = %v, %v, want the owner's value", got, err)
			}
			if entries := c.ReadinessEntries(); len(entries) != 1 || entries[0].Name != tc.entry {
				t.Fatalf("ReadinessEntries() = %+v, want the owner's one entry, %s", entries, tc.entry)
			}
		})
	}
}

// holderIndex holds the resource without its lifecycle: it names the
// resource as its identity and has no Shutdown.
type holderIndex struct{ r *holderRes }

func (i holderIndex) ResourceIdentity() any { return i.r }

// holderIndexWorker is the value a worker's constructor builds that holds
// the resource without its lifecycle.
type holderIndexWorker struct{ r *holderRes }

func (w holderIndexWorker) ResourceIdentity() any { return w.r }

func (holderIndexWorker) Run(context.Context) error { return nil }

// TestOwner_ConstructorOwnerAfterAHolder: a value a constructor builds that
// claims a resource a plain holder already holds, while no registration owns
// it, fails its build — a binding's, a worker constructor's, a Manage
// constructor's — naming the holder and the remedies that fit the owner and
// the holder: give the owner as a value, or derive the holder from the
// owner's binding. The holder is handed in, built by a binding's constructor
// that does not take the owner, or built by a worker's constructor. The drain
// releases the refused value, which no other registration owns.
func TestOwner_ConstructorOwnerAfterAHolder(t *testing.T) {
	const rule = "already holds, and the owner of a resource exists before any value that holds it; "
	// register registers the holder or the owner of res and returns what
	// builds it, or nil for a value handed in.
	type register func(c *di.Container, res *holderRes) (build func() error)
	handedIn := func(c *di.Container, res *holderRes) func() error {
		c.MustProvideValue[holderIndex](holderIndex{res})
		return nil
	}
	provided := func(c *di.Container, res *holderRes) func() error {
		c.MustProvide(func() *holderRes { return res })
		return func() error { _, err := c.Resolve[*holderRes](); return err }
	}
	managed := func(o di.Options) register {
		return func(c *di.Container, res *holderRes) func() error {
			u, err := c.Manage(func() *holderRes { return res }, o)
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := c.BuildUnit(u); return err }
		}
	}
	for _, tc := range []struct {
		name          string
		holder, owner register
		want          string
	}{
		{"a binding", handedIn, provided, "di: constructing *di_test.holderRes: the Provide binding of " +
			"*di_test.holderRes claims the resource that the ProvideValue binding of di_test.holderIndex " + rule +
			"bind the *di_test.holderRes with ProvideValue, or build di_test.holderIndex with a constructor that " +
			"takes the *di_test.holderRes in place of ProvideValue, so that the owner exists first"},
		{"a worker constructor", handedIn,
			managed(di.Options{Name: "worker-value:x", Worker: `Workers.Continuous("x")`}),
			`di: constructing *di_test.holderRes: the value Workers.Continuous("x") builds, a *di_test.holderRes, ` +
				"claims the resource that the ProvideValue binding of di_test.holderIndex " + rule + "bind the " +
				"*di_test.holderRes in place of the worker's constructor — with ProvideValue, or with Provide and " +
				"build di_test.holderIndex with a constructor that takes the *di_test.holderRes in place of " +
				"ProvideValue — and register the worker by its run function, the method expression " +
				"(*di_test.holderRes).Run, so that the owner exists first"},
		{"a Manage constructor", handedIn, managed(di.Options{Name: "m"}), "di: constructing *di_test.holderRes: " +
			"the value the constructor handed to Manage(m) builds, a *di_test.holderRes, claims the resource that " +
			"the ProvideValue binding of di_test.holderIndex " + rule + "hand the *di_test.holderRes to Manage as " +
			"a value, or bind it in place of the Manage call — with ProvideValue, or with Provide and build " +
			"di_test.holderIndex with a constructor that takes the *di_test.holderRes in place of ProvideValue — " +
			"so that the owner exists first"},
		{"a binding, the holder built by a constructor", func(c *di.Container, res *holderRes) func() error {
			c.MustProvide(func() holderIndex { return holderIndex{res} })
			return func() error { _, err := c.Resolve[holderIndex](); return err }
		}, provided, "di: constructing *di_test.holderRes: the Provide binding of *di_test.holderRes claims the " +
			"resource that the Provide binding of di_test.holderIndex " + rule + "bind the *di_test.holderRes with " +
			"ProvideValue, or have the constructor of di_test.holderIndex take the *di_test.holderRes, so that the " +
			"owner exists first"},
		{"a binding, the holder a worker's value", func(c *di.Container, res *holderRes) func() error {
			u, err := c.Manage(func() holderIndexWorker { return holderIndexWorker{res} },
				di.Options{Name: "worker-value:idx", Worker: `Workers.Continuous("idx")`})
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := c.BuildUnit(u); return err }
		}, provided, "di: constructing *di_test.holderRes: the Provide binding of *di_test.holderRes claims the " +
			`resource that the value the constructor of Workers.Continuous("idx") builds ` + rule + "bind the " +
			`*di_test.holderRes with ProvideValue, or have the constructor of Workers.Continuous("idx") take the ` +
			"*di_test.holderRes, so that the owner exists first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := &events{}
			res := &holderRes{ev: ev}
			c := di.New()
			buildHolder := tc.holder(c, res)
			buildOwner := tc.owner(c, res)
			seal(t, c)
			if buildHolder != nil {
				if err := buildHolder(); err != nil {
					t.Fatalf("building the holder: %v", err)
				}
			}
			if err := buildOwner(); err == nil || err.Error() != tc.want {
				t.Fatalf("build = %v\nwant %q", err, tc.want)
			}
			_ = c.Shutdown(t.Context())
			if got := ev.list(); !slices.Equal(got, []string{"shutdown"}) {
				t.Errorf("events = %v, want the refused value released once", got)
			}
		})
	}
}

// holderUser consumes a holder and is a component of its own.
type holderUser struct{}

func (*holderUser) Ready(context.Context) error    { return nil }
func (*holderUser) Shutdown(context.Context) error { return nil }

// unitNames returns the names of units, in order.
func unitNames(units []*di.Unit) []string {
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = u.Name()
	}
	return names
}

// TestOwner_HolderDependsOnItsOwner: a plain holder — a registration that
// shares a resource's identity and claims nothing — depends on the owner. A
// consumer of a holder registered before the holder and its owner, both
// handed in, in either order, is planned after the owner, and both build;
// the ingress check follows the edge from the holder to an
// ingress owner, naming the path through the holder, whether the holder
// forwards the resource's identity or binds the owner's pointer under a
// second type, and whichever of the two was registered first.
func TestOwner_HolderDependsOnItsOwner(t *testing.T) {
	for _, order := range []string{"holder first", "owner first"} {
		t.Run("the start plan, "+order, func(t *testing.T) {
			res := &holderRes{ev: &events{}}
			c := di.New()
			if _, err := c.Manage(func(holderIndex) *holderUser { return &holderUser{} },
				di.Options{Name: "user"}); err != nil {
				t.Fatal(err)
			}
			holder := func() { c.MustProvideValue[holderIndex](holderIndex{res}) }
			owner := func() { c.MustProvideValue[*holderRes](res) }
			if order == "holder first" {
				holder()
				owner()
			} else {
				owner()
				holder()
			}
			seal(t, c)
			got, want := unitNames(startPlan(t, c, di.TierInternal)), []string{"*di_test.holderRes", "user"}
			if !slices.Equal(got, want) {
				t.Fatalf("StartPlan = %q, want %q: the owner before the holder's consumer", got, want)
			}
			if err := buildAll(t, c); err != nil {
				t.Fatalf("build = %v", err)
			}
		})
	}
	// register is one registration of the ingress check's table.
	type register func(c *di.Container) error
	const remedy = "; declare Manage(user) ingress with credo.Ingress(), or split %s so that what internal " +
		"components use is an internal part it depends on"
	for _, tc := range []struct {
		name string
		// pair returns the owner's and the holder's registrations, over a
		// resource of their own.
		pair func() (owner, holder register)
		user any
		want string
	}{
		{
			"a struct that forwards the identity",
			func() (register, register) {
				res := &holderRes{ev: &events{}}
				return func(c *di.Container) error {
						return c.ProvideValueWith[*holderRes](res, di.Options{Ingress: true})
					}, func(c *di.Container) error {
						return c.ProvideValue[holderIndex](holderIndex{res})
					}
			},
			func(holderIndex) *holderUser { return &holderUser{} },
			"di: internal component Manage(user) depends on the ingress component *di_test.holderRes: " +
				"Manage(user) → di_test.holderIndex → *di_test.holderRes" +
				strings.Replace(remedy, "%s", "*di_test.holderRes", 1),
		},
		{
			"a second binding of the owner's pointer",
			func() (register, register) {
				conn := &closeErrConn{ev: &events{}}
				return func(c *di.Container) error {
						return c.ProvideValueWith[*closeErrConn](conn, di.Options{CloseOnShutdown: true, Ingress: true})
					}, func(c *di.Container) error {
						return c.ProvideValue[errCloser](conn)
					}
			},
			func(errCloser) *holderUser { return &holderUser{} },
			"di: internal component Manage(user) depends on the ingress component *di_test.closeErrConn: " +
				"Manage(user) → di_test.errCloser → *di_test.closeErrConn" +
				strings.Replace(remedy, "%s", "*di_test.closeErrConn", 1),
		},
	} {
		for _, order := range []string{"holder first", "owner first"} {
			t.Run(tc.name+", "+order, func(t *testing.T) {
				c := di.New()
				owner, holder := tc.pair()
				first, second := holder, owner
				if order == "owner first" {
					first, second = owner, holder
				}
				if err := first(c); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Manage(tc.user, di.Options{Name: "user"}); err != nil {
					t.Fatal(err)
				}
				if err := second(c); err != nil {
					t.Fatal(err)
				}
				if err := c.Seal(); err == nil || err.Error() != tc.want {
					t.Fatalf("Seal() = %v\nwant %q", err, tc.want)
				}
			})
		}
	}
}

// poolUser uses the pool and is a component of its own.
type poolUser struct{ ev *events }

func (u *poolUser) Shutdown(context.Context) error { u.ev.add("shutdown user"); return nil }

// holderOf holds the pool, names it as its identity, and keeps a component
// that uses the pool and one that does not.
type holderOf struct {
	pool *unitPool
	user *poolUser
	m    *unitMetrics
}

func (h holderOf) ResourceIdentity() any { return h.pool }

// TestOwner_HolderAndOwnerBuiltByConstructors: a holder and its owner both
// built by constructors. A holder built from its owner's binding reaches the
// owner twice — through its constructor's parameter and as the holder of the
// owner's resource — and the edge counts once, so the holder's dependency on
// a component that uses the owner closes a cycle and is dropped, and that
// component stops before the owner, while its dependency on a component
// that does not use the owner holds, and that one stops after the owner. A
// holder built from an ingress owner's binding leads the check of a
// component found only on its value to the owner.
func TestOwner_HolderAndOwnerBuiltByConstructors(t *testing.T) {
	t.Run("a holder built from its owner's binding", func(t *testing.T) {
		ev := &events{}
		c := di.New()
		c.MustProvide(func() *unitPool { return &unitPool{ev: ev, name: "pool"} })
		c.MustProvide(func(*unitPool) *poolUser { return &poolUser{ev: ev} })
		c.MustProvide(func() *unitMetrics { return &unitMetrics{ev: ev} })
		c.MustProvide(func(p *unitPool, u *poolUser, m *unitMetrics) holderOf {
			return holderOf{pool: p, user: u, m: m}
		})
		seal(t, c)
		if _, err := c.Resolve[holderOf](); err != nil {
			t.Fatal(err)
		}
		if err := c.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if got, want := ev.list(), []string{"shutdown user", "shutdown pool", "shutdown metrics"}; !slices.Equal(got,
			want) {
			t.Fatalf("events = %q, want %q", got, want)
		}
	})
	t.Run("a holder built from an ingress owner", func(t *testing.T) {
		res := &holderRes{ev: &events{}}
		c := di.New()
		if err := c.ProvideWith(func() *holderRes { return res }, di.Options{Ingress: true}); err != nil {
			t.Fatal(err)
		}
		c.MustProvide(func(r *holderRes) holderIndex { return holderIndex{r} })
		c.MustProvide(func(holderIndex) hiddenComponent { return &hiddenImpl{} })
		seal(t, c)
		if _, err := c.Resolve[*holderRes](); err != nil {
			t.Fatal(err)
		}
		const want = "di: constructing di_test.hiddenComponent: di_test.hiddenComponent is an internal component " +
			"— its Shutdown is found only on its built value — and depends on the ingress component " +
			"*di_test.holderRes: di_test.hiddenComponent → di_test.holderIndex → *di_test.holderRes; provide the " +
			"concrete type with credo.Ingress() and Alias the interface, or split *di_test.holderRes so that what " +
			"internal components use is an internal part"
		if _, err := c.Resolve[hiddenComponent](); err == nil || err.Error() != want {
			t.Fatalf("Resolve() = %v\nwant %q", err, want)
		}
	})
}

// holderMid is built from the resource and is not a holder of it: a holder's
// constructor reaches the owner through it.
type holderMid struct{ r *holderRes }

// TestOwner_HolderBuiltFromItsOwner: a plain holder a constructor builds of a
// resource another registration owns is built from that owner — its
// constructor's parameters lead to the owner, directly, through an Alias or
// through another binding — and its consumer is planned after the owner. A
// holder whose constructor does not reach the owner fails its build, naming
// the owner and the remedies that fit the owner and the holder, and the
// owner keeps its one teardown. With both built by constructors, the holder
// or the owner is refused, whichever is built first.
func TestOwner_HolderBuiltFromItsOwner(t *testing.T) {
	const rule = "and its constructor reaches the owner through none of its parameters, so the start, planned " +
		"before anything is built, cannot order its consumers after the owner; "
	resolve := func(c *di.Container) func() error {
		return func() error { _, err := c.Resolve[holderIndex](); return err }
	}
	for _, tc := range []struct {
		name     string
		register func(t *testing.T, c *di.Container, ev *events) (build func() error)
		want     string
		teardown string
	}{
		{"a binding beside a value handed in", func(t *testing.T, c *di.Container, ev *events) func() error {
			res := &holderRes{ev: ev}
			c.MustProvideValue[*holderRes](res)
			c.MustProvide(func() holderIndex { return holderIndex{res} })
			return resolve(c)
		}, "di: constructing di_test.holderIndex: the Provide binding of di_test.holderIndex holds the resource " +
			"that the ProvideValue binding of *di_test.holderRes owns, " + rule + "have the constructor of " +
			"di_test.holderIndex take the *di_test.holderRes", "shutdown"},
		{"a binding beside an owner built first", func(t *testing.T, c *di.Container, ev *events) func() error {
			res := &holderRes{ev: ev}
			c.MustProvide(func() *holderRes { return res })
			c.MustProvide(func() holderIndex { return holderIndex{res} })
			return func() error {
				if _, err := c.Resolve[*holderRes](); err != nil {
					t.Fatal(err)
				}
				return resolve(c)()
			}
		}, "di: constructing di_test.holderIndex: the Provide binding of di_test.holderIndex holds the resource " +
			"that the Provide binding of *di_test.holderRes owns, " + rule + "have the constructor of " +
			"di_test.holderIndex take the *di_test.holderRes", "shutdown"},
		{"an interface over the resource itself", func(t *testing.T, c *di.Container, ev *events) func() error {
			conn := &closeErrConn{ev: ev}
			if err := c.ProvideValueWith[*closeErrConn](conn, di.Options{CloseOnShutdown: true}); err != nil {
				t.Fatal(err)
			}
			c.MustProvide(func() errCloser { return conn })
			return func() error { _, err := c.Resolve[errCloser](); return err }
		}, "di: constructing di_test.errCloser: the Provide binding of di_test.errCloser holds the resource that " +
			"the ProvideValue binding of *di_test.closeErrConn owns, " + rule + "bind di_test.errCloser with " +
			"app.Alias[di_test.errCloser, *di_test.closeErrConn]() in place of its constructor, or have the " +
			"constructor of di_test.errCloser take the *di_test.closeErrConn", "close err"},
		{"a worker's value", func(t *testing.T, c *di.Container, ev *events) func() error {
			res := &holderRes{ev: ev}
			c.MustProvideValue[*holderRes](res)
			u, err := c.Manage(func() holderIndexWorker { return holderIndexWorker{res} },
				di.Options{Name: "worker-value:idx", Worker: `Workers.Continuous("idx")`})
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := c.BuildUnit(u); return err }
		}, `di: constructing di_test.holderIndexWorker: the value Workers.Continuous("idx") builds, a ` +
			"di_test.holderIndexWorker, holds the resource that the ProvideValue binding of *di_test.holderRes " +
			"owns, " + rule + `have the constructor of Workers.Continuous("idx") take the *di_test.holderRes`,
			"shutdown"},
		{"a binding beside a value handed to Manage", func(t *testing.T, c *di.Container, ev *events) func() error {
			res := &holderRes{ev: ev}
			if _, err := c.Manage(res, di.Options{Name: "res"}); err != nil {
				t.Fatal(err)
			}
			c.MustProvide(func() holderIndex { return holderIndex{res} })
			return resolve(c)
		}, "di: constructing di_test.holderIndex: the Provide binding of di_test.holderIndex holds the resource " +
			"that the value handed to Manage as res owns, " + rule + "bind the *di_test.holderRes in place of the " +
			"Manage call, and have the constructor of di_test.holderIndex take it, or bind di_test.holderIndex " +
			"with ProvideValue", "shutdown"},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			ev := &events{}
			c := di.New()
			build := tc.register(t, c, ev)
			seal(t, c)
			if err := build(); err == nil || err.Error() != tc.want {
				t.Fatalf("build = %v\nwant %q", err, tc.want)
			}
			_ = c.Shutdown(t.Context())
			if got := ev.list(); !slices.Equal(got, []string{tc.teardown}) {
				t.Errorf("events = %v, want the owner's one teardown", got)
			}
		})
	}

	user := func(t *testing.T, c *di.Container) {
		t.Helper()
		if _, err := c.Manage(func(holderIndex) *holderUser { return &holderUser{} },
			di.Options{Name: "user"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		register func(t *testing.T, c *di.Container, res *holderRes)
		plan     []string
	}{
		{"directly", func(t *testing.T, c *di.Container, res *holderRes) {
			c.MustProvideValue[*holderRes](res)
			c.MustProvide(func(r *holderRes) holderIndex { return holderIndex{r} })
			user(t, c)
		}, []string{"*di_test.holderRes", "user"}},
		{"through an Alias", func(t *testing.T, c *di.Container, res *holderRes) {
			c.MustProvideValue[*holderRes](res)
			if err := c.Alias[holderReady, *holderRes](); err != nil {
				t.Fatal(err)
			}
			c.MustProvide(func(holderReady) holderIndex { return holderIndex{res} })
			user(t, c)
		}, []string{"*di_test.holderRes", "user"}},
		{"through another binding", func(t *testing.T, c *di.Container, res *holderRes) {
			c.MustProvideValue[*holderRes](res)
			c.MustProvide(func(r *holderRes) holderMid { return holderMid{r} })
			c.MustProvide(func(m holderMid) holderIndex { return holderIndex{m.r} })
			user(t, c)
		}, []string{"*di_test.holderRes", "user"}},
		{"from an owner a constructor builds", func(t *testing.T, c *di.Container, res *holderRes) {
			user(t, c)
			c.MustProvide(func(r *holderRes) holderIndex { return holderIndex{r} })
			c.MustProvide(func() *holderRes { return res })
		}, []string{"*di_test.holderRes", "user"}},
		{"a worker's value", func(t *testing.T, c *di.Container, res *holderRes) {
			if _, err := c.Manage(func(r *holderRes) holderIndexWorker { return holderIndexWorker{r} },
				di.Options{Name: "worker-value:idx", Worker: `Workers.Continuous("idx")`}); err != nil {
				t.Fatal(err)
			}
			c.MustProvideValue[*holderRes](res)
		}, []string{"*di_test.holderRes", "worker-value:idx"}},
	} {
		t.Run("built from the owner, "+tc.name, func(t *testing.T) {
			ev := &events{}
			c := di.New()
			tc.register(t, c, &holderRes{ev: ev})
			seal(t, c)
			if got := unitNames(startPlan(t, c, di.TierInternal)); !slices.Equal(got, tc.plan) {
				t.Fatalf("StartPlan = %q, want %q: the owner before the holder's consumer", got, tc.plan)
			}
			if err := buildAll(t, c); err != nil {
				t.Fatalf("build = %v", err)
			}
			_ = c.Shutdown(t.Context())
			if got := ev.list(); !slices.Equal(got, []string{"shutdown"}) {
				t.Errorf("events = %v, want the owner's one teardown", got)
			}
		})
	}

	for _, tc := range []struct {
		first, second string
		want          string
	}{
		{"*di_test.holderRes", "di_test.holderIndex", "reaches the owner through none of its parameters"},
		{"di_test.holderIndex", "*di_test.holderRes", "the owner of a resource exists before any value that holds it"},
	} {
		t.Run("both built by constructors, "+tc.first+" first", func(t *testing.T) {
			res := &holderRes{ev: &events{}}
			c := di.New()
			c.MustProvide(func() *holderRes { return res })
			c.MustProvide(func() holderIndex { return holderIndex{res} })
			seal(t, c)
			build := map[string]func() error{
				"*di_test.holderRes":  func() error { _, err := c.Resolve[*holderRes](); return err },
				"di_test.holderIndex": resolve(c),
			}
			if err := build[tc.first](); err != nil {
				t.Fatalf("building %s: %v", tc.first, err)
			}
			if err := build[tc.second](); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("building %s = %v\nwant it to contain %q", tc.second, err, tc.want)
			}
		})
	}
}

// TestAddEdge_OrdersStartAndDrain: an edge between two units that are not
// bindings builds its target first and stops its source first, whatever
// their registration order.
func TestAddEdge_OrdersStartAndDrain(t *testing.T) {
	ev := &events{}
	c := di.New()
	loop, err := c.Manage(func() *unitPool { return &unitPool{ev: ev, name: "loop"} }, di.Options{Name: "loop"})
	if err != nil {
		t.Fatal(err)
	}
	value, err := c.Manage(func() *unitPool { return &unitPool{ev: ev, name: "value"} }, di.Options{Name: "value"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AddEdge(loop, value); err != nil {
		t.Fatal(err)
	}
	seal(t, c)
	plan := startPlan(t, c, di.TierInternal)
	if len(plan) != 2 || plan[0] != value || plan[1] != loop {
		t.Fatalf("StartPlan = %v, want value before loop", plan)
	}
	if err := buildAll(t, c); err != nil {
		t.Fatal(err)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Without the edge the later registered stops first; the edge reverses it.
	if got, want := ev.list(), []string{"shutdown loop", "shutdown value"}; !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

// TestStartPlan_UnplacedUnits: a start plan that cannot place a unit — each
// of a set depends on another of them, which validation does not see —
// returns no order and names the units it cannot place, in registration
// order, a dependant of one of them included and a unit outside them left
// out. No registration made through the App reaches it; edges added between
// units that are not bindings close the cycle here, directly or through the
// owner of a resource a holder holds.
func TestStartPlan_UnplacedUnits(t *testing.T) {
	manage := func(t *testing.T, c *di.Container, v any, name string) *di.Unit {
		t.Helper()
		u, err := c.Manage(v, di.Options{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	edge := func(t *testing.T, c *di.Container, from, to *di.Unit) {
		t.Helper()
		if err := c.AddEdge(from, to); err != nil {
			t.Fatal(err)
		}
	}
	pool := func() *unitPool { return &unitPool{ev: &events{}} }
	for _, tc := range []struct {
		name     string
		register func(t *testing.T, c *di.Container)
		want     string
	}{
		{"two units that depend on each other", func(t *testing.T, c *di.Container) {
			a, b := manage(t, c, pool, "a"), manage(t, c, pool, "b")
			edge(t, c, a, b)
			edge(t, c, b, a)
			edge(t, c, manage(t, c, pool, "after"), a)
			manage(t, c, pool, "outside")
		}, "di: the start plan cannot place Manage(a), Manage(b) and Manage(after): each depends on another of " +
			"them, so none of them can start first; remove one of the dependencies between them"},
		{"a cycle through the owner of a held resource", func(t *testing.T, c *di.Container) {
			res := &holderRes{ev: &events{}}
			owner := manage(t, c, res, "res")
			c.MustProvideValue[holderIndex](holderIndex{res})
			edge(t, c, owner, manage(t, c, func(holderIndex) *holderUser { return &holderUser{} }, "user"))
		}, "di: the start plan cannot place Manage(res) and Manage(user): each depends on another of them, so " +
			"none of them can start first; remove one of the dependencies between them"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := di.New()
			tc.register(t, c)
			seal(t, c)
			plan, unplaced := c.StartPlan(di.TierInternal)
			if plan != nil || unplaced == nil || unplaced.Error() != tc.want {
				t.Fatalf("StartPlan = %v, %v\nwant no plan and %q", plan, unplaced, tc.want)
			}
		})
	}
}

// TestAddEdge_Misuse: an edge joins two registered units that are not
// bindings, before Finalize.
func TestAddEdge_Misuse(t *testing.T) {
	newContainer := func(t *testing.T) (*di.Container, *di.Unit, *di.Unit) {
		c := di.New()
		a, err := c.Manage(func() *unitPool { return &unitPool{ev: &events{}} }, di.Options{Name: "a"})
		if err != nil {
			t.Fatal(err)
		}
		c.MustProvide(func() *unitRepoComp { return &unitRepoComp{} })
		var binding *di.Unit
		for _, u := range c.Units() {
			if !u.Managed() {
				binding = u
			}
		}
		return c, a, binding
	}
	t.Run("a binding", func(t *testing.T) {
		c, a, binding := newContainer(t)
		want := "an edge joins two units that are not bindings; a binding's edges are its constructor's parameters"
		if reason := misuseReason(t, c.AddEdge(a, binding)); reason != want {
			t.Errorf("reason = %q, want %q", reason, want)
		}
	})
	t.Run("itself", func(t *testing.T) {
		c, a, _ := newContainer(t)
		if reason := misuseReason(t, c.AddEdge(a, a)); reason != "a unit cannot depend on itself" {
			t.Errorf("reason = %q", reason)
		}
	})
	t.Run("another container's unit", func(t *testing.T) {
		c, a, _ := newContainer(t)
		_, other, _ := newContainer(t)
		if reason := misuseReason(t, c.AddEdge(a, other)); reason != "both units must be registered in this container" {
			t.Errorf("reason = %q", reason)
		}
	})
	t.Run("after Finalize", func(t *testing.T) {
		c, a, _ := newContainer(t)
		b, err := c.Manage(func() *unitPool { return &unitPool{ev: &events{}} }, di.Options{Name: "b"})
		if err != nil {
			t.Fatal(err)
		}
		seal(t, c)
		const want = "called after the container was finalized by Finalize"
		if reason := misuseReason(t, c.AddEdge(a, b)); !strings.Contains(reason, want) {
			t.Errorf("reason = %q", reason)
		}
	})
}

// TestManageNameFree: the name check of a registration that adds several
// units, as Manage would refuse it.
func TestManageNameFree(t *testing.T) {
	c := di.New()
	if err := c.ManageNameFree("worker:x"); err != nil {
		t.Fatalf("ManageNameFree on a free name = %v", err)
	}
	if _, err := c.Manage(&unitPool{ev: &events{}}, di.Options{Name: "worker:x"}); err != nil {
		t.Fatal(err)
	}
	const want = `a component named "worker:x" is already registered, as Manage(worker:x); give each component ` +
		"its own name with credo.ComponentName"
	if reason := misuseReason(t, c.ManageNameFree("worker:x")); reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
}

// TestManage_WorkerValueNeedNotBeAComponent: the value a worker's
// constructor builds is added whatever its result type shows; any other
// constructor handed to Manage must return a component.
func TestManage_WorkerValueNeedNotBeAComponent(t *testing.T) {
	c := di.New()
	if _, err := c.Manage(func() *noClose { return &noClose{} },
		di.Options{Name: "worker-value:x", Worker: `Workers.Continuous("x")`}); err != nil {
		t.Fatalf("Manage of a worker's constructor = %v", err)
	}
	_, err := c.Manage(func() *noClose { return &noClose{} }, di.Options{})
	if reason := misuseReason(t, err); !strings.Contains(reason, "no Shutdown") {
		t.Fatalf("reason = %q, want the refusal of a constructor that returns no component", reason)
	}
}
