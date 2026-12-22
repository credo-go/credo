# Lookups, the Application Cache and a `LISTEN` Signal

> **Status:** approved by the maintainer on 2026-12-22. A line marked **Decided** states a choice of the maintainer or of this plan as approved. A line marked **Open** names something this plan has not settled and the item that settles it.

An application reads the same small tables on almost every request (countries, currencies, permission names, feature definitions) and has no framework answer for holding them in memory. It writes a map behind a mutex, a goroutine that reloads it, and a rule of its own for what a failed reload does. For data too large to hold whole it writes a second thing: a keyed cache with a TTL, a loading read, and its own answer to an outage of the cache's backend. Credo has neither.

This plan adds both, as one package that links no third-party module, and a signal source that tells every replica when to reload:

```go
// A lookup: the whole set, held in memory, replaced as a whole.
func NewCountries(db *sqldb.DB) *cache.Lookup[map[string]Country] {
    return cache.NewLookup(func(ctx context.Context) (map[string]Country, error) {
        // one query, the whole table
    })
}

country, ok := countries.Load()["TR"]

// After the application's own write, on the replica that made it.
err := db.AfterCommit(ctx, func(context.Context) error { countries.Invalidate(); return nil })

// An application cache: keyed, with a TTL and a loading read.
users := cache.New[User](store, "user", 10*time.Minute)

u, err := users.GetOrLoad(ctx, id, func(ctx context.Context) (User, error) {
    return repo.Find(ctx, id)
})
```

Five limits stay, and the documentation states them. Replicas of a lookup may differ for as long as its interval. A load that runs on one replica while another deletes the key can store the old value, which then stays until its TTL ends. The in-memory store decodes on every hit, and the measured cost is published with it. During an outage of the cache's backend every read reaches the loader. And a `LISTEN` notification is at-most-once, so the interval stays the backstop.

The plan is five parts. **Part A** probes the three questions whose answer can change the design, on a local branch that is never merged, and ends in a decision record: one pull request that changes documents only. **Part B** closes a gap in the test database of `sqldb` and adds a transaction mark to `store`; the lookup's tests and the cache's skip rest on them. **Part C** is the lookup, **Part D** the application cache and its test package, **Part E** the `LISTEN` listener in a module of its own. Parts B to E start after the decision record is approved and run in that order. Each is one branch and one pull request, one commit per item, under `[Unreleased]`; E1 alone is a pull request of its own that waits for nothing, the decision record included. No release is cut for the plan.

This is the first of four plans. Tracing and metrics, pub/sub, and the Valkey module each get a plan of their own and are not designed here. What this plan fixes for them is small and named where it is decided: the `cache.Store` contract and the conformance suite a backend runs (D1, D7), the counters a metrics exporter reads (D6), and the transaction mark (B2).

Progress is tracked by the boxes below.

**Rules for every item.**

- An item's **Decided** line states a choice with the alternative it rejects, and the ADR the item names records both.
- An item's **Check first** line names what is read or probed before the work starts. A finding that contradicts the item stops the item, and the plan is corrected before the code.
- An item's **Tests first** line names the tests written before its code. They replace a probe where the question is whether the code is right and not whether the design holds. Those that turn on timing run under `testing/synctest`.
- A break gets a CHANGELOG entry under its own **BREAKING** heading in the short form ([CONTRIBUTING](../../CONTRIBUTING.md#changelog-and-release-notes)) and a row in the Unreleased section of the [migration guide](../guides/pre-v1-migration.md).
- An item updates the ADR and spec it names, the guides and `examples/` that use the changed API, the testing guide's compiled blocks (`example_testing_guide_test.go`, root and `store/sqldb`), and the quick reference in `CLAUDE.md` and `AGENTS.md`.
- A new package ends its `doc.go` with a maturity label and gets its row in the README's maturity table and in `modulePolicies` (`architecture_test.go`); both tests fail without them.
- Every test is shown failing on the old code first, and every commit passes `go vet`, `gofmt`, the CI linter configuration and `go test -race` over every module the repository holds.
- A name marked as a placeholder is settled in the item that introduces it, before its pull request is opened, and is tried in the guide's example first.
- A performance claim follows [CONTRIBUTING](../../CONTRIBUTING.md) "Performance Changes": `-count=10 -benchmem` and a `benchstat` table.

## Evidence

Read on 2026-12-21 against `main` (6e160b6), except where a row names an earlier date.

| Fact | Where | What it means for the plan |
| --- | --- | --- |
| A test database pins one connection in one transaction; the outermost `InTx` takes `db.pinnedTx`, a `sync.Mutex` | `store/sqldb/pinned.go`, `tx.go` | The lock of B1 exists for transactions and is not cancellable today |
| `InTx` takes the lock whenever its context carries no transaction of the database, whatever else the context holds | `store/sqldb/tx.go`, read 2026-12-22 | A model hook that opens a transaction meets the lock its own query holds unless `InTx` knows the mark too (B1) |
| Bun v1.3.0 calls every model hook with the context the query runs with | Shown by A1 for each hook kind, 2026-12-22 | The mark of B1 reaches them |
| A query outside a transaction goes to the pinned transaction without the lock | `store/sqldb/raw.go` | A background goroutine reads an open savepoint's rows (B1) |
| Eleven places do I/O: `DB.Exec`, `DB.QueryRow`, `DB.Query`, the `Exec` of an insert, an update and a delete, and the select's `Scan`, `count`, `Exists`, `One` and `All` | `store/sqldb`, read 2026-12-18 | Where B1 takes the lock |
| `TxScope.WithTx` is one `context.WithValue` under a key of its scope | `store/tx.go` | The mark of B2 is a second value, written once per transaction and not per query |
| `store` imports `fault` and nothing else of the module | `modulePolicies` | `cache/` may import `store` without linking a third-party module |
| Work registered with `AfterCommit` runs with the context the outermost `InTx` was given | `store/sqldb/tx.go`, read 2026-12-18 | A `Set` or `Invalidate` after the commit is not skipped (D5) |
| `config.Live[T]` has `Load() T`, `OnChange(func(ctx, prev, next T) error)` and `config.Fixed(v)` | `config/live.go` | The lookup takes the same shape (C1, C4) |
| A component with `Start` or `Ready` that is unbuilt when the start phase begins is built by it | [ADR-024](../adr/024-lifecycle-components.md) | A lookup bound with `app.Provide` loads at start whether or not anything resolved it |
| Constructors run before any `Start`: resolving the controllers to register routes builds most of the graph | [ADR-024](../adr/024-lifecycle-components.md) | A constructor that calls `Load()` on a lookup reads the zero value, where `config.Live[T]` already holds its section (C4) |
| A database under `sqldb.WithOptionalStart` still gates readiness, and a worker gates it only when its registration sets a condition | `store/sqldb/db.go`, `internal/worker/component.go`, read 2026-12-22 | The two rules C2 and E3 follow |
| `websocket.Server` settles its logger in `Start`: its configured one, else `credo.Logger(ctx)`, with `module=websocket` | `websocket/server.go` | The lookup and the listener follow the same rule (C2, E3) |
| `PanicError` is `{Type reflect.Type, Phase PanicPhase, Value any, Stack string}`; `PanicPhase` is a string type, and the type's documentation names a constructor, `Start`, `Shutdown` and `Close` | `dierrors.go` | A package can build one with a phase of its own; the documentation widens (C5) |
| The framework recovers a panic of application code in a worker run, an observer, a reload callback and after-commit work | `internal/worker`, `observer.go`, `config/reload.go`, `store/sqldb/tx_aftercommit.go`, read 2026-12-18 | The rule of C5 is the existing one, applied to new goroutines |
| The rate limiter's default store is sharded and sweeps stale entries inline, with no goroutine | `middleware/ratelimit` | The model for the in-memory store (D1) |
| No production file of `store/sqldb` imports pgx; its `go.mod` requires pgx v5.13.0 for tests, and `TODO.md` plans to move the driver tests to a module of their own | `store/sqldb/go.mod`, `TODO.md` | The listener does not live in the `sqldb` module (E3) |
| The release workflow, the release gate, the CI jobs and the `Makefile` name two modules, the root and `store/sqldb` | `.github/workflows/release.yml`, `ci.yml`, `scripts/releasegate`, `Makefile` | A third module is infrastructure work of its own (E1) |
| A `time.Duration` field does not marshal under `encoding/json/v2` without `FormatDurationAsNano`; a nil slice and a nil map come back empty and not nil; a nil pointer is written as `null` and comes back nil | Go 1.27.3, measured 2026-12-18 | The codec's one option and two documented properties (D2, D8) |
| `reflect.DeepEqual` on two equal values of 5000 rows takes about 1.5 ms for a map and 1.0 ms for a slice; two reads of one row with a `time.Time` field are deeply equal on SQLite, PostgreSQL 16 and MySQL 8.0 | Go 1.27.3, measured 2026-12-18 and 2026-12-22 (A3) | The comparison of C4 costs less than the query beside it |
| A logger a component keeps from its `Start` context stays bound to that context | `TODO.md`, the item under the observability seams | The lookup and the listener keep theirs the same way; it is settled with the observability module, not here |

## Part A — Probes and decision record

The design was reviewed on paper. What a review cannot settle, and what would change the design if it came out otherwise, is three questions: whether a model hook deadlocks on the test database's lock, what the transaction mark costs, and what two reads of one row compare as on a real PostgreSQL and MySQL. The probes answer those before any surface is published.

**Decided:** the probes stop there. The lookup's loop, the loading read, the in-memory store and the listener's loop are not built here: their tests are the first work of the items that ship them (C2 to C5, D1 to D5), and the listener's probe opens Part E. Rejected: building each of them on the probe branch as well, which writes the core of Parts C and D twice and makes Parts B to D wait for the behaviour of a `LISTEN` connection none of them uses.

The branch is `spike/cache-and-lookups`, local and never merged. Its numbers go under the ignored `tmp/`. Nothing in it is kept except what A4 writes into the ADRs. A3 needs a PostgreSQL and a MySQL server.

- [x] **A1. The test database's lock.** The lock as a channel that holds one, taken at the eleven places and by the outermost `InTx`, with the context mark for a model hook. Tests: a goroutine that queries while an application transaction is open waits for it and sees only what it committed; a second `InTx` that waits ends when its context ends; a Bun model hook that queries through the proxies with the context it was given does not block on its own query, and neither does one that calls `InTx` with that context; a query that passes the outer context inside `InTx` waits, and the report names where the open transaction began.
  - **Decides:** whether Bun hands a model hook the query's own context for each hook kind (shown by a test); whether a hook that runs while rows are scanned can run a second query on the one connection, per driver, which decides what the documentation says and nothing in the lock; the threshold after which a waiter reports.
  - **Result** (2026-12-22; SQLite, PostgreSQL 16, MySQL 8.0): every hook receives the query's context, and no hook blocks on its own query, `InTx` included. With the mark left out of `InTx`, a hook that opens a transaction blocks for good, so B1 needs it there. A hook that runs while rows are scanned can query on SQLite and fails with `driver: bad connection` on the other two, with the lock and without it. On the old code the waiting query sees the open savepoint's row and the second `InTx` ignores its context.
  - **Correction to B1:** a report through `testing.TB` is not seen in the case it is for. A test that hangs until its timeout prints nothing written with `Logf` or `Errorf` unless it runs with `-v` (measured). The waiter fails with an error instead, which ends the test and needs no `testing.TB`. The mark became a lease that ends with the query, which also closes the case of a goroutine a hook leaves behind.

- [x] **A2. The transaction mark.** `WithTx` leaves a mark under a key that belongs to no scope, and a predicate reads it. Tests: true inside `InTx`, inside a nested one and inside a transaction a custom adapter put there through a `TxScope` of its own; false outside, for a nil context, and on a test database outside `InTx`. Benchmark: a transaction begun and committed, with and without the mark.
  - **Result** (2026-12-22): the tests pass, after-commit work included. A transaction gains one allocation of 48 bytes (24 to 25 on SQLite in memory) with no significant time difference (p = 0.566, n = 10); `WithTx` alone goes from 16 ns to 30 ns. A query is unchanged.

- [x] **A3. Two reads of one row.** On PostgreSQL and on MySQL, two reads through `sqldb` of one row with a timestamp column are deeply equal. The comparison rule of C4 assumes it, and only SQLite had shown it.
  - **Result** (2026-12-22): equal on both, on one pooled connection and on two, for a row with a timestamp, a nullable timestamp, a float and a JSON column.

- [x] **A4. Decision record.** One pull request, documents only, and this plan is added to the repository by it.
  - A new **ADR-025, Cache and Lookups**: the two features kept apart from the three that are out of scope (an HTTP response cache, a query cache inside `sqldb`, locks and sessions under the cache API); the lookup and the application cache as this plan's Parts C and D state them; the failure policy; the skip inside a transaction; the rule for a panic in application code on a goroutine the framework owns; where the package lives. Every rejected alternative is recorded with its reason. What a later item settles (the in-memory store's bound, D1) is added to it by that item.
  - **ADR-015**: the test database's lock and the transaction mark. The listener is recorded there by Part E.
  - **ADR-002**: `cache/` as a value the application builds and hands to the App, and a module per backend that links a third-party client.
  - The index of ADRs and of specs. `TODO.md` names the work: the `cache/` entry under Architecture Governance becomes this plan's entry, and the cache leaves the post-v1 list. **Decided:** the entry says that the plan is meant to land before v1.0.0 and blocks no tag, since leaving that list would otherwise read as joining the v1 gate. The roadmap's pub/sub and Redis entries are not changed here; they change with the plans that deliver them.
  - The probes' tables are in the pull request. The private notes of this design keep only what the later plans cover.
  - **Gate:** Parts B to E, E1 excepted, start when this pull request is approved. A finding of A1 to A3 that changes a Decided line below goes to the maintainer and is corrected in this plan first.
  - **Stops the plan:** the lock cannot be taken at the eleven places without a model hook deadlocking on its own query; a transaction gains more than one allocation from the mark; two reads of one row are not deeply equal on a supported database for a reason the loader cannot avoid. Each is a redesign of the item it belongs to before A4, not a reason to ship with the cost.

## Part B — The test database's lock and the transaction mark

Modules `store` and `store/sqldb`. Branch `fix/sqldb-test-database-lock`. This is a gap that exists today and does not depend on the cache: any goroutine that queries a test database while a transaction is open, a worker as much as a lookup's loop, reads the rows of an open savepoint, which production never shows it.

- [ ] **B1. A query outside a transaction takes its turn.**
  - **Goal:** on a test database a query outside a transaction waits for an open application transaction and sees only what that transaction committed, as on a database of its own. The lock is taken at the eleven places that do I/O, when the database is a test database, the query's connection was not set with `Conn`, and the context carries no transaction of this database. It is not taken around `Page` or `PageWithCount`, which run their queries through those places. `db.Conn(ctx)` stays outside the lock.
  - **Decided:** a query outside a transaction takes its turn on the same lock. Rejected: documenting the gap and leaving it.
  - **Decided:** the lock is a channel that holds one, so a waiter ends when its context ends. A place that takes the lock hands Bun a context that carries a mark of this database, and neither a query nor an `InTx` run with that context takes it again, so a model hook that queries or opens a transaction with the context it was given does not block on its own query. The mark ends with the query, so a goroutine a hook leaves behind takes its own turn. A waiter that has waited ten seconds fails with an error that names the call that waits and the call that holds the connection. Rejected: a `sync.Mutex` (a query that passes the outer context inside `InTx` then hangs until the test's timeout, ten minutes by default, with nothing to say why); a report through the `testing.TB` that `Begin` was given while the wait goes on (A1: it is not printed when the test times out).
  - **Break:** on a test database a query that passes the outer context inside `InTx` waits for the transaction that waits for it and fails after ten seconds, where today it joins the savepoint. Code that forgot the transaction's context is found by it. Code that passes the outer context on purpose, for a write that must outlive a rollback, cannot be tested under `sqldbtest.Begin`: one connection cannot stand for two. A second `InTx` that waits on a test database becomes cancellable.
  - **Check first:** A1's tests and its findings on model hooks; that production pays one comparison with nil and nothing else, with a benchmark of a select on a database of its own, before and after.
  - **Docs:** [ADR-015](../adr/015-data-access.md), store spec, `sqldbtest`'s package documentation (the limit of one connection, the wait and its error, a hook that queries while rows are scanned), testing guide with its compiled block in `store/sqldb`, data access guide.

- [ ] **B2. `store.InTransaction`.**
  - **Goal:** `TxScope.WithTx`, through which `sqldb` and every custom adapter put a transaction into a context, also leaves a mark that belongs to no scope. `func InTransaction(ctx context.Context) bool` (placeholder) reads it: true when the context carries a transaction of any scope, false for a nil context.
  - **Decided:** the mark lives in `store`, so a package that must know "is a transaction open" imports `store` and learns nothing of `sqldb`. Rejected: a predicate on `*sqldb.DB` that the application wires into each cache (the wiring is one line that is easy to leave out, and a cache built without it publishes uncommitted rows and reports nothing).
  - **Check first:** A2's tests and its benchmark; that `sqldbtest.Begin`, which holds its transaction in the database and not in a context, leaves the predicate false outside `InTx`.
  - **Docs:** ADR-015, store spec.

- [ ] **B3. Records.** CHANGELOG under `[Unreleased]`: **BREAKING** a query outside a transaction on a test database waits for an open transaction; Added `store.InTransaction`. A migration guide row for the break. `TODO.md`.

## Part C — The lookup

Root module, new package `cache/`. Branch `feat/cache-lookup`, after Part B.

- [ ] **C1. `cache.Lookup[T]`.**
  - **Goal:** `func NewLookup[T any](load func(context.Context) (T, error), cfg ...LookupConfig) *Lookup[T]`. `Load() T` returns the current value with one atomic load, and `Loaded() bool` tells a lookup that has not loaded from one whose value is the zero value. `FixedLookup(v)` is a lookup that never changes, for the unit test of a consumer: it has the same methods, its `Start`, `Ready`, `Shutdown`, `Invalidate` and `Refresh` do nothing, and its `Loaded()` is true whatever the value. The value `Load()` returns is shared with every other caller and is not modified.
  - **Decided:** the names `cache.Lookup[T]`, `NewLookup`, `FixedLookup`, `LookupConfig`, `Loaded`. Rejected: `cache.Snapshot[T]` (in the configuration's vocabulary a snapshot is the decoded value that never changes); `cache.Live[T]` with `cache.Fixed(v)` (beside `Cache[T]` in one package, `cache.Fixed` does not say what is fixed).
  - **Decided:** a package of its own, `cache/`, shared with the application cache of Part D, that links no third-party module. Rejected: `store/sqldb` (the loader is a function over a context, so the same type holds a lookup read from an HTTP API or a file); `app.Cache()` (by [ADR-002](../adr/002-code-acquisition-strategy.md#what-lives-in-the-root-package) a value the application builds and hands to the App lives in a package).
  - **Check first:** that `Load()` allocates nothing.
  - **Docs:** ADR-025, a new cache spec, a new caching guide, the package's `doc.go`.

- [ ] **C2. Lifecycle and logger.**
  - **Goal:** the lookup is a component, built by a constructor that takes what its loader reads from, so the start plan and the teardown order follow from the dependency. `Start` runs the first load, and a failed first load fails the start unless the lookup is configured otherwise (placeholder: `LookupConfig.OptionalStart`). The refresh loop's context is `context.WithoutCancel` of the `Start` context under a cancellation the component owns, so code the loader calls finds the App's logger. A refresh that fails keeps the value it had and is logged at Error once per failure sequence. `Ready` reports the lookup not ready while it has never loaded, and when its last successful load is older than a configured age, when the application sets one (placeholder: `LookupConfig.UnreadyAfterLoadAge`). `Shutdown` cancels the loop's context and waits for a load in flight.
  - **Decided:** the logger is `LookupConfig.Logger`, else `credo.Logger(ctx)` of `Start`, with `module=cache`, the rule for a framework module whose value is built outside the App and started by it. `cache/` therefore imports the root package. Rejected: a `Logger` field alone, which keeps the package free of the root as `httpclient` is (`httpclient` is not a component the App starts).
  - **Decided:** after an optional start whose first load failed, the lookup gates readiness until it has loaded, as a database under `sqldb.WithOptionalStart` does; `credo.OptionalReadiness()` at its registration turns the gate off. Rejected: gating only on the configured age (a replica that has never loaded would serve requests from a zero value and report itself ready).
  - **Decided:** a load has a time limit (placeholder: `LookupConfig.LoadTimeout`; a zero field selects a default of 30 seconds, a negative one panics), the first load in `Start` included. The load's context carries it, and a load that ends by it is a failed load. Loads are serial, so without it one query that never returns stops every later refresh and reports nothing. The limit is cooperative: a loader that ignores its context still holds the loop, and the documentation says so.
  - **Check first:** that a lookup bound with `app.Provide` and resolved by nothing is built and loaded by the start walk; that a record the loop writes carries `component` and `module`.
  - **Tests first:** a lookup whose optional first load failed is not ready until a load succeeds; a loader that waits on its context fails at the limit, and the next load runs.
  - **Docs:** ADR-025, cache spec.

- [ ] **C3. Refresh and retry.**
  - **Goal:** three triggers. The interval, with jitter: a zero `Interval` selects `cache.DefaultLookupInterval`, and turning the interval off takes `DisableInterval`. `Invalidate()`, which wakes the loop and returns at once. And `Refresh(ctx) error`, which wakes the loop and waits for a load that began after the call. Neither runs the loader: every load runs on the loop, serially, on the component's own context. A load that fails is tried again without waiting for a trigger.
  - **Decided:** the default interval is one minute; `DisableInterval` is the name; `Refresh` on a lookup that was never started returns an error at once that names the remedy. Rejected: a zero `Interval` as "no interval" (a forgotten field would remove the one trigger that covers a change made outside the application).
  - **Decided:** the generation rule. The loop counts its loads; `Invalidate()` leaves a signal in a channel that holds one; `Refresh` reads the count at the call and waits until the load after it has ended, and returns that load's error, the context's error when it ends first, or an error when the lookup shuts down. The jitter is uniform within a tenth of the interval either way. Rejected: running the loader inside `Invalidate()` or `Refresh(ctx)` (a loader on a caller's context could publish the rows of an open transaction to every reader, and two loads side by side could finish in the wrong order).
  - **Decided:** the retry. After a failed load the loop loads again after a wait that backs off with jitter, by the formula and the default bounds of a continuous worker's restart (3 seconds to one minute), until a load succeeds. A trigger that arrives during the wait ends it. It holds with the interval turned off and after an optional start whose first load failed, and the failures of one sequence are logged once (C2). The bounds are not configurable in this plan. Rejected: waiting for the next trigger (the load that failed has used up the `Invalidate()` that asked for it, so one dropped connection leaves the value stale for the whole interval, and for good on a lookup that reloads only on a signal).
  - **Decided:** `Refresh` with a context that carries a transaction (`store.InTransaction`, B2) returns an error at once that names `db.AfterCommit`. The load it would wait for runs on another connection and cannot see the uncommitted write, and on a test database that load waits for the transaction that waits for it. The mark is coarse, as in D5: a transaction of any scope is refused.
  - **Tests first:** `Refresh` returns only after a load that began after the call; any number of `Invalidate` calls during a load make one more load; `Refresh` on a lookup that was never started, and `Refresh` inside a transaction, return an error at once; `Refresh` returns when the lookup shuts down while it waits; a load that fails after an `Invalidate` is tried again with the interval turned off; an `Invalidate` during the wait loads at once.
  - **Docs:** cache spec, caching guide (`Invalidate` through `db.AfterCommit`; `Refresh` after the commit).

- [ ] **C4. `OnChange`, and a load that changes nothing.**
  - **Goal:** `OnChange(func(ctx context.Context, prev, next T) error)` keeps derived state in step with the value, the first one included. A loaded value that is `reflect.DeepEqual` to the published one replaces nothing and runs no callback; the load still succeeded, so the age `Ready` measures follows the load. A value that holds a non-nil func is always replaced.
  - **Decided:** the rule of `config.Live[T]` for a load that returns an equal value.
  - **Decided:** the first load that succeeds is a change and runs the callbacks registered by then, with the zero value as `prev`, whatever it returns and whether it ran in `Start` or after an optional start that failed; the comparison applies only once a load has succeeded. A callback registered later does not run for it. A consumer therefore registers its callback and then builds from `Load()` when `Loaded()` is true, which is right whether it was built before the start phase or by it. Rejected: running no callback for the first load in `Start`, the literal copy of `config.Live[T]` (a section has its value when a constructor runs and a lookup does not, so a service that derives state in its constructor derives it from the zero value and keeps it until the table changes; only a consumer with a `Start` of its own could avoid it).
  - **Decided:** a callback that fails or panics on the first load in `Start` fails the start, or is logged under an optional start. After the start it is logged (C5). Derived state that could not be built once is a start that did not finish, not a missed update.
  - **Decided:** no `Equal` field in `LookupConfig` in this plan: it is additive, and neither the measured cost nor a `time.Time` field asks for it.
  - **Check first:** A3's finding on PostgreSQL and MySQL.
  - **Tests first:** the first load runs a registered callback once, an empty result included; a load deeply equal to the published value replaces nothing and runs no callback; a callback registered after the first load runs on the next change only; a callback that fails in `Start` fails the start.
  - The documentation states the rule the comparison depends on: what the loader returns depends on the data alone. A loader that stamps its own clock into the value replaces it on every load, and so may one that returns a slice from a query without `ORDER BY`, since a database returns those rows in any order.
  - **Docs:** cache spec, caching guide.

- [ ] **C5. A loader or a callback that panics.**
  - **Goal:** a panic in application code on a goroutine the framework owns is recovered and is that call's failure. A loader that panics is a failed load: the published value stays, the failure is logged at Error with the panic's value and its stack and counts in a failure sequence, `Refresh` returns it, and the first load fails the start with it. A callback that panics or returns an error does not undo the replacement; it is logged, and the callbacks after it still run. On the first load in `Start` it also fails the start (C4).
  - **Decided:** the error is a `*credo.PanicError` with a phase `cache/` defines; `PanicPhase` is a string type, so the root package gains no name, and the type's documentation widens from a constructor and a component's calls to a call a framework package makes on application code. Rejected: an error type of `cache/` (an application would match two types for one event); leaving the panic alone (the App starts the lookup, and what the App starts does not end the process).
  - **Check first:** what the error's text reads as for a loader, since `PanicError.Type` is documented as a registered type; that a `LifecycleError` entry of a failed start carries it.
  - **Tests first:** a loader that panics in `Start` and in a refresh; a callback that panics between two that do not; a loader that ends its goroutine with `runtime.Goexit`, as a test's `t.Fatal` does, neither stops the loop nor leaves `Refresh` waiting.
  - **Docs:** ADR-025, [ADR-022](../adr/022-bootstrap-and-di-ownership.md), [ADR-024](../adr/024-lifecycle-components.md) and the container spec where they describe `PanicError`, `doc.go` ("Panics and Errors").

- [ ] **C6. Tests under `sqldbtest`, and the guide.** The lookup's own suite includes an open `InTx` under `sqldbtest.Begin` and a refresh that runs beside it, which B1 makes behave as production does. The testing guide gains a lookup's test with its compiled block: `FixedLookup` for a consumer's unit test, and `Refresh` after `InTx` has returned for a test that writes and then reads through the lookup. The caching guide states the two contracts of a lookup, bounded staleness and the shared value, and its limit: a few thousand rows.

- [ ] **C7. Records.** CHANGELOG under `[Unreleased]`: Added `cache.Lookup[T]` with its constructor, config and fixed form. `TODO.md`. README: the package in the feature list and the maturity table.

## Part D — The application cache

Package `cache/` and new package `cache/cachetest`. Branch `feat/cache-store`, after Part C.

- [ ] **D1. `cache.Store` and the in-memory store.**
  - **Goal:** the byte-level contract a backend implements: `Get(ctx, key) ([]byte, bool, error)`, `Set(ctx, key, value, ttl) error`, `Delete(ctx, key) error`. A miss is `(nil, false, nil)`. The in-memory store is the default, the test backend and the single-replica backend: bounded, with a TTL per entry, swept inline so that it runs no goroutine and is not a component, and it never shares the bytes it holds with a caller. It has `Clear()`, which `Store` does not: one replica must not empty a store the others share.
  - **Decided:** the name `cache.Store`.
  - **Decided:** `Store` has no delete by prefix (it is a scan of the whole keyspace on a networked backend, not atomic, and every backend would have to implement it). A SQL store and a Memcached store are not built.
  - **Open:** what the in-memory store's bound counts and what a write does at it, settled here before the store is written and recorded in ADR-025, and the names of its constructor and config. Proposed as the starting point: the bound is in bytes, since the store holds bytes and knows its size exactly; a zero field selects a default; at the bound a write removes the expired entries of its shard, then evicts by sampling a few entries and removing the one nearest its expiry, so that a read keeps no bookkeeping. The alternatives a benchmark weighs: a bound in entries; refusing the write; an LRU list that every read updates.
  - **Check first:** the rate limiter's sharded store as the model for the sweep.
  - **Docs:** ADR-025, cache spec.

- [ ] **D2. `cache.Cache[T]`.**
  - **Goal:** `func New[T any](store Store, name string, ttl time.Duration, cfg ...Config) *Cache[T]` with `Get`, `Set` and `Delete`. The typed view owns the codec, the key prefix and the TTL. The name is the key prefix and the attribute that names the cache in a record and in a counter.
  - **Decided:** the names `cache.Cache[T]`, `cache.New[T]`, `cache.Config`; a store key is `name + ":" + key`, and an empty name or a name that contains `:` panics; a non-positive TTL panics, and the cache offers no entry that never expires; the codec is `encoding/json/v2`. Rejected: a `Config.TTL` field whose zero is an error (a field that must be set is a parameter).
  - **Decided:** the codec's one option is `FormatDurationAsNano(true)`, without which a `time.Duration` field neither marshals nor unmarshals; `Deterministic(true)` is left out, since the only reader of the bytes is the same codec. The cache exposes no JSON options, and a `Codec[T]` interface is not in this plan. The in-memory store encodes like every other backend, so no caller holds a pointer another mutates and a value behaves the same on every backend.
  - **Check first:** that two caches that share a store and differ in name never read each other's keys; the round trip of a nil slice, a nil map and a nil pointer.
  - **Measures:** the cost of a hit, as a table: the in-memory store with its decode against a typed map behind a lock, for a small struct, a struct of about 1 KiB and a slice of 100 structs. D8 publishes it.
  - **Docs:** ADR-025, cache spec, caching guide (which of the two to pick; what survives JSON).

- [ ] **D3. `GetOrLoad`, and a key invalidated while it loads.**
  - **Goal:** `GetOrLoad(ctx, key, load func(context.Context) (T, error)) (T, error)`. Callers that miss the same key while a load runs wait for that load. The shared load runs on a context detached from the cancellation of any one caller and is cancelled when the number of waiters reaches zero; a caller whose context ends leaves with its error, and a caller that arrives after the count reached zero starts a new load. The load's context carries the values of the caller that started it, and the documentation says that a loader must not depend on a value that differs between callers. An error from the loader stores nothing. A `Delete` or a `Set` of a key ends the reuse of a load of that key already in flight: the callers that wait for it get its value, the store does not keep it, and a caller that arrives afterwards starts a new load.
  - **Decided:** the waiter count. Rejected: sharing the first caller's context (one client that disconnects fails every waiter); `context.WithoutCancel` with a load timeout (a lone miss keeps its query running after its client has gone). A loader that panics is recovered by the rule of C5 and returned to every waiter as the error of C5; nothing is stored, the next call starts a new load, and the recovery covers the write to the store after the load.
  - **Decided:** the invalidation of a load in flight. A read can load the old row, a writer commit and call `Delete`, and the read then store what it loaded, so the entry the writer dropped comes back for its whole TTL; and the writer's own next read can join that load. `Delete` and `Set` therefore mark the load in flight before they reach the store. The load checks the mark before its write and again after it, and deletes what it wrote when the mark came in between: a delete that also removes a newer value costs one miss. Rejected: documenting the race for one replica as well (`GetOrLoad` already keeps the loads in flight, so the check adds no state of its own).
  - It holds inside one `Cache[T]`. A load on another replica, and one in flight when the in-memory store's `Clear()` runs, can still store the old value; the TTL bounds both, and the documentation says so. Closing it across replicas takes a version or a lease in the backend, which `Store` does not have.
  - **Tests first:** a waiter whose context ends leaves with its error and the others get the value; the load is cancelled when the last waiter leaves, and a caller that arrives then starts a new load; a loader that panics, or ends its goroutine with `runtime.Goexit`, reaches every waiter as an error and stores nothing; a `Delete` during a load, and one during the load's own write, leave no entry; a caller after that `Delete` does not get the old value; a `Set` during a load is not overwritten by it.
  - **Docs:** cache spec, caching guide.

- [ ] **D4. The failure policy.**
  - **Goal:** in `GetOrLoad` three failures are a miss, after which the loader runs and its value is returned: the store fails on the read, the stored bytes do not decode, the store fails on the write after the load. `Get`, `Set` and `Delete` return the error to the caller. When a store operation fails on a context that has ended, `GetOrLoad` returns the context's error, runs no loader and counts no store failure.
  - **Decided:** `GetOrLoad` fails open, with the caller's own cancellation excepted. Rejected: returning the backend's error from `GetOrLoad` (the outage of an optimization becomes the application's 500s).
  - **Decided:** a store failure is not logged per call; it is logged when the store begins to fail and when it recovers, and a decode failure when a cache first meets one after a success. The store has recovered at the first success after a minute without a failure, and that record carries the number of failures of the sequence, so a backend that fails one call in a hundred is one sequence and not two records for each failure. Decode failures follow the same minute. The logger is `Config.Logger`, else `credo.Logger(ctx)` of the call that observed the change, with `module=cache` and the cache's name. No switch makes `GetOrLoad` fail closed in this plan; an application that must not run its loader during an outage writes that flow with `Get` and `Set`.
  - **Tests first:** the three failures that are a miss; a store error on a context that has ended returns the context's error and counts nothing; a store that alternates failures and successes writes one record.
  - **Check first:** that a record written through `credo.Logger(ctx)` of a request carries that request's `request_id`, which is wanted here.
  - **Docs:** ADR-025, cache spec, caching guide (during an outage every read reaches the loader; a slow backend is worse than a dead one, and the store's operation timeout bounds it).

- [ ] **D5. Inside a transaction the cache is skipped.**
  - **Goal:** when `store.InTransaction(ctx)` is true, `GetOrLoad` runs the loader on the caller's context, neither reads nor writes the store and joins no shared load; `Get` reports a miss, and `Set` writes nothing and returns an error that says so (placeholder: `cache.ErrInTransaction`). `Delete` is not skipped: inside a transaction a delete is neither safe to drop nor safe to run, and the documented answer stays `db.AfterCommit`.
  - **Decided:** the skip is the default, and turning it off takes an explicit field. Rejected: a predicate the application passes; a warning in debug mode in place of the skip.
  - **Decided:** the error of `Set`, whose text names `db.AfterCommit`. A `Set` that is dropped leaves the old value in place, and after the commit every reader gets it until its TTL ends. A `Get` that misses and a `GetOrLoad` that loads leave nothing wrong behind, so they stay silent. Rejected: a `Set` that writes nothing and returns nil. The cost falls on a flow that calls `Get`, loads and calls `Set` by hand inside a transaction: it meets the error and either ignores it or moves the `Set` after the commit.
  - **Decided:** the field is `Config.DisableTransactionSkip` (placeholder), for a cache whose loader reads nothing the transaction can change. The mark is coarse: a transaction of any scope skips every cache, and the cost is a loader call that `Stats()` shows.
  - **Check first:** B2; that a `Set` in after-commit work reaches the store; that a cache call on a test database outside `InTx` is not skipped.
  - **Docs:** ADR-025, cache spec, caching guide, data access guide.

- [ ] **D6. `Stats()`.**
  - **Goal:** a snapshot of the cache's counters: hits, misses, loads, load errors, store errors, decode errors and skipped calls (field names are placeholders). A skipped call is counted as skipped, neither as a hit nor as a miss, and a `Set` refused inside a transaction is one. Bytes that do not decode count as a miss and in their own counter, not among the store errors.
  - **Decided:** the counters are the seam for metrics. A cache that took a `metric.MeterProvider` would bring the OpenTelemetry API into the root module's `go.mod`; with `Stats()` an exporter reads the counters from its own side, as it reads `Workers().Snapshot()`.
  - **Check first:** that the counters cost a few atomic increments per call, with a benchmark of a hit before and after.
  - **Docs:** cache spec.

- [ ] **D7. `cache/cachetest`.**
  - **Goal:** two things the plan's own tests need. A conformance suite for `Store` (placeholder: `cachetest.TestStore(t, newStore)`): a miss is `(nil, false, nil)`, a write is read back and overwritten, a delete of an absent key succeeds, an entry is gone after its TTL, the bytes a read returns are not shared with the store, and the store is safe for concurrent use. And a store that fails on demand (placeholder: `cachetest.NewFaultStore(inner)`): it returns a given error from `Get`, `Set` or `Delete`, delays a call and counts the calls. The in-memory store runs the suite, and so does a store an application writes.
  - **Decided:** the package exists and is named `cachetest`, as `sqldbtest` is.
  - **Decided:** what it holds. It holds no fake store (the in-memory store is the test backend) and no fixed lookup (`cache.FixedLookup` stays in the package it serves).
  - **Check first:** how the suite waits for a TTL without a real sleep on a store that reads the clock itself.
  - **Docs:** cache spec, testing guide with its compiled block.

- [ ] **D8. The guide and the measured cost.** The caching guide states, with the number D2 measured, what a hit on the in-memory store costs, and that a set small enough to hold whole is a lookup, which decodes nothing. It shows the patterns the first scope does by hand: a version in the key to drop a group of entries at once, with its three conditions; a `Cache[*T]` whose loader returns a nil pointer to cache an absent record; a second view with a short TTL for an absence that should expire sooner; `Delete` through `db.AfterCommit`.

- [ ] **D9. Records.** CHANGELOG under `[Unreleased]`: Added `cache.Store`, the in-memory store, `cache.Cache[T]` and `cache/cachetest`. `TODO.md`. README.

## Part E — The `LISTEN` listener

A new module that links pgx (placeholder: `store/pgnotify`). Branch `feat/pg-listen`, after Part D: its guide uses the cache's `Delete` and the in-memory store's `Clear()`. E1 is a branch and a pull request of its own.

- [ ] **E1. Room for a third module.** Branch `ci/module-list`.
  - **Goal:** the release workflow, the release gate, the CI jobs (tests, the linter, `go mod tidy`), CodeQL, the vulnerability check, the `Makefile` and the architecture test read the repository's modules from one list each, so that a further module, tagged in lockstep with the root, is a line. No module is added here.
  - **Decided:** a pull request of its own that waits for nothing in this plan. The observability module needs the same change and has a plan beside this one, so whichever plan reaches it first delivers it, and the other finds it done. Rejected: leaving it inside the listener's pull request (two plans would then change the release workflow at the same time).
  - **Check first:** every place that names `store/sqldb` as the second module (`rg`), so that none is missed; that the release workflow's recovery path, which re-verifies an existing pair of tags, holds for a list.
  - **Docs:** CONTRIBUTING (the module list and the releasing section).

- [ ] **E2. The listener's loop, probed.** On a local branch that is never merged: one `*pgx.Conn` outside any pool, `LISTEN` on two channels, `WaitForNotification` in a loop. Tests against a real PostgreSQL: a notification reaches its handler with its payload, in order; a connection the server terminates is reopened and the channels are listened to again; the callback of E3 runs after each time listening is established; `Shutdown` returns while the loop waits for a notification; a handler that panics is logged and the next notification is handled.
  - **Decides:** the reconnection backoff's bounds; what `Start` does when the first connection fails; how a channel name is quoted.
  - **Gate:** the findings and the listener's section of ADR-015 (a signal source with a contract of its own that states at-most-once) go to the maintainer before E3 is written.

- [ ] **E3. The listener.**
  - **Goal:** a component that holds one `*pgx.Conn` it opens itself, listens on the channels it was given and reopens the connection when it drops. It is an ingress component, declared by its type as `websocket.Server` declares it: it starts after the lookups and caches its handlers call and stops before them. Its logger is settled as the lookup's is, with `module` set to the package's name; a lost connection is logged once per sequence, and so is its return.
  - **Decided:** a module of its own. Rejected: a package of the `sqldb` module (it would make pgx a production requirement of that module, which the roadmap plans to remove from its graph); a package of the root module (the root `go.mod` would require pgx and what it brings); a connection held out of the database's pool (it takes one connection of `MaxOpen` for good and meets `MaxLifetime`, which exists to close it).
  - **Open:** the module's name, which is its import path, settled before the module is added. `store/` is where an application finds what connects to its database; against it, the listener stores nothing.
  - **Decided:** a listener that is not listening does not gate readiness unless its configuration says so (placeholder: `UnreadyWhenDisconnected`), as a worker gates only on a condition its registration sets. The interval and the TTL cover what it misses, and one lost connection is often lost on every replica at once, so a gate would take all of them out of rotation for a signal the application can do without. Rejected: gating by default and leaving `credo.OptionalReadiness()` to the application.
  - **Decided:** the dependency has one direction: the listener knows the lookups, never the reverse, since a lookup that took the listener would be an internal component that depends on an ingress one. Reconnection backs off with jitter between two bounds, as a continuous worker's restart does.
  - **Decided:** the listener calls a callback each time listening is established, the first time included. A notification sent between a lookup's first load and the moment the listener listens is lost like one sent while the connection was down, and only a whole resynchronisation covers either. Rejected: the callback after a reconnection only (the first window stays open until the interval or a TTL closes it).
  - **Check first:** E2's tests and decisions; that the CI jobs give the module a real PostgreSQL.
  - **Docs:** ADR-015, ADR-002, ADR-024 (the types that declare the ingress tier), a spec of its own or the store spec, data access guide, the compatibility table in CONTRIBUTING, `NOTICES`.

- [ ] **E4. Handlers.**
  - **Goal:** a handler per channel that receives the payload (placeholder: `func(ctx context.Context, payload string)`), registered before `Start`. Handlers run one at a time, in the order of arrival, on a context derived from the `Start` context; a slow handler delays the notifications behind it, so long work is handed off. A handler or a callback that panics is logged at Error with its stack, by the rule of C5, and the listener goes on.
  - **Decided:** it is the listener's own narrow API and not a pub/sub contract, and its documentation states at-most-once. Whether a pub/sub backend is built on it is decided by the pub/sub plan.
  - **Check first:** E2's tests; that a registration after `Start` panics, as registration misuse does.
  - **Docs:** the listener's spec, caching guide.

- [ ] **E5. The guide.** The caching guide gains "invalidation across replicas": a handler that calls `Invalidate()`, a handler that reads the payload and deletes one key of a cache on the in-memory store, and the callback that invalidates every lookup and calls the in-memory store's `Clear()`. It states the limits: at-most-once, one connection outside the pool, no PgBouncer in transaction pooling mode, PostgreSQL only, a payload of 8000 bytes by default, and a cache load in flight during `Clear()` (D3).

- [ ] **E6. Records.** CHANGELOG under `[Unreleased]`: Added the listener module. `TODO.md`. README. The plan is deleted when the last pull request lands.

## Out of scope

- **Tracing and metrics.** The observability module has a plan of its own. This plan links nothing of OpenTelemetry: a span per cache call comes from a wrapper of `cache.Store`, and the metrics from `Stats()`, both on the module's side.
- **Pub/sub and the Valkey module.** Each has a plan of its own. The Valkey cache store runs `cachetest.TestStore`, and the operation timeout the failure policy relies on belongs to the Valkey component.
- **An HTTP response cache and a query cache inside `sqldb`.** Rejected, and A4 records each with its reason.
- **Deferred, each additive:** a version or a lease that closes the stale write across replicas; configurable bounds for the lookup's retry; tags; a two-tier cache; a lock across processes against a stampede; stale-while-revalidate; a circuit breaker on the store side; a cached absence and a TTL per call as API; a switch that makes `GetOrLoad` fail closed; `Codec[T]`; an `Equal` field for the lookup; a cheap change probe that skips a reload; a predicate over the context beside the transaction skip; a SQL store.
- **The outbox.** `db.AfterCommit` is documented as in-memory and not durable, and that is enough for an invalidation.
