package credo_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/credo-go/credo"
)

// TestExchange_ConventionAccessors covers what OpenTelemetry's HTTP server
// conventions read from the final exchange: the scheme, the host, the
// protocol version, the transport peer, and header values by name.
func TestExchange_ConventionAccessors(t *testing.T) {
	type seenT struct {
		scheme, host, proto, peer string
		reqHdr, respHdr, missing  []string
		remote                    string
	}
	run := func(t *testing.T, app *credo.App, r *http.Request) seenT {
		t.Helper()
		var seen seenT
		app.AddObserver(observerFunc(func(ex *credo.Exchange) {
			seen = seenT{
				scheme: ex.Scheme(), host: ex.Host(), proto: ex.Proto(), peer: ex.PeerAddr(),
				reqHdr: slices.Clone(ex.RequestHeader("X-Tenant")), respHdr: slices.Clone(ex.ResponseHeader("X-Cache")),
				missing: ex.RequestHeader("X-Absent"), remote: ex.RemoteAddr(),
			}
		}))
		app.GET("/x", func(c *credo.Context) error {
			c.Response().Header().Add("X-Cache", "miss")
			c.Response().Header().Add("X-Cache", "stale")
			return c.Response().NoContent(http.StatusNoContent)
		})
		observeOne(app, r)
		return seen
	}

	t.Run("plain request", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "http://api.example.com/x", nil)
		r.RemoteAddr = "192.0.2.7:51000"
		r.Header.Add("X-Tenant", "a")
		r.Header.Add("X-Tenant", "b")
		got := run(t, mustNew(t), r)
		if got.scheme != "http" || got.host != "api.example.com" || got.proto != "HTTP/1.1" || got.peer != "192.0.2.7:51000" {
			t.Fatalf("got %+v", got)
		}
		if !slices.Equal(got.reqHdr, []string{"a", "b"}) || !slices.Equal(got.respHdr, []string{"miss", "stale"}) || got.missing != nil {
			t.Fatalf("headers: %+v", got)
		}
	})
	t.Run("TLS", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "https://api.example.com/x", nil)
		r.TLS = &tls.ConnectionState{}
		if got := run(t, mustNew(t), r); got.scheme != "https" {
			t.Fatalf("scheme = %q, want https", got.scheme)
		}
	})
	t.Run("behind a trusted proxy", func(t *testing.T) {
		app := mustNew(t, credo.WithTrustedProxies("10.0.0.0/8"))
		r := httptest.NewRequest(http.MethodGet, "http://api.example.com/x", nil)
		r.RemoteAddr = "10.1.2.3:443"
		r.Header.Set("X-Forwarded-For", "198.51.100.9")
		r.Header.Set("X-Forwarded-Proto", "https")
		got := run(t, app, r)
		// The peer is the transport's; the client address and the scheme
		// follow the trusted proxy.
		if got.peer != "10.1.2.3:443" || got.remote != "198.51.100.9" || got.scheme != "https" {
			t.Fatalf("got %+v", got)
		}
	})
}
