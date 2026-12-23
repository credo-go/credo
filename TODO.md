# TODO — Credo Framework Task Tracker

> This file tracks current progress across sessions. Tasks are marked `[ ]` → `[x]` upon completion. These tasks will be converted to GitHub issues when ready.

**Current phase**: Phase 3 — Enterprise Features **Project status**: Beta -- Core APIs are stable enough for real application development. Breaking changes may still happen before v1.

---

## Cache and Lookups

`cache.Lookup[T]` holds a small data set in memory and refreshes it, `cache.Cache[T]` is an application cache with a TTL and a loading read, and a `LISTEN` listener tells every replica when to reload. The decision is recorded in [ADR-025](docs/adr/025-cache-and-lookups.md), [ADR-015](docs/adr/015-data-access.md#context-based-tx) and [ADR-002](docs/adr/002-code-acquisition-strategy.md#what-lives-in-the-root-package); what is deferred is listed in [ADR-025](docs/adr/025-cache-and-lookups.md#deferred).

- [x] Part A: probes and the decision record — the test database's turn, the transaction mark, two reads of one row on PostgreSQL and MySQL (2026-12-22)
- [x] Part B: a query outside a transaction takes its turn on a test database; `store.InTransaction` (2026-12-22)
- [x] Part C: `cache.Lookup[T]` (2026-12-22)
- [x] Part D: `cache.Store`, the in-memory store, `cache.Cache[T]` and `cache/cachetest` (2026-12-22)
- [x] Part E1: room for a third module in CI and the release workflow (2026-12-22)
- [x] Part E: `store/pglisten`, the PostgreSQL notification listener (2026-12-22)

## Context Log Enrichment

Log enrichment travels in the `context.Context` and `credo.Infra` is removed: the App's log handler adds what a record's context carries, and `credo.Logger(ctx)` returns the logger for a context. The decision is recorded in [ADR-004](docs/adr/004-dependency-injection-and-infra.md#no-infrastructure-carrier), [ADR-008](docs/adr/008-context-design.md#logger) and [ADR-014](docs/adr/014-observability.md#the-telemetry-seams-v1-freezes).

- [x] Part A: the spike and the decision record — the join, the accessor and its binding, where a request finds its App, the component's logger, and the measurements (2026-12-16)
- [x] Part B: context accessors — `Key[T].From`, `Key[T].With` and `credo.RequestID(ctx)` (2026-12-16)
- [x] Part C: the join in the App's handler with `ContextWithLogAttrs`; `credo.Logger(ctx)` and `ContextWithLogger`; the framework's own records; lifecycle calls, workers, reload callbacks and health checks; `Infra`, `NewInfra`, `InfraFrom` and `HasRequestLogger` removed; `sqldb` and `websocket`; guides and records (2026-12-18)
- [ ] An attribute or a logger that a scope's context carries stays on the request's records after the scope when `c.AddLogAttrs` or `c.SetLogger` was called inside it, since the node pushed links to the scope's; decide whether the request's own nodes skip a scope's — [Context spec](docs/specs/context.md#log-enrichment)
- [ ] A logger a component keeps from `credo.Logger(ctx)` in its `Start` stays bound to that call's context, which a record it later writes without a context is written with; settle it with the root-span seam of the observability module — [ADR-014](docs/adr/014-observability.md#the-telemetry-seams-v1-freezes)
- [ ] A mounted child App that installs `UseRequestID` issues its own ID and writes it over its parent's on the shared response header, so the client's ID and the parent's access record differ; decide whether the child adopts the ID its context carries — [HTTP features spec](docs/specs/http-features.md)

## Pre-v1 Fixes

Defects found in the code before v1 freezes it, each confirmed by a probe through the real pipeline (2026-12-05). The delivery plan was folded into [ADR-004](docs/adr/004-dependency-injection-and-infra.md), [ADR-007](docs/adr/007-router-and-routing.md), [ADR-008](docs/adr/008-context-design.md), [ADR-009](docs/adr/009-handler-and-error-handling.md), [ADR-010](docs/adr/010-middleware-architecture.md), [ADR-020](docs/adr/020-reload-and-partial-config-reload.md), [ADR-023](docs/adr/023-worker-system.md) and [ADR-024](docs/adr/024-lifecycle-components.md), their specs and the [migration guide](docs/guides/pre-v1-migration.md), and deleted; on `main` under `[Unreleased]`.

- [x] Part A: severe — a shutdown during a failing start ends the App stopped; a parameter's tail byte is part of its node; the outermost status carrier classifies an error
- [x] Part B: wrong results — framework records carry the context head; `HTTPError` matches its sentinel; a query read after `Rewrite` is the rewritten one; `Timeout` answers for its own deadline; a late teardown is reported; a worker value with `Start` or `Ready` is refused; a bound live section is built at start
- [x] Part C: narrow triggers, copies and records — a panicking framework start step fails the start; the container refuses unusable nil values and calls a variadic constructor; `deflate` is zlib; the health endpoints are raw; no request copy without a moved head; the `Request` embed, the serial internal teardown and an auth `ErrorHandler` example recorded
- [ ] One kind field for a DI unit: `internal/di` marks a unit's origin with five fields, of which seven combinations are legal; one enum would make the others impossible and changes no behavior — a refactor for the next change of `internal/di`
- [ ] An accessor for the lifecycle manager's starting run, whose fields other files read under the lock each needs — a readability change

## Pre-v1 Corrections

The delivery plan for this work was folded into [ADR-003](docs/adr/003-application-architecture.md), [ADR-004](docs/adr/004-dependency-injection-and-infra.md), [ADR-007](docs/adr/007-router-and-routing.md), [ADR-008](docs/adr/008-context-design.md), [ADR-009](docs/adr/009-handler-and-error-handling.md), [ADR-010](docs/adr/010-middleware-architecture.md), [ADR-011](docs/adr/011-validation-strategy.md), [ADR-012](docs/adr/012-authentication-and-authorization.md), [ADR-013](docs/adr/013-internationalization.md), [ADR-015](docs/adr/015-data-access.md), [ADR-016](docs/adr/016-health-checks.md), [ADR-022](docs/adr/022-bootstrap-and-di-ownership.md), [ADR-023](docs/adr/023-worker-system.md) and [ADR-024](docs/adr/024-lifecycle-components.md), their specs, the [testing](docs/guides/testing.md) and [coding-agents](docs/guides/coding-agents.md) guides, the design inputs and design questions of this file and the [migration guide](docs/guides/pre-v1-migration.md) and deleted on 2026-12-04; on `main` under `[Unreleased]`. These boxes are the only progress tracker.

- [x] Part A: additions, fixes and records that break nothing — `Request.QueryValues`; `validation.SliceLength` and `MapLength`; `sqldb.DB.Ready` pings directly; `examples/saas` on typed sections and modules; a refused preflight names `app.PreRouting`; a dropped `RenderMeta` is reported; decisions, design inputs and open design questions recorded; a testing guide; a test that every route declares who may call it; instructions for an application's coding agent (2026-12-03)
- [x] Part B: breaking changes — `Page[T]` has a JSON shape; the default page size is 20 and the maximum 100; a worker constructor that returns a bound type fails `Finalize`; `MetaAccept` becomes `MetaContentType`; `credo.URLParam` removed; an `ApplyFilter` callback is one group and no proxy has `WhereOr` (2026-12-04)
- [x] Part C: resource ownership without views — a holder depends on its owner; an owner built after a holder exists is refused; a holder a constructor builds is built from its owner; `credo.View()` removed; a start plan that cannot place a unit fails the start; the documents restated (2026-12-04)

## Pre-v1 Surface Corrections

The delivery plan for this work was folded into [ADR-004](docs/adr/004-dependency-injection-and-infra.md), [ADR-005](docs/adr/005-configuration-architecture.md), [ADR-007](docs/adr/007-router-and-routing.md), [ADR-008](docs/adr/008-context-design.md), [ADR-009](docs/adr/009-handler-and-error-handling.md), [ADR-010](docs/adr/010-middleware-architecture.md), [ADR-011](docs/adr/011-validation-strategy.md), [ADR-012](docs/adr/012-authentication-and-authorization.md), [ADR-013](docs/adr/013-internationalization.md), [ADR-014](docs/adr/014-observability.md), [ADR-015](docs/adr/015-data-access.md), [ADR-016](docs/adr/016-health-checks.md), [ADR-017](docs/adr/017-static-file-serving.md), [ADR-022](docs/adr/022-bootstrap-and-di-ownership.md), [ADR-023](docs/adr/023-worker-system.md) and [ADR-024](docs/adr/024-lifecycle-components.md), their specs, [CONTRIBUTING](CONTRIBUTING.md#removing-an-api) and the [migration guide](docs/guides/pre-v1-migration.md) and deleted on 2026-11-12; on `main` under `[Unreleased]`. These boxes are the only progress tracker.

- [x] Part A: fixes and tests — a disabled health endpoint accepts checks; the middleware guide's example sends `nosniff`; stale godoc; a request with another method to a static prefix is a 405; the verb convention names noun registrations; `TODO.md` reflects what shipped (2026-11-10)
- [x] Part B: additions — `T` and `TPlural` warn in debug mode on a missing key; `New` records what the automatic load read; the framework `log` section; XML binding's written contract (2026-11-11)
- [x] Part C: the root package — `*Route` the registration handle and `RouteInfo` the one read view; `BuildURL` returns a network-path reference; health checks in any order, as functions, with plain bools; `credo.State`; `ConfigExists` takes a section; `credo.PanicError`; `T` takes a `MessageKey`; `HTTPError` without JSON tags (2026-11-11)
- [x] Part D: packages — a zero config field selects its default and the `Default*Config` functions are deleted; `validation.Violation`; `auth.Middleware(a, cfg...)` with a context-first `ErrorHandler`; `store` uses `fault.Kind` (2026-11-10)
- [x] Part E: resource ownership — one registration owns a resource; debug mode names a binding whose `Close` the App leaves open (2026-11-11)
- [x] The removal rule in [CONTRIBUTING](CONTRIBUTING.md#removing-an-api); why `Infra`, one registration option type, `WithRedirectTrailingSlash(bool)` and static serving in the root stay, in ADR-004, ADR-007 and ADR-017; a second call of a `Use*` feature names the remedy (2026-11-12)

## Pre-v1 Reshaping

The delivery plan for this work was folded into [ADR-003](docs/adr/003-application-architecture.md), [ADR-005](docs/adr/005-configuration-architecture.md), [ADR-006](docs/adr/006-application-lifecycle.md), [ADR-007](docs/adr/007-router-and-routing.md), [ADR-008](docs/adr/008-context-design.md), [ADR-009](docs/adr/009-handler-and-error-handling.md), [ADR-010](docs/adr/010-middleware-architecture.md), [ADR-011](docs/adr/011-validation-strategy.md), [ADR-012](docs/adr/012-authentication-and-authorization.md), [ADR-014](docs/adr/014-observability.md), [ADR-015](docs/adr/015-data-access.md), [ADR-018](docs/adr/018-host-routing-and-rewrite.md), [ADR-019](docs/adr/019-websocket-integration-and-drain.md) and [ADR-020](docs/adr/020-reload-and-partial-config-reload.md), their specs and the [migration guide](docs/guides/pre-v1-migration.md) and deleted on 2026-11-09; shipped in v0.26.0. These boxes are the only progress tracker.

- [x] R1: promotion and the decisions that change no code — the decisions written into the ADRs and specs, each marked pending until its work item ships; the path as received (ADR-007, pinned by tests), no stdlib path values (ADR-008), `Validate` takes no context (ADR-011), the App stays the one facade (ADR-003) (2026-11-09)
- [x] R2: one error channel; keys, messages and fault codes — `HTTPStatus() int` and `store`'s bridge deleted, `credo.MessageKey` a named type, `WithMessage` literal, client input in `Details`, `Code*` constants, the fault kind as the default code, `fault.Error`, `testutil.CheckMessageKeys` (2026-11-09)
- [x] R3: strict configuration decoding by default — `config.WithWeakDecoding()` the opt-in; `WithStrictDecoding` deleted (2026-11-09)
- [x] R4: typed keys over one context head — `credo.NewKey[T]`, typed route meta and `GetMeta`, `Request.Std()`, `Context.Within` (2026-11-09)
- [x] R5: typed configuration sections — `config.Section[T]` with `Decode`, `GetConfig` takes the descriptor; `Config.Get` and `MustGet` deleted (2026-11-09)
- [x] R6: validation names fields by their source and validates slices and nested values (2026-11-09)
- [x] R7: `Rewrite` matches the wire form (2026-11-09)
- [x] R8: application modules — `Module`, `app.UseModules`, `testutil.WithModules` (2026-11-09)
- [x] R9: `sqldb` without Bun's private fields — `ApplyFilter`, `PageWithCount`, `ErrUnsupportedCountQuery`; the private-field layer deleted (2026-11-09)
- [x] R10: the Context is not pooled — the measurement recorded in ADR-008 (2026-11-09)
- [x] R11: JWT in `auth/jwtauth` (2026-11-09)
- [x] R12: observers of the final response — `app.AddObserver`, `Exchange`; the access log an observer, `AccessLogEntry` deleted (2026-11-09)
- [x] R13: a routed middleware tier — `app.Middleware`, a mount is a route, `GlobalMiddleware` becomes `PreRouting`, `ContractGuard` fails closed (2026-11-09)
- [x] R14: normative specs and the last prunings — the frozen specs split into contract and current behaviour, a normative-sections header on every other spec, the frozen specs' examples as `Example*` tests; the root and store prunings (2026-11-09)
- [x] R15: live configuration sections; certificates rotate on change — `Section.Live`, `config.Live[T]`; `OnConfigChange`, `OnReload` and staging deleted (2026-11-09)

## Bootstrap Simplification

The delivery plan for this work was folded into [ADR-002](docs/adr/002-code-acquisition-strategy.md), [ADR-004](docs/adr/004-dependency-injection-and-infra.md), [ADR-010](docs/adr/010-middleware-architecture.md), [ADR-011](docs/adr/011-validation-strategy.md), [ADR-015](docs/adr/015-data-access.md), [ADR-016](docs/adr/016-health-checks.md), [ADR-019](docs/adr/019-websocket-integration-and-drain.md), [ADR-022](docs/adr/022-bootstrap-and-di-ownership.md), [ADR-023](docs/adr/023-worker-system.md) and [ADR-024](docs/adr/024-lifecycle-components.md), their specs and the [migration guide](docs/guides/pre-v1-migration.md) and deleted on 2026-11-09; shipped in v0.25.0. These boxes are the only progress tracker.

- [x] W1: promotion and the decisions that change no code — the decisions written into the ADRs and specs, each marked pending until its work item ships; the root package's module allowlist and the rule that places a package (ADR-002); no automatic bindings and DI in the core (ADR-004) (2026-11-09)
- [x] W2: the logger of a framework module — `credo.InfraFrom(ctx)`, `websocket.New(cfg...)` with `Config.Logger`, the `component` and `module` log keys (2026-11-09)
- [x] W3: a store is an ordinary component — `*sqldb.DB` gains `Start` and `Ready`, `credo.OptionalReadiness()`, `sqldb.WithOptionalStart()`, `latency` on every readiness entry; `store.Register` and `store.Lifecycle` deleted (2026-11-09)
- [x] W4: workers in the root package — `app.Workers()`, the engine in `internal/worker`; the `worker` package and `internal/kernel` deleted (2026-11-09)
- [x] W5: worker constructors; built values claim nothing — the value, run-function and constructor forms, the holder of record, one tier per resource (2026-11-09)
- [x] W6: the first `Resolve` finalizes — and a late registration's panic names what finalized the container, where, and the calls that led there (2026-11-09)
- [x] W7: a type declares its ingress tier — `credo.IngressComponent`, implemented by `websocket.Server` (2026-11-09)
- [x] W8: rate limiting: not a component, in its own package — `ratelimit.Middleware(cfg...)` in `middleware/ratelimit`; `NewRateLimiter` deleted (2026-11-09)
- [x] W9: examples, guides and the release (2026-11-09)
- [x] W10: nested validation fixes — a nil nested pointer is valid; a pointer-receiver `Validate` runs on the field (2026-11-09)
- [x] W11: `Provide` binds what its constructor returns — a hidden capability is refused, an alias is a binding, `Finalize` drops what an override leaves unreached (2026-11-09)
- [x] W12: `credo.ComponentName` and `credo.CloseOnShutdown` replace `credo.Named` and `credo.Closer` (2026-11-09)
- [x] Checkpoint, once W5 has landed: judge splitting `internal/di` into DI and lifecycle, and dividing `App`'s implementation into internal parts; record the outcome in ADR-004 and here (a split ships in a later release) — `internal/di` stays one package; `App`'s division is tracked under Architecture Governance ([ADR-004](docs/adr/004-dependency-injection-and-infra.md#di-and-lifecycle-stay-one-package)) (2026-11-09)

## Components, Kernel Registries and Sequential Bootstrap

The delivery plan for this work was folded into [ADR-024](docs/adr/024-lifecycle-components.md), [ADR-022](docs/adr/022-bootstrap-and-di-ownership.md), [ADR-004](docs/adr/004-dependency-injection-and-infra.md), [ADR-006](docs/adr/006-application-lifecycle.md), [ADR-015](docs/adr/015-data-access.md), [ADR-016](docs/adr/016-health-checks.md), [ADR-019](docs/adr/019-websocket-integration-and-drain.md), [ADR-013](docs/adr/013-internationalization.md), [ADR-023](docs/adr/023-worker-system.md), [ADR-011](docs/adr/011-validation-strategy.md), [ADR-009](docs/adr/009-handler-and-error-handling.md) and [ADR-007](docs/adr/007-router-and-routing.md), the [lifecycle](docs/specs/lifecycle.md), [container](docs/specs/container.md), [store](docs/specs/store.md), [WebSocket](docs/specs/websocket.md), [i18n](docs/specs/i18n.md), [worker](docs/specs/worker.md), [validation](docs/specs/validation.md) and [router](docs/specs/router.md) specs and the [migration guide](docs/guides/pre-v1-migration.md) and deleted on 2026-10-08; shipped in v0.24.0. These boxes are the only progress tracker.

- [x] The header-limit test ignores network addresses and timestamps when it asserts that a 431 is never logged (2026-10-07)
- [x] Promote the decisions into the ADRs and specs; the release cadence; three rejections that no tracked document recorded (2026-10-07)
- [x] Sequential bootstrap and the three error phases — registration panics on misuse, `Finalize` returns what only the whole graph reveals, `Start` returns I/O errors; the concurrent-registration machinery deleted (2026-10-08)
- [x] Lifecycle components (`Component`, `Starter`, two tiers, `App.Start`, `Manage`, `OnStart`/`OnStop`, one teardown per resource) and the registration options `Ingress`, `Borrowed`, `Closer` and `Override` (2026-10-08)
- [x] Stores, health, WebSocket and i18n on the kernel (`store.Register[R]`, `/ready` without per-request resolution, `websocket.New`, `UseI18n` without an error) (2026-10-08)
- [x] Workers as components (`Supervisor`, `Continuous`/`Scheduled` and their provided forms, per-kind configuration) (2026-10-08)
- [x] The DI surface — seven methods (`Provide`, `ProvideValue`, `Alias`, `BindMany`, `Has`, `Resolve`, `ResolveAll`) and `Finalize`, plus the resolve twins `MustResolve`/`MustResolveAll`; protected bindings (`ProvideProtectedValue`, `ProtectBinding`), `AdoptValue`, `CanProvideValue`, `Replace`/`MustReplace` and the `Must*` registration twins deleted (2026-10-08)
- [x] A rule error that is not a `*Violation` is internal; an explicit status wins over a wrapped validation error; `validation.NewViolation` builds the client-visible one (2026-10-08)
- [x] `StatusHandler` panics for any code but 404 and 405 (2026-10-08)
- [x] Examples, guides and the release

## Restart Backoff and Startup Features

Shipped in v0.21.0. The delivery plan for this work was folded into [ADR-023](docs/adr/023-worker-system.md#restart-backoff), [ADR-010](docs/adr/010-middleware-architecture.md#startup-visibility-of-effective-features), the [worker spec](docs/specs/worker.md#restart-backoff), the [HTTP features spec](docs/specs/http-features.md#startup-visibility), the [static spec](docs/specs/static.md) and the [migration guide](docs/guides/pre-v1-migration.md#workers) and deleted on 2026-09-20; nothing scheduled remains.

- [x] Promote the accepted decisions to ADR-023, ADR-010 and the worker, HTTP-features and lifecycle specs; route-parameter/file-path and cron time-zone documentation (2026-09-19)
- [x] Static serving decodes the route-captured path only once: files whose names contain `%` escapes are served again, and the static-files guide's table holds (2026-09-19)
- [x] Startup `features` attribute on the managed start line (additive) (2026-09-19)
- [x] Continuous-worker restart backoff (behavior change): `WithMaxRestartDelay`, `DefaultMaxRestartDelay`, `worker.max_restart_delay`, `Config.MaxRestartDelay`, `next_restart_in` (2026-09-20)

## Pre-v1 Contract Migration

The delivery plan for this work was folded into [ADR-022](docs/adr/022-bootstrap-and-di-ownership.md), the [router spec](docs/specs/router.md), the [HTTP features spec](docs/specs/http-features.md) and the [migration guide](docs/guides/pre-v1-migration.md) and deleted on 2026-09-06; nothing scheduled remains. These boxes are the sole progress tracker.

- [x] Promote accepted DI/router/HTTP contracts to ADR/spec, README and example migration notes (2026-09-05)
- [x] Close G1/G2 (2026-09-05): AdoptValue (removed in v0.24.0), Registry-constructor rejection, ErrDIClosed/DIShutdownError/PanicError and fixed five-second late cleanup
- [x] P1–P3 DI minor (2026-09-05): shared preparation/shutdown gate, integration migration, phase/ownership APIs, factory removal, canonical dependency scheduler, terminal completion and immutable teardown report
- [x] P4 router minor (2026-09-05): endpoint-owned path parameter names; strict duplicate/structural conflicts retained
- [x] Close G4a–G4c (2026-09-05): WithRecoverConfig, inactive-i18n registration, lazy Detect(\*Context), pre-Global decompression, final access measurements and callback failure policy
- [x] P8 HTTP minor (2026-09-05): optional Use features, default recovery, single renderers, executor, cleanup and example/test migration
- [x] Close G3 (2026-09-05): decoded-value regex, one-time capture decoding, segment escaping and invalid-input outcomes
- [x] P5 wire minor (2026-09-05): one-time capture decoding on the wire-form path, decoded-value constraints, single-segment parameters, validated and escaped generation, 400 `invalid_path_encoding`
- [x] Performance A1–A3 (2026-09-05): precomputed error JSON options, canonical locale table, early access-log level check; benchstat evidence in the PR and CHANGELOG, rule in [CONTRIBUTING](CONTRIBUTING.md#performance-changes)
- [x] Performance B (2026-09-06): `Response.ReadFrom` with writer delegation and a pooled fallback, verified on live HTTP/1.1, TLS and HTTP/2 with and without compression
- [ ] Performance backlog (only with a new measurement): dedicated request-ID field on `Context` instead of the context store (16 B / 1 alloc, costs a key compare on every `Set`/`Get`); PGO stays an application `main` concern — the framework ships no profile and never derives one from the wire microbenchmarks

## Phase 1 — Foundation

### 1.1 Project Skeleton

- [x] Directory structure (28 packages)
- [x] go.mod (`github.com/credo-go/credo`, Go 1.27)
- [x] README.md, LICENSE, CONTRIBUTING.md, SECURITY.md
- [x] .gitignore, .golangci.yml, Makefile
- [x] .github/ templates (PR, issues, CI workflow)
- [x] NOTICES file (third-party attribution)
- [x] Code Adaptation Strategy documented

### 1.2 Radix Tree Router (`internal/radix/` + root package)

> Note: `router/` package was merged into root package on 2026-02-28. Files now live in root: `mux.go`, `routectx.go`, `route.go`, `group.go`. **Source**: Chi `tree.go` (MIT, primary) + httprouter (BSD-3, reference) + Goyave (MIT) **Spec**: [`docs/specs/router.md`](docs/specs/router.md) **ADRs**: [`docs/adr/007-router-and-routing.md`](docs/adr/007-router-and-routing.md)

- [x] Adapt Chi `tree.go` → `internal/radix/` (split into method.go, context.go, pattern.go, sort.go, tree.go)
- [x] Add copyright headers (Chi primary, httprouter reference), update package name to `radix`
- [x] Adapt: `{param}` syntax, `{id:[0-9]+}` regex, `{path...}` catch-all
- [x] Copy Chi `mux.go`, `chi.go` → root package (originally `router/`, merged 2026-02-28)
- [x] Adapt: route groups, sub-router mounting
- [x] Implement `http.Handler` interface on `App`
- [x] **Fluent Route API** (Goyave): HTTP method registrations return `*Route` for chaining
- [x] **Route Meta system** (Goyave): `SetMeta(key, val)` / `LookupMeta(key)` with parent chain inheritance (typed keys and `GetMeta(key)` since v0.26.0, R4)
- [x] **Named Routes** (Goyave): `route.Name("x")` + strict `BuildURI(params...)` / `BuildURL(params...)` on the route's `RouteInfo`
- [x] **StatusHandler** (Goyave): App-level handlers for the router's own 404 and 405 (no other code is consulted)
- [x] **3-tier middleware** (Goyave): Global / Group / Route levels
- [x] **HEAD auto-handling**: GET routes automatically respond to HEAD (body discarded)
- [x] **Trailing slash redirect**: Auto 301/308 redirect when trailing-slash variant matches
- [x] **HTTP QUERY (RFC 10008)**: explicit `App.QUERY` / `Group.QUERY`, mandatory `Content-Type`, mount/CORS/CSRF integration, and outbound retry/redirect correctness; no GET twin or QUERY-only contract API (v0.13.0 theme)
- [x] Write `doc.go` for root package
- [x] Update NOTICES with exact files adapted
- [x] Tests pass, `make lint` clean

### 1.3 Root Package Types

**Source**: Echo `context.go` (MIT) + Goyave (MIT) **Spec**: [`docs/specs/context.md`](docs/specs/context.md) **ADRs**: [`docs/adr/011-validation-strategy.md`](docs/adr/011-validation-strategy.md), [`docs/adr/008-context-design.md`](docs/adr/008-context-design.md)

- [x] Define `Handler` type: `type Handler func(*Context) error`
- [x] Define `Validatable` interface: `Validate() error`
- [x] Define `Context` struct with core methods ([ADR-008](docs/adr/008-context-design.md))
  - [x] Response helpers: `JSON()`, `XML()`, `HTML()`, `Text()`, `Blob()`, `Stream()` (on `Response`)
  - [x] `BindBody()` — JSON decoder + auto-validate ("parse, don't validate")
  - [x] Strict JSON bodies + typed decode errors: `encoding/json/v2` decoding with exactly one JSON value, duplicate-member rejection, typed `*BindError` reasons, top-level `bind_failed` plus exact nested reason, and scope-aware prefix-free i18n; unknown members are ignored by default and rejected by app-wide `WithStrictBodies()` / `server.strict_bodies`.
  - [x] `BindQuery()` — stub returning 501 (see Phase 2.5)
  - [x] `RouteParams()`, `QueryParam()` (no `FormValue()` — see [ADR-008](docs/adr/008-context-design.md)); `RouteParam(name)` single-value shortcut avoids retaining the framework-owned params map
  - [x] `Request()`, `Response()`, `Set()`, `Get()`
  - [x] `NoContent()`, `Redirect()`
  - [x] `Route()` — the matched route's `RouteInfo` (Meta, Name, BuildURI)
- [x] Implement `context.go` as struct (inspired by Echo, [ADR-008](docs/adr/008-context-design.md))
- [x] Define `App` struct with `New()` constructor
  - [x] HTTP method registrations return `*Route` (fluent API)
  - [x] `GlobalMiddleware()` for global middleware (runs on 404/405 too) — renamed `PreRouting()` in v0.26.0 (R13)
  - [x] `Group()` for route groups, `group.Middleware()` for group-level middleware
  - [x] `Run()` for lifecycle (`Shutdown()` is placeholder — see Phase 2.5)
- [x] Define `Middleware` type: `func(Handler) Handler`
- [x] Define `Route` struct with fluent methods: `Name()`, `SetMeta()`, `Middleware()`
- [x] ~~Define `Component` struct~~ — **Removed**: replaced by explicit Infra injection ([ADR-004](docs/adr/004-dependency-injection-and-infra.md))
- [x] `ErrorRenderer` function type for pluggable error response formatting
- [x] Context pool via `sync.Pool` (root package `pool.go`) — removed in v0.26.0 (R10): one allocation per request
- [x] `dispatch()` executes handler chain directly (no stdlib adapter needed)
- [x] Write `doc.go` for root package
- [x] Tests pass, `go vet` clean

> **Middleware Unification** (2026-02-28): `app.Use()` and `group.Use()` removed. Replaced by `app.GlobalMiddleware()`, `group.Middleware()`, `route.Middleware()`. `chain.go` deleted, `mux_test.go` merged into `credo_test.go`. `dispatch()` replaces `mux.ServeHTTP`/`routeHTTP` — runs middleware chain natively. In v0.26.0 (R13) `GlobalMiddleware()` became `PreRouting()`, and `app.Middleware()` is the routed tier.

### 1.4 Basic Middleware

**Source**: Chi `middleware/` (MIT, core logic) + Echo `middleware/` (MIT, config struct + Skipper pattern)

> Note: Middleware converted to return `credo.Middleware` on 2026-02-28. `wrapResponseWriter` deleted (uses `credo.Response` directly).

- [x] `middleware/doc.go` — Package documentation
- [x] ~~`middleware/wrap_writer.go`~~ — Deleted: middleware now uses `credo.Response` directly
- [x] `middleware/requestid.go` — X-Request-Id injection + `GetReqID()` helper
  - [x] `RequestIDConfig`: Header, Generator, Limit
  - [x] crypto/rand + deterministic fallback (timestamp+counter)
- [x] Built-in panic recovery (`recover.go`) — outermost layer in `compile()`, `WithoutRecover()` opt-out
- [x] `middleware/recover.go` — Optional per-group/route recovery with `Recover(cfg ...RecoverConfig)`
  - [x] `RecoverConfig`: Logger, DisableStackTrace, StackSize
  - [x] Re-panic `http.ErrAbortHandler`; suppress HTTP fallback only after ground-truth `Response.Hijacked()`
- [x] `middleware/accesslog.go` — Structured request logging (slog)
  - [x] `AccessLogConfig`: Logger, MinLevel, Skipper, ResultFilter
  - [x] Built-in controls: dedicated Logger, MinLevel, Skipper, ResultFilter
  - [x] Log level by status: 1xx/2xx/3xx=Info, 4xx=Warn, 5xx+=Error
- [x] Add copyright headers (Chi + Echo attribution)
- [x] Tests: 32 tests (requestid + recover + logger), -race clean
- [x] Update NOTICES (Chi + Echo entries)

### 1.5 Configuration (`config/`)

**Source**: koanf (MIT) **Spec**: [`docs/specs/config.md`](docs/specs/config.md)

- [x] Copy koanf core: `koanf.go`, `maps/` utils → `store.go`, `maps.go`
- [x] Adapt provider interface for Credo → `interfaces.go` (ByteProvider, MapProvider, Parser)
- [x] Implement providers:
  - [x] `env` — Environment variables (`provider_env.go`)
  - [x] `dotenv` — `.env` file parser (`provider_dotenv.go`, original inline parser)
  - [x] `file` — JSON/YAML file reader (`provider_file.go`)
- [x] RawConfig interface: `Unmarshal(key, dst) error` + `Exists(key) bool`
  - [x] Unmarshal supports both structs and primitives
  - [x] ~~`config.Get[T]` / typed getters~~ removed — RawConfig 2-method design
- [x] Priority order: env vars > .env > config files
- [x] Parsers: `parser_json.go` (encoding/json), `parser_yaml.go` (go.yaml.in/yaml/v3)
- [x] Orchestration: `config.go` (Config struct, New, Load, Options, RawConfig compliance)
- [x] `config/doc.go`
- [x] Tests: 89 tests (unit + integration with temp files), -race clean
- [x] Update NOTICES
- [x] External deps added: `go.yaml.in/yaml/v3`, `github.com/go-viper/mapstructure/v2`

---

## Phase 2 — Core Services

### 2.1 DI Container (`internal/di/`) + `credo.Infra`

**Source**: samber/do (MIT) **Spec**: [`docs/specs/container.md`](docs/specs/container.md) **ADRs**: [`docs/adr/004-dependency-injection-and-infra.md`](docs/adr/004-dependency-injection-and-infra.md)

- [x] Adapt samber/do core: container, lifecycle types
  - [x] **Key divergence**: typed constructor params (not `func(Injector)` signature)
  - [x] `app.Provide[T](constructor, opts...)` — register with typed constructor; panics on misuse
  - [x] `app.ProvideValue[T](value, opts...)` — register pre-built value; panics on misuse
  - [x] `app.Has[T]()` — the one non-resolving presence probe; never constructs, reserves nothing
  - [x] `credo.Override()` on `Provide`/`ProvideValue` — replaces an earlier binding before `Finalize`; the replaced value never becomes the App's (v0.24.0; it replaced `app.Replace[T]`/`MustReplace`)
  - [x] v0.24.0: the surface is seven methods and `Finalize`; `CanProvideValue`, `ProvideProtectedValue`/`ProtectBinding`, `AdoptValue` and the `Must*` registration twins removed, since nothing framework-owned is bound in the container
- [x] `app.Resolve[T]()` — retrieve instance (admitted only after `Finalize`; terminal per-singleton completion, `PanicError` on constructor panic, `ErrDIClosed` once teardown begins)
- [x] `app.MustResolve[T]()` — panics if not found
- [x] Lifecycle support: `Singleton` (only — RequestScoped removed)
- [x] `Alias[I, T]()` — interface-to-concrete type alias
- [x] `BindMany[I, T]()` / `ResolveAll[I]()` — ordered interface collections
- [x] `[]I` constructor injection via `BindMany` (empty slice when unbound)
- [x] `Finalize()` — freeze container + validate dependency graph
- [x] Shutdown: `Shutdowner` interface (root package), dependency-ordered `Shutdown()` (Kahn ready queue, bounded sequential attempts, one 5 s late-construction attempt, immutable `DIShutdownError` report)
- [x] Validation via `Finalize()` — missing deps, cycle detection (DFS)
- [x] `internal/di/doc.go` with samber/do attribution
- [x] Tests: container tests (provide, resolve, lifecycle, concurrent singleton)
- [x] Update NOTICES (samber/do attribution for internal/di/)

### 2.2 credo.Infra — Infrastructure Carrier

**Source**: Original **Spec**: [`docs/specs/container.md`](docs/specs/container.md) **ADR**: [`docs/adr/004-dependency-injection-and-infra.md`](docs/adr/004-dependency-injection-and-infra.md)

> ⚠️ **2026-06-11 — Infra slimmed (pre-v1 breaking change).** The speculative `Metrics`/`Tracer` carriers — `MeterProvider`/`TracerProvider`/`Counter`/ `Histogram`/`Span` interfaces and `WithMetrics`/`WithTracer` options — were removed; `Infra` now carries `Logger` only. Phase 3.5 redesigns the observability surface against real OTel/Prometheus adapters (see ADR-004 amendment).

- [x] Implement `credo.Infra` struct in root package (`infra.go`)
  - [x] `Logger` → `*slog.Logger` (scoped with service name, fallback: framework stderr logger)
  - [x] ~~`Metrics` → `MeterProvider`~~ (removed 2026-06-11 — see note above)
  - [x] ~~`Tracer` → `TracerProvider`~~ (removed 2026-06-11 — see note above)
- [x] Define root package interfaces: `RawConfig`, `Shutdowner` (`interfaces.go`) ~~+ `MeterProvider`/`TracerProvider`~~
- [x] Container Infra detection: type switch on constructor param (Model 1)
- [x] Per-service scoping: Logger tagged with `"service"="TypeName"`
- [x] Default-logger fallback: Logger defaults to the framework stderr logger when not configured
- [x] Tests: Infra production, scoping, noop fallback, direct construction in tests
- [x] `app.NewInfra(name)` — scoped Infra outside DI (middleware, startup code)
- [x] `config.Load()` returns `*config.Config` (satisfies `credo.RawConfig`; compile-time verified)
- [x] ~346 total tests across all packages, all passing with `-race`

### 2.3 Validation Engine (`validation/`)

**Source**: ozzo-validation (MIT, API design) + Goyave (MIT, organization) + govy (architecture inspiration only) **Spec**: [`docs/specs/validation.md`](docs/specs/validation.md) **ADR**: [`docs/adr/011-validation-strategy.md`](docs/adr/011-validation-strategy.md)

- [x] Implement generic `Rule[T]` interface, `ValidateStruct()`, `Field[T]()`
- [x] Pointer-based field refs with cached reflection for field name extraction
- [x] `Validatable` interface in root package (auto-called by `BindBody`/`BindQuery`)
- [x] Dev-mode warning when bind target lacks Validatable (`WithDebug()` / `server.debug`)
- [x] **PATCH support**: `NilSafe[T]` wrapper for pointer fields (skip validation when nil)
- [x] Implement rules (topic-based grouping):
  - [x] `string_rules.go` — Required, Email, URL, UUID, Regex, Length
  - [x] `numeric_rules.go` — Min, Max, Between
  - [x] `collection_rules.go` — Each, When, NilSafe
  - [x] `date_rules.go` — DateBefore, DateAfter
  - [x] `common_rules.go` — In, NotNil, By (inline custom)
- [x] `Violation` struct with `Code` + `Params` fields (i18n-ready)
- [x] Compact default error envelope with RFC 9457 opt-in (`Violations` integration; nested `error` object since v0.14.0)
- [x] `validation/doc.go`
- [x] Tests per rule group + integration tests (86 tests, -race clean)
- [x] Update NOTICES
- [x] **File validation rules** — 🚩 v0.1.0 LAUNCH SCOPE — `Rule[T]` implementations for `*multipart.FileHeader` (`validation/file_rules.go`):
  - [x] `MaxFileSize(bytes)` — reject files exceeding size limit
  - [x] `AllowedMimeTypes(types...)` — restrict to specific MIME types (case-insensitive, ignores media-type params)
  - [x] `AllowedExtensions(exts...)` — restrict to specific file extensions (case-insensitive, optional leading dot)
- [x] **Fields promoted from an unexported embedded struct**: the engine's name table and the query/form bind walk an embedded struct as `encoding/json` does, unexported type included, and name a field promoted through an embedded pointer by its offset in the pointee; an embedded pointer to an unexported struct type is skipped. See the [validation spec](docs/specs/validation.md)

### 2.4 Error Handling

- [x] Default `ErrorResponse` plus RFC 9457 `ProblemDetails` adapter type
- [x] Default `ErrorRenderer` on `App` (internal `handleError` method)
- [x] HTTP error types: `NewHTTPError(status, code...)`
- [x] Validation error → normalized ErrorInfo/default envelope conversion
- [x] Offset `Page` tests (input, logical COUNT, snapshot, metadata, mapping)
- [ ] Cursor conformance tests (tamper/scope/rotation, stable mixed order, insert/delete versus offset drift, and real PostgreSQL/MySQL/SQLite round trips for large int/time/string plus consumer UUID/decimal keys)
- [ ] **Input and access outcomes in `fault.Kind`** (design question): the kinds cover data and concurrency outcomes (not found, constraint, conflict, timeout, unavailable and the like) but none for invalid input, unauthenticated, permission denied or rate limited. Decide whether `fault` carries them; gRPC's InvalidArgument, Unauthenticated, PermissionDenied and ResourceExhausted are the reference.

### 2.5 Binding & Lifecycle Completion

> These items were deferred from Phase 1.3 as stubs. They must be completed before Phase 3.

**BindQuery implementation** — [`docs/specs/context.md`](docs/specs/context.md) lines 156-180

- [x] Decode query params into struct via `query:"name"` struct tags (reflection)
- [x] Auto-validate via `Validatable` interface after decoding
- [x] Tests

**BindBody decoder expansion** — [`docs/specs/context.md`](docs/specs/context.md) lines 128-131

- [x] Content-Type detection (sniff `application/json`, `application/xml`, `application/x-www-form-urlencoded`, `multipart/form-data`)
- [x] XML decoder (`encoding/xml`)
- [x] Form URL-encoded decoder
- [x] Multipart form decoder (including `*multipart.FileHeader` and `[]*multipart.FileHeader` binding)
- [x] Tests
- [ ] **Absent and `null` body members** (design question): a body member that is absent and one that is `null` decode to the same zero value or nil pointer, so a partial update cannot tell "leave it" from "clear it". Decide whether Credo offers a type that keeps the difference.
  - **Design input recorded 2026-12-18**, a measurement and not a decision: under `encoding/json/v2` (Go 1.27.3) a type with `UnmarshalJSONFrom` is not called for an absent member and is called for `null`, so one type can hold the three states (absent, `null`, a value) without a pointer inside it. Not tried, and where the cost of the design lies: what "absent" means for a form or query member, which arrives as text and has no `null`; how a rule runs on the value when it is present and is skipped when it is not (`NilSafe` covers pointers only); and how an update tells "leave the column" from "write NULL" in `store/sqldb`.

**App Lifecycle State Machine** — [`docs/specs/lifecycle.md`](docs/specs/lifecycle.md)

- [x] `appState` state machine: `building` → `starting` → `running` → `stopping` → `stopped`
- [x] `lifecycleManager` owns the server session, listeners, lifecycle context, and bound address
- [x] `Shutdown(ctx)` — readiness withdrawal → pre-drain → cancellation → HTTP/subsystem drain → DI teardown → LIFO hooks, with `errors.Join`
- [x] `OnShutdown(fn)` — register shutdown hooks
- [x] `State()` / `IsRunning()` — public accessors
- [x] `OnStart(fn)` — register FIFO startup hooks
- [x] `OnPreDrain(fn)` — register unordered pre-cancellation hooks for the narrow live-worker/live-DI drain phase (removed in v0.24.0)
- [x] `OnDrain(fn)` — register unordered pre-DI hooks concurrent with HTTP drain
- [x] `Addr() net.Addr` — actual bound address accessor
- [x] Registration guards: `checkFrozen()` on addRoute, Mount, StatusHandler, SetMeta, OnStart, OnPreDrain, OnDrain, OnShutdown
- [x] `frozen bool` → `atomic.Bool` (thread-safe)
- [x] Tests: state transitions, graceful drain, hook ordering/failure/deadline behavior, frozen guards

**App Config Bootstrap** — [ADR-005](docs/adr/005-configuration-architecture.md), [ADR-006](docs/adr/006-application-lifecycle.md)

- [x] `credo.New(credo.WithRawConfig(rawCfg))` — functional options, RawConfig auto-registered in DI
- [x] Server config (host, port, timeouts) framework-internal — no user-facing CoreConfig
- [x] `Run()` / `RunContext()` / `ServeContext()` / `Shutdown()` lifecycle
- [x] TLS as server config — `WithTLSFiles` / `WithTLSConfig` / `server.tls.*` (precedence; `Run`/`RunContext` serve HTTPS, no separate `RunTLS`)
- [x] `config.Load(opts...)` returns `*config.Config` (satisfies `credo.RawConfig`); typed getters `Config.Get[T]` / `App.GetConfig[T]` (`Config.Get[T]` removed and `GetConfig` takes a `config.Section[T]` in v0.26.0, R5)
- [x] `http.Server` escape hatch — `WithHTTPServer(fn)` last-word callback (Handler/Addr/TLSConfig re-imposed, redirect server excluded), `server.max_header_value_count`, `ErrorLog` → slog bridge ([ADR-006](docs/adr/006-application-lifecycle.md))

**Import Boundary Fitness Test**

- [x] `architecture_test.go` — verifies root package doesn't import feature packages (go/parser)
- [x] Root package module graph allowlist — `go list -deps` on the root package: the root module, `go.yaml.in/yaml/v3`, `github.com/go-viper/mapstructure/v2`, `golang.org/x/text`; a new or a stale entry fails the test

---

## Phase 3 — Enterprise Features

### 3.1 i18n (`internal/i18n/`)

**Source**: go-i18n (MIT) **ADR**: [`docs/adr/013-internationalization.md`](docs/adr/013-internationalization.md)

- [x] Adapt go-i18n core to `internal/i18n/`: Bundle, Message types (the per-request Localizer was dropped once the root package translated through `Bundle` directly)
- [x] CLDR plural rule support (`internal/i18n/internal/plural/` — 200+ languages)
- [x] String-based public APIs: `TranslateForLang()`, `FieldNameForLang()`, `HasMessages()`
- [x] Key-based HTTP translation through `HTTPError.MessageKey`, semantic `fault.Provider` root policy, and legacy `HTTPStatus()`→MsgKey mapping (no `TranslationKeyer` interface; the `HTTPStatus()` channel and the status `MsgKey*` constants removed in v0.26.0, R2)
- [x] Default error renderer i18n-aware (nil bundle check, zero cost when unused)
- [x] `app.UseI18n(...)` — root package setup (bundle + locale detection middleware)
- [x] `ctx.Locale()` / `ctx.T(key, data...)` — request-scoped locale access
- [x] `I18nConfig` with zero-config defaults, RawConfig auto-read
- [x] JSON-only locale file loader (directory-per-locale: `{lang}/messages.json` + `fields.json`)
- [x] Two-mode field name translation (default: field-agnostic, opt-in: `fields.json`)
- [x] Versioned English + Turkish starter catalogs (`examples/references/locales/`)
- [x] Tests: internal engine + root integration + white-box translate tests
- [x] Update NOTICES (go-i18n MIT attribution)

### 3.2 Auth & Security (`auth/` + `middleware/`)

**Spec**: [`docs/specs/auth.md`](docs/specs/auth.md) **ADR**: [`docs/adr/012-authentication-and-authorization.md`](docs/adr/012-authentication-and-authorization.md) **Source**: Original (user accessors), Echo `middleware/` (MIT, implementations)

**Auth User Accessors** (root `*credo.Context`):

- [x] `(*credo.Context).SetUser[T](user)` — store user on the request (root-private generic key); `ctx.SetUser(user)` blessed inference form
- [x] `(*credo.Context).GetUser[T]()` — retrieve user with generic type safety
- [x] `(*credo.Context).RequireUser[T]()` — retrieve or return `credo.ErrUnauthorized` wrapping `credo.ErrUserMissing`
- [x] `Authenticator[T]` interface: `Authenticate(r *http.Request) (T, error)`
- [x] `auth.Config.ErrorHandler` for custom auth failure responses
- [x] `auth.Middleware[T](authenticator, cfg ...auth.Config)` — middleware factory, calls `ctx.SetUser`
- [x] `auth/doc.go`
- [x] Tests: accessor unit tests (root `user_test.go`) + middleware factory + integration

**Auth Implementations** (`auth/`):

- [x] `auth/jwt.go` — JWT validation (Authenticator[T] implementation) (moved to `auth/jwtauth/jwtauth.go` in v0.26.0, R11)
- [x] `auth/apikey.go` — API key (header/query)
- [x] `auth/basic.go` — HTTP Basic

**Security Middleware** (`middleware/`):

- [x] `middleware/secure.go` — Security headers (HSTS, CSP, X-Frame)
- [x] `middleware/cors.go` — CORS with config struct
- [x] `middleware/ratelimit.go` — from go-limiter (Apache-2.0)
- [x] `middleware/compress.go` — gzip/deflate response compression (Chi source)
- [x] `middleware/timeout.go` — request timeout (Echo source)
- [x] `middleware/csrf.go` — CSRF protection via stdlib `net/http.CrossOriginProtection` (`CSRF(cfg ...CSRFConfig)`: TrustedOrigins, InsecureBypassPatterns, ErrorHandler; rejections → centralized 403 envelope)
- [x] Tests per middleware
- [x] Update NOTICES

### 3.3 Store (`store/` + `store/sqldb/`)

**Source**: GoFr (Apache-2.0, health/interface design), Goyave (MIT, connection patterns), uptrace/bun (BSD-2-Clause, wrapped) **Spec**: [`docs/specs/store.md`](docs/specs/store.md) **ADR**: [`docs/adr/015-data-access.md`](docs/adr/015-data-access.md)

**Phase 3.3a — Core Package** (`store/`):

- [x] Semantic store error model: transport-neutral `fault.Kind`, structured `store.Error`, exact sentinels (`AlreadyExists`, `Constraint`, `Serialization`, `Deadlock`, `Contention`, `Timeout`, `Unavailable`, `ReadOnly`), deprecated `ErrDuplicate` alias, and deprecated `ErrConflict` umbrella
- [x] `Lifecycle` interface (Ping, Shutdown, Health); resource identity through the root's `credo.ResourceIdentifier` (`ResourceIdentity() any`, v0.24.0; `store.LifecycleIdentityProvider` before)
- [x] `Health` / `HealthStatus` types
- [x] `Register[R](app, opts...)` (v0.24.0) — names an existing binding of `R` as a store: no I/O and no value at the call, misuse panics, a missing binding fails `Finalize`, the ping runs in the start phase and its readiness probe is built once there; the binding stays an ordinary one that `credo.Override()` replaces. The former `Registry`/`HealthAll` facade, the identity ledger and the protected binding are removed
- [x] `RegisterOption`: `WithName`, `WithPingTimeout` (`WithLifecycle`/`WithCallerOwnedLifecycle` removed in v0.24.0: a wrapper type implementing `Lifecycle`, with `credo.Borrowed()` for caller ownership)
- [x] Typed TX scope: `TxScope[T]` + `WithTx` / `GetTx` / `RequireTx` / `Conn`; per-scope type binding, nil/typed-nil rejection, and same-type multi-connection isolation (`WithTx[T]` / `GetTx[T]` / `Conn[T]` retained only as deprecated compatibility helpers)
- [x] Tests (errors, registry, register, tx context)
- [x] `store/doc.go`

**Phase 3.3b — Bun Wrapper** (`store/sqldb/`, submodule: `github.com/credo-go/credo/store/sqldb`):

- [x] `DB` type wrapping `*bun.DB` with lifecycle methods
- [x] `Config` struct (Driver, Host, Port, Name, User, Password, DSN, ConnectTimeout, MaxOpen, pointer-valued MaxIdle, MaxLifetime, MaxIdleTime, SSLMode, Options) + fail-loud pool validation, `DB.Stats`, cumulative health diagnostics, successful-registration unlimited-pool warning, exact driver aliases, IPv6-safe generated DSNs, non-zero network ports, rounded-up PostgreSQL sub-second timeouts, secret-safe option-conflict rejection, and explicit-nil plus known-family-mismatch dialect/connector rejection
- [x] `Open(cfg, opts...)` — factory with functional options
- [x] Context/driver-family-aware error mapping: structured PostgreSQL SQLSTATE, strict MySQL number envelopes, SQLite numeric codes, cancellation-vs-timeout separation, unavailable classification, cause/code preservation, and no loose domain-message fallback
- [x] `RunInTx` / `RunInTxWith` — per-DB typed context propagation, exact callback-error preservation, mapped begin/commit/rollback failures, panic rollback/re-panic, nil-callback guard, and cancellation-safe savepoints with fail-loud nested options + ambient abort on cleanup failure (removed in v0.26.0, R14; `db.InTx` / `db.InTxWith` are the API)
- [x] Query builder proxies: `SelectQuery`, `InsertQuery`, `UpdateQuery`, `DeleteQuery`
- [x] 7 query guardrails: TX execution snapshot/injection, public Select Clone contract, Apply varargs+nil, Unwrap builder-only, raw terminals, ApplyQueryBuilder, and fail-loud unsupported Count/Page shapes (`ApplyQueryBuilder` replaced by `ApplyFilter`, and the count shapes by the provable-query rule, in v0.26.0, R9)
- [x] Select execution snapshots preserve explicit/raw `Conn`, builder errors, `WherePK`, soft-delete flags, model hooks and relation state across `Scan`/`Count`/`Exists`/`Page`
- [x] Typed `One`/`All`/`Page` are model-less terminals: pre-bound `Select`/`Model`/`Apply` state returns `ErrTypedTerminalModel` before DB execution; optional query model args reject arity >1
- [x] Escape hatches: transaction-aware `Conn(ctx) bun.IDB` / `RequireTx(ctx)` plus base-pool `Client() *bun.DB`
- [x] Finite nested-savepoint creation/cleanup/ambient-abort wait budget: 5s default + `WithTxCleanupTimeout`; callback duration excluded; shared rollback-only state closes async-abort commit races
- [x] `Page[T]` typed pagination terminal on `SelectQuery` (replaced the `Paginate`/`PaginateRequest` free functions); immutable request snapshot and strict pre-COUNT `ErrInvalidPageRequest` guard
- [x] Universal `_credo_count_source` logical count conformance: plain projections, ungrouped aggregates, `Distinct`, `Group`, and `Group+Having`; root ORDER/LIMIT/OFFSET/FOR is excluded; model SELECT hooks run on the private source, `QueryEvent.Model` remains visible, and soft-delete policy is not duplicated on the outer count
- [x] Standalone `Having` and direct compound Count/Page reject pre-I/O with `ErrUnsupportedCountQuery`; MySQL server-oracle conformance under normal and `NO_BACKSLASH_ESCAPES` wraps logical-count 1060 after I/O with the driver cause, accepts server-valid wildcard/implicit expressions, and leaves non-count 1060 unchanged; advanced callers restructure unsafe shapes behind an outer derived table/CTE
- [x] Count source renders exactly once and revalidates relation-callback mutations; predicates/projections survive, while model replacement, root ORDER/LIMIT/OFFSET/FOR, standalone Having, and compound roots fail pre-I/O
- [x] Tests (db, config, error mapping, tx, query proxies, integration)

**Phase 3.3c** (deferred):

- [ ] Redis store contracts (depends on `pubsub/` design; also feeds the cache / rate-limit store / pubsub-backend stories)
- [ ] Observability QueryHook for automatic trace spans (depends on Phase 3.5)
- [ ] General resource-identity/lifecycle registry across store/pubsub/gRPC/worker only after a second concrete subsystem needs it; raw DI duplication remains outside the store ledger and unsupported
- [ ] Fail-loud driver capability validation for requested `sql.TxOptions` isolation/read-only semantics; pinned modernc SQLite currently ignores isolation and does not enforce read-only, so SQLite snapshot guidance uses plain `InTx`
- [ ] A test module of its own for `store/sqldb`: its `go.mod` requires `pgx`, `go-sql-driver/mysql` and `modernc.org/sqlite` for its tests alone (no non-test file imports them), so a consumer's module graph carries all three, raising the minimum version of a driver the consumer uses and showing them to tools that read the graph; moving the driver tests to a separate module removes them

**Phase 3.3d**:

- [x] Update NOTICES with GoFr (Apache-2.0) + Goyave + uptrace/bun attribution

**Phase 3.3e — Migrations & TX ergonomics**:

- [x] `db.InTx(ctx, fn)` — method-form TX sugar over `RunInTx` (handler-side ergonomics; called with `ctx.Context()`) — plus `db.InTxWith` for `sql.TxOptions` symmetry (`RunInTx` / `RunInTxWith` removed in v0.26.0, R14; `db.InTx` / `db.InTxWith` are the API)
- [x] Migration wrapper over `bun/migrate` (replaces the goose plan; the optional `credo migrate:*` CLI sugar lives in Phase 5.1):
  - [x] `db.RegisterMigrations(...)` — accept `*migrate.Migrations` (+ pass-through `migrate.MigratorOption`s; mark-applied-on-success gives at-least-once re-attempt for Up errors surfaced by Bun, not automatic retry safety)
  - [x] `OnStart` lifecycle integration (dev/single-replica opt-in) — `db.Migrate` matches the `App.OnStart` hook signature: `app.OnStart(db.Migrate)`
  - [x] `embed.FS` migration bundling support (Bun's `Discover` works on any `fs.FS`; covered by tests)
  - [x] Seeding: documented as plain migration files (no separate mechanism)
  - [x] Cancellation-detached migration unlock with a fixed five-second caller bound; timeout is an uncertain outcome and is not automatically retried
  - [x] Multi-replica production contract: one-shot pre-deploy job first, `OnStart` for dev/single-replica convenience, expand-contract and replay-safe/idempotent retry guidance
  - [x] `.tx.up.sql` commit-error → unapplied-marker correctness: fixed upstream in Bun v1.3.0 ([Bun #1389](https://github.com/uptrace/bun/issues/1389)), pinned by a conformance test on SQLite and PostgreSQL
- [x] Tests (`migrate_test.go` + `InTx` cases in `integration_test.go`)
- [x] **A retrying transaction**: `db.InTxRetry(ctx, sqldb.RetryConfig{Attempts, MinDelay, MaxDelay, TxOptions}, fn)` runs the transaction again after `ErrDeadlock` or `ErrSerialization`, with a jittered wait, for the outermost call only (ADR-015).

### 3.4 Health Checks (root package)

**Source**: Original (written from scratch)

> **2026-06-11 / 2026-07-10 — engine folded into root, bounded execution added.** The engine lives unexported in the root package (`health_engine.go`); `internal/health/` holds the stable bounded `Probe` primitive plus the module-internal per-store DI seam (`StoreFunc`). `SetHealthStoreFunc`/`HealthStoreResult` remain removed from the public API (see ADR-016).

- [x] Engine with concurrent check execution (root, unexported; was `internal/health/`)
- [x] Bounded common runner for named + store checks: immutable results, enforced per-check deadlines, panic isolation, and parallel execution
- [x] Stable per-check singleflight: overlapping probes reuse one execution; non-cooperative callbacks cannot accumulate one goroutine per request
- [x] Typed store health cause (`Health.Cause`, JSON-excluded), operator logging, default response masking, and explicit `ExposeErrors` opt-in
- [x] Store status allowlist and fail-closed custom/store name-collision handling
- [x] Store registration/Registry typed-nil hardening
- [ ] Bounded low-cardinality tags on a readiness entry (separate API decision); a store that does not gate readiness shipped as `credo.OptionalReadiness()` in v0.25.0
- [x] Lifecycle ownership and Registry/seam atomicity hardening: direct `Lifecycle` is framework-owned; separate handle requires explicit caller-owned opt-out; default identity is the top-level Lifecycle and semantic wrappers explicitly forward `ResourceIdentity`; equal tokens cannot repeat inside the Register ledger; raw DI duplication is unsupported; failure leaves no visible entry/value; interface access uses `Alias`
- [x] `HealthConfig` with plain bool switches (`Disabled`, `DisableLiveness`, `DisableReadiness`), custom paths, check timeout
- [x] `/health` (liveness) + `/ready` (readiness) handlers via `app.UseHealth()`
- [x] `AddLivenessCheck` / `AddReadinessCheck` taking a `func(context.Context) error`, in any order relative to `UseHealth`
- [x] Store health integration ~~via `SetHealthStoreFunc` callback~~ via `internal/health.StoreFunc` DI seam (2026-06-11)
- [x] K8s probe compatible JSON responses (200/503)
- [x] Engine tests (`health_engine_test.go`)
- [x] Root package tests (`health_test.go`)
- [x] ADR-016 written
- [x] `HealthConfig.Group` — register health routes on a specific group (prefix + middleware)

### 3.5 Observability (`observability/`)

**Source**: GoFr (Apache-2.0) + slog-multi (MIT, study only)

> ⚠️ **v0.1.0 reframe.** Logging (slog) is real and featured; tracing (OTel) ships as _experimental_; a stable Prometheus metrics adapter is optional. Do **not** rush the full OTel wrapper before v1. **2026-06-11:** the speculative root-package `MeterProvider`/`TracerProvider` interfaces and `Infra.Metrics`/`Infra.Tracer` fields were removed (see §2.2 note). This phase starts from a clean slate: design the metrics/tracing carriers from real OTel/Prometheus adapters, aligned with the v1 / Go 1.27 window.
>
> **Design inputs from the GoFr v1.56–v1.59 review (2026-08-24):** (1) when tracing is _not configured_, install a `NeverSample()` TracerProvider so the unconfigured hot path costs ~nothing — GoFr retrofitted this for a 528 B → 144 B/req win; design it in from the start. (2) Offer OTLP _push_ metrics export alongside the Prometheus pull endpoint (serverless/scale-to-zero misses scrape intervals; one MeterProvider with two readers, no double counting, pull stays the default). (3) Choose histogram bucket boundaries per metric's native unit — GoFr's µs-scale datasource latencies all landed in `+Inf` under default buckets. (4) One span per request, named `<METHOD> <route-template>` per OTel HTTP semconv.
>
> **Design inputs recorded 2026-12-03**, each an input to this release's design and not a decision: (1) a span records an error's type and its classified code, never its message — a message can quote client input, and a trace is exported where a log record is not; the log record keeps the whole error. (2) The statement text of a database span carries no literal value; each is written as a placeholder. (3) A test plants marker values in every traced path — a route parameter, a query value, a bound body, a statement argument, an outbound URL's query — and fails when an exported span contains one; it is the first user of the planned `NewTraceExporter`. (4) No span for a health probe; a scheduled worker gets a span per run, and a continuous worker gets none for its lifetime, since a span that ends at shutdown is exported once, too late to be read. (5) The exporter is a component: an unreachable collector is logged and never delays a request, and the last flush is bounded by the shutdown deadline.
>
> **Design inputs recorded 2026-12-06**, each an input to this release's design and not a decision: (1) The spans: one per request, per command, per job attempt, per run of background work, per outbound HTTP attempt, per SQL statement (its literal values written as `?`, as input (2) of 2026-12-03 says), per cache call and per mail sent. (2) A log record emitted inside a span is also recorded on it as a span event, so a trace shows its request's records without a log search. (3) A JSON log record written inside a span carries `trace_id` and `span_id`, so a log line leads to its trace. (4) A job's options — its retries, backoff and timeout — are read from the code that runs it when it runs, never stored with the queued job: a job attempt's span reports the options it ran under, and a deploy that changes them applies to the jobs already queued. This joins the pubsub input (2) of 2026-12-03: a queued job carries its explicit name and its data, nothing else.

- [ ] Structured logging setup (slog handlers)
- [ ] OpenTelemetry trace provider wiring
- [ ] Prometheus metrics registry
- [ ] `middleware/metrics.go` — request latency histograms
- [ ] `middleware/tracer.go` — trace ID injection/propagation
- [x] **`Exchange` against OpenTelemetry's HTTP server conventions** (design question) — decided: the record gains read-only methods for what the conventions read ([ADR-014](docs/adr/014-observability.md#the-telemetry-seams-v1-freezes)); implemented under the [v1 Gate](#v1-gate) (2026-12-08)
- [ ] Auto-wired on `app.New()` with zero-config defaults
- [ ] No-op defaults, sampling config, and cost guardrails from day one
- [ ] The module's features on the seams ADR-014 froze (`UseRequestTracer`, `Workers.UseRunTracer`, `UseLogHandler`, the bound providers): OTLP push beside the Prometheus pull endpoint, SQL statement spans with literal values written as placeholders, spans for outbound HTTP attempts (its transport passed with `httpclient.WithBaseTransport`), cache calls and mail, reload metrics ([ADR-020](docs/adr/020-reload-and-partial-config-reload.md)), and a test exporter that fails a test when a planted marker value reaches an exported span; may ship after v1.0.0
- [ ] Tests
- [ ] Update NOTICES

### 3.6 Pagination (`pagination/`)

**Source**: Original (no external source)

- [x] `Page[T]` generic response type
- [x] Offset/limit pagination; strict non-mutating `Offset() (int, error)` rejects non-positive/native-overflow values while Normalize/Validate retain forgiving defaults and clamp policy
- [x] Cursor/keyset design gate: forward-only `CursorPage[T]` is distinct from the working name `Slice[T]` for future total-free offset pagination; terminal-owned stable order, non-null immutable keys, explicit unique tie-breaker, `per_page+1`, no COUNT, and signed scope-bound token policy are fixed
- [ ] Cursor-based pagination implementation — gate requires a concrete consumer, a fail-loud Bun post-hook ordering/window boundary, invalid-argument transport mapping, canonical wire-format golden vectors, and real PostgreSQL/MySQL/SQLite conformance; backward/nullable/expression-key/encrypted cursor variants remain deferred
- [x] Auto-read `?page=` and `?per_page=` from request (reserved cursor input `?after=` remains deferred)
- [x] `Meta` struct (`total_count`, `page`, `per_page`, `total_pages`, `has_next`, `has_prev`)
- [x] `NewPage` computes ceiling division without overflowing `TotalPages` at `math.MaxInt64`
- [x] `Map[U]` method on `Page[T]` — item projection (model → DTO) preserving pagination meta
- [x] COUNT+SELECT isolation matrix and deterministic SQLite WAL drift/snapshot conformance; `Page` never starts an implicit transaction
- [ ] First-class custom count source/strategy (defer until two real consumers repeat explicit `Count` + data query + `NewPage` composition)
- [ ] Total-free offset response — `Slice[T]` is the working name and gets its own design gate; do not encode an unknown total in `Page`/`Meta`
- [x] Tests

### 3.8 Reload & Partial Config Reload (root + `config/`) — [ADR-020](docs/adr/020-reload-and-partial-config-reload.md)

> Accepted 2026-08-23. Target: v0.5.0.

- [x] ADR-020 + spec updates (`lifecycle.md`, `config.md`), ADR-005/006 cross-references
- [x] `config`: `Reloader` + two-phase `Stager`/`Staged` interfaces, `Changes` (sorted leaf-key symmetric difference), `(*Config).Stage()`/`Reload()` re-running the captured load pipeline with an atomic snapshot swap; fixed `CREDO_ENV`
- [x] root: `Reload(ctx)` (running-only, serialized, validate-before-publish via `config.Stager`, no rollback, `errors.Join`), `OnReload` (FIFO), `OnConfigChange[T](key, fn)` (generic method; non-reloadable store panics at registration), `WithReloadTimeout` + `server.reload_timeout`, restart-required Warn for unsubscribed changed keys; context-aware reload slot (queued callers abort on ctx/shutdown), callback ctx bound to the lifecycle, `Shutdown` waits for an in-flight reload before DI teardown, signal-triggered reloads off the signal loop (SIGTERM mid-reload drains immediately); `OnReload`, `OnConfigChange` and `config.Stager` replaced by live sections in v0.26.0 (R15)
- [x] Signal path: SIGHUP under `Run()` (Unix build tag; coalescing; never terminates); `RunContext`/`ServeContext` stay signal-free
- [x] TLS: file-based sources served via `GetCertificate` + atomic pointer; internal reload participant re-reads the pair on every reload (failure keeps the old pair); `WithTLSConfig` untouched
- [x] Tests: config diff/atomicity, reload state/serialization/abort/partial-failure, SIGHUP (unix), certificate rotation via real handshakes
- [x] Docs: configuration guide ("Reloading Configuration", reloadable column, rotation), getting-started, new `docs/guides/deployment.md` (systemd `ExecReload`, containers, admin-endpoint reload), DI/worker/middleware cross-notes, README, `doc.go`, `examples/saas`, release notes

### 3.7 Test Utilities (`testutil/`)

**Source**: Original (inspired by Yokai's test toolkit)

> Shipped 2026-06-09; recorded here retroactively (the design discussion lived in the local open-questions worklist). `NewApp` returns a **real** `*credo.App`, hermetic by default: no config files are read, the logger is silent, shutdown registers via `tb.Cleanup`, and the container is left unfinalized so tests can keep providing and resolving.

- [x] `testutil.NewApp(tb, opts...) *credo.App` — hermetic test app factory (empty `RawConfig`, `slog.DiscardHandler` logger, best-effort cleanup shutdown)
- [x] `WithWiring(fns...)` — dependency setup; runs before overrides
- [x] `WithOverride[T](v)` — DI override built on `credo.Override()`; panics without an earlier binding of `T` (v0.24.0; built on `app.Replace[T]` before)
- [x] `WithConfig(key, val)` — dotted-key config injection through the real loader (nested map → JSON → `config.LoadBytes`)
- [x] `LogBuffer` — injectable slog capture: `Handler()`, `Entries()`, `Reset()`, `AssertHas(tb, LogEntry)` (string levels, subset attribute matching, JSON-normalized numbers)
- [x] Tests + testable examples (`app_test.go`, `internal_test.go`, `example_test.go`; 95.5% coverage)
- [ ] `NewTraceExporter` — trace span capture and assertion (depends on Phase 3.5)
- [ ] A request client for handler tests — a thin wrapper over `testutil.NewApp` and `app.ServeHTTP` that sends a JSON request and asserts the status, the error envelope's code and a violation's field and code, with a way to send a request as a given user (the value `c.SetUser` would set); the pipeline it runs stays the real one
- [x] **A test database**: `sqldbtest.Begin(t, db)` — one connection inside a transaction rolled back at the test's end; the application's transactions become savepoints, so requests served in the test's process see the test's rows and nothing outlives the test

---

## Phase 4 — Extended Features

### 4.1 Pub/Sub & In-Process Events (`pubsub/`)

**Source**: watermill (MIT)

> A typed in-process event API is pubsub's channel backend plus generics sugar, not a second eventing system.
>
> **Design inputs from the GoFr v1.56–v1.59 review (2026-08-24):** (1) a panicking subscriber handler must leave the message _uncommitted_ so it is redelivered — GoFr's recovery path swallowed the panic and acked, silently losing messages (v1.56.6). (2) A failing handler must engage backoff, not tight-loop on consecutive failures (v1.58.0). (3) Consumer spans must be _children_ of the producer's trace (context propagated through message headers), with a span link kept for fan-out semantics (v1.56.2). (4) Backend adapters need explicit answers for: buffer-full backoff (no busy-spin), cancellable subscription goroutines that `Close` actually waits for, and reconnect/resubscribe that preserves consumer identity (GoFr's Redis Streams shipped all three bugs, v1.56.1).
>
> **Design inputs recorded 2026-12-03**, each an input to this release's design and not a decision: (1) the message envelope carries the trace context and the request values the application declares, so a consumer's records and spans join the producer's. (2) A message's type name is given explicitly and never derived from a Go type's package path, where moving the type would leave the queued messages unreadable. (3) A publish held in memory until the transaction commits is lost when the process exits between the commit and the publish; where such a helper is offered it is named as not durable, and the outbox stays the durable form. (4) A message of an unknown type, or one whose payload does not decode, fails for good and is not redelivered.

- [ ] Copy Publisher/Subscriber interfaces, Message type
- [ ] Go channel in-process implementation
- [ ] `app.Subscribe("topic", handler)` registration
- [ ] Typed in-process events — generics sugar over the channel backend (absorbs the old `app.Emit()`/`app.On()` plan)
- [ ] Outbox pattern for DB transaction safety (later — `store` + `pubsub` integration)
- [ ] Span links for message consumers, following the rule [ADR-014](docs/adr/014-observability.md#the-telemetry-seams-v1-freezes) records
- [ ] Backend implementations (demand-driven, one at a time): `pubsub/redis/` first (shares the Redis story with store contracts), then NATS / Kafka
- [ ] Tests
- [ ] Update NOTICES

### 4.2 Worker System (`app.Workers()`, engine in `internal/worker/`)

**Source**: robfig/cron v3 parser (MIT, expression parser only)

- [x] Adapt cron expression parser from robfig/cron v3
- [x] `worker.Use(app)` → `*Supervisor` with `Continuous`/`Scheduled` and the DI-provided `ContinuousProvided[T]`/`ScheduledProvided[T]`; the name is registration identity, misuse panics; `Worker` is `Run`-only, `Func` is a function type (v0.24.0; `worker.Register`/`MustRegister` before; replaced by `app.Workers()` in v0.25.0, W4)
- [x] Continuous + scheduled worker execution modes
- [x] Graceful shutdown (wait for active workers) — each worker is a component `worker:<name>` stopped in its tier: scheduled workers with the HTTP drain, continuous workers after it and before their dependencies; a `Run` that ignores cancellation is abandoned with its dependencies kept open
- [x] Integration with app lifecycle — registration after `Finalize` panics; per-kind `ContinuousConfig`/`ScheduledConfig` in code (no `worker` configuration section); readiness through each component's `Ready`; `Snapshot`/`Lookup` with no DI binding
- [x] Tests
- [x] Update NOTICES
- [x] Worker contract (v0.20.0, [ADR-023](docs/adr/023-worker-system.md)): DI-provided workers through `RegisterProvided[T]` resolved at pool start (all-or-nothing, Shutdown during resolution wins); `Info` with the effective `Config`, typed `Kind`, `Restarts`/`ConsecutiveFailures` and a snake_case JSON shape; ordered run-outcome classification separate from the loop exit; permanent continuous workers (an early nil return restarts); cooperative `WithRunTimeout` with `ErrRunTimeout` as cause; panic stack kept out of `LastError`; `WithMaxRestarts(N)` = first run + N restarts; pre-run cancellation check in one admission step; `@every` rejects zero, negative and sub-second input; one start and one stop line per worker, `run_id`/`duration` on run lines, collapsed skip line (the API names were superseded by `app.Workers()` in v0.25.0)
- [ ] Observability hooks (metrics/tracing) — reuse the `run_id` and `duration` log attributes

### 4.3 gRPC (`grpc/`)

**Source**: GoFr `grpc.go` (Apache-2.0)

> Deliberately **thin** — the value is shared lifecycle + DI + `Infra` interceptors (logging/recovery/tracing), not wrapping gRPC itself. No codegen tooling, no gateway/transcoding. Late Phase 4, after observability (interceptors need it).
>
> **Design input from the GoFr v1.56–v1.59 review (2026-08-24):** the shutdown path's force-close fallback (after the graceful deadline) must nil-guard the server for apps that never registered a service — GoFr panicked on SIGTERM in exactly that state (v1.56.5).

- [ ] Dual-protocol from same `App` struct (shared lifecycle: `Run`/`Shutdown`)
- [ ] Shared DI container + `Infra` interceptors (logging, recovery, tracing)
- [ ] Tests
- [ ] Update NOTICES

### 4.4 WebSocket (`websocket/`) and SSE

**Source**: coder/websocket v1.8.17 (ISC), wrapped and exact-pinned

WebSocket server support is implemented as an adapter rather than copied protocol code. The canonical API stays on the existing router: `ws := websocket.New(cfg)`, `app.Manage(ws)` (the server declares the ingress tier) and `app.GET(path, ws.Handler(handler))`. Hub/room, outbound client, reconnect, heartbeat scheduler, quota, distributed fan-out, and RFC 8441 remain demand-gated follow-ups rather than MVP promises.

- [x] Credo-owned message/close/config/connection façade over coder/websocket
- [x] Secure same-origin default, subprotocol policy, 32 KiB read limit, compression off
- [x] Centralized pre-upgrade error envelopes and fail-loud non-Hijacker behavior
- [x] App-managed `OnDrain` integration plus explicit external-server shutdown
- [x] Real TCP/WSS/HTTP2-negative, race/conformance, fuzz, and observability coverage
- [x] ADR/spec/guide/example and NOTICES attribution

SSE is a separate deferred transport; it is not folded into the WebSocket package or lifecycle. Before shipping, `Response` and every supported wrapper chain must provide fail-loud `http.Flusher` capability/error semantics—silent buffering or a claimed-but-nonfunctional Flush is unacceptable. Only then should an SSE response API and disconnect/drain contract be designed.

- [ ] Design and prove the Flush capability boundary across middleware
- [ ] Specify SSE framing, heartbeat, disconnect, and drain semantics
- [ ] Add an SSE API only after those gates pass

### 4.5 OpenAPI (`openapi/`)

**Source**: kin-openapi (MIT)

> Post-v1 design work. The v1 `func(*Context) error` surface carries no request/response types, so spec generation needs an explicit meta/registration model. Write `docs/specs/openapi.md` **before** implementation; do not rush this one.

- [ ] Design spec first: how routes declare request/response types (Route Meta vs explicit registration)
- [ ] Copy OpenAPI 3.x Go type definitions
- [ ] Auto-generate spec from Credo router registrations
- [ ] Request/response validation middleware
- [ ] Embedded Swagger UI handler
- [ ] Tests
- [ ] Update NOTICES

### 4.7 Contract Guards (`middleware/`) — 🚩 v0.1.0 LAUNCH SCOPE

**Source**: Original (builds on existing Route Meta system) · `middleware/contractguard.go`

> **Registration note:** ContractGuard reads matched-route Meta, so it belongs on the routed tier (`app.Middleware(...)`) or on a group or route. Registered on `app.PreRouting`, which runs before the match, it fails closed since v0.26.0 (R13): 500 for every request and one Error naming the registration.

- [x] Define standard meta key constants in `middleware/` (`MetaContentType`, `MetaMaxBody`, `MetaRequireHeaders`, `MetaRequireQuery`, `MetaScope`, `MetaAPIVersion`)
- [x] `middleware.ContractGuard()` — single meta-driven middleware that reads meta and enforces:
  - [x] `Accept` → Content-Type check (wildcards, param-insensitive) → 415 Unsupported Media Type
  - [x] Missing/empty Content-Type on a body-carrying request → 415 by default; `ContractConfig.AllowMissingContentType` lets it pass
    - [x] v1: the default requires the header (breaking; `RequireContentType` removed)
  - [x] `MaxBody` → eager Content-Length + `http.MaxBytesReader` wrap → 413 Payload Too Large
  - [x] `RequireHeaders` → header existence check → 400 Bad Request
  - [x] `RequireQuery` → query param existence check → 400 Bad Request
  - [x] `Scope` → pluggable `ScopeChecker` (auth is generic); fail-closed when unset → 403 Forbidden
  - [x] `APIVersion` → version header (`X-API-Version`) or `version` path param check → 400 Bad Request
- [x] Group-level Meta inheritance for contract propagation (the route's meta parent chain, read with `Route.GetMeta`)
- [x] `ContractConfig.CustomChecks` extension point for user-defined checks
- [x] Tests per contract type (`contractguard_test.go`)
- [x] Document Meta-driven contract pattern in `docs/guides/middleware.md`

### 4.8 HTTP Client (`httpclient/`)

**Source**: Original (stdlib `net/http` wrapper)

> Outbound HTTP with retry/timeout/logging/trace propagation is universal in enterprise services. Built as a composable `http.RoundTripper` chain — works with existing stdlib tooling. **The lean core ships independently of Phase 3.5**; tracing/metrics hooks land when observability does. No `app.HTTPClient()` sugar — plain DI at application boundaries.

- [x] `httpclient.New(opts...)` — `*http.Client` factory with canonical RoundTripper chain: Client.Timeout → retry → logging → base; composable `NewRetryTransport`/`NewLoggingTransport` exports; spec: [`docs/specs/httpclient.md`](docs/specs/httpclient.md)
- [x] `WithTimeout`, `WithRetry(cfg ...RetryConfig)` — full-jitter backoff; `DefaultRetryIf` never retries POST/429/context cancellation; GetBody-only body replay; exhaustion returns the last response unchanged
- [x] RFC 10008 QUERY outbound semantics — default retry recognizes QUERY; `New` preserves replayable QUERY across 301/302, returns non-replayable 3xx unchanged, and leaves 303/307/308 to stdlib behavior
- [x] Structured request/response logging via `WithLogging(*slog.Logger)` — package is stdlib-only; one line per attempt, query string + userinfo stripped, 5xx→Error / 4xx→Warn / else Info
- [ ] Request/response metrics — duration histogram, status counter (depends on Phase 3.5)
- [ ] Circuit breaker — deferred (keep the core lean; revisit on demand)
- [x] Tests _(33 tests + 32 subtests across 4 files: retry/backoff/replay, level mapping + redaction, W3C parse/derive table, chain-order integration)_
- [ ] **A test transport** (design question): a transport that answers the requests a test declares and fails any other, so a test cannot reach a real host by accident.

### 4.9 Admin Server & Debug Endpoints (root package)

**Source**: Original (inspired by Yokai's core/app server split)

> Optional second HTTP server on an ops port — K8s-friendly separation of operational endpoints from public traffic. Internally stdlib `http.ServeMux` (few routes; no second router needed). **After Phase 3.5** (`/metrics` needs it; interim: `HealthConfig.Group` + IP restrict). **JSON only — no HTML dashboard** (an HTML UI was cut: bitrot and a security surface without differentiation — enterprises already run Grafana/Backstage).

> **Design input recorded 2026-12-18** (GoFr v1.65.0), an input to this design and not a decision: the public `/health` and `/ready` stay where they are, minimal and with errors masked, and the admin port serves a detailed report beside them — one entry per component with its details, such as a database's pool statistics and a cache's counters. The report always answers 200 and is read by its `status` field: it is a report, not a probe target. This is another answer than the relocation item below; settle the two together.

- [ ] `credo.WithAdminServer(addr)` option — starts/stops with app lifecycle
- [ ] Health endpoint relocation when admin is active (`/health`, `/ready` move; behavior unchanged when absent)
- [ ] `/metrics` — Prometheus (depends on Phase 3.5)
- [ ] `/debug/pprof/*` — Go pprof
- [ ] `/debug/routes` — registered route list (JSON)
- [ ] `/debug/config` — resolved config dump (sensitive-key masking)
- [ ] `/debug/di` — registered DI services (JSON)
- [ ] Minimal fixed middleware: recover + access log (no user stack)
- [ ] Tests

### 4.10 Controller Registration (root package)

**Source**: Goyave pattern

> Small convention API completing the Clean Architecture story: controllers implement an interface and register their own routes.

- [x] Superseded by `credo.Module` (v0.26.0, R8): a controller's routes are a method its module's `Handlers` calls on a group ([ADR-003](docs/adr/003-application-architecture.md#application-modules)); the `RegisterRoutes` interface, `app.Register(controllers...)` and their tests are not built

### 4.11 Durable Workflows

**Source**: Original (inspired by the workflows of Laravel for Go)

> Post-v1, recorded 2026-12-18 and not designed. A process of several steps that spans hours or days and survives a restart and a deploy — wait for a payment, remind after 24 hours, cancel after 7 days — written as one function, without an external workflow engine. Each step runs once and its result is stored; a run that sleeps or waits for a signal holds no goroutine and no worker. It builds on durable, at-least-once delivery, so it comes after the delivery contract and the outbox of 4.1. An optional package of its own, expected to touch no root surface.

- [ ] Design note, before any code: what stores a run, how a step is retried and what makes it safe to replay, how a run sleeps and is resumed, and what a deploy does to the runs in flight
- [ ] Implementation, after 4.1's contracts and the outbox

### 4.12 File Storage

**Source**: undecided — a contract of Credo's own, or a wrapper over an existing neutral one (`gocloud.dev/blob`)

> Post-v1, recorded 2026-12-18 and not designed. Credo validates an upload (`validation.MaxFileSize`, `validation.AllowedMimeTypes`) and leaves storing the file to the application. A small contract that writes, reads and deletes a file by key, with the local disk as the first backend and an object store as an adapter in a submodule of its own, since its SDK is a large dependency. By [ADR-002](docs/adr/002-code-acquisition-strategy.md#what-lives-in-the-root-package) the contract is a package that links no third-party module, not a part of the root package.

> **Design input recorded 2026-12-18**, not a decision: the local-disk backend opens its directory as an `os.Root`, as static file serving does (`credo.DirFS`), so a key or a symlink that leads out of the directory is refused by the standard library, not by a path check the backend writes.

- [ ] Design note, before any code: a contract of Credo's own or a wrapper; streaming and size limits; signed URLs; what the local-disk backend guarantees
- [ ] Implementation

---

## Phase 5 — CLI and Tooling

### 5.1 CLI Tool (`cmd/credo/`)

> `credo new` is the priority — it delivers the "Clean Architecture as default via CLI scaffolding" promise (philosophy #2). `make:*` generators are secondary.
>
> **Design input recorded 2026-12-03**, an input to the CLI's design and not a decision: a listing command takes `--json`, writes its data to stdout and its messages to stderr, and writes `[]` for an empty listing.

- [ ] `credo new <project>` — scaffold Clean Architecture project (priority)
- [ ] `credo new` writes an `AGENTS.md` into the generated project, from the template in [`docs/guides/coding-agents.md`](docs/guides/coding-agents.md)
- [ ] `credo make:controller <name>` (secondary; generates a `credo.Module` whose `Handlers` registers the controller's routes on a group)
- [ ] `credo make:usecase <name>` (secondary)
- [ ] `credo make:repository <name>` (secondary)
- [ ] `credo migrate:up`, `migrate:down`, `migrate:create` — optional sugar over the `store/sqldb` migration wrapper (Phase 3.3e), not a separate engine
- [ ] Tests

### 5.3 Examples

- [x] `examples/hello/` — Minimal hello-world (10 lines)
- [x] `examples/saas/` — Full SaaS scaffold (auth, validation, DI, middleware)

---

## Cross-Cutting Concerns

### v1 Gate

> v1.0.0 is cut when every box below is checked — never because a minor number got "high". Pre-1.0 minors are unbounded (`v0.10`, `v0.15`, …); work accumulates on `main` under `[Unreleased]`, and a release is cut only for a security fix (a patch, at once), a consumer that needs a tag, or a milestone the maintainer names ([CONTRIBUTING](CONTRIBUTING.md#releasing)); work done together ships as one release, and each break is named under its own CHANGELOG heading. Items listed as **post-v1** are additive packages that do not block the tag and ship as `v1.x` minors.

**Must land before v1** (each touches a surface that v1 freezes):

- [x] **Phase 3.5 observability — the `Infra` shape decision** — `credo.Infra` stays logger-only for v1; telemetry reaches a constructor as OpenTelemetry's `trace.TracerProvider` and `metric.MeterProvider`, which the observability module binds as ordinary values; the root package takes no OpenTelemetry type; the tracing wrap is one root hook with two ends at the executor's entry; an unconfigured module installs no hook. Decided by an adapter module and a service written against it, with the evidence in [ADR-014](docs/adr/014-observability.md#the-telemetry-seams-v1-freezes); ADR-004, ADR-010 and ADR-023 record their part (2026-12-08). The root surface it requires:
  - [x] The tracing hook: one registration, called at the executor's entry before the request ID, returning the request's starting context and an end function called after the observers with the final `Exchange`; a panic in either end contained; health probes not passed to it ([ADR-010](docs/adr/010-middleware-architecture.md#framework-features-around-the-user-chain))
  - [x] `Exchange` gains the scheme, the host, the protocol version, the transport peer's address and port, and request and response header values by name, as read-only methods; `error.type` comes from `ErrorCode`, else the status
  - [x] `httpclient`'s manual `traceparent` API (`TraceContext`, `TraceContextFromRequest`, `SetTraceContext`, `GetTraceContext`, `NewTraceTransport`, `WithTracePropagation`) is removed in favour of the module's propagating transport, under its own **BREAKING** heading
  - [x] The access record and the worker's `worker failed` record carry `otel.event.name` (`credo.http.access`, `credo.worker.failed`); plain diagnostics none
  - [x] A registration on the App that wraps the handler its logger writes through, the live `log` section's included, applied to every logger already derived from it
  - [x] A hook around each scheduled worker run on the worker registry, and the run's records written with the run's context ([ADR-023](docs/adr/023-worker-system.md#a-hook-around-each-scheduled-run))
  - [x] The framework's records about a request or a run written with its context (`contractguard`'s scope warning, the WebSocket server's records); the guides, `examples/saas` and `coding-agents.md` write application records with `InfoContext(c.Context(), …)`; the linter configuration gains `sloglint`'s context rule
- [x] **json/v2 output profile** (`Response.JSON`, default error bodies, renderer bodies, `WithJSONOptions`, [ADR-021](docs/adr/021-json-output-profile.md)) — shipped in v0.7.0.
- [x] **`http.Server` escape hatch** (`WithHTTPServer`, `ErrorLog` → slog bridge, `server.max_header_value_count`, [ADR-006](docs/adr/006-application-lifecycle.md)) — shipped in v0.8.0; closes the class "stdlib added a field, Credo needs a release" permanently.
- [x] **Typed endpoint / operation model decision** — out of the pre-v1 reshaping (2026-10-02); reopened once the architecture has settled and real applications have run on it. v1 keeps `func(*Context) error` and `app.POST(...)` as its single canonical authoring surface, and until the question reopens the root adds no package-level non-generic route verbs, so an additive typed layer stays possible. Decided for v1 in its own right: `Validatable.Validate` takes no `context.Context` ([ADR-011](docs/adr/011-validation-strategy.md#validatable-interface)); a context-taking interface would be additive, added beside it.
- [x] **Maturity labels** on every package `doc.go` (`experimental` / `beta` / `stable`); only `stable` packages carry the v1 compatibility promise. Done 2026-09-02: every public package closes its doc with `// Maturity: beta` (enforced by `maturity_test.go` together with the README table), and the README-only placeholder directories (`observability`, `pubsub`, `grpc`, `openapi`) were removed from the module — planned areas exist only as roadmap entries here until real code lands.
- [ ] **Deferred breaking changes**, each shipped in a minor before the stability window opens, under its own CHANGELOG heading:
  - [x] `ContractGuard` requires a Content-Type on a body by default; `ContractConfig.AllowMissingContentType` opts out, `RequireContentType` removed (4.7)
  - [x] Protected-binding API (`App.ProvideProtectedValue` / `App.ProtectBinding` / `App.CanProvideValue` and their `Must` twins) was **deleted in v0.24.0** rather than kept or batched ([ADR-004](docs/adr/004-dependency-injection-and-infra.md#the-public-surface)): framework infrastructure moved to kernel-owned registries, so nothing framework-owned is bound in the application's container, and the guarantee protection gave — no integration monitors one value while DI resolves another — holds because registrations name bindings, not values.
  - [ ] revisit `time.Duration` as integer nanoseconds on both bind and response (only if the stdlib gains a format mechanism — go.dev/issue/74472; otherwise keep and close)
  - [x] remove the deprecated `store.ErrDuplicate` / `store.ErrConflict` compatibility aliases (3.3) — shipped in v0.26.0 (R14)
  - [x] strict decoding as the default, mapstructure's weak coercion the opt-in through `config.WithWeakDecoding()`, `WithStrictDecoding` deleted — shipped in v0.26.0 (R3)
- [ ] **Lifecycle acceptance scenarios** ([ADR-024](docs/adr/024-lifecycle-components.md#consequences), added in v0.24.0) stay pinned by tests (`TestAcceptance_DrainDeliversLastJob`, `TestAcceptance_FailedStartStopsWhatWasBuilt`): the last job an HTTP handler hands to a worker before the drain reaches the database, and a failed start that stops exactly the components that were built, except the one whose `Start` failed.
- [ ] **Stability evidence**: two consecutive minors with no entry under CHANGELOG **Changed (breaking)** / **Removed**, and at least two independent consumer applications upgraded through them without source changes.
- [ ] **Docs current**: every ADR reflects the shipped design (no shipped-then-removed residue), every spec has a status line, and `docs/releases/v1.0.0.md` points at the migration guide, where each deferred breaking change is recorded with the minor that shipped it under its own CHANGELOG heading.
- [ ] `make lint` fully blocking again (Quality Gates) — the Go 1.27 linter canary back to green.

**Explicitly post-v1** (additive, own packages, do not block the tag): pub/sub (4.1), gRPC (4.3), OpenAPI generation (4.5 — not a v1 blocker), admin server (4.9), CLI (5.1), performance budgets in CI, cursor pagination (3.6), Redis contracts (3.3c), durable workflows (4.11), file storage (4.12).

### Architecture Governance

- [ ] **Kernel + modules model**: the kernel is the root package with its subsystems — routing, DI and components, health, i18n and workers — the packages it builds on (`config`, `validation`, `fault`, `internal/`) and the first-party `middleware`, and must be stable first; modules are the packages that build on the kernel and that it never imports: adapters over a third-party engine or protocol (`store/sqldb`, `websocket`, later `pubsub` and `grpc`) and standalone utilities (`httpclient`).
- [ ] Modules (`store/sqldb`, `websocket`, later `openapi`, `pubsub` and `grpc`) mature independently through their own maturity labels; a kernel subsystem matures with the root package.
- [x] **Maturity labels** on each package `doc.go`: `experimental`, `beta`, `stable` — `// Maturity: <label>` closes every public package doc; `maturity_test.go` enforces the line and its agreement with the README table
- [ ] **Capability interfaces** + contract test suites for each module boundary
- [ ] Keep root package re-export surface minimal — avoid premature aliases
- [x] **Divide `App`'s implementation into internal parts**, with no API change: the App's fields are grouped by subsystem into structs embedded by value, and the lifecycle manager takes its dependencies at construction instead of a back-pointer to the App ([ADR-004](docs/adr/004-dependency-injection-and-infra.md#di-and-lifecycle-stay-one-package))
- [ ] **Exporting `App`'s parts** and giving the satellite packages narrow interfaces instead of `*credo.App` — the one decision left outside v0.24.0 that v0.26.0 did not take; it follows the internal division above
- [x] **Decisions left outside v0.24.0**, taken in v0.26.0 by the pre-v1 reshaping: an observer over the final response and a routed middleware tier (R12, R13); the Context not pooled, on the measurement in ADR-008, and typed context keys (R10, R4); one error channel, message keys separate from messages and fault codes (R2); `store/sqldb` without Bun's private fields, with the provable-count rule (R9); typed and live configuration sections (R5, R15); the pre-v1 pruning, which kept `MustResolve`/`MustResolveAll` as resolve conveniences, and the split of the frozen specs into contract and current behaviour (R14). Typed endpoints are tracked in the [v1 Gate](#v1-gate)
- [ ] **Registration-time route validation** (`app.ValidateRoutes()` or auto-run before `app.Run()`):
  - [ ] Routes with `Scope` meta must have auth middleware registered
  - [ ] Routes with `Accept` meta must have ContractGuard middleware
  - [x] Detect duplicate route patterns / conflicting registrations — a duplicate or a structural conflict panics at registration
  - [ ] Warn on routes without any middleware (optional strict mode)
  - **Param conflict policy (router minor, 2026-09-05)**: endpoint-specific names are allowed; duplicate method+shape and structural regex conflicts remain registration errors.
  - [x] **Duplicate route diagnostics** (decision closed — strict stays): radix returns `DuplicateRouteError`; mux keeps strict fail-fast panic. A lenient/debug warning mode is rejected — it would legitimize silent route shadowing, which breaks named-route, route-meta, and middleware resolution. The panic names the pattern the route is already registered as and the call site of both registrations; the fail-loud behavior never changes.

### Performance Budgets

- [ ] Define threshold benchmarks for hot paths: router match, context allocation, DI resolve
- [ ] CI benchmark regression tests (fail on >10% regression)
- [ ] Middleware overhead budget: max added latency per middleware layer

### Router Improvements

- [x] **Mount introspection**: mounts now appear as a single clean `RouteKindMount` entry in `Routes()`/`WalkRoutes` (cleaned prefix + sorted forwarded method set); internal catch-all/fan-out hidden. Shipped with route introspection v2 (`RouteInfo` gained `Name`/`Meta`/`Methods`/`Kind`/`AutoHead`, deterministic total-order output). `WalkRoutes` removed in v0.26.0 (R14); `app.Routes()` is the one introspection call
- [x] **Document middleware ordering**: group middleware is collected at compile time from the group parent chain — registration order affects execution order only, never membership (semantics changed 2026-06-11 from registration-time capture; documented in `doc.go`, the middleware spec, and the guide)
- [x] **Mount registration atomicity**: `Mount` now preflights its exact + catch-all method fan-out (read-only `radix.Node.FindEndpoint` + `mux.wouldConflict`) and panics before mutating the tree when an explicit route already conflicts, so a recovered duplicate panic leaves no partial radix/store entries (the radix tree has no delete — guarantee is check-before-insert, not rollback). Regression test covers a pre-existing exact route + overlapping `Mount`; structural conflicts need no preflight because the catch-all registers first and shares the exact prefix, so they always fire on the first insert. See [ADR-007](docs/adr/007-router-and-routing.md).
- [x] **Reject text after a catch-all at registration**: a route with text after a catch-all (`GET /a/{p...}/x`), which can never match, panics at registration with the message `middleware.Rewrite` gives such a `From` pattern; a catch-all in a `Mount` or `Static` prefix panics too. See [ADR-007](docs/adr/007-router-and-routing.md).

### Deferred Features (from specs/ADRs)

> These are explicitly deferred — tracked here for visibility, not scheduled.

- [x] ~~**RequestScoped middleware**~~: Removed — RequestScoped lifecycle rejected in favor of context+middleware
- [x] Static file serving — [ADR-017](docs/adr/017-static-file-serving.md), [Spec](docs/specs/static.md)
- [ ] `BuildProxyURL` — deferred; no ADR or spec records it
- [ ] A one-off task mode (recorded 2026-12-18): an entry point that prepares the App, starts the internal tier only, runs one `func(context.Context) error` and shuts down — a pre-deploy migration job, a backfill, a maintenance command. `App.Start` already runs the start phase without a listener, but it starts the ingress tier too (scheduled workers, a WebSocket server, later message consumers), which a job must not; additive, so it does not block v1; no ADR or spec records it
- [ ] Optional `.Validate()` on Route — deferred (add if demand warrants); no spec records it
- [ ] `embed.FS` config provider — [Config Spec](docs/specs/config.md), deferred beyond Phase 1.5
- [x] Interface alias `Alias[I,T]()` for DI — implemented
- [x] `Has[T]()` probe API — registration check without singleton construction (2026-09-05, DI minor)
- [x] Request values and the request ID from a `context.Context`: `Key[T].From`, `Key[T].With` and `credo.RequestID(ctx)` (2026-12-16) — [ADR-008](docs/adr/008-context-design.md)
- [ ] Fluent validation builder — the language prerequisite is met (generic methods, [golang/go#77273](https://github.com/golang/go/issues/77273), landed with the repo's Go 1.27 floor, 2026-06); still deferred by choice; the programmatic `Rule[T]` API remains the substrate. The repeated type argument of the commonest rules (`Required[string]()`, `NotNil[T]()`) belongs to the same question: a rule constructor that takes no value gives the compiler nothing to infer `T` from, so dropping it means a builder that knows the field's type, or a rule that is not generic and checks its type at run time
- [x] A `WithDebug` warning naming a binding whose `Close` the App leaves open — its type shows a `Close` shape, it claims nothing and no registration owns its resource — logged when shutdown begins (2026-11-11) — [Container Spec](docs/specs/container.md)
- [ ] `connection_id` in an access record written to a dedicated access logger: `AccessLogConfig.Attrs` can add it, and what is missing is a way for a connection's identifier to reach the `Exchange`; `request_id` links the access record and the WebSocket connection logs meanwhile — [ADR-019](docs/adr/019-websocket-integration-and-drain.md)
- [x] A section declares its default and its optionality: `config.NewSection[T](key)` with `WithDefault(fn)` and `Optional()`, used by the framework's `log` and `server` sections; a reload that leaves a live value unchanged replaces nothing (2026-12-16) — [ADR-005](docs/adr/005-configuration-architecture.md#a-section-declares-its-default-withdefault)
- [x] A live section that may be absent: an optional live section comes and goes, so a reload adds or removes the framework `log` section (2026-12-16) — [ADR-005](docs/adr/005-configuration-architecture.md#a-section-declares-its-optionality-optional)
- [ ] A translation whose template fails to execute is reported as a missing key, by the debug warning of `T` and by the error pipeline's — [i18n Spec](docs/specs/i18n.md)
- [ ] Text before the root element of an XML body is skipped by `encoding/xml` without an error — [Context Spec](docs/specs/context.md#xml-bodies)
- [ ] A component in general whose failed `Start` does not fail the start, which needs a reconnect contract; `sqldb.WithOptionalStart()` covers the database — [ADR-016](docs/adr/016-health-checks.md#optional-readiness)
- [ ] A component that reports `degraded` itself, through a typed error from `Ready` or a status method beside it — [ADR-016](docs/adr/016-health-checks.md#optional-readiness)
- [ ] A readiness ping on a connection outside the pool, which would separate "busy" from "unreachable" — [ADR-016](docs/adr/016-health-checks.md#optional-readiness)
- [ ] Worker additions, each until something needs it: a kind that runs once at start, a policy by which a terminal failure stops the App, a lock hook for scheduled runs, a per-run logger — [ADR-023](docs/adr/023-worker-system.md#rejected-alternatives)
- [ ] When the start fails because a constructor built the owner of a resource a holder already holds, the rollback releases the refused value before the consumers of the holder — [ADR-024](docs/adr/024-lifecycle-components.md)

### Documentation

- [x] `doc.go` for every package (include maturity label)
- [x] `example_test.go` for core packages (root, middleware, config) — the root package, `config`, `middleware`, `testutil` and `websocket` ship examples
- [x] Architecture decisions and specifications indexed: [ADR index](docs/adr/README.md), [spec index](docs/specs/README.md)
- [x] `docs/guides/quick-start.md` — superseded by [`getting-started.md`](docs/guides/getting-started.md), which opens with a minimal "Hello, Credo" quickstart before the full walkthrough
- [x] Write guide: Infra injection model (Model 1) — covered by [`docs/guides/dependency-injection.md`](docs/guides/dependency-injection.md)
- [x] [`docs/guides/testing.md`](docs/guides/testing.md) — what testing an application against Credo has in common, and the requests an endpoint's tests send; the dependency-injection, routing and worker guides keep their testing sections, linked from it, so that a subject's testing stays on the page that explains the subject (2026-12-03)
- [x] [`docs/security-model.md`](docs/security-model.md) — what holds by default, what the application turns on, what Credo trusts and where its protection ends, each statement linked to the spec or ADR that owns it; the ADRs keep the decisions and their reasons (2026-12-19)
- [x] [`docs/guides/coding-agents.md`](docs/guides/coding-agents.md) — where the installed documents are, found with `go list`, which every application has, and a template for an application's agent instructions that restates only what agents get wrong; not a set of skill files, a second copy of the guides to keep in step with every break, and no `credo docs` command before the CLI (5.1) (2026-12-03)

### CI/CD

- [x] GitHub Actions CI (`ci.yml`) — build, vet, `go mod tidy` check, tests, and an Examples gate; Go version resolved from `go-version-file: go.mod` (the floor equals the latest release today, so the "1.27 + latest" matrix is a single version)
- [x] Automated golangci-lint on PRs — split into a blocking safe-set job and a non-blocking full canary job until golangci-lint's staticcheck/unused/gosec engines support Go 1.27 (tracked by the canary, independent of the 1.27 GA release)
- [x] CodeQL security analysis (`codeql.yml`)
- [x] Upstream advisory watch (`upstream-watch.yml`) — monthly govulncheck plus an adapted-upstream review reminder (`SECURITY-UPSTREAMS.md`); adapted code is invisible to Dependabot
- [x] Lockstep library release gate — CI builds an external `store/sqldb` consumer from synthetic root+nested tags without local `replace`; the manual `Release` workflow validates the prepared root requirement and atomically publishes both module tags
- [ ] Codecov or Coveralls integration
- [ ] Release workflow with goreleaser — becomes relevant with `cmd/credo` (Phase 5.1); the library itself releases via git tags

### Quality Gates

- [x] 80%+ coverage for Phase 1-2 packages — every root-module package measures 83–100% (root 94.0%, config 94.3%, validation 96.5%, middleware 94.0%, internal/di 94.3%, internal/radix 92.1%; snapshot 2026-07-03)
- [ ] Zero lint warnings on `make lint` — blocked on golangci-lint gaining full Go 1.27 support; CI runs a safe linter subset as blocking in the meantime
- [ ] **Fuzz and differential tests for the router and the wire path** (accepted 2026-12-19, not scheduled): the router is the security-sensitive pure code that has no fuzz target today (`FuzzParse` in `internal/origin` and `FuzzResolveConfig` in `websocket` are the only ones). Each target states a property, not a sample:
  - [ ] Differential match: `internal/radix` against a naive reference matcher written from [the router spec](docs/specs/router.md) (static > regex > parameter > catch-all, endpoint-owned names, the tail delimiter) over generated route sets and request paths; both agree on the route and on every capture, or both find none
  - [ ] Round trip: every value `RouteInfo.BuildURI`/`BuildURL` accepts routes back to the same route with the same decoded parameters; every value it refuses names a reason the spec lists (invalid UTF-8, a tail delimiter in canonical form, a leading `//`)
  - [ ] `internal/wirepath`: `Canonical` is idempotent and never decodes a reserved character or `%`; `Escape(Canonical(p))` canonicalizes back to `Canonical(p)`; `CandidateEnd` never cuts inside an escape; `SetPath` leaves `Path` and `RawPath` consistent
  - [ ] `middleware.Rewrite` and the router agree on the canonical path a `From` pattern matches
  - [ ] Seed corpora from the regressions already pinned by tests (`%3B` against `;`, `%2F` inside a segment, `%252F`, invalid UTF-8 captures), run in CI for a bounded time per target
- [ ] **Second security review**: the leads the review of 2026-12 noted and did not trace, in the packages it read least (`store/sqldb`, `cache`, `store/pglisten`, the worker engine)
- [x] Benchmark suite for hot paths (router match, context allocation, DI resolve) — 34 benchmarks across 8 files: root `benchmark_test.go` (ServeHTTP static/param/JSON/middleware/parallel, exercising the router and the context pool), `internal/di` (Resolve variants), `internal/radix`, `middleware`, `validation`, i18n
