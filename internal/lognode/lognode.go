// Package lognode holds the log enrichment a context.Context carries: a chain
// of nodes under one key, each adding attributes, perhaps attaching a logger,
// and holding the request ID. The root package builds the nodes and joins
// them into records; a framework module of the root module reads the logger
// attached to a request, which it tells from the App's without a name of the
// root package's API.
package lognode

import (
	"context"
	"log/slog"
)

// Key is the context key of the innermost node.
type Key struct{}

// Node is one link of a context's log enrichment. A node is never modified
// after it is built, so a context handed to another goroutine keeps the
// attributes it had. A new node links to the one before it and inherits its
// attached logger and its request ID, so the innermost node answers both with
// no walk.
type Node struct {
	Prev      *Node
	Attrs     []slog.Attr  // the attributes this node adds; nil for none
	Logger    *slog.Logger // the attached logger, inherited; nil for none
	RequestID string       // the request ID, inherited
}

// From returns the innermost node ctx carries, nil for none or for a nil
// ctx.
func From(ctx context.Context) *Node {
	if ctx == nil {
		return nil
	}
	n, _ := ctx.Value(Key{}).(*Node)
	return n
}

// Attached returns the logger attached to ctx, nil for none.
func Attached(ctx context.Context) *slog.Logger {
	if n := From(ctx); n != nil {
		return n.Logger
	}
	return nil
}

// Child returns a node over n, which may be nil, that adds attrs and inherits
// n's logger and request ID.
func (n *Node) Child(attrs []slog.Attr) *Node {
	c := &Node{Prev: n, Attrs: attrs}
	if n != nil {
		c.Logger, c.RequestID = n.Logger, n.RequestID
	}
	return c
}

// WithLogger returns a node over n, which may be nil, that attaches l.
func (n *Node) WithLogger(l *slog.Logger) *Node {
	c := n.Child(nil)
	c.Logger = l
	return c
}
