package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/uptrace/bun"

	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/store/sqldb/internal/testtx"
)

func init() {
	testtx.Begin = func(db any) (any, func() error, error) {
		return beginPinned(db.(*DB))
	}
}

// beginPinned begins a transaction on db's pool and returns a DB whose work
// runs inside it, and the function that rolls it back. The transaction's
// context never ends: database/sql rolls a transaction back when its context
// ends, and the test's own context ends before its cleanup runs.
func beginPinned(db *DB) (*DB, func() error, error) {
	if db.pinned != nil {
		return nil, nil, errors.New("sqldb: the database is already a test database; begin from the database it was begun from")
	}
	tx, err := db.db.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, nil, db.mapError(context.Background(), fmt.Errorf("sqldb: begin the test transaction: %w", err))
	}
	pinned := &DB{
		db:               db.db,
		family:           db.family,
		txScope:          store.NewTxScope[bun.IDB](),
		txCleanupTimeout: db.txCleanupTimeout,
		pingTimeout:      db.pingTimeout,
		logger:           db.logger,
		optionalStart:    db.optionalStart,
		migrations:       db.migrations,
		migratorOpts:     db.migratorOpts,
		pinned:           tx,
		pinnedTx:         new(sync.Mutex),
	}
	rollback := func() error {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return fmt.Errorf("sqldb: roll back the test transaction: %w", err)
		}
		return nil
	}
	return pinned, rollback, nil
}
