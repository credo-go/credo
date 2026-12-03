package middleware_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

func corsPreflight() *http.Request {
	r := httptest.NewRequest(http.MethodOptions, "/items", nil)
	r.Header.Set("Origin", "https://example.com")
	r.Header.Set("Access-Control-Request-Method", http.MethodPost)
	return r
}

// CORS answers a preflight — an OPTIONS request the router has no route for —
// only before routing; on the routed tier the router's 405 answers it.
func TestCORS_PreRoutingAnswersAPreflightTheRoutedTierCannot(t *testing.T) {
	cors := func() credo.Middleware {
		return middleware.CORS(middleware.CORSConfig{
			AllowOrigins: []string{"https://example.com"},
			AllowMethods: []string{http.MethodGet, http.MethodPost},
		})
	}

	pre := mustNew(t)
	pre.PreRouting(cors())
	pre.GET("/items", contractOK)
	w := httptest.NewRecorder()
	pre.ServeHTTP(w, corsPreflight())
	if w.Code != http.StatusNoContent {
		t.Fatalf("PreRouting: status = %d, want 204", w.Code)
	}

	routed := mustNew(t)
	routed.Middleware(cors())
	routed.GET("/items", contractOK)
	w = httptest.NewRecorder()
	routed.ServeHTTP(w, corsPreflight())
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("routed tier: status = %d, want 405", w.Code)
	}
}

// preflightRecords returns the debug-mode records of a preflight the router
// refused.
func preflightRecords(t *testing.T, logs []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range bytes.SplitSeq(bytes.TrimSpace(logs), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if msg, _ := rec["msg"].(string); strings.Contains(msg, "the router refused a CORS preflight") {
			out = append(out, rec)
		}
	}
	return out
}

// In debug mode the router's own 405 and 404 report a refused preflight once
// per App, naming the path and the remedy; a custom status handler does not
// suppress the record.
func TestPreflightRefused_ReportedOncePerApp(t *testing.T) {
	tests := []struct {
		name       string
		target     string
		wantStatus int
		custom     bool
	}{
		{name: "405: the path has a route for another method", target: "/items", wantStatus: http.StatusMethodNotAllowed},
		{name: "404: no route at the path", target: "/missing", wantStatus: http.StatusNotFound},
		{name: "405 with a custom status handler", target: "/items", wantStatus: http.StatusMethodNotAllowed, custom: true},
		{name: "404 with a custom status handler", target: "/missing", wantStatus: http.StatusNotFound, custom: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, buf := newTestLogger(t)
			app := mustNew(t, credo.WithLogger(logger), credo.WithDebug())
			// The misplacement the record is for: CORS on the routed tier.
			app.Middleware(middleware.CORS(middleware.CORSConfig{AllowOrigins: []string{"https://example.com"}}))
			app.GET("/items", contractOK)
			if tt.custom {
				for _, code := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
					app.StatusHandler(code, func(c *credo.Context) error {
						return c.Response().Text(code, "custom")
					})
				}
			}

			for range 2 {
				r := corsPreflight()
				r.URL.Path = tt.target
				w := httptest.NewRecorder()
				app.ServeHTTP(w, r)
				if w.Code != tt.wantStatus {
					t.Fatalf("status = %d, want %d", w.Code, tt.wantStatus)
				}
				if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
					t.Fatalf("Access-Control-Allow-Origin = %q on a preflight the routed tier never saw", got)
				}
			}

			recs := preflightRecords(t, buf.Bytes())
			if len(recs) != 1 {
				t.Fatalf("records = %d, want one for two refused preflights: %s", len(recs), buf.String())
			}
			rec := recs[0]
			msg, _ := rec["msg"].(string)
			if rec["level"] != "WARN" || rec["path"] != tt.target || rec["status"] != float64(tt.wantStatus) {
				t.Errorf("record = %v, want a Warn naming the path %q and the status %d", rec, tt.target, tt.wantStatus)
			}
			if !strings.Contains(msg, "app.PreRouting(middleware.CORS(...))") || !strings.Contains(msg, "routed tier") {
				t.Errorf("message = %q, want it to name the routed tier and the remedy app.PreRouting", msg)
			}
		})
	}
}

// The record is a debug-mode one for a request with the shape of a preflight
// that reached the router: nothing is logged outside debug mode, for an
// OPTIONS request that is not a preflight, for another method, or when CORS
// on app.PreRouting answers the preflight.
func TestPreflightRefused_NotReported(t *testing.T) {
	preflight := func(mutate func(*http.Request)) func() *http.Request {
		return func() *http.Request {
			r := corsPreflight()
			if mutate != nil {
				mutate(r)
			}
			return r
		}
	}
	tests := []struct {
		name       string
		debug      bool
		preRouting bool
		request    func() *http.Request
		wantStatus int
	}{
		{name: "outside debug mode", debug: false, request: preflight(nil), wantStatus: http.StatusMethodNotAllowed},
		{name: "OPTIONS without Origin", debug: true, wantStatus: http.StatusMethodNotAllowed,
			request: preflight(func(r *http.Request) { r.Header.Del("Origin") })},
		{name: "OPTIONS without Access-Control-Request-Method", debug: true, wantStatus: http.StatusMethodNotAllowed,
			request: preflight(func(r *http.Request) { r.Header.Del("Access-Control-Request-Method") })},
		{name: "another method with the preflight headers", debug: true, wantStatus: http.StatusMethodNotAllowed,
			request: preflight(func(r *http.Request) { r.Method = http.MethodDelete })},
		{name: "CORS on app.PreRouting answers it", debug: true, preRouting: true, request: preflight(nil),
			wantStatus: http.StatusNoContent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, buf := newTestLogger(t)
			opts := []credo.Option{credo.WithLogger(logger)}
			if tt.debug {
				opts = append(opts, credo.WithDebug())
			}
			app := mustNew(t, opts...)
			cors := middleware.CORS(middleware.CORSConfig{AllowOrigins: []string{"https://example.com"}})
			if tt.preRouting {
				app.PreRouting(cors)
			} else {
				app.Middleware(cors)
			}
			app.GET("/items", contractOK)

			w := httptest.NewRecorder()
			app.ServeHTTP(w, tt.request())
			if w.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", w.Code, tt.wantStatus)
			}
			if recs := preflightRecords(t, buf.Bytes()); len(recs) != 0 {
				t.Fatalf("records = %v, want none", recs)
			}
		})
	}
}

func TestContractGuard_PreRoutingFailsClosed(t *testing.T) {
	logger, buf := newTestLogger(t)
	app := mustNew(t, credo.WithLogger(logger))
	app.PreRouting(middleware.ContractGuard())
	app.GET("/open", contractOK)

	for _, target := range []string{"/open", "/open", "/missing"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s: status = %d, want 500", target, w.Code)
		}
	}

	const msg = "contractguard: no route is matched, so no contract can be checked: " +
		"the guard is registered with App.PreRouting, which runs before the match; " +
		"register it with app.Middleware, on a group or on a route; request denied"
	var guardErrors int
	for line := range strings.Lines(buf.String()) {
		if strings.Contains(line, `"level":"ERROR"`) && strings.Contains(line, `"msg":"`+msg+`"`) {
			guardErrors++
		}
	}
	if guardErrors != 1 {
		t.Fatalf("the guard logged %d Errors with its message, want 1:\n%s", guardErrors, buf.String())
	}
}

func TestContractGuard_RoutedTierReadsEveryRoutesMeta(t *testing.T) {
	app := mustNew(t)
	app.Middleware(middleware.ContractGuard())
	app.POST("/json", contractOK).SetMeta(middleware.MetaContentType, []string{"application/json"})
	app.Group("/g").POST("/json", contractOK).SetMeta(middleware.MetaContentType, []string{"application/json"})

	for _, target := range []string{"/json", "/g/json"} {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader("x"))
		r.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("POST %s: status = %d, want 415", target, w.Code)
		}
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /missing: status = %d, want 404: the routed tier does not run for it", w.Code)
	}
}
