package credo

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/credo-go/credo/config"
)

// defaultLogger is the framework-owned fallback logger of App.Logger and the
// net/http bridge. It writes to stderr like slog.Default() but is not
// affected by slog.SetDefault(), keeping framework behavior independent of
// global mutable state, so the records are visible even when the
// application does not call WithLogger.
var defaultLogger = slog.New(slog.NewTextHandler(os.Stderr, nil))

// logSection is the framework's "log" section: the level and the format of
// the default logger. It is read as live, so a reload applies both keys, and
// only when no logger is given with [WithLogger]. It is optional and has a
// default, so an absent section, an empty one and one that spells the
// defaults out are one value: a text handler at Info.
var logSection = config.NewSection[logConfig]("log").WithDefault(defaultLogConfig).Optional()

// defaultLogConfig is the "log" section's default.
func defaultLogConfig() logConfig {
	return logConfig{Level: "info", Format: "text"}
}

// logConfig is the "log" section. Both keys are optional and matched without
// regard to case, so an environment override such as CREDO_LOG__LEVEL=DEBUG
// reads as the file's "debug" does.
type logConfig struct {
	// Level is the lowest level the default logger writes: "debug", "info"
	// (the default), "warn" or "error".
	Level string `credo:"level"`

	// Format is the handler the default logger writes with: "text" (the
	// default) or "json".
	Format string `credo:"format"`
}

// Validate refuses a level or a format the section does not define. The
// configuration runs it on every decode, so a reload with an invalid value is
// aborted and the logger keeps what it had.
func (c logConfig) Validate() error {
	if _, err := c.level(); err != nil {
		return err
	}
	_, err := c.json()
	return err
}

// level is the slog level Level names.
func (c logConfig) level() (slog.Level, error) {
	switch strings.ToLower(c.Level) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("log.level %q is not a log level; use debug, info, warn or error", c.Level)
}

// json reports whether Format selects the JSON handler.
func (c logConfig) json() (bool, error) {
	switch strings.ToLower(c.Format) {
	case "", "text":
		return false, nil
	case "json":
		return true, nil
	}
	return false, fmt.Errorf("log.format %q is not a log format; use text or json", c.Format)
}

// logSectionRemedy ends the error of a "log" section that does not decode.
// The likeliest cause is an application section of the same name, so the
// error says whose section it is and both ways out.
const logSectionRemedy = `"log" is the framework's section, with the keys log.level and log.format: ` +
	"rename an application section of that name, or pass the logger with credo.WithLogger, which leaves the section unread"

// logSectionOutput is where the logger built from the "log" section writes:
// stderr, as the framework default logger does. Tests replace it.
var logSectionOutput io.Writer = os.Stderr

// resolveLogger returns the output the App's logger writes through: the
// handler of the logger given with [WithLogger], else one built from the
// "log" section. With WithLogger the section is not read at all, as the TLS
// files are not read with WithTLSConfig. The App's logger is
// slog.New(&appHandler{out}), so [App.UseLogHandler] can wrap the output for
// every logger derived from it.
//
// The section is optional, so an absent one is its default, a text handler
// at Info, as the framework default logger writes. A *config.Config holds it
// as a live section, absent or not, so a reload applies a new level and a
// new format, and one that adds or removes the section too; any other
// RawConfig cannot reload, and the section is decoded once.
func resolveLogger(o *appOptions) (*logOutput, error) {
	if o.logger != nil {
		return newHandlerOutput(o.logger.Handler()), nil
	}
	if _, reloads := o.rawConfig.(*config.Config); !reloads {
		cfg, err := logSection.Decode(o.rawConfig)
		if err == nil {
			// A RawConfig of another type need not run Validate.
			err = cfg.Validate()
		}
		if err != nil {
			return nil, fmt.Errorf("credo: invalid log config: %w; %s", err, logSectionRemedy)
		}
		return newLogOutput(logSectionOutput, cfg), nil
	}
	live, err := logSection.Live(o.rawConfig)
	if err != nil {
		return nil, fmt.Errorf("credo: invalid log config: %w; %s", err, logSectionRemedy)
	}
	out := newLogOutput(logSectionOutput, live.Load())
	live.OnChange(func(_ context.Context, _, next logConfig) error {
		out.apply(next)
		return nil
	})
	return out, nil
}

// UseLogHandler wraps the handler the App's logger writes through: the
// handler of the logger given with [WithLogger], else the "log" section's
// (its defaults when the section is absent). The wrap applies to every logger derived
// from the App's logger, those derived before the call included — the
// components' scoped loggers, [Context.Logger] and the framework's own
// records — and a reload of the "log" section re-applies it to the handler
// the new format selects, so the new level and format reach the records it
// passes on. An observability module installs it to add the span of a
// record's context to the record.
//
// The wrap is called with the current handler and returns the one the App's
// logger writes through; it must pass records on to it. A dedicated logger
// given to a feature's configuration, such as [AccessLogConfig.Logger], is
// not the App's and is not wrapped.
//
// UseLogHandler panics for a nil wrap or one that returns a nil handler,
// when called twice, and after the App was prepared or shut down.
func (app *App) UseLogHandler(wrap func(slog.Handler) slog.Handler) {
	if wrap == nil {
		panic("credo: App.UseLogHandler: nil wrap")
	}
	app.installFeature("App.UseLogHandler", func() {
		if app.logWrapped {
			panic("credo: App.UseLogHandler called twice; install one wrap")
		}
		app.logOut.setWrap(wrap)
		app.logWrapped = true
	})
}

// logOutput is what every logger derived from the App's logger shares: the
// handler they write through, behind one atomic pointer, and for the "log"
// section the level, in a slog.LevelVar. A reload of the section sets the
// level and, for a new format, swaps the handler; [App.UseLogHandler] swaps
// it for the wrapped one.
type logOutput struct {
	w     io.Writer // the section's output; nil for a given handler
	level slog.LevelVar

	mu   sync.Mutex // serializes apply and setWrap
	wrap func(slog.Handler) slog.Handler
	base atomic.Pointer[logBase]
}

// logBase is one generation of the output's handler.
type logBase struct {
	json    bool
	inner   slog.Handler // the handler the format selects, or the given one
	handler slog.Handler // inner, wrapped when a wrap is installed
}

// newLogOutput builds the output of the "log" section for cfg, which has
// been validated.
func newLogOutput(w io.Writer, cfg logConfig) *logOutput {
	o := &logOutput{w: w}
	o.apply(cfg)
	return o
}

// newHandlerOutput builds the output that writes through h, the handler of
// the logger given with WithLogger.
func newHandlerOutput(h slog.Handler) *logOutput {
	o := &logOutput{}
	o.base.Store(&logBase{inner: h, handler: h})
	return o
}

// setWrap installs wrap over the current handler and every later one. It
// panics, installing nothing, when wrap returns nil.
func (o *logOutput) setWrap(wrap func(slog.Handler) slog.Handler) {
	o.mu.Lock()
	defer o.mu.Unlock()
	cur := o.base.Load()
	h := wrap(cur.inner)
	if h == nil {
		panic("credo: App.UseLogHandler: the wrap returned a nil handler")
	}
	o.wrap = wrap
	o.base.Store(&logBase{json: cur.json, inner: cur.inner, handler: h})
}

// apply sets the level and, when the format changed, swaps the handler. cfg
// has been validated; a value that does not parse keeps what the output had.
// A wrap that returns nil for the new handler leaves it unwrapped.
func (o *logOutput) apply(cfg logConfig) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if level, err := cfg.level(); err == nil {
		o.level.Set(level)
	}
	json, err := cfg.json()
	if err != nil {
		return
	}
	if cur := o.base.Load(); cur != nil && cur.json == json {
		return
	}
	opts := &slog.HandlerOptions{Level: &o.level}
	var inner slog.Handler = slog.NewTextHandler(o.w, opts)
	if json {
		inner = slog.NewJSONHandler(o.w, opts)
	}
	handler := inner
	if o.wrap != nil {
		if h := o.wrap(inner); h != nil {
			handler = h
		}
	}
	o.base.Store(&logBase{json: json, inner: inner, handler: handler})
}

// appHandler is the slog.Handler of the App's logger. It writes through the
// output's current handler, so a format change and a wrap reach every logger
// derived from it: a handler derived with WithAttrs or WithGroup keeps the
// steps that derived it and replays them on the new handler the first time
// it is used after a swap. It joins what a record's context carries into the
// record (see Handle), beneath the wrap, so the wrap sees the joined
// attributes.
type appHandler struct {
	out *logOutput
	// steps are the WithAttrs and WithGroup calls that lead from the
	// output's handler to this one, in order. Never modified.
	steps []handlerStep
	// rootSteps is the number of steps before the first WithGroup: their
	// attributes are at the root, and a group is open when it is less than
	// len(steps).
	rootSteps int
	// derived is the output's handler with steps applied, and the generation
	// it was derived from.
	derived atomic.Pointer[derivedHandler]
}

// handlerStep is one WithAttrs call (attrs) or one WithGroup call (group).
type handlerStep struct {
	attrs []slog.Attr
	group string
}

func (s handlerStep) apply(h slog.Handler) slog.Handler {
	if s.group != "" {
		return h.WithGroup(s.group)
	}
	return h.WithAttrs(s.attrs)
}

// derivedHandler is an appHandler's handler for one generation.
type derivedHandler struct {
	base    *logBase
	handler slog.Handler
}

// Enabled reports whether the current handler writes records of level.
func (h *appHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.current().handler.Enabled(ctx, level)
}

// Handle writes the record with the output's current handler, joined with
// what ctx carries: the attributes of its log nodes and its request ID, at the
// root, one value per key (see [ContextWithLogAttrs]). A context without a
// log node costs one Value lookup.
func (h *appHandler) Handle(ctx context.Context, r slog.Record) error {
	cur := h.current()
	n := logNodeFrom(ctx)
	if n == nil {
		return cur.handler.Handle(ctx, r)
	}
	root := h.steps[:h.rootSteps]
	if h.rootSteps == len(h.steps) {
		// No group is open: the attributes join the record itself, after
		// those the call passed.
		var buf [joinStack]slog.Attr
		add := dropRecordKeys(r, joinCandidates(n, root, buf[:0]))
		if len(add) != 0 {
			r = r.Clone()
			r.AddAttrs(add...)
		}
		return cur.handler.Handle(ctx, r)
	}
	// A group is open, and every attribute added to the record would land in
	// it. The context's attributes are applied to the output's handler before
	// the logger's steps are replayed, so they stay at the root.
	add := joinCandidates(n, root, nil)
	if len(add) == 0 {
		return cur.handler.Handle(ctx, r)
	}
	out := cur.base.handler.WithAttrs(add)
	for _, s := range h.steps {
		out = s.apply(out)
	}
	return out.Handle(ctx, r)
}

// WithAttrs returns a handler whose records carry attrs.
func (h *appHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	return h.derive(handlerStep{attrs: attrs})
}

// WithGroup returns a handler whose later attributes are in the group name.
func (h *appHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.derive(handlerStep{group: name})
}

// derive returns the handler one step after h. The step is applied to h's
// current handler at once, so a With call costs what it costs slog's own
// handlers, and is replayed only after a format change.
func (h *appHandler) derive(step handlerStep) *appHandler {
	steps := make([]handlerStep, len(h.steps)+1)
	copy(steps, h.steps)
	steps[len(h.steps)] = step
	child := &appHandler{out: h.out, steps: steps, rootSteps: h.rootSteps}
	if step.group == "" && h.rootSteps == len(h.steps) {
		child.rootSteps = len(steps)
	}
	cur := h.current()
	child.derived.Store(&derivedHandler{base: cur.base, handler: step.apply(cur.handler)})
	return child
}

// current returns h's handler for the output's current generation, deriving
// it when the output's handler was swapped since h last wrote. Two goroutines
// that derive at once store equal handlers.
func (h *appHandler) current() *derivedHandler {
	base := h.out.base.Load()
	if d := h.derived.Load(); d != nil && d.base == base {
		return d
	}
	handler := base.handler
	for _, s := range h.steps {
		handler = s.apply(handler)
	}
	d := &derivedHandler{base: base, handler: handler}
	h.derived.Store(d)
	return d
}
