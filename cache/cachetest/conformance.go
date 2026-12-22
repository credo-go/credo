package cachetest

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/credo-go/credo/cache"
)

// TestStore checks the contract of [cache.Store]. newStore returns a store
// whose keys no other test uses; it is called once per subtest. The check of
// the time to live takes at least a tenth of a second of real time.
func TestStore(t *testing.T, newStore func(t *testing.T) cache.Store) {
	t.Helper()
	const long = time.Hour

	want := func(t *testing.T, s cache.Store, key string, value []byte) {
		t.Helper()
		got, found, err := s.Get(t.Context(), key)
		if err != nil || !found || !bytes.Equal(got, value) {
			t.Fatalf("Get(%q) = %q, %v, %v; want %q", key, got, found, err, value)
		}
	}
	wantMiss := func(t *testing.T, s cache.Store, key string) {
		t.Helper()
		if got, found, err := s.Get(t.Context(), key); got != nil || found || err != nil {
			t.Fatalf("Get(%q) = %q, %v, %v; want nil, false, nil", key, got, found, err)
		}
	}
	set := func(t *testing.T, s cache.Store, key string, value []byte, ttl time.Duration) {
		t.Helper()
		if err := s.Set(t.Context(), key, value, ttl); err != nil {
			t.Fatalf("Set(%q) = %v", key, err)
		}
	}

	t.Run("a miss is no error", func(t *testing.T) {
		wantMiss(t, newStore(t), "absent")
	})

	t.Run("a write is read back and replaced", func(t *testing.T) {
		s := newStore(t)
		set(t, s, "a:1", []byte("one"), long)
		set(t, s, "a:2", []byte{0, 0xff, '\n'}, long)
		want(t, s, "a:1", []byte("one"))
		want(t, s, "a:2", []byte{0, 0xff, '\n'})
		set(t, s, "a:1", []byte("another"), long)
		want(t, s, "a:1", []byte("another"))
	})

	t.Run("an empty value is a value", func(t *testing.T) {
		s := newStore(t)
		set(t, s, "empty", []byte{}, long)
		want(t, s, "empty", nil)
	})

	t.Run("a delete removes one key", func(t *testing.T) {
		s := newStore(t)
		set(t, s, "a", []byte("a"), long)
		set(t, s, "ab", []byte("ab"), long)
		for range 2 { // the second time the key is absent
			if err := s.Delete(t.Context(), "a"); err != nil {
				t.Fatalf("Delete() = %v", err)
			}
			wantMiss(t, s, "a")
		}
		want(t, s, "ab", []byte("ab"))
	})

	t.Run("an entry expires", func(t *testing.T) {
		s := newStore(t)
		set(t, s, "long", []byte("x"), long)
		set(t, s, "extended", []byte("x"), 100*time.Millisecond)
		set(t, s, "extended", []byte("x"), long)
		set(t, s, "short", []byte("x"), 100*time.Millisecond)
		// A store may keep whole seconds.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			_, found, err := s.Get(t.Context(), "short")
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("an entry of 100ms is there after five seconds")
			}
		}
		wantMiss(t, s, "short")
		want(t, s, "long", []byte("x"))
		want(t, s, "extended", []byte("x"))
	})

	t.Run("a time to live that is not positive is an error", func(t *testing.T) {
		s := newStore(t)
		for _, ttl := range []time.Duration{0, -time.Second} {
			if err := s.Set(t.Context(), "a", []byte("x"), ttl); err == nil {
				t.Errorf("Set with a time to live of %s succeeded", ttl)
			}
		}
	})

	t.Run("the bytes are the caller's", func(t *testing.T) {
		s := newStore(t)
		in := []byte("value")
		set(t, s, "a", in, long)
		in[0] = 'X'
		want(t, s, "a", []byte("value"))
		out, _, err := s.Get(t.Context(), "a")
		if err != nil {
			t.Fatal(err)
		}
		out[0] = 'Y'
		_ = append(out, "more"...)
		want(t, s, "a", []byte("value"))
	})

	t.Run("concurrent use", func(t *testing.T) {
		s := newStore(t)
		var wg sync.WaitGroup
		for worker := range 8 {
			wg.Go(func() {
				for i := range 50 {
					key := fmt.Sprint("shared", i%5)
					own := fmt.Sprint("own", worker)
					value := []byte(fmt.Sprint(worker, "-", i))
					if err := s.Set(t.Context(), own, value, long); err != nil {
						t.Error(err)
					}
					if got, found, err := s.Get(t.Context(), own); err != nil || !found || !bytes.Equal(got, value) {
						t.Errorf("Get(%q) = %q, %v, %v; want %q", own, got, found, err, value)
					}
					if err := s.Set(t.Context(), key, value, long); err != nil {
						t.Error(err)
					}
					if _, _, err := s.Get(t.Context(), key); err != nil {
						t.Error(err)
					}
					if err := s.Delete(t.Context(), key); err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
	})
}
