# Testing Guide

This guide starts from an application with a handler, a service and a repository, and shows what to write to test each of them against Credo: a handler run through the App, the requests an endpoint's tests send, a test that every route declares who may call it, and the tools for configuration, log records, time, a database and message keys.

Three guides keep the testing of their own subject, and this one links to them rather than repeating them: [Testing](dependency-injection.md#testing) in the dependency-injection guide (wiring, overrides, modules), [Testing Handlers](routing.md#testing-handlers) in the routing guide, and [Testing Workers](worker.md#testing-workers) in the worker guide. The `testutil` package documentation (`go doc github.com/credo-go/credo/testutil`) describes each helper.

---

## The Application Under Test

The examples test an invoice feature written as a [module](dependency-injection.md#modules): a repository that stores each tenant's invoices, a service that holds the rules, and a handler that serves two routes. `main` binds the database and the application's `auth.Authenticator[*User]`, then calls `app.UseModules(InvoicesModule{}, …)`:

```go
type InvoicesModule struct{}

func (InvoicesModule) Services(app *credo.App) {
    app.Provide(InvoicesSection.Decode) // InvoicesConfig, the "invoices" section
    app.Provide(NewInvoiceStore)        // the repository, over the database main binds
    app.Alias[InvoiceRepository, *InvoiceStore]()
    app.Provide(NewInvoiceService)
    app.Provide(NewInvoiceHandler)
}

func (InvoicesModule) Handlers(app *credo.App) {
    h := app.MustResolve[*InvoiceHandler]()
    authn := app.MustResolve[auth.Authenticator[*User]]() // bound by main

    api := app.Group("/api")
    api.Middleware(auth.Middleware[*User](authn), RequireScope)
    api.GET("/invoices/{id}", h.Show).SetMeta(Scope, "invoices:read")
    api.POST("/invoices", h.Create).SetMeta(Scope, "invoices:write")
}
```

`Scope` is the route meta key that says who may call a route, and `RequireScope`, on the group after authentication, admits a request whose user holds the route's scope. A route outside the group that anyone may call declares `Public`:

```go
// Scope says who may call a route: the scope the caller must hold, or Public.
var Scope = credo.NewKey[string]("scope")

const Public = "public"

func RequireScope(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        user, err := c.RequireUser[*User]()
        if err != nil {
            return err
        }
        scope, ok := c.Route().GetMeta(Scope)
        if !ok || !slices.Contains(user.Scopes, scope) {
            return credo.ErrForbidden // a route that declares no scope admits no one
        }
        return next(c)
    }
}
```

The repository's `Find` returns `store.ErrNotFound` for an invoice of another tenant, which the error pipeline renders as a 404 with the code `not_found`.

Each layer has its test:

- **The service** is a type with a constructor: most of its tests build it directly, with a fake repository and no container ([dependency-injection guide](dependency-injection.md#testing)). [Time](#time) tests the service that way.
- **The handler** runs through the App with the module's own wiring and the repository replaced: [A Handler Through the App](#a-handler-through-the-app).
- **The repository** runs against a database: [A Database in a Test](#a-database-in-a-test).

---

## A Handler Through the App

A handler is tested the way production serves it: `testutil.NewApp` builds an App that reads no configuration from disk or the environment, and `app.ServeHTTP` runs a request through the real pipeline, so the middleware, the route meta, the binding and the error rendering are the ones production runs ([routing guide](routing.md#testing-handlers)). One helper builds the App that every test of the feature uses:

```go
func newInvoicesApp(t *testing.T, invoices *fakeInvoices, opts ...testutil.Option) *credo.App {
    t.Helper()
    shared := []testutil.Option{
        testutil.WithConfig("invoices.lookup_timeout", "2s"),
        testutil.WithWiring(func(app *credo.App) {
            // What main binds before UseModules.
            app.ProvideValue[auth.Authenticator[*User]](testUsers{
                "acme-reader":   {ID: "u1", TenantID: "acme", Scopes: []string{"invoices:read"}},
                "acme-clerk":    {ID: "u2", TenantID: "acme", Scopes: []string{"invoices:read", "invoices:write"}},
                "globex-reader": {ID: "u3", TenantID: "globex", Scopes: []string{"invoices:read"}},
            })
        }),
        testutil.WithModules(InvoicesModule{}),
        testutil.WithOverride[InvoiceRepository](invoices),
    }
    return testutil.NewApp(t, append(shared, opts...)...)
}
```

Each option has one job:

- `WithConfig` sets the key the module's section reads ([Configuration](#configuration)).
- `WithWiring` adds what `main` binds before `UseModules`: here the authenticator, a `testUsers` that signs a request in as the user its `Authorization` header names.
- `WithModules` runs the module's `Services` and `Handlers`, as `UseModules` does in `main`.
- `WithOverride` replaces the repository the module binds with `fakeInvoices`, an `InvoiceRepository` in memory. The handler is built over the fake, and `*InvoiceStore` is never built, so the database it reads need not be bound. The [dependency-injection guide](dependency-injection.md#testing) gives the order in which the options apply and what each one refuses.

`testUsers` is the authenticator's test double; the real `auth.Middleware` runs with it, so a request without the header gets the 401 production sends:

```go
type testUsers map[string]*User

func (u testUsers) Authenticate(r *http.Request) (*User, error) {
    user, ok := u[r.Header.Get("Authorization")]
    if !ok {
        return nil, errors.New("no test user")
    }
    return user, nil
}
```

A test sends a request through the App and reads the recorded response. `serveAs` sends one as a test user:

```go
func serveAs(app *credo.App, user, method, target, body string) *httptest.ResponseRecorder {
    req := httptest.NewRequest(method, target, strings.NewReader(body))
    if body != "" {
        req.Header.Set("Content-Type", "application/json")
    }
    if user != "" {
        req.Header.Set("Authorization", user)
    }
    rec := httptest.NewRecorder()
    app.ServeHTTP(rec, req)
    return rec
}

func TestShowInvoice(t *testing.T) {
    invoices := newFakeInvoices(&Invoice{ID: "inv-1", TenantID: "acme", Customer: "Initech", Amount: 1200})
    app := newInvoicesApp(t, invoices)

    rec := serveAs(app, "acme-reader", http.MethodGet, "/api/invoices/inv-1", "")
    if rec.Code != http.StatusOK {
        t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
    }
}
```

The module's `Handlers` resolve the handler, so the container is finalized by the time `newInvoicesApp` returns: a binding or an override that one test adds goes in through `opts`. The App is shut down when the test ends.

---

## The Requests an Endpoint's Tests Cover

The request that succeeds shows that an endpoint works for the caller it was written for. The requests a client must be refused show that it works for everyone else, and each is a test of its own:

1. one without credentials: 401;
2. one with credentials that lack the permission, or that belong to another tenant: 403, or 404 where the endpoint does not tell another tenant's record from a missing one;
3. one with invalid input: 422 for a body that fails validation, 400 for one that does not decode;
4. the request that succeeds.

Every request runs through the App, so a route registered outside its group, a scope missing from a route or a guard that lets an undeclared route through fails a test:

```go
func TestInvoiceEndpoints(t *testing.T) {
    const valid = `{"customer":"Initech","amount":1200}`
    tests := []struct {
        name         string
        user         string // the Authorization header; empty sends none
        method, path string
        body         string
        status       int
        code         string // the error envelope's code; empty for a success
    }{
        {"no credentials", "", http.MethodPost, "/api/invoices", valid, http.StatusUnauthorized, "unauthorized"},
        {"without the scope", "acme-reader", http.MethodPost, "/api/invoices", valid, http.StatusForbidden, "forbidden"},
        {"another tenant", "globex-reader", http.MethodGet, "/api/invoices/inv-1", "", http.StatusNotFound, "not_found"},
        {"invalid input", "acme-clerk", http.MethodPost, "/api/invoices", `{"customer":"","amount":0}`,
            http.StatusUnprocessableEntity, "validation_failed"},
        {"created", "acme-clerk", http.MethodPost, "/api/invoices", valid, http.StatusCreated, ""},
    }
    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            invoices := newFakeInvoices(&Invoice{ID: "inv-1", TenantID: "acme", Customer: "Initech", Amount: 1200})
            app := newInvoicesApp(t, invoices)

            rec := serveAs(app, tt.user, tt.method, tt.path, tt.body)
            if rec.Code != tt.status || errorCode(t, rec) != tt.code {
                t.Fatalf("got %d %s, want %d %q", rec.Code, rec.Body, tt.status, tt.code)
            }
        })
    }
}
```

`errorCode` decodes the `code` of the error envelope, as the routing guide's [not-found test](routing.md#testing-handlers) does, and returns an empty string for a body without one. The code is the stable part of the response to assert; the message is resolved per locale ([error-handling guide](error-handling.md)).

---

## Every Route Declares Who May Call It

An application protects a route by registering it in a group that carries the authentication middleware, or by a meta key its guard reads. A route registered outside the group, or without the key, is public, and nothing reports it. One test does: it walks `app.Routes()` and fails for each route whose `GetMeta` finds no value for the application's access key, naming the method and the pattern. A public route declares that it is public, with `SetMeta(Scope, Public)`, so the test tells a route meant for anyone from a forgotten one:

```go
func undeclaredRoutes(app *credo.App, key credo.Key[string], mounts ...string) []string {
    var undeclared []string
    for _, r := range app.Routes() {
        switch {
        case r.AutoHead:
            continue // the HEAD twin of a GET, with the GET's meta
        case r.Name == "credo.health" || r.Name == "credo.ready":
            continue // the probes, registered on the App by UseHealth
        case r.Kind == credo.RouteKindMount:
            if !slices.Contains(mounts, r.Pattern) {
                undeclared = append(undeclared, "mount "+r.Pattern)
            }
            continue
        }
        if _, ok := r.GetMeta(key); !ok {
            undeclared = append(undeclared, r.Method+" "+r.Pattern)
        }
    }
    return undeclared
}

func TestEveryRouteDeclaresScope(t *testing.T) {
    app := newInvoicesApp(t, newFakeInvoices())
    for _, route := range undeclaredRoutes(app, Scope) {
        t.Errorf("%s declares no Scope: set the scope it needs, or Public", route)
    }
}
```

Here the walk covers the module's routes. Over a whole application it walks the App `main` builds, with every module and every route `main` registers itself: when `main`'s composition is a function, the test calls the same function.

`app.Routes()` lists what the router serves, and four kinds of entry need the walk to know them:

- **The automatic `HEAD` twin of a `GET`** is listed with its `GET`'s meta. `RouteInfo.AutoHead` skips it, so each route is reported once.
- **The health routes** that `UseHealth` registers are listed without a value of the application's key. The walk skips them by their names, `credo.health` and `credo.ready`; registered through `HealthConfig.Group` on a group that declares them public, they carry the value and need no exemption.
- **A mount** reads the App's meta only, with no group or route value of its own. The walk reports each mount whose pattern the test does not pass in `mounts`: a mount is listed there once the application has checked how its handler guards itself ([routing guide](routing.md#mounting)).
- **A static route** declares through `StaticRoute.SetMeta`:

```go
app.Static("/assets", assets).SetMeta(Scope, Public)
```

The key is never set on the App. A value set there is the default of every route, and the meta a mount reads, so the test would pass for all of them.

The walk is a recipe, not a `testutil` helper: which key declares access, what its values mean and which routes are exempt are the application's.

---

## Configuration

A test App reads no file, no `.env` and no environment variable: the values `testutil.WithConfig` sets are its whole configuration, decoded as strictly as a loaded one. `newInvoicesApp` sets the one key the module's section reads, and the string `"2s"` decodes into the section's `time.Duration`:

```go
testutil.WithConfig("invoices.lookup_timeout", "2s"),
```

Without it, the module's first `MustResolve` panics while `newInvoicesApp` builds the App, with an error that ends `config: section "invoices": config: key "invoices" not found`. A misspelled key fails the same way, as an unknown key. A test of what a value changes passes that value in `newInvoicesApp`'s `opts`: a later `WithConfig` of the same key replaces the earlier one.

---

## Log Records

`testutil.WithLogBuffer` routes the App's logger, and with it every logger derived from it and the logger `credo.Logger(ctx)` returns for a request's context, to a `testutil.LogBuffer`. The service records each invoice it adds:

```go
func (s *InvoiceService) Add(ctx context.Context, inv *Invoice) error {
    if err := s.repo.Add(ctx, inv); err != nil {
        return err
    }
    credo.Logger(ctx).Info("invoice added", "tenant", inv.TenantID, "invoice", inv.ID)
    return nil
}
```

`AssertHas` passes when one captured record matches the level, the message and a subset of the attributes:

```go
func TestCreateInvoice_Logs(t *testing.T) {
    buf := testutil.NewLogBuffer()
    app := newInvoicesApp(t, newFakeInvoices(), testutil.WithLogBuffer(buf))

    serveAs(app, "acme-clerk", http.MethodPost, "/api/invoices", `{"customer":"Initech","amount":1200}`)

    buf.AssertHas(t, testutil.LogEntry{
        Level:   "INFO",
        Message: "invoice added",
        Attrs:   map[string]any{"tenant": "acme", "invoice": "inv-1"},
    })
}
```

`AssertNotHas` fails when a record matches, and `AssertEmpty` when any record was captured. Without `WithLogBuffer`, the test App's logger discards every record.

A test that builds the service directly, with no App, attaches the buffer to the context it passes, and `credo.Logger(ctx)` returns it:

```go
func TestInvoiceService_AddLogs(t *testing.T) {
    buf := testutil.NewLogBuffer()
    ctx := credo.ContextWithLogger(t.Context(), slog.New(buf.Handler()))
    svc := NewInvoiceService(newFakeInvoices(), InvoicesConfig{LookupTimeout: time.Second})

    if err := svc.Add(ctx, &Invoice{ID: "inv-1", TenantID: "acme"}); err != nil {
        t.Fatal(err)
    }
    buf.AssertHas(t, testutil.LogEntry{
        Level:   "INFO",
        Message: "invoice added",
        Attrs:   map[string]any{"tenant": "acme", "invoice": "inv-1"},
    })
}
```

Without an attached logger, a context no App made logs to `slog.Default()`, so a service test that passes `t.Context()` writes its records there.

---

## Time

Code that waits — a timeout, a retry delay, a ticker — is tested inside a [`testing/synctest`](https://pkg.go.dev/testing/synctest) bubble. The bubble's clock is fake and advances only when every goroutine in the bubble is durably blocked — on a channel created in the bubble, in `time.Sleep`, or in another wait the package documentation lists — so a test of a two-second timeout returns at once and measures exactly two seconds. The service bounds the repository call with the section's timeout:

```go
func (s *InvoiceService) Get(ctx context.Context, tenantID, id string) (*Invoice, error) {
    ctx, cancel := context.WithTimeout(ctx, s.cfg.LookupTimeout)
    defer cancel()
    return s.repo.Find(ctx, tenantID, id)
}
```

The test builds the service directly, inside the bubble, over a repository that answers only when its context ends:

```go
type stalledInvoices struct{ InvoiceRepository }

func (stalledInvoices) Find(ctx context.Context, _, _ string) (*Invoice, error) {
    <-ctx.Done()
    return nil, ctx.Err()
}

func TestInvoiceService_GetTimesOut(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        svc := NewInvoiceService(stalledInvoices{}, InvoicesConfig{LookupTimeout: 2 * time.Second})

        start := time.Now()
        _, err := svc.Get(t.Context(), "acme", "inv-1")
        if !errors.Is(err, context.DeadlineExceeded) {
            t.Fatalf("err = %v, want context.DeadlineExceeded", err)
        }
        if waited := time.Since(start); waited != 2*time.Second {
            t.Fatalf("waited %s, want the 2s lookup timeout", waited)
        }
    })
}
```

A goroutine blocked on a mutex, in a system call or on network I/O is not durably blocked, and the clock does not move while it waits; a test in a bubble uses no network. A worker's own timing is tested the same way ([worker guide](worker.md#testing-workers)).

---

## A Database in a Test

The handler tests above replace the repository; the repository itself is tested against a database. A query written in the production server's dialect is tested against that server. SQLite in memory needs no server and serves the rest.

`sqldb.Open` hands its DSN to `database/sql`, which opens a new connection whenever none in the pool is free. A bare `:memory:` DSN is one database per connection: a second connection, opened for two overlapping requests or for a query outside a transaction that holds the first, finds none of the first one's tables and fails with `no such table`. A sequential test passes over it anyway, because the pool reuses its one idle connection, and fails once two calls overlap. A shared-cache name is one database for every connection that opens it, so the helper opens one per test:

```go
var testDatabases atomic.Int64

func testDatabase(t *testing.T) *sqldb.DB {
    t.Helper()
    maxIdle := 4
    db, err := sqldb.Open(&sqldb.Config{
        Driver:  "sqlite",
        DSN:     fmt.Sprintf("file:invoices-test-%d?mode=memory&cache=shared", testDatabases.Add(1)),
        MaxOpen: 4,
        MaxIdle: &maxIdle, // an idle connection keeps the database alive
    })
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
    for _, model := range []any{(*Invoice)(nil), (*Currency)(nil)} {
        if _, err := db.Client().NewCreateTable().Model(model).Exec(t.Context()); err != nil {
            t.Fatal(err)
        }
    }
    return db
}
```

- The database lives while one of its connections is open. `MaxIdle` at zero, or a `MaxIdleTime` or `MaxLifetime` that closes the idle connections, drops it with its tables; `MaxIdle` equal to `MaxOpen`, with neither limit set, keeps it.
- Two handles opened with one name share one database, so each test gets a name of its own. A counter makes one; a test's name may hold a `?`, which starts the options of a DSN.
- A pool of one connection (`MaxOpen: 1`) keeps one database too, and a query issued outside a transaction while the transaction holds the connection waits for it until the query's context ends.
- The schema comes from the application's migrations, run with `db.Migrate` ([data-access guide](data-access.md#migrations)), or, as here, from the models.

A repository test needs no App:

```go
func TestInvoiceStore_FindIsTenantScoped(t *testing.T) {
    repo := NewInvoiceStore(testDatabase(t))
    inv := &Invoice{TenantID: "acme", Customer: "Initech", Amount: 1200}
    if err := repo.Add(t.Context(), inv); err != nil {
        t.Fatal(err)
    }

    if _, err := repo.Find(t.Context(), "acme", inv.ID); err != nil {
        t.Fatalf("own tenant: %v", err)
    }
    if _, err := repo.Find(t.Context(), "globex", inv.ID); !errors.Is(err, store.ErrNotFound) {
        t.Fatalf("another tenant: err = %v, want store.ErrNotFound", err)
    }
}
```

### An App With Start Work

An App that has something to start — a component with `Start` or `Ready`, a start hook, a worker, `UseI18n` catalogs — panics in `ServeHTTP` until its start phase has run ([routing guide](routing.md#testing-handlers)). A bound database is such a component. Bound with `ProvideValue`, as `main` binds it, the database is the App's: the start pings it, `/ready` reports it, and the App closes it when the test ends. `testutil.Start` runs the start phase and fails the test when the start fails:

```go
func TestInvoiceStore_InTheApp(t *testing.T) {
    app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
        app.ProvideValue(testDatabase(t)) // as main binds it
    }))
    app.UseHealth()
    testutil.Start(t, app) // pings the database; before it, ServeHTTP panics

    rec := httptest.NewRecorder()
    app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
    if rec.Code != http.StatusOK {
        t.Fatalf("GET /ready = %d %s", rec.Code, rec.Body)
    }
}
```

A handler test over the real repository binds the database this way in `WithWiring`, beside `WithModules`, where `newInvoicesApp` overrides the repository, and calls `testutil.Start` before its first request; the [dependency-injection guide](dependency-injection.md#testing) shows it, and the order in which a test server and the App stop. A database the tests of a package share is bound with `credo.Borrowed()` ([data-access guide](data-access.md#single-database-quick-start)): the App still reports it, so `testutil.Start` still comes first, and it leaves the database open.

### A Test Database That Never Commits

A suite that runs against a database server opens it once, migrates it once, and shares it between its tests; what one test writes must not reach the next. `sqldbtest.Begin(t, db)` begins a transaction on the database and returns a database whose work runs inside it, rolled back when the test ends. Bound in the App, it is the database the handlers use, so a request served in the test sees the rows the test wrote, and the test sees the request's:

```go
func TestInvoiceStore_InTheTestTransaction(t *testing.T) {
    db := sqldbtest.Begin(t, testDatabase(t)) // a suite passes the database its tests share
    repo := NewInvoiceStore(db)
    app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
        app.ProvideValue(db) // the App's database is the test's transaction
    }))
    app.POST("/invoices", func(c *credo.Context) error {
        return db.InTx(c.Context(), func(ctx context.Context) error {
            return repo.Add(ctx, &Invoice{TenantID: "acme", Customer: "Initech", Amount: 1200})
        })
    })
    testutil.Start(t, app)

    rec := httptest.NewRecorder()
    app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/invoices", nil))
    if rec.Code != http.StatusOK {
        t.Fatalf("POST /invoices = %d %s", rec.Code, rec.Body)
    }
    if n, err := db.Select((*Invoice)(nil)).Count(t.Context()); err != nil || n != 1 {
        t.Fatalf("invoices = %d (%v), want the request's one", n, err)
    }
}
```

- The application's `InTx`, `InTxWith` and `InTxRetry` calls become savepoints of the test's transaction. The outermost of them stands for the commit: its release runs the work registered with `db.AfterCommit`, as a commit would, and its rollback drops it. Isolation and read-only options are not applied, since a savepoint cannot take them.
- The database works on one connection, so work takes turns: a second transaction, or a query outside a transaction such as a worker's, waits for the open one and then sees only what it committed. A wait of ten seconds fails with an error that names both calls. The usual cause is a query inside `InTx` that was given the outer context in place of the callback's; the error finds the mistake, which on a real database would write outside the transaction.
- One connection cannot stand for two: a write meant to survive the rollback of the transaction around it, and, on PostgreSQL and MySQL, a model hook that queries while rows are scanned, need a database of their own.
- Work done through `db.Client()`, and `db.Migrate`, runs on the shared pool, outside the test's transaction: migrate before `Begin`.
- Its `Shutdown` leaves the shared pool open, so the App may own the returned database; the shared one is closed by whoever opened it. Tests begun from one database see none of each other's uncommitted rows, so they may run in parallel where the database isolates transactions (PostgreSQL, MySQL, SQLite in WAL mode).

### Lookups

A `*cache.Lookup[T]` ([caching guide](caching.md)) is empty until its first load, which the App's start runs. The unit test of its consumer takes `cache.FixedLookup` instead, a lookup that holds its value from the beginning and needs no start. For this formatter and its lookup:

```go
// Currency is one row of a table the application reads on every price.
type Currency struct {
    bun.BaseModel `bun:"table:currencies"`

    Code   string `bun:"code,pk"`
    Digits int    `bun:"digits"`
}

// NewCurrencies holds every currency in memory, by code.
func NewCurrencies(db *sqldb.DB) *cache.Lookup[map[string]Currency] {
    return cache.NewLookup(func(ctx context.Context) (map[string]Currency, error) {
        rows, err := db.Select().All[Currency](ctx)
        if err != nil {
            return nil, err
        }
        byCode := make(map[string]Currency, len(rows))
        for _, row := range rows {
            byCode[row.Code] = row
        }
        return byCode, nil
    })
}

// PriceFormatter writes an amount with its currency's digits.
type PriceFormatter struct {
    currencies *cache.Lookup[map[string]Currency]
}

func NewPriceFormatter(currencies *cache.Lookup[map[string]Currency]) *PriceFormatter {
    return &PriceFormatter{currencies: currencies}
}

func (f *PriceFormatter) Format(amount float64, code string) (string, error) {
    currency, ok := f.currencies.Load()[code]
    if !ok {
        return "", fault.New(fault.KindNotFound, "unknown_currency")
    }
    return fmt.Sprintf("%.*f %s", currency.Digits, amount, code), nil
}
```

```go
func TestPriceFormatter(t *testing.T) {
    f := NewPriceFormatter(cache.FixedLookup(map[string]Currency{
        "JPY": {Code: "JPY", Digits: 0},
    }))
    if got, err := f.Format(1200, "JPY"); err != nil || got != "1200 JPY" {
        t.Fatalf("Format = %q, %v", got, err)
    }
    if _, err := f.Format(1200, "XXX"); err == nil {
        t.Fatal("an unknown currency was formatted")
    }
}
```

A test that writes and then reads through the lookup calls `Refresh`, which waits for a load that began after the call. It comes after `InTx` has returned: with the transaction's context `Refresh` returns an error, since the load could not see the rows.

```go
func TestCurrencies_AfterACommit(t *testing.T) {
    db := sqldbtest.Begin(t, testDatabase(t))
    app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
        app.ProvideValue(db)
        app.Provide(NewCurrencies)
    }))
    testutil.Start(t, app) // runs the first load
    currencies := app.MustResolve[*cache.Lookup[map[string]Currency]]()

    err := db.InTx(t.Context(), func(ctx context.Context) error {
        _, err := db.Insert(&Currency{Code: "KWD", Digits: 3}).Exec(ctx)
        return err
    })
    if err != nil {
        t.Fatal(err)
    }
    if err := currencies.Refresh(t.Context()); err != nil { // after InTx has returned
        t.Fatal(err)
    }
    if got := currencies.Load()["KWD"].Digits; got != 3 {
        t.Fatalf("KWD has %d digits, want 3", got)
    }
}
```

## A Cache in a Test

The store of a test is the one a single replica runs with, `cache.NewMemoryStore()`: it encodes and expires as a networked one does, and a new one per test is empty. What needs a test of its own is what the application does while its cache is down. `cachetest.NewFaultStore` wraps a store and fails, or takes its time, on demand. For this service:

```go
// Rates answers exchange rates from a cache, and from their source on a miss.
type Rates struct {
    cache *cache.Cache[float64]
    fetch func(ctx context.Context, currency string) (float64, error)
}

func NewRates(backend cache.Store, fetch func(ctx context.Context, currency string) (float64, error)) *Rates {
    return &Rates{cache: cache.New[float64](backend, "rate", time.Hour), fetch: fetch}
}

func (r *Rates) Rate(ctx context.Context, currency string) (float64, error) {
    return r.cache.GetOrLoad(ctx, currency, func(ctx context.Context) (float64, error) {
        return r.fetch(ctx, currency)
    })
}
```

```go
func TestRates_WhileTheCacheIsDown(t *testing.T) {
    fetched := 0
    backend := cachetest.NewFaultStore(cache.NewMemoryStore())
    rates := NewRates(backend, func(context.Context, string) (float64, error) {
        fetched++
        return 1.08, nil
    })

    backend.Fail(errors.New("connection refused"))
    for range 2 {
        if got, err := rates.Rate(t.Context(), "USD"); err != nil || got != 1.08 {
            t.Fatalf("Rate = %v, %v; want the source's answer", got, err)
        }
    }
    if fetched != 2 {
        t.Fatalf("the source was asked %d times, want every time", fetched)
    }

    backend.Fail(nil) // the cache is back
    for range 2 {
        if _, err := rates.Rate(t.Context(), "USD"); err != nil {
            t.Fatal(err)
        }
    }
    if fetched != 3 {
        t.Fatalf("the source was asked %d times, want once more", fetched)
    }
}
```

`Fail` and `Delay` take the operations they apply to, and without one apply to all: `backend.Fail(err, cachetest.OpSet)` fails the writes alone. `Calls` counts an operation.

An application that writes a store of its own checks it with the suite the framework's stores pass:

```go
func TestStore(t *testing.T) {
    cachetest.TestStore(t, func(t *testing.T) cache.Store { return newStore(t) })
}
```

---

## A Trace in a Test

An application that installs the [observability module](observability.md) hands it a recorder in a test, in the exporter's place. The recorder keeps the spans that ended; a request's has when `ServeHTTP` returns. `AssertNotHas` fails the test for a value found anywhere in a span, which is how to check that an address, a name or a token a request carries is not exported:

```go
func TestInvoices_TraceHoldsNoAddress(t *testing.T) {
    rec := observabilitytest.NewRecorder()
    app := testutil.NewApp(t, testutil.WithModules(
        observability.New(observability.Config{Traces: observability.TracesConfig{Processor: rec}}),
        InvoicesModule{},
    ))

    r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/customers/ada@example.com/invoices", nil)
    app.ServeHTTP(httptest.NewRecorder(), r)

    request := rec.Span(t, "GET /customers/{email}/invoices")
    if child := rec.Spans()[0]; child.Parent().SpanID() != request.SpanContext().SpanID() {
        t.Errorf("the span %q is not a child of the request's", child.Name())
    }
    rec.AssertNotHas(t, "ada@example.com")
}
```

## Message Keys

An application with message catalogs has one test that checks the message keys its sources use against them; the [localization guide](localization.md#keys-are-typed-and-checked) lists what it reports:

```go
func TestMessageKeys(t *testing.T) {
    testutil.CheckMessageKeys(t, "locales", ".")
}
```

It parses the sources and runs no App. Its paths are relative to the directory of the package the test is in, which is where `go test` runs it.

---

## Related Guides

- [Dependency Injection Guide](dependency-injection.md#testing)
- [Routing Guide](routing.md#testing-handlers)
- [Worker Guide](worker.md#testing-workers)
- [Data Access Guide](data-access.md)
- [Localization Guide](localization.md#keys-are-typed-and-checked)
- [Auth Spec](../specs/auth.md#pattern-4-rbac-with-route-meta)
