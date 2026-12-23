package observability

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/credo-go/credo/cache"
)

// PoolMetrics reports a database's connection pool. It is a component: its
// Shutdown ends the reports, before the database it reads is closed.
type PoolMetrics struct{ registration }

// NewPoolMetrics reports the pool stats describes under name, at each
// collection. Hand a constructor that calls it to [credo.App.Manage]:
//
//	app.Manage(func(mp metric.MeterProvider, db *sqldb.DB) (*observability.PoolMetrics, error) {
//		return observability.NewPoolMetrics(mp, "orders", db.Stats)
//	})
//
// name tells the pools of an application apart. A second pool's component
// needs a [credo.ComponentName].
//
// The connections and their limit have OpenTelemetry's names, which are not
// stable yet and may change with a release of this module.
func NewPoolMetrics(mp metric.MeterProvider, name string, stats func() sql.DBStats) (*PoolMetrics, error) {
	if err := checkStats("NewPoolMetrics", mp, name, stats == nil); err != nil {
		return nil, err
	}
	meter := mp.Meter(scopeName)
	count, err1 := meter.Int64ObservableUpDownCounter("db.client.connection.count", metric.WithUnit("{connection}"),
		metric.WithDescription("Connections that are in the state the attribute names."))
	limit, err2 := meter.Int64ObservableUpDownCounter("db.client.connection.limit", metric.WithUnit("{connection}"),
		metric.WithDescription("The most connections the pool may open. Absent for a pool without a limit."))
	waits, err3 := meter.Int64ObservableCounter("credo.db.pool.waits", metric.WithUnit("{wait}"),
		metric.WithDescription("Times a caller waited for a connection."))
	waitTime, err4 := meter.Float64ObservableCounter("credo.db.pool.wait_time", metric.WithUnit("s"),
		metric.WithDescription("Time callers spent waiting for a connection."))
	closed, err5 := meter.Int64ObservableCounter("credo.db.pool.closed", metric.WithUnit("{connection}"),
		metric.WithDescription("Connections the pool closed because of the limit the attribute names."))
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return nil, fmt.Errorf("observability: NewPoolMetrics: %w", err)
	}

	pool := attribute.String("db.client.connection.pool.name", name)
	with := func(attrs ...attribute.KeyValue) metric.ObserveOption {
		return metric.WithAttributeSet(attribute.NewSet(append(attrs, pool)...))
	}
	all := with()
	idle := with(attribute.String("db.client.connection.state", "idle"))
	used := with(attribute.String("db.client.connection.state", "used"))
	const reason = "credo.db.pool.close_reason"
	maxIdle := with(attribute.String(reason, "max_idle"))
	idleTime := with(attribute.String(reason, "max_idle_time"))
	lifetime := with(attribute.String(reason, "max_lifetime"))
	reg, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := stats()
		o.ObserveInt64(count, int64(s.Idle), idle)
		o.ObserveInt64(count, int64(s.InUse), used)
		if s.MaxOpenConnections > 0 {
			o.ObserveInt64(limit, int64(s.MaxOpenConnections), all)
		}
		o.ObserveInt64(waits, s.WaitCount, all)
		o.ObserveFloat64(waitTime, s.WaitDuration.Seconds(), all)
		o.ObserveInt64(closed, s.MaxIdleClosed, maxIdle)
		o.ObserveInt64(closed, s.MaxIdleTimeClosed, idleTime)
		o.ObserveInt64(closed, s.MaxLifetimeClosed, lifetime)
		return nil
	}, count, limit, waits, waitTime, closed)
	if err != nil {
		return nil, fmt.Errorf("observability: NewPoolMetrics: %w", err)
	}
	return &PoolMetrics{registration{reg}}, nil
}

// CacheMetrics reports a cache's counters. It is a component: its Shutdown
// ends the reports.
type CacheMetrics struct{ registration }

// NewCacheMetrics reports the counters stats returns under name, at each
// collection. Hand a constructor that calls it to [credo.App.Manage], as for
// [NewPoolMetrics], with the cache's Stats method. A second cache's component
// needs a [credo.ComponentName].
func NewCacheMetrics(mp metric.MeterProvider, name string, stats func() cache.Stats) (*CacheMetrics, error) {
	if err := checkStats("NewCacheMetrics", mp, name, stats == nil); err != nil {
		return nil, err
	}
	meter := mp.Meter(scopeName)
	reads, err1 := meter.Int64ObservableCounter("credo.cache.reads", metric.WithUnit("{read}"),
		metric.WithDescription("Reads of the cache by result."))
	loads, err2 := meter.Int64ObservableCounter("credo.cache.loads", metric.WithUnit("{load}"),
		metric.WithDescription("Loads that ran, the failed ones included."))
	failures, err3 := meter.Int64ObservableCounter("credo.cache.failures", metric.WithUnit("{failure}"),
		metric.WithDescription("Failures by what failed: a load, the store or the codec."))
	skipped, err4 := meter.Int64ObservableCounter("credo.cache.skipped", metric.WithUnit("{call}"),
		metric.WithDescription("Calls that left the cache out because they ran in a transaction."))
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, fmt.Errorf("observability: NewCacheMetrics: %w", err)
	}

	cacheName := attribute.String("credo.cache.name", name)
	with := func(attrs ...attribute.KeyValue) metric.ObserveOption {
		return metric.WithAttributeSet(attribute.NewSet(append(attrs, cacheName)...))
	}
	all := with()
	hit := with(attribute.String("credo.cache.result", "hit"))
	miss := with(attribute.String("credo.cache.result", "miss"))
	const failed = "credo.cache.failed"
	loadFailed := with(attribute.String(failed, "load"))
	storeFailed := with(attribute.String(failed, "store"))
	codecFailed := with(attribute.String(failed, "codec"))
	reg, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := stats()
		o.ObserveInt64(reads, int64(s.Hits), hit)
		o.ObserveInt64(reads, int64(s.Misses), miss)
		o.ObserveInt64(loads, int64(s.Loads), all)
		o.ObserveInt64(failures, int64(s.LoadErrors), loadFailed)
		o.ObserveInt64(failures, int64(s.StoreErrors), storeFailed)
		o.ObserveInt64(failures, int64(s.CodecErrors), codecFailed)
		o.ObserveInt64(skipped, int64(s.Skipped), all)
		return nil
	}, reads, loads, failures, skipped)
	if err != nil {
		return nil, fmt.Errorf("observability: NewCacheMetrics: %w", err)
	}
	return &CacheMetrics{registration{reg}}, nil
}

// registration is a callback that Shutdown unregisters.
type registration struct{ reg metric.Registration }

// Shutdown ends the reports. It implements [credo.Component].
func (r registration) Shutdown(context.Context) error { return r.reg.Unregister() }

func checkStats(call string, mp metric.MeterProvider, name string, noStats bool) error {
	switch {
	case mp == nil:
		return fmt.Errorf("observability: %s: nil metric.MeterProvider", call)
	case name == "":
		return fmt.Errorf("observability: %s: the name is empty", call)
	case noStats:
		return fmt.Errorf("observability: %s: nil stats function", call)
	}
	return nil
}
