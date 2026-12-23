package validation_test

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/credo-go/credo/validation"
)

const violationLimit = 100

// tree nests itself, so an input decides how deep and how wide it is.
type tree struct {
	Name     string `json:"name"`
	Children []tree `json:"children"`
}

func (n *tree) Validate() error {
	return validation.ValidateStruct(n,
		validation.Field(&n.Name, validation.Required[string]()),
		validation.Field(&n.Children),
	)
}

func violationsOf(t *testing.T, err error) validation.Violations {
	t.Helper()
	vs, ok := errors.AsType[validation.Violations](err)
	if !ok {
		t.Fatalf("err = %T %v, want Violations", err, err)
	}
	return vs
}

// checkClosed asserts that vs holds the limit's entries and one closing entry.
func checkClosed(t *testing.T, vs validation.Violations) {
	t.Helper()
	if len(vs) != violationLimit+1 {
		t.Fatalf("got %d violations, want %d and the closing entry", len(vs), violationLimit)
	}
	for i, v := range vs[:violationLimit] {
		if v.Code == "too_many_violations" || v.Field == "" {
			t.Fatalf("violation %d = %+v, want a rule's violation with its field", i, v)
		}
	}
	last := vs[violationLimit]
	if last.Code != "too_many_violations" || last.Field != "" || last.Params["max"] != violationLimit {
		t.Fatalf("last entry = %+v, want the closing entry without a field", last)
	}
}

func TestViolationLimit_Boundary(t *testing.T) {
	type req struct {
		Tags []string `json:"tags"`
	}
	for _, n := range []int{violationLimit - 1, violationLimit, violationLimit + 1, 5 * violationLimit} {
		r := req{Tags: make([]string, n)}
		vs := violationsOf(t, validation.ValidateStruct(&r,
			validation.Field(&r.Tags, validation.Each(validation.Required[string]()))))
		if n <= violationLimit {
			if len(vs) != n || vs[n-1].Code != "required" {
				t.Errorf("n=%d: got %d violations ending with %+v, want all of them and no closing entry", n, len(vs), vs[len(vs)-1])
			}
			continue
		}
		checkClosed(t, vs)
	}
}

func TestViolationLimit_EveryCollector(t *testing.T) {
	required := validation.Required[string]()
	many := make([]string, 3*violationLimit)
	wide := tree{Name: "root", Children: make([]tree, 3*violationLimit)}

	type holder struct {
		List  []string  `json:"list"`
		Ptr   *[]string `json:"ptr"`
		Outer tree      `json:"outer"`
		After string    `json:"after"`
	}
	tests := []struct {
		name  string
		field func(h *holder) validation.FieldRules
	}{
		{"Each", func(h *holder) validation.FieldRules { return validation.Field(&h.List, validation.Each(required)) }},
		{"When", func(h *holder) validation.FieldRules {
			return validation.Field(&h.List, validation.When(true, validation.Each(required)))
		}},
		{"NilSafe", func(h *holder) validation.FieldRules {
			return validation.Field(&h.Ptr, validation.NilSafe(validation.Each(required)))
		}},
		{"nested elements", func(h *holder) validation.FieldRules { return validation.Field(&h.Outer) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := holder{List: many, Ptr: &many, Outer: wide}
			ran := false
			after := validation.By(func(string) error { ran = true; return nil })
			vs := violationsOf(t, validation.ValidateStruct(&h, tt.field(&h), validation.Field(&h.After, after)))
			checkClosed(t, vs)
			if ran {
				t.Error("a field after the closed list was validated")
			}
		})
	}
}

// A rule that never ends returning failures is cut where it is collected.
func TestViolationLimit_CustomRule(t *testing.T) {
	type req struct {
		Name string `json:"name"`
	}
	big := make(validation.Violations, 10*violationLimit)
	for i := range big {
		big[i] = *validation.NewViolation("custom", "is wrong")
	}
	var r req
	vs := violationsOf(t, validation.ValidateStruct(&r,
		validation.Field(&r.Name, validation.By(func(string) error { return big }))))
	checkClosed(t, vs)
	if big[0].Field != "" {
		t.Error("collecting changed the rule's own list")
	}
}

func TestEach_AfterFailedRule(t *testing.T) {
	type req struct {
		Tags []string `json:"tags"`
	}
	length := validation.SliceLength[string](1, 2)
	calls := 0
	each := validation.Each(validation.By(func(string) error {
		calls++
		return validation.NewViolation("bad", "is bad")
	}))
	r := req{Tags: []string{"a", "b", "c"}}

	vs := violationsOf(t, validation.ValidateStruct(&r, validation.Field(&r.Tags, length, each)))
	if len(vs) != 1 || vs[0].Code != "count" || calls != 0 {
		t.Errorf("length first: %v after %d element calls, want the count violation alone", vs, calls)
	}
	vs = violationsOf(t, validation.ValidateStruct(&r, validation.Field(&r.Tags, validation.When(true, length, each))))
	if len(vs) != 1 || calls != 0 {
		t.Errorf("inside When: %v after %d element calls, want the count violation alone", vs, calls)
	}
	vs = violationsOf(t, validation.ValidateStruct(&r, validation.Field(&r.Tags, each, length)))
	if len(vs) != 4 || vs[0].Field != "tags[0]" || vs[3].Code != "count" {
		t.Errorf("Each first: %v, want every element and the count", vs)
	}
}

func TestFieldPath_Limit(t *testing.T) {
	root := tree{Name: "root"}
	at := &root
	for range 400 {
		at.Children = []tree{{Name: "n"}}
		at = &at.Children[0]
	}
	at.Name = ""
	vs := violationsOf(t, root.Validate())
	if len(vs) != 1 {
		t.Fatalf("got %d violations, want 1", len(vs))
	}
	got := vs[0].Field
	if len(got) > 1100 || !strings.HasPrefix(got, "….children[0]") && !strings.HasPrefix(got, "…[0]") || !strings.HasSuffix(got, ".children[0].name") {
		t.Errorf("field = %q (%d bytes), want the innermost part behind an ellipsis", got, len(got))
	}
}

// The cost of refusing an input is bounded by its size, however it is nested.
func TestViolationLimit_Allocation(t *testing.T) {
	deep := func(depth, width int) *tree {
		root := &tree{}
		at := root
		for range depth {
			at.Children = make([]tree, 1)
			at = &at.Children[0]
		}
		at.Children = make([]tree, width)
		return root
	}
	for _, tt := range []struct {
		name         string
		depth, width int
		maxMB        uint64
	}{
		{"deep", 2000, 1, 200},
		{"wide", 1, 200_000, 5},
		{"deep and wide", 200, 200_000, 20},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := deep(tt.depth, tt.width)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			vs := violationsOf(t, n.Validate())
			runtime.ReadMemStats(&after)
			if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > tt.maxMB {
				t.Errorf("validation allocated %d MB, want at most %d", mb, tt.maxMB)
			} else {
				t.Logf("%d MB", mb)
			}
			checkClosed(t, vs)
		})
	}
}
