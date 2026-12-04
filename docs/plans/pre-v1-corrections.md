# Pre-v1 Corrections

This plan corrects the public surface before v1 freezes it. It covers three deliveries, in this order:

- **Part A**: additions, fixes and records that break nothing.
- **Part B**: breaking changes in `pagination`, the workers, `middleware`, `store/sqldb` and the root package.
- **Part C**: resource ownership without views: `credo.View()` is removed before a release carries it.

The parts are independent of one another, and so are the items of Parts A and B, except A9, which adds a section to the guide A8 writes; the items of Part C land in the order given.

**What decides a change.** An API is not removed because nothing calls it yet. A name goes only when it is wrong or misleading as implemented, when it is a second name for one concept, or when a recorded decision already replaces it; a feature that is needed and implemented wrongly is fixed, not deleted ([CONTRIBUTING](../../CONTRIBUTING.md#removing-an-api)).

Each part is one branch and one pull request, with one commit per item; a part whose pull request outgrows a review is split at an item boundary. Everything lands on `main` under the CHANGELOG's `[Unreleased]` heading and cuts no release ([CONTRIBUTING](../../CONTRIBUTING.md#releasing)). When the last part lands, what remains of this plan is folded into the ADRs, the specs and `TODO.md`, and this file is deleted.

Progress is tracked by the boxes below.

**Rules for every item.**

- An item's **Decided** line states a choice that is settled, with the alternative it rejects; the ADR the item names records both.
- An item's **Check first** line names what is read or probed before the change is written. A finding that contradicts the item stops the item, and the plan is corrected before the code.
- A break gets a CHANGELOG entry under its own **BREAKING** heading in the short form ([CONTRIBUTING](../../CONTRIBUTING.md#changelog-and-release-notes)) and a row in the Unreleased section of the [migration guide](../guides/pre-v1-migration.md).
- An item updates the ADR and spec it names, the guides and `examples/` that use the changed API, and the quick reference in `CLAUDE.md` and `AGENTS.md`.
- Every error, panic and log record an item adds or changes names what failed and the remedy, and the test that triggers it asserts both.
- Every commit passes `go vet`, `gofmt`, the CI linter configuration and `go test -race` over the root module, and over `store/sqldb` in its own module when the item touches `store`.
- An item that touches the request path carries a benchstat table in the pull request ([CONTRIBUTING](../../CONTRIBUTING.md#performance-changes)).

## Part A: Additions, fixes and records

- [x] **A1. `Request` reads a query parameter's every value.**
  - **Problem:** `Request.QueryParam(name)` returns the first value, and the parsed values it reads are unexported. A handler that reads `?tag=a&tag=b` calls `c.Request().URL.Query()["tag"]`, which parses the query again on every call.
  - **Fix:** `Request.QueryValues(name) []string` over the parsed values `QueryParam` reads; nil when the parameter is absent.
  - **Decided:**
    - *One slice per name.* Rejected: `QueryParams() url.Values`, the counterpart of `RouteParams()`, which hands out the parsed map itself — a caller's write would change what `QueryParam` reads — unless every call copies it.
    - *The slice is the parsed one, not a copy*, as `http.Header.Values` returns; its godoc says it must not be modified.
  - **Tests:** a repeated parameter in order, an absent one, an empty value, and `QueryParam` and `QueryValues` agreeing on the first value.
  - **Docs:** the Context spec; CHANGELOG under Added.
- [x] **A2. A size rule for slices and maps.**
  - **Problem:** `validation.Length` is a string rule (rune count), and the collection rules are `NotEmptySlice`, `NotEmptyMap` and `Each`: nothing bounds the number of elements. A body-size limit bounds bytes, so a list of small elements passes it at any count the bytes allow.
  - **Fix:** `validation.SliceLength[E any](min, max int) Rule[[]E]` and `validation.MapLength[K comparable, V any](min, max int) Rule[map[K]V]`, inclusive bounds on the element count.
  - **Decided:**
    - *The names* stand beside `Length(min, max)` as `NotEmptySlice` and `NotEmptyMap` stand beside `Required`.
    - *An empty slice or map passes*, as an empty string passes `Length`; presence is `NotEmptySlice` and `NotEmptyMap`.
    - *One violation code for both rules, `count`*, with `min` and `max` as its parameters, as `NotEmptySlice` and `NotEmptyMap` share `not_empty`. Rejected: reusing `length`, whose catalog text speaks of characters.
  - **Tests:** below, at and above each bound; nil and empty; the code, the message and the parameters of the violation; `SliceLength` beside `Each` on one field.
  - **Docs:** ADR-011, the validation spec and the built-in message catalog; CHANGELOG under Added.
- [x] **A3. `sqldb.DB.Ready` pings without building a `Health`.**
  - **Problem:** `Ready` calls `Health`, which times the ping, reads the pool statistics and fills a nine-entry map, and `Ready` keeps only the status and the cause. The readiness runner measures the latency itself, so every `/ready` request pays for a value nothing reads.
  - **Fix:** `Ready` pings and returns the errors it returns today: nil when the database answers, else `sqldb: database is <status>` wrapping the cause.
  - **Not changed:** `store.Health` and `DB.Health`.
  - **Check first:** every path by which `Health` reaches a status other than up — a closed database, a failed ping, a deadline — so that `Ready` reports each with the same text and the same wrapped cause.
  - **Tests:** the existing `Ready` tests pass unchanged; one test compares `Ready`'s error with `Health`'s status and cause on each failing path.
  - **Docs:** the store spec where it describes `Ready`; CHANGELOG under Changed.
- [x] **A4. `examples/saas` uses typed sections and modules.**
  - **Problem:** the reference example loads with `config.Load()`, reads `rawCfg.Unmarshal("app", &appCfg)` by string key, passes `credo.WithRawConfig(rawCfg)` and binds `app.ProvideValue(&appCfg)`, where the documentation gives `config.Section[T]` with `app.Provide(Section.Decode)` and `credo.Module` as the primary path.
  - **Fix:** the example follows the documented path: a section descriptor per section, `app.Provide(Section.Decode)`, and its features as modules registered with one `app.UseModules`.
  - **Not changed:** ADR-005's rejection of root-level file options. An example that needs explicit files calls `config.Load` and says why.
  - **Check first:** whether anything in the example still needs the configuration before `New`. If nothing does, `config.Load` and `WithRawConfig` go and the automatic load stays.
  - **Tests:** the example builds, vets and starts (`go run .`), and its README matches what it does.
- [x] **A5. A preflight the router refuses says where CORS belongs.**
  - **Problem:** `app.Middleware(middleware.CORS())` adds the headers to a matched `GET`, and a preflight — an `OPTIONS` request no route serves — gets the router's 405 without them, because the routed tier does not run for the router's own 404 and 405. The middleware guide's tier table says so; nothing says so at run time, and the browser reports only a failed preflight.
  - **Fix:** in debug mode the router's own 405 and 404 write one Warn record per App when the refused request has the shape of a preflight — `OPTIONS` with `Origin` and `Access-Control-Request-Method` — naming the path and the remedy: register CORS with `app.PreRouting`.
  - **Decided:**
    - *The record comes from the router.* It fires on the request that fails and needs no knowledge of which middleware sits where. Rejected: a warning inside `middleware.CORS`, which never runs when only preflights arrive; and `middleware.CORS` failing when it finds a matched route, since CORS on a group whose routes include `OPTIONS` works and every request that is not a preflight passes through it with a route.
    - *Debug mode only.* The router cannot tell an App whose CORS sits on the wrong tier from one that has none on purpose, and any outside client can send a preflight; in production the record would name a remedy to an application that refuses cross-origin requests by design.
    - *No change to the tiers.* Rejected: a type that tells pre-routing middleware from routed middleware at registration, since `credo.Middleware` is the one middleware type; and renaming `app.Middleware` and `app.PreRouting`, since `Middleware` on the App, a group and a route means the routes under that scope.
  - **Tests:** two refused preflights give one record; none without debug mode, for an `OPTIONS` without `Origin`, or when CORS on `app.PreRouting` answers the preflight; a custom 404 or 405 `StatusHandler` does not suppress it.
  - **Docs:** ADR-010 (the rejected alternatives), the middleware spec and guide; CHANGELOG under Added.
- [x] **A6. `RenderMeta` dropped for want of a success renderer is reported.**
  - **Problem:** `c.Render(200, data, credo.RenderMeta(meta))` writes `data` and drops `meta` when no `SuccessRenderer` is installed. The godoc of `Render` and of `RenderMeta` says so; nothing says so at run time, and a paginated response loses its totals.
  - **Fix:** one Warn record per route, in debug mode and outside it, naming the route and both remedies: install a renderer with `app.UseSuccessRenderer`, or write the body with `Response.JSON`.
  - **Decided:**
    - *A record, not a 500.* `Render` exists so that a handler does not know whether an envelope is installed, and a handler written that way would fail in every application without one. The refusals a 500 is compared with — `ContractGuard` without a route, a scope contract without a `ScopeChecker` — are controls whose silent absence is unsafe; here the loss is on every response of the route, in a test as in production.
    - *Not tied to debug mode*, for the same reason: the loss is not a development-time condition.
    - *`RenderMessageKey` is not reported.* It is a decoration whose loss changes no data.
  - **Check first:** where the once-per-route state lives, and what a `Render` without a matched route (a status handler, a standalone `NewContext`) does; one record per App is the fallback for it.
  - **Tests:** two requests to one route give one record, two routes give two; no record with a renderer installed, with `RenderMessageKey` alone, or with no option.
  - **Docs:** ADR-009, the Context spec, the godoc of `Render` and `RenderMeta`; CHANGELOG under Changed. The change is on the request path: a benchstat table for `Render` with and without options.
- [x] **A7. Records without a code change.**
  - **Fix:** each decision below is added to the ADR it names, unless the ADR records it already; the design inputs and the questions after them go to `TODO.md`, in the section each names.
    - ADR-008: `Context.HasRequestLogger` stays. It is the documented signal of the `request_id` sourcing rule the access log and recovery share, and an emitter outside the framework needs it to follow the rule. Rejected: unexporting it because one framework file calls it.
    - ADR-003: `UseModules` runs the modules when it is called. Rejected: collecting them and running them at the first `Resolve`, where a duplicate binding or a conflicting route would panic away from the line that registered it.
    - ADR-023: the worker configurations keep `Tier`. Rejected: an `Ingress bool`, which cannot say "scheduled, internal" when a scheduled worker defaults to the ingress tier; the zero `Tier` is the default. Rejected with it: one typed registration form in place of the three, and a `FromDI[T]`-style registration, which the run function replaced.
    - ADR-013: `testutil.CheckMessageKeys` checks the keys the code uses against the catalogs. Rejected: replacing it with a check that every locale defines the default locale's keys, which checks the catalogs against each other; that check may be added beside it.
    - ADR-010: `AccessLogConfig.Skipper` stays, since each feature that chooses its requests (the access log, compression, decompression) has a `Skipper` that decides on the request before routing, and a panic in one becoming a 500 is the executor's contract for feature selectors. `ContractGuard` stays, since its contracts are declared on the route, where introspection and the routed tier read them.
    - `TODO.md`, under the observability release: what OpenTelemetry's HTTP server conventions read and `Exchange` does not carry — the scheme, the host, the protocol version, and the request and response headers.
  - **Design inputs** for packages that are planned and not started, in a block under the section's heading as its existing design inputs are; each is an input to that release's design, not a decision.
    - `TODO.md` 3.5, observability:
      - A span records an error's type and its classified code, never its message: a message can quote client input, and a trace is exported where a log record is not. The log record keeps the whole error.
      - The statement text of a database span carries no literal value; each is written as a placeholder.
      - A test plants marker values in every traced path — a route parameter, a query value, a bound body, a statement argument, an outbound URL's query — and fails when an exported span contains one. It is the first user of the planned `NewTraceExporter`.
      - No span for a health probe. A scheduled worker gets a span per run; a continuous worker gets none for its lifetime, since a span that ends at shutdown is exported once, too late to be read.
      - The exporter is a component: an unreachable collector is logged and never delays a request, and the last flush is bounded by the shutdown deadline.
    - `TODO.md` 4.1, pub/sub:
      - The message envelope carries the trace context and the request values the application declares, so a consumer's records and spans join the producer's.
      - A message's type name is given explicitly and never derived from a Go type's package path, where moving the type would leave the queued messages unreadable.
      - A publish held in memory until the transaction commits is lost when the process exits between the commit and the publish. Where such a helper is offered it is named as not durable, and the outbox stays the durable form.
      - A message of an unknown type, or one whose payload does not decode, fails for good and is not redelivered.
    - `TODO.md` 5.1, the CLI: a listing command takes `--json`, writes its data to stdout and its messages to stderr, and writes `[]` for an empty listing.
  - **Open design questions**, each recorded where the fault-kind question is, in its own section of `TODO.md`, and none scheduled:
    - 2.5, binding: a body member that is absent and one that is `null` decode to the same zero value or nil pointer, so a partial update cannot tell "leave it" from "clear it". Decide whether Credo offers a type that keeps the difference.
    - 3.3, store: `ErrDeadlock` and `ErrSerialization` tell a caller that a transaction may be run again, and nothing runs it again. Decide whether `sqldb` offers a retrying form of `InTx`, with its attempt limit and a delay between attempts, for the outermost transaction only.
    - 3.7, test utilities: a test database whose pool is one connection inside a transaction that never commits, so requests served in the test's process see the test's rows and nothing outlives the test.
    - 4.8, HTTP client: a test transport that answers the requests a test declares and fails any other, so a test cannot reach a real host by accident.
- [x] **A8. A testing guide.**
  - **Problem:** what an application needs to test against Credo is spread over three guides — "Testing" in the dependency-injection guide, "Testing Handlers" in the routing guide, "Testing Workers" in the worker guide — and the godoc of `testutil`. No page starts from "I have a handler, a service and a repository; what do I write", and nothing says which requests a handler's tests cover.
  - **Fix:** `docs/guides/testing.md`:
    - a handler through the real pipeline, with `testutil.NewApp` and `app.ServeHTTP`;
    - replacing a dependency, with `WithOverride` and `WithModules`;
    - an App with start work, with `testutil.Start`;
    - configuration pairs with `WithConfig`, and log assertions with `LogBuffer`;
    - time, with `testing/synctest`;
    - a database in a test;
    - `CheckMessageKeys`;
    - the requests an endpoint's tests cover: one without credentials, one with credentials that lack the permission or belong to another tenant, one with invalid input, and the request that succeeds.
  - **Decided:** *the guide holds what is common, and the three subject guides keep their sections*, each linked from it. Rejected: moving the three sections into the guide, which takes a subject's testing away from the page that explains the subject.
  - **Check first:**
    - what each of the three sections and the godoc of `testutil` says, so that the guide links to a statement and does not repeat it in other words;
    - what `sqldb.Open` gives a test that passes an in-memory SQLite DSN with a pool larger than one connection — the module's own test helper opens a shared-memory database with a bounded pool, because a bare `:memory:` DSN is one database per connection — so that the database section states what holds.
  - **Tests:** every code block of the guide compiles as an example test in the package it documents, or is copied from one.
  - **Docs:** the guide, its line in the README's list of guides, and a link from the getting-started guide.
- [x] **A9. A test that every route declares who may call it.**
  - **Problem:** an application protects a route by registering it in a group that carries the authentication middleware, or by a meta key its guard reads on the routed tier. A route registered outside the group, or without the key, is public, and nothing reports it: a guard that reads a missing key as "no requirement" lets it through.
  - **Fix:** a recipe in the testing guide and in the auth spec's route-meta section: one test that walks `app.Routes()` and fails for each route whose `GetMeta` finds no value for the application's access key, naming the method and the pattern. A public route declares that it is public.
  - **Decided:**
    - *A recipe over `app.Routes()`, not a framework rule.* Which key says who may call a route, what its values mean and which routes are exempt are the application's: Credo has no access declaration of its own, and authentication is a middleware the application registers. Rejected: a start that fails when a route carries no declaration, which would need a framework-owned key every application must set, on a hello-world route as well.
    - *No `testutil` helper.* The walk is a loop of about ten lines whose exemptions differ per application. One may be added when the recipe has shown its fixed part.
  - **Check first:** the recipe was run once on a throwaway App (2026-12-03) and told a declared route from an undeclared one, a group's value from a route's own. The same run showed what the recipe must say:
    - the automatic `HEAD` twin of a `GET` is listed with its route's meta, and is skipped by `RouteInfo.AutoHead`;
    - the health routes are listed without a value: registered through `HealthConfig.Group` on a group that declares them public, or exempted by their names `credo.health` and `credo.ready`;
    - a mount reads the App's meta only, and a value set on the App is every route's default, which would make the test pass for all of them: a mount is reported until the test lists its pattern, and the key is never set on the App;
    - a static route is declared through `StaticRoute.SetMeta`.
  - **Tests:** the recipe is an example test in the root package: a route without the key fails it, and the four cases above pass it.
  - **Docs:** the testing guide, the auth spec, and a sentence in the routing guide where it describes route meta.
- [x] **A10. Instructions an application gives its coding agent.**
  - **Problem:** a coding agent writes against Credo from what it remembers, and a pre-v1 minor renames and removes names, so what it remembers is another version's API. The documents of the version an application builds against are already on its disk: the module carries `docs/` — the ADRs, the specs, the guides and the migration guide — in the module cache (read at v0.8.0 and at v0.26.0). Nothing tells the application or its agent that they are there.
  - **Fix:** a guide, `docs/guides/coding-agents.md`, with two parts.
    - *Where the documents are:* `go list -mod=readonly -m -f "{{.Dir}}" github.com/credo-go/credo` prints the directory of the version the application builds against, and `docs/` is under it. Without `-mod=readonly` a module that vendors gets an empty line, and single quotes around the format are kept by `cmd.exe`.
    - *A template* the application copies into its own agent instructions file: read the documents from that directory, not from memory; which guide answers which question; the rules an agent gets wrong most (a constructor takes `credo.Infra` first when it needs the logger, and its dependencies after it; nothing resolves from the container during a request; a handler returns its error; validation is a `Validate` method, not struct tags; configuration is a typed section; every container registration comes before the first `Resolve`); and what to run before calling a change done.
  - **Decided:**
    - *A template in a guide, not a file in the repository.* The repository ignores `AGENTS.md` and `CLAUDE.md` at every depth, as local files kept out of the release, and `examples/` are modules of their own that the module cache does not hold.
    - *The template points at the guides and restates only what an agent gets wrong.* Rejected: a set of skill files, one per subject, which is a second copy of the guides to keep in step with every break.
    - *`go list`, which every application has.* Rejected: a `credo docs` command, since the CLI is after v1.
  - **Check first:** what the command prints in an application that requires a released version, in one that vendors its dependencies — a vendor directory holds packages, not `docs/` — and under a workspace or a `replace`; the guide states each. And the list of rules, against what the migration guide's rows show applications getting wrong.
  - **Tests:** the command is run in a module that requires a released version, and the path it prints holds the guides the template names.
  - **Docs:** the guide, its line in the README's list of guides, and a link from the getting-started guide.

## Part B: Breaking changes

- [x] **B1. A paginated response has a JSON shape.**
  - **Problem:** `pagination.Page[T]` carries no `json` tags, so `c.Response().JSON(200, page)` writes the Go field names — `Records`, `Total`, `Page`, `PerPage`, `TotalPages` — beside a `Meta` whose members are snake case. The documented path, `page.ToDataMeta()` with `c.Render(200, data, credo.RenderMeta(meta))`, writes `data` alone when no `SuccessRenderer` is installed. An application without an envelope has no call that writes a correct paginated body.
  - **Fix:** tags on the existing fields: `records`, `total_count`, `page`, `per_page`, `total_pages`. `Response.JSON(200, page)` is the path of an application without an envelope; `ToDataMeta` with `Render` stays the path of one with a `SuccessRenderer`, and the package documentation says which is which.
  - **Decided:** *tags, no marshaler*, so that the application's JSON profile (ADR-021) reaches the records as it reaches any struct. `has_next` and `has_prev`, which `Meta` carries, are not in the shape; a client derives them from `page` and `total_pages`. Rejected: a marshaler that writes `{"data": […], "meta": {…}}`, a method that must pass the profile's options on to the records; and deleting `ToDataMeta`, which is how a page reaches an envelope.
  - **Break:** the members of a `Page[T]` written or read as JSON are renamed.
  - **Tests:** the encoded shape under the default profile, nil records as `[]`, and a round trip through `encoding/json/v2`.
  - **Docs:** the pagination spec and `pagination/doc.go`, and ADR-015 where it describes a page.
- [x] **B2. The default page size is below the maximum.**
  - **Problem:** `DefaultPerPage` and `MaxPerPage` are both 50, so `per_page` can lower the page size and never raise it; a larger page takes `NormalizeWithMax` on every endpoint that wants one.
  - **Fix:** `DefaultPerPage` is 20 and `MaxPerPage` is 100.
  - **Break:** a request without `per_page` gets 20 records where it got 50, and a `per_page` between 51 and 100 is kept where it was cut to 50.
  - **Tests:** the defaults, the clamp at 100, and `NormalizeWithMax` above and below the new maximum; the `sqldb` page tests that assume 50, in their own module.
  - **Docs:** the pagination spec and the store spec.
- [x] **B3. A worker constructor that returns a bound type fails `Finalize`.**
  - **Problem:** `app.Provide(NewOutboxRelay)` beside `app.Workers().Continuous("relay", NewOutboxRelay)` builds two relays, the binding's and the worker's, since a worker constructor never becomes a binding (ADR-023). The start refuses a constructor that returns the binding's own value, not one that builds a fresh value of the bound type; the migration guide warns of it, and nothing in the running application shows it until an effect is seen twice.
  - **Fix:** `Finalize` reports a worker constructor whose result type is the type of a binding or of an alias, in registration order among the other graph errors, naming the worker, the binding and the remedy: the method expression `(*T).Run`. A constructor handed to `Manage` whose result type is bound is reported the same way, with its own remedy: keep one of the two registrations, dropping the `Manage` call when other code resolves the type and the binding when nothing does.
  - **Decided:**
    - *An error.* Nothing shows the defect, and the framework fails closed where a silent failure is unsafe.
    - *At `Finalize`, not at the registration call*, since `Provide` and the worker registration come in either order.
    - *A deliberate second value of a bound type comes from a constructor that returns a type of its own*, as a second value of one type does in DI. Two worker registrations of one constructor whose type is not bound stay two values, as ADR-023 decides.
    - *The `Manage` remedy names both registrations.* The start walk builds a bound component without a `Resolve` only when its type shows `Start` or `Ready`; one whose type shows `Shutdown` alone is built when something resolves it. Dropping the `Manage` call is therefore right when other code resolves the type, and dropping the binding when nothing does. Rejected: having the start walk build every bound component, which changes when the values of every application are built; and leaving a `Manage` constructor unchecked, which keeps the second value silent.
  - **Break:** a wiring that builds two values of one type, accepted today, fails the first `Resolve` or the start.
  - **Check first:** that the unit of a worker's or a managed constructor's value keeps the constructor's declared result type where `Finalize` reads it; and whether a bound component is built and started by the start walk without a `Resolve`, which decides the `Manage` remedy.
  - **Tests:** `Provide` before the worker registration and after it; an alias of the result type; a `Manage` constructor; two worker registrations of an unbound constructor pass; the position of the finding in a report with other graph errors.
  - **Docs:** ADR-023, the worker spec and guide, and the container spec's list of what `Finalize` reports.
- [x] **B4. `middleware.MetaAccept` is renamed `MetaContentType`.**
  - **Problem:** `MetaAccept` restricts the request's `Content-Type`, while `Accept` is the HTTP header that negotiates the response's media type. The name is misleading as implemented.
  - **Fix:** the key is `middleware.MetaContentType`, and the name it is created with is `content_type` in place of `accept`. No alias stays.
  - **Decided:** *the name of the header it checks.* Rejected: `MetaConsumes`, OpenAPI's word, which names no header.
  - **Break:** the identifier.
  - **Check first:** where a key's name is printed or compared, so that the change of `accept` to `content_type` is listed as a break wherever it is seen.
  - **Tests:** the existing contract tests under the new name.
  - **Docs:** ADR-007, ADR-010, the middleware, router and Context specs, the middleware and routing guides, and the godoc in `errors.go`.
- [x] **B5. `credo.URLParam` is removed.**
  - **Problem:** `URLParam(r, name)` reads the request's route context, else `r.PathValue(name)`. No request an application's code receives carries a route context: the mount installs one for its own wrapper and both child-request builders replace it with nil before the mounted handler runs. In a mounted handler it is `r.PathValue(name)` under a second name, and in a stdlib handler inside an ordinary route it returns `""`.
  - **Fix:** the function is deleted. A mounted stdlib handler reads `r.PathValue(name)`.
  - **Break:** the identifier.
  - **Check first:** that the route context's own `URLParam` method, which the mount uses to fill the child's path values, has no other caller that the removal leaves dead.
  - **Tests:** the mount tests read the prefix parameters with `r.PathValue`.
  - **Docs:** ADR-007, the router spec, the routing guide, the godoc of `Mount`, and the `NOTICES` line for `routectx.go`, which also lists a name the file no longer exports.
- [x] **B6. An `ApplyFilter` callback is one group, and no proxy has `WhereOr`.**
  - **Problem:** `ApplyFilter` runs its callback on the query's root WHERE clause, so an `OR` inside one callback reaches the conditions of another. With `tenantScope` as the godoc of `Filter` gives it, and a second callback that adds `Where("grp = ?", "x").WhereOr("grp = ?", "z")` (probe, 2026-12-03, SQLite, Bun v1.3.0):
    - the query renders `WHERE (tenant = 'a') AND (grp = 'x') OR (grp = 'z')`: a select returns another tenant's row, and a delete and an update built from the same two calls change one;
    - with the two calls in the other order it renders `WHERE (grp = 'x') OR (grp = 'z') AND (tenant = 'a')`, and returns another tenant's row as well;
    - a callback that begins with `WhereOr` renders `WHERE (tenant = 'a') OR (grp = 'z')`.

    `Filter` exists so that one function scopes a select, an update and a delete, and a scope function cannot know what the callbacks beside it add.
  - **Fix:** each `ApplyFilter` call adds what its callback adds as one group, joined to the query with `AND`: `WHERE ((tenant = 'a')) AND ((grp = 'x') OR (grp = 'z'))`. A callback that adds nothing adds no group, and a `WhereOr` that begins a callback begins its group (both probed). `SelectQuery.WhereOr` is removed, so no proxy writes an `OR` at the root of a WHERE clause: an `OR` is written inside one `Where` (`Where("grp = ? OR grp = ?", "x", "z")`, which Bun parenthesizes) or inside an `ApplyFilter` callback.
  - **Decided:**
    - *The call is the unit.* Rejected: a rule in the documentation that a callback with an `OR` wraps itself in `WhereGroup`, which the pagination spec already asks of a cursor query — the defect is silent, crosses a tenant boundary, and the callback that causes it is not the one that is harmed. Rejected: removing `Filter.WhereOr`, since an `OR` inside one callback is an ordinary predicate.
    - *`Filter.WhereGroup` stays*, for a group inside a callback.
    - *No proxy has `WhereOr`.* With the grouping in place the select proxy's own `WhereOr` still joins the root beside the groups: `ApplyFilter(scope).WhereOr(x)` renders `WHERE ((tenant = 'a')) OR (grp = 'z')` and returns rows of every tenant (probed), and `Where(a).WhereOr(b).ApplyFilter(scope)` leaves `a` outside the scope. The update and delete proxies never had one, so the three now agree. What the method wrote stays writable and countable: an `OR` inside one `Where`, or a loop of `Filter.WhereOr` inside one callback (both probed with `Count`). An `OR` meant to reach conditions added elsewhere goes through `Apply`, whose query `Count` and `Page` cannot prove (probed). Rejected: keeping the method and documenting that a scope does not hold against it, since a call that breaks a scope keeps compiling and nothing reports it.
  - **Break:** a query whose callback relied on its `OR` reaching outside it returns other rows; the statement text of every filtered query gains a pair of parentheses; a call of `SelectQuery.WhereOr` no longer compiles. The migration row says that the `Where` conditions an `OR` alternates with move into the callback with it: `Where("tenant = ?", "a").WhereOr("grp = ?", "z")` is `WHERE (tenant = 'a') OR (grp = 'z')` today, and with the `WhereOr` alone moved into a callback it is `WHERE (tenant = 'a') AND ((grp = 'z'))` (probed).
  - **Check first:**
    - the same statements on PostgreSQL and MySQL, through the conformance tests;
    - `WherePK`, `WhereDeleted` and `WhereAllWithDeleted` called inside a group: on SQLite, Bun writes the primary-key condition outside every group and joins it with `AND`, before the fix and after it;
    - that a query built with `ApplyFilter` stays provable for `Count` and `Page`, and that a nil callback stays a no-op;
    - the cursor design in the pagination spec, which asks for "one `WhereGroup` through `ApplyFilter`" and reads more simply once every call is a group.
  - **Tests:** in the conformance suite, on SQLite, PostgreSQL and MySQL: a scope and an `OR` filter in both orders, for a select, an update and a delete, asserting the rows; a callback that begins with `WhereOr`; one that adds nothing; a nil callback; `WherePK` and the soft-delete predicates inside a callback; `Count` and `Page` on a filtered query. The count conformance shape `where or` and the proxy chain test, which call `SelectQuery.WhereOr`, are written as an `OR` inside one `Where` and as a callback.
  - **Docs:** why no proxy has `WhereOr`, and what is written in its place, is said where a reader looks for the method: a sentence under the store spec's curated method list, a section of the data-access guide on writing an `OR`, the godoc of `SelectQuery.Where` and of `Filter.WhereOr`, and ADR-015 (Query Proxies), which records both decisions with their rejected alternatives. Also the store spec's `Filter` paragraph and its invariant on `ApplyFilter`, the pagination spec's cursor paragraph, the godoc of `Filter` and of the three `ApplyFilter` methods, the migration guide; CHANGELOG under Security and under its **BREAKING** heading.

## Part C: Resource ownership without views

ADR-024's "One owner per resource" refuses a second claim of a resource unless the second registration declares itself a view, with `credo.View()` or as an `Alias`. This part refuses a second claim always. The identity and the single owner stay; the declared exception goes, with the third role it created, the rule about which options a view takes, and two of the three checks of "a view's owner exists before the view's value". `credo.View()` is under `[Unreleased]`: no release has carried it, so it is removed without a deprecation.

The rule after this part:

- **Identity and the claim are unchanged.** A registration claims a resource when its value has `Shutdown`, or it carries `credo.CloseOnShutdown()` or `credo.Borrowed()`.
- **The first claim owns, and a second claim is refused**: a panic at the call for a value handed in, a failed build for a value a constructor builds. No option lifts the refusal.
- **An interface over the owner's own value is an `Alias`.**
- **A holder claims nothing and depends on its owner.** A registration that shares a resource's identity, has no `Shutdown` and carries neither option is a holder: the owner's teardown waits for the holder's consumers, they start after the owner, and `Finalize` follows the edge for the internal-on-ingress check.
- **An owner a constructor builds after a holder exists is refused**, at the owner's build.

What each shape becomes:

| Shape | With views | After this part |
| --- | --- | --- |
| An interface bound beside the concrete type that owns the value: `ProvideValue[Querier](db)` beside `ProvideValue(db)`, or an adapter constructor `func(db *sqldb.DB) Querier { return db }` | `Alias`, or `credo.View()` | `app.Alias[Querier, *sqldb.DB]()` |
| Two interfaces over one value with `Shutdown` whose concrete type is not bound | The first owns; the second is a view, or `Alias[PB, PA]` | `app.Alias[PB, PA]()` when `PA`'s method set contains `PB`'s; otherwise the concrete type is bound and each interface is an `Alias` of it |
| A wrapper that embeds the handle, bound beside the handle | `credo.View()` on the second | Not expressible. One of the two is bound; or the wrapper holds the handle in a named field and is built by a constructor that takes the handle's binding; or, for a wrapper that exists before the App, it holds the handle in a named field and forwards the identity with `ResourceIdentity()` |
| A wrapper that embeds the handle, bound alone | The wrapper owns | Unchanged |
| A wrapper that releases state of its own | The handle in a named field | Unchanged |
| A value a worker constructor or a `Manage` constructor builds | Never a view | Unchanged |

What is given up is one shape: the methods of a handle that has a lifecycle, promoted into a second bound type. A ports-only wiring over an adapter with `Shutdown` binds the concrete type once its interfaces do not nest.

- [x] **C1. A holder depends on the owner of its resource.**
  - **Problem:** a view depends on its owner; a holder gets the teardown order from the shared identity and nothing else. With a holder handed in before its owner, a consumer of the holder that has `Start` starts before the owner, and `Finalize` accepts an internal consumer of a holder of an ingress owner (probe, 2026-11-13).
  - **Fix:** the edge from a registration to the owner of the resource it holds applies to every holder, under a name that reads "holds a resource it does not own" in place of "is a view".
  - **Decided:** *the edge is kept, for every holder.* A consumer that starts before the resource it uses, and an internal component that outlives the ingress one it uses, are the two defects ownership exists to prevent. Rejected: dropping the edge, so that identity orders the teardown only and constructor parameters order everything else.
  - **Break:** `Finalize` reports an internal consumer of a holder of an ingress owner.
  - **Check first:** the route rule — an edge that a registration which reached the resource through another registration of it contributes is dropped when it closes a cycle — with a holder built from its owner's binding, which has the edge twice.
  - **Tests:** a holder handed in before its owner with a consumer that has `Start` (the owner starts first); an internal consumer of a holder of an ingress owner (the report names the path); a holder and an owner both built by constructors; the existing holder tests.
- [x] **C2. An owner a constructor builds after a holder exists is refused.**
  - **Problem:** the start order is planned before anything is built, so the plan can place a holder after an owner handed in and cannot place it after an owner that does not exist yet. A view in that position is refused today; a holder is accepted, and its consumers are ordered by nothing.
  - **Fix:** a constructor-built value that claims a resource a holder already holds fails its build, naming the holder and both remedies: hand the owner in as a value, or build the holder from the owner's binding. The same refusal covers a value a worker constructor or a `Manage` constructor builds.
  - **Decided:** *refused, not documented.* ADR-024 refuses wherever an order would otherwise be lost without a word. Rejected: accepting it without the edge and documenting when the edge exists.
  - **Break:** a holder handed in beside a constructor that builds its owner — a wrapper around a client handed in while a constructor with `credo.CloseOnShutdown()` builds the client — fails the start.
  - **Tests:** the refusal and its text; a holder and an owner both handed in, in either order; a holder built from the owner's binding; a worker constructor's value.
  - **Also refused:** a plain holder a constructor builds — a `Provide` binding's value or a worker constructor's — whose constructor's parameters do not lead to the owner of its resource, directly, through an `Alias` or through another binding. Its value shows what it holds only after the start is planned, so its consumers would start unordered and `Finalize` would not follow its edge to an ingress owner. *Decided: refused at its build*, naming the owner and the remedy, the owner's binding as a parameter of the holder's constructor; with the C2 refusal, a holder and an owner both built by constructors are refused or accepted whichever is built first. Rejected: documenting that such a holder's edge exists only once it is built. Tests: the refusal and its text for a binding beside a value handed in, beside an owner built first, an interface over the resource itself, a worker constructor's value and an owner handed to `Manage`; a holder built from the owner directly, through an `Alias`, through another binding, from an owner a constructor builds and as a worker's value; both build orders; a mutation check.
- [x] **C3. `credo.View()` is removed.**
  - **Fix:** what goes:
    - the option, and its mention in the godoc of `Borrowed`, `ComponentName` and `ResourceIdentifier` and in the panic that lists the options a call accepts;
    - the rule that a view takes none of `Ingress`, `ComponentName`, `OptionalReadiness`, `CloseOnShutdown` and `Borrowed`, with its panic and the clause of the second-claim message that names it;
    - the `Finalize` check of a view bound with `ProvideValue`, and the build check of a constructor-built view that nothing owns, with the record of an owner an override replaced, which only that check's message reads;
    - the exemption of a view from the hidden-capability refusal: a binding whose type hides its value's `Start`, `Ready` or ingress tier is refused unless it is borrowed, and an interface is an `Alias`;
    - the third remedy of the debug-mode `Close` record.
  - **Not changed:** resource identity and `credo.ResourceIdentifier`, the owner table and the second-claim refusal, the holder, and everything about a value a constructor builds without becoming a binding.
  - **Decided:**
    - *Removed, not narrowed.* Rejected: keeping the option for the embedding wrapper alone, since its cost is the owner-first rule, which a wrapper needs as much as an interface does; and keeping it as it is, since adding it later is additive and removing it after v1 is not.
    - *A wrapper that inherits an identity is not made a holder without a declaration.* Go does not tell a `Shutdown` a wrapper inherits from one it declares, so a wrapper with a teardown of its own would have it skipped without a word.
    - *The remedies of a second claim are complete in themselves.* A wrapper beside the handle: bind one of the two, or hold the handle in a named field and build the wrapper with a constructor that takes the handle. An interface the owner's type implements: `app.Alias`. An interface beside an interface that owns the value and does not contain it: bind the concrete type, and each interface with `app.Alias`. Every message that gives the named-field remedy says how the wrapper is then ordered: by the constructor's parameter, or by an identity it forwards.
    - *The `Close` record's remedies* are `credo.CloseOnShutdown()` and `credo.Borrowed()`; whether it also names giving two registrations one identity is settled with the message texts.
  - **Tests:** each test of a view is rewritten into the shape that replaces it, from the table above; each refusal asserts its remedy — a wrapper beside its handle, the handle derived from a wrapper that owns it, a second interface over one value, an adapter constructor that returns the handle as an interface; the `sqldb` component tests, in their own module.
- [x] **C4. The documents describe the rule without views.**
  - **Fix:**
    - ADR-024: the section restated; the view marker added to the rejected alternatives with the shape it gave up; the alternatives that argued about views reworded; the consequence.
    - ADR-004, the container, lifecycle and store specs, the dependency-injection and data-access guides, and the godoc of `store`, `store/sqldb` and `sqldb.DB`.
    - The migration guide's Unreleased rows for resource ownership: the wrapper beside its handle names the constructor form and the single binding, and the rows that give `credo.View()` give `Alias` or the named field.
    - The CHANGELOG's `[Unreleased]` entries for resource ownership, rewritten to the rule as it ships: the `credo.View()` entry and the entry about a view's options go, and the entries about one owner, the hidden capability and the `Close` record are restated.
    - `TODO.md`, `CLAUDE.md` and `AGENTS.md`.
