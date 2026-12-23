package observability_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/testutil"
)

func TestConfigReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("limit: 1\nname: a\n")
	cfg, err := config.Load(config.WithFiles(path), config.WithoutDotenv(), config.WithoutProcessEnv())
	if err != nil {
		t.Fatal(err)
	}
	app, err := credo.New(credo.WithRawConfig(cfg), credo.WithLogger(slog.New(testutil.NewLogBuffer().Handler())))
	if err != nil {
		t.Fatal(err)
	}
	rec := tracetest.NewSpanRecorder()
	app.UseModules(observability.New(observability.Config{
		Traces:  observability.TracesConfig{Processor: rec},
		Metrics: observability.MetricsConfig{Enabled: true},
	}))
	live, err := config.NewSection[int]("limit").Live(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var callback trace.SpanContext
	live.OnChange(func(ctx context.Context, _, next int) error {
		callback = trace.SpanContextFromContext(ctx)
		if next == 3 {
			return errors.New("secret")
		}
		return nil
	})
	testutil.Start(t, app)

	for _, step := range []struct {
		file, result string
		failed       bool
	}{
		{"limit: 2\nname: b\n", "published", false},
		{"limit: 3\nname: b\n", "callback_failed", true},
		{"limit: none\nname: a\n", "aborted", true},
	} {
		write(step.file)
		if _, err := app.Reload(t.Context()); (err != nil) != step.failed {
			t.Fatalf("%s: Reload = %v", step.result, err)
		}
		ended := rec.Ended()
		s := ended[len(ended)-1]
		if s.Name() != "config reload" || attrs(s)["credo.config.reload.result"] != step.result ||
			(s.Status().Code == codes.Error) != step.failed || s.Status().Description != "" {
			t.Errorf("%s: span %q, %v, %+v", step.result, s.Name(), attrs(s), s.Status())
		}
		if step.result == "published" && !callback.Equal(s.SpanContext()) {
			t.Error("the callback's context does not hold the reload's span")
		}
	}

	body := scrape(t, app, "/metrics")
	for _, result := range []string{"published", "callback_failed", "aborted"} {
		wantSample(t, body, 1, "credo_config_reload_duration_seconds_count", `credo_config_reload_result="`+result+`"`)
	}
	// The key outside a live section; the aborted reload leaves the count.
	wantSample(t, body, 1, "credo_config_restart_required")
}
