package validation_test

import (
	"math"
	"testing"
	"time"

	"github.com/credo-go/credo/validation"
)

func TestNumericRules_RefuseNaN(t *testing.T) {
	nan := math.NaN()
	for name, rule := range map[string]validation.Rule[float64]{
		"Min": validation.Min(0.0), "Max": validation.Max(1.0), "Between": validation.Between(0.0, 1.0),
	} {
		if rule.Validate(nan) == nil {
			t.Errorf("%s accepted NaN", name)
		}
	}
	if validation.Between[float32](0, 1).Validate(float32(nan)) == nil {
		t.Error("Between[float32] accepted NaN")
	}
}

func TestRequired_Time(t *testing.T) {
	offset, err := time.Parse(time.RFC3339, "0001-01-01T00:00:00+00:00")
	if err != nil {
		t.Fatal(err)
	}
	rule := validation.Required[time.Time]()
	for _, zero := range []time.Time{{}, offset, time.Time{}.In(time.FixedZone("x", 3600))} {
		if rule.Validate(zero) == nil {
			t.Errorf("Required accepted the zero time %v", zero)
		}
	}
	if err := rule.Validate(time.Unix(0, 0)); err != nil {
		t.Errorf("Required refused 1970: %v", err)
	}
}
