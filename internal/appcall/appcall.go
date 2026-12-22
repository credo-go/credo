// Package appcall runs application code for a framework package that has
// goroutines of its own.
package appcall

import (
	"fmt"
	"reflect"
	"runtime/debug"

	"github.com/credo-go/credo"
)

// Run calls fn on a goroutine of its own and waits for it, so neither a panic
// nor a runtime.Goexit, which a test's t.Fatal calls, reaches the caller's
// goroutine. Both come back as the call's error: a panic as a
// *credo.PanicError of owner and phase.
func Run(owner reflect.Type, phase credo.PanicPhase, fn func() error) error {
	done := make(chan error, 1)
	go func() {
		err := fmt.Errorf("credo: the %s of %s ended its goroutine with runtime.Goexit", phase, owner)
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
