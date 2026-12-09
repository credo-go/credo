package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/credo-go/credo/store"
)

// RetryConfig configures [DB.InTxRetry]. A zero field selects its default, so
// the zero value is three runs with waits between 10ms and 20ms, then between
// 20ms and 40ms.
type RetryConfig struct {
	// Attempts is the number of runs, the first included. Default 3.
	Attempts int

	// MinDelay is the ceiling of the wait before the first retry; the ceiling
	// doubles for each later one. Default 20ms.
	MinDelay time.Duration

	// MaxDelay caps the ceiling. Default 1s.
	MaxDelay time.Duration

	// TxOptions configures each run's transaction, as [DB.InTxWith]'s do. A
	// serialization failure is most often the answer to the isolation level
	// set here. Nil is the driver's default.
	TxOptions *sql.TxOptions
}

// The values the zero fields of a [RetryConfig] select.
const (
	defaultRetryAttempts = 3
	defaultRetryMinDelay = 20 * time.Millisecond
	defaultRetryMaxDelay = time.Second
)

func (cfg RetryConfig) withDefaults() RetryConfig {
	if cfg.Attempts <= 0 {
		cfg.Attempts = defaultRetryAttempts
	}
	if cfg.MinDelay <= 0 {
		cfg.MinDelay = defaultRetryMinDelay
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = defaultRetryMaxDelay
	}
	return cfg
}

// InTxRetry runs fn in a transaction as [DB.InTxWith] does, with
// cfg.TxOptions, and runs it again in a new transaction when it fails with
// [store.ErrDeadlock] or [store.ErrSerialization] — the two kinds whose
// transaction the database rolled back and that may succeed when run again —
// up to cfg.Attempts runs. Between two runs it waits a random duration
// between half the ceiling and the ceiling, which starts at cfg.MinDelay and
// doubles up to cfg.MaxDelay, so that the transactions that collided do not
// collide again. Every other error, the last run's error, and a panic are
// returned (or re-raised) as InTx returns them. A context that ends stops the
// retry at once; the error then carries the cancellation and the last run's
// error.
//
// The kinds are read with errors.Is: an error returned by this DB's query
// proxies and raw helpers is classified already, while one from a query run
// through [DB.Conn] or [DB.Client] is the driver's error, which sqldb does
// not map, so InTxRetry returns it without running fn again.
// [store.ErrTimeout] is not retried, since a statement timeout repeats.
//
// Called inside a transaction of this DB, InTxRetry runs fn once, as a
// savepoint, and returns its error to the outermost call, which is the one
// that can retry: a deadlock rolls back the whole transaction on MySQL, and a
// savepoint cannot be run again on its own. fn is run again from the start,
// so what it does outside the transaction — a message sent, a cache cleared —
// is done again; such work belongs in [DB.AfterCommit].
func (db *DB) InTxRetry(ctx context.Context, cfg RetryConfig, fn func(ctx context.Context) error) error {
	if db == nil {
		return fmt.Errorf("sqldb: db must not be nil")
	}
	if fn == nil {
		return ErrNilTxCallback
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg = cfg.withDefaults()
	if _, nested := db.txScope.GetTx(ctx); nested {
		return runInTx(ctx, db, cfg.TxOptions, fn)
	}
	for attempt := 1; ; attempt++ {
		err := runInTx(ctx, db, cfg.TxOptions, fn)
		if err == nil || attempt >= cfg.Attempts || !retryableTxError(err) {
			return err
		}
		if waitErr := waitRetry(ctx, retryDelay(cfg, attempt)); waitErr != nil {
			return fmt.Errorf("sqldb: transaction not run again: %w: %w", waitErr, err)
		}
	}
}

// retryableTxError reports whether err is a kind InTxRetry runs again.
func retryableTxError(err error) bool {
	return errors.Is(err, store.ErrDeadlock) || errors.Is(err, store.ErrSerialization)
}

// retryDelay returns the wait after the given failed run (1-based): a random
// duration in [ceiling/2, ceiling], with ceiling = min(MaxDelay,
// MinDelay·2^(attempt-1)).
func retryDelay(cfg RetryConfig, attempt int) time.Duration {
	ceiling := min(cfg.MinDelay, cfg.MaxDelay)
	for i := 1; i < attempt && ceiling < cfg.MaxDelay; i++ {
		ceiling = min(ceiling*2, cfg.MaxDelay)
	}
	half := ceiling / 2
	return half + rand.N(ceiling-half+1) //nolint:gosec // Retry jitter is not security-sensitive randomness.
}

// waitRetry waits for delay, returning the context's error when it ends
// first.
func waitRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
