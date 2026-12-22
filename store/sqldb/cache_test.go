package sqldb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/store/sqldb/sqldbtest"
)

// TestCache_AroundATransaction: inside InTx a cache reads the transaction's
// own rows and stores none of them, on a database of its own and on a test
// database; the work after the commit and a call outside InTx reach the store.
func TestCache_AroundATransaction(t *testing.T) {
	for _, name := range []string{"a database", "a test database"} {
		t.Run(name, func(t *testing.T) {
			db := testDatabase(t)
			if name == "a test database" {
				db = sqldbtest.Begin(t, db)
			}
			digits := cache.New[int](cache.NewMemoryStore(), "digits", time.Hour)
			load := func(ctx context.Context) (int, error) {
				row, err := db.Select().Where("code = ?", "KWD").One[Currency](ctx)
				return row.Digits, err
			}
			if _, err := db.Insert(&Currency{Code: "KWD", Digits: 2}).Exec(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got, err := digits.GetOrLoad(t.Context(), "KWD", load); err != nil || got != 2 || digits.Stats().Loads != 1 {
				t.Fatalf("outside InTx: %d, %v, %+v", got, err, digits.Stats())
			}

			change := func(value int, end error) error {
				return db.InTx(t.Context(), func(ctx context.Context) error {
					if _, err := db.Update(&Currency{Code: "KWD", Digits: value}).WherePK().Exec(ctx); err != nil {
						return err
					}
					if got, err := digits.GetOrLoad(ctx, "KWD", load); err != nil || got != value {
						t.Errorf("inside InTx: %d, %v, want the transaction's own %d", got, err, value)
					}
					if err := digits.Set(ctx, "KWD", value); !errors.Is(err, cache.ErrInTransaction) {
						t.Errorf("Set inside InTx = %v", err)
					}
					if err := db.AfterCommit(ctx, func(ctx context.Context) error { return digits.Set(ctx, "KWD", value) }); err != nil {
						return err
					}
					return end
				})
			}
			rollback := errors.New("roll back")
			if err := change(9, rollback); !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			if got, found, err := digits.Get(t.Context(), "KWD"); err != nil || !found || got != 2 {
				t.Errorf("after a rollback: %d, %v, %v, want 2", got, found, err)
			}
			if err := change(3, nil); err != nil {
				t.Fatal(err)
			}
			if got, found, err := digits.Get(t.Context(), "KWD"); err != nil || !found || got != 3 {
				t.Errorf("after the commit: %d, %v, %v, want 3", got, found, err)
			}
		})
	}
}
