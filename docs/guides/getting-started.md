# Getting Started

This guide walks through building a Credo application from scratch. By the end, you will have a working HTTP server with routing, middleware, dependency injection, validation, health checks, error handling, graceful shutdown, and clear extension points for background work.

For deeper coverage of individual topics, see the linked guides and specs.

---

## Installation

```bash
go get github.com/credo-go/credo@latest
```

Requires Go 1.27 or later.

If a coding agent writes code in your application, give it the template in the [Coding Agents guide](coding-agents.md): it sends the agent to the documents of the Credo version you build against.

---

## Hello, Credo

The smallest useful Credo application:

```go
package main

import (
    "log"

    "github.com/credo-go/credo"
)

func main() {
    app, err := credo.New()
    if err != nil {
        log.Fatal(err)
    }

    app.GET("/", func(c *credo.Context) error {
        return c.Response().JSON(200, map[string]string{
            "message": "Hello, Credo!",
        })
    })

    if err := app.Run(); err != nil {
        log.Fatal(err)
    }
}
```

`credo.New()` auto-loads configuration, creates a DI container, and sets up defaults. `Run()` binds the port and blocks until shutdown.

---

## Core Concepts

Before going further, a few definitions:

- **Handler**: `func(*credo.Context) error` — every handler returns an error. Returning `nil` means success; returning an error triggers the centralized error handler.
- **Context**: request-scoped struct with `Request()` and `Response()` accessors. One allocation per request, not pooled.
- **Middleware**: `func(credo.Handler) credo.Handler` — wraps handlers.
- **Route**: returned by `app.GET(...)` etc. Fluent API for naming, metadata, and per-route middleware.

---

## Configuration

Credo auto-discovers `config.json` / `config.yaml` in the working directory, merges `.env` and `CREDO_*` environment variables on top.

```json
{
  "server": {
    "host": "0.0.0.0",
    "port": 8080,
    "read_timeout": "30s",
    "write_timeout": "30s"
  },
  "app": {
    "name": "my-service",
    "debug": false
  }
}
```

Access config by decoding each section into a typed struct, named once with a typed descriptor: its key and its type, `config.NewSection[T]("key")`. Field names map to snake_case config keys automatically, so struct tags are optional:

```go
type AppConfig struct {
    Name  string
    Debug bool
}

var AppSection = config.NewSection[AppConfig]("app")

// Bind the section in DI so services can receive AppConfig. A missing or
// invalid section fails at Resolve or at start, naming the key.
app.Provide(AppSection.Decode)
```

The key appears once, in the descriptor. After that, everything is typed. Registration code that needs the value itself reads it with `app.GetConfig(AppSection)`, which never finalizes the container.

For explicit file selection, call `config.Load(config.WithFiles(...))` yourself and pass the result with `credo.WithRawConfig(raw)`. Passing `WithRawConfig` bypasses `credo.New()`'s auto-load path.

See [Configuration Guide](configuration.md) for env-specific files, `.env` loading, and environment variable conventions.

---

## Serving HTTPS

For HTTPS, configure TLS when you create the app. `Run()` and `RunContext()` serve TLS automatically when a certificate source is configured; there is no separate TLS run method.

```go
app, err := credo.New(
    credo.WithTLSFiles("/etc/tls/server.crt", "/etc/tls/server.key"),
)
if err != nil {
    log.Fatal(err)
}
```

File-based certificates rotate without a restart or a reload: the handshake that finds the last check older than a second stats both files, and a changed pair is loaded and used for new handshakes; a pair that fails to load keeps the old one and is logged at Error. The paths are read at start, so moving the pair to new paths takes a restart — see [Reloading at Runtime](#reloading-at-runtime).

Use `WithTLSConfig` when you need the full `crypto/tls` surface, such as mTLS, SNI, embedded certificates, or your own certificate rotation (Credo never touches a caller-supplied config):

```go
app, err := credo.New(credo.WithTLSConfig(tlsConfig))
```

You can also configure file-based TLS through config:

```json
{
  "server": {
    "tls": {
      "cert_file": "/etc/tls/server.crt",
      "key_file": "/etc/tls/server.key"
    }
  }
}
```

To redirect plaintext HTTP callers to HTTPS, add a redirect-only listener:

```go
app, err := credo.New(
    credo.WithTLSFiles("/etc/tls/server.crt", "/etc/tls/server.key"),
    credo.WithHTTPRedirect(":80"),
)
```

HSTS is not enabled automatically. If you want browsers to prefer HTTPS on future requests, opt in via `middleware.Secure`.

---

## Routing

Register routes with HTTP method shortcuts:

```go
app.GET("/users", listUsers)
app.POST("/users", createUser)
app.GET("/users/{id}", getUser)
app.PUT("/users/{id}", updateUser)
app.DELETE("/users/{id}", deleteUser)
```

### Path Parameters

`{name}` captures a segment. `{name:[0-9]+}` adds a regex constraint. `{path...}` is a catch-all.

```go
app.GET("/files/{path...}", func(c *credo.Context) error {
    filePath := c.Request().RouteParam("path")
    return c.Response().Text(200, "file: "+filePath)
})
```

### Named Routes

```go
app.GET("/users/{id}", getUser).Name("users.show")

user, _ := app.GetRoute("users.show")
uri, err := user.BuildURI("42") // "/users/42"
```

### Route Groups

Groups share a prefix and middleware:

```go
api := app.Group("/api/v1")

api.GET("/users", listUsers)
api.POST("/users", createUser)

admin := api.Group("/admin")
admin.Middleware(requireAdmin)
admin.GET("/stats", adminStats)
```

### Host-Based Groups and Rewrite

Credo can route by host as well as path:

```go
api := app.Host("api.example.com")
api.GET("/users", listUsers)

tenant := app.Host("{tenant}.example.com")
tenant.GET("/dashboard", tenantDashboard)
```

You can also normalize URLs before routing:

```go
app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{
    {From: "/v1/{path...}", To: "/api/v1/{path}"},
}}))
```

See the [Routing Guide](routing.md) for host patterns, rewrite semantics, conditional forwarding, and `OriginalPath()`.

---

## Middleware

Middleware wraps handlers. Four tiers, evaluated in order:

1. **PreRouting** — every request, before the route is matched (including 404/405)
2. **Routed** — every route, after the match
3. **Group** — routes under that group
4. **Route** — single route

```go
// PreRouting middleware you add yourself. Panic recovery is on by default;
// request IDs and access logs are features you enable (see below).
app.PreRouting(
    middleware.CORS(),
    middleware.Secure(),
)

// Group
api := app.Group("/api")
api.Middleware(authMiddleware)

// Route
app.GET("/admin", adminHandler).Middleware(requireAdmin)
```

Panic recovery is on by default (`WithRecoverConfig` customizes it, `WithoutRecover` disables it). Request IDs, access logging, response compression and request decompression are framework features you enable explicitly — `app.UseRequestID()`, `app.UseAccessLog()`, `app.UseCompress()`, `app.UseDecompress()` — each with one optional config (`AccessLogConfig` carries the logger, `MinLevel`, `Skipper`, `ResultFilter` and `Attrs`). They are not middleware: they wrap the whole chain and observe the final response, and `app.AddObserver` adds an observer of your own beside the access log. Middleware proper includes `CORS`, `CSRF`, `Secure`, `Timeout`, `RateLimit`, `Rewrite` and `ContractGuard`.

See the [Middleware Guide](middleware.md) for the full list, configuration options, and custom middleware patterns.

---

## Request and Response

### Reading Input

```go
func createUser(c *credo.Context) error {
    // Path parameters
    id := c.Request().RouteParam("id")

    // Query parameters
    page := c.Request().QueryParam("page")

    // JSON body (auto-validates if struct implements Validatable)
    var req CreateUserRequest
    if err := c.Request().BindBody(&req); err != nil {
        return err // validation errors enter Credo's default error envelope
    }

    _ = id
    _ = page
    return c.Response().JSON(201, req)
}
```

### Request Values

A value a middleware finds — a tenant, an API client — travels with the request under a typed key. Declare the key once; a value of another type does not compile, and every read is typed:

```go
var Tenant = credo.NewKey[*TenantInfo]("tenant")

// In a middleware or a handler:
c.Set(Tenant, t)
t, ok := c.Get(Tenant)

// In a service, which holds only the request's context.Context:
func (s *Orders) Create(ctx context.Context, in NewOrder) error {
    t, ok := Tenant.From(ctx)
    // ...
}
```

The handler passes `c.Context()` down, and the service reads the value with the key's `From`, without a parameter for it. Outside a request — a worker's run, a test — `Tenant.With(ctx, t)` returns a context that carries the value. See the [Context Spec](../specs/context.md#typed-keys).

### Writing Output

```go
c.Response().JSON(200, data)             // application/json
c.Response().Text(200, "hello")          // text/plain
c.Response().HTML(200, "<h1>Hi</h1>")    // text/html
c.Response().XML(200, data)              // application/xml
c.Response().NoContent(204)              // no body
c.Response().Redirect(302, "/login")     // redirect
```

JSON is encoded with `encoding/json/v2` under a documented profile ([ADR-021](../adr/021-json-output-profile.md)). Three points are worth knowing before you shape a response struct:

- **Empty is `[]`, not `null`.** A nil slice encodes as `[]` and a nil map as `{}`, so clients can iterate without a null check.
- **`omitempty` drops JSON-empty values**, not Go zero values — `0` and `false` are always written. Use `omitzero` when you want a zero number or an empty struct dropped.
- **`time.Duration` encodes as integer nanoseconds** (and binds the same way). For a human-readable form, declare a named type with `MarshalText`/`UnmarshalText`; Go 1.27's json/v2 has no `format:` struct tag.

Map keys are sorted, `<`, `>`, and `&` are written literally, and no trailing newline is added. `credo.WithJSONOptions(...)` overrides any of these for the whole application.

---

## Validation

Credo uses programmatic validation — no struct tags. Implement the `Validatable` interface and `BindBody` calls it automatically.

> **Tip:** Enable `WithDebug()` or `server.debug: true` to get a warning when a bind target does not implement `Validatable`.

```go
type CreateUserRequest struct {
    Name  string `json:"name"`
    Email string `json:"email"`
    Age   int    `json:"age"`
}

func (r *CreateUserRequest) Validate() error {
    return validation.ValidateStruct(r,
        validation.Field(&r.Name, validation.Required[string](), validation.Length(2, 100)),
        validation.Field(&r.Email, validation.Required[string](), validation.Email()),
        validation.Field(&r.Age, validation.Min(0), validation.Max(150)),
    )
}
```

Validation errors are automatically converted to the default error envelope with a 422 status code:

```json
{
  "success": false,
  "error": {
    "code": "validation_failed",
    "message": "Validation Failed",
    "violations": [
      {"field": "email", "code": "email", "message": "must be a valid email address"}
    ]
  }
}
```

A violation's `field` is the name the client sent: the `json` name for a JSON body, the `form` tag for a form or multipart body, and the `query` tag for `BindQuery`. A nested value that implements `Validatable`, and each element of a slice of them, is validated once its field's rules pass, and an element's violations name it by index:

```go
type CreateOrderRequest struct {
    Items   []LineItem `json:"items"`   // each LineItem's Validate runs: items[0].sku
    Billing *Address   `json:"billing"`
}

func (r *CreateOrderRequest) Validate() error {
    return validation.ValidateStruct(r,
        validation.Field(&r.Items, validation.NotEmptySlice[LineItem]()),
        validation.Field(&r.Billing, validation.NotNil[Address]()), // required, then validated
    )
}
```

Decode failures get the same structured treatment before validation ever runs: a malformed body, a wrong-typed value, a duplicated JSON member, or trailing content after the JSON value returns a 400 response in the same `violations[]` shape, with a machine-readable reason code (`syntax`, `type_mismatch`, `invalid_value`, `empty_body`, `trailing_data`, `duplicate_field`). Unknown JSON members are ignored by default; when your clients ship together with the server, `credo.WithStrictBodies()` (or `server.strict_bodies: true`) turns a misspelled member into a 400 with reason `unknown_field` instead of silently dropping it. See the [Context Spec](../specs/context.md) for the decode error model.

See [Validation Spec](../specs/validation.md) for the full rule catalog.

---

## Error Handling

Handlers return errors. The internal pipeline converts them to a compact JSON envelope:

```go
func getUser(c *credo.Context) error {
    user, err := svc.FindByID(c.Context(), c.Request().RouteParam("id"))
    if err != nil {
        // Wrap with HTTP status and a stable machine code
        return credo.NewHTTPError(404, "user_not_found").WithInternal(err)
    }
    return c.Response().JSON(200, user)
}
```

Use sentinel errors for common cases:

```go
return credo.ErrNotFound        // 404
return credo.ErrUnauthorized    // 401
return credo.ErrForbidden       // 403
return credo.ErrBadRequest      // 400
```

Every default error response carries `success:false` at the top level and a nested `error` object with a stable machine-readable `code` and a resolved `message`. Attach an exact i18n key with `WithMessageKey` or literal text with `WithMessage`, configure a scope-aware resolver, or let the bare code fall back to built-in/HTTP status text. `WithDetails` adds structured client-safe data. RFC 9457 is available as an opt-in renderer; see the [error-handling guide](error-handling.md).

Internal errors (5xx) are logged but never leaked to the client.

You can replace the error renderer to customize the body. It returns the shape while the framework owns status, Content-Type, and the write; nil keeps the default body:

```go
app.UseErrorRenderer(func(c *credo.Context, info *credo.ErrorInfo) any {
    // info.Err — original error (for Sentry, errors.As, custom headers)
    // info.Status / Code / MessageKey / Message / Details / Violations — normalized
    return myFormat(info)
})
```

Its success-side mirror is `UseSuccessRenderer` + `c.Render(status, data)` — the opt-in response-envelope pair; the error-handling guide's "Response Envelopes" section shows both together.

---

## Dependency Injection

Credo's DI is singleton-only with constructor injection. A service declares what it needs in its constructor:

```go
type UserService struct {
    repo *UserRepository
}

func NewUserService(repo *UserRepository) *UserService {
    return &UserService{repo: repo}
}

func (s *UserService) Create(ctx context.Context, in NewUser) error {
    // ...
    credo.Logger(ctx).Info("user created", "user_id", id)
    return nil
}
```

The constructor lists the service's dependencies and nothing else. A method logs through `credo.Logger(ctx)`: during a request its records carry the request's `request_id` and the attributes a middleware added. A service that measures a step takes OpenTelemetry's providers as ordinary constructor dependencies.

A Credo application is built in one order — `New`, the registrations, `Run` — with `Resolve` in between when routes need a service from the container:

```go
app, err := credo.New() // 1. configuration
if err != nil {
    log.Fatal(err)
}

// 2. Provide: constructors and values, in any order.
app.Provide(NewUserRepository)
app.Provide(NewUserService)

// 3. Feature mounts and satellite registrations.
app.UseHealth()

// 4. Resolve what the routes need, then register them. The first resolving
// call validates the graph and reports every missing dependency and cycle.
svc := app.MustResolve[*UserService]()
app.GET("/users/{id}", svc.GetUser)

// 5. Run starts what the App owns, serves, and drains on SIGINT/SIGTERM.
if err := app.Run(); err != nil {
    log.Fatal(err)
}
```

Bootstrap is sequential: every registration call comes from the goroutine that builds the App, before it runs, and none is safe for concurrent use. A bootstrap that follows this order meets no ordering panic:

1. configuration — `credo.New()`;
2. `Provide` and `ProvideValue`;
3. feature mounts and satellite registrations, in any order among themselves — `UseI18n`, `UseHealth`, workers, `Manage`;
4. `Resolve`, routes and anything built from a resolved value, a readiness check included;
5. `Run`.

The first resolving call ends registration: it freezes the container and validates the whole graph, then resolves. An application that resolves nothing before `Run`, such as [Hello, Credo](#hello-credo), is validated when `Run` prepares it. `app.Finalize()` is an optional early check that returns the whole report as an error, useful in tests or before serving.

A misused registration — a constructor of the wrong shape, a duplicate binding, a dependency registration after the first `Resolve` — panics at its line; a late registration's message names what finalized the container, where, and the calls that led there. Validation reports every missing dependency, each with its whole path, and every cycle at once: `MustResolve` panics with the report, and `Resolve` and `Finalize` return it.

### Modules

An application split into parts gives each part a `credo.Module` — its `Services`, then its `Handlers` — and passes every module to one `UseModules` call, which runs every module's `Services` before any module's `Handlers`. A module's handlers can then resolve a service any module provides, and the first `Resolve` comes after every registration:

```go
// users/module.go
type Module struct{}

func (Module) Services(app *credo.App) {
    app.Provide(NewUserRepository)
    app.Provide(NewUserService)
}

func (Module) Handlers(app *credo.App) {
    svc := app.MustResolve[*UserService]()
    app.GET("/users/{id}", svc.GetUser)
}
```

```go
// main.go
app, err := credo.New() // 1. configuration
if err != nil {
    log.Fatal(err)
}

app.UseHealth()
app.UseModules(users.Module{}, billing.Module{}) // 2–4, every module's services, then every module's handlers

if err := app.Run(); err != nil { // 5. Run
    log.Fatal(err)
}
```

Both methods are required, so a module with no routes leaves `Handlers` empty. `UseModules` is called once; a second call panics, naming the remedy of passing every module to one call.

See [Dependency Injection Guide](dependency-injection.md) for `Alias`, `BindMany`/`ResolveAll`, `ProvideValue`, modules, testing patterns — `testutil.WithModules` among them — and the full mental model.

---

## Health Checks

One call enables K8s-compatible liveness and readiness probes:

```go
app.UseHealth()
```

This registers `GET /health` (liveness) and `GET /ready` (readiness).

### Custom Checks

```go
app.UseHealth()

app.AddLivenessCheck("disk", func(ctx context.Context) error {
    // return non-nil to signal "down"
    return checkDiskSpace()
})

app.AddReadinessCheck("cache", func(ctx context.Context) error {
    return cache.Ping(ctx)
})
```

A check is a `func(context.Context) error`; a value with a `Check` method is passed as `client.Check`. Checks are collected whenever they are registered, so a module can add its check before the composition root calls `UseHealth`, or after. An App that has checks and never calls `UseHealth` still starts, and logs one warning that no endpoint runs them.

### Configuration

```go
app.UseHealth(credo.HealthConfig{
    LivenessPath:  "/livez",       // default: "/health"
    ReadinessPath: "/readyz",      // default: "/ready"
    CheckTimeout:  3 * time.Second, // default: 5s
})
```

`CheckTimeout` is enforced by the runner, not merely passed to the callback. Even a check that ignores `ctx.Done()` cannot hold the HTTP response past the deadline. Because Go cannot kill that callback, overlapping probes join the same in-flight execution until it actually exits; repeated Kubernetes probes therefore do not create an unbounded goroutine per check.

Register health routes on a specific group to apply shared middleware (e.g., IP restriction) and a path prefix:

```go
ops := app.Group("/-").Middleware(ipRestrict)
app.UseHealth(credo.HealthConfig{
    Group:         ops,
    LivenessPath:  "/healthz",  // becomes /-/healthz
    ReadinessPath: "/ready",    // becomes /-/ready
})
```

Turn an endpoint off, or both. The zero value mounts both, and each switch is a plain `bool`:

```go
app.UseHealth(credo.HealthConfig{
    DisableReadiness: true, // mount /health only
})

app.UseHealth(credo.HealthConfig{
    Disabled: !cfg.Probes, // a configuration key decides; the checks stay registered and are never run
})
```

### Database Integration

A bound `*sqldb.DB` is a component, so its binding alone wires it into the readiness endpoint. The start phase pings it in its `Start` — a failed ping fails the start — and builds its readiness probe once; `/ready` then reports it through its `Ready`, under its name, without resolving anything per request. Before the App has started there is no database entry:

```go
app.ProvideValue(db, credo.ComponentName("postgres")) // db is a *sqldb.DB; the default name is *sqldb.DB
```

The database appears in the `/ready` response:

```json
{
  "status": "up",
  "checks": {
    "postgres": {"status": "up", "latency": "1.234ms"}
  }
}
```

Every entry, a named check's included, carries its `latency`. Named checks and components run together in parallel, so readiness latency is close to the slowest check rather than the sum of all of them. A panic or a timeout becomes that entry's `down` result without aborting sibling checks. Causes are logged but masked from the response by default; set `HealthConfig.ExposeErrors` only for a network-restricted endpoint.

Every entry gates readiness by default: a `down` entry, or a name that a component and a named check share, returns 503. A dependency the instance can serve without is reported with `credo.OptionalReadiness()`, on its binding or on `AddReadinessCheck`: its failing entry shows `down`, and `/ready` answers 200 with the status `degraded` while every gating entry is up. The [deployment guide](deployment.md#shutdown-and-readiness) explains when to use it and `sqldb.WithOptionalStart()`, which lets the start succeed while the database is unreachable.

For multi-database wiring and transaction behavior, see the [Data Access Guide](data-access.md).

### Response Codes

- `200` with `{"status": "up"}` when all checks pass
- `200` with `{"status": "degraded"}` when every gating check passes and an optional one fails
- `503` with `{"status": "down"}` when a gating check fails

---

## Lifecycle Hooks and Components

An App starts and stops what it owns in one start phase and one drain. A value with a `Shutdown(ctx) error` method is a **component** (`credo.Component`): a DI singleton that has the method, or a value handed to `app.Manage`. The App shuts it down after the code that uses it, and starts it before serving when its binding's type also has `Start(ctx) error`. `OnStart` and `OnStop` hooks are anonymous components for leaf actions:

```go
func main() {
    app, _ := credo.New()

    app.OnStart(func(ctx context.Context) error {
        log.Println("server ready on", app.Addr())
        return nil
    })

    app.OnStop(func(ctx context.Context) error {
        log.Println("stopping...")
        return nil
    })

    // Run blocks until SIGINT/SIGTERM, then drains gracefully (default 30s;
    // pass credo.WithShutdownTimeout to New to change the deadline).
    if err := app.Run(); err != nil {
        log.Fatal(err)
    }
}
```

`Run` binds the port, then runs the start phase — internal tier first, then ingress; in each, the components with `Start` in dependency order, then the tier's `OnStart` hooks in registration order — and accepts requests only once it has completed. `app.Addr()` is available inside hooks — useful when using port 0. A hook's `ctx` ends when the hook returns, or earlier when a shutdown is requested during the start phase, so work that outlives the hook belongs to a component whose `Start` launches it and whose `Shutdown` stops it, or to a [worker](worker.md).

If a `Start` or a start hook fails, nothing further starts: every component that was built is stopped — except the one whose `Start` failed, which has released what it opened — the stop hooks run, and `Run` returns a `*credo.LifecycleError` naming what failed. The App ends stopped, so create a new App to retry. A signal during the start phase interrupts it the same way, and `Run` returns nil after a clean rollback; "server started" is logged only once the start phase has completed.

`OnStop` hooks run on every teardown — the drain, the rollback of a failed or interrupted start, and the teardown of an App that never ran — so a stop hook must tolerate a start that never reached its counterpart. A hook is a leaf action: a resource with its own teardown is a component, and process-level cleanup that must outlive every component, such as flushing a log sink, belongs after `Run` returns.

For full control over signal handling — a custom signal set, or coordinating shutdown across several servers — use `RunContext`, which installs **no** signal handler of its own. Cancel the context to trigger the same graceful drain with the deadline set by `WithShutdownTimeout`:

```go
func main() {
    app, _ := credo.New()

    // The caller owns signals here. RunContext drains when ctx is cancelled;
    // unlike Run it never installs its own handler.
    ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
    defer stop()

    if err := app.RunContext(ctx); err != nil {
        log.Fatal(err)
    }
}
```

For programmatic shutdown — a test, or an admin endpoint — call `app.Shutdown(ctx)` from another goroutine; it runs the same drain and honours the deadline on the `ctx` you pass.

Shutdown sequence:

1. Readiness flips to 503 (`/ready`) so load balancers stop routing — liveness (`/health`) stays up, since the process is alive and draining
2. The **ingress tier** — where work enters the process — stops concurrently with the drain of in-flight HTTP requests: ingress `OnStop` hooks in reverse registration order, then ingress components such as the WebSocket server and scheduled workers
3. An in-flight reload finishes
4. The **internal tier** stops: internal `OnStop` hooks in reverse registration order, then internal components in reverse dependency order — each consumer before the components it was built from

The steps share one deadline (`WithShutdownTimeout`, 30 seconds by default) and spend it in order, so a long HTTP drain leaves less time for the internal tier. A `Shutdown` or stop hook that has not returned at the deadline is abandoned: the components it depends on stay open, and the returned `*credo.LifecycleError` names it and every component it kept open. A request still running after three quarters of it has its context cancelled with the cause `credo.ErrShutdownDeadline`: return when `c.Context()` ends, and a response not yet written answers 503 `shutting_down`. At most one second later its connection is closed.

DI singletons that have `Shutdown` take part automatically. Prefer a component for anything with its own teardown, and an `OnStop` hook for a leaf action. See the [Dependency Injection guide](dependency-injection.md#shutdown-and-lifecycle) for components, tiers and the registration options, and the [Deployment guide](deployment.md#shutdown-and-readiness) for sizing the deadline.

If you need managed background tasks, register them through the App's worker registry — `app.Workers().Continuous(name, NewWorker)` or `app.Workers().Scheduled(name, expr, NewWorker)` with the worker's constructor, whose parameters the container supplies — instead of starting goroutines in `main()`. Each worker is a component: the App starts it in the start phase and, at shutdown, cancels its context and waits for its `Run` in its tier's turn — a scheduled worker with the HTTP drain, a continuous worker after it and before the components it uses. See the [Worker Guide](worker.md).

---

### Reloading at Runtime

A running service can pick up config changes without restarting. `app.Run()` maps `SIGHUP` (Unix) to `app.Reload(ctx)`; `RunContext` callers invoke `Reload` themselves, for example from an admin endpoint. A reload re-reads the config sources and replaces the value of every section you declared live, validating the new value before anything is published:

```go
type LimitsConfig struct {
    RPS   int
    Burst int
}

var LimitsSection = config.NewSection[LimitsConfig]("limits")

limits, err := LimitsSection.Live(rawCfg) // rawCfg: the *config.Config passed to credo.WithRawConfig
if err != nil {
    log.Fatal(err)
}
// Read the current value in each operation: limits.Load().RPS
limits.OnChange(func(ctx context.Context, prev, next LimitsConfig) error {
    limiter.SetLimit(next.RPS, next.Burst) // state derived from the section follows it here
    return nil
})
```

What is live: the sections declared live, through `Section.Live` or `app.Provide(section.Live)`, and the framework's own `log` section: `log.level` and `log.format` select the App's logger when you pass none, and a reload applies a change to both ([Configuration Guide](configuration.md#logging--log)). File-based TLS certificates rotate on their own when their files change, without a reload. What is not: server settings (`host`, `port`, timeouts, the TLS paths — `credo.New()` reads them once) and every section bound through `Decode`; `app.Reload` returns the keys that differ from the start outside a live section as `RestartRequired`, and logs them. The [Configuration Guide](configuration.md#reloading-configuration) has the full rules and the [Deployment Guide](deployment.md) shows the systemd and container wiring.

---

## Putting It Together

A minimal but realistic application:

```go
package main

import (
    "log"
    "net/http"

    "github.com/credo-go/credo"
    "github.com/credo-go/credo/middleware"
    "github.com/credo-go/credo/validation"
)

type CreateItemRequest struct {
    Name  string `json:"name"`
    Price int    `json:"price"`
}

func (r *CreateItemRequest) Validate() error {
    return validation.ValidateStruct(r,
        validation.Field(&r.Name, validation.Required[string](), validation.Length(1, 200)),
        validation.Field(&r.Price, validation.Min(0)),
    )
}

type ItemService struct{}

func NewItemService() *ItemService {
    return &ItemService{}
}

func (s *ItemService) Create(c *credo.Context) error {
    var req CreateItemRequest
    if err := c.Request().BindBody(&req); err != nil {
        return err
    }
    c.Logger().Info("item created", "name", req.Name)
    return c.Response().JSON(http.StatusCreated, req)
}

func (s *ItemService) List(c *credo.Context) error {
    return c.Response().JSON(http.StatusOK, []string{"item1", "item2"})
}

func main() {
    // 1. Configuration.
    app, err := credo.New()
    if err != nil {
        log.Fatal(err)
    }

    // 2. Provide.
    app.Provide(NewItemService)

    // 3. Feature mounts: health probes, request IDs and access logs.
    // Panic recovery is on by default.
    app.UseHealth()
    app.UseRequestID()
    app.UseAccessLog()

    // 4. Resolve, middleware and routes. The first Resolve validates the graph.
    svc := app.MustResolve[*ItemService]()
    app.PreRouting(
        middleware.CORS(),
        middleware.Secure(),
    )
    app.GET("/items", svc.List)
    app.POST("/items", svc.Create)

    // 5. Run blocks until SIGINT/SIGTERM, then drains gracefully.
    if err := app.Run(); err != nil {
        log.Fatal(err)
    }
}
```

---

## What's Next

- [Configuration Guide](configuration.md) — env files, typed config, env vars, runtime reload
- [Deployment Guide](deployment.md) — systemd, containers, signals, certificate rotation
- [Dependency Injection Guide](dependency-injection.md) — Alias, logging, testing
- [Data Access Guide](data-access.md) — a bound database, transactions, multi-DB
- [Routing Guide](routing.md) — host groups, rewrite middleware, internal forwarding
- [Worker Guide](worker.md) — continuous workers, schedules, shutdown, status snapshots
- [Localization Guide](localization.md) — locale detection, translation
- [Middleware Guide](middleware.md) — middleware tiers, framework features, custom middleware
- [Testing Guide](testing.md) — handlers through the App, the requests an endpoint's tests cover, configuration, logs, time, a database
- [Coding Agents](coding-agents.md) — instructions that send a coding agent to the documents of the version you build against
- [Validation Spec](../specs/validation.md) — rule catalog, custom rules
- [Router Spec](../specs/router.md) — regex constraints, named routes, URL generation
