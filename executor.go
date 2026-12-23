package credo

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// execState is the per-request bookkeeping of the executor. It lives inside
// the Context so a request allocates nothing for it.
type execState struct {
	// start is the executor entry time; the exchange's duration is measured
	// from it through response finalization.
	start time.Time

	// logging records that the access-log feature selected this request
	// (installed and not skipped), so its observer records it.
	logging bool

	// code is the error code the pipeline classified, captured before the
	// renderer runs; a fallback replaces it with its own. Empty when the
	// pipeline rendered nothing.
	code string

	// recovered is true once recovery caught a panic.
	recovered bool

	// exchange is the record the observers receive.
	exchange Exchange

	// panicked is true while the request runs and cleared when the chain (or
	// recovery) completed normally. It survives only when a panic escaped
	// with recovery disabled, or an abort is propagating.
	panicked bool

	// compress is the response compression writer installed for this
	// request, nil when compression was not selected.
	compress *compressResponseWriter

	// body is the decoded request body installed by decompression; it is
	// closed at finalization, unless the connection was hijacked.
	body io.Closer

	// traceEnd is the request tracer's end function, called after the
	// observers; nil when no tracer traces the request.
	traceEnd func(*Exchange)
}

// execute is the request executor: the single owner of request
// initialization, the user middleware/handler chain, centralized error and
// panic handling, response finalization and observation. chain is the prepared pre-routing middleware → dispatch handler.
//
// The stages run in one framework-defined order regardless of the order the
// features were installed in:
//
//  0. the request tracer (when installed): called once with the request as
//     net/http delivered it; the context it returns is the one the request's
//     context starts from, and its end function runs after the observers;
//  1. request ID (when installed): resolve or generate, publish on the
//     context store and the response header, defer logger enrichment;
//  2. access-log selection (when installed): the pre-dispatch Skipper;
//  3. request decompression (when installed): selected once on the original
//     request, before any user middleware, so Global body readers and
//     binders see the same decoded stream;
//  4. response compression (when installed): selected once on the original
//     request; the writer stays installed through error rendering;
//  5. the chain; a returned error goes through the central error pipeline;
//  6. recovery (unless WithoutRecover): a panic in any stage above, feature
//     selectors included, is logged and rendered as 500 through the same
//     pipeline; http.ErrAbortHandler always propagates;
//  7. finalization: the compressor is closed before anything observes the
//     response, so the observers see the bytes the transport accepted;
//  8. observation: the observers, the access log among them, run in
//     registration order on the final response, and then the request
//     tracer's end function;
//  9. cleanup — the temporary files of multipart forms are removed on normal
//     completion, on a propagating panic and on a transport abort alike.
//
// Lifecycle-rejected requests never reach execute: ServeHTTP answers them
// with the callback-free 503 first.
func (app *App) execute(c *Context, chain Handler) {
	if len(app.observers) != 0 || app.requestTracer != nil {
		c.exec.start = time.Now()
		if t := app.requestTracer; t != nil && !app.isProbe(c.request.Request) {
			c.exec.traceEnd = app.startTrace(c, t)
		}
	}
	defer app.finishRequest(c)
	app.runRequest(c, chain)
}

// runRequest is the recovered region of the executor: everything that may
// invoke application code — feature selectors, the chain and error rendering
// — runs here, so a panic anywhere inside is handled by one recovery.
func (app *App) runRequest(c *Context, chain Handler) {
	if rec := app.recover; rec != nil {
		defer func() {
			if rvr := recover(); rvr != nil {
				app.recoverPanic(c, rec, rvr)
			}
		}()
	}
	c.exec.panicked = true

	if f := app.requestID; f != nil {
		f.apply(c)
	}
	if f := app.accessLog; f != nil && (f.skipper == nil || !f.skipper(c)) {
		c.exec.logging = true
	}
	if f := app.decompress; f != nil {
		if err := f.apply(c); err != nil {
			// The body could not be presented to the chain: answer through
			// the central pipeline without running any user middleware.
			app.handleError(err, c)
			c.exec.panicked = false
			return
		}
	}
	if f := app.compress; f != nil {
		f.apply(c)
	}

	err := chain(c)
	// A handler that replaced the embedded request is reported (debug mode)
	// before the error rendering reads the request.
	c.noteForeignRequest()
	if err != nil {
		app.handleError(err, c)
	}
	app.warnEnvelopeBypass(c)
	c.exec.panicked = false
}

// finishRequest runs after the recovered region on every path — normal
// completion, a propagating panic and a transport abort. It finalizes the
// response (closing the compressor), runs the observers and removes the
// temporary files of multipart forms parsed during the request.
func (app *App) finishRequest(c *Context) {
	var (
		outBytes int64
		counted  bool
		abort    bool
	)
	if cw := c.exec.compress; cw != nil {
		c.exec.compress = nil
		var closeErr error
		if c.response.Hijacked() {
			// The connection belongs to the application now; nothing may be
			// written to it, so the compressor is abandoned, not flushed.
			cw.abandon()
		} else {
			closeErr = cw.Close()
		}
		c.response.ResponseWriter = cw.ResponseWriter
		outBytes, counted = cw.out.n, true
		releaseCompressResponseWriter(cw)
		if closeErr != nil {
			abort = app.compressionFailed(c, closeErr)
		}
	}
	if body := c.exec.body; body != nil {
		c.exec.body = nil
		// A hijacked connection belongs to the application: closing the body
		// would read from it, and net/http panics on that read in whichever
		// goroutine owns the connection. The decoder is left to the collector.
		if !c.response.Hijacked() {
			_ = body.Close()
		}
	}
	if lm := app.lifecycle; lm.draining.Load() && errors.Is(context.Cause(c.Context()), ErrShutdownDeadline) {
		lm.deadlineCancelled.Add(1)
	}
	if len(app.observers) != 0 || c.exec.traceEnd != nil {
		app.observe(c, outBytes, counted)
	}
	if end := c.exec.traceEnd; end != nil {
		c.exec.traceEnd = nil
		app.endTrace(c, end)
	}
	// Before the abort below, so that path removes the files as well. The
	// check is inlined: a request without a multipart form pays two loads.
	if req := &c.request; req.multipartForm != nil || req.Request.MultipartForm != nil {
		req.removeMultipartFiles()
	}
	if abort {
		// Output has started and the compressed stream is incomplete: no
		// second body may follow, so the connection is aborted the way
		// net/http expects.
		panic(http.ErrAbortHandler)
	}
}

// compressionFailed reports a compressor finalization failure. It is always
// logged as a framework Error diagnostic, independently of access logging.
// When output has started the committed status and bytes are preserved and
// the caller aborts the connection; otherwise the failure is rendered through
// the central pipeline with compression already removed from the writer.
func (app *App) compressionFailed(c *Context, err error) (abort bool) {
	r := c.request.Request
	c.recordLogger().LogAttrs(c.Context(), slog.LevelError, "credo: response compression failed",
		slog.Any("error", err),
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
		slog.Int("status", c.response.Status()),
	)
	if c.response.Committed() || c.response.Hijacked() {
		return true
	}
	app.handleError(ErrInternalServerError.WithInternal(err), c)
	return false
}
