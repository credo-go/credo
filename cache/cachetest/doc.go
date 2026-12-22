// Package cachetest helps to test a cache backend and the code that uses one.
//
// [TestStore] checks a [cache.Store] against the contract, and an application
// that writes a store runs it. [FaultStore] fails, or takes its time, on
// demand, for the test of what an application does while its cache is down.
// The store for every other test is cache.NewMemoryStore.
//
// Maturity: beta
package cachetest
