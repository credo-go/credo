package di

import (
	"cmp"
	"fmt"
	"slices"
)

// CallsStart reports whether the start walk calls the Start of u, whose
// value is built. A resource is started once, through its owner: a holder
// that claims nothing and a borrowed owner plan no Start.
func (c *Container) CallsStart(u *Unit) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return u.starts && u.RunsCapabilities(c.valueOf(u))
}

// buildsAtStartLocked reports whether the start walk builds binding u
// although it calls nothing on it: its type carries the start-build mark and
// its value is not built. Such a unit is not start work (HasStartWork), so an
// App that has no other start work serves without a start. c.mu must be held.
func (c *Container) buildsAtStartLocked(u *Unit) bool {
	if !u.buildsAtStart {
		return false
	}
	e := c.entryOf(u)
	return e != nil && e.state != entryBuilt
}

// StartPlan returns the units of tier the start walk visits, dependencies
// first with registration order as the tie-break: every unit the App starts,
// asks for readiness or runs a start step on, every constructor handed to
// Manage, and every unbuilt binding whose type carries the start-build mark,
// which the walk builds. A dependency reached through bindings that
// are not components counts as a direct one. The plan is taken from the
// registry as it stands; callers take it after Finalize. When some units
// cannot be placed, because each depends on another of them, it returns them
// as an [*UnplacedError] and the start fails, rather than skip their Start.
func (c *Container) StartPlan(tier Tier) ([]*Unit, *UnplacedError) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	in := make(map[*Unit]bool)
	var plan []*Unit
	for _, u := range c.units {
		if u.Tier() != tier {
			continue
		}
		if u.plannedLocked() || c.buildsAtStartLocked(u) {
			in[u] = true
			plan = append(plan, u)
		}
	}

	// Edges between planned units, through bindings that are not components.
	deps := make(map[*Unit][]*Unit, len(plan))
	waiting := make(map[*Unit]int, len(plan))
	dependents := make(map[*Unit][]*Unit, len(plan))
	for _, u := range plan {
		seen := map[*Unit]bool{u: true}
		var walk func(from *Unit)
		walk = func(from *Unit) {
			for _, d := range c.depUnitsLocked(from) {
				if seen[d] {
					continue
				}
				seen[d] = true
				switch {
				case in[d]:
					deps[u] = append(deps[u], d)
				case !d.component:
					walk(d)
				}
			}
		}
		walk(u)
		waiting[u] = len(deps[u])
		for _, d := range deps[u] {
			dependents[d] = append(dependents[d], u)
		}
	}

	// Kahn, the earliest registered ready unit first. Validation refuses a
	// cycle of constructor parameters, and an owner a constructor builds after
	// a holder of its resource is refused (ownerOrderErrorLocked), so no
	// registration is known to leave a unit unplaced; a unit still waiting
	// fails the start.
	var ready, order []*Unit
	for _, u := range plan {
		if waiting[u] == 0 {
			ready = append(ready, u)
		}
	}
	for len(ready) > 0 {
		slices.SortFunc(ready, func(a, b *Unit) int { return cmp.Compare(a.index, b.index) })
		u := ready[0]
		ready = ready[1:]
		order = append(order, u)
		for _, d := range dependents[u] {
			waiting[d]--
			if waiting[d] == 0 {
				ready = append(ready, d)
			}
		}
	}
	if len(order) < len(plan) {
		unplaced := slices.DeleteFunc(plan, func(u *Unit) bool { return waiting[u] == 0 })
		return nil, &UnplacedError{Units: unplaced}
	}
	return order, nil
}

// UnplacedError reports the units a start plan cannot place: each depends on
// another of them — through a constructor parameter, an edge a registration
// added (AddEdge) or the owner of a resource it holds — so no order starts
// any of them first.
type UnplacedError struct {
	// Units are the units the plan cannot place, in registration order.
	Units []*Unit
}

// Error names the units and the remedy.
func (e *UnplacedError) Error() string {
	names := make([]string, len(e.Units))
	for i, u := range e.Units {
		names[i] = u.label()
	}
	return fmt.Sprintf("di: the start plan cannot place %s: each depends on another of them, so none of them "+
		"can start first; remove one of the dependencies between them", joinAnd(names))
}
