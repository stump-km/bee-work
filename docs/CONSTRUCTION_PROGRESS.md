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
- Added cross-store concurrent claim testing using independent BusStore instances over the same SQLite file; exactly one claimant wins without a database error.
- Added completion fault injection at the final idempotency-receipt write; task state, artifact, completion event, and receipt are verified to roll back atomically.
- Changed persisted lease timestamps to fixed-width UTC nanosecond precision because SQLite compares them lexically; existing lease values are normalized on database open. Tests cover subsecond ordering and legacy timestamp normalization.

- Added owner-scoped `cancel_task`: only the authenticated task Owner may cancel a pending or in-progress task; cancellation clears the claim and lease, increments `claim_generation`, and appends one audit event in the same transaction.
- Cancellation is idempotent for an already-cancelled task. Completed and failed tasks cannot be cancelled. Stale Worker heartbeat/completion requests are fenced by the generation change.
- Front Door exposes cancellation only to commander/admin clients and overwrites caller-supplied Owner ID with the registry-bound identity. Worker roles cannot invoke it through the Gate.

**P1 acceptance:** cancellation-versus-completion is now raced across two independent BusStore instances sharing one SQLite file; exactly one terminal transition wins, with one terminal event and winner-consistent generation/lease/receipt state. Cancellation state transitions, stale-worker fencing, owner authorization, and local-stack compatibility pass CI. Clock-jump behavior is explicitly tested: backward steps cannot shorten a lease, while forward steps may cause early reclaim but generation fencing prevents stale completion. Synchronized clocks across hosts remain an operational requirement.

## P2 — Identity, authorization, and resource isolation

**Status: core tenant-isolation path implemented; final authorization review and broader tests remain.**

- Chat Gateway jobs are bound to their owning web session; a different authenticated session receives the same 404 response as a missing job.
- Chat Gateway artifact reads carry the active session ID, and Bus rejects reads without a matching Owner or Session.
- Tasks and artifacts persist separate Owner ID, Client ID, and Session ID fields. Front Door registry entries now support separate Client ID, Owner ID, and Agent ID bindings; Front Door overwrites caller-supplied identity fields before forwarding task creation, claim, heartbeat, completion, presence, cancellation, state, and artifact operations.
- Bus state tool results are scoped to an Owner or internal Client. Tenant-scoped views expose only agents associated with that Owner's tasks; the global Agent roster remains admin-only.
- Task audit events carry Owner, Client, Session, generation, and reason-code fields. SQLite triggers prevent application-level UPDATE and DELETE of event rows.
- Chat Gateway cookies remain Secure by default. COOKIE_SECURE=false is an explicit local-HTTP-only override.
- Regression tests cover cross-owner and cross-session artifact reads, owner/client state filtering, audit metadata, append-only enforcement, chat job session isolation, identity binding helpers, and Owner-first isolation when Client IDs are shared.
- Authorization rejection has explicit no-side-effect assertions: foreign-owner cancellation leaves task state/generation/audit unchanged, and stale-worker completion creates no receipt or state mutation.
- Added Front Door middleware tests proving authenticated requests receive registry-bound Client/Owner/Role identity, disabled static credentials are rejected on the next request, and invalid credentials do not reach the handler.
- Added commander-versus-worker default-deny allowlist tests for tools and resources.
- Added an authenticated Front Door → Bus MCP integration test covering bearer authentication, tool policy, and registry-bound identity injection. The Bus endpoint is a deterministic MCP fixture; Bus state behavior is tested separately.
- Extended the integration coverage to exercise the role-specific registered-tool matrix and OAuth access-token revocation. An already-open MCP session is rejected on its next request after `/revoke` invalidates its access token.
- Front Door Bus MCP handshakes now inherit the caller's operation context; per-call HTTP transports close idle connections after session shutdown. A regression test covers a non-responsive Bus handshake.
- Added tenant-scoped agent presence records keyed by Agent/Owner/Client. Claim, heartbeat, completion, and authenticated presence pings refresh the relevant tenant association; owner-scoped board snapshots expose only associated agents, while admin snapshots retain the global roster.
- Tightened the internal credential boundary: only Front Door receives the Bus HTTP bearer token. Chat Gateway and each Worker use separate registry-issued Front Door credentials and explicit tool allowlists; Worker role/Agent ID are injected from the registry rather than accepted from request arguments.
- Chat Gateway now uses a dedicated owner-scoped `chat_state` feed and session-only artifact reads. Its service Owner ID cannot widen artifact reads across browser sessions; ordinary owner clients cannot invoke the internal chat feed.
- Local development stack now exercises the same topology: Bus → Front Door → Chat Gateway / Worker. The internal Bus token is not passed to either service.

**P2 acceptance:** complete for the repository and local-stack deployment. Gate-only Bus credentials, HMAC-signed actor context verified by Bus, Worker identity binding, Chat Gateway owner/session isolation, OAuth revocation, structured audit fields, and secret redaction all pass CI and the local end-to-end smoke test. Production service-unit verification remains a deployment-time checklist item; the Bus token must remain Gate-only.

## P3 — Team Orchestrator M0/M1: data model and recipient-aware routing

**Status: accepted and merged in PR #36 (commit `9988d00`).**

- Added schema version 4 with durable `team_requests` and `team_deliveries` tables, owner/client-session binding, dispatch mode, immutable audience snapshot, coordinator reference, response-policy JSON, lifecycle status, and per-recipient result reference.
- Added task routing metadata: `routing_kind`, `recipient_agent_id`, `parent_request_id`, and `delivery_id`. Existing and migrated tasks default to `role_queue`.
- Added an internal transactional fan-out primitive. It creates one parent request, one delivery, one independently claimable child task, and one creation event per recipient in a single SQLite transaction. Empty, duplicate, malformed, or cardinality-invalid audiences are rejected.
- Extended claim selection so `participant` tasks require both the exact `agent_id` and the role snapshot. The conditional update repeats the same recipient/role predicate to preserve the invariant under concurrent claim attempts.
- Tests cover three-recipient broadcast, per-agent claim isolation, wrong-agent and wrong-role rejection, legacy role-queue migration and claim compatibility, invalid audiences, and rollback after a late task-event insert failure.

## P4 — Team Orchestrator M2: owner command and status surface

**Status: implemented in PR #39; CI acceptance pending final merge.**

- Front Door exposes `team_command` and `team_status` only to Commander clients with a bound Owner ID. Worker roles remain denied even if their allowlist is misconfigured.
- Owner ID and Client ID are injected from the registry. The team session scope is derived as `mcp-client:<client_id>`; caller-supplied identity and session fields are ignored. Parent reads require exact Owner, Client, and session scope.
- Audience resolution is limited to the current Owner's associated participant roster. Direct dispatch selects one registered Agent; role dispatch selects all matching available/recently-active participants; broadcast selects all such participants. `include_offline=true` explicitly includes stale registered participants; direct assignment can target one registered offline participant.
- Owner roster output does not expose another Owner's agents, global activity timestamps, or global empty-completion strike counts. Global availability is used only as a coarse selection tier.
- DeepSeek Worker now refreshes idle presence. The local Worker registry entry is bound to the local Owner so the local team roster can be discovered.

**M2 boundary:** `team_result`, wake deadlines/failure states, delivery transitions on claim/heartbeat/completion, parent aggregation, cancellation, coordinator synthesis, retries, and UI remain unimplemented. M3 is the next acceptance stage.

## P5–P6 — Team M4/M5 and operations

**Status: not started.**

P5 covers bounded coordinator delegation, synthesis, cancellation, retries, and audit views. P6 covers Worker/Chat recovery, observability, backup/restore, token rotation, and operational runbooks.


## M3 — Event-driven Gemini Worker (VPS)

**Status: M3.1–M3.3 and the Worker-side M3.4 integration fixture are merged into `main` in PR #43. Production VPS acceptance remains pending.**

- M3.1: schema migration 6 adds per-Agent wake configuration metadata and a durable outbox. Team fan-out inserts a wake intent in the same SQLite transaction as its delivery, child task, and task event. Agents without explicit wake configuration remain on their existing execution path.
- M3.2: optional Bus dispatcher leases outbox rows, signs minimal envelopes, uses HTTPS with redirect rejection, public-IP/DNS pinning, and special-use address rejection, retries with bounded exponential backoff and jitter, defers HTTP 429 capacity responses without consuming retry budget, dead-letters after the retry budget, and re-wakes tasks that remain claimable after an acknowledgement. Dispatcher is enabled with `--wake-dispatch`.
- M3.3: new Rust Gemini Worker verifies HMAC/timestamp/expiry, records receipts and coalesces only concurrent in-process execution, allows replay after restart to retry the authoritative Bus claim, claims the exact task through Front Door, validates recipient and delivery identity, maintains Owner-scoped idle presence without task polling, bounds concurrent Gemini executions, heartbeats during generation, invokes Gemini, and commits success/failure through `complete_task`.
- M3.4: a deterministic Worker-side integration test now exercises signed wake verification → exact-task claim over MCP → mock Gemini generation → completion with the returned claim generation. The VPS acceptance matrix remains mandatory for full production M3.4. No live VPS, real Gemini credential, public endpoint, or owner-session E2E execution has been performed in this development environment. Do not treat the implementation branch as deployed or M3.4 as accepted until the documented acceptance matrix passes.

The signing secret is not stored in SQLite or Git. SQLite stores only endpoint URL and key ID; the dispatcher secret map is supplied at runtime. The Worker uses a dedicated Front Door identity and never receives the internal Bus bearer token.
