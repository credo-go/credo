# ADR-025: Cache and Lookups

**Status:** Accepted **Date:** 2026-12-22 **Depends on:** ADR-002, ADR-004, ADR-015, ADR-024 **Related:** ADR-005, ADR-016, ADR-021, ADR-022, ADR-023 **Specification:** [Cache](../specs/cache.md)

## Context

An application reads the same small tables on almost every request — countries, currencies, permission names, feature definitions — and it reads larger data by key more often than the data changes. Without a framework answer it writes a map behind a mutex with a goroutine that reloads it, and beside it a keyed cache with a TTL, each with its own answer to a failed reload, a burst of misses and an outage of the backend. The questions such code gets wrong are the ones this decision settles:

- **Two needs behind one word.** A small set held whole has no miss, no eviction and no serialization; data read by key has all three. One type for both would give the small set the costs of the large one.
- **A transaction travels in the context.** A loader that runs with a transaction's context reads rows that are not committed, and a cache that keeps them publishes them to every reader and every replica. Nothing fails when it happens.
- **Two loads can finish in the wrong order**, and a load that began before a write can store its old value after the write's invalidation.
- **A cache is an optimization.** Its outage must not become the application's, and its invalidation must not fail in silence.
- **Constructors run before any `Start`** ([ADR-024](024-lifecycle-components.md#start)), so a value loaded in `Start` is not there when a service's constructor runs.

## Decision

### What the package is, and what it is not

The package `cache/` holds two features: the **lookup**, a small data set held in memory and replaced as a whole, and the **application cache**, a keyed cache with a TTL and a loading read over a backend. They share a package so that a developer who looks for a cache finds both in one package documentation and picks the one that fits.

Three things that carry the word are not part of it:

- **An HTTP response cache middleware.** `Vary`, authentication and invalidation make it a problem of its own, which a CDN or a reverse proxy solves.
- **A query cache inside `sqldb`.** Invalidation is knowledge of the domain that the framework does not have, and a read inside a transaction must see the transaction's own writes.
- **Locks, sessions, a rate limiter's store and idempotency keys behind the cache's contract.** They may share a connection to the same server and share nothing else.

### Where it lives

`cache/` is a package of the root module that links no third-party module. A lookup and a cache are values the application builds and hands to the App or to its services, so by [ADR-002](002-code-acquisition-strategy.md#what-lives-in-the-root-package) they are not `app.Cache()`. The package imports the root package, for the logger of a component's `Start`, and `store`, for the transaction mark ([ADR-015](015-data-access.md#context-based-tx)). A backend that links a client library is a module of its own and implements `cache.Store`.

Rejected: placing the lookup in `store/sqldb`. Its loader is a function over a context, so the same type holds a set read from an HTTP API or a file.

### The lookup

```go
func NewCountries(db *sqldb.DB) *cache.Lookup[map[string]Country] {
    return cache.NewLookup(func(ctx context.Context) (map[string]Country, error) {
        // one query, the whole table
    })
}

country, ok := countries.Load()["TR"]
```

`Load()` returns the current value with one atomic load, the shape `config.Live[T]` has ([ADR-005](005-configuration-architecture.md)), and `Loaded()` tells a lookup that has not loaded from one whose value is the zero value. The set is complete, so an absent key means that the record does not exist. `cache.FixedLookup(v)` is a lookup that never changes, for the unit test of a consumer. Two contracts are the caller's to know: replicas may differ for as long as the refresh interval, and the value is shared with every other caller and is not modified.

**It is a component.** `Start` runs the first load, after the components its loader reads from have started, and a failed first load fails the start. With an optional start it does not, and the lookup gates readiness until it has loaded, as a database under `sqldb.WithOptionalStart` does; `credo.OptionalReadiness()` turns the gate off. A configured age of the last successful load is a second readiness condition. Rejected: gating on the age alone, under which a replica that has never loaded serves requests from a zero value and reports itself ready.

**Every load runs on the lookup's own loop.** Three triggers wake it: an interval with jitter, one minute by default; `Invalidate()`, which returns at once; and `Refresh(ctx)`, which waits for a load that began after the call. None of them runs the loader. A loader on a caller's context could publish the rows of an open transaction to every reader, and two loads side by side could finish in the wrong order and leave the older read published. Any number of invalidations during a load make one more load. `Refresh` returns an error at once on a lookup that was never started, and with a context that carries a transaction: the load it would wait for runs on another connection and cannot see the write that is not committed. From the lookup's own loader or callback it returns an error at once too, since the loop would wait for itself. The place for `Invalidate` is `db.AfterCommit`, and for `Refresh` the line after the transaction.

- Rejected: an interval of zero as "no interval". A forgotten field would remove the one trigger that covers a change made outside the application, so turning it off takes a field of its own.

**A load that fails is tried again**, after a wait that backs off with jitter by the rule and the default bounds of a continuous worker's restart ([ADR-023](023-worker-system.md)). The interval ends the wait when it is shorter, so a failure never makes a lookup load less often than it would. The published value stays, and the failures of one sequence are logged once. A load has a time limit, 30 seconds by default: loads are serial, so one query that never returned would otherwise stop every later refresh and report nothing. What a loader returns after the limit is not published, even without an error, since a loader that gives up when its context ends may return a part of the set. A callback has the same limit, for the same reason.

- Rejected: waiting for the next trigger. The load that failed has used up the `Invalidate()` that asked for it, so one dropped connection leaves the value stale for the whole interval, and for good on a lookup that reloads only on a signal.

**A load that changes nothing replaces nothing.** `OnChange` keeps derived state in step with the value. A loaded value that is `reflect.DeepEqual` to the published one is not a change and runs no callback, the rule of `config.Live[T]`; the load still counts for the readiness age. The rule asks that what a loader returns depends on the data alone: one that stamps its own clock into the value, or returns a slice from a query without `ORDER BY`, can differ on every load. Two reads of a row through `sqldb`, a timestamp and a JSON column included, are deeply equal on SQLite, PostgreSQL and MySQL (measured 2026-12-22, on one pooled connection and on two).

**The first load that succeeds is a change**, whatever it returns, and runs the callbacks registered by then. A callback that fails on it fails the start, or is logged under an optional start; after the start a callback's failure is logged and the replacement stands. A callback registered after a load does not run for it, so a consumer registers its callback and then builds from `Load()` when `Loaded()` is true, which is right whether its constructor ran before the start phase or in it.

- Rejected: running no callback for the first load, the literal copy of `config.Live[T]`. A section has its value when a constructor runs and a lookup does not: a service that derives state in its constructor would derive it from the zero value and keep it until the table changed.

**The names.** Rejected: `cache.Snapshot[T]`, since in the configuration's vocabulary a snapshot is the decoded value that never changes; `cache.Live[T]` with `cache.Fixed(v)`, since beside `Cache[T]` in one package `cache.Fixed` does not say what is fixed.

### The application cache

```go
users := cache.New[User](store, "user", 10*time.Minute)

u, err := users.GetOrLoad(ctx, id, func(ctx context.Context) (User, error) {
    return repo.Find(ctx, id)
})
```

**Two layers.** `cache.Store` is the contract a backend implements, over bytes: `Get`, `Set` with a TTL and `Delete`, a miss being no error. `cache.Cache[T]` is the typed view an application uses; it owns the codec, the key prefix, the TTL and the loading read. `cache/cachetest` holds the conformance suite every backend runs and a store that fails on demand.

- **The in-memory store** (`cache.NewMemoryStore`) is the test backend and the single-replica backend: bounded, swept inline, with no goroutine, and so not a component. It encodes and decodes like every other backend: no caller holds a pointer another caller mutates, and moving to a networked backend changes no semantics. The cost is a decode on every hit, which the guide states as a measured number; a set read on every request and small enough to hold whole is a lookup, which decodes nothing.
- **Its bound is in bytes**, 64 MiB by default, since it holds bytes and knows their size. A write that finds no room removes the entry that expires first among eight it looks at, so a read records nothing; every write also looks at two entries and removes them when they have expired. An entry larger than the store can hold is an error, and what its key held is removed. Rejected: a bound in entries, which says nothing about memory; refusing the write at the bound, which keeps the first entries and never the ones an application reads now; a scan of the whole shard for expired entries at the bound, 118 µs per write against 0.4 µs (a full shard of 4 MiB, measured 2026-12-22); an LRU list, which every read would update. The LRU list hits more often, by 1.5 to 5 points with keys drawn from a Zipf distribution, and is what to reconsider when a full store's hit rate matters to an application.
- **The name and the TTL are parameters**, not config fields, because neither has a default a zero field could select. A store key is `name + ":" + key`, and an empty name, one that contains `:` and a non-positive TTL panic. The cache offers no entry that never expires: in a store of bounded size the promise would not hold.
- **The codec is `encoding/json/v2`** with `FormatDurationAsNano`, without which a `time.Duration` field does not marshal. An unexported field, a func and the dynamic type behind an interface field do not survive it, and a nil slice or map comes back empty. A `Codec[T]` is additive and deferred.
- **A cache does not know its values are shared.** The callers that joined a load each decode a value of their own from the bytes it stored, since one of them may modify what it got. A value that does not encode cannot be shared or stored, and each caller then loads for itself.
- Rejected: a delete by prefix in `Store`. On a networked backend it is a scan of the whole keyspace, not atomic, and every backend would have to implement it; a version in the key drops a group at once. A SQL backend, which needs a table, a migration and a sweeper and meets the context-carried transaction badly, and a Memcached backend are not built.

**`GetOrLoad` joins the callers of one key.** The shared load runs on a context detached from the cancellation of any one caller and is cancelled when no caller waits for it any more. Its context carries the values of the caller that started it, so a loader must not depend on a value that differs between callers. An error stores nothing.

- Rejected: the first caller's context for the load, where one client that disconnects fails every waiter; `context.WithoutCancel` with a load timeout, where a lone miss keeps its query running after its client has gone.

**A `Delete` or a `Set` ends the reuse of a load in flight.** A read can load the old row, a writer commit and call `Delete`, and the read then store what it loaded: the entry the writer dropped would come back for its whole TTL, and the writer's own next read could join that load. The callers already waiting get the load's value, the store does not keep it, and a later caller starts a new load. When the change came while the load was writing, the load removes what it wrote, which can remove a newer value and costs one miss. A load whose last caller left counts as invalidated too, since no later `Delete` could find it. The rule holds inside one `Cache[T]`. A load on another replica can still store the old value, which its TTL bounds; closing that takes a version or a lease in the backend, and is deferred.

**`GetOrLoad` fails open.** A store that fails on the read, stored bytes that do not decode and a store that fails on the write are each a miss: the loader runs and its value is returned. `Get`, `Set` and `Delete` return the error, `Delete` above all, since an invalidation lost in silence leaves a stale entry nobody knows of. The caller's own cancellation is not a failure of the store. A store's failures are logged when they begin and when they have stopped for a minute, never per call, so an outage and a backend that fails one call in a hundred are one sequence each.

- The cost is that during an outage every read reaches the loader, and that a slow backend costs each request its operation timeout, which belongs to the backend and is sized for a cache read.
- Rejected: returning the backend's error from `GetOrLoad`, which turns the outage of an optimization into the application's 500s. A switch that fails closed is additive; until then that flow is written with `Get` and `Set`.

**Inside a transaction the cache is skipped.** When the context carries a transaction, `GetOrLoad` runs the loader on the caller's context, reads and writes no store and joins no other caller; `Get` reports a miss. `Set` writes nothing and returns an error that names `db.AfterCommit`: dropped in silence, it would leave the old value in place for every reader after the commit. `Delete` is not skipped, since inside a transaction it is neither safe to drop nor safe to run; its place is `db.AfterCommit` too. The skip is the default, and a cache whose loader reads nothing a transaction can change turns it off. The mark is coarse: a transaction of any database skips every cache, and the counters show the calls.

- Rejected: a predicate the application passes, one line that is easy to leave out, after which the cache publishes uncommitted rows and reports nothing; a warning in debug mode, which names the wrong thing where the cache can do the right one; a `Set` that returns nil.

**`Stats()` is the seam for metrics.** The cache counts its hits, misses, loads, failures and skipped calls, and an exporter reads the counters from its own side. A cache that took a `metric.MeterProvider` would bring the OpenTelemetry API into the root module ([ADR-014](014-observability.md)).

### Application code on the framework's goroutines

The loaders and the callbacks are application code that runs where no recovery of the App reaches. The rule is the one the worker engine, the observers, the reload callbacks and the work after a commit follow: a panic in application code on a goroutine the framework owns is recovered and is that call's failure. A loader that panics is a failed load for the lookup and an error for every caller that waits in `GetOrLoad`; a callback that panics stops no other callback. A loader that ends its goroutine with `runtime.Goexit`, as a test's `t.Fatal` does, is a failed load as well, and leaves nobody waiting. A store or an encoding that panics after a load costs the entry and not the load. The error is a `*credo.PanicError` with a phase the package defines.

- Rejected: an error type of the package's own, a second type for one event; leaving the panic alone, since the App starts the lookup and what the App starts does not end the process.

### Deferred

Each is additive: tags; a memory tier in front of a networked store; a lock across processes against a stampede; stale-while-revalidate; a circuit breaker, which belongs to the store; a cached absence and a TTL per call as API; a switch that fails closed; `Codec[T]`; an `Equal` function and configurable retry bounds for the lookup; a version or a lease that closes the stale write across replicas; a cheap probe for a change that skips a reload; a predicate over the context beside the transaction skip; a SQL store.

## Consequences

**Positive:**

- A small set is read with one atomic load and no error path in the handler, and a failed reload never takes the value away
- Uncommitted rows reach neither the lookup nor the cache, with nothing for the application to wire
- The outage of a cache backend costs latency and load, not errors
- A backend is three methods and one conformance suite

**Negative:**

- Replicas of a lookup differ for up to its interval, unless a signal invalidates them ([ADR-015](015-data-access.md#a-listener-for-postgresql-notifications))
- The in-memory store pays a decode on every hit: 0.35 µs for a small struct, 2.6 µs for 1 KiB of JSON and 27 µs for a list of a hundred, against about 12 ns for a map behind a lock (measured 2026-12-22)
- A flow that calls `Get`, loads and calls `Set` by hand inside a transaction meets the error of `Set` and has to move the `Set` after the commit
- A deleted entry can come back from a load on another replica, for at most its TTL
- `cache/` imports the root package, so a package that must not depend on Credo's root cannot use it
