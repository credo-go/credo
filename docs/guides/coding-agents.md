# Coding Agents

A coding agent writes Credo code from what it remembers, and before v1 a minor release renames and removes APIs, so what it remembers may be another version's API ([migration guide](pre-v1-migration.md)). The documents of the version an application builds against are already on its disk: the Credo module carries its `docs/` directory — the guides, the specs, the architecture decisions and the release notes — into the module cache with its code. This guide shows where that directory is and gives a template for the agent instructions file your tool reads, which sends the agent there before it writes anything.

---

## Where the Documents Are

Run this in the application's module directory:

```sh
go list -m -f "{{.Dir}}" github.com/credo-go/credo
```

It prints the directory of the Credo version the application builds against: for a released version, `github.com/credo-go/credo@<version>` under the module cache (`go env GOMODCACHE`). Under it, `docs/` holds:

- `docs/guides/` — how to do a task, one subject per guide;
- `docs/specs/` — the contract of each package; `docs/specs/README.md` names each spec's ADR and guide;
- `docs/adr/` — the decisions, with the alternatives they rejected;
- `docs/releases/` — the notes of each release.

Files in the module cache are read-only: read them, and change nothing there.

`go doc` reads the same version: `go doc github.com/credo-go/credo App.Provide` prints the documentation of `Provide` as the version the application builds against declares it, and reports a symbol that version does not have.

The format argument is double-quoted so that the command runs unchanged in a POSIX shell, PowerShell and `cmd.exe`. Single quotes (`-f '{{.Dir}}'`) work in a POSIX shell and PowerShell, but `cmd.exe` keeps them, and the path it prints is wrapped in them.

### What the Command Prints

| The application | What `go list -m -f "{{.Dir}}" github.com/credo-go/credo` prints |
| --- | --- |
| Requires a released version that is in the module cache | That version's directory in the module cache |
| Requires a version that is not in the module cache yet | An empty line. `go mod download github.com/credo-go/credo` puts it there, and the command then prints its directory |
| Vendors its dependencies (a `vendor/` directory) | An empty line: the build reads `vendor/`, which holds the packages and not `docs/`, so `go list` reports no directory for the module. With `-mod=readonly` it prints the vendored version's directory in the module cache: `go list -mod=readonly -m -f "{{.Dir}}" github.com/credo-go/credo`. An empty line then means the module cache lacks that version, and `go mod download github.com/credo-go/credo` fetches it and leaves `vendor/` as it is |
| Is in a workspace (`go.work`) that uses a Credo checkout | The checkout, whose `docs/` describes the code the checkout holds. Run the command as the build runs: with `GOWORK=off` it prints the required version's directory, which the build does not use |
| Replaces Credo with a directory (`replace github.com/credo-go/credo => ../credo`) | That directory |
| Replaces Credo with another version | The replacement's directory. `{{.Version}}` still names the version `go.mod` requires, so read `{{.Dir}}` |
| Has no `go.mod` in the current directory or a parent | An error: `go.mod file not found in current directory or any parent directory` |

`-mod=readonly` gives the same answer in the other cases of this table, so the template below uses it, and one line serves an application whether or not it vendors.

A checkout of Credo, through a workspace or a `replace`, may be ahead of every release: the [Unreleased](pre-v1-migration.md#unreleased) section of its migration guide maps what changed since the last one.

---

## A Template for the Agent Instructions File

Copy the block below into the instructions file your coding agent reads on every task — an `AGENTS.md` at the root of the application, for example. It sends the agent to the documents of the version in use and restates only the rules agents most often get wrong; the guides stay the source for everything else. When you upgrade Credo, compare your copy with this guide in the new version's `docs/guides/`.

````markdown
## Credo

This application uses the Credo web framework (`github.com/credo-go/credo`). Credo is pre-v1: a minor release renames and removes APIs, so what you remember may be another version's. Write against the documents of the version this module builds against, never from memory. Find them by running, in this module's directory:

```sh
go list -mod=readonly -m -f "{{.Dir}}" github.com/credo-go/credo
```

It prints the directory of the version in use; read the files under its `docs/` and change nothing there. If it prints an empty line, run `go mod download github.com/credo-go/credo` and run it again. `go doc github.com/credo-go/credo <Symbol>` prints a symbol's documentation for the same version.

Where to look, under that directory:

- An application end to end: `docs/guides/getting-started.md`
- Constructors, modules, components, testing the wiring: `docs/guides/dependency-injection.md`, `docs/specs/container.md`, `docs/specs/lifecycle.md`
- Configuration and reload: `docs/guides/configuration.md`, `docs/specs/config.md`
- Routes, groups, hosts, mounts, handler tests: `docs/guides/routing.md`, `docs/specs/router.md`
- The request, binding and the response: `docs/specs/context.md`
- Middleware, request IDs, access log: `docs/guides/middleware.md`, `docs/specs/middleware.md`, `docs/specs/http-features.md`
- Authentication and route permissions: `docs/specs/auth.md`
- Errors, status codes and message keys: `docs/guides/error-handling.md`
- Validation rules: `docs/specs/validation.md`
- Database, transactions, paging, migrations: `docs/guides/data-access.md`, `docs/specs/store.md`, `docs/specs/pagination.md`
- Lookups held in memory, and the application cache: `docs/guides/caching.md`, `docs/specs/cache.md`
- PostgreSQL notifications (`LISTEN`): `docs/guides/caching.md`, `docs/specs/pglisten.md`
- Traces and spans: `docs/guides/observability.md`, `docs/specs/observability.md`
- Tests of a handler, a service and a repository: `docs/guides/testing.md`
- Background work: `docs/guides/worker.md`, `docs/specs/worker.md`
- Translations: `docs/guides/localization.md`, `docs/specs/i18n.md`
- Health checks, shutdown, deployment: `docs/guides/deployment.md`, `docs/specs/health.md`
- WebSocket, static files, proxies, outbound HTTP: `docs/guides/websocket.md`, `docs/guides/static-files.md`, `docs/guides/proxy-trust.md`, `docs/specs/httpclient.md`
- Why a design is what it is: `docs/adr/`
- A name you remember that does not compile: `docs/guides/pre-v1-migration.md`, which maps each removed or renamed name to its replacement

Rules:

- A constructor takes its dependencies and nothing else: `func NewUserService(repo *UserRepository) *UserService`. A method logs through `credo.Logger(ctx)`; code without a context takes a `*slog.Logger` the application binds once with `app.ProvideValue(app.Logger())`. Never call `Resolve` inside a constructor; every dependency is a parameter.
- Nothing resolves from the container during a request. Resolve in the composition root (`main`, or a module's `Handlers`) and register routes on the resolved values; no handler or middleware calls `app.Resolve`. Request state travels with the request: a value under a typed key (`credo.NewKey[T]` with `c.Set` and `c.Get`), the user (`c.SetUser`, `c.GetUser[T]`), a transaction in the `context.Context` that `db.InTx` hands its function.
- A handler returns its error: `return err`, `credo.NewHTTPError(status, "code")`, or a `fault.Error` from the service. Never write an error body and return nil.
- Validation is a `Validate() error` method with programmatic rules: `validation.ValidateStruct(r, validation.Field(&r.Name, validation.Required[string]()))`. `BindBody` and `BindQuery` call it. Struct tags name fields (`json`, `query`, `form`) and carry no rules.
- Configuration is a typed section: `var AppSection = config.NewSection[AppConfig]("app")`, bound with `app.Provide(AppSection.Decode)`; a constructor takes `AppConfig`. Do not read configuration by string key in application code.
- Every container registration (`Provide`, `ProvideValue`, `Alias`, `BindMany`, `Manage`, `app.Workers().Continuous` and `Scheduled`) comes before the first `Resolve`; a later one panics. With modules, registrations go in `Services` and resolving in `Handlers`.
- A record is written with the context in scope: `c.Logger().InfoContext(c.Context(), …)` in a handler, `logger.InfoContext(ctx, …)` in a service method or a worker's `Run`. `Info(…)` on a logger that was not obtained from the context drops the request's trace.

Before calling a change done, run `go build ./...`, `go vet ./...` and `go test ./...`. Where the application has message catalogs, a test calls `testutil.CheckMessageKeys(t, "<catalog directory>", ".")`, and it passes.
````

---

## Why Each Rule Is There

- **The container produces no parameter.** Every constructor parameter is a binding, an alias or a collection, and a service obtains its logger from the context of the call it serves ([Logging](dependency-injection.md#logging)). A constructor that calls `Resolve` in its body is unsupported: graph validation, cycle detection and the shutdown order see a constructor's parameters, never a call inside its body ([container spec](../specs/container.md)).
- **Nothing resolves during a request.** `Resolve` is a composition-root call. A `Resolve` in a handler compiles and runs, but Credo has no request scope and no `Context.Resolve`: dependencies are constructor parameters, and request state belongs in the request's context ([No Request Scope](dependency-injection.md#no-request-scope), [`Resolve` and `ResolveAll`](dependency-injection.md#resolve-and-resolveall)).
- **A handler returns its error.** One pipeline classifies a returned error, renders its body, translates its message and logs a server error. A handler that writes an error body itself and returns nil skips all of it, and the access log and the observers see no error code for the request ([error-handling guide](error-handling.md)).
- **Validation is a `Validate` method.** Rules are code; no struct tag carries one, and a `validate:"…"` tag is never read. A violation names its field as the client sent it: by the `json` tag for a JSON body, the `form` tag for a form or multipart body, the `query` tag for `BindQuery` ([validation spec](../specs/validation.md), [ADR-011](../adr/011-validation-strategy.md)).
- **A record takes its context.** The observability module's log handler reads the span from a record's context, so a record written with `InfoContext(ctx, …)` carries the request's or the run's `trace_id`, and one written with `Info(…)` on a logger that was not obtained from the context does not ([ADR-014](../adr/014-observability.md#the-telemetry-seams-v1-freezes)). The `sloglint` rule `context: scope` finds the second kind.
- **Configuration is a typed section.** The descriptor names the key and the type once; `Decode` decodes strictly by default and runs the type's `Validate`, and a missing or invalid section fails at `Resolve` or at start, naming the key ([Typed Config + DI](configuration.md#typed-config--di)). `credo.RawConfig` is bootstrap plumbing, `Unmarshal` and `Exists`, with no getter such as `GetString`.
- **Every container registration comes before the first `Resolve`.** The first `Resolve`, `ResolveAll`, `MustResolve` or `MustResolveAll` finalizes the container, and a registration after it panics, naming what finalized the container and where ([`Finalize`](dependency-injection.md#finalize)). Routes, middleware and hooks stay open until the App serves, so routes are registered from the resolved values. `UseModules` keeps the order across an application split into parts: every module's `Services`, then every module's `Handlers` ([Modules](dependency-injection.md#modules)).
- **`CheckMessageKeys`.** A message key no catalog defines is never rendered as text: the response falls back to the code's built-in message, then to the status text. The check fails a test for each such key in the sources ([localization guide](localization.md#keys-are-typed-and-checked)).
