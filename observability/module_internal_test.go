package observability

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/testutil"
)

func TestUnconfigured_AllocatesNothingMore(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector empties sync.Pool at random")
	}
	allocs := func(mods ...credo.Module) float64 {
		app := testutil.NewApp(t, testutil.WithModules(mods...))
		app.GET("/hello", func(c *credo.Context) error { return c.Response().Text(http.StatusOK, "hello") })
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hello", nil)
		app.ServeHTTP(httptest.NewRecorder(), r)
		return testing.AllocsPerRun(200, func() { app.ServeHTTP(httptest.NewRecorder(), r) })
	}
	without, with := allocs(), allocs(New())
	if with > without {
		t.Errorf("allocations per request: %v with the module, %v without", with, without)
	}
}
