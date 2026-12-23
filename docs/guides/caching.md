# Caching Guide

The package `cache` answers two needs, and which one you have decides the type:

| | Lookup (`cache.Lookup[T]`) | Cache (`cache.Cache[T]`) |
| --- | --- | --- |
| Holds | A small set, whole: countries, currencies, permission names, feature definitions | Values read by key, a part of a large set: users, products, rendered fragments |
| A read | One atomic load; no miss, no error | A hit decodes; a miss loads and can fail |
| Fresh | Reloaded in the background, every minute by default | Each value expires after the cache's time to live |
| Shared between replicas | No, each replica holds its own | With a networked store |

When the whole set fits in a few thousand rows, take the lookup. For the exact contracts see the [cache spec](../specs/cache.md), and for the reasoning [ADR-025](../adr/025-cache-and-lookups.md).

---

## A Lookup

A lookup is a loader and nothing else: a function that reads the whole set. Build it in a constructor that takes what the loader reads from, and give the result the shape the application reads it in:

```go
type Countries = cache.Lookup[map[string]Country]

func NewCountries(db *sqldb.DB) *Countries {
    return cache.NewLookup(func(ctx context.Context) (map[string]Country, error) {
        rows, err := db.Select().All[Country](ctx)
        if err != nil {
            return nil, err
        }
        byCode := make(map[string]Country, len(rows))
        for _, row := range rows {
            byCode[row.Code] = row
        }
        return byCode, nil
    })
}
```

Bind the constructor, and take the lookup where it is read:

```go
app.ProvideValue(db)
app.Provide(NewCountries)

type AddressService struct{ countries *Countries }

func NewAddressService(countries *Countries) *AddressService {
    return &AddressService{countries: countries}
}

func (s *AddressService) Check(a Address) error {
    if _, ok := s.countries.Load()[a.Country]; !ok {
        return fault.New(fault.KindNotFound, "unknown_country")
    }
    return nil
}
```

The App loads the set in its start phase, after the database has answered and before it accepts a request, and a first load that fails fails the start. From then on `Load()` always has a value: a later load that fails keeps the one there was. There is no miss and no error to handle, and because the set is complete, an absent key means that the record does not exist.

Four things are yours to know:

- **Replicas differ for a while.** Each loads on its own, every minute by default, so a change reaches all of them within an interval. Data that two replicas may never disagree on does not belong in a lookup.
- **The value is shared.** Every caller gets the same map or slice. Read it, never write it.
- **Load once per operation.** Two calls to `Load()` can straddle a reload. Keep the value in a local variable for the length of the request.
- **It is held whole.** A few thousand rows are a good size. A table that grows with the business is read by key from the database.

A service's constructor runs before any load, so it keeps the lookup and not its value: `countries.Load()` in a constructor is empty.

## Keeping It Fresh

The interval covers every change, the ones made by hand in the database included. `LookupConfig.Interval` sets it. When the application itself writes the table, it tells the lookup as soon as the transaction has committed:

```go
func (s *CountryService) Add(ctx context.Context, c *Country) error {
    return s.db.InTx(ctx, func(ctx context.Context) error {
        if _, err := s.db.Insert(c).Exec(ctx); err != nil {
            return err
        }
        return s.db.AfterCommit(ctx, func(context.Context) error {
            s.countries.Invalidate()
            return nil
        })
    })
}
```

`Invalidate()` returns at once and the lookup loads in the background. Called inside the transaction and not after it, it could load the rows from before the commit and leave them in place until the next interval. It reaches the lookup of this replica; the others follow within their interval, or at once with [a signal](#invalidation-across-replicas).

Where the next line has to see the new value, such as in an admin page that shows the list after an edit, call `Refresh` once `InTx` has returned:

```go
if err := s.countries.Refresh(ctx); err != nil {
    return err
}
```

It waits for a load that began after the call. With the context of an open transaction it returns an error at once, because that load runs on another connection and could not see the write.

A load that fails is tried again after three seconds, then after longer waits up to a minute, with no signal needed. One Error record marks the beginning of such a sequence and one Info record its end.

## State Derived From the Value

An index, a compiled pattern or a total that is expensive to compute on every request is rebuilt when the value changes:

```go
func NewRouteMatcher(rules *cache.Lookup[[]Rule]) *RouteMatcher {
    m := &RouteMatcher{}
    rules.OnChange(m.rebuild)
    return m
}

func (m *RouteMatcher) rebuild(_ context.Context, _, next []Rule) error {
    compiled, err := compile(next)
    if err != nil {
        return err
    }
    m.compiled.Store(compiled) // an atomic.Pointer
    return nil
}
```

The first load calls it too, with the zero value as `prev`, so the matcher is ready when the App is. An error on that first call fails the start; later it is logged, and the lookup keeps the new value. Often the simpler form is to build the index in the loader and to make it part of `T`.

A load that returns a value deeply equal to the current one is not a change. That needs a loader whose result depends on the data alone: give a loader that returns a slice an `ORDER BY`, since a database returns rows in any order without one, and do not put the time of the load into the value.

A consumer that can be built after the start, such as one resolved in an `OnStart` hook, has missed the first call and builds once itself: `if rules.Loaded() { … rules.Load() … }` after `OnChange`.

## When the Source Is Down

- **At the start** the App does not start without the set. `LookupConfig{OptionalStart: true}` lets it start: the lookup is then not ready until it has loaded, and `/ready` answers 503. Bind it with `credo.OptionalReadiness()` when the application is useful without it; `Loaded()` tells the handler which case it is in.
- **Later** the last value stays for as long as the source is down. `LookupConfig.UnreadyAfterLoadAge` takes the replica out of service when its value is older than you accept.
- **A query that hangs** ends after `LookupConfig.LoadTimeout`, 30 seconds by default, when the loader passes its context on. Every loader does.

---

## A Cache

A cache is a typed view of a store: values of one type, under a name, for a time to live. Bind the store once, and build each cache in the service that owns it:

```go
app.ProvideValue(cache.NewMemoryStore())
app.Alias[cache.Store, *cache.MemoryStore]()

type UserService struct {
    db    *sqldb.DB
    users *cache.Cache[User]
}

func NewUserService(db *sqldb.DB, store cache.Store) *UserService {
    return &UserService{db: db, users: cache.New[User](store, "user", 10*time.Minute)}
}

func (s *UserService) Find(ctx context.Context, id string) (User, error) {
    return s.users.GetOrLoad(ctx, id, func(ctx context.Context) (User, error) {
        return s.db.Select().Where("id = ?", id).One[User](ctx)
    })
}
```

`GetOrLoad` returns the stored value, and on a miss what the function returns, which it stores. When a hundred requests miss the same key at once, one of them loads and the others wait for it. Use the context the function is given: it outlives a client that disconnects while others still wait. The function must depend on the key alone, since its result goes to every caller; what depends on the user carries the user in the key.

The name separates the caches of one store, so give each its own, and share one `Cache` value between the code that reads a key and the code that deletes it.

**The in-memory store** is for an application that runs as one replica, and for tests. It holds 64 MiB unless `cache.MemoryConfig` says otherwise, and makes room by removing entries that expire soon. With two replicas each has a store of its own, and a `Delete` reaches one of them unless [a signal](#invalidation-across-replicas) carries it to the other.

### What a Hit Costs

The store holds JSON, so a hit decodes. That keeps a value one request modifies from reaching another, and makes the in-memory store behave as a networked one does:

| Value | Hit on the in-memory store | Map behind a lock |
| --- | --- | --- |
| A struct of four fields | 0.35 µs, 4 allocations | 0.012 µs |
| About 1 KiB of JSON | 2.6 µs, 15 allocations | 0.013 µs |
| A list of 100 structs | 27 µs, 12 allocations | 0.012 µs |

Measured on an AMD Ryzen 7 9700X. All three are far below a query, and a set read on every request that is small enough to hold whole belongs in a lookup.

A cached type is one that survives JSON: an unexported field does not come back, and neither does the type behind an interface field.

### After a Write

Delete the entry when the transaction has committed:

```go
func (s *UserService) Rename(ctx context.Context, id, name string) error {
    return s.db.InTx(ctx, func(ctx context.Context) error {
        _, err := s.db.Update((*User)(nil)).Set("name = ?", name).Where("id = ?", id).Exec(ctx)
        if err != nil {
            return err
        }
        return s.db.AfterCommit(ctx, func(ctx context.Context) error {
            return s.users.Delete(ctx, id)
        })
    })
}
```

Deleted before the commit, the entry could be loaded again from the old row by a request that comes in between. A load that is already running when `Delete` is called does not bring the old value back. When the `Delete` itself fails, the old value stays until its time to live ends; `AfterCommit` logs the error.

**Inside a transaction the cache steps aside.** `Find`, called with the context of an open transaction, runs its query in that transaction and stores nothing, so the transaction sees its own writes and nobody else sees them early. `Get` reports a miss there, and `Set` returns `cache.ErrInTransaction`: move it into `AfterCommit`.

### When the Store Is Down

A cache is an optimization, so its outage costs time and not requests: `GetOrLoad` loads, returns the value and logs one Error record when the failures begin and one Info record when they have stopped. Two things follow:

- During the outage every read reaches the database. It has to carry that load for a while, or the application needs a limit in front of it.
- A store that hangs is worse than one that is gone, since each read waits for it first. A networked store needs an operation timeout sized for a cache, some tens of milliseconds.

`Get`, `Set` and `Delete` return the store's error. A flow that must not load during an outage is written with `Get` and `Set`.

`Stats()` returns the counters: hits, misses, loads and what failed. A hit rate that stays low says that the time to live is too short, the store too small or the key too specific. The [observability module](observability.md#pools-and-caches) reports them as metrics.

### Patterns

**An absent record.** An error stores nothing, so a key that does not exist is loaded on every request. When that matters, cache the absence: a cache of a pointer whose loader returns nil for a row that is not there.

```go
products := cache.New[*Product](backend, "product", 10*time.Minute)

p, err := products.GetOrLoad(ctx, sku, func(ctx context.Context) (*Product, error) {
    p, err := db.Select().Where("sku = ?", sku).One[Product](ctx)
    if errors.Is(err, store.ErrNotFound) {
        return nil, nil // stored: there is no such product
    }
    if err != nil {
        return nil, err
    }
    return &p, nil
})
```

The code that creates the product deletes the key. When an absence should expire sooner than a value, keep it in a second cache with a shorter time to live.

**A group of entries dropped at once.** Put a version into the key, `tenant-7:v3:dashboard`, and raise it: every older key is out of reach, and its entries leave when their time ends. Three conditions apply:

- The version is a number that only grows, raised in the transaction that changes the data, so an old one never comes back.
- It is read from a place that costs no read of its own: a record the request already has, or a lookup.
- The other replicas follow as fast as that place reaches them. A rule that must hold at once, such as refusing a suspended tenant, is checked where it is decided and not left to a cache.

---

## Invalidation Across Replicas

`Invalidate()` and a `Delete` on an in-memory store reach the replica that calls them. On PostgreSQL, a `NOTIFY` tells all of them. `pglisten.Listener` receives it; it is a module of its own:

```
go get github.com/credo-go/credo/store/pglisten
```

Send the notification in the transaction that changes the data. PostgreSQL delivers it when the transaction commits, and never when it rolls back:

```go
func (s *CountryService) Rename(ctx context.Context, code, name string) error {
    return s.db.InTx(ctx, func(ctx context.Context) error {
        _, err := s.db.Update((*Country)(nil)).Set("name = ?", name).Where("code = ?", code).Exec(ctx)
        if err != nil {
            return err
        }
        _, err = s.db.Exec(ctx, "SELECT pg_notify('countries', '')")
        return err
    })
}
```

A trigger on the table can send it instead, and then covers changes made by hand too.

Each replica listens with one handler per channel. The payload is a string, such as the key that changed:

```go
func NewSignals(cfg DatabaseConfig, countries *cache.Lookup[map[string]Country], mem *cache.MemoryStore, users *UserService) (*pglisten.Listener, error) {
    l, err := pglisten.New(cfg.DSN)
    if err != nil {
        return nil, err
    }
    l.Handle("countries", func(context.Context, string) error {
        countries.Invalidate()
        return nil
    })
    l.Handle("users", func(ctx context.Context, id string) error {
        return users.Forget(ctx, id) // users.cache.Delete(ctx, id)
    })
    l.OnListening(func(context.Context) error {
        countries.Invalidate()
        mem.Clear()
        return nil
    })
    return l, nil
}

app.Manage(NewSignals)
```

**`OnListening` is not optional in practice.** PostgreSQL keeps nothing for a session that is not connected, so what is sent before the first connection, or while the connection is lost, never arrives. The callback runs each time listening begins, and drops everything a missed notification could have dropped.

The listener reconnects by itself, with the waits of a continuous worker. One Error record marks a lost connection and one Info record its return.

Know its limits:

- **It is a signal, not a queue.** Keep the lookup's interval and the cache's time to live: they cover a notification that is lost. Work that must not be lost is a row in a table.
- **It holds one connection of its own per replica**, beside the pool.
- **It needs a session.** Through PgBouncer in transaction mode it receives nothing; give it the server's address.
- **A payload is shorter than 8000 bytes.** Send a key, not the data.
- **Handlers run one at a time.** A slow one delays the notifications behind it; hand long work to a worker.
- **A load that runs while its key is dropped by `Clear()` can store the old value**, for its time to live. `Delete` does not have this gap.

A lost connection does not take the replica out of service. `pglisten.Config{UnreadyWhenDisconnected: true}` changes that, for an application that must not serve a value older than the signal.

---

## Testing

`cache.FixedLookup(v)` is a lookup that holds `v` and needs no App, for the unit test of a consumer. A test over the database calls `Refresh` after its write; the [testing guide](testing.md#lookups) shows both. A test of a cache runs on a new in-memory store, and `cachetest.NewFaultStore` is the store that is down ([testing guide](testing.md#a-cache-in-a-test)).
