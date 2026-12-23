package observability_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/testutil"
)

// traced returns the module with a synchronous recorder.
func traced(rec sdktrace.SpanProcessor) credo.Module {
	return observability.New(observability.Config{
		ServiceName: "orders",
		Traces:      observability.TracesConfig{Processor: rec, Sampler: sdktrace.AlwaysSample()},
	})
}

// mustPanic returns the text f panics with.
func mustPanic(t *testing.T, f func()) (text string) {
	t.Helper()
	defer func() {
		t.Helper()
		switch v := recover().(type) {
		case nil:
			t.Fatal("no panic")
		case error:
			text = v.Error()
		case string:
			text = v
		default:
			t.Fatalf("panic value %T", v)
		}
	}()
	f()
	return ""
}

// orderService stands for a service that opens spans of its own.
type orderService struct {
	tracer trace.Tracer
}

func newOrderService(tp trace.TracerProvider, _ propagation.TextMapPropagator) *orderService {
	return &orderService{tracer: tp.Tracer("orders")}
}

func (s *orderService) Place(ctx context.Context) {
	_, span := s.tracer.Start(ctx, "place order")
	span.End()
}

// parts is a module made of two functions.
type parts struct {
	services, handlers func(*credo.App)
}

func (p parts) Services(app *credo.App) {
	if p.services != nil {
		p.services(app)
	}
}

func (p parts) Handlers(app *credo.App) {
	if p.handlers != nil {
		p.handlers(app)
	}
}

func hello(c *credo.Context) error { return c.Response().Text(http.StatusOK, "hello") }

func TestUnconfigured(t *testing.T) {
	orders := parts{
		services: func(app *credo.App) { app.Provide(newOrderService) },
		handlers: func(app *credo.App) {
			s := app.MustResolve[*orderService]()
			app.GET("/orders", func(c *credo.Context) error {
				s.Place(c.Context())
				return c.Response().NoContent(http.StatusNoContent)
			})
		},
	}
	// A worker registered before an unconfigured module is not refused: there
	// is no span to lose.
	jobs := parts{services: func(app *credo.App) {
		app.Workers().Scheduled("job", "@every 1h", func(context.Context) error { return nil })
	}}
	app := testutil.NewApp(t, testutil.WithModules(jobs, observability.New(), orders))
	testutil.Start(t, app)
	if app.Has[*sdktrace.TracerProvider]() {
		t.Error("the unconfigured module bound the SDK's provider")
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/orders", nil)
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	app.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
}

func TestUnconfigured_AllocatesNothingMore(t *testing.T) {
	allocs := func(mods ...credo.Module) float64 {
		app := testutil.NewApp(t, testutil.WithModules(mods...))
		app.GET("/hello", hello)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hello", nil)
		app.ServeHTTP(httptest.NewRecorder(), r)
		return testing.AllocsPerRun(200, func() { app.ServeHTTP(httptest.NewRecorder(), r) })
	}
	without, with := allocs(parts{}), allocs(observability.New())
	if with > without {
		t.Errorf("allocations per request: %v with the module, %v without", with, without)
	}
}

func TestNew_Refuses(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	for name, tc := range map[string]struct {
		cfg  []observability.Config
		want string
	}{
		"two configs": {make([]observability.Config, 2), "at most one Config"},
		"propagate only with a processor": {[]observability.Config{{Traces: observability.TracesConfig{
			PropagateOnly: true, Processor: rec}}}, "Traces.Processor"},
		"propagate only at a public endpoint": {[]observability.Config{{Traces: observability.TracesConfig{
			PropagateOnly: true, PublicEndpoint: true}}}, "Traces.PublicEndpoint"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := mustPanic(t, func() { observability.New(tc.cfg...) }); !strings.Contains(got, tc.want) {
				t.Errorf("panic = %q, want it to name %q", got, tc.want)
			}
		})
	}
}

func TestInstall_Refuses(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	job := func(tier credo.Tier) credo.Module {
		return parts{services: func(app *credo.App) {
			app.Workers().Scheduled("sync", "@every 1h", func(context.Context) error { return nil },
				credo.ScheduledConfig{Tier: tier})
		}}
	}
	for name, tc := range map[string]struct {
		mods []credo.Module
		want string
	}{
		"twice":                    {[]credo.Module{traced(rec), traced(rec)}, "TracerProvider"},
		"twice, unconfigured":      {[]credo.Module{observability.New(), observability.New()}, "TracerProvider"},
		"after an ingress worker":  {[]credo.Module{job(credo.TierIngress), traced(rec)}, `"sync" is already registered; list observability.New first`},
		"after an internal worker": {[]credo.Module{job(credo.TierInternal), traced(rec)}, `"sync" is already registered; list observability.New first`},
	} {
		t.Run(name, func(t *testing.T) {
			app := testutil.NewApp(t)
			if got := mustPanic(t, func() { app.UseModules(tc.mods...) }); !strings.Contains(got, tc.want) {
				t.Errorf("panic = %q, want it to contain %q", got, tc.want)
			}
		})
	}
	t.Run("a continuous worker is accepted", func(t *testing.T) {
		testutil.NewApp(t, testutil.WithModules(parts{services: func(app *credo.App) {
			app.Workers().Continuous("loop", func(ctx context.Context) error { <-ctx.Done(); return nil })
		}}, traced(rec)))
	})
}

func TestResource(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg           observability.Config
		name, version string
	}{
		"configured": {observability.Config{ServiceName: "orders", ServiceVersion: "1.2.3"}, "orders", "1.2.3"},
		// The SDK's own fallback names the executable.
		"default": {observability.Config{}, "unknown_service", ""},
	} {
		t.Run(name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			tc.cfg.Traces.Processor = rec
			app := testutil.NewApp(t, testutil.WithModules(observability.New(tc.cfg)))
			_, span := app.MustResolve[trace.TracerProvider]().Tracer("t").Start(t.Context(), "s")
			span.End()
			got := map[string]string{}
			for _, kv := range rec.Ended()[0].Resource().Attributes() {
				got[string(kv.Key)] = kv.Value.String()
			}
			if !strings.HasPrefix(got["service.name"], tc.name) || got["service.version"] != tc.version {
				t.Errorf("resource = %v, want service %q version %q", got, tc.name, tc.version)
			}
		})
	}
}

func TestPanicValueIsNotRecorded(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithModules(traced(rec)))
	tracer := app.MustResolve[trace.TracerProvider]().Tracer("t")
	mustPanic(t, func() {
		_, span := tracer.Start(t.Context(), "s")
		defer span.End()
		panic("secret")
	})
	if n := len(rec.Ended()[0].Events()); n != 0 {
		t.Errorf("the span has %d events, want none", n)
	}
}

func TestErrorHandler(t *testing.T) {
	buf := testutil.NewLogBuffer()
	testutil.NewApp(t, testutil.WithLogBuffer(buf), testutil.WithModules(traced(tracetest.NewSpanRecorder())))
	otel.Handle(errors.New("export failed"))
	buf.AssertHas(t, testutil.LogEntry{Level: "ERROR", Message: "credo: opentelemetry error",
		Attrs: map[string]any{"module": "observability", "error": "export failed"}})
}

// stuckExporter is a collector that cannot be reached: an export returns when
// its context ends.
type stuckExporter struct{}

func (stuckExporter) ExportSpans(ctx context.Context, _ []sdktrace.ReadOnlySpan) error {
	<-ctx.Done()
	return ctx.Err()
}
func (stuckExporter) Shutdown(context.Context) error { return nil }

func TestUnreachableCollector(t *testing.T) {
	batch := sdktrace.NewBatchSpanProcessor(stuckExporter{},
		sdktrace.WithBatchTimeout(time.Millisecond), sdktrace.WithExportTimeout(time.Hour))
	app := testutil.NewApp(t, testutil.WithModules(traced(batch)))
	testutil.Start(t, app)
	tracer := app.MustResolve[trace.TracerProvider]().Tracer("t")

	begin := time.Now()
	for range 5000 { // more than the processor's queue holds
		_, span := tracer.Start(t.Context(), "s")
		span.End()
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("5000 spans took %v while the collector was stuck", took)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	begin = time.Now()
	err := app.Shutdown(ctx)
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("shutdown took %v past a deadline of 200ms", took)
	}
	if err == nil || !strings.Contains(err.Error(), "otel.tracer_provider") {
		t.Errorf("shutdown error = %v, want it to name the provider", err)
	}
}
