package sqldbtest

import (
	"testing"

	"github.com/credo-go/credo/store/sqldb"
	"github.com/credo-go/credo/store/sqldb/internal/testtx"
)

// Begin begins a transaction on db's pool and returns a database whose work
// runs inside it; the transaction is rolled back when the test ends, so
// nothing the test writes is committed.
//
// The application's transactions — [sqldb.DB.InTx], InTxWith, InTxRetry —
// become savepoints of the test's transaction, and the outermost of them
// stands for the commit: its release runs the work registered with
// [sqldb.DB.AfterCommit], as a commit would, and its rollback drops it.
// Isolation and read-only options are not applied, since a savepoint cannot
// take them. A query outside a transaction runs in the test's transaction too.
//
// The database works on one connection. Two application transactions take
// turns: the second waits until the first returns, so code that opens a
// transaction while another one is open on another goroutine and waits for
// that one blocks. Work done through [sqldb.DB.Client], and db.Migrate, run
// outside the test's transaction, on the shared pool: migrate db before Begin.
//
// The returned database shares db's pool. Its Shutdown leaves the pool open,
// so an App that binds it may shut it down; db itself is closed by whoever
// opened it. Begin fails the test when the transaction cannot begin.
func Begin(tb testing.TB, db *sqldb.DB) *sqldb.DB {
	tb.Helper()
	if db == nil {
		tb.Fatal("sqldbtest.Begin: the database is nil")
	}
	pinned, rollback, err := testtx.Begin(db)
	if err != nil {
		tb.Fatalf("sqldbtest.Begin: %v", err)
	}
	tb.Cleanup(func() {
		if err := rollback(); err != nil {
			tb.Errorf("sqldbtest: %v", err)
		}
	})
	return pinned.(*sqldb.DB)
}
