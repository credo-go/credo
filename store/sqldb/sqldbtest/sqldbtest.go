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
// The database works on one connection, so work takes turns: an application
// transaction, and a query outside one, waits until the open application
// transaction has returned. The query then sees what that transaction
// committed and never its uncommitted rows, as on a database of its own. A
// model hook that queries, or opens a transaction, with the context it was
// given does not wait for its own query.
//
// The wait ends when the context ends, and after ten seconds it fails with an
// error that names the call that waits and the call that holds the
// connection. Code that passes the outer context inside InTx meets that error:
// its query waits for the transaction that waits for it. Two things cannot be
// tested on one connection: a write meant to outlive the rollback of the
// transaction around it, and, on PostgreSQL and MySQL, a model hook that
// queries while rows are scanned.
//
// Work done through [sqldb.DB.Client] and [sqldb.DB.Migrate] runs outside the
// test's transaction, on the shared pool: migrate db before Begin. Work done
// through [sqldb.DB.Conn] runs in the test's transaction and takes no turn.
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
