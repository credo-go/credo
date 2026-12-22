// Package pglisten receives PostgreSQL notifications: what NOTIFY and
// pg_notify send reaches a handler of the application, on every replica that
// listens. Its first use is to tell each replica that a table changed, so that
// it reloads a cache.Lookup or deletes an entry of its own store.
//
//	listener, err := pglisten.New(dsn)
//	if err != nil {
//		return err
//	}
//	listener.Handle("countries", func(context.Context, string) error {
//		countries.Invalidate()
//		return nil
//	})
//	listener.OnListening(func(context.Context) error {
//		countries.Invalidate() // what was missed while nobody listened
//		return nil
//	})
//	app.Manage(listener)
//
// Delivery is at most once. PostgreSQL keeps no notification for a session
// that is not connected, so what is sent while the connection is down is lost.
// The [Listener.OnListening] callback runs each time listening begins, the
// first time included, and is the place to catch up. It is a signal and not a
// queue: work that must not be lost is a row in a table.
//
// Maturity: beta
package pglisten
