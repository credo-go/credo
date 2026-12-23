package observability_test

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/testutil"
)

const (
	callerTrace  = "0af7651916cd43dd8448eb211c80319c"
	callerSpan   = "b7ad6b7169203331"
	callerHeader = "00-" + callerTrace + "-" + callerSpan + "-01"
)

// attrs returns a span's attributes as text.
func attrs(s sdktrace.ReadOnlySpan) map[string]string {
	m := map[string]string{}
	for _, kv := range s.Attributes() {
		m[string(kv.Key)] = kv.Value.String()
	}
	return m
}

// one returns the single ended span.
func one(t *testing.T, rec *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	ended := rec.Ended()
	if len(ended) != 1 {
		t.Fatalf("%d spans ended, want 1", len(ended))
	}
	return ended[0]
}

// serve sends one request to app and waits for its end.
func serve(t *testing.T, app *credo.App, method, target string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	for _, f := range change {
		f(r)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func header(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

func routes(app *credo.App) {
	app.UseDecompress()
	app.UseHealth()
	app.GET("/users/{id}", hello)
	app.POST("/users", hello)
	app.GET("/panic", func(*credo.Context) error { panic("secret") })
	app.GET("/fails", func(*credo.Context) error { return errors.New("secret") })
	app.GET("/own-502", func(c *credo.Context) error { return c.Response().NoContent(http.StatusBadGateway) })
	app.GET("/gone", func(c *credo.Context) error { <-c.Context().Done(); return c.Context().Err() })
	app.Host("{tenant}.example.org").GET("/invoices/{id}", hello)
}

func TestRequestSpan(t *testing.T) {
	const none = "(none)"
	for name, tc := range map[string]struct {
		method, target string
		change         func(*http.Request)
		span           string
		route          string
		status         string
		errorType      string
		failed         bool
	}{
		"matched":        {"GET", "/users/42?q=secret", nil, "GET /users/{id}", "/users/{id}", "200", none, false},
		"host group":     {"GET", "http://acme.example.org/invoices/7", nil, "GET /invoices/{id}", "/invoices/{id}", "200", none, false},
		"no route":       {"GET", "/nothing", nil, "GET", none, "404", "not_found", false},
		"no method":      {"DELETE", "/users", nil, "DELETE", none, "405", "method_not_allowed", false},
		"unknown method": {"BREW", "/users", nil, "HTTP", none, "404", "not_found", false},
		"panic":          {"GET", "/panic", nil, "GET /panic", "/panic", "500", "internal_server_error", true},
		"error":          {"GET", "/fails", nil, "GET /fails", "/fails", "500", "internal_server_error", true},
		"own response":   {"GET", "/own-502", nil, "GET /own-502", "/own-502", "502", "502", true},
		"client left": {"GET", "/gone", func(r *http.Request) {
			ctx, cancel := context.WithCancel(r.Context())
			cancel()
			*r = *r.WithContext(ctx)
		}, "GET /gone", "/gone", "499", "client_closed_request", false},
		"refused before routing": {"POST", "/users", func(r *http.Request) {
			r.Header.Set("Content-Encoding", "br")
			r.Body = http.NoBody
		}, "POST", none, "415", "unsupported_content_encoding", false},
	} {
		t.Run(name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			app := testutil.NewApp(t, testutil.WithModules(traced(rec), parts{handlers: routes}))
			testutil.Start(t, app)
			var change []func(*http.Request)
			if tc.change != nil {
				change = append(change, tc.change)
			}
			w := serve(t, app, tc.method, tc.target, change...)
			s := one(t, rec)
			a := attrs(s)
			get := func(k string) string {
				if v, ok := a[k]; ok {
					return v
				}
				return none
			}
			t.Logf("%d %q %v", w.Code, s.Name(), a)
			if s.Name() != tc.span {
				t.Errorf("name = %q, want %q", s.Name(), tc.span)
			}
			if s.SpanKind() != trace.SpanKindServer {
				t.Errorf("kind = %v", s.SpanKind())
			}
			for k, want := range map[string]string{
				"http.route": tc.route, "http.response.status_code": tc.status, "error.type": tc.errorType,
			} {
				if got := get(k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			if got := s.Status(); (got.Code == codes.Error) != tc.failed || got.Description != "" {
				t.Errorf("status = %+v, want failed %v and no description", got, tc.failed)
			}
			if len(s.Events()) != 0 {
				t.Errorf("events = %v", s.Events())
			}
		})
	}
}

func TestRequestSpan_Attributes(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithConfig("server.trusted_proxies", []string{"192.0.2.0/24"}),
		testutil.WithModules(traced(rec), parts{handlers: routes}))
	serve(t, app, "GET", "http://shop.example.com:8443/users/42?token=secret", header("User-Agent", "probe/1.0"),
		header("X-Forwarded-For", "203.0.113.9"), header("X-Forwarded-Proto", "https"), header("X-Other", "secret"))
	want := map[string]string{
		"http.request.method": "GET", "http.response.status_code": "200", "http.route": "/users/{id}",
		"url.scheme": "https", "server.address": "shop.example.com", "server.port": "8443",
		"network.protocol.version": "1.1", "network.peer.address": "192.0.2.1", "network.peer.port": "1234",
		"client.address": "203.0.113.9", "user_agent.original": "probe/1.0",
	}
	if got := attrs(one(t, rec)); !maps.Equal(got, want) {
		t.Errorf("attributes = %v\nwant %v", got, want)
	}
}

func TestRequestSpan_ClientValuesAreBounded(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithModules(traced(rec), parts{handlers: routes}))
	serve(t, app, "GET", "/users/1", header("User-Agent", "\xff"+strings.Repeat("ü", 4000)),
		func(r *http.Request) { r.Host = "\xfe" + strings.Repeat("h", 4000) })
	for k, v := range attrs(one(t, rec)) {
		// A replaced byte grows to three.
		if len(v) > 1024+8 || !utf8.ValidString(v) {
			t.Errorf("%s: %d bytes, valid UTF-8 %v", k, len(v), utf8.ValidString(v))
		}
	}
}

func TestRequestSpan_RecordPath(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	var sampled []string
	app := testutil.NewApp(t, testutil.WithModules(observability.New(observability.Config{Traces: observability.TracesConfig{
		Processor: rec, RecordPath: true, Sampler: samplerFunc(func(p sdktrace.SamplingParameters) {
			for _, kv := range p.Attributes {
				if kv.Key == "url.path" {
					sampled = append(sampled, kv.Value.String())
				}
			}
		}),
	}}), parts{handlers: routes}))
	serve(t, app, "GET", "/users/a%20b?q=secret")
	if got := attrs(one(t, rec))["url.path"]; got != "/users/a%20b" {
		t.Errorf("url.path = %q", got)
	}
	if !slices.Equal(sampled, []string{"/users/a%20b"}) {
		t.Errorf("the sampler saw %q", sampled)
	}
}

// samplerFunc records everything and shows its caller what it was asked.
type samplerFunc func(sdktrace.SamplingParameters)

func (f samplerFunc) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	f(p)
	return sdktrace.AlwaysSample().ShouldSample(p)
}
func (samplerFunc) Description() string { return "test" }

func TestRequestSpan_Caller(t *testing.T) {
	state := func(r *http.Request) { r.Header.Set("tracestate", "vendor=secret") }
	for name, tc := range map[string]struct {
		cfg       observability.TracesConfig
		header    string
		continued bool
		links     int
		spans     int
	}{
		"continued":                      {observability.TracesConfig{}, callerHeader, true, 0, 1},
		"no caller":                      {observability.TracesConfig{}, "", false, 0, 1},
		"malformed":                      {observability.TracesConfig{}, "00-zz", false, 0, 1},
		"the caller does not sample":     {observability.TracesConfig{}, strings.TrimSuffix(callerHeader, "1") + "0", true, 0, 0},
		"public":                         {observability.TracesConfig{PublicEndpoint: true}, callerHeader, false, 1, 1},
		"public, no caller":              {observability.TracesConfig{PublicEndpoint: true}, "", false, 0, 1},
		"public, caller does not sample": {observability.TracesConfig{PublicEndpoint: true}, strings.TrimSuffix(callerHeader, "1") + "0", false, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			tc.cfg.Processor = rec
			var inside trace.SpanContext
			app := testutil.NewApp(t, testutil.WithModules(observability.New(observability.Config{Traces: tc.cfg})))
			app.GET("/", func(c *credo.Context) error {
				inside = trace.SpanContextFromContext(c.Context())
				return c.Response().NoContent(http.StatusNoContent)
			})
			serve(t, app, "GET", "/", header("traceparent", tc.header), state)
			if !inside.IsValid() {
				t.Fatal("the handler's context has no span")
			}
			if got := inside.TraceID().String() == callerTrace; got != tc.continued {
				t.Errorf("the caller's trace continued: %v, want %v", got, tc.continued)
			}
			if len(rec.Ended()) != tc.spans {
				t.Fatalf("%d spans, want %d", len(rec.Ended()), tc.spans)
			}
			if tc.spans == 0 {
				return
			}
			s := one(t, rec)
			if tc.continued && s.Parent().SpanID().String() != callerSpan {
				t.Errorf("parent = %v", s.Parent())
			}
			if !tc.continued && s.Parent().IsValid() {
				t.Errorf("parent = %v, want none", s.Parent())
			}
			if len(s.Links()) != tc.links {
				t.Fatalf("links = %v, want %d", s.Links(), tc.links)
			}
			for _, l := range s.Links() {
				if l.SpanContext.TraceID().String() != callerTrace || l.SpanContext.TraceState().Len() != 0 {
					t.Errorf("link = %v", l.SpanContext)
				}
			}
		})
	}
}

func TestPropagateOnly(t *testing.T) {
	var inside trace.SpanContext
	app := testutil.NewApp(t, testutil.WithModules(
		observability.New(observability.Config{Traces: observability.TracesConfig{PropagateOnly: true}}),
		parts{services: func(app *credo.App) { app.Provide(newOrderService) }, handlers: func(app *credo.App) {
			s := app.MustResolve[*orderService]()
			app.GET("/", func(c *credo.Context) error {
				ctx, span := s.tracer.Start(c.Context(), "child")
				defer span.End()
				inside = trace.SpanContextFromContext(ctx)
				return c.Response().NoContent(http.StatusNoContent)
			})
		}}))
	serve(t, app, "GET", "/", header("traceparent", callerHeader))
	if inside.TraceID().String() != callerTrace || inside.SpanID().String() != callerSpan {
		t.Errorf("span context = %v, want the caller's", inside)
	}
	serve(t, app, "GET", "/")
	if inside.IsValid() {
		t.Errorf("span context = %v without a caller", inside)
	}
}

func TestHealthProbeHasNoSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithModules(traced(rec), parts{handlers: routes}))
	testutil.Start(t, app)
	if w := serve(t, app, "GET", "/ready"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if n := len(rec.Started()); n != 0 {
		t.Errorf("%d spans for a probe", n)
	}
}

func TestMountedApp(t *testing.T) {
	for name, childTraced := range map[string]bool{"child without the module": false, "child with the module": true} {
		t.Run(name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			var mods []credo.Module
			if childTraced {
				mods = append(mods, traced(rec))
			}
			child := testutil.NewApp(t, testutil.WithModules(append(mods, parts{handlers: routes})...))
			parent := testutil.NewApp(t, testutil.WithModules(traced(rec)))
			parent.Mount("/shop", child)
			serve(t, parent, "GET", "/shop/users/42", header("traceparent", callerHeader))

			ended := rec.Ended()
			outer := ended[len(ended)-1]
			if outer.Name() != "GET /shop" || outer.SpanKind() != trace.SpanKindServer {
				t.Errorf("parent's span = %q %v", outer.Name(), outer.SpanKind())
			}
			if !childTraced {
				if len(ended) != 1 {
					t.Errorf("%d spans, want 1", len(ended))
				}
				return
			}
			inner := ended[0]
			if inner.Name() != "GET /users/{id}" || inner.SpanKind() != trace.SpanKindInternal ||
				inner.Parent().SpanID() != outer.SpanContext().SpanID() {
				t.Errorf("child's span = %q %v, parent %v; want an internal child of %v",
					inner.Name(), inner.SpanKind(), inner.Parent().SpanID(), outer.SpanContext().SpanID())
			}
		})
	}
}

func TestHookPanic(t *testing.T) {
	buf := testutil.NewLogBuffer()
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithLogBuffer(buf), testutil.WithModules(observability.New(observability.Config{
		Traces: observability.TracesConfig{Processor: rec, Sampler: samplerFunc(func(sdktrace.SamplingParameters) { panic("sampler") })},
	})))
	app.GET("/", hello)
	if w := serve(t, app, "GET", "/"); w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Errorf("response = %d %q", w.Code, w.Body)
	}
	buf.AssertHas(t, testutil.LogEntry{Message: "credo: request tracer panicked", Attrs: map[string]any{"panic": "sampler"}})
}

// A request that the drain's deadline cancels ends as a 503 with its span.
func TestDrainDeadline(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	app := testutil.NewApp(t, testutil.WithModules(traced(rec)))
	entered := make(chan struct{})
	app.GET("/slow", func(c *credo.Context) error {
		close(entered)
		<-c.Context().Done()
		return c.Context().Err()
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- app.ServeContext(t.Context(), l) }()
	go func() {
		if res, err := http.Get("http://" + l.Addr().String() + "/slow"); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	_ = app.Shutdown(ctx)
	<-served
	s := one(t, rec)
	if a := attrs(s); s.Name() != "GET /slow" || a["http.response.status_code"] != "503" || a["error.type"] != "shutting_down" {
		t.Errorf("span %q %v", s.Name(), a)
	}
}
