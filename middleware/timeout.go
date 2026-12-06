// Copyright (c) 2024 LabStack.
// Originally derived from github.com/labstack/echo/middleware/context_timeout.go (MIT License).

package middleware

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/credo-go/credo"
)

// TimeoutConfig defines configuration for Timeout middleware. A zero field
// selects its default.
type TimeoutConfig struct {
	// Skipper defines a function to skip middleware.
	// Default: no request is skipped.
	Skipper Skipper

	// Timeout defines request context timeout.
	// Zero or negative values disable timeout behavior.
	Timeout time.Duration

	// ErrorHandler answers this middleware's own deadline: it is called with
	// the error the chain returned only when that deadline expired, and every
	// other error — a parent's deadline, a shorter deadline the handler set, a
	// store timeout — is returned unchanged without calling it.
	// Default: an error that wraps context.DeadlineExceeded becomes 503
	// request_timeout, and any other error the chain returned once the
	// deadline expired, such as a 403, is returned unchanged.
	ErrorHandler func(ctx *credo.Context, err error) error
}

// Timeout returns request timeout middleware.
//
// It runs the rest of the chain in a scope whose context carries the
// configured deadline ([credo.Context.Within]): handlers and downstream calls
// observe it through c.Context(), and it ends when the chain returns. A value
// set inside the scope, such as an authenticated user, outlives it. The
// context ends with a cause of this Timeout call's own, which
// [context.Cause] returns and which is context.DeadlineExceeded to
// [errors.Is]. When the chain returns an error after that deadline expired,
// the ErrorHandler is called, and the default maps a deadline error to 503
// request_timeout; an error the chain returns while the deadline has not
// expired is returned unchanged, so a store timeout keeps its own status. Each
// Timeout call answers for its own deadline, so nested Timeout middleware with
// different handlers each handle theirs.
//
// Enforcement is cooperative. Unlike http.TimeoutHandler, this middleware
// does not buffer the response or cut off writes once the deadline passes —
// a handler that ignores its context can keep writing to the client. Pass
// c.Context() to blocking work (database queries, outbound requests) so
// it actually aborts on deadline.
func Timeout(cfg ...TimeoutConfig) credo.Middleware {
	config := resolveConfig(cfg, normalizeTimeoutConfig)
	// One cause per Timeout call, made once, so the middleware tells its own
	// deadline from a parent's at no cost per request.
	cause := &deadlineError{timeout: config.Timeout}

	return func(next credo.Handler) credo.Handler {
		return func(c *credo.Context) error {
			if config.Skipper(c) || config.Timeout <= 0 {
				return next(c)
			}
			timeoutCtx, cancel := context.WithTimeoutCause(c.Context(), config.Timeout, cause)
			defer cancel()
			err := c.Within(timeoutCtx, next)
			if err != nil && context.Cause(timeoutCtx) == error(cause) { //nolint:errorlint // the cause itself, not a chain
				return config.ErrorHandler(c, err)
			}
			return err
		}
	}
}

// deadlineError is the cause a Timeout call's context ends with when its own
// deadline expires. It is context.DeadlineExceeded to errors.Is, so code that
// returns context.Cause(ctx) still reads as a deadline.
type deadlineError struct {
	timeout time.Duration
}

func (e *deadlineError) Error() string {
	return "middleware.Timeout: the " + e.timeout.String() + " request deadline expired"
}

func (e *deadlineError) Unwrap() error { return context.DeadlineExceeded }

func normalizeTimeoutConfig(config TimeoutConfig) TimeoutConfig {
	if config.Skipper == nil {
		config.Skipper = neverSkip
	}
	if config.ErrorHandler == nil {
		config.ErrorHandler = defaultTimeoutErrorHandler
	}
	return config
}

func defaultTimeoutErrorHandler(_ *credo.Context, err error) error {
	if err != nil && errors.Is(err, context.DeadlineExceeded) {
		return credo.NewHTTPError(http.StatusServiceUnavailable, "request_timeout").WithInternal(err)
	}
	return err
}
