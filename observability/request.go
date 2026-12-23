package observability

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
)

const (
	// scopeName names this package as the instrumentation of its spans.
	scopeName = "github.com/credo-go/credo/observability"

	// other is the conventions' value for one outside a known set.
	other = "_OTHER"

	// maxClientValue bounds what a span keeps of a value the client chose. A
	// header can be a megabyte, and a processor queues thousands of spans.
	maxClientValue = 1024
)

// requestTracer opens and ends a request's span.
type requestTracer struct {
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	public     bool
	recordPath bool

	// untraced is the metrics endpoint, set while the routes are registered.
	untraced endpoint
}

// trace is the credo.RequestTracer. What a sampler may read is set when the
// span starts; what the App derives, the route among it, when it ends.
func (t *requestTracer) trace(r *http.Request) (context.Context, func(*credo.Exchange)) {
	if t.untraced.serves(r) {
		return nil, nil
	}
	ctx := r.Context()
	opts := make([]trace.SpanStartOption, 0, 4)
	if trace.SpanContextFromContext(ctx).IsValid() {
		// The request is inside a span of this process, of the App this one is
		// mounted in: its traceparent header was read there.
		opts = append(opts, trace.WithSpanKind(trace.SpanKindInternal))
	} else {
		opts = append(opts, trace.WithSpanKind(trace.SpanKindServer))
		remote := t.propagator.Extract(ctx, propagation.HeaderCarrier(r.Header))
		switch caller := trace.SpanContextFromContext(remote); {
		case !t.public:
			ctx = remote
		case caller.IsValid():
			// The caller's trace state is text of its choosing, and this trace
			// does not pass it on.
			opts = append(opts, trace.WithLinks(trace.Link{SpanContext: caller.WithTraceState(trace.TraceState{})}))
		}
	}

	method := knownMethod(r.Method)
	name := method
	if method == other {
		name = "HTTP"
	}
	opts = append(opts, trace.WithAttributes(t.startAttributes(r, method)...))
	ctx, span := t.tracer.Start(ctx, name, opts...)

	return ctx, func(ex *credo.Exchange) {
		if span.IsRecording() {
			finishRequest(span, name, ex)
		}
		span.End()
	}
}

// propagateOnly returns a tracer that puts the caller's trace in the request's
// context and opens no span: OpenTelemetry's no-op tracer hands it on.
func propagateOnly(propagator propagation.TextMapPropagator) credo.RequestTracer {
	return func(r *http.Request) (context.Context, func(*credo.Exchange)) {
		ctx := r.Context()
		if !trace.SpanContextFromContext(ctx).IsValid() {
			ctx = propagator.Extract(ctx, propagation.HeaderCarrier(r.Header))
		}
		return ctx, nil
	}
}

// startAttributes returns what is known of a request before it is routed.
func (t *requestTracer) startAttributes(r *http.Request, method string) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 8)
	attrs = append(attrs,
		attribute.String("http.request.method", method),
		attribute.String("network.protocol.version", protocolVersion(r)),
	)
	if r.Host != "" {
		host, port := splitHostPort(r.Host)
		attrs = append(attrs, attribute.String("server.address", clientValue(host)))
		if port != 0 {
			attrs = append(attrs, attribute.Int("server.port", port))
		}
	}
	if host, port := splitHostPort(r.RemoteAddr); port != 0 {
		attrs = append(attrs, attribute.String("network.peer.address", host), attribute.Int("network.peer.port", port))
	}
	if ua := r.UserAgent(); ua != "" {
		attrs = append(attrs, attribute.String("user_agent.original", clientValue(ua)))
	}
	if t.recordPath {
		attrs = append(attrs, attribute.String("url.path", clientValue(r.URL.EscapedPath())))
	}
	return attrs
}

// finishRequest sets what the final exchange tells: the route in the span's
// name, the status and the class of an error, never its text.
func finishRequest(span trace.Span, name string, ex *credo.Exchange) {
	attrs := make([]attribute.KeyValue, 0, 5)
	attrs = append(attrs,
		attribute.String("url.scheme", ex.Scheme()),
		attribute.Int("http.response.status_code", ex.Status()),
	)
	if client := ex.RemoteAddr(); client != "" {
		attrs = append(attrs, attribute.String("client.address", clientValue(client)))
	}
	if route := ex.Route().Pattern; route != "" {
		span.SetName(name + " " + route)
		attrs = append(attrs, attribute.String("http.route", route))
	}
	if class := requestErrorType(ex); class != "" {
		attrs = append(attrs, attribute.String("error.type", class))
	}
	span.SetAttributes(attrs...)
	if ex.Status() >= http.StatusInternalServerError {
		span.SetStatus(codes.Error, "")
	}
}

// requestErrorType returns the classified code of the exchange's error, else
// the status of a server error, else "".
func requestErrorType(ex *credo.Exchange) string {
	if code := ex.ErrorCode(); code != "" {
		return code
	}
	if ex.Status() >= http.StatusInternalServerError {
		return strconv.Itoa(ex.Status())
	}
	return ""
}

// knownMethod returns the method, or _OTHER for one outside the conventions'
// set: a client could otherwise write any text into a span's name.
func knownMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		http.MethodConnect, http.MethodOptions, http.MethodTrace, "QUERY":
		return method
	}
	return other
}

// protocolVersion returns "1.0" and "1.1", and "2" and "3" without a minor.
func protocolVersion(r *http.Request) string {
	if r.ProtoMajor >= 2 {
		return strconv.Itoa(r.ProtoMajor)
	}
	return strconv.Itoa(r.ProtoMajor) + "." + strconv.Itoa(r.ProtoMinor)
}

// splitHostPort splits "host:port" and "[v6]:port". The port is 0 when there
// is none, and an IPv6 address loses its brackets.
func splitHostPort(s string) (host string, port int) {
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"), 0
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		return h, 0
	}
	return h, int(n)
}

// clientValue bounds a value the client chose and makes it valid UTF-8,
// which OTLP's strings are.
func clientValue(s string) string { return bounded(s, maxClientValue) }

// bounded cuts s at limit bytes and makes it valid UTF-8.
func bounded(s string, limit int) string {
	if len(s) > limit {
		s = s[:limit]
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}
