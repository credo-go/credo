package cache

import (
	"context"
	"fmt"

	"github.com/credo-go/credo/internal/appcall"
)

// flight is one load of one key and the callers that wait for it.
type flight[T any] struct {
	done   chan struct{} // closed when value, data and err are final
	cancel context.CancelFunc

	// Guarded by Cache.mu.
	waiters int
	stale   bool // its result must not stay in the store

	value T
	data  []byte // value encoded; nil when it did not encode
	err   error
}

// flightKey marks the context a loader runs with.
type flightKey struct {
	cache any
	key   string
}

// GetOrLoad returns the value under key, and on a miss the one load returns,
// which it stores. The callers that miss a key while it loads wait for that
// load, and each gets a value of its own.
//
// The load runs on a context of its own, which carries the values of the
// caller that started it and is cancelled when no caller waits any more. So
// load must depend on key alone and not on a value that differs between
// callers, such as the user; and it uses the context it is given, not the
// caller's. A caller whose context ends returns with that context's error, and
// the load goes on for the others.
//
// An error from load is returned to every caller that waits and stores
// nothing. A panic is recovered and returned as a *credo.PanicError.
//
// A store that fails, on the read or on the write, and stored bytes that do
// not decode are a miss: load runs and its value is returned.
//
// Inside a transaction load runs at once with ctx, and nothing is read, stored
// or shared.
func (c *Cache[T]) GetOrLoad(ctx context.Context, key string, load func(context.Context) (T, error)) (T, error) {
	if load == nil {
		panic("cache: Cache.GetOrLoad: nil loader")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if c.skip(ctx) {
		return load(ctx)
	}
	var zero T
	if ctx.Value(flightKey{c, key}) != nil {
		return zero, fmt.Errorf("cache: Cache.GetOrLoad: the loader of %q of %q asks for the key it loads", key, c.name)
	}
	v, found, err := c.read(ctx, key)
	if found {
		return v, nil
	}
	if err != nil && ctx.Err() != nil {
		return zero, ctx.Err()
	}

	f, started := c.join(ctx, key, load)
	select {
	case <-f.done:
	case <-ctx.Done():
		c.leave(key, f)
		return zero, ctx.Err()
	}
	switch {
	case f.err != nil:
		return zero, f.err
	case started:
		return f.value, nil
	case f.data != nil:
		// A value of its own: the caller that started the load may modify the
		// one it got.
		if v, err := c.decode(ctx, key, f.data); err == nil {
			return v, nil
		}
	}
	return load(ctx) // the value does not survive the codec, so it cannot be shared
}

// join returns the running load of key, or starts one.
func (c *Cache[T]) join(ctx context.Context, key string, load func(context.Context) (T, error)) (_ *flight[T], started bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.flights[key]; f != nil {
		f.waiters++
		return f, false
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	f := &flight[T]{done: make(chan struct{}), cancel: cancel, waiters: 1}
	c.flights[key] = f
	go c.fly(context.WithValue(run, flightKey{c, key}, true), key, f, load)
	return f, true
}

// leave takes a caller out of the load, and ends a load nobody waits for.
func (c *Cache[T]) leave(key string, f *flight[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f.waiters--; f.waiters == 0 {
		f.cancel()
		c.detachLocked(key, f)
	}
}

// detach ends the reuse of the running load of key: a later caller starts a
// new one, and its result does not stay in the store.
func (c *Cache[T]) detach(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.flights[key]; f != nil {
		c.detachLocked(key, f)
	}
}

func (c *Cache[T]) detachLocked(key string, f *flight[T]) {
	f.stale = true
	if c.flights[key] == f {
		delete(c.flights, key)
	}
}

// fly runs the load, stores its value and answers the callers.
func (c *Cache[T]) fly(ctx context.Context, key string, f *flight[T], load func(context.Context) (T, error)) {
	defer f.cancel()
	defer close(f.done)

	c.loads.Add(1)
	var v T
	err := appcall.Run(c.typeOf(), PanicLoad, func() (err error) {
		v, err = load(ctx)
		return err
	})
	if err != nil {
		if ctx.Err() == nil { // else nobody waits, and the loader was told to stop
			c.loadErrors.Add(1)
		}
		f.err = err
		c.land(key, f)
		return
	}
	f.value = v

	written := false
	c.useStore(ctx, "write", key, func() {
		data, err := c.encode(ctx, key, v)
		if err != nil {
			return
		}
		f.data = data
		c.mu.Lock()
		written = !f.stale
		c.mu.Unlock()
		if written {
			_ = c.write(ctx, key, data)
		}
	})
	// A Delete or a Set that came during the write may have reached the store
	// before it, so the entry is removed again. At worst that is a newer one,
	// and costs a miss.
	if c.land(key, f) && written {
		detached := context.WithoutCancel(ctx)
		c.useStore(detached, "delete", key, func() { _ = c.remove(detached, key) })
	}
}

// useStore runs fn, which counts and logs its own failures. The store and the
// value's encoding are application code as well, and a panic there costs the
// entry and not the load.
func (c *Cache[T]) useStore(ctx context.Context, operation, key string, fn func()) {
	if err := appcall.Run(c.typeOf(), PanicStore, func() error { fn(); return nil }); err != nil {
		_ = c.storeFailed(ctx, operation, key, err)
	}
}

// land takes the finished load out of the running ones and reports whether
// its value must not stay in the store.
func (c *Cache[T]) land(key string, f *flight[T]) (stale bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flights[key] == f {
		delete(c.flights, key)
	}
	return f.stale
}
