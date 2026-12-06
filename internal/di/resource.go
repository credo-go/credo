package di

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/credo-go/credo/internal/resourceid"
)

// identityToken returns the resource identity a value carries: the token its
// ResourceIdentity method returns, otherwise the value itself when it is
// comparable — a pointer, or a struct over one. ok is false when the value
// has neither and is therefore its holder's own. A ResourceIdentity that
// panics or returns a token that is nil, not comparable or not equal to
// itself is an error. It runs user code, so callers hold no lock.
func identityToken(value any) (token any, ok bool, err error) {
	if value == nil {
		return nil, false, nil
	}
	if _, provides := value.(identifier); provides {
		id, idErr := resourceid.Of(value)
		if idErr != nil {
			return nil, false, idErr
		}
		return id, true, nil
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Chan, reflect.UnsafePointer:
		if rv.IsNil() {
			return nil, false, nil
		}
	case reflect.Struct:
		if !rv.Comparable() {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	if id, idErr := resourceid.Of(value); idErr == nil {
		return id, true, nil
	}
	// A comparable value that is not equal to itself (a NaN field) is its
	// holder's own rather than an error: it named no identity.
	return nil, false, nil
}

// entryOf returns the singleton entry of a unit. c.mu must be held.
func (c *Container) entryOf(u *Unit) *singletonEntry {
	if u.managed {
		return u.entry
	}
	return c.singletons[u.t]
}

// valueOf returns a unit's built value, or nil. c.mu must be held.
func (c *Container) valueOf(u *Unit) any {
	if e := c.entryOf(u); e != nil && e.state == entryBuilt {
		return e.value
	}
	return nil
}

// teardownValueOf returns what the drain releases for u: its built value, or
// the value its failed construction left to the App. c.mu must be held.
func (c *Container) teardownValueOf(u *Unit) any {
	e := c.entryOf(u)
	switch {
	case e == nil:
		return nil
	case e.state == entryBuilt:
		return e.value
	case e.state == entryFailed:
		return e.rejected
	}
	return nil
}

// ownershipErrorLocked is the rule of resource ownership. A resource has one
// owner: the first registration whose value claims it (claims) — a value with
// Shutdown, a credo.CloseOnShutdown() binding, a credo.Borrowed() binding. A
// later registration whose value claims the same identity is refused, and no
// option lifts the refusal. A registration that claims nothing, such as a
// second binding of a value with Close beside the one that carries
// credo.CloseOnShutdown(), is a plain holder: it declares nothing and depends
// on the owner (heldResourceOwnerLocked), which exists before it: an owner a
// constructor builds after a plain holder of its resource exists is refused
// (ownerOrderErrorLocked), and a plain holder a constructor builds is built
// from the owner (unorderedHolderErrorLocked). The check records nothing, so
// the callers run it before the checks of the value's own capabilities: a
// second claim is told how to give the resource one owner before it is told
// what its type hides. replaced is the binding an override of u replaces,
// which owns nothing u is checked against, or nil. c.mu must be held.
func (c *Container) ownershipErrorLocked(u *Unit, value any, token any, hasToken bool, replaced *Unit) error {
	if !hasToken || !u.claims(value) {
		return nil
	}
	if owner := c.owners[token]; owner != nil && owner != u && owner != replaced {
		return c.secondClaimError(u, owner, value, token)
	}
	return nil
}

// admitValueLocked records a holder's newly known value, which
// ownershipErrorLocked accepted: the first registration that claims an
// identity becomes the owner of its resource, through which alone the App
// starts it, reports its readiness and tears it down, and every other
// registration that holds the resource depends on that owner from then on
// (heldResourceOwnerLocked). c.mu must be held.
func (c *Container) admitValueLocked(u *Unit, value any, token any, hasToken bool) {
	if !hasToken {
		u.key = u
		return
	}
	if u.claims(value) && c.owners[token] == nil {
		c.owners[token] = u
	}
	u.key = token
	c.resources[token] = append(c.resources[token], u)
}

// secondClaimError refuses u, whose value claims the resource that owner
// owns. It names the owner and the remedies that apply to the call that
// registered u, each complete in itself: for a binding of the owner's own
// value, app.Alias for each interface over it (sameValueRemedy); for a
// binding beside a wrapper or a handle, one of the two, or the handle in a
// named field of the wrapper, ordered after the handle (namedFieldRemedy),
// or, for a binding that claims through an option alone, the option dropped;
// for a value a constructor builds, the method expression or one Manage call
// when it is the owner's own value and a named field when it is a wrapper;
// one Manage call for a value handed in. token is the resource's identity.
// c.mu must be held.
func (c *Container) secondClaimError(u, owner *Unit, value, token any) error {
	what, noun := owner.registrationPhrase()
	borrowed := ""
	if owner.borrowed {
		borrowed = " for its caller (credo.Borrowed())"
	}
	vt := reflect.TypeOf(value)
	ownerValue := c.valueOf(owner)
	ownerType := reflect.TypeOf(ownerValue)
	// same reports that u holds the owner's own value rather than a wrapper
	// that embeds it, or the handle a wrapper embeds.
	same := vt == ownerType
	held := func(subject string) string {
		return fmt.Sprintf("%s holds the resource that %s owns%s, and a resource has one owner", subject, what,
			borrowed)
	}
	// The named field goes into whichever of the two values wraps the other:
	// u's, unless u's value is the handle itself and the owner's wraps it.
	wrapper, inner, wrapperUnit, handleUnit := vt, ownerType, u, owner
	if !wraps(value, token) && wraps(ownerValue, token) {
		wrapper, inner, wrapperUnit, handleUnit = ownerType, vt, owner, u
	}
	// A binding that claims through an option alone is told to drop it, which
	// makes it a holder; no other holder route is named beside that one.
	opt := u.claimOption(value)
	namedField := namedFieldRemedy(wrapperUnit, handleUnit, wrapper, inner, opt == "")
	switch {
	case u.handedIn && owner.handedIn:
		return fmt.Errorf("%s; hand each resource to Manage once", held(u.label()))
	case u.handedIn && same:
		return fmt.Errorf("%s; drop the Manage call, since that %s already owns it", held(u.label()), noun)
	case u.handedIn:
		return fmt.Errorf("%s; %s, or drop the Manage call", held(u.label()), namedField)
	case u.worker != "" && same:
		remedy := fmt.Sprintf("register the worker's run function, the method expression (%s).Run, in place of "+
			"a constructor that returns that %s's value", vt, noun)
		if owner.managed {
			remedy = fmt.Sprintf("bind the %s in place of %s, and register each worker that runs it by its run "+
				"function, the method expression (%s).Run", vt, owner.label(), vt)
		}
		return fmt.Errorf("%s; %s", held(fmt.Sprintf("the value %s builds, a %s,", u.worker, vt)), remedy)
	case u.worker != "":
		return fmt.Errorf("%s; %s", held(fmt.Sprintf("the value %s builds, a %s,", u.worker, vt)), namedField)
	case u.managed:
		subject := fmt.Sprintf("the value the constructor handed to %s builds, a %s,", u.label(), vt)
		if same {
			return fmt.Errorf("%s; drop the Manage call, since that %s already owns the value", held(subject), noun)
		}
		return fmt.Errorf("%s; %s", held(subject), namedField)
	case same:
		return fmt.Errorf("%s; %s", held(u.t.String()), sameValueRemedy(u, owner, what, vt))
	}
	one := "bind one of the two"
	if owner.managed {
		one = "keep one of the two registrations"
	}
	if opt != "" {
		return fmt.Errorf("%s; drop %s from %s, so that it holds the resource without claiming it, or %s, or %s",
			held(u.t.String()), opt, u.t, one, namedField)
	}
	return fmt.Errorf("%s; %s, or %s", held(u.t.String()), one, namedField)
}

// sameValueRemedy tells binding u, whose value is the value owner owns, how
// to bind it once: an interface the owner's type implements is an Alias of
// that type; an interface beside an interface that owns the value and does
// not contain it, and the concrete type beside an interface that owns it,
// take the concrete type as the one binding, with each interface an Alias of
// it; beside a Manage call, the binding alone owns the value. what names the
// owner's registration and vt is the value's type.
func sameValueRemedy(u, owner *Unit, what string, vt reflect.Type) string {
	in := "ProvideValue"
	if !u.valueBinding {
		in = "its constructor"
	}
	switch {
	case owner.worker != "":
		return fmt.Sprintf("register %s by a run function that takes the %s, in place of its constructor, so that "+
			"the binding owns the value", owner.worker, u.t)
	case owner.managed:
		return "drop the Manage call, so that the binding owns the value"
	case u.t.Kind() == reflect.Interface && owner.t.Implements(u.t):
		return fmt.Sprintf("bind it with app.Alias[%s, %s]() in place of %s", u.t, owner.t, in)
	case u.t.Kind() == reflect.Interface:
		return fmt.Sprintf("bind the concrete type, %s, in place of %s, and each interface with app.Alias: "+
			"app.Alias[%s, %s]() and app.Alias[%s, %s]()", vt, what, owner.t, vt, u.t, vt)
	}
	return fmt.Sprintf("bind %s with app.Alias[%s, %s]() in place of %s", owner.t, owner.t, u.t, what)
}

// namedFieldRemedy tells wrapper, the type of the value that wraps the other
// of a second claim, to hold the handle inner in a named field, and how it
// is then ordered after the handle: by the parameter of a constructor that
// takes the handle, as a resource of its own, or, when holder is true, by the
// identity of the handle, which it forwards as a plain holder of the
// handle's resource. w is the wrapper's registration and h the handle's. A
// handle that is not a binding is bound first, so that a constructor can
// take it. The holder route is named only for a wrapper bound with
// ProvideValue beside a handle handed in: a value handed to Manage is a
// component, so it releases state of its own, a value a constructor builds
// is ordered by that constructor, and a holder handed in before an owner a
// constructor builds is refused (ownerOrderErrorLocked).
func namedFieldRemedy(w, h *Unit, wrapper, inner reflect.Type, holder bool) string {
	take := "the " + inner.String()
	if h.managed {
		what, _ := h.registrationPhrase()
		take = fmt.Sprintf("the %s, bound in place of %s", inner, what)
	}
	field := fmt.Sprintf("hold the %s in a named field of %s, and order the %s after the %s", inner, wrapper,
		wrapper, inner)
	own := fmt.Sprintf("make it a resource of its own, built by a constructor that takes %s", take)
	if !w.valueBinding && !w.handedIn {
		own = fmt.Sprintf("make it a resource of its own, built by its constructor, which takes %s", take)
	}
	if holder && w.valueBinding && (h.valueBinding || h.handedIn) {
		return fmt.Sprintf("%s: %s, or, when it releases no state of its own, a holder that forwards the "+
			"identity of the %s with a ResourceIdentity method", field, own, inner)
	}
	return fmt.Sprintf("%s: %s", field, own)
}

// wraps reports whether value holds the resource token names rather than
// being it: a wrapper whose identity is a handle it embeds.
func wraps(value, token any) bool {
	id, ok := token.(resourceid.Identity)
	return !ok || !id.IsSelf(value)
}

// registrationPhrase names the registration u is in the application's
// terms, and the noun a remedy refers to it by.
func (u *Unit) registrationPhrase() (what, noun string) {
	switch {
	case u.valueBinding:
		return "the ProvideValue binding of " + u.t.String(), "binding"
	case !u.managed:
		return "the Provide binding of " + u.t.String(), "binding"
	case u.handedIn:
		return "the value handed to Manage as " + u.name, "Manage call"
	case u.worker != "":
		return "the value the constructor of " + u.worker + " builds", "worker"
	}
	return "the value the constructor handed to Manage as " + u.name + " builds", "Manage call"
}

// nameConflictLocked refuses a credo.ComponentName name — or a managed
// component's name — another registration already carries. A name is its
// component's alone: a resource's is its owner's, and a second registration
// that claims the resource is refused, so the check needs no value and runs
// at the call. replaced is the binding an
// override of u replaces, whose name u may take, or nil. c.mu must be held.
func (c *Container) nameConflictLocked(u, replaced *Unit) error {
	if !u.nameGiven && !u.managed {
		return nil
	}
	for _, o := range c.names[u.name] {
		if o != u && o != replaced {
			return fmt.Errorf("a component named %q is already registered, as %s; give each component its own "+
				"name with credo.ComponentName", u.name, o.label())
		}
	}
	return nil
}

// forgetNameLocked removes a unit an override or Finalize removed from the
// name index. c.mu must be held.
func (c *Container) forgetNameLocked(u *Unit) {
	if u == nil {
		return
	}
	names := slices.DeleteFunc(slices.Clone(c.names[u.name]), func(x *Unit) bool { return x == u })
	if len(names) == 0 {
		delete(c.names, u.name)
		return
	}
	c.names[u.name] = names
}

// forgetHolderLocked removes a holder whose binding an override replaced:
// the replaced value never becomes the App's. When it owned its resource,
// the resource has no owner until another registration claims it, and a
// value a constructor builds that claims it while a plain holder of it
// remains is refused (ownerOrderErrorLocked). c.mu must be held.
func (c *Container) forgetHolderLocked(u *Unit) {
	if u == nil || u.key == nil {
		return
	}
	if _, own := u.key.(*Unit); own {
		return
	}
	if c.owners[u.key] == u {
		delete(c.owners, u.key)
	}
	holders := slices.DeleteFunc(slices.Clone(c.resources[u.key]), func(h *Unit) bool { return h == u })
	if len(holders) == 0 {
		delete(c.resources, u.key)
		return
	}
	c.resources[u.key] = holders
}

// admitBuiltLocked checks a value a constructor has just built and records
// it: it must not claim a resource another registration owns, an owner must
// not come after a registration that holds its resource, a holder of a
// resource another registration owns must be built from that owner, its type
// must not hide the Start or Ready of a component, and a component found only
// on its value is internal, so it must not depend on an ingress component.
// c.mu must be held.
func (c *Container) admitBuiltLocked(u *Unit, value any, token any, hasToken bool) error {
	if err := c.ownershipErrorLocked(u, value, token, hasToken, nil); err != nil {
		return err
	}
	if err := c.ownerOrderErrorLocked(u, value, token, hasToken); err != nil {
		return err
	}
	if err := c.unorderedHolderErrorLocked(u, value, token, hasToken); err != nil {
		return err
	}
	if err := hiddenCapabilityError(u, value); err != nil {
		return err
	}
	if u.foundOnValue(value) {
		if path := c.ingressPathLocked(u); path != nil {
			dep := path[len(path)-1].t
			if u.worker != "" {
				return workerValueIngressError(u, dep, reflect.TypeOf(value), path)
			}
			return fmt.Errorf("%s is an internal component — its Shutdown is found only on its built value — "+
				"and depends on the ingress component %s: %s; provide the concrete type with credo.Ingress() "+
				"and Alias the interface, or split %s so that what internal components use is an internal part",
				u.t, dep, formatPath(path), dep)
		}
	}
	c.admitValueLocked(u, value, token, hasToken)
	return nil
}

// ownerOrderErrorLocked enforces, for a value a constructor has just built,
// that the owner of a resource exists before the values that hold it: the
// start plan is made before anything is built, so it orders the consumers of
// a holder after an owner that exists and cannot order them after one that
// does not exist yet. A value that claims a resource a plain holder already
// holds while no registration owns it is refused, since the holder came
// first. A value handed in is admitted before anything is built, so this
// holds for it in either registration order. c.mu must be held.
func (c *Container) ownerOrderErrorLocked(u *Unit, value, token any, hasToken bool) error {
	if !hasToken || c.owners[token] != nil || !u.claims(value) {
		return nil
	}
	// While no registration owns the resource, every registration that holds
	// it claims nothing: each is a plain holder.
	if holders := c.resources[token]; len(holders) > 0 {
		return lateOwnerError(u, holders[0], value, token, c.valueOf(holders[0]))
	}
	return nil
}

// lateOwnerError refuses u, a value a constructor has just built that
// claims a resource holder, a plain holder, already holds while no
// registration owns it: the owner of a resource exists before the values
// that hold it. It names the holder and the remedies: give the owner as a
// value, or derive the holder from the owner's binding. holderValue is the
// holder's value and token the resource's identity.
func lateOwnerError(u, holder *Unit, value, token, holderValue any) error {
	vt := reflect.TypeOf(value)
	what, _ := holder.registrationPhrase()
	held := func(subject string) string {
		return fmt.Sprintf("%s claims the resource that %s already holds, and the owner of a resource exists "+
			"before any value that holds it", subject, what)
	}
	built := !holder.valueBinding
	switch {
	case u.worker != "":
		return fmt.Errorf("%s; bind the %s in place of the worker's constructor — with ProvideValue, or with "+
			"Provide and %s — and register the worker by its run function, the method expression (%s).Run, so "+
			"that the owner exists first", held(fmt.Sprintf("the value %s builds, a %s,", u.worker, vt)), vt,
			deriveHolderRemedy(holder, holderValue, token, vt, built), vt)
	case u.managed:
		return fmt.Errorf("%s; hand the %s to Manage as a value, or bind it in place of the Manage call — with "+
			"ProvideValue, or with Provide and %s — so that the owner exists first",
			held(fmt.Sprintf("the value the constructor handed to %s builds, a %s,", u.label(), vt)), vt,
			deriveHolderRemedy(holder, holderValue, token, vt, built))
	}
	return fmt.Errorf("%s; bind the %s with ProvideValue, or %s, so that the owner exists first",
		held("the Provide binding of "+u.t.String()), u.t, deriveHolderRemedy(holder, holderValue, token, u.t,
			built))
}

// deriveHolderRemedy tells u, a plain holder, how to come from its owner's
// binding, so that the owner exists before it: an interface over the
// resource itself is an Alias of the owner's type, and anything else, a
// wrapper, is built by a constructor that takes the owner's binding. A
// worker constructor's value, the one value a constructor that is not a
// binding builds without claiming it, is told to have that constructor take
// the owner's binding. ownerT is the type the owner is bound as. built is
// true for a value a constructor builds, false for one bound with
// ProvideValue.
func deriveHolderRemedy(u *Unit, value, token any, ownerT reflect.Type, built bool) string {
	if u.worker != "" {
		return fmt.Sprintf("have the constructor of %s take the %s", u.worker, ownerT)
	}
	in := "ProvideValue"
	if built {
		in = "its constructor"
	}
	if u.t.Kind() == reflect.Interface && !wraps(value, token) {
		return fmt.Sprintf("bind %s with app.Alias[%s, %s]() in place of %s", u.t, u.t, ownerT, in)
	}
	if built {
		return fmt.Sprintf("have the constructor of %s take the %s", u.t, ownerT)
	}
	return fmt.Sprintf("build %s with a constructor that takes the %s in place of ProvideValue", u.t, ownerT)
}

// unorderedHolderErrorLocked enforces, for a value a constructor has just
// built, that a plain holder of a resource another registration owns is
// built from that owner: its constructor reaches the owner through its
// parameters. The start plan is made before anything is built, so the edge
// from a holder to its owner is in the plan only when the holder is handed
// in, its value known at its call, or when its constructor's parameters lead
// to the owner; any other holder is known only once built, and its consumers
// would start unordered. With ownerOrderErrorLocked, which refuses an owner
// built after a holder, a holder a constructor builds without reaching its
// owner is refused whichever of the two is built first. c.mu must be held.
func (c *Container) unorderedHolderErrorLocked(u *Unit, value, token any, hasToken bool) error {
	if !hasToken || u.claims(value) {
		return nil
	}
	owner := c.owners[token]
	if owner == nil || owner == u || c.reachesLocked(u, owner) {
		return nil
	}
	return unorderedHolderError(u, owner, value, token, c.valueOf(owner))
}

// reachesLocked reports whether u depends on target, directly or through
// other units: the units its constructor's parameters resolve to, its edges,
// and the owner of a resource a unit on the way holds (depUnitsLocked). A
// value a constructor has just built is not admitted yet, so the owner of the
// resource u itself holds is not among them. c.mu must be held.
func (c *Container) reachesLocked(u, target *Unit) bool {
	seen := map[*Unit]bool{u: true}
	next := []*Unit{u}
	for len(next) > 0 {
		n := next[len(next)-1]
		next = next[:len(next)-1]
		for _, d := range c.depUnitsLocked(n) {
			if d == target {
				return true
			}
			if !seen[d] {
				seen[d] = true
				next = append(next, d)
			}
		}
	}
	return false
}

// unorderedHolderError refuses u, a plain holder a constructor has just
// built of the resource owner owns, whose constructor does not reach the
// owner. It names the owner and the remedies: the holder's constructor takes
// the owner's binding — an interface over the resource itself is an Alias of
// the owner's type instead — and an owner that is not a binding is bound
// first, or, beside a value handed to Manage, the holder is handed in.
// ownerValue is the owner's value and token the resource's identity.
func unorderedHolderError(u, owner *Unit, value, token, ownerValue any) error {
	what, _ := owner.registrationPhrase()
	subject, ctor := "the Provide binding of "+u.t.String(), "the constructor of "+u.t.String()
	if u.worker != "" {
		subject = fmt.Sprintf("the value %s builds, a %s,", u.worker, reflect.TypeOf(value))
		ctor = "the constructor of " + u.worker
	}
	rule := fmt.Sprintf("%s holds the resource that %s owns, and its constructor reaches the owner through none "+
		"of its parameters, so the start, planned before anything is built, cannot order its consumers after the "+
		"owner", subject, what)
	if !owner.managed {
		if u.worker == "" && u.t.Kind() == reflect.Interface && !wraps(value, token) && owner.t.Implements(u.t) {
			return fmt.Errorf("%s; bind %s with app.Alias[%s, %s]() in place of its constructor, or have %s take "+
				"the %s", rule, u.t, u.t, owner.t, ctor, owner.t)
		}
		return fmt.Errorf("%s; have %s take the %s", rule, ctor, owner.t)
	}
	ot := reflect.TypeOf(ownerValue)
	bind := fmt.Sprintf("bind the %s in place of the Manage call", ot)
	if owner.worker != "" {
		bind = fmt.Sprintf("bind the %s, register %s by a run function that takes it in place of its constructor",
			ot, owner.worker)
	}
	remedy := fmt.Sprintf("%s, and have %s take it", bind, ctor)
	if owner.handedIn && u.worker == "" {
		remedy += fmt.Sprintf(", or bind %s with ProvideValue", u.t)
	}
	return fmt.Errorf("%s; %s", rule, remedy)
}

// workerValueIngressError reports the value a worker's constructor builds,
// internal and with a teardown of its own, that depends on the ingress
// component dep along path; built is the value's type, or nil before it
// exists. When dep is the binding the constructor returns there is no part
// to split: the value is the binding's, which the worker runs through its
// run function.
func workerValueIngressError(u *Unit, dep, built reflect.Type, path []pathStep) error {
	if dep == u.t || dep == built {
		return fmt.Errorf("the constructor of %s returns the ingress component %s, the value of a binding that "+
			"owns it: %s; register the worker's run function, the method expression (%s).Run, in place of the "+
			"constructor", u.worker, dep, formatPath(path), dep)
	}
	return fmt.Errorf("the value the constructor of %s builds is internal and has a teardown of its own, but "+
		"depends on the ingress component %s: %s; split the worker, so that the part with the teardown does "+
		"not use %s", u.worker, dep, formatPath(path), dep)
}

// boundResultErrorLocked reports u, the value a constructor that is not a
// binding builds — a worker's, or one handed to Manage — when the
// constructor's result type is the type of a binding or of an alias. The
// constructor never becomes a binding, so it would build a second value of
// that type beside the one the code that resolves the binding uses.
//
// A worker's remedy is the run function over the binding, which runs the
// binding's value. A Manage call's remedy keeps one of the two
// registrations, and which one depends on the application: the start walk
// builds a bound component only when its type shows Start or Ready, so the
// binding is the one to keep when other code resolves the type, and the
// Manage call when nothing does. Either way a deliberate second value takes
// a type of its own. It returns nil for every other unit, and when nothing
// binds the type. c.mu must be held.
func (c *Container) boundResultErrorLocked(u *Unit) error {
	if !u.managed || u.handedIn || (u.worker == "" && u.call != "") {
		return nil
	}
	_, bound, ok := c.findRegistrationLocked(u.t)
	if !ok {
		return nil
	}
	binding := c.unitOf[bound]
	if binding == nil {
		return nil
	}
	what, _ := binding.registrationPhrase()
	noun := "binding"
	if bound != u.t {
		what = fmt.Sprintf("app.Alias[%s, %s](), an alias of %s", u.t, bound, what)
		noun = "alias"
	}
	if u.worker == "" {
		return fmt.Errorf("the constructor handed to %s returns %s, the type of %s, and a constructor handed to "+
			"Manage never becomes a binding, so the App would build a second %s beside the binding's; keep one of "+
			"the two: drop the Manage call when other code resolves %s, or drop the %s when nothing does; for a "+
			"second value, have the constructor return a type of its own", u.label(), u.t, what, u.t, u.t, noun)
	}
	run := fmt.Sprintf("the worker's run function, the method expression (%s).Run,", u.t)
	if !u.t.Implements(runnerType) {
		run = fmt.Sprintf("a run function that takes the %s and calls it, func(ctx context.Context, w %s) error "+
			"{ return w(ctx) },", u.t, u.t)
	}
	return fmt.Errorf("the constructor of %s returns %s, the type of %s, and a worker's constructor never "+
		"becomes a binding, so the App would build the worker a second %s beside the binding's; register %s in "+
		"place of the constructor, or, for a second value, have the constructor return a type of its own",
		u.worker, u.t, what, u.t, run)
}
