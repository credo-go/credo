# Proxy Trust

Behind a reverse proxy, every connection comes from the proxy, and the client's address and scheme arrive in headers the proxy writes. A client can send the same headers itself, so Credo ignores them until you say two things: which peers are your proxies, and which header they write.

```go
app, err := credo.New(
    credo.WithTrustedProxies("10.0.0.0/8", "127.0.0.1/32", "::1/128"),
    credo.WithClientIPHeader("X-Forwarded-For"),  // the default
    credo.WithSchemeHeader("X-Forwarded-Proto"),  // the default
)
```

Equivalent config:

```yaml
server:
  trusted_proxies:
    - 10.0.0.0/8
    - 127.0.0.1/32
    - ::1/128
  client_ip_header: X-Forwarded-For
  scheme_header: X-Forwarded-Proto
```

An option wins over its config key. An entry that is neither a CIDR range nor `unix`, and a name that is not a header name, make `credo.New()` return an error.

## Name the header your proxy writes

Credo reads one header for the address and one for the scheme, and no other. A proxy writes the header it knows and passes the rest on as the client sent them, so a header your proxy does not write is the client's to choose.

| Proxy | `client_ip_header` | `scheme_header` |
| --- | --- | --- |
| nginx with `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for` and `X-Forwarded-Proto $scheme` | default | default |
| nginx with `proxy_set_header X-Real-IP $remote_addr` | `X-Real-IP` | as set |
| Caddy, Traefik, Envoy, AWS ALB | default | default |
| HAProxy with `option forwarded` | `Forwarded` | `Forwarded` |
| Cloudflare in front of the App | `CF-Connecting-IP` | default |

Check the proxy's configuration, not this table alone: the header must be one the proxy **sets or appends to** on every request. A header it leaves alone when the client sent one is not usable. nginx writes none of them by default.

Trust only the addresses your proxies connect from. A range that also holds clients, such as an office network inside `10.0.0.0/8`, lets those clients name any address.

### Unix sockets

A proxy that connects through a Unix socket has no IP address. Trust it with the entry `unix`:

```yaml
server:
  trusted_proxies: [unix]
```

Every process that may open the socket is then trusted, so its file permissions are the boundary. Without the entry `RealIP()` returns `@` for every request, and the rate limiter's default key refuses it with a 500 that names this setting.

## Read the client

Use the request helpers everywhere application code needs client metadata:

```go
scheme := c.Request().Scheme() // "http" or "https"
ip := c.Request().RealIP()     // the client's IP address, without a port
```

- If the immediate peer is not trusted, forwarded headers are ignored.
- `X-Forwarded-For` and `Forwarded` are walked right-to-left, past trusted proxies, to the first address that is not one. At most 32 entries are inspected.
- An entry that is no address, such as `unknown`, ends the walk: the entries left of it may be the client's.
- Any other header holds one address; sent twice, it is not used.
- A header that names no client yields the proxy's own address.

The full rules are in the [Context spec](../specs/context.md#scheme-and-realip).

Framework features use the same helpers:

- `middleware.Secure` uses `Request.Scheme()` for HSTS.
- `ratelimit.Middleware` (`middleware/ratelimit`) uses `Request.RealIP()` for its default key.
- The access log uses `Request.RealIP()` for `remote_addr`. If every record shows the proxy's address, the header is not the one the proxy writes.

## TLS Termination

When Credo runs behind a load balancer or reverse proxy, TLS is often terminated before the request reaches the app. In that setup the app usually listens on plaintext HTTP, while the proxy forwards `X-Forwarded-Proto: https`.

Configure `WithTrustedProxies` (or `server.trusted_proxies`) so `c.Request().Scheme()` can trust that forwarded scheme, and name another header with `WithSchemeHeader` when the proxy writes one. This matters for HSTS: `middleware.Secure` sends `Strict-Transport-Security` only when the request scheme is HTTPS.

If Credo terminates TLS itself, configure `credo.WithTLSFiles`, `credo.WithTLSConfig`, or `server.tls.*`. To redirect direct plaintext callers to HTTPS, add `credo.WithHTTPRedirect(":80")`.
