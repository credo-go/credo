package sqldb

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/credo-go/credo/store"

	_ "modernc.org/sqlite"
)

type turnRow struct {
	bun.BaseModel `bun:"table:turn_rows"`
	ID            int64  `bun:"id,pk,autoincrement"`
	Text          string `bun:"text"`
}

// turnHook is the function a turnHooked model's hooks call, carried in the
// context the query was given.
type turnHook func(ctx context.Context, kind string) error

type turnHookKey struct{}

func runTurnHook(ctx context.Context, kind string) error {
	if hook, ok := ctx.Value(turnHookKey{}).(turnHook); ok {
		return hook(ctx, kind)
	}
	return nil
}

// turnHooked is turnRow with Bun's query hooks.
type turnHooked struct {
	bun.BaseModel `bun:"table:turn_rows"`
	ID            int64  `bun:"id,pk,autoincrement"`
	Text          string `bun:"text"`
}

func (*turnHooked) BeforeSelect(ctx context.Context, _ *bun.SelectQuery) error {
	return runTurnHook(ctx, "BeforeSelect")
}

func (*turnHooked) AfterSelect(ctx context.Context, _ *bun.SelectQuery) error {
	return runTurnHook(ctx, "AfterSelect")
}

func (*turnHooked) BeforeInsert(ctx context.Context, _ *bun.InsertQuery) error {
	return runTurnHook(ctx, "BeforeInsert")
}

func (*turnHooked) AfterInsert(ctx context.Context, _ *bun.InsertQuery) error {
	return runTurnHook(ctx, "AfterInsert")
}

func (*turnHooked) BeforeUpdate(ctx context.Context, _ *bun.UpdateQuery) error {
	return runTurnHook(ctx, "BeforeUpdate")
}

func (*turnHooked) AfterUpdate(ctx context.Context, _ *bun.UpdateQuery) error {
	return runTurnHook(ctx, "AfterUpdate")
}

func (*turnHooked) BeforeDelete(ctx context.Context, _ *bun.DeleteQuery) error {
	return runTurnHook(ctx, "BeforeDelete")
}

func (*turnHooked) AfterDelete(ctx context.Context, _ *bun.DeleteQuery) error {
	return runTurnHook(ctx, "AfterDelete")
}

func (*turnHooked) BeforeAppendModel(ctx context.Context, _ bun.Query) error {
	return runTurnHook(ctx, "BeforeAppendModel")
}

// openTurn opens a SQLite file database with the turn_rows table.
func openTurn(t *testing.T) *DB {
	t.Helper()
	path := filepath.ToSlash(filepath.Join(t.TempDir(), "turn.db"))
	db, err := Open(&Config{Driver: "sqlite", DSN: "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
	if _, err := db.Client().NewCreateTable().Model((*turnRow)(nil)).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

// beginTurn returns a test database over openTurn's.
func beginTurn(t *testing.T) *DB {
	t.Helper()
	db, rollback, err := beginPinned(openTurn(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rollback() })
	return db
}

// setTurnWaitLimit shortens the wait for one test.
func setTurnWaitLimit(t *testing.T, limit time.Duration) {
	t.Helper()
	old := turnWaitLimit
	turnWaitLimit = limit
	t.Cleanup(func() { turnWaitLimit = old })
}

// within fails the test when fn does not return: the turn deadlocked.
func within(t *testing.T, limit time.Duration, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("did not return within %s", limit)
		return nil
	}
}

func countTurnRows(ctx context.Context, db *DB) error {
	_, err := db.Select((*turnRow)(nil)).Count(ctx)
	return err
}

// TestTurn_WorkOutsideATransactionWaits: each call that does I/O, made with a
// context outside the open transaction, waits for the transaction to end. A
// read then sees nothing of the transaction that rolled back.
func TestTurn_WorkOutsideATransactionWaits(t *testing.T) {
	outside := context.Background()
	calls := map[string]func(db *DB) (int, error){
		"Select.Count": func(db *DB) (int, error) { return db.Select((*turnRow)(nil)).Count(outside) },
		"Select.Exists": func(db *DB) (int, error) {
			found, err := db.Select((*turnRow)(nil)).Exists(outside)
			if found {
				return 1, err
			}
			return 0, err
		},
		"Select.Scan": func(db *DB) (int, error) {
			var rows []turnRow
			err := db.Select(&rows).Scan(outside)
			return len(rows), err
		},
		"Select.One": func(db *DB) (int, error) {
			_, err := db.Select().One[turnRow](outside)
			if errors.Is(err, store.ErrNotFound) {
				return 0, nil
			}
			return 1, err
		},
		"Select.All": func(db *DB) (int, error) {
			rows, err := db.Select().All[turnRow](outside)
			return len(rows), err
		},
		"Insert.Exec": func(db *DB) (int, error) {
			_, err := db.Insert(&turnRow{Text: "outside"}).Exec(outside)
			return 0, err
		},
		"Update.Exec": func(db *DB) (int, error) {
			res, err := db.Update((*turnRow)(nil)).Set("text = 'x'").Where("1 = 1").Exec(outside)
			if err != nil {
				return 0, err
			}
			n, err := res.RowsAffected()
			return int(n), err
		},
		"Delete.Exec": func(db *DB) (int, error) {
			res, err := db.Delete((*turnRow)(nil)).Where("1 = 1").Exec(outside)
			if err != nil {
				return 0, err
			}
			n, err := res.RowsAffected()
			return int(n), err
		},
		"DB.Exec": func(db *DB) (int, error) {
			res, err := db.Exec(outside, "DELETE FROM turn_rows")
			if err != nil {
				return 0, err
			}
			n, err := res.RowsAffected()
			return int(n), err
		},
		"DB.QueryRow": func(db *DB) (int, error) {
			var n int
			err := db.QueryRow(outside, &n, "SELECT COUNT(*) FROM turn_rows")
			return n, err
		},
		"DB.Query": func(db *DB) (int, error) {
			var ids []int64
			err := db.Query(outside, &ids, "SELECT id FROM turn_rows")
			return len(ids), err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := beginTurn(t)
			type result struct {
				rows int
				err  error
			}
			got := make(chan result, 1)
			rollback := errors.New("roll back")
			err := db.InTx(t.Context(), func(ctx context.Context) error {
				if _, err := db.Insert(&turnRow{Text: "uncommitted"}).Exec(ctx); err != nil {
					return err
				}
				go func() {
					rows, err := call(db)
					got <- result{rows, err}
				}()
				select {
				case r := <-got:
					t.Errorf("ran beside the open transaction: %d rows, %v", r.rows, r.err)
					got <- r
				case <-time.After(100 * time.Millisecond):
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			if r := <-got; r.err != nil || r.rows != 0 {
				t.Errorf("after the rollback: %d rows, %v; want none", r.rows, r.err)
			}
		})
	}
}

func TestTurn_WaitEndsWithTheContext(t *testing.T) {
	db := beginTurn(t)
	calls := map[string]func(ctx context.Context) error{
		"a transaction": func(ctx context.Context) error {
			return db.InTx(ctx, func(context.Context) error { return nil })
		},
		"a query": func(ctx context.Context) error { return countTurnRows(ctx, db) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := db.InTx(t.Context(), func(context.Context) error {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
				defer cancel()
				return within(t, 3*time.Second, func() error { return call(ctx) })
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want the context's", err)
			}
		})
	}
}

// TestTurn_OuterContextInsideInTx: the context InTx was given, used inside its
// callback, waits for the transaction that waits for it, and fails with an
// error that names both calls. The database works again afterwards.
func TestTurn_OuterContextInsideInTx(t *testing.T) {
	setTurnWaitLimit(t, 50*time.Millisecond)
	db := beginTurn(t)
	outer := t.Context()
	err := db.InTx(outer, func(context.Context) error { return countTurnRows(outer, db) })
	if err == nil {
		t.Fatal("the query ran, want an error")
	}
	for _, want := range []string{"SelectQuery.Count at ", "held by InTx at ", "the context InTx gave its callback"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if n := strings.Count(err.Error(), "turn_test.go:"); n != 2 {
		t.Errorf("error %q names %d call sites of this file, want 2", err, n)
	}
	if err := countTurnRows(outer, db); err != nil {
		t.Errorf("after the failed wait: %v", err)
	}
}

// TestTurn_ModelHooks: a hook that queries, or opens a transaction, with the
// context Bun gave it does not wait for its own query.
func TestTurn_ModelHooks(t *testing.T) {
	operations := map[string]struct {
		run   func(ctx context.Context, db *DB) error
		hooks []string
	}{
		"insert": {func(ctx context.Context, db *DB) error {
			_, err := db.Insert(&turnHooked{Text: "x"}).Exec(ctx)
			return err
		}, []string{"BeforeInsert", "AfterInsert", "BeforeAppendModel"}},
		"update": {func(ctx context.Context, db *DB) error {
			_, err := db.Update(&turnHooked{ID: 1, Text: "y"}).WherePK().Exec(ctx)
			return err
		}, []string{"BeforeUpdate", "AfterUpdate", "BeforeAppendModel"}},
		"delete": {func(ctx context.Context, db *DB) error {
			_, err := db.Delete(&turnHooked{ID: 1}).WherePK().Exec(ctx)
			return err
		}, []string{"BeforeDelete", "AfterDelete", "BeforeAppendModel"}},
		"select": {func(ctx context.Context, db *DB) error {
			_, err := db.Select().All[turnHooked](ctx)
			return err
		}, []string{"BeforeSelect", "AfterSelect"}},
	}
	inHook := map[string]func(ctx context.Context, db *DB) error{
		"query": countTurnRows,
		"InTx": func(ctx context.Context, db *DB) error {
			return db.InTx(ctx, func(ctx context.Context) error { return countTurnRows(ctx, db) })
		},
	}
	for name, op := range operations {
		for _, hook := range op.hooks {
			for call, run := range inHook {
				t.Run(name+"/"+hook+"/"+call, func(t *testing.T) {
					t.Parallel()
					db := beginTurn(t)
					if _, err := db.Insert(&turnRow{Text: "seed"}).Exec(t.Context()); err != nil {
						t.Fatal(err)
					}
					ran := 0
					ctx := context.WithValue(t.Context(), turnHookKey{}, turnHook(func(ctx context.Context, kind string) error {
						if kind != hook {
							return nil
						}
						ran++
						return run(ctx, db)
					}))
					if err := within(t, 5*time.Second, func() error { return op.run(ctx, db) }); err != nil {
						t.Fatal(err)
					}
					if ran == 0 {
						t.Error("the hook did not run")
					}
				})
			}
		}
	}
}

// TestTurn_EndsWithTheQuery: the context a hook was given is worth nothing
// once its query has returned, so work a hook leaves behind waits like any
// other.
func TestTurn_EndsWithTheQuery(t *testing.T) {
	db := beginTurn(t)
	var kept context.Context
	ctx := context.WithValue(t.Context(), turnHookKey{}, turnHook(func(ctx context.Context, _ string) error {
		kept = ctx
		return nil
	}))
	if _, err := db.Select().All[turnHooked](ctx); err != nil {
		t.Fatal(err)
	}
	if kept == nil {
		t.Fatal("no hook ran")
	}
	err := db.InTx(t.Context(), func(context.Context) error {
		ctx, cancel := context.WithTimeout(kept, 30*time.Millisecond)
		defer cancel()
		return countTurnRows(ctx, db)
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the query to wait until its context ended", err)
	}
}

// TestInTransaction: the mark store.InTransaction reads follows InTx, on a
// database of its own and on a test database, whose own transaction is held in
// the database and marks no context.
func TestInTransaction(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *DB{"a database": openTurn, "a test database": beginTurn} {
		t.Run(name, func(t *testing.T) {
			db := open(t)
			if store.InTransaction(t.Context()) {
				t.Error("true outside InTx")
			}
			afterCommit := false
			err := db.InTx(t.Context(), func(ctx context.Context) error {
				if !store.InTransaction(ctx) {
					t.Error("false inside InTx")
				}
				if err := db.AfterCommit(ctx, func(ctx context.Context) error {
					afterCommit = true
					if store.InTransaction(ctx) {
						t.Error("true in the work after the commit")
					}
					return nil
				}); err != nil {
					return err
				}
				return db.InTx(ctx, func(ctx context.Context) error {
					if !store.InTransaction(ctx) {
						t.Error("false inside a nested InTx")
					}
					return nil
				})
			})
			if err != nil || !afterCommit {
				t.Errorf("err = %v, after-commit work ran = %v", err, afterCommit)
			}
		})
	}
}
