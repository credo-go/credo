# Observability Guide

Credo's logs need no setup: every record carries what the request or the run added to its context ([middleware guide](middleware.md)). This guide adds tracing, which shows where a slow request spent its time and which log records belong to it, and metrics, which show how a route, a worker or a pool does over time. The module `observability` connects the App to OpenTelemetry. For the exact contracts see the [observability spec](../specs/observability.md), and for the reasoning [ADR-014](../adr/014-observability.md#the-modules-shape).

The module is experimental: its API may change in any release.

---

## Install It

```sh
go get github.com/credo-go/credo/observability
go get go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp
```

Build the exporter in `main` and hand it to the module, first in the list:

```go
exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(cfg.CollectorURL))
if err != nil {
    return err
}

app.UseModules(
    observability.New(observability.Config{
        ServiceName:    "orders",
        ServiceVersion: version,
        Traces: observability.TracesConfig{
            Processor: sdktrace.NewBatchSpanProcessor(exporter),
        },
    }),
    orders.Module{},
)
```

Each request and each run of a scheduled worker now has a span, and every record written during one carries its `trace_id` and `span_id`. The App shuts the provider down after what uses it, which sends the last spans.

- **First in the list.** The provider stops in reverse registration order. After a scheduled worker it would stop too early and lose the span of the worker's last run, so the module panics there.
- **The exporter is yours.** The module links none, because the OTLP one is larger than the rest of a small server. Any `sdktrace.SpanProcessor` fits.
- **No collector, no cost.** Leave `Processor` nil where there is none, on a developer's machine for instance. Services still get a `trace.TracerProvider`, one that does nothing.
- **A collector that is down** delays no request: the batch processor drops what it cannot hold, and the App's logger gets `credo: opentelemetry error`.

## A Span of Your Own

Take OpenTelemetry's interface, and start the span from the context the method was given:

```go
type OrderService struct {
    tracer trace.Tracer
    repo   OrderRepo
}

func NewOrderService(tp trace.TracerProvider, repo OrderRepo) *OrderService {
    return &OrderService{tracer: tp.Tracer("orders"), repo: repo}
}

func (s *OrderService) Place(ctx context.Context, in PlaceOrder) error {
    ctx, span := s.tracer.Start(ctx, "place order")
    defer span.End()
    // …
    return s.repo.Insert(ctx, order)
}
```

Pass on the `ctx` that `Start` returns: it makes the next span a child of this one and puts this span on the records. A unit test gives the constructor `noop.NewTracerProvider()`.

A continuous worker and a component have no span to start from. They open one for each unit of work in the same way.

## Outbound Requests

The module binds a transport that opens a span for each request it sends and passes the trace on in the `traceparent` header. Take it where you build the client:

```go
func NewBilling(tr *observability.Transport, logger *slog.Logger) *Billing {
    return &Billing{http: httpclient.New(
        httpclient.WithBaseTransport(tr),
        httpclient.WithLogging(logger),
        httpclient.WithRetry(),
    )}
}
```

Send the request with the `ctx` your method was given (`http.NewRequestWithContext`), or the span has no parent. A retried call shows one span per attempt. With metrics on, `http_client_request_duration_seconds` has the latency and the errors of each server you call.

- A client with a transport of its own, for its certificates or its proxy: `tr.With(base)`.
- A server of someone else's gets the `traceparent` too. It names a trace and holds no data; build that client without the transport if it should not.
- URLs that clients gave you, such as webhooks: build that client without the transport as well. Each host would be a series of the metric.

## SQL Statements

Give the database the module's tracer where you open it:

```go
app.Provide(func(tp trace.TracerProvider) (*sqldb.DB, error) {
    return sqldb.Open(&cfg, sqldb.WithQueryTracer(observability.NewQueryTracer(tp)))
})
```

Each statement is now a span under the request or the run that sent it, `BEGIN` and `COMMIT` included. Pass the `ctx` your method was given to `Scan` and `Exec`, or the span has no parent. A trace with thirty spans named `SELECT order_items` is a query in a loop.

The span shows the statement with a question mark for each value, also for one written into the SQL itself. A statement with a `--` comment shows no text; write `/* … */`.

## A Networked Cache

```go
prices := cache.New[Price](observability.NewCacheStore(valkeyStore, tp, "valkey"), "prices", time.Minute)
```

Each call to the store is a span with whether it found its key, and without the key. Do not wrap a `cache.MemoryStore`: a call takes less time than its span.

## What a Span Does Not Carry

Spans are sent to a system that your log records may never reach. The module's own therefore hold no error text, query string, body, path or statement argument: a failed request shows its status and its error code, and the message is on the log record with the same `trace_id`.

Keep your own spans to the same rule. `span.RecordError(err)` and `span.SetStatus(codes.Error, err.Error())` both copy the error's text, which can quote what a client sent; `span.SetStatus(codes.Error, "")` marks the failure without it. A test can check it: see [A Trace in a Test](testing.md#a-trace-in-a-test).

`Traces.RecordPath` adds the path as `url.path`, for an application whose paths hold nothing private or whose sampler needs it.

## Sampling

Without a `Sampler` every trace is recorded, except where the caller decided not to. To keep a tenth:

```go
Sampler: sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0.1)),
```

The decision is made when the request arrives, before its route is known. Sampling by route or by outcome belongs in the collector.

## A Service Clients Call Directly

A `traceparent` header is continued by default, so that a trace passes from one service to the next. A service on the internet should not take it from anyone:

```go
Traces: observability.TracesConfig{
    Processor:      processor,
    PublicEndpoint: true,
},
```

Each request then begins its own trace, with a link to the one the client named. Behind a gateway that writes the header itself, leave it off.

A service that records nothing but sits between two that do sets `PropagateOnly: true` in place of a processor. The caller's trace is then in the request's context and on its records.

## Metrics

```go
observability.New(observability.Config{
    ServiceName: "orders",
    Traces:      observability.TracesConfig{Processor: processor},
    Metrics:     observability.MetricsConfig{Enabled: true},
})
```

`GET /metrics` now answers a Prometheus scrape. Tracing and metrics need each other for nothing; with both, a bucket of the request histogram names a trace that fell into it, when the scraper asks for OpenMetrics.

| Metric | What it answers |
| --- | --- |
| `http_server_request_duration_seconds` | the rate, errors and latency of each route |
| `credo_worker_run_duration_seconds` | how long a scheduled worker's runs take, and how many fail (`error_type`) |
| `credo_worker_status`, `credo_worker_restarts_total`, `credo_worker_consecutive_failures` | which worker is failing now |
| `credo_config_reload_duration_seconds`, `credo_config_restart_required` | whether a reload was applied, and whether a change waits for a restart |
| `go_*`, `process_*` | the runtime and the process |

```promql
# The share of a route's requests that fail
sum by (http_route) (rate(http_server_request_duration_seconds_count{http_response_status_code=~"5.."}[5m]))
  / sum by (http_route) (rate(http_server_request_duration_seconds_count[5m]))

# A scheduled worker that keeps failing
credo_worker_consecutive_failures > 3
```

The probes and the scrapes are measured like any request; leave them out of a query by `http_route`.

### Keep the Endpoint Private

The response names every route, worker and pool. If the proxy in front of the service forwards everything, put the endpoint behind a group's middleware:

```go
internal := app.Group("/internal")
internal.Middleware(requireInternal)
// …
Metrics: observability.MetricsConfig{Enabled: true, Group: internal},
```

Or set `DisableEndpoint` and serve the `*prometheus.Registry` the module binds from a listener of your own.

### A Metric of Your Own

Take the provider in the constructor and create the instrument once:

```go
func NewOrderService(mp metric.MeterProvider, repo OrderRepo) (*OrderService, error) {
    placed, err := mp.Meter("orders").Int64Counter("orders.placed")
    if err != nil {
        return nil, err
    }
    return &OrderService{placed: placed, repo: repo}, nil
}
```

Give an attribute only values you can count: a status, a plan, a warehouse. A user ID or a path makes a series for each value. An instrument keeps 2000 of them and counts the rest in one series, which this query finds:

```promql
{otel_metric_overflow="true"}
```

If your own routes need more, raise `Metrics.CardinalityLimit`. A series of the request histogram costs about 4 KB of memory and as much of every scrape.

### Pools and Caches

Each is reported by a component you add, under a name you choose:

```go
app.Manage(func(mp metric.MeterProvider, db *sqldb.DB) (*observability.PoolMetrics, error) {
    return observability.NewPoolMetrics(mp, "orders", db.Stats)
})
app.Manage(func(mp metric.MeterProvider, c *PriceCache) (*observability.CacheMetrics, error) {
    return observability.NewCacheMetrics(mp, "prices", c.Stats)
})
```

A second pool or cache needs `credo.ComponentName("reports pool")`. A pool that is too small shows in `credo_db_pool_wait_time_seconds_total`: its rate is the time callers wait per second.

### Pushing Instead

`Metrics.Readers` takes OpenTelemetry's readers. The application builds the exporter, as for spans:

```go
Metrics: observability.MetricsConfig{
    Enabled:         true,
    DisableEndpoint: true,
    Readers:         []sdkmetric.Reader{sdkmetric.NewPeriodicReader(exporter)},
},
```

## Environment Variables

OpenTelemetry's SDK and exporters read `OTEL_*` variables themselves. `config.WithoutProcessEnv()` does not reach them.

| Variable | Read by | Overridden by |
| --- | --- | --- |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | both providers | `ServiceName`, `ServiceVersion` |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | the provider | `Traces.Sampler` |
| `OTEL_BSP_*` | the batch processor | its options |
| `OTEL_METRIC_EXPORT_*` | a periodic reader | its options |
| `OTEL_EXPORTER_OTLP_*` | the OTLP exporters | their options |

## Libraries That Read the Globals

The module does not set OpenTelemetry's global provider, since two Apps in one test process would overwrite each other's. For a library that reads it, set it in `main`, after the modules:

```go
otel.SetTracerProvider(app.MustResolve[trace.TracerProvider]())
```

---

## Related Guides

- [Middleware guide](middleware.md): the request ID, the access log and observers
- [Worker guide](worker.md): what a run's records carry
- [Testing guide](testing.md#a-trace-in-a-test): a recorder in the exporter's place
