//go:build unix

package credo_test

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
)

// feature is the live section the signal tests reload.
type feature struct {
	Limit int `credo:"limit"`
}

// onFeature declares the fixture's "feature" section live and runs fn with
// each new value a reload publishes.
func onFeature(t *testing.T, f *reloadFixture, fn func(feature) error) {
	t.Helper()
	live, err := config.NewSection[feature]("feature").Live(f.cfg)
	if err != nil {
		t.Fatalf("Live: %v", err)
	}
	live.OnChange(func(_ context.Context, _, next feature) error { return fn(next) })
}

// startRun runs the fixture through Run (the signal-aware entry point) and
// waits until it is running. It returns a stop function that shuts the app
// down programmatically (no SIGINT to the test process) and waits for Run to
// return, so the fixture's log buffer is quiescent afterwards; Cleanup calls
// it if the test has not.
func (f *reloadFixture) startRun(t *testing.T) (stop func()) {
	t.Helper()
	go func() { f.errC <- f.app.Run() }()
	deadline := time.Now().Add(5 * time.Second)
	for !f.app.IsRunning() {
		if time.Now().After(deadline) {
			t.Fatal("app did not reach running state")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = f.app.Shutdown(ctx)
			select {
			case <-f.errC:
			case <-time.After(5 * time.Second):
				t.Error("Run did not return after Shutdown")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// signalIgnore makes SIGHUP a no-op for the process until the test ends, so a
// signal nobody handles cannot kill the test binary.
func signalIgnore(t *testing.T) {
	t.Helper()
	signal.Ignore(syscall.SIGHUP)
	t.Cleanup(func() { signal.Reset(syscall.SIGHUP) })
}

func sendHUP(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatalf("send SIGHUP: %v", err)
	}
}

// TestRun_SIGHUPTriggersReload is the end-to-end signal path: a SIGHUP under
// Run re-reads the config file and replaces the live section; a second
// SIGHUP after a failing callback still leaves the server running.
func TestRun_SIGHUPTriggersReload(t *testing.T) {
	f := newReloadFixture(t, "feature:\n  limit: 1\n")
	got := make(chan int, 4)
	var fail atomic.Bool
	onFeature(t, f, func(c feature) error {
		got <- c.Limit
		if fail.Load() {
			return os.ErrInvalid
		}
		return nil
	})
	stop := f.startRun(t)

	writeYAML(t, f.path, "feature:\n  limit: 2\n")
	sendHUP(t)
	select {
	case v := <-got:
		if v != 2 {
			t.Fatalf("callback got limit=%d, want 2", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SIGHUP did not trigger the live section")
	}

	// A failing reload is logged, not fatal: the server keeps running and the
	// next signal reloads again.
	fail.Store(true)
	writeYAML(t, f.path, "feature:\n  limit: 3\n")
	sendHUP(t)
	select {
	case v := <-got:
		if v != 3 {
			t.Fatalf("callback got limit=%d, want 3", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second SIGHUP did not reload the live section")
	}
	if !f.app.IsRunning() {
		t.Fatal("a failing reload must not stop the server")
	}
	stop() // quiesce the logger before reading the buffer
	if logs := f.logs.String(); !strings.Contains(logs, "credo: reload signal received") {
		t.Errorf("missing signal log line:\n%s", logs)
	}
}

// TestRun_WithoutReloadSignals verifies the opt-out semantics: under Run with
// WithoutReloadSignals, a SIGHUP is received and ignored — no reload runs, the
// server stays up, and the ignore is logged — while programmatic Reload keeps
// working. The signal must not fall through to its default action (terminate),
// which the test proves by surviving its own SIGHUP without signal.Ignore.
func TestRun_WithoutReloadSignals(t *testing.T) {
	f := newReloadFixture(t, "feature:\n  limit: 1\n", credo.WithoutReloadSignals())
	got := make(chan int, 2)
	onFeature(t, f, func(c feature) error {
		got <- c.Limit
		return nil
	})
	stop := f.startRun(t)

	writeYAML(t, f.path, "feature:\n  limit: 2\n")
	sendHUP(t)
	select {
	case v := <-got:
		t.Fatalf("SIGHUP must be ignored under WithoutReloadSignals, but callback got limit=%d", v)
	case <-time.After(300 * time.Millisecond):
	}
	if !f.app.IsRunning() {
		t.Fatal("an ignored SIGHUP must not stop the server")
	}

	// Programmatic Reload is unaffected by the option.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := f.app.Reload(ctx); err != nil {
		t.Fatalf("programmatic Reload: %v", err)
	}
	select {
	case v := <-got:
		if v != 2 {
			t.Fatalf("callback got limit=%d, want 2", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("programmatic Reload did not reload the live section")
	}

	stop() // quiesce the logger before reading the buffer
	logs := f.logs.String()
	if !strings.Contains(logs, "reload signal ignored (reload signals disabled)") {
		t.Errorf("missing ignore log line:\n%s", logs)
	}
	if strings.Contains(logs, "credo: reload signal received") {
		t.Errorf("signal must not reach the reload path:\n%s", logs)
	}
}

// TestRunContext_IgnoresSIGHUP locks in that only Run installs the reload
// handler. Under RunContext the process-level default for SIGHUP would
// terminate the test binary, so the signal is ignored for the test's duration
// and the assertion is that no reload happened.
func TestRunContext_IgnoresSIGHUP(t *testing.T) {
	signalIgnore(t)
	f := newReloadFixture(t, "feature:\n  limit: 1\n")
	got := make(chan int, 1)
	onFeature(t, f, func(c feature) error {
		got <- c.Limit
		return nil
	})
	f.start(t)

	writeYAML(t, f.path, "feature:\n  limit: 2\n")
	sendHUP(t)
	select {
	case v := <-got:
		t.Fatalf("RunContext must not handle SIGHUP, but callback got limit=%d", v)
	case <-time.After(300 * time.Millisecond):
	}
}
