package sqldb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/credo-go/credo/store/sqldb/sqldbtest"
)

// TestLookup_BesideAnOpenTransaction: a load that starts while an application
// transaction is open on a test database waits for it, and publishes what it
// committed and nothing it rolled back, as on a database of its own.
func TestLookup_BesideAnOpenTransaction(t *testing.T) {
	db := sqldbtest.Begin(t, testDatabase(t))
	currencies := NewCurrencies(db)
	if err := currencies.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = currencies.Shutdown(context.Background()) })

	for _, step := range []struct {
		code string
		err  error
		want int
	}{{"XXX", errors.New("roll back"), 0}, {"KWD", nil, 1}} {
		refreshed := make(chan error, 1)
		err := db.InTx(t.Context(), func(ctx context.Context) error {
			if _, err := db.Insert(&Currency{Code: step.code, Digits: 3}).Exec(ctx); err != nil {
				return err
			}
			if err := currencies.Refresh(ctx); err == nil {
				t.Error("Refresh accepted the transaction's context")
			}
			go func() { refreshed <- currencies.Refresh(t.Context()) }()
			select {
			case err := <-refreshed:
				t.Errorf("the load ran beside the open transaction: %v", err)
				refreshed <- err
			case <-time.After(100 * time.Millisecond):
			}
			return step.err
		})
		if !errors.Is(err, step.err) {
			t.Fatal(err)
		}
		if err := <-refreshed; err != nil || len(currencies.Load()) != step.want {
			t.Errorf("after %s: %v, value %v, want %d currencies", step.code, err, currencies.Load(), step.want)
		}
	}
}

// TestLookup_AnEqualTableIsNoChange: two loads of the same rows are deeply
// equal, so the second one runs no callback.
func TestLookup_AnEqualTableIsNoChange(t *testing.T) {
	db := testDatabase(t)
	if _, err := db.Insert(&[]Currency{{Code: "EUR", Digits: 2}, {Code: "JPY"}}).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	currencies := NewCurrencies(db)
	changes := 0
	currencies.OnChange(func(context.Context, map[string]Currency, map[string]Currency) error { changes++; return nil })
	if err := currencies.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = currencies.Shutdown(context.Background()) })
	if err := currencies.Refresh(t.Context()); err != nil || changes != 1 {
		t.Errorf("Refresh() = %v, %d changes, want the first load's", err, changes)
	}
}
