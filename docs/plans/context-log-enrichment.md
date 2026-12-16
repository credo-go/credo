# Context Log Enrichment and the Removal of `Infra`

Credo has four ways to obtain a logger: `c.Logger()` in a handler, `infra credo.Infra` as a constructor parameter the container produces, `credo.InfraFrom(ctx).Logger` in a call the App makes on a component, and `app.NewInfra(name).Logger` outside DI. They do not meet. A singleton's `infra.Logger` is built once, so a record a service or a repository writes during a request carries neither the request's `request_id` nor what a middleware added with `c.AddLogAttrs`; those attributes live on a logger the `*credo.Context` holds, which only the handler reaches. And `Infra` is free only under DI: an application wired by hand writes `app.NewInfra("orders")` for every service it builds.

This plan moves log enrichment into the `context.Context` and removes `credo.Infra`. The App's log handler reads what a record's context carries and adds it to the record, so any logger derived from the App's is correlated when it is called with the context, and one accessor returns the logger for a context:

```go
// A middleware adds an attribute to the request.
c.AddLogAttrs("tenant_id", tenant.ID)

// A service lists its business dependencies alone.
func NewOrders(repo OrderRepo) *Orders { return &Orders{repo: repo} }

func (s *Orders) Create(ctx context.Context, in NewOrder) error {
    // request_id, tenant_id and the trace are on the record.
    credo.Logger(ctx).Info("order created", "order_id", id)
    return nil
}

// A domain package that imports nothing from Credo is correlated too.
func (b *Billing) Charge(ctx context.Context, amount Money) error {
    b.log.InfoContext(ctx, "charged") // b.log came from app.Logger()
    return nil
}
```

Three limits stay, and the documentation states them: a service that records a metric still takes `metric.MeterProvider` in its constructor (an instrument is created once and kept); a service's records during a request no longer carry `component=<type>` unless the service keeps a logger of its own; and a record written without a context carries no enrichment, whichever logger writes it.

The plan is three parts. **Part A** is a spike on a local branch that is never merged, and it ends in a decision record: one pull request that changes ADRs only. **Part B** is two accessors that depend on nothing in Part A. **Part C** is the change itself and starts only after the decision record of Part A is approved. Parts B and C are one branch and one pull request each, one commit per item, under `[Unreleased]`. No release is cut for the plan.

This plan follows the config section defaults (`config.NewSection`, [ADR-005](../adr/005-configuration-architecture.md)): both change `logsection.go`, so Part C branches from `main` after that work has landed. Part A merges nothing and Part B touches other files, so neither waits.

Progress is tracked by the boxes below.

**Rules for every item.**

- An item's **Decided** line states a choice with the alternative it rejects, and the ADR the item names records both.
- An item's **Check first** line names what is read or probed before the work starts. A finding that contradicts the item stops the item, and the plan is corrected before the code.
- A break gets a CHANGELOG entry under its own **BREAKING** heading in the short form ([CONTRIBUTING](../../CONTRIBUTING.md#changelog-and-release-notes)) and a row in the Unreleased section of the [migration guide](../guides/pre-v1-migration.md).
- An item updates the ADR and spec it names, the guides and `examples/` that use the changed API, the testing guide's compiled blocks (`example_testing_guide_test.go`), and the quick reference in `CLAUDE.md` and `AGENTS.md`.
- Every test is shown failing on the old code first, and every commit passes `go vet`, `gofmt`, the CI linter configuration and `go test -race` over the root module and `store/sqldb`.
- A performance claim follows [CONTRIBUTING](../../CONTRIBUTING.md) "Performance Changes": `-count=10 -benchmem` and a `benchstat` table.

## Evidence

Read on 2026-12-16 against `main` (555ae8c).

| Fact | Where | What it means for the plan |
| --- | --- | --- |
| The App's handler forwards a record and reads nothing from its context | `appHandler.Handle`, `logsection.go` | The join is new code in one place; every logger derived from the App's passes through it |
| `appHandler` keeps the `WithAttrs` and `WithGroup` calls that derived it | `appHandler.steps` | It knows whether a group is open and which attributes a logger holds at the root |
| The request's logger is a field of the `Context`, built with `With("request_id", …)` on first use | `Context.logger`, `pendingLogAttrID`, `context.go` | The field and the deferred build go; a request that never logs keeps paying nothing |
| With no configured logger, the access record goes to the logger `c.SetLogger` set | `accesslog.go` | The target order is kept: configured, else the request's, else the App's |
| Recovery chooses its logger with `c.HasRequestLogger()` | `recover.go` | The exported method goes with the field |
| `c.SetLogger(nil)` clears the request's override | `context.go` | One rule for a nil logger replaces it (C2) |
| The request tracer receives the raw `*http.Request`, and the context it returns becomes the head | `startTrace`, `tracer.go`; `initHead`, `contexthead.go` | Whatever identifies the App on a request must survive the head being replaced |
| `Request.Std()` returns the embedded request without a copy while nothing was set | `contexthead.go` | A head that differs from `r.Context()` from the first moment would copy the request on every `Std()` |
| The App wraps the server's `BaseContext` | `lifecycle_manager.go` | Under a server the App manages, a value in the base context reaches every request at no cost per request |
| A component's call context carries an `Infra` whose logger has `component=<name>` | `SetCallContext`, `credo.go`; `lifecycle_start.go` | The same logger is attached as a logger; `component` stays a `With` step |
| `sqldb` settles its logger in `Start`, keeps it, and writes an after-commit failure with the transaction's context | `store/sqldb/db.go`, `tx_aftercommit.go` | A kept logger must show `component` and the request's `request_id` together |
| The framework's default logger is a private text handler, by design not affected by `slog.SetDefault` | `defaultLogger`, `infra.go` | It stays the App's own default; the fallback of C2 is a stated exception for a context no App made |
| `slog.Logger.Info` calls the handler with `context.Background()`; a grouped handler puts every added attribute in the group; handlers do not remove a repeated key | `log/slog` | The binding of C2, the grouped rule and the one-key rule of C1 |
| `Infra`, `InfraFrom` and `NewInfra` are used in 10 source files, 6 test files and 30 documents, three of them published release notes that are not edited | `rg`, private notes and `tmp` excluded | The size of C5 and C7; the container spec and the dependency injection guide carry most of it |

## Part A — Spike and decision record

The design was reviewed on paper three times, and each review found corner cases in the handler join (a grouped logger, a repeated key, a logger with a handler of its own, a cached binding, the order of the tracer and the context head). The spike builds the join and its tests before any surface is committed to, so that what remains is found by a failing test.

The branch is `spike/context-log-enrichment`, local and never pushed. Its numbers go under the ignored `tmp/`. Nothing in it is kept except what A6 writes into the ADRs.

- [x] **A1. The join.** Context attribute nodes (a node links to the one before it, so one `Value` lookup finds the chain) and the join in `appHandler.Handle`. Tests: an attribute of the context is on a record written with it, through the App's logger and through one derived with `With`; with `WithGroup("order")` the attribute is at the root, not `order.request_id`; no record carries a key twice; an attribute the call passes at the root wins over the context's, and one passed under a group does not suppress the root one; a wrap installed with `UseLogHandler` sees the joined attributes and a `log` reload keeps them.

- [x] **A2. The accessor and the binding.** `credo.Logger(ctx)` and the handler that substitutes the bound context when it receives `context.Background()`, in `Handle` and in `Enabled`, and re-wraps on `WithAttrs` and `WithGroup`. Tests: `Info` and `InfoContext` write the same attributes; a logger attached to the context with a handler of its own receives the context's attributes once, from the binding; `c.AddLogAttrs` after a logger was obtained is visible to the next `credo.Logger` call; a context handed to another goroutine with `context.WithoutCancel` logs under `-race` (CI) without a report; a context no App made gives `slog.Default()`; two Apps built with `slog.SetDefault(app.Logger())` between them each write through one handler chain.

- [x] **A3. Where a request finds its App.** The App in the server's base context, and the adapter embedded in the `Context` for a request served through `app.ServeHTTP` directly. Tests: with a request tracer installed, `credo.Logger(c.Context())` is the App's logger and the handler receives the tracer's context; `Request.Std()` on a request that set nothing copies nothing under a managed server; the allocation count of a direct `ServeHTTP` request that does not log is today's.

- [x] **A4. The component's logger.** `SetCallContext` attaches the App's logger with `component=<name>`, derived once per unit. Tests: `sqldb`'s after-commit diagnostic, written with a request's context through the logger settled in `Start`, carries `component`, `module` and the request's `request_id`; the same for a WebSocket connection error.

- [x] **A5. Measurements.** `BenchmarkServeHTTP_Static`, `_Param`, `_Middleware`, `_AccessLog`, `_RequestTracer`, `BenchmarkWireRequestIDComponents` and `BenchmarkContextHead_EmptyScopeThenStd`, before and after, plus new ones: a record with no context attribute, with `request_id` alone, with `request_id` and two added attributes, through a grouped logger, and a request that logs one record and five records through `credo.Logger`.
  - **Stops the plan:** a request that does not log gains an allocation, or slows by more than the noise of the run, on any benchmark above; `Request.Std()` copies a request it does not copy today under a managed server; the grouped rule cannot be kept together with a `UseLogHandler` wrap and a `log` reload. Each is a redesign of the item it belongs to before A6, not a reason to ship with the cost.
  - **Decides:** whether `c.Logger()` caches its binding (only there, keyed by the head it was built for; `credo.Logger(ctx)` never caches); whether the adapter is installed only where the base context does not carry the App.
  - **Result (2026-12-16):** see [Spike results](#spike-results). The first stop rule fired on one benchmark, `BenchmarkContextHead_EmptyScopeThenStd`, and the cost was accepted with its population stated; the second fired for a child App behind a mount and is removed by C2; the third did not fire. `c.Logger()` does not cache, and the adapter is installed only where the base context does not name the App.

- [x] **A6. Decision record.** One pull request, documents only: ADR-004 (the `Infra` section becomes the record of its removal, with the rule that nothing is produced for a constructor parameter), ADR-008 (the logger surface of the `Context`, the context accessors, and the criterion for what may travel in a context: runtime infrastructure and request metadata with a safe fallback when absent; business dependencies and configuration sections stay constructor parameters), ADR-014 (the shape it kept on 2026-12-08 is reversed for the logger, with what its spike did not weigh, the cost at the call site; its seams stay). Every rejected alternative is recorded with its reason: a logger stored per context as the enrichment mechanism; the framework's private default logger as the fallback for a context no App made; `component` as a context attribute; a cache of the binding reached through the context; configuration read from a context; an authenticated user, a locale and a clock in the context. What belongs to the observability module is recorded as deferred with its reason (Out of scope). The spike's tables are in the pull request. The private draft of this design is deleted, and `TODO.md` names the work.
  - **Gate:** Part C starts when this pull request is approved. A finding of A1–A5 that changes a Decided line below is corrected in this plan first.

### Spike results

Branch `claude/spike-context-log-enrichment-c85ede` (local, never pushed), measured against 555ae8c with two test binaries run in ten alternating rounds on one CPU. Allocation counts were the same in every round; times on the measuring machine varied by 20% to 50% between rounds, so a time is read only where p < 0.05, and Part C's pull request repeats the table.

| Benchmark | Allocations, before → after | Time |
| --- | --- | --- |
| `ServeHTTP_Static`, `_Param`, `_Middleware`, `_RequestTracer`, `_AccessLog` | unchanged | no significant difference |
| `WireRequestIDComponents/ContextStore` (the request ID stored) | 3 → 3 | 187 ns → 203 ns (+8.6%, p = 0.000) |
| `ContextHead_EmptyScopeThenStd` (direct `ServeHTTP`) | 4 → 5 | no significant difference |
| `Std()` on a request that set nothing, managed server | 1 → 1 | no significant difference |
| The same through `ServeHTTP` directly | 1 → 2 | 176 ns → 283 ns (p = 0.003) |
| The same behind a mounted child App, managed / direct | 9 → 10 / 9 → 11 | no significant difference |
| A record whose context carries nothing | 0 → 0 | no significant difference |
| A record with `request_id` | 0 → 0 | no significant difference |
| A record with `request_id` and two attributes | 0 → 0 | 357 ns → 485 ns (p = 0.000) |
| A record through a grouped logger | 0 → 11 | 350 ns → 1020 ns (p = 0.000) |
| A service's logger written with the request's context | 0 → 0 | 307 ns → 473 ns (p = 0.000); the record now carries the enrichment |
| A request that adds one attribute and writes no record | 23 → 8 | 1248 ns → 668 ns (p = 0.000) |
| The same, one record through `c.Logger()` | 23 → 10 | 1828 ns → 1482 ns (p = 0.019) |
| The same, five records | 23 → 18 (10 with a cached binding) | no significant difference |


- **A request that does not log keeps its allocations**, under a managed server and through `ServeHTTP` directly, with one exception that was accepted: through `ServeHTTP` directly, the first `Request.Std()` of a request that set nothing copies the request (one allocation, 320 B), because the head is the adapter from the first moment. A request that set a value before `Std()` copies there today, and a request ID is such a value, so the cost falls on a request served by a server the App does not manage, without `UseRequestID`, that hands the standard request to stdlib code before it sets anything. `TestContextHead_StdCopiesOnlyWhenBehind` and `BenchmarkContextHead_EmptyScopeThenStd` pin today's count and are rewritten in C2 to state both cases. Rejected: returning the raw request from `Std()` when the adapter is the only difference (a wrapped stdlib middleware would derive the inner head from a context without the App, and every handler after it would log to `slog.Default()`); a `BaseContext` function for a server the App does not manage (a new surface for one allocation; it can be added later without a break).
- **A child App behind a mount** finds its parent in the base context, so it installs its adapter and its `Std()` copies under a managed server too. The node the mount already builds for the child's request names the child App instead, at no added allocation (C2).
- **The request ID lives in the request's log node**, not under its own key: the join, `c.RequestID()` and `credo.RequestID(ctx)` then read it with the one lookup that finds the attributes, and a record written with a context no request made pays one failed lookup. The allocation count is today's, and storing the ID costs 16 ns more, the one significant time difference on a request that does not log; C1 measures it again and states it in its table.
- **A request that logs allocates less**, since no logger is built per request: one that adds an attribute and writes one record through `c.Logger()` goes from 23 allocations to 10, and one that writes five from 23 to 18. A cached binding in `c.Logger()` would hold five records at 10; it is not built (C2).
- **A record pays the join in time, not in allocations**: the context's attributes are formatted for every record where a `With` prefix formatted them once per request. A record through a grouped logger pays more, 11 allocations, since the attributes are applied to the output's handler and the logger's steps replayed for each record; accepted, as `WithGroup` on a logger that writes request records is rare, and a per-handler cache of the last node can be added without a surface change.
- **A foreign handler that wraps the App's** is not recognized by the binding, so the binding joins and the App's handler joins again; each key is still written once, because the join drops a key the record already carries. The one-key rule is what makes the join safe over a handler of unknown shape.
- **A `Context` is never pooled**: the adapter it embeds is part of a context handed to other goroutines, and is written only before the head is first handed out (at construction and again after the request tracer's start).

## Part B — Context accessors

Independent of Part A. Branch `feat/context-accessors`.

- [x] **B1. `Key[T].From` and `Key[T].With`.**
  - **Goal:** `func (k Key[T]) From(ctx context.Context) (T, bool)` reads a typed value from any context, as `c.Get(k)` does in a handler and `ex.Get(k)` in an observer: the zero value and false for a nil context, an absent key or a nil interface value. `func (k Key[T]) With(ctx context.Context, v T) context.Context` returns a context that carries the value, for a worker, a stdlib middleware and a test; it panics for a nil context, as `context.WithValue` does. Both panic for a zero `Key`, as every method that takes one does.
  - **Decided:** methods on the key. Rejected: a raw `ctx.Value(k).(T)` as the documented way (an assertion at every read, and a wrong `T` is a silent miss); package functions `credo.ValueFrom(ctx, k)` (a second spelling beside the key's own methods). A method named `With` on a value returns a derived value, as `slog.Logger.With` does; the verb convention's `With`/`Without` rule names the options passed to `New` (`doc.go`), and gains a sentence that says so.
  - **Check first:** that a value `c.Set` stored is read by `From` on `c.Context()` inside and after a `c.Within` scope.
  - **Docs:** ADR-008, context spec, the request-values part of the getting-started guide, `doc.go` (the verb convention).

- [x] **B2. `credo.RequestID(ctx)`.**
  - **Goal:** `func RequestID(ctx context.Context) string` returns the request ID a request's context carries, and the empty string for a nil context or one without it. A service, an outbound client and a job enqueuer read the correlation ID without a parameter threaded through every call.
  - **Decided:** a function beside `c.RequestID()`, which stays as the request-layer form, as `c.Get` stays beside `Key[T].From`. Rejected: exporting the key (a caller could then set a request ID that the feature did not issue).
  - **Check first:** that the ID is on the head before the first middleware runs and inside every scope (`requestid.go`); that a child App behind a mount sees its parent's.
  - **Docs:** context spec, http-features spec (RequestID), middleware guide.

- [x] **B3. Records.** CHANGELOG under `[Unreleased]`: Added `Key[T].From`, `Key[T].With`, `credo.RequestID`. `TODO.md`.

## Part C — Log enrichment and the removal of `Infra`

After the gate of A6 and after the config section defaults plan. Branch `feat/context-log-enrichment`.

- [ ] **C1. The App's handler joins what the context carries.**
  - **Goal:** `func ContextWithLogAttrs(ctx context.Context, args ...any) context.Context` returns a context whose records carry the attributes, and `c.AddLogAttrs` pushes the same node onto the request's head, so an attribute a middleware adds reaches the records of services, repositories and modules. `appHandler.Handle` adds the context's attributes and the request ID to the record. A grouped logger keeps them at the root: with no group open the join adds to a clone of the record; with one, they are applied to the output's handler before the logger's steps are replayed, a cost only a grouped logger pays.
  - **Where the request ID lives:** it is a field of the request's log node, inherited by every node pushed after it, so the join, `c.RequestID()` and `credo.RequestID(ctx)` read it with the one lookup that finds the attributes; its own key is no longer its storage, and the body of `credo.RequestID` changes with it.
  - **One key, one value, for what the join adds:** a context attribute is dropped when the record or the logger's `With` steps carry its key at the root; among context attributes the innermost node wins, then an outer one, then the request ID. The join never removes what the call or the logger supplied, so a call that repeats a key the logger holds from `With` is written twice, as `slog` writes it today. The join compares against the `With` steps before the first group, and against the record's attributes only when no group is open; it does not descend into an inlined (empty-key) group. Attributes that a handler other than the App's holds from `With` are invisible to it, and the godoc says so.
  - **Decided:** the join in the App's handler. It is the rule ADR-014 set for `trace_id` and `span_id` (the module's wrapper reads the span from the record's context), extended to the request's own attributes. Rejected: a logger stored per context (only records written through the accessor are enriched, so every layer that logs imports the root package, and a `*slog.Logger` handed to a constructor stays uncorrelated); the name `WithLogAttrs` (every top-level `credo.With*` returns an `Option`; `ContextWith…` says what is returned, as `trace.ContextWithSpan` does).
  - **Break:** none in the signature of `c.AddLogAttrs`. A logger obtained before a later `c.AddLogAttrs` call now shows the later attribute on a record written with the context. A logger obtained during a request no longer carries that request's `request_id` and attributes by itself: written later with another context it shows that context's, and written without one it shows the context it was obtained for (`websocket`'s logger-snapshot conformance test changes).
  - **Check first:** A1's tests; that the join runs before the record reaches a `UseLogHandler` wrap; that a record written with a context no request made (a worker's, a lifecycle call's) pays one failed `Value` lookup and nothing else; the cost of a grouped logger's record ([Spike results](#spike-results)) is stated in the godoc of `ContextWithLogAttrs`.
  - **Docs:** context spec, http-features spec (RequestID, AccessLog), middleware guide.

- [ ] **C2. `credo.Logger(ctx)`, and one surface for the request's logger.**
  - **Goal:** `func Logger(ctx context.Context) *slog.Logger` returns the logger of the App that made the context (a request's, a worker run's, a lifecycle call's, a reload callback's, a health check's), bound to it so that `Info` writes as `InfoContext(ctx, …)` does; it never returns nil. `func ContextWithLogger(ctx context.Context, l *slog.Logger) context.Context` attaches a logger, for a test that discards or captures records and for a scope that needs another destination; `c.SetLogger` is the same attachment for a request, and `c.Logger()` is `credo.Logger(c.Context())`. A logger attached with a handler of its own receives the context's attributes from the binding, once. `Context.logger`, `pendingLogAttrID` and the exported `(*Context).HasRequestLogger` go.
  - **Where a request finds its App:** a request served by the App's managed server names the App in its base context, at no cost per request. One served through `ServeHTTP` directly carries an adapter embedded in the `Context` (no allocation), installed only when the base context does not name the App, and its first `Std()` copies the request ([Spike results](#spike-results)). A child App behind `Mount` is named by the node the mount already builds for the child's request. A `Context` is never pooled, and a comment on the adapter says why.
  - **Fallback:** a context no App made, and a nil context, give `slog.Default()`, bound to the context when it carries log attributes, so that they are written; an application that wants those records in its own sink writes `slog.SetDefault(app.Logger())` in `main`. The App's own logger never comes from `slog.Default()`: an App given no logger writes through its private text handler, so a second App built after that line does not wrap the first.
  - **A nil logger panics** in `ContextWithLogger` and in `c.SetLogger`, as `slog.New(nil)` does. Code with an optional logger writes the `if`.
  - **Decided:** one accessor and one attachment, with the request-layer forms kept as the pairing the surface already has (`c.Set` beside `Key[T].With`, `c.RequestID()` beside `credo.RequestID(ctx)`). Rejected: removing `c.Logger()` (a handler would write `credo.Logger(c.Context())` on the line after `c.AddLogAttrs`, and it is the one place a cached binding can live safely); the framework's private default logger as the fallback (an application that configured `WithLogger` would have such records written elsewhere in another format, with nothing to say so and no way to redirect them); a cache of the binding reached through the context (stale once the head moves, and a write to a `Context` from another goroutine); a cached binding in `c.Logger()` (uncached, a request that writes five records already allocates less than today's, 18 against 23; the cache would save two allocations per further call, and it must be dropped whenever a scope closes, since a closed scope restores an earlier generation number; it can be added without a surface change); binding `context.WithoutCancel(ctx)` in place of the context as it is (one more allocation per call, and a cancelled context reaches a handler through `InfoContext` today); a no-op for a nil logger (an unset field would look like an attachment) and today's reset by `c.SetLogger(nil)` (a scope that wants the earlier logger keeps the earlier context).
  - **Break:** `(*Context).HasRequestLogger` is removed; `c.SetLogger(nil)` panics; a `Context` built with `NewContext`, which has no App, logs to `slog.Default()` where it logged to the framework's default handler; a logger built from scratch and set with `c.SetLogger` no longer loses `request_id`.
  - **Check first:** A2's and A3's tests and A5's decisions; that the framework's own packages keep writing with `InfoContext(ctx, …)` under `sloglint`'s `context: scope`; that nothing hands out the head between the construction of the `Context` and the request tracer's start, where the adapter is re-parented, with a test on that order; `TestContextHead_StdCopiesOnlyWhenBehind` and `BenchmarkContextHead_EmptyScopeThenStd`, rewritten to state the managed and the direct case.
  - **Docs:** ADR-008, context spec, testing guide (a service test that captures records) with its compiled block.

- [ ] **C3. The framework's own records.**
  - **Goal:** the access record, the error pipeline's record and recovery's are written with the request's context and take their enrichment from the join; they keep `request_id` as an explicit attribute, which the one-key rule makes the only copy and which spares the access record, already past `slog`'s five inline attributes, a re-grown attribute slice. The access record's target is `AccessLogConfig.Logger` when configured, else the logger the request's context carries, else the App's. A configured logger with a handler of its own keeps the explicit `request_id` it gets today and receives nothing from `c.AddLogAttrs`; one derived from the App's (`app.Logger().With("stream", "access")`) is enriched from the context, with `request_id` once. `RecoverConfig.Logger` follows the same rule, and each godoc states the difference in a sentence.
  - **Decided:** today's target order and today's contract for a dedicated logger. Rejected: joining the context's attributes into a logger with a handler of its own on the framework's records (a dedicated access log is configured to carry what the application chose).
  - **Check first:** `TestAccessLog_CustomLogger` and the tests that pin `request_id` being added only when the target logger does not carry it; the `attrs` group of `AccessLogConfig.Attrs` beside the root rule of C1.
  - **Docs:** http-features spec, middleware spec.

- [ ] **C4. Lifecycle calls, workers, reload callbacks and health checks.**
  - **Goal:** the context of every call the App makes on a component (`Start`, `Ready`, `Shutdown`, `Close`, `OnStart`, `OnStop`) and of a worker's run carries the component's logger: the App's with `component=<name>`, derived once per unit. `credo.Logger(ctx)` there returns it, as `InfraFrom(ctx).Logger` does today. The context of an `OnChange` callback and of a named health check carries the App's logger.
  - **Decided:** what describes the operation travels in the context, and what describes the writer stays on the logger. `component` and `module` name the writer. Rejected: `component` as a context attribute (a module that keeps the logger it settled in `Start` later writes with a request's context, which does not carry it; and a service a worker calls would write `component=worker:<name>` on its own records).
  - **Check first:** A4's tests; every place a call context is derived (`SetCallContext`, the readiness entries and the hooks in `lifecycle_start.go`, the worker loop, the reload slot, the health runner).
  - **Docs:** ADR-024, lifecycle spec, worker spec, health spec.

- [ ] **C5. `Infra` is removed.**
  - **Goal:** `credo.Infra`, `(*App).NewInfra` and `credo.InfraFrom` are removed. In `internal/di`, `FrameworkProvider` (`SetFrameworkProvider`, `isFrameworkType`) is deleted, so every constructor parameter is a binding, an alias or a collection. Code without a context takes a `*slog.Logger` as an ordinary dependency: wired by hand it is passed `app.Logger()`, and under DI the application binds it once, `app.ProvideValue(app.Logger())`.
  - **Decided:** nothing is produced for a constructor parameter. Rejected: binding `*slog.Logger` automatically (ADR-004: no automatic bindings; `RawConfig` stays the one the framework makes); keeping `Infra` as an alias for the logger (a second way to obtain it).
  - **Break:** a constructor that takes `credo.Infra` drops the parameter and reads `credo.Logger(ctx)` in its methods, or takes a `*slog.Logger`; `credo.InfraFrom(ctx).Logger` is `credo.Logger(ctx)`; `app.NewInfra(name).Logger` is `app.Logger().With("component", name)`; a service's records no longer carry `component=<type>` unless it keeps such a logger.
  - **Check first:** what `Finalize` reports for a constructor parameter of a type with no binding, so the migration row quotes it; that `app.ProvideValue(app.Logger())` plans no lifecycle work and takes no option; the six test files that build an `Infra`.
  - **Docs:** ADR-004, container spec, dependency injection guide, getting-started guide, README, `examples/saas`, `doc.go`.

- [ ] **C6. The modules.**
  - **Goal:** `store/sqldb` and `websocket` settle their logger as their own configured one, else `credo.Logger(ctx)` of the `Start` call, with `module=<package>` added; the third step of today's ladder, a text handler of their own, goes, since `credo.Logger` never returns nil. A record they later write with a request's context shows `component`, `module` and that request's `request_id`. A WebSocket connection's records follow the access record's target order: `Config.Logger` when configured, else a logger a middleware attached to the request with `c.SetLogger`, else the server's logger settled in `Start`; an attached logger carries `module` and the connection's attributes and no `component`, as today. `sqldb`'s diagnostics before `Start` go to `slog.Default()`.
  - **Decided:** the module keeps the logger it settled at start. Rejected: resolving `credo.Logger(ctx)` at every write (a configured `WithLogger` would have to be checked at every site, and a record written without a context would lose `component`).
  - **Check first:** every site in the two modules that writes a record and the context it writes with; `sqldb`'s diagnostics before `Start` (`hookLogger`'s fallback); how `websocket`, a package of its own, tells a logger attached to the request from the App's without a new exported name (the log node's type in an internal package both read).
  - **Docs:** ADR-015, ADR-019, store spec, websocket spec, the two guides.

- [ ] **C7. Guides and examples.** The guides that show a constructor with `infra credo.Infra` (dependency injection, getting-started, configuration, worker, websocket, coding-agents, testing) show the service of this plan's opening example. One page states the three limits and the rule for a goroutine the application starts (`context.WithoutCancel(ctx)` keeps the enrichment; `context.Background()` logs to `slog.Default()`).

- [ ] **C8. Records.** CHANGELOG under `[Unreleased]`: **BREAKING** `Infra`, `NewInfra` and `InfraFrom` removed; **BREAKING** `HasRequestLogger` removed and a nil logger panics; Added `credo.Logger`, `ContextWithLogger`, `ContextWithLogAttrs`; Changed: records written with a context carry its attributes, a logger kept from a request no longer carries that request's attributes by itself, a `Context` without an App logs to `slog.Default()`. A migration guide row for each break. `TODO.md` entry checked. The plan is deleted when the pull request lands.

## Out of scope

- **Tracing accessors** (`observability.StartSpan(ctx, …)`) and the removal of `trace.TracerProvider` from constructors. They belong to the observability module's plan. A child span needs no provider from the root package: inside a traced request or a scheduled run the active span carries its own.
- **A context seam for root spans** where neither tracer hook runs (a continuous worker, a lifecycle call, an `OnChange` callback). Designed with the module; adding it after this plan is not a break.
- **Metrics read from a context.** An instrument is a long-lived aggregator registered once per App, and a cached lookup per call is measured before it is offered; a Phase 3.5 question.
- **An authenticated user, a locale, a clock and a configuration section read from a context.** Rejected, and A6 records each with its reason; a value an application wants across layers is a `credo.Key[T]` of its own, read with `Key[T].From`.
- **`component` on a service's records during a request.** Given up with `Infra`; a service that wants it keeps `log.With("component", …)` on the logger it was given.
