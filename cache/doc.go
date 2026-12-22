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
// A [Cache] holds values read by key, each for a time to live, in a [Store]:
// the in-memory one of [NewMemoryStore] for a single replica, or a networked
// one. [Cache.GetOrLoad] returns the value and loads it on a miss, once for
// all callers that miss it together.
//
//	users := cache.New[User](store, "user", 10*time.Minute)
//
//	u, err := users.GetOrLoad(ctx, id, func(ctx context.Context) (User, error) {
//		return repo.Find(ctx, id)
//	})
//
// A cache is an optimization: when its store fails, GetOrLoad loads. Inside a
// transaction it steps aside, so rows that are not committed are never stored.
//
// A loader and a callback are application code that runs on goroutines of
// this package. A panic there is recovered and is that call's failure: a
// *credo.PanicError whose phase is [PanicLoad] or [PanicOnChange]. A test of a Store and a store that fails
// on demand are in package cachetest.
//
// Maturity: beta
package cache
