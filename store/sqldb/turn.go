package sqldb

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// turnWaitLimit is how long work on a test database waits for its turn before
// it fails with an error that names who holds the connection. The wait itself
// has to fail: a test that hangs until its timeout prints nothing it wrote
// through testing.TB unless it runs with -v.
var turnWaitLimit = 10 * time.Second

// turnLock serializes the work of a test database on its one connection. It is
// a channel that holds one, so a waiter ends when its context ends.
type turnLock struct {
	slot chan struct{}

	mu     sync.Mutex
	holder string // the call that holds the turn, for a waiter's error
}

func newTurnLock() *turnLock {
	return &turnLock{slot: make(chan struct{}, 1)}
}

// turnKey is the context key of a database's turn.
type turnKey struct{ db *DB }

// turnLease is what a context carries while its work holds the turn. It ends
// with the turn, so a goroutine that outlives the work takes a turn of its own.
type turnLease struct{ ended atomic.Bool }

func noRelease() {}

// takeTurn waits for the turn of a test database. It returns the context the
// work runs with and the function that gives the turn back; its error is
// mapped. A database of its own has no turn, and work that already runs inside
// a transaction of db, or with the context of a turn that has not ended (a
// model hook that queries with the context Bun gave it), does not wait.
func (db *DB) takeTurn(ctx context.Context, what string) (context.Context, func(), error) {
	if db.pinned == nil {
		return ctx, noRelease, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := db.txScope.GetTx(ctx); ok {
		return ctx, noRelease, nil
	}
	if lease, _ := ctx.Value(turnKey{db}).(*turnLease); lease != nil && !lease.ended.Load() {
		return ctx, noRelease, nil
	}

	call := what + " at " + callSite()
	if err := db.turn.acquire(ctx, call); err != nil {
		return ctx, noRelease, db.mapError(ctx, err)
	}
	lease := new(turnLease)
	return context.WithValue(ctx, turnKey{db}, lease), func() {
		lease.ended.Store(true)
		<-db.turn.slot
	}, nil
}

// acquire takes the turn for call, waiting for it until ctx ends or
// turnWaitLimit has passed.
func (l *turnLock) acquire(ctx context.Context, call string) error {
	select {
	case l.slot <- struct{}{}:
	default:
		timer := time.NewTimer(turnWaitLimit)
		defer timer.Stop()
		select {
		case l.slot <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			l.mu.Lock()
			holder := l.holder
			l.mu.Unlock()
			return fmt.Errorf("sqldb: %s waited %s for the test database's one connection, held by %s; "+
				"inside InTx, use the context InTx gave its callback", call, turnWaitLimit, holder)
		}
	}
	l.mu.Lock()
	l.holder = call
	l.mu.Unlock()
	return nil
}

// callSite is the file and line of the first caller outside this package and
// Bun; a test file of this package counts as outside it.
func callSite() string {
	var pcs [32]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs[:])])
	for {
		frame, more := frames.Next()
		inside := strings.HasPrefix(frame.Function, "github.com/credo-go/credo/store/sqldb.") ||
			strings.HasPrefix(frame.Function, "github.com/uptrace/bun")
		if !inside || strings.HasSuffix(frame.File, "_test.go") {
			return fmt.Sprintf("%s:%d", frame.File, frame.Line)
		}
		if !more {
			return "an unknown call"
		}
	}
}
