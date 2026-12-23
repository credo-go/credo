package credo

import (
	"testing"
	"time"
)

// Every phase of a redirect connection is bounded, whatever the main server's
// header timeout is.
func TestNewRedirectServer_Timeouts(t *testing.T) {
	for configured, want := range map[time.Duration]time.Duration{
		-1: redirectTimeout, 0: redirectTimeout, time.Second: time.Second, time.Hour: redirectTimeout,
	} {
		srv := newRedirectServer("443", configured)
		if srv.ReadHeaderTimeout != want || srv.ReadTimeout != redirectTimeout || srv.WriteTimeout != redirectTimeout {
			t.Errorf("header timeout %v: got %v, %v, %v; want %v and %v for both others", configured,
				srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, want, redirectTimeout)
		}
	}
}
