package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/internal/appcall"
	"github.com/credo-go/credo/store"
)

const (
	// DefaultLookupInterval is the time between two loads of a [Lookup] whose
	// LookupConfig.Interval is zero.
	DefaultLookupInterval = time.Minute
	// DefaultLoadTimeout is the time limit of a load whose
	// LookupConfig.LoadTimeout is zero.
	DefaultLoadTimeout = 30 * time.Second
)

// LookupConfig configures a [Lookup]. A zero field selects its default.
type LookupConfig struct {
	// Interval is the time between two loads, with a jitter of a tenth of it
	// either way so that replicas do not load together. Zero selects
	// [DefaultLookupInterval]. It bounds how long a change that nothing
	// signals, such as one made by hand in the database, stays unseen.
	Interval time.Duration

	// DisableInterval turns the interval off: the lookup then loads at its
	// start, on [Lookup.Invalidate] and [Lookup.Refresh], and again after a
	// load that failed.
	DisableInterval bool

	// LoadTimeout is the time limit of one load, the first included, and of
	// one [Lookup.OnChange] callback. Zero selects [DefaultLoadTimeout]. A load
	// that ends after it has failed, whatever it returned. The limit reaches
	// the code through its context: a loader that ignores its context holds
	// the lookup until it returns.
	LoadTimeout time.Duration

	// OptionalStart lets the App start when the first load, or a callback on
	// it, fails. The failure is logged, the lookup goes on loading, and it
	// reports itself not ready until a load has succeeded;
	// credo.OptionalReadiness() at its registration keeps that from gating the
	// App's readiness.
	OptionalStart bool

	// UnreadyAfterLoadAge makes the lookup report itself not ready when its
	// last successful load is older than this. Zero sets no such condition. It
	// has to be longer than the time between two loads. With DisableInterval a
	// lookup nothing invalidates reaches the age as well.
	UnreadyAfterLoadAge time.Duration

	// Logger receives the lookup's records. Nil selects the logger of the App
	// that starts it. Every record carries module=cache.
	Logger *slog.Logger
}

// Lookup is a data set held in memory and replaced as a whole. [Lookup.Load]
// returns the current value with one atomic load.
//
// It is a component: build it in a constructor that takes what its loader
// reads from, and bind that constructor with app.Provide. The App then runs
// the first load after the loader's dependencies have started and before the
// lookup's consumers do, and stops the lookup before the dependencies stop. A
// service's constructor runs before any load, so it keeps the lookup and calls
// Load when it needs the value.
//
// Every load runs in the lookup's own background, one at a time, and never on
// a caller's context. The interval starts one, and so do [Lookup.Invalidate]
// and [Lookup.Refresh]. A load that fails keeps the value there was, is logged
// once per sequence of failures, and is tried again after a wait that grows
// from three seconds to a minute, or after the interval when that is shorter.
//
// Two contracts are the caller's:
//
//   - The replicas of an application load each on its own, so for up to an
//     interval they can hold different values.
//   - The value is shared with every other caller and is not modified: read
//     its slices and maps, never write them.
//
// A Lookup is safe for concurrent use.
type Lookup[T any] struct {
	load   func(context.Context) (T, error)
	config LookupConfig
	fixed  bool

	value atomic.Pointer[T] // nil until a load has succeeded
	wake  chan struct{}     // holds one signal
	done  chan struct{}     // closed when the loop has ended

	mu        sync.Mutex
	state     lookupState
	logger    *slog.Logger
	cancel    context.CancelFunc
	begun     uint64 // the loads that have begun
	loadedAt  time.Time
	lastErr   error
	waiters   []*refreshWaiter
	callbacks []func(ctx context.Context, prev, next T) error
}

type lookupState uint8

const (
	lookupNew lookupState = iota
	lookupRunning
	lookupStopped
)

// refreshWaiter waits for one load, by its number.
type refreshWaiter struct {
	load   uint64
	result chan error
}

// insideKey marks the context a lookup's own loader and callbacks run with.
type insideKey struct{ lookup any }

// NewLookup returns a lookup whose value is what load returns. The first load
// runs when the App starts the lookup.
//
// What load returns must depend on the data alone. A load that returns a value
// deeply equal to the published one changes nothing; a loader that puts the
// time into the value, or returns the slice of a query without ORDER BY, can
// differ on every load and so runs the callbacks on every load.
//
// NewLookup panics for a nil loader, for more than one config and for a config
// that contradicts itself.
func NewLookup[T any](load func(context.Context) (T, error), cfg ...LookupConfig) *Lookup[T] {
	if load == nil {
		panic("cache: NewLookup: nil loader")
	}
	if len(cfg) > 1 {
		panic("cache: NewLookup: more than one LookupConfig")
	}
	var c LookupConfig
	if len(cfg) == 1 {
		c = cfg[0]
	}
	return &Lookup[T]{
		load:   load,
		config: c.withDefaults(),
		wake:   make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
}

// FixedLookup returns a lookup whose value is v and never changes, for the
// unit test of a code that takes a *Lookup[T]. Loaded reports true, and Start,
// Ready, Shutdown, Invalidate, Refresh and OnChange do nothing.
func FixedLookup[T any](v T) *Lookup[T] {
	l := &Lookup[T]{fixed: true}
	l.value.Store(&v)
	return l
}

func (c LookupConfig) withDefaults() LookupConfig {
	for name, d := range map[string]time.Duration{
		"Interval": c.Interval, "LoadTimeout": c.LoadTimeout, "UnreadyAfterLoadAge": c.UnreadyAfterLoadAge,
	} {
		if d < 0 {
			panic(fmt.Sprintf("cache: NewLookup: LookupConfig.%s is %s, want zero or a positive duration", name, d))
		}
	}
	if c.DisableInterval && c.Interval != 0 {
		panic("cache: NewLookup: LookupConfig sets both Interval and DisableInterval")
	}
	if c.Interval == 0 {
		c.Interval = DefaultLookupInterval
	}
	if c.LoadTimeout == 0 {
		c.LoadTimeout = DefaultLoadTimeout
	}
	if longest := c.Interval + c.Interval/10; !c.DisableInterval && c.UnreadyAfterLoadAge != 0 && c.UnreadyAfterLoadAge <= longest {
		panic(fmt.Sprintf("cache: NewLookup: LookupConfig.UnreadyAfterLoadAge is %s, and two loads are up to %s apart: "+
			"the lookup would be unready between them", c.UnreadyAfterLoadAge, longest))
	}
	return c
}

// Load returns the current value with one atomic load, and the zero value
// before the first load has succeeded. The value is shared with every other
// caller and is not modified.
//
// Load once per operation and use that value for the whole of it: two calls
// can return two values.
func (l *Lookup[T]) Load() T {
	if p := l.value.Load(); p != nil {
		return *p
	}
	var zero T
	return zero
}

// Loaded reports whether a load has succeeded, which tells a lookup that has
// not loaded from one whose value is the zero value.
func (l *Lookup[T]) Loaded() bool { return l.value.Load() != nil }

// Invalidate starts a load soon and returns at once. A load that runs already
// may have read the old data, so another follows it; any number of calls
// during a load make one more load. On a lookup that has not started it does
// nothing the first load would not.
//
// After a write, call it when the transaction has committed, through the
// database's AfterCommit. A load started inside the transaction can read the
// rows from before it.
func (l *Lookup[T]) Invalidate() {
	if l.fixed {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.signal()
}

// signal wakes the loop. The caller holds mu.
func (l *Lookup[T]) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Refresh starts a load, waits for it and returns its error. The load began
// after the call, so what was committed before the call is in the value when
// Refresh returns nil, and the callbacks have run. It returns ctx's error when
// ctx ends first; the load goes on.
//
// It returns an error at once on a lookup that is not running, from the
// lookup's own loader and callbacks, and with a context that carries a
// transaction: the load runs on another connection and cannot see a write that
// is not committed. Call it after the commit.
func (l *Lookup[T]) Refresh(ctx context.Context) error {
	if l.fixed {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if store.InTransaction(ctx) {
		return errors.New("cache: Lookup.Refresh: the context carries a transaction, whose writes the load cannot see; " +
			"call it after the commit, or call Invalidate in the database's AfterCommit")
	}
	if ctx.Value(insideKey{l}) != nil {
		return errors.New("cache: Lookup.Refresh: called from the lookup's own loader or callback, " +
			"which the load it would wait for has to wait for; call Invalidate")
	}

	l.mu.Lock()
	switch l.state {
	case lookupNew:
		l.mu.Unlock()
		return errors.New("cache: Lookup.Refresh: the lookup was never started; bind its constructor with app.Provide " +
			"and start the App (testutil.Start in a test)")
	case lookupStopped:
		l.mu.Unlock()
		return errLookupStopped
	}
	w := &refreshWaiter{load: l.begun + 1, result: make(chan error, 1)}
	l.waiters = append(l.waiters, w)
	l.signal()
	l.mu.Unlock()

	select {
	case err := <-w.result:
		return err
	case <-ctx.Done():
		l.mu.Lock()
		l.waiters = slices.DeleteFunc(l.waiters, func(o *refreshWaiter) bool { return o == w })
		l.mu.Unlock()
		return ctx.Err()
	}
}

var errLookupStopped = errors.New("cache: Lookup.Refresh: the lookup has shut down")

// OnChange registers fn for state derived from the value: an index, a compiled
// pattern. fn runs after a load has replaced the value, with the previous
// value and the new one, in registration order. A load that returns a value
// deeply equal to the published one (reflect.DeepEqual) replaces nothing and
// runs no callback; a value that holds a func other than nil never compares
// equal.
//
// The first load that succeeds is a change, whatever it returns, with the zero
// value as prev. It runs the callbacks registered by then, so register fn
// first and then build from Load when Loaded reports true:
//
//	lookup.OnChange(s.rebuild)
//	if lookup.Loaded() {
//		// built after the first load, which has not called rebuild
//	}
//
// An error or a panic of fn does not undo the replacement and does not stop
// the callbacks after it. On the first load it fails the App's start, unless
// the start is optional; otherwise it is logged. OnChange panics for a nil fn.
func (l *Lookup[T]) OnChange(fn func(ctx context.Context, prev, next T) error) {
	if fn == nil {
		panic("cache: Lookup.OnChange: nil callback")
	}
	if l.fixed {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.callbacks = append(l.callbacks, fn)
}

// Start runs the first load and starts the background loads. The App calls it.
// It fails when the first load, or a callback on it, fails, unless
// LookupConfig.OptionalStart is set.
func (l *Lookup[T]) Start(ctx context.Context) error {
	if l.fixed {
		return nil
	}
	l.mu.Lock()
	if l.state != lookupNew {
		l.mu.Unlock()
		return errors.New("cache: Lookup.Start: the lookup was started or shut down before; a lookup starts once")
	}
	l.logger = l.config.Logger
	if l.logger == nil {
		l.logger = credo.Logger(ctx)
	}
	l.logger = l.logger.With("module", "cache")
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l.cancel = cancel
	l.state = lookupRunning
	l.mu.Unlock()

	first := make(chan error, 1)
	go l.loop(context.WithValue(run, insideKey{l}, true), first)
	var err error
	select {
	case err = <-first:
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.done: // the first load failed, or Shutdown ended it
		select {
		case err = <-first:
		default:
			err = errors.New("the lookup shut down during it")
		}
	}
	if err == nil {
		return nil
	}
	// The App does not shut down a component whose Start failed. A loader that
	// ignores its context keeps Start from returning, so the App keeps open
	// what the loader still uses.
	cancel()
	<-l.done
	return fmt.Errorf("cache: the first load: %w", err)
}

// Ready reports an error while no load has succeeded, and when the last
// successful load is older than LookupConfig.UnreadyAfterLoadAge.
func (l *Lookup[T]) Ready(context.Context) error {
	if l.fixed {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.Loaded() {
		if l.lastErr != nil {
			return fmt.Errorf("cache: the lookup has not loaded: %w", l.lastErr)
		}
		return errors.New("cache: the lookup has not loaded")
	}
	limit := l.config.UnreadyAfterLoadAge
	if age := time.Since(l.loadedAt); limit != 0 && age > limit {
		err := fmt.Errorf("cache: the last successful load is %s old, more than %s", age.Round(time.Second), limit)
		if l.lastErr != nil {
			err = fmt.Errorf("%w: %w", err, l.lastErr)
		}
		return err
	}
	return nil
}

// Shutdown ends the background loads: it cancels the load in flight and waits
// until it has returned, or until ctx ends. The value stays readable.
func (l *Lookup[T]) Shutdown(ctx context.Context) error {
	if l.fixed {
		return nil
	}
	l.mu.Lock()
	if l.state == lookupNew {
		l.state = lookupStopped
	}
	cancel := l.cancel
	l.mu.Unlock()
	if cancel == nil {
		return nil // never started
	}
	cancel()
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("cache: the lookup's load in flight has not returned: %w", ctx.Err())
	}
}

// loop runs every load, one at a time, until ctx ends. The result of the first
// one goes to Start.
func (l *Lookup[T]) loop(ctx context.Context, first chan<- error) {
	defer l.stop()
	log := loadLog{logger: l.logger}
	var ceiling time.Duration // of the wait after a failed load; zero after one that succeeded

	for start := true; ; start = false {
		number, loadErr, changeErr := l.loadOnce(ctx)
		if ctx.Err() != nil {
			return // the shutdown ended the load; stop answers the waiters
		}
		if start && !l.config.OptionalStart {
			if err := errors.Join(loadErr, changeErr); err != nil {
				l.answer(number, loadErr)
				first <- err
				return
			}
		}
		log.record(ctx, loadErr, changeErr, start)
		l.answer(number, loadErr)
		if start {
			first <- nil
		}

		var timer *time.Timer
		var fire <-chan time.Time
		if wait, ok := l.nextWait(loadErr != nil, &ceiling); ok {
			timer = time.NewTimer(wait)
			fire = timer.C
		}
		select {
		case <-ctx.Done():
		case <-l.wake:
		case <-fire:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// nextWait is the time until the next load without a signal, and false when
// there is none. After a failed load it is the restart wait of a continuous
// worker, uniform in [max(shortest, ceiling/2), ceiling] with a ceiling that
// doubles; the interval ends it when that comes first.
func (l *Lookup[T]) nextWait(failed bool, ceiling *time.Duration) (time.Duration, bool) {
	interval := l.config.Interval
	interval += rand.N(interval/5+1) - interval/10
	if !failed {
		*ceiling = 0
		return interval, !l.config.DisableInterval
	}
	*ceiling = min(max(*ceiling*2, credo.DefaultMinRestartDelay), credo.DefaultMaxRestartDelay)
	low := max(*ceiling/2, credo.DefaultMinRestartDelay)
	retry := low + rand.N(*ceiling-low+1)
	if l.config.DisableInterval {
		return retry, true
	}
	return min(retry, interval), true
}

// loadOnce runs one load and, when it changed the value, the callbacks. It
// returns the load's number.
func (l *Lookup[T]) loadOnce(ctx context.Context) (number uint64, loadErr, changeErr error) {
	l.mu.Lock()
	l.begun++
	number = l.begun
	select {
	case <-l.wake: // this load serves the signal
	default:
	}
	l.mu.Unlock()

	v, loadErr := l.runLoader(ctx)
	if loadErr == nil {
		changeErr = l.publish(ctx, v)
	}
	return number, loadErr, changeErr
}

// answer records a load's result and returns it to the Refresh calls that wait
// for it.
func (l *Lookup[T]) answer(number uint64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastErr = err
	l.waiters = slices.DeleteFunc(l.waiters, func(w *refreshWaiter) bool {
		if w.load > number {
			return false
		}
		w.result <- err
		return true
	})
}

// runLoader calls the loader under the time limit. A value that arrives after
// the limit, or after the shutdown began, is a failed load: a loader that gave
// up at its context's end may return a part of the set.
func (l *Lookup[T]) runLoader(ctx context.Context) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, l.config.LoadTimeout)
	defer cancel()
	var v T
	err := appcall.Run(reflect.TypeOf(l), PanicLoad, func() (err error) {
		v, err = l.load(ctx)
		return err
	})
	if ended := ctx.Err(); ended != nil {
		if err == nil || errors.Is(err, ended) {
			err = ended
		} else {
			err = fmt.Errorf("%w: %w", ended, err)
		}
		if errors.Is(ended, context.DeadlineExceeded) {
			err = fmt.Errorf("the load did not end within %s: %w", l.config.LoadTimeout, err)
		}
	}
	return v, err
}

// publish replaces the value with v unless the two are deeply equal, and runs
// the callbacks registered by then.
func (l *Lookup[T]) publish(ctx context.Context, v T) error {
	var prev T
	current := l.value.Load() // only the loop writes it
	if current != nil {
		prev = *current
	}
	changed := current == nil || !reflect.DeepEqual(prev, v)

	l.mu.Lock()
	l.loadedAt = time.Now()
	var callbacks []func(ctx context.Context, prev, next T) error
	if changed {
		l.value.Store(&v)
		callbacks = slices.Clone(l.callbacks)
	}
	l.mu.Unlock()

	var failed []error
	for _, fn := range callbacks {
		if err := l.runCallback(ctx, fn, prev, v); err != nil {
			failed = append(failed, fmt.Errorf("the change callback: %w", err))
		}
	}
	return errors.Join(failed...)
}

func (l *Lookup[T]) runCallback(ctx context.Context, fn func(ctx context.Context, prev, next T) error, prev, next T) error {
	ctx, cancel := context.WithTimeout(ctx, l.config.LoadTimeout)
	defer cancel()
	return appcall.Run(reflect.TypeOf(l), PanicOnChange, func() error { return fn(ctx, prev, next) })
}

// stop ends the lookup and answers the Refresh calls no load will answer.
func (l *Lookup[T]) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state = lookupStopped
	for _, w := range l.waiters {
		w.result <- errLookupStopped
	}
	l.waiters = nil
	close(l.done)
}

// loadLog writes the records of a lookup: one Error when a sequence of failed
// loads begins, one Info when it has ended, one Error per failed callback.
type loadLog struct {
	logger   *slog.Logger
	failures int
}

func (g *loadLog) record(ctx context.Context, loadErr, changeErr error, first bool) {
	switch {
	case loadErr != nil:
		g.failures++
		if g.failures > 1 {
			break
		}
		msg := "cache: a lookup's load failed; the previous value stays, and the load is tried again"
		if first { // under an optional start: else it failed the start
			msg = "cache: a lookup's first load failed; starting without its value, which gates readiness until it has loaded"
		}
		g.logger.LogAttrs(ctx, slog.LevelError, msg, errorAttrs(loadErr)...)
	case g.failures > 0:
		g.logger.LogAttrs(ctx, slog.LevelInfo, "cache: a lookup loads again", slog.Int("failures", g.failures))
		g.failures = 0
	}
	if changeErr != nil {
		g.logger.LogAttrs(ctx, slog.LevelError, "cache: a lookup's change callback failed; the new value stays",
			errorAttrs(changeErr)...)
	}
}

// errorAttrs is the error, and the stack when it holds a recovered panic.
func errorAttrs(err error) []slog.Attr {
	attrs := []slog.Attr{slog.Any("error", err)}
	if p, ok := errors.AsType[*credo.PanicError](err); ok {
		attrs = append(attrs, slog.String("stack", p.Stack))
	}
	return attrs
}
