package observability

import (
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/credo-go/credo"
)

// providerComponent names the tracer provider in the App's logs and errors.
const providerComponent = "otel.tracer_provider"

// Config configures the module. The zero Config is an unconfigured module:
// it binds what a service may ask for and installs nothing.
type Config struct {
	// ServiceName and ServiceVersion describe the process on every span, as
	// service.name and service.version. A set field wins over the
	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES environment variables,
	// which the OpenTelemetry SDK reads itself.
	ServiceName    string
	ServiceVersion string

	// Traces configures tracing.
	Traces TracesConfig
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

	// RecordPath adds the path to a request's span, as url.path. It is off
	// because a path holds the values of its route parameters; http.route has
	// the pattern, and the access record has the path.
	RecordPath bool
}

// New returns the module for [credo.App.UseModules]. List it first: the
// tracer provider is shut down in reverse registration order, and one that is
// registered after a scheduled worker would be shut down before the worker's
// last run ends, whose span would be lost.
//
// The module binds trace.TracerProvider and propagation.TextMapPropagator,
// the W3C trace context alone. With a processor it also binds the
// *sdktrace.TracerProvider behind the interface, a component whose Shutdown
// flushes the spans within the drain's deadline, and sets OpenTelemetry's
// error handler, which is one for the process, to the App's logger. It leaves
// the global tracer provider and propagator alone.
//
// New panics for more than one Config and for fields that exclude each other.
// Installing a configured module panics when a scheduled worker is already
// registered.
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
	return m
}

// module is the credo.Module New returns.
type module struct {
	cfg Config
}

// Services binds the provider and the propagator and installs the hooks.
func (m *module) Services(app *credo.App) {
	propagator := propagation.TraceContext{}

	if m.cfg.Traces.Processor == nil {
		app.ProvideValue[trace.TracerProvider](noop.NewTracerProvider())
		app.ProvideValue[propagation.TextMapPropagator](propagator)
		if m.cfg.Traces.PropagateOnly {
			app.UseRequestTracer(propagateOnly(propagator))
			app.UseLogHandler(newLogHandler)
		}
		return
	}

	checkListedFirst(app)
	logger := app.Logger().With("module", "observability")
	// Set before the provider is built, which reports an environment variable
	// it cannot read through it.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.Error("credo: opentelemetry error", "error", err)
	}))
	provider := m.newProvider()
	app.ProvideValue(provider, credo.ComponentName(providerComponent))
	app.Alias[trace.TracerProvider, *sdktrace.TracerProvider]()
	app.ProvideValue[propagation.TextMapPropagator](propagator)

	tracer := provider.Tracer(scopeName)
	requests := &requestTracer{
		tracer:     tracer,
		propagator: propagator,
		public:     m.cfg.Traces.PublicEndpoint,
		recordPath: m.cfg.Traces.RecordPath,
	}
	app.UseRequestTracer(requests.trace)
	app.Workers().UseRunTracer(runTracer(tracer))
	app.UseLogHandler(newLogHandler)
}

// Handlers registers nothing.
func (m *module) Handlers(*credo.App) {}

// newProvider builds the SDK's provider over the configured processor.
func (m *module) newProvider() *sdktrace.TracerProvider {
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
