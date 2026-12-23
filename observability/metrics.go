package observability

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/credo-go/credo"
)

const (
	// meterComponent names the meter provider in the App's logs and errors.
	meterComponent = "otel.meter_provider"

	// defaultMetricsPath is where the registry is served.
	defaultMetricsPath = "/metrics"

	// defaultCardinalityLimit is the SDK's own, repeated because the cache of
	// attribute sets has the same bound.
	defaultCardinalityLimit = 2000
)

// requestBuckets are the conventions' boundaries for a request's duration.
var requestBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

// runBuckets reach from a run that polls a table to one that takes an hour.
var runBuckets = []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 300, 600, 1800, 3600}

// metricsRoute marks the route the registry is served at.
var metricsRoute = credo.NewKey[bool]("observability.metrics_route")

// newMeterProvider builds the SDK's provider over the registry and the
// configured readers.
func (m *module) newMeterProvider(reg *prometheus.Registry) *sdkmetric.MeterProvider {
	exporter, err := otelprom.New(otelprom.WithRegisterer(reg))
	if err != nil { // the registry is new, so nothing can collide
		panic(fmt.Sprintf("observability: %v", err))
	}
	opts := []sdkmetric.Option{
		sdkmetric.WithResource(m.resource()),
		sdkmetric.WithReader(exporter),
	}
	for _, r := range m.cfg.Metrics.Readers {
		opts = append(opts, sdkmetric.WithReader(r))
	}
	if limit := m.cfg.Metrics.CardinalityLimit; limit > 0 {
		opts = append(opts, sdkmetric.WithCardinalityLimit(limit))
	}
	return sdkmetric.NewMeterProvider(opts...)
}

// newRegistry returns a registry with the collectors of the Go runtime and
// the process.
func newRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return reg
}

// serveMetrics registers the route the registry is served at and returns it.
func (m *module) serveMetrics(app *credo.App) endpoint {
	path := m.cfg.Metrics.Path
	if path == "" {
		path = defaultMetricsPath
	}
	handler := promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{
		ErrorLog: scrapeLog{app.Logger().With("module", "observability")},
		// A collector that fails costs its own series, not the whole scrape.
		ErrorHandling:     promhttp.ContinueOnError,
		EnableOpenMetrics: true, // the format that carries exemplars
	})
	h := func(c *credo.Context) error {
		handler.ServeHTTP(c.Response(), c.Request().Std())
		return nil
	}
	var route *credo.Route
	if g := m.cfg.Metrics.Group; g != nil {
		route = g.GET(path, h)
	} else {
		route = app.GET(path, h)
	}
	route.SetMeta(credo.MetaAccessLog, false).SetMeta(credo.MetaRawResponse, true).SetMeta(metricsRoute, true)

	for _, info := range app.Routes() {
		if ours, _ := info.GetMeta(metricsRoute); ours {
			return endpoint{host: info.Host, path: info.Pattern}
		}
	}
	panic("observability: Metrics.Group belongs to a different App; " +
		"pass a group created on this App, or leave Group nil to serve the metrics on the App's root")
}

// endpoint is the path the metrics are served at, and the host when their
// group has one. Its own requests get no span.
type endpoint struct{ host, path string }

// serves reports whether r is a scrape. A path or host with a parameter
// matches no request, which is then traced.
func (e endpoint) serves(r *http.Request) bool {
	if e.path == "" || r.URL.Path != e.path || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	if e.host == "" {
		return true
	}
	host, _ := splitHostPort(r.Host)
	return strings.EqualFold(host, e.host)
}

// scrapeLog writes what a scrape could not collect to the App's logger.
type scrapeLog struct{ logger *slog.Logger }

func (l scrapeLog) Println(v ...any) {
	l.logger.Error("credo: metrics scrape failed", "error", strings.TrimSpace(fmt.Sprintln(v...)))
}

// must returns an instrument or panics: a name or unit this package wrote
// wrong is the only cause.
func must[T any](instrument T, err error) T {
	if err != nil {
		panic(fmt.Sprintf("observability: %v", err))
	}
	return instrument
}

// requestMetrics observes the duration of each request.
type requestMetrics struct {
	duration metric.Float64Histogram

	// options holds the attributes of a combination seen before, since
	// building them costs more than the measurement. It holds as many as the
	// instrument has series.
	options sync.Map // requestLabels → []metric.RecordOption
	held    atomic.Int64
	limit   int64
}

// requestLabels are the attributes of a request's measurement. Each is
// chosen by the application or from a fixed set, never by the client.
type requestLabels struct {
	method, route, scheme, errorType string
	status                           int
}

func newRequestMetrics(meter metric.Meter, limit int) *requestMetrics {
	if limit <= 0 {
		limit = defaultCardinalityLimit
	}
	return &requestMetrics{
		limit: int64(limit),
		duration: must(meter.Float64Histogram("http.server.request.duration",
			metric.WithDescription("Duration of HTTP server requests."), metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(requestBuckets...))),
	}
}

// Observe implements credo.Observer. The exchange's context holds the
// request's span, from which the SDK takes the exemplar.
func (m *requestMetrics) Observe(ex *credo.Exchange) {
	if ex.Status() == http.StatusSwitchingProtocols {
		return // the connection's lifetime, not a request's duration
	}
	labels := requestLabels{
		method:    knownMethod(ex.Method()),
		route:     ex.Route().Pattern,
		scheme:    ex.Scheme(),
		errorType: requestErrorType(ex),
		status:    ex.Status(),
	}
	m.duration.Record(ex.Context(), ex.Duration().Seconds(), m.recordOptions(labels)...)
}

func (m *requestMetrics) recordOptions(labels requestLabels) []metric.RecordOption {
	if opts, ok := m.options.Load(labels); ok {
		return opts.([]metric.RecordOption)
	}
	attrs := make([]attribute.KeyValue, 0, 5)
	attrs = append(attrs,
		attribute.String("http.request.method", labels.method),
		attribute.String("url.scheme", labels.scheme),
		attribute.Int("http.response.status_code", labels.status),
	)
	if labels.route != "" {
		attrs = append(attrs, attribute.String("http.route", labels.route))
	}
	if labels.errorType != "" {
		attrs = append(attrs, attribute.String("error.type", labels.errorType))
	}
	opts := []metric.RecordOption{metric.WithAttributeSet(attribute.NewSet(attrs...))}
	if m.held.Load() < m.limit {
		if _, loaded := m.options.LoadOrStore(labels, opts); !loaded {
			m.held.Add(1)
		}
	}
	return opts
}

// newRunDuration returns the histogram of the scheduled runs.
func newRunDuration(meter metric.Meter) metric.Float64Histogram {
	return must(meter.Float64Histogram("credo.worker.run.duration",
		metric.WithDescription("Duration of the runs of scheduled workers."), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(runBuckets...)))
}

// recordRun records a run that began at start.
func recordRun(ctx context.Context, duration metric.Float64Histogram, worker string, start time.Time, err error) {
	attrs := make([]attribute.KeyValue, 0, 2)
	attrs = append(attrs, workerName(worker))
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", runErrorType(err)))
	}
	duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
}

func workerName(name string) attribute.KeyValue { return attribute.String("credo.worker.name", name) }

// workerStatuses are the states a worker's status is reported over.
var workerStatuses = [...]credo.WorkerStatus{
	credo.WorkerStatusPending, credo.WorkerStatusRunning, credo.WorkerStatusBackoff,
	credo.WorkerStatusWaiting, credo.WorkerStatusStopped, credo.WorkerStatusFailed,
}

// observeWorkers reports the state of every worker at each collection.
func observeWorkers(meter metric.Meter, workers *credo.Workers) {
	status := must(meter.Int64ObservableUpDownCounter("credo.worker.status", metric.WithUnit("{worker}"),
		metric.WithDescription("1 for the worker's current status, 0 for the others.")))
	restarts := must(meter.Int64ObservableCounter("credo.worker.restarts", metric.WithUnit("{restart}"),
		metric.WithDescription("Restarts of a continuous worker.")))
	failures := must(meter.Int64ObservableGauge("credo.worker.consecutive_failures", metric.WithUnit("{failure}"),
		metric.WithDescription("Failed runs of a scheduled worker since its last success.")))
	must(meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for _, w := range workers.Snapshot() {
			name := workerName(w.Name)
			for _, s := range workerStatuses {
				var current int64
				if s == w.Status {
					current = 1
				}
				o.ObserveInt64(status, current, metric.WithAttributes(name, attribute.String("credo.worker.status", string(s))))
			}
			if w.Kind == credo.WorkerKindScheduled {
				o.ObserveInt64(failures, w.ConsecutiveFailures, metric.WithAttributes(name))
			} else {
				o.ObserveInt64(restarts, w.Restarts, metric.WithAttributes(name))
			}
		}
		return nil
	}, status, restarts, failures))
}
