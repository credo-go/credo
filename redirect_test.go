package credo_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// TestApp_WithHTTPRedirect_RequiresTLS verifies that WithHTTPRedirect without
// any TLS source fails fast at preflight — redirecting to an HTTPS server that
// does not exist is a configuration error — and rolls the state back to
// building.
func TestApp_WithHTTPRedirect_RequiresTLS(t *testing.T) {
	app := mustNew(t, credo.WithAddr("127.0.0.1", 0),
		credo.WithHTTPRedirect("127.0.0.1:0"))
	app.GET("/ping", pongHandler)

	if err := app.RunContext(t.Context()); err == nil {
		t.Fatal("WithHTTPRedirect without TLS should fail at preflight")
	}
	if got := app.State(); got != "building" {
		t.Errorf("State() = %q after preflight failure, want building", got)
	}
}

// TestApp_WithHTTPRedirect_RedirectsToHTTPS verifies the redirect listener
// permanently redirects to the HTTPS equivalent on the bound TLS port: 301 for
// GET/HEAD, 308 for other methods, preserving path and query.
func TestApp_WithHTTPRedirect_RedirectsToHTTPS(t *testing.T) {
	certFile, keyFile := generateSelfSignedCert(t)
	_, _, redirectAddr := freePort(t)

	app := mustNew(t, credo.WithAddr("127.0.0.1", 0),
		credo.WithTLSFiles(certFile, keyFile),
		credo.WithHTTPRedirect(redirectAddr))
	app.GET("/ping", pongHandler)

	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- app.RunContext(ctx) }()
	waitRunning(t, app)

	_, tlsPort, err := net.SplitHostPort(app.Addr().String())
	if err != nil {
		t.Fatalf("split TLS addr: %v", err)
	}

	// A client that does not follow redirects, so the 3xx is observable.
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	cases := []struct {
		name       string
		method     string
		wantStatus int
	}{
		{"GET", http.MethodGet, http.StatusMovedPermanently},
		{"HEAD", http.MethodHead, http.StatusMovedPermanently},
		{"POST", http.MethodPost, http.StatusPermanentRedirect},
		{"PUT", http.MethodPut, http.StatusPermanentRedirect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, "http://"+redirectAddr+"/path?q=1", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("redirect request failed: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			want := "https://127.0.0.1:" + tlsPort + "/path?q=1"
			if got := resp.Header.Get("Location"); got != want {
				t.Errorf("Location = %q, want %q", got, want)
			}
		})
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("RunContext() returned error: %v", err)
	}
}

// TestApp_WithHTTPRedirect_ListenFailure_RollsBackState verifies that a failure
// to bind the redirect listener (here: the port is already in use) is a
// pre-session failure — the main listener is torn down and the state rolls back
// to building, free to run again.
func TestApp_WithHTTPRedirect_ListenFailure_RollsBackState(t *testing.T) {
	certFile, keyFile := generateSelfSignedCert(t)

	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	app := mustNew(t, credo.WithAddr("127.0.0.1", 0),
		credo.WithTLSFiles(certFile, keyFile),
		credo.WithHTTPRedirect(occupied.Addr().String()))
	app.GET("/ping", pongHandler)

	if err := app.RunContext(t.Context()); err == nil {
		t.Fatal("redirect listen on an occupied port should fail")
	}
	if app.IsRunning() {
		t.Error("server should not be running after a redirect listen failure")
	}
	if got := app.State(); got != "building" {
		t.Errorf("State() = %q after redirect listen failure, want building", got)
	}
}

// serveRedirect runs app with a redirect listener and returns its address, the
// function that starts the drain, and the channel RunContext's result arrives
// on.
func serveRedirect(t *testing.T, opts ...credo.Option) (addr string, drain func(), done <-chan error) {
	t.Helper()
	certFile, keyFile := generateSelfSignedCert(t)
	_, _, addr = freePort(t)
	app := mustNew(t, append(opts, credo.WithAddr("127.0.0.1", 0),
		credo.WithTLSFiles(certFile, keyFile), credo.WithHTTPRedirect(addr))...)
	app.GET("/ping", pongHandler)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() { result <- app.RunContext(ctx) }()
	waitRunning(t, app)
	return addr, cancel, result
}

// The redirect listener answers one request per connection and closes it, so
// no client keeps one open without asking for something.
func TestApp_WithHTTPRedirect_ClosesAfterTheResponse(t *testing.T) {
	addr, _, _ := serveRedirect(t)
	for name, request := range map[string]string{
		"HTTP/1.1":                "GET /p HTTP/1.1\r\nHost: a.test\r\n\r\n",
		"HTTP/1.1 keep-alive":     "GET /p HTTP/1.1\r\nHost: a.test\r\nConnection: keep-alive\r\n\r\n",
		"HTTP/1.0":                "GET /p HTTP/1.0\r\nHost: a.test\r\n\r\n",
		"HTTP/1.0 keep-alive":     "GET /p HTTP/1.0\r\nHost: a.test\r\nConnection: keep-alive\r\n\r\n",
		"a second one in the row": "GET /p HTTP/1.1\r\nHost: a.test\r\n\r\nGET /q HTTP/1.1\r\nHost: a.test\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err = io.WriteString(conn, request); err != nil {
				t.Fatal(err)
			}
			r := bufio.NewReader(conn)
			resp, err := http.ReadResponse(r, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusMovedPermanently {
				t.Errorf("status = %d, want 301", resp.StatusCode)
			}
			if _, err := io.Copy(io.Discard, r); err != nil {
				if errors.Is(err, os.ErrDeadlineExceeded) {
					t.Error("the connection stayed open after the response")
				}
			}
		})
	}
}

// A client that stalls on the redirect listener holds its drain for a second,
// and closing its connection is no failure of the shutdown.
func TestApp_WithHTTPRedirect_StalledClientDoesNotHoldTheDrain(t *testing.T) {
	for name, partial := range map[string]string{
		"half a header": "GET /p HTTP/1.1\r\nHost: a",
		"no body":       "POST /p HTTP/1.1\r\nHost: a.test\r\nContent-Length: 10\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			addr, drain, done := serveRedirect(t, credo.WithShutdownTimeout(20*time.Second))
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, partial); err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond) // let the server read it
			began := time.Now()
			drain()
			if err := drainResult(t, done, 10*time.Second); err != nil {
				t.Errorf("RunContext = %v, want nil", err)
			}
			if took := time.Since(began); took > 4*time.Second {
				t.Errorf("the drain took %v, want about one second", took)
			}
		})
	}
}
