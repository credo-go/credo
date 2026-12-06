// Package sqldbtest gives a test a database that never commits.
//
// [Begin] binds a [sqldb.DB] to one transaction, rolled back when the test
// ends, so a test that serves requests through the App against a real
// database leaves nothing behind, and tests that run in parallel do not see
// each other's rows:
//
//	func TestInvoices_Create(t *testing.T) {
//	    db := sqldbtest.Begin(t, sharedDB) // opened and migrated once, in TestMain
//	    app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) {
//	        app.ProvideValue(db)
//	    }))
//	    testutil.Start(t, app)
//	    // requests write through db; the rows are gone when the test ends
//	}
//
// Maturity: beta
package sqldbtest
