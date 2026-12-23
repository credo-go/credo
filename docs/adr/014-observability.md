# ADR-014: Observability

**Status:** Accepted; tracing and metrics implemented in the `observability` module, with the spans of outbound calls, SQL statements and networked caches **Date:** 2026-03-01 **Depends on:** ADR-004, ADR-010 **Related:** ADR-001, ADR-002, ADR-009 **Specification:** [Observability module](../specs/observability.md), [HTTP features](../specs/http-features.md#observability-contract), [HTTP client](../specs/httpclient.md#trace-propagation), [DI container](../specs/container.md) **Guide:** [Observability guide](../guides/observability.md), [Middleware guide](../guides/middleware.md)

## Context

Credo targets enterprise applications, where structured logs and request correlation are baseline production needs and distributed tracing and metrics follow close behind. Logging needs only the standard library (`log/slog`), so it can be part of the root framework. Tracing and metrics need fast-evolving external libraries (OpenTelemetry, Prometheus), whose integration surface is only known once a real adapter exists. An exporter that records a metric with the span's exemplar keeps the request's context past its observation of the final response, so the record it observes carries that context and reads the request's values as the Context does.

## Decision

Credo treats observability in two layers:

1. **Implemented logging baseline.** Structured `slog` logging, panic recovery diagnostics, server-error (5xx) logging by the centralized error pipeline ([ADR-009](009-handler-and-error-handling.md)), `http.Server` error bridging and the logger a record's context selects (`credo.Logger(ctx)`) are part of the root framework and ready by default. The App's logger is the one given with `credo.WithLogger`, else one built from the configuration's `log` section (`log.level`, `log.format`; a text handler on stderr at Info when the section is absent), which a reload applies to the logger and to every logger derived from it ([ADR-005](005-configuration-architecture.md#the-default-logger-is-configured-the-log-section)). Request ID propagation and access logging are explicit features (`app.UseRequestID`, `app.UseAccessLog`; [ADR-010](010-middleware-architecture.md#built-in-http-feature-configuration-criterion)): neither enables the other, and leaving access logging out never silences framework or application diagnostics. The access-record contract lives in the [HTTP features spec](../specs/http-features.md#observability-contract); access-record level and filtering are decided in [ADR-010](010-middleware-architecture.md#access-log-filtering). Outbound trace continuity is the observability module's: its OpenTelemetry transport, passed to `httpclient.New` with `WithBaseTransport`, gives each attempt a span and its `traceparent`; `httpclient` writes none of its own ([httpclient spec](../specs/httpclient.md#trace-propagation)).
2. **Telemetry in a module of its own.** Credo deliberately exposes no public metrics or tracing carrier interfaces, no no-op providers and no carrier fields for them. Shipping `Metrics`/`Tracer` fields and their root-package interfaces before a real OpenTelemetry or Prometheus adapter exists would freeze placeholder interfaces, forcing the eventual implementation to conform to guesses rather than to real adapter needs. Tracing and metrics are designed against real adapters in the observability release ([TODO.md](../../TODO.md#35-observability-observability)), which covers:
   - OpenTelemetry trace provider wiring
   - OpenTelemetry propagators and span creation for server and outbound requests, which supersede httpclient's manual `traceparent` API (The telemetry seams v1 freezes)
   - SQL query trace hooks
   - a Prometheus metrics registry and request metrics
   - reload metrics: a counter by result and a duration histogram ([ADR-020](020-reload-and-partial-config-reload.md#observability))
   - telemetry-wide cost guardrails, sampling and no-op defaults based on the real adapters (distinct from the access log's `MinLevel`/`ResultFilter`)

When tracing and metrics land, they follow the wrap + pin strategy ([ADR-002](002-code-acquisition-strategy.md)): OpenTelemetry and Prometheus remain external, version-pinned libraries in a module of their own, and the root package imports none of their packages, the API included. No framework carrier reaches a constructor, and the root gains the seams the module needs (The telemetry seams v1 freezes).

### Observers read the request's values

An observer of the final response ([ADR-010](010-middleware-architecture.md#observers-of-the-final-response)) reads the request's values as the Context does. `Exchange.Context()` returns the request's context head as it stands when the response is final: the values set through `c.Set`, read with `Value` and their keys, and a span that a wrap enclosing the observers put there, from which the OpenTelemetry SDK takes exemplars when a metric records through that context (`Record(ctx, …)`). The head is made of immutable nodes, so an exporter may keep it beyond `Observe`; it is cancelled when the request ends. `Exchange.Get(key)` reads a typed key's value from the head, `(T, bool)` as `c.Get` returns it, with `T` inferred from the key, so an observer reads a value without a type assertion. The user is read with `Exchange.GetUser[T]`, as on the Context, since its key stays unexported ([ADR-012](012-authentication-and-authorization.md)). The span there is put by the root hook that encloses the observers (The telemetry seams v1 freezes).

The record is checked against its real consumers before v1: until the observability release, the access log is the only consumer of `Observer` and `Exchange`, and the OpenTelemetry and Prometheus adapters written for that release's decision run on them before the stability window opens, so a change they need lands before v1 freezes the record.

Rejected:

- **Reading a value only through `ex.Context().Value(key)`:** a type assertion where the handler's `c.Get` needs none, for a record that already reads the user through a method.
- **Typed keys alone, without the context:** a metrics observer would have no context to record through, so the OpenTelemetry SDK, which takes the span for an exemplar from that context, would attach none.

### The telemetry seams v1 freezes

The shape was decided by writing its two consumers first, on a spike that is not part of the code base: an adapter module that builds the OpenTelemetry tracer and meter providers and a Prometheus registry, and a business service that measures a step of its own, beside a scheduled worker and a database instrumented where no HTTP exchange exists. The evidence below was measured on that spike (2026-12-08, OpenTelemetry Go v1.48.0, Prometheus client v1.25.0, `otelslog` v0.21.1, Go 1.27.3).

**No carrier for telemetry.** Telemetry reaches a constructor as OpenTelemetry's own provider interfaces, `trace.TracerProvider` and `metric.MeterProvider`, which the observability module binds as ordinary values: the SDK providers are bound as themselves, so each is a component whose `Shutdown` flushes under the drain deadline, and each interface is an `Alias` of its provider. A service declares the provider it needs beside its other dependencies and creates its instruments once:

```go
func NewOrderService(tp trace.TracerProvider, mp metric.MeterProvider, repo OrderRepo) (*OrderService, error)
```

Its costs are the two parameters and the `error` result that creating an instrument adds. Its unit test builds it with OpenTelemetry's no-op providers (`trace/noop`, `metric/noop`). A reusable domain module that takes a provider, installed in an App without the observability module, fails `Finalize` with `*OrderService → trace.TracerProvider (not registered); provide trace.TracerProvider before Finalize`, and the application binds the no-op providers instead (`app.ProvideValue[trace.TracerProvider](noop.NewTracerProvider())`). A request's span reaches the service through the `context.Context` its method takes, so the service's span is a child of the request's (verified with an in-memory exporter). A scheduled worker's run and a database's pool statistics need no carrier either: the pool statistics are observable instruments registered by a component that `app.Manage` builds from the database and the meter provider, whose `Shutdown` unregisters the callback.

The root package takes no OpenTelemetry type. Importing only the API packages (`go.opentelemetry.io/otel/trace`, `otel/metric`) would add four modules to the root graph — `otel`, `otel/trace`, `otel/metric` and `cespare/xxhash/v2` — and eleven packages, `semconv` among them, under a library that releases monthly; the root's allowlist ([ADR-002](002-code-acquisition-strategy.md#what-lives-in-the-root-package)) stays as it is. This revises [ADR-004](004-dependency-injection-and-infra.md#no-automatic-bindings)'s rule that telemetry would arrive as fields of a framework carrier: the providers are the application's bindings, made by a module the application installs, and nothing is bound automatically.

**No carrier for the logger either.** The spike above compared carriers for telemetry and kept `credo.Infra` for its one field, the scoped logger. It did not weigh that field's cost at the call site: the carrier was free only under DI, and its logger, built once per singleton, carried nothing of the request it was called in, so a service's records were not correlated with the request's. A second spike (2026-12-16) built the alternative, the App's handler joining what a record's context carries, and `credo.Infra` is removed ([ADR-004](004-dependency-injection-and-infra.md#no-infrastructure-carrier), [ADR-008](008-context-design.md#logger)). The seams of this section stay as they are: the join runs in the App's handler, beneath the wrap installed with `UseLogHandler`, so the module's wrapper sees the request's attributes on the record and adds the span's from the same context, and a `log` reload keeps both.

**Deferred to the module.** Tracing accessors (a span started from a context, which would take `trace.TracerProvider` out of a constructor): a child span needs no provider from the root package, since inside a traced request or a scheduled run the active span carries its own. A context seam for a root span where neither tracer hook runs was left to the module's design, which needs none ([The module's shape](#the-modules-shape)). Metrics read from a context: an instrument is a long-lived aggregator registered once per App, and a cached lookup per call is measured before it is offered. [ADR-008](008-context-design.md#what-may-travel-in-a-context) records the criterion.

**The tracing wrap is one root hook with two ends.** Called once at the executor's entry, before the request ID, with the request as `net/http` delivered it, it returns the context the request's head starts from and a function the executor calls after the observers with the final `Exchange`, which names the span `<METHOD> <route-template>` and ends it with the final status. Three forms were written and run through the same span test — a matched route, the router's own 404 and 405, a recovered panic, a 499, a drain-deadline 503, a request that decompression refused, a health probe:

| | Outer user tier + closing observer | Root hook with two ends | Span opened at the match |
| --- | --- | --- | --- |
| A span for every case but the probe | yes | yes | no span when the request is answered before routing (decompression) |
| `Exchange.Context()` carries the span | no: the tier's scope ends before the observers | yes | no: the scope ends at the dispatch |
| Records about the request with `trace_id` (handler `InfoContext`, error pipeline, recovery, access record) | all but the access record | all | the handler's only |
| Leaves a probe untraced | by path only | by path only | by route meta |
| Can reorder the framework features | yes: it is a middleware before the request ID | no | no |

A panic in the hook or its end function was isolated in every form, logged and the response left intact. The root hook is the one form whose span encloses the request ID, decompression, the error pipeline and the observers, so every record about the request carries the trace and an exporter recording a metric through `Exchange.Context()` attaches an exemplar.

A health probe is never passed to the hook: before the match only the path tells a probe apart, so the App, which registered the health routes, leaves their paths untraced, as it leaves their access records out by default. A sampler sees the method, and the path only when the module is configured to record it ([The module's shape](#the-modules-shape)), never the route, which is known only when the span ends: sampling by route belongs to a tail sampler in the collector.

The cost was measured with benchstat (`-count=10`). With no hook installed the request path is unchanged: `ServeHTTP_Static`, `_Param` and `_NotFound` show no difference (p ≥ 0.089) and no allocation. With the hook installed and a provider that samples nothing, a request costs about 0.8 µs and 10 to 13 allocations more (2.23 µs and 25 allocations against 1.42 µs and 15 with the providers and the metrics observer alone), and a sampled span about 0.6 µs more again. An unconfigured observability module therefore installs no hook: it binds the no-op providers, so consumers compile and run, and costs nothing per request. This revises the design input that a provider which samples nothing makes the unconfigured path cost nothing: only an absent hook does.

**Logs and traces.** The module's `slog.Handler` wrapper reads the span from the record's context: a record written inside a span carries `trace_id` and `span_id`. It is not copied onto the span ([The module's shape](#the-modules-shape)). The handler works only for records written with a context, so the framework writes its records about a request with the request's context, and an application writes its own with `InfoContext(ctx, …)` or through the logger `credo.Logger(ctx)` returns, which is bound to that context: `Info(…)` on another logger carries no trace. The framework writes its records with the context it has — the request's, a connection's upgrade request's, a run's, a component call's — and the `sloglint` rule `context: scope` holds the repository to it. Two have none: the health-check failure (its check runs once for every request that joined it, so it has no request) and the `http.Server.ErrorLog` bridge, which `net/http` gives no request.

The App's handler needs a seam to be wrapped: with `credo.WithLogger` no `log` section is read, and without it the section's handler is unexported, so today an application keeps either the live `log` section or a wrapped handler. The wrapper over the live section's handler follows a reload — a level changed from `info` to `error` reached it. The seam is one registration on the App, made by the module so that installing it stays one call; the App's logger writes through a handler that applies the wrap to every logger already derived from it, as the `log` section's handler applies a new format.

**The worker run seam.** A span per run opened by a hook around each scheduled run, compared with one the application opens inside its run function: with the hook, the `worker run failed` and `worker failed` records carry the run's `trace_id`; with the application's own span they do not, because the engine writes them after the run returned, with the loop's context. The engine passes the run's context to what records the run's outcome, and keeps the loop's context for deciding whether the worker is stopping. A continuous worker's run is its lifetime, so it gets no span.

**`Exchange` gains what the HTTP server conventions read.** The scheme (`url.scheme`), the host (`server.address`), the protocol version (`network.protocol.version`), the transport peer's address and port (`network.peer.address`, `network.peer.port`; `RemoteAddr` stays the client address `RealIP` derives, `client.address`), and a request's and a response's header values by name, read from the request when the observer calls them, so the record stays immutable. The span's `error.type` is `ErrorCode`, else the status for a 5xx: a span records an error's type and its classified code, never its message, so an observer needs no accessor for the error itself.

**`httpclient`'s manual `traceparent` API is removed.** Its span IDs correspond to no recorded span, so a trace backend shows each outbound call under a span that does not exist; the logging transport, outside the trace transport, logs the trace ID of an inbound trace context but not of a root the trace transport generates; and beside the module's propagating transport both can be enabled in one client, where whichever writes `traceparent` last decides the request's parent. What it offered — trace-ID continuity without the OpenTelemetry SDK — the module gives with the API alone: OpenTelemetry's no-op tracer returns the parent's span context unchanged, so with propagation configured and nothing exported, outbound calls continue the inbound trace. `TraceContext`, `TraceContextFromRequest`, `SetTraceContext`, `GetTraceContext`, `NewTraceTransport` and `WithTracePropagation` go before v1 freezes them.

**A stable event identity.** The OpenTelemetry log data model carries a record's event name as a field of the record, and the `otelslog` bridge maps no attribute to it. The semantic conventions name `otel.event.name` as the attribute that carries the event's class where the destination has no event-name field, which a JSON line on stderr is. The framework's machine-read records — the access record (`credo.http.access`) and the worker's `worker failed` (`credo.worker.failed`) — carry `otel.event.name`, the module's log export maps it to the record's event name, and plain diagnostics carry none. The key is added; nothing is renamed. Rejected: a public constant for the access record's message (`"request completed"`) as its identity. It would freeze a human-readable message as machine API shortly before v1, and it is not unique: an application's own record with the same message passes the same comparison. Its one argument from cost, that a record's message is a field while an attribute is searched for, was backed by no measurement, and no consumer needed it: application context on a dedicated channel is met by `AccessLogConfig.Attrs` and a dedicated logger.

**The questions any carrier answers.**

- *Span kind and links:* the request's span is a server span; a message consumer's span (Phase 4.1) is a child of the producer's trace, with a link kept for fan-out.
- *Bucket boundaries:* per metric, in its native unit — the module's `http.server.request.duration` in seconds, a service's own histogram in its unit (milliseconds in the spike's service).
- *Observable instruments:* registered by a component whose `Shutdown` unregisters the callback; no root change.
- *Header propagation:* OpenTelemetry's W3C trace-context propagator on the module's inbound hook and outbound transport; message headers through the same propagator's carrier with the pubsub release.
- *Attributes:* OpenTelemetry's own, never `slog.Attr`, wherever an attribute crosses into telemetry: a conversion from `slog.Attr` loses kinds (a `Duration`, a `Time` and an `Any` become strings, a `Uint64` past `int64` a string, a group dotted keys, and the attributes a handler holds from `WithAttrs` are not in the record at all).
- *The unconfigured cost:* attributes passed variadically through an interface escape to the heap even for a no-op implementation — a no-op counter with two attributes costs 166 ns and 3 allocations, with a precomputed `attribute.Set` 1 ns and none; a no-op span with three attributes 40 ns and one. A carrier of Credo's own would pay the same, so hot paths precompute their attribute sets.

**Packaging.** The module is `github.com/credo-go/credo/observability`, a module of its own beside `store/sqldb`, so the root links nothing new (`TestImportBoundary_RootPackageGraph` unchanged). It links 24 modules, 33 with the OTLP/HTTP trace exporter. It is installed with one call, `app.UseModules(observability.New(cfg), …)`, first in the list, carries the `experimental` maturity label until its API is settled, and is released in lockstep with the root like every nested module. OpenTelemetry reports export failures to one process-global handler, which the module sets to the App's logger. With a collector that cannot be reached, 200 requests took 2 ms, and the tracer provider's flush at shutdown was abandoned at the drain deadline and reported in the `LifecycleError`; the exporter reports the failure after its own retry budget.

Rejected:

- **Telemetry as fields of a framework carrier typed by Credo-owned interfaces:** every service that measures a step would write to an interface designed by Credo, and the module would translate it to the one it wraps; the spike's service needed none, and the attribute cost that would justify a narrower interface is the same for OpenTelemetry's no-op.
- **Telemetry as fields of a framework carrier typed by OpenTelemetry's API:** four modules and eleven packages in the root graph, `semconv` included, at OpenTelemetry's release cadence, for a field a constructor gets as easily from its parameters.
- **An outer user tier as the wrap:** its scope ends before the observers, so the access record and an exemplar miss the span, and a middleware before the request ID can rewrite or reject a request before the framework features see it.
- **A span opened at the match:** a request answered before routing gets none, and the error pipeline, recovery and the access record run after its scope ended.
- **A hook installed with a provider that samples nothing as the unconfigured default:** measured at about 0.8 µs and 10 to 13 allocations per request; an absent hook costs nothing.
- **A span the application opens in its run function as the only worker instrumentation:** the engine's records about the run cannot carry it.
- **Keeping the manual `traceparent` API beside the module's transport:** two propagation mechanisms in one client, span IDs that no span records, and continuity the API alone already gives.

### The module's shape

Decided on 2026-12-23 with the module of the spike above moved onto the seams that shipped (OpenTelemetry Go v1.48.0, Go 1.27.3).

**A span does not carry the content of a request.** A trace is exported to a system that a log record may never reach. A span therefore holds no error text, query, body, route parameter value or statement argument; an error is its classified code. What it takes from the client is what identifies the caller and the connection, as the conventions name it: the host, the user agent and the addresses. No other header is recorded. Two consequences revise what this record said before.

- *A log record is not copied onto its span.* The framework's error records carry the error's text, and an application's message can quote input as well. OpenTelemetry announced the [deprecation of the span event API](https://opentelemetry.io/blog/2026/deprecating-span-events/) in 2026, in favor of log records that carry the trace's identity, which Credo's records do.
- *`url.path` is left out unless `Traces.RecordPath` asks for it.* The conventions require it on a server span and ask that sensitive content in it be scrubbed; the values of a path's parameters are such content, and only the route tells them apart. The span carries `http.route`, and the access record has the path. A request that matched no route is told apart by its method and its status only. The path of an outbound call follows the same switch.

Two defaults of the SDK work against the rule and are changed. A span whose deferred `End` runs while a panic passes through it records the panic's value and is told not to; a link to a public endpoint's caller drops the caller's trace state, which is free text. A value the client chose is cut at 1 KiB, because a processor queues thousands of spans, and made valid UTF-8, which OTLP's strings are. The module's test package has a check that fails a test when a planted value reaches an exported span.

**The application builds the exporter.** The configuration takes OpenTelemetry's `SpanProcessor` and `Sampler`, and the module does not link the OTLP exporter. A stripped `net/http` server is 6.0 MB, 7.6 MB with the tracing SDK, and 15.2 MB with the OTLP/HTTP exporter as well, which brings 136 packages, gRPC and protobuf among them. The metrics SDK and the Prometheus exporter bring the 7.6 MB to 11.1 MB. An application pays for the exporter it uses, with one import and one constructor call in `main`.

**An inbound `traceparent` is continued by default.** Most services sit behind a gateway or are called by other services. A service that faces the internet sets `Traces.PublicEndpoint`: each request starts a trace of its own, linked to the caller's, so that a client neither chooses the trace nor forces it to be sampled. The propagator is W3C trace context alone: baggage would forward what a client sent to every service behind this one.

**The module is listed first in `UseModules`.** The tracer provider is bound as a value, so the graph has no edge from what uses it through a hook. Components without an edge stop in reverse registration order ([ADR-024](024-lifecycle-components.md)). With the module after a scheduled worker of the internal tier, the provider was shut down before the worker's last run ended, and the run's span was dropped with no error; with the module first, no span was lost: the runs of both tiers, a request that the drain deadline cancelled, an `OnStop` hook, a component's `Shutdown`, and the spans of a start that was rolled back. The module therefore panics when a scheduled worker, of either tier, is already registered as it is installed. That is the one order it can check: a component that uses the provider through its constructor has an edge and is safe in any order. One case stays: a handler that goes on after its context ended and the drain's deadline passed loses its span, since the provider has been shut down by then.

**The span's identity stays at the root of a record.** Attributes that a handler adds to a record land inside a logger's open group, where a query for `trace_id` does not find them. The module's handler replays the logger's steps from the first group on, as the App's does for `request_id`. A record outside a span costs no allocation; one inside a span costs 2 allocations and about 0.2 µs, and 13 allocations and about 0.7 µs from a grouped logger. A `trace_id` that the record already carries is kept.

**A connection is one span.** A WebSocket handler is synchronous, so its request's span lasts as long as the connection and is exported when it closes, with the status 101; a streamed response is the same. Both match the access record. The request duration histogram leaves out a request that switched protocols.

**No seam where there is no request and no run.** A continuous worker or a component that wants a span for a unit of work takes `trace.TracerProvider` in its constructor. No framework call to a component or a hook opens a span, so a logger that a component keeps from `credo.Logger(ctx)` in `Start` is bound to no span: a record it writes later carries the identity of the context passed with it, or none.

**`sqldb` gets a query tracer without an OpenTelemetry type**, a function type in `store` given to `sqldb.Open`, which the module implements. Bun's query hook sees a statement with its values in place (`WHERE (name = 'ada')`), so the statement is written a second time with Bun's placeholder generator, by the package that wraps Bun, and only when a span is recorded. The generator does not reach everything: the keys of a relation's query (`IN ('ada', 'grace')`), a soft delete's time and an application's own literals are part of the text by then. `sqldb` therefore replaces each literal that is left with a question mark, and leaves the text out when it cannot tell one from the rest. The statements of every builder were checked on PostgreSQL, MySQL and SQLite.

**The span of an outbound call ends with the response's headers**, as the client's log line does. A span that waited for the body would never end when the body is not closed. A call that its caller canceled has `error.type` `canceled` and no error status, for a statement and a cache operation as for a request.

**The application places the wrappers of its dependencies.** The module binds the outbound transport, because it needs the module's propagator and metrics; the query tracer and the cache wrapper are functions of a `trace.TracerProvider`, because a database is opened and a store is built where the application chooses. An in-memory cache is not wrapped: a call of it takes less time than its span.

**`/metrics` is served only when the application turns metrics on**, at a configured path, behind a group when one is given, and `Metrics.DisableEndpoint` leaves it out. The registry is a binding, so an application can serve it elsewhere. A scrape gets no span and no access record. A collector that fails costs its own series and an Error record, not the scrape.

**A metric's labels come from the application, never from the client.** The request histogram has the method (`_OTHER` for an unknown one), the route pattern, the scheme, the status and the classified error code. A request that matched no route has no route label. The SDK keeps 2000 attribute sets per instrument and counts the rest in one series marked `otel.metric.overflow`. A set of the request histogram was measured at 2.4 to 3.7 KB of memory and about 4 KB of an uncompressed scrape, so 2000 sets already make a scrape of 7.8 MB. The default therefore stays, and `Metrics.CardinalityLimit` raises it for an application whose routes need more. The limit cannot be derived from the route table: the provider is built before the routes are registered, and the Prometheus exporter takes one limit for all instruments. Building the attributes of a measurement costs about 0.7 µs and 5 allocations, so the observer keeps the sets it has built, as many as the limit allows: 0.2 µs and none.

**One histogram counts and times.** A run and a reload are each one histogram, whose count by `error.type` or by result is the counter an operator asks for. The state of the workers is read from `Workers().Snapshot()` at each collection.

**A pool or a cache is reported by a component the application adds**, `observability.NewPoolMetrics` and `NewCacheMetrics`, from a name and the function that returns its counters. The module neither finds the databases in the container nor imports `sqldb`. The connection count and limit have OpenTelemetry's names, which its conventions do not call stable; what `sql.DBStats` has and the conventions do not is under `credo.db.pool`.

**A reload gets a tracer with two ends in the root package**, like a request and a run: a module cannot otherwise see a reload that a signal triggered, and the metrics [ADR-020](020-reload-and-partial-config-reload.md#observability) names need one. Its context reaches the `OnChange` callbacks.

**Process-wide state.** The module sets OpenTelemetry's error handler, which has no other form, and neither the global tracer provider nor the global propagator: two Apps in one test process would overwrite each other's.

Rejected:

- **A record's message as a span event, without its attributes:** an application's message can hold the same text, and the API is being deprecated.
- **`url.path` on by default with a field that turns it off:** the unsafe side as the default.
- **An `Endpoint` field in the module's configuration:** every application links the exporter, and each option of the exporter needs a field.
- **A Bun query hook inside the module:** Bun in the module graph of every application that traces, and knowledge of Bun outside the package that wraps it.
- **An OpenTelemetry dependency in `sqldb`:** every user of a database gets it.
- **Continuing a trace only for `server.trusted_proxies`:** a caller inside the cluster is not a proxy, and a missing entry breaks traces with no visible cause.
- **The order of modules as documentation only:** a wrong order loses spans in silence, and only during a shutdown.
- **A rule in the lifecycle that stops the provider last:** a tier or an option for one module, where its place in a list is enough.
- **A span that ends at a WebSocket's upgrade:** the records its handler writes would belong to a span that has ended.
- **`/metrics` served as soon as the module is installed:** it names every route and dependency to whoever reaches the port.
- **Reading the framework's log records for reload metrics, or a plain observer:** the first makes their text an API, and the second runs too late to give the callbacks a context.

## Consequences

**Positive:**

- The observable-by-default goal ([ADR-001](001-framework-identity-and-goals.md)) holds today for structured logging.
- The public API avoids speculative metrics/tracing interfaces: the shape was decided by an adapter and a service written against it.
- A service measures a step in OpenTelemetry's own types, and the root links no telemetry library.
- An App without the observability module, or with it unconfigured, pays nothing per request.

**Negative:**

- An application writes the exporter, and passes the transport, the query tracer and the cache wrapper where it builds each client: a dependency it forgets has no spans.
- A constructor that measures takes one or two provider parameters and returns an error, and a domain module that takes a provider needs the module or no-op providers bound.
- Records written without a context carry no trace, so the application writes its records with `InfoContext` and the like.
- The request span leaves out `url.path`, which OpenTelemetry's conventions require, unless the configuration asks for it, and a trace view shows no log records of its own: a reader goes from the trace to the logs by `trace_id`.
- The module has a place in the list of modules, and an application that puts a scheduled worker before it does not start.
