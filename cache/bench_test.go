package cache_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/credo-go/credo/cache"
)

type benchSmall struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Admin bool   `json:"admin"`
}

type benchLarge struct {
	benchSmall
	Address map[string]string `json:"address"`
	Tags    []string          `json:"tags"`
	Bio     string            `json:"bio"`
}

func newBenchSmall(i int) benchSmall {
	return benchSmall{ID: int64(i), Name: "Ada Lovelace", Email: "ada@example.com"}
}

// newBenchLarge is about 1 KiB of JSON.
func newBenchLarge() benchLarge {
	return benchLarge{
		benchSmall: newBenchSmall(1),
		Address:    map[string]string{"street": "12 St James's Square", "city": "London", "zip": "SW1Y 4JH", "country": "GB"},
		Tags:       []string{"mathematics", "analysis", "engines", "poetry", "translation"},
		Bio:        strings.Repeat("A sentence of a biography. ", 28),
	}
}

func newBenchList() []benchSmall {
	list := make([]benchSmall, 100)
	for i := range list {
		list[i] = newBenchSmall(i)
	}
	return list
}

// BenchmarkHit is the cost of a hit on the in-memory store, beside a read of
// a typed map behind a lock.
func BenchmarkHit(b *testing.B) {
	b.Run("small", func(b *testing.B) { benchHit(b, newBenchSmall(1)) })
	b.Run("1KiB", func(b *testing.B) { benchHit(b, newBenchLarge()) })
	b.Run("list100", func(b *testing.B) { benchHit(b, newBenchList()) })
}

func benchHit[T any](b *testing.B, v T) {
	b.Run("cache", func(b *testing.B) {
		c := cache.New[T](cache.NewMemoryStore(), "bench", time.Hour)
		if err := c.Set(b.Context(), "1", v); err != nil {
			b.Fatal(err)
		}
		load := func(context.Context) (T, error) { b.Error("a miss"); return v, nil }
		b.ReportAllocs()
		for b.Loop() {
			if _, err := c.GetOrLoad(b.Context(), "1", load); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("map", func(b *testing.B) {
		var mu sync.RWMutex
		m := map[string]T{"1": v}
		b.ReportAllocs()
		for b.Loop() {
			mu.RLock()
			_ = m["1"]
			mu.RUnlock()
		}
	})
}

// BenchmarkMemoryStore_Full writes to a store at its bound.
func BenchmarkMemoryStore_Full(b *testing.B) {
	s := cache.NewMemoryStore(cache.MemoryConfig{MaxBytes: 4 << 20})
	value := make([]byte, 200)
	keys := make([]string, 50_000)
	for i := range keys {
		keys[i] = fmt.Sprint("key", i)
		_ = s.Set(b.Context(), keys[i], value, time.Hour)
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		_ = s.Set(b.Context(), keys[i%len(keys)], value, time.Hour)
	}
}
