package credo_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// loggingComponent writes through Logger(ctx) in each call the App makes on
// it, and from a goroutine whose context derives from Start's.
type loggingComponent struct {
	done chan struct{}
}

func (c *loggingComponent) Start(ctx context.Context) error {
	credo.Logger(ctx).InfoContext(ctx, "in Start")
	bg := context.WithoutCancel(ctx)
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		credo.Logger(bg).InfoContext(bg, "in goroutine")
	}()
	return nil
}

func (c *loggingComponent) Ready(ctx context.Context) error {
	credo.Logger(ctx).InfoContext(ctx, "in Ready")
	return nil
}

func (c *loggingComponent) Shutdown(ctx context.Context) error {
	<-c.done
	credo.Logger(ctx).InfoContext(ctx, "in Shutdown")
	return nil
}

// Start, Ready, Shutdown and the hooks receive a context that carries the
// component's logger: Logger(ctx) writes component=<name> — the lifecycle's
// name for it, a credo.ComponentName name included — also from a goroutine
// derived from Start's context. A readiness probe's record carries the
// probe request's request_id too.
func TestComponentLogger_EveryCallCarriesTheComponent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		register func(app *credo.App, c *loggingComponent)
		want     string
	}{
		{"binding", func(app *credo.App, c *loggingComponent) { app.ProvideValue(c) },
			"*credo_test.loggingComponent"},
		{"managed with a name", func(app *credo.App, c *loggingComponent) {
			app.Manage(c, credo.ComponentName("logging"))
		}, "logging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, out := jsonLogApp(t)
			tc.register(app, &loggingComponent{})
			app.OnStart(func(ctx context.Context) error {
				credo.Logger(ctx).InfoContext(ctx, "in OnStart")
				return nil
			})
			app.OnStop(func(ctx context.Context) error {
				credo.Logger(ctx).InfoContext(ctx, "in OnStop")
				return nil
			})
			app.UseHealth()
			startComponents(t, app)
			if w := serveWithID(t, app, "/ready", "probe-1"); w.Code != http.StatusOK {
				t.Fatalf("/ready = %d %s", w.Code, w.Body)
			}
			if err := shutdownApp(t, app, 2*time.Second); err != nil {
				t.Fatalf("Shutdown() = %v", err)
			}
			for _, msg := range []string{"in Start", "in goroutine", "in Ready", "in Shutdown"} {
				r := recordOf(t, out.String(), msg)
				if r.root["component"] != tc.want {
					t.Errorf("%q: %s, want component=%s", msg, r.raw, tc.want)
				}
				requireKeysOnce(t, r)
			}
			if r := recordOf(t, out.String(), "in Ready"); r.root["request_id"] != "probe-1" {
				t.Errorf("in Ready: %s, want the probe's request_id", r.raw)
			}
			if r := recordOf(t, out.String(), "in OnStart"); r.root["component"] != "OnStart[0]" {
				t.Errorf("OnStart hook: %s, want component=OnStart[0]", r.raw)
			}
			if r := recordOf(t, out.String(), "in OnStop"); r.root["component"] != "OnStop[0]" {
				t.Errorf("OnStop hook: %s, want component=OnStop[0]", r.raw)
			}
		})
	}
}

// loggingCloser is released through credo.CloseOnShutdown() and writes
// through Logger(ctx) in its Close.
type loggingCloser struct{}

func (*loggingCloser) Close(ctx context.Context) error {
	credo.Logger(ctx).InfoContext(ctx, "in Close")
	return nil
}

// The Close(ctx) of a credo.CloseOnShutdown() binding receives the
// component's logger, as every call the App makes on a component does.
func TestComponentLogger_CloseCarriesTheComponent(t *testing.T) {
	app, out := jsonLogApp(t)
	app.ProvideValue(&loggingCloser{}, credo.CloseOnShutdown())
	startComponents(t, app)
	if err := shutdownApp(t, app, 2*time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	if r := recordOf(t, out.String(), "in Close"); r.root["component"] != "*credo_test.loggingCloser" {
		t.Errorf("Close: %s, want component=*credo_test.loggingCloser", r.raw)
	}
}

// A worker's run, scheduled or continuous, receives a context that carries
// the worker's component logger; a run tracer's context keeps it.
func TestComponentLogger_WorkerRuns(t *testing.T) {
	app, out := jsonLogApp(t)
	app.Workers().UseRunTracer(func(ctx context.Context, _ credo.WorkerRun) (context.Context, func(error)) {
		return credo.ContextWithLogAttrs(ctx, "traced", true), nil
	})
	ran := make(chan struct{}, 2)
	app.Workers().Scheduled("report", "@every 1h", workerFunc(func(ctx context.Context) error {
		credo.Logger(ctx).InfoContext(ctx, "scheduled run")
		ran <- struct{}{}
		return nil
	}), credo.ScheduledConfig{RunOnStart: true})
	app.Workers().Continuous("consumer", workerFunc(func(ctx context.Context) error {
		credo.Logger(ctx).InfoContext(ctx, "continuous run")
		ran <- struct{}{}
		<-ctx.Done()
		return nil
	}))
	startWorkersApp(t, app)
	for range 2 {
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
			t.Fatal("the workers did not run")
		}
	}
	scheduled := recordOf(t, out.String(), "scheduled run")
	if scheduled.root["component"] != "worker:report" || scheduled.root["traced"] != true {
		t.Errorf("scheduled run: %s, want component=worker:report and traced=true", scheduled.raw)
	}
	if r := recordOf(t, out.String(), "continuous run"); r.root["component"] != "worker:consumer" {
		t.Errorf("continuous run: %s, want component=worker:consumer", r.raw)
	}
}

// A named health check's context names the App, so Logger(ctx) is the App's
// logger, with the probe request's request_id.
func TestComponentLogger_HealthCheck(t *testing.T) {
	app, out := jsonLogApp(t)
	app.AddReadinessCheck("cache", func(ctx context.Context) error {
		credo.Logger(ctx).InfoContext(ctx, "in check")
		return nil
	})
	app.UseHealth()
	startServing(t, app)
	serveWithID(t, app, "/ready", "probe-1")
	if r := recordOf(t, out.String(), "in check"); r.root["request_id"] != "probe-1" || r.root["component"] != nil {
		t.Errorf("in check: %s, want the App's logger with the probe's request_id", r.raw)
	}
}

// A reload callback's context names the App: Logger(ctx) there writes to
// the App's logger, a SIGHUP's context.Background() included.
func TestComponentLogger_ReloadCallback(t *testing.T) {
	f := newReloadFixture(t, "a: 1\n")
	f.onChange(t, func(ctx context.Context) error {
		credo.Logger(ctx).InfoContext(ctx, "in callback")
		return nil
	})
	f.start(t)
	if _, err := f.app.Reload(context.Background()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if !strings.Contains(f.logs.String(), `msg="in callback"`) {
		t.Errorf("the callback's record is not in the App's logger:\n%s", f.logs.String())
	}
}

// A module that keeps the logger it took from its Start call writes, with a
// request's context, the component and that request's request_id together.
func TestComponentLogger_KeptFromStartWritesTheRequest(t *testing.T) {
	app, out := jsonLogApp(t)
	m := &keptLoggerModule{}
	app.Manage(m, credo.ComponentName("module"))
	app.GET("/x", func(c *credo.Context) error {
		c.AddLogAttrs("tenant_id", "acme")
		m.log.InfoContext(c.Context(), "module record")
		return c.Response().NoContent(http.StatusNoContent)
	})
	startServing(t, app)
	serveWithID(t, app, "/x", "req-1")
	r := recordOf(t, out.String(), "module record")
	if r.root["component"] != "module" || r.root["module"] != "kept" || r.root["request_id"] != "req-1" ||
		r.root["tenant_id"] != "acme" {
		t.Errorf("module record: %s, want component, module, request_id and tenant_id", r.raw)
	}
	requireKeysOnce(t, r)
}

// keptLoggerModule settles its logger in Start, as a framework module does.
type keptLoggerModule struct{ log *slog.Logger }

func (m *keptLoggerModule) Start(ctx context.Context) error {
	m.log = credo.Logger(ctx).With("module", "kept")
	return nil
}

func (*keptLoggerModule) Shutdown(context.Context) error { return nil }
