// Package pagination provides generic, ORM-agnostic types and utilities
// for paginated API responses.
//
// The package defines request binding structs, a generic result type, and
// sort validation — all with zero external dependencies. Actual query
// execution (COUNT + LIMIT/OFFSET) lives in ORM-specific adapters such as
// the [github.com/credo-go/credo/store/sqldb.SelectQuery.Page] terminal.
//
// # Request Binding
//
// [PageRequest] and [SortRequest] are embeddable structs that work with
// BindQuery via query tags:
//
//	type BranchFilter struct {
//	    pagination.PageRequest
//	    pagination.SortRequest
//	    Search string `query:"search"`
//	}
//
// [PageRequest.Normalize] and [PageRequest.Validate] are forgiving input-policy
// operations: they apply defaults and clamp PerPage in place. Execution is a
// separate, strict boundary. [PageRequest.Offset] returns (int, error), never
// mutates or normalizes the request, and wraps [ErrInvalidPageRequest] when Page
// or PerPage is non-positive or the multiplication would overflow int.
// ORM adapters may impose a narrower execution range of their own.
//
// # Page Construction and Mapping
//
// A [Page] carries pagination metadata (Total, Page, PerPage, TotalPages) that
// is computed once — by [NewPage] or by a query terminal such as sqldb's
// SelectQuery.Page — and never recomputed or hand-copied afterward. NewPage
// computes the ceiling without an addition that can overflow at MaxInt64:
//
//	page := pagination.NewPage(dtos, total, filter.Page, filter.PerPage)
//
// To turn a page of database models into a page of response DTOs, use
// [Page.Map]; it transforms the records and carries the metadata over:
//
//	dtoPage := modelPage.Map(func(m Model) DTO { return toDTO(m) })
//
// # JSON Response
//
// A [Page] is a JSON body by itself: its tags name the members records,
// total_count, page, per_page and total_pages. An application without a
// response envelope writes the page:
//
//	return c.Response().JSON(http.StatusOK, page)
//
// An application whose responses go through a success renderer splits the
// page with [Page.ToDataMeta] and hands the two parts to Render, so the
// envelope carries the records as its data and the [Meta] as its metadata:
//
//	data, meta := page.ToDataMeta()
//	return c.Render(http.StatusOK, data, credo.RenderMeta(meta))
//
// Without a renderer, Render writes the data alone and reports the dropped
// metadata, so that path is for an application with an envelope.
//
// # Sort Safety
//
// [SortRequest.ValidateSort] rejects unknown sort fields via a whitelist,
// preventing SQL injection through ORDER BY clauses:
//
//	col, ord := filter.SortRequest.ValidateSort(sortCfg)
//
// Maturity: beta
package pagination
