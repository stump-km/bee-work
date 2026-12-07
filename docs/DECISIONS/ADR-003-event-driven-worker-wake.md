# ADR-003: Event-driven Worker wake and Gemini adapter

- **Status:** accepted — VPS deployment
- **Date:** 2026-12-07
- **Scope:** Durable task wake-up, external Worker activation, and Gemini execution
- **Related decisions:** ADR-002 (hybrid collaboration and authorized Lead Agent delegation)

## Context

The Owner selected event-driven wake-up for Gemini Workers. A task should cause the target Agent's execution adapter to start work without requiring a continuously running model process or a high-frequency task poller.

A Gemini model API is not itself a resident Agent process and cannot be woken by writing a task to the Bus. The system therefore needs a Gemini Worker Adapter: a small independently authenticated runtime that receives a wake event, claims the task from the Bus, invokes Gemini, renews the task lease while execution is active, and commits the result through the existing completion contract.

The task database remains authoritative. A notification is only a delivery hint; it is not the task payload, a claim, or proof that execution started.

## Decision

### 1. Separate task durability from wake delivery

1. The Bus transaction that creates a targeted task/delivery also creates a durable wake_outbox record for event-wake participants.
2. The outbox row contains identifiers and delivery metadata, not the task instruction or private context.
3. A Wake Dispatcher leases pending outbox rows and sends signed wake envelopes to the endpoint registered for the target Agent.
4. A dispatcher acknowledgement means only "the adapter accepted this wake event". It does not mean that the Agent claimed or completed the task.
5. The actual task claim remains an authenticated claim_next_task operation. The Bus atomically enforces recipient identity, task state, claim generation, and lease.

This is a transactional-outbox design: a committed task cannot exist without its wake intent, and a failed notification cannot erase the task.

### 2. Wake envelope

The first protocol version carries only identifiers and bounded metadata:

~~~json
{
  "schema_version": 1,
  "event_id": "wake-...",
  "agent_id": "gemini-agent-1",
  "task_id": "task-...",
  "delivery_id": "delivery-...",
  "issued_at": "RFC3339 UTC",
  "expires_at": "RFC3339 UTC"
}
~~~

The receiver fetches the task from the Bus after authenticating as the registered Agent. No task payload, user prompt, artifact content, or credentials are sent in the wake request.

### 3. Authentication and endpoint governance

- Wake endpoints are provisioned by an administrator in trusted Agent configuration. They are never accepted from team_command input or task payloads.
- Each Agent has a distinct wake signing secret or asymmetric key identity. Shared global wake secrets are prohibited.
- Requests are authenticated with a versioned signature over the exact body plus timestamp; receivers enforce a short clock-skew window and persist event receipts for observability. A receipt is not a durable execution lock: process-local active-task coalescing prevents concurrent duplicate work, while the Bus's exact-task claim and lease remain authoritative across restarts and replay.
- Production deployment uses TLS; private deployments may additionally use mTLS.
- The dispatcher rejects non-HTTPS public endpoints, loopback/link-local/private destinations unless explicitly allowed by deployment policy, redirects to unapproved hosts, and DNS rebinding/redirect paths. Endpoint validation prevents SSRF.
- Secrets are stored outside the repository and are never written to logs or task events.

### 4. Delivery and retry state

The outbox state machine is:

~~~text
pending -> leased -> sent
              |       |
              |       +-> retry if adapter did not accept / acknowledgement was lost
              +-> pending after dispatcher lease expiry

pending/leased/sent -> dead_letter (retry budget exhausted)
~~~

Receipt persistence is idempotent by event_id, but the receipt does not permanently suppress execution: a replay may re-attempt the exact Bus claim after restart. The dispatcher uses bounded exponential backoff with jitter, a maximum attempt count, and a visible dead-letter state. A Worker capacity response (HTTP 429) defers the row for 30 seconds without consuming a delivery attempt. A Bus-side reconciliation pass reissues a wake when a task remains claimable after the acknowledgement window, even if an earlier HTTP request was accepted. A reconciliation process reissues a wake when a task remains pending beyond its wake deadline, even if an earlier HTTP request was accepted. Reconciliation is based on Bus task state, not on trusting the adapter HTTP 2xx response.

### 5. Gemini Worker Adapter lifecycle

1. Receive and authenticate the wake envelope.
2. Persist the event receipt for a short observability window and coalesce duplicates while the same task is active in this process. A replay after restart must be allowed to retry the Bus claim; the Bus, not a local receipt table, prevents duplicate effective claims.
3. Authenticate to Front Door using the Gemini Agent's own least-privilege credential.
4. Register and refresh Owner-scoped presence through `ping_presence`, including while idle. This is a presence heartbeat, not task polling, and keeps the event-wake Agent selectable in the Owner roster.
5. Call claim_next_task with its registered Agent ID and role. It must only execute a task actually returned by the Bus.
6. Verify task ID, recipient Agent ID, delivery ID, and current claim generation.
7. Retrieve only the context/artifacts explicitly authorized for this task.
8. Start a heartbeat loop while Gemini is executing. Stop execution if heartbeat reports lease expiry, generation mismatch, cancellation, or loss of ownership.
9. Invoke the configured Gemini API (Gemini Developer API or Vertex AI, selected by deployment configuration).
10. Commit the result through complete_task using the exact claim generation. Completion remains the only authoritative success signal.
11. Release runtime resources and report telemetry without exposing prompt content or credentials.

The adapter is an Agent runtime, not a proxy that lets ChatGPT call Gemini directly. It has its own identity, credential, role/skills declaration, and private runtime configuration.

### 6. Duplicate, timeout, and crash semantics

- At-least-once wake delivery is expected. Exactly-once HTTP delivery is neither assumed nor required.
- Duplicate wake events must not create duplicate tasks or duplicate effective claims. A duplicate received while the task is active is coalesced locally; a later replay may re-attempt the exact Bus claim so a Worker crash before/after claim can recover after the lease expires.
- A worker must not automatically replay a model invocation after an ambiguous timeout unless it first re-reads task state and proves that the same claim generation is still current.
- A process crash leaves the task protected by its lease. After expiry, the Bus reclaims it and increments the generation; stale completions are rejected.
- Cancellation or reassignment invalidates the old generation. An awakened adapter must re-check claimability before invoking Gemini.
- The system guarantees at-most-one current Bus claim, not exactly-once external model execution or exactly-once external side effects.

### 7. Hybrid collaboration compatibility

Event wake is a delivery mechanism, not a mandatory Team Orchestrator. Direct tasks, role-queue tasks, and authorized Lead Agent delegation remain first-class. A task is wake-eligible when its routing/Agent configuration explicitly selects event wake. Other Workers may continue using their existing execution model during migration.

The Lead Agent may reassign work only when an explicit authorization grant permits it. Reassignment must be an audited Bus state transition and must invalidate the previous recipient claim generation before a new wake is emitted.

## Implementation sequence

### M3.1 — Durable wake intent
- Add versioned wake_outbox schema and migration.
- Insert wake intent in the same transaction as targeted task/delivery creation.
- Add indexes for due-state scans and an atomic SQLite claim/lease primitive.
- Test atomic rollback, lease recovery, retry fencing, and exact-task claim behavior.

### M3.2 — Wake Dispatcher
- Initial VPS implementation runs as an optional Bus-side dispatcher mode in the existing Bus binary (`--wake-dispatch`) and shares the local SQLite database. It is not a separate network service and exposes no new public API.
- Claim due outbox records with a conditional SQLite update, resolve the trusted endpoint configuration, sign the envelope, deliver with bounded timeout, and record acknowledgement/retry/dead-letter state.
- Require HTTPS, reject private/loopback/link-local DNS answers and redirects, pin the resolved public address, and use a per-key runtime signing-secret map.
- The Bus and dispatcher therefore share one host/process trust boundary in this deployment. A separate dispatcher identity/service can be introduced later if the storage/API boundary is refactored.

### M3.3 — Rust Gemini Worker Adapter
- Add a Rust adapter with an authenticated wake receiver and Gemini Developer API client; credentials are runtime-only.
- Claim the exact task ID, verify recipient and delivery, heartbeat during generation, and complete/fail with the exact claim generation.
- Vertex AI, graceful shutdown, and fully automated local Bus-to-Worker fixture coverage remain follow-up work.
- No new Python implementation is introduced for the Gemini adapter.

### M3.4 — End-to-end acceptance
- From an Owner MCP session, issue a direct task to the registered Gemini Agent.
- Prove that the task transaction creates one wake intent.
- Prove that a wake starts the adapter and the adapter claims only its own task.
- Prove that Gemini output is committed and can be retrieved by the originating Owner.
- Inject duplicate, delayed, lost, malformed, replayed, and expired wake requests.
- Kill the adapter during model execution and prove lease expiry/reclaim and stale-generation fencing.
- Verify other Owners, Clients, and Agents cannot inspect the task, wake endpoint, or credentials.

## Deployment decision — VPS

The Owner selected a self-managed VPS / cloud server. The Bus-side dispatcher runs with `--wake-dispatch`; the Rust Gemini Worker runs as a separate systemd service behind a public HTTPS reverse proxy. The Worker connects to Front Door with its own Agent-bound token. Signing secrets and the Gemini API key remain in private runtime environment files. See `docs/GEMINI_WORKER_VPS.md` for the deployment contract.

## Acceptance boundary

This ADR records the accepted VPS architecture and the current implementation boundary. M3.1–M3.3 and the Worker-side M3.4 integration fixture were merged into `main` in PR #43. CI passing does not constitute live VPS acceptance. M3.4 is complete only after the Owner-session acceptance matrix in `docs/GEMINI_WORKER_VPS.md` passes against the deployed VPS and a real Gemini request.
