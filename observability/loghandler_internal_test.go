package observability

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"log/slog"
	"testing"
	"testing/slogtest"

	"go.opentelemetry.io/otel/trace"
)

func inSpan(tb testing.TB) context.Context {
	return trace.ContextWithSpanContext(tb.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled,
	}))
}

func TestLogHandler_Conforms(t *testing.T) {
	var buf bytes.Buffer
	slogtest.Run(t, func(*testing.T) slog.Handler {
		buf.Reset()
		return newLogHandler(slog.NewJSONHandler(&buf, nil))
	}, func(t *testing.T) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	})
}

func TestLogHandler(t *testing.T) {
	traceID, spanID := trace.TraceID{1}.String(), trace.SpanID{2}.String()
	for name, tc := range map[string]struct {
		logger func(*slog.Logger) *slog.Logger
		args   []any
		want   map[string]any
	}{
		"plain": {nil, []any{"k", "v"},
			map[string]any{"k": "v", "trace_id": traceID, "span_id": spanID}},
		"attributes and groups": {func(l *slog.Logger) *slog.Logger {
			return l.With("a", "1").WithGroup("g").With("b", "2").WithGroup("h")
		}, []any{"k", "v"}, map[string]any{"a": "1", "trace_id": traceID, "span_id": spanID,
			"g": map[string]any{"b": "2", "h": map[string]any{"k": "v"}}}},
		"the record's own": {nil, []any{"trace_id", "mine"}, map[string]any{"trace_id": "mine"}},
		"the logger's own": {func(l *slog.Logger) *slog.Logger { return l.With("trace_id", "mine").WithGroup("g") },
			[]any{"k", "v"}, map[string]any{"trace_id": "mine", "g": map[string]any{"k": "v"}}},
		"one inside a group is not the root's": {func(l *slog.Logger) *slog.Logger { return l.WithGroup("g").With("trace_id", "inner") },
			[]any{"k", "v"}, map[string]any{"trace_id": traceID, "span_id": spanID, "g": map[string]any{"trace_id": "inner", "k": "v"}}},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			l := slog.New(newLogHandler(slog.NewJSONHandler(&buf, nil)))
			if tc.logger != nil {
				l = tc.logger(l)
			}
			l.InfoContext(inSpan(t), "m", tc.args...)
			// A repeated key at the root is an error for encoding/json/v2.
			var got map[string]any
			if err := jsonv2.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"time", "level", "msg"} {
				delete(got, k)
			}
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(tc.want)
			if !bytes.Equal(g, w) {
				t.Errorf("record = %s\nwant %s", g, w)
			}
		})
	}
}

// Loggers derived from one parent do not share steps.
func TestLogHandler_Siblings(t *testing.T) {
	var buf bytes.Buffer
	parent := slog.New(newLogHandler(slog.NewJSONHandler(&buf, nil))).WithGroup("g").With("a", 1).With("b", 2)
	one, two := parent.With("c", "one"), parent.With("c", "two")
	one.InfoContext(inSpan(t), "m")
	if !bytes.Contains(buf.Bytes(), []byte(`"c":"one"`)) {
		t.Errorf("record = %s", buf.Bytes())
	}
	buf.Reset()
	two.InfoContext(inSpan(t), "m")
	if !bytes.Contains(buf.Bytes(), []byte(`"c":"two"`)) {
		t.Errorf("record = %s", buf.Bytes())
	}
}

func TestLogHandler_NoSpanAllocatesNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector empties sync.Pool at random")
	}
	flat := slog.New(newLogHandler(slog.NewJSONHandler(io.Discard, nil))).With("a", 1)
	for name, l := range map[string]*slog.Logger{"plain": flat, "grouped": flat.WithGroup("g").With("b", 2)} {
		if n := testing.AllocsPerRun(200, func() { l.InfoContext(t.Context(), "m") }); n != 0 {
			t.Errorf("%s: %v allocations outside a span", name, n)
		}
	}
}

func BenchmarkLogHandler(b *testing.B) {
	base := slog.NewJSONHandler(io.Discard, nil)
	for name, h := range map[string]slog.Handler{"bare": base, "wrapped": newLogHandler(base)} {
		flat := slog.New(h).With("component", "orders")
		for shape, l := range map[string]*slog.Logger{"plain": flat, "grouped": flat.WithGroup("g").With("b", 2)} {
			for where, ctx := range map[string]context.Context{"outside": b.Context(), "span": inSpan(b)} {
				b.Run(shape+"/"+where+"/"+name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						l.InfoContext(ctx, "order placed", "order_id", 42)
					}
				})
			}
		}
	}
}
