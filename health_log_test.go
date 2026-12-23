package credo_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/credo-go/credo"
)

// A client that goes away while a check runs is answered as on any route and
// says nothing about the check.
func TestHealth_DisconnectIsNotAFailedCheck(t *testing.T) {
	for _, path := range []string{"/ready", "/health"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs syncBuffer
				app := mustNew(t, credo.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
				app.UseHealth()
				slow := func(context.Context) error { time.Sleep(time.Second); return nil }
				app.AddLivenessCheck("slow", slow)
				app.AddReadinessCheck("slow", slow)

				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(100*time.Millisecond, cancel)
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
				time.Sleep(2 * time.Second)
				if rec.Body.Len() != 0 || strings.Contains(logs.String(), "health check failed") {
					t.Errorf("answer = %d %q, log = %q", rec.Code, rec.Body, logs.String())
				}
			})
		})
	}
}

// A failing run is logged once, however many requests share it and whether or
// not the one that started it still waits.
func TestHealth_FailingRunIsLoggedOnce(t *testing.T) {
	tests := []struct {
		name    string
		check   func(context.Context) error
		leaveAt time.Duration // when the first client goes away, or 0
		want    string
	}{
		{"fails", func(context.Context) error { time.Sleep(time.Second); return errors.New("refused") }, 0, "refused"},
		{"fails after the first client left", func(context.Context) error { time.Sleep(time.Second); return errors.New("refused") },
			100 * time.Millisecond, "refused"},
		{"times out", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 0, "deadline exceeded"},
		{"ignores its deadline", func(context.Context) error { time.Sleep(time.Minute); return nil }, 0, "deadline exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs syncBuffer
				app := mustNew(t, credo.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
				app.UseHealth()
				app.AddReadinessCheck("db", tt.check)

				var wait sync.WaitGroup
				for i := range 5 {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					if i == 0 && tt.leaveAt > 0 {
						time.AfterFunc(tt.leaveAt, cancel)
					}
					wait.Go(func() {
						rec := httptest.NewRecorder()
						app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil).WithContext(ctx))
						if (i != 0 || tt.leaveAt == 0) && rec.Code != http.StatusServiceUnavailable {
							t.Errorf("status = %d, want 503", rec.Code)
						}
					})
					synctest.Wait()
				}
				wait.Wait()
				time.Sleep(2 * time.Minute)
				if got := logs.String(); strings.Count(got, "health check failed") != 1 || !strings.Contains(got, tt.want) {
					t.Errorf("log = %q, want one failure with %q", got, tt.want)
				}
			})
		})
	}
}
