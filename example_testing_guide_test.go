package credo_test

// The code of the testing guide (docs/guides/testing.md): the invoice
// feature it tests and the tests it shows. The guide's code blocks are copied
// from the declarations here; a change to one is made in both. The guide's
// database code is in store/sqldb/example_testing_guide_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/auth"
	"github.com/credo-go/credo/cache"
	"github.com/credo-go/credo/cache/cachetest"
	"github.com/credo-go/credo/config"
	"github.com/credo-go/credo/store"
	"github.com/credo-go/credo/testutil"
	"github.com/credo-go/credo/validation"
)

// --- The application under test ---

// User is who a request authenticates as.
type User struct {
	ID       string
	TenantID string
	Scopes   []string
}

// Scope says who may call a route: the scope the caller must hold, or Public.
var Scope = credo.NewKey[string]("scope")

// Public is the Scope of a route anyone may call.
const Public = "public"

// RequireScope admits a request whose user holds the route's scope.
func RequireScope(next credo.Handler) credo.Handler {
	return func(c *credo.Context) error {
		user, err := c.RequireUser[*User]()
		if err != nil {
			return err
		}
		scope, ok := c.Route().GetMeta(Scope)
		if !ok || !slices.Contains(user.Scopes, scope) {
			return credo.ErrForbidden // a route that declares no scope admits no one
		}
		return next(c)
	}
}

// Invoice belongs to one tenant.
type Invoice struct {
	ID       string `json:"id"`
	TenantID string `json:"-"`
	Customer string `json:"customer"`
	Amount   int64  `json:"amount"`
}

// InvoiceRepository stores invoices. Find returns store.ErrNotFound for an
// invoice of another tenant.
type InvoiceRepository interface {
	Find(ctx context.Context, tenantID, id string) (*Invoice, error)
	Add(ctx context.Context, inv *Invoice) error
}

// InvoiceStore is the repository the application runs with. The guide's reads
// a *sqldb.DB, which the root module cannot import, so here it is built from
// a stand-in that no test binds: a test that overrides InvoiceRepository
// never builds it.
type InvoiceStore struct{ db *invoiceDB }

type invoiceDB struct{}

func NewInvoiceStore(db *invoiceDB) *InvoiceStore { return &InvoiceStore{db: db} }

func (*InvoiceStore) Find(context.Context, string, string) (*Invoice, error) {
	return nil, errors.New("invoice store: no database in this example")
}

func (*InvoiceStore) Add(context.Context, *Invoice) error {
	return errors.New("invoice store: no database in this example")
}

// InvoicesConfig is the invoices section of the configuration.
type InvoicesConfig struct {
	LookupTimeout time.Duration
}

var InvoicesSection = config.NewSection[InvoicesConfig]("invoices")

// InvoiceService holds the invoice rules.
type InvoiceService struct {
	repo InvoiceRepository
	cfg  InvoicesConfig
}

func NewInvoiceService(repo InvoiceRepository, cfg InvoicesConfig) *InvoiceService {
	return &InvoiceService{repo: repo, cfg: cfg}
}

// Get returns the tenant's invoice, and waits for the repository no longer
// than the configured lookup timeout.
func (s *InvoiceService) Get(ctx context.Context, tenantID, id string) (*Invoice, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.LookupTimeout)
	defer cancel()
	return s.repo.Find(ctx, tenantID, id)
}

// Add stores inv and records it.
func (s *InvoiceService) Add(ctx context.Context, inv *Invoice) error {
	if err := s.repo.Add(ctx, inv); err != nil {
		return err
	}
	credo.Logger(ctx).Info("invoice added", "tenant", inv.TenantID, "invoice", inv.ID) //nolint:sloglint // the logger is bound to ctx
	return nil
}

// CreateInvoiceRequest is the body of POST /api/invoices.
type CreateInvoiceRequest struct {
	Customer string `json:"customer"`
	Amount   int64  `json:"amount"`
}

func (r *CreateInvoiceRequest) Validate() error {
	return validation.ValidateStruct(r,
		validation.Field(&r.Customer, validation.Required[string]()),
		validation.Field(&r.Amount, validation.Min[int64](1)),
	)
}

// InvoiceHandler serves the invoice routes.
type InvoiceHandler struct{ invoices *InvoiceService }

func NewInvoiceHandler(invoices *InvoiceService) *InvoiceHandler {
	return &InvoiceHandler{invoices: invoices}
}

func (h *InvoiceHandler) Show(c *credo.Context) error {
	user, err := c.RequireUser[*User]()
	if err != nil {
		return err
	}
	inv, err := h.invoices.Get(c.Context(), user.TenantID, c.Request().RouteParam("id"))
	if err != nil {
		return err
	}
	return c.Response().JSON(http.StatusOK, inv)
}

func (h *InvoiceHandler) Create(c *credo.Context) error {
	user, err := c.RequireUser[*User]()
	if err != nil {
		return err
	}
	var req CreateInvoiceRequest
	if err = c.Request().BindBody(&req); err != nil {
		return err
	}
	inv := &Invoice{TenantID: user.TenantID, Customer: req.Customer, Amount: req.Amount}
	if err = h.invoices.Add(c.Context(), inv); err != nil {
		return err
	}
	return c.Response().JSON(http.StatusCreated, inv)
}

// InvoicesModule is the invoice feature. main binds the database and the
// application's auth.Authenticator[*User], then calls
// app.UseModules(InvoicesModule{}, …).
type InvoicesModule struct{}

func (InvoicesModule) Services(app *credo.App) {
	app.Provide(InvoicesSection.Decode) // InvoicesConfig, the "invoices" section
	app.Provide(NewInvoiceStore)        // the repository, over the database main binds
	app.Alias[InvoiceRepository, *InvoiceStore]()
	app.Provide(NewInvoiceService)
	app.Provide(NewInvoiceHandler)
}

func (InvoicesModule) Handlers(app *credo.App) {
	h := app.MustResolve[*InvoiceHandler]()
	authn := app.MustResolve[auth.Authenticator[*User]]() // bound by main

	api := app.Group("/api")
	api.Middleware(auth.Middleware[*User](authn), RequireScope)
	api.GET("/invoices/{id}", h.Show).SetMeta(Scope, "invoices:read")
	api.POST("/invoices", h.Create).SetMeta(Scope, "invoices:write")
}

// --- Test helpers ---

// testUsers authenticates a request as the user its Authorization header
// names.
type testUsers map[string]*User

func (u testUsers) Authenticate(r *http.Request) (*User, error) {
	user, ok := u[r.Header.Get("Authorization")]
	if !ok {
		return nil, errors.New("no test user")
	}
	return user, nil
}

// fakeInvoices is an InvoiceRepository in memory. Add numbers the invoices
// inv-1, inv-2, ….
type fakeInvoices struct {
	mu       sync.Mutex
	invoices map[string]*Invoice
}

func newFakeInvoices(invs ...*Invoice) *fakeInvoices {
	f := &fakeInvoices{invoices: map[string]*Invoice{}}
	for _, inv := range invs {
		f.invoices[inv.ID] = inv
	}
	return f
}

func (f *fakeInvoices) Find(_ context.Context, tenantID, id string) (*Invoice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv, ok := f.invoices[id]
	if !ok || inv.TenantID != tenantID {
		return nil, store.ErrNotFound
	}
	return inv, nil
}

func (f *fakeInvoices) Add(_ context.Context, inv *Invoice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv.ID = fmt.Sprintf("inv-%d", len(f.invoices)+1)
	f.invoices[inv.ID] = inv
	return nil
}

// newInvoicesApp builds the App the invoice handlers run in, with invoices as
// their repository. opts add to the options every test shares.
func newInvoicesApp(t *testing.T, invoices *fakeInvoices, opts ...testutil.Option) *credo.App {
	t.Helper()
	shared := []testutil.Option{
		testutil.WithConfig("invoices.lookup_timeout", "2s"),
		testutil.WithWiring(func(app *credo.App) {
			// What main binds before UseModules.
			app.ProvideValue[auth.Authenticator[*User]](testUsers{
				"acme-reader":   {ID: "u1", TenantID: "acme", Scopes: []string{"invoices:read"}},
				"acme-clerk":    {ID: "u2", TenantID: "acme", Scopes: []string{"invoices:read", "invoices:write"}},
				"globex-reader": {ID: "u3", TenantID: "globex", Scopes: []string{"invoices:read"}},
			})
		}),
		testutil.WithModules(InvoicesModule{}),
		testutil.WithOverride[InvoiceRepository](invoices),
	}
	return testutil.NewApp(t, append(shared, opts...)...)
}

// serveAs sends a request through app as user, with no Authorization header
// when user is empty, and returns the response.
func serveAs(app *credo.App, user, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.Header.Set("Authorization", user)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

// errorCode returns the code of the error envelope in rec's body, or "" for
// a body that has none.
func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return body.Error.Code
}

// --- The tests the guide shows ---

func TestShowInvoice(t *testing.T) {
	invoices := newFakeInvoices(&Invoice{ID: "inv-1", TenantID: "acme", Customer: "Initech", Amount: 1200})
	app := newInvoicesApp(t, invoices)

	rec := serveAs(app, "acme-reader", http.MethodGet, "/api/invoices/inv-1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
}

func TestInvoiceEndpoints(t *testing.T) {
	const valid = `{"customer":"Initech","amount":1200}`
	tests := []struct {
		name         string
		user         string // the Authorization header; empty sends none
		method, path string
		body         string
		status       int
		code         string // the error envelope's code; empty for a success
	}{
		{"no credentials", "", http.MethodPost, "/api/invoices", valid, http.StatusUnauthorized, "unauthorized"},
		{"without the scope", "acme-reader", http.MethodPost, "/api/invoices", valid, http.StatusForbidden, "forbidden"},
		{"another tenant", "globex-reader", http.MethodGet, "/api/invoices/inv-1", "", http.StatusNotFound, "not_found"},
		{"invalid input", "acme-clerk", http.MethodPost, "/api/invoices", `{"customer":"","amount":0}`,
			http.StatusUnprocessableEntity, "validation_failed"},
		{"created", "acme-clerk", http.MethodPost, "/api/invoices", valid, http.StatusCreated, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			invoices := newFakeInvoices(&Invoice{ID: "inv-1", TenantID: "acme", Customer: "Initech", Amount: 1200})
			app := newInvoicesApp(t, invoices)

			rec := serveAs(app, tt.user, tt.method, tt.path, tt.body)
			if rec.Code != tt.status || errorCode(t, rec) != tt.code {
				t.Fatalf("got %d %s, want %d %q", rec.Code, rec.Body, tt.status, tt.code)
			}
		})
	}
}

// undeclaredRoutes returns the routes of app that set no value for key, the
// application's access key, each as its method and pattern. A mount reads only
// the App's meta, so it cannot carry the key: mounts lists the mount patterns
// the application has checked, and any other mount is reported.
func undeclaredRoutes(app *credo.App, key credo.Key[string], mounts ...string) []string {
	var undeclared []string
	for _, r := range app.Routes() {
		switch {
		case r.AutoHead:
			continue // the HEAD twin of a GET, with the GET's meta
		case r.Name == "credo.health" || r.Name == "credo.ready":
			continue // the probes, registered on the App by UseHealth
		case r.Kind == credo.RouteKindMount:
			if !slices.Contains(mounts, r.Pattern) {
				undeclared = append(undeclared, "mount "+r.Pattern)
			}
			continue
		}
		if _, ok := r.GetMeta(key); !ok {
			undeclared = append(undeclared, r.Method+" "+r.Pattern)
		}
	}
	return undeclared
}

func TestEveryRouteDeclaresScope(t *testing.T) {
	app := newInvoicesApp(t, newFakeInvoices())
	for _, route := range undeclaredRoutes(app, Scope) {
		t.Errorf("%s declares no Scope: set the scope it needs, or Public", route)
	}
}

func TestCreateInvoice_Logs(t *testing.T) {
	buf := testutil.NewLogBuffer()
	app := newInvoicesApp(t, newFakeInvoices(), testutil.WithLogBuffer(buf))

	serveAs(app, "acme-clerk", http.MethodPost, "/api/invoices", `{"customer":"Initech","amount":1200}`)

	buf.AssertHas(t, testutil.LogEntry{
		Level:   "INFO",
		Message: "invoice added",
		Attrs:   map[string]any{"tenant": "acme", "invoice": "inv-1"},
	})
}

func TestInvoiceService_AddLogs(t *testing.T) {
	buf := testutil.NewLogBuffer()
	ctx := credo.ContextWithLogger(t.Context(), slog.New(buf.Handler()))
	svc := NewInvoiceService(newFakeInvoices(), InvoicesConfig{LookupTimeout: time.Second})

	if err := svc.Add(ctx, &Invoice{ID: "inv-1", TenantID: "acme"}); err != nil {
		t.Fatal(err)
	}
	buf.AssertHas(t, testutil.LogEntry{
		Level:   "INFO",
		Message: "invoice added",
		Attrs:   map[string]any{"tenant": "acme", "invoice": "inv-1"},
	})
}

// stalledInvoices is a repository whose Find answers only when its context
// ends.
type stalledInvoices struct{ InvoiceRepository }

func (stalledInvoices) Find(ctx context.Context, _, _ string) (*Invoice, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestInvoiceService_GetTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewInvoiceService(stalledInvoices{}, InvoicesConfig{LookupTimeout: 2 * time.Second})

		start := time.Now()
		_, err := svc.Get(t.Context(), "acme", "inv-1")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if waited := time.Since(start); waited != 2*time.Second {
			t.Fatalf("waited %s, want the 2s lookup timeout", waited)
		}
	})
}

func TestMessageKeys(t *testing.T) {
	writeTestingGuideSources(t) // scaffolding: the guide runs this test at an application's root

	testutil.CheckMessageKeys(t, "locales", ".")
}

// writeTestingGuideSources makes a temporary directory the working directory
// and writes there what CheckMessageKeys reads at an application's root: one
// catalog and one source file that uses its key.
func writeTestingGuideSources(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"locales/en/messages.json": `{"invoice.created": "Invoice created"}`,
		"invoices/handler.go": "package invoices\n\nimport \"github.com/credo-go/credo\"\n\n" +
			"func created(c *credo.Context) string { return c.T(\"invoice.created\") }\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
}

// --- What the guide states about the recipe ---

// TestTestingGuide_UndeclaredRoutes pins what the guide's recipe reports: a
// route, a static route or an unlisted mount without the key fails it, and
// the HEAD twin of a GET, the health routes, a listed mount and a static
// route declared through StaticRoute.SetMeta pass it. A value set on the App
// is every route's default and the meta a mount reads, which is why the key
// is never set there.
func TestTestingGuide_UndeclaredRoutes(t *testing.T) {
	ok := func(c *credo.Context) error { return c.Response().NoContent(http.StatusNoContent) }
	assets := fstest.MapFS{"app.js": {Data: []byte("app")}}

	t.Run("every route declared", func(t *testing.T) {
		app := testutil.NewApp(t)
		app.GET("/", ok).SetMeta(Scope, Public)
		api := app.Group("/api")
		api.SetMeta(Scope, "invoices:read")
		api.GET("/invoices", ok)
		app.UseHealth()
		app.Static("/assets", assets).SetMeta(Scope, Public)
		app.Mount("/legacy", http.NotFoundHandler())

		if got := undeclaredRoutes(app, Scope, "/legacy"); len(got) != 0 {
			t.Errorf("undeclared = %q, want none", got)
		}
		getDeclared := map[string]bool{}
		for _, r := range app.Routes() {
			if r.Method == http.MethodGet {
				_, getDeclared[r.Pattern] = r.GetMeta(Scope)
			}
		}
		var heads, probes int
		for _, r := range app.Routes() {
			_, declared := r.GetMeta(Scope)
			switch {
			case r.AutoHead:
				heads++
				if declared != getDeclared[r.Pattern] {
					t.Errorf("HEAD twin of %s: declared %v, want its GET's %v", r.Pattern, declared, getDeclared[r.Pattern])
				}
			case r.Name == "credo.health" || r.Name == "credo.ready":
				probes++
				if declared {
					t.Errorf("%s declares a Scope; UseHealth on the App sets none", r.Name)
				}
			}
		}
		if heads == 0 || probes != 2 {
			t.Errorf("listed %d HEAD twins and %d probes, want some and 2", heads, probes)
		}
	})

	t.Run("probes on a group that declares them", func(t *testing.T) {
		app := testutil.NewApp(t)
		ops := app.Group("/ops")
		ops.SetMeta(Scope, Public)
		app.UseHealth(credo.HealthConfig{Group: ops})

		for _, r := range app.Routes() {
			if _, declared := r.GetMeta(Scope); !declared {
				t.Errorf("%s %s (%s) declares no Scope", r.Method, r.Pattern, r.Name)
			}
		}
	})

	t.Run("undeclared", func(t *testing.T) {
		app := testutil.NewApp(t)
		api := app.Group("/api")
		api.SetMeta(Scope, "invoices:read")
		api.GET("/invoices", ok)
		app.GET("/forgotten", ok)
		app.Static("/assets", assets)
		app.Mount("/legacy", http.NotFoundHandler())

		want := []string{"GET /assets", "GET /assets/{_static...}", "GET /forgotten", "mount /legacy"}
		if got := undeclaredRoutes(app, Scope); !slices.Equal(got, want) {
			t.Errorf("undeclared = %q, want %q", got, want)
		}
	})

	t.Run("a value on the App", func(t *testing.T) {
		app := testutil.NewApp(t)
		app.SetMeta(Scope, Public)
		app.GET("/forgotten", ok)
		app.Mount("/legacy", http.NotFoundHandler())

		if got := undeclaredRoutes(app, Scope, "/legacy"); len(got) != 0 {
			t.Errorf("undeclared = %q, want none: the App's value is every route's default", got)
		}
		for _, r := range app.Routes() {
			if r.Kind != credo.RouteKindMount {
				continue
			}
			if v, declared := r.GetMeta(Scope); !declared || v != Public {
				t.Errorf("mount %s reads %q, %v; want the App's value", r.Pattern, v, declared)
			}
		}
	})
}

// --- A cache ---

// Rates answers exchange rates from a cache, and from their source on a miss.
type Rates struct {
	cache *cache.Cache[float64]
	fetch func(ctx context.Context, currency string) (float64, error)
}

func NewRates(backend cache.Store, fetch func(ctx context.Context, currency string) (float64, error)) *Rates {
	return &Rates{cache: cache.New[float64](backend, "rate", time.Hour), fetch: fetch}
}

func (r *Rates) Rate(ctx context.Context, currency string) (float64, error) {
	return r.cache.GetOrLoad(ctx, currency, func(ctx context.Context) (float64, error) {
		return r.fetch(ctx, currency)
	})
}

func TestRates_WhileTheCacheIsDown(t *testing.T) {
	fetched := 0
	backend := cachetest.NewFaultStore(cache.NewMemoryStore())
	rates := NewRates(backend, func(context.Context, string) (float64, error) {
		fetched++
		return 1.08, nil
	})

	backend.Fail(errors.New("connection refused"))
	for range 2 {
		if got, err := rates.Rate(t.Context(), "USD"); err != nil || got != 1.08 {
			t.Fatalf("Rate = %v, %v; want the source's answer", got, err)
		}
	}
	if fetched != 2 {
		t.Fatalf("the source was asked %d times, want every time", fetched)
	}

	backend.Fail(nil) // the cache is back
	for range 2 {
		if _, err := rates.Rate(t.Context(), "USD"); err != nil {
			t.Fatal(err)
		}
	}
	if fetched != 3 {
		t.Fatalf("the source was asked %d times, want once more", fetched)
	}
}
