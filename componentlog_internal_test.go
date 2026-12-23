package credo

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// componentLoggerSeen records the logger each call the App makes on it
// carries.
type componentLoggerSeen struct {
	mu      sync.Mutex
	loggers []*slog.Logger
}

func (s *componentLoggerSeen) note(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var l *slog.Logger
	if n := logNodeFrom(ctx); n != nil {
		l = n.Logger
	}
	s.loggers = append(s.loggers, l)
}

func (s *componentLoggerSeen) Start(ctx context.Context) error    { s.note(ctx); return nil }
func (s *componentLoggerSeen) Ready(ctx context.Context) error    { s.note(ctx); return nil }
func (s *componentLoggerSeen) Shutdown(ctx context.Context) error { s.note(ctx); return nil }

// The component's logger is derived once: Start, every readiness probe and
// Shutdown attach the same logger.
func TestComponentLogger_DerivedOncePerUnit(t *testing.T) {
	app, err := New(WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	seen := &componentLoggerSeen{}
	app.ProvideValue(seen)
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	checks := app.lifecycle.readiness
	for range 2 {
		for _, c := range checks {
			c.Probe.Run(t.Context(), time.Second, nil)
		}
	}
	if err := app.Shutdown(context.WithoutCancel(t.Context())); err != nil {
		t.Fatal(err)
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if len(seen.loggers) != 4 {
		t.Fatalf("calls = %d, want Start, two Ready and Shutdown", len(seen.loggers))
	}
	for i, l := range seen.loggers {
		if l == nil || l != seen.loggers[0] {
			t.Errorf("call %d attached logger %p, want Start's %p", i, l, seen.loggers[0])
		}
	}
}
