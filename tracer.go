package credo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/credo-go/credo/config"
)

// RequestTracer opens a request's telemetry scope: a span, for an
// OpenTelemetry adapter. The executor calls it once, at its entry — before
// the request ID, decompression and every middleware — with the request as
// net/http delivered it. The context it returns is the one the request's
// context starts from, so every record written with the request's context
// and every value derived from it carries the span, the observers'
// [Exchange.Context] included; it must derive from r.Context(). A nil
// context keeps the request's own.
//
// end, when not nil, is called after the observers with the final
// [Exchange], whose route, status and error code name and close the span.
// The Exchange is valid only during the call.
//
// A RequestTracer is installed with [App.UseRequestTracer].
type RequestTracer func(r *http.Request) (ctx context.Context, end func(ex *Exchange))

// UseRequestTracer installs t, the App's one request tracer. The tracer runs
// around the whole request: the framework features, the middleware tiers,
// the handler, error rendering, recovery and the observers. It returns a
// context and an end function and runs no code around the stages, so it
// cannot change their order.
//
// A request on the path of a route [App.UseHealth] registered is not passed
// to the tracer: a probe gets no span, as it gets no access record by
// default. Requests the lifecycle rejects with its 503 before the executor
// are not passed either.
//
// With recovery enabled, a panic in t or in its end function is logged as a
// framework Error diagnostic and the request goes on untraced; the response
// is not affected. http.ErrAbortHandler, and every panic under
// [WithoutRecover], propagate.
//
// An App without a tracer pays nothing for the seam. UseRequestTracer panics
// for a nil tracer, when called twice, and after the App was prepared or
// shut down.
func (app *App) UseRequestTracer(t RequestTracer) {
	if t == nil {
		panic("credo: App.UseRequestTracer: nil tracer")
	}
	app.installFeature("App.UseRequestTracer", func() {
		if app.requestTracer != nil {
			panic("credo: App.UseRequestTracer called twice; install one tracer")
		}
		app.requestTracer = t
	})
}

// probeRoute is the path, and the static host when its group has one, of a
// route UseHealth registered.
type probeRoute struct {
	host string
	path string
}

// compileProbes records the health routes' paths for the request tracer.
// A route whose pattern or host has a parameter is not recorded: its
// requests are traced.
func (app *App) compileProbes() {
	app.probes = app.probes[:0]
	if app.requestTracer == nil {
		return
	}
	for _, r := range app.healthRoutes {
		info := r.info
		if strings.ContainsAny(info.Pattern, "{*") || strings.ContainsAny(info.Host, "{*") {
			continue
		}
		app.probes = append(app.probes, probeRoute{host: info.Host, path: info.Pattern})
	}
}

// isProbe reports whether r is a request for a health route.
func (app *App) isProbe(r *http.Request) bool {
	if len(app.probes) == 0 || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	for _, p := range app.probes {
		if r.URL.Path != p.path {
			continue
		}
		if p.host == "" || strings.EqualFold(hostWithoutPort(r.Host), p.host) {
			return true
		}
	}
	return false
}

// hostWithoutPort strips a port from a Host header value.
func hostWithoutPort(host string) string {
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		return host[:i]
	}
	return host
}

// startTrace calls the tracer at the executor's entry and makes the context
// it returns the request's. It returns the end function, nil when the tracer
// returned none or panicked.
func (app *App) startTrace(c *Context, t RequestTracer) (end func(*Exchange)) {
	var ctx context.Context
	if app.recover != nil {
		defer func() {
			if rvr := recover(); rvr != nil {
				end = nil
				app.tracerPanicked(c, rvr)
			}
		}()
	}
	r := c.request.Request
	ctx, end = t(r)
	if ctx != nil && ctx != r.Context() {
		r = r.WithContext(ctx)
		c.request.Request = r
		c.initHead(r)
	}
	return end
}

// endTrace calls the tracer's end function after the observers, contained
// as an observer is.
func (app *App) endTrace(c *Context, end func(*Exchange)) {
	if app.recover != nil {
		defer func() {
			if rvr := recover(); rvr != nil {
				app.tracerPanicked(c, rvr)
			}
		}()
	}
	end(&c.exec.exchange)
}

// ReloadTracer opens the telemetry scope of one configuration reload: a span,
// for an OpenTelemetry adapter. [App.Reload] calls it, whoever triggered the
// reload, once it holds the reload slot and before it reads a source. It
// returns the context the [config.Live.OnChange] callbacks receive and the
// reload's records are written with, which must derive from ctx; nil keeps
// ctx. end, when not nil, is called with what Reload returns, after the
// result was logged.
//
// A ReloadTracer is installed with [App.UseReloadTracer].
type ReloadTracer func(ctx context.Context) (reloadCtx context.Context, end func(res config.ReloadResult, err error))

// UseReloadTracer installs t, the App's one reload tracer. A call of
// [App.Reload] that begins no reload is not passed to it: one refused because
// the App is not running or its configuration cannot reload, and one whose
// context ended while it waited.
//
// A panic in t or in its end function is logged as a framework Error
// diagnostic, credo: reload tracer panicked, and the reload goes on untraced;
// the reload and its result are not affected.
//
// UseReloadTracer panics for a nil tracer, when called twice, and after the
// App was prepared or shut down.
func (app *App) UseReloadTracer(t ReloadTracer) {
	if t == nil {
		panic("credo: App.UseReloadTracer: nil tracer")
	}
	app.installFeature("App.UseReloadTracer", func() {
		if app.reload.tracer != nil {
			panic("credo: App.UseReloadTracer called twice; install one tracer")
		}
		app.reload.tracer = t
	})
}

// startReloadTrace calls the reload tracer and returns the reload's context
// and the end function, nil when there is none or the tracer panicked.
func (app *App) startReloadTrace(ctx context.Context) (reloadCtx context.Context, end func(config.ReloadResult, error)) {
	t := app.reload.tracer
	if t == nil {
		return ctx, nil
	}
	defer func() {
		if rvr := recover(); rvr != nil {
			reloadCtx, end = ctx, nil
			app.reloadTracerPanicked(ctx, rvr)
		}
	}()
	reloadCtx, end = t(ctx)
	if reloadCtx == nil {
		reloadCtx = ctx
	}
	return reloadCtx, end
}

// endReloadTrace calls the reload tracer's end function.
func (app *App) endReloadTrace(ctx context.Context, end func(config.ReloadResult, error), res config.ReloadResult, err error) {
	defer func() {
		if rvr := recover(); rvr != nil {
			app.reloadTracerPanicked(ctx, rvr)
		}
	}()
	end(res, err)
}

func (app *App) reloadTracerPanicked(ctx context.Context, rvr any) {
	app.logger.LogAttrs(ctx, slog.LevelError, "credo: reload tracer panicked", slog.String("panic", fmt.Sprint(rvr)))
}

// tracerPanicked logs a panic recovered from the request tracer as a
// framework Error diagnostic. http.ErrAbortHandler is re-panicked.
func (app *App) tracerPanicked(c *Context, rvr any) {
	if err, ok := rvr.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(rvr)
	}
	r := c.request.Request
	c.recordLogger().LogAttrs(c.Context(), slog.LevelError, "credo: request tracer panicked",
		slog.String("panic", fmt.Sprint(rvr)),
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
	)
}
