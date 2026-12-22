package cache_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/cache/cachetest"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/testutil"
)

type user struct {
	ID    int           `json:"id"`
	Name  string        `json:"name"`
	Roles []string      `json:"roles"`
	Quota time.Duration `json:"quota"`
	note  string
}

// newUsers returns a cache of users over a store that fails on demand.
func newUsers(cfg ...cache.Config) (*cache.Cache[user], *cachetest.FaultStore) {
	s := cachetest.NewFaultStore(cache.NewMemoryStore())
	if len(cfg) == 0 {
		cfg = []cache.Config{{Logger: discard()}}
	}
	return cache.New[user](s, "user", time.Hour, cfg...), s
}

// loadUser returns a loader that answers name.
func loadUser(name string) func(context.Context) (user, error) {
	return func(context.Context) (user, error) { return user{Name: name}, nil }
}

func inTransaction(ctx context.Context) context.Context {
	return store.NewTxScope[string]().WithTx(ctx, "tx")
}

func wantStats(t *testing.T, c *cache.Cache[user], want cache.Stats) {
	t.Helper()
	if got := c.Stats(); got != want {
		t.Errorf("Stats() = %+v, want %+v", got, want)
	}
}

func TestCache_GetSetDelete(t *testing.T) {
	c, _ := newUsers()
	ctx := t.Context()
	if _, found, err := c.Get(ctx, "1"); found || err != nil {
		t.Fatalf("Get() of an absent key: %v, %v", found, err)
	}
	in := user{ID: 1, Name: "Ada", Quota: 90 * time.Second, note: "x"}
	if err := c.Set(ctx, "1", in); err != nil {
		t.Fatal(err)
	}
	got, found, err := c.Get(ctx, "1")
	if err != nil || !found || got.Name != "Ada" || got.Quota != 90*time.Second {
		t.Errorf("Get() = %+v, %v, %v", got, found, err)
	}
	if got.Roles == nil || got.note != "" {
		t.Errorf("Get() = %#v: a nil slice comes back empty and an unexported field does not come back", got)
	}
	if err := c.Delete(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := c.Get(ctx, "1"); found {
		t.Error("the value is there after Delete")
	}
	wantStats(t, c, cache.Stats{Hits: 1, Misses: 2})
}

func TestCache_TwoCachesOfOneStore(t *testing.T) {
	s := cache.NewMemoryStore()
	users, orders := cache.New[string](s, "user", time.Hour), cache.New[string](s, "order", time.Hour)
	if err := users.Set(t.Context(), "1", "Ada"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := orders.Get(t.Context(), "1"); found {
		t.Error("a cache read another one's key")
	}
	if raw, found, _ := s.Get(t.Context(), "user:1"); !found || string(raw) != `"Ada"` {
		t.Errorf("stored under user:1: %q", raw)
	}
}

// TestCache_ANilPointerIsAValue: the way to cache that a record does not
// exist.
func TestCache_ANilPointerIsAValue(t *testing.T) {
	c := cache.New[*user](cache.NewMemoryStore(), "user", time.Hour)
	loads := 0
	for range 2 {
		got, err := c.GetOrLoad(t.Context(), "1", func(context.Context) (*user, error) { loads++; return nil, nil })
		if got != nil || err != nil {
			t.Fatalf("GetOrLoad() = %v, %v", got, err)
		}
	}
	if loads != 1 {
		t.Errorf("%d loads, want 1", loads)
	}
}

func TestCache_ExpiresAfterItsTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := newUsers()
		_ = c.Set(t.Context(), "1", user{})
		time.Sleep(time.Hour - 1)
		if _, found, _ := c.Get(t.Context(), "1"); !found {
			t.Error("gone before its time")
		}
		time.Sleep(1)
		if _, found, _ := c.Get(t.Context(), "1"); found {
			t.Error("there after its time")
		}
	})
}

func TestGetOrLoad_StoresWhatItLoads(t *testing.T) {
	c, _ := newUsers()
	for range 3 {
		got, err := c.GetOrLoad(t.Context(), "1", loadUser("Ada"))
		if err != nil || got.Name != "Ada" {
			t.Fatalf("GetOrLoad() = %+v, %v", got, err)
		}
	}
	missing := errors.New("no such user")
	for range 2 {
		if _, err := c.GetOrLoad(t.Context(), "2", func(context.Context) (user, error) { return user{}, missing }); !errors.Is(err, missing) {
			t.Fatalf("GetOrLoad() = %v, want the loader's error", err)
		}
	}
	wantStats(t, c, cache.Stats{Hits: 2, Misses: 3, Loads: 3, LoadErrors: 2})
}

func TestGetOrLoad_CallersOfOneKeyShareALoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type box struct{ Items []int }
		c := cache.New[*box](cache.NewMemoryStore(), "box", time.Hour)
		got := make(chan *box, 10)
		for range 10 {
			go func() {
				v, err := c.GetOrLoad(t.Context(), "1", func(context.Context) (*box, error) {
					time.Sleep(time.Second)
					return &box{Items: []int{1}}, nil
				})
				if err != nil {
					t.Error(err)
				}
				got <- v
			}()
		}
		seen := map[*box]bool{}
		for range 10 {
			v := <-got
			if v == nil || len(v.Items) != 1 {
				t.Fatalf("value = %+v", v)
			}
			seen[v] = true
		}
		if len(seen) != 10 {
			t.Errorf("ten callers got %d values, want one each: a caller may modify what it got", len(seen))
		}
		if s := c.Stats(); s.Loads != 1 || s.Misses != 10 {
			t.Errorf("Stats() = %+v", s)
		}
	})
}

func TestGetOrLoad_ACallerThatLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := newUsers()
		var ended error
		load := func(ctx context.Context) (user, error) {
			select {
			case <-time.After(10 * time.Second):
				return user{Name: "Ada"}, nil
			case <-ctx.Done():
				ended = ctx.Err()
				return user{}, ctx.Err()
			}
		}
		call := func(patience time.Duration) chan error {
			got := make(chan error, 1)
			go func() {
				ctx, cancel := context.WithTimeout(t.Context(), patience)
				defer cancel()
				v, err := c.GetOrLoad(ctx, "1", load)
				if err == nil && v.Name != "Ada" {
					err = fmt.Errorf("value %+v", v)
				}
				got <- err
			}()
			synctest.Wait()
			return got
		}

		// The one that started the load leaves, and the other gets the value.
		first, second := call(time.Second), call(time.Minute)
		if err := <-first; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the caller that left: %v", err)
		}
		if err := <-second; err != nil || ended != nil {
			t.Errorf("the caller that stayed: %v; the load ended with %v", err, ended)
		}

		// Nobody waits: the load ends, stores nothing, and the next caller
		// starts a new one.
		_ = c.Delete(t.Context(), "1")
		before := c.Stats()
		<-call(time.Second)
		third := call(time.Minute)
		if ended == nil {
			t.Error("the load goes on with nobody waiting")
		}
		if err := <-third; err != nil {
			t.Errorf("the next caller: %v", err)
		}
		if after := c.Stats(); after.Loads-before.Loads != 2 || after.LoadErrors != before.LoadErrors {
			t.Errorf("Stats() = %+v after %+v: want two loads and no error", after, before)
		}
	})
}

func TestGetOrLoad_ALoadNobodyWaitsForStoresNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, s := newUsers()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := c.GetOrLoad(ctx, "1", func(context.Context) (user, error) {
			time.Sleep(time.Minute) // it does not look at its context
			return user{Name: "old"}, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		if n := s.Calls(cachetest.OpSet); n != 0 {
			t.Errorf("%d writes, want none", n)
		}
	})
}

// slowStore finishes a write its context no longer waits for, as a server that
// has received the command does, and refuses a delete on a context that ended.
type slowStore struct{ cache.Store }

func (s slowStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	time.Sleep(time.Minute)
	return s.Store.Set(context.Background(), key, value, ttl)
}

func (s slowStore) Delete(ctx context.Context, key string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.Store.Delete(ctx, key)
}

// TestGetOrLoad_TheLastCallerLeavesDuringTheWrite: nothing marks such a load
// for a later Delete any more, so its value does not stay.
func TestGetOrLoad_TheLastCallerLeavesDuringTheWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New[user](slowStore{cache.NewMemoryStore()}, "user", time.Hour, cache.Config{Logger: discard()})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := c.GetOrLoad(ctx, "1", loadUser("old")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err := c.Delete(t.Context(), "1"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		if v, found, _ := c.Get(t.Context(), "1"); found {
			t.Errorf("stored: %+v", v)
		}
	})
}

func TestGetOrLoad_TheContextOfALoad(t *testing.T) {
	c, _ := newUsers()
	key := credo.NewKey[string]("tenant")
	_, err := c.GetOrLoad(key.With(t.Context(), "acme"), "1", func(ctx context.Context) (user, error) {
		if v, _ := key.From(ctx); v != "acme" {
			t.Errorf("the load's context carries %q", v)
		}
		if _, err := c.GetOrLoad(ctx, "1", loadUser("x")); err == nil || !strings.Contains(err.Error(), "asks for the key it loads") {
			t.Errorf("the key inside its own loader: %v", err)
		}
		_, err := c.GetOrLoad(ctx, "2", loadUser("other")) // another key is fine
		return user{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetOrLoad_ALoaderThatEndsItsGoroutine(t *testing.T) {
	for name, end := range map[string]func(){
		"a panic":        func() { panic("boom") },
		"runtime.Goexit": runtime.Goexit,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, s := newUsers()
				got := make(chan error, 3)
				for range 3 {
					go func() {
						_, err := c.GetOrLoad(t.Context(), "1", func(context.Context) (user, error) {
							time.Sleep(time.Second)
							end()
							return user{}, nil
						})
						got <- err
					}()
				}
				for range 3 {
					err := <-got
					p, ok := errors.AsType[*credo.PanicError](err)
					if err == nil || ok != (name == "a panic") {
						t.Errorf("err = %v", err)
					}
					if ok && (p.Phase != cache.PanicLoad || p.Value != "boom") {
						t.Errorf("PanicError = %+v", p)
					}
				}
				if n := s.Calls(cachetest.OpSet); n != 0 {
					t.Errorf("%d writes, want none", n)
				}
				if v, err := c.GetOrLoad(t.Context(), "1", loadUser("Ada")); err != nil || v.Name != "Ada" {
					t.Errorf("the next call: %+v, %v", v, err)
				}
			})
		})
	}
}

// TestGetOrLoad_InvalidatedWhileItLoads: a load that read the old row does
// not bring it back after the writer's Delete or Set, whether that came
// during the load or during the load's own write to the store.
func TestGetOrLoad_InvalidatedWhileItLoads(t *testing.T) {
	const slow = 10 * time.Second
	for name, delays := range map[string]struct{ load, write time.Duration }{
		"during the load":  {load: slow},
		"during its write": {write: slow},
	} {
		for change, apply := range map[string]func(*cache.Cache[user], context.Context) error{
			"Delete": func(c *cache.Cache[user], ctx context.Context) error { return c.Delete(ctx, "1") },
			"Set": func(c *cache.Cache[user], ctx context.Context) error {
				return c.Set(ctx, "1", user{Name: "new"})
			},
		} {
			t.Run(change+" "+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c, s := newUsers()
					s.Delay(delays.write, cachetest.OpSet)
					waiting := make(chan user, 1)
					go func() {
						v, err := c.GetOrLoad(t.Context(), "1", func(context.Context) (user, error) {
							time.Sleep(delays.load)
							return user{Name: "old"}, nil
						})
						if err != nil {
							t.Error(err)
						}
						waiting <- v
					}()
					time.Sleep(slow / 2)
					s.Delay(0)
					if err := apply(c, t.Context()); err != nil {
						t.Fatal(err)
					}
					// A caller after the change does not join the old load.
					if v, err := c.GetOrLoad(t.Context(), "1", loadUser("new")); err != nil || v.Name != "new" {
						t.Errorf("a caller after the change got %+v, %v", v, err)
					}
					if v := <-waiting; v.Name != "old" {
						t.Errorf("the caller that waited got %+v, want its load's value", v)
					}
					synctest.Wait()
					if v, found, err := c.Get(t.Context(), "1"); err != nil || (found && v.Name != "new") {
						t.Errorf("stored in the end: %+v, %v, %v", v, found, err)
					}
				})
			})
		}
	}
}

// TestGetOrLoad_FailsOpen: a store that fails and bytes that do not decode
// cost a load, and Get, Set and Delete report them.
func TestGetOrLoad_FailsOpen(t *testing.T) {
	down := errors.New("connection refused")
	for _, op := range []cachetest.Op{cachetest.OpGet, cachetest.OpSet} {
		t.Run(string(op), func(t *testing.T) {
			c, s := newUsers()
			s.Fail(down, op)
			if v, err := c.GetOrLoad(t.Context(), "1", loadUser("Ada")); err != nil || v.Name != "Ada" {
				t.Errorf("GetOrLoad() = %+v, %v", v, err)
			}
			wantStats(t, c, cache.Stats{Misses: 1, Loads: 1, StoreErrors: 1})
		})
	}
	t.Run("bytes that do not decode", func(t *testing.T) {
		c, s := newUsers()
		_ = s.Set(t.Context(), "user:1", []byte(`{"id":"a former type"}`), time.Hour)
		if _, found, err := c.Get(t.Context(), "1"); found || err == nil {
			t.Errorf("Get() = %v, %v, want the error", found, err)
		}
		if v, err := c.GetOrLoad(t.Context(), "1", loadUser("Ada")); err != nil || v.Name != "Ada" {
			t.Errorf("GetOrLoad() = %+v, %v", v, err)
		}
		if v, found, err := c.Get(t.Context(), "1"); !found || err != nil || v.Name != "Ada" {
			t.Errorf("after the load: %+v, %v, %v", v, found, err)
		}
		wantStats(t, c, cache.Stats{Hits: 1, Misses: 2, Loads: 1, CodecErrors: 2})
	})
	t.Run("the direct calls", func(t *testing.T) {
		c, s := newUsers()
		s.Fail(down)
		_, _, get := c.Get(t.Context(), "1")
		for name, err := range map[string]error{
			"Get": get, "Set": c.Set(t.Context(), "1", user{}), "Delete": c.Delete(t.Context(), "1"),
		} {
			if !errors.Is(err, down) || !strings.Contains(err.Error(), `"1" of "user"`) {
				t.Errorf("%s = %v, want the store's error, the key and the cache", name, err)
			}
		}
	})
	t.Run("a value that does not encode", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := cache.New[chan int](cache.NewMemoryStore(), "chan", time.Hour, cache.Config{Logger: discard()})
			if err := c.Set(t.Context(), "1", make(chan int)); err == nil {
				t.Error("Set() = nil")
			}
			var loads atomic.Int64
			got := make(chan chan int, 2)
			for range 2 {
				go func() {
					v, err := c.GetOrLoad(t.Context(), "1", func(context.Context) (chan int, error) {
						loads.Add(1)
						time.Sleep(time.Second)
						return make(chan int), nil
					})
					if err != nil {
						t.Error(err)
					}
					got <- v
				}()
			}
			if a, b := <-got, <-got; a == nil || b == nil || a == b || loads.Load() != 2 {
				t.Errorf("values %v and %v after %d loads, want one load for each caller", a, b, loads.Load())
			}
		})
	})
}

type panicStore struct{ cache.Store }

func (panicStore) Set(context.Context, string, []byte, time.Duration) error { panic("boom") }

func TestGetOrLoad_AStoreThatPanics(t *testing.T) {
	logs := testutil.NewLogBuffer()
	c := cache.New[user](panicStore{cache.NewMemoryStore()}, "user", time.Hour, cache.Config{Logger: slog.New(logs.Handler())})
	if v, err := c.GetOrLoad(t.Context(), "1", loadUser("Ada")); err != nil || v.Name != "Ada" {
		t.Errorf("GetOrLoad() = %+v, %v", v, err)
	}
	got := records(logs, "ERROR")
	if len(got) != 1 || !strings.Contains(fmt.Sprint(got[0]["error"]), "panic during store write of *cache.Cache") || got[0]["stack"] == nil {
		t.Errorf("Error records = %v", got)
	}
}

// TestCache_TheCallersContextIsNotAStoreFailure: a client that disconnects
// says nothing about the store.
func TestCache_TheCallersContextIsNotAStoreFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := testutil.NewLogBuffer()
		c, s := newUsers(cache.Config{Logger: slog.New(logs.Handler())})
		s.Delay(time.Minute)
		loaded := false
		for name, call := range map[string]func(context.Context) error{
			"Get":    func(ctx context.Context) error { _, _, err := c.Get(ctx, "1"); return err },
			"Set":    func(ctx context.Context) error { return c.Set(ctx, "1", user{}) },
			"Delete": func(ctx context.Context) error { return c.Delete(ctx, "1") },
			"GetOrLoad": func(ctx context.Context) error {
				_, err := c.GetOrLoad(ctx, "1", func(context.Context) (user, error) { loaded = true; return user{}, nil })
				return err
			},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if err := call(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s = %v, want the context's error", name, err)
			}
			cancel()
		}
		if loaded {
			t.Error("GetOrLoad ran its loader for a caller that had left")
		}
		wantStats(t, c, cache.Stats{})
		if got := records(logs, "ERROR"); len(got) != 0 {
			t.Errorf("Error records = %v", got)
		}
	})
}

func TestCache_LogsASequenceOfFailuresOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := testutil.NewLogBuffer()
		c, s := newUsers(cache.Config{Logger: slog.New(logs.Handler())})
		for range 300 { // one failure in three calls, for ten minutes
			s.Fail(errors.New("refused"))
			_, _, _ = c.Get(t.Context(), "1")
			s.Fail(nil)
			_, _, _ = c.Get(t.Context(), "1")
			_, _, _ = c.Get(t.Context(), "1")
			time.Sleep(2 * time.Second)
		}
		if got := records(logs, "ERROR"); len(got) != 1 || got[0]["cache"] != "user" {
			t.Errorf("Error records = %v, want one", got)
		}
		if got := records(logs, "INFO"); len(got) != 0 {
			t.Errorf("Info records = %v while the store still fails", got)
		}
		time.Sleep(time.Minute)
		_, _, _ = c.Get(t.Context(), "1")
		_, _, _ = c.Get(t.Context(), "1")
		if got := records(logs, "INFO"); len(got) != 1 || got[0]["failures"] != 300.0 {
			t.Errorf("Info records = %v, want one with 300 failures", got)
		}
		s.Fail(errors.New("refused"))
		_, _, _ = c.Get(t.Context(), "1")
		if got := records(logs, "ERROR"); len(got) != 2 {
			t.Errorf("Error records = %v, want one for the second sequence", got)
		}
	})
}

// TestCache_ARecordCarriesTheRequest: without a logger of its own the cache
// writes with the logger of the request that met the failure.
func TestCache_ARecordCarriesTheRequest(t *testing.T) {
	logs := testutil.NewLogBuffer()
	app := testutil.NewApp(t, testutil.WithLogBuffer(logs))
	app.UseRequestID()
	c, s := newUsers(cache.Config{})
	s.Fail(errors.New("refused"), cachetest.OpSet) // in the load's own goroutine
	app.GET("/", func(ctx *credo.Context) error {
		_, err := c.GetOrLoad(ctx.Context(), "1", loadUser("Ada"))
		return err
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	if got := records(logs, "ERROR"); len(got) != 1 || got[0]["request_id"] == nil {
		t.Errorf("Error records = %v, want one with the request's ID", got)
	}
}

func TestCache_InsideATransaction(t *testing.T) {
	t.Run("is skipped", func(t *testing.T) {
		c, s := newUsers()
		if err := c.Set(t.Context(), "1", user{Name: "committed"}); err != nil {
			t.Fatal(err)
		}
		gets, sets := s.Calls(cachetest.OpGet), s.Calls(cachetest.OpSet)
		tx := inTransaction(t.Context())
		if _, found, err := c.Get(tx, "1"); found || err != nil {
			t.Errorf("Get() = %v, %v, want a miss", found, err)
		}
		v, err := c.GetOrLoad(tx, "1", func(ctx context.Context) (user, error) {
			if ctx != tx {
				t.Error("the loader did not get the caller's context")
			}
			return user{Name: "uncommitted"}, nil
		})
		if err != nil || v.Name != "uncommitted" {
			t.Errorf("GetOrLoad() = %+v, %v", v, err)
		}
		if err := c.Set(tx, "1", user{Name: "uncommitted"}); !errors.Is(err, cache.ErrInTransaction) || !strings.Contains(err.Error(), "AfterCommit") {
			t.Errorf("Set() = %v", err)
		}
		if s.Calls(cachetest.OpGet) != gets || s.Calls(cachetest.OpSet) != sets {
			t.Error("the store was used inside the transaction")
		}
		wantStats(t, c, cache.Stats{Skipped: 3})
		if v, _, _ := c.Get(t.Context(), "1"); v.Name != "committed" {
			t.Errorf("after the transaction: %+v", v)
		}
		if err := c.Delete(tx, "1"); err != nil || s.Calls(cachetest.OpDelete) != 1 {
			t.Errorf("Delete() = %v; it is not skipped", err)
		}
	})
	t.Run("does not join a load", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, _ := newUsers()
			go func() {
				_, _ = c.GetOrLoad(t.Context(), "1", func(context.Context) (user, error) {
					time.Sleep(time.Second)
					return user{Name: "committed"}, nil
				})
			}()
			synctest.Wait()
			if v, err := c.GetOrLoad(inTransaction(t.Context()), "1", loadUser("uncommitted")); err != nil || v.Name != "uncommitted" {
				t.Errorf("GetOrLoad() = %+v, %v", v, err)
			}
			time.Sleep(time.Minute) // the load ends inside the bubble
		})
	})
	t.Run("works with DisableTransactionSkip", func(t *testing.T) {
		c, _ := newUsers(cache.Config{DisableTransactionSkip: true})
		tx := inTransaction(t.Context())
		if err := c.Set(tx, "1", user{Name: "Ada"}); err != nil {
			t.Fatal(err)
		}
		if v, err := c.GetOrLoad(tx, "1", loadUser("x")); err != nil || v.Name != "Ada" {
			t.Errorf("GetOrLoad() = %+v, %v", v, err)
		}
	})
}

func TestCache_Misuse(t *testing.T) {
	s := cache.NewMemoryStore()
	for name, call := range map[string]func(){
		"a nil store":           func() { cache.New[int](nil, "a", time.Hour) },
		"an empty name":         func() { cache.New[int](s, "", time.Hour) },
		"a name with a colon":   func() { cache.New[int](s, "a:b", time.Hour) },
		"no time to live":       func() { cache.New[int](s, "a", 0) },
		"two configs":           func() { cache.New[int](s, "a", time.Hour, cache.Config{}, cache.Config{}) },
		"a nil loader":          func() { _, _ = cache.New[int](s, "a", time.Hour).GetOrLoad(t.Context(), "1", nil) },
		"two memory configs":    func() { cache.NewMemoryStore(cache.MemoryConfig{}, cache.MemoryConfig{}) },
		"a negative size limit": func() { cache.NewMemoryStore(cache.MemoryConfig{MaxBytes: -1}) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if msg, _ := recover().(string); !strings.HasPrefix(msg, "cache: ") {
					t.Errorf("panic = %q", msg)
				}
			}()
			call()
		})
	}
}
