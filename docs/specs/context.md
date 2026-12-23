# Context Spec

**Status:** Implemented (beta) **Package:** root (`github.com/credo-go/credo`) **ADR:** [ADR-008](../adr/008-context-design.md), [ADR-009](../adr/009-handler-and-error-handling.md), [ADR-011](../adr/011-validation-strategy.md), [ADR-012](../adr/012-authentication-and-authorization.md), [ADR-013](../adr/013-internationalization.md), [ADR-018](../adr/018-host-routing-and-rewrite.md), [ADR-021](../adr/021-json-output-profile.md) **Guide:** [Getting started](../guides/getting-started.md#request-and-response), [Error handling](../guides/error-handling.md), [Routing](../guides/routing.md), [Proxy trust](../guides/proxy-trust.md) **Sources:** Echo (MIT)

> **Contract.** Every section of this spec is normative — what a client sees on the wire or application code can observe, the error contract included — except [Current Behaviour](#current-behaviour), which describes the data structures and mechanisms behind that contract as they are now: not guaranteed, they may change in any release. [Design Decisions](#design-decisions) link the reasons. The examples run as `Example*` tests in [`example_context_test.go`](../../example_context_test.go), so a drift fails the build.

## Overview

`credo.Context` is Credo's HTTP request context: a request-scoped **struct** (not interface) that holds the `*Request`, `*Response`, matched `*Route`, and the request's current `context.Context`, its head, over which typed keys carry the request's values ([Context head and typed keys](#context-head-and-typed-keys)). `Context()` returns the head; the struct deliberately does **not** itself implement `context.Context`, because its head moves as scopes open and return. Documentation and examples name the parameter `c *credo.Context`, since `ctx` conventionally names a `context.Context`.

A `*Context` kept past its request reads that request's state, never another request's ([Allocation](#allocation)).

Lifecycle hooks such as `app.OnStart` and `app.OnStop`, and a component's `Start` and `Shutdown`, receive a standard `context.Context`, not `*credo.Context`. That context lives as long as its call and carries the cancellation and the deadline of the start phase or the drain; `credo.Context` exists only for an HTTP request.

Input and output concerns are separated into `Request` and `Response` structs:

- **Request** — wraps `*http.Request`, provides route params, query shortcuts, and `Bind*` methods ("parse, don't validate").
- **Response** — wraps `http.ResponseWriter`, provides `JSON`, `Text`, `HTML`, `XML`, `NoContent`, `Redirect`, `Blob`, `Stream` helpers.

Defined in the **root package** (not a sub-package) to avoid collision with stdlib `context`. The framework-owned HTTP features that run around the handler chain are specified in the [HTTP features spec](http-features.md), and locale detection in the [i18n spec](i18n.md#detector-contract).

## API Surface

### Context Struct

```go
type Context struct {
    // unexported fields — access via methods only
}

func NewContext(w http.ResponseWriter, r *http.Request) *Context // without an App: for unit tests of hooks, a Request or a Response

// Accessors
func (c *Context) Request() *Request
func (c *Context) Response() *Response
func (c *Context) Route() RouteInfo         // the matched route's view; the zero RouteInfo when no route matched (404/405)
func (c *Context) HasRoute() bool           // true when a route matched; tells a route from the zero view
func (c *Context) Logger() *slog.Logger    // credo.Logger(c.Context()): the attached logger, else the App's, bound to the request's context
func (c *Context) SetLogger(*slog.Logger)  // attach a logger to the request's context; panics for nil
func (c *Context) AddLogAttrs(args ...any) // push attrs onto the request's context: every record written with it carries them
func (c *Context) RequestID() string       // request ID installed by App.UseRequestID; "" without it
func (c *Context) OriginalPath() string    // client path before any rewriting

// Locale and translation — resolved on first use and memoized for the request
func (c *Context) Locale() string // "" without UseI18n
func (c *Context) T(key MessageKey, data ...map[string]any) string
func (c *Context) TPlural(key MessageKey, count any, data ...map[string]any) string

// Authenticated user — one slot per type T
func (c *Context) SetUser[T any](user T)
func (c *Context) GetUser[T any]() (T, bool)
func (c *Context) RequireUser[T any]() (T, error) // 401 wrapping ErrUserMissing when absent


// Request context access — the request's context.Context
func (c *Context) Context() context.Context
func RequestID(ctx context.Context) string // the request ID a request's context carries; "" for a nil ctx or one without it
func ContextWithLogAttrs(ctx context.Context, args ...any) context.Context // a copy whose records carry the attrs; panics for a nil ctx
func Logger(ctx context.Context) *slog.Logger                              // the attached logger, else the App's, else slog.Default(); bound to ctx; never nil
func ContextWithLogger(ctx context.Context, l *slog.Logger) context.Context // a copy that carries l; panics for a nil ctx or logger
```

```go
// Typed keys — one key type for request values and route meta
type Key[T any] struct {
    // unexported; build one with NewKey
}

func NewKey[T any](name string) Key[T] // the name is for diagnostics; identity is the key value

// Request values — over the Context's head
func (c *Context) Set[T any](key Key[T], val T)    // a value of another type does not compile
func (c *Context) Get[T any](key Key[T]) (T, bool) // the zero value and false when no layer set it

// Key methods
func (k Key[T]) String() string                                 // the name given to NewKey
func (k Key[T]) From(ctx context.Context) (T, bool)             // the zero value and false for a nil ctx, an absent key or a nil interface value
func (k Key[T]) With(ctx context.Context, v T) context.Context // a copy of ctx that carries v; panics for a nil ctx

// Scopes — ctx, derived from c.Context(), is the head of the inner chain until next returns or panics
func (c *Context) Within(ctx context.Context, next Handler) error
```

`Locale`, `T` and `TPlural` follow the [i18n spec](i18n.md#detector-contract); the user accessors and `credo.ErrUserMissing` follow the [auth spec](auth.md#user-accessors-generic-context-methods).

### Request Struct

```go
type Request struct {
    *http.Request  // embedded — Cookie, Header, Method, URL all available
}

func (r *Request) RouteParam(name string) string  // single path/host param; "" when absent (preferred)
func (r *Request) RouteParams() map[string]string // all params; a read-only view
func (r *Request) PathValue(name string) string   // stdlib-shaped shadow → RouteParam, falls back to embedded request
func (r *Request) QueryParam(name string) string    // the first value; "" when absent
func (r *Request) QueryValues(name string) []string // every value, in query order; nil when absent; must not be modified
func (r *Request) Scheme() string                 // "http" or "https"
func (r *Request) RealIP() string                 // original client IP with trusted proxy support

// Bind — "parse, don't validate" (decode + validate in one step)
func (r *Request) BindBody(target any) error
func (r *Request) BindQuery(target any) error
```

`QueryParam`, `QueryValues` and `BindQuery` read one parse of the query, made on the first read and made again when `URL.RawQuery` has changed since, so a query read before `middleware.Rewrite` — by an earlier `PreRouting` middleware or a compression `Skipper` — does not hide the query the rule produced, or its absence when the rule drops it.

```go
// Std returns the standard request carrying the Context's head. The call may replace the
// embedded request: when it does not already carry the head, it is replaced by a copy with it.
func (r *Request) Std() *http.Request

// Context returns the request's current context, the head c.Context() returns.
// It shadows the embedded request's Context, which lags the head after a Set.
func (r *Request) Context() context.Context
```

`Std()` is the one accessor for the standard request, used wherever stdlib code takes one ([stdlib boundary](#the-stdlib-boundary)). `Request.Context()` returns the head, as `c.Context()` does. The embedded `Request.Request` stays the field it is; its own `Context()`, `c.Request().Request.Context()`, is the context it was built with, which lags the head after a `Set`.

### Response Struct

```go
type Response struct {
    http.ResponseWriter // swappable by the compression feature or a wrapped stdlib middleware
    // status, size, committed, hijacked — framework-owned tracking state (unexported)
}

// State accessors (read-only — the framework owns the tracking state)
func (r *Response) Status() int     // status code written; 0 until committed
func (r *Response) Size() int64     // bytes written to the response body
func (r *Response) Committed() bool // true once the final status is written
func (r *Response) Hijacked() bool  // true once the connection was taken over

// http.ResponseWriter and optional interfaces
func (r *Response) WriteHeader(code int)
func (r *Response) Write(b []byte) (int, error)
func (r *Response) WriteString(s string) (int, error)     // io.StringWriter
func (r *Response) ReadFrom(src io.Reader) (int64, error) // io.ReaderFrom; see below
func (r *Response) Flush()            // http.Flusher; see FlushError
func (r *Response) FlushError() error // preferred by http.ResponseController
func (r *Response) Hijack() (net.Conn, *bufio.ReadWriter, error)
func (r *Response) Unwrap() http.ResponseWriter
func (r *Response) String() string  // fmt.Stringer for debugging

// Response helpers
func (r *Response) JSON(code int, v any) error
func (r *Response) Text(code int, s string) error
func (r *Response) HTML(code int, html string) error
func (r *Response) XML(code int, v any) error
func (r *Response) NoContent(code int) error
func (r *Response) Redirect(code int, url string) error
func (r *Response) Blob(code int, contentType string, b []byte) error
func (r *Response) Stream(code int, contentType string, rd io.Reader) error
func (r *Response) SetCookie(cookie *http.Cookie)
```

`WriteHeader` writes the final status once; later calls are ignored. An informational status other than 101 — `WriteHeader(103)` for Early Hints — is sent at once with the current headers and commits nothing: `Status()` stays 0, `Committed()` false, and the final status follows, as with net/http. Under `UseCompress` the compression decision waits for that final status too. A code outside 100–999 panics, as net/http's own check does, before `Response` records anything, so recovery still answers with a 500. A final 4xx or 5xx status rewrites an inherited `Cache-Control` value that carries the `immutable` directive (matched case-insensitively) to `no-cache, must-revalidate`, static or not, so an error answered under a cache policy set before its status was known is never cached for an immutable lifetime ([static spec](static.md#cache-control)).

A flush commits the response, as net/http's does: status 200 is written first when no status was, so `Status()` reports 200, `Committed()` true, and an error the handler returns afterwards is logged (`credo: error after response committed`) instead of being appended to the flushed response. `FlushError` reports `http.ErrNotSupported` and commits nothing when no writer in the chain can flush (`http.ErrHijacked` after a hijack); `Flush` discards the result. Under `UseCompress` a flush before the first write makes the compression decision then, from the headers set so far, so the flushed header carries `Content-Encoding`.

Every body-writing helper (`JSON`, `Text`, `HTML`, `XML`, `Blob`, `Stream`) treats body-forbidding status codes — 1xx, 204 No Content, 304 Not Modified (RFC 9110) — as status-only: the body **and** the Content-Type header are skipped, the call returns nil, and `Stream`'s reader is never read. Without this, writing a body to such a status fails inside net/http after the header is committed, and the returned error can only surface as a spurious "error after response committed" warning; a 204 also must not advertise a `Content-Type` it does not carry. Handler-set headers (ETag, Cache-Control on a 304) are untouched.

`Response` implements `io.ReaderFrom`, so `Stream` and any `io.Copy` into the response go through it ([how it copies](#response-copying)). The bytes the writer accepted count toward `Size()`, a partial-write error is returned with the accepted count, a hijacked response answers `http.ErrHijacked`, and the commit follows `Write`: nothing is committed before the first byte (a source that fails up front leaves the response uncommitted so the handler's error still renders), and the first byte commits status 200 when none was written. A source that panics after its first bytes leaves the response committed: recovery logs the panic, the access record observes the 200 already on the wire, and no error envelope is appended. `Size()` — and the access record's bytes — stay equal to what the client received, even when the source panics mid-copy.

#### Render and the envelope seam

```go
// Method on *Context — the single call site that consults App.UseSuccessRenderer
func (c *Context) Render(status int, data any, opts ...RenderOption) error

// Side channels for the renderer's envelope; dropped with no renderer, a dropped RenderMeta reported
func RenderMessageKey(key MessageKey) RenderOption
func RenderMeta(v any) RenderOption

// Renderers, each installed once with App.UseSuccessRenderer / App.UseErrorRenderer
type SuccessRenderer func(ctx *Context, info RenderInfo) any
type ErrorRenderer func(ctx *Context, info *ErrorInfo) any

type RenderInfo struct {
    Status     int
    Data       any
    MessageKey MessageKey // from RenderMessageKey
    Meta       any        // from RenderMeta
}

// Request-scoped; must not be retained after the renderer returns.
type ErrorInfo struct {
    Err        error                        // original error, for logging and errors.As
    Status     int                          // effective status; the renderer may change it
    Code       string                       // stable machine code
    MessageKey MessageKey                   // catalog key before resolution; empty for a literal message
    Message    string                       // resolved message, including safe fallback
    Details    any                          // client-safe detail
    Violations []validation.Violation // validation or bind violations
}

// The default error envelope.
type ErrorResponse struct {
    Success bool      `json:"success"`
    Error   ErrorBody `json:"error"`
}

type ErrorBody struct {
    Code       string                       `json:"code"`
    Message    string                       `json:"message"`
    Details    any                          `json:"details,omitempty"`
    Violations []validation.Violation `json:"violations,omitempty"`
}
```

A message key has its own named string type, `credo.MessageKey`, an alias of `validation.MessageKey`, so a violation's key has it too: `RenderMessageKey(key MessageKey)`, `RenderInfo.MessageKey` and `ErrorInfo.MessageKey` take it, as `HTTPError.WithMessageKey`, `Context.T` and `Context.TPlural` do. A key is a catalog key only, never rendered as text and never carrying client input: a key the catalog lacks falls back to the built-in message for the code and then to the status text, and in debug mode the pipeline warns with the key, the code and the route. Literal client text is set with `HTTPError.WithMessage`, which is never looked up and wins over a key; `ErrorInfo.MessageKey` is then empty. A key computed as a `string` converts to `MessageKey`; a `string` variable passed without a conversion does not compile ([ADR-009](../adr/009-handler-and-error-handling.md)).

`Render` is the opt-in success-envelope seam: with a `SuccessRenderer` installed via `app.UseSuccessRenderer`, the renderer receives `RenderInfo` and returns the body shape; the framework owns the write — status, application JSON profile, and the bodiless-status rule apply centrally. A nil return writes `Data` plain; a renderer that commits the response itself keeps full control (return value ignored); a renderer panic hits built-in recovery like any handler panic. With no renderer installed, `Render` falls back to plain `Response.JSON` and imposes no envelope: the options are dropped, and a dropped `RenderMeta` value is reported with one Warn record per route — one per App for the calls no route matched — in debug mode and outside it, naming the route and both remedies: install a renderer with `app.UseSuccessRenderer`, or write the body with `Response.JSON`. A dropped `RenderMessageKey`, a nil `RenderMeta` and a `Context` built with `NewContext` report nothing. The raw helpers above are never routed through the renderer, so webhooks, health probes, and third-party-dictated shapes always bypass it.

The error-side mirror is `ErrorRenderer` ([ADR-009](../adr/009-handler-and-error-handling.md)) with the identical shape-only contract: it receives the classified `ErrorInfo`, and a nil return writes the [default error envelope](../adr/009-handler-and-error-handling.md#default-error-envelope) (`ErrorResponse`, `Content-Type: application/json; charset=utf-8`). The renderer may set headers and may change `info.Status`; an invalid status fails closed to a generic 500 and discards the renderer body, and a renderer panic yields the same generic 500. HEAD and body-forbidding statuses render status-only. The pairing is documented in the [error-handling guide](../guides/error-handling.md#success-and-error-envelopes).

In debug mode, a handler that writes body-carrying JSON through the raw `Response.JSON` helper while a `SuccessRenderer` is installed triggers a `WARN` (envelope-bypass diagnostic); intentional raw routes silence it by setting the `credo.MetaRawResponse` route meta, a `credo.Key[bool]`, to `true`. Non-JSON writers are exempt by design.

#### JSON output profile

`Response.JSON` encodes with `encoding/json/v2` under an application-level profile ([ADR-021](../adr/021-json-output-profile.md) holds the rationale). Two axes are set by the framework; the rest are json/v2's defaults, which differ from `encoding/json` v1 on the wire:

| Axis | Credo output | v1 behavior | Override |
| --- | --- | --- | --- |
| Map key order | sorted (`Deterministic`) | sorted | `jsonv2.Deterministic(false)` (default error bodies stay sorted) |
| `time.Duration` | integer nanoseconds, as `BindBody` decodes | integer nanoseconds | none |
| nil slice / nil map | `[]` / `{}` | `null` | `jsonv2.FormatNilSliceAsNull(true)`, `jsonv2.FormatNilMapAsNull(true)` |
| `omitempty` | drops JSON-empty (`""`, `null`, `[]`, `{}`) | drops Go zero values | `jsonv1.OmitEmptyWithLegacySemantics(true)`, or `omitzero` on the field |
| `<` `>` `&` | literal | escaped (`\u003c`) | `jsontext.EscapeForHTML(true)` |
| Trailing newline | none | `\n` | none |

Override any axis for the whole application with `credo.WithJSONOptions(...)`; options are applied after the framework profile, so each one wins on its axis:

```go
credo.WithJSONOptions(jsonv2.FormatNilSliceAsNull(true))  // null for nil slices
credo.WithJSONOptions(jsontext.EscapeForHTML(true))       // escape < > &
credo.WithJSONOptions(jsonv1.DefaultOptionsV1())          // full legacy mode
```

**A value that cannot be encoded** (NaN, invalid UTF-8, a failing `MarshalJSON`) is a server error. The status is sent with the first byte of the body, so `Response.JSON` and `Response.XML` leave the response uncommitted when encoding fails before it, and the returned error becomes a 500. The encoder writes in pieces of a few KiB: a fault after the first piece leaves a body cut short under the status already sent, and the error is logged.

There is no per-call variant: one posture per application. Runnable as `ExampleWithJSONOptions`; the bodiless-status rule as `ExampleResponse_JSON`, and `Render` with a success renderer as `ExampleContext_Render`. `Context.Render` inherits the profile: with a `SuccessRenderer` installed, its returned body is encoded under the same profile, and only a renderer that commits the response itself writes other bytes. Framework-owned default error bodies always sort map keys, even when the application disables `Deterministic`; custom error-renderer bodies use the application profile.

## Context Head and Typed Keys

### Typed keys

```go
var Tenant = credo.NewKey[*TenantInfo]("tenant")

c.Set(Tenant, t)       // a value of another type does not compile
t, ok := c.Get(Tenant) // t is a *TenantInfo

var RequiredScopes = credo.NewKey[[]Scope]("auth.scope")
route.SetMeta(RequiredScopes, []Scope{"admin"})  // the value type is checked at compile time
scopes, ok := c.Route().GetMeta(RequiredScopes) // the route, then its groups, then the App
```

Runnable as `ExampleContext_Set`.

One key type, `Key[T]`, serves request values and [route meta](router.md#route-meta-system-goyave-inspired). The name passed to `NewKey` is for diagnostics; identity is the key value, so the keys of two packages never collide. Two `NewKey` calls with one name are two keys, while two `MessageKey` values with one text are one catalog key; both godocs say so. A zero `Key[T]`, declared without `NewKey`, panics in every method that takes a key, naming the method, since all zero keys of one type would be one context key.

`Set`, `Get`, `SetMeta` and `RemoveMeta` take a key, as generic methods whose type parameter is inferred from it; `GetMeta` returns `(T, bool)`, as `Get` and `GetUser` do.

The key is the context key, and it reads and attaches a value where no `*Context` is at hand. Code that holds only a `context.Context` — a service, a repository, a stdlib handler — reads a value with `k.From(ctx)`, which returns the zero value and false for a nil context, an absent key or a nil interface value, as `Get` does. A worker's run, a stdlib middleware or a test attaches one with `k.With(ctx, v)`, which returns a copy of `ctx` that carries the value and panics for a nil context, as `context.WithValue` does; a value a test attaches to the request's context before `ServeHTTP` is read by `c.Get` in the handler. In a handler, `Set` and `Get` stay the form: `Set` keeps the value for the rest of the request, across scopes, while a value attached with `With` to the context given to `Within` ends with the scope. `From` and `With` panic for a zero `Key`, as the other methods do.

```go
func (s *Orders) Create(ctx context.Context, in NewOrder) error {
    t, ok := Tenant.From(ctx) // t is a *TenantInfo
    if !ok {
        return ErrNoTenant
    }
    // ...
}
```

Runnable as `ExampleKey_From` and `ExampleKey_With`.

The framework's own keys are typed too: `middleware.MetaContentType`, `MetaRequireHeaders`, `MetaRequireQuery`, `MetaAPIVersion` and `MetaScope` are `Key[[]string]`, `middleware.MetaMaxBody` is a `Key[int64]`, and `credo.MetaAccessLog` and `credo.MetaRawResponse` are `Key[bool]`. The request ID has no key of its own: it is a field of the request's [log node](#log-enrichment), so only [the feature](http-features.md#observability-contract) issues an ID. `c.RequestID()` reads it in a handler, and `credo.RequestID(ctx)` from any context the request's is or derives from, runnable as `ExampleRequestID`.

### The head

The Context holds the request's current `context.Context`, its head; `c.Context()` and `c.Request().Context()` return it. `c.Set` makes a new head that carries the value; no request is copied for a value. A context handed to a goroutine is fixed, so successive `Value` calls on it agree, and no later `Set` changes what it holds. A key set again and again, as a server-sent-events or WebSocket loop may set one, does not grow the head without bound ([how the head is built](#the-heads-nodes)).

### Scopes

A layer that derives a context derives it from the head and makes the result the head of the inner chain: `middleware.Timeout`'s deadline and a span a stdlib middleware adds through `WrapStdMiddleware` are visible through `c.Context()`. When the layer returns or panics, the head reverts to the outer one, so a deadline or span ends with its scope, and the values set through `c.Set` inside it are applied again over the outer head: a user or a tenant is a fact about the request, not about one layer. The Context keeps the order of its `Set` calls for that, and the scope's end runs in a deferred call, so when the handler panics, a user set inside the scope is still the request's user for the error rendering, the observers and the access record. Every record the framework writes for the request — the error pipeline's, the access record and its level check, the recovery record, an observer's panic, a compression failure — is logged with the head as it stands then, so a `slog.Handler` that reads a value from the record's context finds what was set in the handler and inside a scope.

`c.Within(ctx, next)` opens a scope: it makes `ctx` the head of the inner chain, keeps the embedded request in step with one copy per scope, runs `next`, and reverts as above when `next` returns or panics. `ctx` is derived from `c.Context()`; one that is not is an unrelated context ([edges](#edges-of-the-head)). A value the scope owns, such as a transaction or a span, goes into the context given to `Within` and ends with it, while `c.Set` records a fact about the request, which outlives the scope: a transaction stored with `c.Set` would still be found after its commit.

```go
func Deadline(d time.Duration) credo.Middleware {
    return func(next credo.Handler) credo.Handler {
        return func(c *credo.Context) error {
            ctx, cancel := context.WithTimeout(c.Context(), d)
            defer cancel()
            return c.Within(ctx, next)
        }
    }
}
```

Runnable as `ExampleContext_Within`; a wrapped stdlib middleware's context as `ExampleWrapStdMiddleware`.

Assigning `c.Request().Request` a request with a new context still compiles and no longer moves the head: the next `Std()` hands stdlib code a copy of the assigned request with the head. In debug mode the Context logs one warning per route for an embedded request it did not install, naming the route and the remedies, `c.Within(ctx, next)` and `c.Request().Std()`.

### The stdlib boundary

`c.Request().Std()` is the one accessor for the standard request: the embedded `*http.Request` when it already carries the head, otherwise a copy with the head that replaces the embedded request, so a second call without a new `Set` copies nothing, and a multipart form that stdlib code parses on the copy stays under the request-end cleanup. `WrapStdMiddleware` and `Mount` hand the request on through it, and take the context of the request the stdlib code passes on as the head of the inner chain. `c.Request().Request` stays the embedded field, and its own `Context()` is the context it was built with, which lags the head after a `Set`; `Request.Context()` shadows it and returns the head. `Std()`'s godoc says in its first sentence that the call may replace the embedded request, and the `Request` type's godoc points to `Request.Context` and `Std` for the head.

### Edges of the head

- **A retry.** A Credo middleware that calls `next` again runs the second attempt over the head the first left: the values the failed attempt set are visible to the second and, unless it sets them again, to the observers. The Context cannot tell a retry from a middleware that handles the error and goes on, and a user set before the failure is still the request's user.
- **Another goroutine.** A stdlib middleware that runs the next handler on another goroutine, as `http.TimeoutHandler` does, is outside `WrapStdMiddleware`'s contract: the Context is not safe for concurrent use, and the goroutine would move the head while the outer layer reverts it. `middleware.Timeout` sets its deadline on the request's own goroutine.
- **An unrelated context.** A stdlib middleware that passes on a context not derived from the request's, which drops the request's cancellation too, cuts the handlers after it off from the values set before it, through `c.Get` as through `Value`.
- **A mounted Credo App** has a Context of its own. The mount hands it the request through `Std()`, so it reads what was set before the mount, the user and the request ID included; what it sets stays in its own Context, and the parent's observers and access record do not see it.

### User accessors

`SetUser`, `GetUser[T]` and `RequireUser[T]` stay, as shortcuts over a generic key whose type is unexported, so the user has no `context.Context` accessor ([auth spec](auth.md#user-accessors-generic-context-methods)). `SetUser` copies no request.

## Log Enrichment

Log enrichment travels in the request's `context.Context`. The App's log handler adds to a record what the record's context carries — the request ID and the attributes added with `c.AddLogAttrs` or `credo.ContextWithLogAttrs` — so every logger derived from the App's is correlated when it is called with the context: a handler's, a service's that keeps a `*slog.Logger`, a framework module's ([ADR-008](../adr/008-context-design.md#logger)).

```go
// A middleware adds an attribute to the request.
c.AddLogAttrs("tenant_id", tenant.ID)

// A service that keeps a logger derived from app.Logger() is correlated.
s.log.InfoContext(ctx, "order created", "order_id", id) // request_id and tenant_id on the record

// Code with a context and no Context adds attributes for what it calls.
ctx = credo.ContextWithLogAttrs(ctx, "job", job.ID)
```

A context carries a chain of log nodes under one private key: each node adds attributes and links to the one before it, so one `Value` lookup finds them all. `c.AddLogAttrs` pushes a node onto the request's head, as `c.Set` pushes a value, so the attributes outlive a scope they were added in, and since the node links to the log nodes the scope's context carries, an attribute or a logger of the scope's context stays on the request's records with them; `credo.ContextWithLogAttrs(ctx, args...)` returns a copy of `ctx` with one, for code that holds a context and no `Context`, and panics for a nil `ctx`, as `context.WithValue` does. Both take key-value pairs and `slog.Attr`s as `slog.Logger.With` does; a call with no arguments changes nothing. The request ID is a field of the request's node, inherited by every node pushed after it, so the join, `c.RequestID()` and `credo.RequestID(ctx)` read it with the one lookup that finds the attributes, and a record written with a context no request made pays one failed lookup and nothing else.

**One key, one value, for what the join adds.** A context attribute is dropped when the record or the logger's `With` steps carry its key at the root; among the context's attributes the innermost node wins, then an outer one, then the request ID. The join never removes what the call or the logger supplied, so a call that repeats a key the logger holds from `With` is written twice, as `slog` writes it. It compares keys at the root only: an attribute under a group is another key, and a group with an empty key is not descended into (the members of one passed to `ContextWithLogAttrs` are inlined). Attributes that a handler other than the App's holds from `With` are invisible to the join.

**A grouped logger** (`WithGroup`) keeps the context's attributes at the root: with a group open they are applied to the output's handler before the logger's steps are replayed, a cost only a grouped logger pays, about eleven allocations and three times the time per record written with an enriched context. Without a group the join adds to a clone of the record and allocates nothing until the record holds more than five attributes.

The join runs in the App's handler, beneath the wrap installed with `UseLogHandler`, so the wrap sees the joined attributes, and a `log` reload keeps them. A record written without a context, as `slog.Logger.Info` writes one, carries the attributes of no context.

### The logger for a context

`credo.Logger(ctx)` returns the logger attached to `ctx`, else the logger of the App that made it — a request's, a worker run's, a call the App makes on a component, a reload callback's, a health check's — bound to `ctx`, so that `Info` writes as `InfoContext(ctx, …)` does and a handler that decides in `Enabled` from the context sees `ctx`. A call with a context of its own writes with that one. It never returns nil, and each call returns a new binding, two small allocations; code that writes many records keeps the logger it obtained. A logger kept past the call writes, without a context, what `ctx` carried when it was obtained, and with another context, that context's: a logger obtained during a request no longer carries the request's attributes by itself. A linter rule that asks for `InfoContext` wherever a context is in scope (`sloglint`'s `context: scope`) flags `credo.Logger(ctx).Info(…)`; `credo.Logger(ctx).InfoContext(ctx, …)` writes the same record.

```go
func (s *Orders) Create(ctx context.Context, in NewOrder) error {
    credo.Logger(ctx).Info("order created", "order_id", id) // request_id, tenant_id and the trace on the record
    return nil
}
```

`credo.ContextWithLogger(ctx, l)` attaches a logger, for a test that discards or captures records and for a scope that needs another destination; a logger attached later in a derived context replaces it there. In a handler, `c.SetLogger(l)` is the same attachment for the request, and outlives the scope it was made in as a `c.Set` value does; `c.Logger()` is `credo.Logger(c.Context())`, with no cached binding. A logger attached with a handler of its own receives the context's attributes from the binding, once; one derived from the App's receives them from the App's handler. Both panic for a nil logger, as `slog.New(nil)` does: code with an optional logger writes the `if`.

The framework's records about a request — the error pipeline's, recovery's, the access record, a compression failure, an observer's panic — go to the logger attached to the request, else to the App's, unless a feature has a logger of its own ([http-features spec](http-features.md#observability-contract)).

**Fallback.** A context no App made, and a nil context, give `slog.Default()`, bound to the context when it carries log attributes, so that they are written; an application that wants those records in its own sink writes `slog.SetDefault(app.Logger())` in `main`. A `Context` built with `NewContext` has no App and logs there too. The App's own logger never comes from `slog.Default()`: an App given no logger writes through its own handler, so a second App built after that line does not wrap the first.

**Three limits.** A service that records a metric still takes `metric.MeterProvider` in its constructor: an instrument is created once and kept. A service's records during a request carry no `component=<type>` unless the service keeps a logger with the key (`app.Logger().With("component", "orders")`); the framework writes `component` only with the logger of a call the App makes on a component. And a record written without a context carries no enrichment, whichever logger writes it: `s.log.Info(…)` on a kept logger writes no `request_id`, where `s.log.InfoContext(ctx, …)` and `credo.Logger(ctx).Info(…)` write the context's.

**A goroutine the application starts** keeps the enrichment when its context derives from the request's with `context.WithoutCancel(ctx)`, which keeps the values and drops the cancellation; one started with `context.Background()` carries nothing of the request, and `credo.Logger` gives it `slog.Default()`.

```go
go audit(context.WithoutCancel(c.Context()), entry) // its records carry request_id and tenant_id
```

**Where a request finds its App.** A request served by the App's managed server names the App in its base context, beneath a `BaseContext` a `WithHTTPServer` callback set, at no cost per request. One served through `ServeHTTP` directly — by a server the App does not manage, `httptest`, a test — carries an adapter embedded in the `Context`, installed only when the request's own context does not name the App: it costs no allocation, and the first `Request.Std()` of such a request copies the request even when it set nothing. A request that set a value before `Std()` copies there anyway, and a request ID is such a value. A child App behind `Mount` is named by the node the mount builds for its request, the one that hides the parent's route context, at no added allocation. The request tracer receives the request as `net/http` delivered it, and the adapter is placed over the context the tracer returns before the head is first handed out.

## Original Client Path

### OriginalPath

`OriginalPath()` returns the wire-form path (`URL.EscapedPath()`, percent-encoding preserved) captured when the Context is built, before any middleware or pre-dispatch rewrite runs.

```go
func (c *Context) OriginalPath() string
```

The value is immutable for the lifetime of the request. When the final served path differs, the access log includes a `path_original` attribute.

### Params and Host Params

`Request.RouteParam(name)` returns a single parameter value ("" when absent) and is the preferred accessor. `Request.RouteParams()` returns all params as one `map[string]string` — path params and, for host-scoped routes, host params. The map is a read-only view: writes to it are not seen by `RouteParam`.

```go
tenant := c.Request().RouteParam("tenant")
id := c.Request().RouteParam("id")
```

The map `RouteParams` returns is never handed to another request.

Host and path params share one namespace, so a host-scoped route whose path params collide with its host params panics at registration ([router spec](router.md#host-based-route-groups)).

`Request.PathValue(name)` is a stdlib-shaped shadow over the embedded `*http.Request` method: it resolves route params first and falls back to the embedded request. The dispatcher deliberately does not populate stdlib path values with a route's parameters: doing so would allocate a map per request outside a `ServeMux` pattern, for data `RouteParam` already serves, and share that map between a request and its `WithContext` copy, so that a value set on one would show through the other ([ADR-008](../adr/008-context-design.md#route-parameters-are-not-stdlib-path-values)). Without this shadow `c.Request().PathValue("id")` would silently return "", and the raw embedded request — as seen by middleware via `WrapStdMiddleware` — carries none of them. The fallback is also how an app mounted under a parametric prefix reads that prefix: `Mount("/t/{tenant}", child)` hands the child a request whose path values hold `tenant`, so in the child `PathValue("tenant")` returns it while `RouteParam`/`RouteParams` hold the child's own route parameters only ([router spec](router.md#sub-router-mounting)).

### Scheme and RealIP

`Request.Scheme()` and `Request.RealIP()` expose client metadata derived from the transport and, when configured, trusted reverse-proxy headers.

```go
scheme := c.Request().Scheme() // "http" or "https"
ip := c.Request().RealIP()     // IP-only string when parseable
```

Forwarded headers are default-deny. They are read only when the immediate peer is a trusted proxy: its address is inside `server.trusted_proxies` / `WithTrustedProxies`, or the list holds `unix` and the peer connected through a Unix socket. That is read from the listener's address, never from the peer's own, which is a path the peer chooses.

**One header each.** `RealIP()` reads the header `server.client_ip_header` / `WithClientIPHeader(name)` names, `X-Forwarded-For` by default, and `Scheme()` the one `server.scheme_header` / `WithSchemeHeader(name)` names, `X-Forwarded-Proto` by default. No other is read: a proxy writes one header and passes the others on as the client sent them ([ADR-008](../adr/008-context-design.md#proxy-derived-client-metadata)). A name that is not a header name fails `New`.

| Client address header | How it is read |
| --- | --- |
| `X-Forwarded-For` | A proxy chain: a comma-separated list, its lines joined |
| `Forwarded` | A proxy chain: the `for` parameter of each element, by the RFC 7239 grammar, quoted strings included |
| Any other (`X-Real-IP`, `CF-Connecting-IP`) | One address |

- A chain is walked from the right, the entry the peer wrote: trusted addresses are skipped, and the first address that is not trusted is the client's. When every entry is trusted, the leftmost one is. The walk ends after 32 entries, a DoS guard.
- An entry that is no address (`unknown`, an obfuscated name) ends the walk, since nothing says who wrote the entries left of it; the result is the last address reached, else the peer's. So does a malformed `Forwarded` line.
- A single-address header that arrives twice, or holds no address, is not used, and the result is the peer's address.
- A port and an IPv6 zone are removed, and an IPv4-mapped address is returned as IPv4.
- A peer without an IP address is reported as `@` behind a Unix socket, and an unparseable `RemoteAddr` verbatim.

`Scheme()` returns `https` for a direct TLS connection, else `https` when the scheme header says `https` or `on`, else `http`. From `Forwarded` it takes the `proto` of the element that names the client, the one the outermost trusted proxy wrote; elements left of it are the client's own. Any other scheme header holds one value, and one that arrives twice is not used.

Both values are cached for the lifetime of the request.

## Bind Methods — "Parse, Don't Validate"

The `Bind*` methods live on the `Request` struct and implement the "parse, don't validate" approach. Each method performs two steps atomically:

1. **Decode** — read data from the request source (body or query)
2. **Validate** — if the target implements [`validation.Validatable`](validation.md#philosophy-parse-dont-validate), call `Validate()`

In debug mode (`WithDebug()` or `server.debug: true`), a warning is logged when the target does not implement `Validatable`.

### BindBody

Reads request body. Content-Type determines decoder:

A body whose `Content-Type` is missing or blank is refused with 415 and the code `content_type_required`, its `details.content_type` empty; a request without a body fails with `empty_body`, with the header or without it. An unsupported media type is a 415 too. A matched RFC 10008 QUERY route is stricter: routing requires a non-blank `Content-Type` before the handler, even for an empty body, and answers 400.

`BindBody` never decompresses implicitly. A request whose `Content-Encoding` is anything other than `identity` is rejected with 415 and the code `unsupported_content_encoding` before any decoder runs, so a compressed body is reported as what it is instead of as a JSON syntax error. Applications that accept compressed bodies opt in with `app.UseDecompress`, which unwraps gzip/deflate under its own decompressed-size bound and removes the header before `PreRouting` middleware runs (see the [HTTP features spec](http-features.md#locale-and-transport-features)).

An unsupported content encoding and an unsupported content type carry the rejected value in the error's `Details`, under `encoding` and `content_type`, never in its message key or its message: the error sets no key, so its message is resolved from its code.

A nil or non-pointer bind target (and a non-struct target for query/form binding) is a developer error: `BindBody`/`BindQuery` return a 500 with the code `invalid_bind_target`, the reason is logged as the error's internal cause, and nothing about it reaches the client.

| Content-Type                        | Decoder            |
| ----------------------------------- | ------------------ |
| `application/json`                  | `encoding/json/v2` |
| `application/xml`, `text/xml`       | `encoding/xml`, for a target that [declares XML names](#xml-bodies) |
| `application/x-www-form-urlencoded` | Form decoder       |
| `multipart/form-data`               | Multipart decoder  |

**Multipart files live for the request.** File parts beyond the in-memory threshold (32 MiB per form) are spilled to temporary files. They are removed when the request ends — on normal completion, a returned error and a panic alike — whether the form was parsed by `BindBody` or by the handler itself (`ParseMultipartForm`, `FormFile`). That includes a form parsed on a copy of the request, which `net/http` does not clean up on its own: the copy `Request.Std()` hands to stdlib code, the copy a scope opened with `Within` installs, a request a wrapped stdlib middleware passes on, and a handler attached with `Mount` (removed when the mounted handler returns). `SetUser` and `Set` copy no request. A `*multipart.FileHeader` is therefore valid only until the handler returns; copy the content before handing it to a goroutine that outlives the request.

```go
type CreateUserInput struct {
    Name  string `json:"name"`
    Email string `json:"email"`
}

func (c *CreateUserInput) Validate() error {
    return validation.ValidateStruct(c,
        validation.Field(&c.Name, validation.Required[string](), validation.Length(2, 100)),
        validation.Field(&c.Email, validation.Required[string](), validation.Email()),
    )
}

// Handler — one call, guaranteed valid output
app.POST("/users", func(c *credo.Context) error {
    var input CreateUserInput
    if err := c.Request().BindBody(&input); err != nil {
        return err // decode OR validation error → default error envelope
    }
    // input is GUARANTEED valid here
    return c.Response().JSON(201, svc.CreateUser(input))
})
```

Runnable as `ExampleRequest_BindBody`.

#### Strict JSON bodies

JSON bodies are decoded with `encoding/json/v2` under strict semantics:

- **Exactly one JSON value per request** — after the first value decodes, only whitespace may remain in the body. A second JSON document or trailing garbage fails the bind with reason `trailing_data`.
- **Object members must be unique** — a repeated member fails the bind with reason `duplicate_field`. Because member matching is case-insensitive (see below), a case-variant repeat (`{"name":…,"Name":…}`) is also rejected.
- **Member matching stays case-insensitive** — v1-compatible matching is preserved via `MatchCaseInsensitiveNames`, so existing clients sending `{"Name":…}` for a `name`-tagged field keep working (v2's case-sensitive default would silently leave the field empty).
- **`time.Duration` fields decode as integer nanoseconds** — `BindBody` enables `FormatDurationAsNano` (json/v2 has no default Duration representation; [ADR-021](../adr/021-json-output-profile.md) gives the background): `{"timeout": 5000000000}` binds 5s, a string fails with `type_mismatch`. For human-readable durations (`"5s"`) declare a named type implementing `encoding.TextUnmarshaler`.
- **Unknown members are ignored by default, rejected under strict bodies** — `credo.WithStrictBodies()` or `server.strict_bodies: true` makes a member that maps to no target field fail the bind with reason `unknown_field` and the member's path (`address.zipp`). The switch is app-wide (one posture per service; no per-call option) and affects JSON only — XML and form decoders keep ignoring extra input ([XML bodies](#xml-bodies)). Case-insensitive matching runs before the unknown decision, so `{"Name":…}` still binds to `name`; a repeat of a _known_ member is reported as `duplicate_field`, while a repeated _unknown_ member fails as `unknown_field` on its first occurrence.

Together these close the parser-discrepancy class of payloads (`{"a":1}{"a":2}`, `{"a":1,"a":2}`, `{"a":1}junk`) where a security layer and the application could read different values. Form bodies keep their single-pass decoder semantics; an XML body's contract is below.

#### XML bodies

An `application/xml` or `text/xml` body is decoded with `encoding/xml` into the target's `xml` struct tags. The binder decides four things the decoder leaves open:

- **The target opts in** — it is a struct with an `XMLName` field or an `xml` tag that names a field, embedded structs included; a slice of one; or a type with its own `UnmarshalXML`. An `xml:"-"` alone names nothing, and neither does a tag inside the type of a named field. Any other target answers 415 with `details.content_type`, before the body is read. In a target that opts in, an exported field at any depth tagged `json:"-"` without an `xml` tag is a developer error, 500 `invalid_bind_target`, whose logged reason names the field: `encoding/xml` does not read `json` tags and would let the client set it. Tag it `xml:"-"`, or give it an XML name.
- **Exactly one document per request** — after the root element only white space (space, tab, carriage return, line feed), comments and processing instructions may remain, which is what XML's grammar allows there. Anything else fails the bind with reason `trailing_data`: a second element, text, a directive such as `<!DOCTYPE …>`, or markup that does not parse. This is the XML form of the one-value rule above, and it closes the same class of payload (`<order>…</order><order>…</order>`).
- **A repeated element keeps `encoding/xml`'s meaning** — repetition is how XML spells a list, so it is never a `duplicate_field` failure. Every occurrence is appended to a slice field, and for a field of another kind the last occurrence sets the value.
- **Unknown input is ignored in both modes** — an element or attribute the target has no field for is skipped, under `WithStrictBodies` too. Strict bodies decide JSON members only.

The prolog (`<?xml version="1.0"?>`) and anything else before the root element are read as `encoding/xml` reads them. An empty body fails with `empty_body`, and a document that does not parse, or whose root element is not the one the target names, fails with `syntax`. A body that passes the size limit after its root element is a 413, as everywhere else.

#### Decode error model

Decode failures are typed. `BindBody`/`BindQuery` return `*credo.BindError` carrying a machine-readable `Reason`, the affected `Field` path (when known), the `Expected` type for mismatches, and the JSON byte `Offset`. The error pipeline classifies it as `400 Bad Request` with top-level code `bind_failed`, mirroring the validation output shape — a single `violations[]` entry whose `code` is the reason:

| Reason | Meaning |
| --- | --- |
| `syntax` | malformed or truncated payload (JSON, XML, form encoding) |
| `type_mismatch` | value type does not match the target field (`expected` param set, JSON offset known) |
| `invalid_value` | value of the right shape failed semantic conversion (`encoding.TextUnmarshaler`, time parse, numeric overflow) |
| `empty_body` | request body absent or empty |
| `trailing_data` | content after the first JSON value, or after an XML body's root element (white space, comments and processing instructions excepted) |
| `duplicate_field` | JSON object member appears more than once (including case-variant repeats) |
| `unknown_field` | JSON object member maps to no target field — strict bodies only (`WithStrictBodies` / `server.strict_bodies`) |

```json
{
  "success": false,
  "error": {
    "code": "bind_failed",
    "message": "Malformed Request",
    "violations": [
      {"field": "age", "code": "type_mismatch", "message": "must be of type integer", "params": {"expected": "integer", "offset": 12}}
    ]
  }
}
```

The decode error above runs as `ExampleBindError`. Handlers can branch on the typed error with `errors.AsType[*credo.BindError](err)`. The underlying decoder error is preserved as `BindError.Internal`, logged at debug level (`credo: client error`) and never exposed to the client; Go type names are likewise not leaked (`Expected` uses JSON terms — `string`, `integer`, `number`, `boolean`, `array`, `object`). Client messages use bind scope plus the exact reason: an optional resolver may namespace it, otherwise the bare reason is the key. Field display-name handling matches validation. Body-size overruns are not `BindError`s — they keep the dedicated `413 Request Entity Too Large` classification.

### BindQuery

Reads URL query parameters into a struct.

```go
type ListUsersQuery struct {
    Page    int    `query:"page"`
    PerPage int    `query:"per_page"`
    Sort    string `query:"sort"`
}

func (q *ListUsersQuery) Validate() error {
    return validation.ValidateStruct(q,
        validation.Field(&q.Page, validation.Min(1)),
        validation.Field(&q.PerPage, validation.Between(1, 100)),
        validation.Field(&q.Sort, validation.In("name", "created_at")),
    )
}

app.GET("/users", func(c *credo.Context) error {
    var q ListUsersQuery
    if err := c.Request().BindQuery(&q); err != nil {
        return err
    }
    return c.Response().JSON(200, svc.ListUsers(q))
})
```

Runnable as `ExampleRequest_BindQuery`.

**Supported field types**: `string`, `bool`, all integer types (`int`, `int8`–`int64`, `uint`–`uint64`), `float32`, `float64` (a finite number: `NaN` and `Inf` are a `type_mismatch`, as JSON cannot carry them), any type implementing `encoding.TextUnmarshaler` (`time.Time`, `netip.Addr`, custom types — takes precedence over native conversions, matching the config decoder), slices of all of these (`[]string`, `[]int`, `[]float64`, repeated params), and pointer variants of all scalar types (`*string`, `*int`, `*time.Time`, etc.). Pointer fields stay `nil` when the parameter is absent, enabling nil-vs-zero-value distinction (e.g., PATCH partial updates, optional filters). Embedded structs are walked recursively as `encoding/json` walks them for a JSON body: an embedded struct promotes its exported fields even when its type is unexported, an embedded pointer to an exported struct type is allocated when one of its fields is bound, and an embedded pointer to an unexported struct type is skipped, since the binder cannot set it. A type that embeds itself, directly or through another type, is walked once, and an embedded struct tagged `query:"-"` (`form:"-"` for a form) is skipped with its fields. The same type support applies to `form:"..."` tags used by `BindBody` for form-urlencoded and multipart content types.

A field of a type outside this list is a developer error: the bind returns a 500 with the code `invalid_bind_target`, the reason is logged as the error's internal cause, as for an invalid bind target, and nothing about it reaches the client.

## Design Decisions

- A struct rather than an interface, the Request/Response split, the `RouteParam`, `Text` and `Bind*` names, the reflection boundary of binding, proxy metadata on Request and the original path on Context, and the rejected alternatives (`FormValue` and `SetRequest` on Context, a per-call strict-bodies switch): [ADR-008](../adr/008-context-design.md).
- The error-side choices (handler signature, classification, default envelope, renderer seam): [ADR-009](../adr/009-handler-and-error-handling.md).
- The JSON output profile: [ADR-021](../adr/021-json-output-profile.md).
- Route parameters are not stdlib path values: [ADR-008](../adr/008-context-design.md#route-parameters-are-not-stdlib-path-values).
- The context head, the typed keys, `Within`, `Std()` and their rejected alternatives: [ADR-008](../adr/008-context-design.md#one-context-head-and-typed-keys).
- One allocation per request, without a pool, and its measurement: [ADR-008](../adr/008-context-design.md#one-allocation-per-request).
- The pruned APIs — `Response.Reset`, the `RouteContext` alias, `NewRequest`, `NewResponse`, `Context.Rewrite` and `IsRewriting` — and `NewContext`, which stays: [ADR-008](../adr/008-context-design.md#pruned-context-apis).

## Allocation

Each request has a Context of its own, which no other request reuses. A `*Context` kept past its request reads that request's values, `GetUser` included, after the next request on the same connection has run. What remains is stated where it applies: a `*Context` is not safe for concurrent use, since its head moves as scopes return, and its response cannot be written after the handler returns, as `net/http` forbids for every `ResponseWriter`. How a request's Context is allocated is [current behaviour](#one-allocation-per-request).

## Current Behaviour

Not guaranteed: the data structures and mechanisms behind the contract above, as they are now. A release may change them without notice, provided the contract holds.

### One allocation per request

The Context is not pooled. Each request:

1. Passes the lifecycle admission gate in `ServeHTTP`, then allocates one Context (a request answered with the [lifecycle 503](lifecycle.md#lifecycle-rejection-503) allocates none)
2. Runs the feature executor and the handler chain ([HTTP features spec](http-features.md#request-execution))
3. Finalizes, emits the access record and cleans up multipart files, on every path including a propagating panic

The one allocation folds the Context, its `Request` and `Response`, embedded by value, and the first four route parameters and the first two values, kept in fixed arrays. The measurement is recorded in [ADR-008](../adr/008-context-design.md#one-allocation-per-request).

### Route parameters

Parameters are stored as parallel key/value slices, so `RouteParam` is an allocation-free linear scan (routes carry a handful of params at most). The map `RouteParams` returns is materialized lazily on its first call.

### The head's nodes

`c.Set` replaces the head with a `context.WithValue` node over it; no custom `Value` implementation exists, and `SetUser` adds a node too. When the head is the node the Context built for a key set again, the new node is built over that node's parent. Keys set in turn add a node each, so once the nodes the Context built over the request's context, or over a scope's, number twice the keys set there, it rebuilds them from the record of `Set` calls, which keeps one entry per key. Neither modifies a node, so a context handed out before keeps its values.

The reapplication at a scope's end is lazy. A scope that ends marks the values set inside it as pending; the first read of the head after it — `c.Context()`, `Request.Context()`, `Std()`, a `Set`, a new scope — builds their nodes over the outer head. Nested scopes that end in turn with no read between them build the nodes once, and `c.Get` and `GetUser` read a pending value from the record of `Set` calls without building any, so an observer that reads only the user builds no node.

### Response copying

`Response.ReadFrom` copies a Reader-only source without allocating a buffer per call. On an uncommitted response the first 32 KiB of the source always pass through `Response.Write` from a framework-pooled buffer, so the commit is recorded by `Response` before anything else can fail. When the underlying `http.ResponseWriter` implements `io.ReaderFrom` (net/http's HTTP/1.1 writer, which keeps its sendfile/splice path for `*os.File` and socket sources on a plaintext TCP connection) the rest of a larger source — or the whole source of an already committed response — is delegated to the writer's `ReadFrom`; otherwise — a compressing or other wrapping writer, HTTP/2 — the copy runs through the pooled buffer and every chunk passes through `Response.Write`. A source implementing `io.WriterTo` writes itself on the pooled path. The delegated source is wrapped in a Response-owned `io.LimitedReader` (no allocation; the type net's sendfile and splice paths unwrap, so the zero-copy path survives) whose remaining count records what the writer consumed, which is how `Size()` stays equal to what the client received.
