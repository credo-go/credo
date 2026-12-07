package sqldb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
)

// errAfterCommitEnded is returned by AfterCommit for a context whose
// transaction has ended.
var errAfterCommitEnded = errors.New("sqldb: AfterCommit: the transaction in the context has ended; " +
	"register the work inside the InTx callback, with the callback's context")

// AfterCommit runs fn once the transaction in ctx has committed. Inside a
// transaction of this DB it registers fn and returns nil: the outermost
// [DB.InTx], [DB.InTxWith] or [DB.InTxRetry] call runs the registered work
// after its commit, in registration order, with the context it was given. A
// rollback drops the work registered inside the rolled-back transaction or
// savepoint, so work registered in a savepoint that failed does not run even
// when the transaction commits. Without a transaction fn runs at once and its
// error is returned.
//
// Work that runs after the commit cannot change the transaction's result: an
// error or a panic is logged at Error (module=sqldb) and the next work still
// runs, and InTx returns nil, since the transaction committed and running it
// again would repeat it. Each run of [DB.InTxRetry] registers its own work, so
// a run that failed runs none.
//
// The work is held in memory and is lost if the process exits between the
// commit and its run. Work that must not be lost — a message another service
// depends on — is recorded in the transaction itself (an outbox) and
// delivered from there.
//
// A context kept past its transaction's end returns an error rather than
// registering work that would never run. A nil fn returns an error.
func (db *DB) AfterCommit(ctx context.Context, fn func(ctx context.Context) error) error {
	if db == nil {
		return fmt.Errorf("sqldb: db must not be nil")
	}
	if fn == nil {
		return fmt.Errorf("sqldb: AfterCommit: the function must not be nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state := transactionStateFromContext(ctx, db)
	if state == nil {
		return fn(ctx)
	}
	if state.ended.Load() {
		return errAfterCommitEnded
	}
	state.addHook(fn)
	return nil
}

// runAfterCommit runs the work registered with a committed transaction, in
// order, logging each failure.
func (db *DB) runAfterCommit(ctx context.Context, hooks []func(context.Context) error) {
	for i, hook := range hooks {
		db.runAfterCommitHook(ctx, i, hook)
	}
}

const afterCommitRemedy = "the transaction committed and the work is not run again; " +
	"make the work retry on its own, or record it in the transaction (an outbox) and deliver it from there"

func (db *DB) runAfterCommitHook(ctx context.Context, index int, hook func(context.Context) error) {
	defer func() {
		if r := recover(); r != nil {
			db.hookLogger().LogAttrs(ctx, slog.LevelError, "sqldb: work run after the commit panicked",
				slog.Int("index", index),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
				slog.String("remedy", afterCommitRemedy))
		}
	}()
	if err := hook(ctx); err != nil {
		db.hookLogger().LogAttrs(ctx, slog.LevelError, "sqldb: work run after the commit failed",
			slog.Int("index", index),
			slog.Any("error", err),
			slog.String("remedy", afterCommitRemedy))
	}
}

// hookLogger is the logger of work run after a commit: the logger Start
// settled on (WithLogger's, else the App's), else WithLogger's or the
// framework default for a DB never started.
func (db *DB) hookLogger() *slog.Logger {
	if logger := db.runLogger.Load(); logger != nil {
		return logger
	}
	return db.startLogger(context.Background())
}
