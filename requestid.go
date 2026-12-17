// Copyright (c) 2015-present Peter Kieltyka (https://github.com/pkieltyka), Google Inc.
// Originally derived from github.com/go-chi/chi/middleware (MIT License).

package credo

import (
	"context"
	"fmt"
	"strings"

	internalrequestid "github.com/credo-go/credo/internal/requestid"
)

// RequestID returns the request ID ctx carries: the ID [App.UseRequestID]
// issued for the request whose context ctx is or derives from. A service, an
// outbound client or a job enqueuer handed the request's context reads the
// correlation ID with it, without a parameter for it; in a handler,
// [Context.RequestID] returns the same ID.
//
// The ID is on the request's context before the first [App.PreRouting]
// middleware runs, and every context derived from it carries it, a scope's
// and a detached one (context.WithoutCancel) included. RequestID returns ""
// for a nil ctx, for a context no request made, and for a request of an App
// without the feature.
//
// The ID is a field of the request's log node, the one [Context.AddLogAttrs]
// and [ContextWithLogAttrs] extend, so it is read with the lookup that finds
// the request's log attributes. Only the feature issues an ID.
func RequestID(ctx context.Context) string {
	if n := logNodeFrom(ctx); n != nil {
		return n.requestID
	}
	return ""
}

// RequestIDConfig configures the request ID feature installed by
// [App.UseRequestID]. The zero value selects every default.
type RequestIDConfig struct {
	// Header is the HTTP header the request ID is read from and written to.
	// Default: "X-Request-Id". Credential headers (Authorization,
	// Proxy-Authorization, Cookie) are rejected at registration because the
	// value is echoed on the response and attached to log records.
	Header string

	// Generator creates a request ID when the client did not send a valid
	// one. Default: crypto/rand.Text (a 128-bit base32 string).
	Generator func() string

	// Limit is the maximum accepted length of an incoming request ID; longer
	// values are discarded and a new ID is generated, so a client cannot
	// inject arbitrarily large values. Default: 64.
	Limit int
}

// requestIDFeature is the normalized request ID configuration.
type requestIDFeature struct {
	header    string
	generator func() string
	limit     int
}

// UseRequestID installs request correlation: every request gets an ID —
// the incoming Header value when it is present, within Limit and made of
// safe header/log characters, otherwise a freshly generated one — published
// on the response header, readable through [Context.RequestID] in a handler
// and [RequestID] from the request's context, and written as the request_id
// attribute of every record written with the request's context through the
// App's logger or one derived from it.
//
// The feature is off by default; without it no ID is generated or echoed and
// Context.RequestID returns "". It is independent of [App.UseAccessLog]:
// access records carry an empty request_id when only access logging is
// installed. UseRequestID accepts zero configs for the defaults or one config;
// it panics for more than one config, when called twice, or after the App was
// prepared or shut down.
func (app *App) UseRequestID(cfgs ...RequestIDConfig) {
	cfg := oneConfig("App.UseRequestID", cfgs)
	f := &requestIDFeature{
		header:    cfg.Header,
		generator: cfg.Generator,
		limit:     cfg.Limit,
	}
	if f.header == "" {
		f.header = internalrequestid.Header
	}
	switch strings.ToLower(f.header) {
	case "authorization", "proxy-authorization", "cookie":
		panic(fmt.Sprintf("credo: App.UseRequestID: Header %q is a credential header and cannot carry a request ID", f.header))
	}
	if f.generator == nil {
		f.generator = internalrequestid.Generate
	}
	if f.limit <= 0 {
		f.limit = internalrequestid.DefaultLimit
	}
	app.installFeature("App.UseRequestID", func() {
		if app.requestID != nil {
			panic("credo: App.UseRequestID called twice; call it once with one RequestIDConfig")
		}
		app.requestID = f
	})
}

// apply resolves the request ID once per request, before any consumer needs
// it, and stores it in the request's log node.
func (f *requestIDFeature) apply(c *Context) {
	id := internalrequestid.Resolve(c.request.Header.Get(f.header), f.limit, f.generator)
	c.setRequestID(id)
	c.response.Header().Set(f.header, id)
	c.pendingLogAttrID = id
}

// setRequestID pushes a log node that carries id over the head: a node of a
// mount's parent or of a base context is inherited, and its request ID
// replaced.
func (c *Context) setRequestID(id string) {
	n := c.logNode().child(nil)
	n.requestID = id
	c.setValue(logNodeKey{}, n)
}
