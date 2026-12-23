package credo

import (
	"net/http"

	"github.com/credo-go/credo/validation"
)

// Handler is the Credo handler signature. Handlers return an error for
// centralized error handling via the App's error handling pipeline.
type Handler func(ctx *Context) error

// ErrorInfo carries the original error and framework-normalized presentation
// data to the [ErrorRenderer]. It is request-scoped and must not be retained
// after the renderer returns.
type ErrorInfo struct {
	// Err is the original error returned by the handler.
	// Use [errors.As] / [errors.Is] for type-specific behavior
	// (e.g., Sentry reporting, extracting metadata for custom headers).
	Err error

	// Status is the HTTP status the framework writes. A renderer may change it
	// before returning; invalid values fail closed to a generic 500 response.
	Status int

	// Code is the stable machine-readable error identity.
	Code string

	// MessageKey is the effective catalog key before resolution: the explicit
	// key carried by the error, the configured resolver result, or the bare
	// Code when neither exists. It is empty when the error carries literal
	// text ([HTTPError.WithMessage]).
	MessageKey MessageKey

	// Message is the resolved human-readable message: the error's literal
	// text, the catalog's message for the key, or the built-in message for the
	// code, then the status text. A key is never the message.
	Message string

	// Details is optional structured, client-safe application detail.
	Details any

	// Violations contains validation or binding rule violations. Validation
	// entries are field-scoped; a bind entry's Field may be empty when the
	// violation concerns the whole body (for example a JSON syntax error).
	Violations []validation.Violation
}

// ErrorRenderer shapes the body of an error response given a classified
// [ErrorInfo]. The framework owns everything around that shape: error
// classification, logging, the status code (info.Status — mutate it before
// returning to change it), the Content-Type, HEAD handling, and
// committed-response guards.
//
// The return value is the response body. A non-nil value is encoded as JSON
// with the application's JSON profile and written with info.Status; returning
// nil renders the default Credo error envelope instead. Either
// way the renderer never writes the response itself in the common case — it
// only decides the shape.
//
// The renderer is called for all HTTP methods including HEAD, so it can set
// response headers (e.g., Retry-After, WWW-Authenticate) on the [Context]
// before returning; for HEAD the framework then sends a status-only response
// and the returned body is discarded. Setting headers and returning nil is
// the way to decorate the default error body.
//
// For the rare response that is not JSON at all, the renderer may commit the
// response itself through the [Context] (as any handler could); once
// [Response.Committed] reports true the return value is ignored.
//
// Register a custom renderer with [App.UseErrorRenderer].
type ErrorRenderer func(ctx *Context, info *ErrorInfo) any

// RenderInfo carries a successful response's status, payload, and optional
// envelope side channels to the [SuccessRenderer].
type RenderInfo struct {
	// Status is the HTTP status code the framework writes.
	Status int

	// Data is the payload the handler passed to [Context.Render].
	Data any

	// MessageKey is an optional catalog key attached via [RenderMessageKey];
	// empty when none was given. A renderer whose envelope carries a
	// human-readable message resolves it, typically through [Context.T].
	MessageKey MessageKey

	// Meta is optional structured metadata attached via [RenderMeta]
	// (pagination, request echo, …); nil when none was given.
	Meta any
}

// SuccessRenderer shapes the body of a successful response sent through
// [Context.Render]. It is the success-side mirror of [ErrorRenderer] and
// follows the same shape-only contract: the renderer returns the body, and the
// framework owns the write — status (info.Status), the application JSON
// profile, and the body-forbidding status rule (1xx/204/304 render
// status-only) all apply centrally.
//
// The return value is the response body. A non-nil value is encoded as JSON
// with the application's JSON profile and written with info.Status; returning
// nil writes info.Data plain — the escape for a renderer that envelopes
// selectively. For the rare response that is not JSON at all, the renderer may
// commit the response itself through the [Context] (as any handler could);
// once [Response.Committed] reports true the return value is ignored.
//
// It is opt-in, never installed by default, and consulted only through
// [Context.Render] — the raw [Response] helpers ([Response.JSON],
// [Response.XML], [Response.Text], [Response.Blob], and the streaming writers)
// stay un-intercepted so webhooks, health probes, and third-party response
// shapes always bypass any house envelope. A renderer that panics is treated
// like a handler panic and caught by the built-in recovery layer.
//
// Register a custom renderer with [App.UseSuccessRenderer]. The single
// [RenderInfo] seam is also the integration point a future typed-endpoint
// layer would route its typed result through, so one envelope policy covers
// both.
type SuccessRenderer func(ctx *Context, info RenderInfo) any

// Middleware is the single middleware type used throughout Credo.
// Middleware of every tier — PreRouting, routed, group and route — uses this signature.
type Middleware func(next Handler) Handler

// StdMiddleware is a stdlib-compatible middleware signature.
// Use [WrapStdMiddleware] to convert stdlib middleware into [Middleware].
type StdMiddleware = func(http.Handler) http.Handler

// WrapStdMiddleware converts stdlib middleware (func(http.Handler) http.Handler)
// into a Credo [Middleware] (func(Handler) Handler):
//
//	app.PreRouting(credo.WrapStdMiddleware(tracingMiddleware))
//
// It calls the middleware once, when it is called itself, as net/http code
// does: state the middleware keeps in its closure, such as a rate limiter's,
// lives as long as the returned Middleware, and one returned Middleware on
// several routes keeps one state for all of them. Call WrapStdMiddleware again
// for a second state. A nil middleware panics.
//
// The middleware receives the standard request through [Request.Std], so it
// reads the values set before it with [Key.From]. The context of the
// request it passes on becomes the request's context for the handlers after
// it — a deadline or a span it adds is visible through [Context.Context] —
// until it returns; the values those handlers set with [Context.Set] are then
// applied again over the outer context. A middleware that passes on a context
// not derived from the request's cuts the handlers after it off from the
// values set before it.
//
// The handlers after the middleware are found through the request it passes
// on: through its context, or, for a context not derived from the request's,
// through the ResponseWriter, the one the middleware was given or one whose
// Unwrap method leads to it. A middleware that hides both panics, naming the
// middleware, and the request answers 500.
//
// The middleware must call the next handler on the request's own goroutine
// and before it returns: the Context is not safe for concurrent use, so a
// middleware that runs the next handler on another goroutine, as
// [http.TimeoutHandler] does, is outside this contract.
//
// A response the middleware writes by itself, without calling next, is the
// request's response. Its body is the middleware's own — it passes neither the
// error pipeline nor a [SuccessRenderer] — but it is recorded: once the
// middleware returns, [Response.Status], [Response.Size] and
// [Response.Committed] report it, the access record observes it, and an error
// that surfaces afterwards is logged instead of being written after it. A
// connection the middleware hijacks is reported by [Response.Hijacked].
func WrapStdMiddleware(m StdMiddleware) Middleware {
	if m == nil {
		panic("credo: WrapStdMiddleware: nil middleware")
	}
	a := &stdAdapter{middleware: m}
	a.handler = m(http.HandlerFunc(a.next))
	return func(next Handler) Handler {
		return func(c *Context) error {
			return a.run(c, next)
		}
	}
}
