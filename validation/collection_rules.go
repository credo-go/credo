package validation

import (
	"fmt"
	"strconv"
)

// NotEmptySlice creates a [Rule] that fails when the slice has no elements
// (nil or zero length). It is the slice counterpart of [Required], whose
// comparable constraint excludes slices; the check is len-based — no
// reflection.
//
//	validation.Field(&o.Items, validation.NotEmptySlice[Item]())
func NotEmptySlice[E any]() Rule[[]E] {
	return funcRule[[]E](func(value []E) error {
		if len(value) == 0 {
			return newRuleError("not_empty", "must not be empty", nil)
		}
		return nil
	})
}

// NotEmptyMap creates a [Rule] that fails when the map has no entries
// (nil or zero length). It is the map counterpart of [Required], whose
// comparable constraint excludes maps; the check is len-based — no
// reflection.
//
//	validation.Field(&c.Limits, validation.NotEmptyMap[string, int]())
func NotEmptyMap[K comparable, V any]() Rule[map[K]V] {
	return funcRule[map[K]V](func(value map[K]V) error {
		if len(value) == 0 {
			return newRuleError("not_empty", "must not be empty", nil)
		}
		return nil
	})
}

// SliceLength creates a [Rule] that validates the number of elements of a
// slice is between min and max (inclusive). A body-size limit bounds bytes, so
// a list of small elements passes it at any count the bytes allow; this rule
// bounds the count.
//
// An empty slice (nil or zero length) passes, as an empty string passes
// [Length] — use [NotEmptySlice] to enforce presence. A failure has the code
// "count" with the bounds as its "min" and "max" parameters.
//
//	validation.Field(&o.Items,
//	    validation.NotEmptySlice[Item](), validation.SliceLength[Item](1, 100))
func SliceLength[E any](min, max int) Rule[[]E] {
	return funcRule[[]E](func(value []E) error {
		return checkCount(len(value), min, max)
	})
}

// MapLength creates a [Rule] that validates the number of entries of a map is
// between min and max (inclusive). It is the map counterpart of
// [SliceLength]: an empty map (nil or zero length) passes — use [NotEmptyMap]
// to enforce presence — and a failure has the code "count" with the bounds as
// its "min" and "max" parameters.
//
//	validation.Field(&c.Labels, validation.MapLength[string, string](0, 20))
func MapLength[K comparable, V any](min, max int) Rule[map[K]V] {
	return funcRule[map[K]V](func(value map[K]V) error {
		return checkCount(len(value), min, max)
	})
}

// checkCount is the element-count check SliceLength and MapLength share.
func checkCount(n, min, max int) error {
	if n == 0 {
		return nil
	}
	if n < min || n > max {
		return newRuleError("count",
			fmt.Sprintf("must have between %d and %d items", min, max),
			map[string]any{"min": min, "max": max},
		)
	}
	return nil
}

// Each creates a [Rule] that validates each element of a slice against the
// given rules. Error fields use bracket notation: "[0]", "[1]", etc. It does
// not run once a rule before it on the same field failed, so
//
//	validation.Field(&r.Tags, validation.SliceLength[string](1, 100), validation.Each(validation.Length(2, 50)))
//
// walks no list the length rule refused.
func Each[T any](rules ...Rule[T]) Rule[[]T] {
	return &eachRule[T]{rules: rules}
}

type eachRule[T any] struct {
	rules []Rule[T]
}

// validatesElements implements elementRule.
func (r *eachRule[T]) validatesElements() {}

func (r *eachRule[T]) Validate(value []T) error {
	var allErrors Violations
	for i, elem := range value {
		if allErrors.closed() {
			break
		}
		// The index is written only for an element that fails.
		start := len(allErrors)
		if internal := collectRules(&allErrors, r.rules, elem, ""); internal != nil {
			return internal
		}
		if len(allErrors) > start {
			prefix := "[" + strconv.Itoa(i) + "]"
			for j := start; j < min(len(allErrors), maxViolations); j++ {
				allErrors[j].Field = joinFieldPath(prefix, allErrors[j].Field)
			}
		}
	}
	if len(allErrors) == 0 {
		return nil
	}
	return allErrors
}

// When creates a [Rule] that conditionally applies rules based on a boolean
// condition. When the condition is false, validation is skipped (returns nil).
// When true, all inner rules are executed and errors are collected.
//
//	validation.Field(&o.CardNumber,
//	    validation.When(o.PaymentMethod == "card",
//	        validation.Required[string](), validation.Length(13, 19),
//	    ),
//	)
func When[T any](condition bool, rules ...Rule[T]) Rule[T] {
	return &whenRule[T]{condition: condition, rules: rules}
}

type whenRule[T any] struct {
	condition bool
	rules     []Rule[T]
}

func (r *whenRule[T]) Validate(value T) error {
	if !r.condition {
		return nil
	}
	var allErrors Violations
	if internal := collectRules(&allErrors, r.rules, value, ""); internal != nil {
		return internal
	}
	if len(allErrors) == 0 {
		return nil
	}
	return allErrors
}

// NilSafe wraps rules for use with pointer fields. When the pointer is nil,
// validation is skipped. When non-nil, the value is dereferenced and inner
// rules execute. Used for PATCH/partial update support.
//
//	type UpdateUserInput struct {
//	    Name *string `json:"name"`
//	}
//
//	validation.Field(&u.Name, validation.NilSafe(validation.Length(2, 100)))
func NilSafe[T any](rules ...Rule[T]) Rule[*T] {
	return &nilSafeRule[T]{rules: rules}
}

type nilSafeRule[T any] struct {
	rules []Rule[T]
}

func (r *nilSafeRule[T]) Validate(value *T) error {
	if value == nil {
		return nil
	}
	var allErrors Violations
	if internal := collectRules(&allErrors, r.rules, *value, ""); internal != nil {
		return internal
	}
	if len(allErrors) == 0 {
		return nil
	}
	return allErrors
}
