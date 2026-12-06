package sqldb

import "github.com/uptrace/bun"

// Filter adds predicates to the WHERE clause of the select, update or delete
// query that [SelectQuery.ApplyFilter], [UpdateQuery.ApplyFilter] or
// [DeleteQuery.ApplyFilter] runs it on, so one function scopes all three:
//
//	func tenantScope(id int64) func(*sqldb.Filter) {
//		return func(f *sqldb.Filter) { f.Where("tenant_id = ?", id) }
//	}
//
//	page, err := db.Select().ApplyFilter(tenantScope(id)).Page[Order](ctx, req)
//	_, err = db.Update((*Order)(nil)).Set("status = ?", s).ApplyFilter(tenantScope(id)).Exec(ctx)
//	_, err = db.Delete((*Order)(nil)).ApplyFilter(tenantScope(id)).Exec(ctx)
//
// Each ApplyFilter call adds the conditions its callback adds as one
// parenthesized group, joined to the rest of the WHERE clause with AND, so an
// OR inside one callback never reaches a condition another call added. With
// tenantScope(1) and then a callback that adds Where("status = ?", "open") and
// WhereOr("status = ?", "held"), the query reads
// WHERE ((tenant_id = 1)) AND ((status = 'open') OR (status = 'held')), and
// the scope holds in the other order too. A callback that adds no condition
// adds no group. WherePK, WhereDeleted and WhereAllWithDeleted act on the
// whole query, not on the group: Bun writes their condition after every group,
// joined with AND.
//
// Filter has the predicate methods and nothing else, so a callback cannot
// change a select's projection, sort or window: a query scoped through it
// keeps its automatic total in Count and Page. A callback that needs more than
// predicates uses the query's Apply. A Filter is valid only during the callback
// it is passed to.
type Filter struct {
	qb bun.QueryBuilder
}

// Where adds a WHERE condition joined with AND.
func (f *Filter) Where(query string, args ...any) *Filter {
	f.qb = f.qb.Where(query, args...)
	return f
}

// WhereOr adds a WHERE condition joined with OR to the conditions added before
// it in the same callback or group. The OR stays inside the callback: each
// ApplyFilter call joins its callback's conditions to the query as one group
// with AND, and a WhereOr that begins a callback or a group begins it, with no
// OR before it. A loop of WhereOr calls inside one callback writes an OR of
// any length:
//
//	db.Select().ApplyFilter(scope).ApplyFilter(func(f *sqldb.Filter) {
//		for _, s := range statuses {
//			f.WhereOr("status = ?", s)
//		}
//	})
//
// No query proxy has WhereOr, so no OR is written at the root of a WHERE
// clause, beside a scope it would escape; see [SelectQuery.Where].
func (f *Filter) WhereOr(query string, args ...any) *Filter {
	f.qb = f.qb.WhereOr(query, args...)
	return f
}

// WhereGroup adds the conditions fn adds to its Filter as one parenthesized
// group, joined to the preceding conditions with sep (" AND " or " OR ").
func (f *Filter) WhereGroup(sep string, fn func(*Filter)) *Filter {
	f.qb = f.qb.WhereGroup(sep, func(qb bun.QueryBuilder) bun.QueryBuilder {
		group := &Filter{qb: qb}
		if fn != nil {
			fn(group)
		}
		return group.qb
	})
	return f
}

// WherePK adds a WHERE condition on the model's primary key columns, or on
// cols when given.
func (f *Filter) WherePK(cols ...string) *Filter {
	f.qb = f.qb.WherePK(cols...)
	return f
}

// WhereDeleted limits a soft-delete model's query to the soft-deleted rows.
func (f *Filter) WhereDeleted() *Filter {
	f.qb = f.qb.WhereDeleted()
	return f
}

// WhereAllWithDeleted includes a soft-delete model's soft-deleted rows.
func (f *Filter) WhereAllWithDeleted() *Filter {
	f.qb = f.qb.WhereAllWithDeleted()
	return f
}

// applyFilter adds the conditions fn adds to a Filter over qb as one group,
// joined to the query's WHERE clause with AND. Bun's query builders write
// through to the query they were taken from, so the group lands on that query,
// and Bun adds no group for a callback that adds no condition.
func applyFilter(qb bun.QueryBuilder, fn func(*Filter)) {
	if fn == nil {
		return
	}
	(&Filter{qb: qb}).WhereGroup(" AND ", fn)
}
