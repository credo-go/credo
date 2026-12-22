package cache

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// check verifies the bookkeeping of every shard and returns the entries.
func (s *MemoryStore) check(t *testing.T) (entries int) {
	t.Helper()
	for i := range s.shards {
		sh := &s.shards[i]
		var size int64
		for key, e := range sh.entries {
			size += entrySize(key, e.value)
		}
		if size != sh.size || size > sh.max {
			t.Fatalf("shard %d holds %d bytes, records %d and may hold %d", i, size, sh.size, sh.max)
		}
		entries += len(sh.entries)
	}
	return entries
}

func TestMemoryStore_IsBounded(t *testing.T) {
	const maxBytes = 100_000
	for _, shards := range []int64{1, 16} {
		t.Run(fmt.Sprint(shards, " shards"), func(t *testing.T) {
			s := NewMemoryStore(MemoryConfig{MaxBytes: maxBytes})
			s.shards = make([]memoryShard, shards)
			for i := range s.shards {
				s.shards[i] = memoryShard{entries: map[string]memoryEntry{}, max: maxBytes / shards}
			}
			for i := range 5000 {
				value := []byte(strings.Repeat("x", i%300))
				if err := s.Set(t.Context(), fmt.Sprint(i%2000), value, time.Hour); err != nil {
					t.Fatal(err)
				}
				if i%50 == 0 {
					s.check(t)
				}
			}
			if n := s.check(t); n < maxBytes/(300+entryOverhead)/2 {
				t.Errorf("%d entries, want the store near its bound", n)
			}
		})
	}
}

func TestMemoryStore_EvictsWhatExpiresFirst(t *testing.T) {
	s := NewMemoryStore(MemoryConfig{MaxBytes: 5 * entrySize("a", nil)}) // fewer than a sample
	for i, hours := range []int{5, 1, 4, 2, 3} {
		if err := s.Set(t.Context(), fmt.Sprint(i), nil, time.Duration(hours)*time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct{ write, gone string }{{"a", "1"}, {"b", "3"}} {
		if err := s.Set(t.Context(), step.write, nil, 10*time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, found, _ := s.Get(t.Context(), step.gone); found || s.check(t) != 5 {
			t.Errorf("after writing %s, %s is there", step.write, step.gone)
		}
	}
}

func TestMemoryStore_WritesRemoveExpiredEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewMemoryStore(MemoryConfig{MaxBytes: 1 << 20})
		for i := range 1000 {
			_ = s.Set(t.Context(), fmt.Sprint("old", i), nil, time.Minute)
		}
		time.Sleep(time.Hour)
		for i := range 3000 {
			_ = s.Set(t.Context(), fmt.Sprint("new", i%10), nil, time.Hour)
		}
		if n := s.check(t); n > 100 {
			t.Errorf("%d entries, want the thousand expired ones gone", n)
		}
		_ = s.Set(t.Context(), "short", nil, time.Minute)
		time.Sleep(2 * time.Minute)
		before := s.check(t)
		if _, found, _ := s.Get(t.Context(), "short"); found || s.check(t) >= before {
			t.Error("a read left the expired entry in place")
		}
	})
}

func TestMemoryStore_AnEntryThatDoesNotFit(t *testing.T) {
	s := NewMemoryStore(MemoryConfig{MaxBytes: 1000})
	_ = s.Set(t.Context(), "other", nil, time.Hour)
	_ = s.Set(t.Context(), "a", []byte("old"), time.Hour)
	if err := s.Set(t.Context(), "a", make([]byte, 1000), time.Hour); err == nil || !strings.Contains(err.Error(), "MaxBytes") {
		t.Errorf("Set() = %v", err)
	}
	if _, found, _ := s.Get(t.Context(), "a"); found {
		t.Error("the old value stayed")
	}
	if _, found, _ := s.Get(t.Context(), "other"); !found {
		t.Error("another entry was removed for one that does not fit")
	}
}

func TestMemoryStore_ClearAndDefaults(t *testing.T) {
	s := NewMemoryStore()
	if len(s.shards) != maxShards || s.shards[0].max != DefaultMemoryMaxBytes/maxShards {
		t.Errorf("%d shards of %d bytes", len(s.shards), s.shards[0].max)
	}
	for i := range 100 {
		_ = s.Set(context.Background(), fmt.Sprint(i), nil, time.Hour)
	}
	s.Clear()
	if n := s.check(t); n != 0 {
		t.Errorf("%d entries after Clear", n)
	}
}
