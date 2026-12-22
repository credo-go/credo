package cache_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/testutil"
)

// source is what a test's loader reads. Its zero value answers 0.
type source struct {
	mu    sync.Mutex
	value int
	err   error
	loads int
	hook  func(ctx context.Context) // runs inside a load
}

func (s *source) load(ctx context.Context) (int, error) {
	s.mu.Lock()
	s.loads++
	hook := s.hook
	s.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.err
}

func (s *source) set(value int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value, s.err = value, err
}

func (s *source) setHook(hook func(ctx context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = hook
}

func (s *source) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads
}

// records returns the records package cache wrote to buf at level.
func records(buf *testutil.LogBuffer, level string) []map[string]any {
	return slices.DeleteFunc(buf.Entries(), func(e map[string]any) bool {
		return e["level"] != level || e["module"] != "cache"
	})
}

// started returns a lookup that has started and shuts it down with the test.
func started[T any](t *testing.T, l *cache.Lookup[T]) *cache.Lookup[T] {
	t.Helper()
	if err := l.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return l
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestLookup_LoadsAtStart(t *testing.T) {
	src := &source{value: 7}
	l := cache.NewLookup(src.load)
	if l.Load() != 0 || l.Loaded() || l.Ready(t.Context()) == nil {
		t.Errorf("before the start: Load %d, Loaded %v, Ready nil", l.Load(), l.Loaded())
	}
	started(t, l)
	if l.Load() != 7 || !l.Loaded() || l.Ready(t.Context()) != nil {
		t.Errorf("after the start: Load %d, Loaded %v, Ready %v", l.Load(), l.Loaded(), l.Ready(t.Context()))
	}
	if err := l.Start(t.Context()); err == nil {
		t.Error("a second Start succeeded")
	}
}

func TestLookup_InvalidateBeforeTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		l := cache.NewLookup(src.load, cache.LookupConfig{DisableInterval: true})
		l.Invalidate()
		started(t, l)
		time.Sleep(time.Minute)
		if n := src.count(); n != 1 {
			t.Errorf("%d loads, want the first alone, which serves the signal", n)
		}
	})
}

func TestLookup_FailedFirstLoadFailsTheStart(t *testing.T) {
	down := errors.New("the database is down")
	src := &source{err: down}
	l := cache.NewLookup(src.load, cache.LookupConfig{Logger: discard()})
	if err := l.Start(t.Context()); !errors.Is(err, down) {
		t.Fatalf("Start() = %v, want the loader's error", err)
	}
	if err := l.Refresh(t.Context()); err == nil {
		t.Error("Refresh works after a failed start")
	}
	if err := l.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown() = %v", err)
	}
}

func TestLookup_StartEndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		returned := false
		l := cache.NewLookup(func(ctx context.Context) (int, error) {
			<-ctx.Done()
			returned = true
			return 1, nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := l.Start(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Start() = %v, want the context's error", err)
		}
		if !returned || l.Loaded() {
			t.Errorf("the loader returned: %v, Loaded: %v; want true and false", returned, l.Loaded())
		}
	})
}

func TestLookup_ShutdownDuringTheFirstLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := cache.NewLookup(func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() })
		got := make(chan error, 1)
		go func() { got <- l.Start(t.Context()) }()
		synctest.Wait()
		if err := l.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		if err := <-got; err == nil {
			t.Error("Start succeeded")
		}
	})
}

func TestLookup_OptionalStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := testutil.NewLogBuffer()
		src := &source{err: errors.New("down")}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{
			OptionalStart: true, DisableInterval: true, Logger: slog.New(logs.Handler()),
		}))
		if l.Loaded() || l.Ready(t.Context()) == nil {
			t.Error("loaded or ready after a first load that failed")
		}
		var calls []int
		l.OnChange(func(_ context.Context, prev, next int) error { calls = append(calls, prev, next); return nil })

		time.Sleep(5 * time.Minute) // several failures, one record
		synctest.Wait()
		if n := src.count(); n < 5 {
			t.Errorf("%d loads in five minutes of failures", n)
		}
		if got := records(logs, "ERROR"); len(got) != 1 {
			t.Errorf("Error records = %v, want one for the sequence", got)
		}

		src.set(0, nil) // the zero value, and still a change: it is the first load
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if !l.Loaded() || l.Ready(t.Context()) != nil {
			t.Error("not ready after a load that succeeded")
		}
		if !slices.Equal(calls, []int{0, 0}) {
			t.Errorf("callback calls = %v, want one with the zero values", calls)
		}
		if got := records(logs, "INFO"); len(got) != 1 {
			t.Errorf("Info records = %v, want one for the recovery", got)
		}
		n := src.count()
		time.Sleep(time.Hour)
		if src.count() != n {
			t.Error("loaded with the interval off and no failure")
		}
	})
}

func TestLookup_Interval(t *testing.T) {
	for _, interval := range []time.Duration{0, 10 * time.Second} {
		t.Run(interval.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				src := &source{}
				started(t, cache.NewLookup(src.load, cache.LookupConfig{Interval: interval}))
				want := interval
				if want == 0 {
					want = cache.DefaultLookupInterval
				}
				var gaps []time.Duration
				last := time.Now()
				src.setHook(func(context.Context) {
					gaps = append(gaps, time.Since(last))
					last = time.Now()
				})
				time.Sleep(50 * want)
				synctest.Wait()
				if len(gaps) < 45 {
					t.Fatalf("%d loads in fifty intervals", len(gaps))
				}
				if low, high := slices.Min(gaps), slices.Max(gaps); low < want-want/10 || high > want+want/10 || low == high {
					t.Errorf("gaps from %s to %s, want them spread within a tenth of %s", low, high, want)
				}
			})
		})
	}
}

func TestLookup_FailedLoadKeepsTheValueAndIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := testutil.NewLogBuffer()
		src := &source{value: 1}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{DisableInterval: true, Logger: slog.New(logs.Handler())}))
		src.set(2, errors.New("connection refused"))
		began := time.Now()
		l.Invalidate()
		synctest.Wait()
		if n := src.count(); n != 2 || l.Load() != 1 || l.Ready(t.Context()) != nil {
			t.Fatalf("after the failure: %d loads, value %d, Ready %v", n, l.Load(), l.Ready(t.Context()))
		}
		src.set(2, nil)
		for l.Load() != 2 {
			time.Sleep(100 * time.Millisecond)
			synctest.Wait()
			if time.Since(began) > time.Minute {
				t.Fatal("the failed load was not tried again")
			}
		}
		if waited := time.Since(began); waited < credo.DefaultMinRestartDelay {
			t.Errorf("tried again after %s, want at least %s", waited, credo.DefaultMinRestartDelay)
		}
		if got := records(logs, "ERROR"); len(got) != 1 || !strings.Contains(fmt.Sprint(got[0]["error"]), "refused") {
			t.Errorf("Error records = %v", got)
		}
	})
}

func TestLookup_SignalEndsTheWaitAfterAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{value: 1}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{DisableInterval: true, Logger: discard()}))
		src.set(2, errors.New("down"))
		l.Invalidate()
		synctest.Wait()
		src.set(2, nil)
		l.Invalidate()
		synctest.Wait() // no time passes
		if l.Load() != 2 {
			t.Error("the signal waited for the retry")
		}
	})
}

// TestLookup_RetryIsNotSlowerThanTheInterval: a lookup that loads every second
// does not slow down because a load failed.
func TestLookup_RetryIsNotSlowerThanTheInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		started(t, cache.NewLookup(src.load, cache.LookupConfig{Interval: time.Second, Logger: discard()}))
		src.set(0, errors.New("down"))
		time.Sleep(time.Minute)
		if n := src.count(); n < 50 {
			t.Errorf("%d loads in a minute of failures", n)
		}
	})
}

func TestLookup_InvalidateDuringALoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{DisableInterval: true}))
		src.setHook(func(context.Context) { time.Sleep(time.Second) })
		l.Invalidate()
		synctest.Wait()
		for range 20 {
			l.Invalidate()
		}
		time.Sleep(time.Minute)
		if n := src.count(); n != 3 {
			t.Errorf("%d loads, want the first, the one that ran and one more", n)
		}
	})
}

// TestLookup_RefreshWaitsForALoadOfItsOwn: a load that began before the call
// may have read the old data.
func TestLookup_RefreshWaitsForALoadOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var table atomic.Int64
		l := started(t, cache.NewLookup(func(context.Context) (int64, error) {
			read := table.Load()
			time.Sleep(time.Second)
			return read, nil
		}, cache.LookupConfig{DisableInterval: true}))
		l.Invalidate()
		synctest.Wait() // that load has read 0
		table.Store(1)
		if err := l.Refresh(t.Context()); err != nil || l.Load() != 1 {
			t.Errorf("Refresh() = %v, value %d; want the value written before the call", err, l.Load())
		}
	})
}

func TestLookup_RefreshReturnsTheLoadsError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{value: 1}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{Logger: discard()}))
		down := errors.New("down")
		src.set(0, down)
		if err := l.Refresh(t.Context()); !errors.Is(err, down) {
			t.Errorf("Refresh() = %v, want the loader's error", err)
		}
		src.set(3, nil)
		if err := l.Refresh(t.Context()); err != nil || l.Load() != 3 {
			t.Errorf("Refresh() = %v, value %d", err, l.Load())
		}
	})
}

func TestLookup_RefreshEndsWithItsContextAndWithTheLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		l := started(t, cache.NewLookup(src.load))
		src.setHook(func(ctx context.Context) { <-ctx.Done() })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := l.Refresh(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Refresh() = %v, want the context's error", err)
		}
		got := make(chan error, 1)
		go func() { got <- l.Refresh(t.Context()) }()
		synctest.Wait()
		if err := l.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		if err := <-got; err == nil || !strings.Contains(err.Error(), "shut down") {
			t.Errorf("Refresh() = %v, want the shutdown", err)
		}
		if err := l.Refresh(t.Context()); err == nil {
			t.Error("Refresh works after the shutdown")
		}
	})
}

func TestLookup_RefreshIsRefusedAtOnce(t *testing.T) {
	src := &source{}
	l := cache.NewLookup(src.load, cache.LookupConfig{Logger: discard()})
	if err := l.Refresh(t.Context()); err == nil || !strings.Contains(err.Error(), "never started") {
		t.Errorf("on a lookup that was never started: %v", err)
	}
	var inside error
	l.OnChange(func(ctx context.Context, _, _ int) error { inside = l.Refresh(ctx); return nil })
	started(t, l)
	if inside == nil || !strings.Contains(inside.Error(), "own loader or callback") {
		t.Errorf("from the lookup's callback: %v", inside)
	}
	tx := store.NewTxScope[string]().WithTx(t.Context(), "tx")
	if err := l.Refresh(tx); err == nil || !strings.Contains(err.Error(), "after the commit") {
		t.Errorf("inside a transaction: %v", err)
	}
	if n := src.count(); n != 1 {
		t.Errorf("%d loads, want the first alone", n)
	}
}

func TestLookup_LoadTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{value: 1}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{
			LoadTimeout: 2 * time.Second, DisableInterval: true, Logger: discard(),
		}))
		src.setHook(func(ctx context.Context) { <-ctx.Done() })
		src.set(2, nil) // a loader that gives up returns what it has, and no error
		began := time.Now()
		err := l.Refresh(t.Context())
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "2s") {
			t.Errorf("Refresh() = %v, want the limit", err)
		}
		if waited := time.Since(began); waited != 2*time.Second || l.Load() != 1 {
			t.Errorf("after %s the value is %d", waited, l.Load())
		}
		src.setHook(nil)
		if err := l.Refresh(t.Context()); err != nil || l.Load() != 2 {
			t.Errorf("the next load: %v, value %d", err, l.Load())
		}
	})
}

func TestLookup_UnreadyAfterLoadAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		l := started(t, cache.NewLookup(src.load, cache.LookupConfig{UnreadyAfterLoadAge: 3 * time.Minute, Logger: discard()}))
		time.Sleep(time.Hour) // equal values: the loads count all the same
		if err := l.Ready(t.Context()); err != nil {
			t.Errorf("Ready() = %v while the loads succeed", err)
		}
		down := errors.New("down")
		src.set(0, down)
		time.Sleep(time.Minute)
		if err := l.Ready(t.Context()); err != nil {
			t.Errorf("Ready() = %v before the age", err)
		}
		time.Sleep(3 * time.Minute)
		if err := l.Ready(t.Context()); !errors.Is(err, down) || !strings.Contains(err.Error(), "3m0s") {
			t.Errorf("Ready() = %v after the age", err)
		}
	})
}

func TestLookup_OnChange(t *testing.T) {
	rows := []string{"a"}
	var loadErr error
	l := cache.NewLookup(func(context.Context) ([]string, error) { return slices.Clone(rows), loadErr },
		cache.LookupConfig{DisableInterval: true, Logger: discard()})
	var early, late []string
	l.OnChange(func(_ context.Context, prev, next []string) error {
		early = append(early, fmt.Sprint(prev, next))
		return nil
	})
	started(t, l)
	l.OnChange(func(_ context.Context, prev, next []string) error {
		late = append(late, fmt.Sprint(prev, next))
		return nil
	})
	if len(early) != 1 || early[0] != "[] [a]" {
		t.Fatalf("after the first load: %v", early)
	}
	before := &l.Load()[0]
	if err := l.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if &l.Load()[0] != before || len(early) != 1 || len(late) != 0 {
		t.Errorf("an equal value was published: %v %v", early, late)
	}
	rows = []string{"a", "b"}
	if err := l.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(early) != 2 || early[1] != "[a] [a b]" || len(late) != 1 || late[0] != "[a] [a b]" {
		t.Errorf("after a change: %v %v", early, late)
	}
}

func TestLookup_AValueWithAFuncIsAlwaysReplaced(t *testing.T) {
	l := cache.NewLookup(func(context.Context) (func(), error) { return func() {}, nil })
	changes := 0
	l.OnChange(func(context.Context, func(), func()) error { changes++; return nil })
	started(t, l)
	if err := l.Refresh(t.Context()); err != nil || changes != 2 {
		t.Errorf("Refresh() = %v, %d changes, want 2", err, changes)
	}
}

func TestLookup_ALoaderThatPanics(t *testing.T) {
	t.Run("in Start", func(t *testing.T) {
		l := cache.NewLookup(func(context.Context) (int, error) { panic("boom") })
		err := l.Start(t.Context())
		p, ok := errors.AsType[*credo.PanicError](err)
		if !ok {
			t.Fatalf("Start() = %v, want a *credo.PanicError", err)
		}
		if p.Phase != cache.PanicLoad || p.Value != "boom" || !strings.Contains(p.Stack, "lookup_test.go") {
			t.Errorf("PanicError = %+v", p)
		}
		if want := "credo: panic during load of *cache.Lookup[int]: boom"; p.Error() != want {
			t.Errorf("text = %q, want %q", p, want)
		}
	})
	for name, end := range map[string]func(context.Context){
		"a panic":        func(context.Context) { panic("boom") },
		"runtime.Goexit": func(context.Context) { runtime.Goexit() },
	} {
		t.Run(name+" in a refresh", func(t *testing.T) {
			logs := testutil.NewLogBuffer()
			src := &source{value: 1}
			l := started(t, cache.NewLookup(src.load, cache.LookupConfig{Logger: slog.New(logs.Handler())}))
			src.setHook(end)
			if err := l.Refresh(t.Context()); err == nil || l.Load() != 1 {
				t.Errorf("Refresh() = %v, value %d", err, l.Load())
			}
			src.setHook(nil)
			src.set(2, nil)
			if err := l.Refresh(t.Context()); err != nil || l.Load() != 2 {
				t.Errorf("the next load: %v, value %d", err, l.Load())
			}
			got := records(logs, "ERROR")
			if len(got) != 1 || (name == "a panic") != (got[0]["stack"] != nil) {
				t.Errorf("Error records = %v", got)
			}
		})
	}
}

func TestLookup_ACallbackThatFails(t *testing.T) {
	failures := map[string]func() error{
		"an error":       func() error { return errors.New("no") },
		"a panic":        func() error { panic("boom") },
		"runtime.Goexit": func() error { runtime.Goexit(); return nil },
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			logs := testutil.NewLogBuffer()
			src := &source{value: 1}
			l := cache.NewLookup(src.load, cache.LookupConfig{Logger: slog.New(logs.Handler())})
			var ran []string
			add := func(name string, fn func() error) {
				l.OnChange(func(_ context.Context, prev, _ int) error {
					if ran = append(ran, name); prev == 0 {
						return nil
					}
					return fn()
				})
			}
			ok := func() error { return nil }
			add("first", ok)
			add("second", fail)
			add("third", ok)
			started(t, l)
			src.set(2, nil)
			if err := l.Refresh(t.Context()); err != nil || l.Load() != 2 {
				t.Errorf("Refresh() = %v, value %d: the replacement stands", err, l.Load())
			}
			if len(ran) != 6 || ran[5] != "third" {
				t.Errorf("callbacks ran: %v", ran)
			}
			if got := records(logs, "ERROR"); len(got) != 1 {
				t.Errorf("Error records = %v, want one", got)
			}

			broken := cache.NewLookup(src.load)
			broken.OnChange(func(context.Context, int, int) error { return fail() })
			if err := broken.Start(t.Context()); err == nil {
				t.Error("a callback that fails on the first load did not fail the start")
			}
			optional := cache.NewLookup(src.load, cache.LookupConfig{OptionalStart: true, Logger: discard()})
			optional.OnChange(func(context.Context, int, int) error { return fail() })
			started(t, optional)
			if !optional.Loaded() {
				t.Error("an optional start lost the value")
			}
		})
	}
}

func TestLookup_ShutdownWaitsForTheLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		l := started(t, cache.NewLookup(src.load))
		returned := false
		src.setHook(func(ctx context.Context) {
			<-ctx.Done()
			time.Sleep(time.Second)
			returned = true
		})
		l.Invalidate()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err := l.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Shutdown() = %v before the load returned", err)
		}
		if err := l.Shutdown(t.Context()); err != nil || !returned {
			t.Errorf("Shutdown() = %v, the load returned: %v", err, returned)
		}
	})
	t.Run("never started", func(t *testing.T) {
		l := cache.NewLookup(new(source).load)
		for range 2 {
			if err := l.Shutdown(t.Context()); err != nil {
				t.Error(err)
			}
		}
		if err := l.Start(t.Context()); err == nil {
			t.Error("started after the shutdown")
		}
	})
}

func TestFixedLookup(t *testing.T) {
	l := cache.FixedLookup(0)
	l.OnChange(func(context.Context, int, int) error { t.Error("a callback ran"); return nil })
	l.Invalidate()
	for name, call := range map[string]func(context.Context) error{
		"Start": l.Start, "Ready": l.Ready, "Refresh": l.Refresh, "Shutdown": l.Shutdown,
	} {
		if err := call(t.Context()); err != nil {
			t.Errorf("%s() = %v", name, err)
		}
	}
	if !l.Loaded() || l.Load() != 0 {
		t.Error("the value is not there")
	}
}

func TestNewLookup_Misuse(t *testing.T) {
	load := new(source).load
	for name, build := range map[string]func(){
		"a nil loader":                   func() { cache.NewLookup[int](nil) },
		"two configs":                    func() { cache.NewLookup(load, cache.LookupConfig{}, cache.LookupConfig{}) },
		"LookupConfig.Interval":          func() { cache.NewLookup(load, cache.LookupConfig{Interval: -1}) },
		"LookupConfig.LoadTimeout":       func() { cache.NewLookup(load, cache.LookupConfig{LoadTimeout: -1}) },
		"Interval and DisableInterval":   func() { cache.NewLookup(load, cache.LookupConfig{Interval: 1, DisableInterval: true}) },
		"an age shorter than the wait":   func() { cache.NewLookup(load, cache.LookupConfig{UnreadyAfterLoadAge: time.Minute}) },
		"a nil callback":                 func() { cache.NewLookup(load).OnChange(nil) },
		"a nil callback, fixed":          func() { cache.FixedLookup(1).OnChange(nil) },
		"a negative UnreadyAfterLoadAge": func() { cache.NewLookup(load, cache.LookupConfig{UnreadyAfterLoadAge: -1}) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if msg, _ := recover().(string); !strings.HasPrefix(msg, "cache: ") {
					t.Errorf("panic = %q", msg)
				}
			}()
			build()
		})
	}
}

// TestLookup_InAnApp: a lookup bound with Provide and resolved by nothing is
// loaded by the start walk, gates readiness, is stopped by the shutdown, and
// writes its records with the App's logger, the component and the module.
func TestLookup_InAnApp(t *testing.T) {
	logs := testutil.NewLogBuffer()
	src := &source{value: 1}
	var bound *cache.Lookup[int]
	app := testutil.NewApp(t, testutil.WithLogBuffer(logs))
	app.Provide(func() *cache.Lookup[int] {
		bound = cache.NewLookup(src.load)
		return bound
	}, credo.ComponentName("countries"))
	testutil.Start(t, app)
	if bound == nil || bound.Load() != 1 {
		t.Fatal("the start did not load the lookup")
	}
	src.set(0, errors.New("down"))
	if err := bound.Refresh(t.Context()); err == nil {
		t.Fatal("Refresh succeeded")
	}
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := records(logs, "ERROR")
	if len(got) != 1 || got[0]["component"] != "countries" {
		t.Errorf("Error records = %v, want one of component countries", got)
	}
}

func TestLookup_FailedStartReachesTheLifecycleError(t *testing.T) {
	app := testutil.NewApp(t)
	app.Provide(func() *cache.Lookup[int] {
		return cache.NewLookup(func(context.Context) (int, error) { panic("boom") })
	})
	err := app.Start(t.Context())
	if _, ok := errors.AsType[*credo.LifecycleError](err); !ok {
		t.Fatalf("Start() = %v, want a *credo.LifecycleError", err)
	}
	if p, ok := errors.AsType[*credo.PanicError](err); !ok || p.Phase != cache.PanicLoad {
		t.Errorf("the entry carries %v, want the loader's panic", p)
	}
}

func TestLookup_LoadAllocatesNothing(t *testing.T) {
	l := cache.FixedLookup(map[string]int{"TR": 90})
	if n := testing.AllocsPerRun(100, func() { _ = l.Load()["TR"] }); n != 0 {
		t.Errorf("Load allocates %v times", n)
	}
}

func BenchmarkLookup_Load(b *testing.B) {
	l := cache.FixedLookup(map[string]int{"TR": 90})
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = l.Load()["TR"]
		}
	})
}
