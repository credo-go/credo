package credo_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// ownRes is a resource with a lifecycle that names itself as its identity,
// so a value that embeds it holds the same resource.
type ownRes struct {
	j    *journal
	name string
}

func newOwnRes(j *journal, name string) *ownRes { return &ownRes{j: j, name: name} }

func (r *ownRes) ResourceIdentity() any { return r }

func (r *ownRes) Start(context.Context) error {
	r.j.add("start:" + r.name)
	return nil
}

func (*ownRes) Ready(context.Context) error { return nil }

func (r *ownRes) Shutdown(context.Context) error {
	r.j.add("stop:" + r.name)
	return nil
}

func (*ownRes) Query() {}

func (*ownRes) Ping() {}

// ownWrap embeds the resource and keeps no state of its own.
type ownWrap struct{ *ownRes }

// ownClient holds the resource in a named field: a value of its own, which
// its constructor orders after the resource.
type ownClient struct{ res *ownRes }

// ownQuerier is an adapter's interface over the resource: it shows Query
// alone.
type ownQuerier interface{ Query() }

// ownLifecycle shows every capability of the resource and Query.
type ownLifecycle interface {
	credo.Component
	credo.Starter
	credo.Readier
	Query()
}

// ownComponent shows the lifecycle of the resource and nothing else:
// ownLifecycle contains it.
type ownComponent interface {
	credo.Component
	credo.Starter
	credo.Readier
}

// ownPinger shows the lifecycle of the resource and Ping: ownLifecycle does
// not contain it.
type ownPinger interface {
	ownComponent
	Ping()
}

// ownUser consumes the resource through a second type and records its own
// start and stop, so the order against the resource shows.
type ownUser struct{ j *journal }

func (u *ownUser) Start(context.Context) error {
	u.j.add("start:user")
	return nil
}

func (u *ownUser) Shutdown(context.Context) error {
	u.j.add("stop:user")
	return nil
}

// ownServe registers, starts the App with health installed, runs each of
// after, reads the /ready entries and shuts the App down.
func ownServe(t *testing.T, register func(app *credo.App), after ...func(app *credo.App)) []string {
	t.Helper()
	app := mustNew(t)
	register(app)
	app.UseHealth()
	startComponents(t, app)
	for _, fn := range after {
		fn(app)
	}
	names := readyNames(getReady(t, app))
	if err := shutdownApp(t, app, 2*time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	return names
}

// ownEvents fails the test unless the journal holds want, in order.
func ownEvents(t *testing.T, j *journal, want ...string) {
	t.Helper()
	if got := j.list(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

// ownStartFailure fails the test unless err is a failed start with an
// entry named name whose error contains want.
func ownStartFailure(t *testing.T, err error, name, want string) {
	t.Helper()
	entry := lifecycleEntry(t, err, name)
	if entry.Phase != credo.PhaseStart || entry.Err == nil || !strings.Contains(entry.Err.Error(), want) {
		t.Fatalf("entry = %+v\nwant a start failure containing %q", entry, want)
	}
}

// TestOwnership_WrapperBesideItsHandle: a wrapper that embeds the handle and
// is bound alone owns the resource. Beside the bound handle it is a second
// claim, refused whatever option it carries and whichever comes first:
// handed in, at the second call; built by a constructor, when the start walk
// builds the second of the two, the handle derived from the wrapper
// included, and so is it beside the handle handed to Manage; each refusal
// names the owner and the remedies — one of the two bound, or kept beside a
// Manage call, or the handle in a named field of the wrapper, ordered after
// the handle by a constructor that takes it or, for a wrapper handed in, by
// the identity it forwards. A wrapper that holds the handle in a named field
// and is built by a constructor that takes the handle's binding is a value
// of its own: a consumer of it starts after the handle and stops before it,
// and the handle keeps its one readiness entry.
func TestOwnership_WrapperBesideItsHandle(t *testing.T) {
	t.Run("bound alone", func(t *testing.T) {
		j := &journal{}
		ready := ownServe(t, func(app *credo.App) {
			app.ProvideValue(ownWrap{newOwnRes(j, "pool")}, credo.ComponentName("pool"))
			app.Provide(func(ownWrap) *ownUser { return &ownUser{j: j} })
		})
		if !slices.Equal(ready, []string{"pool"}) {
			t.Errorf("/ready entries = %q, want the wrapper's one entry", ready)
		}
		ownEvents(t, j, "start:pool", "start:user", "stop:user", "stop:pool")
	})
	for _, order := range []string{"handle first", "wrapper first"} {
		t.Run("a named field, built by a constructor, "+order, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			ready := ownServe(t, func(app *credo.App) {
				app.Provide(func(*ownClient) *ownUser { return &ownUser{j: j} })
				client := func() { app.Provide(func(r *ownRes) *ownClient { return &ownClient{res: r} }) }
				if order == "wrapper first" {
					client()
				}
				app.ProvideValue(r, credo.ComponentName("pool"))
				if order == "handle first" {
					client()
				}
			})
			if !slices.Equal(ready, []string{"pool"}) {
				t.Errorf("/ready entries = %q, want the handle's one entry", ready)
			}
			ownEvents(t, j, "start:pool", "start:user", "stop:user", "stop:pool")
		})
	}
	const handedIn = "and a resource has one owner; bind one of the two, or hold the *credo_test.ownRes in a named " +
		"field of credo_test.ownWrap, and order the credo_test.ownWrap after the *credo_test.ownRes: make it a " +
		"resource of its own, built by a constructor that takes the *credo_test.ownRes, or, when it releases no " +
		"state of its own, a holder that forwards the identity of the *credo_test.ownRes with a ResourceIdentity " +
		"method"
	for _, tc := range []struct {
		name string
		opts []credo.RegistrationOption
	}{
		{"handle first", nil},
		{"handle first, with credo.Ingress()", []credo.RegistrationOption{credo.Ingress()}},
		{"handle first, with credo.ComponentName", []credo.RegistrationOption{credo.ComponentName("wrap")}},
		{"handle first, with credo.OptionalReadiness()", []credo.RegistrationOption{credo.OptionalReadiness()}},
		{"handle first, with credo.Borrowed()", []credo.RegistrationOption{credo.Borrowed()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := mustNew(t)
			r := newOwnRes(&journal{}, "pool")
			app.ProvideValue(r)
			registerWant(t, mustPanicMessage(t, func() { app.ProvideValue(ownWrap{r}, tc.opts...) }),
				"credo: App.ProvideValue[credo_test.ownWrap]: credo_test.ownWrap holds the resource that the "+
					"ProvideValue binding of *credo_test.ownRes owns, "+handedIn)
		})
	}
	t.Run("wrapper first", func(t *testing.T) {
		app := mustNew(t)
		r := newOwnRes(&journal{}, "pool")
		app.ProvideValue(ownWrap{r})
		registerWant(t, mustPanicMessage(t, func() { app.ProvideValue(r) }),
			"credo: App.ProvideValue[*credo_test.ownRes]: *credo_test.ownRes holds the resource that the "+
				"ProvideValue binding of credo_test.ownWrap owns, "+handedIn)
	})
	t.Run("handle handed to Manage first", func(t *testing.T) {
		app := mustNew(t)
		r := newOwnRes(&journal{}, "pool")
		app.Manage(r)
		registerWant(t, mustPanicMessage(t, func() { app.ProvideValue(ownWrap{r}) }),
			"credo: App.ProvideValue[credo_test.ownWrap]: credo_test.ownWrap holds the resource that the value "+
				"handed to Manage as *credo_test.ownRes owns, and a resource has one owner; keep one of the two "+
				"registrations, or hold the *credo_test.ownRes in a named field of credo_test.ownWrap, and order the "+
				"credo_test.ownWrap after the *credo_test.ownRes: make it a resource of its own, built by a "+
				"constructor that takes the *credo_test.ownRes, bound in place of the value handed to Manage as "+
				"*credo_test.ownRes, or, when it releases no state of its own, a holder that forwards the identity "+
				"of the *credo_test.ownRes with a ResourceIdentity method")
	})
	for _, order := range []string{"handle first", "wrapper first"} {
		t.Run("a constructor's wrapper, "+order, func(t *testing.T) {
			app := mustNew(t)
			r := newOwnRes(&journal{}, "pool")
			wrap := func() { app.Provide(func(r *ownRes) ownWrap { return ownWrap{r} }) }
			if order == "handle first" {
				app.ProvideValue(r)
				wrap()
			} else {
				wrap()
				app.ProvideValue(r)
			}
			ownStartFailure(t, app.Start(t.Context()), "credo_test.ownWrap", "credo_test.ownWrap holds the "+
				"resource that the ProvideValue binding of *credo_test.ownRes owns, and a resource has one owner; "+
				"bind one of the two, or hold the *credo_test.ownRes in a named field of credo_test.ownWrap, and "+
				"order the credo_test.ownWrap after the *credo_test.ownRes: make it a resource of its own, built by "+
				"its constructor, which takes the *credo_test.ownRes")
		})
	}
	const wrapperOwns = "*credo_test.ownRes holds the resource that the ProvideValue binding of credo_test.ownWrap " +
		"owns, and a resource has one owner; bind one of the two, or hold the *credo_test.ownRes in a named field " +
		"of credo_test.ownWrap, and order the credo_test.ownWrap after the *credo_test.ownRes: make it a resource " +
		"of its own, built by a constructor that takes the *credo_test.ownRes"
	for _, tc := range []struct {
		name   string
		handle func(r *ownRes) any
	}{
		{"a handle a constructor builds beside the wrapper", func(r *ownRes) any {
			return func() *ownRes { return r }
		}},
		{"the handle derived from the wrapper", func(*ownRes) any {
			return func(w ownWrap) *ownRes { return w.ownRes }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			app := mustNew(t)
			app.ProvideValue(ownWrap{r}, credo.ComponentName("pool"))
			app.Provide(tc.handle(r))
			ownStartFailure(t, app.Start(t.Context()), "*credo_test.ownRes", wrapperOwns)
			ownEvents(t, j, "start:pool", "stop:pool")
		})
	}
	t.Run("both built by constructors", func(t *testing.T) {
		j := &journal{}
		r := newOwnRes(j, "pool")
		app := mustNew(t)
		app.Provide(func() ownWrap { return ownWrap{r} })
		app.Provide(func() *ownRes { return r })
		ownStartFailure(t, app.Start(t.Context()), "*credo_test.ownRes", "*credo_test.ownRes holds the "+
			"resource that the Provide binding of credo_test.ownWrap owns, and a resource has one owner; bind one "+
			"of the two, or hold the *credo_test.ownRes in a named field of credo_test.ownWrap, and order the "+
			"credo_test.ownWrap after the *credo_test.ownRes: make it a resource of its own, built by its "+
			"constructor, which takes the *credo_test.ownRes")
		ownEvents(t, j, "start:pool", "stop:pool")
	})
}

// TestOwnership_OnePointerTwoBindings: one pointer with a lifecycle under a
// second, interface type is an app.Alias — of the pointer's type, or of an
// interface that contains the second — and is started, readied and shut
// down once, through its owner. A second binding of the pointer is refused
// at the call, naming the first as the owner and the Alias to bind: an
// interface the owner's type implements is an Alias of that type; the
// pointer's type beside an interface that owns it is the binding the
// interface becomes an Alias of; and an interface beside one that does not
// contain it takes the pointer's type as the one binding, with each
// interface an Alias of it.
func TestOwnership_OnePointerTwoBindings(t *testing.T) {
	for _, tc := range []struct {
		name     string
		register func(app *credo.App, r *ownRes, j *journal)
		ready    string
	}{
		{"an Alias of the pointer's type", func(app *credo.App, r *ownRes, j *journal) {
			app.ProvideValue(r)
			app.Alias[ownLifecycle, *ownRes]()
			app.Provide(func(ownLifecycle) *ownUser { return &ownUser{j: j} })
		}, "*credo_test.ownRes"},
		{"an Alias of an interface that contains it", func(app *credo.App, r *ownRes, j *journal) {
			app.ProvideValue[ownLifecycle](r)
			app.Alias[ownComponent, ownLifecycle]()
			app.Provide(func(ownComponent) *ownUser { return &ownUser{j: j} })
		}, "credo_test.ownLifecycle"},
		{"the pointer's type, each interface an Alias of it", func(app *credo.App, r *ownRes, j *journal) {
			app.ProvideValue(r)
			app.Alias[ownLifecycle, *ownRes]()
			app.Alias[ownPinger, *ownRes]()
			app.Provide(func(ownLifecycle, ownPinger) *ownUser { return &ownUser{j: j} })
		}, "*credo_test.ownRes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			ready := ownServe(t, func(app *credo.App) { tc.register(app, r, j) })
			if !slices.Equal(ready, []string{tc.ready}) {
				t.Errorf("/ready entries = %q, want the owner's one entry", ready)
			}
			ownEvents(t, j, "start:pool", "start:user", "stop:user", "stop:pool")
		})
	}
	for _, tc := range []struct {
		name          string
		first, second func(app *credo.App, r *ownRes)
		want          string
	}{
		{"an interface after the pointer", func(app *credo.App, r *ownRes) { app.ProvideValue(r) },
			func(app *credo.App, r *ownRes) { app.ProvideValue[ownLifecycle](r) },
			"credo: App.ProvideValue[credo_test.ownLifecycle]: credo_test.ownLifecycle holds the resource that " +
				"the ProvideValue binding of *credo_test.ownRes owns, and a resource has one owner; bind it with " +
				"app.Alias[credo_test.ownLifecycle, *credo_test.ownRes]() in place of ProvideValue"},
		{"the pointer after an interface", func(app *credo.App, r *ownRes) { app.ProvideValue[ownLifecycle](r) },
			func(app *credo.App, r *ownRes) { app.ProvideValue(r) },
			"credo: App.ProvideValue[*credo_test.ownRes]: *credo_test.ownRes holds the resource that the " +
				"ProvideValue binding of credo_test.ownLifecycle owns, and a resource has one owner; bind " +
				"credo_test.ownLifecycle with app.Alias[credo_test.ownLifecycle, *credo_test.ownRes]() in place of " +
				"the ProvideValue binding of credo_test.ownLifecycle"},
		{"a second interface the first contains", func(app *credo.App, r *ownRes) {
			app.ProvideValue[ownLifecycle](r)
		}, func(app *credo.App, r *ownRes) { app.ProvideValue[ownComponent](r) },
			"credo: App.ProvideValue[credo_test.ownComponent]: credo_test.ownComponent holds the resource that " +
				"the ProvideValue binding of credo_test.ownLifecycle owns, and a resource has one owner; bind it with " +
				"app.Alias[credo_test.ownComponent, credo_test.ownLifecycle]() in place of ProvideValue"},
		{"a second interface the first does not contain", func(app *credo.App, r *ownRes) {
			app.ProvideValue[ownLifecycle](r)
		}, func(app *credo.App, r *ownRes) { app.ProvideValue[ownPinger](r) },
			"credo: App.ProvideValue[credo_test.ownPinger]: credo_test.ownPinger holds the resource that the " +
				"ProvideValue binding of credo_test.ownLifecycle owns, and a resource has one owner; bind the " +
				"concrete type, *credo_test.ownRes, in place of the ProvideValue binding of credo_test.ownLifecycle, " +
				"and each interface with app.Alias: app.Alias[credo_test.ownLifecycle, *credo_test.ownRes]() and " +
				"app.Alias[credo_test.ownPinger, *credo_test.ownRes]()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := mustNew(t)
			r := newOwnRes(&journal{}, "pool")
			tc.first(app, r)
			registerWant(t, mustPanicMessage(t, func() { tc.second(app, r) }), tc.want)
		})
	}
}

// TestOwnership_AdapterConstructor: an adapter's interface over the resource
// is an app.Alias of the resource's type, started with its owner: a consumer
// of the adapter starts after the resource and stops before it. A
// constructor that returns the resource as the adapter's interface claims
// the resource; nothing plans it, so it is refused when it is built — at its
// first Resolve, or in the start walk when a component consumes it — naming
// the Alias, whichever was registered first.
func TestOwnership_AdapterConstructor(t *testing.T) {
	t.Run("an Alias", func(t *testing.T) {
		j := &journal{}
		ready := ownServe(t, func(app *credo.App) {
			app.ProvideValue(newOwnRes(j, "pool"))
			app.Alias[ownQuerier, *ownRes]()
			app.Provide(func(ownQuerier) *ownUser { return &ownUser{j: j} })
		})
		if !slices.Equal(ready, []string{"*credo_test.ownRes"}) {
			t.Errorf("/ready entries = %q, want the owner's one entry", ready)
		}
		ownEvents(t, j, "start:pool", "start:user", "stop:user", "stop:pool")
	})
	adapter := func(app *credo.App) {
		app.Provide(func(r *ownRes) ownQuerier { return r })
	}
	const want = "credo_test.ownQuerier holds the resource that the ProvideValue binding of *credo_test.ownRes " +
		"owns, and a resource has one owner; bind it with app.Alias[credo_test.ownQuerier, *credo_test.ownRes]() " +
		"in place of its constructor"
	for _, order := range []string{"owner first", "adapter first"} {
		t.Run("a constructor, "+order+", refused at Resolve", func(t *testing.T) {
			j := &journal{}
			app := mustNew(t)
			if order == "owner first" {
				app.ProvideValue(newOwnRes(j, "pool"))
				adapter(app)
			} else {
				adapter(app)
				app.ProvideValue(newOwnRes(j, "pool"))
			}
			startComponents(t, app)
			if _, err := app.Resolve[ownQuerier](); err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("Resolve() = %v\nwant it to end with %q", err, want)
			}
			if err := shutdownApp(t, app, 2*time.Second); err != nil {
				t.Fatalf("Shutdown() = %v", err)
			}
			ownEvents(t, j, "start:pool", "stop:pool")
		})
	}
	t.Run("a constructor consumed by a component", func(t *testing.T) {
		app := mustNew(t)
		app.ProvideValue(newOwnRes(&journal{}, "pool"))
		adapter(app)
		app.Provide(func(ownQuerier) *ownUser { return &ownUser{j: &journal{}} })
		if err := app.Start(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Start() = %v\nwant it to contain %q", err, want)
		}
	})
}

// ownEmbedder is a worker that embeds the resource: it holds the resource
// and its Start, Ready and Shutdown are the resource's.
type ownEmbedder struct{ *ownRes }

func (*ownEmbedder) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// ownHolder is a worker that holds the resource in a named field.
type ownHolder struct {
	res  *ownRes
	ran  chan struct{}
	once sync.Once
}

func (w *ownHolder) Run(ctx context.Context) error {
	w.once.Do(func() { close(w.ran) })
	<-ctx.Done()
	return nil
}

// TestOwnership_WorkerConstructorValue: the value a worker's constructor or
// a Manage constructor builds is not a binding. One that embeds a bound
// resource fails the start, registered before the binding or after it,
// naming the named field and the constructor that orders it; one that
// returns the binding's own value under another result type names the
// remedy that drops the second registration (declared to return the
// binding's type, it fails Finalize:
// TestManage_ConstructorBoundResultTypeFailsFinalize). A worker that holds
// the resource in a named field leaves it its owner's. A binding of the
// value a worker's constructor builds, built after it, is refused, naming
// the run function that lets the binding own the value.
func TestOwnership_WorkerConstructorValue(t *testing.T) {
	for _, order := range []string{"binding first", "constructor first"} {
		register := func(app *credo.App, r *ownRes, second func()) {
			if order == "binding first" {
				app.ProvideValue(r)
				second()
				return
			}
			second()
			app.ProvideValue(r)
		}
		t.Run("a worker that embeds the resource, "+order, func(t *testing.T) {
			app := mustNew(t)
			register(app, newOwnRes(&journal{}, "pool"), func() {
				app.Workers().Continuous("relay", func(r *ownRes) *ownEmbedder { return &ownEmbedder{r} })
			})
			ownStartFailure(t, app.Start(t.Context()), "worker-value:relay", `the value `+
				`Workers.Continuous("relay") builds, a *credo_test.ownEmbedder, holds the resource that the `+
				"ProvideValue binding of *credo_test.ownRes owns, and a resource has one owner; hold the "+
				"*credo_test.ownRes in a named field of *credo_test.ownEmbedder, and order the "+
				"*credo_test.ownEmbedder after the *credo_test.ownRes: make it a resource of its own, built by its "+
				"constructor, which takes the *credo_test.ownRes")
		})
		t.Run("a worker that holds the resource in a named field, "+order, func(t *testing.T) {
			j := &journal{}
			var w *ownHolder
			ready := ownServe(t, func(app *credo.App) {
				register(app, newOwnRes(j, "pool"), func() {
					app.Workers().Continuous("relay", func(r *ownRes) *ownHolder {
						w = &ownHolder{res: r, ran: make(chan struct{})}
						return w
					})
				})
			})
			if !slices.Equal(ready, []string{"*credo_test.ownRes"}) {
				t.Errorf("/ready entries = %q, want the owner's one entry", ready)
			}
			ownEvents(t, j, "start:pool", "stop:pool")
		})
		t.Run("a Manage constructor that wraps the resource, "+order, func(t *testing.T) {
			app := mustNew(t)
			register(app, newOwnRes(&journal{}, "pool"), func() {
				app.Manage(func(r *ownRes) ownWrap { return ownWrap{r} }, credo.ComponentName("wrap"))
			})
			ownStartFailure(t, app.Start(t.Context()), "wrap", "the value the constructor handed to "+
				"Manage(wrap) builds, a credo_test.ownWrap, holds the resource that the ProvideValue binding of "+
				"*credo_test.ownRes owns, and a resource has one owner; hold the *credo_test.ownRes in a named "+
				"field of credo_test.ownWrap, and order the credo_test.ownWrap after the *credo_test.ownRes: make "+
				"it a resource of its own, built by its constructor, which takes the *credo_test.ownRes")
		})
		t.Run("a Manage constructor that returns the binding's value, "+order, func(t *testing.T) {
			app := mustNew(t)
			register(app, newOwnRes(&journal{}, "pool"), func() {
				app.Manage(func(r *ownRes) credo.Component { return r }, credo.ComponentName("again"))
			})
			ownStartFailure(t, app.Start(t.Context()), "again", "the value the constructor handed to "+
				"Manage(again) builds, a *credo_test.ownRes, holds the resource that the ProvideValue binding of "+
				"*credo_test.ownRes owns, and a resource has one owner; drop the Manage call, since that binding "+
				"already owns the value")
		})
	}
	t.Run("a binding of the worker's value, built after it", func(t *testing.T) {
		app := mustNew(t)
		e := &ownEmbedder{newOwnRes(&journal{}, "pool")}
		app.Workers().Continuous("relay", func() *ownEmbedder { return e })
		app.Provide(func() ownLifecycle { return e })
		ownStartFailure(t, app.Start(t.Context()), "credo_test.ownLifecycle", `credo_test.ownLifecycle holds the `+
			`resource that the value the constructor of Workers.Continuous("relay") builds owns, and a resource has `+
			`one owner; `+
			`register Workers.Continuous("relay") by a run function that takes the credo_test.ownLifecycle, in `+
			"place of its constructor, so that the binding owns the value")
	})
}

// TestOwnership_ParentManagesChild: a child App handed to its parent's
// Manage is a resource of its own beside a resource both containers hold —
// the parent owns the pool and the child borrows it — so the pool is
// started and shut down once, whichever comes first. The child App handed
// to Manage twice, or bound beside the Manage call, is refused at the
// second call, naming the first as the owner.
func TestOwnership_ParentManagesChild(t *testing.T) {
	for _, order := range []string{"pool first", "child first"} {
		t.Run(order, func(t *testing.T) {
			j := &journal{}
			pool := newOwnRes(j, "pool")
			child := mustNew(t)
			child.ProvideValue(pool, credo.Borrowed())
			ready := ownServe(t, func(parent *credo.App) {
				if order == "pool first" {
					parent.ProvideValue(pool)
				}
				parent.Mount("/c", child)
				parent.Manage(child, credo.ComponentName("child"))
				if order == "child first" {
					parent.ProvideValue(pool)
				}
			})
			if !slices.Equal(ready, []string{"*credo_test.ownRes"}) {
				t.Errorf("/ready entries = %q, want the pool's one entry", ready)
			}
			ownEvents(t, j, "start:pool", "stop:pool")
		})
	}
	t.Run("handed to Manage twice", func(t *testing.T) {
		child := mustNew(t)
		parent := mustNew(t)
		parent.Manage(child)
		registerWant(t, mustPanicMessage(t, func() { parent.Manage(child, credo.ComponentName("again")) }),
			"credo: App.Manage[*credo.App]: Manage(again) holds the resource that the value handed to Manage as "+
				"*credo.App owns, and a resource has one owner; hand each resource to Manage once")
	})
	t.Run("bound, then handed to Manage", func(t *testing.T) {
		child := mustNew(t)
		parent := mustNew(t)
		parent.ProvideValue(child)
		registerWant(t, mustPanicMessage(t, func() { parent.Manage(child) }),
			"credo: App.Manage[*credo.App]: Manage(*credo.App) holds the resource that the ProvideValue binding "+
				"of *credo.App owns, and a resource has one owner; drop the Manage call, since that binding already "+
				"owns it")
	})
	t.Run("handed to Manage, then bound", func(t *testing.T) {
		child := mustNew(t)
		parent := mustNew(t)
		parent.Manage(child)
		registerWant(t, mustPanicMessage(t, func() { parent.ProvideValue(child) }),
			"credo: App.ProvideValue[*credo.App]: *credo.App holds the resource that the value handed to Manage "+
				"as *credo.App owns, and a resource has one owner; drop the Manage call, so that the binding owns "+
				"the value")
	})
}

// ownPlain has no lifecycle and shows three interfaces.
type ownPlain struct{ _ byte }

func (*ownPlain) A() {}
func (*ownPlain) B() {}
func (*ownPlain) C() {}

type (
	ownA interface{ A() }
	ownB interface{ B() }
	ownC interface{ C() }
)

// ownConn is a connection released with Close.
type ownConn struct{ j *journal }

func (c *ownConn) Close() error {
	c.j.add("close:conn")
	return nil
}

func (*ownConn) Exec() {}

type ownExecer interface{ Exec() }

// ownExecUser consumes the connection through ownExecer.
type ownExecUser struct{ j *journal }

func (u *ownExecUser) Shutdown(context.Context) error {
	u.j.add("stop:exec-user")
	return nil
}

// TestOwnership_NoLifecycleManyBindings: one pointer with no lifecycle under
// several interface bindings, the concrete type never bound, is accepted
// with no declaration in any order; so is a value with Close that no
// registration claims, which the App never closes.
func TestOwnership_NoLifecycleManyBindings(t *testing.T) {
	p := &ownPlain{}
	app := mustNew(t)
	app.ProvideValue[ownC](p)
	app.ProvideValue[ownA](p)
	app.ProvideValue[ownB](p)
	startComponents(t, app)
	if app.MustResolve[ownA]() != ownA(p) || app.MustResolve[ownB]() != ownB(p) || app.MustResolve[ownC]() != ownC(p) {
		t.Error("the bindings resolve to different values")
	}
	if app.Has[*ownPlain]() {
		t.Error("the concrete type is bound")
	}
	if err := shutdownApp(t, app, 2*time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}

	j := &journal{}
	conn := &ownConn{j: j}
	ownServe(t, func(app *credo.App) {
		app.ProvideValue[ownExecer](conn)
		app.ProvideValue[interface{ Close() error }](conn)
	})
	ownEvents(t, j)
}

// TestOwnership_CloseOwnerAndSecondBinding: one pointer with Close under two
// bindings, one of which carries credo.CloseOnShutdown(), in either order:
// the other claims nothing, so it is a plain holder and needs no
// declaration; the connection is closed once, after a consumer of either
// binding.
func TestOwnership_CloseOwnerAndSecondBinding(t *testing.T) {
	for _, order := range []string{"owner first", "owner second"} {
		t.Run(order, func(t *testing.T) {
			j := &journal{}
			conn := &ownConn{j: j}
			ownServe(t, func(app *credo.App) {
				if order == "owner first" {
					app.ProvideValue(conn, credo.CloseOnShutdown())
					app.ProvideValue[ownExecer](conn)
				} else {
					app.ProvideValue[ownExecer](conn)
					app.ProvideValue(conn, credo.CloseOnShutdown())
				}
				app.Provide(func(ownExecer) *ownExecUser { return &ownExecUser{j: j} })
			}, func(app *credo.App) { app.MustResolve[*ownExecUser]() })
			ownEvents(t, j, "stop:exec-user", "close:conn")
		})
	}
}

// ownIndex holds the resource without its lifecycle: it names the resource
// as its identity, and has no Shutdown of its own.
type ownIndex struct{ r *ownRes }

func (i ownIndex) ResourceIdentity() any { return i.r }

// TestOwnership_OwnerAfterAHolder: a value a constructor builds that claims
// a resource a plain holder already holds, while no registration owns it,
// fails its build — a Provide binding, a worker constructor's value, a Manage
// constructor's value — whichever was registered first, since the holder
// handed in exists before anything is built; each names the holder and the
// remedies that fit the owner: give the owner as a value, or derive the
// holder from the owner's binding. A holder that is an interface over the
// resource itself is told of Alias. Nothing is started, and the drain
// releases the refused value, which no other registration owns.
func TestOwnership_OwnerAfterAHolder(t *testing.T) {
	const holder = "the ProvideValue binding of credo_test.ownIndex already holds, and the owner of a resource " +
		"exists before any value that holds it; "
	for _, tc := range []struct {
		name     string
		register func(app *credo.App, r *ownRes)
		entry    string
		want     string
	}{
		{"a Provide owner", func(app *credo.App, r *ownRes) {
			app.Provide(func() *ownRes { return r })
		}, "*credo_test.ownRes", "di: constructing *credo_test.ownRes: the Provide binding of *credo_test.ownRes " +
			"claims the resource that " + holder + "bind the *credo_test.ownRes with ProvideValue, or build " +
			"credo_test.ownIndex with a constructor that takes the *credo_test.ownRes in place of ProvideValue, so " +
			"that the owner exists first"},
		{"a worker constructor's value", func(app *credo.App, r *ownRes) {
			app.Workers().Continuous("relay", func() *ownEmbedder { return &ownEmbedder{r} })
		}, "worker-value:relay", `di: constructing *credo_test.ownEmbedder: the value Workers.Continuous("relay") ` +
			"builds, a *credo_test.ownEmbedder, claims the resource that " + holder + "bind the " +
			"*credo_test.ownEmbedder in place of the worker's constructor — with ProvideValue, or with Provide and " +
			"build credo_test.ownIndex with a constructor that takes the *credo_test.ownEmbedder in place of " +
			"ProvideValue — and register the worker by its run function, the method expression " +
			"(*credo_test.ownEmbedder).Run, so that the owner exists first"},
		{"a Manage constructor's value", func(app *credo.App, r *ownRes) {
			app.Manage(func() *ownRes { return r }, credo.ComponentName("pool"))
		}, "pool", "di: constructing *credo_test.ownRes: the value the constructor handed to Manage(pool) builds, " +
			"a *credo_test.ownRes, claims the resource that " + holder + "hand the *credo_test.ownRes to Manage as a " +
			"value, or bind it in place of the Manage call — with ProvideValue, or with Provide and build " +
			"credo_test.ownIndex with a constructor that takes the *credo_test.ownRes in place of ProvideValue — so " +
			"that the owner exists first"},
	} {
		for _, order := range []string{"holder first", "owner first"} {
			t.Run(tc.name+", "+order, func(t *testing.T) {
				j := &journal{}
				r := newOwnRes(j, "pool")
				app := mustNew(t)
				if order == "owner first" {
					tc.register(app, r)
				}
				app.ProvideValue(ownIndex{r})
				if order == "holder first" {
					tc.register(app, r)
				}
				entry := lifecycleEntry(t, app.Start(t.Context()), tc.entry)
				if entry.Phase != credo.PhaseStart || entry.Err == nil || entry.Err.Error() != tc.want {
					t.Fatalf("entry = %+v\nwant a start failure %q", entry, tc.want)
				}
				ownEvents(t, j, "stop:pool")
			})
		}
	}
	t.Run("an interface over a client a constructor builds with credo.CloseOnShutdown()", func(t *testing.T) {
		j := &journal{}
		conn := &ownConn{j: j}
		app := mustNew(t)
		app.ProvideValue[ownExecer](conn)
		app.Provide(func() *ownConn { return conn }, credo.CloseOnShutdown())
		startComponents(t, app)
		const want = "di: constructing *credo_test.ownConn: the Provide binding of *credo_test.ownConn claims the " +
			"resource that the ProvideValue binding of credo_test.ownExecer already holds, and the owner of a " +
			"resource exists before any value that holds it; bind the *credo_test.ownConn with ProvideValue, or " +
			"bind credo_test.ownExecer with app.Alias[credo_test.ownExecer, *credo_test.ownConn]() in place of " +
			"ProvideValue, so that the owner exists first"
		if _, err := app.Resolve[*ownConn](); err == nil || err.Error() != want {
			t.Fatalf("Resolve() = %v\nwant %q", err, want)
		}
		if err := shutdownApp(t, app, 2*time.Second); err != nil {
			t.Fatalf("Shutdown() = %v", err)
		}
		ownEvents(t, j, "close:conn")
	})
}

// TestOwnership_HolderStartsAfterItsOwner: a plain holder — ownIndex, which
// forwards the resource's identity, has no Shutdown and carries no option —
// depends on the owner of its resource. A consumer of the holder that has
// Start, registered before both, starts after the owner and stops before it,
// with the holder and its owner both handed in, in either order, or the
// holder built from the owner's binding while a constructor builds the owner
// too, in either order; /ready shows the owner's one entry.
func TestOwnership_HolderStartsAfterItsOwner(t *testing.T) {
	for _, tc := range []struct {
		name     string
		register func(app *credo.App, r *ownRes)
	}{
		{"handed in before its owner", func(app *credo.App, r *ownRes) {
			app.ProvideValue(ownIndex{r})
			app.ProvideValue(r, credo.ComponentName("pool"))
		}},
		{"handed in after its owner", func(app *credo.App, r *ownRes) {
			app.ProvideValue(r, credo.ComponentName("pool"))
			app.ProvideValue(ownIndex{r})
		}},
		{"built from its owner's binding, both constructors, holder first", func(app *credo.App, r *ownRes) {
			app.Provide(func(r *ownRes) ownIndex { return ownIndex{r} })
			app.Provide(func() *ownRes { return r }, credo.ComponentName("pool"))
		}},
		{"built from its owner's binding, both constructors, owner first", func(app *credo.App, r *ownRes) {
			app.Provide(func() *ownRes { return r }, credo.ComponentName("pool"))
			app.Provide(func(r *ownRes) ownIndex { return ownIndex{r} })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			ready := ownServe(t, func(app *credo.App) {
				app.Provide(func(ownIndex) *ownUser { return &ownUser{j: j} })
				tc.register(app, r)
			})
			if !slices.Equal(ready, []string{"pool"}) {
				t.Errorf("/ready entries = %q, want the owner's one entry", ready)
			}
			ownEvents(t, j, "start:pool", "start:user", "stop:user", "stop:pool")
		})
	}
}

// TestOwnership_HolderBuiltWithoutItsOwner: a plain holder a constructor
// builds without taking its owner's binding fails the start before the
// consumer that uses it starts, naming the owner and the remedy, whatever
// the registration order, and the owner is torn down once; built from the
// owner's binding, the holder is accepted
// (TestOwnership_HolderStartsAfterItsOwner).
func TestOwnership_HolderBuiltWithoutItsOwner(t *testing.T) {
	const want = "the Provide binding of credo_test.ownIndex holds the resource that the ProvideValue binding of " +
		"*credo_test.ownRes owns, and its constructor reaches the owner through none of its parameters, so the " +
		"start, planned before anything is built, cannot order its consumers after the owner; have the " +
		"constructor of credo_test.ownIndex take the *credo_test.ownRes"
	for _, order := range []string{"owner first", "holder first"} {
		t.Run(order, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			app := mustNew(t)
			app.Provide(func(ownIndex) *ownUser { return &ownUser{j: j} })
			if order == "owner first" {
				app.ProvideValue(r, credo.ComponentName("pool"))
			}
			app.Provide(func() ownIndex { return ownIndex{r} })
			if order == "holder first" {
				app.ProvideValue(r, credo.ComponentName("pool"))
			}
			if err := app.Start(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Start() = %v\nwant it to contain %q", err, want)
			}
			if n := j.count("start:user"); n != 0 {
				t.Errorf("events = %q, want the consumer never started", j.list())
			}
			if n := j.count("stop:pool"); n != 1 {
				t.Errorf("events = %q, want the owner's one teardown", j.list())
			}
		})
	}
}

// TestOwnership_HolderOfAnIngressOwner: an internal component that uses a
// plain holder handed in, whose resource an ingress registration owns, fails
// Finalize — the holder registered before the owner or after it — naming the
// path through the holder and both remedies; nothing is started.
func TestOwnership_HolderOfAnIngressOwner(t *testing.T) {
	const want = "di: internal component *credo_test.ownUser depends on the ingress component *credo_test.ownRes: " +
		"*credo_test.ownUser → credo_test.ownIndex → *credo_test.ownRes; declare *credo_test.ownUser ingress " +
		"with credo.Ingress(), or split *credo_test.ownRes so that what internal components use is an internal " +
		"part it depends on"
	for _, order := range []string{"owner first", "holder first"} {
		t.Run(order, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			app := mustNew(t)
			if order == "owner first" {
				app.ProvideValue(r, credo.Ingress())
			}
			app.ProvideValue(ownIndex{r})
			app.Provide(func(ownIndex) *ownUser { return &ownUser{j: j} })
			if order == "holder first" {
				app.ProvideValue(r, credo.Ingress())
			}
			if err := app.Finalize(); err == nil || err.Error() != want {
				t.Fatalf("Finalize() = %v\nwant %q", err, want)
			}
			if err := app.Start(t.Context()); err == nil {
				t.Fatal("Start() = nil, want the Finalize error")
			}
			ownEvents(t, j)
		})
	}
}

// TestOwnership_OwnerBuiltFromAConsumerOfItsHolder: a holder handed in, a
// consumer of the holder that has Start, and the owner built by a constructor
// that takes that consumer. The owner is built after the holder exists, so
// its build is refused, naming the holder and both remedies — resolved before
// the start or built by the start walk — and the start fails; the drain
// releases the refused value, which no registration owns. Accepted, the
// holder's edge to the owner would close a cycle with the owner's parameter,
// and the start would call neither Start.
func TestOwnership_OwnerBuiltFromAConsumerOfItsHolder(t *testing.T) {
	const want = "di: constructing *credo_test.ownRes: the Provide binding of *credo_test.ownRes claims the " +
		"resource that the ProvideValue binding of credo_test.ownIndex already holds, and the owner of a resource " +
		"exists before any value that holds it; bind the *credo_test.ownRes with ProvideValue, or build " +
		"credo_test.ownIndex with a constructor that takes the *credo_test.ownRes in place of ProvideValue, so " +
		"that the owner exists first"
	for _, when := range []string{"resolved before the start", "built by the start walk"} {
		t.Run(when, func(t *testing.T) {
			j := &journal{}
			r := newOwnRes(j, "pool")
			app := mustNew(t)
			app.ProvideValue(ownIndex{r})
			app.Provide(func(ownIndex) *ownUser { return &ownUser{j: j} })
			app.Provide(func(*ownUser) *ownRes { return r })
			if when == "resolved before the start" {
				if _, err := app.Resolve[*ownRes](); err == nil || err.Error() != want {
					t.Fatalf("Resolve() = %v\nwant %q", err, want)
				}
			}
			err := app.Start(t.Context())
			entry := lifecycleEntry(t, err, "*credo_test.ownRes")
			if entry.Phase != credo.PhaseStart || entry.Err == nil || entry.Err.Error() != want {
				t.Fatalf("entry = %+v\nwant a start failure %q", entry, want)
			}
			ownEvents(t, j, "start:user", "stop:pool", "stop:user")
		})
	}
}
