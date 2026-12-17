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
// from the App's is correlated when it is called with the context.

// logNodeKey is the context key of the innermost log node.
type logNodeKey struct{}

// logNode is one link of a context's log enrichment. A node is never modified
// after it is built, so a context handed to another goroutine keeps the
// attributes it had. A new node links to the one before it and inherits its
// request ID, so the innermost node answers it with no walk.
type logNode struct {
	prev      *logNode
	attrs     []slog.Attr // the attributes this node adds; nil for none
	requestID string      // the request ID, inherited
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
// n's request ID.
func (n *logNode) child(attrs []slog.Attr) *logNode {
	c := &logNode{prev: n, attrs: attrs}
	if n != nil {
		c.requestID = n.requestID
	}
	return c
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
