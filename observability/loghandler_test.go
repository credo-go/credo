package observability_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/testutil"
)

// records returns the captured records with the given message.
func records(buf *testutil.LogBuffer, msg string) (out []map[string]any) {
	for _, e := range buf.Entries() {
		if e["msg"] == msg {
			out = append(out, e)
		}
	}
	return out
}

func TestRecordsCarryTheRequestsSpan(t *testing.T) {
	buf := testutil.NewLogBuffer()
	rec := tracetest.NewSpanRecorder()
	var early *slog.Logger
	app := testutil.NewApp(t, testutil.WithLogBuffer(buf),
		testutil.WithWiring(func(app *credo.App) { early = app.Logger().With("early", true) }),
		testutil.WithModules(traced(rec), parts{
			services: func(app *credo.App) {
				app.Provide(newOrderService)
				app.UseRequestID()
				app.UseAccessLog()
			},
			handlers: func(app *credo.App) {
				s := app.MustResolve[*orderService]()
				app.GET("/work", func(c *credo.Context) error {
					c.AddLogAttrs(slog.String("tenant", "acme"))
					c.Logger().Info("in handler")
					c.Logger().WithGroup("order").Info("grouped", "id", 7)
					early.InfoContext(c.Context(), "early logger")
					ctx, span := s.tracer.Start(c.Context(), "child")
					defer span.End()
					credo.Logger(ctx).Info("in child")
					return c.Response().NoContent(http.StatusNoContent)
				})
				app.GET("/panic", func(*credo.Context) error { panic("boom") })
			},
		}))

	serve(t, app, "GET", "/work")
	child, request := rec.Ended()[0].SpanContext(), rec.Ended()[1].SpanContext()
	for msg, span := range map[string]string{
		"in handler": request.SpanID().String(), "grouped": request.SpanID().String(),
		"early logger": request.SpanID().String(), "in child": child.SpanID().String(),
		"request completed": request.SpanID().String(),
	} {
		got := records(buf, msg)
		if len(got) != 1 || got[0]["trace_id"] != request.TraceID().String() || got[0]["span_id"] != span {
			t.Errorf("%s: %v, want span %s of trace %s", msg, got, span, request.TraceID())
		}
		if len(got) == 1 && (got[0]["request_id"] == nil || got[0]["tenant"] != "acme") {
			t.Errorf("%s lost the context's attributes: %v", msg, got[0])
		}
	}

	buf.Reset()
	serve(t, app, "GET", "/panic")
	traceID := rec.Ended()[2].SpanContext().TraceID().String()
	entries := buf.Entries()
	if len(entries) < 2 {
		t.Fatalf("records = %v, want the panic's and the access record", entries)
	}
	for _, e := range entries {
		if e["trace_id"] != traceID {
			t.Errorf("record without the trace: %v", e)
		}
	}
}

func TestRecordsCarryTheRunsSpan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		buf := testutil.NewLogBuffer()
		rec := tracetest.NewSpanRecorder()
		app := testutil.NewApp(t, testutil.WithLogBuffer(buf), testutil.WithModules(traced(rec), parts{services: func(app *credo.App) {
			app.Workers().Scheduled("sync", "@every 1h", func(context.Context) error { return errors.New("no") })
		}}))
		testutil.Start(t, app)
		time.Sleep(time.Hour + time.Second)
		synctest.Wait()
		got := records(buf, "worker run failed")
		if len(got) != 1 || got[0]["trace_id"] != rec.Ended()[0].SpanContext().TraceID().String() {
			t.Errorf("records = %v", got)
		}
	})
}

func TestPropagateOnly_Records(t *testing.T) {
	buf := testutil.NewLogBuffer()
	app := testutil.NewApp(t, testutil.WithLogBuffer(buf), testutil.WithModules(
		observability.New(observability.Config{Traces: observability.TracesConfig{PropagateOnly: true}})))
	app.UseAccessLog()
	app.GET("/", hello)
	serve(t, app, "GET", "/", header("traceparent", callerHeader))
	if got := records(buf, "request completed"); len(got) != 1 || got[0]["trace_id"] != callerTrace {
		t.Errorf("records = %v", got)
	}
}

// TestReload runs itself in a second process, whose standard error the "log"
// section writes to: a reload that changes the level and the format keeps the
// identity on every record.
func TestReload(t *testing.T) {
	if path := os.Getenv("OBSERVABILITY_TEST_RELOAD"); path != "" {
		reloadProcess(t, path)
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReload$")
	cmd.Env = append(os.Environ(), "OBSERVABILITY_TEST_RELOAD="+filepath.Join(t.TempDir(), "config.yaml"))
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v\n%s", err, out.Bytes())
	}
	for _, want := range []string{
		`msg=before.*trace_id=` + callerTrace,
		`"msg":"after".*"trace_id":"` + callerTrace + `"`,
		`"msg":"debug".*"trace_id":"` + callerTrace + `"`,
	} {
		if !regexp.MustCompile(want).Match(out.Bytes()) {
			t.Errorf("no record matches %s in\n%s", want, out.Bytes())
		}
	}
	if strings.Contains(out.String(), "hidden") {
		t.Errorf("a debug record was written at level info:\n%s", out.Bytes())
	}
}

func reloadProcess(t *testing.T, path string) {
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("log:\n  level: info\n  format: text\n")
	cfg, err := config.Load(config.WithFiles(path), config.WithoutDotenv(), config.WithoutProcessEnv())
	if err != nil {
		t.Fatal(err)
	}
	app, err := credo.New(credo.WithRawConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	app.UseModules(traced(tracetest.NewSpanRecorder()))
	app.GET("/{msg}", func(c *credo.Context) error {
		c.Logger().Debug(map[bool]string{true: "debug", false: "hidden"}[c.Request().RouteParam("msg") == "after"])
		c.Logger().Info(c.Request().RouteParam("msg"))
		return c.Response().NoContent(http.StatusNoContent)
	})
	testutil.Start(t, app)
	serve(t, app, "GET", "/before", header("traceparent", callerHeader))
	write("log:\n  level: debug\n  format: json\n")
	if _, err := app.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	serve(t, app, "GET", "/after", header("traceparent", callerHeader))
}

// A logger given to a feature is not the App's.
func TestDedicatedLoggerIsNotWrapped(t *testing.T) {
	var out bytes.Buffer
	app := testutil.NewApp(t, testutil.WithModules(traced(tracetest.NewSpanRecorder())))
	app.UseAccessLog(credo.AccessLogConfig{Logger: slog.New(slog.NewJSONHandler(&out, nil))})
	app.GET("/", hello)
	serve(t, app, "GET", "/")
	var record map[string]any
	if err := json.Unmarshal(out.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if _, ok := record["trace_id"]; ok || !strings.Contains(out.String(), "request completed") {
		t.Errorf("record = %v", record)
	}
}
