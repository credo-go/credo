package credo

import (
	"context"
	"log/slog"
	"slices"
)

// Log enrichment travels in the context.Context. A context carries a chain of
// log nodes under one private key: each node adds attributes, may attach a
// logger and holds the request ID, and links to the node before it, so one
// Value lookup finds all of it. The App's log handler (appHandler.Handle)
// adds what a record's context carries to the record, so every logger derived
// from the App's is correlated when it is called with the context. Logger
// returns the logger for a context: the one attached to it, else the logger
// of the App the context names (appKey), else slog.Default().

// logNodeKey is the context key of the innermost log node.
type logNodeKey struct{}

// logNode is one link of a context's log enrichment. A node is never modified
// after it is built, so a context handed to another goroutine keeps the
// attributes it had. A new node links to the one before it and inherits its
// attached logger and its request ID, so the innermost node answers both with
// no walk.
type logNode struct {
	prev      *logNode
	attrs     []slog.Attr  // the attributes this node adds; nil for none
	logger    *slog.Logger // the attached logger, inherited; nil for none
	requestID string       // the request ID, inherited
}

// logNodeFrom returns the innermost log node ctx carries, nil for none or for
// a nil ctx.
func logNodeFrom(ctx context.Context) *logNode {
	if ctx == nil {
		return nil
	}
	n, _ := ctx.Value(logNodeKey{}).(*logNode)
	return n
}

// child returns a node over n, which may be nil, that adds attrs and inherits
// n's logger and request ID.
func (n *logNode) child(attrs []slog.Attr) *logNode {
	c := &logNode{prev: n, attrs: attrs}
	if n != nil {
		c.logger, c.requestID = n.logger, n.requestID
	}
	return c
}

// withLogger returns a node over n, which may be nil, that attaches l.
func (n *logNode) withLogger(l *slog.Logger) *logNode {
	c := n.child(nil)
	c.logger = l
	return c
}

// appKey is the context key under which a context names the App that made
// it: the base context of the requests the App's managed server serves, the
// node a mount builds for a mounted App's request, and the adapter a Context
// embeds for a request served through App.ServeHTTP directly.
type appKey struct{}

// appFrom returns the App ctx names, nil for none.
func appFrom(ctx context.Context) *App {
	app, _ := ctx.Value(appKey{}).(*App)
	return app
}

// appContext is the adapter a Context embeds: it answers appKey with the App
// and forwards every other key to the context it wraps. Context.initHead
// installs it only when the request's own context does not name the App, and
// re-parents it only before the head is first handed out (at construction,
// and again after the request tracer's start). A Context is never pooled: the
// adapter is part of a context handed to other goroutines, so a reused
// Context would rewrite a context someone still holds.
type appContext struct {
	context.Context
	app *App
}

// Value answers appKey with the App and forwards every other key.
func (a *appContext) Value(key any) any {
	if key == (appKey{}) {
		return a.app
	}
	return a.Context.Value(key)
}

// ContextWithLogger returns a copy of ctx that carries l: [Logger] returns l
// for it and for every context derived from it, and the framework's records
// about a request whose context carries it go to l, the access record and
// the recovery record included unless they have a logger of their own. It is
// for a test that discards or captures records and for a scope that needs
// another destination; in a handler, [Context.SetLogger] attaches a logger to
// the request.
//
// The context's attributes and request ID reach the records l writes with
// the context: a logger derived from the App's joins them in the App's
// handler, and the binding Logger returns joins them, once, into a logger
// with a handler of its own. A logger attached later in a derived context
// replaces it there.
//
// ContextWithLogger panics for a nil ctx, as context.WithValue does, and for
// a nil logger, as slog.New(nil) does.
func ContextWithLogger(ctx context.Context, l *slog.Logger) context.Context {
	if ctx == nil {
		panic("credo: ContextWithLogger: nil context.Context")
	}
	if l == nil {
		panic("credo: ContextWithLogger: nil *slog.Logger")
	}
	return context.WithValue(ctx, logNodeKey{}, logNodeFrom(ctx).withLogger(l))
}

// Logger returns the logger for ctx: the one attached with
// [ContextWithLogger] or [Context.SetLogger], else the logger of the App that
// made ctx — a request's, a worker run's, a call the App makes on a
// component, a reload callback's, a health check's — else [slog.Default]. It
// never returns nil.
//
//	func (s *Orders) Create(ctx context.Context, in NewOrder) error {
//		credo.Logger(ctx).Info("order created", "order_id", id) // request_id on the record
//		return nil
//	}
//
// The logger is bound to ctx: its Info, which passes no context, writes as
// InfoContext(ctx, …) does, so the records carry what ctx carries — the
// request ID, the attributes of [Context.AddLogAttrs] and
// [ContextWithLogAttrs], a span — and a handler that decides in Enabled from
// the context sees ctx. A call with a context of its own, InfoContext(other,
// …), writes with that one. A logger kept past the call writes, without a
// context, what ctx carried when it was obtained.
//
// Inside a call the App makes on a component, and in a worker's run, the
// logger carries component=<name>. A context no App made, and a nil ctx,
// give slog.Default(), bound to ctx when ctx carries log attributes so that
// they are written; an application that wants those records in its own sink
// sets slog.SetDefault(app.Logger()) in main. The App's own logger never
// comes from slog.Default().
//
// Each call returns a new binding, two small allocations; code that writes
// many records keeps the logger it obtained.
func Logger(ctx context.Context) *slog.Logger {
	if ctx == nil {
		return slog.Default()
	}
	n := logNodeFrom(ctx)
	var l *slog.Logger
	switch {
	case n != nil && n.logger != nil:
		l = n.logger
	case appFrom(ctx) != nil:
		l = appFrom(ctx).Logger()
	case n == nil:
		return slog.Default()
	default:
		l = slog.Default()
	}
	return bindLogger(l, ctx)
}

// bindLogger returns l bound to ctx.
func bindLogger(l *slog.Logger, ctx context.Context) *slog.Logger {
	return slog.New(bindHandlerFor(l.Handler(), ctx))
}

// bindHandlerFor returns h bound to ctx. A binding is rebound, not wrapped
// again.
func bindHandlerFor(h slog.Handler, ctx context.Context) *bindHandler {
	if b, ok := h.(*bindHandler); ok {
		nb := *b
		nb.ctx = ctx
		return &nb
	}
	_, isApp := h.(*appHandler)
	return &bindHandler{inner: h, ctx: ctx, join: !isApp, root: h}
}

// joinsItself reports whether a record written through h with a context
// carries the context's attributes without a binding: h is the App's
// handler, or a binding.
func joinsItself(h slog.Handler) bool {
	switch h.(type) {
	case *appHandler, *bindHandler:
		return true
	}
	return false
}

// bindHandler is the handler of the logger Logger returns. It substitutes its
// bound context for context.Background(), the context slog.Logger.Info and
// its kin pass, in Enabled and in Handle, and re-wraps on WithAttrs and
// WithGroup, so a logger derived from it stays bound. Over a handler that is
// not the App's (join), it adds the context's attributes itself, with the
// App's one-key rule; over the App's handler it leaves the join to it. A
// foreign handler that wraps the App's is joined here and again by the App's
// handler, and each key is still written once, since the second join drops
// what the record already carries.
type bindHandler struct {
	inner slog.Handler
	ctx   context.Context
	join  bool

	// For join: the handler at binding time, and the WithAttrs and WithGroup
	// calls made through the binding since, so a grouped logger keeps the
	// context's attributes at the root. rootSteps counts the steps before
	// the first group.
	root      slog.Handler
	steps     []handlerStep
	rootSteps int
}

func (h *bindHandler) bound(ctx context.Context) context.Context {
	if ctx == nil || ctx == context.Background() {
		return h.ctx
	}
	return ctx
}

// Enabled reports whether the inner handler writes records of level, asked
// with the bound context when the call carries none.
func (h *bindHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(h.bound(ctx), level)
}

// Handle writes the record with the bound context when the call carries
// none, joining the context's attributes when the inner handler does not.
func (h *bindHandler) Handle(ctx context.Context, r slog.Record) error {
	ctx = h.bound(ctx)
	if !h.join {
		return h.inner.Handle(ctx, r)
	}
	n := logNodeFrom(ctx)
	if n == nil {
		return h.inner.Handle(ctx, r)
	}
	root := h.steps[:h.rootSteps]
	if h.rootSteps == len(h.steps) {
		var buf [joinStack]slog.Attr
		add := dropRecordKeys(r, joinCandidates(n, root, buf[:0]))
		if len(add) != 0 {
			r = r.Clone()
			r.AddAttrs(add...)
		}
		return h.inner.Handle(ctx, r)
	}
	add := joinCandidates(n, root, nil)
	if len(add) == 0 {
		return h.inner.Handle(ctx, r)
	}
	out := h.root.WithAttrs(add)
	for _, s := range h.steps {
		out = s.apply(out)
	}
	return out.Handle(ctx, r)
}

// WithAttrs returns the binding of the inner handler with attrs.
func (h *bindHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	nb := *h
	nb.inner = h.inner.WithAttrs(attrs)
	if h.join {
		nb.steps = appendStep(h.steps, handlerStep{attrs: attrs})
		if h.rootSteps == len(h.steps) {
			nb.rootSteps = len(nb.steps)
		}
	}
	return &nb
}

// WithGroup returns the binding of the inner handler with the group name.
func (h *bindHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	nb := *h
	nb.inner = h.inner.WithGroup(name)
	if h.join {
		nb.steps = appendStep(h.steps, handlerStep{group: name})
	}
	return &nb
}

// appendStep returns a new slice of steps followed by s.
func appendStep(steps []handlerStep, s handlerStep) []handlerStep {
	out := make([]handlerStep, len(steps)+1)
	copy(out, steps)
	out[len(steps)] = s
	return out
}

// argsToAttrs converts key-value pairs and Attrs as [slog.Logger.With] takes
// them. The members of a group with an empty key are inlined, as slog writes
// them, so the join compares their keys; an empty Attr is dropped.
func argsToAttrs(args []any) []slog.Attr {
	attrs := slog.Group("", args...).Value.Group()
	flat := true
	for _, a := range attrs {
		if a.Key == "" {
			flat = false
			break
		}
	}
	if flat {
		return attrs
	}
	out := make([]slog.Attr, 0, len(attrs))
	return appendInlined(out, attrs)
}

func appendInlined(out, attrs []slog.Attr) []slog.Attr {
	for _, a := range attrs {
		switch {
		case a.Key != "":
			out = append(out, a)
		case a.Value.Kind() == slog.KindGroup:
			out = appendInlined(out, a.Value.Group())
		}
	}
	return out
}

// ContextWithLogAttrs returns a copy of ctx whose records carry the
// attributes: a record written with it, or with a context derived from it,
// through the App's logger or a logger derived from it, carries them at the
// root, as a handler's records carry what [Context.AddLogAttrs] adds. args
// are key-value pairs and Attrs as [slog.Logger.With] takes them. Called with
// no arguments it returns ctx.
//
//	ctx = credo.ContextWithLogAttrs(ctx, "job", job.ID)
//	s.log.InfoContext(ctx, "job started") // job=<id> on the record
//
// The App's log handler joins a context's attributes into a record with one
// key, one value: an attribute is dropped when the record or the logger's
// With steps carry its key at the root, and among the context's attributes
// the innermost wins. The join never removes what the call or the logger
// supplied, so a call that repeats a key the logger holds from With writes it
// twice, as slog does; it compares keys at the root only, not inside a group
// with an empty key. Attributes that a handler other than the App's holds
// from With are invisible to it.
//
// A logger with a group open ([slog.Logger.WithGroup]) keeps the context's
// attributes at the root, at a cost per record: the attributes are applied
// to the output's handler and the logger's steps replayed for every record
// written with an enriched context, about eleven allocations and three times
// the time of a record without a group.
//
// A record written without a context, as [slog.Logger.Info] writes one,
// carries no attribute of any context; the logger [Logger] returns is bound
// to its context, so its Info writes as InfoContext does.
//
// ContextWithLogAttrs panics for a nil ctx, as context.WithValue does.
func ContextWithLogAttrs(ctx context.Context, args ...any) context.Context {
	if ctx == nil {
		panic("credo: ContextWithLogAttrs: nil context.Context")
	}
	if len(args) == 0 {
		return ctx
	}
	return context.WithValue(ctx, logNodeKey{}, logNodeFrom(ctx).child(argsToAttrs(args)))
}

// joinStack is the number of context attributes a join collects without an
// allocation.
const joinStack = 8

// joinCandidates appends to dst the attributes n's chain and request ID give
// that no stronger source holds: the innermost node wins a key, and a key
// that a With step of root carries — the logger's steps before its first
// group — is dropped.
// The result is in output order: the request ID, then the outermost node's
// attributes, then inner ones.
func joinCandidates(n *logNode, root []handlerStep, dst []slog.Attr) []slog.Attr {
	start := len(dst)
	for node := n; node != nil; node = node.prev {
		for i := len(node.attrs) - 1; i >= 0; i-- {
			a := node.attrs[i]
			if a.Key == "" || stepsHaveKey(root, a.Key) || hasAttrKey(dst[start:], a.Key) {
				continue
			}
			dst = append(dst, a)
		}
	}
	if id := n.requestID; id != "" && !stepsHaveKey(root, requestIDLogKey) && !hasAttrKey(dst[start:], requestIDLogKey) {
		dst = append(dst, slog.String(requestIDLogKey, id))
	}
	// Collected innermost first; reverse into output order.
	slices.Reverse(dst[start:])
	return dst
}

// requestIDLogKey is the key of the request ID on a record.
const requestIDLogKey = "request_id"

// dropRecordKeys removes from add every attribute whose key the record
// carries at its root.
func dropRecordKeys(r slog.Record, add []slog.Attr) []slog.Attr {
	if len(add) == 0 || r.NumAttrs() == 0 {
		return add
	}
	r.Attrs(func(a slog.Attr) bool {
		for i := 0; i < len(add); i++ {
			if add[i].Key == a.Key {
				add = append(add[:i], add[i+1:]...)
				i--
			}
		}
		return len(add) > 0
	})
	return add
}

// stepsHaveKey reports whether a WithAttrs step of steps carries key k.
func stepsHaveKey(steps []handlerStep, k string) bool {
	for i := range steps {
		if hasAttrKey(steps[i].attrs, k) {
			return true
		}
	}
	return false
}

func hasAttrKey(attrs []slog.Attr, k string) bool {
	for i := range attrs {
		if attrs[i].Key == k {
			return true
		}
	}
	return false
}
