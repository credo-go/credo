package cache

import (
	"context"
	"time"
)

// Store is what a backend of [Cache] implements: bytes under a key, with a
// time to live. [MemoryStore] is the one this package holds. An application
// that writes its own runs cachetest.TestStore over it.
//
// A Store is safe for concurrent use. It neither keeps the bytes it was given
// nor returns bytes it keeps: both belong to the caller. It may drop an entry
// before its time.
//
// A store over a network bounds each operation by a timeout of its own, sized
// for a read of a cache, since [Cache.GetOrLoad] waits for it before it loads.
type Store interface {
	// Get returns the bytes stored under key. A key that is absent or expired
	// is (nil, false, nil), not an error.
	Get(ctx context.Context, key string) (value []byte, found bool, err error)

	// Set stores value under key for ttl, replacing what was there. A ttl that
	// is not positive is an error. When Set fails, the key holds the old value,
	// the new one or none.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error

	// Delete removes key. A key that is absent is no error.
	Delete(ctx context.Context, key string) error
}
