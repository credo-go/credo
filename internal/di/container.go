// Adapted from github.com/samber/do (MIT License).

package di

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"
)

// Container is a type-safe dependency injection container using Go generics.
// Services are registered with Provide and resolved with Resolve[T].
// All services use the Singleton lifecycle.
//
// The container moves through three phases. During registration, bindings are
// written and nothing is constructed. Seal freezes the registrations and
// validates the graph; Resolve is admitted only from then on. Shutdown enters
// the closing phase: Resolve is rejected with [ErrClosed], admitted builds are
// accounted for, and instances are shut down consumers-before-dependencies.
type Container struct {
	mu             sync.RWMutex
	registrations  map[reflect.Type]provider
	singletons     map[reflect.Type]*singletonEntry
	aliases        map[reflect.Type]reflect.Type // interface → concrete type (Alias)
	manyBindings   map[reflect.Type][]reflect.Type
	manyBindingSet map[reflect.Type]map[reflect.Type]struct{}
	// order holds the keys of registrations in registration order. Validation
	// walks it instead of the map, so its report reads the same on every run.
	order []reflect.Type
	// units is the component registry: every binding and every component
	// handed to Manage, in registration order — the teardown tie-break.
	units []*Unit
	// unitOf indexes the binding units by type.
	unitOf map[reflect.Type]*Unit
	// names indexes the components that carry a name of their own — every
	// managed component, and a binding given credo.ComponentName — by name.
	names map[string][]*Unit
	// resources holds, per resource identity token, the holders whose values
	// carry it.
	resources map[any][]*Unit
	// owners holds, per resource identity token, the one registration that
	// owns the resource: the first whose value claims it. The App starts the
	// resource, reports its readiness and tears it down through it alone.
	owners map[any]*Unit
	// unreached holds, per type an override left without the alias that
	// pointed at it, which override did so, and unreachedOrder their order;
	// Seal drops each one nothing else reaches into dropped.
	unreached      map[reflect.Type]string
	unreachedOrder []reflect.Type
	dropped        map[reflect.Type]string
	// callContext derives the context of a teardown call; see
	// SetCallContext. Written at setup only.
	callContext func(ctx context.Context, unitName string) context.Context

	// logger receives teardown diagnostics. Never nil; defaults to discard.
	logger *slog.Logger

	// frozen closes the registration window: set by Seal, by the validation-free
	// Freeze used for bootstrap teardown, and by Shutdown.
	frozen bool
	// trigger is what finalized the container (SealBy), recorded with frozen;
	// nil while it is open and when a shutdown froze it first.
	trigger *Trigger
	// sealed records that the seal ran (successfully or not). Resolve
	// admits a resolution only after it, sealing first when nothing has.
	sealed   bool
	sealOnce sync.Once
	sealErr  error

	// closing is set when Shutdown begins. From then on Resolve is rejected
	// with ErrClosed, no new construction is admitted, and results of builds
	// that were already running are withheld from callers.
	closing bool
	// shutdownCtx is the Shutdown context, recorded so a build completing after
	// the context ended can be routed to the late-cleanup path.
	shutdownCtx context.Context
	// teardownDone records that the shutdown pass returned its report.
	teardownDone bool
	// buildDone is a capacity-one wake-up for the shutdown pass: every build
	// completion performs a non-blocking send.
	buildDone chan struct{}
	// td is the drain's state from BeginTeardown on; nil before it.
	td *teardown
}

// entryState is the construction state of one singleton.
type entryState uint8

const (
	// entryUnbuilt: registered, constructor never started.
	entryUnbuilt entryState = iota
	// entryBuilding: a constructor is running; done is non-nil and open.
	entryBuilding
	// entryBuilt: value holds the instance (prebuilt or constructed).
	entryBuilt
	// entryFailed: the constructor returned an error or panicked; err holds
	// the terminal failure and no retry is attempted.
	entryFailed
)

// singletonEntry is the per-type construction record. Every field is written
// under Container.mu; constructors run outside the lock while the entry is in
// entryBuilding, and waiters block on done.
type singletonEntry struct {
	state entryState
	// done is closed when a build completes (built or failed). It is created
	// when the build is admitted and stays nil for prebuilt values.
	done  chan struct{}
	value any
	err   error
	// rejected is a value a constructor built that the container refused,
	// when the value is the App's alone: its identity is unusable, or no
	// other registration owns its resource. The construction failed, but the
	// drain still releases the value. A value refused because it claims a
	// resource another registration owns is that resource, released by its
	// owner, and is not kept.
	rejected any

	buildStart    time.Time
	buildDuration time.Duration

	// late marks an instance whose construction completed after the shutdown
	// context ended. It is owned by the separate late-cleanup path and never
	// by the shutdown pass.
	late bool
}

// New creates a new Container.
func New() *Container {
	return &Container{
		registrations:  make(map[reflect.Type]provider),
		singletons:     make(map[reflect.Type]*singletonEntry),
		aliases:        make(map[reflect.Type]reflect.Type),
		manyBindings:   make(map[reflect.Type][]reflect.Type),
		manyBindingSet: make(map[reflect.Type]map[reflect.Type]struct{}),
		unitOf:         make(map[reflect.Type]*Unit),
		names:          make(map[string][]*Unit),
		resources:      make(map[any][]*Unit),
		owners:         make(map[any]*Unit),
		unreached:      make(map[reflect.Type]string),
		dropped:        make(map[reflect.Type]string),

		logger:    slog.New(slog.DiscardHandler),
		buildDone: make(chan struct{}, 1),
	}
}

// SetLogger installs the logger that receives teardown diagnostics (Debug
// timings on success, Warn/Error for late completions and best-effort cleanup).
// A nil logger restores the discarding default. Must be called before Shutdown.
func (c *Container) SetLogger(l *slog.Logger) {
	if l == nil {
		l = slog.New(slog.DiscardHandler)
	}
	c.mu.Lock()
	c.logger = l
	c.mu.Unlock()
}

// Freeze closes the registration window without validating the graph or
// consuming Seal. It exists for bootstrap teardown: an App shut down before it
// ever served must stop accepting bindings, yet must not be validated (a
// half-registered graph is not an error at that point) and must not enter the
// closing phase before the drain stages that precede DI teardown have run.
func (c *Container) Freeze() {
	c.mu.Lock()
	c.frozen = true
	c.mu.Unlock()
}

// Has reports whether type T is registered, directly or through an alias. It
// never constructs anything and says nothing about the instance's health. The
// result is a snapshot of the registrations made so far.
func (c *Container) Has[T any]() bool {
	_, _, ok := c.findRegistration(reflect.TypeFor[T]())
	return ok
}

// findRegistration searches for a registration by type, following aliases.
// It returns the registration, the canonical (concrete) type under which the
// singleton is cached, and whether the lookup succeeded.
func (c *Container) findRegistration(t reflect.Type) (provider, reflect.Type, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.findRegistrationLocked(t)
}

func (c *Container) findRegistrationLocked(t reflect.Type) (provider, reflect.Type, bool) {
	// Direct registration lookup.
	if reg, ok := c.registrations[t]; ok {
		return reg, t, true
	}

	// Follow alias chain: interface → concrete type.
	if concrete, ok := c.aliases[t]; ok {
		if reg, ok := c.registrations[concrete]; ok {
			return reg, concrete, true
		}
	}

	return nil, t, false
}

// hasDirectRegistration reports whether a type has its own registration entry.
func (c *Container) hasDirectRegistration(t reflect.Type) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	_, ok := c.registrations[t]
	return ok
}

// collectionBindings returns a copy of the concrete types bound to an
// interface via BindMany, preserving binding order.
func (c *Container) collectionBindings(t reflect.Type) []reflect.Type {
	c.mu.RLock()
	defer c.mu.RUnlock()

	bindings := c.manyBindings[t]
	if len(bindings) == 0 {
		return nil
	}

	return slices.Clone(bindings)
}

func isInterfaceSlice(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Interface
}

// closedLocked rejects a write once the registration window has closed,
// naming what closed it: the trigger that finalized the container, or a
// shutdown that began before it. It returns nil while registration is open.
// c.mu must be held.
func (c *Container) closedLocked(op string, types ...reflect.Type) error {
	switch {
	case !c.frozen:
		return nil
	case c.closing || c.trigger == nil:
		return misuse(op, types, "called after shutdown began; registration ends when the App shuts down")
	default:
		return misuse(op, types, "called after the container was finalized by %s; %s", c.trigger.By,
			c.trigger.Remedy)
	}
}

// SetCallContext installs the function that derives the context of every
// teardown call the container makes on a component — Shutdown or Close —
// from the drain context and the unit's name. The root attaches the
// component's logger to it. Must be called before any Shutdown; nil leaves
// the context as it is.
func (c *Container) SetCallContext(fn func(ctx context.Context, unitName string) context.Context) {
	c.callContext = fn
}

// callCtx returns the context of a call on u.
func (c *Container) callCtx(ctx context.Context, u *Unit) context.Context {
	if c.callContext == nil {
		return ctx
	}
	return c.callContext(ctx, u.Name())
}
