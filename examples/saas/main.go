// Package main demonstrates a full SaaS application built with the Credo framework.
//
// run() follows the documented bootstrap order, every satellite included,
// with the application's features as modules:
//
//  1. Configuration: credo.New loads it by itself and builds the logger
//     from the "log" section
//  2. Shared bindings, before the modules: the store, opened from its
//     section and bound as a value, and the typed "app" section
//  3. Feature mounts and the HTTP setup every module shares: request
//     features, i18n, health, pre-routing middleware, the 404 answer and
//     the authenticated API group
//  4. Modules: one UseModules call, the observability module first, runs
//     every module's Services (the constructors, a scheduled worker and the
//     WebSocket server), then every module's Handlers (Resolve and routes)
//  5. Hooks built from a resolved value
//  6. Run: signal-aware serving with a graceful drain
//
// Features shown:
//   - Configuration loaded automatically by credo.New (YAML + .env + env
//     overrides)
//   - Typed sections, each named once with a config.Section descriptor:
//     "app" bound in DI with app.Provide(AppSection.Decode), the store's
//     section read with app.GetConfig during registration
//   - Application modules (credo.Module): each feature registers its
//     services, then its handlers, through one app.UseModules call
//   - The framework's "log" section: log.level and log.format select the
//     App's logger, with no logger built here
//   - Configuration reload: a SIGHUP (systemctl reload) or app.Reload applies
//     a new log.level and log.format in place, while a change to the static
//     "app" section is reported as needing a restart
//   - Framework HTTP features (recovery on by default; request ID, access
//     log and compression enabled explicitly) plus pre-routing CORS and secure
//     headers middleware
//   - Localization from a programmatic catalog (error, validation and
//     handler messages, field display names)
//   - Authentication (JWT bearer tokens)
//   - Route groups (public, authenticated, admin)
//   - Dependency injection (Provide/Resolve with typed constructors)
//   - Validation (programmatic rules and one custom rule, no struct tags)
//   - Centralized error handling (Credo JSON envelope)
//   - A data store bound as a value: one ProvideValue call pings it at start,
//     reports it in /ready and shuts it down after its consumers
//   - A scheduled worker built from the container
//   - A WebSocket echo endpoint served by a component whose type declares
//     the ingress tier
//   - Health probes (/health, /ready) for container orchestration
//   - OpenTelemetry traces and Prometheus metrics, off until the "telemetry"
//     section turns them on, with a span and a counter of the service's own
//   - Lifecycle components and graceful shutdown with OnStop hooks
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/auth"
	"github.com/credo-go/credo/auth/jwtauth"
	"github.com/credo-go/credo/config"
	"github.com/credo-go/credo/fault"
	"github.com/credo-go/credo/middleware"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/validation"
	"github.com/credo-go/credo/websocket"
)

// ---------------------------------------------------------------------------
// Configuration sections (typed config, named once)
// ---------------------------------------------------------------------------

// AppConfig holds user-defined application settings.
type AppConfig struct {
	Name        string
	Environment string
	Debug       bool
}

// AppSection names the "app" section and the type it decodes into, once; no
// string key appears anywhere else. run() binds it with
// app.Provide(AppSection.Decode), so AppConfig is decoded and validated when
// it is first resolved, and a missing or invalid section fails there, naming
// the key. It is a static section: a reload that changes it reports a
// restart.
var AppSection = config.NewSection[AppConfig]("app")

// DatabaseConfig holds database connection settings. Field names map to
// snake_case config keys automatically (e.g. MaxOpen → "max_open",
// SSLMode → "ssl_mode"); a credo:"..." tag is only needed when the desired
// key differs from the field's snake_case name. Decoding is strict, so the
// struct covers every key of its section.
type DatabaseConfig struct {
	Driver      string
	Host        string
	Port        int
	Name        string
	User        string
	Password    string
	MaxOpen     int
	MaxIdle     int
	MaxLifetime time.Duration
	SSLMode     string
}

func (c DatabaseConfig) DSN() string {
	return fmt.Sprintf("%s://%s:%s@%s:%d/%s?sslmode=%s",
		c.Driver, c.User, c.Password, c.Host, c.Port, c.Name, c.SSLMode)
}

// DatabaseSection names the store's section. Only the composition root reads
// it, to open the store, so it is read there with app.GetConfig and not
// bound: the store is what the services take.
var DatabaseSection = config.NewSection[DatabaseConfig]("databases.default")

// AccountConfig holds the sign-in settings. Both values are secrets, so the
// config file leaves them empty and the environment sets them.
type AccountConfig struct {
	// SigningKey signs the JWTs. Empty, the process makes a random key, and
	// its tokens end with it.
	SigningKey string
	// DemoPassword is the demo user's password. Empty, nobody can sign in.
	DemoPassword string
}

// Validate refuses a signing key short enough to guess.
func (c *AccountConfig) Validate() error {
	return validation.ValidateStruct(c,
		validation.Field(&c.SigningKey, validation.When(c.SigningKey != "", validation.Length(32, 1024))),
	)
}

// AccountSection names the sign-in section, which the composition root reads.
var AccountSection = config.NewSection[AccountConfig]("account")

// TelemetryConfig says where traces go and whether metrics are served. The
// zero value turns both off.
type TelemetryConfig struct {
	// CollectorURL is the base URL of an OTLP/HTTP collector, such as
	// http://localhost:4318.
	CollectorURL string
	// Metrics serves /metrics.
	Metrics bool
}

// TelemetrySection names the telemetry section, which the composition root
// reads.
var TelemetrySection = config.NewSection[TelemetryConfig]("telemetry")

// newObservability builds the observability module. The application builds the
// exporter; the module ends it, with the spans it still holds, after
// everything that opens one.
func newObservability(ctx context.Context, name string, cfg TelemetryConfig) (credo.Module, error) {
	obs := observability.Config{
		ServiceName: name,
		Metrics:     observability.MetricsConfig{Enabled: cfg.Metrics},
	}
	if cfg.CollectorURL != "" {
		exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimSuffix(cfg.CollectorURL, "/")+"/v1/traces"))
		if err != nil {
			return nil, fmt.Errorf("trace exporter: %w", err)
		}
		obs.Traces.Processor = sdktrace.NewBatchSpanProcessor(exporter)
	}
	return observability.New(obs), nil
}

// ---------------------------------------------------------------------------
// Domain types
// ---------------------------------------------------------------------------

// User represents an authenticated user (attached to the request via c.SetUser).
type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// LoginRequest is the request body for signing in.
type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// Validate implements validation.Validatable for auto-validation on BindBody.
func (r *LoginRequest) Validate() error {
	return validation.ValidateStruct(r,
		validation.Field(&r.Email, validation.Required[string](), validation.Email()),
		validation.Field(&r.Password, validation.Required[string]()),
	)
}

// CreateTenantRequest is the request body for creating a tenant.
type CreateTenantRequest struct {
	Name    string `json:"name"`
	Domain  string `json:"domain"`
	PlanID  string `json:"plan_id"`
	OwnerID string `json:"owner_id"`
}

// Validate implements validation.Validatable for auto-validation on BindBody.
func (r *CreateTenantRequest) Validate() error {
	return validation.ValidateStruct(r,
		validation.Field(&r.Name, validation.Required[string](), validation.Length(2, 100)),
		validation.Field(&r.Domain,
			validation.Required[string](),
			validation.Length(3, 253),
			validation.By(notReservedDomain),
		),
		validation.Field(&r.PlanID, validation.Required[string](), validation.UUID()),
		validation.Field(&r.OwnerID, validation.Required[string](), validation.UUID()),
	)
}

// notReservedDomain is a custom rule. A client-visible failure is a
// validation.NewViolation; any other error a rule returns is an internal (500)
// failure whose text is only logged.
func notReservedDomain(domain string) error {
	for _, suffix := range []string{".invalid", ".localhost", ".test"} {
		if strings.HasSuffix(domain, suffix) {
			return validation.NewViolation("domain_reserved", "must not use a reserved domain")
		}
	}
	return nil
}

// Tenant is the response type for tenant operations.
type Tenant struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Domain    string    `json:"domain"`
	PlanID    string    `json:"plan_id"`
	OwnerID   string    `json:"owner_id"`
	CreatedAt time.Time `json:"created_at"`
}

// ---------------------------------------------------------------------------
// Data store (stand-in for a *sqldb.DB)
// ---------------------------------------------------------------------------

// TenantStore stands in for a database handle such as *sqldb.DB, which an
// application opens from its configuration with sqldb.Open and binds with
// app.ProvideValue. Like *sqldb.DB it is a component: its type shows Start,
// Ready and Shutdown, so the start phase pings it before the services that
// use it start, /ready reports it, and the App shuts it down after those
// services.
type TenantStore struct {
	mu      sync.Mutex
	tenants map[string]Tenant
}

// OpenTenantStore stands in for sqldb.Open: it opens the connection pool
// from cfg and does no I/O beyond that, since the start phase pings the
// store.
func OpenTenantStore(cfg DatabaseConfig) (*TenantStore, error) {
	if cfg.Host == "" {
		return nil, fmt.Errorf("tenant store: databases.default.host is empty")
	}
	return &TenantStore{tenants: make(map[string]Tenant)}, nil
}

// Start pings the store; the start phase calls it once, before the services
// that depend on it start.
func (s *TenantStore) Start(context.Context) error { return nil }

// Ready reports the store in /ready, under its component name.
func (s *TenantStore) Ready(context.Context) error { return nil }

// Shutdown closes the store and makes it a component. The App's call
// carries the component's logger, so the record names the component
// (component=tenants-db), as a framework module such as sqldb logs.
func (s *TenantStore) Shutdown(ctx context.Context) error {
	credo.Logger(ctx).InfoContext(ctx, "tenant store closed")
	return nil
}

// maxTenants bounds the in-memory store, which a client fills.
const maxTenants = 1000

// Insert stores a new tenant. Its errors say what is wrong without naming a
// transport: the framework answers an already-exists fault with 409 and an
// unavailable one with 503.
func (s *TenantStore) Insert(t Tenant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.tenants[t.ID]; taken {
		return fault.New(fault.KindAlreadyExists, "domain_taken")
	}
	if len(s.tenants) >= maxTenants {
		return fault.New(fault.KindUnavailable, "tenant_limit_reached")
	}
	s.tenants[t.ID] = t
	return nil
}

// All returns every stored tenant.
func (s *TenantStore) All() []Tenant {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Tenant, 0, len(s.tenants))
	for _, t := range s.tenants {
		out = append(out, t)
	}
	return out
}

// ---------------------------------------------------------------------------
// Service layer (DI-managed)
// ---------------------------------------------------------------------------

// TenantService handles tenant business logic.
type TenantService struct {
	store   *TenantStore
	tracer  trace.Tracer
	created metric.Int64Counter
}

// NewTenantService is a DI constructor: it lists the service's dependencies,
// and the methods log through credo.Logger(ctx). The providers are
// OpenTelemetry's own interfaces, which the observability module binds; with
// telemetry off they do nothing.
func NewTenantService(store *TenantStore, tp trace.TracerProvider, mp metric.MeterProvider) (*TenantService, error) {
	created, err := mp.Meter("tenants").Int64Counter("tenants.created")
	if err != nil {
		return nil, err
	}
	return &TenantService{store: store, tracer: tp.Tracer("tenants"), created: created}, nil
}

// Create creates a new tenant, in a span that is a child of the request's.
func (s *TenantService) Create(ctx context.Context, req *CreateTenantRequest) (_ *Tenant, err error) {
	ctx, span := s.tracer.Start(ctx, "create tenant")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, "") // the error's text belongs on a log record
		}
		span.End()
	}()
	domain := strings.ToLower(req.Domain) // a domain name ignores case
	tenant := Tenant{
		ID:        "tnnt_" + domain,
		Name:      req.Name,
		Domain:    domain,
		PlanID:    req.PlanID,
		OwnerID:   req.OwnerID,
		CreatedAt: time.Now(),
	}
	if err := s.store.Insert(tenant); err != nil {
		return nil, fmt.Errorf("create tenant: %w", err)
	}
	s.created.Add(ctx, 1)
	// The record carries the request's request_id, and the span's trace_id.
	credo.Logger(ctx).InfoContext(ctx, "tenant created", "tenant_id", tenant.ID)
	return &tenant, nil
}

// List returns all tenants.
func (s *TenantService) List(context.Context) ([]Tenant, error) {
	return s.store.All(), nil
}

// Shutdown makes TenantService a credo.Component: the App shuts it down
// after its consumers (the HTTP drain) and before the store it uses.
func (s *TenantService) Shutdown(ctx context.Context) error {
	credo.Logger(ctx).InfoContext(ctx, "TenantService shutting down")
	return nil
}

// ---------------------------------------------------------------------------
// Background work (DI-managed scheduled worker)
// ---------------------------------------------------------------------------

// UsageReporter is a scheduled worker: each activation performs one run and
// returns. The container builds it in the start walk, after the store it
// depends on, and the App stops it with the HTTP drain.
type UsageReporter struct {
	store *TenantStore
}

// NewUsageReporter is the worker's constructor, whose parameters the
// container supplies.
func NewUsageReporter(store *TenantStore) *UsageReporter {
	return &UsageReporter{store: store}
}

// Run implements credo.Worker. The run's context carries the worker's
// logger, which writes component=worker:usage-report.
func (r *UsageReporter) Run(ctx context.Context) error {
	credo.Logger(ctx).InfoContext(ctx, "usage report", "tenants", len(r.store.All()))
	return nil
}

// ---------------------------------------------------------------------------
// JWT helpers
// ---------------------------------------------------------------------------

// signingKey returns the configured HMAC key, or a random one for this process
// (an application with several services uses RSA or ECDSA).
func signingKey(cfg AccountConfig) []byte {
	if cfg.SigningKey != "" {
		return []byte(cfg.SigningKey)
	}
	return []byte(rand.Text() + rand.Text())
}

func newJWTAuthenticator(key []byte) *jwtauth.Authenticator[User] {
	a, err := jwtauth.NewAuthenticator(jwtauth.Config[User]{
		SigningMethod: "HS256",
		SigningKey:    key,
		ParseClaims: func(claims jwtauth.Claims) (User, error) {
			return User{
				ID:    claims.Subject(),
				Email: claims.GetString("email"),
				Role:  claims.GetString("role"),
			}, nil
		},
	})
	if err != nil {
		log.Fatalf("jwt authenticator: %v", err)
	}
	return a
}

// ---------------------------------------------------------------------------
// Localization
// ---------------------------------------------------------------------------

// i18nConfig is a programmatic English catalog. Error and validation codes
// are message keys as they are, with no prefix; a code with no entry falls
// back to Credo's built-in text. Bigger applications keep the catalogs in
// locales/<lang>/messages.json and fields.json (see ../references/locales).
func i18nConfig() credo.I18nConfig {
	return credo.I18nConfig{
		Default: "en",
		Messages: credo.I18nMessages{
			"admin.welcome":        "Welcome to the admin dashboard, {{.email}}",
			"required":             "{{.field}} is required",
			"length":               "{{.field}} must be between {{.min}} and {{.max}} characters",
			"uuid":                 "{{.field}} must be a valid UUID",
			"domain_reserved":      "{{.field}} must not use a reserved domain",
			"role_required":        "Your role does not allow this action",
			"token_signing_failed": "The token could not be issued",
			"invalid_credentials":  "The email or the password is wrong",
			"login_disabled":       "Sign-in is disabled",
			"domain_taken":         "A tenant with this domain exists",
			"tenant_limit_reached": "No more tenants can be created",
			"tenant_list_failed":   "The tenants could not be listed",
		},
		Fields: credo.I18nFields{
			"name":     "Name",
			"domain":   "Domain",
			"plan_id":  "Plan",
			"owner_id": "Owner",
		},
	}
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// demoEmail is the one user of this example.
const demoEmail = "admin@example.com"

// loginHandler signs the demo user in. An application looks the user up, checks
// a password hash (argon2id, bcrypt), and limits the attempts, with
// middleware/ratelimit for one.
func loginHandler(cfg AccountConfig, key []byte) credo.Handler {
	password := sha256.Sum256([]byte(cfg.DemoPassword))
	return func(c *credo.Context) error {
		if cfg.DemoPassword == "" {
			return credo.NewHTTPError(http.StatusServiceUnavailable, "login_disabled").
				WithInternal(errors.New("account.demo_password is empty; set CREDO_ACCOUNT__DEMO_PASSWORD"))
		}
		var req LoginRequest
		if err := c.Request().BindBody(&req); err != nil {
			return err
		}
		given := sha256.Sum256([]byte(req.Password))
		// Both are compared, so the answer's time does not tell which was wrong.
		match := subtle.ConstantTimeCompare(given[:], password[:]) & subtle.ConstantTimeCompare([]byte(req.Email), []byte(demoEmail))
		if match != 1 {
			return credo.NewHTTPError(http.StatusUnauthorized, "invalid_credentials")
		}

		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub":   "usr_1234",
			"email": demoEmail,
			"role":  "admin",
			"exp":   time.Now().Add(24 * time.Hour).Unix(),
			"iat":   time.Now().Unix(),
		})
		signed, err := token.SignedString(key)
		if err != nil {
			return credo.NewHTTPError(http.StatusInternalServerError, "token_signing_failed").
				WithInternal(err)
		}
		return c.Response().JSON(http.StatusOK, map[string]string{
			"token": signed,
			"type":  "Bearer",
		})
	}
}

func meHandler(c *credo.Context) error {
	user, ok := c.GetUser[User]()
	if !ok {
		return credo.ErrUnauthorized
	}
	return c.Response().JSON(http.StatusOK, user)
}

func createTenantHandler(svc *TenantService) credo.Handler {
	return func(c *credo.Context) error {
		var req CreateTenantRequest
		if err := c.Request().BindBody(&req); err != nil {
			return err // validation errors enter the centralized error envelope
		}

		tenant, err := svc.Create(c.Context(), &req)
		if err != nil {
			return err // a fault carries its status and code; any other error is a 500
		}

		return c.Response().JSON(http.StatusCreated, tenant)
	}
}

func listTenantsHandler(svc *TenantService) credo.Handler {
	return func(c *credo.Context) error {
		tenants, err := svc.List(c.Context())
		if err != nil {
			return credo.NewHTTPError(http.StatusInternalServerError, "tenant_list_failed").
				WithInternal(err)
		}
		return c.Response().JSON(http.StatusOK, tenants)
	}
}

func adminDashboardHandler(c *credo.Context) error {
	user, _ := c.GetUser[User]()
	return c.Response().JSON(http.StatusOK, map[string]any{
		"message": c.T("admin.welcome", map[string]any{"email": user.Email}),
		"user":    user,
		"stats": map[string]int{
			"total_tenants":  42,
			"active_tenants": 38,
			"total_users":    1250,
		},
	})
}

// echoIdleLimit ends a connection whose client neither sends nor reads.
const echoIdleLimit = time.Minute

// echoHandler echoes every WebSocket message back until the client closes or
// stays idle.
func echoHandler(_ *credo.Context, conn *websocket.Conn) error {
	for {
		if err := echoOnce(conn); err != nil {
			return err
		}
	}
}

func echoOnce(conn *websocket.Conn) error {
	ctx, cancel := context.WithTimeout(conn.Context(), echoIdleLimit)
	defer cancel()
	typ, payload, err := conn.Read(ctx)
	if err == nil {
		err = conn.Write(ctx, typ, payload)
	}
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "idle"}
	}
	return err
}

// requireRole creates middleware that checks the user's role.
func requireRole(role string) credo.Middleware {
	return func(next credo.Handler) credo.Handler {
		return func(c *credo.Context) error {
			user, ok := c.GetUser[User]()
			if !ok {
				return credo.ErrUnauthorized
			}
			if user.Role != role {
				return credo.NewHTTPError(http.StatusForbidden, "role_required").
					WithDetails(map[string]string{"required_role": role})
			}
			return next(c)
		}
	}
}

// ---------------------------------------------------------------------------
// Modules (one per feature, registered with one app.UseModules call)
// ---------------------------------------------------------------------------

// accountModule is sign-in and the signed-in user: the public login route,
// the user's profile and the admin dashboard, which also requires the admin
// role. Its routes call no service.
type accountModule struct {
	api *credo.Group // the authenticated API group run() builds
	cfg AccountConfig
	key []byte // signs the tokens the group checks
}

// Services registers nothing, since the module provides no service. A module
// has both methods, and one with nothing for a phase leaves it empty.
func (accountModule) Services(*credo.App) {}

// Handlers registers the module's routes.
func (m accountModule) Handlers(app *credo.App) {
	// Public route (no token required).
	app.POST("/auth/login", loginHandler(m.cfg, m.key)).Name("auth.login")

	// Authenticated route (the API group's JWT check).
	m.api.GET("/me", meHandler).Name("user.me")

	// Admin routes (the API group's JWT check, then the admin role).
	admin := m.api.Group("/admin")
	admin.Middleware(requireRole("admin"))
	admin.GET("/dashboard", adminDashboardHandler).Name("admin.dashboard")
}

// tenantsModule is the tenants feature: its service, a scheduled worker over
// the store, and the tenant routes on the authenticated API group.
type tenantsModule struct {
	api *credo.Group // the authenticated API group run() builds
}

// Services registers the module's constructors; nothing is built yet. The
// store they take is shared, so run() binds it before the modules.
func (tenantsModule) Services(app *credo.App) {
	app.Provide(NewTenantService)

	// A scheduled worker its constructor builds over the container's
	// values: one run per hour.
	app.Workers().Scheduled("usage-report", "@every 1h", NewUsageReporter)
}

// Handlers resolves the service and binds its routes. Every module's
// Services has run by now, so this Resolve, the App's first, finalizes the
// container over the whole graph and panics with every problem it finds —
// missing dependencies, cycles — before anything is built.
func (m tenantsModule) Handlers(app *credo.App) {
	svc := app.MustResolve[*TenantService]()
	m.api.GET("/tenants", listTenantsHandler(svc)).Name("tenants.list")
	m.api.POST("/tenants", createTenantHandler(svc)).Name("tenants.create")
}

// realtimeModule is the WebSocket echo endpoint and the server behind it.
type realtimeModule struct {
	ws *websocket.Server
}

// Services hands the WebSocket server to the App. Its type declares the
// ingress tier, so Manage needs no option: it starts with the App and drains
// beside the HTTP drain, before the services its handlers use.
func (m *realtimeModule) Services(app *credo.App) {
	m.ws = websocket.New()
	app.Manage(m.ws)
}

// Handlers serves the echo endpoint through the server.
func (m *realtimeModule) Handlers(app *credo.App) {
	app.GET("/ws/echo", m.ws.Handler(echoHandler)).Name("ws.echo")
}

// ---------------------------------------------------------------------------
// Application setup
// ---------------------------------------------------------------------------

func run() error {
	// 1. Configuration. credo.New loads it by itself — config.yaml, a .env
	// file and CREDO_-prefixed environment variables, from the working
	// directory — and logs which sources it read. Nothing here needs the
	// configuration before the App exists, so there is no config.Load: an
	// application that selects its files calls config.Load(config.WithFiles(…))
	// and passes the result with credo.WithRawConfig. The logger is the
	// framework's: credo.New builds it from the "log" section (log.level,
	// log.format) and holds the section live, so a config reload (SIGHUP /
	// app.Reload) applies a new level and a new format without a restart. An
	// application that needs another handler passes its own logger with
	// credo.WithLogger, and the section is then not read.
	app, err := credo.New(credo.WithShutdownTimeout(15 * time.Second))
	if err != nil {
		return fmt.Errorf("credo.New: %w", err)
	}
	logger := app.Logger()

	// 2. Shared bindings, before the modules. The store's section is read
	// through its descriptor, during registration: GetConfig never finalizes
	// the container. The store is opened from it, as sqldb.Open would open a
	// database, and bound as a value: its type plans the ping at start, the
	// /ready entry and the teardown after its consumers, and ComponentName
	// names it in logs and /ready. AppSection.Decode is an ordinary
	// constructor over the App's configuration, so the "app" section is bound
	// as AppConfig. Nothing is built yet, and a misused registration panics at
	// its line.
	dbCfg, err := app.GetConfig(DatabaseSection)
	if err != nil {
		return fmt.Errorf("database config: %w", err)
	}
	tenantStore, err := OpenTenantStore(dbCfg)
	if err != nil {
		return err
	}
	app.ProvideValue(tenantStore, credo.ComponentName("tenants-db"))
	app.Provide(AppSection.Decode)

	// 3. Feature mounts and the HTTP setup every module shares, in any order.
	//
	// Framework HTTP features: panic recovery is on by default; request
	// correlation, access logging and response compression are installed once
	// and run around every request, including 404/405.
	app.UseRequestID()
	app.UseAccessLog()
	app.UseCompress()
	app.UseI18n(i18nConfig())
	app.UseHealth() // /health (liveness) and /ready (readiness)

	// Pre-routing middleware you add yourself: it runs on every request,
	// the router's 404 and 405 included.
	app.PreRouting(
		middleware.Secure(),
		middleware.CORS(middleware.CORSConfig{
			AllowOrigins:     []string{"https://app.example.com", "https://*.example.com"},
			AllowCredentials: true,
		}),
	)

	// Custom answer for the router's own 404 (StatusHandler accepts 404 and
	// 405 only).
	app.StatusHandler(http.StatusNotFound, func(c *credo.Context) error {
		return c.Response().JSON(http.StatusNotFound, map[string]string{
			"error":   "not_found",
			"message": fmt.Sprintf("No route matches %s %s", c.Request().Method, c.Request().URL.Path),
		})
	})

	// The authenticated API group the account and tenants modules serve
	// under: every route in it requires a JWT bearer token.
	accountCfg, err := app.GetConfig(AccountSection)
	if err != nil {
		return fmt.Errorf("account config: %w", err)
	}
	key := signingKey(accountCfg)
	api := app.Group("/api/v1")
	api.Middleware(auth.Middleware[User](newJWTAuthenticator(key)))

	// The observability module, built from the "telemetry" section. Its
	// exporter connects to nothing until there is a span to send.
	telemetryCfg, err := app.GetConfig(TelemetrySection)
	if err != nil {
		return fmt.Errorf("telemetry config: %w", err)
	}
	telemetry, err := newObservability(context.Background(), "saas", telemetryCfg)
	if err != nil {
		return err
	}

	// 4. The features, as modules. One UseModules call runs every module's
	// Services, in order, then every module's Handlers, so the first Resolve
	// comes after every registration and the Finalize it triggers sees the
	// whole graph. UseModules is called once: every module goes to this call,
	// and observability is the first, so that it stops last.
	app.UseModules(
		telemetry,
		accountModule{api: api, cfg: accountCfg, key: key},
		tenantsModule{api: api},
		&realtimeModule{},
	)

	// 5. Hooks built from a resolved value. The Resolve comes after
	// UseModules: before it, it would finalize the container before the
	// modules registered their services. Nothing here follows the "log"
	// section: change log.level or log.format in the config file and
	// `systemctl reload` (SIGHUP) or app.Reload applies it to this logger and
	// to every logger derived from it. "app" stays static, so a reload that
	// changes app.name reports a restart.
	appCfg, err := app.Resolve[AppConfig]()
	if err != nil {
		return fmt.Errorf("app config: %w", err)
	}
	app.OnStart(func(ctx context.Context) error {
		logger.InfoContext(ctx, "application started", "app", appCfg.Name, "addr", app.Addr().String())
		return nil
	})
	app.OnStop(func(ctx context.Context) error {
		logger.InfoContext(ctx, "application shutting down", "app", appCfg.Name)
		return nil
	})

	// 6. Run. The start phase pings the store, builds and starts the
	// components — the worker and the WebSocket server among them — and runs
	// the start hooks before the App accepts requests. Run blocks until
	// SIGINT/SIGTERM, then drains gracefully within the configured 15s
	// shutdown timeout: the listener, the WebSocket server and the scheduled
	// worker first, then the services, then the store. A second signal during
	// shutdown force-kills the process.
	logger.Info("starting application",
		"app", appCfg.Name,
		"env", appCfg.Environment,
	)

	return app.Run()
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("application error: %v", err)
	}
}
