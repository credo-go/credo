# Observability Guide

Credo's logs need no setup: every record carries what the request or the run added to its context ([middleware guide](middleware.md)). This guide adds tracing: where a slow request spent its time, and which log records belong to it. The module `observability` connects the App to OpenTelemetry. For the exact contracts see the [observability spec](../specs/observability.md), and for the reasoning [ADR-014](../adr/014-observability.md#the-modules-shape).

The module is experimental: its API may change in any release. Metrics and the spans of outbound calls and SQL statements are not written yet ([TODO.md](../../TODO.md#35-observability-observability)).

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

## What a Span Does Not Carry

Spans are sent to a system that your log records may never reach. The module's own therefore hold no error text, query, body or path: a failed request shows its status and its error code, and the message is on the log record with the same `trace_id`.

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

## Environment Variables

OpenTelemetry's SDK and exporters read `OTEL_*` variables themselves. `config.WithoutProcessEnv()` does not reach them.

| Variable | Read by | Overridden by |
| --- | --- | --- |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | the provider | `ServiceName`, `ServiceVersion` |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | the provider | `Traces.Sampler` |
| `OTEL_BSP_*` | the batch processor | its options |
| `OTEL_EXPORTER_OTLP_*` | the OTLP exporter | its options |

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
