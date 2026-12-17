// Copyright (c) 2015-present Peter Kieltyka (https://github.com/pkieltyka), Google Inc.
// Originally derived from github.com/go-chi/chi/middleware (MIT License).

package credo

import (
	"errors"
	"log/slog"
	"net/http"

	internalobserve "github.com/credo-go/credo/internal/observe"
)

// defaultRecoverStackSize bounds the stack trace captured during panic
// recovery when [RecoverConfig.StackSize] is zero. It prevents unbounded log
// growth from deep stacks during a panic storm.
const defaultRecoverStackSize = 8192

// RecoverConfig customizes the built-in panic recovery. Recovery is on by
// default and covers the whole request execution — feature selectors, user
// middleware, handlers, renderers and access-log filters. Configure it with
// [WithRecoverConfig]; disable it with [WithoutRecover], which wins regardless
// of option order. The zero value selects every default.
type RecoverConfig struct {
	// Logger receives the "panic recovered" record. nil writes it to the
	// logger attached to the request with [Context.SetLogger], else to the
	// App's. The record is written with the request's context and carries
	// request_id explicitly, once whatever the target. A dedicated logger
	// with a handler of its own receives nothing from the request's context
	// but request_id: the attributes of [Context.AddLogAttrs] reach the
	// App's logger and one attached to the request.
	Logger *slog.Logger

	// DisableStackTrace omits the stack trace from the panic record.
	DisableStackTrace bool

	// StackSize is the maximum number of bytes of stack trace captured.
	// Zero (or negative) selects 8192.
	StackSize int
}

// WithRecoverConfig customizes the built-in panic recovery: its logger,
// whether a stack trace is captured, and the stack size. It does not enable
// recovery — recovery is on by default — and it never re-enables it:
// [WithoutRecover] disables recovery regardless of the order the two options
// are given in.
func WithRecoverConfig(cfg RecoverConfig) Option {
	return func(o *appOptions) { o.recoverCfg = cfg }
}

// recoverFeature is the normalized recovery configuration. nil on the App
// means recovery is disabled.
type recoverFeature struct {
	logger    *slog.Logger
	stack     bool
	stackSize int
}

func newRecoverFeature(cfg RecoverConfig) *recoverFeature {
	f := &recoverFeature{
		logger:    cfg.Logger,
		stack:     !cfg.DisableStackTrace,
		stackSize: cfg.StackSize,
	}
	if f.stackSize <= 0 {
		f.stackSize = defaultRecoverStackSize
	}
	return f
}

// recoverPanic handles a panic recovered by the executor: it logs the panic
// with the configured stack policy and renders the 500 through the central
// error pipeline. http.ErrAbortHandler is re-panicked so the HTTP server
// aborts the connection as intended.
//
// Once the transport has actually been hijacked no response can be written;
// upgrade request headers alone are not transport state. A response that was
// already committed keeps its status and body: handleError only logs then.
func (app *App) recoverPanic(c *Context, rec *recoverFeature, rvr any) {
	if err, ok := rvr.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(rvr)
	}

	r := c.request.Request

	stack := ""
	if rec.stack {
		stack = internalobserve.StackTrace(rec.stackSize)
	}
	// The record carries request_id explicitly, as the access record does:
	// a dedicated logger gets it from nothing else, and for a logger that
	// joins the context the one-key rule makes it the only copy.
	attrs := internalobserve.PanicAttrs(rvr, r.Method, r.URL.Path, c.RequestID(), stack)

	logger := rec.logger
	if logger == nil {
		logger = c.recordLogger()
	}
	logger.LogAttrs(c.Context(), slog.LevelError, "panic recovered", attrs...)

	// The response below is the request's final state: the observers see it
	// rather than the escaped-panic fallback.
	c.exec.panicked = false
	c.exec.recovered = true

	if c.response.Hijacked() {
		return
	}
	app.handleError(ErrInternalServerError.WithInternal(internalobserve.PanicError(rvr)), c)
}
