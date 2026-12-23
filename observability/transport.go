package observability

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// canceledError is the error.type of a call its caller gave up.
const canceledError = "canceled"

// Transport is an http.RoundTripper that opens a client span for each request
// it sends, writes the request's traceparent header from it and records the
// request's duration. The module binds one that follows its configuration; a
// constructor takes it and hands it to a client:
//
//	func NewBilling(tr *observability.Transport) *Billing {
//		return &Billing{http: httpclient.New(httpclient.WithBaseTransport(tr))}
//	}
//
// Under the retries of httpclient each attempt is a request of its own.
//
// The span carries the method, the server's address and port and the status.
// The path and the query are left out, since both hold what the caller put in
// them; [TracesConfig.RecordPath] adds the URL without its query and user
// information. The span ends, and the duration is taken, when the response's
// headers have arrived, so a body that is read slowly or never closed changes
// neither.
//
// With tracing and metrics off it sends the request as it is, and with
// [TracesConfig.PropagateOnly] it passes the caller's trace on. The zero
// Transport does nothing but send, which is what a unit test needs.
type Transport struct {
	base       http.RoundTripper
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	duration   metric.Float64Histogram
	recordPath bool
}

// newTransport returns the module's transport; tracer and meter are nil when
// their half is off.
func newTransport(tracer trace.Tracer, meter metric.Meter, propagator propagation.TextMapPropagator, recordPath bool) *Transport {
	t := &Transport{tracer: tracer, propagator: propagator, recordPath: recordPath}
	if meter != nil {
		t.duration = must(meter.Float64Histogram("http.client.request.duration",
			metric.WithDescription("Duration of HTTP client requests."), metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(requestBuckets...)))
	}
	return t
}

// With returns a Transport that sends through base, for a client with a
// connection pool, a proxy or certificates of its own. Without it, and for a
// nil base, the requests go through http.DefaultTransport.
func (t *Transport) With(base http.RoundTripper) *Transport {
	derived := *t
	derived.base = base
	return &derived
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.tracer == nil && t.duration == nil {
		return base.RoundTrip(t.inject(r.Context(), r))
	}

	attrs := clientAttributes(r)
	ctx, start := r.Context(), time.Now()
	var span trace.Span
	if t.tracer != nil {
		ctx, span = t.startSpan(ctx, r, attrs)
		defer span.End() // also when base panics
	}
	resp, err := base.RoundTrip(t.inject(ctx, r))

	class := ""
	if err != nil {
		class = callErrorType(err)
	} else {
		attrs = append(attrs, attribute.Int("http.response.status_code", resp.StatusCode))
		if resp.StatusCode >= http.StatusBadRequest {
			class = strconv.Itoa(resp.StatusCode)
		}
	}
	if class != "" {
		attrs = append(attrs, attribute.String("error.type", class))
	}
	if t.duration != nil {
		t.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
	}
	if span != nil {
		span.SetAttributes(attrs...)
		if class != "" && class != canceledError {
			span.SetStatus(codes.Error, "")
		}
	}
	return resp, err
}

// CloseIdleConnections closes the base's idle connections; it is what
// http.Client.CloseIdleConnections calls.
func (t *Transport) CloseIdleConnections() {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if c, ok := base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func (t *Transport) startSpan(ctx context.Context, r *http.Request, attrs []attribute.KeyValue) (context.Context, trace.Span) {
	name := clientMethod(r)
	if name == other {
		name = "HTTP"
	}
	opts := append(make([]trace.SpanStartOption, 0, 3), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	if t.recordPath && r.URL != nil {
		full := url.URL{Scheme: r.URL.Scheme, Host: r.URL.Host, Path: r.URL.Path, RawPath: r.URL.RawPath}
		opts = append(opts, trace.WithAttributes(attribute.String("url.full", clientValue(full.String()))))
	}
	return t.tracer.Start(ctx, name, opts...)
}

// inject returns r with ctx and the trace of ctx in its headers. A
// RoundTripper may not change the request it was given.
func (t *Transport) inject(ctx context.Context, r *http.Request) *http.Request {
	if t.propagator == nil || !trace.SpanContextFromContext(ctx).IsValid() {
		return r
	}
	r = r.Clone(ctx)
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	t.propagator.Inject(ctx, propagation.HeaderCarrier(r.Header))
	return r
}

// clientMethod returns the method of an outbound request, GET for "".
func clientMethod(r *http.Request) string {
	if r.Method == "" {
		return http.MethodGet
	}
	return knownMethod(r.Method)
}

// clientAttributes returns what the span and the measurement share.
func clientAttributes(r *http.Request) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 5)
	attrs = append(attrs, attribute.String("http.request.method", clientMethod(r)))
	if r.URL == nil {
		return attrs
	}
	host, port := splitHostPort(r.URL.Host)
	if port == 0 {
		switch r.URL.Scheme {
		case "https":
			port = 443
		case "http":
			port = 80
		}
	}
	attrs = append(attrs, attribute.String("server.address", clientValue(host)))
	if port != 0 {
		attrs = append(attrs, attribute.Int("server.port", port))
	}
	return attrs
}

// callErrorType returns the class of a call's error, never its text.
func callErrorType(err error) string {
	if errors.Is(err, context.Canceled) {
		return canceledError
	}
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return timeoutError
	}
	return other
}
