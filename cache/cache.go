package cache

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/store"
)

// ErrInTransaction is returned by [Cache.Set] when its context carries a
// transaction.
var ErrInTransaction = errors.New("cache: Set inside a transaction would publish rows that are not committed; " +
	"call it in the database's AfterCommit")

// Config configures a [Cache]. A zero field selects its default.
type Config struct {
	// DisableTransactionSkip makes the cache work inside a transaction as it
	// does outside one. It is for a cache whose loader does not read the
	// database the transaction is on: a load can outlive the call that
	// started it, and with it the transaction its context carries.
	DisableTransactionSkip bool

	// Logger receives the cache's records. Nil selects the logger of the
	// context of the call (credo.Logger). Every record carries module=cache
	// and the cache's name.
	Logger *slog.Logger
}

// Cache is a typed view of a [Store]: values of T under a string key, encoded
// as JSON, each for the cache's time to live.
//
// [Cache.GetOrLoad] is the read an application uses. A cache is an
// optimization, so there a store that fails is a miss. [Cache.Get],
// [Cache.Set] and [Cache.Delete] return the store's error.
//
// A value is what encoding/json/v2 keeps of it: an unexported field, a func
// and the type behind an interface field do not come back, and a nil slice or
// map comes back empty. Every hit decodes a value of its own, which the caller
// may modify.
//
// Inside a transaction (store.InTransaction) the cache is skipped, since what
// the transaction reads and writes is not committed: GetOrLoad calls its
// loader, Get reports a miss and Set returns [ErrInTransaction]. Delete runs.
// Call Delete and Set after the commit, in the database's AfterCommit.
//
// A Cache is safe for concurrent use.
type Cache[T any] struct {
	store  Store
	name   string
	ttl    time.Duration
	config Config

	mu      sync.Mutex
	flights map[string]*flight[T]

	hits, misses, loads, loadErrors, storeErrors, codecErrors, skipped atomic.Uint64

	storeFailures, codecFailures failures
}

// New returns a cache over store. The name tells it from the other caches of
// that store: a key is stored as name:key, and the name marks the cache's
// records. It panics for a nil store, a name that is empty or contains a
// colon, a ttl that is not positive and more than one config.
func New[T any](store Store, name string, ttl time.Duration, cfg ...Config) *Cache[T] {
	if store == nil {
		panic("cache: New: nil store")
	}
	if name == "" || strings.Contains(name, ":") {
		panic(fmt.Sprintf("cache: New: the name %q is empty or contains a colon, which ends the name in a stored key", name))
	}
	if ttl <= 0 {
		panic(fmt.Sprintf("cache: New: the time to live of %q is %s, want a positive duration", name, ttl))
	}
	if len(cfg) > 1 {
		panic("cache: New: more than one Config")
	}
	c := &Cache[T]{store: store, name: name, ttl: ttl, flights: make(map[string]*flight[T])}
	if len(cfg) == 1 {
		c.config = cfg[0]
	}
	c.storeFailures = failures{
		level: slog.LevelError,
		begin: "cache: the store fails; reads go to their loaders",
		end:   "cache: the store answers again",
	}
	c.codecFailures = failures{
		level: slog.LevelWarn,
		begin: "cache: a value does not encode or decode; reads of it go to their loaders",
		end:   "cache: the values decode again",
	}
	return c
}

func (c *Cache[T]) key(key string) string { return c.name + ":" + key }

// skip reports whether ctx carries a transaction the cache stays out of.
func (c *Cache[T]) skip(ctx context.Context) bool {
	if c.config.DisableTransactionSkip || !store.InTransaction(ctx) {
		return false
	}
	c.skipped.Add(1)
	return true
}

// Get returns the value under key and whether there is one. Stored bytes that
// do not decode are an error. Inside a transaction it reports a miss.
func (c *Cache[T]) Get(ctx context.Context, key string) (T, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.skip(ctx) {
		var zero T
		return zero, false, nil
	}
	return c.read(ctx, key)
}

// read is Get without the skip. A store that fails after ctx has ended has
// not failed: the caller left, and nothing is counted.
func (c *Cache[T]) read(ctx context.Context, key string) (T, bool, error) {
	var zero T
	data, found, err := c.store.Get(ctx, c.key(key))
	if err != nil {
		if ctx.Err() != nil {
			return zero, false, ctx.Err()
		}
		c.misses.Add(1)
		return zero, false, c.storeFailed(ctx, "read", key, err)
	}
	c.storeFailures.succeeded(ctx, c)
	if !found {
		c.misses.Add(1)
		return zero, false, nil
	}
	v, err := c.decode(ctx, key, data)
	if err != nil {
		c.misses.Add(1)
		return zero, false, err
	}
	c.hits.Add(1)
	return v, true, nil
}

// Set stores v under key. A load of key that is running does not replace it.
// Inside a transaction it stores nothing and returns [ErrInTransaction].
func (c *Cache[T]) Set(ctx context.Context, key string, v T) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.skip(ctx) {
		return ErrInTransaction
	}
	data, err := c.encode(ctx, key, v)
	if err != nil {
		return err
	}
	c.detach(key)
	return c.write(ctx, key, data)
}

// Delete removes the value under key. A load of key that is running returns
// its value to the callers that wait for it and stores nothing, and a later
// call loads again.
//
// After a write to the database, call it when the transaction has committed,
// in the database's AfterCommit: a read that comes between the two would store
// the old value again. An error means that the old value may still be there,
// until its time to live ends.
func (c *Cache[T]) Delete(ctx context.Context, key string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.detach(key)
	return c.remove(ctx, key)
}

func (c *Cache[T]) write(ctx context.Context, key string, data []byte) error {
	if err := c.store.Set(ctx, c.key(key), data, c.ttl); err != nil {
		return c.storeFailed(ctx, "write", key, err)
	}
	c.storeFailures.succeeded(ctx, c)
	return nil
}

func (c *Cache[T]) remove(ctx context.Context, key string) error {
	if err := c.store.Delete(ctx, c.key(key)); err != nil {
		return c.storeFailed(ctx, "delete", key, err)
	}
	c.storeFailures.succeeded(ctx, c)
	return nil
}

// storeFailed counts and logs a failure of the store, unless ctx has ended,
// and returns it with the operation and the cache.
func (c *Cache[T]) storeFailed(ctx context.Context, operation, key string, err error) error {
	err = fmt.Errorf("cache: %s %q of %q: %w", operation, key, c.name, err)
	if ctx.Err() == nil {
		c.storeErrors.Add(1)
		c.storeFailures.failed(ctx, c, err)
	}
	return err
}

func (c *Cache[T]) encode(ctx context.Context, key string, v T) ([]byte, error) {
	data, err := jsonv2.Marshal(v, json.FormatDurationAsNano(true))
	if err != nil {
		return nil, c.codecFailed(ctx, "encode", key, err)
	}
	return data, nil
}

func (c *Cache[T]) decode(ctx context.Context, key string, data []byte) (T, error) {
	var v T
	if err := jsonv2.Unmarshal(data, &v, json.FormatDurationAsNano(true)); err != nil {
		var zero T
		return zero, c.codecFailed(ctx, "decode", key, err)
	}
	c.codecFailures.succeeded(ctx, c)
	return v, nil
}

func (c *Cache[T]) codecFailed(ctx context.Context, operation, key string, err error) error {
	err = fmt.Errorf("cache: %s %q of %q: %w", operation, key, c.name, err)
	c.codecErrors.Add(1)
	c.codecFailures.failed(ctx, c, err)
	return err
}

func (c *Cache[T]) logger(ctx context.Context) *slog.Logger {
	l := c.config.Logger
	if l == nil {
		l = credo.Logger(ctx)
	}
	return l.With("module", "cache", "cache", c.name)
}

// Stats is a snapshot of a cache's counters since it was built. A metrics
// exporter reads it.
//
// Every call of Get and GetOrLoad is a hit, a miss or skipped; one that ends
// with its own context's error is none of them.
type Stats struct {
	// Hits are the reads the store answered.
	Hits uint64 `json:"hits"`
	// Misses are the reads it did not, failures included. The callers that
	// wait for one load are a miss each.
	Misses uint64 `json:"misses"`
	// Loads are the loads GetOrLoad ran, and LoadErrors those that returned
	// an error or panicked. The loader of a skipped call is in neither.
	Loads      uint64 `json:"loads"`
	LoadErrors uint64 `json:"load_errors"`
	// StoreErrors are the operations of the store that failed.
	StoreErrors uint64 `json:"store_errors"`
	// CodecErrors are the values that did not encode, and the stored bytes
	// that did not decode.
	CodecErrors uint64 `json:"codec_errors"`
	// Skipped are the calls of Get, GetOrLoad and Set inside a transaction.
	Skipped uint64 `json:"skipped"`
}

// Stats returns the cache's counters. They are read one after another, so a
// snapshot taken under load can be a few calls out of step with itself.
func (c *Cache[T]) Stats() Stats {
	return Stats{
		Hits:        c.hits.Load(),
		Misses:      c.misses.Load(),
		Loads:       c.loads.Load(),
		LoadErrors:  c.loadErrors.Load(),
		StoreErrors: c.storeErrors.Load(),
		CodecErrors: c.codecErrors.Load(),
		Skipped:     c.skipped.Load(),
	}
}

// failureQuiet is how long a sequence of failures lasts after its last one: a
// store that fails one call in a hundred is one sequence.
const failureQuiet = time.Minute

// failures logs a sequence of failures twice: when it begins, and at the
// first success after it has been quiet.
type failures struct {
	level      slog.Level
	begin, end string

	active atomic.Bool // a success looks no further while it is false
	mu     sync.Mutex
	count  int
	last   time.Time
}

type loggerSource interface {
	logger(ctx context.Context) *slog.Logger
}

func (f *failures) failed(ctx context.Context, from loggerSource, err error) {
	f.mu.Lock()
	f.count++
	f.last = time.Now()
	first := f.count == 1
	f.active.Store(true)
	f.mu.Unlock()
	if first {
		from.logger(ctx).LogAttrs(ctx, f.level, f.begin, errorAttrs(err)...)
	}
}

func (f *failures) succeeded(ctx context.Context, from loggerSource) {
	if !f.active.Load() {
		return
	}
	f.mu.Lock()
	count := f.count
	if count == 0 || time.Since(f.last) < failureQuiet {
		f.mu.Unlock()
		return
	}
	f.count = 0
	f.active.Store(false)
	f.mu.Unlock()
	from.logger(ctx).LogAttrs(ctx, slog.LevelInfo, f.end, slog.Int("failures", count))
}

// typeOf names the cache in a *credo.PanicError.
func (c *Cache[T]) typeOf() reflect.Type { return reflect.TypeOf(c) }
