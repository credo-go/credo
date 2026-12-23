package sqldb

import (
	"testing"

	"github.com/uptrace/bun"
)

type namedQuery struct {
	bun.Query
	table string
}

func (q namedQuery) GetTableName() string { return q.table }

func TestTableName(t *testing.T) {
	for given, want := range map[string]string{
		"orders":                "orders",
		"orders AS o":           "orders",
		"orders o":              "orders",
		`"sales"."orders" AS o`: "sales.orders",
		"`orders`":              "orders",
		"":                      "",
		"12":                    "",
		"(SELECT 'x') AS q":     "",
		"f('x')":                "",
		"orders, items":         "",
		"orders AS o -- x":      "",
	} {
		if got := tableName(&bun.QueryEvent{IQuery: namedQuery{table: given}}); got != want {
			t.Errorf("tableName(%q) = %q, want %q", given, got, want)
		}
	}
	if got := tableName(&bun.QueryEvent{Query: "SELECT 1"}); got != "" {
		t.Errorf("a raw statement has the table %q", got)
	}
}
