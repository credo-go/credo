package observability

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
)

// The results of a reload.
const (
	reloadPublished      = "published"
	reloadAborted        = "aborted"
	reloadCallbackFailed = "callback_failed"
)

// reloadMetrics measures the configuration reloads.
type reloadMetrics struct {
	duration metric.Float64Histogram
	restart  metric.Int64Gauge
}

func newReloadMetrics(meter metric.Meter) *reloadMetrics {
	return &reloadMetrics{
		duration: must(meter.Float64Histogram("credo.config.reload.duration",
			metric.WithDescription("Duration of configuration reloads."), metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(requestBuckets...))),
		restart: must(meter.Int64Gauge("credo.config.restart_required", metric.WithUnit("{key}"),
			metric.WithDescription("Configuration keys whose change takes a restart, as of the last published reload."))),
	}
}

// reloadTracer returns the credo.ReloadTracer that opens a span with tracer
// and measures with metrics; either may be nil.
func reloadTracer(tracer trace.Tracer, metrics *reloadMetrics) credo.ReloadTracer {
	return func(ctx context.Context) (context.Context, func(config.ReloadResult, error)) {
		start := time.Now()
		var span trace.Span
		if tracer != nil {
			ctx, span = tracer.Start(ctx, "config reload")
		}
		return ctx, func(res config.ReloadResult, err error) {
			result := attribute.String("credo.config.reload.result", reloadResult(res, err))
			if metrics != nil {
				metrics.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(result))
				if res.Published {
					metrics.restart.Record(ctx, int64(len(res.RestartRequired)))
				}
			}
			if span != nil {
				span.SetAttributes(result)
				if err != nil {
					span.SetStatus(codes.Error, "")
				}
				span.End()
			}
		}
	}
}

func reloadResult(res config.ReloadResult, err error) string {
	switch {
	case !res.Published:
		return reloadAborted
	case err != nil:
		return reloadCallbackFailed
	}
	return reloadPublished
}
