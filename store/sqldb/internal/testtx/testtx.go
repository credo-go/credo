// Package testtx connects package sqldbtest to the unexported part of package
// sqldb that binds a database to one transaction.
package testtx

// Begin is set by package sqldb. Given a *sqldb.DB, it begins a transaction
// and returns a *sqldb.DB whose work runs inside it, and the function that
// rolls the transaction back.
var Begin func(db any) (pinned any, rollback func() error, err error)
