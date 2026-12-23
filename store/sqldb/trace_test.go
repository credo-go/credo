package sqldb_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
	"github.com/credo-go/credo/testutil"
)

func TestQueryTracer_ContextReachesTheEnd(t *testing.T) {
	type key struct{}
	var ended context.Context
	tracer := func(ctx context.Context, _ store.Query) (context.Context, func(error)) {
		if ctx.Value(key{}) != "caller" {
			t.Error("the tracer did not get the call's context")
		}
		return context.WithValue(ctx, key{}, "scope"), func(error) { ended = ctx }
	}
	db := openTestDB(t, sqldb.WithQueryTracer(tracer))
	if _, err := db.Exec(context.WithValue(t.Context(), key{}, "caller"), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if ended == nil {
		t.Error("the scope did not end")
	}
}

func TestQueryTracer_NilResults(t *testing.T) {
	db := openTestDB(t, sqldb.WithQueryTracer(func(context.Context, store.Query) (context.Context, func(error)) { return nil, nil }))
	if _, err := db.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	db = openTestDB(t, sqldb.WithQueryTracer(nil))
	if _, err := db.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
}

func TestQueryTracer_PanicIsLoggedAndTheStatementRuns(t *testing.T) {
	for name, tracer := range map[string]store.QueryTracer{
		"start": func(context.Context, store.Query) (context.Context, func(error)) { panic("broken") },
		"end": func(ctx context.Context, _ store.Query) (context.Context, func(error)) {
			return ctx, func(error) { panic("broken") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			buf := testutil.NewLogBuffer()
			db := openTestDB(t, sqldb.WithQueryTracer(tracer), sqldb.WithLogger(slog.New(buf.Handler())))
			if _, err := db.Exec(t.Context(), "SELECT 1"); err != nil {
				t.Fatalf("the statement failed: %v", err)
			}
			entries := buf.Entries()
			if len(entries) != 1 || entries[0]["msg"] != "sqldb: query tracer panicked" || entries[0]["level"] != "ERROR" {
				t.Errorf("records %+v, want one at Error", entries)
			}
		})
	}
}

// TestQueryTracer_TransactionEndedByItsContext checks that the ROLLBACK of a
// transaction database/sql has already rolled back is no failure.
func TestQueryTracer_TransactionEndedByItsContext(t *testing.T) {
	rec := &statementRecorder{}
	db := openTestDB(t, sqldb.WithQueryTracer(rec.trace))
	ctx, cancel := context.WithCancel(t.Context())
	err := db.InTx(ctx, func(ctx context.Context) error {
		cancel()
		_, err := db.Exec(ctx, "SELECT 1")
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("InTx = %v, want canceled", err)
	}
	for _, s := range rec.take() {
		if strings.HasPrefix(s.op, "ROLLBACK") && s.err != nil {
			t.Errorf("%s ended with %v", s.op, s.err)
		}
	}
}

// BenchmarkQueryTracer measures a statement of an in-memory database without a
// tracer, with one that does not ask for the text, as for a span that is not
// sampled, and with one that does.
func BenchmarkQueryTracer(b *testing.B) {
	end := func(error) {}
	for name, opts := range map[string][]sqldb.Option{
		"none": nil,
		"unsampled": {sqldb.WithQueryTracer(func(ctx context.Context, _ store.Query) (context.Context, func(error)) {
			return ctx, end
		})},
		"sampled": {sqldb.WithQueryTracer(func(ctx context.Context, q store.Query) (context.Context, func(error)) {
			_ = q.Statement()
			return ctx, end
		})},
	} {
		b.Run(name, func(b *testing.B) {
			db, err := sqldb.Open(&sqldb.Config{Driver: "sqlite", DSN: ":memory:", MaxOpen: 1}, opts...)
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = db.Shutdown(context.Background()) }()
			ctx := b.Context()
			if _, err := db.Exec(ctx, "CREATE TABLE credo_count_items (id BIGINT, tenant TEXT, grp TEXT, name TEXT)"); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				var out []countItem
				if err := db.Select(&out).Where("ci.tenant = ?", "a").Where("ci.id > ?", 10).Limit(20).Scan(ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
