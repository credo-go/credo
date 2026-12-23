// Originally derived from Echo (https://github.com/labstack/echo),
// Copyright (c) 2024 LabStack, MIT licensed. Substantially modified for Credo;
// see the NOTICES file for full attribution.

package credo

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/credo-go/credo/internal/radix"
)

// Context is the request-scoped struct that holds the Request, Response,
// matched Route and the request's values.
//
// Each request gets its own Context, one allocation that holds its Request,
// its Response and the first route parameters. A *Context kept past its
// request reads that request's state and no other. It is not safe for
// concurrent use: its context head moves as scopes return. Its response
// cannot be written after the handler returns, as net/http forbids for every
// ResponseWriter.
//
// Context does not implement context.Context: its head moves as scopes open
// and return, so a *Context held as a context.Context would not be one fixed
// context. Call [Context.Context] to obtain the request's context.Context, a
// fixed node, for context-taking APIs.
//
// Context is Credo's HTTP request context. Lifecycle hooks such as
// [App.OnStart] and [App.OnStop] receive a standard context.Context,
// not *Context.
type Context struct {
	app      *App
	request  Request
	response Response
	route    *Route
	// adapter names the App on a request whose own context does not, one
	// served through App.ServeHTTP directly (see initHead), and the Context
	// for the handlers behind a stdlib middleware (see ownHead).
	adapter appContext
	// std is the innermost stdlib middleware running; see WrapStdMiddleware.
	std *stdInvocation
	// mountRouteCtx is the pooled RouteContext a mount's handler is given,
	// set by dispatch for the mount's chain only (see dispatch).
	mountRouteCtx *radix.RouteContext
	// locale and localeState hold the lazily resolved request locale: the
	// detector runs on the first Locale/translation access and the result is
	// memoized for the request (see resolveLocale).
	locale      string
	localeState uint8
	// head is the request's current context.Context, values holds the record
	// of Set calls and scope the innermost open scope (see contexthead.go).
	// headGen changes whenever the head does; installed is the embedded
	// request the Context last installed and installedGen the headGen it
	// carries, so Std knows without comparing contexts whether the embedded
	// request is in step.
	head         context.Context
	scope        headScope
	values       []valueEntry
	valuesBuf    [2]valueEntry // the first entries of values
	seq          uint64
	pending      bool // values set after pendingStart await reapplication
	pendingStart uint64
	headGen      uint64
	installed    *http.Request
	installedGen uint64
	originalPath string // set when the Context is built, never modified after
	// exec is the request executor's per-request bookkeeping.
	exec execState
}

// Locale resolution states.
const (
	localeUnresolved uint8 = iota
	localeResolving
	localeResolved
)

// NewContext creates a Context for w and r without an App. It is for unit
// tests of the hooks that take a *Context — a locale detector, a Skipper, an
// ErrorRenderer, the middleware around an auth.Authenticator — and of a
// [Request] or a [Response], taken with [Context.Request] and
// [Context.Response].
//
// A Context built without an App has what the App supplies to a served
// request missing: no route ([Context.Route] is nil and there are no route
// parameters), no request ID unless one is set, no translation (the
// locale is empty and [Context.T] returns its key), no trusted proxies
// ([Request.RealIP] and [Request.Scheme] read the peer alone), [slog.Default]
// as its logger unless one is attached, the framework's default JSON profile and multipart memory
// limit, no strict body decoding, and no success renderer ([Context.Render]
// writes plain JSON). Nothing finalizes it: a returned error is not rendered,
// and no observer or access record sees the request.
func NewContext(w http.ResponseWriter, r *http.Request) *Context {
	return newContext(nil, w, r)
}

// newContext builds the Context of one request in a single allocation: the
// Request and the Response are embedded by value, and the first route
// parameters and values land in fixed arrays inside it. app is nil for a
// Context built with NewContext.
func newContext(app *App, w http.ResponseWriter, r *http.Request) *Context {
	c := &Context{app: app}
	c.request.Request = r
	c.request.owner = c
	c.request.app = app
	c.request.paramKeys = c.request.paramKeyBuf[:0]
	c.request.paramValues = c.request.paramValueBuf[:0]
	c.response.ResponseWriter = w
	c.response.app = app
	c.values = c.valuesBuf[:0]
	c.initHead(r)
	c.originalPath = r.URL.EscapedPath()
	return c
}

// Request returns the Request for this context.
func (c *Context) Request() *Request {
	return &c.request
}

// Response returns the Response for this context.
func (c *Context) Response() *Response {
	return &c.response
}

// Route returns the [RouteInfo] of the route the request matched: its
// method, pattern, host and name, its resolved meta and its URL generation.
// The view is built once per route and returned by value, so the call
// allocates nothing. A mount's Methods slice is therefore shared with every
// other request and must not be modified.
//
// When no route matched — in [App.PreRouting] middleware, and inside custom
// 404/405 status handlers — it returns the zero RouteInfo, whose fields are
// empty and whose GetMeta reports false. [Context.HasRoute] tells the two
// apart.
func (c *Context) Route() RouteInfo {
	if c.route == nil {
		return RouteInfo{}
	}
	return c.route.view()
}

// HasRoute reports whether a route matched for this request; a request a
// [App.Mount] matches has the mount's route. It is false before the match —
// in [App.PreRouting] middleware — and inside custom 404/405 status
// handlers. A middleware that enforces route meta fails closed without a
// route, since a guard that passes such a request lets every request
// through:
//
//	if !c.HasRoute() {
//	    return errors.New("authz: no route; register the middleware with app.Middleware, a group or a route")
//	}
//	scopes, _ := c.Route().GetMeta(RequiredScopes)
func (c *Context) HasRoute() bool {
	return c.route != nil
}

// Logger returns the logger for the request, [Logger](c.Context()): the
// logger attached with [Context.SetLogger] or [ContextWithLogger], else the
// App's, bound to the request's context, so that Info writes as
// InfoContext(c.Context(), …) does and its records carry the request ID and
// the attributes of [Context.AddLogAttrs]. A Context built with [NewContext]
// has no App and logs to [slog.Default]. Logger never returns nil.
//
// The logger is bound to the context as it stands at the call. A logger kept
// past a later [Context.AddLogAttrs] shows the later attribute on a record
// written with c.Context(), and written without a context it shows what the
// request's context carried when it was obtained. Each call returns a new
// binding, two small allocations.
func (c *Context) Logger() *slog.Logger {
	return Logger(c.Context())
}

// recordLogger returns the logger a framework record about the request is
// written with, as LogAttrs(c.Context(), …): the logger attached to the
// request, else the App's (slog.Default() for a Context without an App),
// bound only when its handler does not join the context itself.
func (c *Context) recordLogger() *slog.Logger {
	l := c.baseLogger()
	if n := c.logNode(); n != nil && n.Logger != nil {
		l = n.Logger
	}
	if joinsItself(l.Handler()) {
		return l
	}
	return bindLogger(l, c.Context())
}

// baseLogger returns the App's logger, or slog.Default() for a Context
// without an App.
func (c *Context) baseLogger() *slog.Logger {
	if c.app != nil {
		return c.app.Logger()
	}
	return slog.Default()
}

// SetLogger attaches l to the request's context for the rest of the request,
// as [ContextWithLogger] attaches one to a context: [Context.Logger] and
// [Logger] return it, and the framework's records about the request, the
// access record and the recovery record included unless they have a logger
// of their own, go to it. It is for a destination of its own — a handler, a
// level, an output; to add attributes, use [Context.AddLogAttrs].
//
// The request's attributes and request ID reach l's records written with the
// request's context, whether l derives from the App's logger or has a handler
// of its own. Like a value set with [Context.Set], the attachment outlives the
// scope it was made in.
//
// SetLogger panics for a nil logger, as slog.New(nil) does.
func (c *Context) SetLogger(l *slog.Logger) {
	if l == nil {
		panic("credo: Context.SetLogger: nil *slog.Logger")
	}
	c.setValue(logNodeKey{}, c.logNode().WithLogger(l))
}

// AddLogAttrs adds attributes to every record written with the request's
// context for the rest of the request: a handler's, a service's that keeps a
// logger derived from the App's, a framework module's, the access record.
// args are key-value pairs and Attrs as [slog.Logger.With] takes them:
//
//	c.AddLogAttrs("tenant_id", tenantID)
//
// It pushes a node onto the request's context, as [Context.Set] pushes a
// value, so the attributes outlive the scope they were added in, and a
// context taken before the call does not carry them. [ContextWithLogAttrs] is
// the same for a context.Context. The one-key rule and the cost of a grouped
// logger are described there. Calling AddLogAttrs with no arguments is a
// no-op.
func (c *Context) AddLogAttrs(args ...any) {
	if len(args) == 0 {
		return
	}
	c.setValue(logNodeKey{}, c.logNode().Child(argsToAttrs(args)))
}

// logNode returns the innermost log node of the request's head, nil for none.
func (c *Context) logNode() *logNode {
	n, _ := c.lookup(logNodeKey{}).(*logNode)
	return n
}

// RequestID returns the current request ID. It returns an empty string
// unless the request ID feature is installed with [App.UseRequestID]: the
// feature is off by default, and without it no ID is generated or read from
// the request. Code that holds the request's context.Context and not the
// Context reads the same ID with [RequestID].
func (c *Context) RequestID() string {
	if n := c.logNode(); n != nil {
		return n.RequestID
	}
	return ""
}

// Locale returns the request's locale (e.g., "en", "tr"). It is resolved on
// first use — by Locale itself, [Context.T], [Context.TPlural] or the error
// pipeline's message translation — through [I18nConfig.Detect] and memoized
// for the request: later header changes, authentication or rewrites do not
// change it. An empty or unresolvable detection selects the configured
// default language. Returns an empty string, without invoking the detector,
// when i18n is not configured.
func (c *Context) Locale() string {
	return c.resolveLocale()
}

// translatable reports whether the error pipeline may translate for this
// request: an i18n bundle is installed. Resolution itself is lazy, so the
// first error translation may be what triggers detection.
func (c *Context) translatable() bool {
	return c.app != nil && c.app.i18n != nil
}

// resolveLocale returns the memoized request locale, running the detector on
// first use. Detection is marked in progress before the callback runs:
// calling Locale or a translation from inside the detector is programming
// misuse and panics. When the detector panics (or re-enters), the default
// language is cached before the panic propagates, so error rendering never
// triggers a second detection for the request.
func (c *Context) resolveLocale() string {
	if c.localeState == localeResolved {
		return c.locale
	}
	if c.app == nil || c.app.i18n == nil {
		return ""
	}
	if c.localeState == localeResolving {
		panic("credo: recursive locale detection: Locale or a translation was called from inside I18nConfig.Detect")
	}
	f := c.app.i18n
	c.localeState = localeResolving
	c.locale = f.defaultLang
	defer func() { c.localeState = localeResolved }()
	if lang := f.detect(c); lang != "" {
		c.locale = f.bundle.MatchLangString(lang)
	}
	return c.locale
}

// T translates a message key using the detected locale. If i18n is not
// configured or the key is not found, the key itself is returned.
// Optional data map provides template variables for the message.
//
// The key is a [MessageKey], the type every other place a catalog key is
// written takes, so [github.com/credo-go/credo/testutil.CheckMessageKeys]
// finds it: a literal is passed as it is (c.T("greeting.hello")), and a key
// built at run time is converted from a literal prefix that ends in "." and
// the computed part (c.T(credo.MessageKey("status." + code))).
//
// A key the active catalog does not define is returned as the text, and in
// debug mode ([WithDebug]) the miss is logged as a warning with the key, the
// locale and the route.
//
// T always renders the message's Other plural form; for count-based plural
// selection use [Context.TPlural].
func (c *Context) T(key MessageKey, data ...map[string]any) string {
	if c.app == nil || c.app.i18n == nil {
		return string(key)
	}
	var d map[string]any
	if len(data) > 0 {
		d = data[0]
	}
	if s, ok := c.app.i18n.bundle.TranslateForLang(c.resolveLocale(), string(key), d); ok {
		return s
	}
	c.app.noteTranslationMiss(c, key)
	return string(key)
}

// TPlural translates a message key using the detected locale, rendering the
// CLDR cardinal plural form selected for count. count may be any integer
// kind, an integral float, or a decimal string ("1.5") when visible fraction
// digits matter. The count value is exposed to the template as {{.count}}.
//
//	// messages.json: "items": {"one": "{{.count}} item", "other": "{{.count}} items"}
//	c.TPlural("items", 1) // "1 item"
//	c.TPlural("items", 5) // "5 items"
//
// If i18n is not configured or the key is not found, the key itself is
// returned, and a miss is logged in debug mode as [Context.T] logs it. When
// count cannot be interpreted as a number, the Other form is rendered. The
// key is a [MessageKey], as for [Context.T].
func (c *Context) TPlural(key MessageKey, count any, data ...map[string]any) string {
	if c.app == nil || c.app.i18n == nil {
		return string(key)
	}
	var d map[string]any
	if len(data) > 0 {
		d = data[0]
	}
	if s, ok := c.app.i18n.bundle.TranslatePluralForLang(c.resolveLocale(), string(key), count, d); ok {
		return s
	}
	c.app.noteTranslationMiss(c, key)
	return string(key)
}

// --- Request context access ---

// Context returns the request's current [context.Context], its head: the
// request's own context, the values set with [Context.Set] as nodes over it,
// and the deadline or span of the scope it is read in ([Context.Within], a
// stdlib middleware wrapped with [WrapStdMiddleware]). [Request.Context]
// returns the same context. Use it for APIs that take a context.Context —
// database queries, downstream requests, or transaction propagation through a
// data-store API:
//
//	err := db.InTx(c.Context(), func(txCtx context.Context) error {
//		return service.Update(txCtx)
//	})
//
// The returned context is made of immutable nodes, so it may be handed to a
// goroutine: later Set calls do not change it. It is canceled when the request
// completes. For background work that must outlive the request, detach it
// with [context.WithoutCancel]:
//
//	bg := context.WithoutCancel(c.Context())
//	go process(bg)
//
// Context deliberately does NOT implement context.Context itself: its head
// moves as scopes open and return, so a *Context held as a context.Context
// would not be one fixed context, and a *Context is not safe for concurrent
// use. Context hands back the head as it stands instead.
func (c *Context) Context() context.Context {
	if c.head == nil {
		return c.request.Request.Context()
	}
	c.noteForeignRequest()
	c.materialize()
	return c.head
}

// OriginalPath returns the request path as received from the client in its
// wire form (percent-encoding preserved), before any rewriting by
// middleware.Rewrite.
// Useful for access logging, analytics, and debugging.
func (c *Context) OriginalPath() string {
	return c.originalPath
}
