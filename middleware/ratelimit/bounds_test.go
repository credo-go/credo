package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sethvargo/go-limiter"

	"github.com/credo-go/credo"
)

func (s *inMemoryRateLimitStore) keys() int {
	n := 0
	for i := range s.shards {
		n += len(s.shards[i].buckets)
	}
	return n
}

func take(t *testing.T, store limiter.Store, key string) bool {
	t.Helper()
	_, _, _, ok, err := store.Take(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestInMemoryRateLimitStore_MaxKeys(t *testing.T) {
	for _, maxKeys := range []int{1, 3, 16, 100, 1000} {
		store := newInMemoryRateLimitStore(5, time.Hour, maxKeys).(*inMemoryRateLimitStore)
		for i := range 5000 {
			take(t, store, "key-"+strconv.Itoa(i))
		}
		if got := store.keys(); got != maxKeys {
			t.Errorf("MaxKeys %d: the store holds %d keys", maxKeys, got)
		}
		if err := store.Set(t.Context(), "set", 1, time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := store.keys(); got != maxKeys {
			t.Errorf("MaxKeys %d: the store holds %d keys after Set", maxKeys, got)
		}
	}
}

// A flood of new keys must not give a client that spent its budget a new one.
func TestInMemoryRateLimitStore_ExhaustedKeySurvivesFlood(t *testing.T) {
	store := newInMemoryRateLimitStore(3, time.Hour, 200)
	for range 3 {
		take(t, store, "exhausted")
	}
	for i := range 20_000 {
		take(t, store, "flood-"+strconv.Itoa(i))
	}
	if take(t, store, "exhausted") {
		t.Error("the exhausted key has a new budget after the flood")
	}
}

// A bucket whose interval ended is worth nothing, however much it spent.
func TestInMemoryRateLimitStore_EvictsExpiredFirst(t *testing.T) {
	store := newInMemoryRateLimitStore(2, time.Hour, 2).(*inMemoryRateLimitStore)
	sh := &store.shards[0]
	now := time.Now().UTC()
	sh.maxKeys = 2
	sh.buckets = map[string]*rateLimitBucket{
		"expired": {tokens: 2, remaining: 0, resetAt: now.Add(-time.Second), interval: time.Hour},
		"spent":   {tokens: 2, remaining: 1, resetAt: now.Add(time.Hour), interval: time.Hour},
	}
	sh.insertLocked("new", &rateLimitBucket{tokens: 2, remaining: 2, resetAt: now.Add(time.Hour)}, now)
	if _, ok := sh.buckets["expired"]; ok || len(sh.buckets) != 2 {
		t.Errorf("buckets = %v, want the expired one gone", sh.buckets)
	}
}

func TestInMemoryRateLimitStore_LongKeys(t *testing.T) {
	store := newInMemoryRateLimitStore(1, time.Hour, defaultMaxKeys).(*inMemoryRateLimitStore)
	long := strings.Repeat("k", 64<<10)
	for _, key := range []string{long + "a", long + "b", long[:maxKeyBytes], long[:maxKeyBytes+1]} {
		if !take(t, store, key) {
			t.Errorf("a key of %d bytes shares another key's budget", len(key))
		}
		if take(t, store, key) {
			t.Errorf("a key of %d bytes has a new budget on its second use", len(key))
		}
	}
	for i := range store.shards {
		for key := range store.shards[i].buckets {
			if len(key) > maxKeyBytes {
				t.Errorf("the store keeps a key of %d bytes", len(key))
			}
		}
	}
}

// The memory of a full store stays under 40 MB, whatever the keys.
func TestInMemoryRateLimitStore_Memory(t *testing.T) {
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	store := newInMemoryRateLimitStore(60, time.Hour, defaultMaxKeys)
	suffix := strings.Repeat("x", 100)
	for i := range 3 * defaultMaxKeys {
		take(t, store, strconv.Itoa(i)+suffix)
	}
	used := heap() - before
	runtime.KeepAlive(store)
	t.Logf("%d keys: %.1f MB", defaultMaxKeys, float64(used)/1e6)
	if used > 40e6 {
		t.Errorf("a full store holds %d bytes", used)
	}
}

func TestKeyFromContext_Networks(t *testing.T) {
	tests := []struct{ remoteAddr, want string }{
		{"192.0.2.1:9000", "192.0.2.1"},
		{"[::ffff:192.0.2.1]:9000", "192.0.2.1"},
		{"[2001:db8:1:2:3:4:5:6]:9000", "2001:db8:1:2::/64"},
		{"[2001:db8:1:2::1]:9000", "2001:db8:1:2::/64"},
		{"[2001:db8:1:3::1]:9000", "2001:db8:1:3::/64"},
		{"[::1]:9000", "::/64"},
	}
	for _, tt := range tests {
		got, err := keyFromContext(credo.NewContext(httptest.NewRecorder(), httptestRequest(tt.remoteAddr)))
		if err != nil || got != tt.want {
			t.Errorf("key for %s = %q, %v; want %q", tt.remoteAddr, got, err, tt.want)
		}
	}
}

func TestKeyFromContext_NoAddress(t *testing.T) {
	_, err := keyFromContext(credo.NewContext(httptest.NewRecorder(), httptestRequest("@")))
	const want = `the client address "@" is not an IP address; behind a proxy that connects through a Unix socket, ` +
		`trust it with credo.WithTrustedProxies("unix"), else set Config.KeyFunc`
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestMiddleware_NegativeMaxKeysPanics(t *testing.T) {
	const want = "ratelimit: Middleware: Config.MaxKeys is -1; it must be positive, or 0 for the default of 100000"
	defer func() {
		if got := recover(); got != want {
			t.Errorf("panic = %v, want %q", got, want)
		}
	}()
	Middleware(Config{MaxKeys: -1})
}

// MaxKeys, like Tokens, sizes the default store and leaves a custom one alone.
func TestMiddleware_CustomStoreIgnoresMaxKeys(t *testing.T) {
	store := newInMemoryRateLimitStore(1, time.Hour, 50).(*inMemoryRateLimitStore)
	h := Middleware(Config{Store: store, MaxKeys: 1})(func(c *credo.Context) error {
		return c.Response().NoContent(http.StatusNoContent)
	})
	for i := range 20 {
		c := credo.NewContext(httptest.NewRecorder(), httptestRequest("192.0.2."+strconv.Itoa(i)+":1"))
		if err := h(c); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.keys(); got != 20 {
		t.Errorf("the custom store holds %d keys, want 20", got)
	}
}
