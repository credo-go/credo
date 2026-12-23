package observability_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/httpclient"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/observability/observabilitytest"
	"github.com/credo-go/credo/testutil"
)

// roundTrip is a base transport written as a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// answer returns a base that answers with status and keeps what it was sent.
func answer(status int, sent *[]*http.Request) roundTrip {
	return func(r *http.Request) (*http.Response, error) {
		*sent = append(*sent, r)
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	}
}

// transport returns the Transport of an App with cfg.
func transport(t *testing.T, cfg observability.Config) (*credo.App, *observability.Transport) {
	t.Helper()
	app := testutil.NewApp(t, testutil.WithModules(observability.New(cfg)))
	return app, app.MustResolve[*observability.Transport]()
}

// wantAttrs checks that s has these attributes and no other.
func wantAttrs(t *testing.T, s sdktrace.ReadOnlySpan, want map[string]string) {
	t.Helper()
	if got := attrs(s); !maps.Equal(got, want) {
		t.Errorf("span %s has %v, want %v", s.Name(), got, want)
	}
}

// send sends r and closes the body of the response.
func send(rt http.RoundTripper, r *http.Request) error {
	resp, err := rt.RoundTrip(r)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func newRequest(t *testing.T, ctx context.Context, method, url string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTransport_Span(t *testing.T) {
	rec := observabilitytest.NewRecorder()
	app, tr := transport(t, observability.Config{Traces: observability.TracesConfig{Processor: rec}})
	ctx, parent := app.MustResolve[trace.TracerProvider]().Tracer("test").Start(t.Context(), "parent")

	var sent []*http.Request
	r := newRequest(t, ctx, "POST", "https://user:plant-user@billing.example/invoices/plant-path?email=plant-query")
	resp, err := tr.With(answer(http.StatusCreated, &sent)).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	// The span ends with the headers: the body is still open here.
	s := rec.Span(t, "POST")
	_ = resp.Body.Close()

	if s.SpanKind() != trace.SpanKindClient || s.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("kind %v, parent %v; want a client span under the context's", s.SpanKind(), s.Parent().SpanID())
	}
	wantAttrs(t, s, map[string]string{
		"http.request.method": "POST", "server.address": "billing.example", "server.port": "443",
		"http.response.status_code": "201",
	})
	if s.Status().Code != codes.Unset {
		t.Errorf("status %v, want unset", s.Status())
	}
	want := "00-" + s.SpanContext().TraceID().String() + "-" + s.SpanContext().SpanID().String() + "-01"
	if got := sent[0].Header.Get("Traceparent"); got != want {
		t.Errorf("traceparent %q, want %q", got, want)
	}
	if got := trace.SpanContextFromContext(sent[0].Context()).SpanID(); got != s.SpanContext().SpanID() {
		t.Error("the base did not get the span's context")
	}
	if len(r.Header) != 0 {
		t.Errorf("the caller's request was changed: %v", r.Header)
	}
	rec.AssertNotHas(t, "plant-user", "plant-path", "plant-query")
}

func TestTransport_RecordPath(t *testing.T) {
	rec := observabilitytest.NewRecorder()
	_, tr := transport(t, observability.Config{Traces: observability.TracesConfig{Processor: rec, RecordPath: true}})
	var sent []*http.Request
	r := newRequest(t, t.Context(), "GET", "http://user:plant-user@billing.example:8080/a%2Fb/c?email=plant-query#plant-fragment")
	if err := send(tr.With(answer(http.StatusOK, &sent)), r); err != nil {
		t.Fatal(err)
	}
	wantAttrs(t, rec.Span(t, "GET"), map[string]string{
		"http.request.method": "GET", "server.address": "billing.example", "server.port": "8080",
		"http.response.status_code": "200", "url.full": "http://billing.example:8080/a%2Fb/c",
	})
	rec.AssertNotHas(t, "plant-user", "plant-query", "plant-fragment")
}

func TestTransport_Failure(t *testing.T) {
	ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	cases := []struct {
		name   string
		ctx    context.Context
		base   roundTrip
		class  string
		status codes.Code
	}{
		{"client error", t.Context(), answer(http.StatusNotFound, new([]*http.Request)), "404", codes.Error},
		{"server error", t.Context(), answer(http.StatusBadGateway, new([]*http.Request)), "502", codes.Error},
		{"transport", t.Context(), func(*http.Request) (*http.Response, error) { return nil, errors.New("plant-error") }, "_OTHER", codes.Error},
		{"timeout", ended, func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() }, "timeout", codes.Error},
		{"canceled", t.Context(), func(*http.Request) (*http.Response, error) { return nil, context.Canceled }, "canceled", codes.Unset},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := observabilitytest.NewRecorder()
			_, tr := transport(t, observability.Config{Traces: observability.TracesConfig{Processor: rec}})
			err := send(tr.With(tc.base), newRequest(t, tc.ctx, "GET", "http://billing.example/"))
			if answered := tc.class[0] >= '4' && tc.class[0] <= '5'; answered != (err == nil) {
				t.Errorf("error %v, want what the base returned", err)
			}
			s := rec.Span(t, "GET")
			if got := attrs(s)["error.type"]; got != tc.class {
				t.Errorf("error.type %q, want %q", got, tc.class)
			}
			if s.Status().Code != tc.status {
				t.Errorf("status %v, want %v", s.Status().Code, tc.status)
			}
			rec.AssertNotHas(t, "plant-error")
		})
	}
}

func TestTransport_PanicEndsTheSpan(t *testing.T) {
	rec := observabilitytest.NewRecorder()
	_, tr := transport(t, observability.Config{Traces: observability.TracesConfig{Processor: rec}})
	func() {
		defer func() { _ = recover() }()
		_ = send(tr.With(roundTrip(func(*http.Request) (*http.Response, error) { panic("plant-panic") })),
			newRequest(t, t.Context(), "GET", "http://billing.example/"))
	}()
	rec.Span(t, "GET")
	rec.AssertNotHas(t, "plant-panic")
}

// TestTransport_Retries sends through httpclient: a span and a traceparent of
// its own for each attempt.
func TestTransport_Retries(t *testing.T) {
	rec := observabilitytest.NewRecorder()
	_, tr := transport(t, observability.Config{Traces: observability.TracesConfig{Processor: rec}})
	var parents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parents = append(parents, r.Header.Get("Traceparent"))
		if len(parents) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	client := httpclient.New(httpclient.WithBaseTransport(tr), httpclient.WithRetry(httpclient.RetryConfig{MaxAttempts: 2, MinDelay: time.Millisecond}))
	resp, err := client.Do(newRequest(t, t.Context(), "GET", srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	client.CloseIdleConnections()
	if string(body) != "ok" || len(parents) != 2 || parents[0] == parents[1] || parents[0] == "" {
		t.Errorf("body %q, traceparents %q; want two that differ", body, parents)
	}
	if n := len(rec.Spans()); n != 2 {
		t.Errorf("%d spans, want one per attempt", n)
	}
}

func TestTransport_PropagateOnly(t *testing.T) {
	app, tr := transport(t, observability.Config{Traces: observability.TracesConfig{PropagateOnly: true}})
	var sent []*http.Request
	out := tr.With(answer(http.StatusOK, &sent))
	app.GET("/", func(c *credo.Context) error {
		if err := send(out, newRequest(t, c.Context(), "GET", "http://billing.example/")); err != nil {
			return err
		}
		return c.Response().NoContent(http.StatusNoContent)
	})
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
	r.Header.Set("Traceparent", callerHeader)
	app.ServeHTTP(httptest.NewRecorder(), r)
	if len(sent) != 1 || sent[0].Header.Get("Traceparent") != callerHeader {
		t.Errorf("sent %v, want the caller's traceparent", sent)
	}
}

// TestTransport_Off checks that nothing is added or copied where neither
// tracing nor metrics is on, and that the zero Transport sends.
func TestTransport_Off(t *testing.T) {
	_, bound := transport(t, observability.Config{})
	for name, tr := range map[string]*observability.Transport{"unconfigured": bound, "zero": {}} {
		var sent []*http.Request
		r := newRequest(t, t.Context(), "GET", "http://billing.example/")
		if err := send(tr.With(answer(http.StatusOK, &sent)), r); err != nil {
			t.Fatal(err)
		}
		if sent[0] != r {
			t.Errorf("%s: the request was copied", name)
		}
	}
}

func TestTransport_Metric(t *testing.T) {
	app, tr := transport(t, observability.Config{Metrics: observability.MetricsConfig{Enabled: true}})
	testutil.Start(t, app)
	var sent []*http.Request
	for _, status := range []int{http.StatusOK, http.StatusBadGateway} {
		if err := send(tr.With(answer(status, &sent)), newRequest(t, t.Context(), "GET", "http://billing.example/plant-path")); err != nil {
			t.Fatal(err)
		}
	}
	body := scrape(t, app, "/metrics")
	for _, want := range []string{
		`http_client_request_duration_seconds_count{http_request_method="GET",http_response_status_code="200",`,
		`error_type="502"`, `server_address="billing.example"`, `server_port="80"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if strings.Contains(body, "plant-path") {
		t.Error("the path is in the metrics")
	}
}
