package credo_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
)

var validatedLiveSection = config.NewSection[validatedLimits]("limits")

// countedLive is validatedLiveSection.Live, counting its calls.
func countedLive(calls *atomic.Int32) func(credo.RawConfig) (*config.Live[validatedLimits], error) {
	return func(src credo.RawConfig) (*config.Live[validatedLimits], error) {
		calls.Add(1)
		return validatedLiveSection.Live(src)
	}
}

// A live section bound in the container and resolved by nothing before the
// start is built by the start walk, so a reload decodes and validates it: a
// valid change is applied, an invalid one aborts the reload and keeps the
// value.
func TestLiveBinding_BuiltAtStart(t *testing.T) {
	f := newReloadFixture(t, "limits:\n  rps: 10\n", credo.WithoutReloadSignals())
	f.app.Provide(validatedLiveSection.Live)
	f.start(t)

	f.rewrite(t, "limits:\n  rps: 20\n")
	res, err := f.app.Reload(t.Context())
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if !slices.Equal(res.Replaced, []string{"limits"}) || len(res.RestartRequired) != 0 {
		t.Errorf("result = %+v, want limits replaced and no restart keys", res)
	}

	f.rewrite(t, "limits:\n  rps: 0\n")
	res, err = f.app.Reload(t.Context())
	if err == nil || !strings.Contains(err.Error(), `live section "limits"`) ||
		!strings.Contains(err.Error(), "rps must be positive") {
		t.Fatalf("Reload = %v, want the live section's validation error", err)
	}
	if res.Published {
		t.Errorf("result = %+v, want nothing published", res)
	}
	live, err := f.app.Resolve[*config.Live[validatedLimits]]()
	if err != nil {
		t.Fatalf("Resolve after the aborted reload: %v", err)
	}
	if got := live.Load().RPS; got != 20 {
		t.Errorf("RPS = %d, want 20, the value before the aborted reload", got)
	}
}

// An invalid live section bound in the container fails the start, naming
// the section's failure, where it failed its first Resolve.
func TestLiveBinding_InvalidSectionFailsTheStart(t *testing.T) {
	f := newReloadFixture(t, "limits:\n  rps: 0\n")
	f.app.Provide(validatedLiveSection.Live)
	err := f.app.Start(t.Context())
	if err == nil || !strings.Contains(err.Error(), "rps must be positive") {
		t.Fatalf("Start = %v, want the section's validation error", err)
	}
	if !strings.Contains(err.Error(), "*config.Live[github.com/credo-go/credo_test.validatedLimits]") {
		t.Errorf("Start = %v, want the binding named", err)
	}
}

// liveLimitsSource is an interface over a live handle, for an Alias that an
// override replaces.
type liveLimitsSource interface{ Load() validatedLimits }

// The start walk builds only what stays bound: an overridden binding's
// replaced constructor and a binding Finalize drops are never called, and a
// handle bound as a value is not built again.
func TestLiveBinding_StartBuildsWhatStaysBound(t *testing.T) {
	t.Run("an overridden binding", func(t *testing.T) {
		f := newReloadFixture(t, "limits:\n  rps: 10\n")
		var calls atomic.Int32
		f.app.Provide(countedLive(&calls))
		f.app.ProvideValue(config.Fixed(validatedLimits{RPS: 5}), credo.Override())
		if err := f.app.Start(t.Context()); err != nil {
			t.Fatalf("Start = %v", err)
		}
		t.Cleanup(func() { _ = f.app.Shutdown(t.Context()) })
		if n := calls.Load(); n != 0 {
			t.Errorf("the replaced constructor was called %d times, want 0", n)
		}
	})

	t.Run("a binding Finalize drops", func(t *testing.T) {
		f := newReloadFixture(t, "limits:\n  rps: 10\n")
		var calls atomic.Int32
		f.app.Provide(countedLive(&calls))
		f.app.Alias[liveLimitsSource, *config.Live[validatedLimits]]()
		f.app.ProvideValue[liveLimitsSource](config.Fixed(validatedLimits{RPS: 5}), credo.Override())
		if err := f.app.Start(t.Context()); err != nil {
			t.Fatalf("Start = %v", err)
		}
		t.Cleanup(func() { _ = f.app.Shutdown(t.Context()) })
		if n := calls.Load(); n != 0 {
			t.Errorf("the dropped binding's constructor was called %d times, want 0", n)
		}
	})
}

// A live binding is no start work: an App whose only such unit is a live
// binding serves through ServeHTTP without App.Start.
func TestLiveBinding_ServesWithoutStart(t *testing.T) {
	f := newReloadFixture(t, "limits:\n  rps: 10\n")
	f.app.Provide(validatedLiveSection.Live)
	f.app.GET("/", func(c *credo.Context) error { return c.Response().NoContent(http.StatusNoContent) })
	rec := httptest.NewRecorder()
	f.app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
}
