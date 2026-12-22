# Caching Guide

An application reads the same small tables on almost every request: countries, currencies, permission names, feature definitions. A **lookup** (`cache.Lookup[T]`) holds such a set in memory whole, keeps it fresh in the background, and reads it with one atomic load. For the exact contracts see the [cache spec](../specs/cache.md), and for the reasoning [ADR-025](../adr/025-cache-and-lookups.md).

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

`Invalidate()` returns at once and the lookup loads in the background. Called inside the transaction and not after it, it could load the rows from before the commit and leave them in place until the next interval. It reaches the lookup of this replica; the others follow within their interval.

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

## Testing

`cache.FixedLookup(v)` is a lookup that holds `v` and needs no App, for the unit test of a consumer. A test over the database calls `Refresh` after its write. The [testing guide](testing.md#lookups) shows both.
