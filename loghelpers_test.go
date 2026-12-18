package credo_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// jsonLogApp builds an App whose logger writes JSON at Debug into the
// returned buffer, with the request ID feature installed.
func jsonLogApp(t *testing.T, opts ...credo.Option) (*credo.App, *syncBuffer) {
	t.Helper()
	out := &syncBuffer{}
	h := slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})
	app := mustNew(t, append([]credo.Option{credo.WithLogger(slog.New(h))}, opts...)...)
	app.UseRequestID()
	return app, out
}

// serveWithID runs one GET of path through app.ServeHTTP, with requestID as
// its incoming request ID when it is not empty.
func serveWithID(t *testing.T, app *credo.App, path, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if requestID != "" {
		r.Header.Set("X-Request-Id", requestID)
	}
	app.ServeHTTP(w, r)
	return w
}

// jsonRecord is one JSON log record: its text and its decoded root.
type jsonRecord struct {
	raw  string
	root map[string]any
}

// recordsOf returns the JSON records of out whose message is msg.
func recordsOf(t *testing.T, out, msg string) []jsonRecord {
	t.Helper()
	var got []jsonRecord
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if m["msg"] == msg {
			got = append(got, jsonRecord{raw: line, root: m})
		}
	}
	return got
}

// recordOf returns the one JSON record of out whose message is msg.
func recordOf(t *testing.T, out, msg string) jsonRecord {
	t.Helper()
	got := recordsOf(t, out, msg)
	if len(got) != 1 {
		t.Fatalf("records %q = %d, want 1; output:\n%s", msg, len(got), out)
	}
	return got[0]
}

// rootKeyCount counts the occurrences of key among the root keys of a JSON
// object, repeats included (json.Unmarshal keeps the last).
func rootKeyCount(t *testing.T, raw, key string) int {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	depth, n := 0, 0
	expectKey := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return n
		}
		if err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				depth++
				expectKey = true
			case '[':
				depth++
			case '}', ']':
				depth--
				expectKey = depth >= 1
			}
			continue
		case string:
			if depth == 1 && expectKey {
				if v == key {
					n++
				}
				expectKey = false
				continue
			}
		}
		if depth == 1 {
			expectKey = true
		}
	}
}

// requireKeysOnce fails when a root key of the record appears more than once.
func requireKeysOnce(t *testing.T, r jsonRecord) {
	t.Helper()
	for k := range r.root {
		if n := rootKeyCount(t, r.raw, k); n != 1 {
			t.Errorf("root key %q appears %d times in %s", k, n, r.raw)
		}
	}
}

// keySet collects the attribute keys a handler saw.
type keySet struct {
	mu sync.Mutex
	m  map[string]bool
}

func (s *keySet) add(k string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]bool{}
	}
	s.m[k] = true
}

func (s *keySet) has(k string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}

func (s *keySet) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.m))
	for k := range s.m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// seeingHandler is a wrap such as an observability module installs: it
// records the keys of the attributes that reach it, through WithAttrs or on
// the record, and passes everything on.
type seeingHandler struct {
	inner slog.Handler
	seen  *keySet
}

func (h *seeingHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.inner.Enabled(ctx, l)
}

func (h *seeingHandler) Handle(ctx context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool { h.seen.add(a.Key); return true })
	return h.inner.Handle(ctx, r)
}

func (h *seeingHandler) WithAttrs(as []slog.Attr) slog.Handler {
	for _, a := range as {
		h.seen.add(a.Key)
	}
	return &seeingHandler{inner: h.inner.WithAttrs(as), seen: h.seen}
}

func (h *seeingHandler) WithGroup(name string) slog.Handler {
	return &seeingHandler{inner: h.inner.WithGroup(name), seen: h.seen}
}

// lineWith returns the first line of text that contains needle.
func lineWith(text, needle string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

// serveManaged serves app with ServeContext on a loopback listener, the
// App's managed server, and returns its base URL; the server stops when the
// test ends.
func serveManaged(t *testing.T, app *credo.App) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.ServeContext(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("ServeContext did not return")
		}
	})
	url := "http://" + l.Addr().String()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if app.Addr() != nil {
			return url
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the server did not start")
	return ""
}

// getManaged runs one GET of url+path against a managed server, with
// requestID as its incoming request ID when it is not empty.
func getManaged(t *testing.T, url, path, requestID string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

// skipAllocationCountUnderRace skips a test that pins an allocation count the
// race detector changes: under it sync.Pool drops a quarter of what is put
// back, so a slog handler allocates its buffers again. The count is pinned by
// the run without the detector.
func skipAllocationCountUnderRace(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("allocation counts are not the product's under the race detector")
	}
}
