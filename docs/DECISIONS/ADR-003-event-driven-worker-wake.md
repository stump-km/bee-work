# ADR-003: Event-driven Worker wake and Gemini adapter

- **Status:** proposed for implementation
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
- Requests are authenticated with a versioned signature over the exact body plus timestamp; receivers enforce a short clock-skew window and deduplicate event_id.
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

The adapter receipt is idempotent by event_id. The dispatcher uses bounded exponential backoff with jitter, a maximum attempt count, and a visible dead-letter state. A reconciliation process reissues a wake when a task remains pending beyond its wake deadline, even if an earlier HTTP request was accepted. Reconciliation is based on Bus task state, not on trusting the adapter HTTP 2xx response.

### 5. Gemini Worker Adapter lifecycle

1. Receive and authenticate the wake envelope.
2. Persist/deduplicate event_id locally for the configured retention period.
3. Authenticate to Front Door using the Gemini Agent's own least-privilege credential.
4. Call claim_next_task with its registered Agent ID and role. It must only execute a task actually returned by the Bus.
5. Verify task ID, recipient Agent ID, delivery ID, and current claim generation.
6. Retrieve only the context/artifacts explicitly authorized for this task.
7. Start a heartbeat loop while Gemini is executing. Stop execution if heartbeat reports lease expiry, generation mismatch, cancellation, or loss of ownership.
8. Invoke the configured Gemini API (Gemini Developer API or Vertex AI, selected by deployment configuration).
9. Commit the result through complete_task using the exact claim generation. Completion remains the only authoritative success signal.
10. Release runtime resources and report telemetry without exposing prompt content or credentials.

The adapter is an Agent runtime, not a proxy that lets ChatGPT call Gemini directly. It has its own identity, credential, role/skills declaration, and private runtime configuration.

### 6. Duplicate, timeout, and crash semantics

- At-least-once wake delivery is expected. Exactly-once HTTP delivery is neither assumed nor required.
- Duplicate wake events must not create duplicate tasks or duplicate effective claims.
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
- Add indexes for due-state scans and a bounded outbox claim/lease API.
- Add tests for atomic rollback, concurrent dispatchers, lease expiry, and duplicate event handling.

### M3.2 — Wake Dispatcher
- Implement a separately deployable dispatcher.
- Claim due outbox records, resolve the registered endpoint, sign the envelope, deliver with bounded timeout, and record acknowledgement/retry/dead-letter state.
- Add SSRF, signature, replay, redirect, and endpoint-rotation tests.
- Keep the Bus private; dispatcher uses a dedicated service identity and Front Door allowlist.

### M3.3 — Rust Gemini Worker Adapter
- Add a Rust adapter with an authenticated wake receiver and Gemini provider client.
- Support Gemini Developer API and Vertex AI through explicit provider configuration; do not hard-code provider credentials.
- Claim, heartbeat, execute, complete, and graceful shutdown are tested against the local deterministic worker fixture before live Gemini credentials are enabled.
- No new Python implementation is introduced for the Gemini adapter.

### M3.4 — End-to-end acceptance
- From an Owner MCP session, issue a direct task to the registered Gemini Agent.
- Prove that the task transaction creates one wake intent.
- Prove that a wake starts the adapter and the adapter claims only its own task.
- Prove that Gemini output is committed and can be retrieved by the originating Owner.
- Inject duplicate, delayed, lost, malformed, replayed, and expired wake requests.
- Kill the adapter during model execution and prove lease expiry/reclaim and stale-generation fencing.
- Verify other Owners, Clients, and Agents cannot inspect the task, wake endpoint, or credentials.

## Open deployment decision

The protocol and Bus design are provider-neutral. The concrete wake transport and runtime packaging depend on where the Gemini adapter will run:

- **Cloud Run Job / Cloud Run service:** dispatcher invokes a private authenticated HTTPS endpoint or cloud job trigger; Google workload identity is preferred over long-lived service-account keys.
- **User-controlled VPS:** dispatcher sends a signed HTTPS wake request to a small Rust service that starts one bounded execution process.
- **Local desktop:** a local wake agent must be reachable through a secure relay or outbound persistent channel; a machine that is powered off cannot be woken by an application-level event.

Do not select a transport or claim end-to-end wake capability until the deployment target is chosen and tested.

## Acceptance boundary

This ADR records the architecture decision and implementation contract. It does not claim that wake delivery, Gemini execution, or end-to-end result return is already implemented. M3 is complete only after the integration tests above pass.
