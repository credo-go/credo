package observabilitytest

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Recorder is a span processor that keeps the spans that ended. A span is
// there once its End returned: a request's when App.ServeHTTP has returned.
// It is safe for concurrent use.
type Recorder struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

var _ sdktrace.SpanProcessor = (*Recorder)(nil)

// NewRecorder returns an empty Recorder.
func NewRecorder() *Recorder { return &Recorder{} }

// OnStart implements sdktrace.SpanProcessor.
func (*Recorder) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

// OnEnd keeps the span.
func (r *Recorder) OnEnd(s sdktrace.ReadOnlySpan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, s)
}

// ForceFlush implements sdktrace.SpanProcessor.
func (*Recorder) ForceFlush(context.Context) error { return nil }

// Shutdown implements sdktrace.SpanProcessor. The spans stay readable.
func (*Recorder) Shutdown(context.Context) error { return nil }

// Spans returns the spans that ended, in the order they did, so a child is
// before its parent.
func (r *Recorder) Spans() []sdktrace.ReadOnlySpan {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.spans)
}

// Reset forgets the spans.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = nil
}

// Span returns the one span with the given name, and fails the test at once
// when there is none or more than one.
func (r *Recorder) Span(tb testing.TB, name string) sdktrace.ReadOnlySpan {
	tb.Helper()
	var found []sdktrace.ReadOnlySpan
	var names []string
	for _, s := range r.Spans() {
		names = append(names, s.Name())
		if s.Name() == name {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		tb.Fatalf("observabilitytest: %d spans named %q, want 1; the spans that ended are %q", len(found), name, names)
	}
	return found[0]
}

// AssertNotHas fails the test for each of values that occurs in a span that
// ended: in its name, attributes, events, links, status, trace state,
// instrumentation scope or resource, as it is or in the form a URL gives it.
// A test plants values where a client or an error could put a secret and
// checks that none is exported.
//
// It fails as well when no span ended, since it then checked nothing, and for
// an empty value, which occurs everywhere.
func (r *Recorder) AssertNotHas(tb testing.TB, values ...string) {
	tb.Helper()
	spans := r.Spans()
	if len(spans) == 0 {
		tb.Errorf("observabilitytest: no span ended, so nothing was checked")
		return
	}
	for _, value := range values {
		if value == "" {
			tb.Errorf("observabilitytest: AssertNotHas with an empty value")
			continue
		}
		forms := []string{value, url.QueryEscape(value), url.PathEscape(value)}
		for _, s := range spans {
			for _, t := range texts(s) {
				if slices.ContainsFunc(forms, func(form string) bool { return strings.Contains(t.text, form) }) {
					tb.Errorf("observabilitytest: span %q holds %q in %s: %q", s.Name(), value, t.place, t.text)
				}
			}
		}
	}
}

// text is one string of a span and where it stands.
type text struct{ place, text string }

// texts returns every string of a span that an exporter sends.
func texts(s sdktrace.ReadOnlySpan) []text {
	out := []text{
		{"its name", s.Name()},
		{"its status", s.Status().Description},
		{"its trace state", s.SpanContext().TraceState().String()},
		{"its parent's trace state", s.Parent().TraceState().String()},
	}
	add := func(place string, attrs []attribute.KeyValue) {
		for _, kv := range attrs {
			value := kv.Value.String()
			if kv.Value.Type() == attribute.STRINGSLICE { // String encodes it as JSON, which escapes
				value = strings.Join(kv.Value.AsStringSlice(), " ")
			}
			out = append(out,
				text{"an attribute key of " + place, string(kv.Key)},
				text{fmt.Sprintf("the attribute %s of %s", kv.Key, place), value})
		}
	}
	add("the span", s.Attributes())
	for _, e := range s.Events() {
		out = append(out, text{"an event's name", e.Name})
		add("the event "+e.Name, e.Attributes)
	}
	for _, l := range s.Links() {
		out = append(out, text{"a link's trace state", l.SpanContext.TraceState().String()})
		add("a link", l.Attributes)
	}
	scope := s.InstrumentationScope()
	out = append(out, text{"its scope", scope.Name + " " + scope.Version + " " + scope.SchemaURL})
	add("the scope", scope.Attributes.ToSlice())
	if res := s.Resource(); res != nil {
		add("the resource", res.Attributes())
	}
	return out
}
