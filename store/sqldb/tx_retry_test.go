package sqldb_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
)

// fastRetry keeps the waits between runs short.
func fastRetry(attempts int) sqldb.RetryConfig {
	return sqldb.RetryConfig{Attempts: attempts, MinDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond}
}

// countUsers counts the committed rows of the users table.
func countUsers(t *testing.T, db *sqldb.DB) int {
	t.Helper()
	n, err := db.Select((*User)(nil)).Count(t.Context())
	if err != nil {
		t.Fatalf("count users: %v", err)
	}
	return n
}

// insertUser writes one row through the transaction in ctx.
func insertUser(ctx context.Context, db *sqldb.DB, name string) error {
	_, err := db.Insert(&User{Name: name, Email: name + "@example.com"}).Exec(ctx)
	return err
}

// TestInTxRetry_RetriesTheRetryableKinds: a run that fails with a deadlock or
// a serialization failure is rolled back and run again; the run that succeeds
// commits.
func TestInTxRetry_RetriesTheRetryableKinds(t *testing.T) {
	for name, kind := range map[string]error{"deadlock": store.ErrDeadlock, "serialization": store.ErrSerialization} {
		t.Run(name, func(t *testing.T) {
			db := openTestDB(t)
			createUsersTable(t, db)

			runs := 0
			err := db.InTxRetry(t.Context(), fastRetry(3), func(ctx context.Context) error {
				runs++
				if err := insertUser(ctx, db, fmt.Sprintf("run-%d", runs)); err != nil {
					return err
				}
				if runs == 1 {
					return fmt.Errorf("transfer: %w", kind)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("InTxRetry() = %v, want nil", err)
			}
			if runs != 2 {
				t.Errorf("runs = %d, want 2", runs)
			}
			if got := countUsers(t, db); got != 1 {
				t.Errorf("committed rows = %d, want 1 (the failed run rolled back)", got)
			}
		})
	}
}

// TestInTxRetry_ExhaustedReturnsTheLastError: once Attempts runs failed, the
// last run's error is returned.
func TestInTxRetry_ExhaustedReturnsTheLastError(t *testing.T) {
	db := openTestDB(t)
	runs := 0
	err := db.InTxRetry(t.Context(), fastRetry(2), func(context.Context) error {
		runs++
		return fmt.Errorf("run %d: %w", runs, store.ErrDeadlock)
	})
	if !errors.Is(err, store.ErrDeadlock) || err.Error() != "run 2: store: deadlock" {
		t.Errorf("InTxRetry() = %v, want the second run's deadlock", err)
	}
	if runs != 2 {
		t.Errorf("runs = %d, want 2", runs)
	}
}

// TestInTxRetry_OtherErrorsRunOnce: an error of another kind — a timeout, an
// application error — is returned after one run.
func TestInTxRetry_OtherErrorsRunOnce(t *testing.T) {
	for name, cause := range map[string]error{"timeout": store.ErrTimeout, "application": errors.New("insufficient funds")} {
		t.Run(name, func(t *testing.T) {
			db := openTestDB(t)
			runs := 0
			err := db.InTxRetry(t.Context(), fastRetry(3), func(context.Context) error {
				runs++
				return cause
			})
			if !errors.Is(err, cause) || runs != 1 {
				t.Errorf("InTxRetry() = %v after %d runs, want %v after 1", err, runs, cause)
			}
		})
	}
}

// TestInTxRetry_StopsAtCancellation: a context cancelled before the next run
// ends the retry without waiting, and the error carries both the cancellation
// and the run's error.
func TestInTxRetry_StopsAtCancellation(t *testing.T) {
	db := openTestDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := sqldb.RetryConfig{Attempts: 3, MinDelay: 30 * time.Second, MaxDelay: 30 * time.Second}

	runs := 0
	start := time.Now()
	err := db.InTxRetry(ctx, cfg, func(context.Context) error {
		runs++
		cancel()
		return store.ErrDeadlock
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, store.ErrDeadlock) {
		t.Errorf("InTxRetry() = %v, want the cancellation and the deadlock", err)
	}
	if runs != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("runs = %d after %v, want 1 without waiting", runs, time.Since(start))
	}
}

// TestInTxRetry_NestedRunsOnce: inside a transaction InTxRetry runs once, as a
// savepoint, and returns its error; the outermost call is the one that runs
// the whole transaction again.
func TestInTxRetry_NestedRunsOnce(t *testing.T) {
	db := openTestDB(t)
	createUsersTable(t, db)

	outer, inner := 0, 0
	err := db.InTxRetry(t.Context(), fastRetry(3), func(ctx context.Context) error {
		outer++
		if err := insertUser(ctx, db, fmt.Sprintf("outer-%d", outer)); err != nil {
			return err
		}
		return db.InTxRetry(ctx, fastRetry(3), func(ctx context.Context) error {
			inner++
			if inner == 1 {
				return store.ErrDeadlock
			}
			return insertUser(ctx, db, "inner")
		})
	})
	if err != nil {
		t.Fatalf("InTxRetry() = %v, want nil", err)
	}
	if outer != 2 || inner != 2 {
		t.Errorf("outer runs = %d, inner runs = %d; want 2 and 2 (the outermost call retries)", outer, inner)
	}
	if got := countUsers(t, db); got != 2 {
		t.Errorf("committed rows = %d, want 2 (outer-2 and inner)", got)
	}
}

// TestInTxRetry_NilCallback: a nil callback is refused before a transaction
// starts.
func TestInTxRetry_NilCallback(t *testing.T) {
	db := openTestDB(t)
	if err := db.InTxRetry(t.Context(), sqldb.RetryConfig{}, nil); !errors.Is(err, sqldb.ErrNilTxCallback) {
		t.Errorf("InTxRetry(nil) = %v, want ErrNilTxCallback", err)
	}
}
