package observability_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/testutil"
)

// measured returns the module with metrics on and tracing off.
func measured(change ...func(*observability.MetricsConfig)) credo.Module {
	cfg := observability.MetricsConfig{Enabled: true}
	for _, f := range change {
		f(&cfg)
	}
	return observability.New(observability.Config{ServiceName: "orders", Metrics: cfg})
}

// scrape returns the body the metrics endpoint answers with.
func scrape(t *testing.T, app *credo.App, path string, accept ...string) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	for _, a := range accept {
		r.Header.Set("Accept", a)
	}
	app.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

// sample returns the value of the one series of a metric that has the labels,
// each written as name="value", and whether there is one.
func sample(t *testing.T, body, name string, labels ...string) (float64, bool) {
	t.Helper()
	var value float64
	found := false
lines:
	for line := range strings.Lines(body) {
		rest, ok := strings.CutPrefix(line, name)
		if !ok || (rest[0] != '{' && rest[0] != ' ') {
			continue
		}
		for _, l := range labels {
			if !strings.Contains(rest, l) {
				continue lines
			}
		}
		if found {
			t.Fatalf("more than one series of %s has %v", name, labels)
		}
		fields := strings.Fields(rest[strings.LastIndex(rest, "}")+1:])
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			t.Fatal(err)
		}
		value, found = v, true
	}
	return value, found
}

// wantSample fails the test unless the series has the value.
func wantSample(t *testing.T, body string, want float64, name string, labels ...string) {
	t.Helper()
	if got, ok := sample(t, body, name, labels...); !ok || got != want {
		t.Errorf("%s%v = %v (found: %v), want %v", name, labels, got, ok, want)
	}
}

func TestMetrics_Off(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithModules(traced(tracetest.NewSpanRecorder())))
	app.MustResolve[metric.MeterProvider]()
	if app.Has[*prometheus.Registry]() || app.Has[*sdkmetric.MeterProvider]() {
		t.Error("a registry or a provider is bound with metrics off")
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("GET /metrics: status %d with metrics off", w.Code)
	}
}

const requestCount = "http_server_request_duration_seconds_count"

func TestRequestMetrics(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithModules(measured()))
	app.GET("/users/{id}", hello)
	app.GET("/fail", func(*credo.Context) error { return errors.New("secret") })
	app.GET("/teapot", func(*credo.Context) error { return credo.NewHTTPError(http.StatusTeapot, "no_coffee") })
	app.GET("/gone", func(c *credo.Context) error { return c.Context().Err() })
	app.GET("/switch", func(c *credo.Context) error {
		c.Response().WriteHeader(http.StatusSwitchingProtocols)
		return nil
	})

	serve := func(ctx context.Context, method, path string) {
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, method, path, nil))
	}
	serve(t.Context(), http.MethodGet, "/users/1")
	serve(t.Context(), http.MethodGet, "/users/2")
	serve(t.Context(), http.MethodGet, "/fail")
	serve(t.Context(), http.MethodGet, "/teapot")
	serve(t.Context(), http.MethodGet, "/nowhere/1")
	serve(t.Context(), http.MethodGet, "/nowhere/2")
	serve(t.Context(), "BREW", "/users/1")
	serve(t.Context(), http.MethodGet, "/switch")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	serve(ended, http.MethodGet, "/gone")

	body := scrape(t, app, "/metrics")
	const get, scheme = `http_request_method="GET"`, `url_scheme="http"`
	wantSample(t, body, 2, requestCount, get, scheme, `http_route="/users/{id}"`, `http_response_status_code="200"`)
	wantSample(t, body, 1, requestCount, get, `http_route="/fail"`, `http_response_status_code="500"`, `error_type="internal_server_error"`)
	wantSample(t, body, 1, requestCount, get, `http_route="/teapot"`, `http_response_status_code="418"`, `error_type="no_coffee"`)
	wantSample(t, body, 2, requestCount, get, `http_response_status_code="404"`)
	wantSample(t, body, 1, requestCount, `http_request_method="_OTHER"`)
	// The request's own context has ended and it is measured all the same.
	wantSample(t, body, 1, requestCount, `http_route="/gone"`, `http_response_status_code="499"`, `error_type="client_closed_request"`)
	if _, ok := sample(t, body, requestCount, `http_route="/switch"`); ok {
		t.Error("a request that switched protocols is measured")
	}
	if strings.Contains(body, "nowhere") {
		t.Error("the path of an unmatched request is a label")
	}
	if !strings.Contains(body, `http_server_request_duration_seconds_bucket`) || !strings.Contains(body, `le="0.075"`) {
		t.Error("the histogram does not have the conventions' boundaries")
	}
	for _, name := range []string{"go_goroutines", "process_start_time_seconds", `target_info{service_name="orders"`} {
		if !strings.Contains(body, name) {
			t.Errorf("no %s", name)
		}
	}
}

func TestRequestMetrics_Exemplar(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithModules(observability.New(observability.Config{
		Traces:  observability.TracesConfig{Processor: rec},
		Metrics: observability.MetricsConfig{Enabled: true},
	})))
	app.GET("/hello", hello)
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hello", nil))

	want := `trace_id="` + one(t, rec).SpanContext().TraceID().String() + `"`
	if body := scrape(t, app, "/metrics", "application/openmetrics-text;version=1.0.0"); !strings.Contains(body, want) {
		t.Errorf("no exemplar with %s", want)
	}
	if body := scrape(t, app, "/metrics"); strings.Contains(body, want) {
		t.Error("the plain text format carries an exemplar")
	}
}

func TestCardinalityLimit(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithModules(measured(func(c *observability.MetricsConfig) { c.CardinalityLimit = 3 })))
	for i := range 6 {
		app.GET("/r"+strconv.Itoa(i), hello)
	}
	for i := range 12 {
		path := "/r" + strconv.Itoa(i%6)
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	}
	body := scrape(t, app, "/metrics")
	wantSample(t, body, 2, requestCount, `http_route="/r0"`)
	wantSample(t, body, 8, requestCount, `otel_metric_overflow="true"`)
}

func TestMetricsEndpoint(t *testing.T) {
	t.Run("has no span and no access record", func(t *testing.T) {
		rec := tracetest.NewSpanRecorder()
		buf := testutil.NewLogBuffer()
		app := testutil.NewApp(t, testutil.WithLogBuffer(buf), testutil.WithModules(observability.New(observability.Config{
			Traces:  observability.TracesConfig{Processor: rec},
			Metrics: observability.MetricsConfig{Enabled: true},
		})))
		app.UseAccessLog()
		scrape(t, app, "/metrics")
		if n := len(rec.Started()); n != 0 {
			t.Errorf("%d spans for a scrape", n)
		}
		for _, e := range buf.Entries() {
			if e["path"] == "/metrics" {
				t.Errorf("a scrape has an access record: %v", e)
			}
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/metrics", nil))
		if w.Code != http.StatusMethodNotAllowed || len(rec.Ended()) != 1 {
			t.Errorf("POST: status %d, %d spans; want 405 and one", w.Code, len(rec.Ended()))
		}
	})
	t.Run("on a group", func(t *testing.T) {
		rec := tracetest.NewSpanRecorder()
		app := testutil.NewApp(t)
		g := app.Host("admin.example.com").Group("/internal")
		g.Middleware(func(next credo.Handler) credo.Handler {
			return func(c *credo.Context) error {
				if c.Request().Header.Get("Authorization") == "" {
					return credo.ErrUnauthorized
				}
				return next(c)
			}
		})
		app.UseModules(observability.New(observability.Config{
			Traces:  observability.TracesConfig{Processor: rec},
			Metrics: observability.MetricsConfig{Enabled: true, Group: g, Path: "/prom"},
		}))
		get := func(host, auth string) int {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+host+"/internal/prom", nil)
			r.Header.Set("Authorization", auth)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			return w.Code
		}
		if a, b := get("admin.example.com", ""), get("admin.example.com:8080", "x"); a != 401 || b != 200 || len(rec.Started()) != 0 {
			t.Errorf("status %d without and %d with the credential, %d spans", a, b, len(rec.Started()))
		}
		if code := get("www.example.com", "x"); code != 404 || len(rec.Ended()) != 1 {
			t.Errorf("another host: status %d, %d spans; want 404 and one", code, len(rec.Ended()))
		}
	})
	t.Run("a group of another App", func(t *testing.T) {
		other := testutil.NewApp(t).Group("/internal")
		app := testutil.NewApp(t)
		got := mustPanic(t, func() {
			app.UseModules(measured(func(c *observability.MetricsConfig) { c.Group = other }))
		})
		if !strings.Contains(got, "Metrics.Group belongs to a different App") {
			t.Errorf("panic = %q", got)
		}
	})
	t.Run("disabled", func(t *testing.T) {
		app := testutil.NewApp(t, testutil.WithModules(measured(func(c *observability.MetricsConfig) { c.DisableEndpoint = true })))
		if families, err := app.MustResolve[*prometheus.Registry]().Gather(); err != nil || len(families) == 0 {
			t.Errorf("the registry gathers %d families, %v", len(families), err)
		}
		if routes := app.Routes(); len(routes) != 0 {
			t.Errorf("routes = %v", routes)
		}
	})
	t.Run("compressed once", func(t *testing.T) {
		app := testutil.NewApp(t, testutil.WithModules(measured()))
		app.UseCompress()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil)
		r.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if got := w.Header().Values("Content-Encoding"); len(got) != 1 || got[0] != "gzip" {
			t.Errorf("Content-Encoding = %q", got)
		}
	})
	t.Run("a collector that fails", func(t *testing.T) {
		buf := testutil.NewLogBuffer()
		app := testutil.NewApp(t, testutil.WithLogBuffer(buf), testutil.WithModules(measured()))
		app.MustResolve[*prometheus.Registry]().MustRegister(brokenCollector{})
		if body := scrape(t, app, "/metrics"); !strings.Contains(body, "go_goroutines") {
			t.Error("one collector that fails hides the others")
		}
		buf.AssertHas(t, testutil.LogEntry{Level: "ERROR", Message: "credo: metrics scrape failed",
			Attrs: map[string]any{"module": "observability"}})
	})
}

type brokenCollector struct{}

func (brokenCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- prometheus.NewDesc("broken", "Always fails.", nil, nil)
}

func (b brokenCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.NewInvalidMetric(prometheus.NewDesc("broken", "Always fails.", nil, nil), errors.New("broken"))
}

// Two Apps of one process share no series, and a service's instrument is
// served beside the module's.
func TestMetrics_ServiceInstrument(t *testing.T) {
	build := func() *credo.App {
		app := testutil.NewApp(t, testutil.WithModules(measured()))
		placed, err := app.MustResolve[metric.MeterProvider]().Meter("orders").Int64Counter("orders.placed")
		if err != nil {
			t.Fatal(err)
		}
		placed.Add(t.Context(), 3)
		return app
	}
	first, second := build(), build()
	wantSample(t, scrape(t, first, "/metrics"), 3, "orders_placed_total")
	wantSample(t, scrape(t, second, "/metrics"), 3, "orders_placed_total")
}

// pushed is an exporter that keeps what it was sent.
type pushed struct{ names map[string]bool }

func (*pushed) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}
func (*pushed) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}
func (p *pushed) Export(_ context.Context, rm *metricdata.ResourceMetrics) error {
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			p.names[m.Name] = true
		}
	}
	return nil
}
func (*pushed) ForceFlush(context.Context) error { return nil }
func (*pushed) Shutdown(context.Context) error   { return nil }

func TestMetrics_Readers(t *testing.T) {
	exporter := &pushed{names: map[string]bool{}}
	app := testutil.NewApp(t, testutil.WithModules(measured(func(c *observability.MetricsConfig) {
		c.Readers = []sdkmetric.Reader{sdkmetric.NewPeriodicReader(exporter, sdkmetric.WithInterval(time.Hour))}
	})))
	app.GET("/hello", hello)
	testutil.Start(t, app)
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hello", nil))
	wantSample(t, scrape(t, app, "/metrics"), 1, requestCount, `http_route="/hello"`)
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !exporter.names["http.server.request.duration"] {
		t.Errorf("the shutdown pushed %v", exporter.names)
	}
}

func TestWorkerMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := testutil.NewApp(t, testutil.WithModules(measured(), parts{services: func(app *credo.App) {
			app.Workers().Scheduled("good", "@every 1h", func(context.Context) error { time.Sleep(2 * time.Second); return nil })
			app.Workers().Scheduled("bad", "@every 1h", func(context.Context) error { return errors.New("secret") })
			app.Workers().Continuous("loop", func(ctx context.Context) error {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(100 * time.Minute):
					return errors.New("secret")
				}
			})
		}}))
		testutil.Start(t, app)
		time.Sleep(2*time.Hour + time.Minute)
		synctest.Wait()

		body := scrape(t, app, "/metrics")
		const runs = "credo_worker_run_duration_seconds"
		wantSample(t, body, 2, runs+"_count", `credo_worker_name="good"`)
		wantSample(t, body, 4, runs+"_sum", `credo_worker_name="good"`)
		wantSample(t, body, 2, runs+"_count", `credo_worker_name="bad"`, `error_type="_OTHER"`)
		wantSample(t, body, 1, "credo_worker_status", `credo_worker_name="good"`, `credo_worker_status="waiting"`)
		wantSample(t, body, 0, "credo_worker_status", `credo_worker_name="good"`, `credo_worker_status="pending"`)
		wantSample(t, body, 1, "credo_worker_status", `credo_worker_name="loop"`, `credo_worker_status="running"`)
		wantSample(t, body, 1, "credo_worker_restarts_total", `credo_worker_name="loop"`)
		wantSample(t, body, 2, "credo_worker_consecutive_failures", `credo_worker_name="bad"`)
		wantSample(t, body, 0, "credo_worker_consecutive_failures", `credo_worker_name="good"`)
		if _, ok := sample(t, body, runs+"_count", `credo_worker_name="loop"`); ok {
			t.Error("a continuous worker has a run duration")
		}
	})
}
