# Engineering review and hardening plan

**Review baseline:** `main` at `9988d00b8dba44575f6e86a11212128042855f4d` (2026-12-04).  
**Review mode:** source inspection of Bus, Front Door, Chat Gateway, DeepSeek Worker, schema, CI, and the construction/Team specifications. This is a prioritized engineering review, not a mathematical proof that every possible defect has been found.

## Executive decision

Do not rewrite the system or replace SQLite merely to pursue a headline multiplier. The current separation—Front Door as the identity/policy boundary, Bus as durable task state, Workers as independent executors, and Chat Gateway as an interaction surface—is directionally sound for a self-hosted, modest-throughput deployment. Preserve the hybrid collaboration model and the Lead Agent's explicitly authorized reassignment authority.

The largest immediate performance defects are avoidable database work and polling/session overhead, not evidence that the whole stack needs a new language, broker, or distributed database. Optimize measured hot paths first. A 100x claim is acceptable only for a named operation and workload, with reproducible before/after measurements on the same machine and dataset.

## Confirmed findings

### P1 — Tenant state reads scale with the entire database

Before PR #37, `snapshotForIdentityLocked` called the global snapshot builder, loaded every task and every artifact key, filtered tasks in Go, then queried the owning task separately for each artifact. A tenant with 20 tasks could therefore pay for unrelated tenants' entire board plus one database round-trip per artifact. This also enlarged allocations and lock hold time.

**Action in PR #37:** push owner/client predicates into SQL; join artifacts to visible tasks in one query; add owner/client/task-artifact indexes; add owner-precedence and tenant-isolation tests plus a 10,000-row benchmark. This is a targeted optimization, not yet a measured 100x result.

### P1 — Chat Gateway repeatedly transfers and parses a full state snapshot

The Hub polls `chat_state` while jobs are pending, parses the complete returned task list, then searches for watched task IDs. Poll cadence is 1–5 seconds. Even after tenant SQL scoping, the work and response size grow with the number of tasks visible to the Chat Gateway service identity, rather than with the number of changed tasks.

**Action:** introduce a cursor-based task/event feed (or a narrowly scoped task-status read) with monotonic event IDs. Poll only changes after the last cursor, and use bounded backoff. Preserve the existing full snapshot as an administrative/debug view, not the normal completion path. Do not switch to WebSockets or a message broker until measured load requires it.

### P1 — Worker creates a new MCP session on every poll

The DeepSeek Worker constructs `Bus()` inside every loop iteration. When no task is found, it sleeps five seconds and repeats, causing repeated MCP initialization and session creation. The loop does not explicitly close the session. This adds avoidable latency and may accumulate server-side session state depending on transport lifecycle behavior.

**Action:** retain one Bus session for the worker lifetime; reconnect only after transport/session failure; close it on shutdown. Add a deterministic test for reconnect, session expiry, and repeated empty polls. Ensure a heartbeat thread and task-completion call do not concurrently use an unsupported session implementation.

### P1 — Chat Gateway keeps jobs and conversation histories only in process memory

The `jobs` and `hist` maps are process-local and have no retention/eviction policy. Long-running use grows memory with historical sessions and jobs. A process restart loses the Job-to-task mapping and visible job state even though the Bus task itself is durable.

**Action:** persist job metadata with owner/session scope, add explicit retention and bounded history, and make task status recoverable from the Bus after restart. Keep short recent conversation context as a bounded cache; do not make it the authoritative task record.

### P1 — Startup rewrites every non-empty lease timestamp

`normalizeLeaseTimestamps` scans every task with a lease and updates each row on every Bus startup, even after values are already in the canonical fixed-width UTC format. Startup cost and write-lock time therefore grow with the number of active leases.

**Action:** make normalization a versioned one-time migration, or update only values that are demonstrably non-canonical. Add a migration test proving a second startup performs no lease rewrites. Do not remove the fixed-width timestamp invariant.

### P2 — SQLite write serialization is broader than SQLite requires

The Bus configures one database connection and uses a process-wide `sync.Mutex` around many read and write handlers. This is safe and simple, but serializes read-only operations with writes. SQLite still permits concurrent readers in WAL mode; however, writes remain serialized and `database/sql` connection behavior must be respected.

**Action:** measure lock wait, SQL duration, and read/write mix first. Then split synchronization by invariant: use short write transactions for state transitions, allow independent read-only queries where safe, and retain conditional SQL updates/fencing as the cross-process correctness mechanism. Do not simply delete the mutex or raise `MaxOpenConns` without race and multi-store tests.

### P2 — Expired-lease recovery has no dedicated lookup index

The reclaim query filters by `status` and `lease_expires`, then orders by `seq`. The existing claim indexes do not directly cover this access pattern.

**Action:** use `EXPLAIN QUERY PLAN` and a backlog benchmark. If confirmed, add a composite index suited to the reclaim predicate. Compare its write/storage overhead against the reclaim latency benefit.

### P2 — Front Door opens a new Bus MCP session for each forwarded operation

`CallToolAs` and `ReadStateAs` connect, perform one operation, close the MCP session, and close idle connections. This is conservative for actor-context isolation, but incurs repeated initialization and transport setup.

**Action:** benchmark handshake cost. If material, cache sessions by an immutable registry identity tuple (Client ID, Agent ID, Owner ID, role, allowlist/policy generation), never by caller-provided identity. Invalidate on credential disablement, registry change, token revocation, transport failure, and shutdown. Do not share a session across identities. Confirm the MCP SDK's concurrency guarantees before multiplexing calls.

### P2 — Team M2 must add idempotency and strict request limits before exposure

The M0/M1 transactional primitive creates parent/delivery/child records atomically, but the current schema has no owner-scoped idempotency key. The primitive accepts a JSON-valid response policy without validating its semantic schema and has no explicit upper bounds for instruction size, recipient count, or policy size. This is acceptable only while it remains internal and not exposed to untrusted owner-facing calls.

**Action before M2:** add a unique idempotency scope (Owner + Client/session policy + key), request-size limits, maximum recipient count, validated dispatch-mode semantics, schema-versioned response policy, and registry-derived recipients. Duplicate keys with identical request hashes return the original parent; conflicting hashes return a stable conflict error. Never trust participant IDs or roles supplied directly by the model/user.

### P2 — Schema migration bookkeeping is not a true migration runner

The Bus performs idempotent column inspection/ALTER operations and then inserts migration versions 1–4 together. The schema_migrations table therefore records a consolidated state rather than a precise sequence of applied migrations. This makes future rollback/diagnosis less reliable.

**Action:** introduce ordered migration functions with one version per transaction where SQLite permits it, record each version only after its migration succeeds, and test upgrades from every supported legacy schema. Back up the database before destructive table rebuilds.

### P2 — Relational integrity relies mainly on application code

The team parent/delivery/child relationships are created transactionally, but the current schema does not declare foreign-key constraints for these relations. Application transactions protect the current creation path; future maintenance code or manual SQL could still create orphan records.

**Action:** decide and document whether foreign keys are enabled for the supported SQLite driver/configuration. Add constraints in a versioned migration only after validating existing data and testing the pragma on every connection. Keep transaction-level invariants even with foreign keys.

## Additional correctness and security review gates

1. **Task lifecycle:** test claim-vs-claim, claim-vs-cancel, heartbeat-vs-reclaim, completion-vs-cancel, duplicate completion, delayed completion from an old generation, and restart during each transaction boundary. Assert both final state and event/receipt/artifact consistency.
2. **Tenant isolation:** test owner precedence over client ID, shared Client IDs across Owners, empty Owner fallback, wildcard/admin access, artifact keys attached to another task, orphan artifacts, and session-only reads. Return the same not-found behavior where resource existence must not be disclosed.
3. **Team delivery:** test duplicate idempotency key, partial audience failure, participant removed after snapshot, role changed after snapshot, same participant registered under multiple tenants, worker offline after insertion, wake retry, duplicate wake, late claim, and parent aggregation with mixed terminal states.
4. **Worker reliability:** test network loss before claim response, after claim but before model call, during model call, during heartbeat, and during completion response. A lost completion response must be retried idempotently using the same task/generation; never create a second task to compensate for an uncertain completion.
5. **HTTP/MCP lifecycle:** test request cancellation, session expiry, reconnect, concurrent calls, slow headers, slow body, oversized body, idle client, and graceful shutdown. Apply bounded request-body sizes and appropriate server timeouts without breaking streaming MCP responses.
6. **Secrets and audit:** scan logs, errors, panic paths, process arguments, environment dumps, generated local files, and CI artifacts. Verify audit redaction under malformed inputs, not only valid requests.
7. **Operational durability:** test backup while WAL is active, restore to a clean host, disk full, database locked, corrupted database, clock jumps, token rotation, OAuth revocation, and process restart while tasks are in progress.

## Target architecture after hardening

Keep four explicit planes:

- **Identity and policy plane — Front Door:** authenticates the external client, binds trusted Client/Owner/Agent identity, enforces tool allowlists, signs the internal actor context, and records security audit events.
- **Coordination and durable state plane — Bus:** owns task state transitions, leases, claim generations, parent requests, deliveries, artifacts, append-only task events, idempotency receipts, and transactional outbox records. No Worker or Chat process writes the database directly.
- **Execution plane — Workers:** each participant has its own credentials and process/session lifecycle. Workers claim only authorized work, heartbeat while executing, and complete with generation fencing. The model/provider is replaceable and is not part of task correctness.
- **Interaction plane — Chat Gateway / owner MCP tools:** submits commands, reads cursor-based progress, retrieves owner-authorized artifacts, and renders the shared station board. It is not the authority for task state.

For Team orchestration, add a transactional outbox: create the delivery and its wake event in the same database transaction; a dispatcher retries wake delivery idempotently and records attempts. Parent state is derived from durable delivery state and explicit request policy, not from presence alone. Keep participant raw results separate from coordinator synthesis. Lead Agent reassignment must be represented as an authorized, audited state transition with a bounded delegation scope.

## Performance acceptance protocol

Every performance change must state: operation, dataset size/distribution, concurrency, hardware/runtime, warm-up, number of samples, p50/p95/p99, throughput, allocations, database file size, and correctness test result. Compare the same commit pair and machine. Include small, medium, and large tenant distributions to detect regressions.

Suggested first benchmark matrix:

| Operation | Dataset | Main measurements |
|---|---:|---|
| Tenant state snapshot | 10k / 100k tasks, 1% tenant share | p50/p95, allocations, rows read |
| Task claim | 1k / 10k pending tasks, 1–32 workers | throughput, claim latency, lock wait |
| Lease reclaim | 0 / 100 / 10k expired leases | recovery time, transaction duration |
| Completion with artifact | 1KB / 100KB / 1MB artifacts | p95, write latency, DB growth |
| Front Door forwarding | warm/cold MCP session | handshake overhead, p95 |
| Chat completion detection | 1 / 100 / 10k outstanding tasks | bytes transferred, parse time, detection latency |

A result such as “100x faster” must identify exactly which row improved. It must not be generalized to end-to-end task completion, which is often dominated by external model latency.


### Measured result — tenant snapshot

Two same-runner comparisons were collected on GitHub Actions (Go 1.26.0, Ubuntu 26.04, AMD EPYC 7763; 10,000 tasks, 100 target-tenant tasks, one artifact per task). Both compared the pre-optimization baseline `9988d00` with the SQL-scoped implementation using the same benchmark source and dataset generation.

| Run | Baseline median | Optimized median | Measured speedup |
|---|---:|---:|---:|
| `47360423917` | 207,701,364 ns/op | 1,811,357 ns/op | 114.7x |
| `47360746397` | 138,954,298 ns/op | 1,773,989 ns/op | 78.3x |

The second run also measured 26,993,493 B/op and 570,170 allocations/op on the baseline, versus 156,744 B/op and 4,100 allocations/op after optimization: approximately 172.2x fewer allocated bytes and 139.1x fewer allocations. The second run's benchmark job and the full CI suite passed. The first run's raw benchmarks passed, but its summary step initially failed because the parser selected the allocation column rather than the `ns/op` column; PR #38 corrected that parser.

The observed latency improvement is therefore **78.3x–114.7x for this specific tenant-snapshot workload**. It is not a 100x guarantee across machines, tenant distributions, or end-to-end task completion. The variance in the baseline demonstrates why the project reports paired measurements on the same runner and avoids generalizing a microbenchmark.

## Code-size reduction policy

Do not set a raw line-count target. Reduce duplication by consolidating repeated validation, transport/session lifecycle, schema contracts, and test fixtures. Keep security boundaries, state-machine checks, migration compatibility, and audit behavior explicit. A reduction is accepted only when the complete existing test suite and the new edge-case suite pass, and the diff demonstrates equivalent behavior. The current largest Go files should be decomposed by domain after behavior is covered: task lifecycle, presence, artifacts, team requests, auth/audit, and HTTP/MCP transport. Avoid a large one-shot rewrite.

## Execution order

1. Land and benchmark the scoped snapshot optimization in PR #37.
2. Add reproducible benchmarks for claim, completion, reclaim, and Front Door session setup.
3. Fix worker session lifecycle and add bounded worker reconnect/shutdown behavior.
4. Replace Chat Gateway full-state polling with a cursor-based status feed; persist/expire Jobs and bound conversation history.
5. Convert lease normalization to a one-time migration and introduce ordered migration bookkeeping.
6. Add Team M2 idempotency, input limits, registry-derived audience resolution, and transactional outbox before exposing owner tools.
7. Refactor large files into domain packages without changing public tool contracts.
8. Run the full fault-injection, tenant-isolation, security, restore, and load test matrix before declaring production readiness.
