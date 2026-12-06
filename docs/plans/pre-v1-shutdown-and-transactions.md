# Pre-v1 Shutdown, Disconnects and Transactions

This plan comes from a comparison with Laravel Go (2026-12-06), which has nothing to take architecturally but shows two gaps in Credo's request path and ready answers to three design questions in `TODO.md`. Every item below was checked against Credo's code; the two request-path defects were confirmed by a probe through the real pipeline (2026-12-06). It covers two deliveries:

- **Part A**: behavior fixes — a drain deadline that never reaches the handlers, a client disconnect logged as a server failure, an outbound retry that ignores `Retry-After`, a duplicate-route panic that does not say where the first route was registered — and the observability design inputs as `TODO.md` notes.
- **Part B**: new `store/sqldb` API that answers the open design questions of `TODO.md` — a retrying transaction, work run after the commit, and a test database that never commits.

The two parts are independent; Part B's items depend on one another in order. Each part is one branch and one pull request, with one commit per item, branched from `main` once the open pre-v1 pull requests have merged, since Part A changes files they change (`lifecycle_manager.go`, `errors.go`, `executor.go`, `mux.go`). Everything lands under the CHANGELOG's `[Unreleased]` heading and cuts no release ([CONTRIBUTING](../../CONTRIBUTING.md#releasing)). When the last part lands, what remains of this plan is folded into the ADRs, the specs and `TODO.md`, and this file is deleted.

Progress is tracked by the boxes below.

**Rules for every item.**

- An item's **Decided** line states a choice with the alternative it rejects; the ADR the item names records both.
- An item's **Check first** line names what is read or probed before the change is written. A finding that contradicts the item stops the item, and the plan is corrected before the code.
- A break gets a CHANGELOG entry under its own **BREAKING** heading in the short form ([CONTRIBUTING](../../CONTRIBUTING.md#changelog-and-release-notes)) and a row in the Unreleased section of the [migration guide](../guides/pre-v1-migration.md).
- An item updates the ADR and spec it names, the guides and `examples/` that use the changed API, and the quick reference in `CLAUDE.md` and `AGENTS.md`.
- Every error, panic and log record an item adds or changes names what failed and the remedy, and the test that triggers it asserts both.
- Every test is shown failing on the old code first.
- Every commit passes `go vet`, `gofmt`, the CI linter configuration and `go test -race` over the root module, and over `store/sqldb` in its own module when the item touches `store`.
- An item that touches the request path carries a benchstat table in the pull request ([CONTRIBUTING](../../CONTRIBUTING.md#performance-changes)).

## Part A: Request path and diagnostics

- [x] **A1. The drain deadline ends the requests still running.**
  - **Problem:** `drainHTTPServers` calls `srv.Shutdown(ctx)` and nothing more. When the deadline passes, `Shutdown` returns `context deadline exceeded`, but the requests still running keep their contexts and their connections: a handler waiting on its context is never told (probe: `WithShutdownTimeout(300ms)`, `ServeContext` returned after 300 ms, the handler's context was not cancelled within 3 s). It holds its transaction and its locks until the process exits, and the internal tier, whose budget is already spent, stops nothing under it, so nothing is torn down in order.
  - **Fix:** the managed servers (`Run`, `RunContext`, `ServeContext`, and the redirect server) get a base context the App can cancel. At the drain deadline the App cancels it with the cause `credo.ErrShutdownDeadline`, waits a fixed grace (one second) for handlers to return, then calls `Close` on the servers that have not stopped. A handler that returns an error caused by the cancellation before its response is committed renders 503 with the code `shutting_down` (`CodeShuttingDown`); a committed response is left as the handler wrote it. The cancelled requests are counted in the drain's error.
  - **Decided:** *cancel at the deadline, then close.* Cancelling tells a handler to roll back and return; `Close` ends what ignores its context. Rejected: `Close` alone at the deadline, which drops the connections under handlers that still run; cancelling every request when the drain begins, which ends requests that would have completed within the budget the deadline grants them. The grace is a constant, not an option: an option would be a second deadline inside the first.
  - **Break:** a request that outlived the drain deadline ran to its end; it now sees its context cancelled and, uncommitted, answers 503.
  - **Check first:** `WithHTTPServer` may set `BaseContext` or `ConnContext`: the App's base context must wrap the one the callback set, so the order of the re-imposed fields after the callback is read first. Whether `Run`'s second signal (force kill) already closes the servers, and how the grace counts against `WithShutdownTimeout` and an explicit `Shutdown(ctx)`'s deadline. An App served by an external `http.Server` through `ServeHTTP` is out of scope (owner-drained, ADR-006).
  - **Tests:** a handler waiting on its context at the deadline sees it cancelled with `ErrShutdownDeadline` and the response is 503 `shutting_down`; a handler that ignores its context has its connection closed after the grace; a `BaseContext` set through `WithHTTPServer` still reaches the handler's context; a request that completes within the budget is untouched.
  - **Docs:** ADR-006 (the drain at its deadline), the lifecycle spec (drain steps), the error-handling guide (the new code); CHANGELOG under Fixed and under its **BREAKING** heading.

- [x] **A2. A client that disconnects is not a server failure.**
  - **Problem:** when the client goes away, the request's context is cancelled, the handler returns `context.Canceled`, and `classifyError` has no branch for it: the error pipeline logs `credo: unhandled error status=500` at Error and the access record is written at Error with status 500 (probe). Every disconnect raises an alarm, and the 500 is written to a connection nobody reads.
  - **Fix:** an error that is `context.Canceled` while the request's own context is done with a cause other than the App's shutdown is classified as 499 with the code `client_closed_request` (`CodeClientClosedRequest`). No body is written, the error pipeline writes no record for it, and the access record is written at Info. `Exchange.Status` is 499 and `Exchange.ErrorCode` is the code, so an observer can count disconnects.
  - **Decided:** *499 with a code of its own, logged at Info.* The status is the convention proxies and load balancers already use, and nothing on the server failed. Rejected: 500 kept with a lower log level, which still reports a server error to every metric built on the status; dropping the access record, which hides the request from the one record of it; classifying every `context.Canceled`, which would also turn an application's own cancellation (an `errgroup` that cancels its siblings) into a client disconnect — hence the check of the request's own context.
  - **Break:** a disconnect recorded as 500 at Error is now 499 at Info.
  - **Check first:** how net/http cancels the request context when the connection closes (its error and cause on Go 1.27), so the shutdown cause of A1 and a disconnect are told apart; how `middleware.Timeout`'s own deadline (`DeadlineExceeded`, unaffected) and `sqldb`'s cancellation mapping (`errors.go:37`, kept as an application cancellation) reach the pipeline; the status-to-level function in `internal/observe`, which takes the 499 exception.
  - **Tests:** a client that cancels while the handler returns `c.Context().Err()` yields 499 `client_closed_request`, no Error record, an Info access record; a handler that returns `context.Canceled` from a context of its own while the request's is live is still a 500; a store error wrapping the cancellation is classified the same way.
  - **Docs:** ADR-009 (the classification order gains the row), the error-handling guide, the HTTP features spec (the access record's level); CHANGELOG under Fixed and under its **BREAKING** heading. A benchstat table for an error response.

- [x] **A3. `httpclient` waits as `Retry-After` asks on a 503.**
  - **Problem:** the retry transport never reads `Retry-After`: a 503 that names its wait is retried after the jittered backoff, usually sooner than the server asked, and the retry is spent.
  - **Fix:** when a 503 is retried and carries `Retry-After` (seconds or an HTTP date), the wait is that value when it fits within `MaxDelay`; a longer one is not waited for, and the response is returned as the last one, as an exhausted retry returns it today. A 429 is still not retried by `DefaultRetryIf`, and a custom `RetryIf` that retries one gets the same wait.
  - **Decided:** *honor it within the configured bound.* Rejected: honoring any value, which lets a server hold a request for as long as it names; ignoring it, which retries before the server is back.
  - **Break:** none; a retried 503 may wait longer within `MaxDelay`.
  - **Check first:** the request's context deadline cuts the wait as the backoff's does; the logging transport records the wait.
  - **Tests:** a 503 with `Retry-After: 1` and `MaxDelay` 2 s waits about a second; with `Retry-After: 10` it returns the 503 without waiting; an HTTP-date form; a 429 with `Retry-After` and `DefaultRetryIf` is not retried.
  - **Docs:** the httpclient spec; CHANGELOG under Changed.

- [x] **A4. A route conflict names where both routes were registered.**
  - **Problem:** the duplicate-route panic names both registration sites (a plain, group, host, static or mount route alike), but the other registration panics do not: a second regex matcher at one level, a parameter that ends at another delimiter, and a route name given twice name the routes and never where they were registered; in an App whose routes are registered across modules the reader has to search for them.
  - **Fix:** the radix tree's conflict error carries an endpoint of the route it conflicts with, so the panic names where each of the two routes was registered; a route records where it was named, and the name panic names the route that has the name and both sites.
  - **Decided:** *record the site at registration.* It is a cold path and adds nothing to a request. Rejected: recording it only in debug mode, since the panic happens in production builds too.
  - **Break:** none.
  - **Tests:** a second regex matcher and a parameter ending at another delimiter (either order), registered in two functions, panic naming both file:line sites; a name given twice panics naming the route that has it and both sites.
  - **Docs:** the router spec where it quotes the messages.
- [ ] **A5. Observability design inputs.**
  - **Fix:** `TODO.md`, Phase 3.5, gains the inputs: the span list (request, command, job attempt, background work, outbound HTTP, SQL with literals masked as `?`, cache, mail); a log record emitted inside a span becomes a span event; `trace_id` and `span_id` in JSON log records; job options read when the job runs, which joins the pubsub design input on the same point.
  - **Docs:** `TODO.md` only.

## Part B: Transactions in `store/sqldb`

- [ ] **B1. A retrying transaction.**
  - **Problem:** `ErrDeadlock` and `ErrSerialization` tell a caller the transaction may be run again, and nothing runs it again (`TODO.md`, design question).
  - **Fix:** `db.InTxRetry(ctx, sqldb.RetryConfig{Attempts, MinDelay, MaxDelay}, fn)` runs `fn` in a transaction and runs it again, after a jittered delay, when it fails with `ErrDeadlock` or `ErrSerialization`, up to `Attempts` (zero: 3). It stops at the context's cancellation. Inside an outer transaction it runs once, as a savepoint, and returns the error to the outermost call, which is the one that can retry: a deadlock aborts the whole transaction on MySQL.
  - **Decided:** *the two retryable kinds only, the outermost transaction only.* Rejected: `ErrTimeout`, which also covers a statement timeout that a retry repeats; retrying a savepoint, which the database has already rolled back with its transaction.
  - **Break:** none.
  - **Check first:** the config-struct convention (a zero field selects its default) and the name beside `InTx`/`InTxWith`; whether `sql.TxOptions` need a retrying form too.
  - **Tests:** SQLite conformance with an injected deadlock: retried and committed; attempts exhausted returns the last error; a cancelled context stops; nested runs once and the outer call retries.
  - **Docs:** ADR-015, the data-access spec, `TODO.md` (the question closed); CHANGELOG under Added.

- [ ] **B2. Work run after the commit.**
  - **Problem:** an application that must send a message or clear a cache once its transaction has committed has no hook; work started inside the transaction runs even when it rolls back.
  - **Fix:** `db.AfterCommit(ctx, fn)` registers `fn` with the transaction in `ctx`: it runs after the outermost commit, in registration order, and is dropped on rollback, a savepoint's rollback included. Without a transaction it runs at once and its error is returned. An error or panic of a deferred `fn` is logged at Error (`module=sqldb`) and never changes `InTx`'s result, since the work is committed and must not be retried.
  - **Decided:** *in memory, named so.* The hook is lost if the process dies after the commit; the godoc and the spec say it is not durable and name the outbox for durable work. Rejected: returning a hook error from `InTx`, which makes a committed transaction look failed and invites a retry.
  - **Break:** none.
  - **Check first:** where the outermost commit happens for `InTx`, `InTxWith` and B1's retry; the pubsub design input on outbox delivery, which this does not replace.
  - **Tests:** runs after commit; dropped on rollback and on a savepoint's rollback; order; outside a transaction runs at once; a failing hook is logged and `InTx` returns nil.
  - **Docs:** ADR-015, the data-access spec; CHANGELOG under Added.

- [ ] **B3. A test database that never commits.**
  - **Problem:** a test that serves requests through the App against a real database has no way to undo what they wrote (`TODO.md`, design question).
  - **Fix:** a package `store/sqldb/sqldbtest` with `Begin(tb, db) *sqldb.DB`: a database whose pool is one connection inside a transaction rolled back at the test's cleanup. The application's `InTx` calls become savepoints, and B2's hooks run when the application's outermost savepoint is released, as they would after its commit.
  - **Decided:** *rollback at cleanup, savepoints inside.* Rejected: truncating tables after each test, which is slower and breaks tests that run in parallel.
  - **Break:** none.
  - **Check first:** what one connection means for code that opens two transactions at once (it blocks; the godoc says so); B2's hook bookkeeping in a savepoint promoted to "outermost".
  - **Tests:** rows written through the App are gone after the test; hooks run at the released savepoint; a parallel test sees none of another's rows.
  - **Docs:** the testing guide (and its compiled code in `store/sqldb`'s `example_testing_guide_test.go`), the data-access spec, `TODO.md` (the question closed); CHANGELOG under Added.

## Not in This Plan

- **A strict test transport for `httpclient`** that fails a test on a request no stub answers. A new package that breaks nothing; it can come after v1.
- **Telling an absent JSON member from `null`.** Laravel Go binds through a map, which Credo's direct struct decode with `encoding/json/v2` does not; the question stays open in `TODO.md`, with that approach noted as an input.
- **Depth and member-count limits on a JSON body before decoding.** The body-size limit already bounds the cost.
- **A log level per package.** A configuration feature, not a fix.
- **Detached background work started from a request** (run after the commit, awaited at shutdown). Long-lived work belongs to a component with `Start` and `Shutdown` (ADR-024); at most a guide recipe.
