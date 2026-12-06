// Adapted from github.com/samber/do (MIT License).

package di

import (
	"fmt"
	"reflect"
)

// provider is one registered type's construction strategy. The container
// holds exactly one provider per type; the strategy decides how the singleton
// is built and which dependencies the graph validator, cycle detector and
// teardown scheduler see.
type provider interface {
	// deps returns the constructor parameter types the container must satisfy
	// (validated at Seal, walked for cycles, ordered at teardown). Pre-built
	// values have none.
	deps() []reflect.Type

	// build produces the instance. stack is the resolution stack that
	// parameter resolution extends for cycle detection; name is the unit's
	// name, which the framework parameters it produces are scoped to.
	build(c *Container, stack []reflect.Type, name string) (any, error)
}

// constructorProvider calls a reflected constructor (Provide) with parameters
// resolved from the container.
type constructorProvider struct {
	constructor  reflect.Value  // the constructor function
	paramTypes   []reflect.Type // cached constructor parameter types
	resultType   reflect.Type   // the T being registered
	returnsError bool           // true if constructor returns (T, error)
}

func (p *constructorProvider) deps() []reflect.Type { return p.paramTypes }

// build resolves every parameter before invoking the constructor, so a
// closing container rejects the dependent constructor without running it.
func (p *constructorProvider) build(c *Container, stack []reflect.Type, name string) (any, error) {
	params := make([]reflect.Value, len(p.paramTypes))
	for i, pt := range p.paramTypes {
		param, err := c.resolveParamValue(pt, name, stack)
		if err != nil {
			return nil, fmt.Errorf("di: constructing %s: param %d (%s): %w", p.resultType, i, pt, err)
		}
		params[i] = param
	}

	// A variadic constructor's last parameter is resolved as its collection,
	// []I, and passed as the variadic slice, as the worker forms pass it.
	var results []reflect.Value
	if p.constructor.Type().IsVariadic() {
		results = p.constructor.CallSlice(params)
	} else {
		results = p.constructor.Call(params)
	}
	instance := results[0].Interface()
	if p.returnsError {
		if errVal := results[1].Interface(); errVal != nil {
			return nil, fmt.Errorf("di: constructing %s: %w", p.resultType, errVal.(error))
		}
	}
	if unusableNil(instance) {
		return nil, fmt.Errorf("di: constructing %s: the constructor returned a nil %s; return a value, or an error",
			p.resultType, p.resultType)
	}
	return instance, nil
}

// unusableNil reports whether v is nil, or a nil pointer, func or chan: a
// value no consumer can use, which a binding refuses. A nil slice or map is
// an empty value that reads as one, and is accepted.
func unusableNil(v any) bool {
	if v == nil {
		return true
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return rv.IsNil()
	}
	return false
}

// valueProvider returns a pre-built value (ProvideValue). It has no
// dependencies and is always valid during Seal.
type valueProvider struct {
	value any
}

func (valueProvider) deps() []reflect.Type { return nil }

func (p valueProvider) build(*Container, []reflect.Type, string) (any, error) { return p.value, nil }
