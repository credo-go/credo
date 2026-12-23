package observabilitytest_test

import (
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo/observability/observabilitytest"
)

// failures is a testing.TB that keeps what a check reports.
type failures struct {
	testing.TB
	got []string
}

func (*failures) Helper()                        {}
func (f *failures) Errorf(s string, args ...any) { f.got = append(f.got, fmt.Sprintf(s, args...)) }
func (f *failures) Fatalf(s string, args ...any) { f.Errorf(s, args...); panic(f) }

// span ends one span that change was applied to.
func span(t *testing.T, name string, opts []trace.SpanStartOption, change func(trace.Span)) *observabilitytest.Recorder {
	t.Helper()
	rec := observabilitytest.NewRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("host", "resource-value"))))
	_, s := tp.Tracer("scope-value").Start(t.Context(), name, opts...)
	if change != nil {
		change(s)
	}
	s.End()
	return rec
}

func TestAssertNotHas(t *testing.T) {
	const planted = "ada <lovelace>@example.com"
	state, err := trace.ParseTraceState("vendor=planted")
	if err != nil {
		t.Fatal(err)
	}
	linked := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, TraceState: state})
	for name, tc := range map[string]struct {
		name   string
		opts   []trace.SpanStartOption
		change func(trace.Span)
		value  string
		want   string
	}{
		"clean":          {name: "s", value: planted},
		"name":           {name: "GET /" + planted, value: planted, want: "its name"},
		"attribute":      {name: "s", change: func(s trace.Span) { s.SetAttributes(attribute.String("k", "x "+planted)) }, value: planted, want: "attribute k"},
		"attribute list": {name: "s", change: func(s trace.Span) { s.SetAttributes(attribute.StringSlice("k", []string{"a", planted})) }, value: planted, want: "attribute k"},
		"attribute key":  {name: "s", change: func(s trace.Span) { s.SetAttributes(attribute.Bool(planted, true)) }, value: planted, want: "attribute key"},
		"in a query":     {name: "s", change: func(s trace.Span) { s.SetAttributes(attribute.String("url", "/?q=ada+%3Clovelace%3E%40example.com")) }, value: planted, want: "attribute url"},
		"in a path":      {name: "s", change: func(s trace.Span) { s.SetAttributes(attribute.String("url", "/ada%20%3Clovelace%3E@example.com")) }, value: planted, want: "attribute url"},
		"status":         {name: "s", change: func(s trace.Span) { s.SetStatus(codes.Error, planted) }, value: planted, want: "its status"},
		"event":          {name: "s", change: func(s trace.Span) { s.AddEvent("e", trace.WithAttributes(attribute.String("k", planted))) }, value: planted, want: "event e"},
		"link":           {name: "s", opts: []trace.SpanStartOption{trace.WithLinks(trace.Link{SpanContext: linked})}, value: "planted", want: "link's trace state"},
		"resource":       {name: "s", value: "resource-value", want: "the resource"},
		"scope":          {name: "s", value: "scope-value", want: "its scope"},
		"empty value":    {name: "s", value: "", want: "empty value"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &failures{TB: t}
			span(t, tc.name, tc.opts, tc.change).AssertNotHas(f, tc.value)
			switch {
			case tc.want == "" && len(f.got) != 0:
				t.Errorf("failures = %q", f.got)
			case tc.want != "" && (len(f.got) != 1 || !strings.Contains(f.got[0], tc.want)):
				t.Errorf("failures = %q, want one that names %q", f.got, tc.want)
			}
		})
	}
	t.Run("no span", func(t *testing.T) {
		f := &failures{TB: t}
		observabilitytest.NewRecorder().AssertNotHas(f, planted)
		if len(f.got) != 1 {
			t.Errorf("failures = %q, want one", f.got)
		}
	})
}

func TestSpan(t *testing.T) {
	rec := span(t, "s", nil, nil)
	if got := rec.Span(t, "s"); got.Name() != "s" {
		t.Errorf("span = %q", got.Name())
	}
	f := &failures{TB: t}
	func() {
		defer func() { _ = recover() }()
		rec.Span(f, "other")
	}()
	if len(f.got) != 1 || !strings.Contains(f.got[0], `["s"]`) {
		t.Errorf("failures = %q, want one that lists the spans", f.got)
	}
	rec.Reset()
	if n := len(rec.Spans()); n != 0 {
		t.Errorf("%d spans after Reset", n)
	}
}
