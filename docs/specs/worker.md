# Worker Spec

**Status:** Implemented (beta) **Package:** root (`workers.go`, `worker.go`; engine in `internal/worker/`) **ADR:** [ADR-023](../adr/023-worker-system.md) **Guide:** [Worker guide](../guides/worker.md) **Sources:** robfig/cron v3 (MIT, cron expression parser only)

> **Normative:** the sections [Public API](#public-api), [Workers in the Root Package](#workers-in-the-root-package), [Registration Forms](#registration-forms), [Registration](#registration), [Components](#components), [Execution](#execution), [Logging Contract](#logging-contract), [Snapshot](#snapshot), [Health Integration](#health-integration) and [Schedules](#schedules). The others illustrate the contract or describe current behaviour, which is not guaranteed.

This file is the contract of Credo's worker system: what registration accepts, how each worker attaches to the App as a lifecycle component, how a run is admitted and classified, what the registry reports, and which log lines it writes. The rationale and the rejected alternatives live in [ADR-023](../adr/023-worker-system.md); the component model lives in [ADR-024](../adr/024-lifecycle-components.md) and the [lifecycle spec](lifecycle.md).

## Overview

The App's worker registry, `app.Workers()`, runs background tasks — queue consumers, watchers, periodic cleanups, reports — inside a Credo application. Continuous and scheduled work share one interface; the kind is chosen by the registration method.

- **One interface** — `Worker` has a single method, `Run(ctx) error`. The name is given at registration and is the worker's identity.
- **One registry** — `app.Workers()` returns the App's `*credo.Workers`, a registry and reporting object with no lifecycle of its own; `Snapshot` and `Lookup` cover every worker of the App.
- **Two registration methods, three forms** — `Continuous` and `Scheduled` take a worker value, a run function whose other parameters the container supplies, or a constructor of a worker ([Registration Forms](#registration-forms)); none of them becomes a binding.
- **One loop component per worker** — each registration adds a component named `worker:<name>` to the App, and a constructor registration adds the value it builds, `worker-value:<name>`, beside it. The loop component's `Start` launches the loop, its `Shutdown` cancels the worker's context and waits for `Run`, and its `Ready`, present only when the registration sets a readiness condition, reports those conditions.
- **A tier per registration** — a scheduled worker defaults to the ingress tier and stops with the HTTP drain; a continuous worker defaults to the internal tier and stops after it, in reverse dependency order.
- **Per-kind configuration in code** — `ContinuousConfig` and `ScheduledConfig`, zero meaning the default; the registry reads no configuration section.
- **Fail-fast registration** — names, configurations and cron expressions are validated when the registration method is called, and misuse panics; nothing is parsed at run time.
- **Run outcomes are classified in one place** — panics, timeouts, graceful stops, errors, successes and early continuous exits follow one ordered table, and the loop exit is decided only after the outcome is recorded.
- **Continuous workers are permanent** — `Run` must stay active until shutdown; an early nil return is a failure and follows the restart policy.
- **Scheduled workers never overlap** — one goroutine per worker runs activations serially; activations that pass during a run are skipped and logged.
- **Cooperative timeouts** — `ScheduledConfig.RunTimeout` cancels a scheduled run's context; a timed-out run is a failure whatever `Run` returns.
- **Observable** — exactly one start and one stop line per started worker, run lines correlated by `run_id`, one terminal line, `Snapshot()` and `Lookup()` with snake_case JSON, opt-in readiness.

## Goals

1. One abstraction for continuous and scheduled background work; cron is a scheduling strategy, not a separate system.
2. The kind's contract is visible at the call that registers the worker, and a setting of the other kind cannot be written.
3. Constructor-injected workers work with the framework's bootstrap order (register → resolve, which finalizes → start) and are ordered against the components they use, in both directions.
4. Registration is verifiable: a test can read the effective policy of every registered worker without running it.
5. The lifecycle is legible from default-level logs and from readiness; no worker can end without reaching a reported state.
6. Every timing path is deterministically testable with `testing/synctest`, without a clock seam.

## Non-Goals

- Job queues, task distribution, persistent job state (use a dedicated system).
- Cluster-aware scheduling: the scheduler is per process, and every replica runs every schedule ([Scheduled workers](#scheduled-workers)).
- On-demand triggering of a scheduled worker, or a synchronous first run as a startup gate (`UnreadyUntilFirstSuccess` covers the rotation side).
- Overlap policies other than skip; preemptive timeouts that abandon a goroutine; per-worker cancellation.
- Restart strategies other than permanent for continuous workers.
- A worker kind that runs once at start, a policy by which a terminal worker failure stops the App, a lock hook for scheduled runs and a per-run logger — deferred (ADR-023).
- Automatic readiness binding: participation is opt-in per condition.
- A worker test package: a worker is tested by calling `w.Run(t.Context())`.
- Metrics and tracing hooks (the observability release, [ADR-014](../adr/014-observability.md); they will reuse the `run_id` and `duration` log attributes).

## Three-Layer Model

```
Continuous / Scheduled                   component Start                   Snapshot / Lookup
          │                                     │                                  │
          ▼                                     ▼                                  ▼
  ┌──────────────────┐   build + launch        ┌──────────────────┐  snapshot  ┌───────────────────────────┐
  │ definition       │ ──────────────────────► │ runner           │ ─────────► │ WorkerInfo                │
  │ (internal,       │                         │ (internal,       │            │ Name, Kind, Schedule      │
  │  immutable)      │                         │  mutable, mu)    │            │ Continuous | Scheduled    │
  └──────────────────┘                         └──────────────────┘            │            ← definition   │
  • name, kind                                 • Worker value                  │ Status, Restarts,         │
  • compiled schedule                          • status, restarts,             │ ConsecutiveFailures,      │
  • resolved ContinuousConfig                  •   consecutiveFailures,        │ LastStartedAt,            │
  •   or ScheduledConfig                       •   lastStartedAt,              │ LastSucceededAt,          │
                                               •   lastSucceededAt,            │ LastError    ← runner     │
                                               •   lastError                   └───────────────────────────┘
```

Configuration and live state never share a mutable struct. The definition holds the resolved configuration of its kind, and one `WorkerInfo` builder produces every snapshot — before the worker's component has started and from a running runner alike — so a field added to `WorkerInfo` cannot be missing from one of them.

## Public API

Signatures only; the godoc in `workers.go` and `worker.go` is authoritative for wording.

```go
// Registry
func (app *App) Workers() *Workers
func (s *Workers) Continuous(name string, w any, cfg ...ContinuousConfig)
func (s *Workers) Scheduled(name, expr string, w any, cfg ...ScheduledConfig)
func (s *Workers) Snapshot() []WorkerInfo
func (s *Workers) Lookup(name string) (WorkerInfo, bool)
func (s *Workers) UseRunTracer(t WorkerRunTracer)

// Worker
type Worker interface{ Run(ctx context.Context) error }

// Configuration
type ContinuousConfig struct{ ... }
type ScheduledConfig struct{ ... }
type RestartPolicy struct{ ... }

const DefaultMinRestartDelay = 3 * time.Second
const DefaultMaxRestartDelay = time.Minute
var ErrWorkerRunTimeout error // text "worker: run timed out"

// Run context
type WorkerRun struct {
	Worker      string    // the registration name
	ID          string    // the run's identifier, equal to the run_id of the framework's lines
	ScheduledAt time.Time // the intended activation; zero for continuous runs and the RunOnStart run
}
func CurrentWorkerRun(ctx context.Context) (WorkerRun, bool)
type WorkerRunTracer func(ctx context.Context, run WorkerRun) (context.Context, func(err error))

// Snapshot types
type WorkerKind string   // WorkerKindContinuous, WorkerKindScheduled
type WorkerStatus string // WorkerStatusPending, WorkerStatusRunning, WorkerStatusBackoff, WorkerStatusWaiting, WorkerStatusStopped, WorkerStatusFailed
type WorkerInfo struct{ ... }

// Schedules
func ParseSchedule(expr string) (*Schedule, error)
func (s *Schedule) Next(now time.Time) time.Time
func (s *Schedule) String() string
```

`w` is a worker, a run function or a constructor of a worker ([Registration Forms](#registration-forms)). The registration methods return nothing and panic on misuse ([Validation](#validation)).

## Workers in the Root Package

The workers are a subsystem of the App in the root package, under the placement rule of [ADR-002](../adr/002-code-acquisition-strategy.md#what-lives-in-the-root-package) ([ADR-023](../adr/023-worker-system.md#workers-are-a-subsystem-of-the-app-in-the-root-package)).

`app.Workers()` returns the App's one registry, created on first use and the same value on every call; the [Public API](#public-api) lists its signatures.

- It registers nothing: an App that calls it and registers no worker has no start work, so it serves through `ServeHTTP` without `App.Start`.
- It is not bound in the container. A module that registers workers takes the `*credo.App` it already receives.
- Its methods are `Continuous`, `Scheduled`, `Snapshot` and `Lookup`. `Snapshot` and `Lookup` cover every worker of the App, and a duplicate name panics at the second registration whoever made the first, through whichever call of `app.Workers()`.

The public types are defined in the root package, not aliased from an internal one, so `go doc` shows them where users look. The root namespace forces these renames:

| `worker` package | Root package |
| --- | --- |
| `Worker` | `Worker` |
| `Func` | none: a `func(context.Context) error` registers as it is ([Registration Forms](#registration-forms)) |
| `Info`, `Kind`, `Status` and their constants | `WorkerInfo`, `WorkerKind`, `WorkerStatus` (`WorkerKindContinuous`, `WorkerStatusPending`, …) |
| `Restart` | `RestartPolicy` |
| `RunInfo`, `CurrentRun(ctx)` | `WorkerRun`, `CurrentWorkerRun(ctx)` |
| `ErrRunTimeout` | `ErrWorkerRunTimeout` |
| `Supervisor` | `Workers` |
| `ContinuousConfig`, `ScheduledConfig`, `Schedule`, `ParseSchedule`, `DefaultMinRestartDelay`, `DefaultMaxRestartDelay` | names kept |

- **The engine lives in `internal/worker`**, which does not import the root package: the runner, the restart backoff, the schedule loop and the cron parser. The root converts at the boundary.
- **The registry calls `internal/di` directly.** The worker's `Finalize` remedy, its `Tier` field, travels as a parameter, so no seam stands between the registry and the container. A registration the container refuses panics with the container's reason under the worker's own call, `credo: Workers.Continuous("outbox-relay"): …` ([Registration after the freeze](#registration-after-the-freeze)).
- **The records take the App's key for an application part:** `component=worker:<name>`, the worker's component name, so a worker's records and the lifecycle's records about it share one key and value, beside `module=worker`, `kind`, `status` and `reason` ([Logging Contract](#logging-contract)).
- **Unchanged:** component names (`worker:<name>`), tiers and their defaults, readiness conditions, the snapshot's JSON, and the restart and schedule semantics.
- **No aliases:** no other package declares the registry or its types.

## Registration Forms

### The three forms

`Continuous(name, w, cfg...)` and `Scheduled(name, expr, w, cfg...)` take `w any`, and the registration decides its form when it is called:

| Form | Shape | What the registration adds |
| --- | --- | --- |
| worker | a value whose type implements `Worker`, or a `func(context.Context) error`, named function types of that signature included | the loop `worker:<name>`, with no edges |
| run function | a function that takes exactly one `context.Context`, in any position, and returns only an `error`; `func(context.Context) error` is its case without other parameters | the loop `worker:<name>`, whose edges are the other parameters |
| constructor | any other function, `func(deps...) W` or `func(deps...) (W, error)`, whose `W` is a worker in either form | the built value `worker-value:<name>` and the loop `worker:<name>`, with an edge from the loop to the value |

Anything else panics at registration, naming the forms accepted, and so do a function that takes two contexts and one that takes a context and returns anything but a lone `error`, naming the run function's shape. The forms cannot be mistaken for one another: a function that takes a `context.Context` is a run function, which returns a lone `error`, while a constructor takes no context and returns `W` or `(W, error)`. A nil `w`, a typed-nil function or pointer included, panics before its form is decided. The function of a run function is called through `reflect` on each run, and a constructor once, a cold path, as for every constructor.

```go
app.Workers().Continuous("heartbeat", heartbeat)                  // func(context.Context) error
app.Workers().Scheduled("session-cleanup", "0 */6 * * *",
	func(ctx context.Context, db *sqldb.DB) error { return purge(ctx, db) }) // run function
app.Workers().Continuous("order-consumer", NewOrderConsumer)       // constructor
app.Workers().Continuous("outbox-relay", (*OutboxRelay).Run)        // method expression of a binding
```

A worker value has no edges the dependency graph can see — a closure's captures and a struct's fields are invisible — and takes its place in its tier by registration order. A worker that uses infrastructure is registered as a run function or a constructor, so the graph orders it in both directions.

### Run functions

A run function adds one unit, the loop `worker:<name>`, whose edges are the function's parameters:

- the start walk resolves them once, after their components have started, and every run calls the function with that run's context and those values;
- the drain stops the worker before them;
- a missing parameter fails `Finalize` with its path;
- a parameter bound in the ingress tier fails `Finalize` under an internal loop, with the message and the two remedies of every internal component that depends on an ingress one.

It builds no value, so it adds no `worker-value:<name>` unit, no holder and nothing to defer. A method expression is a run function whose first parameter is the receiver: `(*OutboxRelay).Run` is a `func(*OutboxRelay, context.Context) error`. A scheduled job over a database needs no type of its own: `func(ctx context.Context, db *sqldb.DB) error`.

### Constructors

A constructor never becomes a binding. It is handed to the component registry as `Manage` hands one over:

- its parameters are resolved from the container and give the worker its edges;
- the start walk builds it after those dependencies have started, and the drain stops the worker before them;
- a missing parameter fails `Finalize` with its path;
- a result type that is the type of a binding or of an alias fails `Finalize` ([A worker that other code uses](#a-worker-that-other-code-uses));
- a constructor error, a panic or a nil worker fails the start.

Each constructor registration adds two units that are not bindings — the built value and the loop — with an edge from the loop to the value. The loop's component is `worker:<name>` and the value's is `worker-value:<name>`. Worker names admit any printable character, so a suffix could collide with another worker's name; a distinct prefix cannot.

Each registration calls its constructor separately, so two registrations of one constructor get two values, `worker-value:a` and `worker-value:b`, and do not collide, as long as its result type is not bound. A constructor that returns a value it did not create shares it with whatever else holds it, and a value a constructor builds owns what it holds, so a second registration that returns the same value is refused at the start ([The built value](#the-built-value)); two loops share one value through a binding and two run functions. A worker value handed in stays the caller's: the App runs it and never calls a `Shutdown` it has. A value with `Shutdown` that also has `Start` or `Ready` is refused at registration, since the App would call neither, and the panic names the two registrations that start it, ask it and tear it down: bind it and register its run function, or register a constructor that returns it (`credo: Workers.Continuous("relay"): *app.Relay has Start and Ready, which the App calls only on a component it owns, and a worker value handed in stays the caller's; bind it and register its run function (*app.Relay).Run, or register a constructor that returns it`). A value with `Start` and no `Shutdown` is no component anywhere in the App and is accepted. A constructor that returns a method value such as `relay.Run` hands over the function alone, which has no teardown; a worker with a teardown of its own is returned as itself, and its `Shutdown` is for state that outlives a single `Run`, since a restart calls `Run` again on the same value.

### The built value

The built value is a holder like any constructor result, under the rules a `Provide` result follows:

- `Start` and `Ready` are planned from the constructor's result type: a type that shows `Shutdown` is started before its loop if it also shows `Start`, and asked for readiness if it shows `Ready`. A `Start` or `Ready` only the built value has fails the start, naming the constructor and the remedy of returning the concrete type.
- Its teardown follows the built value, including a `Shutdown` the result type hides — a constructor declared to return `credo.Worker` that builds a `*Relay` with `Shutdown`.
- It is shut down after its loop has stopped, through the component registry, never by a direct call from the worker, so the identity and owner rules apply.

**It owns what it claims.** The built value is not a binding; a value without `Shutdown` claims nothing and is a plain holder of what it holds, and a value with `Shutdown` owns the resource it holds — its start, its readiness entry and its teardown, named `worker-value:<name>` — unless another registration already owns that resource; then the start fails once the value is built, naming the worker's call, the built type, the owner and the remedy ([container spec](container.md#one-owner-per-resource)):

- A constructor that returns a binding's own value under another result type — `func(r *OutboxRelay) credo.Worker { return r }` over `app.Provide(NewOutboxRelay)` — is replaced by the run function, the method expression `(*OutboxRelay).Run`; declared to return `*OutboxRelay`, it fails `Finalize` first ([A worker that other code uses](#a-worker-that-other-code-uses)). Two worker constructors that return one value they did not create are refused at the second, with the remedy of binding the value and registering each worker by its run function.
- A worker that embeds a bound handle — `type Relay struct{ *sqldb.DB }` — holds the handle's resource, and is refused with the remedy of a named field. A worker that uses a bound database holds it in a named field, `type Relay struct{ db *sqldb.DB }`: the worker is a resource of its own, with its own `Start`, `Ready` and `Shutdown` when it has them, and the database stays its owner's, started before the worker and torn down after it.

```text
the value Workers.Continuous("relay") builds, a *app.Relay, holds the resource that the ProvideValue binding of *sqldb.DB owns, and a resource has one owner; hold the *sqldb.DB in a named field of *app.Relay, and order the *app.Relay after the *sqldb.DB: make it a resource of its own, built by its constructor, which takes the *sqldb.DB
```

**Tiers.** The built value is internal, as a constructor result bound without `credo.Ingress()` is, and the loop keeps its worker's tier: a value that took a scheduled worker's tier would be torn down beside the HTTP drain, under handlers that may still use what it holds. The loop's tier decides when the worker stops taking work, and the value is torn down in the internal tier, after the HTTP drain.

- A built value with its own teardown that depends on an ingress component fails `Finalize`, or fails its build when the teardown is found only on the value, with the path and the remedy of splitting the worker.
- When that ingress component is the binding whose value the constructor returns, there is no part to split, and the remedy is the worker's run function, `(*OutboxRelay).Run`, in place of the constructor. A constructor declared to return the binding's type — `func(r *OutboxRelay) *OutboxRelay` over `app.Provide(NewOutboxRelay, credo.Ingress())` — fails `Finalize` for its bound result type, whatever the binding's tier, and is not reported for its tier as well ([A worker that other code uses](#a-worker-that-other-code-uses)).

**`Manage` with a constructor follows the same rule.** The value it builds owns what it holds, and fails the start when another registration owns that resource: drop the `Manage` call when the constructor returns the binding's own value, or hold the handle in a named field when it returns a wrapper — over a handle bound with `ProvideValue`, with or without `credo.Borrowed()`, alike. A `Manage` call's options apply to the value it builds and owns — `credo.ComponentName` to its name, `credo.Ingress()` to its tier, `credo.OptionalReadiness()` to its readiness entry. The [lifecycle spec](lifecycle.md#appmanagev-opts) states the rule for every component.

### A worker that other code uses

The value a constructor builds is not a binding, so nothing resolves it. A worker that handlers also use — an outbox relay whose `Enqueue` they call — is bound with `Provide` and registered through the method expression of its `Run`, a run function whose first parameter is the receiver:

```go
app.Provide(NewOutboxRelay)
app.Workers().Continuous("outbox-relay", (*OutboxRelay).Run)
```

Handlers and the loop share one singleton, which starts once, before the loop, and is torn down once, after it (one resource, one teardown), and `testutil.WithOverride` replaces it for both. The registration builds no value, so the binding is the singleton's owner: `/ready` shows its one entry, with its options, and the teardown carries its name, whichever of the two calls comes first. The compiler checks that `Run` exists; its shape is checked at registration. The binding takes no `credo.Ingress()`, so its teardown runs after the HTTP drain; the loop's tier comes from the worker's configuration.

**A constructor whose result type is bound fails `Finalize`.** `NewOutboxRelay` registered as the worker's constructor beside `app.Provide(NewOutboxRelay)` would build a second relay, one the handlers never see. `Finalize` reports a worker constructor whose result type is the type of a binding or of an alias, whichever of the two calls comes first, in the place of the worker's registration among the other graph errors, naming the worker, the binding and the remedy (`validate`, `internal/di/lifecycle.go`):

```text
di: the constructor of Workers.Continuous("outbox-relay") returns *app.OutboxRelay, the type of the Provide binding of *app.OutboxRelay, and a worker's constructor never becomes a binding, so the App would build the worker a second *app.OutboxRelay beside the binding's; register the worker's run function, the method expression (*app.OutboxRelay).Run, in place of the constructor, or, for a second value, have the constructor return a type of its own
```

- The binding is named as the lifecycle names it, `the Provide binding of *app.OutboxRelay` or `the ProvideValue binding of *app.OutboxRelay`; an alias as `app.Alias[app.Relay, *app.OutboxRelay](), an alias of the Provide binding of *app.OutboxRelay`, with the method expression over the interface, `(app.Relay).Run`.
- A bound function type with no `Run` of its own is told to register a run function that calls it, `func(ctx context.Context, w T) error { return w(ctx) }`.
- A constructor that returns the binding's own value, `func(r *OutboxRelay) *OutboxRelay { return r }`, is reported the same way. One declared to return another type, such as `credo.Worker`, fails the start, naming the method expression as the remedy, as one handed to `Manage` fails naming the `Manage` call ([The built value](#the-built-value)).
- A deliberate second value of a bound type comes from a constructor that returns a type of its own. Two registrations of one constructor whose type is not bound pass.

### Messages

Each message names what failed — the call, the binding or the component — and the remedy, in the application's terms: its calls, types and options.

- **A `w` of none of the forms** names the forms accepted: a worker, which is a `Worker` or a `func(context.Context) error`; a run function, which takes one `context.Context` and returns only an `error`; a constructor of a worker. A function that takes two contexts, or takes a context and returns anything but a lone `error`, names the run function's shape.
- **A missing parameter** fails `Finalize` with the path from the unit that takes it, named by the worker's registration call: `the value Workers.Continuous("<name>") builds` for a constructor, `Workers.Continuous("<name>")` for a run function — `di: missing dependency: the value Workers.Continuous("orphan") builds → *app.Queue (not registered); provide *app.Queue before Finalize`.
- **A failed construction** is the start failure of `worker-value:<name>`, in the internal tier: the constructor's error, its panic, or a nil result, `Workers.Continuous("broken"): the constructor returned a nil *app.Relay; return a worker, or an error`. The loop never starts, and the worker stays `pending`.
- **A capability the result type hides** names the constructor and the remedy of returning the concrete type: `the constructor of Workers.Continuous("relay") returns a *app.Relay, whose Shutdown and Start its result type credo.Worker hides, and the App plans Start, Ready and the ingress tier only from that type; declare the constructor to return *app.Relay`.
- **A constructor whose result type is bound** fails `Finalize`, naming the worker, the binding and the remedy, the method expression of the binding's `Run` ([A worker that other code uses](#a-worker-that-other-code-uses)).
- **A built value that depends on an ingress component** names the path and the remedy that fits: splitting the worker, or, when that component is the binding whose value the constructor returns, registering the worker's run function in place of the constructor.
- **A built value that claims a resource another registration owns** names the worker's call, the built type, the owner and the remedy: the method expression `(*T).Run` when the constructor returns the binding's own value under another result type, a named field when it returns a wrapper — `the value Workers.Continuous("relay") builds, a *app.Relay, holds the resource that the ProvideValue binding of *sqldb.DB owns, and a resource has one owner; hold the *sqldb.DB in a named field of *app.Relay, and order the *app.Relay after the *sqldb.DB: make it a resource of its own, built by its constructor, which takes the *sqldb.DB`.
- **A built value that holds a resource another registration owns without claiming it**, a plain holder, fails its build when the constructor's parameters do not lead to the owner, naming the worker's call, the built type, the owner and the remedy: the constructor takes the owner's binding — `the value Workers.Continuous("indexer") builds, a *app.Indexer, holds the resource that the ProvideValue binding of *app.Client owns, and its constructor reaches the owner through none of its parameters, so the start, planned before anything is built, cannot order its consumers after the owner; have the constructor of Workers.Continuous("indexer") take the *app.Client`.
- **A built value that claims a resource a plain holder already holds**, while no registration owns it, names the worker's call, the built type and the holder, and tells the application to bind the type in place of the constructor — with `ProvideValue`, or with `Provide` and the holder derived from that binding — and register the worker by its run function, since the owner exists before its holders ([container spec](container.md#one-owner-per-resource)): `the value Workers.Continuous("relay") builds, a *app.Relay, claims the resource that the ProvideValue binding of app.Index already holds, and the owner of a resource exists before any value that holds it; bind the *app.Relay in place of the worker's constructor — with ProvideValue, or with Provide and build app.Index with a constructor that takes the *app.Relay in place of ProvideValue — and register the worker by its run function, the method expression (*app.Relay).Run, so that the owner exists first`.

## Registration

### The registry

`app.Workers()` returns the App's registry and registers nothing: it binds nothing into the container, installs no hook and adds no component. Every call returns the same registry. It logs through `app.Logger()` with `module=worker`, and each worker's records carry `component=worker:<name>`.

The framework publishes nothing into the application's container. A module that registers workers takes the `*credo.App` it already receives (`func RegisterBilling(app *credo.App)`) and calls `app.Workers()`, and an application that wants the registry injected — into an admin controller, say — binds it itself with `app.ProvideValue(app.Workers())`.

### Names

The name is the registration identity. It is the `Name` of the snapshot, the suffix of the component name `worker:<name>` — the `component` attribute of every log line, under which readiness and the lifecycle's reports name the worker — and `WorkerRun.Worker` inside `Run`. Rules, the same for both methods:

- non-empty;
- no leading or trailing whitespace (names are never trimmed or otherwise normalized);
- no control characters;
- unique within the App, across both methods and every call of `app.Workers()`, whoever registered the first (`credo: Workers.Continuous("x"): a worker named "x" is already registered; give each worker its own name`); the component registry's unique-name rule also refuses a component of that name added with `credo.ComponentName` (`credo: Workers.Continuous("x"): a component named "worker:x" is already registered, as Manage(worker:x); give each component its own name with credo.ComponentName`), and, for a constructor, one named `worker-value:<name>`.

No prefix is reserved. The health engine's reserved `credo.` prefix applies to the full name, which always starts with `worker:`.

Registering the same worker value under two names runs it on two independent loops; the worker must then be safe for concurrent `Run` calls. Two registrations of one constructor call it separately and get two values, `worker-value:a` and `worker-value:b`; a constructor that returns a value it did not create shares it, and the second registration that returns a value another owns is refused at the start ([The built value](#the-built-value)). No record of constructors or types is kept. A registration the App refuses leaves no entry: a constructor registration checks the loop's name before it adds the value, so a refusal adds neither unit.

### Configuration

```go
type ContinuousConfig struct {
	Tier              credo.Tier    `json:"tier"`                // 0 = credo.TierInternal
	Restart           RestartPolicy `json:"restart"`
	UnreadyWhenFailed bool          `json:"unready_when_failed"`
}

type ScheduledConfig struct {
	Tier                     credo.Tier    `json:"tier"`                        // 0 = credo.TierIngress
	RunOnStart               bool          `json:"run_on_start"`                // one extra run when the worker starts
	RunTimeout               time.Duration `json:"run_timeout"`                 // 0 = none
	MaxConsecutiveFailures   int           `json:"max_consecutive_failures"`    // 0 = unlimited; reaching it is terminal
	UnreadyWhenFailed        bool          `json:"unready_when_failed"`
	UnreadyUntilFirstSuccess bool          `json:"unready_until_first_success"`
	UnreadyAfterSuccessAge   time.Duration `json:"unready_after_success_age"`   // 0 = off
}

type RestartPolicy struct {
	Disabled bool          `json:"disabled"`  // true: the first failed run is terminal
	Limit    int           `json:"limit"`     // 0 = unlimited; N = the first run plus at most N restarts
	MinDelay time.Duration `json:"min_delay"` // first and shortest wait; 0 = DefaultMinRestartDelay
	MaxDelay time.Duration `json:"max_delay"` // longest wait; 0 = max(DefaultMaxRestartDelay, MinDelay)
}
```

Each registration method takes its kind's configuration variadically: no argument for the defaults, one for custom, more than one panics. Zero always means the default; nothing distinguishes an omitted field from an explicit zero. The configuration comes from the registration call only: resolution has two levels, the given value and then the default.

| Field | Zero resolves to | Rejected (panics) |
| --- | --- | --- |
| `Tier` | `credo.TierInternal` for a continuous worker, `credo.TierIngress` for a scheduled one | a value that is neither zero nor one of the two tiers |
| `Restart.Disabled` | restarts enabled | `true` beside a non-zero `Limit`, `MinDelay` or `MaxDelay` |
| `Restart.Limit` | unlimited | negative |
| `Restart.MinDelay` | `DefaultMinRestartDelay` (3 s) | negative |
| `Restart.MaxDelay` | `max(DefaultMaxRestartDelay, resolved MinDelay)` | negative; positive and below the resolved `MinDelay` |
| `RunTimeout` | no timeout | negative |
| `MaxConsecutiveFailures` | unlimited | negative |
| `UnreadyAfterSuccessAge` | off | negative |

Validation runs on the **resolved** values. `MinDelay` resolves first. A zero `MaxDelay` is raised to fit it, so `RestartPolicy{MinDelay: 10 * time.Minute}` alone is valid and a fixed ten-minute delay. A positive `MaxDelay` below the resolved `MinDelay` panics — `RestartPolicy{MaxDelay: time.Second}` alone is rejected against the default floor, with a message that names both values, says the floor is the default and tells the caller to set `MinDelay` as well ([ADR-023](../adr/023-worker-system.md#restart-backoff) gives the reason). A resolved `RestartPolicy` with `Disabled` set keeps its delays zero: they do not apply.

The registry reads no configuration section. An application that wants environment-driven settings unmarshals a typed section of its own and passes the values ([worker guide](../guides/worker.md#configuration)). A changed schedule, limit or timeout takes effect at the next start: a config reload does not re-register workers.

### Validation

The two methods share one path. In order, a registration panics when:

1. `w` is nil, a typed-nil pointer, function or chan included (`the worker is nil; pass a value with a Run method`; a nil slice or map whose type has `Run` is an empty value and is accepted, as a binding accepts it), or of none of the three [forms](#registration-forms), naming the forms accepted;
2. the name breaks a rule above;
3. more than one configuration is given;
4. a configuration value is rejected by the table above;
5. the schedule does not parse (see [Schedules](#schedules));
6. the name is already registered in the App, whoever registered it;
7. the component registry refuses the worker's units: the registration comes after the container was finalized — by `Finalize`, the first resolving call or the App's preparation — or after the App's shutdown began, or a `credo.ComponentName` component already holds `worker:<name>`, or, for a constructor, `worker-value:<name>`; the panic gives the container's reason under the worker's call.

Every panic follows one format, `credo: <Call>: <problem>; <remedy>`, where `<Call>` is `Workers.Continuous("name")` or `Workers.Scheduled("name")`, and a type in the message is spelled as Go prints it (package-qualified). For example:

- `credo: Workers.Continuous("order-consumer"): Restart.MaxDelay 1s is below MinDelay 3s (the default); set MinDelay to at most 1s, or raise MaxDelay`;
- `credo: Workers.Scheduled("x"): 2 configurations given; pass at most one credo.ScheduledConfig`.

A registration the phase refuses gives the container's reason: after the container was finalized, what finalized it ([Registration after the freeze](#registration-after-the-freeze)), and after a shutdown began, `credo: Workers.Scheduled("report"): called after shutdown began; registration ends when the App shuts down`. Registration performs no I/O. Errors that only the whole graph reveals are `Finalize`'s — a missing parameter, a constructor whose result type is bound — and I/O errors are the start phase's ([Messages](#messages)). For a schedule that comes from configuration, `ParseSchedule` returns the parse error instead of panicking.

### Registration after the freeze

The first `Resolve`, `ResolveAll`, `MustResolve` or `MustResolveAll` finalizes the container, as `Finalize` and the App's preparation do. A worker registration after that names its call, what finalized the container with its site and up to three callers, and the remedy, in the template every registration of the App uses ([container spec](container.md#the-first-resolve-finalizes)):

```text
credo: Workers.Continuous("outbox-relay"): called after the container was finalized by Finalize at /src/main.go:40; register before that call
credo: Workers.Scheduled("report"): called after the container was finalized by Resolve[*app.UserController] at /src/main.go:42 (called from /src/main.go:12); register before that call
credo: Workers.Continuous("outbox-relay"): called after the container was finalized by the first ServeHTTP call; register before the App serves
```

The site is the first frame outside Credo's packages and `testutil`, as the file path the binary records and the line; the first `ServeHTTP` call has no site, since its caller is `net/http`. A registration after a shutdown began gives the shutdown message above.

## Components

### Start, Shutdown, Ready

Each registration adds one loop component, named `worker:<name>`, in the tier its configuration resolves to, exactly as `app.Manage(component, credo.ComponentName("worker:<name>"))` would add it, with `credo.Ingress()` when that tier is ingress. The component follows the lifecycle's rules for every component ([ADR-024](../adr/024-lifecycle-components.md), [lifecycle spec](lifecycle.md)); what it does in each method:

- **`Start(ctx)`** derives the worker's own context from `context.WithoutCancel(ctx)` with a cancel that only `Shutdown` calls, launches the loop on one goroutine and returns nil. The call-scoped `ctx` ends when `Start` returns; the worker's context ends only when its component is shut down. A second `Start`, or a `Start` after `Shutdown`, returns an error; the lifecycle never makes either call.
- **`Shutdown(ctx)`** cancels the worker's context and returns when `Run` and the loop have returned — and not before. It does not return at the deadline itself: a `Run` that ignores cancellation past the drain deadline is abandoned by the lifecycle, reported in the error `Run` returns, and the components the worker depends on stay open, so nothing closes a database under a run that may still use it. A worker whose component was built but never started shuts down at once.
- **`Ready(ctx)`** exists only when the registration sets a readiness condition ([Health Integration](#health-integration)): the component has one of two types, and the App plans `Ready` from the type. It reads the runner's last state in memory and never performs I/O.

The lifecycle starts and stops each worker's component once, in order, and owns the race between a start and a shutdown requested during it.

A constructor registration has two components: the built value, `worker-value:<name>`, which the start walk builds after its dependencies and starts when its result type shows `Start`, and the loop, `worker:<name>`, which depends on it and whose `Start` launches the loop. A constructor's failure is the value's start failure. The drain stops the loop before the value, and the value before the components it depends on ([The built value](#the-built-value)). A run function's loop resolves its parameters before its `Start` launches the loop.

### Tiers

| Kind | Default tier | Starts | Stops |
| --- | --- | --- | --- |
| scheduled | `credo.TierIngress` | after the internal tier, before the listener accepts | first, concurrently with the HTTP drain and the other ingress components no edge orders |
| continuous | `credo.TierInternal` | in dependency order, before the ingress tier | after the HTTP drain and the ingress tier, in reverse dependency order; components without edges in reverse registration order |

A scheduled worker originates its runs, so it stops with the listener and no run starts during the drain. A continuous worker that consumes what the HTTP handlers enqueue stops after the handlers have finished and before the database it writes to. A continuous worker that consumes an external queue declares `Tier: credo.TierIngress`, so it stops taking work while the listener does. [ADR-023](../adr/023-worker-system.md#each-worker-is-a-component-the-registry-has-no-lifecycle) gives the reason for the two defaults.

### Startup

```
app.Run()
  ├─ prepare: Finalize (graph errors) → compile → publish
  ├─ start walk, internal tier, dependency order
  │   ├─ the components a worker's parameters depend on start first
  │   ├─ worker-value:<name> (a constructor's value, either kind): build → Start when its result type shows it
  │   └─ worker:<name> (continuous default): build (a run function: resolve its parameters) → Start launches the loop
  ├─ start walk, ingress tier
  │   └─ worker:<name> (scheduled default): Start launches the loop
  └─ the listener accepts
```

An App served through `ServeHTTP` runs the same walk through `App.Start` ([lifecycle spec](lifecycle.md)).

### Shutdown

```
app.Shutdown(ctx)
  ├─ readiness → unready
  ├─ ingress tier, concurrently with the HTTP drain
  │   └─ worker:<name> (scheduled default): cancel the worker's context, wait for Run
  └─ internal tier, reverse dependency order
      ├─ worker:<name> (continuous default): cancel the worker's context, wait for Run
      ├─ worker-value:<name> (a constructor's value, either kind): its teardown, after its loop
      └─ then the components the worker depends on
```

One drain deadline serves both tiers and is spent in order, so a long HTTP drain leaves less for an internal worker's final flush. There is no worker-specific shutdown timeout.

## Execution

Each worker runs on one goroutine driven by a single loop. A policy supplies the kind-specific parts (the first wait, the activation time, what to record after a run and how long to wait next); admission, timeouts, panic recovery, classification and the lifecycle log lines are shared.

### Run admission

Admitting a run is one step, in this order:

1. the policy yields the activation time (side-effect free);
2. the worker's context is checked — if it is done, the loop exits (`stopped`, unless already `failed`) and **no new `Run` is invoked**;
3. one commit records "a run started": status `running`, `LastStartedAt` = now, and for a continuous restart `Restarts++`;
4. `Run` is called with the run context.

This commit is the only writer of `WorkerStatusRunning`. When step 2 observes cancellation, neither `LastStartedAt` nor `Restarts` changes: before the first run `LastStartedAt` stays zero; before a restart it keeps the previous run's time. Cancellation after the check can still occur before `Run` starts; the worker handles it through its context. The check and the call are not atomic with cancellation, and no further admission protocol exists.

### Run outcome

After `Run` returns, the outcome is classified in this order; the first matching row wins:

| # | Condition | Outcome |
| --- | --- | --- |
| 1 | `Run` panicked | failure — never a graceful stop, whatever the panic value wraps |
| 2 | the run context's cause is `ErrWorkerRunTimeout` | failure, timed out — whatever `Run` returned, nil included |
| 3 | the worker's context is done and `Run` returned nil or nothing but a context error | graceful stop — no counter or timestamp changes |
| 4 | `Run` returned an error | failure |
| 5 | `Run` returned nil, scheduled worker | success |
| 6 | `Run` returned nil, continuous worker, the worker's context alive | failure, unexpected exit |

`context.Cause` keeps the first cancellation reason: a timeout that fired before shutdown stays a timeout; a shutdown that came first is never turned into a timeout by a later deadline. Rows 1 and 2 are evaluated before row 3, so a panic during shutdown, or a timeout that fired before it, is still recorded as a failure. A non-context error returned during shutdown (a final batch that could not be written) is a failure too, with its own text preserved.

Row 3 accepts an error only when it is a context error and nothing else: every branch of its unwrap/join tree must end in `context.Canceled` or `context.DeadlineExceeded` (on an error that wraps nothing, an `Is` method is honored as `errors.Is` honors it; an error that wraps others is judged by what it wraps, never by its own `Is`). A single wrap chain qualifies — `fmt.Errorf("query: %w", ctx.Err())`, a `*url.Error` around a cancelled dial. A joined error qualifies only when each branch does: `errors.Join(ctx.Err(), flushErr)` and `fmt.Errorf("%w: %w", ErrFlush, ctx.Err())` are failures under row 4, recorded with their full text, because `flushErr` alone would have been one. Joining an error with the cancellation never hides it.

A client that reports a cancelled call as an error of its own, which does not wrap `ctx.Err()`, makes the stop a failure under row 4. The application translates that one error at the call, and only while its context is done — never with a blanket `if ctx.Err() != nil { return nil }`, which would also swallow a real flush error; the [worker guide](../guides/worker.md#reporting-a-cancelled-call-at-shutdown) shows the recipe.

What each outcome records:

- **Failure**: `LastError` = the error text (no stack trace); the counter of the kind advances (continuous: see [Continuous workers](#continuous-workers); scheduled: `ConsecutiveFailures++`); a `worker run failed` line is logged.
- **Success** (scheduled only): status `waiting`, `ConsecutiveFailures` = 0, `LastSucceededAt` = completion time, `LastError` cleared.
- **Graceful stop**: only the status changes (`stopped`, unless already `failed`). `LastError` keeps the most recent failure, and `LastSucceededAt` and the counters keep their values.

### Loop exit

The exit is decided after the outcome is recorded: **failed** when this failure ended the worker — it exhausted a positive limit, or restarts are disabled — or when the schedule has no future activation; otherwise **shutdown** when the worker's context is done; otherwise the loop continues. A failure recorded during shutdown keeps its `LastError` and counter and ends in `stopped` — unless it was the one that ended the worker, in which case the worker is `failed`.

Cancellation while waiting (restart backoff or next activation) ends the loop the same way: `stopped`, unless already `failed`, with the last execution's snapshot preserved.

### Continuous workers

- `Run` is called once at start and must stay active until the worker's context is cancelled. The idiomatic ending is `case <-ctx.Done(): return nil` (or return `ctx.Err()`).
- A nil return while the worker's context is alive is outcome 6: the recorded error is `worker: Run returned nil before shutdown; a continuous worker must run until its context is cancelled`, the failure line carries `unexpected_exit=true`, and the restart policy applies. A non-nil error or a panic keeps its own diagnostics and never carries that marker.
- **A restart calls `Run` again on the same value.** A continuous `Run` must therefore be re-enterable — it builds its per-run resources (a subscription, a watcher, a connection) inside `Run` and releases them before returning — or be registered with `RestartPolicy{Disabled: true}`.
- After a failure the worker waits (status `backoff`) and runs again. The wait starts at `Restart.MinDelay` and backs off, with jitter, up to `Restart.MaxDelay` as failures repeat ([Restart backoff](#restart-backoff)).
- `Restart.Limit` N, N > 0, allows the first run plus at most N restarts. `Restarts` counts restarts that actually started. The worker becomes `failed` when a run fails and `Restarts == N`: with N = 1 it runs twice. N = 0 (the default) means unlimited restarts.
- `RestartPolicy{Disabled: true}`: the first failed run — an error, a panic or an early nil return — is terminal, and the worker becomes `failed` without a restart, during shutdown too. The worker is still permanent: `Disabled` removes in-process retries and nothing else. What follows a terminal failure is the application's ([Health Integration](#health-integration)).
- A continuous worker never records a success: `LastSucceededAt` is always zero, and `ConsecutiveFailures` stays zero.

Finite background work does not fit a continuous worker's contract on its own. Run it in a component's `Start` or an `OnStart` hook when startup should wait for it, or end the continuous `Run` with `<-ctx.Done()` after the work is done.

### Restart backoff

A continuous worker restarts after a capped, jittered exponential delay. The rationale is in [ADR-023](../adr/023-worker-system.md#restart-backoff).

**Floor and cap.** `base` is the resolved `Restart.MinDelay`, the first and the minimum delay, so an immediately failing worker is throttled rather than busy-looping; `cap` is the resolved `Restart.MaxDelay` ([Configuration](#configuration)).

**Delay.** After a failed run for which a restart is planned:

```text
ceiling = min(base × 2^(k−1), cap)
lower   = max(base, ceiling/2)
delay   = uniform in [lower, ceiling]; exactly lower when lower == ceiling
```

`k` is the failure's position in the current sequence, starting at 1. The first delay is exactly `base`; every delay lies in `[base, cap]`; a cap equal to `base` is a fixed delay; the window saturates at the cap without overflow, however long the sequence. Individual delays need not grow monotonically.

**Reset.** When the run that just failed lasted at least the cap (`duration >= cap`), the sequence restarts: that failure counts as `k = 1` and the next restart waits `base`. A reset never changes `Restarts` or the `Limit` budget.

**Limits.** The backoff spaces restarts; it does not count them. `Limit` N allows the first run plus N restarts, and `Restarts` counts restarts that started, so the time to `failed` is the sum of the delays: with the default floor and cap, `Limit: 5` reaches `failed` after roughly 48–93 s, and each further restart adds 30–60 s. Scheduled workers do not back off: their schedule is the cadence.

**Announcement.** The `worker run failed` line carries `next_restart_in` only when a restart is planned ([Logging Contract](#logging-contract)).

### Scheduled workers

Each scheduled worker is one goroutine running a serial loop: wait for the next activation, run it synchronously, compute the following one.

- **No overlap by construction.** Activations whose time passes while a run is in flight are skipped when the loop resumes and reported by one `worker activations skipped` line per resumption; they are never queued.
- **Anchored grid.** The next activation is computed from the last intended activation, not from the completion time, so a long run delays the next fire without shifting an `@every` grid.
- **Run on start.** `RunOnStart` adds one run as soon as the worker starts, before the first computed activation; `WorkerRun.ScheduledAt` is the zero time for it. The first computed activation is then based on the time that run finished.
- **Failure limit.** `MaxConsecutiveFailures` N, N > 0: the worker becomes `failed` after N consecutive failed runs. N = 0 (the default) means unlimited. A success resets the streak.
- **No future activation.** If the schedule yields no activation, the worker becomes `failed` with `LastError` = `schedule has no future activation`.
- A scheduled `Run` that returns nil while the worker is stopping is a graceful stop (row 3), not a success: `LastSucceededAt` and `ConsecutiveFailures` keep their previous values.
- **Every replica runs every schedule.** The scheduler is per process: three replicas run a cleanup three times. A scheduled job is idempotent or guarded by an application-level lock (for SQL, an advisory lock or a claim row).

### Run timeout

`ScheduledConfig.RunTimeout` bounds every run, including the `RunOnStart` run. Zero (the default) means no timeout.

- The run context is derived with `context.WithTimeoutCause(ctx, d, ErrWorkerRunTimeout)`. Inside `Run`, `errors.Is(context.Cause(ctx), credo.ErrWorkerRunTimeout)` tells the budget running out from the worker being stopped.
- A run whose context was cancelled by the timeout is a failure (row 2) whatever `Run` returned. The recorded error wraps `ErrWorkerRunTimeout`: `worker: run timed out after 15s` when `Run` returned nil, `worker: run timed out after 15s: <returned error>` otherwise. The failure line carries `timed_out=true`, and the failure counts toward `MaxConsecutiveFailures`.
- "Timed out" states that the run exceeded its budget; it does not claim that side effects were rolled back. A run that completes just after the deadline is recorded as a failure ([ADR-023](../adr/023-worker-system.md#timeouts-are-cooperative-and-cannot-be-laundered)).
- The timeout is cooperative. It cancels the context and never abandons or kills the goroutine; a `Run` that ignores its context keeps the loop occupied, and activations that pass meanwhile are skipped. At most one run per worker is ever active.
- There is no registry-level default; budgets are per worker.

### Panics

Each run is protected by panic recovery. A recovered panic becomes an internal error whose text is `worker: run panicked: <value>`; the stack is kept separately and logged as the `stack` attribute of the failure line. The panic error does not unwrap to its value, so a panic with a context error as its value is never mistaken for a graceful stop. `WorkerInfo.LastError` — and therefore the readiness failure text — never contains a stack trace; like any error text it is recorded verbatim and may contain newlines if the value's text does.

### Run context

The context passed to `Run` is derived from the worker's context (cancelled when its component is shut down) and, with `RunTimeout`, bounded by the run timeout. It carries execution metadata and the worker's logger, which `credo.Logger(ctx)` returns and which writes `component=worker:<name>` ([lifecycle spec](lifecycle.md#the-components-logger)); services and configuration come from constructors. `CurrentWorkerRun(ctx)` returns it as one value:

| `WorkerRun` field | Value |
| --- | --- |
| `Worker` | the registration name |
| `ID` | a fresh identifier per run (`crypto/rand.Text`), equal to the `run_id` of the framework's lines for that run |
| `ScheduledAt` | the intended activation time; zero for continuous workers and for the `RunOnStart` run |

`CurrentWorkerRun` returns `false` and a zero `WorkerRun` for a context that is not a run context.

### Run tracer

`app.Workers().UseRunTracer(t)` installs the App's one `WorkerRunTracer`, which the observability module provides; it panics on a nil tracer, on a second call (`credo: Workers.UseRunTracer called twice; install one tracer`) and after the App was prepared or shut down. It is called before each scheduled run with the run's context and its `WorkerRun`, and returns the context the run receives, which must derive from the one it was given (nil keeps the run's own), and an end function. The run timeout applies to the returned context. The records about the run — `worker run completed`, `worker run failed` and `worker failed` for `failure_limit` — are written with that context, so they carry the run's span; the loop's own records keep the loop's context, which still decides whether the worker is stopping. The end function is called with the run's recorded error once the outcome is recorded: nil for a success and for a run the worker's stop cut short, the failure wrapping `ErrWorkerRunTimeout` for a timed-out run, the error or the panic error otherwise. A continuous worker's run is its lifetime, so the tracer is not called for it. A panic in the tracer or its end function is logged at Error (`credo: worker run tracer panicked`, with `component` and `panic`) and the run goes on untraced, its outcome unchanged ([ADR-023](../adr/023-worker-system.md#a-hook-around-each-scheduled-run)).

## Logging Contract

For every worker whose component started, the loop writes exactly one `worker started` and exactly one `worker stopped` line at Info, whatever path ends it; `worker started` is the worker's first line and `worker stopped` its last, so a schedule with no activation at start writes its `worker failed` between them. A worker whose component never started — the start phase failed or was interrupted before it — writes neither.

All lines carry `component=worker:<name>`, the worker's component name — the key and value of the lifecycle's records about it — and `module=worker`; in the table below, the `worker` attribute of each row is that `component`. No record carries `worker`.

| Message | Level | Attributes |
| --- | --- | --- |
| `worker started` | Info | `worker`, `kind`; scheduled adds `schedule` and either `run_on_start=true` or `next_run` |
| `worker run failed` | Error | `worker`, `kind`, `error`, `run_id`, `duration`; continuous adds `restarts`, `next_restart_in` when a restart is planned and `unexpected_exit=true` for outcome 6; scheduled adds `scheduled_at`, `consecutive_failures` and `timed_out=true` for outcome 2; `stack` for a panic |
| `worker run completed` | Debug | `worker`, `kind`, `run_id`, `scheduled_at`, `duration` (scheduled only) |
| `worker activations skipped` | Warn | `worker`, `skipped`, `first_scheduled_at`, `last_scheduled_at` |
| `worker failed` | Error | `worker`, `kind`, `reason`, `otel.event.name=credo.worker.failed`; `limit` for `restart_limit` and `failure_limit`; `schedule` for `schedule_exhausted` |
| `worker stopped` | Info | `worker`, `kind`, `status`, `reason` (`shutdown` or `failed`) |

`worker failed` is the single terminal line, written once when the worker becomes `failed`:

| `reason` | When |
| --- | --- |
| `restart_limit` | a continuous run failed with `Restarts == Restart.Limit` |
| `restart_disabled` | a continuous run failed under `RestartPolicy{Disabled: true}` |
| `failure_limit` | a scheduled worker reached `MaxConsecutiveFailures` |
| `schedule_exhausted` | the schedule has no future activation |

- `next_restart_in` is the delay the [backoff](#restart-backoff) selected for the next restart. The restart decision is made before the line is written, so the attribute is omitted when the failure ended the worker and when shutdown was already observed; it is never written as zero to mean "no restart". Each failed run writes exactly one `worker run failed` line, followed by `worker failed` when it ended the worker. A cancellation that arrives after the line was written still ends the loop, so the attribute is a plan, not a promise.
- `worker failed` is the one worker record a machine reads, so it carries `otel.event.name=credo.worker.failed`, the event class the observability module's log export maps to the record's event name; the other lines are diagnostics and carry none.
- `reason=failed` on the stop line stays at Info: the preceding `worker failed` line is the alerting signal, one rule for every kind; the stop line is lifecycle bookkeeping.
- A graceful stop writes no line of its own besides `worker stopped`.
- Successful scheduled runs are logged at Debug only. Liveness is answered by `Snapshot()`, `Lookup()` and readiness; logs are the audit trail.

## Snapshot

### WorkerInfo

```go
type WorkerInfo struct {
	Name                string            `json:"name"`
	Kind                WorkerKind        `json:"kind"`
	Schedule            string            `json:"schedule,omitzero"`
	Continuous          *ContinuousConfig `json:"continuous,omitzero"`
	Scheduled           *ScheduledConfig  `json:"scheduled,omitzero"`
	Status              WorkerStatus      `json:"status"`
	Restarts            int64             `json:"restarts"`
	ConsecutiveFailures int64             `json:"consecutive_failures"`
	LastStartedAt       time.Time         `json:"last_started_at,omitzero"`
	LastSucceededAt     time.Time         `json:"last_succeeded_at,omitzero"`
	LastError           string            `json:"last_error,omitzero"`
}
```

`Snapshot()` returns one `WorkerInfo` per worker of the App, in registration order. `Lookup(name)` returns the worker registered under exactly that name, or `false`; a name it does not know is the caller's error to report, never a pass.

- Exactly one of `Continuous` and `Scheduled` is set, holding the **resolved** configuration the runner executes, not the arguments as passed: `Tier` is the resolved tier, `Restart.MinDelay` and `Restart.MaxDelay` the resolved floor and cap of the [restart backoff](#restart-backoff) (zero when `Disabled`). `Schedule` is the expression as registered, without surrounding whitespace; it is also the effective schedule, since no input is rounded or clamped (`@every` rejects a duration it would otherwise have to round). It is empty for a continuous worker.
- Every snapshot carries its own copy of the configuration: mutating `info.Continuous` changes neither the registry nor the next snapshot. The configuration types hold only scalars, so the copy is deep.
- `Restarts` (continuous) counts restarts that started; `ConsecutiveFailures` (scheduled) counts failed runs since the last success. The other kind's counter is zero.
- `LastStartedAt` is the start time of the most recently admitted run. `LastSucceededAt` is the completion time of the last successful scheduled run. `LastError` is the error of the most recent failed run; a successful scheduled run clears it, a graceful stop does not.
- `LastError` is a string, not an `error`: a snapshot is for display and serialization.

### JSON shape

`WorkerInfo` is shaped for direct encoding from an admin endpoint. Field names are snake_case, the nested configuration included; `schedule`, `continuous`, `scheduled`, `last_started_at`, `last_succeeded_at` and `last_error` are omitted while zero; every other field is always present, every configuration field included, so dashboards keep one schema; durations encode as integer nanoseconds under the framework's JSON response profile (ADR-021); `tier` echoes the resolved `credo.Tier` as the root encodes it (`ingress` or `internal`). A pending continuous worker and a scheduled worker after one failed run:

```json
[
  {
    "name": "consumer",
    "kind": "continuous",
    "continuous": {
      "tier": "internal",
      "restart": { "disabled": false, "limit": 5, "min_delay": 3000000000, "max_delay": 60000000000 },
      "unready_when_failed": true
    },
    "status": "pending",
    "restarts": 0,
    "consecutive_failures": 0
  },
  {
    "name": "report",
    "kind": "scheduled",
    "schedule": "@every 1m",
    "scheduled": {
      "tier": "ingress",
      "run_on_start": false,
      "run_timeout": 15000000000,
      "max_consecutive_failures": 3,
      "unready_when_failed": false,
      "unready_until_first_success": false,
      "unready_after_success_age": 0
    },
    "status": "waiting",
    "restarts": 0,
    "consecutive_failures": 1,
    "last_started_at": "2000-01-01T00:01:00Z",
    "last_error": "boom"
  }
]
```

### Status

| Status | Meaning |
| --- | --- |
| `pending` | registered; its component has not started, or a continuous worker has not yet been admitted to its first run |
| `running` | a run has been admitted and is executing |
| `backoff` | continuous only: waiting to restart after a failure — unhealthy, recovering |
| `waiting` | scheduled only: waiting for the next activation, whatever the last run did |
| `stopped` | the loop ended because the worker's component was shut down; the worker will not run again |
| `failed` | a positive failure limit was exhausted, restarts are disabled and a run failed, or the schedule has no future activation; permanent until the application restarts |

`backoff` is the one status that means "currently unhealthy but recovering". A scheduled worker has no such status: between activations it is `waiting`, and its signal is `consecutive_failures > 0`. A worker whose component was never started — before the start phase reaches it, or after a start that failed or was interrupted before it — stays `pending`. `failed` is permanent: there is no paused or suppressed state. Applications that want indefinite recovery leave the limits at zero and handle degradation in their own logic.

## Health Integration

Readiness participation is opt-in per condition; a failed metrics reporter must not take an instance out of rotation.

```go
app.Workers().Scheduled("recovery", "@every 5m", recovery, credo.ScheduledConfig{
	RunOnStart:               true,
	UnreadyUntilFirstSuccess: true,             // unready until the first run succeeds
	UnreadyWhenFailed:        true,             // unready once the worker is failed
	UnreadyAfterSuccessAge:   15 * time.Minute, // unready when the last success is older
})
```

- `UnreadyWhenFailed` applies to both kinds; `UnreadyUntilFirstSuccess` and `UnreadyAfterSuccessAge` exist only on `ScheduledConfig`, because a continuous worker never succeeds. A worker with no condition set has no `Ready` and contributes nothing to readiness.
- `UnreadyUntilFirstSuccess` stays satisfied once met; pair it with `RunOnStart` unless waiting for the first activation is intended. `UnreadyAfterSuccessAge` is not applied before the first success; combine it with `UnreadyUntilFirstSuccess` to close that window.
- `UnreadyWhenFailed` sees every way a continuous worker can die: an early nil return is a failure like an error or a panic, so under a positive `Restart.Limit`, or with `Restart.Disabled`, a worker that keeps exiting reaches `failed`. With unlimited restarts it never does.
- The contribution is the worker component's `Ready`, an entry named `worker:<name>` in `/ready`; naming, collisions, error masking and when components are asked are in the [health spec](health.md#readiness-aggregation). `Ready` is evaluated in memory from the runner's last snapshot and never performs I/O. Called before the worker's component has started, it reports "has not started" for a worker with `UnreadyUntilFirstSuccess`, and any other condition passes.

Readiness takes an instance out of rotation and restarts nothing: a worker that reached `failed` under `UnreadyWhenFailed` leaves a process that is alive, unready and never restarted. An application that wants the orchestrator to restart the process ties a liveness check to the worker through `Lookup` — `AddLivenessCheck` with a check that fails when `Lookup` reports `WorkerStatusFailed` or does not know the name — knowing that a failure caused by a shared dependency then restarts every replica. The [worker guide](../guides/worker.md#escalating-a-terminal-failure) carries the recipe; no liveness setting exists on the configuration.

## Schedules

Cron expressions are compiled into a `Schedule` at registration; no raw string is parsed at run time. The parser is adapted from robfig/cron v3 (MIT) and trimmed to the default Unix cron surface; only parsing and next-fire calculation are taken, not the scheduler.

| Format | Example | Description |
| --- | --- | --- |
| Standard (5-field) | `0 */6 * * *` | minute hour day-of-month month day-of-week |
| Predefined | `@hourly` | every hour at minute 0 |
| Predefined | `@daily` / `@midnight` | every day at 00:00 |
| Predefined | `@weekly` | every Sunday at 00:00 |
| Predefined | `@monthly` | the first of the month at 00:00 |
| Interval | `@every 5m`, `@every 1h30m` | fixed period |

- Field syntax: lists (`1,15`), ranges (`1-5`), steps (`*/10`, `8-18/2`), month and weekday names (`jan`, `sat`), `?` as an alias for `*`, `7` as Sunday.
- Cron schedules are evaluated in the process's local time zone (`time.Local`) and fire at second 0 of the matching minute. There is no per-worker time zone selection; `TZ=`/`CRON_TZ=` prefixes are rejected (below).
- As in crontab(5), when both day-of-month and day-of-week are restricted (neither is `*`), the schedule fires when **either** matches; a step on `*` counts as restricted.
- `@every` takes a Go duration that must be positive and a whole number of seconds: `@every 0s`, `@every -1h` and `@every 1500ms` are rejected (`@every duration must be positive, got …`, `@every duration must be a whole number of seconds, got 1.5s`). No input is rounded or clamped.
- Not supported, each with a targeted error: the 6-field seconds form (use `@every` for sub-minute periods), `@yearly`/`@annually` (use `0 0 1 1 *`), and `TZ=`/`CRON_TZ=` prefixes.
- `Scheduled` panics with the parse error; `ParseSchedule` returns it, for an expression that comes from configuration and should be validated before registration.

## Usage Examples

### Example 1: Queue consumer (continuous, built by its constructor)

```go
type OrderConsumer struct {
	log    *slog.Logger
	queue  *Queue
	orders *OrderService
}

func NewOrderConsumer(infra credo.Infra, q *Queue, svc *OrderService) *OrderConsumer {
	return &OrderConsumer{log: infra.Logger, queue: q, orders: svc}
}

func (w *OrderConsumer) Run(ctx context.Context) error {
	for {
		msg, err := w.queue.Receive(ctx) // blocks until a message arrives or ctx is done
		if err != nil {
			return err // a cancelled Receive wraps ctx.Err(): a graceful stop at shutdown, otherwise a restart
		}
		if err := w.orders.Process(ctx, msg); err != nil {
			// One bad message must not stop the consumer.
			run, _ := credo.CurrentWorkerRun(ctx)
			w.log.ErrorContext(ctx, "process order failed",
				"error", err, "msg_id", msg.ID, "run_id", run.ID)
		}
	}
}

func main() {
	app, err := credo.New()
	if err != nil {
		log.Fatal(err)
	}
	app.Provide(NewQueue)
	app.Provide(NewOrderService)

	// The constructor is not a binding: the start walk calls it after the queue and
	// the service have started. Internal tier: stops after the HTTP drain, before them.
	// Restarts after 5s, backing off up to the cap (1m by default) while failures repeat.
	app.Workers().Continuous("order-consumer", NewOrderConsumer, credo.ContinuousConfig{
		Restart: credo.RestartPolicy{MinDelay: 5 * time.Second},
	})

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
```

### Example 2: Scheduled cleanup (built by its constructor)

```go
type SessionCleanup struct {
	log *slog.Logger
	db  *sqldb.DB
}

func NewSessionCleanup(infra credo.Infra, db *sqldb.DB) *SessionCleanup {
	return &SessionCleanup{log: infra.Logger, db: db}
}

func (w *SessionCleanup) Run(ctx context.Context) error {
	result, err := w.db.Delete((*Session)(nil)).
		Where("expired_at < ?", time.Now()).
		Exec(ctx) // idempotent: every replica runs it
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	run, _ := credo.CurrentWorkerRun(ctx)
	w.log.InfoContext(ctx, "expired sessions cleaned", "count", n, "run_id", run.ID)
	return nil
}

func registerCleanup(app *credo.App) {
	// Every 6 hours plus once at startup; each run gets 10 minutes;
	// failed after 3 consecutive failures. Ingress tier: no run starts during the drain;
	// the database stays open until after the HTTP drain.
	app.Workers().Scheduled("session-cleanup", "0 */6 * * *", NewSessionCleanup, credo.ScheduledConfig{
		RunOnStart:             true,
		RunTimeout:             10 * time.Minute,
		MaxConsecutiveFailures: 3,
	})
}
```

### Example 3: Small workers

```go
// heartbeat logs a line every 30 seconds until the worker stops.
func heartbeat(ctx context.Context) error {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			run, _ := credo.CurrentWorkerRun(ctx)
			slog.InfoContext(ctx, "heartbeat", "worker", run.Worker)
		}
	}
}

workers := app.Workers()
workers.Continuous("heartbeat", heartbeat)

// reportMetrics is a func(context.Context) error, run once per activation.
// Skips an activation if the previous report is still running.
workers.Scheduled("metrics-report", "@every 1m", reportMetrics)
```

Both are functions registered as they are, a `func(context.Context) error` being a worker: they have no edges, and each takes its place in its tier by registration order. A job that uses a component takes it as a parameter instead, `func(ctx context.Context, db *sqldb.DB) error`, and becomes a run function the graph orders.

### Example 4: File watcher (ingress, limited restarts)

```go
type ConfigWatcher struct {
	path     string
	onChange func(name string)
}

// Run is re-enterable: the watcher is built inside Run and closed before it returns.
func (w *ConfigWatcher) Run(ctx context.Context) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()
	if err := watcher.Add(w.path); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-watcher.Events:
			if ev.Op&fsnotify.Write != 0 {
				w.onChange(ev.Name)
			}
		case err := <-watcher.Errors:
			return err // restarted, at most 5 times
		}
	}
}

app.Workers().Continuous("config-watcher", &ConfigWatcher{path: "./configs", onChange: reloadFile},
	credo.ContinuousConfig{
		Tier:              credo.TierIngress, // work enters the process here: stop with the listener
		Restart:           credo.RestartPolicy{Limit: 5, MinDelay: 10 * time.Second},
		UnreadyWhenFailed: true,
	})
```

## Package Structure

The registry and the public types are in the root package (`workers.go`, `worker.go`); the engine — the runner, the restart backoff, the schedule loop and the cron parser, adapted from robfig/cron v3 — is in `internal/worker` (the parser in `internal/worker/schedule.go`), which imports no Credo package. The registry adds each worker's components through `internal/di` directly, passing the worker's `Tier` remedy as a parameter of the registration, so `Finalize`'s tier finding names the worker's own setting.

## Test Strategy

- **Virtual time.** Every timing test runs in a `testing/synctest` bubble; the runner calls the `time` package directly and there is no clock seam. `synctest.Wait` does not advance the clock — sleep past a deadline to fire timers.
- **Configuration tables.** Each field's resolution and each rejected value is a table entry for both configuration types: zero → default per kind (the tier included), the `RestartPolicy` resolution (`MinDelay` first, a zero `MaxDelay` raised to it, a positive `MaxDelay` below it panicking with both values named, `Disabled` beside any other field panicking), more than one configuration panicking. The snapshot is asserted for each, without running a worker.
- **Registration misuse.** Every row of [Validation](#validation) panics with a message naming the worker, the call and the remedy, a `w` of none of the three forms, registration after the container was finalized, a duplicate name across two calls of `app.Workers()` and a `credo.ComponentName` component that holds `worker:<name>` included; a missing parameter of a run function or a constructor fails `Finalize` with the path, and a constructor whose result type is the type of a binding or of an alias fails it, in either registration order, in the place of the worker's registration among the other graph errors.
- **Classification as a table.** The outcome classifier is a pure function; each row of the outcome table and each ordering edge (timeout then shutdown, shutdown then deadline, panic with a context-error value during shutdown) is a table entry.
- **Admission without a production seam.** An in-package test policy blocks in its activation step, the test cancels and releases it, and the admission check must observe the cancellation: zero `Run` calls and a zero `LastStartedAt` before the first run; unchanged invocation count, `LastStartedAt` and `Restarts` before a restart.
- **Logs through a capturing handler.** One `slog.Handler` records level, message and attributes; each event of the [vocabulary](#logging-contract) is asserted — one `started` and one `stopped` per exit path, `worker failed` once with each `reason`, `run_id` equal to `CurrentWorkerRun(ctx).ID`, the skip collapse, `component=worker:<name>` and `module=worker` on every line and no `worker` key.
- **Timing against the lifecycle.** A continuous worker's context is cancelled in its tier's turn, after the HTTP drain for the internal default ([lifecycle spec](lifecycle.md#background-work)). A scheduled worker stops concurrently with the HTTP drain. A `Run` that ignores cancellation past the deadline keeps its dependencies open, and `Run` returns an error naming `worker:<name>` as abandoned.
- **Forms in the start walk.** A run function's parameters are resolved once, after their components have started, and a constructor's value is built after its parameters' components have started; the worker stops before them. A constructor error, panic or nil worker fails the start as `worker-value:<name>` and rolls back what was built; an internal loop whose parameters depend on an ingress component fails `Finalize` with the path.
- **Shared resources.** A bound worker registered through `(*T).Run` shares one singleton with the handlers, with the binding's one readiness entry and one teardown, in either registration order; a constructor declared to return the bound type fails `Finalize`, and one that returns the binding's value under another result type, or a worker that embeds a bound handle, fails the start in either order, naming the method expression or the named field; two registrations of a constructor whose type is not bound build two values; a worker that holds a bound handle in a named field leaves the handle its owner's.
- **Wire shape.** A JSON golden encodes `Snapshot()` through the framework's response profile, for each kind and status.
- **Schedules.** Pinned parse and `Next` behavior, rejected syntax, the `@every` rejection matrix, DST and end-of-month edges.
