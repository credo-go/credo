package credo_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/credo-go/credo"
)

// markWrap returns a wrap whose handler adds wrapped=true to every record it
// passes on, and the messages it saw.
func markWrap() (func(slog.Handler) slog.Handler, func() []string) {
	var mu sync.Mutex
	var seen []string
	wrap := func(next slog.Handler) slog.Handler {
		return &markHandler{next: next, mu: &mu, seen: &seen}
	}
	return wrap, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

type markHandler struct {
	next slog.Handler
	mu   *sync.Mutex
	seen *[]string
}

func (h *markHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *markHandler) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	*h.seen = append(*h.seen, r.Message)
	h.mu.Unlock()
	r.AddAttrs(slog.Bool("wrapped", true))
	return h.next.Handle(ctx, r)
}

func (h *markHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &markHandler{next: h.next.WithAttrs(a), mu: h.mu, seen: h.seen}
}

func (h *markHandler) WithGroup(n string) slog.Handler {
	return &markHandler{next: h.next.WithGroup(n), mu: h.mu, seen: h.seen}
}

type wrapService struct{ log *slog.Logger }

func newWrapService(log *slog.Logger) *wrapService { return &wrapService{log: log} }

// TestUseLogHandler_WrapsEveryLogger: with WithLogger, the wrap sees the
// records of the App's logger, of a logger derived from it before the wrap
// was installed and of a derived logger a constructor received, and writes
// them through the given logger's handler.
func TestUseLogHandler_WrapsEveryLogger(t *testing.T) {
	var own bytes.Buffer
	app := mustNew(t, credo.WithLogger(slog.New(slog.NewTextHandler(&own, nil))))
	before := app.Logger().With("k", "v")
	app.ProvideValue(app.Logger().With("component", "wrap"))
	app.Provide(newWrapService)

	wrap, seen := markWrap()
	app.UseLogHandler(wrap)

	app.Logger().Info("app record")
	before.Info("derived record")
	app.MustResolve[*wrapService]().log.Info("component record")

	want := []string{"app record", "derived record", "component record"}
	if got := seen(); !slices.Equal(got, want) {
		t.Fatalf("wrap saw %q, want %q", got, want)
	}
	for _, line := range strings.Split(strings.TrimSpace(own.String()), "\n") {
		if !strings.Contains(line, "wrapped=true") {
			t.Fatalf("a record did not go through the wrap: %s", line)
		}
	}
	if !strings.Contains(own.String(), "k=v") || !strings.Contains(own.String(), "component=wrap") {
		t.Fatalf("derived attributes lost:\n%s", own.String())
	}
}

// TestUseLogHandler_FollowsTheLogSection: the wrap sits over the live "log"
// section's handler, and a reload's new level and format reach the records
// it passes on.
func TestUseLogHandler_FollowsTheLogSection(t *testing.T) {
	app, out, path, err := logSectionApp(t, "log:\n  level: warn\n  format: text\n")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	derived := app.Logger().With("component", "orders")
	wrap, seen := markWrap()
	app.UseLogHandler(wrap)
	startServing(t, app)

	if got := logAllLevels(derived, out); !slices.Equal(got, []string{"WARN", "ERROR"}) {
		t.Fatalf("levels before the reload = %v", got)
	}
	if !strings.Contains(out.String(), "wrapped=true") {
		t.Fatalf("records did not go through the wrap:\n%s", out.String())
	}

	writeYAML(t, path, "log:\n  level: debug\n  format: json\n")
	if _, err := app.Reload(t.Context()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	mark := len(out.String())
	if got := logAllLevels(derived, out); !slices.Equal(got, []string{"DEBUG", "INFO", "WARN", "ERROR"}) {
		t.Fatalf("levels after the reload = %v", got)
	}
	after := out.String()[mark:]
	if !isJSONLines(after) || !strings.Contains(after, `"wrapped":true`) || !strings.Contains(after, `"component":"orders"`) {
		t.Fatalf("records after the reload are not wrapped JSON:\n%s", after)
	}
	if n := len(seen()); n == 0 {
		t.Fatal("the wrap saw no record")
	}
}

func TestUseLogHandler_Misuse(t *testing.T) {
	identity := func(h slog.Handler) slog.Handler { return h }
	expectPanicContaining(t, "credo: App.UseLogHandler: nil wrap", func() {
		mustNew(t).UseLogHandler(nil)
	})
	expectPanicContaining(t, "credo: App.UseLogHandler: the wrap returned a nil handler", func() {
		mustNew(t).UseLogHandler(func(slog.Handler) slog.Handler { return nil })
	})
	expectPanicContaining(t, "credo: App.UseLogHandler called twice; install one wrap", func() {
		app := mustNew(t)
		app.UseLogHandler(identity)
		app.UseLogHandler(identity)
	})
	app := mustNew(t)
	app.GET("/x", func(*credo.Context) error { return nil })
	app.ServeHTTP(newNoopResponseWriter(), httptest.NewRequest(http.MethodGet, "/x", nil))
	expectPanicContaining(t, "credo: App.UseLogHandler called after app was compiled or shut down", func() {
		app.UseLogHandler(identity)
	})
}
