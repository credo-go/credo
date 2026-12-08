package credo_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

type runSpanKey struct{}

// ctxRecords is a slog.Handler that records, for each record, its message
// and the run span value its context carries.
type ctxRecords struct {
	mu   *sync.Mutex
	recs *[]ctxRecord
}

type ctxRecord struct {
	msg, span string
	attrs     map[string]string
}

func newCtxRecords() ctxRecords { return ctxRecords{mu: new(sync.Mutex), recs: new([]ctxRecord)} }

func (h ctxRecords) Enabled(context.Context, slog.Level) bool { return true }

func (h ctxRecords) Handle(ctx context.Context, r slog.Record) error {
	span, _ := ctx.Value(runSpanKey{}).(string)
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.String(); return true })
	h.mu.Lock()
	*h.recs = append(*h.recs, ctxRecord{msg: r.Message, span: span, attrs: attrs})
	h.mu.Unlock()
	return nil
}

func (h ctxRecords) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h ctxRecords) WithGroup(string) slog.Handler      { return h }

func (h ctxRecords) find(msg string) (ctxRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range *h.recs {
		if r.msg == msg {
			return r, true
		}
	}
	return ctxRecord{}, false
}

// ended is one run the test tracer saw end.
type ended struct {
	run credo.WorkerRun
	err error
}

// runTracer puts the run's ID in its context and sends each end on ends.
func runTracer(ends chan<- ended) credo.WorkerRunTracer {
	return func(ctx context.Context, run credo.WorkerRun) (context.Context, func(error)) {
		return context.WithValue(ctx, runSpanKey{}, "span-"+run.ID), func(err error) {
			ends <- ended{run: run, err: err}
		}
	}
}

func awaitEnd(t *testing.T, ends <-chan ended) ended {
	t.Helper()
	select {
	case e := <-ends:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the run's end")
		return ended{}
	}
}

func TestWorkersRunTracer_ScheduledRunIsOneSpan(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cfg      credo.ScheduledConfig
		body     func(ctx context.Context) error
		records  []string
		checkErr func(error) bool
	}{
		{"success", credo.ScheduledConfig{RunOnStart: true},
			func(context.Context) error { return nil },
			[]string{"worker run completed"},
			func(err error) bool { return err == nil }},
		{"failure", credo.ScheduledConfig{RunOnStart: true, MaxConsecutiveFailures: 1},
			func(context.Context) error { return errors.New("boom") },
			[]string{"worker run failed", "worker failed"},
			func(err error) bool { return err != nil && strings.Contains(err.Error(), "boom") }},
		{"timeout", credo.ScheduledConfig{RunOnStart: true, MaxConsecutiveFailures: 1, RunTimeout: 10 * time.Millisecond},
			func(ctx context.Context) error { <-ctx.Done(); return nil },
			[]string{"worker run failed", "worker failed"},
			func(err error) bool { return errors.Is(err, credo.ErrWorkerRunTimeout) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := newCtxRecords()
			app := mustNew(t, credo.WithLogger(slog.New(logs)))
			ends := make(chan ended, 4)
			app.Workers().UseRunTracer(runTracer(ends))
			var bodySpan, bodyRunID string
			app.Workers().Scheduled("report", "@every 1h", workerFunc(func(ctx context.Context) error {
				bodySpan, _ = ctx.Value(runSpanKey{}).(string)
				run, _ := credo.CurrentWorkerRun(ctx)
				bodyRunID = run.ID
				return tc.body(ctx)
			}), tc.cfg)
			startWorkersApp(t, app)

			e := awaitEnd(t, ends)
			if e.run.Worker != "report" || e.run.ID == "" || e.run.ID != bodyRunID {
				t.Fatalf("tracer saw run %+v, the body run ID %q", e.run, bodyRunID)
			}
			if bodySpan != "span-"+e.run.ID {
				t.Fatalf("the run's context carries %q, want the tracer's", bodySpan)
			}
			if !tc.checkErr(e.err) {
				t.Fatalf("end called with %v", e.err)
			}
			// The records about the run are written before the end and carry
			// the run's context.
			for _, msg := range tc.records {
				rec, ok := logs.find(msg)
				if !ok {
					t.Fatalf("no %q record", msg)
				}
				if rec.span != "span-"+e.run.ID {
					t.Fatalf("%q written with span %q, want the run's", msg, rec.span)
				}
			}
			// The loop's own records keep the loop's context.
			if rec, _ := logs.find("worker started"); rec.span != "" {
				t.Fatalf("worker started carries span %q", rec.span)
			}
		})
	}
}

func TestWorkersRunTracer_ContinuousWorkerIsNotTraced(t *testing.T) {
	app := mustNew(t)
	called := make(chan struct{}, 1)
	app.Workers().UseRunTracer(func(ctx context.Context, _ credo.WorkerRun) (context.Context, func(error)) {
		called <- struct{}{}
		return ctx, nil
	})
	running := make(chan struct{})
	app.Workers().Continuous("consumer", workerFunc(func(ctx context.Context) error {
		close(running)
		<-ctx.Done()
		return nil
	}))
	startWorkersApp(t, app)
	workersAwait(t, running, "the continuous run")
	select {
	case <-called:
		t.Fatal("the tracer was called for a continuous worker")
	default:
	}
}

func TestWorkersRunTracer_PanicIsContained(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tracer credo.WorkerRunTracer
	}{
		{"tracer", func(context.Context, credo.WorkerRun) (context.Context, func(error)) { panic("tracer") }},
		{"end", func(ctx context.Context, _ credo.WorkerRun) (context.Context, func(error)) {
			return ctx, func(error) { panic("end") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := newCtxRecords()
			app := mustNew(t, credo.WithLogger(slog.New(logs)))
			app.Workers().UseRunTracer(tc.tracer)
			ran := make(chan struct{}, 2)
			app.Workers().Scheduled("report", "@every 1h", workerFunc(func(context.Context) error {
				ran <- struct{}{}
				return nil
			}), credo.ScheduledConfig{RunOnStart: true})
			startWorkersApp(t, app)
			workersAwait(t, chanOf(ran), "the run")
			deadline := time.Now().Add(5 * time.Second)
			for {
				if rec, ok := logs.find("credo: worker run tracer panicked"); ok {
					if rec.attrs["component"] != "worker:report" || rec.attrs["panic"] != tc.name {
						t.Fatalf("record attrs %v", rec.attrs)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the panic was not logged")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if info, _ := app.Workers().Lookup("report"); info.LastError != "" {
				t.Fatalf("the run's outcome changed: %q", info.LastError)
			}
		})
	}
}

// chanOf turns one receive on ch into a closed channel.
func chanOf(ch <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() { <-ch; close(done) }()
	return done
}

func TestWorkersRunTracer_NilContextKeepsTheRunsOwn(t *testing.T) {
	app := mustNew(t)
	ends := make(chan ended, 1)
	app.Workers().UseRunTracer(func(_ context.Context, run credo.WorkerRun) (context.Context, func(error)) {
		return nil, func(err error) { ends <- ended{run: run, err: err} }
	})
	var sawRun bool
	app.Workers().Scheduled("report", "@every 1h", workerFunc(func(ctx context.Context) error {
		_, sawRun = credo.CurrentWorkerRun(ctx)
		return nil
	}), credo.ScheduledConfig{RunOnStart: true})
	startWorkersApp(t, app)
	if e := awaitEnd(t, ends); e.err != nil || !sawRun {
		t.Fatalf("end %+v, the run saw its WorkerRun: %v", e, sawRun)
	}
}

func TestWorkersUseRunTracer_Misuse(t *testing.T) {
	noop := func(ctx context.Context, _ credo.WorkerRun) (context.Context, func(error)) { return ctx, nil }
	expectPanicContaining(t, "credo: Workers.UseRunTracer: nil tracer", func() {
		mustNew(t).Workers().UseRunTracer(nil)
	})
	expectPanicContaining(t, "credo: Workers.UseRunTracer called twice; install one tracer", func() {
		w := mustNew(t).Workers()
		w.UseRunTracer(noop)
		w.UseRunTracer(noop)
	})
	app := mustNew(t)
	startWorkersApp(t, app)
	expectPanicContaining(t, "credo: Workers.UseRunTracer called after app was compiled or shut down", func() {
		app.Workers().UseRunTracer(noop)
	})
}
