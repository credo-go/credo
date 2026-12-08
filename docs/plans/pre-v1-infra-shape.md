# Pre-v1 `Infra` Shape and Telemetry Seams

This plan settles the last open question of the pre-v1 reshaping: the shape of `credo.Infra` for the observability release, and with it the parts of the root surface that tracing and metrics need before v1 freezes them. Four v1 Gate items depend on that decision: the `Infra` shape, the form of the tracing wrap, whether `httpclient`'s manual `traceparent` API stays, and what `Exchange` carries for OpenTelemetry's HTTP server conventions. A fifth decision, a stable event identity for framework log records, was deferred to the same adapters.

The decision is made by writing the code that will consume it, not by designing interfaces first. ADR-014 removed the speculative `Infra.Metrics` and `Infra.Tracer` fields for that reason, and the question names its two consumers: the real OpenTelemetry and Prometheus adapters, and a business service that measures a step of its own. An HTTP span that ends with the response and a step inside a service are different needs; an `Infra` shaped by the first alone would freeze the wrong type.

The candidate the consumers test first: `Infra` stays logger-only, and an observability module binds the OpenTelemetry tracer and meter providers and the Prometheus registry as ordinary values, so a service that measures a step takes the provider it needs as a constructor dependency, in its native types, and the root package's module allowlist (ADR-002) does not change.

The candidate reverses a recorded rule. ADR-004 states that infrastructure many constructors need is never a binding, and that metrics or tracing given to constructors arrive as `Infra` fields, not as types to resolve; its rejected alternatives defend the one-field carrier as the place a second piece of infrastructure will arrive. If Part A accepts the candidate, ADR-004 records the rule's revision with its reason, and the carrier's own reason for existing — a scoped logger kept apart from the application's `*slog.Logger` bindings, and room for a field added after v1 — is stated for what it is, not as a promise that telemetry will fill it.

The plan has two deliveries:

- **Part A**: the deciding consumers, written on a spike branch that is never merged, and the decision they lead to, recorded in ADR-014 and approved by the maintainer before Part B starts. Part A's only pull request is documentation.
- **Part B**: the root surface the decision requires before v1, each item conditional on Part A's outcome as stated.

The observability module itself (exporters, OTLP push beside the Prometheus pull endpoint, SQL statement spans, reload metrics, the test exporter) is a later plan. It can ship on either side of v1.0.0, since what v1 freezes is the root surface Part B settles.

Progress is tracked by the boxes below.

**Rules for every item.**

- An item's **Decided** line states a choice with the alternative it rejects, and the ADR the item names records both. In Part A the line states the candidate under test and the criterion that accepts or rejects it.
- An item's **Check first** line names what is read or probed before the work starts. A finding that contradicts the item stops the item, and the plan is corrected before the code.
- The spike's findings are recorded in ADR-014 with their evidence (a measurement, a probe, a compiled example). The spike branch is deleted once the record lands; nothing on it is merged.
- A Part B break gets a CHANGELOG entry under its own **BREAKING** heading in the short form ([CONTRIBUTING](../../CONTRIBUTING.md#changelog-and-release-notes)) and a row in the Unreleased section of the [migration guide](../guides/pre-v1-migration.md).
- A Part B item updates the ADR and spec it names, the guides and `examples/` that use the changed API, and the quick reference in `CLAUDE.md` and `AGENTS.md`.
- Every Part B test is shown failing on the old code first, and every commit passes `go vet`, `gofmt`, the CI linter configuration and `go test -race` over the root module.
- An item that touches the request path carries a benchstat table in the pull request ([CONTRIBUTING](../../CONTRIBUTING.md#performance-changes)), with tracing unconfigured and configured.

## Part A: The deciding consumers

- [x] **A1. An experimental adapter module that binds the native providers.**
  - **Goal:** a module of its own beside `store/sqldb`, so the root package links nothing new, that builds an OpenTelemetry `TracerProvider` and `MeterProvider` and a Prometheus registry, binds them as ordinary values, and owns their teardown as components: the last flush is bounded by the shutdown deadline, and an unreachable collector is logged and never delays a request. Unconfigured, it installs a provider that samples nothing. An application installs it with one call or one `credo.Module`; the providers, the components, the tracing wrap, the log handler, the observers and the `/metrics` route are the module's to register, not a list of calls in the application's `main`.
  - **Decided (candidate):** *native types bound as values.* A service that measures a step declares `trace.TracerProvider` or `metric.MeterProvider` as a constructor parameter. The candidate fails if a consumer in A3 cannot be written without a Credo-owned carrier, if binding the providers needs a root change other than the seams Part B lists, or if the installation cannot be one call.
  - **Check first:** how a component built outside the root reaches the App's logger (`credo.InfraFrom` in `Start` and `Shutdown`); whether the OpenTelemetry SDK's and the Prometheus client's own module graphs fit the wrap + pin policy (ADR-002) and the release gate's replace-free consumer check; the maturity label an experimental module carries; what the root package would link if it imported only OpenTelemetry's API packages (`go.opentelemetry.io/otel/trace`, `otel/metric`) and not the SDK, counted with `go list -deps`.
  - **Evidence:** the module builds and its components start and stop through the real lifecycle; the root's `TestImportBoundary_RootPackageGraph` is unchanged; the API-only dependency count, recorded in ADR-014 as the measured reason the root takes no OpenTelemetry type, or as the reason it may.

- [x] **A2. The tracing wrap.**
  - **Goal:** one span per request, named `<METHOD> <route-template>`, that covers routing time and the router's own 404 and 405, is named once `c.Route()` is known, and ends with the final status. An observer of the final response finds it in `Exchange.Context()`, since the wrap that put it there encloses the observers. A health probe gets no span.
  - **Decided (candidate):** three forms are written and compared on the spike branch:
    - an outer user tier that runs before the framework features (the request ID among them, `executor.go` `runRequest`) and opens the span, with an observer that names and ends it from the final `Exchange`;
    - a root seam with two ends and standard-library types that the module fills: called once at `execute`'s entry, it returns the context the request's head starts from and a function `execute` calls after the observers with the final `Exchange`;
    - a span opened when the router has matched, given the request's entry time as its start, so the route is known when it is created: it covers routing time and can leave a probe untraced, but a `PreRouting` middleware's spans cannot be its children.

    Each form is one hook, not a ranked registry. The criteria: the span encloses the request ID, decompression and the observers; a health probe gets no span, and the form shows how (the route's meta, the path, or the sampler, given that the route is unknown before the match); the module needs no access to unexported state; an unconfigured App pays nothing measurable (benchstat on the request path); a panic in the hook is isolated as an observer's is, and never fails the request; the form cannot be used to reorder the framework features.
  - **Check first:** the fixed order of `executor.go` (`execute`, `runRequest`, `finishRequest` and the observers it runs) and where a context set before the request ID would have to live so that `c.Context()` and `Exchange.Context()` carry it; how `c.Within` scopes behave when the outermost context is replaced; whether `PreRouting` already suffices for any of the criteria; how the health routes are told apart before the match.
  - **Evidence:** the three forms on the spike branch with the same span test (unmatched path, matched route, health probe, panic recovered, a panic in the hook, client disconnect at 499, drain deadline at 503), and the benchstat tables.

- [x] **A3. A business service that measures a step of its own.**
  - **Goal:** the second consumer. A service whose constructor creates its instruments once — a counter and a duration histogram per business operation — and whose method opens a child span of the request's span around a repository call, with the histogram's buckets chosen in its native unit. Beside it, telemetry where no HTTP exchange exists: a scheduled worker's run as one span, a continuous worker with none for its lifetime, and a database's pool statistics as observable instruments (`sqldb.DB.Stats`).
  - **Decided (candidate):** the providers reach the service as constructor dependencies; `Infra` carries the logger alone. The candidate fails if a constructor needs the request's span without a context to take it from, or if the worker and the database cannot be instrumented without a field on `Infra`. Its costs are shown in code, not argued: the constructor's signature with its two extra parameters and the `error` result that creating an instrument adds; the service's unit test, which builds it with no-op providers; and a reusable domain module that takes a provider, installed in an App without the observability module, with what `Finalize` reports there and what the application must bind instead.
  - **Check first:** where a worker run's context comes from (`CurrentWorkerRun`) and whether a span can be its parent; that `internal/worker/runner.go` has no hook around a run, and that `policy.afterRun` receives the loop's context and not the run's, so a `worker failed` record cannot carry the run's span today; how `sqldb`'s Bun query hooks would open a statement span inside a transaction (`db.Conn(ctx)`).
  - **Evidence:** the service, its unit test, the domain module, the worker and the database instrumented on the spike branch, with an in-memory exporter asserting the span tree and the metric points; for the worker, a span per run opened by a root seam and one opened by the application wrapping its run function, compared on what each asks of the application.

- [x] **A4. Log records and traces.**
  - **Goal:** a JSON record written inside a span carries `trace_id` and `span_id`, and a record emitted inside a span is also recorded on it as a span event, through a `slog.Handler` wrapper the module provides, so `Infra` does not change. The wrapper works with the App's own logger, the one the `log` section builds and a reload reconfigures included.
  - **Decided (candidate):** *the handler reads the span from the record's context.* It works only for records written with a context (`InfoContext` and the like). The candidate is accepted if the framework's records about a request are written with the request's context, or can be without a break; the gaps are listed, the application's own `Info` calls through `c.Logger()` among them.
  - **Check first:** which framework records about a request are written without a context today (the error pipeline, recovery, the access log, the observer panic line, the worker's `worker failed`); `resolveLogger` in `logsection.go`, which reads no `log` section when `credo.WithLogger` is given and builds an unexported handler that nothing outside the root can wrap when it is not, so today an application keeps either the live `log` section or a wrapped handler; where the OpenTelemetry log bridge for `slog` takes a record's event name from, since the log data model carries it as a field of the record and not as an attribute.
  - **Evidence:** the handler on the spike branch, wrapping the live `log` section's handler through the seam it needs; the list of framework records it cannot reach; the event-name key the bridge maps, tried with the real bridge.

- [x] **A5. The questions any carrier answers, answered for this one.**
  - **Goal:** each question a telemetry carrier must answer gets a recorded answer from the code of A1–A4: span kind and links (a consumer span is a child of the producer's trace with a link kept for fan-out); per-metric bucket boundaries; observable instruments; header propagation for `httpclient` and for message headers; the attribute model, given that `slog.Attr` is lossy as a shared type (no slice kind, `Uint64` past `int64`, `Duration`, `Time`, `Group`, `LogValuer`); the unconfigured cost, given that attributes passed variadically through an interface method escape to the heap even for a no-op implementation; and the server span's `error.type`, given that a span records an error's type and its classified code and never its message: whether `Exchange.ErrorCode`, or the status where there is none, is the value, or an observer needs the error itself.
  - **Decided (candidate):** native OpenTelemetry attributes, never `slog.Attr`, wherever an attribute crosses into telemetry.
  - **Check first:** for `httpclient`, that the trace transport's span IDs correspond to no recorded span, and that the logging transport, outside the trace transport in the chain, logs the trace ID of a `TraceContext` the request's context carries but not of a root the trace transport generates.
  - **Evidence:** a short answer per question in ADR-014, each pointing at the spike code or measurement it rests on.

- [x] **A6. The decision, recorded and approved.**
  - **Goal:** ADR-014 states the `Infra` shape v1 freezes, the form of the tracing wrap, the seams for the log handler and the worker run, what `Exchange` gains for the HTTP server conventions, whether `httpclient`'s manual `traceparent` API stays, and the event-identity rule, each with the alternatives it rejects. ADR-004 records the revision of its rule that telemetry reaches constructors as `Infra` fields, if the candidate is accepted. `TODO.md`'s v1 Gate item for the `Infra` shape is checked, and the items Part B implements are restated there.
  - **Decided:** *the maintainer approves the record before Part B starts.* Part B's items below are rewritten from the record if it departs from the candidate.
  - **Docs:** ADR-014, ADR-004 (the `Infra` carrier), ADR-010 (the wrap's place among the tiers), ADR-023 (the worker run), `TODO.md`. One documentation pull request.

## Part B: The root surface v1 freezes

Each item states the outcome of Part A it assumes. An item whose assumption fails is rewritten from ADR-014 before its code.

- [ ] **B1. `Infra` stays logger-only for v1.** *(Assumes A1 and A3 accept the candidate.)*
  - **Change:** the godoc of `credo.Infra` and `NewInfra` states that telemetry is reached through the observability module's bound providers and says no more that fields will be added. The keyed-literal guard stays, so a field added after v1 remains additive.
  - **Break:** none.
  - **Docs:** ADR-004 (the rule on infrastructure bindings and the carrier's reason, as A6 recorded them), the dependency-injection guide, `doc.go`.

- [ ] **B2. The tracing wrap seam.** *(Form from A2.)*
  - **Change:** the root hook with two ends ADR-014 chose: registered once, misuse panicking at registration as every `Use*` registration does, called at the executor's entry before the request ID with the request as `net/http` delivered it, returning the context the head starts from and an end function called after the observers with the final `Exchange`; a panic in either end contained as an observer's is; the health routes' paths never passed to it. An unconfigured module installs no hook.
  - **Tests:** the span encloses the request ID and the observers; an unmatched path, a matched route, a recovered panic, a 499 and a drain-deadline 503 each end the span with their status; a health probe gets none; a panicking hook leaves the response intact; a second registration panics; an App without the hook runs the old path.
  - **Docs:** ADR-010 (the order of the executor), the HTTP features spec, the middleware guide; CHANGELOG under Added.

- [ ] **B3. What `Exchange` carries for the HTTP server conventions.** *(From A5.)*
  - **Change:** the accessors the conventions read that `Exchange` lacks — the scheme, the host, the protocol version, the transport peer's address and port (`network.peer.address`, where `RemoteAddr` returns the client address `RealIP` derives, `client.address`), the request and response headers a span records — added as read-only methods that return a header's values by name, read from the request when the observer calls them, so the exchange stays immutable. The `error.type` source is the one A5 chose: no accessor if it is `ErrorCode` or the status.
  - **Break:** none if additive; a renamed accessor is a break under its own heading.
  - **Docs:** ADR-010 (observers), the HTTP features spec; CHANGELOG under Added; the `TODO.md` design question closed.

- [ ] **B4. `httpclient`'s manual `traceparent` API.** *(From A5's propagation answer.)*
  - **Change:** removed, as ADR-014 decided, in favour of the module's propagating transport: `TraceContext`, `TraceContextFromRequest`, `SetTraceContext`, `GetTraceContext`, `NewTraceTransport` and `WithTracePropagation` go; OpenTelemetry's no-op tracer keeps trace-ID continuity without the SDK.
  - **Break:** the removal, if chosen, under its own heading with a migration row.
  - **Docs:** ADR-014, the httpclient spec; the v1 Gate item closed.

- [ ] **B5. A stable event identity for the framework's machine-read records.** *(Rule from A6; key from A4.)*
  - **Change:** the access record and the worker's `worker failed` line gain `otel.event.name` (`credo.http.access`, `credo.worker.failed`), the semantic conventions' attribute for a destination with no event-name field; the `otelslog` bridge maps no attribute to the record's event name, so the module's log export maps this one. Plain diagnostics get none. The key is added; nothing is renamed.
  - **Break:** none.
  - **Docs:** ADR-014, the HTTP features spec (the access record), the worker spec; CHANGELOG under Added.

- [ ] **B6. A seam for wrapping the App's log handler.** *(Form from A4; dropped if A4 needs none.)*
  - **Change:** one registration on the App, made by the module so installation stays one call, that wraps the handler the App's logger writes through, the live `log` section's and `WithLogger`'s included; the App's logger writes through a handler that applies the wrap to every logger already derived from it, as the `log` section's handler applies a new format, so a reload's new level and format reach the wrapped handler.
  - **Tests:** a wrapped handler sees the records of the App's logger and of a component's scoped logger; a reload that changes the level or the format applies through the wrapper; with `WithLogger` the wrapper wraps the given logger's handler.
  - **Break:** none.
  - **Docs:** ADR-005 (the `log` section), the configuration guide; CHANGELOG under Added.

- [ ] **B7. The worker run seam.** *(From A3; dropped if the application wrapping its run function is chosen.)*
  - **Change:** a hook around each run of a worker that gives the run its span, and the run's context, not the loop's, passed to what reports the run's outcome, so the `worker failed` record carries the run's span. The engine in `internal/worker` stays free of Credo imports; the hook is reached through the root's registry.
  - **Tests:** a scheduled worker's run is one span ending with its outcome, a timed-out run included; a continuous worker gets no span for its lifetime; the `worker failed` record carries the run's trace and span IDs; a worker without the hook runs the old path.
  - **Break:** none.
  - **Docs:** ADR-023, the worker spec and guide; CHANGELOG under Added.

- [ ] **B8. Records written with their context.**
  - **Change:** the framework records A4 listed as written without the request's or the run's context are written with it, unless a record needs a break, which then gets its own item. The guides, `examples/saas` and `coding-agents.md` write an application's records with `InfoContext(c.Context(), …)` and the like, and the CI linter configuration gains the `sloglint` rule that requires a context where one is in scope, applied to the repository's own code.
  - **Break:** none.
  - **Docs:** the logging sections of the guides, `coding-agents.md`, `.golangci.yml`.

## Not in This Plan

- **The observability module's features:** OTLP push beside the Prometheus pull endpoint, SQL statement spans with literal values written as placeholders, spans for outbound HTTP attempts, cache calls and mail, reload metrics (ADR-020), and the test exporter that fails a test when a planted marker value reaches an exported span. They follow the decision in a plan of their own and may ship after v1.0.0.
- **Span links for message consumers.** The pubsub release (Phase 4.1) owns them; A5 records only the rule they follow.
