package credo_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

// counted is a resource that names itself and counts its lifecycle calls.
type counted struct {
	starts atomic.Int32
	stops  atomic.Int32
}

func (r *counted) ResourceIdentity() any { return r }

func (r *counted) Start(context.Context) error {
	r.starts.Add(1)
	return nil
}

func (r *counted) Shutdown(context.Context) error {
	r.stops.Add(1)
	return nil
}

func (*counted) Publish() {}

// countedLifecycle is an interface over *counted that shows its Start and
// Shutdown.
type countedLifecycle interface {
	Start(context.Context) error
	Shutdown(context.Context) error
}

// countedIndex holds the resource in a named field and forwards its
// identity, with no Start or Shutdown of its own: a holder of the resource.
type countedIndex struct{ r *counted }

func (i countedIndex) ResourceIdentity() any { return i.r }

func (r *counted) check(t *testing.T, starts, stops int32) {
	t.Helper()
	if got := r.starts.Load(); got != starts {
		t.Errorf("Start calls = %d, want %d", got, starts)
	}
	if got := r.stops.Load(); got != stops {
		t.Errorf("Shutdown calls = %d, want %d", got, stops)
	}
}

// TestComponents_SharedResourceStartsOnce pins one start per resource: an
// interface over the resource, an alias of its type, and a holder of it are
// started with it, through its owner, once, as they are shut down once.
func TestComponents_SharedResourceStartsOnce(t *testing.T) {
	cases := []struct {
		name    string
		bind    func(app *credo.App)
		resolve func(app *credo.App) error
	}{
		{"an interface over the resource", func(app *credo.App) {
			app.Alias[countedLifecycle, *counted]()
		}, func(app *credo.App) error { _, err := app.Resolve[countedLifecycle](); return err }},
		{"a holder that forwards the identity", func(app *credo.App) {
			app.Provide(func(r *counted) countedIndex { return countedIndex{r} })
		}, func(app *credo.App) error { _, err := app.Resolve[countedIndex](); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := mustNew(t)
			r := &counted{}
			app.ProvideValue(r)
			tc.bind(app)
			startComponents(t, app)
			if err := tc.resolve(app); err != nil {
				t.Fatal(err)
			}
			if err := shutdownApp(t, app, time.Second); err != nil {
				t.Fatalf("Shutdown() = %v", err)
			}
			r.check(t, 1, 1)
		})
	}
}

// TestComponents_BorrowedResourceIsNeverStarted pins that a borrowed
// resource is the caller's to start as well as to stop, through every
// holder.
func TestComponents_BorrowedResourceIsNeverStarted(t *testing.T) {
	app := mustNew(t)
	r := &counted{}
	app.ProvideValue(r, credo.Borrowed())
	app.Provide(func(r *counted) countedIndex { return countedIndex{r} })
	startComponents(t, app)
	if _, err := app.Resolve[countedIndex](); err != nil {
		t.Fatal(err)
	}
	if err := shutdownApp(t, app, time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	r.check(t, 0, 0)
}

// countedUser consumes the resource and is a component of its own.
type countedUser struct {
	r     *counted
	stops *atomic.Int32
	// resourceOpen records whether the resource was still open when the
	// consumer stopped.
	resourceOpen atomic.Bool
}

func (u *countedUser) Shutdown(context.Context) error {
	u.resourceOpen.Store(u.r.stops.Load() == 0)
	u.stops.Add(1)
	return nil
}

type publisher interface{ Publish() }

// TestComponents_SharedResourceKeepsDependencyOrder pins that a consumer of a
// resource stops before it, and the resource once, after it: beside an
// interface over the resource that is an alias of its type, and beside a
// holder that obtains the resource through that consumer, whose route to the
// resource is no reason to keep the consumer open.
func TestComponents_SharedResourceKeepsDependencyOrder(t *testing.T) {
	cases := []struct {
		name    string
		bind    func(app *credo.App)
		resolve func(app *credo.App) error
	}{
		{"an alias of the resource", func(app *credo.App) {
			app.Alias[publisher, *counted]()
		}, func(app *credo.App) error { _, err := app.Resolve[publisher](); return err }},
		// The holder is the resource's identity, reached through its
		// consumer; it has no state or teardown of its own.
		{"a holder reached through the consumer", func(app *credo.App) {
			app.Provide(func(u *countedUser) countedIndex { return countedIndex{u.r} })
		}, func(app *credo.App) error { _, err := app.Resolve[countedIndex](); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := mustNew(t)
			r := &counted{}
			var userStops atomic.Int32
			var user *countedUser
			app.ProvideValue(r)
			app.Provide(func(r *counted) *countedUser {
				user = &countedUser{r: r, stops: &userStops}
				return user
			})
			tc.bind(app)
			if err := app.Finalize(); err != nil {
				t.Fatal(err)
			}
			if err := tc.resolve(app); err != nil {
				t.Fatal(err)
			}
			app.MustResolve[*countedUser]()
			if err := shutdownApp(t, app, time.Second); err != nil {
				t.Fatalf("Shutdown() = %v", err)
			}
			if got := userStops.Load(); got != 1 {
				t.Errorf("consumer Shutdown calls = %d, want 1", got)
			}
			if !user.resourceOpen.Load() {
				t.Error("the consumer stopped after the resource it uses")
			}
			r.check(t, 0, 1)
		})
	}
}

// badIdentity has a ResourceIdentity the App cannot use.
type badIdentity struct{ stops *atomic.Int32 }

func (*badIdentity) ResourceIdentity() any { return []int{1} }

func (b *badIdentity) Shutdown(context.Context) error {
	b.stops.Add(1)
	return nil
}

// TestComponents_RejectedValueIsReleased pins that a value the App refuses
// after its constructor built it — its identity is unusable, so no other
// holder can share it — is still the App's to release.
func TestComponents_RejectedValueIsReleased(t *testing.T) {
	app := mustNew(t)
	var stops atomic.Int32
	app.Provide(func() *badIdentity { return &badIdentity{stops: &stops} })
	if err := app.Finalize(); err != nil {
		t.Fatal(err)
	}
	_, err := app.Resolve[*badIdentity]()
	if err == nil || !strings.Contains(err.Error(), "resource identity") {
		t.Fatalf("Resolve() = %v, want the identity error", err)
	}
	if err := shutdownApp(t, app, time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	if got := stops.Load(); got != 1 {
		t.Fatalf("rejected value Shutdown calls = %d, want 1", got)
	}
}

// borrowedConn is a resource released with Close.
type borrowedConn struct{ closes atomic.Int32 }

func (c *borrowedConn) Close() error {
	c.closes.Add(1)
	return nil
}

type connCloser interface{ Close() error }

// TestComponents_ConflictingHolderIsNotReleased pins the other side: a value
// refused because it claims a resource another registration owns is that
// resource, owned elsewhere, so the App does not release it.
func TestComponents_ConflictingHolderIsNotReleased(t *testing.T) {
	app := mustNew(t)
	conn := &borrowedConn{}
	app.ProvideValue(conn, credo.Borrowed())
	app.Provide(func(c *borrowedConn) connCloser { return c }, credo.CloseOnShutdown())
	if err := app.Finalize(); err != nil {
		t.Fatal(err)
	}
	_, err := app.Resolve[connCloser]()
	const want = "credo_test.connCloser holds the resource that the ProvideValue binding of " +
		"*credo_test.borrowedConn owns for its caller (credo.Borrowed()), and a resource has one owner; bind it " +
		"with app.Alias[credo_test.connCloser, *credo_test.borrowedConn]() in place of its constructor"
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("Resolve() = %v\nwant it to end with %q", err, want)
	}
	if err := shutdownApp(t, app, time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	if got := conn.closes.Load(); got != 0 {
		t.Fatalf("borrowed resource Close calls = %d, want 0", got)
	}
}

// groupedPool and groupedService are two resources, the service a consumer of
// the pool, each reached through a second type, where the second type of the
// pool may reach it through the service.
type groupedPool struct{ stops atomic.Int32 }

func (p *groupedPool) Shutdown(context.Context) error { p.stops.Add(1); return nil }
func (*groupedPool) PublishGrouped()                  {}

type groupedPublisher interface{ PublishGrouped() }

// groupedPoolIndex holds the pool and forwards its identity: a holder.
type groupedPoolIndex struct{ pool *groupedPool }

func (i groupedPoolIndex) ResourceIdentity() any { return i.pool }

type groupedService struct {
	pool        *groupedPool
	stops       atomic.Int32
	sawPoolOpen atomic.Bool
}

func (s *groupedService) Shutdown(context.Context) error {
	s.sawPoolOpen.Store(s.pool.stops.Load() == 0)
	s.stops.Add(1)
	return nil
}

func (*groupedService) ServeGrouped() {}

type groupedServer interface{ ServeGrouped() }

// TestComponents_SharedGroupsKeepARealDependency pins that only a holder's
// route to its resource is dropped from the drain order: the service's own
// dependency on the pool holds, whichever is registered first, beside an
// alias of each and although a holder of the pool reaches it through the
// service.
func TestComponents_SharedGroupsKeepARealDependency(t *testing.T) {
	pools := []struct {
		name    string
		bind    func(app *credo.App)
		resolve func(app *credo.App) error
	}{
		{"an alias of the pool", func(app *credo.App) {
			app.Alias[groupedPublisher, *groupedPool]()
		}, func(app *credo.App) error { _, err := app.Resolve[groupedPublisher](); return err }},
		{"a holder of the pool reached through the service", func(app *credo.App) {
			app.Provide(func(s *groupedService) groupedPoolIndex { return groupedPoolIndex{s.pool} })
		}, func(app *credo.App) error { _, err := app.Resolve[groupedPoolIndex](); return err }},
	}
	for _, pc := range pools {
		for _, serviceFirst := range []bool{true, false} {
			name := pc.name + ", pool registered first"
			if serviceFirst {
				name = pc.name + ", service registered first"
			}
			t.Run(name, func(t *testing.T) {
				app := mustNew(t)
				pool := &groupedPool{}
				registerService := func() {
					app.Provide(func(p *groupedPool) *groupedService {
						return &groupedService{pool: p}
					})
				}
				if serviceFirst {
					registerService()
				}
				app.ProvideValue(pool)
				if !serviceFirst {
					registerService()
				}
				app.Alias[groupedServer, *groupedService]()
				pc.bind(app)
				if err := app.Finalize(); err != nil {
					t.Fatal(err)
				}
				if _, err := app.Resolve[groupedServer](); err != nil {
					t.Fatal(err)
				}
				if err := pc.resolve(app); err != nil {
					t.Fatal(err)
				}
				service := app.MustResolve[*groupedService]()
				if err := shutdownApp(t, app, time.Second); err != nil {
					t.Fatalf("Shutdown() = %v", err)
				}
				if pool.stops.Load() != 1 || service.stops.Load() != 1 {
					t.Fatalf("Shutdown calls: pool=%d service=%d, want one each", pool.stops.Load(), service.stops.Load())
				}
				if !service.sawPoolOpen.Load() {
					t.Fatal("the pool was shut down before the service that depends on it")
				}
			})
		}
	}
}
