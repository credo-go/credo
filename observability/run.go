package observability

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/fault"
)

// timeoutError is the error.type of a run that exceeded its RunTimeout.
const timeoutError = "timeout"

// runTracer returns the credo.WorkerRunTracer that gives each scheduled run a
// trace of its own, whose root is named after the worker.
func runTracer(tracer trace.Tracer) credo.WorkerRunTracer {
	return func(ctx context.Context, run credo.WorkerRun) (context.Context, func(error)) {
		attrs := make([]attribute.KeyValue, 0, 2)
		attrs = append(attrs, attribute.String("credo.worker.run_id", run.ID))
		if !run.ScheduledAt.IsZero() { // the run of RunOnStart has no scheduled time
			attrs = append(attrs, attribute.String("credo.worker.scheduled_at", run.ScheduledAt.Format(time.RFC3339)))
		}
		ctx, span := tracer.Start(ctx, run.Worker, trace.WithNewRoot(), trace.WithAttributes(attrs...))
		return ctx, func(err error) {
			if err != nil {
				span.SetAttributes(attribute.String("error.type", runErrorType(err)))
				span.SetStatus(codes.Error, "")
			}
			span.End()
		}
	}
}

// runErrorType returns the class of a run's error, never its text: timeout,
// the code of a fault error, the kind of another error that has one, or
// _OTHER.
func runErrorType(err error) string {
	if errors.Is(err, credo.ErrWorkerRunTimeout) {
		return timeoutError
	}
	if f, ok := errors.AsType[*fault.Error](err); ok && f.Code != "" {
		return f.Code
	}
	if kind, ok := fault.KindOf(err); ok && kind != fault.KindUnknown {
		return string(kind)
	}
	return other
}
