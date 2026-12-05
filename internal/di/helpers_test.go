package di_test

import (
	"testing"

	"github.com/credo-go/credo/internal/di"
)

// seal finalizes c and fails the test when validation fails. Resolve is
// admitted only after Seal, so every resolving test calls it first.
func seal(tb testing.TB, c *di.Container) {
	tb.Helper()
	if err := c.Seal(); err != nil {
		tb.Fatalf("Seal: %v", err)
	}
}

// startPlan returns the start plan of tier and fails the test when the plan
// cannot place a unit.
func startPlan(tb testing.TB, c *di.Container, tier di.Tier) []*di.Unit {
	tb.Helper()
	plan, unplaced := c.StartPlan(tier)
	if unplaced != nil {
		tb.Fatalf("StartPlan(%s): %v", tier, unplaced)
	}
	return plan
}
