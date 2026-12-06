package credo_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/credo-go/credo"
)

var recordTenantKey = credo.NewKey[string]("tenant")

// tenantHandler is a slog.Handler that records only what is logged with a
// context carrying a tenant, as a handler that logs per tenant would: a record
// whose context lacks the value is not enabled, so it is never written. It
// keeps the tenant each written record's context carries, by message.
type tenantHandler struct {
	mu      sync.Mutex
	tenants map[string]string
}

func (h *tenantHandler) Enabled(ctx context.Context, _ slog.Level) bool {
	_, ok := ctx.Value(recordTenantKey).(string)
	return ok
}

func (h *tenantHandler) Handle(ctx context.Context, r slog.Record) error {
	tenant, _ := ctx.Value(recordTenantKey).(string)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tenants[r.Message] = tenant
	return nil
}

func (h *tenantHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *tenantHandler) WithGroup(string) slog.Handler      { return h }

func (h *tenantHandler) tenant(msg string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	tenant, ok := h.tenants[msg]
	return tenant, ok
}

// failingResponseWriter refuses every write, so a compressor's first write,
// and with it its Close, fails.
type failingResponseWriter struct{ *httptest.ResponseRecorder }

func (w failingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("connection reset")
}

type panickingObserver struct{}

func (panickingObserver) Observe(*credo.Exchange) { panic("observer down") }

// TestFrameworkRecords_CarryTheContextHead checks that the records the
// framework writes after the handler — the access record, the recovery record,
// an observer's panic and a compression failure — are logged with the
// request's context head, so a value the handler set reaches them as it
// reaches the error pipeline's record, whether it was set directly or inside
// a scope.
func TestFrameworkRecords_CarryTheContextHead(t *testing.T) {
	records := []struct {
		name  string
		msg   string
		setup func(*credo.App)
		// handle runs once the tenant is set.
		handle credo.Handler
		w      func() http.ResponseWriter
	}{
		{
			name:  "access record",
			msg:   "request completed",
			setup: func(app *credo.App) { app.UseAccessLog() },
			handle: func(c *credo.Context) error {
				return c.Response().Text(http.StatusOK, "ok")
			},
		},
		{
			name:   "recovery record",
			msg:    "panic recovered",
			handle: func(*credo.Context) error { panic("handler down") },
		},
		{
			name:  "observer panic record",
			msg:   "credo: observer panicked",
			setup: func(app *credo.App) { app.AddObserver(panickingObserver{}) },
			handle: func(c *credo.Context) error {
				return c.Response().Text(http.StatusOK, "ok")
			},
		},
		{
			name:  "compression failure record",
			msg:   "credo: response compression failed",
			setup: func(app *credo.App) { app.UseCompress() },
			handle: func(c *credo.Context) error {
				_ = c.Response().Text(http.StatusOK, "a compressible body")
				return nil
			},
			w: func() http.ResponseWriter {
				return failingResponseWriter{httptest.NewRecorder()}
			},
		},
	}
	scopes := []struct {
		name string
		wrap func(credo.Handler) credo.Handler
	}{
		{"set in the handler", func(next credo.Handler) credo.Handler {
			return func(c *credo.Context) error {
				c.Set(recordTenantKey, "acme")
				return next(c)
			}
		}},
		{"set inside Within", func(next credo.Handler) credo.Handler {
			return func(c *credo.Context) error {
				return c.Within(c.Context(), func(c *credo.Context) error {
					c.Set(recordTenantKey, "acme")
					return next(c)
				})
			}
		}},
	}
	for _, rec := range records {
		for _, scope := range scopes {
			t.Run(rec.name+"/"+scope.name, func(t *testing.T) {
				h := &tenantHandler{tenants: map[string]string{}}
				app := mustNew(t, credo.WithLogger(slog.New(h)))
				if rec.setup != nil {
					rec.setup(app)
				}
				app.GET("/r", scope.wrap(rec.handle))

				var w http.ResponseWriter = httptest.NewRecorder()
				if rec.w != nil {
					w = rec.w()
				}
				r := httptest.NewRequest(http.MethodGet, "/r", nil)
				r.Header.Set("Accept-Encoding", "gzip")
				func() {
					// A compression failure after output started aborts the
					// connection the way net/http expects.
					defer func() {
						rvr := recover()
						if rvr == nil {
							return
						}
						if err, ok := rvr.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
							panic(rvr)
						}
					}()
					app.ServeHTTP(w, r)
				}()

				tenant, ok := h.tenant(rec.msg)
				if !ok {
					t.Fatalf("no %q record was enabled: its context does not carry the tenant", rec.msg)
				}
				if tenant != "acme" {
					t.Errorf("%q record carries tenant %q, want %q", rec.msg, tenant, "acme")
				}
			})
		}
	}
}
