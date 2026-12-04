package sqldb_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/credo-go/credo/pagination"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
)

// countSoftItem is countItem with the table's soft-delete column, for the
// soft-delete predicates a Filter forwards.
type countSoftItem struct {
	bun.BaseModel `bun:"table:credo_count_items,alias:ci"`
	ID            int64     `bun:"id,pk"`
	Tenant        string    `bun:"tenant"`
	Grp           string    `bun:"grp"`
	Name          string    `bun:"name"`
	DeletedAt     time.Time `bun:"deleted_at,soft_delete,nullzero"`
}

// groupFilter is a callback with an OR inside it: grp = first OR grp = second.
func groupFilter(first, second string) func(*sqldb.Filter) {
	return func(f *sqldb.Filter) { f.Where("grp = ?", first).WhereOr("grp = ?", second) }
}

// filterIDs returns the ids q selects, in id order.
func filterIDs(t *testing.T, ctx context.Context, q *sqldb.SelectQuery) []int64 {
	t.Helper()
	ids := []int64{}
	if err := q.Column("id").OrderExpr("ci.id").Scan(ctx, &ids); err != nil {
		t.Fatalf("Scan(ids) = %v", err)
	}
	return ids
}

func assertIDs(t *testing.T, what string, got, want []int64) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = ids %v, want %v", what, got, want)
	}
}

func assertRowsAffected(t *testing.T, what string, res interface{ RowsAffected() (int64, error) }, want int64) {
	t.Helper()
	n, err := res.RowsAffected()
	if err != nil {
		t.Fatalf("%s RowsAffected() = %v", what, err)
	}
	if n != want {
		t.Fatalf("%s affected %d rows, want %d", what, n, want)
	}
}

// testApplyFilterGroups pins that each ApplyFilter call adds the conditions
// its callback adds as one group joined to the query with AND, on a select, an
// update and a delete, so an OR inside one callback never reaches a scope
// another call added.
//
// In countFixture, tenant a holds rows 1, 2, 3 and 7, and grp y or z holds 3,
// 4, 5, 6 and 7. Without the groups, a scope followed by the OR filter reads
// (tenant a AND grp y) OR grp z and also returns 5 and 6, and the other order
// reads grp y OR (grp z AND tenant a) and also returns 4.
func testApplyFilterGroups(t *testing.T, ctx context.Context, db *sqldb.DB, recorder *countRecorder) {
	scope := tenantScope("a")
	orFilter := groupFilter("y", "z")
	scoped := []int64{3, 7}
	orders := []struct {
		name          string
		first, second func(*sqldb.Filter)
	}{
		{name: "scope then or", first: scope, second: orFilter},
		{name: "or then scope", first: orFilter, second: scope},
	}

	for _, order := range orders {
		t.Run("select "+order.name, func(t *testing.T) {
			seedCountItems(t, ctx, db)
			recorder.Reset()
			got := filterIDs(t, ctx, db.Select((*countItem)(nil)).ApplyFilter(order.first).ApplyFilter(order.second))
			assertIDs(t, "scoped select", got, scoped)
			if order.name != "scope then or" {
				return
			}
			queries := recorder.Queries()
			const want = "((tenant = 'a')) AND ((grp = 'y') OR (grp = 'z'))"
			if len(queries) != 1 || !strings.Contains(queries[0], want) {
				t.Fatalf("select statements = %q, want one whose WHERE clause reads %s", queries, want)
			}
		})

		t.Run("update "+order.name, func(t *testing.T) {
			seedCountItems(t, ctx, db)
			res, err := db.Update((*countItem)(nil)).Set("name = ?", "hit").
				ApplyFilter(order.first).ApplyFilter(order.second).Exec(ctx)
			if err != nil {
				t.Fatalf("scoped Update = %v", err)
			}
			assertRowsAffected(t, "scoped Update", res, 2)
			got := filterIDs(t, ctx, db.Select((*countItem)(nil)).Where("name = ?", "hit"))
			assertIDs(t, "rows the scoped Update changed", got, scoped)
		})

		t.Run("delete "+order.name, func(t *testing.T) {
			seedCountItems(t, ctx, db)
			res, err := db.Delete((*countItem)(nil)).
				ApplyFilter(order.first).ApplyFilter(order.second).Exec(ctx)
			if err != nil {
				t.Fatalf("scoped Delete = %v", err)
			}
			assertRowsAffected(t, "scoped Delete", res, 2)
			got := filterIDs(t, ctx, db.Select((*countItem)(nil)))
			assertIDs(t, "rows the scoped Delete left", got, []int64{1, 2, 4, 5, 6})
		})

		t.Run("Count and Page "+order.name, func(t *testing.T) {
			seedCountItems(t, ctx, db)
			total, err := db.Select((*countItem)(nil)).ApplyFilter(order.first).ApplyFilter(order.second).Count(ctx)
			if err != nil || total != 2 {
				t.Fatalf("scoped Count() = %d, %v; want 2", total, err)
			}
			page, err := db.Select().ApplyFilter(order.first).ApplyFilter(order.second).OrderExpr("ci.id").
				Page[countItem](ctx, &pagination.PageRequest{Page: 2, PerPage: 1})
			if err != nil {
				t.Fatalf("scoped Page() = %v", err)
			}
			if page.Total != 2 || len(page.Records) != 1 || page.Records[0].ID != 7 {
				t.Fatalf("scoped Page() = total %d, records %+v; want total 2 and row 7", page.Total, page.Records)
			}
		})
	}

	t.Run("a loop of WhereOr inside one callback", func(t *testing.T) {
		seedCountItems(t, ctx, db)
		anyGroup := func(f *sqldb.Filter) {
			for _, grp := range []string{"y", "z"} {
				f.WhereOr("grp = ?", grp)
			}
		}
		got := filterIDs(t, ctx, db.Select((*countItem)(nil)).ApplyFilter(scope).ApplyFilter(anyGroup))
		assertIDs(t, "scoped select", got, scoped)
		total, err := db.Select((*countItem)(nil)).ApplyFilter(scope).ApplyFilter(anyGroup).Count(ctx)
		if err != nil || total != 2 {
			t.Fatalf("scoped Count() = %d, %v; want 2", total, err)
		}
	})

	t.Run("a callback that begins with WhereOr begins its group", func(t *testing.T) {
		seedCountItems(t, ctx, db)
		// Without the group this reads tenant a OR grp z.
		got := filterIDs(t, ctx, db.Select((*countItem)(nil)).ApplyFilter(scope).
			ApplyFilter(func(f *sqldb.Filter) { f.WhereOr("grp = ?", "z") }))
		assertIDs(t, "scoped select", got, []int64{7})
	})

	t.Run("a callback that adds nothing adds no group", func(t *testing.T) {
		seedCountItems(t, ctx, db)
		empty := func(*sqldb.Filter) {}
		recorder.Reset()
		got := filterIDs(t, ctx, db.Select((*countItem)(nil)).ApplyFilter(empty))
		assertIDs(t, "select with an empty callback", got, []int64{1, 2, 3, 4, 5, 6, 7})
		if queries := recorder.Queries(); len(queries) != 1 || strings.Contains(strings.ToUpper(queries[0]), " WHERE ") {
			t.Fatalf("select statements = %q, want one without a WHERE clause", queries)
		}
		got = filterIDs(t, ctx, db.Select((*countItem)(nil)).ApplyFilter(empty).ApplyFilter(scope))
		assertIDs(t, "scoped select", got, []int64{1, 2, 3, 7})

		// A delete whose callbacks add nothing has no WHERE clause, which Bun
		// refuses before it runs.
		if _, err := db.Delete((*countItem)(nil)).ApplyFilter(empty).Exec(ctx); err == nil {
			t.Fatal("Delete with an empty callback = nil error, want Bun's refusal of a delete without a WHERE clause")
		}
		got = filterIDs(t, ctx, db.Select((*countItem)(nil)))
		assertIDs(t, "rows after the refused Delete", got, []int64{1, 2, 3, 4, 5, 6, 7})
	})

	t.Run("a nil callback is a no-op", func(t *testing.T) {
		seedCountItems(t, ctx, db)
		recorder.Reset()
		total, err := db.Select((*countItem)(nil)).ApplyFilter(nil).Count(ctx)
		if err != nil || total != 7 {
			t.Fatalf("Count() with a nil callback = %d, %v; want 7", total, err)
		}
		if queries := recorder.Queries(); len(queries) != 1 || strings.Contains(strings.ToUpper(queries[0]), " WHERE ") {
			t.Fatalf("Count statements = %q, want one without a WHERE clause", queries)
		}
		got := filterIDs(t, ctx, db.Select((*countItem)(nil)).ApplyFilter(nil).ApplyFilter(scope))
		assertIDs(t, "scoped select", got, []int64{1, 2, 3, 7})
		res, err := db.Update((*countItem)(nil)).Set("name = ?", "hit").ApplyFilter(nil).ApplyFilter(scope).Exec(ctx)
		if err != nil {
			t.Fatalf("scoped Update = %v", err)
		}
		assertRowsAffected(t, "scoped Update", res, 4)
	})

	t.Run("WherePK inside a callback is joined with AND", func(t *testing.T) {
		seedCountItems(t, ctx, db)
		pk := func(f *sqldb.Filter) { f.WherePK() }

		own := countItem{ID: 7}
		if err := db.Select(&own).ApplyFilter(scope).ApplyFilter(pk).Scan(ctx); err != nil {
			t.Fatalf("Scan(own row) = %v", err)
		}
		if own.Tenant != "a" || own.Name != "n7" {
			t.Fatalf("Scan(own row) = %+v, want row 7", own)
		}
		other := countItem{ID: 5}
		if err := db.Select(&other).ApplyFilter(scope).ApplyFilter(pk).Scan(ctx); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("Scan(another tenant's row) = %v, want store.ErrNotFound", err)
		}
		// Without the group this reads (tenant a OR grp z) AND id = 5.
		withOr := countItem{ID: 5}
		err := db.Select(&withOr).ApplyFilter(scope).
			ApplyFilter(func(f *sqldb.Filter) { f.WherePK().WhereOr("grp = ?", "z") }).Scan(ctx)
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("Scan(another tenant's row, WherePK beside an OR) = %v, want store.ErrNotFound", err)
		}

		res, err := db.Update(&countItem{ID: 5}).Set("name = ?", "hit").ApplyFilter(scope).ApplyFilter(pk).Exec(ctx)
		if err != nil {
			t.Fatalf("Update(another tenant's row) = %v", err)
		}
		assertRowsAffected(t, "Update(another tenant's row)", res, 0)
		res, err = db.Update(&countItem{ID: 7}).Set("name = ?", "hit").ApplyFilter(scope).ApplyFilter(pk).Exec(ctx)
		if err != nil {
			t.Fatalf("Update(own row) = %v", err)
		}
		assertRowsAffected(t, "Update(own row)", res, 1)

		res, err = db.Delete(&countItem{ID: 5}).ApplyFilter(scope).ApplyFilter(pk).Exec(ctx)
		if err != nil {
			t.Fatalf("Delete(another tenant's row) = %v", err)
		}
		assertRowsAffected(t, "Delete(another tenant's row)", res, 0)
		got := filterIDs(t, ctx, db.Select((*countItem)(nil)).Where("name = ?", "hit"))
		assertIDs(t, "rows the WherePK updates changed", got, []int64{7})
	})

	t.Run("soft-delete predicates inside a callback", func(t *testing.T) {
		seedCountItems(t, ctx, db)
		// Rows 3 (tenant a, grp y) and 5 (tenant b, grp z) are soft-deleted.
		if _, err := db.Exec(ctx, "UPDATE "+countItemsTable+" SET deleted_at = CURRENT_TIMESTAMP WHERE id IN (3, 5)"); err != nil {
			t.Fatalf("soft-delete rows 3 and 5: %v", err)
		}
		for _, tt := range []struct {
			name  string
			build func() *sqldb.SelectQuery
			want  []int64
		}{
			{name: "the default hides soft-deleted rows", build: func() *sqldb.SelectQuery {
				return db.Select((*countSoftItem)(nil)).ApplyFilter(scope).ApplyFilter(orFilter)
			}, want: []int64{7}},
			{name: "WhereDeleted", build: func() *sqldb.SelectQuery {
				return db.Select((*countSoftItem)(nil)).ApplyFilter(scope).
					ApplyFilter(func(f *sqldb.Filter) { f.WhereDeleted() })
			}, want: []int64{3}},
			// Without the groups this reads ((tenant a AND grp y) OR grp z)
			// AND deleted, which also returns row 5.
			{name: "WhereDeleted beside an OR", build: func() *sqldb.SelectQuery {
				return db.Select((*countSoftItem)(nil)).ApplyFilter(scope).
					ApplyFilter(func(f *sqldb.Filter) { f.WhereDeleted().Where("grp = ?", "y").WhereOr("grp = ?", "z") })
			}, want: []int64{3}},
			{name: "WhereAllWithDeleted", build: func() *sqldb.SelectQuery {
				return db.Select((*countSoftItem)(nil)).ApplyFilter(scope).
					ApplyFilter(func(f *sqldb.Filter) { f.WhereAllWithDeleted() })
			}, want: []int64{1, 2, 3, 7}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				assertIDs(t, "select", filterIDs(t, ctx, tt.build()), tt.want)
				total, err := tt.build().Count(ctx)
				if err != nil || total != len(tt.want) {
					t.Fatalf("Count() = %d, %v; want %d", total, err, len(tt.want))
				}
			})
		}
	})

	seedCountItems(t, ctx, db)
}
