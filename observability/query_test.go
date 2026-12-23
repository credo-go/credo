package observability_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/cache/cachetest"
	"github.com/credo-go/credo/fault"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/observability/observabilitytest"
	"github.com/credo-go/credo/store"
)

// provider returns the SDK's provider over a recorder.
func provider(t *testing.T, sampler sdktrace.Sampler) (*observabilitytest.Recorder, trace.TracerProvider) {
	t.Helper()
	rec := observabilitytest.NewRecorder()
	return rec, sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sampler))
}

func text(s string) func() string { return func() string { return s } }

func TestQueryTracer_Span(t *testing.T) {
	cases := []struct {
		name   string
		query  store.Query
		err    error
		span   string
		attrs  map[string]string
		status codes.Code
	}{
		{"statement", store.Query{System: "postgresql", Operation: "SELECT", Table: "orders", Statement: text("SELECT 1")}, nil, "SELECT orders",
			map[string]string{"db.system.name": "postgresql", "db.operation.name": "SELECT", "db.collection.name": "orders", "db.query.text": "SELECT 1"}, codes.Unset},
		{"no text", store.Query{System: "mysql", Operation: "COMMIT", Statement: text("")}, nil, "COMMIT",
			map[string]string{"db.system.name": "mysql", "db.operation.name": "COMMIT"}, codes.Unset},
		{"nothing known", store.Query{System: "sqlite"}, nil, "sqlite", map[string]string{"db.system.name": "sqlite"}, codes.Unset},
		{"failure", store.Query{System: "sqlite"}, &store.Error{Kind: fault.KindDeadlock, Cause: errors.New("plant")}, "sqlite",
			map[string]string{"db.system.name": "sqlite", "error.type": "deadlock"}, codes.Error},
		{"unclassified", store.Query{System: "sqlite"}, errors.New("plant"), "sqlite",
			map[string]string{"db.system.name": "sqlite", "error.type": "_OTHER"}, codes.Error},
		{"canceled", store.Query{System: "sqlite"}, context.Canceled, "sqlite",
			map[string]string{"db.system.name": "sqlite", "error.type": "canceled"}, codes.Unset},
		{"long text", store.Query{System: "sqlite", Statement: text(strings.Repeat("x", 5000))}, nil, "sqlite",
			map[string]string{"db.system.name": "sqlite", "db.query.text": strings.Repeat("x", 4096)}, codes.Unset},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, tp := provider(t, sdktrace.AlwaysSample())
			ctx, parent := tp.Tracer("test").Start(t.Context(), "parent")
			ctx, end := observability.NewQueryTracer(tp)(ctx, tc.query)
			end(tc.err)
			s := rec.Span(t, tc.span)
			wantAttrs(t, s, tc.attrs)
			if s.SpanKind() != trace.SpanKindClient || s.Status().Code != tc.status || s.Parent().SpanID() != parent.SpanContext().SpanID() {
				t.Errorf("kind %v, status %v, parent %v", s.SpanKind(), s.Status(), s.Parent().SpanID())
			}
			if trace.SpanContextFromContext(ctx).SpanID() != s.SpanContext().SpanID() {
				t.Error("the statement's context does not hold its span")
			}
			rec.AssertNotHas(t, "plant")
		})
	}
}

// TestQueryTracer_TextIsBuiltForARecordedSpan checks that a statement is not
// written a second time for nothing.
func TestQueryTracer_TextIsBuiltForARecordedSpan(t *testing.T) {
	_, unsampled := provider(t, sdktrace.NeverSample())
	for name, tp := range map[string]trace.TracerProvider{"unsampled": unsampled, "no-op": noop.NewTracerProvider()} {
		_, end := observability.NewQueryTracer(tp)(t.Context(), store.Query{System: "sqlite", Statement: func() string {
			t.Errorf("%s: the text was built", name)
			return ""
		}})
		if end != nil {
			t.Errorf("%s: there is an end to call", name)
		}
	}
}

func TestCacheStore(t *testing.T) {
	_, tp := provider(t, sdktrace.AlwaysSample())
	cachetest.TestStore(t, func(*testing.T) cache.Store { return observability.NewCacheStore(cache.NewMemoryStore(), tp, "valkey") })
}

func TestCacheStore_Spans(t *testing.T) {
	rec, tp := provider(t, sdktrace.AlwaysSample())
	broken := cachetest.NewFaultStore(cache.NewMemoryStore())
	s := observability.NewCacheStore(broken, tp, "valkey")
	ctx := t.Context()

	_, _, _ = s.Get(ctx, "k")
	wantAttrs(t, rec.Span(t, "GET"), map[string]string{"db.system.name": "valkey", "db.operation.name": "GET", "credo.cache.hit": "false"})
	if err := s.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	wantAttrs(t, rec.Span(t, "SET"), map[string]string{"db.system.name": "valkey", "db.operation.name": "SET"})
	rec.Reset()
	_, _, _ = s.Get(ctx, "k")
	wantAttrs(t, rec.Span(t, "GET"), map[string]string{"db.system.name": "valkey", "db.operation.name": "GET", "credo.cache.hit": "true"})

	broken.Fail(context.DeadlineExceeded)
	if err := s.Delete(ctx, "k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Delete = %v, want the store's error", err)
	}
	failed := rec.Span(t, "DELETE")
	wantAttrs(t, failed, map[string]string{"db.system.name": "valkey", "db.operation.name": "DELETE", "error.type": "timeout"})
	if failed.Status().Code != codes.Error || failed.SpanKind() != trace.SpanKindClient {
		t.Errorf("status %v, kind %v", failed.Status(), failed.SpanKind())
	}
}

func TestWrappers_Misuse(t *testing.T) {
	tp, mem := noop.NewTracerProvider(), cache.NewMemoryStore()
	for want, f := range map[string]func(){
		"NewQueryTracer: nil trace.TracerProvider": func() { observability.NewQueryTracer(nil) },
		"NewCacheStore: nil cache.Store":           func() { observability.NewCacheStore(nil, tp, "valkey") },
		"NewCacheStore: nil trace.TracerProvider":  func() { observability.NewCacheStore(mem, nil, "valkey") },
		"NewCacheStore: the system is empty":       func() { observability.NewCacheStore(mem, tp, "") },
	} {
		if got := mustPanic(t, f); !strings.Contains(got, want) {
			t.Errorf("panic %q, want %q", got, want)
		}
	}
}
