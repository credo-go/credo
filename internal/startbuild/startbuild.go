// Package startbuild marks a binding type whose value the start walk builds
// although nothing resolves it before the start and the App calls nothing on
// it. config.Live embeds the mark: a live section's handle registers its
// section with the configuration when it is built, so a handle nothing has
// resolved by the start would leave its section out of every reload.
//
// The mark is sealed: Marked has an unexported method, so only a type that
// embeds Marker implements it.
package startbuild

import "reflect"

// Marker is embedded by a type the start walk builds. It has no size, and
// its method is promoted to the embedding type.
type Marker struct{}

func (Marker) builtAtStart() {}

// Marked is implemented by every type that embeds Marker, and by no other.
type Marked interface {
	builtAtStart()
}

// Type is Marked, for a planner that reads a binding's type.
var Type = reflect.TypeFor[Marked]()
