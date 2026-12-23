# Observability Module Specification

**Status:** Implemented (experimental) **Package:** `observability/`, `observability/observabilitytest/`, a module of its own **ADR:** [ADR-014](../adr/014-observability.md#the-modules-shape) **Guide:** [Observability guide](../guides/observability.md)

This spec owns the module that connects an App to OpenTelemetry: what it binds, the spans it opens, the metrics it records and what both carry. The seams it installs belong to the [HTTP features](http-features.md#observability-contract), [worker](worker.md) [configuration](config.md) and [lifecycle](lifecycle.md#appusereloadtracert-reloadtracer) specs.

## API

```go
func New(cfg ...Config) credo.Module

type Config struct {
    ServiceName    string
    ServiceVersion string
    Traces         TracesConfig
    Metrics        MetricsConfig
}

type Transport struct{ /* … */ } // an http.RoundTripper
func (t *Transport) With(base http.RoundTripper) *Transport

func NewQueryTracer(tp trace.TracerProvider) store.QueryTracer
func NewCacheStore(s cache.Store, tp trace.TracerProvider, system string) cache.Store

func NewPoolMetrics(mp metric.MeterProvider, name string, stats func() sql.DBStats) (*PoolMetrics, error)
func NewCacheMetrics(mp metric.MeterProvider, name string, stats func() cache.Stats) (*CacheMetrics, error)
```

| `TracesConfig` field | Default | Meaning |
| --- | --- | --- |
| `Processor` | nil | An `sdktrace.SpanProcessor`. Tracing is on when it is set |
| `Sampler` | the SDK's | An `sdktrace.Sampler`. Nil keeps `OTEL_TRACES_SAMPLER`, else the caller's decision and every trace that begins here |
| `PropagateOnly` | off | Passes a caller's trace on and records no span |
| `PublicEndpoint` | off | Each request begins a trace of its own, linked to the caller's |
| `RecordPath` | off | Adds `url.path` to a request's span and `url.full`, without the query and user information, to an outbound request's |

| `MetricsConfig` field | Default | Meaning |
| --- | --- | --- |
| `Enabled` | off | Turns metrics on. The other fields have no effect without it |
| `Path` | `/metrics` | Where the registry is served |
| `Group` | nil | A `*credo.Group` of the App whose prefix and middleware apply to the endpoint |
| `DisableEndpoint` | off | Leaves the registry unserved |
| `Readers` | none | `sdkmetric.Reader`s beside the registry, for a push. The provider owns them |
| `CardinalityLimit` | the SDK's 2000 | The most attribute sets an instrument keeps |

`New` panics for more than one `Config`, for `PropagateOnly` with a `Processor`, for `PropagateOnly` with `PublicEndpoint` and for a negative `CardinalityLimit`. The other fields of `TracesConfig` have no effect without a processor, so an application can leave the processor out where there is no collector.

## What It Binds and Installs

| | Unconfigured | `PropagateOnly` | With a processor |
| --- | --- | --- | --- |
| `trace.TracerProvider` | OpenTelemetry's no-op | no-op | an alias of the SDK's provider |
| `*sdktrace.TracerProvider` | — | — | bound, the component `otel.tracer_provider` |
| `propagation.TextMapPropagator` | W3C trace context | same | same |
| `*observability.Transport` | sends only | writes the caller's `traceparent` | a span per outbound request |
| Request tracer | — | reads `traceparent` | a span per request |
| Run tracer | — | — | a span per scheduled run |
| Log handler | — | yes | yes |
| OpenTelemetry's error handler | — | — | the App's logger, `credo: opentelemetry error` at Error with `module=observability` |

| | Metrics off | Metrics on |
| --- | --- | --- |
| `metric.MeterProvider` | OpenTelemetry's no-op | an alias of the SDK's provider |
| `*sdkmetric.MeterProvider` | — | bound, the component `otel.meter_provider` |
| `*prometheus.Registry` | — | bound: the module's own, with the collectors of the Go runtime and the process |
| `*observability.Transport` | — | the histogram of outbound requests |
| Observer | — | the request histogram |
| Run tracer | — | the run histogram |
| `GET` and `HEAD` on `Path` | — | the registry |
| OpenTelemetry's error handler | — | as with a processor |

With a processor or with metrics the module also installs the [reload tracer](lifecycle.md#appusereloadtracert-reloadtracer). An unconfigured module costs a request nothing. The error handler is one value for the process, so of two Apps the last one installed has it. The global tracer provider and propagator are left alone.

The SDK's providers are internal components with no `Start`. Their `Shutdown` flushes what the processor and the readers hold within the drain's deadline; a flush that does not finish is abandoned and reported in the `LifecycleError` under the component's name.

**Order.** The module is listed first in `App.UseModules`. Installing it with a processor or with metrics panics when a scheduled worker is already registered, naming the worker: the loop would stop after the provider, and the span of its last run would be lost.

**Resource.** The SDK's default resource, which reads `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES`, with `ServiceName` and `ServiceVersion` over it.

## The Request Span

The span runs from the executor's entry to the last observer. Its name is `<METHOD> <route pattern>`, or the method alone when no route matched; a mount's pattern is its prefix. A method outside the known ones (RFC 9110's, `PATCH` and `QUERY`) is `_OTHER`, and `HTTP` in the name.

| Attribute | Set | Value |
| --- | --- | --- |
| `http.request.method` | start | the method or `_OTHER` |
| `network.protocol.version` | start | `1.0`, `1.1`, `2` |
| `server.address`, `server.port` | start | the request's host, and its port when it names one |
| `network.peer.address`, `network.peer.port` | start | the transport peer; left out for a Unix socket |
| `user_agent.original` | start | when sent |
| `url.path` | start | the path as received, with `RecordPath` |
| `url.scheme`, `client.address` | end | what the App derives, a trusted proxy's headers included |
| `http.route` | end | the matched pattern |
| `http.response.status_code` | end | the final status |
| `error.type` | end | the classified error code, else the status of a 5xx |

A sampler sees the attributes set at the start. A status of 500 or more sets the span's status to error, without a description; a 499 and every other 4xx leaves it unset.

**The caller's trace.** A valid `traceparent` is continued. With `PublicEndpoint` the span is a root with one link to the caller's span context, without its trace state. Baggage is not read.

**Inside another span.** When the request's context already holds a span of the process, which is so in an App mounted in a traced one, the span is an internal child of it and the header is not read again.

**Not traced:** the health probes `App.UseHealth` registered, a scrape of the metrics endpoint (unless the prefix or the host of its group has a parameter) and requests the lifecycle refuses before the executor.

**Long exchanges.** A WebSocket connection or a streamed response is one span, exported when it ends.

## The Outbound Request Span

The module binds a `*observability.Transport`, an `http.RoundTripper` for `httpclient.WithBaseTransport` or any `http.Client`. It sends through `http.DefaultTransport`; `With(base)` returns one that sends through `base`. It opens a client span per request it is given, a child of the span in the request's context, so each attempt of a retry and each hop of a redirect has its own. The request's `traceparent` is written from it, on a copy of the request.

Its name is the method, `HTTP` for one outside the known ones. Its attributes are `http.request.method`, `server.address`, `server.port` (the scheme's own when the URL names none), `http.response.status_code` and, for a status from 400 on or a failure, `error.type`: the status, `timeout`, `canceled` or `_OTHER`. An `error.type` other than `canceled` sets the error status, without a description. With `RecordPath` it also has `url.full`, without the query, the fragment and the user information. The path is otherwise on the client's log line, which has the `trace_id` of the span the call was made in.

The span ends when the response's headers have arrived, as the client's log line does. A body that is read slowly, or never closed, changes neither.

With tracing and metrics off the request is sent as it is. The zero `Transport` only sends.

## The Statement Span

```go
func NewQueryTracer(tp trace.TracerProvider) store.QueryTracer
```

`NewQueryTracer` implements [`store.QueryTracer`](store.md#query-tracer), for `sqldb.WithQueryTracer`. It opens a client span per statement, a child of the span in the call's context, named after the operation and the table (`SELECT orders`), the operation alone, or the system.

Its attributes are `db.system.name`, `db.operation.name`, `db.collection.name` and `db.query.text`, the statement with a question mark for each value, cut at 4 KiB. The text is built for a recorded span only. A failure has an `error.type`: the code or kind of the error (`already_exists`, `deadlock`), else `timeout`, `canceled` or `_OTHER`. One other than `canceled` sets the error status, without a description. A missing row is no failure.

## The Cache Span

```go
func NewCacheStore(s cache.Store, tp trace.TracerProvider, system string) cache.Store
```

`NewCacheStore` returns the store with a client span per operation, named `GET`, `SET` or `DELETE`, for a store reached over the network. Its attributes are `db.system.name` (the `system` given), `db.operation.name`, `credo.cache.hit` on a read that answered, and `error.type` as above. The key is on none of them.

Both panic for a nil argument, and `NewCacheStore` for an empty system. Neither needs the module: any `trace.TracerProvider` does.

## The Run Span

Each run of a scheduled worker is a trace of its own: a root span named after the worker, with `credo.worker.run_id` and, unless the run is the one of `RunOnStart`, `credo.worker.scheduled_at` (RFC 3339). A failed run has the error status and an `error.type`: `timeout` for `ErrWorkerRunTimeout`, the code of a `fault.Error`, the kind of another `fault.Provider`, else `_OTHER`. A run that the shutdown cut short is no failure. A continuous worker has no span.

## The Reload Span

Each configuration reload is a span `config reload` with `credo.config.reload.result`: `published`, `callback_failed` (published, and an `OnChange` callback failed) or `aborted`. The last two have the error status, without a description. It is a child of the span in the context `App.Reload` was given, and a root for a signal's reload. The `OnChange` callbacks' records and spans belong to it.

## Metrics

The names are OpenTelemetry's. The registry has them in Prometheus's form: `http.server.request.duration` in seconds is `http_server_request_duration_seconds`, and a counter ends in `_total`.

| Instrument | Kind | Attributes |
| --- | --- | --- |
| `http.server.request.duration` | histogram, s | `http.request.method`, `http.response.status_code`, `url.scheme`; `http.route` when a route matched; `error.type` as on the span |
| `http.client.request.duration` | histogram, s | the attributes of the [outbound request's span](#the-outbound-request-span) without `url.full` |
| `credo.worker.run.duration` | histogram, s | `credo.worker.name`; `error.type` for a failed run |
| `credo.worker.status` | 1 or 0 | `credo.worker.name`, `credo.worker.status`: one series per status, 1 for the current one |
| `credo.worker.restarts` | counter | `credo.worker.name`, continuous workers |
| `credo.worker.consecutive_failures` | gauge | `credo.worker.name`, scheduled workers |
| `credo.config.reload.duration` | histogram, s | `credo.config.reload.result` |
| `credo.config.restart_required` | gauge | none: the keys whose change takes a restart, as of the last published reload; absent before one |

**The request histogram** has the conventions' boundaries, 5 ms to 10 s. It measures every request the executor serves, health probes and scrapes among them, and leaves out one that switched protocols (status 101). A request whose span was sampled is an exemplar of its bucket. It needs no tracing.

**The endpoint** answers in the text format, and in OpenMetrics, which alone carries exemplars, when the scraper asks for it. It has no access record and is a raw response. A collector that fails is logged as `credo: metrics scrape failed` at Error with `module=observability`, and the others are served. A `Group` of another App panics.

**The limit.** Once an instrument has `CardinalityLimit` attribute sets, one of them for the overflow, a new one is counted in the series with `otel_metric_overflow="true"`.

**A pool and a cache** are reported by a component the application hands to `App.Manage`; its `Shutdown` ends the reports. Both constructors return an error for a nil provider, an empty name and a nil function, and accept the no-op provider.

| Instrument | Kind | Attributes beside the name |
| --- | --- | --- |
| `db.client.connection.count` | up-down counter | `db.client.connection.state`: `idle`, `used` |
| `db.client.connection.limit` | up-down counter | absent for a pool without a limit |
| `credo.db.pool.waits`, `credo.db.pool.wait_time` | counters, the second in s | |
| `credo.db.pool.closed` | counter | `credo.db.pool.close_reason`: `max_idle`, `max_idle_time`, `max_lifetime` |
| `credo.cache.reads` | counter | `credo.cache.result`: `hit`, `miss` |
| `credo.cache.loads`, `credo.cache.skipped` | counters | |
| `credo.cache.failures` | counter | `credo.cache.failed`: `load`, `store`, `codec` |

The name is `db.client.connection.pool.name` and `credo.cache.name`. The two names under `db.client.connection` follow conventions that are not stable and may change with a release of the module.

## What a Span Does Not Carry

The module's spans hold no error text, panic value, query, body, header other than the host and the user agent, route parameter value or caller's trace state (a continued trace passes its own on, as W3C requires). The provider does not record the value of a panic that passes through a span's deferred `End`, which the SDK does by default. A value the client chose is cut at 1 KiB and made valid UTF-8, which OTLP's strings are. A metric has no value the client chose, with one exception an application makes itself: `server.address` of an outbound request to a URL that came from a client, such as a webhook's. Give the client that calls those a transport of its own.

## Log Records

A record written with a context that holds a span gets `trace_id` and `span_id` at its root, also from a logger with open groups. It applies to every logger derived from the App's, whenever it was derived, and survives a reload of the `log` section. A `trace_id` at the root of the record or of the logger is kept, and nothing is added. A logger given to a feature, such as `AccessLogConfig.Logger`, is not the App's and is not wrapped.

A record outside a span costs no allocation; one inside a span two, or thirteen from a grouped logger.

## `observabilitytest`

`NewRecorder()` returns a `*Recorder`, a span processor for `TracesConfig.Processor` that keeps the spans that ended. `Spans()` returns them in the order they ended, `Span(tb, name)` the one with a name, and `Reset()` forgets them. `AssertNotHas(tb, values...)` fails the test for each value found in a span: in its name, attributes, events, links, status, trace state, scope or resource, as it is or percent-encoded. It fails as well when no span ended and for an empty value.
