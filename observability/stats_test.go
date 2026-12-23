package observability_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/testutil"
)

func TestPoolMetrics(t *testing.T) {
	limit := 10
	build := func(mp metric.MeterProvider) (*observability.PoolMetrics, error) {
		return observability.NewPoolMetrics(mp, "orders", func() sql.DBStats {
			return sql.DBStats{MaxOpenConnections: limit, OpenConnections: 5, InUse: 3, Idle: 2, WaitCount: 7,
				WaitDuration: 1500 * time.Millisecond, MaxIdleClosed: 1, MaxIdleTimeClosed: 2, MaxLifetimeClosed: 3}
		})
	}
	app := testutil.NewApp(t, testutil.WithModules(measured()))
	app.Manage(build)
	app.Manage(func(mp metric.MeterProvider) (*observability.PoolMetrics, error) {
		return observability.NewPoolMetrics(mp, "reports", func() sql.DBStats { return sql.DBStats{Idle: 1} })
	}, credo.ComponentName("reports pool"))
	testutil.Start(t, app)

	const pool = `db_client_connection_pool_name="orders"`
	body := scrape(t, app, "/metrics")
	wantSample(t, body, 3, "db_client_connection_count", pool, `db_client_connection_state="used"`)
	wantSample(t, body, 2, "db_client_connection_count", pool, `db_client_connection_state="idle"`)
	wantSample(t, body, 10, "db_client_connection_limit", pool)
	wantSample(t, body, 7, "credo_db_pool_waits_total", pool)
	wantSample(t, body, 1.5, "credo_db_pool_wait_time_seconds_total", pool)
	for reason, want := range map[string]float64{"max_idle": 1, "max_idle_time": 2, "max_lifetime": 3} {
		wantSample(t, body, want, "credo_db_pool_closed_total", pool, `credo_db_pool_close_reason="`+reason+`"`)
	}
	const reports = `db_client_connection_pool_name="reports"`
	wantSample(t, body, 1, "db_client_connection_count", reports, `db_client_connection_state="idle"`)
	if _, ok := sample(t, body, "db_client_connection_limit", reports); ok {
		t.Error("a pool without a limit reports one")
	}
}

func TestPoolMetrics_Shutdown(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithModules(measured()))
	reads := 0
	p, err := observability.NewPoolMetrics(app.MustResolve[metric.MeterProvider](), "orders", func() sql.DBStats {
		reads++
		return sql.DBStats{}
	})
	if err != nil {
		t.Fatal(err)
	}
	scrape(t, app, "/metrics")
	if err := p.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	scrape(t, app, "/metrics")
	if reads != 1 {
		t.Errorf("the pool was read %d times, want once before the shutdown", reads)
	}
}

func TestCacheMetrics(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithModules(measured()))
	stats := func() cache.Stats {
		return cache.Stats{Hits: 1, Misses: 2, Loads: 3, LoadErrors: 4, StoreErrors: 5, CodecErrors: 6, Skipped: 7}
	}
	app.Manage(func(mp metric.MeterProvider) (*observability.CacheMetrics, error) {
		return observability.NewCacheMetrics(mp, "prices", stats)
	})
	testutil.Start(t, app)
	const name = `credo_cache_name="prices"`
	body := scrape(t, app, "/metrics")
	wantSample(t, body, 1, "credo_cache_reads_total", name, `credo_cache_result="hit"`)
	wantSample(t, body, 2, "credo_cache_reads_total", name, `credo_cache_result="miss"`)
	wantSample(t, body, 3, "credo_cache_loads_total", name)
	wantSample(t, body, 4, "credo_cache_failures_total", name, `credo_cache_failed="load"`)
	wantSample(t, body, 5, "credo_cache_failures_total", name, `credo_cache_failed="store"`)
	wantSample(t, body, 6, "credo_cache_failures_total", name, `credo_cache_failed="codec"`)
	wantSample(t, body, 7, "credo_cache_skipped_total", name)
}

func TestStats_Refuse(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithModules(observability.New()))
	mp := app.MustResolve[metric.MeterProvider]() // the no-op one is accepted
	pool := func() sql.DBStats { return sql.DBStats{} }
	if p, err := observability.NewPoolMetrics(mp, "a", pool); err != nil || p.Shutdown(t.Context()) != nil {
		t.Errorf("with metrics off: %v", err)
	}
	_, noProvider := observability.NewPoolMetrics(nil, "a", pool)
	_, noName := observability.NewPoolMetrics(mp, "", pool)
	_, noStats := observability.NewPoolMetrics(mp, "a", nil)
	_, noCache := observability.NewCacheMetrics(mp, "a", nil)
	for want, err := range map[string]error{
		"NewPoolMetrics: nil metric.MeterProvider": noProvider,
		"NewPoolMetrics: the name is empty":        noName,
		"NewPoolMetrics: nil stats function":       noStats,
		"NewCacheMetrics: nil stats function":      noCache,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
}
