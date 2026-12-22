package sqldb_test

// The database code of the testing guide (docs/guides/testing.md): an
// invoice repository over *sqldb.DB, the helper that opens a database for one
// test, and the tests the guide shows. The guide's code blocks are copied from
// the declarations here; a change to one is made in both.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/uptrace/bun"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/fault"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
	"github.com/credo-go/credo/store/sqldb/sqldbtest"
	"github.com/credo-go/credo/testutil"
)

// Invoice belongs to one tenant.
type Invoice struct {
	bun.BaseModel `bun:"table:invoices"`

	ID       string `bun:"id,pk" json:"id"`
	TenantID string `bun:"tenant_id" json:"-"`
	Customer string `bun:"customer" json:"customer"`
	Amount   int64  `bun:"amount" json:"amount"`
}

// InvoiceStore is the invoice repository the application runs with.
type InvoiceStore struct{ db *sqldb.DB }

func NewInvoiceStore(db *sqldb.DB) *InvoiceStore { return &InvoiceStore{db: db} }

// Find returns the tenant's invoice, and store.ErrNotFound for an invoice of
// another tenant.
func (s *InvoiceStore) Find(ctx context.Context, tenantID, id string) (*Invoice, error) {
	inv, err := s.db.Select().Where("id = ? AND tenant_id = ?", id, tenantID).One[Invoice](ctx)
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

func (s *InvoiceStore) Add(ctx context.Context, inv *Invoice) error {
	if inv.ID == "" {
		inv.ID = rand.Text()
	}
	_, err := s.db.Insert(inv).Exec(ctx)
	return err
}

// testDatabases numbers the in-memory databases testDatabase opens.
var testDatabases atomic.Int64

// testDatabase opens an in-memory SQLite database that belongs to one test,
// with the tables created.
func testDatabase(t *testing.T) *sqldb.DB {
	t.Helper()
	maxIdle := 4
	db, err := sqldb.Open(&sqldb.Config{
		Driver:  "sqlite",
		DSN:     fmt.Sprintf("file:invoices-test-%d?mode=memory&cache=shared", testDatabases.Add(1)),
		MaxOpen: 4,
		MaxIdle: &maxIdle, // an idle connection keeps the database alive
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
	for _, model := range []any{(*Invoice)(nil), (*Currency)(nil)} {
		if _, err := db.Client().NewCreateTable().Model(model).Exec(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestInvoiceStore_FindIsTenantScoped(t *testing.T) {
	repo := NewInvoiceStore(testDatabase(t))
	inv := &Invoice{TenantID: "acme", Customer: "Initech", Amount: 1200}
	if err := repo.Add(t.Context(), inv); err != nil {
		t.Fatal(err)
	}

	if _, err := repo.Find(t.Context(), "acme", inv.ID); err != nil {
		t.Fatalf("own tenant: %v", err)
	}
	if _, err := repo.Find(t.Context(), "globex", inv.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another tenant: err = %v, want store.ErrNotFound", err)
	}
}

func TestInvoiceStore_InTheApp(t *testing.T) {
	app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
		app.ProvideValue(testDatabase(t)) // as main binds it
	}))
	app.UseHealth()
	testutil.Start(t, app) // pings the database; before it, ServeHTTP panics

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ready = %d %s", rec.Code, rec.Body)
	}
}

func TestInvoiceStore_InTheTestTransaction(t *testing.T) {
	db := sqldbtest.Begin(t, testDatabase(t)) // a suite passes the database its tests share
	repo := NewInvoiceStore(db)
	app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
		app.ProvideValue(db) // the App's database is the test's transaction
	}))
	app.POST("/invoices", func(c *credo.Context) error {
		return db.InTx(c.Context(), func(ctx context.Context) error {
			return repo.Add(ctx, &Invoice{TenantID: "acme", Customer: "Initech", Amount: 1200})
		})
	})
	testutil.Start(t, app)

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/invoices", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /invoices = %d %s", rec.Code, rec.Body)
	}
	if n, err := db.Select((*Invoice)(nil)).Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("invoices = %d (%v), want the request's one", n, err)
	}
}

// Currency is one row of a table the application reads on every price.
type Currency struct {
	bun.BaseModel `bun:"table:currencies"`

	Code   string `bun:"code,pk"`
	Digits int    `bun:"digits"`
}

// NewCurrencies holds every currency in memory, by code.
func NewCurrencies(db *sqldb.DB) *cache.Lookup[map[string]Currency] {
	return cache.NewLookup(func(ctx context.Context) (map[string]Currency, error) {
		rows, err := db.Select().All[Currency](ctx)
		if err != nil {
			return nil, err
		}
		byCode := make(map[string]Currency, len(rows))
		for _, row := range rows {
			byCode[row.Code] = row
		}
		return byCode, nil
	})
}

// PriceFormatter writes an amount with its currency's digits.
type PriceFormatter struct {
	currencies *cache.Lookup[map[string]Currency]
}

func NewPriceFormatter(currencies *cache.Lookup[map[string]Currency]) *PriceFormatter {
	return &PriceFormatter{currencies: currencies}
}

func (f *PriceFormatter) Format(amount float64, code string) (string, error) {
	currency, ok := f.currencies.Load()[code]
	if !ok {
		return "", fault.New(fault.KindNotFound, "unknown_currency")
	}
	return fmt.Sprintf("%.*f %s", currency.Digits, amount, code), nil
}

func TestPriceFormatter(t *testing.T) {
	f := NewPriceFormatter(cache.FixedLookup(map[string]Currency{
		"JPY": {Code: "JPY", Digits: 0},
	}))
	if got, err := f.Format(1200, "JPY"); err != nil || got != "1200 JPY" {
		t.Fatalf("Format = %q, %v", got, err)
	}
	if _, err := f.Format(1200, "XXX"); err == nil {
		t.Fatal("an unknown currency was formatted")
	}
}

func TestCurrencies_AfterACommit(t *testing.T) {
	db := sqldbtest.Begin(t, testDatabase(t))
	app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
		app.ProvideValue(db)
		app.Provide(NewCurrencies)
	}))
	testutil.Start(t, app) // runs the first load
	currencies := app.MustResolve[*cache.Lookup[map[string]Currency]]()

	err := db.InTx(t.Context(), func(ctx context.Context) error {
		_, err := db.Insert(&Currency{Code: "KWD", Digits: 3}).Exec(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := currencies.Refresh(t.Context()); err != nil { // after InTx has returned
		t.Fatal(err)
	}
	if got := currencies.Load()["KWD"].Digits; got != 3 {
		t.Fatalf("KWD has %d digits, want 3", got)
	}
}

// TestTestingGuide_InMemoryDatabases pins what the guide states about
// in-memory SQLite: a bare ":memory:" DSN is one database per connection, so
// a second connection of the pool does not see the first one's tables; a
// shared-cache name is one database for every connection that opens it, and
// it lives while one of them is open.
func TestTestingGuide_InMemoryDatabases(t *testing.T) {
	const create = "CREATE TABLE probe (id INTEGER)"
	const insert = "INSERT INTO probe (id) VALUES (1)"

	// secondConnection runs create on one connection and, while that one is
	// held, insert on another.
	secondConnection := func(t *testing.T, cfg *sqldb.Config) error {
		t.Helper()
		db, err := sqldb.Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
		first, err := db.Client().DB.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer first.Close()
		if _, err = first.ExecContext(t.Context(), create); err != nil {
			t.Fatal(err)
		}
		_, err = db.Client().DB.ExecContext(t.Context(), insert)
		return err
	}

	t.Run("bare :memory:", func(t *testing.T) {
		err := secondConnection(t, &sqldb.Config{Driver: "sqlite", DSN: ":memory:", MaxOpen: 4})
		if err == nil {
			t.Fatal("the second connection saw the first one's table")
		}
	})

	t.Run("shared cache", func(t *testing.T) {
		maxIdle := 4
		err := secondConnection(t, &sqldb.Config{
			Driver:  "sqlite",
			DSN:     fmt.Sprintf("file:invoices-test-%d?mode=memory&cache=shared", testDatabases.Add(1)),
			MaxOpen: 4,
			MaxIdle: &maxIdle,
		})
		if err != nil {
			t.Fatalf("the second connection: %v", err)
		}
	})

	t.Run("shared cache with no idle connection", func(t *testing.T) {
		maxIdle := 0
		db, err := sqldb.Open(&sqldb.Config{
			Driver:  "sqlite",
			DSN:     fmt.Sprintf("file:invoices-test-%d?mode=memory&cache=shared", testDatabases.Add(1)),
			MaxOpen: 4,
			MaxIdle: &maxIdle,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
		if _, err = db.Client().DB.ExecContext(t.Context(), create); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Client().DB.ExecContext(t.Context(), insert); err == nil {
			t.Fatal("the table outlived the last connection")
		}
	})

	t.Run("one name, two handles", func(t *testing.T) {
		dsn := fmt.Sprintf("file:invoices-test-%d?mode=memory&cache=shared", testDatabases.Add(1))
		a := testDatabaseAt(t, dsn)
		b := testDatabaseAt(t, dsn)
		if _, err := a.Client().DB.ExecContext(t.Context(), create); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Client().DB.ExecContext(t.Context(), insert); err != nil {
			t.Fatalf("a second handle on the same name: %v", err)
		}
	})
}

// testDatabaseAt opens dsn with the pool testDatabase uses.
func testDatabaseAt(t *testing.T, dsn string) *sqldb.DB {
	t.Helper()
	maxIdle := 4
	db, err := sqldb.Open(&sqldb.Config{Driver: "sqlite", DSN: dsn, MaxOpen: 4, MaxIdle: &maxIdle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
	return db
}
