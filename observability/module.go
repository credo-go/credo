package observability

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/credo-go/credo"
)

// tracerComponent names the tracer provider in the App's logs and errors.
const tracerComponent = "otel.tracer_provider"

// Config configures the module. The zero Config is an unconfigured module:
// it binds what a service may ask for and installs nothing.
type Config struct {
	// ServiceName and ServiceVersion describe the process on every span and
	// metric, as service.name and service.version. A set field wins over the
	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES environment variables,
	// which the OpenTelemetry SDK reads itself.
	ServiceName    string
	ServiceVersion string

	// Traces configures tracing.
	Traces TracesConfig

	// Metrics configures metrics.
	Metrics MetricsConfig
}

// TracesConfig configures tracing. Tracing is on when Processor is set.
type TracesConfig struct {
	// Processor receives the spans: sdktrace.NewBatchSpanProcessor with an
	// exporter in production, an observabilitytest.Recorder in a test. The
	// module's provider owns it and shuts it down with the App. The other
	// fields, PropagateOnly apart, have no effect without it.
	Processor sdktrace.SpanProcessor

	// Sampler decides which spans are recorded. Nil keeps the SDK's default:
	// the OTEL_TRACES_SAMPLER environment variable, else the decision of the
	// caller's trace, and every trace that begins here.
	Sampler sdktrace.Sampler

	// PropagateOnly passes a caller's trace on without recording a span, for
	// a service without a collector between two that have one: the trace of a
	// request is in its context and on its records. It excludes Processor and
	// PublicEndpoint.
	PropagateOnly bool

	// PublicEndpoint is for a service that clients on the internet call
	// directly. Each request begins a trace of its own, linked to the one its
	// traceparent header names, so a client neither chooses the trace nor
	// forces it to be sampled.
	PublicEndpoint bool

	// RecordPath adds the path to a request's span, as url.path, and the URL
	// without its query and user information to an outbound request's, as
	// url.full. It is off because a path holds the values of its route
	// parameters; http.route has the pattern, and the access record and the
	// client's log line have the path.
	RecordPath bool
}

// MetricsConfig configures metrics. The other fields have no effect while
// Enabled is false.
type MetricsConfig struct {
	// Enabled turns metrics on: the module builds a meter provider over a
	// Prometheus registry of its own, and serves the registry.
	Enabled bool

	// Path is where the registry is served, /metrics by default. The response
	// names every route, worker and pool: keep it from the internet, behind a
	// Group's middleware or outside what the proxy forwards.
	Path string

	// Group registers the endpoint on a group of the App, whose prefix and
	// middleware then apply to it. Nil registers it on the App.
	Group *credo.Group

	// DisableEndpoint leaves the registry unserved, for an application that
	// serves the *prometheus.Registry itself or only pushes through Readers.
	DisableEndpoint bool

	// Readers receive the metrics beside the registry:
	// sdkmetric.NewPeriodicReader with an exporter pushes them. The module's
	// provider owns them and shuts them down with the App.
	Readers []sdkmetric.Reader

	// CardinalityLimit is the most attribute sets an instrument keeps; what
	// exceeds it is counted in one series with otel_metric_overflow="true".
	// Zero keeps the SDK's 2000. A set of the request histogram costs about 4
	// KB of memory and as much in each scrape.
	CardinalityLimit int
}

// New returns the module for [credo.App.UseModules]. List it first: the
// tracer provider is shut down in reverse registration order, and one that is
// registered after a scheduled worker would be shut down before the worker's
// last run ends, whose span would be lost.
//
// The module binds trace.TracerProvider, metric.MeterProvider and
// propagation.TextMapPropagator, the W3C trace context alone, and a
// *[Transport] for outbound requests. With a
// processor it also binds the *sdktrace.TracerProvider behind the interface,
// a component whose Shutdown flushes the spans within the drain's deadline;
// with metrics on, the *sdkmetric.MeterProvider in the same way and the
// *prometheus.Registry. Either sets OpenTelemetry's error handler, which is
// one for the process, to the App's logger. The global providers and
// propagator are left alone.
//
// New panics for more than one Config, for fields that exclude each other and
// for a negative limit. Installing a configured module panics when a
// scheduled worker is already registered.
func New(cfg ...Config) credo.Module {
	if len(cfg) > 1 {
		panic("observability: New takes at most one Config")
	}
	m := &module{}
	if len(cfg) == 1 {
		m.cfg = cfg[0]
	}
	if t := m.cfg.Traces; t.PropagateOnly {
		if t.Processor != nil {
			panic("observability: Traces.PropagateOnly records no span, and Traces.Processor receives them; set one")
		}
		if t.PublicEndpoint {
			panic("observability: Traces.PropagateOnly passes a caller's trace on, and Traces.PublicEndpoint leaves it; set one")
		}
	}
	if m.cfg.Metrics.CardinalityLimit < 0 {
		panic("observability: Metrics.CardinalityLimit is negative; leave it 0 for the SDK's default")
	}
	return m
}

// module is the credo.Module New returns.
type module struct {
	cfg Config

	// requests is the installed request tracer and registry the metrics'
	// registry; each is nil when its half is off.
	requests *requestTracer
	registry *prometheus.Registry
}

// Services binds the providers and the propagator and installs the hooks.
func (m *module) Services(app *credo.App) {
	propagator := propagation.TraceContext{}
	if m.cfg.Traces.Processor != nil || m.cfg.Metrics.Enabled {
		checkListedFirst(app)
		logger := app.Logger().With("module", "observability")
		// Set before a provider is built, which reports an environment
		// variable it cannot read through it.
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
			logger.Error("credo: opentelemetry error", "error", err)
		}))
	}
	tracer := m.installTraces(app, propagator)
	meter := m.installMetrics(app)
	app.ProvideValue[propagation.TextMapPropagator](propagator)
	app.ProvideValue(newTransport(tracer, meter, propagator, m.cfg.Traces.RecordPath))
	if tracer == nil && meter == nil {
		return
	}

	// The hooks both halves share.
	var runs metric.Float64Histogram
	var reloads *reloadMetrics
	if meter != nil {
		runs = newRunDuration(meter)
		reloads = newReloadMetrics(meter)
	}
	app.Workers().UseRunTracer(runTracer(tracer, runs))
	app.UseReloadTracer(reloadTracer(tracer, reloads))
}

// installTraces binds the tracer provider and installs what tracing alone
// needs. It returns nil when no span is recorded.
func (m *module) installTraces(app *credo.App, propagator propagation.TextMapPropagator) trace.Tracer {
	if m.cfg.Traces.Processor == nil {
		app.ProvideValue[trace.TracerProvider](tracenoop.NewTracerProvider())
		if m.cfg.Traces.PropagateOnly {
			app.UseRequestTracer(propagateOnly(propagator))
			app.UseLogHandler(newLogHandler)
		}
		return nil
	}
	provider := m.newTracerProvider()
	app.ProvideValue(provider, credo.ComponentName(tracerComponent))
	app.Alias[trace.TracerProvider, *sdktrace.TracerProvider]()

	tracer := provider.Tracer(scopeName)
	m.requests = &requestTracer{
		tracer:     tracer,
		propagator: propagator,
		public:     m.cfg.Traces.PublicEndpoint,
		recordPath: m.cfg.Traces.RecordPath,
	}
	app.UseRequestTracer(m.requests.trace)
	app.UseLogHandler(newLogHandler)
	return tracer
}

// installMetrics binds the meter provider and the registry and installs what
// metrics alone needs. It returns nil when metrics are off.
func (m *module) installMetrics(app *credo.App) metric.Meter {
	if !m.cfg.Metrics.Enabled {
		app.ProvideValue[metric.MeterProvider](metricnoop.NewMeterProvider())
		return nil
	}
	m.registry = newRegistry()
	provider := m.newMeterProvider(m.registry)
	app.ProvideValue(m.registry)
	app.ProvideValue(provider, credo.ComponentName(meterComponent))
	app.Alias[metric.MeterProvider, *sdkmetric.MeterProvider]()

	meter := provider.Meter(scopeName)
	app.AddObserver(newRequestMetrics(meter, m.cfg.Metrics.CardinalityLimit))
	observeWorkers(meter, app.Workers())
	return meter
}

// Handlers registers the metrics endpoint.
func (m *module) Handlers(app *credo.App) {
	if m.registry == nil || m.cfg.Metrics.DisableEndpoint {
		return
	}
	served := m.serveMetrics(app)
	if m.requests != nil {
		m.requests.untraced = served
	}
}

// newTracerProvider builds the SDK's provider over the configured processor.
func (m *module) newTracerProvider() *sdktrace.TracerProvider {
	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithSpanProcessor(m.cfg.Traces.Processor),
		sdktrace.WithResource(m.resource()),
		// A span that ends while a panic passes through it, which a deferred
		// End does, would otherwise record the panic's value.
		sdktrace.WithoutPanicRecording(),
	}
	if m.cfg.Traces.Sampler != nil {
		opts = append(opts, sdktrace.WithSampler(m.cfg.Traces.Sampler))
	}
	return sdktrace.NewTracerProvider(opts...)
}

// resource describes the process: the SDK's default, which reads the
// environment, with the configured fields over it.
func (m *module) resource() *resource.Resource {
	var attrs []attribute.KeyValue
	if m.cfg.ServiceName != "" {
		attrs = append(attrs, attribute.String("service.name", m.cfg.ServiceName))
	}
	if m.cfg.ServiceVersion != "" {
		attrs = append(attrs, attribute.String("service.version", m.cfg.ServiceVersion))
	}
	// Merge fails only for two schema URLs that differ, and one side has none.
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(attrs...))
	if err != nil {
		otel.Handle(err)
	}
	return res
}

// checkListedFirst panics when a scheduled worker is already registered. The
// provider has no edge to a worker's loop, so the loop would be stopped after
// it, and the span of the run that ends there dropped with no error. A
// component that takes the provider has an edge and is safe in any order.
func checkListedFirst(app *credo.App) {
	for _, w := range app.Workers().Snapshot() {
		if w.Kind == credo.WorkerKindScheduled {
			panic(fmt.Sprintf("observability: scheduled worker %q is already registered; list observability.New first in App.UseModules, "+
				"so that a run that ends during the shutdown keeps its span", w.Name))
		}
	}
}
