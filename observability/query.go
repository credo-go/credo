package observability

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo/store"
)

// maxStatement bounds the text of a statement on a span.
const maxStatement = 4096

// NewQueryTracer returns a [store.QueryTracer] that opens a client span for
// each statement, a child of the span in the context the statement was called
// with. Hand it to the database where it is opened:
//
//	func NewDB(cfg sqldb.Config, tp trace.TracerProvider) (*sqldb.DB, error) {
//		return sqldb.Open(&cfg, sqldb.WithQueryTracer(observability.NewQueryTracer(tp)))
//	}
//
// The span is named after the operation and the table and carries the
// statement with a question mark for each value. A failure has the kind of
// its error, never its text, which can quote a value.
//
// It panics for a nil provider.
func NewQueryTracer(tp trace.TracerProvider) store.QueryTracer {
	if tp == nil {
		panic("observability: NewQueryTracer: nil trace.TracerProvider")
	}
	tracer := tp.Tracer(scopeName)
	return func(ctx context.Context, q store.Query) (context.Context, func(error)) {
		attrs := append(make([]attribute.KeyValue, 0, 3), attribute.String("db.system.name", q.System))
		name := q.System
		if q.Operation != "" {
			name = q.Operation
			attrs = append(attrs, attribute.String("db.operation.name", q.Operation))
		}
		if q.Table != "" {
			name += " " + q.Table
			attrs = append(attrs, attribute.String("db.collection.name", q.Table))
		}
		ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
		if !span.IsRecording() {
			return ctx, nil
		}
		if q.Statement != nil {
			if text := q.Statement(); text != "" {
				span.SetAttributes(attribute.String("db.query.text", bounded(text, maxStatement)))
			}
		}
		return ctx, func(err error) { endCallSpan(span, err) }
	}
}

// endCallSpan ends the span of a call to a store. A call its caller gave up is
// no failure.
func endCallSpan(span trace.Span, err error) {
	if err != nil {
		class := failureType(err)
		if class == other {
			class = callErrorType(err)
		}
		if class != canceledError {
			span.SetStatus(codes.Error, "")
		}
		span.SetAttributes(attribute.String("error.type", class))
	}
	span.End()
}
