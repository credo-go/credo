# ADR-008: Context Design

**Status:** Accepted **Date:** 2026-03-01 **Depends on:** ADR-007 **Related:** ADR-003, ADR-009, ADR-010, ADR-011, ADR-012, ADR-013, ADR-018, ADR-021 **Specification:** [Context spec](../specs/context.md) **Guide:** [Getting started](../guides/getting-started.md#request-and-response), [Proxy trust](../guides/proxy-trust.md)

## Context

Every web framework needs a request-scoped object that provides access to the HTTP request, response writer, route information, and utilities. The design of this object significantly impacts API ergonomics and performance.

Go's stdlib uses the `(http.ResponseWriter, *http.Request)` pair. Echo uses a `Context` interface. Gin uses a `*gin.Context` struct. Each approach has trade-offs between flexibility, performance, and type safety.

The object exists once per request, so its allocation cost is paid on every request. Reusing it saves the allocation, but a reference kept past its request — captured by a goroutine, stored by a hook — then reads a later request's state, another tenant's user included; a caveat in the hook godocs can warn about it but not prevent it, and nothing can detect it after the fact.

The request's values and its `context.Context` must be one thing. A deadline a timeout middleware sets or a span a stdlib middleware adds changes the request's context; a value a middleware records — a tenant, the user — must reach a repository given that context and a mounted stdlib handler, and must survive the end of the layer that set it, or the layers outside it lose the user. Values copied into a request per write cost an allocation each, and a key that binds no type to its name lets two packages share one value by accident and makes every read a type assertion. Request input that is decoded but not validated leaves every handler to remember a second step. Client metadata derived from proxy headers drifts when each middleware derives it on its own.

A public surface frozen at v1 should carry no contract that nothing needs: a reset with no pool to reset for, a type alias that exposes internal fields, a second way to build a `Request` or a `Response` beside the Context that owns them, or a post-match re-dispatch whose pending signal, rewrite limit and second run of group and route middleware no common case uses.

## Decision

### Context as Struct in Root Package

`credo.Context` is a **struct** (not an interface) living in the root package. It is the single request-scoped object passed to all handlers. Its fields are unexported; the [Context spec](../specs/context.md#api-surface) lists its methods.

**Why struct, not interface:**

- Go generic methods need a concrete receiver: the typed user accessors (`c.SetUser`, `c.GetUser[T]`, `c.RequireUser[T]`, [ADR-012](012-authentication-and-authorization.md)) exist because Context is a struct.
- A new helper is a new method, not a change to an interface that every implementation and mock must follow.
- No user implementation can break framework invariants (commit tracking).
- Calls are static, with no interface dispatch on every method call.

**Why root package:**

- Avoids `context/` name collision with stdlib
- Handler signature `func(*credo.Context) error` reads naturally
- No import cycle between router and context

### Request / Response Split

Input and output live on separate objects reached through `c.Request()` and `c.Response()`; Context itself stays a thin carrier of the matched route, the logger, the request's context head and the original client path. `Request` embeds `*http.Request` and adds route and query parameters, binding, and proxy-derived client metadata. `Response` wraps `http.ResponseWriter` with framework-owned commit tracking and the body helpers. A new response format or binding method lands on the side it belongs to without touching Context. The [Context spec](../specs/context.md#api-surface) holds both method sets.

`Request` embeds `*http.Request` so that the whole standard request — `Header`, `Method`, `URL`, `Cookie`, `FormFile`, `TLS`, `BasicAuth`, and what later Go releases add — is the Credo request's without a forwarding method for each, and code written against `net/http` reads it unchanged. Where the embedded request's answer would be wrong for a Credo request, a method of `Request` shadows it: `Context` returns the head ([One Context Head and Typed Keys](#one-context-head-and-typed-keys)), and `PathValue` resolves route parameters first. Stdlib code is handed the standard request through `Std`, which keeps it in step with the head. The cost is an exported field: the embedded request's own `Context()` lags the head after a `Set`, and code can assign the field, which moves no head and which the Context reports in debug mode.

`RouteParam(name)` is the preferred single-value accessor, named for symmetry with `QueryParam` and `RouteParams` rather than Echo's bare `Param`. Parameters are stored as parallel key/value slices, so `RouteParam` is an allocation-free scan; the slices are not exposed (no Echo-style `ParamNames`/`ParamValues`), and `RouteParams` materializes a read-only map only when it is called. A query parameter given more than once is read with `QueryValues(name)`, which returns the slice the request parsed, as `http.Header.Values` does, and must not be modified; `QueryParam` is its first element. A `QueryParams() url.Values` beside `RouteParams()` is rejected: it would hand out the parsed map itself, where a caller's write changes what `QueryParam` and `BindQuery` read, or copy the map on every call. The parsed query is cached for the request with the raw text it was parsed from, and a read that finds another `URL.RawQuery` parses again, so the query `middleware.Rewrite` produces, or any code that sets `RawQuery`, is the one `QueryParam`, `QueryValues` and `BindQuery` read. Rejected: a method `Rewrite` calls to reset the cache, exported for one middleware, which leaves the cache stale for every other writer of `RawQuery`.

The plain-text helper is `Text`, not `String`, because `Response` implements `fmt.Stringer` for debugging. The original client path lives on Context, not Request: it is dispatch state, recorded before any rewrite, and keeping it on Context avoids mutating the wrapped `*http.Request`.

### Route Parameters Are Not Stdlib Path Values

The dispatcher does not set the standard request's path values for a route. Credo code reads parameters through `Request.RouteParam` and `Request.PathValue`, the stdlib-shaped shadow that resolves route parameters first and falls back to the embedded request, so stdlib code handed the embedded request sees none of them. A handler mounted under a parametric prefix keeps receiving the prefix's parameters as path values: the mount hands it a clone of the request whose path values hold them ([router spec](../specs/router.md#sub-router-mounting)).

Rejected: populating them on every request, which would allocate a map per request outside a `ServeMux` pattern and share that map between a request and its `WithContext` copy, so that a value set on one shows through the other.

### Parse, Don't Validate

`Request.BindBody()` and `Request.BindQuery()` decode and, when the target implements `validation.Validatable`, validate in the same call, so a handler holds either a decoded and validated value or an error for the pipeline. The [Context spec](../specs/context.md#bind-methods--parse-dont-validate) has the content types, the decoders and an example.

Binding uses reflection: `encoding/json/v2` for JSON bodies and cached struct-tag reading (`query`, `form`) for query and form values. This is the boundary of the "generics over reflection" principle, which covers DI resolution and rule execution, not decoding.

Request bodies are never decompressed implicitly: a non-identity `Content-Encoding` is rejected with 415 `unsupported_content_encoding` unless the application opted into `app.UseDecompress`, whose decompressed-size bound is what makes accepting compressed uploads safe.

JSON bodies are decoded under strict semantics: exactly one JSON value per body, and no duplicate object members, case-variant repeats included. These are the payloads two parsers can legitimately read differently, so a security layer and the application could act on different values. Member matching keeps v1's case-insensitive behavior for client compatibility. A decode failure is a typed `*credo.BindError` that the error pipeline renders as a 400 [default error envelope](009-handler-and-error-handling.md#default-error-envelope) with top-level `bind_failed` and the exact reason nested, so parse errors are as structured as validation errors, completing the "parse, don't validate" contract. The Context spec lists the [strictness rules](../specs/context.md#strict-json-bodies) and the [reason catalog](../specs/context.md#decode-error-model). Rejected: a depth or member-count limit checked before decoding; the body-size limit already bounds what a decode costs.

Unknown members are **ignored by default** and **rejected under an app-wide opt-in** (`credo.WithStrictBodies()` / `server.strict_bodies`, reason `unknown_field`). The lenient default stands because "must-ignore unknown fields" is the API-evolution norm for public and versioned APIs: clients deployed independently of the server must keep working when the server learns new fields, and the Go ecosystem default is lenient. The opt-in exists for the equally common shape where client and server ship together (one repository, one deploy): there an unknown member is almost always a misspelling or a stale client, and silently dropping it hides the bug until data goes missing. A Route-Meta override is deferred until a concrete need for mixed posture appears. Credo's always-on strictness still targets ambiguity (duplicates, trailing data) — payloads where two parsers could legitimately disagree; strict-unknown is a policy choice and therefore configurable, with the default favouring compatibility. Flipping the default at v1 is not planned.

**XML stays, with a written contract.** `BindBody` decodes `application/xml` and `text/xml` with `encoding/xml`, and `Response.XML` writes it. XML is not a legacy path to be dropped before v1: on the way out it is what a sitemap and a feed are, and on the way in it is the body of the integrations an enterprise application meets, such as bank statement and payment formats, e-invoicing documents and SAML assertions. What the branch lacked was a decision on the points the JSON branch decides, so the binder now states them ([Context spec](../specs/context.md#xml-bodies)):

- Content after the root element, other than the white space, comments and processing instructions XML's grammar allows there, is refused with the reason `trailing_data`, as content after a JSON body's first value is. A second document in one body is the payload two parsers read differently, whatever the format. Rejected: leaving it unread, which is what `xml.Decoder.Decode` does when it returns at the root's end element.
- A repeated element keeps `encoding/xml`'s meaning: every occurrence is appended to a slice field, and the last one sets a field of another kind. Rejected: refusing it as a duplicate, as a repeated JSON member is refused. Repetition is how XML spells a list, so the binder cannot tell a duplicate from the second item of one without a schema.
- The target opts in, by declaring XML names, as a form body binds only fields with a `form` tag; any other target answers 415. The client chooses the decoder with its `Content-Type`, and `encoding/xml` does not read `json` tags, so a type written for JSON would let an XML body set a field that `json:"-"` keeps from the client. In a target that opts in, such a field without an `xml` tag is a developer error. Rejected: an app-wide switch, which opens every route once one needs XML; honoring `json:"-"` while decoding, for which `encoding/xml` has no hook.
- An element or attribute the target has no field for is ignored, with and without `WithStrictBodies`. Rejected: extending strict bodies to XML. The documents named above are extensible by design — a namespace declaration, a schema location and an extension element are all input a target has no field for — and `encoding/xml` has no switch that refuses them.

**A body without a `Content-Type` is refused** with a 415, not read as JSON. A page on another site can send a body without the header, and without the CORS preflight that `application/json` causes, so the default took a protection from an endpoint whose author never chose to. Rejected: keeping the default and pointing to `middleware.CSRF`, which protects only an author who knows of it.

### Proxy-Derived Client Metadata

`Request.Scheme()` and `Request.RealIP()` centralize reverse-proxy metadata. They are request-derived values, not response or routing state, and Request is the one place that Secure, RateLimit, the access log and application code all read, so they cannot disagree about the client. Forwarded headers are default-deny: they are considered only when the immediate peer is in the app's trusted proxy list, which names a Unix-socket peer as `unix`. One header, named by configuration, says the address, and one the scheme; no other is read, because a proxy passes a header it does not write on as the client sent it, and only the operator knows which one it writes. Rejected: an order among several headers, which is wrong for some proxy whatever it is; `X-Forwarded-For` first and the others as a fallback, which leaves a proxy that writes only `X-Real-IP` open to a sent `X-Forwarded-For`; refusing a request that carries more than one, which breaks chains that add both. In a chain, an entry that is no address ends the walk instead of being skipped, since the entries beyond it may be the client's. Both values are cached for the request lifetime. The [Context spec](../specs/context.md#scheme-and-realip) gives the chain walk; the [proxy trust guide](../guides/proxy-trust.md) covers the deployment side.

### Logger

Log enrichment travels in the request's `context.Context`. The App's log handler adds to a record what the record's context carries — the request ID and the attributes added with `c.AddLogAttrs` or `credo.ContextWithLogAttrs(ctx, …)` — so every logger derived from the App's is correlated when it is called with the context: a handler's, a service's that keeps a `*slog.Logger`, a framework module's. It is the rule [ADR-014](014-observability.md#the-telemetry-seams-v1-freezes) set for `trace_id` and `span_id`, extended to the request's own attributes, and it replaces the request-scoped logger the `Context` held, which only a handler reached ([ADR-004](004-dependency-injection-and-infra.md#no-infrastructure-carrier)). The request ID is a field of the request's log node, inherited by every node pushed after it, so the join, `c.RequestID()` and `credo.RequestID(ctx)` read it with the one lookup that finds the attributes, and a record written with a context no request made pays one failed lookup.

`credo.Logger(ctx)` returns the logger for a context: the logger attached to it, else the logger of the App that made it (a request's, a worker run's, a lifecycle call's, a reload callback's, a health check's), bound to the context so that `Info` writes as `InfoContext(ctx, …)` does. It never returns nil. `credo.ContextWithLogger(ctx, l)` attaches a logger, for a test that discards or captures records and for a scope that needs another destination. The request-layer forms stay, as the pairing the surface already has (`c.Set` beside `Key[T].With`, `c.RequestID()` beside `credo.RequestID(ctx)`): `c.Logger()` is `credo.Logger(c.Context())`, `c.SetLogger(l)` is the attachment for the request, and `c.AddLogAttrs` pushes the attribute node onto the request's head. `Context.HasRequestLogger` is removed: it told an emitter outside the framework whether the logger it writes to already carries `request_id`, and the join answers that by writing each key once.

**One key, one value, for what the join adds.** A context attribute is dropped when the record or the logger's `With` steps carry its key at the root; among context attributes the innermost node wins, then an outer one, then the request ID. The join never removes what the call or the logger supplied, so a call that repeats a key the logger holds from `With` is written twice, as `slog` writes it. A grouped logger keeps the context's attributes at the root: with a group open they are applied to the output's handler before the logger's steps are replayed, a cost only a grouped logger pays. Attributes that a handler other than the App's holds from `With` are invisible to the join. The rule is also what makes the join safe over a handler of unknown shape: a foreign handler that wraps the App's is joined by the binding and again by the App's handler, and each key is still written once.

**The framework's own records.** The access record, the error pipeline's records and recovery's are written with the request's context and take their enrichment from the join. The access record and recovery's keep `request_id` as an explicit attribute, which the one-key rule makes the only copy and which a dedicated logger with a handler of its own receives from nothing else; the error pipeline's records have no dedicated logger and take it from the join. The access record's target is `AccessLogConfig.Logger` when configured, else the logger attached to the request, else the App's. A configured logger with a handler of its own keeps the explicit `request_id` and receives nothing from `c.AddLogAttrs`; one derived from the App's is enriched from the context. A WebSocket connection's records follow the same order: the server's configured logger, else a logger attached to the request, else the logger the server settled at its start.

**Fallback.** A context no App made, and a nil context, give `slog.Default()`, bound to the context when it carries log attributes; an application that wants those records in its own sink writes `slog.SetDefault(app.Logger())` in `main`. The App's own logger never comes from `slog.Default()`: an App given no logger writes through its own handler, so a second App built after that line does not wrap the first. A nil logger panics in `ContextWithLogger` and in `c.SetLogger`, as `slog.New(nil)` does.

**Where a request finds its App.** A request served by the App's managed server names the App in its base context, at no cost per request. One served through `ServeHTTP` directly carries an adapter embedded in the `Context`, installed only when the base context does not name the App. The adapter costs no allocation, and the first `Request.Std()` of such a request copies the request even when it set nothing. A request that set a value before `Std()` already copies there, and a request ID is such a value, so the cost falls on a request served by a server the App does not manage, without `UseRequestID`, that hands the standard request to stdlib code before it sets anything. A child App behind `Mount` is named by the node the mount builds for the child's request. A `Context` is never pooled ([One Allocation per Request](#one-allocation-per-request)), and the adapter is one more reason: it is part of a context handed to other goroutines.

**Cost.** Measured against 63e58f1, the commit before the change (2026-12-18, Go 1.27.3; two test binaries run in ten alternating rounds on one CPU). Allocation counts were the same in every round, and a time is given only where p < 0.05. A request that does not log keeps its allocations on every request benchmark (a static and a parametric route, a middleware chain, the request tracer, the access log) and is no slower. Storing the request ID keeps its three allocations, 48 bytes larger, with no significant time difference. A request that adds one attribute and writes no record goes from 23 allocations to 8 and from 937 ns to 503 ns, since no logger is built per request; one that writes one record goes from 23 to 10 at the same time; one that writes five goes from 23 to 18 and is slower, 2.87 µs to 3.74 µs, since each record pays the join and each `c.Logger()` call a binding. A record whose context carries `request_id` and two attributes allocates nothing and costs 168 ns more (273 ns to 441 ns): the attributes are formatted for every record, where a `With` prefix formatted them once per request. A record through a grouped logger goes from no allocation to 11 and from 293 ns to 839 ns. `Request.Std()` on a request that set nothing allocates once before and after under a managed server, and twice where it allocated once through `ServeHTTP` directly; behind a mounted child App it allocates as before under a managed server and once more when the parent is served directly.

Rejected:

- **A logger stored per context as the enrichment mechanism** — only records written through the accessor are enriched, so every layer that logs imports the root package, and a `*slog.Logger` handed to a constructor stays uncorrelated.
- **The framework's own default handler as the fallback for a context no App made** — an application that configured `WithLogger` would have such records written elsewhere in another format, with nothing to say so and no way to redirect them.
- **A cache of the binding reached through the context** — stale once the head moves, and a write to a `Context` from another goroutine.
- **A cached binding in `c.Logger()`** — uncached, a request that writes five records already allocates less than before; the cache would save two allocations per further call and must be dropped whenever a scope closes, since a closed scope restores an earlier generation number. It can be added without a surface change.
- **Binding `context.WithoutCancel(ctx)` in place of the context as it is** — one more allocation per call, and a cancelled context reaches a handler through `InfoContext` already.
- **Removing `c.Logger()`** — a handler would write `credo.Logger(c.Context())` on the line after `c.AddLogAttrs`.
- **The name `WithLogAttrs`** — every top-level `credo.With*` returns an `Option`; `ContextWith…` says what is returned, as `trace.ContextWithSpan` does.
- **A no-op for a nil logger, or a reset by `c.SetLogger(nil)`** — an unset field would look like an attachment, and a scope that wants the earlier logger keeps the earlier context.
- **Joining the context's attributes into a dedicated logger with a handler of its own** on the framework's records — a dedicated access log carries what the application chose.
- **Returning the raw request from `Std()` when the adapter is the only difference** — a wrapped stdlib middleware would derive the inner head from a context without the App, and every handler after it would log to `slog.Default()`.
- **A `BaseContext` function for a server the App does not manage** — a new surface for one allocation on a narrow path; it can be added later without a break.

### What May Travel in a Context

A value travels in a `context.Context` when it is runtime infrastructure or metadata of the request or run, it rides the active execution naturally, and its absence has a safe fallback: the logger (absent: `slog.Default()`), log attributes and the request ID (absent: none, the empty string), a span (absent: no span), a typed request value (absent: `false`). Business dependencies and configuration sections stay constructor parameters, wired by hand or through DI: none has a meaningful fallback, and in a context they would lose the visible signature, the failure at start, the reload's tracking and the dependency-ordered shutdown.

Rejected:

- **A configuration section read from a context** — unregistered, it gives up the failure at start and the reload's atomic tracking; registered, it is a second way to read a section, with a missing key that is either a silent default or a panic in a unit test, and it still cannot build what is constructed at start (a database, an HTTP client).
- **An authenticated user read from a context** ([ADR-012](012-authentication-and-authorization.md#backing-store)) — a principal is security state with no safe default, so services would authorize from a context where an explicit parameter is a compile-time contract; and the user is keyed by its exact Go type, which misses across layers or makes a domain package import the HTTP layer's type.
- **A locale read from a context** — `Context.Locale` is lazy so that a request that translates nothing pays no detection, and work done after the request (an email, a document) needs the recipient's stored locale, not the caller's header.
- **A clock in a context** — `testing/synctest` gives a test deterministic time for `time.Now` and `time.Sleep`.
- **Application services, the App and the matched route read from a context** — a service has no fallback and becomes a hidden dependency; the route is the HTTP layer's.

A value an application wants across layers, such as an audit actor or a tenant, is a `credo.Key[T]` of its own: set in a middleware with `c.Set` and read with `Key[T].From`. Metrics read from a context and tracing accessors are deferred to the observability module ([ADR-014](014-observability.md#the-telemetry-seams-v1-freezes)).

### Request Context Access

`credo.Context` deliberately does **not** implement `context.Context`. Its head moves as scopes open and return ([below](#one-context-head-and-typed-keys)), so a `*Context` held as a `context.Context` — handed to a goroutine or stored — would not be one fixed context, and a `*Context` is not safe for concurrent use. `c.Context()` returns the head as it stands: a fixed node, whose values do not change after it is handed out.

Pass `c.Context()` to functions expecting `context.Context` (database queries and transactions, downstream requests). The returned context is canceled when the request completes; for work that must outlive the request, detach it with `context.WithoutCancel(c.Context())`.

### One Context Head and Typed Keys

The Context holds the request's current `context.Context` as its head. `c.Context()` and `c.Request().Context()` return it. Request values are typed keys over the head:

```go
var Tenant = credo.NewKey[*TenantInfo]("tenant")

c.Set(Tenant, t)       // a value of another type does not compile
t, ok := c.Get(Tenant) // t is a *TenantInfo
```

`c.Set` replaces the head with a `context.WithValue` node over it, so no request is copied for a value and no custom `Value` implementation exists; the key is the context key. One key type, `Key[T]`, serves request values and route meta ([ADR-007](007-router-and-routing.md#route-meta)). Its name is for diagnostics; identity is the key value, so the keys of two packages never collide: two `NewKey` calls with one name are two keys, where two message keys with one text are one catalog key ([ADR-009](009-handler-and-error-handling.md)). A zero `Key[T]`, declared without `NewKey`, panics in every method that takes a key, since all zero keys of one type would be one context key. The user accessors stay as shortcuts over a generic key whose type stays unexported, so the user has no `context.Context` accessor ([ADR-012](012-authentication-and-authorization.md#backing-store)).

**Reading and attaching without the Context.** Code that holds only a `context.Context` — a service, a repository, a stdlib handler, a worker's run, a test — has no `*Context` to call `Get` on. The key carries the two methods it needs: `k.From(ctx)` returns `(T, bool)`, the zero value and false for a nil context, an absent key or a nil interface value, as `c.Get` does in a handler and `ex.Get` in an observer; `k.With(ctx, v)` returns a context that carries the value and panics for a nil context, as `context.WithValue` does. Both panic for a zero `Key`, as every method that takes one does. Each holder has one form: a handler sets and reads through the Context, whose `Set` keeps the value for the rest of the request across scopes and whose `Get` reads a value pending reapplication without building its node; code that holds a `context.Context` reads and attaches through the key. A method named `With` on a value returns a derived value, as `slog.Logger.With` does; the verb convention's `With`/`Without` names the options passed to `New`, and the convention in `doc.go` says so. The request ID follows the same pairing: `c.RequestID()` in a handler, `credo.RequestID(ctx)` from a context, a function because its key stays unexported.

**Scopes.** A layer that derives a context derives it from the head and makes the result the head of the inner chain, so `middleware.Timeout`'s deadline and a span a wrapped stdlib middleware adds are visible through `c.Context()`. `c.Within(ctx, next)` is the one way a layer opens a scope: it makes `ctx` the head of the inner chain, keeps the embedded request in step with one copy per scope, runs `next`, and reverts when `next` returns or panics. The deadline or span ends with its scope, while the values set through `c.Set` inside it are applied again over the outer head, in the order of their `Set` calls, so a user set inside a scope before a panic is still the request's user for the error rendering, the observers and the access record: a user or a tenant is a fact about the request, not about one layer. The framework's own records for the request — the error pipeline's, the access record, the recovery record, an observer's panic, a compression failure — are logged with the head, never with the embedded request's context, so a log handler that reads a tenant from the record's context finds it in each. The scope's end, which runs deferred, only marks those values pending; the first read of the head after it — `c.Context()`, `Std()`, a `Set`, a new scope — builds their nodes, so nested scopes that end in turn build them once, and `c.Get` and `GetUser` read a pending value from the record of `Set` calls without building any. A value the scope owns, such as a transaction or a span, goes into the context given to `Within` and ends with it. A key set again and again does not lengthen the chain without bound: a node built over the Context's own node for that key is built over its parent, and once the Context's nodes over a head number twice the keys set there, they are rebuilt from the record of `Set` calls; neither modifies a node, so a context handed out before keeps its values. The [Context spec](../specs/context.md#context-head-and-typed-keys) states the edges: a retrying middleware, a stdlib middleware that runs the next handler on another goroutine or passes on an unrelated context, and a mounted Credo App.

**The stdlib boundary.** `c.Request().Std()` is the one accessor for the standard request: the embedded `*http.Request` when it already carries the head, otherwise a copy with the head that replaces the embedded request. `WrapStdMiddleware` and `Mount` hand the request on through it and take the context of the request the stdlib code passes on as the head of the inner chain. `c.Request().Request` stays the embedded field; its `Context()` lags the head after a `Set`, and in debug mode the Context reports, once per route, an embedded request it did not install.

**Cost.** On a nested chain — a span a wrapped stdlib middleware adds, `middleware.Timeout`, an authentication middleware that sets the user, a handler that sets a value it reads from the request, and an access-log filter that reads the user after the response — the head costs no time against a request copy per value and a string store, which lose the user (793.9 ns against 797.6 ns, p=0.436, `-count=10 -benchmem`), allocates 17% fewer bytes (1.196 KiB against 1.447 KiB), and makes the same 15 allocations. A constant set through the generic `Set[T]` costs one allocation and about 1% time (+1.2%, p=0.019) that an untyped `Set` avoids by boxing the constant statically; a value computed per request is boxed either way.

Rejected:

- `WithContext` as the scope method's name: `With` names construction options in Credo, and the standard library's `WithContext` returns a copy where this runs a chain.
- Adopting a replaced request's context as the head, which no scope would ever revert.
- A mutable store behind `Value`, which does not conform to the `context` contract however it is documented.
- A chain of the Context's own, rooted once at the request's context, which a deadline or span added later never reaches.
- Values that end with their scope, which loses a user set inside `middleware.Timeout` or a wrapped stdlib middleware.
- Values in a table of the Context's own, which a repository given `c.Context()`, a mounted stdlib handler and a wrapped stdlib middleware would no longer reach.
- Keeping the embedded request in step on every `Set`, a request copy per value.
- Reverting a retry attempt's values when `next` returns an error, since the Context cannot tell a retry from a middleware that handles the error and goes on, and a user set before the failure is still the request's user.

Rejected for the keys:

- String keys with a type argument at each call, which bind no type to the name and let two packages share one value.
- A raw `ctx.Value(k).(T)` as the documented way to read a value from a `context.Context`: an assertion at every read, and a wrong `T` is a silent miss.
- Package functions, `credo.ValueFrom(ctx, k)`: a second spelling beside the key's own methods.
- Exporting the request ID's key, to be read with `From`: a caller could then attach a request ID the feature did not issue.
- Converting between `T` and `*T` on a mismatch, which loses the caller's writes and which a typed key cannot produce.
- A context reader for the user, the accessor ADR-012 refuses: the user's key type stays unexported, so no `From` reaches it.
- `NewValue` with `SetValue`/`GetValue`, whose constructor makes a key, not a value.

### One Allocation per Request

The Context is not pooled. Each request allocates one Context, which embeds its `Request` and `Response` by value and keeps the first four parameters and the first two values in fixed arrays, folding the five pooled allocations — the Context, its `Request` and `Response`, and the two parameter arrays — into one. A `*Context` kept past its request reads that request's state, `GetUser` included, never another request's. What remains of the old caveats is stated where it applies: a `*Context` is not safe for concurrent use, since its head moves as scopes return, and its response cannot be written after the handler returns, as `net/http` forbids for every `ResponseWriter`. The Context, Request and Response keep a back-reference to their App, set when the Context is built; through it request-time code reaches the installed i18n feature, the renderers, the JSON profile and the trusted proxies without the App being exposed on Context.

**Measurement.** The pooled build is measured against the unpooled one, after the typed keys have settled the Context's layout, with a CPU-bound realistic handler such as a small JSON encode, at saturation — requests per second, CPU and allocations per request — and p99 at a fixed load; a handler that waits on I/O would hide the difference by construction. The measurement prices the change and does not decide it. Expected in advance: a cost well inside 5%, since one allocation is small against the ones `net/http` makes per request; a larger cost is answered in the layout, not by keeping the pool.

The numbers, measured when the change shipped (Windows 11, AMD Ryzen 7 9700X, Go 1.27): a server process with `GOMAXPROCS=4` serving a handler that encodes a three-item JSON payload, driven over loopback by a separate client process with 64 keep-alive connections; five alternating rounds of ten seconds per build, medians shown. The fixed load is an open loop at 30,000 requests per second, latency measured from each request's scheduled time; it counts only the rounds in which every request connected.

| Measure | Pooled | Unpooled | Change |
| --- | --- | --- | --- |
| Requests per second at saturation | 144,374 | 139,755 | −3.2% |
| Server CPU per request | 25.29 µs | 26.10 µs | +3.2% |
| Allocations per request (server process) | 23.08 | 24.10 | +1 |
| p50 / p99 at 30,000 requests per second | 274 / 549 µs | 274 / 551 µs | none measurable |

The added allocation is the Context itself, 896 bytes. In-process benchmarks without a network or a server in between, where nothing else is allocated, show it whole: `ServeHTTP_Static` goes from 99.8 to 194.4 ns and from 1 to 2 allocations, `ServeHTTP_JSON` from 316.9 to 420.0 ns, and the parallel variants more, since sixteen goroutines allocating and nothing else is the allocator's worst case. Behind `net/http` and the handler, which together allocate some twenty-three times per request, the cost is the 3.2% above, inside the 5% expected in advance.

Rejected: keeping the pool when the unpooled build is more than 5% worse, which would price a read of another tenant's user against throughput; and detecting use after release instead, which a counter inside the object cannot do, since a retained bare pointer reads the reused object's new counter.

### Pruned Context APIs

Three leftovers of earlier shapes and the Context's parallel APIs leave the public surface before v1 freezes it:

- `Response.Reset`: only the Context pool resets a response, the pool is gone, and an application has none to reset.
- The `RouteContext` alias of the internal radix type: no exported function returns one, so it only exposes the fields.
- `NewRequest` and `NewResponse`: a test that exercises a `Request` or a `Response` takes it from a Context built with `NewContext`, and a handler test runs through `testutil.NewApp` and `ServeHTTP` ([ADR-003](003-application-architecture.md)).
- `Context.Rewrite` and `IsRewriting`: the common cases have their own path, static's SPA mode and `middleware.Rewrite` before routing, while the post-match re-dispatch would freeze at v1 with its contract and adding it back later is additive ([ADR-018](018-host-routing-and-rewrite.md)).

Kept: `NewContext`, with which the hooks that take a `*Context` — a locale detector, a `Skipper`, an `ErrorRenderer`, an `Authenticator` — are unit-tested, and a `Request` or a `Response` with them; its godoc names what a Context built without an App lacks.

## Rejected Alternatives

| Alternative | Reason |
| --- | --- |
| Context as interface | Generic methods need a concrete receiver; every new helper changes the interface; user implementations can break framework invariants |
| Separate `context/` package | Collides with stdlib `context` |
| `FormValue()` on Context | No shortcut that bypasses "parse, don't validate": `Bind*` is the supported path, while the embedded `*http.Request` still exposes raw form access |
| A `Request` that does not embed `*http.Request`, holding it unexported and forwarding a curated set | Every stdlib accessor, and each one a Go release adds, would need a Credo method or stay out of reach; code written against `net/http` would be rewritten; and `Std` would still hand the standard request out, so the request stays reachable while its methods are duplicated |
| `SetRequest()` on Context | Lets the request drift from the Context's head, encourages unsafe patterns; middleware that must change the request's context opens a scope with `c.Within(ctx, next)` |
| `ParseBody`/`ParseQuery` names | `Parse` describes decode-and-validate better, but the ecosystem name `Bind*` (Echo, Gin, Fiber) reduces friction |
| Per-call `BindBody(target, opts...)` strict switch | Mixed posture inside one service makes the contract hard to reason about; JSON-only knob with no `BindQuery`/form counterpart — strict bodies is app-wide (`WithStrictBodies`) |

## Consequences

**Positive:**

- One allocation per request holds the Context, its Request and Response and the first parameters, and a `*Context` kept past its request reads only that request
- Request/Response split provides clean API surface
- A `Validatable` target is validated in the same call that decodes it
- Centralized `Scheme()` and `RealIP()` prevent middleware-specific proxy trust drift
- Context() exposes the request's context.Context for stdlib interop without implementing it on the struct
- A record written with the request's context is correlated, whichever layer and whichever logger derived from the App's writes it

**Negative:**

- Struct cannot be extended by users (mitigate: typed keys with `c.Set`/`c.Get`)
- `app` back-reference creates coupling (but needed for ErrorRenderer, i18n)
