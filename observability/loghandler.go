package observability

import (
	"context"
	"log/slog"
	"slices"

	"go.opentelemetry.io/otel/trace"
)

const (
	traceIDKey = "trace_id"
	spanIDKey  = "span_id"
)

// logHandler adds the identity of the span in a record's context to the
// record, as trace_id and span_id at its root. Attributes a handler adds to a
// record land inside a group the logger opened, so from the first group on it
// keeps the handler before the group and the steps taken since, and takes
// them again behind the identity for a record written inside a span.
//
// A trace_id at the root of the record or of the logger is kept, and nothing
// is added beside it.
type logHandler struct {
	inner slog.Handler
	root  slog.Handler // the handler before the first group; nil when none is open
	steps []logStep    // from the first group on
	named bool         // the logger has a trace_id at the root
}

// logStep is one WithGroup or, with no group, one WithAttrs.
type logStep struct {
	group string
	attrs []slog.Attr
}

func (s logStep) take(h slog.Handler) slog.Handler {
	if s.group != "" {
		return h.WithGroup(s.group)
	}
	return h.WithAttrs(s.attrs)
}

// newLogHandler is the wrap given to App.UseLogHandler.
func newLogHandler(inner slog.Handler) slog.Handler { return &logHandler{inner: inner} }

// Enabled reports what the wrapped handler does.
func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

// Handle passes the record on, with the identity of its context's span.
func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	span := trace.SpanContextFromContext(ctx)
	if !span.IsValid() || h.named {
		return h.inner.Handle(ctx, r)
	}
	traceID := slog.String(traceIDKey, span.TraceID().String())
	spanID := slog.String(spanIDKey, span.SpanID().String())

	if h.root == nil {
		named := false
		r.Attrs(func(a slog.Attr) bool {
			named = a.Key == traceIDKey
			return !named
		})
		if !named {
			r = r.Clone()
			r.AddAttrs(traceID, spanID)
		}
		return h.inner.Handle(ctx, r)
	}

	out := h.root.WithAttrs([]slog.Attr{traceID, spanID})
	for _, step := range h.steps {
		out = step.take(out)
	}
	return out.Handle(ctx, r)
}

// WithAttrs returns the handler with attrs added.
func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	next := h.with(logStep{attrs: attrs})
	if h.root == nil {
		next.named = h.named || slices.ContainsFunc(attrs, func(a slog.Attr) bool { return a.Key == traceIDKey })
	}
	return next
}

// WithGroup returns the handler with the group opened.
func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.with(logStep{group: name})
}

// with returns the handler after one more step.
func (h *logHandler) with(step logStep) *logHandler {
	next := &logHandler{inner: step.take(h.inner), root: h.root, named: h.named}
	if h.root == nil && step.group != "" {
		next.root = h.inner
	}
	if next.root != nil {
		next.steps = append(slices.Clip(h.steps), step)
	}
	return next
}
