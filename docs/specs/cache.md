# Cache Spec

**Status:** Implemented (beta) **Package:** `cache/`, `cache/cachetest/` **ADR:** [ADR-025](../adr/025-cache-and-lookups.md) **Guide:** [Caching guide](../guides/caching.md)

This spec owns the two features of the package: the [lookup](#the-lookup), a small set held in memory whole, and the [application cache](#the-application-cache), values read by key over a store. The transaction mark it reads is in the [store spec](store.md#tx-context), and the components' start and drain in the [lifecycle spec](lifecycle.md).

## The Lookup

### API

```go
func NewLookup[T any](load func(context.Context) (T, error), cfg ...LookupConfig) *Lookup[T]
func FixedLookup[T any](v T) *Lookup[T]

func (l *Lookup[T]) Load() T
func (l *Lookup[T]) Loaded() bool
func (l *Lookup[T]) Invalidate()
func (l *Lookup[T]) Refresh(ctx context.Context) error
func (l *Lookup[T]) OnChange(fn func(ctx context.Context, prev, next T) error)

// The App calls these.
func (l *Lookup[T]) Start(ctx context.Context) error
func (l *Lookup[T]) Ready(ctx context.Context) error
func (l *Lookup[T]) Shutdown(ctx context.Context) error
```

`NewLookup` panics for a nil loader and for more than one config, and `OnChange` for a nil callback. A `Lookup` is safe for concurrent use.

### `LookupConfig`

A zero field selects its default. A negative duration panics.

| Field | Default | Meaning |
| --- | --- | --- |
| `Interval` | `DefaultLookupInterval`, one minute | The time between two loads, with a jitter of a tenth of it either way |
| `DisableInterval` | off | No load by the clock. Together with an `Interval` it panics |
| `LoadTimeout` | `DefaultLoadTimeout`, 30 seconds | The limit of one load, the first included, and of one callback |
| `OptionalStart` | off | A first load that fails, or a callback that fails on it, is logged and does not fail the start |
| `UnreadyAfterLoadAge` | none | Not ready when the last successful load is older. It panics unless it is longer than the longest time between two loads by the interval |
| `Logger` | the App's | The logger of the lookup's records |

### The Value

- `Load()` is one atomic load and allocates nothing. It returns the zero value until a load has succeeded; `Loaded()` tells that state from a value that is the zero value.
- The value is shared between all callers and is not modified.
- A failed load and a shutdown leave the value as it was.
- `FixedLookup(v)` holds `v` for good. `Loaded()` is true, and every other method but `Load` does nothing and returns nil.

### Loading

Every load runs on the lookup's own background, one at a time, with a context derived from `Start`'s: it carries the App's logger and the component's attributes, is not cancelled when `Start` returns, and is cancelled by `Shutdown`. A loader never runs on the context of a caller of the lookup.

A load begins:

1. in `Start`;
2. when the interval has passed since the last load ended;
3. after `Invalidate()`, which returns at once. The signal is one, so any number of calls during a load make one more load after it. A signal before `Start` is served by the first load;
4. after `Refresh(ctx)`, which waits for the first load that begins after the call, its callbacks included, and returns that load's error. It returns `ctx`'s error when `ctx` ends first, and an error when the lookup shuts down. The load goes on without its waiter;
5. after a load that failed: after a wait uniform in `[max(3s, ceiling/2), ceiling]`, where the ceiling starts at three seconds, doubles with each failure and stops at one minute. The interval, when it is shorter, `Invalidate` and `Refresh` end the wait. The wait applies with `DisableInterval` as well.

`Refresh` starts no load and returns an error at once:

- on a lookup that was never started, or has shut down;
- with a context that carries a transaction (`store.InTransaction`), of any database;
- from the lookup's own loader or callback, with the context they were given.

### Change

A load that succeeds is compared with the published value by `reflect.DeepEqual`. An equal value replaces nothing and runs no callback; the load counts for `UnreadyAfterLoadAge`. A value that holds a func other than nil is never equal. The first load that succeeds is a change whatever it returns, with the zero value as `prev`.

After a change the value is published, and then the callbacks registered by that moment run in registration order. A callback registered later runs from the next change on. A consumer that registers its callback and then reads `Loaded()` misses no change: either the callback runs, or `Loaded()` is true.

### Lifecycle

- **Start** returns when the first load and its callbacks have ended. Their failure fails the start unless `OptionalStart` is set, and the lookup does not run then. When `Start`'s context ends, the load is cancelled, and `Start` returns when the loader has: a loader that ignores its context keeps the App from closing what it still reads from. A lookup starts once.
- **Ready** returns an error until a load has succeeded, and when the last one is older than `UnreadyAfterLoadAge`. The error wraps the last load's failure.
- **Shutdown** cancels the load in flight, waits until it has returned or its own context ends, and returns nil for a lookup that never started.

### Failures

| What happens | What it does |
| --- | --- |
| The loader returns an error | The load failed |
| The loader returns after `LoadTimeout` | The load failed with an error that matches `context.DeadlineExceeded`, whatever the loader returned |
| The loader panics | The load failed with a `*credo.PanicError` of phase `PanicLoad` |
| The loader ends its goroutine with `runtime.Goexit` | The load failed |
| A callback returns an error, panics (phase `PanicOnChange`) or ends its goroutine | The new value stays and the callbacks after it run. On the first load it fails the start |

`PanicError.Type` is the lookup's type, so the text reads `credo: panic during load of *cache.Lookup[map[string]app.Country]: boom`. The limit is cooperative: a loader that ignores its context holds the lookup until it returns.

### Log Records

Every record carries `module=cache`, and `component` when it goes to the App's logger.

| Message | Level | When | Attributes |
| --- | --- | --- | --- |
| `cache: a lookup's first load failed; starting without its value, which gates readiness until it has loaded` | Error | Under `OptionalStart` | `error`, `stack` for a panic |
| `cache: a lookup's load failed; the previous value stays, and the load is tried again` | Error | The first failure of a sequence | `error`, `stack` for a panic |
| `cache: a lookup loads again` | Info | A load succeeded after failures | `failures` |
| `cache: a lookup's change callback failed; the new value stays` | Error | Each load on which one failed | `error`, `stack` for a panic |

A record of a load is written before the `Refresh` calls that wait for the load return.

## The Application Cache

### API

```go
type Store interface {
    Get(ctx context.Context, key string) (value []byte, found bool, err error)
    Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
    Delete(ctx context.Context, key string) error
}

func New[T any](store Store, name string, ttl time.Duration, cfg ...Config) *Cache[T]

func (c *Cache[T]) GetOrLoad(ctx context.Context, key string, load func(context.Context) (T, error)) (T, error)
func (c *Cache[T]) Get(ctx context.Context, key string) (T, bool, error)
func (c *Cache[T]) Set(ctx context.Context, key string, v T) error
func (c *Cache[T]) Delete(ctx context.Context, key string) error
func (c *Cache[T]) Stats() Stats

func NewMemoryStore(cfg ...MemoryConfig) *MemoryStore // a Store with Clear()
```

`New` panics for a nil store, a name that is empty or contains `:`, a TTL that is not positive and more than one config; `GetOrLoad` for a nil loader. A `Cache` is safe for concurrent use. It is not a component: it starts nothing and has nothing to stop.

| `Config` field | Default | Meaning |
| --- | --- | --- |
| `DisableTransactionSkip` | off | The cache works [inside a transaction](#inside-a-transaction) as it does outside one |
| `Logger` | `credo.Logger(ctx)` of the call | The logger of the cache's records |

### Stored Values

- A value is stored under `name + ":" + key`, so two caches of one store that differ in name never meet.
- The codec is `encoding/json/v2` with its defaults and `FormatDurationAsNano`. An unexported field, a func and the type behind an interface field do not come back; a nil slice or map comes back empty; a nil pointer is a value and comes back nil.
- Every hit decodes a value of its own.

### The Store Contract

`cachetest.TestStore(t, newStore)` checks it:

- A key that is absent or expired is `(nil, false, nil)`. An empty value is a value.
- `Set` replaces the value and its TTL. A TTL that is not positive is an error.
- `Delete` of an absent key is no error.
- The bytes given to `Set` and returned by `Get` belong to the caller.
- The store is safe for concurrent use, and may drop an entry before its time.

### The In-Memory Store

`MemoryConfig.MaxBytes` bounds keys, values and 96 bytes for each entry; zero selects `DefaultMemoryMaxBytes`, 64 MiB, and a negative value panics. The store is divided into up to sixteen shards of at least 4 MiB. `Set` returns an error for an entry larger than a shard and removes what the key held. A write that finds no room removes the entry that expires first among eight entries of its shard, until there is room; which eight is random. An expired entry is never returned; it is removed when it is read, and by the writes, each of which looks at two entries. `Clear()` removes every entry.

### `GetOrLoad`

On a hit it returns the stored value. On a miss it joins the load of the key that is running in this `Cache`, or starts one.

- The load's context carries the values of the caller that started it. It is cancelled when no caller waits any more, and not when one of them leaves.
- A caller whose context ends returns that context's error at once.
- An error of the loader goes to every caller that waits, and nothing is stored.
- The callers that joined a load get a value of their own, decoded from what it stored.
- A loader that asks for the key it loads gets an error.

**A key that changes while it loads.** `Delete` and `Set` end the reuse of a running load of their key before they reach the store: the callers that wait get its value, a later caller starts a new load, and the value does not stay in the store. A load that was writing at that moment removes the entry again, which can remove a newer one. The same holds for a load whose last caller left. It holds within one `Cache` value: a load in another replica, in a second `Cache` of the same name, or running while the in-memory store is cleared can still store the old value, until its TTL ends.

### Failures of the Cache

| What fails | `GetOrLoad` | `Get`, `Set`, `Delete` |
| --- | --- | --- |
| The store | A miss: the loader runs and its value is returned | Return the error, with the operation, the key and the cache |
| The stored bytes do not decode | A miss | `Get` returns the error |
| The value does not encode | Returns the value and stores nothing; each caller that joined runs its own loader | `Set` returns the error |
| The caller's context has ended | Returns its error and runs no loader | Return its error |
| The loader panics or ends its goroutine | An error for every caller that waits: a `*credo.PanicError` of phase `PanicLoad` for a panic | — |
| The store or the encoding panics after a load | The value is returned; the panic (phase `PanicStore`) is a failure of the store | The panic is the caller's |

A failure is logged when a sequence of them begins and when it has ended: at the first success after a minute without one. A store's failures and a codec's are two sequences. An operation that fails after its context has ended is not a failure and is neither counted nor logged. Every record carries `module=cache` and `cache=<name>`.

| Message | Level | Attributes |
| --- | --- | --- |
| `cache: the store fails; reads go to their loaders` | Error | `error`, `stack` for a panic |
| `cache: the store answers again` | Info | `failures` |
| `cache: a value does not encode or decode; reads of it go to their loaders` | Warn | `error` |
| `cache: the values decode again` | Info | `failures` |

### Inside a Transaction

With a context that carries a transaction of any database (`store.InTransaction`):

- `GetOrLoad` calls the loader at once with the caller's context. It reads and writes no store and joins no load; a panic of the loader is the caller's.
- `Get` reports a miss.
- `Set` stores nothing and returns `ErrInTransaction`.
- `Delete` runs. Its place is `db.AfterCommit`, where the context carries no transaction and `Set` works too.

### `Stats`

A snapshot of the counters since `New`, with `snake_case` JSON names: `Hits`, `Misses`, `Loads`, `LoadErrors`, `StoreErrors`, `CodecErrors`, `Skipped`. A call of `Get` or `GetOrLoad` is a hit, a miss or skipped, and one that ends with its own context's error is none of them. The callers that wait for one load are a miss each. A `Set` refused inside a transaction is skipped. A load cancelled because nobody waited is not a load error.
