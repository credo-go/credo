// Package httpclient provides outbound HTTP for Credo applications:
// timeout, retry with backoff and structured logging — composed as an
// http.RoundTripper chain on a plain *http.Client.
//
// The package is stdlib-only: it imports neither the root credo package nor
// any third-party library, so it can be used in any Go program. The logger
// is a plain *slog.Logger (in app code, typically infra.Logger).
//
// # Quick Start
//
//	client := httpclient.New(
//		httpclient.WithTimeout(10*time.Second),
//		httpclient.WithRetry(),
//		httpclient.WithLogging(infra.Logger),
//	)
//
// New returns a *http.Client — anything that accepts one (SDKs, generated
// API clients, stdlib helpers) works unchanged. Register it via plain DI:
//
//	app.ProvideValue(client)
//
// or wrap it in a named type when an application needs several clients.
//
// # Chain Order
//
// Options compose in a canonical order regardless of the order they are
// passed: Client.Timeout (total budget) → retry → logging → base transport.
// Retry sits outermost, so every attempt gets its own log line. The
// individual transports are exported ([NewRetryTransport],
// [NewLoggingTransport]) for composing onto an existing client.
//
// # Safe-by-Default Retry
//
// [DefaultRetryIf] retries idempotent methods only (GET, HEAD, OPTIONS,
// TRACE, PUT, DELETE, QUERY) on transport errors and 5xx responses — POST is
// never retried by default, and a request body is only replayed when
// req.GetBody is set. A retried 503 that carries Retry-After waits as long as
// it asks when that fits within [RetryConfig].MaxDelay and the request's
// deadline, and is returned as the last response when it does not. See
// [NewRetryTransport].
//
// The client returned by [New] also preserves QUERY across 301/302 redirects
// when its body can be replayed, leaves 303 and 307/308 to net/http, and returns
// a non-replayable 301/302 response to the caller instead of silently changing
// QUERY to GET. Assigning Client.CheckRedirect after New replaces this policy.
//
// # Trace Propagation
//
// The package writes no traceparent of its own. Tracing an outbound call is
// the observability module's: its OpenTelemetry transport, passed with
// [WithBaseTransport], sits inside retry and logging, so each attempt gets a
// span of its own and propagates the request context's trace. With
// propagation configured and nothing exported, OpenTelemetry's no-op tracer
// still continues the inbound trace. The logging transport writes each line
// with the request's context, so a log handler that reads the span adds the
// trace.
//
// Maturity: beta
package httpclient
