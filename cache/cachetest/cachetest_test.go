package cachetest_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/cache/cachetest"
)

func TestMemoryStore(t *testing.T) {
	cachetest.TestStore(t, func(*testing.T) cache.Store { return cache.NewMemoryStore() })
}

func TestFaultStore(t *testing.T) {
	t.Run("conformance", func(t *testing.T) {
		cachetest.TestStore(t, func(*testing.T) cache.Store {
			return cachetest.NewFaultStore(cache.NewMemoryStore())
		})
	})

	t.Run("fails on demand", func(t *testing.T) {
		s := cachetest.NewFaultStore(cache.NewMemoryStore())
		down := errors.New("down")
		s.Fail(down, cachetest.OpSet)
		if err := s.Set(t.Context(), "a", nil, time.Hour); !errors.Is(err, down) {
			t.Errorf("Set() = %v", err)
		}
		if err := s.Delete(t.Context(), "a"); err != nil {
			t.Errorf("Delete() = %v", err)
		}
		s.Fail(down)
		if _, _, err := s.Get(t.Context(), "a"); !errors.Is(err, down) {
			t.Errorf("Get() = %v", err)
		}
		if err := s.Delete(t.Context(), "a"); !errors.Is(err, down) {
			t.Errorf("Delete() = %v", err)
		}
		s.Fail(nil)
		if _, _, err := s.Get(t.Context(), "a"); err != nil {
			t.Errorf("Get() = %v after the fault ended", err)
		}
		if n := s.Calls(cachetest.OpGet); n != 2 {
			t.Errorf("Calls(get) = %d, want 2", n)
		}
	})

	t.Run("delays on demand", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := cachetest.NewFaultStore(cache.NewMemoryStore())
			s.Delay(time.Second, cachetest.OpGet)
			began := time.Now()
			if _, _, err := s.Get(t.Context(), "a"); err != nil || time.Since(began) != time.Second {
				t.Errorf("Get() = %v after %s", err, time.Since(began))
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
			defer cancel()
			if _, _, err := s.Get(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Get() = %v, want the context's error", err)
			}
		})
	})
}
