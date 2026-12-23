package ratelimit

import (
	"context"
	"crypto/sha256"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sethvargo/go-limiter"
)

const (
	sweepEveryNTakes = 1024
	maxShards        = 16

	// maxKeyBytes is the longest key a bucket stores as it is; a longer one is
	// stored as its SHA-256.
	maxKeyBytes = 64

	// evictionSample is the number of buckets a full shard looks at to choose
	// the one it drops.
	evictionSample = 8
)

type rateLimitShard struct {
	mu      sync.Mutex
	buckets map[string]*rateLimitBucket
	maxKeys int
	takes   uint64
}

// inMemoryRateLimitStore is the store a nil Config.Store selects. It holds at
// most maxKeys buckets, split over its shards, whatever keys clients send.
type inMemoryRateLimitStore struct {
	shards []rateLimitShard

	defaultTokens   uint64
	defaultInterval time.Duration

	closed atomic.Bool
}

type rateLimitBucket struct {
	tokens   uint64
	interval time.Duration

	remaining uint64
	resetAt   time.Time
}

func newInMemoryRateLimitStore(tokens uint64, interval time.Duration, maxKeys int) limiter.Store {
	shards := min(maxShards, maxKeys)
	s := &inMemoryRateLimitStore{
		shards:          make([]rateLimitShard, shards),
		defaultTokens:   tokens,
		defaultInterval: interval,
	}
	for i := range s.shards {
		s.shards[i].buckets = make(map[string]*rateLimitBucket, 16)
		s.shards[i].maxKeys = maxKeys / shards
		if i < maxKeys%shards {
			s.shards[i].maxKeys++
		}
	}
	return s
}

// shard returns the shard for the given key using FNV-1a hashing.
func (s *inMemoryRateLimitStore) shard(key string) *rateLimitShard {
	return &s.shards[fnv1aHash(key)%uint32(len(s.shards))]
}

// storedKey bounds the bytes a bucket keeps for its key. The NUL byte keeps a
// digest apart from a key of the same bytes: no header value holds one.
func storedKey(key string) string {
	if len(key) <= maxKeyBytes {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "\x00" + string(sum[:])
}

func (s *inMemoryRateLimitStore) Take(ctx context.Context, key string) (uint64, uint64, uint64, bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, 0, 0, false, err
		}
	}

	if s.closed.Load() {
		return 0, 0, 0, false, limiter.ErrStopped
	}

	now := time.Now().UTC()
	key = storedKey(key)
	sh := s.shard(key)

	sh.mu.Lock()
	defer sh.mu.Unlock()

	b := s.ensureBucketLocked(sh, key, now)

	tokens := b.tokens
	remaining := b.remaining
	ok := false
	if remaining > 0 {
		remaining--
		b.remaining = remaining
		ok = true
	}

	sh.takes++
	if sh.takes%sweepEveryNTakes == 0 {
		sweepShardLocked(sh, now)
	}

	return tokens, remaining, uint64(b.resetAt.UnixNano()), ok, nil
}

func (s *inMemoryRateLimitStore) Get(ctx context.Context, key string) (uint64, uint64, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
	}

	if s.closed.Load() {
		return 0, 0, limiter.ErrStopped
	}

	now := time.Now().UTC()
	key = storedKey(key)
	sh := s.shard(key)

	sh.mu.Lock()
	defer sh.mu.Unlock()

	b := s.ensureBucketLocked(sh, key, now)
	return b.tokens, b.remaining, nil
}

func (s *inMemoryRateLimitStore) Set(ctx context.Context, key string, tokens uint64, interval time.Duration) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	if tokens == 0 {
		tokens = 1
	}
	if interval <= 0 {
		interval = time.Second
	}

	if s.closed.Load() {
		return limiter.ErrStopped
	}

	now := time.Now().UTC()
	key = storedKey(key)
	sh := s.shard(key)

	sh.mu.Lock()
	defer sh.mu.Unlock()

	sh.insertLocked(key, &rateLimitBucket{
		tokens:    tokens,
		interval:  interval,
		remaining: tokens,
		resetAt:   now.Add(interval),
	}, now)

	return nil
}

func (s *inMemoryRateLimitStore) Burst(ctx context.Context, key string, tokens uint64) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	if s.closed.Load() {
		return limiter.ErrStopped
	}

	now := time.Now().UTC()
	key = storedKey(key)
	sh := s.shard(key)

	sh.mu.Lock()
	defer sh.mu.Unlock()

	b := s.ensureBucketLocked(sh, key, now)
	b.remaining += tokens

	return nil
}

func (s *inMemoryRateLimitStore) Close(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}

	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		clear(sh.buckets)
		sh.mu.Unlock()
	}

	return nil
}

func (s *inMemoryRateLimitStore) ensureBucketLocked(sh *rateLimitShard, key string, now time.Time) *rateLimitBucket {
	b, ok := sh.buckets[key]
	if !ok {
		b = &rateLimitBucket{
			tokens:    s.defaultTokens,
			interval:  s.defaultInterval,
			remaining: s.defaultTokens,
			resetAt:   now.Add(s.defaultInterval),
		}
		sh.insertLocked(key, b, now)
		return b
	}

	if !now.Before(b.resetAt) {
		b.remaining = b.tokens
		b.resetAt = now.Add(b.interval)
	}

	return b
}

// insertLocked stores b under key and, in a full shard, drops another bucket
// first: of a few, the one with the largest share of its budget left. A client
// that sends many keys then displaces its own fresh buckets, not an exhausted
// one, whose loss would give its client a new budget.
func (sh *rateLimitShard) insertLocked(key string, b *rateLimitBucket, now time.Time) {
	if _, ok := sh.buckets[key]; !ok && len(sh.buckets) >= sh.maxKeys {
		var (
			victim string
			most   = -1.0
			seen   int
		)
		// A map iteration starts at a random entry, which is all the
		// randomness a sample needs.
		for candidate, bucket := range sh.buckets {
			if left := bucket.budgetLeft(now); left > most {
				victim, most = candidate, left
			}
			if seen++; seen == evictionSample {
				break
			}
		}
		delete(sh.buckets, victim)
	}
	sh.buckets[key] = b
}

// budgetLeft returns the share of its budget b has left, 1 for a bucket whose
// interval ended.
func (b *rateLimitBucket) budgetLeft(now time.Time) float64 {
	if !now.Before(b.resetAt) {
		return 1
	}
	return float64(b.remaining) / float64(b.tokens)
}

func sweepShardLocked(sh *rateLimitShard, now time.Time) {
	for key, bucket := range sh.buckets {
		if now.After(bucket.resetAt.Add(bucket.interval)) {
			delete(sh.buckets, key)
		}
	}
}

// fnv1aHash computes an FNV-1a hash of the string.
func fnv1aHash(s string) uint32 {
	h := uint32(2166136261)
	for i := range len(s) {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}
