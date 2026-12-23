// Package proxy reads the client's address and scheme from the headers a
// trusted reverse proxy sets.
package proxy

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// The headers read when the configuration names no other.
const (
	DefaultClientIPHeader = "X-Forwarded-For"
	DefaultSchemeHeader   = "X-Forwarded-Proto"
)

// UnixPeer is the trusted-proxy entry that trusts a peer connected through a
// Unix socket, which has no IP address a CIDR range could hold.
const UnixPeer = "unix"

// MaxForwardedHops limits the number of proxy chain entries inspected per
// request. The chain is walked from the right, closest to the app.
const MaxForwardedHops = 32

const forwardedHeader = "Forwarded" // RFC 7239

// unixAddr is the address reported for a Unix-socket peer. net spells an
// unnamed peer so on Linux; a named one is a path the peer chose.
const unixAddr = "@"

// Trust says which peers may name the client, and in which headers. Exactly
// one header is read for the address and one for the scheme: a proxy writes
// one and passes the others on as the client sent them. A nil Trust trusts no
// peer.
type Trust struct {
	prefixes       []netip.Prefix
	unix           bool
	clientIPHeader string
	schemeHeader   string
}

// NewTrust parses the trusted peers, CIDR ranges and [UnixPeer], and the two
// header names once at application startup. An empty name selects the default.
func NewTrust(peers []string, clientIPHeader, schemeHeader string) (*Trust, error) {
	t := &Trust{}
	for _, peer := range peers {
		value := strings.TrimSpace(peer)
		switch value {
		case "":
			return nil, errors.New("trusted_proxies has an empty entry; give a CIDR range such as 10.0.0.0/8, or remove the entry")
		case UnixPeer:
			t.unix = true
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies entry %q is neither a CIDR range such as 10.0.0.0/8 nor %q, "+
				"which trusts a peer connected through a Unix socket: %w", value, UnixPeer, err)
		}
		t.prefixes = append(t.prefixes, prefix.Masked())
	}

	var err error
	if t.clientIPHeader, err = headerName("client_ip_header", clientIPHeader, DefaultClientIPHeader); err != nil {
		return nil, err
	}
	if t.schemeHeader, err = headerName("scheme_header", schemeHeader, DefaultSchemeHeader); err != nil {
		return nil, err
	}
	return t, nil
}

// headerName returns the canonical form of name, or of fallback when name is
// empty.
func headerName(setting, name, fallback string) (string, error) {
	if name == "" {
		return fallback, nil
	}
	for i := range len(name) {
		if !isTokenByte(name[i]) {
			return "", fmt.Errorf("%s %q is not a header name; name the one header the proxy sets, such as %s", setting, name, fallback)
		}
	}
	return http.CanonicalHeaderKey(name), nil
}

// isTokenByte reports whether c may appear in a token (RFC 9110, section
// 5.6.2).
func isTokenByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// contains reports whether addr is in a trusted range.
func (t *Trust) contains(addr netip.Addr) bool {
	if t == nil || !addr.IsValid() {
		return false
	}
	for _, prefix := range t.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// peer returns the address of the immediate peer and whether it is trusted.
// Whether the peer came through a Unix socket is read from the listener's
// address, which the server owns: the peer's own is a path it may choose, and
// a path can look like an IP address.
func (t *Trust) peer(r *http.Request) (addr string, trusted bool) {
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && isUnix(local) {
		return unixAddr, t != nil && t.unix
	}
	ip, fallback, ok := RemoteAddrIP(r.RemoteAddr)
	if !ok {
		return fallback, false
	}
	return fallback, t.contains(ip)
}

func isUnix(addr net.Addr) bool {
	return addr != nil && strings.HasPrefix(addr.Network(), "unix")
}

// RemoteAddrIP parses an http.Request RemoteAddr and returns an IP-only string
// for valid addresses. If RemoteAddr is unparseable, fallback is the trimmed
// RemoteAddr value and ok is false.
func RemoteAddrIP(remoteAddr string) (addr netip.Addr, fallback string, ok bool) {
	fallback = strings.TrimSpace(remoteAddr)
	if addr, ok = parseAddr(fallback); ok {
		return addr, addr.String(), true
	}
	return netip.Addr{}, fallback, false
}

// Scheme reports the scheme the original client used, "http" or "https": of
// the connection itself over TLS, else what the scheme header says when the
// immediate peer is trusted.
//
// In a Forwarded header it is the proto of the element that names the client,
// which the outermost trusted proxy wrote; elements left of it are the
// client's own. Any other header holds one value, and one that arrives twice
// or as a list is not read.
func (t *Trust) Scheme(r *http.Request) string {
	if r == nil {
		return "http"
	}
	if r.TLS != nil {
		return "https"
	}
	if _, trusted := t.peer(r); !trusted {
		return "http"
	}

	var value string
	if t.schemeHeader == forwardedHeader {
		_, value = t.walkForwarded(r.Header[forwardedHeader])
	} else if values := r.Header[t.schemeHeader]; len(values) == 1 {
		value = strings.TrimSpace(values[0])
	}
	// "on" is what X-Forwarded-Ssl and Front-End-Https hold.
	if strings.EqualFold(value, "https") || strings.EqualFold(value, "on") {
		return "https"
	}
	return "http"
}

// RealIP reports the address of the original client. When the immediate peer
// is trusted it is read from the client address header: X-Forwarded-For and
// Forwarded are proxy chains, any other header holds one address. A header
// that names no client yields the peer's own address.
//
// A chain is walked from the right, the entry the peer wrote: a trusted
// address says that the entry left of it can be believed too, and the first
// address that is not trusted is the client's. An entry that is no address
// ends the walk, because nothing says who wrote the entries left of it.
func (t *Trust) RealIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	peer, trusted := t.peer(r)
	if !trusted {
		return peer
	}

	var client netip.Addr
	switch values := r.Header[t.clientIPHeader]; t.clientIPHeader {
	case DefaultClientIPHeader:
		client = t.walkList(values)
	case forwardedHeader:
		client, _ = t.walkForwarded(values)
	default:
		if len(values) == 1 {
			client, _ = parseAddr(values[0])
		}
	}
	if client.IsValid() {
		return client.String()
	}
	return peer
}

// walkList walks the comma-separated addresses of X-Forwarded-For. Its lines
// are one list (RFC 9110, section 5.3): reading only the first would let a
// client send the whole chain ahead of the line its proxy adds. Empty entries
// are not entries (section 5.6.1).
func (t *Trust) walkList(lines []string) (client netip.Addr) {
	hops := 0
	for i := len(lines) - 1; i >= 0; i-- {
		rest, more := lines[i], true
		for more {
			entry := rest
			if comma := strings.LastIndexByte(rest, ','); comma >= 0 {
				rest, entry = rest[:comma], rest[comma+1:]
			} else {
				more = false
			}
			if entry = strings.TrimSpace(entry); entry == "" {
				continue
			}
			addr, ok := parseAddr(entry)
			if !ok {
				return client
			}
			client = addr
			if hops++; hops == MaxForwardedHops || !t.contains(addr) {
				return client
			}
		}
	}
	return client
}

// walkForwarded walks the elements of a Forwarded header as walkList walks
// addresses. It also returns the proto parameter of the element the walk ended
// at: that one, like every element before it, was written by a trusted proxy.
// A line that is malformed ends the walk, since where its elements begin is
// not known.
func (t *Trust) walkForwarded(lines []string) (client netip.Addr, proto string) {
	hops := 0
	for i := len(lines) - 1; i >= 0; i-- {
		elements, ok := parseForwarded(lines[i])
		if !ok {
			return client, proto
		}
		for j := len(elements) - 1; j >= 0; j-- {
			proto = elements[j].proto
			addr, ok := parseAddr(elements[j].node)
			if !ok {
				return client, proto
			}
			client = addr
			if hops++; hops == MaxForwardedHops || !t.contains(addr) {
				return client, proto
			}
		}
	}
	return client, proto
}

// forwardedElement holds the for and proto parameters of one Forwarded
// element. An obfuscated or unknown node ("_hidden", "unknown") is kept as it
// is; it is no address and ends the walk.
type forwardedElement struct {
	node  string
	proto string
}

// parseForwarded parses one Forwarded header line (RFC 7239, section 4): a
// list of elements, each a list of name=value pairs, whose values may be
// quoted strings that hold commas and semicolons. It reports false for a line
// that does not follow the grammar.
func parseForwarded(line string) ([]forwardedElement, bool) {
	var (
		elements  []forwardedElement
		current   forwardedElement
		empty     = true // the current element has no pair yet
		seenNode  bool
		seenProto bool
	)
	flush := func() {
		if !empty {
			elements = append(elements, current)
		}
		current, empty, seenNode, seenProto = forwardedElement{}, true, false, false
	}

	rest := line
	for {
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			flush()
			return elements, true
		}
		switch rest[0] {
		case ',':
			flush()
			rest = rest[1:]
			continue
		case ';':
			rest = rest[1:]
			continue
		}

		name, after, ok := strings.Cut(rest, "=")
		if !ok || !isToken(name) {
			return nil, false
		}
		value, after, ok := cutValue(after)
		if !ok {
			return nil, false
		}
		empty = false
		switch {
		case strings.EqualFold(name, "for"):
			if seenNode {
				return nil, false
			}
			seenNode, current.node = true, value
		case strings.EqualFold(name, "proto"):
			if seenProto {
				return nil, false
			}
			seenProto, current.proto = true, value
		}
		rest = after
	}
}

// cutValue splits a token or a quoted string off the start of s. What follows
// it must be the end, a comma or a semicolon.
func cutValue(s string) (value, rest string, ok bool) {
	if !strings.HasPrefix(s, `"`) {
		end := strings.IndexAny(s, ",;")
		if end < 0 {
			end = len(s)
		}
		value = strings.TrimRight(s[:end], " \t")
		// An IPv6 address must be quoted, but a proxy may omit the quotes, so
		// anything a quoted string and white space cannot hide in is taken.
		if value == "" || strings.ContainsAny(value, "\" \t") {
			return "", "", false
		}
		return value, s[end:], true
	}

	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i++; i == len(s) {
				return "", "", false
			}
			b.WriteByte(s[i])
		case '"':
			rest = strings.TrimLeft(s[i+1:], " \t")
			return b.String(), rest, rest == "" || rest[0] == ',' || rest[0] == ';'
		default:
			b.WriteByte(s[i])
		}
	}
	return "", "", false
}

func isToken(s string) bool {
	for i := range len(s) {
		if !isTokenByte(s[i]) {
			return false
		}
	}
	return s != ""
}

// parseAddr parses an IP address, bare, in brackets, or followed by a port. An
// IPv4-mapped address is returned as IPv4, and a zone is removed: it names an
// interface of the machine that wrote it, and in a header it is free text.
func parseAddr(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	var addr netip.Addr
	var err error
	// The form is told first: a parse that fails allocates its error, and
	// every request's RemoteAddr has a port.
	switch inner, bracketed := strings.CutPrefix(value, "["); {
	case bracketed && strings.HasSuffix(inner, "]"):
		addr, err = netip.ParseAddr(strings.TrimSuffix(inner, "]"))
	case bracketed || strings.Count(value, ":") == 1:
		var withPort netip.AddrPort
		withPort, err = netip.ParseAddrPort(value)
		addr = withPort.Addr()
	default:
		addr, err = netip.ParseAddr(value)
	}
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}
