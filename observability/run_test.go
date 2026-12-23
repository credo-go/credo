package observability_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/fault"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/testutil"
)

func TestRunSpan(t *testing.T) {
	for name, tc := range map[string]struct {
		run       func(context.Context) error
		errorType string
	}{
		"success": {func(context.Context) error { return nil }, ""},
		"error":   {func(context.Context) error { return errors.New("secret") }, "_OTHER"},
		"panic":   {func(context.Context) error { panic("secret") }, "_OTHER"},
		"fault": {func(context.Context) error {
			return fault.New(fault.KindUnavailable, "ledger_closed").WithInternal(errors.New("secret"))
		}, "ledger_closed"},
		"store error": {func(context.Context) error { return store.ErrDeadlock }, string(mustKind(t, store.ErrDeadlock))},
		"timeout":     {func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, "timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rec := tracetest.NewSpanRecorder()
				var run credo.WorkerRun
				app := testutil.NewApp(t, testutil.WithModules(traced(rec), parts{services: func(app *credo.App) {
					app.Provide(newOrderService)
					app.Workers().Scheduled("sync", "@every 1h", func(ctx context.Context, s *orderService) error {
						run, _ = credo.CurrentWorkerRun(ctx)
						s.Place(ctx)
						return tc.run(ctx)
					}, credo.ScheduledConfig{RunTimeout: time.Minute})
				}}))
				testutil.Start(t, app)
				time.Sleep(time.Hour + 2*time.Minute)
				synctest.Wait()

				ended := rec.Ended()
				if len(ended) != 2 {
					t.Fatalf("%d spans, want the run's and the service's", len(ended))
				}
				child, s := ended[0], ended[1]
				a := attrs(s)
				if s.Name() != "sync" || s.Parent().IsValid() || s.SpanKind() != trace.SpanKindInternal {
					t.Errorf("span %q, parent %v, kind %v", s.Name(), s.Parent(), s.SpanKind())
				}
				if child.Parent().SpanID() != s.SpanContext().SpanID() {
					t.Error("the service's span is not a child of the run's")
				}
				if run.ID == "" || a["credo.worker.run_id"] != run.ID ||
					a["credo.worker.scheduled_at"] != run.ScheduledAt.Format(time.RFC3339) {
					t.Errorf("attributes = %v of run %+v", a, run)
				}
				if a["error.type"] != tc.errorType {
					t.Errorf("error.type = %q, want %q", a["error.type"], tc.errorType)
				}
				if got := s.Status(); (got.Code == codes.Error) != (tc.errorType != "") || got.Description != "" || len(s.Events()) != 0 {
					t.Errorf("status = %+v, events = %v", got, s.Events())
				}
			})
		})
	}
}

func mustKind(t *testing.T, err error) fault.Kind {
	t.Helper()
	kind, ok := fault.KindOf(err)
	if !ok {
		t.Fatalf("%v has no kind", err)
	}
	return kind
}

// The span of a run that ends during the shutdown reaches the processor, in
// both tiers. A continuous worker has none.
func TestRunSpan_Shutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := tracetest.NewSpanRecorder()
		slow := func(ctx context.Context) error {
			<-ctx.Done()
			time.Sleep(time.Second)
			return nil
		}
		app := testutil.NewApp(t, testutil.WithModules(traced(rec), parts{services: func(app *credo.App) {
			app.Workers().Scheduled("ingress", "@every 1h", slow, credo.ScheduledConfig{RunOnStart: true})
			app.Workers().Scheduled("internal", "@every 1h", slow, credo.ScheduledConfig{RunOnStart: true, Tier: credo.TierInternal})
			app.Workers().Continuous("loop", func(ctx context.Context) error { <-ctx.Done(); return nil })
		}}))
		testutil.Start(t, app)
		synctest.Wait()
		if err := app.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(rec.Started()) != 2 || len(rec.Ended()) != 2 {
			t.Errorf("%d spans started and %d ended, want 2 and 2", len(rec.Started()), len(rec.Ended()))
		}
		for _, s := range rec.Ended() {
			if a := attrs(s); s.Status().Code == codes.Error || a["credo.worker.scheduled_at"] != "" {
				t.Errorf("span %q: status %v, attributes %v", s.Name(), s.Status(), a)
			}
		}
	})
}
