package credo

import (
	"context"
	"fmt"
	"strings"
)

// Key is a typed key: it names a request value, set with [Context.Set] and
// read with [Context.Get], or a route meta value, set with [Route.SetMeta] and
// read with [Route.GetMeta]. The type parameter binds the value's type to the
// key, so a value of another type does not compile:
//
//	var Tenant = credo.NewKey[*TenantInfo]("tenant")
//
//	c.Set(Tenant, t)       // t must be a *TenantInfo
//	t, ok := c.Get(Tenant) // t is a *TenantInfo
//
// A key's identity is the value [NewKey] returns, not its name: two NewKey
// calls with one name are two keys, so the keys of two packages never collide.
// The name is for diagnostics only. (A [MessageKey] is the opposite: two
// message keys with one text are one catalog key.)
//
// A request value lives in the request's context.Context: Key is the context
// key. Code that holds only a context.Context — a service, a repository, a
// stdlib handler — reads a value with the key's [Key.From], and a worker, a
// stdlib middleware or a test attaches one with [Key.With]:
//
//	t, ok := Tenant.From(ctx) // t is a *TenantInfo
//
// Declare keys with NewKey, as package-level variables. The zero Key, declared
// without NewKey, is not a key: every method that takes one panics with it,
// since all zero keys of one type would be one key.
type Key[T any] struct {
	id *keyID
}

// keyID is a key's identity. Meta tables index by it; a request value's
// context key is the Key value itself, which compares by it.
type keyID struct {
	name string
}

// NewKey returns a new key for values of type T. name is for diagnostics: it
// is what the key's String method returns, and it does not make two keys one.
func NewKey[T any](name string) Key[T] {
	return Key[T]{id: &keyID{name: name}}
}

// String returns the key's name, as given to [NewKey].
func (k Key[T]) String() string {
	if k.id == nil {
		return "<zero credo.Key>"
	}
	return k.id.name
}

// From returns the value ctx carries under the key and reports whether it
// carries one, as [Context.Get] does in a handler and [Exchange.Get] in an
// observer: a value set with [Context.Set] or [Key.With] is found. It returns
// the zero value and false for a nil ctx, for a ctx without the key, and for a
// nil interface value.
//
// From panics for a zero Key.
func (k Key[T]) From(ctx context.Context) (T, bool) {
	k.mustID("Key.From")
	if ctx == nil {
		var zero T
		return zero, false
	}
	v, ok := ctx.Value(k).(T)
	return v, ok
}

// With returns a copy of ctx that carries v under the key, for code that
// holds a context.Context and no [Context]: a worker's run, a stdlib
// middleware, a test that builds a request. A value set again with With
// shadows the earlier one in the returned context. In a handler, [Context.Set]
// is the form that keeps the value for the rest of the request.
//
// With is a method on a value that returns a derived value, as
// [log/slog.Logger.With] does; it is not an [Option].
//
// With panics for a zero Key and for a nil ctx, as [context.WithValue] does.
func (k Key[T]) With(ctx context.Context, v T) context.Context {
	k.mustID("Key.With")
	if ctx == nil {
		panic("credo: Key.With: nil context.Context; pass the context the value is added to")
	}
	return context.WithValue(ctx, k, v)
}

// mustID returns the key's identity and panics, naming op, for a zero key.
func (k Key[T]) mustID(op string) *keyID {
	if k.id == nil {
		zeroKeyPanic[T](op)
	}
	return k.id
}

// zeroKeyPanic is kept out of mustID so that the accessors stay small enough
// to inline.
//
//go:noinline
func zeroKeyPanic[T any](op string) {
	typ := strings.TrimPrefix(fmt.Sprintf("%T", (*T)(nil)), "*")
	panic(fmt.Sprintf("credo: %s: the key is a zero credo.Key[%s]; declare it with credo.NewKey", op, typ))
}
