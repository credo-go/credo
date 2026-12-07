package sqldb_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
)

// openLoggedTestDB is openTestDB with a JSON logger whose output it returns.
func openLoggedTestDB(t *testing.T) (*sqldb.DB, *bytes.Buffer) {
	t.Helper()
	buf := new(bytes.Buffer)
	maxIdle := 4
	db, err := sqldb.Open(&sqldb.Config{
		Driver:  "sqlite",
		DSN:     fmt.Sprintf("file:credo-test-%d?mode=memory&cache=shared", sqliteMemorySequence.Add(1)),
		MaxOpen: 4,
		MaxIdle: &maxIdle,
	}, sqldb.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	t.Cleanup(func() { db.Shutdown(context.Background()) })
	return db, buf
}

// TestAfterCommit_RunsAfterTheCommit: work registered inside a transaction
// runs after the outermost commit, in registration order, where the committed
// rows are visible, and not before.
func TestAfterCommit_RunsAfterTheCommit(t *testing.T) {
	db := openTestDB(t)
	createUsersTable(t, db)

	var ran []string
	err := db.InTx(t.Context(), func(ctx context.Context) error {
		if err := insertUser(ctx, db, "ada"); err != nil {
			return err
		}
		for _, name := range []string{"first", "second"} {
			if err := db.AfterCommit(ctx, func(context.Context) error {
				// A query outside the transaction sees the committed row.
				ran = append(ran, fmt.Sprintf("%s:%d", name, countUsers(t, db)))
				return nil
			}); err != nil {
				return err
			}
		}
		return db.InTx(ctx, func(ctx context.Context) error {
			return db.AfterCommit(ctx, func(context.Context) error {
				ran = append(ran, "released savepoint")
				return nil
			})
		})
	})
	if err != nil {
		t.Fatalf("InTx() = %v", err)
	}
	if want := "first:1 second:1 released savepoint"; strings.Join(ran, " ") != want {
		t.Errorf("ran = %q, want %q", ran, want)
	}
}

// TestAfterCommit_DroppedOnRollback: a transaction that rolls back — on an
// error, a panic, or a savepoint rolled back while the transaction commits —
// drops the work registered inside it.
func TestAfterCommit_DroppedOnRollback(t *testing.T) {
	t.Run("the transaction", func(t *testing.T) {
		db := openTestDB(t)
		ran := false
		err := db.InTx(t.Context(), func(ctx context.Context) error {
			_ = db.AfterCommit(ctx, func(context.Context) error { ran = true; return nil })
			return errors.New("declined")
		})
		if err == nil || ran {
			t.Errorf("InTx() = %v, work ran = %v; want the error and no work", err, ran)
		}
	})
	t.Run("a panic", func(t *testing.T) {
		db := openTestDB(t)
		ran := false
		func() {
			defer func() { _ = recover() }()
			_ = db.InTx(t.Context(), func(ctx context.Context) error {
				_ = db.AfterCommit(ctx, func(context.Context) error { ran = true; return nil })
				panic("boom")
			})
		}()
		if ran {
			t.Error("work registered before a panic ran")
		}
	})
	t.Run("a savepoint", func(t *testing.T) {
		db := openTestDB(t)
		var ran []string
		err := db.InTx(t.Context(), func(ctx context.Context) error {
			_ = db.AfterCommit(ctx, func(context.Context) error { ran = append(ran, "outer"); return nil })
			nestedErr := db.InTx(ctx, func(ctx context.Context) error {
				_ = db.AfterCommit(ctx, func(context.Context) error { ran = append(ran, "rolled back"); return nil })
				return errors.New("declined")
			})
			if nestedErr == nil {
				t.Error("nested InTx = nil, want its error")
			}
			return nil
		})
		if err != nil || strings.Join(ran, " ") != "outer" {
			t.Errorf("InTx() = %v, ran = %q; want nil and only the outer work", err, ran)
		}
	})
}

// TestAfterCommit_EachRetriedRunRegistersAnew: InTxRetry drops the work of a
// run that failed and runs the work of the run that committed, once.
func TestAfterCommit_EachRetriedRunRegistersAnew(t *testing.T) {
	db := openTestDB(t)
	runs, ran := 0, 0
	err := db.InTxRetry(t.Context(), fastRetry(3), func(ctx context.Context) error {
		runs++
		_ = db.AfterCommit(ctx, func(context.Context) error { ran++; return nil })
		if runs == 1 {
			return store.ErrDeadlock
		}
		return nil
	})
	if err != nil || runs != 2 || ran != 1 {
		t.Errorf("InTxRetry() = %v after %d runs, work ran %d times; want nil, 2, 1", err, runs, ran)
	}
}

// TestAfterCommit_OutsideATransactionRunsAtOnce: without a transaction the
// work runs at once and its error is returned.
func TestAfterCommit_OutsideATransactionRunsAtOnce(t *testing.T) {
	db := openTestDB(t)
	declined := errors.New("declined")
	if err := db.AfterCommit(t.Context(), func(context.Context) error { return declined }); !errors.Is(err, declined) {
		t.Errorf("AfterCommit() = %v, want the work's error", err)
	}
}

// TestAfterCommit_FailuresAreLoggedNotReturned: a deferred work that fails or
// panics is logged at Error with module=sqldb, the next one still runs, and
// InTx reports the commit's success.
func TestAfterCommit_FailuresAreLoggedNotReturned(t *testing.T) {
	db, buf := openLoggedTestDB(t)
	last := false
	err := db.InTx(t.Context(), func(ctx context.Context) error {
		_ = db.AfterCommit(ctx, func(context.Context) error { return errors.New("mail server down") })
		_ = db.AfterCommit(ctx, func(context.Context) error { panic("cache gone") })
		_ = db.AfterCommit(ctx, func(context.Context) error { last = true; return nil })
		return nil
	})
	if err != nil {
		t.Fatalf("InTx() = %v, want nil: the transaction committed", err)
	}
	if !last {
		t.Error("the work after a failed one did not run")
	}
	out := buf.String()
	for _, want := range []string{`"level":"ERROR"`, `"module":"sqldb"`, "mail server down", "cache gone", "outbox"} {
		if !strings.Contains(out, want) {
			t.Errorf("log = %s\n  missing %q", out, want)
		}
	}
	if n := strings.Count(out, `"level":"ERROR"`); n != 2 {
		t.Errorf("%d Error records, want 2", n)
	}
}

// TestAfterCommit_AfterTheTransactionEnded: a context kept past its
// transaction cannot register work that would never run.
func TestAfterCommit_AfterTheTransactionEnded(t *testing.T) {
	db := openTestDB(t)
	var kept context.Context
	if err := db.InTx(t.Context(), func(ctx context.Context) error { kept = ctx; return nil }); err != nil {
		t.Fatal(err)
	}
	err := db.AfterCommit(kept, func(context.Context) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "ended") {
		t.Errorf("AfterCommit(kept context) = %v, want an error saying the transaction ended", err)
	}
}

// TestAfterCommit_NilWork: a nil function is refused.
func TestAfterCommit_NilWork(t *testing.T) {
	db := openTestDB(t)
	if err := db.AfterCommit(t.Context(), nil); err == nil {
		t.Error("AfterCommit(nil) = nil, want an error")
	}
}
