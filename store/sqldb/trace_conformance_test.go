package sqldb_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/credo-go/credo/fault"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
)

// The trace conformance suite pins what a query tracer is told about each
// statement, against the pinned Bun on every database the module supports:
// TestTraceConformance_SQLite runs it locally, and TestRealDB_Contracts runs it
// on PostgreSQL and MySQL in CI. Every value in it holds the marker, or is the
// number of it, and no text may: a Bun upgrade that leaves a value in the
// placeholder form of a statement fails here.

const (
	traceMarker = "plant'value"
	traceNumber = 735091
)

type traceAuthor struct {
	bun.BaseModel `bun:"table:credo_trace_authors,alias:a"`
	ID            string            `bun:"id,pk"`
	Name          string            `bun:"name"`
	Score         int64             `bun:"score"`
	Meta          map[string]string `bun:"meta"`
	DeletedAt     time.Time         `bun:"deleted_at,soft_delete,nullzero"`
	Books         []*traceBook      `bun:"rel:has-many,join:id=author_id"`
	Tags          []*traceTag       `bun:"m2m:credo_trace_links,join:Author=Tag"`
}

type traceBook struct {
	bun.BaseModel `bun:"table:credo_trace_books,alias:b"`
	ID            int64        `bun:"id,pk"`
	AuthorID      string       `bun:"author_id"`
	Author        *traceAuthor `bun:"rel:belongs-to,join:author_id=id"`
}

type traceTag struct {
	bun.BaseModel `bun:"table:credo_trace_tags,alias:tg"`
	ID            string `bun:"id,pk"`
}

type traceLink struct {
	bun.BaseModel `bun:"table:credo_trace_links,alias:l"`
	AuthorID      string       `bun:"author_id,pk"`
	Author        *traceAuthor `bun:"rel:belongs-to,join:author_id=id"`
	TagID         string       `bun:"tag_id,pk"`
	Tag           *traceTag    `bun:"rel:belongs-to,join:tag_id=id"`
}

func (*traceBook) BeforeAppendModel(context.Context, bun.Query) error { return nil }

// tracedStatement is what a tracer was told, and the error its scope ended with.
type tracedStatement struct {
	system, op, table, text string
	ended                   bool
	err                     error
}

type statementRecorder struct {
	mu   sync.Mutex
	seen []*tracedStatement
}

type tracedKey struct{}

func (r *statementRecorder) trace(ctx context.Context, q store.Query) (context.Context, func(error)) {
	s := &tracedStatement{system: q.System, op: q.Operation, table: q.Table, text: q.Statement()}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, s)
	return context.WithValue(ctx, tracedKey{}, s), func(err error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		s.ended, s.err = true, err
	}
}

// take returns the statements since the last call.
func (r *statementRecorder) take() []*tracedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := r.seen
	r.seen = nil
	return seen
}

func TestTraceConformance_SQLite(t *testing.T) {
	runTraceConformance(t, t.Context(), func(opts ...sqldb.Option) *sqldb.DB { return openTestDB(t, opts...) }, "sqlite")
}

// runTraceConformance runs the suite on the database open opens. It owns the
// credo_trace tables.
func runTraceConformance(t *testing.T, ctx context.Context, open func(...sqldb.Option) *sqldb.DB, system string) {
	t.Helper()
	rec := &statementRecorder{}
	db := open(sqldb.WithQueryTracer(rec.trace))
	db.Client().RegisterModel((*traceLink)(nil))
	tables := []string{"credo_trace_authors", "credo_trace_books", "credo_trace_tags", "credo_trace_links"}
	drop := func(ctx context.Context) {
		for _, table := range tables {
			if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
				t.Errorf("drop %s: %v", table, err)
			}
		}
	}
	drop(ctx)
	t.Cleanup(func() { drop(context.WithoutCancel(ctx)) })
	for _, ddl := range []string{
		"CREATE TABLE credo_trace_authors (id VARCHAR(64) PRIMARY KEY, name VARCHAR(191) NOT NULL, score BIGINT NOT NULL, meta JSON, deleted_at TIMESTAMP NULL)",
		"CREATE TABLE credo_trace_books (id BIGINT PRIMARY KEY, author_id VARCHAR(64) NOT NULL)",
		"CREATE TABLE credo_trace_tags (id VARCHAR(64) PRIMARY KEY)",
		"CREATE TABLE credo_trace_links (author_id VARCHAR(64) NOT NULL, tag_id VARCHAR(64) NOT NULL, PRIMARY KEY (author_id, tag_id))",
	} {
		if _, err := db.Exec(ctx, ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}
	rec.take()

	author := func(suffix string) *traceAuthor {
		return &traceAuthor{ID: traceMarker + suffix, Name: traceMarker, Score: traceNumber, Meta: map[string]string{traceMarker: traceMarker}}
	}
	upsert := func(q *sqldb.InsertQuery) *sqldb.InsertQuery {
		if system == "mysql" {
			return q.On("DUPLICATE KEY UPDATE").Set("name = ?", traceMarker)
		}
		return q.On("CONFLICT (id) DO UPDATE").Set("name = ?", traceMarker)
	}

	cases := []struct {
		name string
		run  func(ctx context.Context) error
		// ops are "OPERATION table" of each statement; has is in the last text.
		ops []string
		has string
	}{
		{"insert", func(ctx context.Context) error {
			_, err := db.Insert(author("1")).Exec(ctx)
			return err
		}, []string{"INSERT credo_trace_authors"}, "VALUES (?, ?, ?, ?"},
		{"bulk insert", func(ctx context.Context) error {
			_, err := db.Insert(&[]*traceAuthor{author("2"), author("3")}).Exec(ctx)
			return err
		}, []string{"INSERT credo_trace_authors"}, "VALUES (?, ?, ?, ?"},
		{"upsert", func(ctx context.Context) error {
			_, err := upsert(db.Insert(author("1"))).Exec(ctx)
			return err
		}, []string{"INSERT credo_trace_authors"}, "name = ?"},
		{"insert with a model hook", func(ctx context.Context) error {
			_, err := db.Insert(&[]*traceBook{{ID: traceNumber, AuthorID: traceMarker + "1"}, {ID: traceNumber + 1, AuthorID: traceMarker + "2"}}).Exec(ctx)
			return err
		}, []string{"INSERT credo_trace_books"}, "VALUES (?, ?)"},
		{"native builder of an insert from a map", func(ctx context.Context) error {
			_, err := db.Conn(ctx).NewInsert().Model(&map[string]any{"id": traceMarker}).TableExpr("credo_trace_tags").Exec(ctx)
			return err
		}, []string{"INSERT credo_trace_tags"}, "VALUES (?)"},
		{"link", func(ctx context.Context) error {
			_, err := db.Insert(&traceLink{AuthorID: traceMarker + "1", TagID: traceMarker}).Exec(ctx)
			return err
		}, []string{"INSERT credo_trace_links"}, "VALUES (?, ?)"},
		{"select", func(ctx context.Context) error {
			var out []traceAuthor
			return db.Select(&out).Where("a.name = ?", traceMarker).Where("a.id IN (?)", bun.List([]string{traceMarker, traceMarker + "1"})).
				OrderExpr("a.score > ? DESC", traceNumber).Limit(traceNumber).Offset(1).Scan(ctx)
		}, []string{"SELECT credo_trace_authors"}, "LIMIT ? OFFSET ?"},
		{"filter", func(ctx context.Context) error {
			var out []traceAuthor
			return db.Select(&out).ApplyFilter(func(f *sqldb.Filter) { f.Where("a.name = ?", traceMarker).WhereOr("a.score = ?", traceNumber) }).Scan(ctx)
		}, []string{"SELECT credo_trace_authors"}, "name = ?"},
		{"count", func(ctx context.Context) error {
			_, err := db.Select((*traceAuthor)(nil)).Where("a.name = ?", traceMarker).Count(ctx)
			return err
		}, []string{"SELECT credo_trace_authors"}, "name = ?"},
		{"exists", func(ctx context.Context) error {
			_, err := db.Select((*traceAuthor)(nil)).Where("a.name = ?", traceMarker).Exists(ctx)
			return err
		}, []string{"SELECT credo_trace_authors"}, "name = ?"},
		{"relations", func(ctx context.Context) error {
			var out []traceAuthor
			return db.Conn(ctx).NewSelect().Model(&out).Relation("Books", func(q *bun.SelectQuery) *bun.SelectQuery {
				return q.Where("b.id >= ?", traceNumber)
			}).Relation("Tags").Order("a.id").Scan(ctx)
		}, []string{"SELECT credo_trace_authors", "SELECT credo_trace_books", "SELECT credo_trace_tags"}, "IN (?"},
		{"join relation", func(ctx context.Context) error {
			var out []traceBook
			return db.Conn(ctx).NewSelect().Model(&out).Relation("Author").Where("author.name = ?", traceMarker).Scan(ctx)
		}, []string{"SELECT credo_trace_books"}, "name = ?"},
		{"with", func(ctx context.Context) error {
			var n int
			sub := db.Conn(ctx).NewSelect().Model((*traceAuthor)(nil)).Column("id").Where("a.name = ?", traceMarker)
			return db.Conn(ctx).NewSelect().With("x", sub).TableExpr("x").ColumnExpr("COUNT(*)").Where("id <> ?", traceMarker).Scan(ctx, &n)
		}, []string{"SELECT credo_trace_authors"}, "WITH"},
		{"subquery", func(ctx context.Context) error {
			var out []traceBook
			sub := db.Conn(ctx).NewSelect().Model((*traceAuthor)(nil)).Column("id").Where("a.name = ?", traceMarker)
			return db.Conn(ctx).NewSelect().Model(&out).Where("b.author_id IN (?)", sub).Scan(ctx)
		}, []string{"SELECT credo_trace_books"}, "IN (?)"},
		{"union", func(ctx context.Context) error {
			var out []traceTag
			other := db.Conn(ctx).NewSelect().Model((*traceTag)(nil)).Where("tg.id = ?", traceMarker)
			return db.Conn(ctx).NewSelect().Model(&out).Where("tg.id <> ?", traceMarker).Union(other).Scan(ctx)
		}, []string{"SELECT credo_trace_tags"}, "UNION"},
		{"update", func(ctx context.Context) error {
			_, err := db.Update(author("1")).Column("name", "score", "meta").WherePK().Exec(ctx)
			return err
		}, []string{"UPDATE credo_trace_authors"}, "= ?"},
		{"update set", func(ctx context.Context) error {
			_, err := db.Update((*traceAuthor)(nil)).Set("name = ?", traceMarker).Where("score = ?", traceNumber).Exec(ctx)
			return err
		}, []string{"UPDATE credo_trace_authors"}, "SET name = ?"},
		{"soft delete", func(ctx context.Context) error {
			_, err := db.Delete((*traceAuthor)(nil)).Where("a.id = ?", traceMarker+"2").Exec(ctx)
			return err
		}, []string{"DELETE credo_trace_authors"}, "id = ?"},
		{"delete", func(ctx context.Context) error {
			_, err := db.Delete((*traceBook)(nil)).Where("author_id = ?", traceMarker+"2").Exec(ctx)
			return err
		}, []string{"DELETE credo_trace_books"}, "author_id = ?"},
		{"raw", func(ctx context.Context) error {
			_, err := db.Exec(ctx, "update credo_trace_authors set score = ? where name = ?", traceNumber, traceMarker)
			return err
		}, []string{"UPDATE "}, "score = ?"},
		{"raw with literals", func(ctx context.Context) error {
			_, err := db.Exec(ctx, "UPDATE credo_trace_authors SET score = 735091 WHERE name = 'plant''value'")
			return err
		}, []string{"UPDATE "}, "score = ? WHERE name = ?"},
		{"raw through the connection", func(ctx context.Context) error {
			_, err := db.Conn(ctx).ExecContext(ctx, "UPDATE credo_trace_authors SET score = ? WHERE name = ?", traceNumber, traceMarker)
			return err
		}, []string{"UPDATE "}, "score = ? WHERE name = ?"},
		{"a table with an argument", func(ctx context.Context) error {
			var n int
			return db.Conn(ctx).NewSelect().TableExpr("(SELECT ? AS v) AS q", traceMarker).ColumnExpr("COUNT(*)").Scan(ctx, &n)
		}, []string{"SELECT "}, "SELECT ? AS v"},
		{"transaction", func(ctx context.Context) error {
			return db.InTx(ctx, func(ctx context.Context) error {
				return db.InTx(ctx, func(ctx context.Context) error {
					_, err := db.Exec(ctx, "DELETE FROM credo_trace_tags WHERE id = ?", traceMarker+"none")
					return err
				})
			})
		}, []string{"BEGIN ", "SAVEPOINT ", "DELETE ", "RELEASE SAVEPOINT ", "COMMIT "}, "COMMIT"},
		{"rollback", func(ctx context.Context) error {
			stop := errors.New("stop")
			err := db.InTx(ctx, func(ctx context.Context) error {
				return db.InTx(ctx, func(context.Context) error { return stop })
			})
			if !errors.Is(err, stop) {
				return err
			}
			return nil
		}, []string{"BEGIN ", "SAVEPOINT ", "ROLLBACK TO SAVEPOINT ", "ROLLBACK "}, "ROLLBACK"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec.take()
			if err := tc.run(ctx); err != nil {
				t.Fatal(err)
			}
			seen := rec.take()
			var ops []string
			for _, s := range seen {
				ops = append(ops, s.op+" "+s.table)
				if s.system != system || !s.ended || s.err != nil {
					t.Errorf("%s: system %q, ended %t with %v", s.op, s.system, s.ended, s.err)
				}
				if s.text == "" {
					t.Errorf("%s: the text was left out", s.op)
				}
				for _, value := range []string{"plant", "735091", "735092", "SP_"} {
					if strings.Contains(s.text+s.op+s.table, value) {
						t.Errorf("%q is in %q (%q)", value, s.text, ops)
					}
				}
			}
			if !slices.Equal(ops, tc.ops) {
				t.Errorf("statements %q, want %q", ops, tc.ops)
			}
			if n := len(seen); n > 0 && !strings.Contains(seen[n-1].text, tc.has) {
				t.Errorf("text %q, want %q in it", seen[n-1].text, tc.has)
			}
		})
	}

	t.Run("a missing row is no error", func(t *testing.T) {
		rec.take()
		var out traceAuthor
		if err := db.Select(&out).Where("a.id = ?", traceMarker+"none").Scan(ctx); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("Scan = %v, want ErrNotFound", err)
		}
		if s := rec.take()[0]; !s.ended || s.err != nil {
			t.Errorf("ended %t with %v, want nil", s.ended, s.err)
		}
	})
	t.Run("a failure has its kind", func(t *testing.T) {
		rec.take()
		if _, err := db.Insert(author("1")).Exec(ctx); !errors.Is(err, store.ErrAlreadyExists) {
			t.Fatalf("Exec = %v, want ErrAlreadyExists", err)
		}
		if kind, _ := fault.KindOf(rec.take()[0].err); kind != fault.KindAlreadyExists {
			t.Errorf("kind %q, want already_exists", kind)
		}
	})
}
