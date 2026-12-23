package credo

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	internalpattern "github.com/credo-go/credo/internal/pattern"
	"github.com/credo-go/credo/internal/radix"
	"github.com/credo-go/credo/internal/wirepath"
)

const methodQuery = "QUERY"

// routeHandler is the payload the radix tree stores for every endpoint.
// Credo routes carry route/handler/compiled; the endpoints of an [App.Mount]
// carry the mount's route and the mounted handler, which runs as the leaf of
// a chain compiled as a route's is.
type routeHandler struct {
	route    *Route
	handler  Handler
	compiled Handler // precompiled: group parent chain + route.middlewares + handler

	// mounted is the stdlib handler for Mount-registered endpoints; nil for
	// regular Credo routes.
	mounted http.Handler

	// srcLoc is the user call site that registered this endpoint, captured at
	// registration. It feeds RouteInfo.RegisteredAt and the two-location
	// duplicate-route panic.
	srcLoc sourceLocation
}

// compile builds the pre-routing chain: preRoutingMW[0] → ... →
// preRoutingMW[n] → dispatch, and precompiles per-route middleware chains,
// which carry the routed tier (the root group's middleware). It runs exactly once, under
// prepare, after registration was frozen. The framework stages around the
// chain — request ID, access log, decompression, compression, error and
// panic handling — belong to the request executor (see App.execute), not to
// the chain.
func (app *App) compile() Handler {
	// Sort host entries by specificity (most specific first).
	slices.SortStableFunc(app.hosts, compareHostEntries)

	// Precompile route chains for the default mux.
	app.compileRoutes(app.mux)

	// Precompile route chains for each host mux.
	for _, h := range app.hosts {
		app.compileRoutes(h.mux)
	}

	app.compileProbes()

	// Build the pre-routing chain.
	var handler Handler = app.dispatch
	for i := len(app.preRoutingMW) - 1; i >= 0; i-- {
		handler = app.preRoutingMW[i](handler)
	}
	return handler
}

// compileRoutes precompiles per-route middleware chains for a given mux.
// Each route handler is wrapped: leaf → route MW → group MW, the root
// group's — the routed tier — outermost. A mount's
// payload is compiled the same way around the mounted handler; it is
// inserted once per forwarded method, and compiled once.
func (app *App) compileRoutes(m *mux) {
	for _, rh := range m.handlers {
		if rh.compiled != nil {
			continue
		}
		// Capture the leaf handler BEFORE clearing rh.handler.
		leafHandler := rh.handler
		if rh.mounted != nil {
			leafHandler = mountLeaf(rh.mounted)
		}
		if rh.route.method == methodQuery {
			handler := leafHandler
			leafHandler = func(c *Context) error {
				if err := requireQueryContentType(c); err != nil {
					return err
				}
				return handler(c)
			}
		}
		compiled := leafHandler
		for i := len(rh.route.middlewares) - 1; i >= 0; i-- {
			compiled = rh.route.middlewares[i](compiled)
		}
		// Collect group middleware from the parent chain at compile
		// time: the route's own group wraps innermost, the root group
		// outermost — so execution order is parent before child, the
		// same model the meta snapshot uses.
		for g := rh.route.parent; g != nil; g = g.parent {
			for i := len(g.mws) - 1; i >= 0; i-- {
				compiled = g.mws[i](compiled)
			}
		}
		rh.compiled = compiled
		rh.handler = nil
		rh.route.seal()
	}
}

// dispatch performs the radix tree lookup and executes the matched handler
// with group and route middleware.
func (app *App) dispatch(c *Context) error {
	r := c.request.Request

	// Host matching: select the appropriate mux.
	entry, hostParams := app.matchHost(r.Host)
	m := app.mux
	if entry != nil {
		m = entry.mux
	}

	// Get or create RouteContext.
	rctx := getRouteContext(r)
	pooled := false
	if rctx == nil {
		rctx = m.pool.get()
		rctx.Reset()
		pooled = true
	}
	defer func() {
		if pooled {
			m.pool.put(rctx)
		}
	}()

	rctx.RouteMethod = r.Method

	// Use RoutePath if set (by mounted sub-routers), otherwise the canonical
	// form of the wire path: escapes of reserved characters stay ("%2F" is
	// not a segment boundary, "%3B" is not ";"), every other escape is decoded
	// so that "/caf%C3%A9", "/caf%c3%a9" and "/%63af%C3%A9" all meet the
	// registered static text "/café", and the tree decodes each captured value
	// exactly once (see internal/wirepath and internal/radix). A path without
	// escapes is used as is.
	path := rctx.RoutePath
	if path == "" {
		path = r.URL.EscapedPath()
		if canonical := wirepath.Canonical(path); canonical != path {
			path = canonical
			rctx.RoutePath = canonical
			rctx.Canonical = true
		}
	}

	// Look up the method's bit flag. An unknown method (not registered
	// in the radix method map) means no routes can possibly match,
	// so treat it as not found rather than method-not-allowed.
	method, ok := radix.LookupMethod(r.Method)
	if !ok {
		return app.resolveStatusHandler(c, http.StatusNotFound)
	}

	rh, found := m.tree.FindRoute(rctx, method, path)

	if found {
		if rh.mounted == nil {
			// Start from an empty parameter set.
			c.request.resetRouteParams()

			// Copy params from radix RouteContext into credo Context. The
			// matched endpoint named the positional captures, so Keys and
			// Values line up here.
			for i, key := range rctx.Params.Keys {
				if i < len(rctx.Params.Values) {
					c.request.addRouteParam(key, rctx.Params.Values[i])
				}
			}

			// Inject host parameters.
			for k, v := range hostParams {
				c.request.addRouteParam(k, v)
			}

			c.request.encodedSlash = rctx.EncodedSlash
			c.route = rh.route

			return rh.compiled(c)
		}

		// A mount: its route and chain, the mounted handler as the leaf. The
		// handler reads the mount's captures from the RouteContext: a pooled
		// one is handed to it through the Context, and released with the
		// dispatch.
		c.request.resetRouteParams()
		c.route = rh.route
		if pooled {
			c.mountRouteCtx = rctx
			defer func() { c.mountRouteCtx = nil }()
		}
		return rh.compiled(c)
	}

	if rctx.MethodNotAllowed {
		if allowed := rctx.MethodsAllowed(); allowed != 0 {
			methods := radix.MethodTypToString(allowed)
			c.response.Header().Set("Allow", strings.Join(methods, ", "))
		}
		return app.resolveStatusHandler(c, http.StatusMethodNotAllowed)
	}

	// A parameter candidate that is not valid percent-encoded UTF-8 is a
	// malformed request, not a missing route: 400 before the redirect probe.
	if rctx.InvalidCapture {
		return NewHTTPError(http.StatusBadRequest, codeInvalidPathEncoding)
	}

	// Trailing slash redirect: probe the alternate path (slash toggled).
	if app.redirectTrailingSlash && r.Method != http.MethodConnect {
		altPath := trailingSlashAlternate(path)
		if altPath != "" {
			probeCtx := m.pool.get()
			probeCtx.Reset()
			_, altFound := m.tree.FindRoute(probeCtx, method, altPath)
			m.pool.put(probeCtx)
			if altFound {
				return app.redirectTrailingSlash301or308(c, r, altPath)
			}
		}
	}

	return app.resolveStatusHandler(c, http.StatusNotFound)
}

func requireQueryContentType(c *Context) error {
	if strings.TrimSpace(c.request.Header.Get("Content-Type")) == "" {
		return NewHTTPError(http.StatusBadRequest, codeContentTypeRequired)
	}
	return nil
}

// trailingSlashAlternate returns the path with the trailing slash toggled.
// Returns "" when no meaningful alternate exists (the root path "/" cannot
// be stripped to an empty string).
func trailingSlashAlternate(path string) string {
	if path == "/" {
		return ""
	}
	if path[len(path)-1] == '/' {
		return path[:len(path)-1]
	}
	return path + "/"
}

// redirectTrailingSlash301or308 issues a redirect to altPath, preserving the
// query string. GET/HEAD → 301; other methods → 308 (method preserved).
func (app *App) redirectTrailingSlash301or308(c *Context, r *http.Request, altPath string) error {
	code := http.StatusMovedPermanently // 301
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		code = http.StatusPermanentRedirect // 308
	}
	// altPath is canonical (see dispatch); the Location header carries
	// the wire spelling.
	loc := wirepath.Escape(altPath)
	if r.URL.RawQuery != "" {
		loc += "?" + r.URL.RawQuery
	}
	return c.response.Redirect(code, loc)
}

// resolveStatusHandler looks for a custom app-level status handler,
// falling back to sentinel errors.
func (app *App) resolveStatusHandler(c *Context, code int) error {
	if app.debug {
		app.notePreflightRefused(c, code)
	}
	if app.statusHandlers != nil {
		if h, ok := app.statusHandlers[code]; ok {
			return h(c)
		}
	}
	switch code {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusMethodNotAllowed:
		return ErrMethodNotAllowed
	default:
		return NewHTTPError(code)
	}
}

// preflightRefusedMessage is the debug-mode record of a CORS preflight the
// router itself refused.
const preflightRefusedMessage = "credo: the router refused a CORS preflight that no middleware answered. " +
	"The routed tier (app.Middleware, a group's or a route's middleware) does not run for the router's own 404 and 405, " +
	"so CORS registered there never sees a preflight no route serves. " +
	"Register it before routing: app.PreRouting(middleware.CORS(...))"

// notePreflightRefused reports, in debug mode and once per App, a CORS
// preflight that reached the router's own 404 or 405: an OPTIONS request with
// Origin and Access-Control-Request-Method that no route serves and no
// pre-routing middleware answered. The usual cause is CORS registered on the
// routed tier, which adds its headers to a matched GET and never runs for a
// preflight, while the browser reports only that the preflight failed.
//
// The router cannot tell that App from one that has no CORS on purpose, and
// any outside client can send a preflight, so the record is a debug-mode one.
// It is written before a custom status handler runs: a handler does not
// suppress it.
func (app *App) notePreflightRefused(c *Context, code int) {
	r := c.request.Request
	if r.Method != http.MethodOptions || r.Header.Get("Origin") == "" ||
		r.Header.Get("Access-Control-Request-Method") == "" {
		return
	}
	if !app.preflightRefusedReported.CompareAndSwap(false, true) {
		return
	}
	c.baseLogger().LogAttrs(c.head, slog.LevelWarn, preflightRefusedMessage,
		slog.String("path", r.URL.Path), slog.Int("status", code))
}

// addRoute creates a Route owned by group g and inserts a routeHandler
// into g's mux (the default app.mux when g.mux is nil). The pattern must
// already include the group prefix; callers join it. Group middleware is
// not captured here — compileRoutes collects it from the parent chain.
func (app *App) addRoute(method, pattern string, h Handler, g *Group) *Route {
	app.checkFrozen("App." + method)
	if h == nil {
		panic(fmt.Sprintf("credo: nil handler for %s %s", method, pattern))
	}
	app.validateParamNamespace(g.hostPattern, pattern)
	route := &Route{
		method:      method,
		pattern:     pattern,
		handler:     h,
		parent:      g,
		registrar:   app,
		hostPattern: g.hostPattern,
	}

	rh := &routeHandler{route: route, handler: h, srcLoc: callerLocation()}
	route.srcLoc = rh.srcLoc
	m := g.mux
	if m == nil {
		m = app.mux
	}
	m.insert(method, pattern, rh)
	return route
}

// addGetRoute registers a GET route plus its auto-generated HEAD twin.
// Every GET registration path (Group.GET — which App.GET delegates to —
// Static, File) funnels through here so the twin-wiring logic lives in
// exactly one place.
func (app *App) addGetRoute(pattern string, h Handler, g *Group) *Route {
	route := app.addRoute("GET", pattern, h, g)
	if headRoute := app.addHeadRoute(pattern, h, g); headRoute != nil {
		route.headTwin = headRoute
	}
	return route
}

// addHeadRoute registers an auto-generated HEAD handler for a GET route.
// The HEAD handler discards the response body. Returns the registered Route
// so the caller can attach it as the GET route's headTwin, which makes
// subsequent Middleware/SetMeta calls propagate to HEAD automatically.
//
// Returns nil when an explicit HEAD route already exists for this pattern;
// the conflict is silent (the explicit route wins). Callers must nil-check
// before assigning to headTwin.
//
// The pattern is not re-validated against host parameters because every
// caller registers the matching GET route via addRoute first, which already
// runs that check.
func (app *App) addHeadRoute(pattern string, h Handler, g *Group) *Route {
	headHandler := func(ctx *Context) error {
		orig := ctx.response.ResponseWriter
		ctx.response.ResponseWriter = &discardBodyWriter{ResponseWriter: orig}
		defer func() { ctx.response.ResponseWriter = orig }()
		return h(ctx)
	}

	route := &Route{
		method:      "HEAD",
		pattern:     pattern,
		handler:     headHandler,
		parent:      g,
		registrar:   app,
		hostPattern: g.hostPattern,
		autoHead:    true,
	}

	rh := &routeHandler{route: route, handler: headHandler, srcLoc: callerLocation()}
	route.srcLoc = rh.srcLoc
	m := g.mux
	if m == nil {
		m = app.mux
	}
	if !m.tryInsert("HEAD", pattern, rh, true) {
		return nil
	}
	return route
}

func (app *App) validateParamNamespace(hostPattern, pattern string) {
	if hostPattern == "" {
		return
	}

	hostKeys := app.hostParamKeys(hostPattern)
	if len(hostKeys) == 0 {
		return
	}

	hostSet := make(map[string]struct{}, len(hostKeys))
	for _, key := range hostKeys {
		hostSet[key] = struct{}{}
	}

	for _, key := range internalpattern.ParamNames(pattern) {
		if _, ok := hostSet[key]; ok {
			panic(fmt.Sprintf("credo: route parameter %q conflicts with host parameter on host %q for pattern %q", key, hostPattern, pattern))
		}
	}
}

// discardBodyWriter wraps an http.ResponseWriter and discards Write calls.
// Used for HEAD auto-handling.
type discardBodyWriter struct {
	http.ResponseWriter
}

func (w *discardBodyWriter) Write(b []byte) (int, error) {
	return len(b), nil
}

// Unwrap returns the underlying ResponseWriter so [http.ResponseController]
// can reach optional interfaces (Flusher, Hijacker) through the wrapper.
func (w *discardBodyWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Mount attaches another http.Handler as a sub-router under the given pattern.
// The sub-router receives the remainder of the URL path.
//
// The pattern may carry parameters ("/t/{tenant}", "/v/{major}.{minor}",
// "/y/{year:[0-9]{4}}"). The handler then receives the path below the matched
// prefix, and each parameter of the prefix as a path value: a stdlib handler
// reads it with r.PathValue("tenant"), a mounted Credo app with
// c.Request().PathValue("tenant") — [Request.RouteParam] returns that app's
// own route parameters only. Path values the request already carried are
// kept; a name used again holds the value of the prefix closest to the
// handler. A catch-all parameter is not a prefix: it consumes the rest of the
// path, so the handler would always be handed "/". The name _mount is
// reserved: the mount captures the rest of the path under it.
//
// Method scope: the mounted handler is registered for all standard HTTP
// methods except CONNECT and TRACE, which are excluded deliberately
// (CONNECT is a proxy mechanism; TRACE enables cross-site tracing).
// Requests using them receive 405 Method Not Allowed.
//
// A mount is a route: a request it matches has a [RouteInfo] of kind mount
// whose pattern is the mount's prefix, with the App's meta and no name or
// method, so [Context.HasRoute] is true for it and its access record names
// the prefix.
// The route carries none of the prefix's parameters: they reach the mounted
// handler as path values, so a routed middleware on a parametric mount reads
// none through [Request.RouteParam].
//
// Middleware scope: the mounted handler runs inside the routed tier
// ([App.Middleware]), after [App.PreRouting] and the framework features that
// wrap every request, through a chain compiled as a route's is. A mount
// belongs to no group and has no route value of its own, so group and route
// middleware do not apply to it. Authentication registered with
// App.Middleware covers the mounted paths too.
//
// The parent's RouteContext (which may contain internal params like _mount) is
// stripped before calling the child handler, so the child dispatch creates its
// own fresh RouteContext. This prevents internal routing state from leaking
// across mount boundaries. The parameters of a prefix cross the boundary as
// path values instead, set on a clone of the request, so the request the
// caller holds keeps the path values it had.
//
// Mount panics if handler is nil, if the pattern is malformed, names a
// parameter _mount, uses a name twice or holds a catch-all, if a route
// already occupies the prefix, or if called after compile; nothing is
// registered then.
func (app *App) Mount(pattern string, handler http.Handler) {
	app.checkFrozen("App.Mount")
	if handler == nil {
		panic(fmt.Sprintf("credo: nil handler for Mount %s", pattern))
	}
	// Compute the cleaned prefix once and reuse it for both registrations and
	// introspection, so dispatch and Routes() can never disagree. The exact
	// match is registered on the cleaned prefix itself ("/admin", or "/" for a
	// root mount); the catch-all carries the "/{_mount...}" suffix. A root mount
	// is special-cased so the catch-all stays "/{_mount...}" instead of the
	// invalid "//{_mount...}".
	exact := cleanMountPrefix(pattern)
	catchAll := exact + "/{_mount...}"
	if exact == "/" {
		catchAll = "/{_mount...}"
	}

	// The prefix's names are checked against the pattern the caller wrote:
	// the registrations below add the "{_mount...}" capture, so a fault found
	// there would name a pattern nobody wrote.
	names, segments := mountPrefixParams(exact)
	checkPrefixNames("Mount", pattern, names, "_mount")
	checkPrefixCatchAll("Mount", pattern)

	// Preflight: the 16 registrations below — every forwarded method on both
	// catchAll and exact — mutate a radix tree that has no delete. A duplicate
	// route detected partway through would strand the registrations that already
	// succeeded as orphan routes: reachable by dispatch yet invisible to
	// introspection. So probe every pair, in registration order, and panic
	// before touching the tree if any explicit endpoint is already registered.
	//
	// Only duplicate endpoints need this guard. A structural conflict (a
	// second regexp matcher, or a parameter of the prefix that ends at another
	// delimiter than an existing route's) always
	// fires on the very first insert: catchAll is registered before exact and
	// shares its entire prefix, so any such conflict is hit by catchAll's first
	// method — before any registration commits — and so cannot leave a partial
	// state. The prefix's own names were checked above; names never conflict
	// across routes: they belong to endpoints.
	for _, pat := range [...]string{catchAll, exact} {
		for _, method := range mountForwardedMethods() {
			if existing, existingPattern, ok := app.mux.wouldConflict(method, pat); ok {
				incoming := &routeHandler{srcLoc: callerLocation()}
				panic(duplicateRoutePanic(method, pat, existingPattern, incoming, existing))
			}
		}
	}

	mounted, _ := handler.(*App)
	mountHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveMounted(handler, w, mountChildRequest(r, mountRemainder(r, exact), mounted))
	})
	// Also handle exact pattern match (without trailing path)
	exactHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveMounted(handler, w, mountChildRequest(r, "/", mounted))
	})

	// A prefix with parameters is not text that could be cut off the path, and
	// its parameters are the child's to read. A static prefix keeps the
	// handlers above.
	if len(names) > 0 {
		mountHandler = func(w http.ResponseWriter, r *http.Request) {
			serveMounted(handler, w, mountParamChildRequest(r, names, mountRemainderBelow(r, segments), mounted))
		}
		exactHandler = func(w http.ResponseWriter, r *http.Request) {
			serveMounted(handler, w, mountParamChildRequest(r, names, "/", mounted))
		}
	}

	// One route for the mount: the cleaned prefix, under the root group for
	// the App's meta and the routed tier.
	route := &Route{pattern: exact, parent: app.root, registrar: app, mount: true}
	app.mountRoutes(catchAll, mountHandler, route)
	app.mountRoutes(exact, exactHandler, route)

	// Record the mount for introspection only after both registrations
	// succeed, so a duplicate or conflicting Mount panic leaves no stale entry.
	// The prefix is the same cleaned value the exact match was registered on.
	route.srcLoc = callerLocation()
	app.mounts = append(app.mounts, route)
}

// mountLeaf is the leaf of a mount's chain: the QUERY content-type check a
// route's leaf makes, then the mounted handler on the standard request,
// which carries the request's context, so the handler reads the values set
// before it.
func mountLeaf(handler http.Handler) Handler {
	return func(c *Context) error {
		if c.request.Method == methodQuery {
			if err := requireQueryContentType(c); err != nil {
				return err
			}
		}
		std := c.request.Std()
		if rctx := c.mountRouteCtx; rctx != nil {
			std = withRouteContext(std, rctx)
		}
		handler.ServeHTTP(&c.response, std)
		return nil
	}
}

// serveMounted runs a mounted handler on its child request. The child is a
// copy of the parent request, so a multipart form the handler parses on it is
// seen neither by net/http, which removes only the original request's form,
// nor by the executor, which knows only the parent. Its temporary files are
// removed here when the handler returns or panics; a form the child merely
// inherited from the parent is left to its owner.
func serveMounted(handler http.Handler, w http.ResponseWriter, child *http.Request) {
	inherited := child.MultipartForm
	defer func() {
		if form := child.MultipartForm; form != nil && form != inherited {
			_ = form.RemoveAll()
		}
	}()
	handler.ServeHTTP(w, child)
}

// mountChildRequest creates a child request for a mounted sub-handler.
// It rewrites the URL path and strips the parent's RouteContext so the
// child dispatch creates a fresh one — preventing internal params (e.g.
// _mount) from leaking to child handlers. A mounted App (app, nil for another
// handler) is named by the child's context.
func mountChildRequest(r *http.Request, newPath string, app *App) *http.Request {
	r2 := rewriteRequest(r, newPath)
	return r2.WithContext(newMountChildContext(r2.Context(), app))
}

// mountChildContext is the context of a mounted handler's request: it hides
// the parent's RouteContext and, for a mounted App, names that App, so the
// child finds its own logger with no adapter. One node does both, the
// allocation the mount makes for the RouteContext alone.
type mountChildContext struct {
	context.Context
	app *App // the mounted App; nil for another handler
}

func newMountChildContext(parent context.Context, app *App) context.Context {
	return &mountChildContext{Context: parent, app: app}
}

// Value answers the RouteContext key with a nil RouteContext, appKey with the
// mounted App, and forwards every other key.
func (m *mountChildContext) Value(key any) any {
	if key == routeCtxKey {
		return (*radix.RouteContext)(nil)
	}
	if m.app != nil && key == (appKey{}) {
		return m.app
	}
	return m.Context.Value(key)
}

// mountParamChildRequest creates the child request for a handler mounted
// under a prefix with parameters. Like mountChildRequest it rewrites the path
// and strips the parent's RouteContext; in addition every parameter of the
// prefix becomes a path value of the child ([http.Request.PathValue]), read
// from the parent's RouteContext, whose internal _mount capture is not among
// names.
//
// The child is a Clone, not the shallow copy a static mount gets by with: a
// shallow copy shares the storage behind its path values with the request it
// was copied from, so SetPathValue would write into the caller's request — the
// one an http.ServeMux in front of the app matched, or the child of a
// parametric mount one level up. A clone inherits the values set so far and
// keeps its own.
func mountParamChildRequest(r *http.Request, names []string, newPath string, app *App) *http.Request {
	rctx := getRouteContext(r)
	child := r.Clone(newMountChildContext(r.Context(), app))
	if err := wirepath.SetPath(child.URL, newPath); err != nil {
		child.URL.Path = newPath
		child.URL.RawPath = ""
	}
	if rctx != nil {
		for _, name := range names {
			child.SetPathValue(name, rctx.URLParam(name))
		}
	}
	return child
}

// mountPrefixParams returns the parameter names of a mount prefix, in capture
// order, and the number of path segments the prefix spans: its slashes outside
// parameter definitions, since a slash in a regexp constraint
// ("{pair:[a-z]+/[a-z]+}") is matched inside one segment. A malformed prefix
// yields what was parsed before the fault; registering it reports the error.
func mountPrefixParams(prefix string) (names []string, segments int) {
	rest := prefix
	for {
		seg, err := internalpattern.NextSegment(rest)
		if err != nil {
			return names, segments
		}
		segments += strings.Count(seg.Prefix, "/")
		if seg.Kind == internalpattern.Static {
			return names, segments
		}
		names = append(names, seg.Name)
		rest = seg.Suffix
	}
}

// checkPrefixNames panics when the parameter names of a registration prefix
// repeat a name or use reserved, the name of the capture the registration adds
// below the prefix: that capture would share the name, and one of the two
// values could not be read. op names the registration and pattern is the
// prefix as the caller wrote it, so the message never shows the internal
// capture.
func checkPrefixNames(op, pattern string, names []string, reserved string) {
	for i, name := range names {
		switch {
		case name == reserved:
			panic(fmt.Sprintf("credo: %s %q: the parameter name %q is reserved", op, pattern, reserved))
		case slices.Contains(names[:i], name):
			panic(fmt.Sprintf("credo: %s %q: duplicate parameter name %q", op, pattern, name))
		}
	}
}

// checkPrefixCatchAll panics when a registration prefix holds a catch-all.
// The registration adds its own capture below the prefix, and a catch-all
// takes the rest of the path, so that capture could never match. op names the
// registration and pattern is the prefix as the caller wrote it, so the
// message never shows the internal capture. A malformed parameter ends the
// scan; registering the prefix reports it.
func checkPrefixCatchAll(op, pattern string) {
	rest := pattern
	for {
		seg, err := internalpattern.NextSegment(rest)
		if err != nil || seg.Kind == internalpattern.Static {
			return
		}
		if seg.Kind == internalpattern.CatchAll {
			panic(fmt.Sprintf("credo: %s %q: a prefix cannot hold the catch-all {%s...}: a catch-all takes the rest of the path, and %s captures the path below its prefix itself", op, pattern, seg.Name, op))
		}
		rest = seg.Suffix
	}
}

// mountSourcePath returns the canonical wire path the tree matched the mount
// on: the RoutePath dispatch recorded when the client's spelling was not
// canonical, else the request's escaped path, which then is.
func mountSourcePath(r *http.Request) string {
	if rctx := getRouteContext(r); rctx != nil && rctx.RoutePath != "" {
		return rctx.RoutePath
	}
	return wirepath.Canonical(r.URL.EscapedPath())
}

// mountRemainder returns the canonical wire path below the mount prefix, so
// the child keeps the client's segment boundaries: "/admin/a%2Fb" mounted at
// "/admin" hands the child "/a%2Fb", never "/a/b". The tree matched the
// canonical prefix on the same canonical path, so the prefix is present
// verbatim. A root mount hands on the whole path: "//x" stays "//x", so the
// child serves the path the parent's middleware judged.
func mountRemainder(r *http.Request, prefix string) string {
	if prefix == "/" {
		return mountSourcePath(r)
	}
	rest, ok := strings.CutPrefix(mountSourcePath(r), wirepath.Static(prefix))
	if !ok {
		return "/"
	}
	return "/" + strings.TrimPrefix(rest, "/")
}

// mountRemainderBelow returns the canonical wire path below a mount prefix
// with parameters, which matched whatever the client sent and so cannot be cut
// off as text. The path is cut after the segments the prefix spans instead: a
// parameter never crosses a slash, and the canonical path keeps an encoded
// slash encoded ("%2F"), so the prefix and the text it matched have the same
// slashes.
func mountRemainderBelow(r *http.Request, segments int) string {
	path := mountSourcePath(r)
	for i := 0; i < len(path); i++ {
		if path[i] != '/' {
			continue
		}
		if segments == 0 {
			return path[i:]
		}
		segments--
	}
	return "/"
}

// rewriteRequest returns a shallow copy of r whose URL carries rawPath as its
// wire-form path (decoded Path plus RawPath when the spellings differ, see
// [wirepath.SetPath]). Used by Mount to adjust the path for sub-routers.
func rewriteRequest(r *http.Request, rawPath string) *http.Request {
	r2 := new(*r)
	r2.URL = r.URL.Clone()
	if err := wirepath.SetPath(r2.URL, rawPath); err != nil {
		r2.URL.Path = rawPath
		r2.URL.RawPath = ""
	}
	return r2
}

// mountForwardedMethods returns the sorted set of HTTP methods a mount answers:
// every standard method except CONNECT and TRACE. CONNECT is reserved for proxy
// tunnels and TRACE echoes requests back (cross-site tracing exposure) —
// neither should reach a mounted sub-handler implicitly. A fresh slice is
// returned on each call, and it is the single source of truth shared by
// mountRoutes (registration) and a mount's [RouteInfo] (introspection), so
// the two can never drift.
func mountForwardedMethods() []string {
	return []string{
		http.MethodDelete,
		http.MethodGet,
		http.MethodHead,
		http.MethodOptions,
		http.MethodPatch,
		http.MethodPost,
		http.MethodPut,
		methodQuery,
	}
}

// cleanMountPrefix normalizes a mount pattern to its user-facing prefix for
// introspection: a trailing slash is trimmed, but the root mount "/" is
// preserved rather than collapsing to "". So "/admin" and "/admin/" both yield
// "/admin", and "/" yields "/".
func cleanMountPrefix(pattern string) string {
	s := strings.TrimSuffix(pattern, "/")
	if s == "" {
		return "/"
	}
	return s
}

// mountRoutes registers a handler on the given pattern for every method in
// mountForwardedMethods, under the mount's route.
func (app *App) mountRoutes(pattern string, handler http.Handler, route *Route) {
	rh := &routeHandler{route: route, mounted: handler, srcLoc: callerLocation()}
	for _, method := range mountForwardedMethods() {
		app.mux.insert(method, pattern, rh)
	}
}
