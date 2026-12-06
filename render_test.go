package credo_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

func renderGET(app *credo.App, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func TestRender_DefaultIsPlainJSON(t *testing.T) {
	app := mustNew(t)
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusOK, map[string]string{"a": "b"})
	})

	w := renderGET(app, "/x")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body not a plain JSON object: %v (body %q)", err, w.Body.String())
	}
	if len(got) != 1 || got["a"] != "b" {
		t.Errorf("body = %v, want {a:b} with no envelope", got)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func TestRender_UsesInstalledRenderer(t *testing.T) {
	app := mustNew(t)
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		return map[string]any{"ok": true, "data": info.Data}
	})
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusCreated, map[string]string{"a": "b"})
	})

	w := renderGET(app, "/x")
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("bad body: %v", err)
	}
	if got["ok"] != true {
		t.Errorf("envelope missing ok=true: %v", got)
	}
	if data, _ := got["data"].(map[string]any); data["a"] != "b" {
		t.Errorf("envelope data = %v, want {a:b}", got["data"])
	}
}

func TestRender_RawHelpersBypassRenderer(t *testing.T) {
	app := mustNew(t)
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		return map[string]any{"ok": true, "data": info.Data}
	})
	app.GET("/raw", func(c *credo.Context) error {
		// Raw helper — must NOT be wrapped in the envelope.
		return c.Response().JSON(http.StatusOK, map[string]string{"a": "b"})
	})

	w := renderGET(app, "/raw")
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("bad body: %v", err)
	}
	if _, enveloped := got["ok"]; enveloped {
		t.Errorf("raw Response().JSON was wrapped by the renderer: %v", got)
	}
	if got["a"] != "b" {
		t.Errorf("raw body = %v, want {a:b}", got)
	}
}

func TestRender_RendererNilReturnWritesDataPlain(t *testing.T) {
	app := mustNew(t)
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		// Envelope selectively: nil = write info.Data without an envelope.
		return nil
	})
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusOK, map[string]string{"a": "b"})
	})

	w := renderGET(app, "/x")
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("bad body: %v (body %q)", err, w.Body.String())
	}
	if len(got) != 1 || got["a"] != "b" {
		t.Errorf("body = %v, want plain {a:b} on nil renderer return", got)
	}
}

func TestRender_CommittedRendererKeepsFullControl(t *testing.T) {
	app := mustNew(t)
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		_ = c.Response().Text(http.StatusAccepted, "custom")
		// Committed: this return value must be ignored.
		return map[string]string{"must": "not appear"}
	})
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusOK, map[string]string{"a": "b"})
	})

	w := renderGET(app, "/x")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (renderer committed)", w.Code)
	}
	if body := w.Body.String(); body != "custom" {
		t.Errorf("body = %q, want the renderer's own committed output", body)
	}
}

func TestRender_OptionsReachRenderInfo(t *testing.T) {
	app := mustNew(t)
	var got credo.RenderInfo
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		got = info
		return map[string]any{"data": info.Data, "meta": info.Meta}
	})
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusCreated, map[string]string{"a": "b"},
			credo.RenderMessageKey("user.created"),
			credo.RenderMeta(map[string]int{"page": 2}),
		)
	})

	w := renderGET(app, "/x")
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", w.Code, w.Body.String())
	}
	if got.Status != http.StatusCreated || got.MessageKey != "user.created" {
		t.Errorf("RenderInfo = %+v, want Status=201 MessageKey=user.created", got)
	}
	meta, _ := got.Meta.(map[string]int)
	if meta["page"] != 2 {
		t.Errorf("RenderInfo.Meta = %v, want {page:2}", got.Meta)
	}
}

func TestRender_OptionsDropWithoutRenderer(t *testing.T) {
	app := mustNew(t)
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusOK, map[string]string{"a": "b"},
			credo.RenderMessageKey("user.created"),
			credo.RenderMeta(map[string]int{"page": 2}),
		)
	})

	w := renderGET(app, "/x")
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("bad body: %v (body %q)", err, w.Body.String())
	}
	if len(got) != 1 || got["a"] != "b" {
		t.Errorf("body = %v, want plain {a:b} with side channels dropped", got)
	}
}

// renderMetaRecords returns the records of a RenderMeta value Render dropped.
func renderMetaRecords(t *testing.T, logs []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, rec := range parseJSONLines(t, logs) {
		if msg, _ := rec["msg"].(string); strings.Contains(msg, "Render dropped the value of RenderMeta") {
			out = append(out, rec)
		}
	}
	return out
}

// A RenderMeta value dropped for want of a success renderer is reported once
// per route, in debug mode and outside it, naming the route and both
// remedies.
func TestRender_DroppedMetaReportedOncePerRoute(t *testing.T) {
	for _, debug := range []bool{false, true} {
		t.Run(fmt.Sprintf("debug=%v", debug), func(t *testing.T) {
			logger, buf := newTestLogger(t)
			opts := []credo.Option{credo.WithLogger(logger)}
			if debug {
				opts = append(opts, credo.WithDebug())
			}
			app := mustNew(t, opts...)
			paged := func(c *credo.Context) error {
				return c.Render(http.StatusOK, []string{"a"}, credo.RenderMeta(map[string]int{"total": 7}))
			}
			app.GET("/orders", paged).Name("orders.list")
			app.POST("/items", paged)

			for _, req := range [][2]string{
				{http.MethodGet, "/orders"}, {http.MethodGet, "/orders"},
				{http.MethodPost, "/items"}, {http.MethodPost, "/items"},
			} {
				w := httptest.NewRecorder()
				app.ServeHTTP(w, httptest.NewRequest(req[0], req[1], nil))
				if w.Code != http.StatusOK || w.Body.String() != `["a"]` {
					t.Fatalf("%s %s = %d %q, want 200 with the data alone", req[0], req[1], w.Code, w.Body.String())
				}
			}

			recs := renderMetaRecords(t, buf.Bytes())
			if len(recs) != 2 {
				t.Fatalf("records = %d, want one per route for two requests to each of two routes: %s", len(recs), buf.String())
			}
			if recs[0]["route"] != "GET /orders" || recs[0]["route_name"] != "orders.list" {
				t.Errorf("first record = %v, want route GET /orders named orders.list", recs[0])
			}
			if recs[1]["route"] != "POST /items" {
				t.Errorf("second record = %v, want route POST /items", recs[1])
			}
			if _, named := recs[1]["route_name"]; named {
				t.Errorf("second record = %v, want no route_name for an unnamed route", recs[1])
			}
			for _, rec := range recs {
				msg, _ := rec["msg"].(string)
				if rec["level"] != "WARN" || !strings.Contains(msg, "no success renderer is installed") ||
					!strings.Contains(msg, "app.UseSuccessRenderer") || !strings.Contains(msg, "c.Response().JSON") {
					t.Errorf("record = %v, want a Warn naming the cause and both remedies", rec)
				}
			}
		})
	}
}

// Nothing is reported with a renderer installed, for RenderMessageKey alone,
// for a nil RenderMeta or for a Render call without options.
func TestRender_DroppedMetaNotReported(t *testing.T) {
	tests := []struct {
		name     string
		renderer bool
		opts     []credo.RenderOption
	}{
		{name: "renderer installed", renderer: true, opts: []credo.RenderOption{credo.RenderMeta(map[string]int{"total": 7})}},
		{name: "RenderMessageKey alone", opts: []credo.RenderOption{credo.RenderMessageKey("user.created")}},
		{name: "nil RenderMeta", opts: []credo.RenderOption{credo.RenderMeta(nil)}},
		{name: "no option"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, buf := newTestLogger(t)
			app := mustNew(t, credo.WithLogger(logger))
			if tt.renderer {
				app.UseSuccessRenderer(func(_ *credo.Context, info credo.RenderInfo) any {
					return map[string]any{"data": info.Data, "meta": info.Meta}
				})
			}
			app.GET("/x", func(c *credo.Context) error {
				return c.Render(http.StatusOK, "ok", tt.opts...)
			})
			for range 2 {
				if w := renderGET(app, "/x"); w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", w.Code)
				}
			}
			if recs := renderMetaRecords(t, buf.Bytes()); len(recs) != 0 {
				t.Fatalf("records = %v, want none", recs)
			}
		})
	}
}

// A Render call no route matched — a status handler's — is reported once per
// App, with the request's path; a Context built without an App reports
// nothing.
func TestRender_DroppedMetaWithoutRoute(t *testing.T) {
	logger, buf := newTestLogger(t)
	app := mustNew(t, credo.WithLogger(logger))
	app.StatusHandler(http.StatusNotFound, func(c *credo.Context) error {
		return c.Render(http.StatusNotFound, "missing", credo.RenderMeta(map[string]string{"hint": "x"}))
	})
	for _, target := range []string{"/a", "/b"} {
		if w := renderGET(app, target); w.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", target, w.Code)
		}
	}
	recs := renderMetaRecords(t, buf.Bytes())
	if len(recs) != 1 || recs[0]["path"] != "/a" {
		t.Fatalf("records = %v, want one for the App, with the first path", recs)
	}
	if _, has := recs[0]["route"]; has {
		t.Errorf("record = %v, want no route for a request no route matched", recs[0])
	}

	w := httptest.NewRecorder()
	c := credo.NewContext(w, httptest.NewRequest(http.MethodGet, "/standalone", nil))
	if err := c.Render(http.StatusOK, "ok", credo.RenderMeta(map[string]int{"total": 1})); err != nil {
		t.Fatalf("Render on a standalone Context = %v", err)
	}
	if w.Body.String() != `"ok"` {
		t.Errorf("standalone body = %q, want the data alone", w.Body.String())
	}
}

func TestRender_BodilessStatusSkipsRendererBody(t *testing.T) {
	app := mustNew(t)
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		return map[string]string{"must": "not appear"}
	})
	app.DELETE("/x", func(c *credo.Context) error {
		return c.Render(http.StatusNoContent, nil)
	})

	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/x", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if w.Body.Len() != 0 {
		t.Errorf("body = %q, want empty (bodiless status is status-only)", w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "" {
		t.Errorf("Content-Type = %q, want unset", ct)
	}
}

func TestRender_RendererPanicIsRecoveredAs500(t *testing.T) {
	app := mustNew(t)
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any {
		panic("renderer exploded")
	})
	app.GET("/x", func(c *credo.Context) error {
		return c.Render(http.StatusOK, map[string]string{"a": "b"})
	})

	w := renderGET(app, "/x")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (renderer panic must hit built-in recovery; body %s)",
			w.Code, w.Body.String())
	}
}

func TestRender_NilAppFallsBackToJSON(t *testing.T) {
	w := httptest.NewRecorder()
	c := credo.NewContext(w, httptest.NewRequest(http.MethodGet, "/", nil))

	if err := c.Render(http.StatusOK, map[string]string{"a": "b"}); err != nil {
		t.Fatalf("Render on app-less context: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("bad body: %v (body %q)", err, w.Body.String())
	}
	if got["a"] != "b" {
		t.Errorf("body = %v, want {a:b}", got)
	}
}

func TestUseSuccessRenderer_FrozenPanics(t *testing.T) {
	app := mustNew(t)
	app.GET("/x", func(c *credo.Context) error { return nil })
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic from UseSuccessRenderer after compile")
		}
	}()
	app.UseSuccessRenderer(func(c *credo.Context, info credo.RenderInfo) any { return nil })
}
