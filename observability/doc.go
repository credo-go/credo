// Package observability connects an application to OpenTelemetry: a span for
// each request, each run of a scheduled worker and each configuration reload,
// the trace's identity on the records written inside one, and metrics on a
// Prometheus registry.
//
// It is an application module, listed first in App.UseModules. The
// application builds the exporter and hands it over in OpenTelemetry's own
// type, so it links the exporter it uses and no other:
//
//	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(cfg.CollectorURL))
//	if err != nil {
//		return err
//	}
//	app.UseModules(
//		observability.New(observability.Config{
//			ServiceName: "orders",
//			Traces: observability.TracesConfig{
//				Processor: sdktrace.NewBatchSpanProcessor(exporter),
//			},
//		}),
//		orders.Module{},
//	)
//
// A service that opens spans of its own takes OpenTelemetry's interface,
// which the module binds:
//
//	func NewOrderService(tp trace.TracerProvider, repo OrderRepo) *OrderService
//
// Without a processor the module binds OpenTelemetry's no-op provider and
// installs nothing else, so such a service resolves and a request costs what
// it costs without the module.
//
// [MetricsConfig] turns metrics on and serves them at /metrics. A service
// takes metric.MeterProvider for an instrument of its own, and
// [NewPoolMetrics] and [NewCacheMetrics] report a database's pool and a
// cache.
//
// A span the module opens carries no error text, query, body, header, route
// parameter value or panic value. See [TracesConfig.RecordPath] for the path.
//
// Maturity: experimental
package observability
