package sqldb_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

const afterCommitFailed = "sqldb: work run after the commit failed"

// TestLogger_KeptFromStartWritesTheRequest: without WithLogger the database
// keeps the logger of its Start call, the App's scoped to its component, and
// a record it later writes with a request's context shows component, module
// and that request's request_id together.
func TestLogger_KeptFromStartWritesTheRequest(t *testing.T) {
	logs := &syncBuffer{}
	app := newComponentApp(t, logs)
	app.UseRequestID()
	db := openTestDB(t)
	app.ProvideValue(db)
	app.GET("/tx", func(c *credo.Context) error {
		return db.InTx(c.Context(), func(ctx context.Context) error {
			return db.AfterCommit(ctx, func(context.Context) error { return errors.New("mail server down") })
		})
	})
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	t.Cleanup(func() { shutdown(t, app) })

	req := httptest.NewRequest(http.MethodGet, "/tx", nil)
	req.Header.Set("X-Request-ID", "req-7")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("GET /tx = %d %s", rec.Code, rec.Body)
	}
	recs := logs.records(t, afterCommitFailed)
	if len(recs) != 1 {
		t.Fatalf("records %q = %v, want 1", afterCommitFailed, recs)
	}
	got := recs[0]
	for k, want := range map[string]any{"component": "*sqldb.DB", "module": "sqldb", "request_id": "req-7"} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v; record %v", k, got[k], want, got)
		}
	}
}

// TestLogger_NeverStartedGoesToSlogDefault: a database the App never started
// writes its diagnostics to slog.Default(), with module=sqldb.
func TestLogger_NeverStartedGoesToSlogDefault(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	db := openTestDB(t)
	err := db.InTx(t.Context(), func(ctx context.Context) error {
		return db.AfterCommit(ctx, func(context.Context) error { return errors.New("mail server down") })
	})
	if err != nil {
		t.Fatalf("InTx() = %v", err)
	}
	line := strings.TrimSpace(buf.String())
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("slog.Default() received %q: %v", line, err)
	}
	if got["msg"] != afterCommitFailed || got["module"] != "sqldb" {
		t.Errorf("record = %v, want %q with module=sqldb", got, afterCommitFailed)
	}
}
