package pglisten

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/credo-go/credo"
)

// server is the PostgreSQL of these tests: it speaks the protocol over
// in-memory connections, so the tests run on synctest's clock. The test in
// real_test.go runs the listener against a real one.
type server struct {
	mu      sync.Mutex
	down    error // refuses connections with it
	refuse  string
	early   []string // payloads for channel c that come with the answer to LISTEN
	frozen  bool
	dials   int
	queries []string
	conns   []*serverConn
}

type serverConn struct {
	net.Conn
	mu      sync.Mutex
	backend *pgproto3.Backend
}

func (s *server) dial(context.Context, string, string) (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dials++
	if s.down != nil {
		return nil, s.down
	}
	client, own := net.Pipe()
	c := &serverConn{Conn: own, backend: pgproto3.NewBackend(own, own)}
	s.conns = append(s.conns, c)
	go s.serve(c)
	return client, nil
}

func (c *serverConn) send(msgs ...pgproto3.BackendMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range msgs {
		c.backend.Send(m)
	}
	_ = c.backend.Flush()
}

func (s *server) serve(c *serverConn) {
	defer func() { _ = c.Close() }()
	if _, err := c.backend.ReceiveStartupMessage(); err != nil {
		return
	}
	c.send(&pgproto3.AuthenticationOk{}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	for {
		msg, err := c.backend.Receive()
		if err != nil {
			return
		}
		q, ok := msg.(*pgproto3.Query)
		if !ok {
			return // Terminate
		}
		s.mu.Lock()
		s.queries = append(s.queries, q.String)
		early := s.early
		frozen, refused := s.frozen, s.refuse != "" && strings.Contains(q.String, s.refuse)
		s.mu.Unlock()
		switch {
		case frozen:
		case refused:
			c.send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42501", Message: "refused"}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		default:
			for _, payload := range early {
				c.send(&pgproto3.NotificationResponse{Channel: "c", Payload: payload})
			}
			c.send(&pgproto3.CommandComplete{CommandTag: []byte("LISTEN")}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		}
	}
}

func (s *server) set(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func (s *server) dialed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dials
}

func (s *server) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.queries)
}

func (s *server) last() *serverConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[len(s.conns)-1]
}

func (s *server) notify(channel, payload string) {
	s.last().send(&pgproto3.NotificationResponse{Channel: channel, Payload: payload})
}

// records is a logger's output.
type records struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *records) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

func (r *records) all(t *testing.T) (msgs []string, recs []map[string]any) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for line := range strings.Lines(r.buf.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec["module"] != "pglisten" {
			t.Errorf("a record without module=pglisten: %s", line)
		}
		msgs, recs = append(msgs, rec["level"].(string)+" "+rec["msg"].(string)), append(recs, rec)
	}
	return msgs, recs
}

const (
	msgLost  = "ERROR pglisten: the connection was lost; notifications are missed until it is back"
	msgFirst = "ERROR pglisten: the first connection failed; starting without it, and trying again"
	msgAgain = "INFO pglisten: listening again"
)

// fixture returns a listener of a new server. A test runs in a synctest
// bubble and shuts the listener down before it ends.
func fixture(t *testing.T, cfg Config) (*Listener, *server, *records) {
	t.Helper()
	logs := &records{}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	}
	l, err := New("postgres://credo:secret@127.0.0.1:5432/app?sslmode=disable", cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{}
	l.conn.DialFunc = s.dial
	return l, s, logs
}

func start(t *testing.T, l *Listener) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel() // the App's start context ends with the start
	if err := l.Start(ctx); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

func stop(t *testing.T, l *Listener) {
	t.Helper()
	if err := l.Shutdown(t.Context()); err != nil {
		t.Error(err)
	}
}

// seen is what the handlers and callbacks of a test record. They run on the
// listener's goroutines, and the test reads it while more may come.
type seen[T any] struct {
	mu   sync.Mutex
	list []T
}

func (s *seen[T]) add(v T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, v)
}

func (s *seen[T]) all() []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

func wantEqual[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func TestListener_HandlesInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, logs := fixture(t, Config{})
		var got seen[string]
		record := func(channel string) Handler {
			return func(_ context.Context, payload string) error {
				time.Sleep(time.Second) // the next one waits for this one
				got.add(channel + ":" + payload)
				return nil
			}
		}
		l.Handle("countries", record("countries"))
		l.Handle(`Odd "name"`, record("odd"))
		l.OnListening(func(context.Context) error { got.add("listening"); return nil })
		start(t, l)
		wantEqual(t, "queries", s.asked(), []string{`LISTEN "Odd ""name"""`, `LISTEN "countries"`})

		s.notify("countries", "1")
		s.notify(`Odd "name"`, "")
		s.notify("countries", "2")
		s.notify("another", "of no handler")
		time.Sleep(10 * time.Second)
		wantEqual(t, "handled", got.all(), []string{"listening", "countries:1", "odd:", "countries:2"})
		stop(t, l)
		if msgs, _ := logs.all(t); len(msgs) != 0 {
			t.Errorf("records: %v", msgs)
		}
	})
}

func TestListener_ComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, logs := fixture(t, Config{UnreadyWhenDisconnected: true})
		var got seen[string]
		l.Handle("c", func(_ context.Context, payload string) error { got.add(payload); return nil })
		l.OnListening(func(context.Context) error { got.add("listening"); return nil })
		if l.Ready(t.Context()) == nil {
			t.Error("ready before the start")
		}
		start(t, l)
		if err := l.Ready(t.Context()); err != nil {
			t.Errorf("not ready while it listens: %v", err)
		}
		s.notify("c", "1")
		synctest.Wait()

		s.set(func() { s.down = errors.New("connection refused") })
		_ = s.last().Close()
		synctest.Wait()
		if l.Ready(t.Context()) == nil {
			t.Error("ready while the connection is lost")
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if err := l.Ready(t.Context()); err == nil || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("Ready during the outage = %v, want the last attempt's error", err)
		}
		if msgs, _ := logs.all(t); !slices.Equal(msgs, []string{msgLost}) {
			t.Errorf("records during the outage: %v", msgs)
		}

		s.set(func() { s.down = nil })
		time.Sleep(credo.DefaultMaxRestartDelay)
		synctest.Wait()
		s.notify("c", "2")
		synctest.Wait()
		if err := l.Ready(t.Context()); err != nil {
			t.Errorf("not ready when it listens again: %v", err)
		}
		wantEqual(t, "handled", got.all(), []string{"listening", "1", "listening", "2"})
		msgs, _ := logs.all(t)
		wantEqual(t, "records", msgs, []string{msgLost, msgAgain})
		stop(t, l)
		if l.Ready(t.Context()) == nil {
			t.Error("ready after the shutdown")
		}
	})
}

func TestNextWait(t *testing.T) {
	var ceiling time.Duration
	for _, seconds := range []int{3, 6, 12, 24, 48, 60, 60} {
		want := time.Duration(seconds) * time.Second
		var wait time.Duration
		wait, ceiling = nextWait(ceiling)
		if ceiling != want || wait > want || wait < max(want/2, credo.DefaultMinRestartDelay) {
			t.Errorf("wait %s of ceiling %s, want a ceiling of %s", wait, ceiling, want)
		}
	}
}

// TestListener_WaitsLonger: a connection dropped as soon as it listens counts
// as a failed one, and a connection that lasted starts the waits anew.
func TestListener_WaitsLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, _ := fixture(t, Config{})
		var at seen[time.Time]
		l.Handle("c", func(context.Context, string) error { return nil })
		l.OnListening(func(context.Context) error {
			at.add(time.Now())
			if len(at.all()) != 5 {
				_ = s.last().Close() // dropped as soon as it listens
			}
			return nil
		})
		start(t, l)
		for len(at.all()) < 5 {
			time.Sleep(time.Second)
			synctest.Wait()
		}
		for i, least := range []float64{3, 3, 6, 12} {
			if wait := at.all()[i+1].Sub(at.all()[i]).Seconds(); wait < least || wait > 2*least {
				t.Errorf("wait %d = %vs, want %vs to %vs", i+1, wait, least, 2*least)
			}
		}
		time.Sleep(credo.DefaultMaxRestartDelay) // this one lasts
		synctest.Wait()
		lost := time.Now()
		_ = s.last().Close()
		for len(at.all()) < 6 {
			time.Sleep(time.Second)
			synctest.Wait()
		}
		if wait := at.all()[5].Sub(lost); wait > credo.DefaultMinRestartDelay {
			t.Errorf("wait after a connection that lasted = %s, want the shortest", wait)
		}
		stop(t, l)
	})
}

// TestListener_ServerGoneSilent: a connection whose other end answers nothing
// is given up, and one that is only quiet is kept.
func TestListener_ServerGoneSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, logs := fixture(t, Config{})
		var handled seen[string]
		l.Handle("c", func(_ context.Context, payload string) error { handled.add(payload); return nil })
		start(t, l)
		time.Sleep(time.Hour)
		synctest.Wait()
		if s.dialed() != 1 {
			t.Fatalf("a quiet hour took %d connections, want 1", s.dialed())
		}
		s.notify("c", "")
		synctest.Wait()
		if len(handled.all()) != 1 {
			t.Error("no notification after a quiet hour")
		}

		s.set(func() { s.frozen = true })
		time.Sleep(pingInterval + connectTimeout + time.Second)
		synctest.Wait()
		s.set(func() { s.frozen = false })
		_, recs := logs.all(t)
		if len(recs) != 1 || !strings.Contains(recs[0]["error"].(string), "the server does not answer") {
			t.Fatalf("records: %v", recs)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if s.dialed() < 2 || !l.listening.Load() {
			t.Error("the listener did not come back")
		}
		stop(t, l)
	})
}

func TestListener_Failures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, s, logs := fixture(t, Config{HandlerTimeout: time.Minute})
		var fine seen[string]
		l.Handle("c", func(ctx context.Context, payload string) error {
			switch payload {
			case "error":
				return errors.New("no such key")
			case "panic":
				panic("a bug")
			case "exit":
				runtime.Goexit()
			case "slow":
				<-ctx.Done()
				return ctx.Err()
			}
			fine.add(payload)
			return nil
		})
		l.OnListening(func(context.Context) error { panic("callback") })
		start(t, l)
		for _, payload := range []string{"error", "panic", "exit", "slow", "fine"} {
			s.notify("c", payload)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !slices.Equal(fine.all(), []string{"fine"}) {
			t.Error("the notification after the failures was not handled")
		}
		msgs, recs := logs.all(t)
		failed := "ERROR pglisten: a notification's handler failed"
		wantEqual(t, "records", msgs, []string{"ERROR pglisten: a listening callback failed", failed, failed, failed, failed})
		if len(recs) == 5 {
			for i, want := range []string{string(PanicOnListening), "no such key", string(PanicHandler), "runtime.Goexit", "deadline"} {
				if !strings.Contains(recs[i]["error"].(string), want) || (i > 0 && recs[i]["channel"] != "c") {
					t.Errorf("record %d = %v, want %q", i, recs[i], want)
				}
				if _, stack := recs[i]["stack"]; stack != (i == 0 || i == 2) {
					t.Errorf("record %d: stack %v", i, stack)
				}
			}
		}
		if s.dialed() != 1 {
			t.Error("a handler's failure took the connection")
		}
		stop(t, l)
	})
}

func TestListener_StartFails(t *testing.T) {
	for name, breakIt := range map[string]func(*server){
		"no connection": func(s *server) { s.down = errors.New("refused") },
		"no listen":     func(s *server) { s.refuse = "LISTEN" },
		"no answer":     func(s *server) { s.frozen = true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, s, _ := fixture(t, Config{})
				breakIt(s)
				l.Handle("c", func(context.Context, string) error { return nil })
				err := l.Start(t.Context())
				if err == nil || !strings.HasPrefix(err.Error(), "pglisten: ") || strings.Contains(err.Error(), "secret") {
					t.Errorf("Start = %v", err)
				}
				time.Sleep(time.Second) // pgx asks the server to cancel what it gave up
				dials := s.dialed()
				time.Sleep(time.Hour)
				if s.dialed() != dials {
					t.Error("the listener went on after a failed start")
				}
				if l.Start(t.Context()) == nil {
					t.Error("a listener that failed started again")
				}
				stop(t, l)
			})
			synctest.Test(t, func(t *testing.T) {
				l, s, logs := fixture(t, Config{OptionalStart: true})
				breakIt(s)
				l.Handle("c", func(context.Context, string) error { return nil })
				start(t, l)
				if err := l.Ready(t.Context()); err != nil {
					t.Errorf("Ready = %v, want nil: readiness is not asked for", err)
				}
				s.set(func() { s.down, s.refuse, s.frozen = nil, "", false })
				time.Sleep(time.Minute)
				synctest.Wait()
				msgs, _ := logs.all(t)
				wantEqual(t, "records", msgs, []string{msgFirst, msgAgain})
				stop(t, l)
			})
		})
	}
	t.Run("no channel", func(t *testing.T) {
		l, _, _ := fixture(t, Config{})
		if err := l.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "no channel") {
			t.Errorf("Start = %v", err)
		}
	})
	t.Run("the start is cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l, s, logs := fixture(t, Config{OptionalStart: true})
			s.frozen = true
			l.Handle("c", func(context.Context, string) error { return nil })
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if l.Start(ctx) == nil {
				t.Error("a cancelled start succeeded")
			}
			if msgs, _ := logs.all(t); len(msgs) != 0 {
				t.Errorf("records: %v", msgs)
			}
		})
	})
	t.Run("shut down during the start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l, s, _ := fixture(t, Config{})
			s.frozen = true
			l.Handle("c", func(context.Context, string) error { return nil })
			failed := make(chan error, 1)
			go func() { failed <- l.Start(t.Context()) }()
			synctest.Wait()
			began := time.Now()
			stop(t, l)
			if err := <-failed; err == nil || time.Since(began) > closeTimeout {
				t.Errorf("Start = %v after %s", err, time.Since(began))
			}
		})
	})
}

func TestListener_Shutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the handler that runs
		l, s, logs := fixture(t, Config{})
		s.early = []string{"1", "2"}
		var got seen[string]
		l.OnListening(func(context.Context) error { got.add("listening"); return nil })
		l.Handle("c", func(ctx context.Context, payload string) error {
			got.add(payload)
			<-ctx.Done()
			time.Sleep(time.Second)
			return ctx.Err()
		})
		start(t, l)
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if err := l.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Shutdown with a handler running = %v", err)
		}
		began := time.Now()
		stop(t, l)
		if waited := time.Since(began); waited < 900*time.Millisecond {
			t.Errorf("Shutdown waited %s for the handler", waited)
		}
		wantEqual(t, "handled", got.all(), []string{"listening", "1"})
		if msgs, _ := logs.all(t); len(msgs) != 0 {
			t.Errorf("records of a shutdown: %v", msgs)
		}
	})
	synctest.Test(t, func(t *testing.T) { // the wait for the next connection
		l, s, _ := fixture(t, Config{})
		l.Handle("c", func(context.Context, string) error { return nil })
		start(t, l)
		_ = s.last().Close()
		synctest.Wait()
		began := time.Now()
		stop(t, l)
		if time.Since(began) != 0 {
			t.Error("Shutdown waited for the next connection")
		}
	})
	l, _, _ := fixture(t, Config{}) // never started
	l.Handle("c", func(context.Context, string) error { return nil })
	stop(t, l)
	if err := l.Start(t.Context()); err == nil {
		t.Error("started after its shutdown")
	}
}

func TestListener_Misuse(t *testing.T) {
	ok := func(context.Context, string) error { return nil }
	stopped, _, _ := fixture(t, Config{})
	stop(t, stopped)
	l, _, _ := fixture(t, Config{})
	l.Handle("c", ok)
	l.Handle(strings.Repeat("x", 63), ok)
	for want, fn := range map[string]func(){
		"more than one Config": func() { _, _ = New("", Config{}, Config{}) },
		"HandlerTimeout is -1": func() { _, _ = New("", Config{HandlerTimeout: -1}) },
		"nil handler":          func() { l.Handle("d", nil) },
		"nil callback":         func() { l.OnListening(nil) },
		"has a handler":        func() { l.Handle("c", ok) },
		`Handle(""): a chan`:   func() { l.Handle("", ok) },
		"1 to 63 bytes":        func() { l.Handle(strings.Repeat("x", 64), ok) },
		"no NUL":               func() { l.Handle("a\x00b", ok) },
		"Handle: called after": func() { stopped.Handle("c", ok) },
		"OnListening: called":  func() { stopped.OnListening(func(context.Context) error { return nil }) },
	} {
		func() {
			defer func() {
				if v, _ := recover().(string); !strings.Contains(v, want) || !strings.HasPrefix(v, "pglisten: ") {
					t.Errorf("panic %q, want %q", v, want)
				}
			}()
			fn()
		}()
	}
	if _, err := New("postgres://u:secret@h:port/db"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("New with a dsn that does not parse = %v", err)
	}
}
