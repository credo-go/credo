# ADR-007: Router & Routing

**Status:** Accepted **Date:** 2026-03-01 **Depends on:** ADR-001, ADR-002 **Related:** ADR-008, ADR-009, ADR-010, ADR-017, ADR-018 **Specification:** [Router spec](../specs/router.md) **Guide:** [Routing guide](../guides/routing.md)

## Context

An all-in-one framework (ADR-001) needs a fast, feature-rich router. Go's stdlib `http.ServeMux` (even with Go 1.22 enhancements) lacks regex constraints, named routes, route metadata, and URL generation.

Credo adapts (ADR-002) Chi's radix tree for fast path matching, and Goyave's routing features (route meta, named routes, status handlers, fluent API) for developer experience.

Route meta carries policy that middleware reads, so a reading that fails must not fail open. A key that binds no type makes every reader assert the value's type, and a wrong assertion skips the check it guards; two packages that choose one key name would share one value; and a lookup that walks route, group and App costs every request what a snapshot taken once does not. A group's meta should chain as a route's does, and a route should be able to drop its own value so that its group's shows through.

A mounted handler is a route like any other for the middleware every route gets: authentication applied to every route must cover a mounted path, and a meta-driven middleware must find a route on a mounted request.

A router also decides which spellings of a URL are one route. The path a client sends is percent-encoded: routing must not invent a segment the client never sent, must not let two spellings of one URI reach different routes, and must hand a captured value to the handler, to a nested app and to URL generation without decoding it twice or losing it.

The routing API v1 freezes should have one way to do each thing. A second introspection API beside `app.Routes()` — free functions that take an interface the App satisfies — would freeze a `(method, pattern)` callback that cannot represent a mount, so it skips them silently. An exported alias of the radix tree's route context would expose its internal fields although nothing hands an application one. And a static URL built from a file path written unescaped does not reach a file whose name needs escaping, while a dot-segment in it makes a URL a client resolves out of the static prefix.

Host routing and URL rewrite: [ADR-018](018-host-routing-and-rewrite.md).

## Decision

### Radix Tree

The router is built on a radix tree adapted from Chi, living in `internal/radix/`. The tree supports:

- **Static segments**: `/users/list`
- **Parameterized segments**: `{id}` — matches any single segment
- **Regex-constrained params**: `{id:[0-9]+}` — matches only digits
- **Catch-all (wildcard)**: `{path...}` — matches the remainder of the path, an empty remainder included

The tree uses HTTP method bitmasks for efficient method-based lookup. Chi is the source rather than httprouter (kept as a reference): Chi already supports `{param}` syntax, regex constraints, method bitflags and sub-router mounting, which httprouter would need extensive refactoring to provide.

**A catch-all matches an empty rest.** `/files/{path...}` serves `/files/` with an empty capture, as chi and `net/http.ServeMux` do, and generation accepts an empty catch-all value. Static, regex and plain candidates keep their priority over the catch-all, and a single-segment parameter never matches an empty value. Rejected alternative: a catch-all that needs at least one byte — the prefix with a slash would then never reach the route, so a mount's own root would be redirected to the bare prefix (404 with the trailing-slash redirect off), `Static` would serve `/static/` only through that redirect, and the router would disagree with the rewrite middleware, whose `{name...}` matches an empty rest. Registering `prefix + "/"` for mounts alone was rejected as well: an explicit `GET /admin/` would then collide with the mount, and every other catch-all would still miss its empty rest.

**Endpoint-owned parameter names.** Path parameter names are stored on endpoints, not on tree nodes: a dynamic node is identified by its name-stripped shape (`{}`, `{:regex}`, `{...}`), matching captures values positionally, and the matched endpoint maps them to its own keys. Routes that share a dynamic segment may name it differently (`/customers/{id}` and `/customers/{customer_id}/timeline`), and each handler sees only its endpoint's names. This adapts Chi's endpoint-key model while keeping Credo's strict duplicate policy: the same method on the same shape is a duplicate whatever the names, and structural conflicts — a second regex matcher at one level, or a parameter that ends at another delimiter than the one sharing its node — fail at registration. Rejected alternative: names owned by tree nodes, which would force every route under a shared prefix to agree on one name and turn a naming preference into a "conflicting parameter" registration error, at no gain in matching speed; the positional model needs no such rule and adds no per-request allocation. See [URL Parameters](../specs/router.md#url-parameters).

**A parameter ends at one delimiter per level.** Every route with a parameter at one path level shares one node, and the node ends the parameter's value at one delimiter: the end of the segment — a parameter followed by `/` or by nothing — or the byte that follows the parameter in the pattern (`.` in `{name}.json`). A route whose parameter ends at another delimiter than the routes before it panics at registration, naming both routes, for a parameter and for a regex-constrained one alike. Rejected alternative: Chi's model, one child per delimiter, tried in order with backtracking. It serves `/files/{name}` beside `/files/{name}.json`, but a value `BuildURI` accepts for `{name}`, such as `a.json`, builds a URL that the sibling matches, so a generated URL would not route back to its own route. The cost: a pair no URL matches ambiguously is refused too, such as `/users/{id}/posts` beside `/users/{id}.json`; telling it from an ambiguous pair (`{id}/posts` beside `{id}.json/posts`) depends on the rest of both patterns.

**A catch-all ends its pattern.** Text after a catch-all (`/a/{p...}/x`) panics at registration, in the words `middleware.Rewrite` uses for such a `From` pattern, and so does a catch-all in a `Mount` or `Static` prefix, below which the registration adds its own capture. Rejected alternative: accepting the pattern — the catch-all takes the rest of the path, so the route never matches, and every path under the prefix answers 405.

**A parameter name is used once per pattern.** `/a/{id}/b/{id}` panics at registration, whether the repeat comes from the route, a group or mount prefix joined to it, or a host pattern, as in chi and `net/http.ServeMux`; host and path names share one namespace. Rejected alternative: accepting the pattern under a first-wins or last-wins rule — under either rule one of the two captures stays unreadable.

### URL Round Trip

The router matches the canonical form of the wire path: `URL.EscapedPath()` keeping exactly the escapes RFC 3986 §2.2 protects from normalization — the reserved characters, the slash among them — plus the percent sign against double decoding, and decoding everything else (§2.3). Segment boundaries and reserved spellings therefore come from the client, static text registered as written is met by every equivalent spelling, and a path without escapes costs nothing. Each captured value is decoded exactly once, a regex constraint applies to the whole decoded value that `RouteParam` reports, and `{name}` and `{name:regex}` are single-segment — `{name...}` is the only way to capture several segments. Generation takes decoded values and refuses a value that could not route back. Rewrite targets and mount handoffs are wire-form for the same reason: a percent-encoded value must survive as one parameter through a rewrite before routing or a nested app. Round trips preserve parameter values, not the client's spelling of percent-encoded octets. The [router spec](../specs/router.md#encoded-parameter-values) holds the contract with its positive and negative cases.

Rejected alternatives:

- _Decoding the whole path before routing_: an encoded slash would create a segment the client never sent, and there is no way back.
- _Matching on the raw path alone_: static text with non-ASCII bytes would be unreachable, and two spellings of one URI would route differently.
- _Decoding the reserved characters too_: `/api/a%3Bb` would reach a mounted app as `/a;b`, a different URI.
- _Chi's prefix match (`^(re)` on the raw candidate)_: a constraint could consume part of a segment or span a raw slash, and a tail-bounded parameter would span segments (`/{name}.json` would accept `/a/b.json`), although the grammar says a parameter is one segment.

### The Path as Received

The router matches the path the client sent: it removes no dot-segment and merges no empty segment, so `/a/../b` is not `/b` and `//a` is not `/a`. Browsers and HTTP clients remove dot-segments before they send a request, so a `..` on the wire was sent deliberately; matched as received, it never reaches a handler other than the one for the path that a proxy or a guard in front of the application judged. A parameter may capture `..` as its value, which is the handler's input like any other: a decoded value is data, not a path ([router spec](../specs/router.md#encoded-parameter-values)). The static handler keeps the same rule: it opens the path as it was matched and refuses one that names a file a second way, such as `a//b`, instead of cleaning it ([ADR-017](017-static-file-serving.md)). Files served from `credo.DirFS` they are opened through an `os.Root`, which refuses to leave its root.

Rejected alternative: cleaning the path, or redirecting to its clean form as `http.ServeMux` does — either makes two spellings of a path reach one handler, so the handler a proxy or guard judged for `/a/../b` would differ from the one that serves it.

### Router Lives in Root Package

The router is not a separate package — it lives in the root `credo` package. This eliminates import cycles between router and middleware, enables unified handler/middleware types, and simplifies the API.

### Route Registration

HTTP method shortcuts on `App` and `Group` (`GET`, `POST`, `PUT`, `DELETE`, `PATCH`, `QUERY`, `HEAD`, `OPTIONS`) return a `*Route`, so a name, metadata and route middleware chain onto the registration: `app.GET("/users/{id}", h).Name("user.show").SetMeta(requireAuth, true)`, where `requireAuth` is a `credo.Key[bool]`. Signatures: [router spec](../specs/router.md#api-surface).

### One Write Handle, One Read View

A route has two faces, and each has one type. `*Route` is what a registration returns: it names the route, sets its meta and adds its middleware, and its setters panic once the App is prepared. `RouteInfo` is what a route is read as — its method, pattern, host, name and kind, its resolved meta, and its URL generation — and every reader gets the same one: `c.Route()` and `Exchange.Route()` for the route a request matched, `app.GetRoute(name)` for a named route, and `app.Routes()` for all of them. `GetRoute` returns `(RouteInfo, bool)`, as a `Get` that looks something up reports presence. The view is built once, when the route's chain is compiled, and returned by value, so a request allocates nothing for it. Without a matched route it is the zero `RouteInfo`, whose fields are empty and whose `GetMeta` reports false; `c.HasRoute()` tells the two apart. Rejected:

- _The registration handle at request time_ (`c.Route()` returning `*Route`): it puts setters that panic within reach of every handler, and it gives one datum three spellings — an accessor on the handle, a field of the view, and a string on the exchange.
- _A view that can be nil_ (`*RouteInfo`): a middleware that reads meta and forgets the guard would panic on a 404. The zero value reads as "not set", and `HasRoute` stays the explicit test for a guard that must fail closed.
- _URL generation on the handle as well_: two places to build a URL from, one of them a value a handler should not hold. A caller names the route and builds from `app.GetRoute(name)`.

### Route Meta

Routes, groups and the App carry metadata under typed keys, the same `credo.NewKey[T]` keys that carry request values ([ADR-008](008-context-design.md)): `route.SetMeta(key, v)` checks the value's type at compile time, and `c.Route().GetMeta(key)` returns `(T, bool)` — the route's value, then its groups', then the App's — as `GetUser` does. The name of a key is for diagnostics; identity is the key value, so the meta keys of two packages never collide. A route inherits its group's policy and overrides it locally, and middleware reads policy declaratively from the matched route instead of keeping path allow-lists ([router spec](../specs/router.md#route-meta-system-goyave-inspired), [ADR-010](010-middleware-architecture.md#meta-driven-behavior)). The framework's meta keys are typed: `MetaContentType`, `MetaRequireHeaders`, `MetaRequireQuery`, `MetaAPIVersion` and `MetaScope` are `credo.Key[[]string]`, `MetaMaxBody` is a `credo.Key[int64]`, and `credo.MetaAccessLog` and `credo.MetaRawResponse` are `credo.Key[bool]`, so a value of the wrong type does not compile.

A route's meta is resolved into a per-route snapshot when its chain is compiled, so a request-time lookup does not walk route, group and App. Registration order never decides membership: a value set on a group after its routes were registered reaches them. Introspection reads the same resolution: `RouteInfo.GetMeta(key)` returns a route's resolved value, and a `RouteInfo` enumerates no meta, since a key is reachable only through the value that declares it.

The meta methods share one shape. `SetMeta` and `RemoveMeta` on `Route`, `StaticRoute` and `Group` return their receiver, so a group's meta chains as a route's does; `App.SetMeta` and `App.RemoveMeta` return nothing. `Route` and `StaticRoute` have the `RemoveMeta` that `App` and `Group` have, which removes the route's own value so that its group's shows through. The key rejections — string keys with a type argument at each call, methods on the key beside the Context's — are [ADR-008](008-context-design.md)'s.

### Named Routes & URL Generation

Named routes generate URLs (`RouteInfo.BuildURI`, `RouteInfo.BuildURL`) instead of hard-coding paths; a duplicate name panics at registration. Generation is intentionally strict: a missing, extra or invalid value is an error, never a URL with a placeholder left in or an input silently dropped. Wildcard host patterns such as `*.example.com` match only and cannot generate a concrete host; a named host parameter serves when generation needs the subdomain. Rules and errors: [router spec](../specs/router.md#named-routes--url-generation-goyave-inspired).

**`BuildURL` returns a reference, not a bare host and path.** A path alone cannot address a host-scoped route, so `BuildURL` carries the host: it returns the network-path reference `//acme.myapp.com/users/42` (RFC 3986 §4.2), which is valid as it stands in a `Location` header or a link and takes the scheme of what it is resolved against. A caller that needs an absolute URL prefixes the scheme it knows. For a route without a host it returns what `BuildURI` returns. Rejected:

- _The host joined to the path_ (`acme.myapp.com/users/42`): it is not a URL, and a client resolves it as a relative path below the current one.
- _`BuildURL(scheme string, params ...string)`_: it asks every caller for a scheme where a reference would do, and the route does not know whether TLS ends at the application or in front of it.

**A path a client would change is an error.** The router matches `/wiki/../x` as received, but a browser resolves it to `/x` before it sends the request, so a link built from the value `../x` would name another route. `BuildURI` and `BuildURL` refuse a finished path with a `.` or `..` segment, as `StaticRoute.BuildURI` does.

**A path that would read as a host is an error.** With `//host/path` as the form that carries a host, a result without a host must never begin with `//`: `/{path...}` given the value `/evil.example/x` would build `//evil.example/x`, which a client reads as the host `evil.example`, and a result that is documented as valid in a `Location` header would then be an open redirect built from a parameter value. `BuildURI`, and `BuildURL` of a route without a host, return an error when the path they built begins with `//` — the catch-all at the root with a value that begins with `/`, and a pattern that itself begins with `//`. Such a path cannot be written as a reference without a scheme and a host. `BuildURL` of a host-scoped route is unaffected: the host is written, so `//host//x` is the host and the path `//x`. Rejected:

- _Returning the path as built_: the caller would have to know that one shape of value turns a path into a host, and check for it at every redirect.

### Route Groups

Groups share a prefix and inherit their parent's middleware and metadata ([router spec](../specs/router.md#route-groups-and-sub-routers)).

### Status Handlers

Status handlers are custom handlers for the router's own 404 and 405 answers. They are app-level and consulted for these two codes only: 404 when no route matches, 405 when the path matches but no route serves the method. They are not error handlers — an error a handler returns, a 404 included, goes through the central error pipeline ([ADR-009](009-handler-and-error-handling.md)).

`StatusHandler(code, h)` panics at registration for any code but 404 and 405, with a message naming the two supported codes. Only those two are looked up, so a handler registered for another code would never run — a silent no-op — and supporting more codes is not the remedy: a 5xx handler would re-enter application code inside error rendering, the path that must stay safe when application code has just failed. The panic turns the no-op into a startup failure the developer sees at once. A 403 or 500 response is shaped through the error pipeline's `ErrorRenderer`, not a status handler.

### HEAD Auto-Handling

Every `GET` registration automatically registers a `HEAD` handler that runs the same handler chain. Route middleware and meta added to the GET route reach its HEAD twin, because a twin with a shorter chain would let a HEAD request silently bypass the authentication or rate limit that protects the GET route. An explicit `HEAD` registration overrides the auto-generated one, so an application that wants different HEAD behavior says so ([router spec](../specs/router.md#head-auto-handling)).

### QUERY Method

Credo recognizes RFC 10008 QUERY as a standard safe, idempotent method and exposes the same registration shape on `App` and `Group`: `QUERY(pattern, handler) *Route`. The request content carries the query representation, so handlers normally use `Request.BindBody`; Credo never creates a GET or HEAD twin, because GET query parameters and a QUERY body are different input contracts.

A matched QUERY request must carry a non-blank `Content-Type` ([router spec](../specs/router.md#query-rfc-10008)). The guard is method-level, so it covers mounted handlers too, and it runs inside ordinary middleware so authentication and observability keep their established order. A present header leaves media support and content consistency to `BindBody` or an application parser.

Credo deliberately adds no QUERY-only content-type option, `Accept-Query` helper, reserved metadata key, automatic OPTIONS behavior, cache, or exported method constant. Applications may emit `Accept-Query` directly; a future automatic contract, if justified, must be generic across body-bearing methods.

### Mounting

`Mount(prefix, h)` mounts any stdlib `http.Handler`. A mounted handler answers its exact prefix and every path beneath it, receiving the request with the prefix stripped. A conflicting `Mount` registers nothing: the radix tree has no delete, so `Mount` checks every registration before inserting any ([router spec](../specs/router.md#sub-router-mounting)).

The prefix may carry parameters (`Mount("/t/{tenant}", h)`). A parametric prefix is not text that could be stripped, so the child's path is cut by segment count on the canonical path — a parameter never crosses a slash and an encoded slash stays encoded there — and the prefix's parameters reach the child as stdlib path values (`http.Request.PathValue`), set on a clone of the request. Path values are the one mechanism every mounted handler already reads: a stdlib handler directly, a mounted Credo app through `Request.PathValue`, and no Credo-specific context key crosses the mount boundary. Passing the parent's route context down was rejected: it would hand the child internal captures (`_mount`) and switch a mounted Credo app from its own pooled route context to a pre-filled one, a dispatch path that otherwise never runs. Setting the values on the shallow copy a static mount uses was rejected too: a shallow copy shares the storage behind its path values with the request it was copied from, so the mount would overwrite the values of a request its caller still holds — an `http.ServeMux` in front of the app, or the parametric mount one level up. Refusing parametric prefixes at registration was rejected as well: it turns a pattern the router accepts everywhere else into a startup panic, and it is the worse stdlib interoperation — a stdlib handler mounted under a tenant or version prefix would have to re-parse the path to learn what the router already matched, where path values hand it over through the standard `PathValue`.

There is no root-level `URLParam(r, name)` function. No request an application's code receives carries a route context: the mount installs one for its own wrapper, and the request built for the child replaces it before the mounted handler runs. Such a function is `r.PathValue(name)` under a second name in a mounted handler, and returns an empty string in a stdlib handler inside an ordinary route.

**A mount is a route.** A request a `Mount` matches has a `RouteInfo` of kind mount — the mount's prefix as its pattern, the App's meta, no name and no method — so `HasRoute` is true for it, and its handler runs inside the routed tier that `app.Middleware` adds ([ADR-010](010-middleware-architecture.md)), through a chain compiled as a route's is. A mount belongs to no group and has no route value of its own, so group and route middleware still do not apply to it. Its access record names the mount's pattern, and its introspection entry reports the App's meta. The prefix's parameters stay path values of the child's request: the mount's route carries none, so a routed-tier middleware reads none through `RouteParam`.

### Route Introspection

`app.Routes()` reports the live route surface as `RouteInfo` ([router spec](../specs/router.md#router-interface)), every route and every mount. It is the same view a request reads through `c.Route()` ([One Write Handle, One Read View](#one-write-handle-one-read-view)). `RouteInfo` is built when the route's chain is compiled, and from the route's live fields before that, rather than snapshotted at registration, and reads the resolved meta (route ← group ← app) through `RouteInfo.GetMeta(key)`, whose values are shared with the route and read-only by convention. A mount is opaque: one `RouteKindMount` entry reports its cleaned prefix and forwarded methods, never the internal catch-all pattern or method fan-out; a caller that wants routes only skips the mounts in its loop. Output is a deterministic total order `(Host, Pattern, Method, Kind)`, independent of registration order and host compile-sort state, so route/permission catalogs and golden-file tests are stable. Before the App is prepared, introspection reads live `*Route` fields without locking; it is a post-wiring operation and must not run concurrently with route registration or configuration.

**Alternatives considered:**

- _Snapshot meta at registration_: rejected — `Name`/`SetMeta` are chained after the registration call returns, so a registration-time snapshot would miss them; the view is fixed only when registration is frozen.
- _A separate `LocalMeta` field (route-only, unresolved)_: deferred (YAGNI) — consumers need the resolved view (route ← group ← app); a local-only view can be added later if a use case appears.
- _Deep-cloning meta values_: rejected — selectively cloning `[]string`/map values gives false confidence for custom types (`[]Permission`, `*T`) that cannot be cloned generically, so a value `GetMeta` returns is shared, with a documented read-only-by-convention contract.
- _Enumerating a route's meta_: rejected — a typed key is reachable only through the value that declares it, so an enumeration would hand out values without their types; a catalog reads the keys it knows with `GetMeta`.
- _Registration-order output_: rejected — `compile()` sorts host entries in place, so registration order is not stable across the first request; a total-order sort guarantees deterministic output regardless of compile state.

### One Introspection Call, No Exposed Routing State

The routing API v1 freezes has one way to do each thing. `app.Routes()` is the one introspection call: it returns every route, mounts included, and a loop over it does what `Walk` and `WalkRoutes` did, with `Walk`'s skip of mounts written in the loop. No routing type of `internal/radix` is exported: no exported function returns one, so an alias would only expose its fields. `StaticRoute.BuildURI` builds a URL as `RouteInfo.BuildURI` does — it escapes each segment of the file path, and returns an error for a path it cannot represent, such as invalid UTF-8 or a dot-segment that a client would resolve out of the static prefix — so a generated static URL routes back to the file it names.

### Compile & Freeze

Routes and their middleware chains are compiled once, during the App's preparation, after HTTP registration is frozen; a later registration panics ([lifecycle spec](../specs/lifecycle.md#preparation)).

### Trailing Slash Redirect

When no route matches but the path with its trailing slash toggled does, the router redirects to that path (301 for GET and HEAD, 308 otherwise, so the method is preserved) instead of answering 404. It is on by default ([router spec](../specs/router.md#trailing-slash-redirect)). `server.redirect_trailing_slash` turns it off, and `credo.WithRedirectTrailingSlash(bool)` overrides that key in either direction, as `WithAddr` overrides the address: the option takes a bool because a `Without` option could not turn the redirect on over a `false` in a file. The `Without*` form is for a default-on switch with no configuration key, such as `WithoutRecover` and `WithoutReloadSignals` ([ADR-010](010-middleware-architecture.md#built-in-http-feature-configuration-criterion)).

**Alternatives considered:**

- _Silent fallback (rewrite)_: Hides canonical URL decisions from clients. Client wouldn't know the canonical URL, making debugging harder and creating SEO duplicate-content risk.
- _Middleware-based_: Would require either a blind path normalization (without knowing registered routes) or a double tree lookup. Dispatch-level implementation is more efficient and semantically correct.

## Consequences

**Positive:**

- Fast radix tree matching (adapted from battle-tested Chi)
- Route Meta enables declarative middleware configuration, under typed keys the compiler checks
- Named routes + URL generation prevent hardcoded paths
- Fluent API is readable and chainable
- HEAD auto-handling follows HTTP spec
- Live route introspection (`app.Routes()`) exposes `Name`, the resolved meta through `GetMeta`, and mounts — enabling drift-free route/permission catalogs

**Negative:**

- Adapted radix tree requires maintenance when upstream Chi evolves
- Compile-once means no dynamic route addition at runtime
