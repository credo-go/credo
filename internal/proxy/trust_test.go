package proxy

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"testing"
)

func mustTrust(t *testing.T, clientIPHeader, schemeHeader string, peers ...string) *Trust {
	t.Helper()
	trust, err := NewTrust(peers, clientIPHeader, schemeHeader)
	if err != nil {
		t.Fatal(err)
	}
	return trust
}

func TestNewTrust_Errors(t *testing.T) {
	tests := []struct {
		name             string
		peers            []string
		ipHeader, scheme string
		want             string
	}{
		{"not a range", []string{"not-cidr"}, "", "", `trusted_proxies entry "not-cidr" is neither a CIDR range such as 10.0.0.0/8 nor "unix"`},
		{"address without a prefix", []string{"10.0.0.1"}, "", "", `trusted_proxies entry "10.0.0.1" is neither`},
		{"empty entry", []string{" "}, "", "", "trusted_proxies has an empty entry; give a CIDR range"},
		{"space in the address header", nil, "X Real IP", "", `client_ip_header "X Real IP" is not a header name; name the one header the proxy sets, such as X-Forwarded-For`},
		{"list as the address header", nil, "X-Real-IP,Forwarded", "", "client_ip_header"},
		{"colon in the scheme header", nil, "", "X-Forwarded-Proto:", `scheme_header "X-Forwarded-Proto:" is not a header name; name the one header the proxy sets, such as X-Forwarded-Proto`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewTrust(tt.peers, tt.ipHeader, tt.scheme)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewTrust error = %v, want %q", err, tt.want)
			}
		})
	}
	if _, err := NewTrust([]string{"10.0.0.0/8", " 127.0.0.1/32 ", "unix"}, "x-real-ip", "forwarded"); err != nil {
		t.Errorf("NewTrust: %v", err)
	}
}

func TestRemoteAddrIP(t *testing.T) {
	tests := []struct {
		remoteAddr string
		want       string
		wantOK     bool
	}{
		{"203.0.113.1:1234", "203.0.113.1", true},
		{"[::1]:1234", "::1", true},
		{"::1", "::1", true},
		{"[fe80::1%eth0]:1234", "fe80::1", true},
		{"[::ffff:10.0.0.1]:80", "10.0.0.1", true},
		{"client-name", "client-name", false},
		{"@", "@", false},
		{"", "", false},
	}
	for _, tt := range tests {
		if _, got, ok := RemoteAddrIP(tt.remoteAddr); got != tt.want || ok != tt.wantOK {
			t.Errorf("RemoteAddrIP(%q) = %q, %v; want %q, %v", tt.remoteAddr, got, ok, tt.want, tt.wantOK)
		}
	}
}

// Every request carries forged values in the headers the App does not name.
func TestRealIP(t *testing.T) {
	const (
		peer   = "10.0.0.1"
		forged = "6.6.6.6"
	)
	hops := func(n int) string { return strings.Repeat("10.0.0.2, ", n-1) + "10.0.0.2" }

	tests := []struct {
		name   string
		header string
		values []string
		want   string
	}{
		{"xff single", "", []string{"1.1.1.1"}, "1.1.1.1"},
		{"xff skips trusted hops", "", []string{"1.1.1.1, 10.0.0.2,10.0.0.3"}, "1.1.1.1"},
		{"xff stops at the first untrusted hop", "", []string{"6.6.6.6, 1.1.1.1, 10.0.0.2"}, "1.1.1.1"},
		{"xff all trusted is the leftmost", "", []string{"10.0.0.5, 10.0.0.3"}, "10.0.0.5"},
		{"xff lines are one list", "", []string{"6.6.6.6", "1.1.1.1", "10.0.0.2"}, "1.1.1.1"},
		{"xff with a port", "", []string{"6.6.6.6, 1.1.1.1:51234"}, "1.1.1.1"},
		{"xff ipv6 with a port", "", []string{"6.6.6.6, [2001:db8::1]:51234"}, "2001:db8::1"},
		{"xff ipv6 in brackets", "", []string{"[2001:db8::1]"}, "2001:db8::1"},
		{"xff mapped address", "", []string{"::ffff:1.1.1.1"}, "1.1.1.1"},
		{"xff zone is removed", "", []string{"fe80::1%any-text"}, "fe80::1"},
		{"xff no address ends the walk", "", []string{"6.6.6.6, unknown"}, peer},
		{"xff no address behind a trusted hop", "", []string{"6.6.6.6, unknown, 10.0.0.2"}, "10.0.0.2"},
		{"xff empty entries", "", []string{"1.1.1.1, , ", ","}, "1.1.1.1"},
		{"xff blank", "", []string{" "}, peer},
		{"xff absent", "", nil, peer},
		{"xff 32 hops", "", []string{"1.1.1.1, " + hops(31)}, "1.1.1.1"},
		{"xff 33 hops", "", []string{"1.1.1.1, " + hops(32)}, "10.0.0.2"},

		{"forwarded single", "Forwarded", []string{"for=1.1.1.1;proto=https"}, "1.1.1.1"},
		{"forwarded skips trusted hops", "forwarded", []string{"for=6.6.6.6, for=1.1.1.1;by=10.0.0.9, for=10.0.0.2"}, "1.1.1.1"},
		{"forwarded lines are one list", "Forwarded", []string{"for=6.6.6.6", "For=1.1.1.1"}, "1.1.1.1"},
		{"forwarded quoted ipv6 and port", "Forwarded", []string{`for="[2001:db8::17]:4711"`}, "2001:db8::17"},
		{"forwarded ipv6 without quotes", "Forwarded", []string{"for=[2001:db8::17]"}, "2001:db8::17"},
		{"forwarded obfuscated node ends the walk", "Forwarded", []string{"for=6.6.6.6, for=_hidden"}, peer},
		{"forwarded unknown node ends the walk", "Forwarded", []string{"for=6.6.6.6, for=unknown, for=10.0.0.2"}, "10.0.0.2"},
		{"forwarded element without for ends the walk", "Forwarded", []string{"for=6.6.6.6, proto=https"}, peer},
		{"forwarded quoted commas are text", "Forwarded", []string{`host="a, for=6.6.6.6";for=1.1.1.1`}, "1.1.1.1"},
		{"forwarded quoted pair in quotes", "Forwarded", []string{`for=1.1.1.1;host="a\",for=6.6.6.6"`}, "1.1.1.1"},
		{"forwarded open quote", "Forwarded", []string{`for=6.6.6.6, for="1.1.1.1`}, peer},
		{"forwarded client's malformed line", "Forwarded", []string{`for="`, "for=1.1.1.1"}, "1.1.1.1"},
		{"forwarded malformed line of the proxy", "Forwarded", []string{"for=6.6.6.6", "for==;"}, peer},
		{"forwarded for given twice", "Forwarded", []string{"for=6.6.6.6;for=1.1.1.1"}, peer},
		{"forwarded no pair", "Forwarded", []string{"1.1.1.1"}, peer},
		{"forwarded text after a quoted value", "Forwarded", []string{`for="1.1.1.1"x`}, peer},
		{"forwarded empty value", "Forwarded", []string{"for="}, peer},
		{"forwarded empty elements", "Forwarded", []string{", for=1.1.1.1 ; proto=http ,;,"}, "1.1.1.1"},
		{"forwarded 33 hops", "Forwarded", []string{"for=1.1.1.1, " + strings.ReplaceAll(hops(32), "10.", "for=10.")}, "10.0.0.2"},

		{"single address", "X-Real-IP", []string{" 1.1.1.1 "}, "1.1.1.1"},
		{"single address with a port", "x-real-ip", []string{"1.1.1.1:80"}, "1.1.1.1"},
		{"single trusted address", "X-Real-IP", []string{"10.0.0.7"}, "10.0.0.7"},
		{"single address sent twice", "X-Real-IP", []string{"6.6.6.6", "1.1.1.1"}, peer},
		{"single address as a list", "X-Real-IP", []string{"6.6.6.6, 1.1.1.1"}, peer},
		{"single address absent", "X-Real-IP", nil, peer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trust := mustTrust(t, tt.header, "", "10.0.0.0/8")
			r := request(t, peer+":1")
			r.Header.Set("X-Forwarded-For", forged)
			r.Header.Set("Forwarded", "for="+forged)
			r.Header.Set("X-Real-IP", forged)
			r.Header.Set("CF-Connecting-IP", forged)
			named := tt.header
			if named == "" {
				named = DefaultClientIPHeader
			}
			r.Header.Del(named)
			for _, v := range tt.values {
				r.Header.Add(named, v)
			}
			if got := trust.RealIP(r); got != tt.want {
				t.Errorf("RealIP() = %q, want %q", got, tt.want)
			}
			r.RemoteAddr = "203.0.113.1:1"
			if got := trust.RealIP(r); got != "203.0.113.1" {
				t.Errorf("RealIP() for an untrusted peer = %q, want the peer", got)
			}
			if got := (*Trust)(nil).RealIP(r); got != "203.0.113.1" {
				t.Errorf("RealIP() without trust = %q, want the peer", got)
			}
		})
	}
}

// Every request carries https in the headers the App does not name.
func TestScheme(t *testing.T) {
	tests := []struct {
		name   string
		header string
		values []string
		want   string
	}{
		{"proto https", "", []string{"https"}, "https"},
		{"proto http", "", []string{"http"}, "http"},
		{"proto upper case", "", []string{" HTTPS "}, "https"},
		{"proto invalid", "", []string{"//evil.com"}, "http"},
		{"proto absent", "", nil, "http"},
		{"proto sent twice", "", []string{"https", "http"}, "http"},
		{"proto as a list", "", []string{"https, http"}, "http"},
		{"ssl on", "X-Forwarded-Ssl", []string{"on"}, "https"},
		{"ssl off", "X-Forwarded-Ssl", []string{"off"}, "http"},
		{"forwarded", "Forwarded", []string{"for=1.1.1.1;proto=https"}, "https"},
		{"forwarded quoted", "Forwarded", []string{`proto="https"`}, "https"},
		{"forwarded client's own element", "Forwarded", []string{"for=6.6.6.6;proto=https, for=1.1.1.1;proto=http"}, "http"},
		{"forwarded client's own line", "Forwarded", []string{"proto=https", "for=1.1.1.1"}, "http"},
		{"forwarded past a trusted hop", "Forwarded", []string{"for=1.1.1.1;proto=https, for=10.0.0.2;proto=http"}, "https"},
		{"forwarded behind an unknown node", "Forwarded", []string{"for=6.6.6.6;proto=https, for=unknown;proto=http"}, "http"},
		{"forwarded proto given twice", "Forwarded", []string{"proto=https;proto=http"}, "http"},
		{"forwarded unknown scheme", "Forwarded", []string{"for=1.1.1.1;proto=ftp"}, "http"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trust := mustTrust(t, "", tt.header, "10.0.0.0/8")
			r := request(t, "10.0.0.1:1")
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("Forwarded", "proto=https")
			r.Header.Set("X-Forwarded-Ssl", "on")
			r.Header.Set("Front-End-Https", "on")
			named := tt.header
			if named == "" {
				named = DefaultSchemeHeader
			}
			r.Header.Del(named)
			for _, v := range tt.values {
				r.Header.Add(named, v)
			}
			if got := trust.Scheme(r); got != tt.want {
				t.Errorf("Scheme() = %q, want %q", got, tt.want)
			}
			r.RemoteAddr = "203.0.113.1:1"
			if got := trust.Scheme(r); got != "http" {
				t.Errorf("Scheme() for an untrusted peer = %q, want http", got)
			}
			r.TLS = &tls.ConnectionState{}
			if got := trust.Scheme(r); got != "https" {
				t.Errorf("Scheme() over TLS = %q, want https", got)
			}
		})
	}
}

// Whether a peer came through a Unix socket is read from the listener's
// address: the peer names its own, and may name an IP address.
func TestUnixPeer(t *testing.T) {
	for _, remoteAddr := range []string{"@", "", "/run/client.sock", "10.0.0.1:1"} {
		r := request(t, remoteAddr)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey,
			net.Addr(&net.UnixAddr{Name: "/run/app.sock", Net: "unix"})))
		r.Header.Set("X-Forwarded-For", "1.1.1.1")
		r.Header.Set("X-Forwarded-Proto", "https")

		for _, tt := range []struct {
			peer, ip, scheme string
		}{{"unix", "1.1.1.1", "https"}, {"10.0.0.0/8", "@", "http"}} {
			trust := mustTrust(t, "", "", tt.peer)
			if ip, scheme := trust.RealIP(r), trust.Scheme(r); ip != tt.ip || scheme != tt.scheme {
				t.Errorf("peer %q, trusting %s: %s, %s; want %s, %s", remoteAddr, tt.peer, ip, scheme, tt.ip, tt.scheme)
			}
		}
	}

	// "unix" trusts no TCP peer, whatever its address reads.
	r := request(t, "@")
	r.Header.Set("X-Forwarded-For", "1.1.1.1")
	if got := mustTrust(t, "", "", "unix").RealIP(r); got != "@" {
		t.Errorf("RealIP() without a Unix listener = %q, want @", got)
	}
}

func request(t *testing.T, remoteAddr string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.RemoteAddr = remoteAddr
	return r
}

func BenchmarkRealIP(b *testing.B) {
	trust, err := NewTrust([]string{"10.0.0.0/8"}, "", "")
	if err != nil {
		b.Fatal(err)
	}
	r, err := http.NewRequestWithContext(b.Context(), http.MethodGet, "/", nil)
	if err != nil {
		b.Fatal(err)
	}
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.10, 10.0.0.2")
	b.ReportAllocs()
	for b.Loop() {
		_ = trust.RealIP(r)
	}
}
