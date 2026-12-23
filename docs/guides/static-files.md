# Static File Serving Guide

This guide explains how to serve static files, single files, and single-page applications with Credo. For internal design rationale, see the [Static Spec](../specs/static.md) and [ADR-017](../adr/017-static-file-serving.md).

---

## Quick Start

```go
package main

import (
    "embed"
    "io/fs"
    "log"

    "github.com/credo-go/credo"
)

//go:embed public/*
var publicFS embed.FS

func main() {
    app, err := credo.New()
    if err != nil {
        log.Fatal(err)
    }

    sub, _ := fs.Sub(publicFS, "public")
    app.Static("/static", sub)

    if err := app.Run(); err != nil {
        log.Fatal(err)
    }
}
```

Requests to `/static/css/app.css` serve `public/css/app.css` from the embedded filesystem. `/static` and `/static/` serve the index file.

---

## Filesystem Sources

`Static` and `File` accept `fs.FS` — the standard library interface. You choose the source and manage its lifecycle.

### embed.FS (single-binary deployment)

```go
//go:embed assets/*
var assetsFS embed.FS

sub, _ := fs.Sub(assetsFS, "assets")
app.Static("/assets", sub)
```

### os.Root (production, symlink-safe)

```go
root, err := os.OpenRoot("./public")
if err != nil {
    log.Fatal(err)
}
// A stop hook runs after the HTTP drain, so no request still reads from root.
app.OnStop(func(ctx context.Context) error {
    return root.Close()
})

app.Static("/static", root.FS())
```

`os.Root` prevents symlink-based path traversal. This is the recommended source for serving files from disk in production.

### os.DirFS (development convenience)

```go
app.Static("/static", os.DirFS("./public"))
```

`os.DirFS` does **not** prevent symlink escape. Use it only during development or when the directory is fully trusted.

### Custom fs.FS

Any type implementing `fs.FS` works — in-memory filesystems, CDN backends, testing doubles, etc.

---

## SPA Mode

Single-page applications (React, Vue, Angular) need a catch-all that serves `index.html` for client-side routes while still returning 404 for missing assets.

```go
sub, _ := fs.Sub(publicFS, "dist")
app.Static("/", sub, credo.StaticConfig{SPA: true})
```

Credo uses a **dot heuristic** to decide:

| Request path     | Has dot? | Result                      |
| ---------------- | -------- | --------------------------- |
| `/dashboard`     | no       | `index.html` (SPA fallback) |
| `/users/123`     | no       | `index.html` (SPA fallback) |
| `/app.js`        | yes      | 404 (missing asset)         |
| `/css/style.css` | yes      | 404 (missing asset)         |

SPA fallback only triggers for **GET and HEAD** requests. The static catch-all is registered as a GET route (with an auto-generated HEAD twin), so a POST to any path under the prefix matches the route pattern but finds no POST handler — the router returns **405 Method Not Allowed**, not 404.

### Prerendered routes (SvelteKit, Next.js export, Astro static)

Static-adapter frameworks emit each prerendered route as a sibling `<route>.html` file. When SPA mode is on, Credo prefers these files over the SPA shell so prerendered HTML is served directly (faster, no client boot, correct initial paint):

```
build/
├── index.html               ← SPA shell
├── admin/
│   └── users.html           ← prerendered route
├── reports.html             ← parent route prerender
└── reports/
    └── crm.html             ← child route prerender
```

| Request path   | Served file              | Notes                         |
| -------------- | ------------------------ | ----------------------------- |
| `/admin/users` | `admin/users.html`       | Sibling `.html` (file branch) |
| `/reports`     | `reports.html`           | Sibling `.html` (dir branch)  |
| `/reports/crm` | `reports/crm.html`       | Sibling `.html` (file branch) |
| `/missing`     | `index.html` (SPA shell) | No sibling, SPA fallback      |
| `/app.js`      | 404                      | Asset path (dot heuristic)    |

Both branches require the dot heuristic and method restriction — a request like `/admin/users.json` returns 404 instead of serving `admin/users.html`.

### SPA + Browse

When `cfg.SPA` and `cfg.Browse` are both enabled, the SPA branch wins for SPA-candidate paths (GET/HEAD + no dot in last segment). Directory listings are intentionally suppressed for those requests so SPA navigation cannot accidentally expose a browseable file index. Browse remains active for non-SPA-candidate requests handled by the same prefix.

---

## Directory Browsing

```go
app.Static("/files", root.FS(), credo.StaticConfig{Browse: true})
```

When a directory has no index file, Credo renders a minimal HTML table with file name, size, and modification date. Browse is **off by default** — a directory without an index file returns 404 unless Browse is enabled.

---

## Single File Serving

```go
app.File("/favicon.ico", publicFS, "favicon.ico")
app.File("/robots.txt", os.DirFS("."), "robots.txt")
app.File("/report.pdf", uploadsFS, "reports/q1.pdf", credo.StaticConfig{
    Download: true,
})
```

`File` returns `*Route` (not `*StaticRoute`), so standard fluent chaining works. Only the `Download` and `CacheControl` config fields are supported — setting `Browse`, `SPA`, or `Index` panics at registration time.

---

## Caching

Cache policy is one hook: `CacheControl func(StaticCacheContext) string` decides the `Cache-Control` header per successfully served response. Two presets cover the common policies. The simplest — every response gets the same max-age:

```go
app.Static("/assets", sub, credo.StaticConfig{
    CacheControl: credo.StaticCacheMaxAge(24 * time.Hour),
})
```

| `StaticCacheMaxAge` input | Header                                       |
| ------------------------- | -------------------------------------------- |
| `24 * time.Hour`          | `Cache-Control: public, max-age=86400`       |
| `1500 * time.Millisecond` | `Cache-Control: public, max-age=1` (floored) |
| `500 * time.Millisecond`  | (none, floors to 0)                          |
| negative                  | panic at the preset call                     |

Leaving `CacheControl` nil writes no `Cache-Control` header at all.

For content-hashed SPA assets, use `StaticCacheImmutableAssets`:

```go
app.Static("/", dist, credo.StaticConfig{
    SPA:          true,
    CacheControl: credo.StaticCacheImmutableAssets(365 * 24 * time.Hour),
})
```

HTML responses (`index.html`, SPA fallback, prerendered `.html`, and directory listings) receive `no-cache, must-revalidate` from this preset, so SPA entry points stay refreshable while JS/CSS/image assets are cached with:

```http
Cache-Control: public, max-age=31536000, immutable
```

When one `Static()` tree mixes hashed and non-hashed files, write the policy as a custom hook. The context carries the resolved `FilePath`, so SPA fallback paths like `/dashboard` cannot accidentally be treated as assets:

```go
app.Static("/", dist, credo.StaticConfig{
    SPA: true,
    CacheControl: func(c credo.StaticCacheContext) string {
        if !c.IsHTML && strings.HasPrefix(c.FilePath, "_app/immutable/") {
            return "public, max-age=31536000, immutable"
        }
        return "no-cache, must-revalidate"
    },
})
```

The hook is called once per successful response — including 206 partial content — and never for error statuses; returning `""` writes no header. Keep hooks pure and deterministic; they run per request and should not depend on mutable counters, clocks, or random values.

If a request later becomes a 4xx/5xx error and an earlier middleware already set an `immutable` cache header, Credo rewrites it to:

```http
Cache-Control: no-cache, must-revalidate
```

This prevents missing hashed assets from being cached for the full immutable lifetime. The guard only covers headers set before Credo writes the response. If a reverse proxy or CDN adds `Cache-Control` after Credo, configure that layer separately.

---

## Download Mode

```go
app.Static("/downloads", root.FS(), credo.StaticConfig{
    Download:     true,
    CacheControl: credo.StaticCacheMaxAge(1 * time.Hour),
})
```

Sets `Content-Disposition: attachment` on all responses, prompting the browser to save instead of display inline.

---

## Middleware and Route Meta

Static routes are full participants in Credo's middleware and route meta systems.

```go
var Permission = credo.NewKey[string]("permission")

admin := app.Group("/admin")
admin.Static("/assets", adminFS).
    SetMeta(Permission, "admin.assets").
    Middleware(auth.Middleware[*User](authenticator))
```

`SetMeta`, `RemoveMeta` and `Middleware` apply to **both** internal GET routes (catch-all and exact match). Each GET route also has an auto-generated HEAD twin, and the underlying `Route.SetMeta` / `Route.Middleware` propagate to that twin — so HEAD requests run the same middleware chain and see the same route meta as GET. Auth, rate limiting, and other header-mutating middleware never get silently bypassed via HEAD.

This propagation is universal across the framework: `app.GET(...)`, `group.GET(...)`, `app.File(...)` and `group.File(...)` all create a HEAD twin that inherits configuration through the same mechanism. If you explicitly register a HEAD route for the same pattern, the auto-twin is silently skipped and middleware on the GET route does **not** leak to the explicit HEAD route — register middleware on each route as needed.

---

## URL Generation

```go
sr := app.Static("/assets", sub).Name("assets")

uri, err := sr.BuildURI("css/app.css") // "/assets/css/app.css"
uri, err = sr.BuildURI("a b.png")      // "/assets/a%20b.png"
uri, err = sr.BuildURI("")             // "/assets/": the prefix with its trailing slash
```

Use `StaticRoute.BuildURI` for clean URLs. It escapes each segment of the file path, so the URL serves the file it names, and returns an error naming the path for one no URL can represent: invalid UTF-8, or a `.` or `..` segment. `BuildURI` on the `RouteInfo` of the underlying catch-all route (`app.GetRoute(name)`) requires the `_static` parameter explicitly.

---

## Path Checks and Security

Credo checks every static file path **before** it reaches the filesystem and rewrites none: a path is served as it was routed, or refused. This protects the routes `app.Static` and `app.File` register; a handler that opens a file named by its own route parameter must confine the access itself — see [Route Parameters Are Not File Names](routing.md#route-parameters-are-not-file-names).

The router decodes the captured path exactly once, as it does every route parameter, and static serving does not decode it again. A file whose name contains `%` is therefore reachable: `/static/100%25.txt` serves `100%.txt`. Malformed percent-encoding (`%ZZ`) never reaches Credo: net/http rejects the request with **400 Bad Request**.

| Request | Result |
| --- | --- |
| `/static/css/app.css` | Served |
| `/static/css` and `/static/css/` | The directory: its index, or a listing with `Browse` |
| `/static/100%25.txt` | Serves `100%.txt` |
| `/static/../../../etc/passwd`, `/static/%2e%2e/secret` | 400: a `..` segment |
| `/static/foo\bar`, `/static/foo%00bar` | 400: a backslash, a NUL byte |
| `/static//css/app.css`, `/static/./css/app.css` | 404: an empty or `.` segment |
| `/static/css%2Fapp.css` | 404: an encoded slash is data, and no file name holds one |
| `/static/css/app.css/` | 404: only a directory ends in a slash |
| `/static/%252e%252e/secret` | 404: decoded once to the literal name `%2e%2e` |

A path is not cleaned because the router has already chosen the route from it. With `/files` public and a guard on `/files/private/…`, a cleaned `/files//private/x.txt` would serve the guarded file through the public route.

### Guarded files

Keep files that need a guard in a filesystem of their own:

```go
app.Static("/files", public)
app.Group("/private").Middleware(requireUser).Static("/files", private)
```

A guard on a subtree of a public tree is weaker than it looks: Windows and macOS ignore case in file names, so `/files/PRIVATE/x.txt` reaches the same file without matching the guarded route ([static spec](../specs/static.md#a-guarded-tree-inside-a-public-one)). If both must share one tree, put the middleware on the route that serves it.

### Symlinks

The path check cannot see symlinks. For production disk serving use `credo.DirFS` or `os.Root.FS()`, which refuse a link that leads out of the directory; `os.DirFS` follows it.

### Security headers

All static responses include `X-Content-Type-Options: nosniff` — regular files, index files, SPA fallback, and directory listings. This prevents browsers from MIME-sniffing responses into executable content types.

---

## Group Integration

Static routes work inside groups and inherit group middleware:

```go
api := app.Group("/api")
api.Middleware(rateLimiter)

docs := api.Group("/docs")
docs.Static("/assets", docsFS)
// Serves: /api/docs/assets/...
// Inherits: rateLimiter middleware
```

---

## Related Documents

- [Static Spec](../specs/static.md) — full API contracts, request flow, design decisions
- [ADR-017](../adr/017-static-file-serving.md) — architecture decision
- [Routing Guide](routing.md) — path parameters, groups, host routing
- [Middleware Guide](middleware.md) — middleware tiers, meta-driven behavior
