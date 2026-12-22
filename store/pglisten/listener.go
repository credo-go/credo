package pglisten

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/internal/appcall"
)

const (
	// DefaultHandlerTimeout is the time limit of a handler whose
	// Config.HandlerTimeout is zero.
	DefaultHandlerTimeout = 30 * time.Second

	// PanicHandler is the phase of a *credo.PanicError whose handler
	// panicked.
	PanicHandler credo.PanicPhase = "notification handler"
	// PanicOnListening is the phase of a *credo.PanicError whose
	// [Listener.OnListening] callback panicked.
	PanicOnListening credo.PanicPhase = "listening callback"

	// connectTimeout bounds a connection with its LISTEN commands, and the
	// answer to a ping.
	connectTimeout = 10 * time.Second
	// pingInterval is how long the connection may be silent before the
	// listener asks the server whether it is there. A connection whose other
	// end is gone without a word looks like one that has nothing to say.
	pingInterval = 30 * time.Second
	// closeTimeout bounds the goodbye to a server.
	closeTimeout = 2 * time.Second
	// maxChannelBytes is the longest name PostgreSQL keeps whole.
	maxChannelBytes = 63
)

// Config configures a [Listener]. A zero field selects its default.
type Config struct {
	// OptionalStart lets the App start when the first connection fails. The
	// failure is logged, and the listener goes on trying.
	OptionalStart bool

	// UnreadyWhenDisconnected makes the listener report itself not ready while
	// it is not listening. By default a lost connection does not take the
	// replica out of service: an interval and a time to live cover what it
	// misses, and a database that restarts would take every replica out at
	// once.
	UnreadyWhenDisconnected bool

	// HandlerTimeout is the time limit of one handler call and of one
	// OnListening callback. Zero selects [DefaultHandlerTimeout]. It reaches
	// the code through its context: a handler that ignores its context holds
	// the notifications behind it.
	HandlerTimeout time.Duration

	// Logger receives the listener's records. Nil selects the logger of the
	// App that starts it. Every record carries module=pglisten.
	Logger *slog.Logger
}

// Handler receives the payload of one notification. Its error is logged; the
// notification is not delivered again.
type Handler func(ctx context.Context, payload string) error

// Listener holds one connection to PostgreSQL that listens on the channels
// its handlers are registered for, and opens it again when it is lost.
//
// It is a component of the ingress tier: the App starts it after the lookups
// and stores its handlers use, and stops it before them. The connection is its
// own and counts beside the pool of the application's database.
//
// Handlers run one at a time, in the order the notifications arrive, so a slow
// one delays those behind it; hand long work to a worker.
//
// The connection has to be a session: through PgBouncer in transaction mode a
// LISTEN ends up on a connection the listener does not hold. Give it the
// address of the server.
type Listener struct {
	conn   *pgx.ConnConfig
	config Config

	listening atomic.Bool
	done      chan struct{} // closed when the loop has ended

	mu          sync.Mutex
	state       state
	handlers    map[string]Handler
	onListening []func(ctx context.Context) error
	logger      *slog.Logger
	cancel      context.CancelFunc
	lastErr     error
}

type state uint8

const (
	stateNew state = iota
	stateRunning
	stateStopped
)

// New returns a listener for the server dsn names, in the URL or the
// key=value form PostgreSQL's own tools read. It connects when the App starts
// it. The error is a dsn that does not parse; more than one config or a
// negative HandlerTimeout panics.
func New(dsn string, cfg ...Config) (*Listener, error) {
	if len(cfg) > 1 {
		panic("pglisten: New: more than one Config")
	}
	l := &Listener{handlers: make(map[string]Handler), done: make(chan struct{})}
	if len(cfg) == 1 {
		l.config = cfg[0]
	}
	switch {
	case l.config.HandlerTimeout < 0:
		panic(fmt.Sprintf("pglisten: New: Config.HandlerTimeout is %s, want zero or a positive duration", l.config.HandlerTimeout))
	case l.config.HandlerTimeout == 0:
		l.config.HandlerTimeout = DefaultHandlerTimeout
	}
	conn, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pglisten: %w", err)
	}
	l.conn = conn
	return l, nil
}

// IngressTier declares the tier the App starts and stops the listener in.
func (l *Listener) IngressTier() {}

// Handle registers the handler of a channel. The name is taken as it is,
// upper-case letters included, as pg_notify takes it; the NOTIFY command folds
// a name that is not quoted to lower case.
//
// Handle panics for a nil handler, a name that is empty, longer than 63 bytes
// or holds a NUL, a channel that has a handler, and a listener that has
// started.
func (l *Listener) Handle(channel string, h Handler) {
	switch {
	case h == nil:
		panic(fmt.Sprintf("pglisten: Listener.Handle(%q): nil handler", channel))
	case channel == "" || len(channel) > maxChannelBytes || strings.ContainsRune(channel, 0):
		panic(fmt.Sprintf("pglisten: Listener.Handle(%q): a channel's name has 1 to %d bytes and no NUL", channel, maxChannelBytes))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mustBeNew("Handle")
	if l.handlers[channel] != nil {
		panic(fmt.Sprintf("pglisten: Listener.Handle(%q): the channel has a handler", channel))
	}
	l.handlers[channel] = h
}

// OnListening registers fn to run each time the listener has begun to listen:
// after the first connection and after each one that replaces a lost one. What
// was sent before is lost, so fn does what every handler would do at its
// worst: it invalidates each lookup and clears the store in memory. It runs
// before the notifications that arrive meanwhile are handled. Its error is
// logged. OnListening panics for a nil fn and for a listener that has started.
func (l *Listener) OnListening(fn func(ctx context.Context) error) {
	if fn == nil {
		panic("pglisten: Listener.OnListening: nil callback")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mustBeNew("OnListening")
	l.onListening = append(l.onListening, fn)
}

func (l *Listener) mustBeNew(call string) {
	if l.state != stateNew {
		panic(fmt.Sprintf("pglisten: Listener.%s: called after the listener was started or shut down; register before the App starts", call))
	}
}

// Start connects and listens on every channel, and returns when it listens.
// The App calls it. A connection that fails fails the start, unless
// Config.OptionalStart is set. A listener without a handler does not start.
func (l *Listener) Start(ctx context.Context) error {
	l.mu.Lock()
	if l.state != stateNew {
		l.mu.Unlock()
		return errors.New("pglisten: Listener.Start: the listener was started or shut down before; a listener starts once")
	}
	if len(l.handlers) == 0 {
		l.mu.Unlock()
		return errors.New("pglisten: Listener.Start: no channel to listen on; register one with Handle")
	}
	l.logger = l.config.Logger
	if l.logger == nil {
		l.logger = credo.Logger(ctx)
	}
	l.logger = l.logger.With("module", "pglisten")
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l.cancel = cancel
	l.state = stateRunning
	l.mu.Unlock()

	// Shutdown during the start ends the attempt too.
	connecting, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(run, stop)()
	conn, err := l.connect(connecting)
	if err != nil {
		if !l.config.OptionalStart || connecting.Err() != nil {
			cancel()
			l.end()
			return err
		}
		l.lost(run, "pglisten: the first connection failed; starting without it, and trying again", err)
	}
	go l.loop(run, conn)
	return nil
}

// Ready returns nil unless Config.UnreadyWhenDisconnected is set and the
// listener is not listening.
func (l *Listener) Ready(context.Context) error {
	if !l.config.UnreadyWhenDisconnected || l.listening.Load() {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastErr != nil {
		return fmt.Errorf("pglisten: not listening: %w", l.lastErr)
	}
	return errors.New("pglisten: not listening")
}

// Shutdown stops listening, cancels the handler that runs, waits until it has
// returned, or until ctx ends, and closes the connection.
func (l *Listener) Shutdown(ctx context.Context) error {
	l.mu.Lock()
	if l.state == stateNew {
		l.state = stateStopped
	}
	cancel := l.cancel
	l.mu.Unlock()
	if cancel == nil {
		return nil // never started
	}
	cancel()
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("pglisten: Listener.Shutdown: a handler that runs has not returned: %w", ctx.Err())
	}
}

func (l *Listener) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state = stateStopped
	close(l.done)
}

// connect opens a connection and listens on every channel.
func (l *Listener) connect(ctx context.Context) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, l.conn.Copy())
	if err != nil {
		return nil, fmt.Errorf("pglisten: connect: %w", err)
	}
	for _, channel := range slices.Sorted(maps.Keys(l.handlers)) { // final since Start
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
			closeConn(conn)
			return nil, fmt.Errorf("pglisten: listen on %q: %w", channel, err)
		}
	}
	return conn, nil
}

func closeConn(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	_ = conn.Close(ctx) // the connection is given up either way
}

// loop listens on conn, or on a new connection when it is nil, until ctx ends.
func (l *Listener) loop(ctx context.Context, conn *pgx.Conn) {
	defer l.end()
	var ceiling time.Duration // of the wait before the next connection
	down := conn == nil       // logged as lost, so its return is logged too
	for {
		if conn == nil {
			var wait time.Duration
			wait, ceiling = nextWait(ceiling)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			var err error
			if conn, err = l.connect(ctx); err != nil {
				l.setErr(err)
				continue
			}
		}
		if down {
			l.logger.InfoContext(ctx, "pglisten: listening again")
		}
		began := time.Now()
		l.listening.Store(true)
		err := l.receive(ctx, conn)
		l.listening.Store(false)
		closeConn(conn)
		conn = nil
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) >= credo.DefaultMaxRestartDelay {
			ceiling = 0 // else a server that drops each connection is asked ever less often
		}
		down = true
		l.lost(ctx, "pglisten: the connection was lost; notifications are missed until it is back", err)
	}
}

// nextWait is the restart wait of a continuous worker: uniform in
// [max(shortest, ceiling/2), ceiling], with a ceiling that doubles.
func nextWait(ceiling time.Duration) (wait, next time.Duration) {
	next = min(max(ceiling*2, credo.DefaultMinRestartDelay), credo.DefaultMaxRestartDelay)
	low := max(next/2, credo.DefaultMinRestartDelay)
	return low + rand.N(next-low+1), next
}

// receive runs the callbacks and then handles notifications until the
// connection fails or ctx ends.
func (l *Listener) receive(ctx context.Context, conn *pgx.Conn) error {
	for _, fn := range l.onListening { // final since Start
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := l.call(ctx, PanicOnListening, fn); err != nil && ctx.Err() == nil {
			l.logFailure(ctx, "pglisten: a listening callback failed", err)
		}
	}
	for ctx.Err() == nil { // a notification may be waiting when ctx has ended
		wait, cancel := context.WithTimeout(ctx, pingInterval)
		n, err := conn.WaitForNotification(wait)
		silent := wait.Err() != nil
		cancel()
		switch {
		case err == nil:
			l.handle(ctx, n)
		case !silent:
			return err
		default:
			if err := ping(ctx, conn); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func ping(ctx context.Context, conn *pgx.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := conn.Ping(ctx); err != nil {
		return fmt.Errorf("the server does not answer: %w", err)
	}
	return nil
}

func (l *Listener) handle(ctx context.Context, n *pgconn.Notification) {
	h := l.handlers[n.Channel]
	if h == nil {
		return
	}
	err := l.call(ctx, PanicHandler, func(ctx context.Context) error { return h(ctx, n.Payload) })
	if err != nil && ctx.Err() == nil {
		l.logFailure(ctx, "pglisten: a notification's handler failed", err, slog.String("channel", n.Channel))
	}
}

func (l *Listener) call(ctx context.Context, phase credo.PanicPhase, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, l.config.HandlerTimeout)
	defer cancel()
	return appcall.Run(reflect.TypeOf(l), phase, func() error { return fn(ctx) })
}

func (l *Listener) setErr(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastErr = err
}

// lost records and logs that the listener does not listen. The attempts that
// fail after it are not logged.
func (l *Listener) lost(ctx context.Context, msg string, err error) {
	l.setErr(err)
	l.logFailure(ctx, msg, err)
}

func (l *Listener) logFailure(ctx context.Context, msg string, err error, attrs ...slog.Attr) {
	attrs = append(attrs, slog.Any("error", err))
	if p, ok := errors.AsType[*credo.PanicError](err); ok {
		attrs = append(attrs, slog.String("stack", p.Stack))
	}
	l.logger.LogAttrs(ctx, slog.LevelError, msg, attrs...)
}
