package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"

	"github.com/credo-go/credo/store"
)

// WithQueryTracer gives the DB a tracer that is called for every statement it
// sends: those of the proxies and of [DB.Conn] and [DB.Client], the statements
// that load a relation, migrations, and BEGIN, COMMIT, ROLLBACK and the
// savepoints of [DB.InTx]. A ping is no statement.
//
// The statement's text has a question mark in the place of each value, a
// literal an application wrote into its SQL included. It shows the statement's
// shape: a bulk insert has one row of question marks, and an alias or a
// quoting may differ from what was sent. A text whose values cannot be told
// from the rest, because it has a comment to the end of a line, a dollar-quoted
// string or a backslash in a string, is left out.
//
// A panic of the tracer is logged at Error, and the statement goes on
// untraced. A nil tracer is ignored.
func WithQueryTracer(t store.QueryTracer) Option {
	return func(o *options) {
		o.queryTracer = t
	}
}

// systemNames are the families' names in OpenTelemetry's vocabulary.
var systemNames = map[driverFamily]string{
	driverFamilyPostgres: "postgresql",
	driverFamilyMySQL:    "mysql",
	driverFamilySQLite:   "sqlite",
}

// queryHook calls a store.QueryTracer from Bun's hook.
type queryHook struct {
	tracer store.QueryTracer
	system string
	db     *DB
}

var _ bun.QueryHook = (*queryHook)(nil)

func newQueryHook(db *DB, t store.QueryTracer) *queryHook {
	system, ok := systemNames[db.family]
	if !ok {
		system = "other_sql"
	}
	return &queryHook{tracer: t, system: system, db: db}
}

// endKey is the event's stash key of the scope's end.
type endKey struct{}

// BeforeQuery implements bun.QueryHook.
func (h *queryHook) BeforeQuery(ctx context.Context, event *bun.QueryEvent) (queryCtx context.Context) {
	defer func() {
		if rvr := recover(); rvr != nil {
			queryCtx = ctx
			h.panicked(ctx, rvr)
		}
	}()
	op := operation(event)
	traced, end := h.tracer(ctx, store.Query{
		System:    h.system,
		Operation: op,
		Table:     tableName(event),
		Statement: func() string { return h.statement(event, op) },
	})
	if end != nil {
		event.Stash = map[any]any{endKey{}: end}
	}
	if traced == nil {
		return ctx
	}
	return traced
}

// AfterQuery implements bun.QueryHook.
func (h *queryHook) AfterQuery(ctx context.Context, event *bun.QueryEvent) {
	end, ok := event.Stash[endKey{}].(func(error))
	if !ok {
		return
	}
	defer func() {
		if rvr := recover(); rvr != nil {
			h.panicked(ctx, rvr)
		}
	}()
	err := event.Err
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = nil
	case errors.Is(err, sql.ErrTxDone) && event.Query == "ROLLBACK":
		// database/sql already rolled back, when the transaction's context
		// ended.
		err = nil
	}
	end(h.db.mapError(ctx, err))
}

func (h *queryHook) panicked(ctx context.Context, rvr any) {
	h.db.hookLogger().LogAttrs(ctx, slog.LevelError, "sqldb: query tracer panicked", slog.String("panic", fmt.Sprint(rvr)))
}

// operation returns what the statement does. Bun names it for a query of a
// builder; a raw one's is its first word.
func operation(event *bun.QueryEvent) string {
	if q := event.IQuery; q != nil {
		if _, raw := q.(*bun.RawQuery); !raw {
			return q.Operation()
		}
	}
	text := strings.TrimLeft(event.Query, " \t\r\n(")
	n := 0
	for n < len(text) && isLetter(text[n]) {
		n++
	}
	if n == 0 || n > 16 {
		return ""
	}
	word := strings.ToUpper(text[:n])
	if event.IQuery == nil {
		// Bun writes these itself, with a random name.
		switch {
		case strings.HasPrefix(event.Query, "ROLLBACK TO SAVEPOINT "):
			return "ROLLBACK TO SAVEPOINT"
		case strings.HasPrefix(event.Query, "RELEASE SAVEPOINT "):
			return "RELEASE SAVEPOINT"
		}
	}
	return word
}

func isLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// tableExpr matches a table with or without a schema and an alias.
var tableExpr = regexp.MustCompile("^([\\pL_\"`][\\pL\\pN_.\"`]*)(?i:\\s+(?:AS\\s+)?[\\pL_\"`][\\pL\\pN_\"`]*)?$")

// tableName returns the table of a builder's query. An expression that is no
// plain table, which may hold a value, has none.
func tableName(event *bun.QueryEvent) string {
	if event.IQuery == nil {
		return ""
	}
	name := event.IQuery.GetTableName()
	if isPlainName(name) {
		return name
	}
	m := tableExpr.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return strings.ReplaceAll(strings.ReplaceAll(m[1], `"`, ""), "`", "")
}

// isPlainName reports whether name is one word, as a model's table is.
func isPlainName(name string) bool {
	if name == "" || isDigit(name[0]) {
		return false
	}
	for i := range len(name) {
		if !isWord(name[i]) {
			return false
		}
	}
	return true
}

// statement returns the statement's text without its values. The text is
// built anew with Bun's placeholder generator, which writes ? for each value.
// The key list of a relation's query was formatted before the query was
// built, and a literal is part of the text, so withoutLiterals follows.
func (h *queryHook) statement(event *bun.QueryEvent, op string) (text string) {
	switch op {
	case "SAVEPOINT", "RELEASE SAVEPOINT", "ROLLBACK TO SAVEPOINT":
		return op // the name is random
	}
	defer func() {
		if rvr := recover(); rvr != nil {
			text = ""
		}
	}()
	text = event.QueryTemplate
	if event.IQuery != nil {
		b, err := event.IQuery.AppendQuery(schema.NewNopQueryGen(), nil)
		if err != nil {
			return ""
		}
		text = string(b)
	}
	text, ok := withoutLiterals(h.db.family, text)
	if !ok {
		return ""
	}
	return text
}
