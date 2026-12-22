package pglisten_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/store/pglisten"
	"github.com/credo-go/credo/testutil"
)

// TestReal_Listener runs the listener in an App against the PostgreSQL server
// of CREDO_REAL_PG_DSN, and is skipped without one.
func TestReal_Listener(t *testing.T) {
	dsn := os.Getenv("CREDO_REAL_PG_DSN")
	if dsn == "" {
		t.Skip("CREDO_REAL_PG_DSN is not set")
	}
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, execErr := admin.Exec(t.Context(), sql, args...); execErr != nil {
			t.Fatal(execErr)
		}
	}

	// Mixed case and a quote: the name reaches the server as it is.
	const channel = `Credo "Countries"`
	got := make(chan string, 16)
	next := func(want string) {
		t.Helper()
		select {
		case v := <-got:
			if v != want {
				t.Fatalf("got %.40q, want %.40q", v, want)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("no %.40q in 15s", want)
		}
	}
	name := "credo_listener_test"
	sep := " "
	if strings.Contains(dsn, "://") {
		sep = "&"
		if !strings.Contains(dsn, "?") {
			sep = "?"
		}
	}
	l, err := pglisten.New(dsn+sep+"application_name="+name, pglisten.Config{UnreadyWhenDisconnected: true})
	if err != nil {
		t.Fatal(err)
	}
	l.Handle(channel, func(_ context.Context, payload string) error { got <- payload; return nil })
	l.OnListening(func(context.Context) error { got <- "listening"; return nil })
	app := testutil.NewApp(t, testutil.WithWiring(func(app *credo.App) { app.Manage(l) }))
	testutil.Start(t, app)
	next("listening")

	long := strings.Repeat("x", 7999) // the longest payload a server takes by default
	for _, payload := range []string{"1", "", long} {
		exec("SELECT pg_notify($1, $2)", channel, payload)
		next(payload)
	}
	// Sent when the transaction commits, and not when it rolls back.
	for _, end := range []string{"ROLLBACK", "COMMIT"} {
		exec("BEGIN")
		exec("SELECT pg_notify($1, $2)", channel, end)
		exec(end)
	}
	next("COMMIT")

	exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1", name)
	next("listening")
	exec("SELECT pg_notify($1, 'again')", channel)
	next("again")
	if err := l.Ready(t.Context()); err != nil {
		t.Error(err)
	}
}
