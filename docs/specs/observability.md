# Observability Module Specification

**Status:** Tracing implemented (experimental); metrics planned **Package:** `observability/`, `observability/observabilitytest/`, a module of its own **ADR:** [ADR-014](../adr/014-observability.md#the-modules-shape) **Guide:** [Observability guide](../guides/observability.md)

This spec owns the module that connects an App to OpenTelemetry: what it binds, the spans it opens and what they carry. The seams it installs belong to the [HTTP features](http-features.md#observability-contract), [worker](worker.md) and [configuration](config.md) specs.

## API

```go
func New(cfg ...Config) credo.Module

type Config struct {
    ServiceName    string
    ServiceVersion string
    Traces         TracesConfig
}
```

| `TracesConfig` field | Default | Meaning |
| --- | --- | --- |
| `Processor` | nil | An `sdktrace.SpanProcessor`. Tracing is on when it is set |
| `Sampler` | the SDK's | An `sdktrace.Sampler`. Nil keeps `OTEL_TRACES_SAMPLER`, else the caller's decision and every trace that begins here |
| `PropagateOnly` | off | Passes a caller's trace on and records no span |
| `PublicEndpoint` | off | Each request begins a trace of its own, linked to the caller's |
| `RecordPath` | off | Adds `url.path` to a request's span |

`New` panics for more than one `Config`, for `PropagateOnly` with a `Processor` and for `PropagateOnly` with `PublicEndpoint`. The other fields of `TracesConfig` have no effect without a processor, so an application can leave the processor out where there is no collector.

## What It Binds and Installs

| | Unconfigured | `PropagateOnly` | With a processor |
| --- | --- | --- | --- |
| `trace.TracerProvider` | OpenTelemetry's no-op | no-op | an alias of the SDK's provider |
| `*sdktrace.TracerProvider` | — | — | bound, the component `otel.tracer_provider` |
| `propagation.TextMapPropagator` | W3C trace context | same | same |
| Request tracer | — | reads `traceparent` | a span per request |
| Run tracer | — | — | a span per scheduled run |
| Log handler | — | yes | yes |
| OpenTelemetry's error handler | — | — | the App's logger, `credo: opentelemetry error` at Error with `module=observability` |

An unconfigured module costs a request nothing. The error handler is one value for the process, so of two Apps the last one installed has it. The global tracer provider and propagator are left alone.

The SDK's provider is an internal component with no `Start`. Its `Shutdown` flushes what the processor holds within the drain's deadline; a flush that does not finish is abandoned and reported in the `LifecycleError` under the component's name.

**Order.** The module is listed first in `App.UseModules`. Installing it with a processor panics when a scheduled worker is already registered, naming the worker: the loop would stop after the provider, and the span of its last run would be lost.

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

**Not traced:** the health probes `App.UseHealth` registered and requests the lifecycle refuses before the executor.

**Long exchanges.** A WebSocket connection or a streamed response is one span, exported when it ends.

## The Run Span

Each run of a scheduled worker is a trace of its own: a root span named after the worker, with `credo.worker.run_id` and, unless the run is the one of `RunOnStart`, `credo.worker.scheduled_at` (RFC 3339). A failed run has the error status and an `error.type`: `timeout` for `ErrWorkerRunTimeout`, the code of a `fault.Error`, the kind of another `fault.Provider`, else `_OTHER`. A run that the shutdown cut short is no failure. A continuous worker has no span.

## What a Span Does Not Carry

The module's spans hold no error text, panic value, query, body, header other than the host and the user agent, route parameter value or caller's trace state (a continued trace passes its own on, as W3C requires). The provider does not record the value of a panic that passes through a span's deferred `End`, which the SDK does by default. A value the client chose is cut at 1 KiB and made valid UTF-8, which OTLP's strings are.

## Log Records

A record written with a context that holds a span gets `trace_id` and `span_id` at its root, also from a logger with open groups. It applies to every logger derived from the App's, whenever it was derived, and survives a reload of the `log` section. A `trace_id` at the root of the record or of the logger is kept, and nothing is added. A logger given to a feature, such as `AccessLogConfig.Logger`, is not the App's and is not wrapped.

A record outside a span costs no allocation; one inside a span two, or thirteen from a grouped logger.

## `observabilitytest`

`NewRecorder()` returns a `*Recorder`, a span processor for `TracesConfig.Processor` that keeps the spans that ended. `Spans()` returns them in the order they ended, `Span(tb, name)` the one with a name, and `Reset()` forgets them. `AssertNotHas(tb, values...)` fails the test for each value found in a span: in its name, attributes, events, links, status, trace state, scope or resource, as it is or percent-encoded. It fails as well when no span ended and for an empty value.
