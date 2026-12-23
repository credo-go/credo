# Credo

**An all-in-one Go web framework for modern, enterprise-grade applications.**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://go.dev) [![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE) [![Go Report Card](https://goreportcard.com/badge/github.com/credo-go/credo)](https://goreportcard.com/report/github.com/credo-go/credo) [![GoDoc](https://pkg.go.dev/badge/github.com/credo-go/credo)](https://pkg.go.dev/github.com/credo-go/credo)

> **Status: Beta** -- Core APIs are stable enough for real application development. Breaking changes may still happen before v1, but should be documented with migration notes. Feedback from active pilot projects continues to shape the framework.

## What Credo Optimizes For

- **All-in-one**: router, DI, config, validation, observability, data access -- one cohesive framework.
- **Enterprise defaults**: Clean Architecture is the recommended path (documented and supported by the DI design), but not enforced.
- **Errors are values**: handlers return `error`; centralized classification renders a small `success:false` JSON envelope, with RFC 9457 available as an opt-in renderer.
- **Typed config snapshot**: config is loaded once at startup and injected as typed structs via DI; a section declared live (`Section.Live`) follows a `SIGHUP`/`app.Reload`, which validates it before publishing and reports every other change as needing a restart; file-based TLS certificates rotate when their files change.
- **Integrated-first, explicit boundaries**: framework infrastructure is wired by convention; app deps and typed config stay visible and override-friendly.
- **stdlib boundary compatibility**: `*credo.App` is an `http.Handler`; stdlib middleware can be adapted.

## Why Credo Exists

Go teams often assemble production web applications from many excellent but separate libraries: routing, configuration, dependency injection, validation, observability, data access, workers, and middleware. Credo packages those concerns into one integrated framework so teams can spend less time maintaining glue code and more time building application logic.

The project is early but actively maintained, with a focus on clear APIs, documented architecture decisions, security-conscious upstream adaptation, and production-oriented defaults for modern Go services.

## Maturity by Area

Credo is **Beta** overall. Shipped packages are usable for real development; the table below is explicit about what has shipped and what is still on the roadmap. Planned areas exist only as roadmap entries in [TODO.md](TODO.md); the module contains no placeholder directories, so nothing is importable before real code lands. Every importable package repeats its label as a machine-readable `Maturity: <label>` line at the end of its package documentation (`go doc <pkg>`), and `maturity_test.go` checks that those lines agree with this table.

| Area | Status |
| --- | --- |
| Routing, Context, Handlers, Middleware | Beta |
| Rate limiting (`middleware/ratelimit`) | Beta |
| Dependency Injection (`Provide`/`Resolve`) | Beta |
| Configuration (`config`, typed snapshot) | Beta |
| Validation | Beta |
| Authentication (`auth`: API key / Basic; JWT in `auth/jwtauth`) | Beta |
| Internationalization (`i18n`) | Beta |
| Health checks | Beta |
| Background workers + cron (`app.Workers()`) | Beta |
| Data access — contracts (`store`) | Beta |
| Data access — Bun SQL wrapper + migrations (`store/sqldb`) | Beta |
| Data access — a test database that never commits (`store/sqldb/sqldbtest`) | Beta |
| Data access — PostgreSQL notification listener (`store/pglisten`) | Beta |
| Lookups and application cache (`cache`) | Beta |
| Cache — store conformance suite and fault store (`cache/cachetest`) | Beta |
| Pagination | Beta |
| Outbound HTTP client (`httpclient`) | Beta |
| Server WebSocket adapter (`websocket`) | Beta |
| Observability — structured logging (slog, `credo.Logger(ctx)`) | Beta |
| Observability — tracing with OpenTelemetry (`observability`) | Experimental |
| Observability — a span recorder for tests (`observability/observabilitytest`) | Experimental |
| Observability — metrics (Prometheus) | Planned |
| pubsub (incl. in-process events) · grpc · openapi · admin server · CLI | Planned |

## Installation

```bash
go get github.com/credo-go/credo@latest
```

> **Requires Go 1.27+.** Credo tracks the current Go release to build on the modern standard library (e.g. `os.Root`, structured `log/slog`) and language features — the 1.27 floor is driven by generic methods (`app.Resolve[T]`, `q.Page[T]`, `c.GetUser[T]`). It targets new and actively-maintained services rather than legacy codebases pinned to older toolchains — enterprise-grade in capability, modern in its baseline.

## Quick Start

```go
package main

import (
    "log"

    "github.com/credo-go/credo"
)

func main() {
    // Create the app (auto-loads config from files, .env, and env vars).
    app, err := credo.New()
    if err != nil {
        log.Fatal(err)
    }

    app.GET("/", func(c *credo.Context) error {
        return c.Response().JSON(200, map[string]string{"message": "Hello, Credo!"})
    })

    // RFC 10008 QUERY carries a structured, safe/idempotent query in the body.
    // Clients must label it with Content-Type (for example application/json).
    app.QUERY("/search", func(c *credo.Context) error {
        var query struct {
            Term string `json:"term"`
        }
        if err := c.Request().BindBody(&query); err != nil {
            return err
        }
        return c.Response().JSON(200, query)
    })

    // Panic recovery is on by default. Request IDs and access logging are
    // explicit features: app.UseRequestID() and app.UseAccessLog(cfg...),
    // where AccessLogConfig carries the Skipper, MinLevel, ResultFilter and
    // Attrs; app.AddObserver adds an observer of the final response.
    // Silence a route/group with the MetaAccessLog route meta; health probes
    // are silent by default.

    // Server settings come from framework-internal server config.
    // Example: set `CREDO_SERVER__PORT=8080`.
    //
    // Run blocks until SIGINT/SIGTERM, then drains in-flight requests
    // gracefully. For caller-driven cancellation (tests, custom signals),
    // use app.RunContext(ctx) instead.
    //
    // For HTTPS, configure TLS at construction — credo.WithTLSFiles(cert, key)
    // or credo.WithTLSConfig(cfg) (or the server.tls.* config keys) — and Run
    // serves TLS automatically; there is no separate RunTLS. Add
    // credo.WithHTTPRedirect(":80") to redirect plaintext HTTP to HTTPS.
    if err := app.Run(); err != nil {
        log.Fatal(err)
    }
}
```

For explicit config control, load it first with `config.Load(...)` and pass it to `credo.New(credo.WithRawConfig(raw))`; this bypasses the default auto-load.

Copyable YAML/JSON configuration and English/Turkish locale catalogs live in [`examples/references`](examples/references/README.md). Runnable applications remain separate under `examples/hello` and `examples/saas`.

## Config: Typed Sections

Credo reads configuration as a typed snapshot taken at start, not as a runtime service. A section is named once, by a descriptor that carries its key and its type; every read of the section takes the descriptor, so the string key never appears in business code.

```go
type OrderConfig struct {
    MaxItems int
    Currency string
}

// The key is spelled once, here.
var OrderSection = config.NewSection[OrderConfig]("orders")

app.Provide(OrderSection.Decode) // decoded and validated when first resolved
app.Provide(NewOrderService)     // receives OrderConfig as a constructor parameter
```

A missing section or a failed `Validate()` is a constructor error at `Resolve` or at start that names the key. Field names map to snake_case config keys automatically (`MaxItems` → `max_items`), so struct tags are optional — add a `credo:"..."` tag only when the key differs from the field's snake_case name. A section that only one constructor reads, such as a database's, is decoded in that constructor and not bound, and `OrderSection.Live` gives a section that `app.Reload` updates while the App runs. The [configuration guide](docs/guides/configuration.md) covers both.

## Dependency Injection

Credo uses generics-based DI. A constructor lists its business dependencies (typed config included) and nothing else; a method logs through `credo.Logger(ctx)`, whose records carry the request's `request_id` and the attributes a middleware added. Single-interface wiring uses `Alias[I, T]`, and ordered interface collections use `BindMany[I, T]` + `ResolveAll[I]` or `[]I` constructor injection.

```go
func NewOrderService(cfg OrderConfig, repo OrderRepo) *OrderService {
    return &OrderService{cfg: cfg, repo: repo}
}

func (s *OrderService) Create(ctx context.Context, in NewOrder) error {
    // ...
    credo.Logger(ctx).Info("order created", "order_id", id)
    return nil
}
```

Bootstrap is sequential and follows one order — configuration, `Provide`, feature mounts and satellite registrations, `Resolve` and routes, `Run`. The first `Resolve` finalizes the container: it validates the whole graph before any constructor runs, and a registration after it panics naming that call and its line:

```go
app, err := credo.New() // 1. configuration
if err != nil {
    log.Fatal(err)
}

app.Provide(OrderSection.Decode)              // 2. Provide
app.ProvideValue(db)                          //    db is a *sqldb.DB: pinged at start,
                                              //    reported by /ready, shut down after its consumers
app.Provide(NewPgOrderRepo)
app.Alias[OrderRepo, *PgOrderRepo]()
app.Provide(NewOrderService)
app.Provide(NewOrderController)

app.UseHealth()                               // 3. feature mounts and satellites
app.Workers().Continuous("outbox-relay", NewOutboxRelay) // built in the start phase, after its dependencies

orders := app.MustResolve[*OrderController]() // 4. resolve and route; the first call validates
app.GET("/orders/{id}", orders.Show)          //    the graph, every missing dependency and cycle

if err := app.Run(); err != nil {             // 5. start, serve, drain
    log.Fatal(err)
}
```

| API | Purpose |
| --- | --- |
| `Provide`, `ProvideValue[T]` | Register a constructor, bound as the type it returns, or a built value; misuse panics at the call |
| `Alias[I, T]`, `BindMany[I, T]` | Resolve an interface as `T`'s singleton; build an ordered `[]I` collection |
| `Has[T]` | Ask whether `T` is registered, without constructing it |
| `Finalize` | Optional early check: freeze registrations and return every missing dependency (with its path) and cycle as one error |
| `Resolve[T]`, `ResolveAll[I]` (`MustResolve`, `MustResolveAll`) | Retrieve singletons; the first call finalizes the container, and its error is the graph's report when validation fails |
| `credo.Component`, `credo.Starter`, `credo.Readier` | A value with `Shutdown` is a component the App stops after its consumers; `Start` and `Ready` on its binding's type are called in the start phase and by `/ready` |
| `app.Manage(v)` | A component that is not a binding, such as a WebSocket server or a mounted child App |
| `app.Workers()` | The App's worker registry: `Continuous` and `Scheduled` take a worker, a run function whose parameters the container supplies, or a constructor |
| `credo.Logger(ctx)` | The logger for a context: the one a request or a call the App makes on a component carries (`component=<name>`), else the App's; a record written with the context carries its `request_id` and log attributes |
| `app.OnStart`, `app.OnStop` | Leaf start and stop actions, run in their tier |
| `app.Start(ctx)`, `testutil.Start(t, app)` | Run the start phase without a listener, for an external `http.Server` or a test |

A value the App should start or ask for readiness is provided as its concrete type, with `Alias` for the interface the application uses; a binding whose type hides them is refused. The [dependency-injection guide](docs/guides/dependency-injection.md) describes the registration options: the drain tier, a caller-owned value, a `Close`-based teardown, replacing an earlier binding.

## Documentation

- User guide: `docs/guides/getting-started.md`
- User guide: `docs/guides/routing.md`
- User guide: `docs/guides/middleware.md`
- User guide: `docs/guides/error-handling.md`
- User guide: `docs/guides/proxy-trust.md`
- User guide: `docs/guides/dependency-injection.md`
- User guide: `docs/guides/data-access.md`
- User guide: `docs/guides/caching.md`
- User guide: `docs/guides/configuration.md`
- User guide: `docs/guides/deployment.md`
- User guide: `docs/guides/localization.md`
- User guide: `docs/guides/static-files.md`
- User guide: `docs/guides/worker.md`
- User guide: `docs/guides/websocket.md`
- User guide: `docs/guides/observability.md`
- User guide: `docs/guides/testing.md`
- User guide: `docs/guides/coding-agents.md`
- Migration guide: `docs/guides/pre-v1-migration.md`
- Changelog: [`CHANGELOG.md`](CHANGELOG.md)
- Architecture decisions: [`docs/adr/`](docs/adr/README.md)
- Detailed specs: [`docs/specs/`](docs/specs/README.md)
- Security model: [`docs/security-model.md`](docs/security-model.md)

## Repository Layout (High Level)

- Root package (`github.com/credo-go/credo`): `App`, `Context`, routing, handler/middleware types
- `config/`: config loading; `config.Load` returns `*config.Config` (satisfies `credo.RawConfig`), and a `config.Section[T]` descriptor decodes a typed section
- `middleware/`, `validation/`, `auth/`, `store/`, ...: feature packages
- `internal/`: private implementations (router radix tree, DI internals, etc.)
- `docs/`: ADRs (`docs/adr/`) and detailed specs (`docs/specs/`)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines on how to contribute.

## Security

See [SECURITY.md](SECURITY.md) for vulnerability reporting instructions, and [SECURITY-UPSTREAMS.md](SECURITY-UPSTREAMS.md) for how Credo tracks the upstream projects its adapted code derives from. Reports are triaged by severity on a best-effort basis — there is no fixed response-time guarantee.

## License

MIT -- see [LICENSE](LICENSE) for details.
