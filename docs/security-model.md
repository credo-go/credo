# Security Model

This page says what Credo guarantees about a request without any configuration, what an application turns on itself, what Credo trusts, and where its protection ends. It is a map, not a contract: each statement links the spec that owns the rule or the ADR that records why it was chosen, and where the two words differ the linked document wins. To report a vulnerability, follow [SECURITY.md](../SECURITY.md).

Every package is beta ([Maturity by Area](../README.md#maturity-by-area)), and nothing here has been audited by a third party. The statements describe the current release.

## What holds by default

These hold for an App built with `credo.New()` and no option that changes them.

### Request limits

- A request body is read through `http.MaxBytesReader` with a limit of 4 MiB (`server.max_body_bytes`, `WithMaxBodyBytes`); reading past it answers 413. A negative value removes the limit.
- Request headers must arrive within 10 seconds (`server.read_header_timeout`), which bounds a client that trickles its headers to hold a connection open. The header size and the number of header lines are net/http's defaults (1 MiB, 500 lines) unless `server.max_header_bytes` or `server.max_header_value_count` set them.
- A body with a `Content-Encoding` other than identity is refused with 415 `unsupported_content_encoding`; Credo decompresses nothing unless the application installs `app.UseDecompress`, whose decompressed size is bounded separately (4 MiB by default) so a small compressed body cannot expand without limit ([context spec](specs/context.md#bindbody), [HTTP features](specs/http-features.md)).
- A validation reports at most 100 violations, then one closing entry, so neither its work nor its response grows with the number of mistakes in a body ([validation spec](specs/validation.md#limits)).

### Routing

- The router matches the path the client sent: no dot-segment is removed and no empty segment is merged, so the handler that serves `/a/../b` is the handler a proxy or guard in front of the App judged for that spelling ([ADR-007](adr/007-router-and-routing.md#the-path-as-received)).
- Matching runs on one canonical form of the escaped path; an encoded reserved character keeps its meaning as data (`%2F` inside a segment, `%3B` never a `;` delimiter), and a capture that decodes to invalid UTF-8 answers 400 `invalid_path_encoding` ([router spec](specs/router.md#encoded-parameter-values)).
- A static file has one path under its prefix: a `..` segment, a backslash or a NUL byte answers 400, and any other second spelling (an empty or `.` segment, an encoded slash, a trailing slash on a file) 404, so none passes by a guard on the route of that path. Credo lists no directory unless `Browse` is set. Served from `credo.DirFS`, files are opened through an `os.Root`, which refuses a symlink that leads out of the directory ([static spec](specs/static.md#security)).

### Binding

- A JSON body is one value: trailing data, a repeated member and a repeated member that differs only in case are refused. A bind failure is a 400 `bind_failed` that names its reason; it never reaches a handler as a half-decoded value ([context spec](specs/context.md#bindbody)).
- The client's `Content-Type` chooses the decoder, so the target limits the choice: a form body sets only fields with a `form` tag, and an XML body binds only into a type that declares XML names. A body without a `Content-Type` is refused, which keeps the CORS preflight in front of a JSON endpoint ([context spec](specs/context.md#xml-bodies)).
- `BindBody` and `BindQuery` run the target's `Validate` before returning, so a handler sees a value that passed validation or an error ([ADR-008](adr/008-context-design.md#parse-dont-validate)).

### Error responses

- The text of an error is never sent to the client. An error the pipeline cannot classify answers a generic 500 `internal_server_error`; the cause attached with `WithInternal` is logged, at Error for a 5xx status and at Debug below ([ADR-009](adr/009-handler-and-error-handling.md#one-error-channel-keys-messages-and-fault-codes)). Debug mode adds log records, never response content.
- A panic in a handler or middleware is recovered by default and answers the same generic 500; the stack goes to the log, bounded to 8 KiB ([ADR-009](adr/009-handler-and-error-handling.md#panic-recovery)).
- `/ready` reports a failing check without its error text unless `HealthConfig.ExposeErrors` is set ([ADR-016](adr/016-health-checks.md#healthconfig)).

### Forwarded headers and logs

- Forwarded headers are ignored until the immediate peer is in `server.trusted_proxies`. Then one header names the client's address and one its scheme, `X-Forwarded-For` and `X-Forwarded-Proto` unless the configuration names others, and no other is read; an entry that is no address ends the walk along a proxy chain. `RealIP`, `Scheme`, HSTS, the rate limiter's default key and the access log's `remote_addr` all read through that one check ([proxy trust guide](guides/proxy-trust.md)).
- A `*config.Config` formats as metadata only, a reload logs key names and never values, and the automatic configuration load records the files it read, never a key or a value ([config spec](specs/config.md)). A malformed file is reported by its line and the kind of fault. A type's own `UnmarshalText` error is reported as the type wrote it, so a type that decodes a secret must not quote its input.
- The access record carries the path without its query string. `httpclient` logs each attempt's URL without its query string and userinfo; the error its call returns still carries the full URL, as net/http's does, and reaches the log when a handler returns it ([httpclient spec](specs/httpclient.md#a-returned-error-carries-the-url)).
- An incoming request ID is kept only when it is at most 64 characters of safe header and log characters, else a new one is generated; a credential header (`Authorization`, `Proxy-Authorization`, `Cookie`) cannot be configured as the request ID header, since the ID is echoed on the response and written to every record.

### WebSocket

A WebSocket server accepts the same origin only, negotiates no compression and reads at most 32 KiB per message unless its config says otherwise. A connection ends within 5 seconds of its handler's return, whatever its peer leaves undone. The origin check is not authentication: an upgrade route takes the application's auth middleware like any other ([ADR-019](adr/019-websocket-integration-and-drain.md#own-origin-and-subprotocol-policy)).

## What the application turns on

Credo ships these, and each is off until the application registers it, because each depends on a decision only the application can make.

| Protection | Registration | What the application decides |
| --- | --- | --- |
| Authentication | `auth.Middleware` with an `auth.Authenticator[T]`; JWT in `auth/jwtauth` | Who a caller is; compare secrets with `auth.SecureCompare`, store passwords with a password hash ([auth spec](specs/auth.md)) |
| Authorization | Route meta read by the application's middleware on `app.Middleware` | Which caller may reach which route; Credo enforces no role or permission itself ([ADR-012](adr/012-authentication-and-authorization.md#rbac-via-route-meta)) |
| Cross-site request forgery | `middleware.CSRF` | The trusted origins; it rejects a request the browser marks cross-site or same-site, so a subdomain needs listing ([middleware spec](specs/middleware.md#csrf)) |
| CORS | `middleware.CORS` on `app.PreRouting` | The allowed origins; credentials are allowed only for named origins, and `AllowCredentials` beside `*` panics at construction ([middleware spec](specs/middleware.md#middleware-catalog)) |
| Security headers | `middleware.Secure` | Beyond `nosniff` and `SAMEORIGIN`: HSTS, CSP, referrer policy ([middleware spec](specs/middleware.md#secure)) |
| Rate limiting | `middleware/ratelimit` | The limit and the key; the default key is the client's IPv4 address or IPv6 /64, and the default store holds at most 100,000 keys ([middleware spec](specs/middleware.md#rate-limiting-middlewareratelimit)) |
| Request contracts | `middleware.ContractGuard` on `app.Middleware` | Required content types, headers, query parameters, scopes and body size per route |
| Unknown JSON members | `WithStrictBodies()` / `server.strict_bodies` | Whether a member that maps to no field fails the bind; by default it is ignored |
| TLS | `WithTLSFiles`, `WithTLSConfig`, `server.tls.*`; `WithHTTPRedirect` | Certificates and, through `WithTLSConfig`, versions and ciphers; otherwise Go's defaults apply ([ADR-006](adr/006-application-lifecycle.md#tls)) |

The JWT authenticator accepts one signing algorithm, HS256 unless `SigningMethod` names another, and refuses a token that names a different one, so a client cannot choose how its token is checked.

## What Credo trusts

- **Go's standard library.** net/http parses requests, rejects conflicting lengths and malformed framing, and serves HTTP/2 and TLS; Credo starts after net/http hands it a request. `crypto/*`, `encoding/json/v2` and `os.Root` are trusted the same way.
- **The wrapped modules** behind thin adapters, pinned in `go.sum`: golang-jwt (`auth/jwtauth`), coder/websocket (`websocket`), Bun and the SQL drivers (`store/sqldb`), go-limiter (`middleware/ratelimit`). The root package links only the modules on an allowlist a test enforces ([ADR-002](adr/002-code-acquisition-strategy.md#what-lives-in-the-root-package)).
- **The adapted code.** Router, binder, DI container, config loader, validation engine and cron parser are copied from their upstreams and owned by Credo, so a dependency scanner does not see them; [SECURITY-UPSTREAMS.md](../SECURITY-UPSTREAMS.md) records how their advisories are followed.
- **The proxies listed in `server.trusted_proxies`**, for the one address header and the one scheme header `server.client_ip_header` and `server.scheme_header` name. A name the proxy does not write leaves the client to choose the value ([proxy trust guide](guides/proxy-trust.md#name-the-header-your-proxy-writes)).
- **The application's own code and configuration**: its handlers, its authenticators and the values in its configuration sources. Credo validates the shape of its configuration, not whether a value is safe.

## Where protection ends

- **Rejections before the pipeline.** net/http writes oversized headers (431), a malformed request or Host (400) and an unsupported transfer encoding (501) straight to the connection as plain text, with no request ID, access record or error envelope ([ADR-009](adr/009-handler-and-error-handling.md#where-the-pipeline-begins)).
- **Slow bodies and idle connections.** `server.read_timeout`, `server.write_timeout` and `server.idle_timeout` are unset by default, so only the header timeout bounds a slow client; an application exposed without a proxy in front sets them.
- **Denial of service** beyond these limits: request rate, connection count and expensive handlers are the application's or its proxy's concern.
- **Output encoding.** Credo has no template engine; `Response.HTML` and `Response.Text` send what they are given. Text an application puts in `HTTPError.WithMessage`, in `Details` or in a log attribute is sent or written as it is.
- **Queries.** Bun binds the values passed as query arguments; SQL text an application builds itself, through `Apply`, `Unwrap` or a raw expression, is its own.
- **Sessions.** Credo has no session store and no token-based CSRF; `middleware.CSRF` relies on the browser's `Sec-Fetch-Site`.
- **Paths judged as strings.** Middleware on `app.PreRouting` sees the path as received, before any match; a decision that depends on the route belongs on `app.Middleware`, where `c.Route()` is known. `ContractGuard` on `PreRouting` fails every request closed for that reason.
- **A guarded tree inside a public one.** On Windows and macOS file names ignore case and the router does not, so a guard on `/files/private` does not cover `/files/PRIVATE` of a public `Static("/files", …)`. Keep guarded files in a tree of their own, or guard the route that serves both ([static spec](specs/static.md#a-guarded-tree-inside-a-public-one)).
- **`os.DirFS`.** Static files served from `os.DirFS` instead of `credo.DirFS` follow symlinks out of the directory.
- **Timing and side channels**, apart from `auth.SecureCompare`, are not considered.

## How it is checked

- CodeQL runs on every pull request and weekly, and the release workflow requires it to have passed.
- `govulncheck` runs monthly over the root module and `store/sqldb`, beside a reminder to review the adapted upstreams.
- Fuzz targets cover origin parsing and the WebSocket configuration; fuzz and differential tests for the router and the wire path are planned ([TODO](../TODO.md#quality-gates)).
- The WebSocket adapter has conformance tests against its pinned engine, and the store has conformance tests against real PostgreSQL, MySQL and SQLite.
