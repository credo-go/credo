// Copyright (c) 2015-present Peter Kieltyka (https://github.com/pkieltyka), Google Inc.
// Originally derived from github.com/go-chi/chi (MIT License).

package credo

import (
	"context"
	"net/http"

	"github.com/credo-go/credo/internal/radix"
)

// routeCtxKey is the context key for storing the RouteContext.
// Using a pointer to a private struct guarantees uniqueness.
var routeCtxKey = &struct{ name string }{"RouteContext"}

// getRouteContext returns the RouteContext from the request context.
// Returns nil if no RouteContext is set.
func getRouteContext(r *http.Request) *radix.RouteContext {
	val := r.Context().Value(routeCtxKey)
	if val == nil {
		return nil
	}
	rctx, _ := val.(*radix.RouteContext)
	return rctx
}

// withRouteContext returns a new request with the given RouteContext
// stored in its context.
func withRouteContext(r *http.Request, rctx *radix.RouteContext) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), routeCtxKey, rctx))
}
