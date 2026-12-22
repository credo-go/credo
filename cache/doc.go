// Package cache holds the two forms of cached application data.
//
// A [Lookup] is a small data set held in memory whole: countries, permission
// names, feature definitions. It is loaded when the App starts, reloaded in
// the background, and read with one atomic load, with no miss and no error in
// the handler. The set is complete, so an absent key means that the record
// does not exist. It fits up to a few thousand rows.
//
//	func NewCountries(db *sqldb.DB) *cache.Lookup[map[string]Country] {
//		return cache.NewLookup(func(ctx context.Context) (map[string]Country, error) {
//			rows, err := db.Select().OrderExpr("code").All[Country](ctx)
//			// index the rows by code
//		})
//	}
//
//	app.Provide(NewCountries)
//
// A loader and a callback are application code that runs on goroutines of
// this package. A panic there is recovered and is that call's failure: a
// *credo.PanicError whose phase is [PanicLoad] or [PanicOnChange].
//
// Maturity: beta
package cache
