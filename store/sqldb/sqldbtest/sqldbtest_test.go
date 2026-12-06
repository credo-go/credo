package sqldbtest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/store/sqldb"
	"github.com/credo-go/credo/store/sqldb/sqldbtest"
	"github.com/credo-go/credo/testutil"

	_ "modernc.org/sqlite"
)

type Note struct {
	bun.BaseModel `bun:"table:notes"`
	ID            int    `bun:"id,pk,autoincrement"`
	Text          string `bun:"text"`
}

// openShared opens a file database in WAL mode, whose readers see the last
// committed state while another connection writes, with the notes table.
func openShared(t *testing.T) *sqldb.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notes.db")
	db, err := sqldb.Open(&sqldb.Config{
		Driver: "sqlite",
		DSN:    "file:" + filepath.ToSlash(path) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
	if _, err := db.Client().NewCreateTable().Model((*Note)(nil)).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

func countNotes(t *testing.T, ctx context.Context, db *sqldb.DB) int {
	t.Helper()
	n, err := db.Select((*Note)(nil)).Count(ctx)
	if err != nil {
		t.Fatalf("count notes: %v", err)
	}
	return n
}

// TestBegin_NothingOutlivesTheTest: rows written through the App in a
// transaction are visible during the test and gone after it; the work
// registered after the commit runs when the application's transaction is
// released; and the App's shutdown leaves the shared pool open.
func TestBegin_NothingOutlivesTheTest(t *testing.T) {
	shared := openShared(t)

	t.Run("a test", func(t *testing.T) {
		db := sqldbtest.Begin(t, shared)
		app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
			app.ProvideValue(db)
		}))
		afterCommit := 0
		app.POST("/notes", func(c *credo.Context) error {
			return db.InTx(c.Context(), func(ctx context.Context) error {
				if _, err := db.Insert(&Note{Text: "kept until the test ends"}).Exec(ctx); err != nil {
					return err
				}
				return db.AfterCommit(ctx, func(context.Context) error { afterCommit++; return nil })
			})
		})
		testutil.Start(t, app)

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/notes", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /notes = %d %s", rec.Code, rec.Body)
		}
		if afterCommit != 1 {
			t.Errorf("work after the commit ran %d times, want 1 when the transaction was released", afterCommit)
		}
		if got := countNotes(t, t.Context(), db); got != 1 {
			t.Errorf("notes seen in the test = %d, want 1", got)
		}
	})

	if got := countNotes(t, t.Context(), shared); got != 0 {
		t.Errorf("notes after the test = %d, want 0: the test's transaction rolled back", got)
	}
}

// TestBegin_TestsDoNotSeeEachOther: what one test database writes, another
// begun from the same database does not see.
func TestBegin_TestsDoNotSeeEachOther(t *testing.T) {
	shared := openShared(t)
	reader := sqldbtest.Begin(t, shared)
	if got := countNotes(t, t.Context(), reader); got != 0 { // the reader's snapshot starts here
		t.Fatalf("notes = %d before any write", got)
	}
	writer := sqldbtest.Begin(t, shared)

	if err := writer.InTx(t.Context(), func(ctx context.Context) error {
		_, err := writer.Insert(&Note{Text: "the writer's"}).Exec(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := countNotes(t, t.Context(), writer); got != 1 {
		t.Errorf("the writer sees %d notes, want 1", got)
	}
	if got := countNotes(t, t.Context(), reader); got != 0 {
		t.Errorf("the other test sees %d notes, want 0", got)
	}
}

// TestBegin_TransactionsTakeTurns: a second application transaction waits for
// the first to return.
func TestBegin_TransactionsTakeTurns(t *testing.T) {
	db := sqldbtest.Begin(t, openShared(t))
	entered := make(chan struct{})
	release := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- db.InTx(context.Background(), func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered

	second := make(chan error, 1)
	var order []string
	go func() {
		second <- db.InTx(context.Background(), func(context.Context) error {
			order = append(order, "second")
			return nil
		})
	}()
	select {
	case <-second:
		t.Fatal("the second transaction ran while the first was open")
	case <-time.After(100 * time.Millisecond):
	}
	order = append(order, "first")
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second transaction did not run after the first returned")
	}
	if strings.Join(order, " ") != "first second" {
		t.Errorf("order = %v, want first then second", order)
	}
}

// TestBegin_OfATestDatabase: a test database cannot be begun from again.
func TestBegin_OfATestDatabase(t *testing.T) {
	db := sqldbtest.Begin(t, openShared(t))
	ft := &fatalRecorder{TB: t}
	func() {
		defer func() { _ = recover() }()
		sqldbtest.Begin(ft, db)
	}()
	if !strings.Contains(ft.msg, "already a test database") {
		t.Errorf("Begin(test database) failed with %q, want it to say it is a test database", ft.msg)
	}
}

// fatalRecorder records a Fatalf instead of ending the test.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.msg = strings.TrimSpace(fmt.Sprintf(format, args...))
	panic("fatal")
}
