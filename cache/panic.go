package cache

import "github.com/credo-go/credo"

const (
	// PanicLoad is the phase of a *credo.PanicError whose loader panicked.
	PanicLoad credo.PanicPhase = "load"
	// PanicOnChange is the phase of a *credo.PanicError whose
	// [Lookup.OnChange] callback panicked.
	PanicOnChange credo.PanicPhase = "change callback"
	// PanicStore is the phase of a *credo.PanicError whose [Store], or whose
	// value's encoding, panicked after a load. It is logged and not returned.
	PanicStore credo.PanicPhase = "store write"
)
