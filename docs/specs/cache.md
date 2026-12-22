# Cache Spec

**Status:** The lookup is implemented (beta); the application cache is not built yet **Package:** `cache/` **ADR:** [ADR-025](../adr/025-cache-and-lookups.md) **Guide:** [Caching guide](../guides/caching.md)

This spec owns the lookup: its value, its lifecycle, when it loads and what a failure does. The transaction mark it reads is in the [store spec](store.md#tx-context), and the components' start and drain in the [lifecycle spec](lifecycle.md).

## API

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

## The Value

- `Load()` is one atomic load and allocates nothing. It returns the zero value until a load has succeeded; `Loaded()` tells that state from a value that is the zero value.
- The value is shared between all callers and is not modified.
- A failed load and a shutdown leave the value as it was.
- `FixedLookup(v)` holds `v` for good. `Loaded()` is true, and every other method but `Load` does nothing and returns nil.

## Loading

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

## Change

A load that succeeds is compared with the published value by `reflect.DeepEqual`. An equal value replaces nothing and runs no callback; the load counts for `UnreadyAfterLoadAge`. A value that holds a func other than nil is never equal. The first load that succeeds is a change whatever it returns, with the zero value as `prev`.

After a change the value is published, and then the callbacks registered by that moment run in registration order. A callback registered later runs from the next change on. A consumer that registers its callback and then reads `Loaded()` misses no change: either the callback runs, or `Loaded()` is true.

## Lifecycle

- **Start** returns when the first load and its callbacks have ended. Their failure fails the start unless `OptionalStart` is set, and the lookup does not run then. When `Start`'s context ends, the load is cancelled, and `Start` returns when the loader has: a loader that ignores its context keeps the App from closing what it still reads from. A lookup starts once.
- **Ready** returns an error until a load has succeeded, and when the last one is older than `UnreadyAfterLoadAge`. The error wraps the last load's failure.
- **Shutdown** cancels the load in flight, waits until it has returned or its own context ends, and returns nil for a lookup that never started.

## Failures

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
