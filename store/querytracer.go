package store

import "context"

// QueryTracer opens the telemetry scope of one statement: a span, for an
// OpenTelemetry adapter. A store calls it before it sends the statement, with
// the context of the call. It returns the context the driver receives, which
// must derive from ctx; nil keeps ctx. end, when not nil, is called when the
// statement has answered, with the error the store classified ([KindOf] reads
// its kind), or nil. A row that does not exist is an answer, not an error.
//
// It is called from every goroutine that uses the store. For sqldb it is
// given to a database with sqldb.WithQueryTracer; the observability module
// has an implementation.
type QueryTracer func(ctx context.Context, q Query) (queryCtx context.Context, end func(err error))

// Query describes a statement to a [QueryTracer]. No field holds a value of
// the statement: neither an argument nor a literal.
type Query struct {
	// System is the database in OpenTelemetry's vocabulary: postgresql, mysql,
	// sqlite, or other_sql.
	System string

	// Operation is what the statement does, in upper case: SELECT, INSERT,
	// BEGIN, SAVEPOINT. It is empty when the store cannot tell.
	Operation string

	// Table is the statement's first table, empty when the store cannot tell.
	Table string

	// Statement returns the statement's text with a question mark for each
	// value, or "" when the store cannot tell values from the rest. Building
	// it costs about what building the statement did, so a tracer calls it only
	// for a scope that is recorded. It is valid until the tracer returns.
	Statement func() string
}
