package credo_test

import (
	"errors"
	"log/slog"
	"net/http"
	"testing"

	"github.com/credo-go/credo"
)

// The framework's records about a request — the access record, the error
// pipeline's and recovery's — are written with the request's context: with
// no logger of their own they go to the App's logger and carry the request's
// attributes and request_id once each.
func TestFrameworkRecords_CarryTheRequestsAttributes(t *testing.T) {
	app, out := jsonLogApp(t)
	app.UseAccessLog(credo.AccessLogConfig{
		Attrs: func(*credo.Exchange) []slog.Attr { return []slog.Attr{slog.String("tenant_id", "in-group")} },
	})
	app.PreRouting(func(next credo.Handler) credo.Handler {
		return func(c *credo.Context) error {
			c.AddLogAttrs("tenant_id", "acme")
			return next(c)
		}
	})
	app.GET("/error", func(*credo.Context) error { return errors.New("boom") })
	app.GET("/panic", func(*credo.Context) error { panic("boom") })
	serveWithID(t, app, "/error", "req-1")
	serveWithID(t, app, "/panic", "req-2")

	for _, r := range []jsonRecord{
		recordOf(t, out.String(), "credo: unhandled error"),
		recordOf(t, out.String(), "panic recovered"),
	} {
		if r.root["request_id"] == nil || r.root["tenant_id"] != "acme" {
			t.Errorf("%s: want request_id and tenant_id at the root", r.raw)
		}
		requireKeysOnce(t, r)
	}
	for i, r := range recordsOf(t, out.String(), "request completed") {
		want := []string{"req-1", "req-2"}[i]
		if r.root["request_id"] != want || r.root["tenant_id"] != "acme" {
			t.Errorf("access record %d: %s, want request_id=%s and tenant_id=acme at the root", i, r.raw, want)
		}
		// The attrs group of AccessLogConfig.Attrs is another key: its
		// tenant_id does not suppress the context's root one.
		if group, _ := r.root["attrs"].(map[string]any); group["tenant_id"] != "in-group" {
			t.Errorf("access record %d: %s, want attrs.tenant_id=in-group", i, r.raw)
		}
		requireKeysOnce(t, r)
	}
}

// A configured access logger derived from the App's carries what the
// request's context does, request_id once; a configured access or recovery
// logger with a handler of its own receives request_id alone.
func TestFrameworkRecords_ConfiguredLoggers(t *testing.T) {
	t.Run("derived from the App's", func(t *testing.T) {
		app, out := jsonLogApp(t)
		app.UseAccessLog(credo.AccessLogConfig{Logger: app.Logger().With("stream", "access")})
		app.GET("/x", func(c *credo.Context) error {
			c.AddLogAttrs("tenant_id", "acme")
			return c.Response().NoContent(http.StatusNoContent)
		})
		serveWithID(t, app, "/x", "req-1")
		r := recordOf(t, out.String(), "request completed")
		if r.root["request_id"] != "req-1" || r.root["tenant_id"] != "acme" || r.root["stream"] != "access" {
			t.Errorf("%s: want request_id, tenant_id and stream=access", r.raw)
		}
		requireKeysOnce(t, r)
	})
	t.Run("own handler", func(t *testing.T) {
		dedicatedOut := &syncBuffer{}
		dedicated := slog.New(slog.NewJSONHandler(dedicatedOut, nil))
		app, _ := jsonLogApp(t, credo.WithRecoverConfig(credo.RecoverConfig{Logger: dedicated}))
		app.UseAccessLog(credo.AccessLogConfig{Logger: dedicated})
		app.GET("/panic", func(c *credo.Context) error {
			c.AddLogAttrs("tenant_id", "acme")
			panic("boom")
		})
		serveWithID(t, app, "/panic", "req-1")
		for _, msg := range []string{"request completed", "panic recovered"} {
			r := recordOf(t, dedicatedOut.String(), msg)
			if r.root["request_id"] != "req-1" || r.root["tenant_id"] != nil {
				t.Errorf("%s: %s, want request_id=req-1 and no tenant_id", msg, r.raw)
			}
			requireKeysOnce(t, r)
		}
	})
}

// With no logger of their own, the access record and recovery's go to a
// logger a middleware attached to the request with SetLogger; one with a
// handler of its own receives the request's attributes from the binding,
// request_id once.
func TestFrameworkRecords_GoToTheAttachedLogger(t *testing.T) {
	app, out := jsonLogApp(t)
	attachedOut := &syncBuffer{}
	attached := slog.New(slog.NewJSONHandler(attachedOut, nil))
	app.UseAccessLog()
	app.PreRouting(func(next credo.Handler) credo.Handler {
		return func(c *credo.Context) error {
			c.AddLogAttrs("tenant_id", "acme")
			c.SetLogger(attached)
			return next(c)
		}
	})
	app.GET("/panic", func(*credo.Context) error { panic("boom") })
	app.GET("/error", func(*credo.Context) error { return errors.New("boom") })
	serveWithID(t, app, "/panic", "req-1")
	serveWithID(t, app, "/error", "req-2")

	for _, msg := range []string{"panic recovered", "credo: unhandled error"} {
		r := recordOf(t, attachedOut.String(), msg)
		if r.root["request_id"] == nil || r.root["tenant_id"] != "acme" {
			t.Errorf("%s: %s, want request_id and tenant_id", msg, r.raw)
		}
		requireKeysOnce(t, r)
	}
	for _, r := range recordsOf(t, attachedOut.String(), "request completed") {
		if r.root["request_id"] == nil || r.root["tenant_id"] != "acme" {
			t.Errorf("access record: %s, want request_id and tenant_id", r.raw)
		}
		requireKeysOnce(t, r)
	}
	if n := len(recordsOf(t, attachedOut.String(), "request completed")); n != 2 {
		t.Errorf("access records in the attached logger = %d, want 2", n)
	}
	if n := len(recordsOf(t, out.String(), "request completed")); n != 0 {
		t.Errorf("access records in the App's logger = %d, want 0", n)
	}
}
