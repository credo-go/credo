package credo

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/credo-go/credo/config"
	"github.com/credo-go/credo/internal/di"
	internalhealth "github.com/credo-go/credo/internal/health"
)

// appState is the lifecycle state as the state machine stores it: an ordered
// number, so that an atomic load and a comparison (state >= stateStopping)
// decide a transition. [State] is its exported form.
type appState uint32

const (
	// stateBuilding is the initial state. Route and middleware registration is allowed.
	stateBuilding appState = iota

	// stateStarting is the start phase: preparation, the listener bind under
	// managed serving, then the start walk. Shutdown interrupts it.
	stateStarting

	// stateRunning means the start walk succeeded. Under managed serving the
	// server is accepting; after App.Start the App's owner serves it.
	stateRunning

	// stateStopping means the drain in tiers, or the rollback of a failed or
	// interrupted start, is running.
	stateStopping

	// stateStopped means the App has fully stopped.
	stateStopped
)

// public returns the exported State of s.
func (s appState) public() State {
	switch s {
	case stateBuilding:
		return StateBuilding
	case stateStarting:
		return StateStarting
	case stateRunning:
		return StateRunning
	case stateStopping:
		return StateStopping
	case stateStopped:
		return StateStopped
	default:
		return "unknown"
	}
}

// String returns the state's name, the value of its exported State, for
// error text and logs.
func (s appState) String() string {
	return string(s.public())
}

// lifecycleManager owns the App's lifecycle: the state machine, the start
// phase and its interruption, the bound *http.Server, the start and stop
// hooks, and the drain in tiers shared by every Run* entry point, App.Start
// and Shutdown.
//
// It is held by exactly one App and takes what it needs from it as
// lifecycleDeps at construction. The public
// Run/Start/Shutdown/State/Addr/OnStart/OnStop methods on App stay thin
// delegates onto this engine.
type lifecycleManager struct {
	// deps is what the manager takes from its App.
	deps lifecycleDeps

	// state tracks the lifecycle: building → starting → running → stopping → stopped.
	state atomic.Uint32

	// draining reports that the drain or a start rollback has begun. The
	// readiness handler then reports the instance as unready.
	draining atomic.Bool

	// started reports that the start walk completed; it opens the ServeHTTP
	// gate of an App with something to start.
	started atomic.Bool

	// readiness holds the readiness checks of the components that answer
	// Ready, built once when the start walk completes and published by
	// started.
	readiness []internalhealth.ReadinessCheck

	// serverMu protects server, redirectServer, ctx, cancel, requests,
	// cancelRequests, boundAddr and run.
	serverMu sync.Mutex

	// server holds the *http.Server created by serve; nil under App.Start.
	server *http.Server

	// redirectServer holds the optional HTTP→HTTPS redirect server created by
	// serve when WithHTTPRedirect is set. nil when no redirect listener runs.
	redirectServer *http.Server

	// ctx is the session context, created when the start phase opens a
	// session and cancelled when the drain or a rollback begins. Only reload
	// observes it.
	ctx    context.Context
	cancel context.CancelFunc

	// requests is the base context of every request a managed server serves,
	// created with the session: the drain cancels it with
	// ErrShutdownDeadline when its deadline passes with requests running.
	requests       context.Context
	cancelRequests context.CancelCauseFunc

	// deadlineCancelled counts the requests that ended after the drain
	// deadline cancelled their context, for the drain's error.
	deadlineCancelled atomic.Int64

	// boundAddr is the actual address from net.Listener.Addr(). Set after
	// listen succeeds, cleared on shutdown.
	boundAddr net.Addr

	// run is the start phase in progress; nil outside it. It is set with the
	// building → starting claim and cleared after the start phase's final
	// state is stored, so a state read as starting under serverMu always
	// finds it.
	run *startRun

	// frameworkSteps holds the framework's own start work — reading the
	// i18n catalogs — run first in the start walk, before any component.
	frameworkSteps []frameworkStep

	// onStart holds the start hooks, run FIFO after their tier's components.
	onStart []stageHook

	// onStop holds the stop hooks, run LIFO before their tier's components.
	onStop []stageHook
}

// lifecycleDeps is what the lifecycle manager takes from its App. New builds
// it from the App's own groups; where the manager needs App behaviour (the
// preparation, the server build, a reload, a unit's logger) it holds a
// function value.
type lifecycleDeps struct {
	// app is the App the requests' base context names, so that Logger finds
	// it with no per-request cost.
	app *App

	// logger is the App's logger; never nil.
	logger *slog.Logger

	// container holds the components the manager starts and stops.
	container *di.Container

	// config is the App's configuration; a reload signal over one that
	// cannot reload is ignored.
	config RawConfig

	// server is the App's server group: the configuration the server is
	// built from, its timeouts and the reload-signal switch.
	server *appServer

	// reloadSlot is the App's reload slot, which the drain takes and keeps.
	reloadSlot *reloadState

	// prep is the App's preparation group, whose lock bootstrap shutdown takes
	// to freeze registration.
	prep *appPrep

	// componentLogger returns the logger of the unit name: the App's with
	// component=<name>, derived once.
	componentLogger func(name string) *slog.Logger

	// prepare returns the App's preparation, running it on first call.
	prepare func(entry string) *preparation

	// newServer builds the *http.Server that serves the App.
	newServer func() *http.Server

	// features lists the enabled HTTP features for the start log.
	features func() []string

	// startNotices logs what a start has to say about registrations that
	// take no effect, once the App has entered running.
	startNotices func()

	// teardownNotices logs what the drain has to say about the values the
	// App leaves open, once the container's teardown has begun and before
	// anything stops.
	teardownNotices func()

	// reload runs App.Reload for a reload signal.
	reload func(ctx context.Context) error
}

// frameworkStep is start work a framework feature registered: a failure is
// a start failure reported under name.
type frameworkStep struct {
	name string
	fn   func(ctx context.Context) error
}

// addFrameworkStep adds start work of a framework feature. Registration is
// sequential, so it needs no lock.
func (lm *lifecycleManager) addFrameworkStep(name string, fn func(ctx context.Context) error) {
	lm.frameworkSteps = append(lm.frameworkSteps, frameworkStep{name: name, fn: fn})
}

// stageHook is a start or stop hook: an anonymous component of a tier.
type stageHook struct {
	// index is the hook's registration index among hooks of its kind.
	index int
	tier  Tier
	fn    func(ctx context.Context) error
}

// currentState returns the current lifecycle state.
func (lm *lifecycleManager) currentState() appState {
	return appState(lm.state.Load())
}

// tcpListen binds a TCP listener on the server's configured address.
func tcpListen(srv *http.Server) (net.Listener, error) {
	return net.Listen("tcp", srv.Addr)
}

// plainServe serves plaintext HTTP on l.
func plainServe(srv *http.Server, l net.Listener) error {
	return srv.Serve(l)
}

// resolveTLSConfig returns the effective *tls.Config to serve with, or nil for
// plaintext. Precedence: WithTLSConfig > WithTLSFiles / server.tls.* > plaintext.
// All TLS validation lives here so it runs at preflight (Phase 2 of serve) and a
// failure rolls the lifecycle back to building, exactly like a listen error.
func (app *App) resolveTLSConfig() (*tls.Config, error) {
	// Highest precedence: a caller-supplied *tls.Config (WithTLSConfig). Because
	// the option records that it was set, an explicit nil is a fail-fast misuse
	// error rather than a silent fall through to the lower-precedence sources.
	if app.tlsConfigSet {
		if app.tlsConfig == nil {
			return nil, errors.New("WithTLSConfig given a nil *tls.Config")
		}
		// Clone it so we validate and serve a snapshot — the caller's live
		// pointer is never bound to the runtime server, and later caller
		// mutations do not affect serving.
		cfg := app.tlsConfig.Clone()
		// Mirror net/http (*Server).ServeTLS's configHasCert check
		// (Go 1.26 net/http/server.go): any of these three is a valid source.
		if len(cfg.Certificates) == 0 && cfg.GetCertificate == nil && cfg.GetConfigForClient == nil {
			return nil, errors.New("WithTLSConfig has no certificate source (set Certificates, GetCertificate, or GetConfigForClient)")
		}
		return cfg, nil
	}

	// File-based TLS, from WithTLSFiles or the server.tls.* config keys (already
	// merged in New, WithTLSFiles winning). Both paths required, or neither.
	cf, kf := app.serverCfg.TLS.CertFile, app.serverCfg.TLS.KeyFile

	// WithTLSFiles was called explicitly: empty paths are a misuse error, not a
	// silent fall through to plaintext — symmetric with the cert-source check
	// above and the partial-pair guard below.
	if app.tlsFilesSet && (cf == "" || kf == "") {
		return nil, fmt.Errorf("WithTLSFiles given an empty cert or key path (cert=%q key=%q)", cf, kf)
	}

	switch {
	case cf == "" && kf == "":
		return nil, nil // plaintext
	case cf == "" || kf == "":
		return nil, fmt.Errorf("TLS requires both cert_file and key_file (cert=%q key=%q)", cf, kf)
	}
	// Load the initial pair now so startup fails fast exactly as before, but
	// serve it through GetCertificate + an atomic pointer so a change on disk
	// rotates it without touching the running server (tls_rotation.go).
	if err := app.tlsFiles.load(cf, kf, app.logger); err != nil {
		return nil, err
	}
	return &tls.Config{GetCertificate: app.tlsFiles.getCertificate}, nil
}

// serveFuncs builds the (preflight, serveFn) pair shared by Run and RunContext.
// Preflight resolves the TLS config once — before stateRunning, so an invalid
// certificate fails fast and rolls back to building. serveFn then serves HTTPS
// with that resolved config when TLS is configured, or plaintext otherwise.
// ServeTLS reuses srv.TLSConfig rather than reading the files again; the
// file-based sources re-read them when they change on disk (tls_rotation.go).
func (app *App) serveFuncs() (func() error, func(*http.Server, net.Listener) error) {
	var cfg *tls.Config
	preflight := func() error {
		c, err := app.resolveTLSConfig()
		if err != nil {
			return err
		}
		if c == nil && app.httpRedirectAddr != "" {
			return errors.New("WithHTTPRedirect requires TLS (set WithTLSFiles, WithTLSConfig, or server.tls.*)")
		}
		cfg = c
		return nil
	}
	serveFn := func(srv *http.Server, l net.Listener) error {
		if cfg != nil {
			// Assigned after buildServer, so the resolved TLS chain also
			// overrides anything a WithHTTPServer callback put here. With no
			// Credo TLS source the server is served plaintext by Serve, which
			// ignores TLSConfig — a callback can never upgrade the listener.
			srv.TLSConfig = cfg
			return srv.ServeTLS(l, "", "")
		}
		return srv.Serve(l)
	}
	return preflight, serveFn
}

// httpRedirectHandler returns a handler that permanently redirects every request
// to its HTTPS equivalent. It reuses the request host (its port stripped) and
// appends httpsPort unless that is empty or 443. GET and HEAD get 301; other
// methods get 308 so the method and body survive the redirect. Used by the
// optional WithHTTPRedirect listener.
func httpRedirectHandler(httpsPort string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		target := "https://" + host
		if httpsPort != "" && httpsPort != "443" {
			target += ":" + httpsPort
		}
		target += r.URL.RequestURI()

		code := http.StatusMovedPermanently // 301 for GET/HEAD
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			code = http.StatusPermanentRedirect // 308 preserves method and body
		}
		http.Redirect(w, r, target, code) //nolint:gosec // HTTP-to-HTTPS redirect intentionally preserves the request host.
	})
}

// runSignal runs a context-aware run function under SIGINT/SIGTERM handling,
// plus SIGHUP-triggered reloads on platforms that have it (see reloadSignals).
//
// The signal handler — not the run function — decides when to reset signal
// delivery and trigger shutdown. When the first signal arrives, stop() runs
// *before* the drain begins, so a second signal falls through to Go's default
// handler and force-kills the process (the standard two-stage Ctrl+C UX).
// This is why Run is not a naive `defer stop(); return RunContext(ctx)`
// wrapper: there, stop() would not run until after the drain, swallowing the
// second signal.
func (lm *lifecycleManager) runSignal(run func(context.Context) error) error {
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Reload signals are delivered on a capacity-one channel. It stays
	// subscribed through the drain: a SIGHUP during shutdown is ignored rather
	// than falling through to its default action (terminate).
	hupCh := make(chan os.Signal, 1)
	if sigs := reloadSignals(); len(sigs) > 0 {
		signal.Notify(hupCh, sigs...)
		defer signal.Stop(hupCh)
	}

	return lm.signalLoop(sigCtx.Done(), stop, hupCh, run)
}

// signalLoop is runSignal's event loop, split out so it can be driven with
// plain channels in tests on every platform. termination is the SIGINT/SIGTERM
// signal, resetSignals the NotifyContext stop function, reloads the SIGHUP
// channel.
//
// Reloads run on their own goroutine so this loop always stays responsive to
// termination: a SIGTERM during a long reload starts the drain immediately —
// which cancels the reload's context and then waits for it to return before
// tearing down infrastructure — and the signal reset happens at once, so a
// second signal force-kills as usual. At most one reload runs at a time;
// signals that land while one is in flight coalesce into a single follow-up.
func (lm *lifecycleManager) signalLoop(
	termination <-chan struct{},
	resetSignals func(),
	reloads <-chan os.Signal,
	run func(context.Context) error,
) error {
	// runCtx drives the run function's shutdown; we cancel it ourselves so the
	// drain context derives from Background (no signal cancellation leaks in).
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	errCh := make(chan error, 1)
	go func() { errCh <- run(runCtx) }()

	reloadDone := make(chan struct{}, 1)
	var (
		reloadInFlight bool
		reloadPending  bool
		pendingSignal  os.Signal
	)
	startReload := func(sig os.Signal) {
		reloadInFlight = true
		go func() {
			lm.handleReloadSignal(sig)
			reloadDone <- struct{}{}
		}()
	}

	for {
		select {
		case err := <-errCh:
			// Server returned on its own: a serve error, a startup failure, or a
			// programmatic Shutdown from another goroutine. Nothing to drain here.
			return err
		case <-termination:
			resetSignals() // reset first: a second signal now force-kills the process
			cancelRun()    // trigger the run function's graceful-drain path
			return <-errCh
		case sig := <-reloads:
			if reloadInFlight {
				reloadPending, pendingSignal = true, sig
				continue
			}
			startReload(sig)
		case <-reloadDone:
			reloadInFlight = false
			if reloadPending {
				reloadPending = false
				startReload(pendingSignal)
			}
		}
	}
}

// awaitReloadQuiescence takes the reload slot and keeps it: a reload that was
// in flight when shutdown began has already seen its context cancelled with
// the session, and its OnChange callbacks may still be using internal
// components, so the internal tier waits for it to return. Holding the slot
// afterwards means no later reload can start. If ctx ends first, the reload is
// reported as incomplete and teardown proceeds with the expired context, the
// same contract as an abandoned stop hook.
func (lm *lifecycleManager) awaitReloadQuiescence(ctx context.Context) error {
	token := lm.deps.reloadSlot.token()
	select {
	case token <- struct{}{}:
		return nil
	default:
	}
	select {
	case token <- struct{}{}:
		return nil
	case <-ctx.Done():
		lm.deps.logger.LogAttrs(context.Background(), slog.LevelError,
			"credo: reload still in flight at the shutdown deadline; proceeding with teardown",
			slog.Any("error", ctx.Err()))
		return fmt.Errorf("credo: shutdown: reload still in flight: %w", ctx.Err())
	}
}

// handleReloadSignal runs one signal-triggered reload under the
// WithReloadTimeout budget. Reload does its own success/failure logging; this
// only covers the case where there was nothing to reload (the signal landed
// outside the running state), which is a no-op rather than an error.
//
// Under WithoutReloadSignals the signal is still received here — subscribing
// keeps a stray SIGHUP from falling through to its default action (terminate),
// the same doctrine that keeps the channel subscribed through the drain — but
// it is logged and ignored instead of triggering a reload.
func (lm *lifecycleManager) handleReloadSignal(sig os.Signal) {
	logger := lm.deps.logger
	if lm.deps.server.disableReloadSignals {
		logger.LogAttrs(context.Background(), slog.LevelInfo,
			"credo: reload signal ignored (reload signals disabled)",
			slog.String("signal", sig.String()))
		return
	}
	// A configuration other than *config.Config cannot reload, so the signal
	// is ignored as above, by the type Reload would reject.
	if _, ok := lm.deps.config.(*config.Config); !ok {
		logger.LogAttrs(context.Background(), slog.LevelInfo,
			"credo: reload signal ignored: the configuration cannot reload",
			slog.String("signal", sig.String()),
			slog.String("config_type", fmt.Sprint(reflect.TypeOf(lm.deps.config))))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), lm.deps.server.reloadTimeout())
	defer cancel()
	logger.LogAttrs(ctx, slog.LevelInfo, "credo: reload signal received",
		slog.String("signal", sig.String()))
	if err := lm.deps.reload(ctx); err != nil && lm.currentState() != stateRunning {
		logger.LogAttrs(ctx, slog.LevelWarn, "credo: reload signal ignored",
			slog.String("signal", sig.String()), slog.String("error", err.Error()))
	}
}

// errShutdownNotRunning is returned by initiateShutdown when the running →
// stopping CAS fails (the server is not running). Callers map it to either a
// user-facing error (Shutdown) or a no-op (a drain that lost the race).
var errShutdownNotRunning = errors.New("credo: shutdown: server not running")

// lifecycleContext returns the current session's context, or nil outside a
// session.
func (lm *lifecycleManager) lifecycleContext() context.Context {
	lm.serverMu.Lock()
	defer lm.serverMu.Unlock()
	return lm.ctx
}

// serve contains the shared lifecycle for every serving entry point:
// single-use state claim, preparation (DI finalize, compile, publish),
// optional preflight, listen, the start walk, serve, and graceful drain on
// context cancellation.
//
// State machine: building → starting → running → stopping → stopped
//
//	↘ pre-session failure (preparation/preflight/listen) → building (may run again)
//	↘ pre-session failure after an interruption → rollback → stopped (terminal)
//	↘ start failure or interruption → rollback → stopped (terminal)
//	↘ post-running serve failure → drain → stopped (terminal)
//
// A pre-session failure rolls back to building because nothing has started.
// A preparation failure is stored: returning to building permits bootstrap
// Shutdown, not a retry of the frozen, failed plan. When a shutdown request
// interrupted the start phase before the failure, the App never returns to
// building: the rollback stops what bootstrap built and the failure is
// returned, joined with the rollback's lifecycle error.
//
// ctx interrupts the start phase at whatever point it has reached; after
// running, its cancellation drains. The listener accepts only after the start
// walk: running is stored, then Serve begins.
func (lm *lifecycleManager) serve(
	ctx context.Context,
	label string,
	preflight func() error,
	listen func(*http.Server) (net.Listener, error),
	serveFn func(*http.Server, net.Listener) error,
	redirectAddr string,
) error {
	// Phase 1: claim the start slot. Holding starting keeps a bootstrap
	// Shutdown out while the App is prepared; a Shutdown now interrupts.
	run, err := lm.claimStartSlot(label)
	if err != nil {
		return err
	}
	run.watch(ctx, lm.shutdownTimeout())

	// Phase 1b: prepare — implicit DI finalize, compile, publish. The result is
	// stored once; a failure releases the slot but stays terminal.
	p := lm.deps.prepare(label)
	if p == nil {
		rollbackErr := lm.abortClaim(run)
		return errors.Join(fmt.Errorf("credo: %s: preparation rejected: app is shutting down", label), rollbackErr)
	}
	if p.err != nil {
		rollbackErr := lm.abortClaim(run)
		return errors.Join(fmt.Errorf("credo: %s: %w", label, p.err), rollbackErr)
	}

	// Phase 2: preflight checks that must fail before the start walk (e.g. TLS
	// key-pair load), rolling back to building like a listen error.
	if preflight != nil {
		if err = preflight(); err != nil {
			rollbackErr := lm.abortClaim(run)
			return errors.Join(fmt.Errorf("credo: %s: %w", label, err), rollbackErr)
		}
	}

	// Phase 3: build the server and open the session.
	srv := lm.deps.newServer()
	lm.openSession(srv)

	// Phase 4: obtain the listener. Fail fast before the start walk so a listen
	// error rolls back to building.
	l, err := listen(srv)
	if err != nil {
		lm.closeSession()
		return errors.Join(err, lm.abortClaim(run))
	}
	defer l.Close() // safety net; Serve/ServeTLS close l themselves on return

	lm.serverMu.Lock()
	lm.boundAddr = l.Addr()
	lm.serverMu.Unlock()

	// Phase 4b: optional HTTP→HTTPS redirect listener.
	redirectErrCh, err := lm.startRedirectListener(label, redirectAddr, l.Addr())
	if err != nil {
		lm.closeSession()
		l.Close()
		return errors.Join(err, lm.abortClaim(run))
	}

	// Phase 5: the start walk. The listener is bound, so Addr() is available
	// to Start and start hooks, but nothing accepts until it succeeds.
	if outcome := lm.startWalk(run); outcome != startOK {
		l.Close()
		return lm.endStart(run, outcome, false)
	}

	// Phase 6: serve until something ends the session.
	lm.deps.logger.InfoContext(ctx, "credo: server started",
		"label", label, "addr", l.Addr().String(), "features", lm.deps.features())
	return lm.awaitServe(ctx, label, srv, l, serveFn, redirectErrCh)
}

// claimStartSlot moves building → starting and publishes the start phase.
// An App is single-use — once it has started or shut down it cannot start
// again; callers must create a fresh App.
func (lm *lifecycleManager) claimStartSlot(label string) (*startRun, error) {
	lm.serverMu.Lock()
	if lm.state.CompareAndSwap(uint32(stateBuilding), uint32(stateStarting)) {
		run := newStartRun()
		lm.run = run
		lm.serverMu.Unlock()
		return run, nil
	}
	lm.serverMu.Unlock()
	switch lm.currentState() {
	case stateStopping, stateStopped:
		return nil, fmt.Errorf("credo: %s: app cannot be run after shutdown; create a new App", label)
	default:
		return nil, fmt.Errorf("credo: %s: server already in state %q", label, lm.currentState())
	}
}

// abortClaim ends a start phase that failed before anything started — a
// preparation, preflight or listen failure — returning the App to building.
// When a shutdown request interrupted the start phase first, the App never
// returns to building: the rollback stops what bootstrap built, the App ends
// stopped as the request asked, and the rollback's lifecycle error is
// returned, which a Shutdown waiting on the start phase also receives.
func (lm *lifecycleManager) abortClaim(run *startRun) error {
	if !run.settle() {
		return lm.endStart(run, startInterrupted, false)
	}
	lm.state.CompareAndSwap(uint32(stateStarting), uint32(stateBuilding))
	lm.finishRun(run, nil)
	return nil
}

// finishRun ends the start phase once its final state is stored, waking a
// Shutdown that waits on it.
func (lm *lifecycleManager) finishRun(run *startRun, err error) {
	lm.serverMu.Lock()
	if lm.run == run {
		lm.run = nil
	}
	lm.serverMu.Unlock()
	run.finish(err)
}

// openSession creates the session context and the requests' base context,
// and stores the server, nil under App.Start, made to serve its requests
// under that base. The base names the App, so a request finds the App's
// logger at no cost per request, and its Context needs no adapter.
func (lm *lifecycleManager) openSession(srv *http.Server) {
	appCtx, appCancel := context.WithCancel(context.Background())
	base := context.Background()
	if lm.deps.app != nil {
		base = context.WithValue(base, appKey{}, lm.deps.app)
	}
	requests, cancelRequests := context.WithCancelCause(base)
	if srv != nil {
		serveUnder(srv, requests)
	}
	lm.serverMu.Lock()
	lm.ctx = appCtx
	lm.cancel = appCancel
	lm.requests = requests
	lm.cancelRequests = cancelRequests
	lm.server = srv
	lm.serverMu.Unlock()
}

// serveUnder makes base the parent of every request srv serves, beneath the
// BaseContext a WithHTTPServer callback set, whose values the requests keep:
// cancelling base cancels them with its cause. The App base names is named
// beneath the callback's context too, once per listener.
func serveUnder(srv *http.Server, base context.Context) {
	inner := srv.BaseContext
	if inner == nil {
		srv.BaseContext = func(net.Listener) context.Context { return base }
		return
	}
	srv.BaseContext = func(l net.Listener) context.Context {
		parent := inner(l)
		if parent == nil {
			// net/http panics with its own message for a nil base context.
			return nil
		}
		ctx, cancel := context.WithCancelCause(parent)
		// Released when base ends: the drain cancels it, or the session
		// is cleared once the server has stopped.
		context.AfterFunc(base, func() { cancel(context.Cause(base)) })
		if app := appFrom(base); app != nil {
			return context.WithValue(ctx, appKey{}, app)
		}
		return ctx
	}
}

// closeSession undoes openSession for a pre-session failure: nothing has
// started, so there is nothing to drain.
func (lm *lifecycleManager) closeSession() {
	lm.cancelSession()
	lm.clearSession()
}

// cancelSession cancels the session context: an in-flight reload stops.
func (lm *lifecycleManager) cancelSession() {
	lm.serverMu.Lock()
	cancel := lm.cancel
	lm.serverMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// clearSession releases the session references. The App is single-use, so
// nothing reads them after stopped; dropping them lets the closed server and
// cancelled context be collected.
func (lm *lifecycleManager) clearSession() {
	lm.serverMu.Lock()
	cancelRequests := lm.cancelRequests
	lm.ctx, lm.cancel, lm.server, lm.redirectServer, lm.boundAddr = nil, nil, nil, nil, nil
	lm.requests, lm.cancelRequests = nil, nil
	lm.serverMu.Unlock()
	if cancelRequests != nil {
		cancelRequests(nil)
	}
}

// The redirect listener answers a request without reading its body, so fixed
// bounds serve every application: how long a connection may take to send its
// request and to take the answer, and how long the drain waits for the
// connections open when it begins.
const (
	redirectTimeout = 10 * time.Second
	redirectDrain   = time.Second
)

func newRedirectServer(httpsPort string, headerTimeout time.Duration) *http.Server {
	if headerTimeout <= 0 || headerTimeout > redirectTimeout {
		headerTimeout = redirectTimeout
	}
	srv := &http.Server{
		Handler:           httpRedirectHandler(httpsPort),
		ReadHeaderTimeout: headerTimeout,
		ReadTimeout:       redirectTimeout,
		WriteTimeout:      redirectTimeout,
	}
	// One redirect per connection: its client goes on to the HTTPS server.
	srv.SetKeepAlivesEnabled(false)
	return srv
}

// startRedirectListener binds and serves the optional HTTP→HTTPS redirect
// listener (WithHTTPRedirect). Bind fails fast like the main listener — the
// caller rolls back to building. The redirect target reuses the main
// listener's (HTTPS) port. ServeContext passes an empty redirectAddr, so it
// stays redirect-exempt.
//
// The returned channel stays nil when no redirect listener runs; a nil channel
// never fires in awaitServe's select. When the listener does run, a runtime
// Serve failure (anything but the ErrServerClosed of a graceful drain) is
// reported on it and handled like a main serve failure: the operator opted
// into the redirect, so its silent loss must not leave the app reporting
// healthy.
func (lm *lifecycleManager) startRedirectListener(label, redirectAddr string, mainAddr net.Addr) (chan error, error) {
	if redirectAddr == "" {
		return nil, nil
	}
	rl, err := net.Listen("tcp", redirectAddr)
	if err != nil {
		return nil, fmt.Errorf("credo: %s: HTTP redirect listen on %q: %w", label, redirectAddr, err)
	}
	_, httpsPort, _ := net.SplitHostPort(mainAddr.String())
	rsrv := newRedirectServer(httpsPort, lm.deps.server.serverCfg.ReadHeaderTimeout)
	rsrv.ErrorLog = newServerErrorLog(lm.deps.logger)
	lm.serverMu.Lock()
	serveUnder(rsrv, lm.requests)
	lm.redirectServer = rsrv
	lm.serverMu.Unlock()
	redirectErrCh := make(chan error, 1)
	go func() {
		if rserveErr := rsrv.Serve(rl); rserveErr != nil && !errors.Is(rserveErr, http.ErrServerClosed) {
			redirectErrCh <- rserveErr
		}
	}()
	return redirectErrCh, nil
}

// awaitServe runs serveFn and blocks until the session ends: a serve failure,
// a redirect-listener failure, or caller cancellation. IsRunning() is true on
// entry.
func (lm *lifecycleManager) awaitServe(
	ctx context.Context,
	label string,
	srv *http.Server,
	l net.Listener,
	serveFn func(*http.Server, net.Listener) error,
	redirectErrCh chan error,
) error {
	serveErrCh := make(chan error, 1)
	go func() { serveErrCh <- serveFn(srv, l) }()

	select {
	case serveErr := <-serveErrCh:
		// Serve returned without us triggering shutdown. ErrServerClosed means
		// a programmatic Shutdown (from another goroutine) owns the drain and
		// the state transition — report graceful.
		if errors.Is(serveErr, http.ErrServerClosed) {
			return nil
		}
		// A real serve failure on a running app is a terminal session failure
		// (ADR-006): run the same teardown as a graceful shutdown, then report
		// the serve error. initiateShutdown's running → stopping CAS claims
		// ownership against a racing programmatic Shutdown; if it lost the race
		// (errShutdownNotRunning), that caller owns the drain and we report only
		// the serve error.
		drainCtx, drainCancel := context.WithTimeout(context.Background(), lm.shutdownTimeout())
		teardownErr := lm.initiateShutdown(drainCtx)
		drainCancel()
		if teardownErr != nil && !errors.Is(teardownErr, errShutdownNotRunning) {
			return errors.Join(serveErr, teardownErr)
		}
		return serveErr
	case redirectErr := <-redirectErrCh:
		// The redirect listener died at runtime. Handle it like a main serve
		// failure (ADR-006 terminal session failure): drain — which stops the
		// main server — and report the redirect error. The running → stopping
		// CAS in initiateShutdown guards against a racing programmatic Shutdown;
		// draining serveErrCh lets the main serve goroutine unwind.
		drainCtx, drainCancel := context.WithTimeout(context.Background(), lm.shutdownTimeout())
		teardownErr := lm.initiateShutdown(drainCtx)
		drainCancel()
		<-serveErrCh
		redirectFail := fmt.Errorf("credo: %s: HTTP redirect server failed: %w", label, redirectErr)
		if teardownErr != nil && !errors.Is(teardownErr, errShutdownNotRunning) {
			return errors.Join(redirectFail, teardownErr)
		}
		return redirectFail
	case <-ctx.Done():
		// Caller cancelled (or a signal, via runSignal). We own the drain. The
		// drain context drops the trigger's cancellation but keeps its values
		// and carries the configured shutdown deadline.
		drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lm.shutdownTimeout())
		defer cancel()
		shutErr := lm.initiateShutdown(drainCtx)
		<-serveErrCh // Serve unwinds once initiateShutdown closes the server.
		if errors.Is(shutErr, errShutdownNotRunning) {
			// A programmatic Shutdown raced us and owns the result.
			return nil
		}
		return shutErr
	}
}

// initiateShutdown is the CAS-guarded entry to the shared drain sequence. The
// running → stopping CAS is the sole source of truth for shutdown-once:
// concurrent callers (a cancelled context, a serve failure, and a programmatic
// Shutdown racing each other) cannot run the sequence twice. The loser receives
// errShutdownNotRunning.
func (lm *lifecycleManager) initiateShutdown(ctx context.Context) error {
	if !lm.state.CompareAndSwap(uint32(stateRunning), uint32(stateStopping)) {
		return errShutdownNotRunning
	}
	return lm.drain(ctx)
}

// initiateBootstrapShutdown is the counterpart of claimStartSlot for an App
// that was never run: the building → stopping CAS picks exactly one owner
// between a concurrent start and Shutdown. At admission it closes HTTP
// registration (frozen) and DI writes (container.Freeze, a validation-free
// freeze that neither finalizes nor enters closing), waiting for any
// preparation in flight so no handler is published afterwards. It then runs
// the shared drain with no managed server. The bool reports whether the CAS
// was won; false means the App was in some other state.
func (lm *lifecycleManager) initiateBootstrapShutdown(ctx context.Context) (bool, error) {
	if !lm.state.CompareAndSwap(uint32(stateBuilding), uint32(stateStopping)) {
		return false, nil
	}
	prep := lm.deps.prep
	prep.prepMu.Lock()
	prep.frozen.Store(true)
	lm.deps.container.Freeze()
	prep.prepMu.Unlock()
	return true, lm.drain(ctx)
}

// drain runs the teardown shared by graceful Shutdown, context cancellation,
// a runtime serve failure, and bootstrap Shutdown of a never-run App:
//
//  1. mark unready and cancel the session context (an in-flight reload stops);
//  2. concurrently, the HTTP drain (redirect before main) and the ingress
//     tier — ingress stop hooks LIFO, then ingress components;
//  3. wait for an in-flight reload, keeping the reload slot;
//  4. the internal tier — internal stop hooks LIFO, then the container
//     enters closing and stops internal components in reverse dependency
//     order;
//  5. release the session and store stopped.
//
// One deadline, ctx's, is spent in order across the steps; the HTTP drain ends
// after three quarters of it (see requestShare). The caller must
// have moved the state to stopping, so drain runs exactly once.
func (lm *lifecycleManager) drain(ctx context.Context) error {
	lm.draining.Store(true)
	lm.cancelSession()

	lm.serverMu.Lock()
	srv := lm.server
	redirectSrv := lm.redirectServer
	cancelRequests := lm.cancelRequests
	lm.serverMu.Unlock()

	report := &lifecycleReport{}
	httpErr, reloadErr := lm.stopTiers(ctx, nil, nil, report, func() error {
		return lm.drainHTTPServers(ctx, redirectSrv, srv, cancelRequests)
	})

	lm.clearSession()
	lm.state.Store(uint32(stateStopped))
	return errors.Join(httpErr, reloadErr, report.err())
}

// stopTiers is the teardown of the components, shared by the drain and the
// rollback of a start: the ingress tier beside httpDrain (nil for a rollback
// or bootstrap teardown, which have no server to drain), the reload barrier,
// then the internal tier. excluded are the components whose Start failed and
// stuck those whose Start was abandoned; neither is shut down, and the
// latter keep their dependencies open. Component and stop-hook outcomes go
// to report.
func (lm *lifecycleManager) stopTiers(
	ctx context.Context,
	excluded, stuck []*di.Unit,
	report *lifecycleReport,
	httpDrain func() error,
) (httpErr, reloadErr error) {
	c := lm.deps.container
	if err := c.BeginTeardown(excluded, stuck); err != nil {
		// The container was already torn down: nothing of it remains to stop.
		lm.deps.logger.LogAttrs(context.Background(), slog.LevelDebug, "credo: teardown already ran",
			slog.Any("error", err))
	} else {
		lm.deps.teardownNotices()
	}

	var wg sync.WaitGroup
	if httpDrain != nil {
		wg.Go(func() { httpErr = httpDrain() })
	}
	lm.runStopHooks(ctx, TierIngress, report)
	c.StopTier(ctx, di.TierIngress)
	wg.Wait()

	// Wait for a reload that overlapped the shutdown: its context was
	// cancelled with the session and its callbacks may still use internal
	// components. The slot stays held so no later reload can start.
	reloadErr = lm.awaitReloadQuiescence(ctx)

	lm.runStopHooks(ctx, TierInternal, report)
	c.StopTier(ctx, di.TierInternal)
	if teardown := c.TeardownReport(ctx); teardown != nil {
		report.addShutdown(teardown)
	}
	return httpErr, reloadErr
}

// shutdownGrace is how long the drain waits at most, once it has cancelled the
// requests still running when their share of the deadline ends, for their
// handlers to return before it closes their connections. A constant: an option
// would be a second deadline inside the first.
const shutdownGrace = time.Second

// requestShare returns when the HTTP drain ends the requests still running:
// once three quarters of the time left until deadline are spent. How long a
// request runs is its client's choice, so without a share one slow client
// decides that no internal component is stopped.
func requestShare(deadline time.Time) time.Time {
	left := time.Until(deadline)
	return deadline.Add(-left / 4)
}

// drainHTTPServers shuts the redirect server down before the main server, so
// clients are not redirected to a main listener that has already stopped
// accepting connections. When the requests' share of ctx's deadline ends with
// requests still running, it ends them (see endRequests); a ctx without a
// deadline has no share, and its cancellation ends them.
func (lm *lifecycleManager) drainHTTPServers(
	ctx context.Context, redirectSrv, srv *http.Server, cancelRequests context.CancelCauseFunc,
) error {
	grace := shutdownGrace
	if deadline, ok := ctx.Deadline(); ok {
		share := requestShare(deadline)
		// The grace is spent from what the share leaves, half of it at most.
		if rest := deadline.Sub(share) / 2; rest > 0 {
			grace = min(grace, rest)
		}
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, share)
		defer stop()
	}

	if redirectSrv != nil {
		// A client that stalls here holds nothing worth waiting for: closing
		// its connection is no failure of the drain.
		redirectCtx, stop := context.WithTimeout(ctx, redirectDrain)
		if err := redirectSrv.Shutdown(redirectCtx); err != nil {
			_ = redirectSrv.Close()
		}
		stop()
	}
	if srv == nil {
		return nil
	}
	err := srv.Shutdown(ctx)
	if err == nil {
		return nil
	}
	err = fmt.Errorf("credo: server drain: %w", err)
	if cancelRequests == nil {
		return err
	}
	return errors.Join(err, lm.endRequests(cancelRequests, srv, grace))
}

// endRequests ends the requests that outlived their share of the drain: it
// cancels their contexts with ErrShutdownDeadline, so a handler can roll back
// and return, waits grace for the handlers, then closes the connections still
// active. The server is already shut down, so a second Shutdown only waits for
// its connections to go idle.
func (lm *lifecycleManager) endRequests(
	cancelRequests context.CancelCauseFunc, srv *http.Server, grace time.Duration,
) error {
	cancelRequests(ErrShutdownDeadline)
	graceCtx, stop := context.WithTimeout(context.Background(), grace)
	defer stop()
	closed := false
	if err := srv.Shutdown(graceCtx); errors.Is(err, context.DeadlineExceeded) {
		_ = srv.Close()
		closed = true
	}

	var what []string
	switch n := lm.deadlineCancelled.Load(); n {
	case 0:
	case 1:
		what = append(what, "1 request cancelled")
	default:
		what = append(what, fmt.Sprintf("%d requests cancelled", n))
	}
	if closed {
		what = append(what, fmt.Sprintf("connections still active were closed after the %v grace", grace.Round(time.Millisecond)))
	}
	if len(what) == 0 {
		what = append(what, "every request returned within the grace")
	}
	return fmt.Errorf("%w: %s; give the drain a longer WithShutdownTimeout, three quarters of which requests have, "+
		"or return from a handler once its context ends", ErrShutdownDeadline, strings.Join(what, "; "))
}

// shutdownTimeout returns the configured graceful-shutdown budget, falling
// back to the default if unset.
func (lm *lifecycleManager) shutdownTimeout() time.Duration {
	if t := lm.deps.server.serverCfg.ShutdownTimeout; t > 0 {
		return t
	}
	return defaultShutdownTimeout
}
