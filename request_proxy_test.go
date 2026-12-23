package credo_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

func TestRequestSchemeAndRealIP(t *testing.T) {
	tests := []struct {
		name           string
		trustedProxies []string
		remoteAddr     string
		headers        map[string]string
		want           string
	}{
		{
			name:       "default deny ignores forwarded headers",
			remoteAddr: "203.0.113.1:1234",
			headers: map[string]string{
				"X-Forwarded-For":   "1.1.1.1",
				"X-Forwarded-Proto": "https",
			},
			want: "http|203.0.113.1",
		},
		{
			name:           "trusted proxy accepts forwarded scheme and ip",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Forwarded-For":   "1.1.1.1",
				"X-Forwarded-Proto": "https",
			},
			want: "https|1.1.1.1",
		},
		{
			name:           "trusted chain walks from right",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Forwarded-For": "1.1.1.1, 10.0.0.2",
			},
			want: "http|1.1.1.1",
		},
		{
			name:           "all xff hops trusted uses leftmost valid",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.9:1234",
			headers: map[string]string{
				"X-Forwarded-For": "10.0.0.5, 10.0.0.3, 10.0.0.1",
			},
			want: "http|10.0.0.5",
		},
		{
			name:           "hop limit clamps long xff",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.9:1234",
			headers: map[string]string{
				"X-Forwarded-For": longRequestForwardedForChain(),
			},
			want: "http|10.0.0.1",
		},
		{
			name:           "ipv4 mapped ipv6 xff is unmapped",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Forwarded-For": "::ffff:1.1.1.1",
			},
			want: "http|1.1.1.1",
		},
		{
			name:           "invalid xff entry ends the walk",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Forwarded-For": "evil, 10.0.0.2",
			},
			want: "http|10.0.0.2",
		},
		{
			name:           "x-real-ip is not read unless named",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Real-IP": "198.51.100.20",
			},
			want: "http|10.0.0.1",
		},
		{
			name:           "empty xff and xri falls back to trusted peer",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Forwarded-For": " ",
				"X-Real-IP":       " ",
			},
			want: "http|10.0.0.1",
		},
		{
			name:           "invalid scheme header falls back",
			trustedProxies: []string{"10.0.0.0/8"},
			remoteAddr:     "10.0.0.1:1234",
			headers: map[string]string{
				"X-Forwarded-Proto": "//evil.com",
			},
			want: "http|10.0.0.1",
		},
		{
			name:           "trusted ipv6 peer",
			trustedProxies: []string{"::1/128"},
			remoteAddr:     "[::1]:1234",
			headers: map[string]string{
				"X-Forwarded-Proto": "https",
				"X-Forwarded-For":   "2001:db8::1",
			},
			want: "https|2001:db8::1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t, credo.WithTrustedProxies(tt.trustedProxies...))
			app.GET("/", func(ctx *credo.Context) error {
				return ctx.Response().Text(http.StatusOK, ctx.Request().Scheme()+"|"+ctx.Request().RealIP())
			})

			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tt.remoteAddr
			for k, v := range tt.headers {
				r.Header.Set(k, v)
			}

			app.ServeHTTP(w, r)
			if got := w.Body.String(); got != tt.want {
				t.Fatalf("response = %q, want %q", got, tt.want)
			}
		})
	}
}

func longRequestForwardedForChain() string {
	const maxForwardedForHops = 32
	hops := make([]string, maxForwardedForHops+1)
	hops[0] = "203.0.113.10"
	for i := 1; i < len(hops); i++ {
		hops[i] = "10.0.0.1"
	}
	return strings.Join(hops, ", ")
}

func TestRequestProxyMetadataCache(t *testing.T) {
	app := mustNew(t, credo.WithTrustedProxies("10.0.0.0/8"))
	app.GET("/", func(ctx *credo.Context) error {
		first := ctx.Request().Scheme() + "|" + ctx.Request().RealIP()
		ctx.Request().Header.Set("X-Forwarded-Proto", "http")
		ctx.Request().Header.Set("X-Forwarded-For", "198.51.100.99")
		second := ctx.Request().Scheme() + "|" + ctx.Request().RealIP()
		return ctx.Response().Text(http.StatusOK, first+";"+second)
	})

	first := httptest.NewRecorder()
	firstReq := httptest.NewRequest(http.MethodGet, "/", nil)
	firstReq.RemoteAddr = "10.0.0.1:1234"
	firstReq.Header.Set("X-Forwarded-Proto", "https")
	firstReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	app.ServeHTTP(first, firstReq)
	if got, want := first.Body.String(), "https|203.0.113.10;https|203.0.113.10"; got != want {
		t.Fatalf("first response = %q, want %q", got, want)
	}

	second := httptest.NewRecorder()
	secondReq := httptest.NewRequest(http.MethodGet, "/", nil)
	secondReq.RemoteAddr = "10.0.0.1:1234"
	app.ServeHTTP(second, secondReq)
	if got, want := second.Body.String(), "http|10.0.0.1;http|10.0.0.1"; got != want {
		t.Fatalf("second response = %q, want %q", got, want)
	}
}

// The option wins over the config key, and only the named header is read.
func TestNew_ClientHeaders(t *testing.T) {
	rc := newServerConfigRC(map[string]any{
		"trusted_proxies":  []string{"10.0.0.0/8"},
		"client_ip_header": "X-Real-IP",
		"scheme_header":    "X-Forwarded-Ssl",
	})
	tests := []struct {
		name string
		opts []credo.Option
		want string
	}{
		{"config", []credo.Option{credo.WithRawConfig(rc)}, "https|1.1.1.1"},
		{"option over config", []credo.Option{credo.WithRawConfig(rc),
			credo.WithClientIPHeader("Forwarded"), credo.WithSchemeHeader("Forwarded")}, "http|2.2.2.2"},
		{"default", []credo.Option{credo.WithTrustedProxies("10.0.0.0/8")}, "http|3.3.3.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t, tt.opts...)
			app.GET("/", func(ctx *credo.Context) error {
				return ctx.Response().Text(http.StatusOK, ctx.Request().Scheme()+"|"+ctx.Request().RealIP())
			})
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.1:1234"
			r.Header.Set("X-Real-IP", "1.1.1.1")
			r.Header.Set("X-Forwarded-Ssl", "on")
			r.Header.Set("Forwarded", "for=2.2.2.2;proto=http")
			r.Header.Set("X-Forwarded-For", "3.3.3.3")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if got := w.Body.String(); got != tt.want {
				t.Errorf("response = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNew_InvalidClientHeaders(t *testing.T) {
	config := func(key string) credo.Option {
		return credo.WithRawConfig(newServerConfigRC(map[string]any{key: "not a header"}))
	}
	tests := []struct {
		name string
		opt  credo.Option
		want string
	}{
		{"address config", config("client_ip_header"), `credo: invalid server config: client_ip_header "not a header" is not a header name; name the one header the proxy sets, such as X-Forwarded-For`},
		{"scheme config", config("scheme_header"), `credo: invalid server config: scheme_header "not a header" is not a header name; name the one header the proxy sets, such as X-Forwarded-Proto`},
		{"address option", credo.WithClientIPHeader("a b"), `credo: invalid server config: client_ip_header "a b" is not a header name; name the one header the proxy sets, such as X-Forwarded-For`},
		{"empty address option", credo.WithClientIPHeader(""), "credo: WithClientIPHeader: the name is empty; name the one header the proxy sets, or drop the option for X-Forwarded-For"},
		{"empty scheme option", credo.WithSchemeHeader(""), "credo: WithSchemeHeader: the name is empty; name the one header the proxy sets, or drop the option for X-Forwarded-Proto"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := credo.New(tt.opt); err == nil || err.Error() != tt.want {
				t.Errorf("New() error = %v, want %q", err, tt.want)
			}
		})
	}
}

// A peer behind a Unix socket has no address of its own: "unix" trusts it.
func TestRealIP_UnixSocket(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts []credo.Option
		want string
	}{
		{"trusted", []credo.Option{credo.WithTrustedProxies("unix")}, "https|203.0.113.10"},
		{"not trusted", nil, "http|@"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := mustNew(t, tt.opts...)
			app.GET("/", func(ctx *credo.Context) error {
				return ctx.Response().Text(http.StatusOK, ctx.Request().Scheme()+"|"+ctx.Request().RealIP())
			})
			dir, err := os.MkdirTemp("", "credo") // a socket path is limited to about 100 bytes
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			path := filepath.Join(dir, "app.sock")
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
			if err != nil {
				t.Skipf("Unix sockets are not available: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			served := make(chan error, 1)
			go func() { served <- app.ServeContext(ctx, l) }()
			t.Cleanup(func() {
				cancel()
				if serveErr := <-served; serveErr != nil {
					t.Errorf("ServeContext: %v", serveErr)
				}
			})

			client := &http.Client{Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", path)
				},
			}}
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://app/", nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("X-Forwarded-For", "203.0.113.10")
			r.Header.Set("X-Forwarded-Proto", "https")
			resp, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != tt.want {
				t.Errorf("response = %q, %v; want %q", body, err, tt.want)
			}
		})
	}
}
