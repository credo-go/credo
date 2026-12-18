package credo_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/credo-go/credo"
)

// Info on the logger Logger returns writes what InfoContext with the bound
// context writes, through a logger derived from it with With too, and
// c.Logger() is the same logger.
func TestLogger_InfoEqualsInfoContext(t *testing.T) {
	app, out := jsonLogApp(t)
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		l := credo.Logger(c.Context())
		l.Info("info", "a", 1)
		l.InfoContext(c.Context(), "infoctx", "a", 1)
		l.With("b", 2).Info("with info")
		l.With("b", 2).InfoContext(c.Context(), "with infoctx")
		c.Logger().Info("c.Logger info", "a", 1)
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")

	strip := func(r jsonRecord) map[string]any {
		m := maps.Clone(r.root)
		delete(m, "msg")
		delete(m, "time")
		return m
	}
	pairs := [][2]string{{"info", "infoctx"}, {"with info", "with infoctx"}, {"info", "c.Logger info"}}
	for _, p := range pairs {
		a, b := strip(recordOf(t, out.String(), p[0])), strip(recordOf(t, out.String(), p[1]))
		if !maps.Equal(a, b) || a["request_id"] != "req-1" || a["tenant_id"] != "acme" {
			t.Errorf("%s = %v, %s = %v; want equal, with request_id and tenant_id", p[0], a, p[1], b)
		}
	}
}

// A logger attached with a handler of its own receives the context's
// attributes once, from the binding, with and without a group open; a
// foreign handler that wraps the App's is joined by the binding and by the
// App's handler, and each key is still written once.
func TestLogger_AttachedForeignHandlerJoinsOnce(t *testing.T) {
	app, out := jsonLogApp(t)
	foreignOut := &syncBuffer{}
	foreign := slog.New(slog.NewJSONHandler(foreignOut, nil))
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		c.SetLogger(foreign)
		credo.Logger(c.Context()).Info("foreign")
		credo.Logger(c.Context()).With("k", "v").InfoContext(c.Context(), "foreign with")
		credo.Logger(c.Context()).WithGroup("order").Info("foreign grouped", "id", 1)
		c.SetLogger(slog.New(&seeingHandler{inner: app.Logger().Handler(), seen: &keySet{}}))
		credo.Logger(c.Context()).Info("wrapping")
		credo.Logger(c.Context()).WithGroup("g").Info("wrapping grouped", "x", 1)
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")

	records := []jsonRecord{
		recordOf(t, foreignOut.String(), "foreign"),
		recordOf(t, foreignOut.String(), "foreign with"),
		recordOf(t, foreignOut.String(), "foreign grouped"),
		recordOf(t, out.String(), "wrapping"),
		recordOf(t, out.String(), "wrapping grouped"),
	}
	for _, r := range records {
		if r.root["request_id"] != "req-1" || r.root["tenant_id"] != "acme" {
			t.Errorf("%s: want request_id and tenant_id at the root", r.raw)
		}
		requireKeysOnce(t, r)
	}
	if order, _ := records[2].root["order"].(map[string]any); order["id"] != float64(1) || order["tenant_id"] != nil {
		t.Errorf("foreign grouped: %s, want order.id=1 and the context's attributes at the root", records[2].raw)
	}
}

// A test attaches a capturing logger to a context outside any request.
func TestLogger_ContextWithLoggerOutsideARequest(t *testing.T) {
	capture := &syncBuffer{}
	ctx := credo.ContextWithLogger(context.Background(), slog.New(slog.NewJSONHandler(capture, nil)))
	ctx = credo.ContextWithLogAttrs(ctx, "job", "nightly")
	credo.Logger(ctx).Info("captured")
	if r := recordOf(t, capture.String(), "captured"); r.root["job"] != "nightly" {
		t.Errorf("captured: %s, want job=nightly", r.raw)
	}
}

// ContextWithLogger panics for a nil context and for a nil logger.
func TestLogger_ContextWithLoggerPanics(t *testing.T) {
	for name, call := range map[string]func(){
		"nil context.Context": func() {
			credo.ContextWithLogger(nil, slog.Default()) //nolint:staticcheck // the nil is the case under test
		},
		"nil *slog.Logger": func() { credo.ContextWithLogger(context.Background(), nil) },
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), name) {
					t.Errorf("recover() = %v, want a panic naming %s", r, name)
				}
			}()
			call()
		}()
	}
}

// c.AddLogAttrs after a logger was obtained is visible to the next Logger
// call and to a record written with the new context; a logger obtained
// before, written without a context, keeps the context it was bound to.
func TestLogger_AddLogAttrsAfterObtained(t *testing.T) {
	app, out := jsonLogApp(t)
	app.GET("/x", func(c *credo.Context) error {
		early := credo.Logger(c.Context())
		kept := c.Logger()
		c.AddLogAttrs("late", "yes")
		credo.Logger(c.Context()).Info("next call")
		c.Logger().Info("c.Logger next call")
		early.InfoContext(c.Context(), "early with context")
		early.Info("early bound")
		kept.Info("kept bound")
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")
	for _, msg := range []string{"next call", "c.Logger next call", "early with context"} {
		if r := recordOf(t, out.String(), msg); r.root["late"] != "yes" {
			t.Errorf("%s: %s, want late=yes", msg, r.raw)
		}
	}
	for _, msg := range []string{"early bound", "kept bound"} {
		if r := recordOf(t, out.String(), msg); r.root["late"] != nil || r.root["request_id"] != "req-1" {
			t.Errorf("%s: %s, want the context it was bound to (request_id, no late)", msg, r.raw)
		}
	}
}

// A logger kept from one request and written with another request's context
// shows that request's attributes, not its own.
func TestLogger_KeptLoggerWritesTheGivenContext(t *testing.T) {
	app, out := jsonLogApp(t)
	var kept *slog.Logger
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", c.Request().QueryParam("t"))
		if kept == nil {
			kept = c.Logger()
			return nil
		}
		kept.InfoContext(c.Context(), "second")
		return nil
	})
	serveWithID(t, app, "/x?t=first", "req-1")
	serveWithID(t, app, "/x?t=second", "req-2")
	if r := recordOf(t, out.String(), "second"); r.root["request_id"] != "req-2" || r.root["tenant_id"] != "second" {
		t.Errorf("second: %s, want the second request's attributes", r.raw)
	}
}

// A context handed to another goroutine with context.WithoutCancel logs
// while the request goes on adding attributes and logging; under -race (CI)
// without a report.
func TestLogger_WithoutCancelGoroutine(t *testing.T) {
	app, out := jsonLogApp(t)
	var wg sync.WaitGroup
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		bg := context.WithoutCancel(c.Context())
		kept := c.Logger()
		wg.Go(func() {
			for i := range 50 {
				credo.Logger(bg).Info("bg", "i", i)
				kept.Info("bg kept", "i", i)
			}
		})
		for i := range 50 {
			c.AddLogAttrs("step", i)
			c.Logger().Info("fg", "i", i)
		}
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "req-1")
	wg.Wait()
	for _, r := range recordsOf(t, out.String(), "bg") {
		if r.root["request_id"] != "req-1" || r.root["tenant_id"] != "acme" || r.root["step"] != nil {
			t.Fatalf("bg: %s, want the context handed over and nothing added after", r.raw)
		}
	}
	if n := len(recordsOf(t, out.String(), "bg kept")); n != 50 {
		t.Errorf("bg kept records = %d, want 50", n)
	}
}

// A context no App made, and a nil context, give slog.Default(); one that
// carries attributes and no App gives slog.Default() bound, so they are
// written; a Context built with NewContext has no App and logs there too.
func TestLogger_FallbackIsSlogDefault(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	out := &syncBuffer{}
	slog.SetDefault(slog.New(slog.NewJSONHandler(out, nil)))

	if credo.Logger(context.Background()) != slog.Default() {
		t.Error("Logger(context.Background()) is not slog.Default()")
	}
	if credo.Logger(nil) != slog.Default() { //nolint:staticcheck // the nil is the case under test
		t.Error("Logger(nil) is not slog.Default()")
	}
	credo.Logger(credo.ContextWithLogAttrs(context.Background(), "job", "j")).Info("attrs")
	if r := recordOf(t, out.String(), "attrs"); r.root["job"] != "j" {
		t.Errorf("attrs: %s, want job=j", r.raw)
	}
	c := credo.NewContext(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	c.AddLogAttrs("k", "v")
	c.Logger().Info("new context")
	if r := recordOf(t, out.String(), "new context"); r.root["k"] != "v" {
		t.Errorf("new context: %s, want k=v", r.raw)
	}
}

// The App's own logger never comes from slog.Default(): after
// slog.SetDefault(app.Logger()), a second App given no logger writes through
// its own handler, not through the first App's.
func TestLogger_AppLoggerIsNotSlogDefault(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	first, out := jsonLogApp(t)
	slog.SetDefault(first.Logger())
	second := mustNew(t)
	second.Logger().Info("second app")
	if got := recordsOf(t, out.String(), "second app"); len(got) != 0 {
		t.Errorf("the second App wrote through the first's handler: %v", got)
	}
}

type sampledKey struct{}

// sampledHandler writes a debug record only for a context that asks for one,
// as a sampler that decides in Enabled does.
type sampledHandler struct{ slog.Handler }

func (h *sampledHandler) Enabled(ctx context.Context, l slog.Level) bool {
	if l < slog.LevelInfo {
		return ctx.Value(sampledKey{}) == true
	}
	return true
}

// A handler that decides in Enabled from the context sees the bound context
// when the call carries none.
func TestLogger_EnabledSeesTheBoundContext(t *testing.T) {
	out := &syncBuffer{}
	app := mustNew(t, credo.WithLogger(slog.New(&sampledHandler{Handler: slog.NewJSONHandler(out,
		&slog.HandlerOptions{Level: slog.LevelDebug})})))
	app.GET("/x", func(c *credo.Context) error {
		credo.Logger(context.WithValue(c.Context(), sampledKey{}, true)).Debug("sampled")
		credo.Logger(c.Context()).Debug("not sampled")
		return c.Response().NoContent(http.StatusNoContent)
	})
	serveWithID(t, app, "/x", "")
	recordOf(t, out.String(), "sampled")
	if n := len(recordsOf(t, out.String(), "not sampled")); n != 0 {
		t.Errorf("not sampled records = %d, want 0", n)
	}
}

type logTracerKey struct{}

// spanCapture records the tracer's value in the context each record
// arrives with.
type spanCapture struct {
	slog.Handler
	mu    sync.Mutex
	spans []any
}

func (h *spanCapture) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	h.spans = append(h.spans, ctx.Value(logTracerKey{}))
	h.mu.Unlock()
	return h.Handler.Handle(ctx, r)
}

// With a request tracer installed, Logger(c.Context()) is the App's logger
// and its handler receives the tracer's context, served directly and by the
// managed server. The tracer receives the request as net/http delivered it,
// which names no App served directly: the head is first handed out after the
// tracer's start, where the adapter is re-parented.
func TestLogger_RequestTracerContext(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := "direct"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			out := &syncBuffer{}
			capture := &spanCapture{Handler: slog.NewJSONHandler(out, nil)}
			app := mustNew(t, credo.WithLogger(slog.New(capture)))
			var tracerSawLogger *slog.Logger
			app.UseRequestTracer(func(r *http.Request) (context.Context, func(*credo.Exchange)) {
				tracerSawLogger = credo.Logger(r.Context())
				return context.WithValue(r.Context(), logTracerKey{}, "span-1"), nil
			})
			app.GET("/x", func(c *credo.Context) error {
				credo.Logger(c.Context()).Info("traced")
				return c.Response().NoContent(http.StatusNoContent)
			})
			if managed {
				getManaged(t, serveManaged(t, app), "/x", "")
			} else {
				serveWithID(t, app, "/x", "")
				if tracerSawLogger != slog.Default() {
					t.Error("the tracer received a request whose context names the App before the head was built")
				}
			}
			recordOf(t, out.String(), "traced") // in the App's sink, not slog.Default()'s
			capture.mu.Lock()
			defer capture.mu.Unlock()
			if len(capture.spans) == 0 || capture.spans[len(capture.spans)-1] != "span-1" {
				t.Errorf("the tracer values the handler received = %v, want span-1", capture.spans)
			}
		})
	}
}

// Under the managed server, with and without a BaseContext the application
// set, the request's context names the App: no adapter, and Std of a request
// that set nothing returns the embedded request.
func TestLogger_ManagedServerNamesTheApp(t *testing.T) {
	for name, opts := range map[string][]credo.Option{
		"plain": nil,
		"with BaseContext": {credo.WithHTTPServer(func(s *http.Server) {
			s.BaseContext = func(net.Listener) context.Context {
				return context.WithValue(context.Background(), logTracerKey{}, "base")
			}
		})},
	} {
		t.Run(name, func(t *testing.T) {
			out := &syncBuffer{}
			app := mustNew(t, append([]credo.Option{credo.WithLogger(slog.New(slog.NewJSONHandler(out, nil)))}, opts...)...)
			var copied, ran bool
			var base any
			app.GET("/x", func(c *credo.Context) error {
				ran = true
				embedded := c.Request().Request
				copied = c.Request().Std() != embedded
				base = c.Context().Value(logTracerKey{})
				credo.Logger(c.Context()).Info("found")
				return c.Response().NoContent(http.StatusNoContent)
			})
			getManaged(t, serveManaged(t, app), "/x", "")
			if !ran {
				t.Fatal("the handler did not run")
			}
			if copied {
				t.Error("Std copied a request that set nothing under the managed server")
			}
			if opts != nil && base != "base" {
				t.Errorf("the application's BaseContext value = %v, want base", base)
			}
			recordOf(t, out.String(), "found")
		})
	}
}

// A child App behind Mount is named by the node the mount builds for its
// request: its logger is its own, served directly and by the managed server,
// and under the managed server its Std of a request that set nothing copies
// nothing. It keeps its parent's request ID.
func TestLogger_MountedAppIsNamed(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := "direct"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			parent, parentOut := jsonLogApp(t)
			childOut := &syncBuffer{}
			child := mustNew(t, credo.WithLogger(slog.New(slog.NewJSONHandler(childOut, nil))))
			var copied bool
			child.GET("/x", func(c *credo.Context) error {
				embedded := c.Request().Request
				copied = c.Request().Std() != embedded
				credo.Logger(c.Context()).Info("child")
				return c.Response().NoContent(http.StatusNoContent)
			})
			parent.Mount("/api", child)
			parent.Manage(child)
			if managed {
				getManaged(t, serveManaged(t, parent), "/api/x", "req-1")
				if copied {
					t.Error("the mounted App's Std copied a request that set nothing")
				}
			} else {
				startServing(t, parent)
				serveWithID(t, parent, "/api/x", "req-1")
			}
			if r := recordOf(t, childOut.String(), "child"); r.root["request_id"] != "req-1" {
				t.Errorf("child: %s, want the parent's request_id", r.raw)
			}
			if n := len(recordsOf(t, parentOut.String(), "child")); n != 0 {
				t.Errorf("the child's record went to the parent's logger (%d records)", n)
			}
		})
	}
}

// A request that adds an attribute and writes no record allocates no logger.
func TestLogger_RequestThatDoesNotLogBuildsNoLogger(t *testing.T) {
	skipAllocationCountUnderRace(t)
	app := mustNew(t, credo.WithLogger(slog.New(slog.NewJSONHandler(discard{}, nil))))
	app.UseRequestID()
	app.GET("/plain", func(c *credo.Context) error { return c.Response().NoContent(http.StatusNoContent) })
	app.GET("/attrs", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		return c.Response().NoContent(http.StatusNoContent)
	})
	w := newNoopResponseWriter()
	plain := httptest.NewRequest(http.MethodGet, "/plain", nil)
	attrs := httptest.NewRequest(http.MethodGet, "/attrs", nil)
	base := testing.AllocsPerRun(50, func() { clear(w.h); app.ServeHTTP(w, plain) })
	added := testing.AllocsPerRun(50, func() { clear(w.h); app.ServeHTTP(w, attrs) })
	// AddLogAttrs: the attribute slice, the node and its context node.
	if added-base > 3 {
		t.Errorf("AddLogAttrs costs %v allocations, want at most 3 (no logger is built)", added-base)
	}
}
