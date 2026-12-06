package di_test

import (
	"testing"

	"github.com/credo-go/credo/internal/di"
	"github.com/credo-go/credo/internal/startbuild"
)

// marked carries the start-build mark, as config.Live does.
type marked struct {
	startbuild.Marker
	n int
}

// A binding whose type carries the start-build mark is in the start plan
// while it is unbuilt, and leaves it once built; it is never start work, and
// a value binding of it, already built, is never planned.
func TestStartPlan_StartBuildMark(t *testing.T) {
	t.Run("constructor", func(t *testing.T) {
		c := di.New()
		calls := 0
		if err := c.Provide(func() *marked { calls++; return &marked{n: 1} }); err != nil {
			t.Fatal(err)
		}
		seal(t, c)
		if c.HasStartWork() {
			t.Error("HasStartWork = true for a marked binding alone, want false")
		}
		plan := startPlan(t, c, di.TierInternal)
		if len(plan) != 1 || plan[0].Type().String() != "*di_test.marked" {
			t.Fatalf("plan = %v, want the marked binding", plan)
		}
		if _, err := c.BuildUnit(plan[0]); err != nil || calls != 1 {
			t.Fatalf("BuildUnit = %v after %d calls, want one call", err, calls)
		}
		if plan := startPlan(t, c, di.TierInternal); len(plan) != 0 {
			t.Errorf("plan after the build = %v, want empty", plan)
		}
	})

	t.Run("value", func(t *testing.T) {
		c := di.New()
		if err := c.ProvideValue(&marked{n: 1}); err != nil {
			t.Fatal(err)
		}
		seal(t, c)
		if plan := startPlan(t, c, di.TierInternal); len(plan) != 0 || c.HasStartWork() {
			t.Errorf("plan = %v, HasStartWork = %v; want neither for a value binding", plan, c.HasStartWork())
		}
	})
}
