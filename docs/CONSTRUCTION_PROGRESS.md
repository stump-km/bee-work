# Construction progress

This file tracks implementation against the bee-work construction handbook. A phase is not marked complete merely because its code compiles; acceptance is based on the stated tests and end-to-end behavior.

## P0 — Build and local development baseline

**Status: implemented; CI and local smoke test pass.**

- Added root Make targets for formatting, test, vet, build, Python validation, and local stack startup/shutdown.
- Pinned the Python worker's PyYAML dependency. Existing Go modules already pin dependencies through go.mod and go.sum.
- Removed the clean-clone build dependency on an untracked Front Door favicon by embedding a valid minimal PNG fallback.
- Required a non-empty Bus bearer token when HTTP transport is enabled.
- Added CI for all three Go modules and Python sources.
- Added Bash-based local startup/shutdown scripts for Bus, Front Door, Chat Gateway, and a deterministic test Worker. Runtime state, generated credentials, databases, and logs stay under ignored .dev-data/.
- Added a local end-to-end smoke test covering web login, task dispatch, Worker completion, and result polling without an external model provider.
- Added a legacy-database migration test and recorded schema migration version 1.

**Verified:** GitHub Actions run 47317262085 completed successfully, including the local stack end-to-end smoke test.

## P1 — Task state machine and concurrency correctness

**Status: core fencing path implemented; additional fault-injection and operational edge-case tests remain.**

- Added claim_generation, attempt_count, and last_error to tasks, with repeatable migration for existing SQLite databases.
- Claim increments generation and attempt count atomically and writes a task event.
- Lease reclaim increments generation, clears the previous Owner and lease, and records a lease_expired event.
- Heartbeat requires the current generation and a lease that is still valid. An expired lease cannot be revived.
- Completion checks state, Owner, generation, and lease again in the conditional database update. Task transition, artifact write, event, and idempotency receipt share one transaction.
- Completion retries for the same task/generation return the original receipt.
- Failure completion requires a non-empty reason and records it as last_error.
- The DeepSeek Worker sends the generation token and periodically heartbeats long-running work.
- First-attempt compatibility is retained for older Workers that omit the generation token. Once a task has been reclaimed/retried, omission is rejected; this prevents a legacy Worker from writing over a later attempt.
- Added tests for competing claims, expired heartbeat rejection, stale-owner completion rejection, first-attempt legacy compatibility, idempotent completion, and legacy schema migration.

**Remaining P1 work:** cross-process SQLite race testing, transaction fault injection for artifact rollback, explicit clock-anomaly tests, and a final cancellation-state policy.

## P2 — Identity, authorization, and resource isolation

**Status: partial; not accepted as complete.**

- Chat Gateway jobs now store their owning session ID. A different authenticated session receives the same 404 response as a missing job.
- Added a regression test for owner, foreign-session, and anonymous job access.
- Chat Gateway cookies remain Secure by default. COOKIE_SECURE=false is an explicit local-HTTP-only override.

**Remaining P2 work:** distinct Client/Agent/Owner identities; trusted identity propagation from Front Door; Bus-side task and artifact authorization; owner/session-bound artifact reads; filtered bus_state and resource views; append-only security audit fields and the full security test matrix.

## P3–P6 — Team Orchestrator and operations

**Status: not started.**

No Team Request, per-participant Delivery, targeted task routing, owner-facing team tools, wakeup orchestration, coordinator aggregation, cancellation/retry policy, or final operations dashboard is claimed as implemented. These phases remain blocked until P1 and P2 acceptance criteria are met.
