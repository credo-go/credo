package sqldb_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/migrate"

	"github.com/credo-go/credo/fault"
	"github.com/credo-go/credo/pagination"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb"
	"github.com/credo-go/credo/store/sqldb/sqldbtest"
)

const (
	realDBItemsTable          = "credo_realdb_items"
	realDBNotesTable          = "credo_realdb_notes"
	realDBMigrationsTable     = "credo_realdb_migrations"
	realDBMigrationLocksTable = "credo_realdb_migration_locks"
	// Tables of the transactional SQL migration subtest, which registers
	// its own migration set on a second connection.
	realDBTxSQLMigrationsTable     = "credo_realdb_txsql_migrations"
	realDBTxSQLMigrationLocksTable = "credo_realdb_txsql_migration_locks"
)

type realDBItem struct {
	bun.BaseModel `bun:"table:credo_realdb_items"`
	ID            int64  `bun:"id,pk"`
	Name          string `bun:"name"`
	RequiredValue string `bun:"required_value"`
}

func TestRealDB_Contracts(t *testing.T) {
	cfg := loadRealDBConfig(t)
	db, openErr := sqldb.Open(cfg)
	if openErr != nil {
		t.Fatalf("Open() = %v", openErr)
	}
	t.Cleanup(func() {
		if shutdownErr := db.Shutdown(context.WithoutCancel(t.Context())); shutdownErr != nil {
			t.Errorf("Shutdown() = %v", shutdownErr)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	t.Run("connection config", func(t *testing.T) {
		if pingErr := db.Ping(ctx); pingErr != nil {
			t.Fatalf("Ping() = %v", pingErr)
		}
		if got := db.Stats().MaxOpenConnections; got != cfg.MaxOpen {
			t.Fatalf("Stats().MaxOpenConnections = %d, want %d", got, cfg.MaxOpen)
		}
	})

	if cleanupErr := dropRealDBTables(ctx, db); cleanupErr != nil {
		t.Fatalf("clean initial real database schema: %v", cleanupErr)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(
			context.WithoutCancel(t.Context()),
			10*time.Second,
		)
		defer cleanupCancel()
		if cleanupErr := dropRealDBTables(cleanupCtx, db); cleanupErr != nil {
			t.Errorf("clean real database schema: %v", cleanupErr)
		}
	})

	createRealDBItemsTable(t, ctx, db)
	t.Run("duplicate and not-null mapping", func(t *testing.T) {
		testRealDBErrorMapping(t, ctx, db, cfg.Driver)
	})
	if cfg.Driver == "mysql" {
		t.Run("MySQL count output names", func(t *testing.T) {
			testRealDBMySQLCountSource(t, ctx, db)
		})
	}
	t.Run("count conformance", func(t *testing.T) {
		runCountConformance(t, ctx, db)
	})
	t.Run("trace conformance", func(t *testing.T) {
		runTraceConformance(t, ctx, func(opts ...sqldb.Option) *sqldb.DB {
			traced, err := sqldb.Open(cfg, opts...)
			if err != nil {
				t.Fatalf("Open() = %v", err)
			}
			t.Cleanup(func() { _ = traced.Shutdown(context.WithoutCancel(ctx)) })
			return traced
		}, map[string]string{"pgx": "postgresql", "mysql": "mysql"}[cfg.Driver])
	})
	t.Run("count runs on the query's own connection", func(t *testing.T) {
		testRealDBCountConnection(t, ctx, db)
	})
	t.Run("commit and rollback", func(t *testing.T) {
		testRealDBTransactions(t, ctx, db)
	})
	t.Run("a test database", func(t *testing.T) {
		testRealDBTestDatabase(t, ctx, db)
	})
	t.Run("migration up lock unlock and retry", func(t *testing.T) {
		testRealDBMigrations(t, ctx, db)
	})
	t.Run("transactional SQL migration commit error", func(t *testing.T) {
		testRealDBTxSQLMigrationCommitError(t, ctx, cfg)
	})
	t.Run("NUL byte in a string argument", func(t *testing.T) {
		testRealDBNULString(t, ctx, db, cfg.Driver)
	})
	t.Run("pgx scans byte-valued columns into maps", func(t *testing.T) {
		testRealDBPgxMapScan(t, ctx, db, cfg.Driver)
	})
}

func loadRealDBConfig(t *testing.T) *sqldb.Config {
	t.Helper()

	enabled, ok := os.LookupEnv("CREDO_REAL_DB_TEST")
	if !ok {
		t.Skip("real database contracts require CREDO_REAL_DB_TEST")
	}
	if enabled != "1" {
		t.Fatalf("CREDO_REAL_DB_TEST = %q, want 1 or unset", enabled)
	}

	driver := requiredRealDBEnv(t, "CREDO_REAL_DB_DRIVER")
	switch driver {
	case "pgx", "mysql":
	default:
		t.Fatalf("CREDO_REAL_DB_DRIVER = %q, want pgx or mysql", driver)
	}

	portValue := requiredRealDBEnv(t, "CREDO_REAL_DB_PORT")
	port, portErr := strconv.Atoi(portValue)
	if portErr != nil || port < 1 || port > 65535 {
		t.Fatalf("CREDO_REAL_DB_PORT = %q, want an integer from 1 through 65535", portValue)
	}

	return &sqldb.Config{
		Driver:         driver,
		Host:           requiredRealDBEnv(t, "CREDO_REAL_DB_HOST"),
		Port:           port,
		Name:           requiredRealDBEnv(t, "CREDO_REAL_DB_NAME"),
		User:           requiredRealDBEnv(t, "CREDO_REAL_DB_USER"),
		Password:       requiredRealDBEnv(t, "CREDO_REAL_DB_PASSWORD"),
		SSLMode:        requiredRealDBEnv(t, "CREDO_REAL_DB_SSL_MODE"),
		ConnectTimeout: 5 * time.Second,
		MaxOpen:        4,
		MaxIdle:        new(2),
	}
}

func requiredRealDBEnv(t *testing.T, name string) string {
	t.Helper()
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		t.Fatalf("%s must be set and non-empty when CREDO_REAL_DB_TEST is enabled", name)
	}
	return value
}

func dropRealDBTables(ctx context.Context, db *sqldb.DB) error {
	for _, table := range []string{
		"txsql_children",
		"txsql_parents",
		realDBTxSQLMigrationLocksTable,
		realDBTxSQLMigrationsTable,
		realDBNotesTable,
		realDBMigrationLocksTable,
		realDBMigrationsTable,
		realDBItemsTable,
	} {
		if _, dropErr := db.Exec(ctx, "DROP TABLE IF EXISTS "+table); dropErr != nil {
			return fmt.Errorf("drop %s: %w", table, dropErr)
		}
	}
	return nil
}

func createRealDBItemsTable(t *testing.T, ctx context.Context, db *sqldb.DB) {
	t.Helper()
	_, createErr := db.Exec(ctx, `
		CREATE TABLE credo_realdb_items (
			id BIGINT PRIMARY KEY,
			name VARCHAR(191) NOT NULL UNIQUE,
			required_value VARCHAR(191) NOT NULL
		)
	`)
	if createErr != nil {
		t.Fatalf("create %s: %v", realDBItemsTable, createErr)
	}
}

func testRealDBErrorMapping(
	t *testing.T,
	ctx context.Context,
	db *sqldb.DB,
	driver string,
) {
	t.Helper()
	duplicateCode, constraintCode := realDBErrorCodes(t, driver)

	if _, insertErr := db.Insert(&realDBItem{
		ID:            1,
		Name:          "duplicate",
		RequiredValue: "present",
	}).Exec(ctx); insertErr != nil {
		t.Fatalf("seed duplicate row: %v", insertErr)
	}
	_, duplicateErr := db.Insert(&realDBItem{
		ID:            2,
		Name:          "duplicate",
		RequiredValue: "present",
	}).Exec(ctx)
	assertRealDBMappedError(
		t,
		duplicateErr,
		store.ErrAlreadyExists,
		fault.KindAlreadyExists,
		driver,
		duplicateCode,
	)

	_, constraintErr := db.Exec(ctx, `
		INSERT INTO credo_realdb_items (id, name, required_value)
		VALUES (3, 'not-null', NULL)
	`)
	assertRealDBMappedError(
		t,
		constraintErr,
		store.ErrConstraint,
		fault.KindConstraint,
		driver,
		constraintCode,
	)
}

func realDBErrorCodes(t *testing.T, driver string) (duplicate string, constraint string) {
	t.Helper()
	switch driver {
	case "pgx":
		return "23505", "23502"
	case "mysql":
		return "1062", "1048"
	default:
		t.Fatalf("unsupported real database driver %q", driver)
		return "", ""
	}
}

func assertRealDBMappedError(
	t *testing.T,
	got error,
	exact error,
	wantKind fault.Kind,
	driver string,
	wantCode string,
) {
	t.Helper()
	if got == nil {
		t.Fatalf("database operation error = nil, want %s", wantKind)
	}
	if !errors.Is(got, exact) {
		t.Fatalf("database operation error = %v, want %v", got, exact)
	}
	if kind, ok := store.KindOf(got); !ok || kind != wantKind {
		t.Fatalf("KindOf = (%q, %v), want (%q, true)", kind, ok, wantKind)
	}
	if store.IsTransient(got) {
		t.Fatalf("%s error must not be transient", wantKind)
	}
	structured, ok := errors.AsType[*store.Error](got)
	if !ok {
		t.Fatalf("database operation error has type %T, want *store.Error", got)
	}
	if structured.Code != wantCode {
		t.Fatalf("store.Error.Code = %q, want %q", structured.Code, wantCode)
	}
	if structured.Cause == nil || !errors.Is(got, structured.Cause) {
		t.Fatalf("store.Error did not preserve its driver cause: %#v", structured)
	}
	assertRealDBDriverCause(t, structured.Cause, driver, wantCode)
}

func assertRealDBDriverCause(t *testing.T, cause error, driver string, wantCode string) {
	t.Helper()
	switch driver {
	case "pgx":
		pgErr, ok := errors.AsType[*pgconn.PgError](cause)
		if !ok {
			t.Fatalf("driver cause has type %T, want *pgconn.PgError", cause)
		}
		if pgErr.Code != wantCode {
			t.Fatalf("pgconn.PgError.Code = %q, want %q", pgErr.Code, wantCode)
		}
	case "mysql":
		mysqlErr, ok := errors.AsType[*mysql.MySQLError](cause)
		if !ok {
			t.Fatalf("driver cause has type %T, want *mysql.MySQLError", cause)
		}
		if got := strconv.FormatUint(uint64(mysqlErr.Number), 10); got != wantCode {
			t.Fatalf("mysql.MySQLError.Number = %q, want %q", got, wantCode)
		}
	default:
		t.Fatalf("unsupported real database driver %q", driver)
	}
}

func testRealDBMySQLCountSource(t *testing.T, ctx context.Context, db *sqldb.DB) {
	t.Helper()
	if _, deleteErr := db.Exec(ctx, "DELETE FROM "+realDBItemsTable); deleteErr != nil {
		t.Fatalf("clear MySQL count-source fixture: %v", deleteErr)
	}
	if _, insertErr := db.Insert(&realDBItem{
		ID:            20,
		Name:          "MiXeD",
		RequiredValue: "present",
	}).Exec(ctx); insertErr != nil {
		t.Fatalf("seed MySQL count-source fixture: %v", insertErr)
	}
	t.Cleanup(func() {
		if _, deleteErr := db.Delete((*realDBItem)(nil)).Where("id = ?", 20).
			Exec(context.WithoutCancel(ctx)); deleteErr != nil {
			t.Errorf("delete MySQL count-source fixture: %v", deleteErr)
		}
	})

	for _, mode := range []struct {
		name      string
		statement string
		predicate string
	}{
		{
			name:      "normal sql_mode",
			statement: "SET SESSION sql_mode = ''",
			predicate: "FIND_IN_SET('NO_BACKSLASH_ESCAPES', @@SESSION.sql_mode) = 0",
		},
		{
			name:      "NO_BACKSLASH_ESCAPES",
			statement: "SET SESSION sql_mode = 'NO_BACKSLASH_ESCAPES'",
			predicate: "FIND_IN_SET('NO_BACKSLASH_ESCAPES', @@SESSION.sql_mode) > 0",
		},
	} {
		t.Run(mode.name, func(t *testing.T) {
			withRealDBMySQLMode(t, ctx, db, mode.statement, func(conn *sql.Conn) {
				const bindSecret = "credo-count-bind-secret"

				// A projection that repeats an output name is counted through
				// Bun's derived source only with GroupExpr or Distinct; MySQL
				// rejects the repeated name there with 1060, which the count
				// wraps with ErrUnsupportedCountQuery.
				_, countErr := db.Select((*realDBItem)(nil)).
					Conn(conn).
					Distinct().
					ColumnExpr("?TableAlias.id AS duplicate_output").
					ColumnExpr("?TableAlias.name AS duplicate_output").
					Where("?TableAlias.required_value = ?", bindSecret).
					Where(mode.predicate).
					Count(ctx)
				assertRealDBMySQL1060(t, countErr, true, bindSecret)

				_, pageErr := db.Select().
					Conn(conn).
					ColumnExpr("?TableAlias.id AS duplicate_output").
					ColumnExpr("?TableAlias.name AS duplicate_output").
					GroupExpr("?TableAlias.id").
					Where("?TableAlias.required_value = ?", bindSecret).
					Where(mode.predicate).
					Page[realDBItem](ctx, &pagination.PageRequest{Page: 1, PerPage: 10})
				assertRealDBMySQL1060(t, pageErr, true, bindSecret)

				// These positive pages make both the count and the data query
				// depend on the leased connection's session mode. Losing the Conn
				// makes the NO_BACKSLASH_ESCAPES case return the wrong window.
				plainPage, plainErr := db.Select().
					Conn(conn).
					Where(mode.predicate).
					Page[realDBItem](ctx, &pagination.PageRequest{Page: 1, PerPage: 10})
				if plainErr != nil {
					t.Fatalf("plain Page() = %v", plainErr)
				}
				if plainPage.Total != 1 || len(plainPage.Records) != 1 ||
					plainPage.Records[0].ID != 20 {
					t.Fatalf("plain Page() = %+v, want one complete fixture row", plainPage)
				}

				distinctPage, distinctErr := db.Select().
					Conn(conn).
					Distinct().
					ColumnExpr("LOWER(?TableAlias.name) name").
					Where(mode.predicate).
					Page[realDBItem](ctx, &pagination.PageRequest{Page: 1, PerPage: 10})
				if distinctErr != nil {
					t.Fatalf("distinct implicit-alias Page() = %v", distinctErr)
				}
				if distinctPage.Total != 1 || len(distinctPage.Records) != 1 ||
					distinctPage.Records[0].Name != "mixed" {
					t.Fatalf("distinct implicit-alias Page() = %+v, want one lower-cased name", distinctPage)
				}
			})
		})
	}

	const rawBindSecret = "credo-raw-bind-secret"
	var ignored int
	rawErr := db.QueryRow(ctx, &ignored, `
		SELECT COUNT(*)
		FROM (
			SELECT ? AS duplicate_output, ? AS duplicate_output
		) AS raw_duplicate_source
	`, rawBindSecret, "other")
	assertRealDBMySQL1060(t, rawErr, false, rawBindSecret)
}

// testRealDBCountConnection pins that Count and Page count on the query's own
// connection: inside a transaction an injected count sees the transaction's
// uncommitted row, a count with an explicit pool connection does not, and a
// connection set inside Apply is overridden by the injection. It shares the
// items table with the other contract subtests, so it touches only rows whose
// names carry its own prefix and deletes them when it ends.
func testRealDBCountConnection(t *testing.T, ctx context.Context, db *sqldb.DB) {
	t.Helper()
	const prefix = "count-conn-"
	deleteOwnRows := func(ctx context.Context) error {
		_, err := db.Delete((*realDBItem)(nil)).Where("name LIKE ?", prefix+"%").Exec(ctx)
		return err
	}
	if deleteErr := deleteOwnRows(ctx); deleteErr != nil {
		t.Fatalf("clear count-connection rows: %v", deleteErr)
	}
	t.Cleanup(func() {
		if deleteErr := deleteOwnRows(context.WithoutCancel(ctx)); deleteErr != nil {
			t.Errorf("delete count-connection rows: %v", deleteErr)
		}
	})
	own := func(q *sqldb.SelectQuery) *sqldb.SelectQuery { return q.Where("name LIKE ?", prefix+"%") }
	if _, insertErr := db.Insert(&realDBItem{ID: 30, Name: prefix + "committed", RequiredValue: "present"}).
		Exec(ctx); insertErr != nil {
		t.Fatalf("seed count-connection fixture: %v", insertErr)
	}
	rollback := errors.New("roll back")
	txErr := db.InTx(ctx, func(txCtx context.Context) error {
		if _, insertErr := db.Insert(&realDBItem{ID: 31, Name: prefix + "uncommitted", RequiredValue: "present"}).
			Exec(txCtx); insertErr != nil {
			return insertErr
		}
		injected, countErr := own(db.Select((*realDBItem)(nil))).Count(txCtx)
		if countErr != nil || injected != 2 {
			t.Errorf("injected Count = %d, %v; want 2 with the uncommitted row", injected, countErr)
		}
		page, pageErr := own(db.Select()).Page[realDBItem](txCtx, &pagination.PageRequest{Page: 1, PerPage: 10})
		if pageErr != nil || page.Total != 2 || len(page.Records) != 2 {
			t.Errorf("injected Page = %+v, %v; want 2 with the uncommitted row", page, pageErr)
		}
		explicit, countErr := own(db.Select((*realDBItem)(nil))).Conn(db.Client()).Count(txCtx)
		if countErr != nil || explicit != 1 {
			t.Errorf("explicit-Conn Count = %d, %v; want 1 from the pool", explicit, countErr)
		}
		explicitPage, pageErr := own(db.Select()).Conn(db.Client()).
			Page[realDBItem](txCtx, &pagination.PageRequest{Page: 1, PerPage: 10})
		if pageErr != nil || explicitPage.Total != 1 || len(explicitPage.Records) != 1 {
			t.Errorf("explicit-Conn Page = %+v, %v; want 1 from the pool", explicitPage, pageErr)
		}
		overridden, allErr := own(db.Select()).
			Apply(func(q *bun.SelectQuery) *bun.SelectQuery { return q.Conn(db.Client()) }).
			All[realDBItem](txCtx)
		if allErr != nil || len(overridden) != 2 {
			t.Errorf("Apply-Conn All = %d rows, %v; want 2 from the injected transaction", len(overridden), allErr)
		}
		return rollback
	})
	if !errors.Is(txErr, rollback) {
		t.Fatalf("InTx = %v, want the rollback sentinel", txErr)
	}
}

func withRealDBMySQLMode(
	t *testing.T,
	ctx context.Context,
	db *sqldb.DB,
	statement string,
	run func(*sql.Conn),
) {
	t.Helper()
	conn, connErr := db.Client().DB.Conn(ctx)
	if connErr != nil {
		t.Fatalf("lease explicit MySQL connection: %v", connErr)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		if _, resetErr := conn.ExecContext(cleanupCtx, "SET SESSION sql_mode = DEFAULT"); resetErr != nil {
			t.Errorf("reset MySQL sql_mode: %v", resetErr)
		}
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close explicit MySQL connection: %v", closeErr)
		}
	}()

	if _, modeErr := conn.ExecContext(ctx, statement); modeErr != nil {
		t.Fatalf("configure MySQL session with %q: %v", statement, modeErr)
	}
	run(conn)
}

func assertRealDBMySQL1060(t *testing.T, got error, wantUnsupported bool, forbidden string) {
	t.Helper()
	if got == nil {
		t.Fatal("MySQL duplicate-output query succeeded, want ER_DUP_FIELDNAME")
	}
	isUnsupported := errors.Is(got, sqldb.ErrUnsupportedCountQuery)
	if isUnsupported != wantUnsupported {
		t.Fatalf(
			"errors.Is(error, ErrUnsupportedCountQuery) = %v, want %v: %v",
			isUnsupported,
			wantUnsupported,
			got,
		)
	}
	mysqlErr, ok := errors.AsType[*mysql.MySQLError](got)
	if !ok {
		t.Fatalf("MySQL duplicate-output cause has type %T, want *mysql.MySQLError", got)
	}
	if mysqlErr.Number != 1060 {
		t.Fatalf("mysql.MySQLError.Number = %d, want 1060", mysqlErr.Number)
	}
	if state := string(mysqlErr.SQLState[:]); state != "42S21" {
		t.Fatalf("mysql.MySQLError.SQLState = %q, want 42S21", state)
	}
	if forbidden != "" && strings.Contains(got.Error(), forbidden) {
		t.Fatalf("MySQL duplicate-output error exposed bound value %q: %v", forbidden, got)
	}
}

func testRealDBTransactions(t *testing.T, ctx context.Context, db *sqldb.DB) {
	t.Helper()
	commitErr := db.InTx(ctx, func(txCtx context.Context) error {
		_, insertErr := db.Insert(&realDBItem{
			ID:            10,
			Name:          "committed",
			RequiredValue: "present",
		}).Exec(txCtx)
		return insertErr
	})
	if commitErr != nil {
		t.Fatalf("committing InTx() = %v", commitErr)
	}
	var committed realDBItem
	if scanErr := db.Select(&committed).Where("id = ?", 10).Scan(ctx); scanErr != nil {
		t.Fatalf("select committed row: %v", scanErr)
	}

	callbackErr := errors.New("real database rollback callback")
	rollbackErr := db.InTx(ctx, func(txCtx context.Context) error {
		if _, insertErr := db.Insert(&realDBItem{
			ID:            11,
			Name:          "rolled-back",
			RequiredValue: "present",
		}).Exec(txCtx); insertErr != nil {
			return insertErr
		}
		return callbackErr
	})
	if rollbackErr != callbackErr { //nolint:errorlint // Callback identity is the transaction contract.
		t.Fatalf("rolling back InTx() = %v, want exact callback error", rollbackErr)
	}
	var rolledBack realDBItem
	if scanErr := db.Select(&rolledBack).Where("id = ?", 11).Scan(ctx); !errors.Is(scanErr, store.ErrNotFound) {
		t.Fatalf("select rolled-back row = %v, want store.ErrNotFound", scanErr)
	}
}

// testRealDBTestDatabase: on a test database a query outside a transaction
// waits for the open one and sees only what it committed.
func testRealDBTestDatabase(t *testing.T, ctx context.Context, shared *sqldb.DB) {
	t.Helper()
	db := sqldbtest.Begin(t, shared)
	count := func(ctx context.Context) (int, error) {
		return db.Select((*realDBItem)(nil)).Where("id IN (?, ?)", 20, 21).Count(ctx)
	}
	for _, step := range []struct {
		id   int64
		err  error
		want int
	}{{20, errors.New("roll back"), 0}, {21, nil, 1}} {
		type result struct {
			rows int
			err  error
		}
		got := make(chan result, 1)
		err := db.InTx(ctx, func(txCtx context.Context) error {
			item := &realDBItem{ID: step.id, Name: fmt.Sprintf("test-database-%d", step.id), RequiredValue: "present"}
			if _, insertErr := db.Insert(item).Exec(txCtx); insertErr != nil {
				return insertErr
			}
			go func() {
				rows, countErr := count(ctx)
				got <- result{rows, countErr}
			}()
			select {
			case r := <-got:
				t.Errorf("the query ran beside the open transaction: %d rows, %v", r.rows, r.err)
				got <- r
			case <-time.After(100 * time.Millisecond):
			}
			return step.err
		})
		if !errors.Is(err, step.err) {
			t.Fatalf("InTx() = %v, want %v", err, step.err)
		}
		if r := <-got; r.err != nil || r.rows != step.want {
			t.Errorf("after the transaction: %d rows, %v; want %d", r.rows, r.err, step.want)
		}
	}
}

func testRealDBMigrations(t *testing.T, ctx context.Context, db *sqldb.DB) {
	t.Helper()
	firstAttemptErr := errors.New("fail first real database migration attempt")
	attempts := 0
	migrationCtx, cancelMigration := context.WithCancel(ctx)
	defer cancelMigration()
	migrations := newGoMigrations("001_realdb_contract", func(ctx context.Context, bunDB *bun.DB) error {
		attempts++
		locks, lockCountErr := countRealDBRows(ctx, bunDB, realDBMigrationLocksTable)
		if lockCountErr != nil {
			return fmt.Errorf("count held migration lock: %w", lockCountErr)
		}
		if locks != 1 {
			return fmt.Errorf("migration lock rows = %d, want 1", locks)
		}
		if attempts == 1 {
			cancelMigration()
			return firstAttemptErr
		}
		_, createErr := bunDB.NewRaw(`
			CREATE TABLE credo_realdb_notes (
				id BIGINT PRIMARY KEY,
				title VARCHAR(191) NOT NULL
			)
		`).Exec(ctx)
		return createErr
	})
	db.RegisterMigrations(
		migrations,
		migrate.WithTableName(realDBMigrationsTable),
		migrate.WithLocksTableName(realDBMigrationLocksTable),
	)

	firstErr := db.Migrate(migrationCtx)
	if !errors.Is(firstErr, firstAttemptErr) {
		t.Fatalf("first Migrate() = %v, want first-attempt error", firstErr)
	}
	assertNoUnexpectedMigrationCleanupError(t, firstErr)
	if !errors.Is(migrationCtx.Err(), context.Canceled) {
		t.Fatalf("migration context error = %v, want context.Canceled", migrationCtx.Err())
	}
	if attempts != 1 {
		t.Fatalf("migration attempts after failure = %d, want 1", attempts)
	}
	assertRealDBLockRows(t, ctx, db, 0)

	if retryErr := db.Migrate(ctx); retryErr != nil {
		t.Fatalf("retry Migrate() = %v", retryErr)
	}
	if attempts != 2 {
		t.Fatalf("migration attempts after retry = %d, want 2", attempts)
	}
	assertRealDBLockRows(t, ctx, db, 0)
	if _, insertErr := db.Exec(ctx, `
		INSERT INTO credo_realdb_notes (id, title) VALUES (1, 'migrated')
	`); insertErr != nil {
		t.Fatalf("insert into migrated table: %v", insertErr)
	}

	if noopErr := db.Migrate(ctx); noopErr != nil {
		t.Fatalf("no-op Migrate() = %v", noopErr)
	}
	if attempts != 2 {
		t.Fatalf("migration attempts after no-op = %d, want 2", attempts)
	}
	assertRealDBLockRows(t, ctx, db, 0)
}

// testRealDBTxSQLMigrationCommitError proves on PostgreSQL that the COMMIT
// error of a .tx.up.sql migration reaches Migrate and leaves the migration
// unapplied: a DEFERRABLE INITIALLY DEFERRED foreign key lets the INSERT
// succeed and fails the COMMIT. MySQL checks foreign keys per statement, so
// its COMMIT cannot fail this way and the subtest is skipped there.
func testRealDBTxSQLMigrationCommitError(t *testing.T, ctx context.Context, cfg *sqldb.Config) {
	t.Helper()
	if cfg.Driver != "pgx" {
		t.Skipf("driver %q has no deferred constraints; the SQLite test covers the contract", cfg.Driver)
	}
	// A DB registers one migration set; the shared instance carries the lock
	// contract's set, so this subtest opens its own.
	db, openErr := sqldb.Open(cfg)
	if openErr != nil {
		t.Fatalf("Open() = %v", openErr)
	}
	t.Cleanup(func() {
		if shutdownErr := db.Shutdown(context.WithoutCancel(t.Context())); shutdownErr != nil {
			t.Errorf("Shutdown() = %v", shutdownErr)
		}
	})

	assertTxSQLCommitErrorReachesCaller(t, ctx, db, txSQLMigrationFS(
		`CREATE TABLE txsql_parents (id BIGINT PRIMARY KEY);`,
		`CREATE TABLE txsql_children (
	id BIGINT PRIMARY KEY,
	parent_id BIGINT NOT NULL REFERENCES txsql_parents(id) DEFERRABLE INITIALLY DEFERRED
);`,
	), "violates foreign key constraint",
		migrate.WithTableName(realDBTxSQLMigrationsTable),
		migrate.WithLocksTableName(realDBTxSQLMigrationLocksTable),
	)
}

// testRealDBNULString pins what each database does with a string argument
// that carries a NUL byte. PostgreSQL shares the SQLite contract: Bun's base
// dialect refuses to render the value and the statement fails. MySQL is a
// canary for an upstream defect, not a contract: mysqldialect still strips
// the byte (uptrace/bun#1443), so the stored value differs from the one the
// application validated.
func testRealDBNULString(t *testing.T, ctx context.Context, db *sqldb.DB, driver string) {
	t.Helper()
	const id = 900
	item := &realDBItem{ID: id, Name: nulStringValue, RequiredValue: "present"}
	countRows := func() (int, error) {
		var n int
		err := db.Client().NewSelect().Table(realDBItemsTable).ColumnExpr("COUNT(*)").Where("id = ?", id).Scan(ctx, &n)
		return n, err
	}

	if driver != "mysql" {
		assertNULStringFailsClosed(t, func() error {
			_, err := db.Insert(item).Exec(ctx)
			return err
		}, countRows)
		return
	}

	if _, insertErr := db.Insert(item).Exec(ctx); insertErr != nil {
		t.Fatalf("MySQL insert with a NUL byte = %v; mysqldialect used to strip the byte and succeed "+
			"(uptrace/bun#1443). This canary pins an upstream defect, not a Credo contract: update the "+
			"NUL paragraph of docs/guides/data-access.md (\"NUL bytes in strings\") and the CHANGELOG, "+
			"then make this subtest assert the new behavior", insertErr)
	}
	var stored string
	if scanErr := db.Client().NewSelect().Table(realDBItemsTable).Column("name").Where("id = ?", id).Scan(ctx, &stored); scanErr != nil {
		t.Fatalf("read back the MySQL row: %v", scanErr)
	}
	if stored != "nulx" {
		t.Fatalf("MySQL stored %q for %q; mysqldialect used to strip the NUL byte (uptrace/bun#1443). "+
			"This canary pins an upstream defect, not a Credo contract: update the NUL paragraph of "+
			"docs/guides/data-access.md (\"NUL bytes in strings\") and the CHANGELOG, then make this "+
			"subtest assert the new behavior", stored, nulStringValue)
	}
}

// testRealDBPgxMapScan pins that a row with jsonb, bytea and numeric
// columns — the types pgx hands to database/sql as []byte — scans into
// map[string]any and []map[string]any. With Go 1.27, pgx v5.11.0 implements
// driver.RowsColumnScanner, and Bun v1.2.18 deadlocked inside Scan on such a
// column (uptrace/bun#1434, fixed in v1.3.0). A regression would hang the
// job, so each scan runs under its own deadline and fails instead.
func testRealDBPgxMapScan(t *testing.T, ctx context.Context, db *sqldb.DB, driver string) {
	t.Helper()
	if driver != "pgx" {
		t.Skipf("driver %q is not pgx", driver)
	}
	const query = `SELECT '{"k": 1}'::jsonb AS j, '\x01ff'::bytea AS b, 12.5::numeric AS n`

	scanBounded := func(name string, scan func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- scan() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not return within 10s: scanning a []byte-valued column into a map deadlocked (uptrace/bun#1434)", name)
		}
	}

	var single map[string]any
	scanBounded("map[string]any", func() error { return db.Query(ctx, &single, query) })
	for _, column := range []string{"j", "b", "n"} {
		if _, ok := single[column]; !ok {
			t.Fatalf("map[string]any = %v, want column %q", single, column)
		}
	}

	var rows []map[string]any
	scanBounded("[]map[string]any", func() error { return db.Query(ctx, &rows, query) })
	if len(rows) != 1 || len(rows[0]) != 3 {
		t.Fatalf("[]map[string]any = %v, want one row with three columns", rows)
	}
}

func assertRealDBLockRows(t *testing.T, ctx context.Context, db *sqldb.DB, want int) {
	t.Helper()
	got, countErr := countRealDBRows(ctx, db.Client(), realDBMigrationLocksTable)
	if countErr != nil {
		t.Fatalf("count migration lock rows: %v", countErr)
	}
	if got != want {
		t.Fatalf("migration lock rows = %d, want %d", got, want)
	}
}

func countRealDBRows(ctx context.Context, bunDB *bun.DB, table string) (int, error) {
	var count int
	if scanErr := bunDB.NewSelect().Table(table).ColumnExpr("COUNT(*)").Scan(ctx, &count); scanErr != nil {
		return 0, scanErr
	}
	return count, nil
}
