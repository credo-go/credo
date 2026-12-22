package cache

import (
	"bytes"
	"context"
	"fmt"
	"hash/maphash"
	"sync"
	"time"
)

const (
	// DefaultMemoryMaxBytes is the size of a [MemoryStore] whose
	// MemoryConfig.MaxBytes is zero: 64 MiB.
	DefaultMemoryMaxBytes = 64 << 20

	// maxShards and minShardBytes bound how a store divides itself: writers
	// of different shards do not wait for each other, and a shard large
	// enough holds large entries.
	maxShards     = 16
	minShardBytes = 4 << 20

	// entryOverhead is what an entry costs beside its key and its value: the
	// map's slot with its spare room, and the two headers.
	entryOverhead = 96

	// sampleSize is how many entries a write that needs room looks at to
	// choose one to remove, and sweepSize how many every write looks at for
	// expired ones.
	sampleSize = 8
	sweepSize  = 2
)

// MemoryConfig configures a [MemoryStore]. A zero field selects its default.
type MemoryConfig struct {
	// MaxBytes bounds what the store holds: keys, values and an estimate of
	// 96 bytes for each entry's bookkeeping. Zero selects
	// [DefaultMemoryMaxBytes]. The store is divided into up to sixteen parts
	// of at least 4 MiB, and an entry has to fit into one of them.
	MaxBytes int64
}

// MemoryStore is a [Store] in the memory of the process, for an application
// that runs as one replica and for tests. It is bounded, and it needs neither
// a start nor a shutdown.
//
// A write that finds no room removes the entry that expires first among a few
// it looks at, so a read has nothing to record. Expired entries are removed
// when they are read, and a few at a time by every write.
//
// A MemoryStore is safe for concurrent use.
type MemoryStore struct {
	seed   maphash.Seed
	shards []memoryShard
}

type memoryShard struct {
	mu      sync.Mutex
	entries map[string]memoryEntry
	size    int64
	max     int64
}

type memoryEntry struct {
	value   []byte
	expires time.Time
}

// NewMemoryStore returns an empty store. It panics for more than one config
// and for a negative MaxBytes.
func NewMemoryStore(cfg ...MemoryConfig) *MemoryStore {
	if len(cfg) > 1 {
		panic("cache: NewMemoryStore: more than one MemoryConfig")
	}
	var maxBytes int64
	if len(cfg) == 1 {
		maxBytes = cfg[0].MaxBytes
	}
	if maxBytes < 0 {
		panic(fmt.Sprintf("cache: NewMemoryStore: MemoryConfig.MaxBytes is %d, want zero or a positive size", maxBytes))
	}
	if maxBytes == 0 {
		maxBytes = DefaultMemoryMaxBytes
	}
	s := &MemoryStore{
		seed:   maphash.MakeSeed(),
		shards: make([]memoryShard, min(max(maxBytes/minShardBytes, 1), maxShards)),
	}
	for i := range s.shards {
		s.shards[i].entries = make(map[string]memoryEntry)
		s.shards[i].max = maxBytes / int64(len(s.shards))
	}
	return s
}

func (s *MemoryStore) shard(key string) *memoryShard {
	return &s.shards[maphash.String(s.seed, key)%uint64(len(s.shards))]
}

func entrySize(key string, value []byte) int64 {
	return int64(len(key)) + int64(len(value)) + entryOverhead
}

// Get implements [Store].
func (s *MemoryStore) Get(_ context.Context, key string) ([]byte, bool, error) {
	sh := s.shard(key)
	sh.mu.Lock()
	e, found := sh.entries[key]
	if found && !time.Now().Before(e.expires) {
		sh.remove(key, e)
		found = false
	}
	sh.mu.Unlock()
	if !found {
		return nil, false, nil
	}
	// The bytes of an entry are never written, only replaced, so the copy
	// needs no lock.
	return append(make([]byte, 0, len(e.value)), e.value...), true, nil
}

// Set implements [Store]. It returns an error for an entry that is larger than
// the store can hold, and removes what the key held.
func (s *MemoryStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("cache: MemoryStore.Set: the time to live is %s, want a positive duration", ttl)
	}
	size := entrySize(key, value)
	value = bytes.Clone(value)
	now := time.Now()

	sh := s.shard(key)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if old, ok := sh.entries[key]; ok {
		sh.remove(key, old)
	}
	if size > sh.max {
		return fmt.Errorf("cache: MemoryStore.Set: the entry takes %d bytes, and the store holds entries of up to %d; "+
			"raise MemoryConfig.MaxBytes", size, sh.max)
	}
	sh.sweep(now)
	for sh.size+size > sh.max {
		sh.evict()
	}
	sh.entries[key] = memoryEntry{value: value, expires: now.Add(ttl)}
	sh.size += size
	return nil
}

// Delete implements [Store].
func (s *MemoryStore) Delete(_ context.Context, key string) error {
	sh := s.shard(key)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if e, ok := sh.entries[key]; ok {
		sh.remove(key, e)
	}
	return nil
}

// Clear removes every entry. [Store] has no such method: one replica must not
// empty a store the others share.
func (s *MemoryStore) Clear() {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		sh.entries = make(map[string]memoryEntry)
		sh.size = 0
		sh.mu.Unlock()
	}
}

func (sh *memoryShard) remove(key string, e memoryEntry) {
	delete(sh.entries, key)
	sh.size -= entrySize(key, e.value)
}

// sweep removes the expired entries among a few. A map's iteration begins at a
// random entry.
func (sh *memoryShard) sweep(now time.Time) {
	looked := 0
	for key, e := range sh.entries {
		if !now.Before(e.expires) {
			sh.remove(key, e)
		}
		if looked++; looked == sweepSize {
			return
		}
	}
}

// evict removes the entry that expires first among a few, an expired one
// before all others.
func (sh *memoryShard) evict() {
	var victim string
	var first memoryEntry
	looked := 0
	for key, e := range sh.entries {
		if looked == 0 || e.expires.Before(first.expires) {
			victim, first = key, e
		}
		if looked++; looked == sampleSize {
			break
		}
	}
	sh.remove(victim, first)
}
