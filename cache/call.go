package cache

import (
	"fmt"
	"reflect"
	"runtime/debug"

	"github.com/credo-go/credo"
)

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

// call runs application code on a goroutine of its own and waits for it, so
// neither a panic nor a runtime.Goexit, which a test's t.Fatal calls, reaches
// the caller's goroutine. Both come back as the call's error.
func call(owner reflect.Type, phase credo.PanicPhase, fn func() error) error {
	done := make(chan error, 1)
	go func() {
		err := fmt.Errorf("cache: the %s of %s ended its goroutine with runtime.Goexit", phase, owner)
		defer func() {
			if v := recover(); v != nil {
				err = &credo.PanicError{Type: owner, Phase: phase, Value: v, Stack: string(debug.Stack())}
			}
			done <- err
		}()
		err = fn()
	}()
	return <-done
}
