package credo_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// An attribute a request's context carries is on a record written with it,
// through the App's logger and through a logger derived from it with With, as
// a service keeps one; a record written without a context carries none.
func TestContextWithLogAttrs_RecordCarriesContextAttrs(t *testing.T) {
	app, out := jsonLogApp(t)
	service := app.Logger().With("component", "orders")
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		app.Logger().InfoContext(c.Context(), "app")
		service.InfoContext(c.Context(), "derived")
		service.InfoContext(credo.ContextWithLogAttrs(c.Context(), "order_id", 7), "inner")
		service.Info("no context")
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")

	for _, msg := range []string{"app", "derived", "inner"} {
		r := recordOf(t, out.String(), msg)
		if r.root["request_id"] != "req-1" || r.root["tenant_id"] != "acme" {
			t.Errorf("%s: %s, want request_id=req-1 and tenant_id=acme at the root", msg, r.raw)
		}
		requireKeysOnce(t, r)
	}
	if r := recordOf(t, out.String(), "derived"); r.root["component"] != "orders" {
		t.Errorf("derived: %s, want component=orders", r.raw)
	}
	if r := recordOf(t, out.String(), "inner"); r.root["order_id"] != float64(7) {
		t.Errorf("inner: %s, want order_id=7", r.raw)
	}
	if r := recordOf(t, out.String(), "no context"); r.root["request_id"] != nil || r.root["tenant_id"] != nil {
		t.Errorf("a record without a context: %s, want no enrichment", r.raw)
	}
}

// A context no request made carries what ContextWithLogAttrs added, and a
// context derived from a request's keeps the request ID.
func TestContextWithLogAttrs_OutsideARequest(t *testing.T) {
	app, out := jsonLogApp(t)
	ctx := credo.ContextWithLogAttrs(context.Background(), "job", "nightly")
	ctx = credo.ContextWithLogAttrs(ctx, slog.Int("attempt", 2))
	app.Logger().InfoContext(ctx, "job")
	r := recordOf(t, out.String(), "job")
	if r.root["job"] != "nightly" || r.root["attempt"] != float64(2) || r.root["request_id"] != nil {
		t.Errorf("job: %s, want job=nightly and attempt=2, no request_id", r.raw)
	}

	var inner context.Context
	app.GET("/x", func(c *credo.Context) error {
		inner = credo.ContextWithLogAttrs(c.Context(), "k", "v")
		return nil
	})
	serveWithID(t, app, "/x", "req-1")
	if got := credo.RequestID(inner); got != "req-1" {
		t.Errorf("RequestID of a context derived with ContextWithLogAttrs = %q, want req-1", got)
	}
}

// ContextWithLogAttrs with no arguments returns ctx; a nil ctx panics.
func TestContextWithLogAttrs_EdgeCases(t *testing.T) {
	ctx := context.Background()
	if got := credo.ContextWithLogAttrs(ctx); got != ctx {
		t.Error("ContextWithLogAttrs with no arguments returned a new context")
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "nil context.Context") {
			t.Errorf("recover() = %v, want a nil context panic", r)
		}
	}()
	credo.ContextWithLogAttrs(nil, "k", "v") //nolint:staticcheck // the nil is the case under test
}

// The members of a group with an empty key are inlined, as slog writes them,
// so the one-key rule compares their keys.
func TestContextWithLogAttrs_InlinedGroup(t *testing.T) {
	app, out := jsonLogApp(t)
	ctx := credo.ContextWithLogAttrs(context.Background(), slog.Group("", "a", 1, "b", 2))
	app.Logger().InfoContext(ctx, "inlined", "a", "call")
	r := recordOf(t, out.String(), "inlined")
	if r.root["a"] != "call" || r.root["b"] != float64(2) {
		t.Errorf("inlined: %s, want a=call (the call's) and b=2", r.raw)
	}
	requireKeysOnce(t, r)
}

// With a group open, the context's attributes are at the root, not
// order.request_id, for the App's logger and for one derived with With
// before and after the group.
func TestContextWithLogAttrs_GroupedLoggerKeepsRoot(t *testing.T) {
	app, out := jsonLogApp(t)
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		app.Logger().WithGroup("order").InfoContext(c.Context(), "app", "id", 1)
		app.Logger().With("component", "orders").WithGroup("order").With("n", 2).
			InfoContext(c.Context(), "derived", "id", 1)
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")
	for _, msg := range []string{"app", "derived"} {
		r := recordOf(t, out.String(), msg)
		if r.root["request_id"] != "req-1" || r.root["tenant_id"] != "acme" {
			t.Errorf("%s: %s, want request_id and tenant_id at the root", msg, r.raw)
		}
		order, _ := r.root["order"].(map[string]any)
		if order["id"] != float64(1) || order["request_id"] != nil || order["tenant_id"] != nil {
			t.Errorf("%s: %s, want order.id=1 and no context attribute in the group", msg, r.raw)
		}
		requireKeysOnce(t, r)
	}
	r := recordOf(t, out.String(), "derived")
	if order, _ := r.root["order"].(map[string]any); r.root["component"] != "orders" || order["n"] != float64(2) {
		t.Errorf("derived: %s, want component=orders and order.n=2", r.raw)
	}
}

// One key, one value, for what the join adds: the innermost context node
// beats an outer one, which beats the request ID; a key the record or the
// logger's With steps carry at the root drops the context's. A call that
// repeats a key the logger holds from With is written twice, as slog writes
// it, and the join adds no third.
func TestContextWithLogAttrs_OneKeyOneValue(t *testing.T) {
	app, out := jsonLogApp(t)
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "outer", "k", "outer")
		c.AddLogAttrs("tenant_id", "inner")
		ctx := c.Context()
		app.Logger().InfoContext(ctx, "nodes")
		app.Logger().With("tenant_id", "with").InfoContext(ctx, "with")
		app.Logger().With("tenant_id", "with").InfoContext(ctx, "call", "tenant_id", "call")
		app.Logger().InfoContext(ctx, "request id passed", "request_id", "explicit")
		app.Logger().InfoContext(credo.ContextWithLogAttrs(ctx, "request_id", "node"), "request id node")
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")

	want := map[string]map[string]any{
		"nodes":             {"tenant_id": "inner", "k": "outer", "request_id": "req-1"},
		"with":              {"tenant_id": "with", "k": "outer", "request_id": "req-1"},
		"request id passed": {"request_id": "explicit"},
		"request id node":   {"request_id": "node"},
	}
	for msg, attrs := range want {
		r := recordOf(t, out.String(), msg)
		requireKeysOnce(t, r)
		for k, v := range attrs {
			if r.root[k] != v {
				t.Errorf("%s: %s = %v, want %v", msg, k, r.root[k], v)
			}
		}
	}
	call := recordOf(t, out.String(), "call")
	if n := rootKeyCount(t, call.raw, "tenant_id"); n != 2 || strings.Contains(call.raw, `"inner"`) {
		t.Errorf("call: %s, want tenant_id twice (with, call) and not the context's", call.raw)
	}
}

// An attribute under a group is another key: passed by the call or held
// from WithGroup, it does not suppress the context's root one.
func TestContextWithLogAttrs_GroupedKeyDoesNotSuppressRoot(t *testing.T) {
	app, out := jsonLogApp(t)
	app.GET("/x", func(c *credo.Context) error {
		app.Logger().WithGroup("upstream").InfoContext(c.Context(), "grouped", "request_id", "theirs")
		app.Logger().InfoContext(c.Context(), "group attr", slog.Group("upstream", "request_id", "theirs"))
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")
	for _, msg := range []string{"grouped", "group attr"} {
		r := recordOf(t, out.String(), msg)
		up, _ := r.root["upstream"].(map[string]any)
		if r.root["request_id"] != "req-1" || up["request_id"] != "theirs" {
			t.Errorf("%s: %s, want request_id=req-1 and upstream.request_id=theirs", msg, r.raw)
		}
		requireKeysOnce(t, r)
	}
}

// A wrap installed with UseLogHandler sees the joined attributes, and a
// reload of the "log" section to another format keeps them at the root, for
// a plain logger and a grouped one derived before the reload.
func TestContextWithLogAttrs_UseLogHandlerWrapAndReload(t *testing.T) {
	app, out, path, err := logSectionApp(t, "log:\n  level: debug\n  format: text\n")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	seen := &keySet{}
	app.UseLogHandler(func(h slog.Handler) slog.Handler { return &seeingHandler{inner: h, seen: seen} })
	app.UseRequestID()
	grouped := app.Logger().With("component", "orders").WithGroup("order")
	var reload func()
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		app.Logger().InfoContext(c.Context(), "before")
		grouped.InfoContext(c.Context(), "grouped before", "id", 1)
		reload()
		app.Logger().InfoContext(c.Context(), "after")
		grouped.InfoContext(c.Context(), "grouped after", "id", 1)
		return c.Response().NoContent(http.StatusNoContent)
	})
	startServing(t, app)
	reload = func() {
		writeYAML(t, path, "log:\n  level: debug\n  format: json\n")
		if _, err := app.Reload(context.Background()); err != nil {
			t.Fatalf("Reload: %v", err)
		}
	}
	serveWithID(t, app, "/x", "req-1")

	text := out.String()
	for _, needle := range []string{"msg=before ", `msg="grouped before"`} {
		line := lineWith(text, needle)
		if !strings.Contains(line, " request_id=req-1") || !strings.Contains(line, " tenant_id=acme") ||
			strings.Contains(line, "order.request_id") || strings.Count(line, "request_id=") != 1 {
			t.Errorf("text record %s: want request_id and tenant_id once, at the root:\n%s", needle, line)
		}
	}
	for _, msg := range []string{"after", "grouped after"} {
		r := recordOf(t, text, msg)
		if r.root["request_id"] != "req-1" || r.root["tenant_id"] != "acme" {
			t.Errorf("JSON record %q after the reload: %s", msg, r.raw)
		}
		requireKeysOnce(t, r)
	}
	if !seen.has("request_id") || !seen.has("tenant_id") {
		t.Errorf("the wrap saw keys %v, want request_id and tenant_id", seen.keys())
	}
}

// A record whose context carries no log node, a worker's or a lifecycle
// call's, and one whose context carries the request ID and a few attributes,
// allocate nothing in the join.
func TestContextWithLogAttrs_JoinAllocations(t *testing.T) {
	skipAllocationCountUnderRace(t)
	app := mustNew(t, credo.WithLogger(slog.New(slog.NewJSONHandler(discard{}, nil))))
	log := app.Logger().With("component", "orders")
	plain := context.Background()
	enriched := credo.ContextWithLogAttrs(plain, "tenant_id", "acme", "k", 1)
	for name, ctx := range map[string]context.Context{"no node": plain, "attributes": enriched} {
		if n := testing.AllocsPerRun(100, func() { log.InfoContext(ctx, "m", "a", 1) }); n != 0 {
			t.Errorf("%s: a record allocates %v times, want 0", name, n)
		}
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
