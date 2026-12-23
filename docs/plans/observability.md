# Observability: Tracing First, Then Metrics

> **Status:** approved by the maintainer on 2026-12-23. A line marked **Decided** states a choice of this plan as approved. A line marked **Open** names something this plan has not settled and the item that settles it. The seven [decisions](#decisions) shape everything after them; [ADR-014](../adr/014-observability.md#the-modules-shape) records them.

An application built on Credo has structured logs that carry a request's ID, and nothing else to read when a request is slow. It cannot see which query or outbound call took the time, follow a request into the service it calls, or chart a route's latency. [ADR-014](../adr/014-observability.md) decided where telemetry meets the framework and v0.28.0 has those seams: `App.UseRequestTracer`, `Workers.UseRunTracer`, `App.UseLogHandler`, `App.AddObserver` and the `Exchange` methods OpenTelemetry's HTTP conventions read. Nothing uses them yet. This plan writes the module that does:

```go
exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(cfg.CollectorURL))
// ...
app.UseModules(
    observability.New(observability.Config{
        ServiceName: "orders",
        Traces: observability.TracesConfig{
            Processor: sdktrace.NewBatchSpanProcessor(exporter),
        },
    }),
    orders.Module{},
)

// A service takes OpenTelemetry's own interface, bound by the module.
func NewOrderService(tp trace.TracerProvider, repo OrderRepo) *OrderService
```

The plan is four parts. **Part A** probes the questions whose answer can change the first slice and ends in a decision record. **Part B** is the first slice: the module, the tracer provider, propagation, a span per request and per scheduled run, `trace_id` on log records, and the test package. **Part C** is metrics. **Part D** is the spans of what a request waits for: outbound HTTP, SQL and a networked cache. Part A is documents only, on top of a local branch that is never merged. Parts B, C and D are one branch and one pull request each, one commit per item, under `[Unreleased]`, in that order. No release is cut for the plan, and it blocks no tag.

**Part B is kept small on purpose.** The pub/sub design needs a tracer provider, propagation and a test exporter to try its message envelope against, and nothing else of this module. Its spike can start when Part B lands, so what is added to Part B delays it.

Progress is tracked by the boxes below.

**Rules for every item.**

- An item's **Check first** line names what is read or probed before its code. A finding that contradicts the item stops it, and the plan is corrected first.
- An item's **Tests first** line names the tests written before its code. Tests that turn on timing run under `testing/synctest`.
- A break gets a CHANGELOG entry under its own **BREAKING** heading and a row in the Unreleased section of the [migration guide](../guides/pre-v1-migration.md). This plan expects none: every change of the root module, `store` and `store/sqldb` is an addition.
- Names in this plan are placeholders until the item that adds them lands, `observability` itself excepted.
- An item updates the ADR and spec it names and the guides that describe the feature. The compiled blocks of the testing guide and the quick reference in `CLAUDE.md` and `AGENTS.md` follow.

## Decisions

1. **A log record is not copied onto its span.** This revises ADR-014, which adds every record written inside a span to the span as an event. Two reasons. The framework's own error records carry the error's text, which can quote client input, and the design inputs say that a span never carries it, because a trace is exported where a log record is not. And OpenTelemetry announced the deprecation of the span event API in 2026: events are to be written as log records that carry the trace's identity. A record keeps `trace_id` and `span_id`, which lead from a log line to its trace and back. Rejected: copying the message without the attributes (an application's message can hold the same text, and the API is on its way out).
2. **A span does not carry the request's path unless the configuration asks for it.** OpenTelemetry's conventions require `url.path` on a server span and ask that sensitive content in it be scrubbed. A path holds the values of its route parameters, and the design inputs demand a test that fails when a route parameter reaches an exported span. Both cannot hold. The span carries `http.route` (`/users/{id}`); the path is on the access record, found by `trace_id`. `Traces.RecordPath` turns it on. Costs: a sampler does not see the path unless the field is set, which revises a sentence of ADR-014, and a request that matched no route shows only its method and its 404. Rejected: on by default with a field that turns it off (the unsafe side as the default).
3. **The application builds the exporter and hands it over in OpenTelemetry's own type.** The module does not link the OTLP exporter. In a minimal server that exporter adds 7.6 MB and 136 packages, gRPC and protobuf among them, to the 7.6 MB of the same server with the tracing SDK alone. An application that sends elsewhere, or only serves metrics, would pay for it. The cost is one import and one constructor call in `main`, shown above. Rejected: an `Endpoint` field in the module's configuration (everyone links the exporter, and each option of the exporter needs a field).
4. **`sqldb` gets a query tracer seam without an OpenTelemetry type.** A function type in `store`, in the shape of `RequestTracer`, given to a database with an option of `sqldb.Open`. The observability module implements it. Rejected: a Bun query hook inside the observability module (it would bring Bun into the module graph of every application that traces, and rebuild a statement without its values far from the code that knows Bun); an OpenTelemetry dependency in `sqldb` (every database user gets it). The release gate also refuses a nested module that requires another one.
5. **`/metrics` is served only when the application turns metrics on**, on the application's port at `Metrics.Path`, and `Metrics.Group` puts it behind a group's prefix and middleware as `HealthConfig.Group` does for the probes. The registry is a binding, so an application can serve it elsewhere. Rejected: serving it as soon as the module is installed (it names every route and dependency to whoever can reach the port).
6. **An inbound `traceparent` is continued by default.** Most Credo services sit behind a gateway or are called by other services, and a trace that breaks at each of them is of little use. A service that faces the internet directly sets `Traces.PublicEndpoint`: each request then starts a trace of its own with a link to the caller's, so that a client can neither choose the trace nor force it to be sampled. Rejected: the reverse default; continuing only for `server.trusted_proxies` (a caller inside the cluster is not a proxy, and a missing entry would break traces with no visible cause).
7. **The root package gets one seam for a reload** (Part C). [ADR-020](../adr/020-reload-and-partial-config-reload.md#observability) promises reload metrics, and no seam lets a module see a reload that a signal triggered. Decided: a tracer with two ends, like the other two, which also gives the `OnChange` callbacks a span to write their records in. Rejected: reading the framework's log records (their text would become an API); a plain observer (it runs too late to give the callbacks a context).

## Evidence

Read or measured on 2026-12-23 on `main` at f8ad0a1, Windows, Go 1.27.3, OpenTelemetry Go v1.48.0. The measurements of the seams themselves are in ADR-014.

| Question | Finding |
| --- | --- |
| What the libraries cost | A stripped `net/http` server is 6.0 MB; with the tracing SDK 7.6 MB (42 packages); with the Prometheus exporter and the metrics SDK as well 11.1 MB (98); with the tracing SDK and the OTLP/HTTP exporter 15.2 MB (178) |
| Which parts are stable | `otel`, `sdk`, `sdk/metric`, the Logs API and SDK and the OTLP trace exporter are v1. The Prometheus exporter (v0.70.0), `otelhttp` (v0.73.0) and `otelslog` (v0.21.1) are v0 |
| What Bun's query hook sees | For a query built with the builders, both `Query` and `QueryTemplate` hold the values: `VALUES ('…')`, `WHERE (name = '…')`. Only a raw query keeps a template with `?` |
| Whether the values can be left out | Yes, with Bun's exported API: `IQuery.AppendQuery(schema.NewNopQueryGen(), nil)` writes `VALUES (?)`, `WHERE (name = ?) AND (id IN (?))`, `SET "name" = ?`. `LIMIT 77` keeps its number, and a savepoint's name is random |
| What `otelhttp` puts on a client span | `url.full` with its query: a planted `?email=` value reached the exported span |
| Metric cardinality | Since v1.44.0 the metrics SDK keeps 2000 attribute sets per instrument and folds the rest into one with `otel.metric.overflow`. 200 routes with 10 statuses reach that |
| Span events | OpenTelemetry's 2026 announcement deprecates `AddEvent` and `RecordException` in favor of log records. In Go v1.48.0 neither method is marked deprecated yet |

Sources: [span events](https://opentelemetry.io/blog/2026/deprecating-span-events/), [HTTP spans](https://opentelemetry.io/docs/specs/semconv/http/http-spans/), [database spans](https://opentelemetry.io/docs/specs/semconv/db/database-spans/), [cardinality limits](https://opentelemetry.io/blog/2026/cardinality-limits-in-opentelemetry/).

## Part A — Probes and decision record

Local branch `spike/observability-module`, never merged. It starts from the adapter module of the earlier spike, moved onto the seams that shipped. Only what the first slice rests on is probed here; metrics and SQL have a probe of their own at the head of their parts, so that neither delays Part B.

- [x] **A1. No span is lost at shutdown.** The providers are bound as values, so nothing in the graph says that the worker loop or the HTTP server uses them, and a span that ends after its provider was shut down is dropped in silence. Tests, with the module first and last in `UseModules`: a scheduled worker in the ingress tier and one in the internal tier whose run ends during the drain, a request that the drain deadline cut, an `OnStop` hook that calls a traced service, a start that fails after the provider was built.
  - **Decides:** whether reverse registration order is enough when the module is listed first, or whether the module must place its providers itself.
  - **Stops the plan:** a case that loses its span whatever the order, since that needs a rule in the lifecycle and not in this module.
  - **Result** (2026-12-23): no span is lost when the module is listed first. Listed after a scheduled worker of the internal tier, the provider is shut down before the loop, and the span of the run that ends there is dropped with no error. The module panics when a scheduled worker is already registered as it is installed; `Workers().Snapshot()` shows it. A handler that ignores its ended context past the drain's deadline loses its span in either order, as expected.

- [x] **A2. Exchanges that stay open.** A WebSocket handler is synchronous, so its request ends when the connection does, and a streamed response ends when the stream does. Read what `Exchange` reports for both (status, duration).
  - **Decided:** the span covers the connection, as the access record does, and is exported when it closes; the duration histogram of C2 leaves out a request that switched protocols. Rejected: ending the span at the upgrade (the records the handler writes would belong to a span that has ended).
  - **Result** (2026-12-23): as decided. `Exchange` reports 101 and the connection's whole duration; the records of the WebSocket server and of the handler carry the trace.

- [x] **A3. `trace_id` at the root of a record.** A handler's wrapper that adds attributes to a record puts them inside an open `WithGroup`. The App's handler solves this for `request_id` by replaying the logger's steps, at about eleven allocations per record. Measure the same for the wrapper: a plain logger, a grouped one, a record outside any span.
  - **Decides:** whether the wrapper replays the steps, or whether a grouped logger's record carries the identity inside its group. A record outside a span must cost no allocation in either case.
  - **Result** (2026-12-23): the wrapper replays the steps. Outside a span no allocation in any form; inside one, 2 allocations and about 0.2 µs from a plain logger, 13 and about 0.7 µs from a grouped one, where the simple wrapper puts the identity in the group for 2.

- [x] **A4. Where no request or run exists.** ADR-014 left open a context seam for a root span in a continuous worker, a lifecycle call or an `OnChange` callback.
  - **Decided:** no seam. A continuous worker or a component that wants a span per unit of work takes `trace.TracerProvider` in its constructor, as any service does. No framework call that starts a component opens a span, so a logger kept from `credo.Logger(ctx)` in `Start` is never bound to one that has ended: the probe confirms it, and the open entry in `TODO.md` that waits for this decision closes.
  - **Result** (2026-12-23): confirmed. Neither `Start`, an `OnStart` hook nor a continuous worker's context holds a span; a kept logger writes the identity of the context it is given.

- [x] **A5. Decision record.** One pull request, documents only, which adds this plan to the repository.
  - ADR-014: the approved decisions above with what each rejects, the findings of A1 to A4, and the two places it revises (the span event, the path a sampler sees). ADR-015 and ADR-020 name the seams of decisions 4 and 7 as planned.
  - `TODO.md` 3.5 is rewritten: its first line predates the module ("Auto-wired on `app.New()`", `middleware/tracer.go`, `middleware/metrics.go`), and `NewTraceExporter` leaves the `testutil` list, because `testutil` belongs to the root module and cannot link OpenTelemetry. The rows for `Metrics` and `Tracer` leave the middleware spec for the same reason.
  - **Gate:** Part B starts when this pull request is approved.

## Part B — The module and tracing

Branch `feat/observability-tracing`. When it lands, the pub/sub spike can start.

- [x] **B1. The module.** `github.com/credo-go/credo/observability`, a nested module released with the root, labeled `experimental`.
  - **Goal:** `observability.New(cfg)` returns a `credo.Module`. Its `Services` binds `trace.TracerProvider` and `propagation.TextMapPropagator`. With a processor, the SDK provider is bound as itself, named as a component, with the interface as its `Alias`: its `Shutdown` flushes under the drain deadline. Without one, OpenTelemetry's no-op provider is bound and no request tracer, run tracer or log wrapper is installed, so an unconfigured module compiles, runs and costs nothing per request.
  - **Decided:** a configured module is listed first in `UseModules` and panics, naming the worker and the remedy, when a scheduled worker is already registered (A1).
  - **Decided:** `Traces.Processor` takes a `sdktrace.SpanProcessor` and not an exporter. One field then covers batching with the application's own limits, a synchronous processor and a test's recorder. `Traces.Sampler` is OpenTelemetry's type too; nil keeps the SDK's default, which follows the parent's decision and samples every new trace.
  - **Decided:** `Traces.PropagateOnly` installs the hooks over a provider that exports nothing, so a service without a collector still passes a trace on. Zero configuration does not do it, since the hook costs about 0.8 µs per request (ADR-014).
  - **Decided:** the propagator is W3C trace context alone. Baggage is left out: it would forward what a client sent to every service behind this one.
  - **Decided:** the module sets one process-wide value, OpenTelemetry's error handler, which has no other form; it writes export failures to the App's logger with `module=observability`. It does not set the global tracer provider or propagator: two Apps in one test process would overwrite each other's. The guide shows the line an application writes for a library that reads the globals.
  - **Decided:** `ServiceName` and `ServiceVersion` win over `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES`. The SDK and the exporters read other `OTEL_*` variables themselves; the guide says so, because `config.WithoutProcessEnv()` does not reach them.
  - **Tests first:** the unconfigured App (no hook, a service that takes the provider resolves, `ServeHTTP` allocates as before); the module twice in one `UseModules`; the module after a scheduled worker; a collector that cannot be reached delays no request and does not hold the shutdown past its deadline.
  - **Docs:** the module lists of CONTRIBUTING's "Adding a module", the README's maturity table, `NOTICES`, a new `docs/specs/observability.md`, ADR-002. The maintainer adds `Test (observability)` to the required checks.

- [x] **B2. The request span.** `UseRequestTracer` with the trace continued or linked as decision 6 says.
  - **Goal:** a server span named `<METHOD> <route pattern>`, or the method alone when no route matched. At the start: method, server address, protocol version, peer address, user agent. At the end: the scheme and the client address, which the App derives with its trusted proxies and the tracer cannot, `http.route`, the status, and `error.type` as ADR-014 defines it (the classified code, else the status of a 5xx). A 5xx sets the span's status to error, with no description. A method outside the known ones is `_OTHER`, and the span is then named `HTTP`. The query is never recorded.
  - **Tests first:** the eight cases of ADR-014's comparison; the 499 that is not an error; a route on a host group; a mounted App under a parent that is traced; a hook that panics.
  - **Docs:** the new spec, HTTP features spec, middleware guide.

- [x] **B3. The run span.** `Workers().UseRunTracer`: one root span per scheduled run, named after the worker, with the run's ID and its scheduled time. A run that failed has the error status and an `error.type`: `timeout` for `ErrWorkerRunTimeout`, the code of a `fault` error, else `_OTHER`; never the error's text. A continuous worker gets none.
  - **Docs:** worker spec and guide.

- [x] **B4. The log handler.** `UseLogHandler` with the wrapper A3 settles: `trace_id` and `span_id` from the record's context, on every record the App's logger writes, the access record included. A record that already carries `trace_id` keeps its own. A logger given to a feature (`AccessLogConfig.Logger`) is not the App's and is not wrapped; the guide says so.
  - **Tests first:** a request's record, one from a service's child span, the access record, a recovered panic, `worker run failed`, a reload that changes level and format, a logger derived before the module was installed.
  - **Docs:** the configuration guide.

- [x] **B5. The test package.** `observability/observabilitytest`, beside `cachetest` and `sqldbtest`.
  - **Goal:** a recorder that is handed to `Traces.Processor` and returns the ended spans, with a check that fails the test when a planted value occurs anywhere in one: name, attributes, events, links, status, resource. It reads no `OTEL_*` variable.
  - **Tests first, and its first user:** marker values in a route parameter, a query value, a bound body, a header other than the user agent and the host, a service's error text and a panic's value, through an App with every feature of Part B. Each later item that adds a span adds its marker to the same test.
  - **Docs:** the testing guide and its compiled block.

- [x] **B6. Records.** A guide, `docs/guides/observability.md`: installing the module, the exporter in `main`, a service's own span, what a span does not carry and why, sampling, a public endpoint, the `OTEL_*` variables. CHANGELOG, `TODO.md`, and ADR-014's status line.

## Part C — Metrics

Branch `feat/observability-metrics`.

- [x] **C1. The provider and the registry.** `Metrics.Enabled` builds a meter provider over a Prometheus registry of its own, binds both, with `metric.MeterProvider` as the alias, and serves the registry as decision 5 says. Off, the no-op meter provider is bound. The Go runtime's and the process's collectors are registered. `Metrics.Readers` adds OpenTelemetry readers, so an OTLP push runs beside the scrape from one provider and nothing is counted twice; the application builds that exporter, as in decision 3.
  - **Decided:** the endpoint's own requests get no span and no access record.
  - **Added:** `Metrics.DisableEndpoint`, without which an application that serves the registry elsewhere would still serve it here.
  - **Result:** exemplars need only the OpenMetrics format, which the handler offers and the scraper asks for. Each App has its own registry.

- [x] **C2. The request histogram.** `http.server.request.duration` in seconds with the conventions' boundaries, recorded by an observer through `Exchange.Context()`, so tracing is not needed for it and a sampled span becomes its exemplar. Attributes: method, status, route, scheme, `error.type`.
  - **Decided:** the cardinality limit is a field, `Metrics.CardinalityLimit`, and the SDK's 2000 stays the default. The provider is built before the routes exist, and the Prometheus exporter has no limit per instrument. The guide gives the query that finds an overflow.
  - **Result:** a set costs 2.4 to 3.7 KB of memory and about 4 KB of a scrape. A measurement costs 0.7 µs and 5 allocations when its attributes are built, 0.2 µs and none when they are kept.

- [x] **C3. Workers.** The duration of each scheduled run by worker and outcome, from the run tracer of B3; status, restarts and consecutive failures as observable instruments that read `Workers().Snapshot()`.

- [x] **C4. Pools and caches.** A component that reports a pool, built from a name and a `func() sql.DBStats`, and one that reports a cache, from a name and a `func() cache.Stats`. Each is handed to `app.Manage`, and its `Shutdown` unregisters the callback. Neither imports `sqldb`.
  - **Result:** the conventions (v1.45.0) have `db.client.connection.count` and `.limit` for what `sql.DBStats` knows, both not stable. Waits and closed connections are under `credo.db.pool`.

- [x] **C5. The reload seam.** Decision 7, in the root package: called by `App.Reload` around the reload, for a signal's too, with a context that reaches the callbacks and an end function that takes the `ReloadResult` and the error. The module records `credo.config.reload` by result (published, aborted, callback failed) and its duration, and opens a span when tracing is on.
  - **Decided:** one histogram, `credo.config.reload.duration` by result, whose count is the counter; and `credo.config.restart_required`, the gauge ADR-020 left to this module.
  - **Tests first:** the seam's own, as `UseRunTracer` has them: nil, twice, after preparation, a tracer that panics, no cost when absent, `TestImportBoundary_RootPackageGraph` unchanged.
  - **Docs:** ADR-020, lifecycle spec.

- [x] **C6. Records.** The guide's metrics chapter with the list of instruments, CHANGELOG, `TODO.md`.

## Part D — What a request waits for

Branch `feat/observability-dependencies`. Every item adds its marker to the test of B5.

- [ ] **D1. Outbound HTTP.** A transport for `httpclient.WithBaseTransport`: a client span per attempt, inside retry and logging, with `traceparent` written from it. With metrics on it records `http.client.request.duration` per attempt, without a path.
  - **Decided:** written in the module and not taken from `otelhttp`, which exports the query and offers no way to leave it out. The path follows `Traces.RecordPath`: without it the span carries the method, the server's address and port and the status, and the client's log line, found by `trace_id`, has the path. `url.full` is required by the conventions and is written only with `RecordPath`, without query or user information.
  - **Check first:** when the span ends (at the headers or when the body is closed), and what a caller that never closes the body leaves behind.
  - **Docs:** httpclient spec, the new spec.

- [ ] **D2. The SQL seam, probed.** On a local branch: the seam of decision 4 over Bun's query hook. The statement without its values for every builder of `sqldb` (CTE, bulk insert, upsert, `RETURNING`, a relation, `ApplyFilter`, `Count`, a model hook), on PostgreSQL, MySQL and SQLite; a statement built while its model changes; the cost when no tracer is installed, when the span is not sampled, and when it is.
  - **Decides:** the seam's type. The text is a function the tracer calls, so a span that is not sampled does not build the statement a second time.
  - **Stops the item:** a builder whose rebuilt statement still holds a value. Its span then carries the operation and the table without the text, and the maintainer decides whether that is enough.

- [ ] **D3. SQL spans.** The function type in `store`, `sqldb.WithQueryTracer`, and the module's implementation: a client span per statement, `BEGIN`, `COMMIT` and savepoints included, a child of the context's span, with the operation, the system and the statement. A failure is named by its `fault` kind. A missing row is not a failure. The name never holds a savepoint's random name.
  - **Tests first:** a conformance test over the builders, run on each Bun upgrade as the count's is; the values of a statement's arguments as markers.
  - **Docs:** ADR-015, store spec (whose text plans a hook inside the module), data access guide.

- [ ] **D4. A networked cache.** A wrapper of `cache.Store` that opens a client span per operation, without the key, which can be client input. An in-memory store is not wrapped: a call takes less time than its span.
  - **Docs:** caching guide.

- [ ] **D5. Records.** `examples/saas` traces and measures, with a compose file for a collector and nothing that `go run .` needs. The guide's last chapter. CHANGELOG, `TODO.md`. The plan is deleted when this pull request lands.

## Out of scope

- **Pub/sub.** Its plan is next. A subscriber's span and the headers a message carries belong to it; B1's propagator and B5's recorder are what it takes from here.
- **Exporting log records over OTLP.** The Logs SDK is stable now and the bridge from `slog` is not. The framework's records already carry `otel.event.name` for it. Additive, on demand.
- **Mail and gRPC spans.** Credo has neither package yet.
- **An admin port.** `/metrics` moves there when it exists ([roadmap](../../TODO.md)); `Metrics.Group` is the answer until then.
- **Deferred, each additive:** a counter of requests in flight; recorded headers by name; spans for the lookup's loads and the notification listener; sampling by route, which belongs to a collector; a continuous profile.
