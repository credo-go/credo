# Middleware Guide

This guide explains how to use, configure, and write middleware in Credo. For internal design rationale, see the [Middleware Spec](../specs/middleware.md) and [ADR-010](../adr/010-middleware-architecture.md).

---

## Quick Start

```go
package main

import (
    "log"

    "github.com/credo-go/credo"
)

func main() {
    app, err := credo.New()
    if err != nil {
        log.Fatal(err)
    }

    // Panic recovery is on by default. Request IDs, access logging and
    // compression are framework features, enabled explicitly:
    app.UseRequestID()
    app.UseAccessLog()

    app.GET("/", func(c *credo.Context) error {
        return c.Response().Text(200, "ok")
    })

    if err := app.Run(); err != nil {
        log.Fatal(err)
    }
}
```

---

## The Middleware Type

Credo middleware has a single type:

```go
type Middleware func(next credo.Handler) Handler
```

A middleware receives the next handler in the chain, wraps it, and returns a new handler. This is the classic "onion" model: the outermost middleware runs first on the way in and last on the way out.

```go
func Timer(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        start := time.Now()
        err := next(c)
        duration := time.Since(start)
        c.Response().Header().Set("X-Duration", duration.String())
        return err
    }
}
```

---

## Middleware Tiers

Credo has four tiers for middleware registration. Each one says when it runs and what it covers:

| Tier | Registration | Scope | Runs on 404/405? |
| --- | --- | --- | --- |
| **PreRouting** | `app.PreRouting(m...)` | Every request, before the route is matched | Yes |
| **Routed** | `app.Middleware(m...)` | Every route of the App — in groups, host groups, static routes and mounts — after the match | No |
| **Group** | `group.Middleware(m...)` | Routes under that group | No |
| **Route** | `route.Middleware(m...)` | Single route only | No |

### PreRouting Middleware

`PreRouting` middleware runs on **every** request, before the router matches it, including unmatched routes (404) and method-not-allowed (405). Use it for concerns that must answer or decorate a request no route serves.

```go
app.PreRouting(
    middleware.CORS(),
    middleware.Secure(),
)
```

Without a tier before routing, a 404 response would bypass CORS and security headers. The `PreRouting` tier closes that gap. It cannot read the route: none is matched yet. (Panic recovery, request IDs, access logging and compression are framework features rather than middleware — see [Framework Features](#framework-features-not-middleware) below — and they cover 404/405 responses as well.)

### Routed Middleware

Routed middleware runs on every route the App serves, after the match, so it reads the route and its meta. It is the place for authentication and other meta-driven middleware that must cover every route, including a mounted handler, without being repeated on each group:

```go
app.Middleware(
    authMiddleware,
    middleware.ContractGuard(),
)
```

It never runs for the router's own 404 and 405: those requests have no route.

### Which Tier Each Middleware Belongs To

A middleware that acts before the match, or on a request no route matches, stays on `PreRouting`; one that reads the route goes on the routed tier, a group or a route:

| Middleware | Tier | Why |
| --- | --- | --- |
| `CORS` | PreRouting | answers a preflight, an `OPTIONS` request for which the router has no route; on the routed tier the router's 405 would answer it |
| `Rewrite` | PreRouting | changes the path that routing matches |
| `Secure` | PreRouting | its headers cover the router's 404 and 405 |
| `ratelimit.Middleware` | PreRouting | its budget covers the router's 404 and 405 |
| `CSRF` | either | needs no route |
| `auth.Middleware`, `ContractGuard` | routed, Group or Route | read the route and its meta |

CORS on the wrong tier fails quietly: `app.Middleware(middleware.CORS())` adds the headers to a matched `GET`, a preflight gets the router's 405 without them, and the browser says only that the preflight failed. In debug mode (`credo.WithDebug()` or `server.debug`) the first preflight the router refuses with its own 404 or 405 is logged at Warn with its path, naming the remedy:

```text
credo: the router refused a CORS preflight that no middleware answered. The routed tier (app.Middleware, a group's or a route's middleware) does not run for the router's own 404 and 405, so CORS registered there never sees a preflight no route serves. Register it before routing: app.PreRouting(middleware.CORS(...))
```

The record is written once per App. An application that refuses cross-origin requests on purpose sees it in debug mode too, the first time a client sends a preflight, and may ignore it.

### Group Middleware

Group middleware runs only on routes within that group. Apply it after creating the group:

```go
api := app.Group("/api/v1")
api.Middleware(authMiddleware)

api.GET("/users", listUsers)       // authMiddleware runs
api.POST("/users", createUser)     // authMiddleware runs

public := app.Group("/public")
public.GET("/status", statusCheck) // authMiddleware does NOT run
```

Group middleware is inherited by sub-groups:

```go
api := app.Group("/api")
api.Middleware(authMiddleware)

admin := api.Group("/admin")
admin.Middleware(requireAdmin)

// /api/admin/stats runs: authMiddleware -> requireAdmin -> handler
admin.GET("/stats", adminStats)
```

### Route Middleware

Route middleware applies to a single route. Use the fluent API:

```go
app.GET("/admin/dashboard", adminDashboard).
    Middleware(requireAdmin, auditLog)
```

### Execution Order

```
Request
  -> Framework features (request ID, request decompression, compression writer)
    -> PreRouting middleware (outer to inner)
      -> match
        -> Routed middleware (outer to inner)
          -> Group middleware (outer to inner, parent to child)
            -> Route middleware (outer to inner)
              -> Handler
            <- Route middleware
          <- Group middleware
        <- Routed middleware
    <- PreRouting middleware
  <- Framework error rendering, panic recovery, finalization, access log
Response
```

All middleware chains are precompiled at startup. There is no per-request allocation for middleware dispatch. The framework features around the chain run in that fixed order whatever order their `Use*` calls were made in.

---

## Writing Custom Middleware

### Basic Pattern

A middleware is any function matching `func(credo.Handler) credo.Handler`:

```go
func RequestTimer(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        start := time.Now()

        err := next(c)

        duration := time.Since(start)
        c.Logger().InfoContext(c.Context(), "request duration",
            "path", c.Request().URL.Path,
            "duration", duration,
        )

        return err
    }
}

app.Middleware(RequestTimer)
```

### Pre-Handler Logic (Before)

Run code before the handler executes:

```go
func RequireJSON(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        ct := c.Request().Header.Get("Content-Type")
        if ct != "" && !strings.HasPrefix(ct, "application/json") {
            return credo.NewHTTPError(415)
        }
        return next(c)
    }
}
```

### Post-Handler Logic (After)

Run code after the handler executes:

```go
func AddServerHeader(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        err := next(c)
        c.Response().Header().Set("X-Powered-By", "Credo")
        return err
    }
}
```

### Short-Circuiting

Return an error or write a response without calling `next` to stop the chain:

```go
func MaintenanceMode(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        if isUnderMaintenance() {
            return credo.NewHTTPError(503)
        }
        return next(c)
    }
}
```

### Error Handling in Middleware

Middleware can inspect and transform errors returned by downstream handlers:

```go
func ErrorEnricher(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        err := next(c)
        if err != nil {
            c.Logger().ErrorContext(c.Context(), "handler failed",
                "path", c.Request().URL.Path,
                "error", err,
            )
        }
        return err
    }
}
```

Always propagate the error unless you have a specific reason to swallow it. Credo's error pipeline handles classification and response formatting.

---

## Config Struct Pattern

Middleware with options uses an optional config parameter:

- `Middleware()` — creates the middleware with its defaults
- `Middleware(cfg)` — creates the middleware with the fields you set; **a field you leave out keeps its default**

One rule reads every config struct: a zero field selects its default. Passing a config never drops the defaults of the fields it does not mention, so there is no `DefaultXConfig()` to start from; write the struct literal with the fields you want to change. Turning off something that is on by default takes an explicit field, such as `SecureConfig.DisableXFrameOptions`.

```go
// The defaults
app.PreRouting(middleware.CORS())

// Four fields set; every other field keeps its default
app.PreRouting(middleware.CORS(middleware.CORSConfig{
    AllowOrigins: []string{"https://example.com", "https://app.example.com"},
    AllowMethods: []string{"GET", "POST", "PUT", "DELETE"},
    AllowHeaders: []string{"Authorization", "Content-Type"},
    MaxAge:       3600,
}))
```

---

## Framework Features (Not Middleware)

Panic recovery, request IDs, access logging, response compression and request decompression are framework-owned HTTP features of the root package. They run outside the middleware chain — before `PreRouting` middleware on the way in and after error rendering on the way out — so they see the final response, error envelopes and panic responses included, and cannot be scoped to a group or route. Each has exactly one public path:

| Feature | Default | Enable / configure |
| --- | --- | --- |
| **Recovery** | On | `credo.WithRecoverConfig(cfg)` customizes; `credo.WithoutRecover()` disables (wins regardless of option order) |
| **RequestID** | Off | `app.UseRequestID(cfg...)` |
| **AccessLog** | Off | `app.UseAccessLog(cfg...)` |
| **Compress** | Off | `app.UseCompress(cfg...)` |
| **Decompress** | Off | `app.UseDecompress(cfg...)` |

A `Use*` call takes zero configs for the defaults or one config; it panics for more than one config, when called twice, or after the app has prepared to serve (`Run`, the first `ServeHTTP`) or shut down. The window stays open after `app.Finalize()`, so a feature or renderer can be configured from a DI-resolved service. Leaving a call out leaves the feature off. The full contract, including failure handling, is in the [HTTP features spec](../specs/http-features.md).

```go
app, _ := credo.New(credo.WithRecoverConfig(credo.RecoverConfig{
    StackSize: 16 << 10, // bytes of stack captured in the panic record
}))
app.UseRequestID()
app.UseAccessLog()
app.UseCompress()
```

### Recovery

Recovery is the outermost layer and covers everything: user middleware, handlers, renderers, locale detectors and access-log filters. A panic is logged as `panic recovered` with a stack trace and rendered as a generic 500 through the error pipeline, unless the response was already committed or hijacked. `http.ErrAbortHandler` is re-panicked so the server aborts the connection.

```go
app, _ := credo.New(credo.WithRecoverConfig(credo.RecoverConfig{
    Logger:            panicLogger, // nil: the logger attached to the request, else the App's
    DisableStackTrace: false,
    StackSize:         8192,        // maximum bytes of stack trace; 0 selects 8192
}))
```

`credo.WithoutRecover()` turns recovery off — for tests that want panics to propagate, or for an application-owned recovery layer. Request cleanup (compressor finalization, access-log observation, Context release) still runs while the panic propagates. There is no per-group recovery; a group that needs its own policy writes ordinary middleware that recovers and returns an error.

### RequestID

`app.UseRequestID()` gives every request an ID: the incoming `X-Request-Id` value when it is present, within the length limit and made of safe characters, otherwise a freshly generated 128-bit cryptographic ID. The ID is echoed on the response header, readable through `c.RequestID()` in a handler and `credo.RequestID(ctx)` from the request's context, and written as `request_id` on every record written with the request's context through the App's logger or a logger derived from it, so handler logs, a service's logs, the access log and panic records carry it.

```go
app.UseRequestID(credo.RequestIDConfig{
    Header:    "X-Correlation-Id",
    Limit:     128,
    Generator: func() string { return uuid.NewString() },
})

func myHandler(c *credo.Context) error {
    reqID := c.RequestID() // "" when UseRequestID is not installed
    c.Logger().InfoContext(c.Context(), "processing")
    return c.Response().JSON(200, map[string]string{"id": reqID})
}
```

The ID is on the request's context before the first `PreRouting` middleware runs, and every context derived from it carries it. A service, an outbound client or a job enqueuer that is handed the request's context reads it with `credo.RequestID(ctx)`, without a parameter threaded through every call:

```go
func (b *BillingClient) Charge(ctx context.Context, amount int) error {
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, nil)
    if err != nil {
        return err
    }
    if id := credo.RequestID(ctx); id != "" { // "" outside a request
        req.Header.Set("X-Correlation-Id", id)
    }
    // ...
}
```

Only the feature issues an ID: there is no way to set one. A mounted Credo App reads its parent's ID unless it installs `UseRequestID` itself.

RequestID and AccessLog are independent: access records carry an empty `request_id` when only access logging is installed.

### AccessLog

`app.UseAccessLog()` logs each completed request with structured attributes: method, path, status, bytes, duration, real client address, user agent, request ID and the matched route pattern, and the application's own attributes in an `attrs` group. It observes the final response after error rendering, recovery and compressor finalization, so status, bytes (post-compression, as accepted by the transport) and duration are final. Log level follows the status: 1xx/2xx/3xx = Info, 4xx = Warn, 5xx+ = Error.

```go
app.UseAccessLog(credo.AccessLogConfig{
    Logger:   accessLogger,    // nil: the logger attached to the request, else the App's
    MinLevel: slog.LevelInfo,  // nil: Info
    Skipper:  func(c *credo.Context) bool { return c.Request().URL.Path == "/metrics" },
    ResultFilter: func(ex *credo.Exchange) bool {
        return ex.Status() >= 400 || ex.Duration() >= time.Second
    },
    Attrs: func(ex *credo.Exchange) []slog.Attr {
        tenant, _ := ex.Get(TenantKey) // var TenantKey = credo.NewKey[string]("tenant")
        return []slog.Attr{slog.String("tenant", tenant)}
    },
})
```

- **Skipper** runs before routing, so decide from request-level data (path, headers). Return `true` to skip.
- **Route or group meta.** Set `credo.MetaAccessLog`, a `credo.Key[bool]`, to `false` on a route, or on a whole group through inheritance; a route-level value overrides its group's, so you can silence a group and keep one route loud. Health probes (`/health`, `/ready`) are silent by default — re-enable them with `HealthConfig{LogRequests: true}`.

```go
app.GET("/metrics", metricsHandler).SetMeta(credo.MetaAccessLog, false)

internal := app.Group("/internal")
internal.SetMeta(credo.MetaAccessLog, false)                          // silence everything under /internal
internal.GET("/audit", auditHandler).SetMeta(credo.MetaAccessLog, true) // ...except this one
```

- **MinLevel** admits records at or above a level without changing their actual level: `slog.LevelWarn` keeps 4xx and 5xx except a 499 (a client that went away, recorded at Info), `slog.LevelError` keeps 5xx only. Pass a concurrency-safe `*slog.LevelVar` to change the threshold at runtime; it is read once per eligible request.
- **ResultFilter** runs after the final response, after meta silencing and the MinLevel check, on the `*credo.Exchange`, the record every observer reads. Return `true` to emit. MinLevel and ResultFilter intersect: `Warn` would reject successful requests before the filter, so the filter cannot restore slow `2xx` entries. The `Exchange` is valid only during the call and the callback may run concurrently; copy what you keep and synchronize mutable state. A filter that panics is logged as a framework error and the record is skipped; the response is unaffected. The request's values and the user are read as on the Context:

```go
ResultFilter: func(ex *credo.Exchange) bool {
    user, ok := ex.GetUser[User]()
    return (ok && user.TenantID == "audit-all") || ex.Status() >= 400
},
```

- **Attrs** adds the application's attributes to a record that will be emitted — after meta silencing, MinLevel and ResultFilter, and only when the logger is enabled for the record's level — inside one `attrs` group, so an attribute such as `status` never shadows the framework's. `attrs` is reserved on the access record. Return a fresh slice; the framework keeps it. An `Attrs` that panics is logged and the record is emitted without the group.

- **Logger** routes access records to a dedicated sink. The record is written with the request's context and carries the request ID once, whatever the target. A logger derived from the App's, `app.Logger().With("stream", "access")`, also carries what the request's context does, the attributes added with `c.AddLogAttrs` included; one with a handler of its own, a JSON logger on its own file, receives the standard fields and the request ID alone.

When the final served path differs from the client path because of `middleware.Rewrite()`, the entry includes `path_original`. Every entry carries `otel.event.name=credo.http.access`, which names the record's class for a log pipeline. When a route matched, it also carries `route`, the registered pattern (`/v1/jobs/{job_id}`) rather than the concrete path. Credo does not transform log fields itself; a deployment that must not persist identifiers from paths keeps `route` and drops `path`/`path_original` in the configured logger, using `slog.HandlerOptions.ReplaceAttr`.

The access log is one observer of the final response. `app.AddObserver(o)` adds another — a metrics exporter, an audit sink — that receives the same `*credo.Exchange`, with the classified error code and whether a panic was recovered besides the fields above; observers run in registration order, and one that panics is logged and skipped while the next one still runs:

```go
type latency struct{ hist *Histogram } // a histogram of your metrics library

func (l latency) Observe(ex *credo.Exchange) {
    l.hist.Record(ex.Context(), ex.Duration(), ex.Route().Pattern, ex.Status())
}

app.AddObserver(latency{hist: h})
```

`ex.Context()` is the request's context as it stands when the response is final, with every value set during the request; it may be kept after `Observe` returns.

Tracing encloses more than an observer sees. `app.UseRequestTracer(t)` installs the App's one tracer, which the [observability module](observability.md) provides: it is called at the executor's entry, before the request ID and every middleware, returns the context the request's context starts from (a span, which the handler's records and `ex.Context()` carry) and an end function called after the observers with the final `Exchange`. Health probes are not traced.

Turning access logging off does not silence anything else: panic records, server errors, lifecycle, health and application logs keep flowing through their normal loggers and levels.

### Compress

`app.UseCompress()` compresses responses with gzip or deflate according to the client's `Accept-Encoding` header. Only textual content types are compressed by default; responses that already carry a `Content-Encoding`, HEAD and bodiless responses, streaming (`Flush`), committed responses and hijacked connections keep their behavior. Because the writer stays installed through error rendering, error envelopes and panic responses are compressed too, and the access log counts the compressed bytes.

```go
app.UseCompress(credo.CompressConfig{
    Level: 9, // 1–9; 0 selects 5
    Types: []string{
        "application/json",
        "text/*", // wildcard supported
    },
    Skipper: func(c *credo.Context) bool { // evaluated once on the original request
        return strings.HasPrefix(c.Request().URL.Path, "/stream/")
    },
})
```

### Decompress

Credo never decompresses request bodies on its own: a body sent with `Content-Encoding: gzip` reaches `BindBody`, which answers 415 `unsupported_content_encoding` rather than mis-reporting the compressed bytes as malformed JSON. Accepting compressed uploads is an opt-in, because decompression turns a small wire body into a potentially huge one:

```go
app.UseDecompress(credo.DecompressConfig{
    MaxBytes: 16 << 20, // bound on the *decompressed* body; default 4 MiB
    Skipper: func(c *credo.Context) bool { // keep raw bodies for signed webhooks
        return strings.HasPrefix(c.Request().URL.Path, "/webhooks/")
    },
})
```

The feature understands `gzip` and `deflate` (zlib-wrapped, with raw DEFLATE tolerated), unwraps the body as a stream, removes the header and sets `ContentLength` to -1 so middleware, handlers and `BindBody` all see the same plain stream. The server-wide `max_body_bytes` still applies to the compressed bytes on the wire; reading past `MaxBytes` after decompression fails with the same 413 as any oversized body. Unsupported codings (`br`, `zstd`, or a list such as `gzip, br`) return 415 and a corrupt stream returns 400 `bind_failed`, both before any user middleware runs. The Skipper sees the original request only (method, path, headers): no route, no user, and a later rewrite does not re-evaluate it.

---

## Configurable Middleware (middleware package)

### Rewrite

`middleware.Rewrite(cfg)` is Credo's pre-dispatch path rewrite middleware. Like every configurable middleware it takes one config struct: `RewriteConfig.Rules` holds the ordered rule list (first match wins) and the optional `Skipper` bypasses rewriting for selected requests.

```go
app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{
    {From: "/v1/{path...}", To: "/api/v1/{path}"},
    {Host: "old.example.com", From: "/{path...}", To: "/legacy/{path}"},
}}))

// Skip rewriting for a health probe path:
app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{
    Skipper: func(c *credo.Context) bool { return c.Request().URL.Path == "/healthz" },
    Rules:   []middleware.RewriteRule{{From: "/v1/{path...}", To: "/api/v1/{path}"}},
}))
```

`Rules` must not be empty, every `From` pattern must parse and end with its catch-all if it has one, and every `To` path must spell its escapes as `%XX` (a literal `%` is `%25`); all of these are configuration errors and panic when the middleware is built. Use it when you want routing to see a normalized path on the first lookup. A forward that needs handler logic calls the target's handler itself ([Routing Guide](routing.md#conditional-forwarding)).

See the [Routing Guide](routing.md) for host routing, rewrite patterns, `OriginalPath()`, and conditional forwarding.

### CORS

Handles Cross-Origin Resource Sharing preflight and actual requests.

```go
// Allow all origins (default)
app.PreRouting(middleware.CORS())

// Restrict to specific origins
app.PreRouting(middleware.CORS(middleware.CORSConfig{
    AllowOrigins:     []string{"https://example.com"},
    AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "QUERY"},
    AllowHeaders:     []string{"Authorization", "Content-Type"},
    AllowCredentials: true,
    ExposeHeaders:    []string{"X-Total-Count"},
    MaxAge:           86400,
}))
```

`AllowOrigins` uses the same strict origin grammar as the websocket adapter's `AllowedOrigins`: each entry is `"*"` or a `scheme://host[:port]` origin (`http`/`https` only; no path, query, fragment, or userinfo; case-insensitive; default port implied). One wildcard may stand for exactly the left-most DNS label:

```go
middleware.CORS(middleware.CORSConfig{
    AllowOrigins: []string{"https://*.example.com"}, // app.example.com yes; example.com, a.b.example.com no
})
```

Any other shape — a mid-label `*` such as `https://api-*-prod.example.com`, several wildcards, an IP wildcard, or an empty entry — is a configuration error and panics when the middleware is constructed.

`AllowCredentials` needs the origins named. Beside `"*"` — written, or the default when `AllowOrigins` is empty — it would let every site send requests that carry the user's cookies and read the answers, so that configuration panics at construction too. List the origins the frontend is served from, or decide per request with `AllowOriginFunc` and return the request's origin; a `"*"` it returns beside `AllowCredentials` allows nothing.

Behind a reverse proxy, let exactly one layer answer CORS. If the proxy (nginx `add_header`, an ingress annotation, a CDN rule) also appends `Access-Control-*` headers, the browser sees two values for `Access-Control-Allow-Origin` and rejects the response even though each value alone would have been accepted. Either remove the proxy rule or drop this middleware for the proxied routes.

For dynamic origin validation:

```go
middleware.CORS(middleware.CORSConfig{
    AllowOriginFunc: func(c *credo.Context, origin string) (string, bool, error) {
        allowed, err := db.IsAllowedOrigin(origin)
        if err != nil {
            return "", false, err
        }
        return origin, allowed, nil
    },
})
```

### CSRF

Rejects state-changing cross-origin browser requests — no tokens, cookies, or session state. Wraps the standard library's `net/http.CrossOriginProtection`, which detects cross-origin requests via the `Sec-Fetch-Site` header (all modern browsers) with an Origin/Host fallback for older ones.

```go
// Zero config: blocks cross-origin state-changing methods; QUERY is safe.
app.PreRouting(middleware.CSRF())

// Frontend on another origin + webhook endpoints
app.PreRouting(middleware.CSRF(middleware.CSRFConfig{
    TrustedOrigins:         []string{"https://app.example.com"},
    InsecureBypassPatterns: []string{"/webhooks/"},
}))
```

What passes without configuration:

- `GET`, `HEAD`, `OPTIONS`, `QUERY` (safe methods — never change state in them)
- same-origin browser requests
- non-browser clients (curl, server-to-server, mobile SDKs) — requests without `Sec-Fetch-Site`/`Origin` headers are allowed

**Subdomains are cross-origin.** A form on `app.example.com` posting to `api.example.com` is rejected (browsers send `Sec-Fetch-Site: same-site`) unless the frontend origin is listed in `TrustedOrigins`.

Rejections return a centralized 403 error envelope; the detector's reason is logged at debug level and never exposed. Override with `ErrorHandler`:

```go
middleware.CSRF(middleware.CSRFConfig{
    ErrorHandler: func(c *credo.Context, err error) error {
        c.Logger().WarnContext(c.Context(), "csrf rejected", "origin", c.Request().Header.Get("Origin"))
        return credo.NewHTTPError(http.StatusForbidden)
    },
})
```

CSRF and CORS are complementary: CORS controls whether a browser may _read_ a cross-origin response; CSRF stops cross-origin state changes from being _processed_. A browser frontend on another origin typically needs its origin in both `CORSConfig.AllowOrigins` and `CSRFConfig.TrustedOrigins`.

QUERY is safe under RFC 10008, but it is not a CORS-safelisted method. Cross-origin fetch/XHR therefore needs a successful preflight; the default CORS configuration includes QUERY. HTML forms and navigation cannot produce QUERY, so Credo lets QUERY bypass Go 1.27's older GET/HEAD/OPTIONS-only CSRF safe list. A handler must never mutate state from QUERY.

### Secure

Sets common security headers. Two are sent by default, `X-Content-Type-Options: nosniff` and `X-Frame-Options: SAMEORIGIN`; `Strict-Transport-Security`, `Content-Security-Policy`, `Referrer-Policy` and `X-XSS-Protection` are sent when you set their fields.

```go
app.PreRouting(middleware.Secure())
```

A config keeps the defaults of the fields it leaves out, so this one still sends `nosniff`:

```go
app.PreRouting(middleware.Secure(middleware.SecureConfig{
    XFrameOptions:         "DENY",
    HSTSMaxAge:            31536000,
    HSTSPreloadEnabled:    true,
    HSTSExcludeSubdomains: false,
    ContentSecurityPolicy: "default-src 'self'",
    CSPReportOnly:         false,
    ReferrerPolicy:        "strict-origin-when-cross-origin",
}))
```

The two default headers are turned off by name. `DisableXFrameOptions` is for an application whose `Content-Security-Policy` decides framing with `frame-ancestors`, which browsers prefer over `X-Frame-Options`:

```go
app.PreRouting(middleware.Secure(middleware.SecureConfig{
    ContentSecurityPolicy: "default-src 'self'; frame-ancestors 'none'",
    DisableXFrameOptions:  true,
    // DisableContentTypeNosniff: true, // stops X-Content-Type-Options: nosniff
}))
```

`X-XSS-Protection` is not sent by default: browsers removed the XSS auditor it controlled. Set `XSSProtection: "0"` if you still want to switch the auditor off in an old browser.

#### HSTS (Strict-Transport-Security)

HSTS tells browsers to use HTTPS for all future requests to your domain. It is **opt-in and never enabled automatically** — the framework sets the header only when you give `HSTSMaxAge` a non-zero value. The header is also sent **only over HTTPS** (guarded by `c.Request().Scheme()`), per RFC 6797; it is never emitted on a plaintext response.

```go
// Enable HSTS — set HSTSMaxAge. The two default headers, nosniff and
// X-Frame-Options: SAMEORIGIN, are still sent: a field left out keeps its default.
app.PreRouting(middleware.Secure(middleware.SecureConfig{
    HSTSMaxAge:            31536000, // 1 year, in seconds
    HSTSExcludeSubdomains: false,    // includeSubDomains on (the default)
}))
```

To actually serve HTTPS, configure TLS at construction (`credo.WithTLSFiles` / `credo.WithTLSConfig`); to bounce plaintext callers to HTTPS, add `credo.WithHTTPRedirect(":80")`. File-based certificates rotate when their files change on disk, with no reload, so an HSTS-committed domain never has to drop TLS to renew — see the [Deployment Guide](deployment.md#certificate-rotation-with-certbot). HSTS is the complementary, client-side half: it makes browsers _prefer_ HTTPS on their own.

> **`HSTSPreloadEnabled` is a near-permanent commitment.** Submitting your domain to the browser preload list (which requires `max-age` ≥ 1 year, `includeSubDomains`, and the `preload` token) is slow and painful to undo — every subdomain becomes HTTPS-only in shipped browsers. Only enable it once every subdomain can serve HTTPS and you understand the rollback cost.

When running behind a reverse proxy, configure trusted proxy CIDRs on the app so `Secure` can use `c.Request().Scheme()` safely:

```go
app, err := credo.New(credo.WithTrustedProxies("10.0.0.0/8"))
```

### Timeout

Sets a deadline on the request's context for the rest of the chain, through `c.Within`: the handler observes it through `c.Context()`, and a value set inside — the user, for one — stays the request's value after the timeout scope returns. If the handler does not complete in time, `context.DeadlineExceeded` is returned and converted to a 503 response. Only the middleware's own deadline does that: an error the handler returns before it expires — a database timeout (504), a shorter deadline the handler set itself — keeps its own status, and so does an error that is not a deadline error, such as a 403 returned as the deadline fires.

```go
api := app.Group("/api")
api.Middleware(middleware.Timeout(middleware.TimeoutConfig{Timeout: 5 * time.Second}))
```

Custom error handling — the handler is called only once this middleware's deadline expired, with the error the chain returned:

```go
api.Middleware(middleware.Timeout(middleware.TimeoutConfig{
    Timeout: 10 * time.Second,
    ErrorHandler: func(c *credo.Context, err error) error {
        if errors.Is(err, context.DeadlineExceeded) {
            return credo.NewHTTPError(504)
        }
        return err
    },
}))
```

### Rate limiting (`middleware/ratelimit`)

Token bucket rate limiting per client IP, in its own package (`github.com/credo-go/credo/middleware/ratelimit`) so that only applications that use it link go-limiter. Sets `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset`, and `Retry-After` headers.

```go
import "github.com/credo-go/credo/middleware/ratelimit"

// 60 requests per minute (default)
app.PreRouting(ratelimit.Middleware())

// Custom limits
app.PreRouting(ratelimit.Middleware(ratelimit.Config{
    Tokens:   120,
    Interval: time.Minute,
}))
```

The default key is the client's address, an IPv6 address as its /64 network. The default in-memory store holds at most `MaxKeys` keys (100,000); when it is full, a new key displaces one that has spent little of its budget.

Behind a reverse proxy, name the proxy and the header it writes ([Proxy Trust](proxy-trust.md)); without it every request has the proxy's address and shares one budget:

```go
app, err := credo.New(credo.WithTrustedProxies("10.0.0.0/8"))

app.PreRouting(ratelimit.Middleware(ratelimit.Config{
    Tokens:   100,
    Interval: time.Minute,
}))
```

Custom key function (e.g., rate limit by API key):

```go
app.PreRouting(ratelimit.Middleware(ratelimit.Config{
    Tokens:   1000,
    Interval: time.Hour,
    KeyFunc: func(c *credo.Context) (string, error) {
        key := c.Request().Header.Get("X-API-Key")
        if key == "" {
            return "", errors.New("missing API key")
        }
        return key, nil
    },
}))
```

#### One budget per value, no lifecycle

The middleware a `ratelimit.Middleware` call returns holds one store. Attach the same value to several routes or groups and they share one budget per key; each call builds a budget of its own:

```go
limit := ratelimit.Middleware(ratelimit.Config{Tokens: 5, Interval: time.Minute})
app.POST("/login", login).Middleware(limit)
app.POST("/password-reset", resetPassword).Middleware(limit) // same budget as /login
```

The rate limiter is not a component: there is nothing to hand to `app.Manage`. Its default in-memory store runs no goroutine — expired buckets are swept inline — so nothing must be stopped at shutdown. A store you pass through `Config.Store` (a shared Redis store, say) stays yours: the middleware never closes it, so close it yourself, or register it with the App as a component when it holds a connection or a goroutine.

---

## Skipper

Every configurable middleware in the `middleware` package, and `ratelimit.Config`, accepts a `middleware.Skipper` function. When the skipper returns `true`, the middleware is bypassed for that request. (The framework features use the same shape: `AccessLogConfig`, `CompressConfig` and `DecompressConfig` each carry a `Skipper func(*credo.Context) bool`.)

```go
type Skipper func(c *credo.Context) bool
```

Common patterns:

```go
// Skip middleware for health checks
middleware.Timeout(middleware.TimeoutConfig{
    Skipper: func(c *credo.Context) bool {
        return c.Request().URL.Path == "/health"
    },
    Timeout: 5 * time.Second,
})

// Skip middleware for internal IPs
ratelimit.Middleware(ratelimit.Config{
    Skipper: func(c *credo.Context) bool {
        return strings.HasPrefix(c.Request().RealIP(), "10.")
    },
    Tokens: 60,
})
```

Custom middleware can adopt the same pattern:

```go
type MyConfig struct {
    Skipper middleware.Skipper
}

func MyMiddleware(cfg ...MyConfig) credo.Middleware {
    var conf MyConfig
    if len(cfg) > 0 {
        conf = cfg[0]
    }
    return func(next credo.Handler) credo.Handler {
        return func(c *credo.Context) error {
            if conf.Skipper != nil && conf.Skipper(c) { // a nil Skipper skips no request
                return next(c)
            }
            // ... middleware logic ...
            return next(c)
        }
    }
}
```

---

## Meta-Driven Middleware

Middleware can read Route Meta to change behavior per-route declaratively, eliminating hardcoded path checks. A meta key is a typed key made with `credo.NewKey[T]`, the key type of request values too: `SetMeta` with a value of another type does not compile, and `GetMeta` returns the typed value with no assertion.

```go
// Permission is the route meta key RequirePermission reads.
var Permission = credo.NewKey[string]("permission")

// Middleware reads Meta instead of maintaining a path list
func RequirePermission(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        perm, ok := c.Route().GetMeta(Permission)
        if !ok {
            // No permission required for this route.
            return next(c)
        }

        user, ok := c.GetUser[*User]()
        if !ok || user == nil || !user.HasPermission(perm) {
            return credo.ErrForbidden
        }

        return next(c)
    }
}

// Register the middleware at the group level
api := app.Group("/api")
api.Middleware(RequirePermission)

// Declare permissions on individual routes
api.GET("/users", listUsers).SetMeta(Permission, "users.read")
api.POST("/users", createUser).SetMeta(Permission, "users.write")
api.GET("/public/status", statusCheck) // no Permission meta -> skipped
```

Group-level Meta is inherited by child routes and can be overridden:

```go
var RequireAuth = credo.NewKey[bool]("auth")

api := app.Group("/api").SetMeta(RequireAuth, true)

api.GET("/users", listUsers)                               // auth = true (inherited)
api.GET("/health", healthCheck).SetMeta(RequireAuth, false) // auth = false (override)
```

`GetMeta` returns the route's own value, then its groups' from the innermost out, then the App's; the first match wins. It reads a snapshot taken when the route's chain is compiled, so a request walks nothing, and a value set on a group after its routes were registered still reaches them. A route's `RemoveMeta` drops its own value so that its group's shows through. The key's name is for diagnostics: two `NewKey` calls with one name are two keys, so the keys of two packages never collide.

### ContractGuard — Built-in Contract Enforcement

`middleware.ContractGuard` is a ready-made meta-driven middleware: instead of writing per-route checks by hand, you declare request contracts as Route Meta and one middleware enforces them. It covers the most common gates:

| Meta key | Key type | Enforced as |
| --- | --- | --- |
| `middleware.MetaContentType` | `credo.Key[[]string]` | Content-Type allow-list -> 415 (a body without the header too, unless `AllowMissingContentType`) |
| `middleware.MetaMaxBody` | `credo.Key[int64]` | body byte cap (`MaxBytesReader`) -> 413 |
| `middleware.MetaRequireHeaders` | `credo.Key[[]string]` | required headers -> 400 |
| `middleware.MetaRequireQuery` | `credo.Key[[]string]` | required query params -> 400 |
| `middleware.MetaAPIVersion` | `credo.Key[[]string]` | API version (header or `version` param) -> 400 |
| `middleware.MetaScope` | `credo.Key[[]string]` | scope check -> 403 (needs `ScopeChecker`) |

```go
api := app.Group("/api")
api.Middleware(middleware.ContractGuard())

api.POST("/users", createUser).
    SetMeta(middleware.MetaContentType, []string{"application/json"}).
    SetMeta(middleware.MetaMaxBody, 1<<20). // 1 MiB, on top of the global limit
    SetMeta(middleware.MetaRequireHeaders, []string{"X-Request-Id"})
```

Register ContractGuard on the routed tier (`app.Middleware`), on a group or on a route: it reads the matched route's meta, which exists only after the match. Registered with `app.PreRouting`, where no route is matched, it denies every request with a 500 and logs the misplacement once, rather than letting a declared contract go unchecked.

The keys are typed, so a value of another type does not compile and the guard never meets a contract it cannot read. If you model scopes or header names as a named type, convert where you declare the contract:

```go
type Scope string

const ScopeReports Scope = "reports:read"

api.GET("/reports", listReports).
    SetMeta(middleware.MetaScope, []string{string(ScopeReports)}) // a []Scope does not compile
```

A route overrides a contract inherited from its group by setting the same key. To lift an inherited requirement for one route, set the value that requires nothing: `[]string{}` or a `nil` list for `MetaRequireHeaders`, `MetaRequireQuery` and `MetaScope`, `[]string{"*/*"}` for `MetaContentType`, a negative `MetaMaxBody`. An empty `MetaAPIVersion` list accepts no version, so that contract can be replaced but not lifted. `RemoveMeta` on the route drops its own value and lets the group's contract apply again.

A `MetaContentType` contract polices every body: a request that carries a body (positive or unknown `Content-Length` — chunked and HTTP/2 streams included) but no or an empty `Content-Type` is rejected with 415, since a body that does not say what it is cannot meet the contract. Bodiless requests (`GET`, `Content-Length: 0`) and routes without `MetaContentType` are unaffected. For clients that send unlabelled bodies, set `ContractConfig.AllowMissingContentType`, and such a body passes the contract:

```go
api.Middleware(middleware.ContractGuard(middleware.ContractConfig{
    AllowMissingContentType: true, // legacy clients send bodies without a Content-Type
}))
```

`MetaMaxBody` complements the global body limit (`WithMaxBodyBytes`) as defense in depth: the global cap protects every route, while the per-route contract can tighten (or, with a negative value, lift) it for a specific endpoint.

Because authenticated users are stored generically (`c.GetUser[T]`), ContractGuard cannot inspect scopes on its own. Supply a `ScopeChecker` to bridge to your auth model; a route that declares `MetaScope` without a configured checker is denied (a declared scope is never silently bypassed). Use `CustomChecks` for contracts beyond the built-ins:

```go
api.Middleware(middleware.ContractGuard(middleware.ContractConfig{
    ScopeChecker: func(c *credo.Context, scope string) bool {
        u, ok := c.GetUser[*User]()
        return ok && u.HasScope(scope)
    },
    CustomChecks: []func(*credo.Context) error{
        func(c *credo.Context) error {
            if c.Request().Header.Get("X-Tenant-Id") == "" {
                return credo.NewHTTPError(http.StatusBadRequest, "tenant_required").
                    WithMessage("tenant required")
            }
            return nil
        },
    },
}))
```

---

## Using Stdlib Middleware

Existing Go middleware written for `net/http` can be adapted with `WrapStdMiddleware`:

```go
// Any func(http.Handler) http.Handler works
stdMiddleware := func(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        w.Header().Set("X-Custom", "value")
        next.ServeHTTP(w, r)
    })
}

app.PreRouting(credo.WrapStdMiddleware(stdMiddleware))
```

This works with any community middleware from Chi, Gorilla, or other ecosystem packages:

```go
import "github.com/some/middleware/pkg"

app.PreRouting(credo.WrapStdMiddleware(pkg.SomeMiddleware))
```

The adapter hands the middleware the standard request through `c.Request().Std()`, whose context carries the values set before it, and takes the context of the request the middleware passes on as the request's context for the rest of the chain: a span or deadline the middleware adds is visible to the handler through `c.Context()`, and a value set inside — a user, a tenant — is still there for the layers outside it once the middleware returns. A middleware that runs the next handler on another goroutine, as `http.TimeoutHandler` does, is outside the adapter's contract: the Context is not safe for concurrent use.

`WrapStdMiddleware` builds the middleware once, when you call it. A middleware with state of its own, such as a limiter or a cache, therefore works across requests, and shares that state between the routes you attach one value to. Call `WrapStdMiddleware` again for separate state.

Adapted middleware is second-class by design: it receives only `*http.Request` and `r.Context()`, never `*credo.Context`. It cannot read route Meta or the typed principal (`c.GetUser[T]`), and if it short-circuits by writing to the `ResponseWriter` directly, that response bypasses Credo's centralized error envelope (responses produced by calling `next` still flow back through it). When a middleware needs the authenticated principal or the error pipeline, write it as a native `func(Handler) Handler` instead — that is the first-class path.

A response the adapted middleware writes by itself is still observed. Once the middleware returns, `c.Response().Status()`, `Size()` and `Committed()` report it, and the access log records its status and size. An error that a middleware further out returns afterwards is logged, not written on top of the response that was already sent. The same holds for a connection the middleware hijacks: `c.Response().Hijacked()` reports it and nothing more is written to it.

---

## Recommended Middleware Stack

A typical production application:

```go
// Framework features: recovery is on by default; the rest are explicit.
app.UseRequestID()
app.UseAccessLog()
app.UseCompress()

// PreRouting: always runs, even on 404/405
app.PreRouting(
    middleware.Secure(),                // 1. security headers
    middleware.CORS(),                  // 2. CORS headers
    middleware.CSRF(),                  // 3. cross-origin write protection
)

// Routed: every route, mounts included, after the match
app.Middleware(authMiddleware)          // authentication

// API group: only routes under /api
api := app.Group("/api")
api.Middleware(
    ratelimit.Middleware(),             // rate limiting
    middleware.Timeout(middleware.TimeoutConfig{Timeout: 10 * time.Second}),
)

// Admin sub-group
admin := api.Group("/admin")
admin.Middleware(requireAdmin)
```

Order matters:

- Framework features (recovery, request ID, access log, compression) are always the outermost layers; their `Use*` call order does not matter
- `CORS` must run on `PreRouting` so preflight and 404 responses include CORS headers
- Routed, group and route middleware run only on matched routes

---

## Security Considerations

Credo's middleware chains are precompiled at startup into immutable function closures. There is no per-request slice manipulation or dynamic chain building, which eliminates an entire class of concurrency-based middleware bypass vulnerabilities. That said, a few architectural boundaries require developer awareness:

### Mounted Handlers Get the Routed Tier, Not Group or Route Middleware

`app.Mount()` registers a plain `http.Handler`. A mount is a route: its handler runs inside `PreRouting` and the routed tier (and the framework features, which wrap every request). Group and route middleware do not apply, because a mount belongs to no group and has no route value of its own.

Authentication registered with `app.Middleware` therefore covers a mounted path; authentication on a group does not:

```go
app.Middleware(authMiddleware)    // runs for /legacy too
app.Mount("/legacy", legacyApp)

admin := app.Group("/admin")
admin.Middleware(requireAdmin)    // does NOT run for /legacy
```

The mount's prefix parameters reach the mounted handler as path values of its request. The mount's route carries none, so a routed middleware on a parametric mount reads none through `c.Request().RouteParam`.

### Custom 404/405 Handlers Lack Route Context

Custom status handlers registered via `app.StatusHandler()` execute when no route matches (404) or no route serves the method (405); those are the only two codes it accepts, and any other code panics at registration. In this context:

- `c.HasRoute()` is **false** and `c.Route()` is the zero `RouteInfo` — there is no matched route, so every `GetMeta` reports "not set".
- Group and route middleware have not run (no route to attach them to).
- Only framework features and `PreRouting` middleware are active; the routed tier does not run.

Do not assume route-level auth, RBAC checks, or Meta lookups are available inside custom 404/405 handlers.

A guard that enforces route meta belongs on the routed tier — `app.Middleware`, a group or a route — where a route is always matched. Registered with `app.PreRouting` it runs before the match, on every request, and there the zero `RouteInfo` reads every key as "not set": a guard that takes "not set" for "nothing required" would pass every request. So the guard checks `c.HasRoute()` first and fails closed without a route, which turns a wrong registration into an error on the first request instead of an open door:

```go
// Safe: without a route the guard refuses, it does not pass.
func RequirePermission(next credo.Handler) credo.Handler {
    return func(c *credo.Context) error {
        if !c.HasRoute() {
            return errors.New("authz: no route is matched, so no permission can be checked; " +
                "register RequirePermission with app.Middleware, on a group or on a route")
        }
        perm, ok := c.Route().GetMeta(Permission)
        if !ok {
            return next(c) // the matched route requires no permission
        }
        // ... check perm ...
        return next(c)
    }
}
```

The returned error is answered as a 500 through the error pipeline and logged, as `middleware.ContractGuard` does for the same mistake.

### Rewrite Ordering Affects Auth Decisions

`middleware.Rewrite()` runs on `PreRouting` and modifies the URL path **before** dispatch. Any `PreRouting` middleware registered **before** the rewrite middleware evaluates the **original** path; middleware registered **after** evaluates the **rewritten** path.

If auth middleware runs on `PreRouting` before Rewrite, it makes decisions based on the original path. If the rewritten path targets a route with different authorization requirements, the auth decision may be incorrect:

```go
// Risky: auth runs on original path, rewrite changes target.
app.PreRouting(authMiddleware)
app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{
    {From: "/public/{p...}", To: "/internal/{p}"},
}}))

// Safer: rewrite before routing, auth on the routed tier sees the final route.
app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{
    {From: "/public/{p...}", To: "/internal/{p}"},
}}))
app.Middleware(authMiddleware)
```

Prefer auth on the **routed tier** or a group over `PreRouting`. Routed and group middleware run after dispatch — they always see the final matched route and its metadata, regardless of rewrite ordering.

### Routed and Group Middleware Are Collected at Compile Time

Per-route middleware chains are assembled when the app compiles (at `Run()` or the first request) by walking the group parent chain — the same model route metadata uses. Middleware added to a group, or with `app.Middleware`, **after** routes or sub-groups were created therefore still applies to them:

```go
api := app.Group("/api")
api.GET("/users", listUsers)

api.Middleware(authMiddleware)    // added AFTER /api/users registration
api.GET("/orders", listOrders)

// Result: BOTH /api/users and /api/orders run authMiddleware.
```

Registration order affects only the order middleware runs in (parent groups before children, append order within a group) — never whether it applies. To exclude a specific route from a group's middleware, register the route on a sibling group or attach the middleware per-route instead.

---

## Complete Example

```go
package main

import (
    "log"
    "log/slog"
    "net/http"
    "time"

    "github.com/credo-go/credo"
    "github.com/credo-go/credo/middleware"
    "github.com/credo-go/credo/middleware/ratelimit"
)

// Public marks a route that needs no API key.
var Public = credo.NewKey[bool]("public")

// Custom middleware: require a valid API key.
func APIKeyAuth(apiKey string) credo.Middleware {
    return func(next credo.Handler) credo.Handler {
        return func(c *credo.Context) error {
            // Skip if route opts out via Meta.
            if public, _ := c.Route().GetMeta(Public); public {
                return next(c)
            }

            key := c.Request().Header.Get("X-API-Key")
            if key != apiKey {
                return credo.ErrUnauthorized
            }
            return next(c)
        }
    }
}

func main() {
    app, err := credo.New()
    if err != nil {
        log.Fatal(err)
    }

    // Framework features: recovery is on by default; enable the rest.
    app.UseRequestID()
    app.UseAccessLog()
    app.UseCompress()

    // PreRouting middleware, which covers the router's 404 and 405 too:
    app.PreRouting(
        middleware.Secure(middleware.SecureConfig{
            HSTSMaxAge:    31536000,
            XFrameOptions: "DENY",
        }),
        middleware.CORS(middleware.CORSConfig{
            AllowOrigins:     []string{"https://example.com"},
            AllowCredentials: true,
        }),
    )

    // Health (no auth needed)
    app.UseHealth()

    // API group with auth, rate limit and timeout
    api := app.Group("/api")
    api.Middleware(
        APIKeyAuth("secret-key"),
        ratelimit.Middleware(ratelimit.Config{
            Tokens:   100,
            Interval: time.Minute,
        }),
        middleware.Timeout(middleware.TimeoutConfig{Timeout: 5 * time.Second}),
    )

    // Public route: no API key required (Meta override)
    api.GET("/status", func(c *credo.Context) error {
        return c.Response().JSON(http.StatusOK, map[string]string{
            "status": "ok",
        })
    }).SetMeta(Public, true)

    // Protected routes
    api.GET("/users", func(c *credo.Context) error {
        return c.Response().JSON(http.StatusOK, []string{"alice", "bob"})
    })

    api.POST("/users", func(c *credo.Context) error {
        return c.Response().JSON(http.StatusCreated, map[string]string{
            "message": "created",
        })
    })

    // Run blocks until SIGINT/SIGTERM, then drains gracefully and returns nil.
    if err := app.Run(); err != nil {
        slog.Error("server error", "error", err)
    }
}
```
