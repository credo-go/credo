package credo_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// TestLogSection_AutoLoad: the section reaches the automatic load like any
// other key, an environment override included, and the logger it selects is
// the one the record of the automatic load is written to.
func TestLogSection_AutoLoad(t *testing.T) {
	out := &syncBuffer{}
	t.Cleanup(credo.SetLogSectionOutput(out))
	t.Chdir(t.TempDir())
	t.Setenv("CREDO_ENV", "")
	t.Setenv("CREDO_ENV_FILE", "")
	t.Setenv("CREDO_LOG__LEVEL", "DEBUG")
	t.Setenv("CREDO_LOG__FORMAT", "json")

	app, err := credo.New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !isJSONLines(out.String()) || !strings.Contains(out.String(), `"msg":"credo: configuration loaded automatically"`) ||
		!strings.Contains(out.String(), `"level":"DEBUG"`) {
		t.Fatalf("the record of the automatic load is not in the section's logger, as JSON at Debug:\n%s", out.String())
	}
	if got := logAllLevels(app.Logger(), out); !slices.Equal(got, []string{"DEBUG", "INFO", "WARN", "ERROR"}) {
		t.Errorf("levels written = %v, want all four", got)
	}
}

// TestLogSection_ReloadEdges pins what a reload does when the section itself
// comes or goes, which follows from its being an optional live section with
// a default: absent, emptied and spelled out, it is the defaults.
func TestLogSection_ReloadEdges(t *testing.T) {
	t.Run("emptied: the defaults apply", func(t *testing.T) {
		app, out, path, err := logSectionApp(t, "log:\n  level: error\n  format: json\n")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		startServing(t, app)
		writeYAML(t, path, "log:\n")
		result, err := app.Reload(t.Context())
		if err != nil || !slices.Contains(result.Replaced, "log") {
			t.Fatalf("Reload = %+v, %v, want log replaced", result, err)
		}
		mark := len(out.String())
		if got := logAllLevels(app.Logger(), out); !slices.Equal(got, []string{"INFO", "WARN", "ERROR"}) {
			t.Errorf("levels after the reload = %v, want the default, info", got)
		}
		if isJSONLines(out.String()[mark:]) {
			t.Errorf("format after the reload is JSON, want the default, text:\n%s", out.String()[mark:])
		}
	})

	t.Run("removed: the defaults apply", func(t *testing.T) {
		app, out, path, err := logSectionApp(t, "log:\n  level: error\n  format: json\n")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		startServing(t, app)
		writeYAML(t, path, "app:\n  name: demo\n")
		result, err := app.Reload(t.Context())
		if err != nil || !result.Published || !slices.Contains(result.Replaced, "log") {
			t.Fatalf("Reload = %+v, %v, want log replaced", result, err)
		}
		mark := len(out.String())
		if got := logAllLevels(app.Logger(), out); !slices.Equal(got, []string{"INFO", "WARN", "ERROR"}) {
			t.Errorf("levels after the reload = %v, want the default, info", got)
		}
		if isJSONLines(out.String()[mark:]) {
			t.Errorf("format after the reload is JSON, want the default, text:\n%s", out.String()[mark:])
		}
	})

	t.Run("the defaults spelled out, then removed: the logger is not replaced", func(t *testing.T) {
		app, _, path, err := logSectionApp(t, "log:\n  level: info\n  format: text\n")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		startServing(t, app)
		for _, doc := range []string{"log:\n", "app:\n  name: demo\n"} {
			writeYAML(t, path, doc)
			result, err := app.Reload(t.Context())
			if err != nil || !result.Published || slices.Contains(result.Replaced, "log") {
				t.Errorf("Reload to %q = %+v, %v, want published with log not replaced", doc, result, err)
			}
		}
	})

	t.Run("a level in another case: replaced, the same handler", func(t *testing.T) {
		app, out, path, err := logSectionApp(t, "log:\n  level: warn\n")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		startServing(t, app)
		writeYAML(t, path, "log:\n  level: WARN\n")
		result, err := app.Reload(t.Context())
		if err != nil || !slices.Contains(result.Replaced, "log") {
			t.Fatalf("Reload = %+v, %v, want log replaced", result, err)
		}
		if got := logAllLevels(app.Logger(), out); !slices.Equal(got, []string{"WARN", "ERROR"}) {
			t.Errorf("levels after the reload = %v, want warn", got)
		}
	})

	t.Run("added: the reload applies it", func(t *testing.T) {
		app, out, path, err := logSectionApp(t, "app:\n  name: demo\n")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		startServing(t, app)
		writeYAML(t, path, "app:\n  name: demo\nlog:\n  level: debug\n")
		result, err := app.Reload(t.Context())
		if err != nil || !result.Published {
			t.Fatalf("Reload = %+v, %v", result, err)
		}
		if slices.Contains(result.RestartRequired, "log.level") || !slices.Contains(result.Replaced, "log") {
			t.Errorf("reload result = %+v, want log replaced and no restart", result)
		}
		if got := logAllLevels(app.Logger(), out); !slices.Equal(got, []string{"DEBUG", "INFO", "WARN", "ERROR"}) {
			t.Errorf("levels after the reload = %v, want debug", got)
		}
	})
}
