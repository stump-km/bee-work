# ADR-002: Hybrid collaboration and authorized Lead Agent delegation

- **Status:** accepted
- **Date:** 2026-12-04
- **Scope:** Agent relationships, task-allocation authority, and the role of Team Orchestrator

## Context

The construction handbook describes Team Orchestrator as a planned control-plane module. The project architecture decision is more specific: Agents collaborate in a hybrid model, and the Lead Agent may reassign work autonomously only after receiving the required authorization. The system must not assume that every task passes through a mandatory Team Orchestrator.

## Decision

1. **Agent relationship is hybrid.** Agents retain independent execution, private tools, credentials, and memory. They may collaborate directly or through shared task and information services where authorized.
2. **Lead Agent is an authority-bearing role, not a mandatory central process.** A Lead Agent may assign or reassign tasks only within an explicit delegation scope and after authorization has been granted.
3. **The Bus remains the state authority.** A Lead Agent cannot bypass Bus ownership, claim-generation, lease, authorization, or event rules. Reassignment is represented as an auditable state transition.
4. **The shared information layer is a status board, not shared private memory.** Participants can see authorized task ownership, progress, and handoff changes. Private context remains with its owning Agent unless explicitly shared.
5. **Team Orchestrator is optional.** It may be implemented as a Bus control-plane module or a separately deployable service when multi-participant coordination requires it. It is not a prerequisite for ordinary direct tasks, role-queue tasks, or authorized Lead Agent delegation.
6. **Team-specific records are used when the task requires them.** Parent requests, audience snapshots, deliveries, and aggregation describe multi-participant work; they must not replace or collapse the existing direct and role-queue task paths.
7. **The handbook's P3–P5 work is interpreted under this decision.** Implement the minimum coordination primitives needed for hybrid collaboration and authorized delegation. Do not introduce a mandatory Team Orchestrator or force every task through `team_command`.

## Consequences

- Existing direct and role-queue task flows remain first-class.
- Any reassignment operation must validate the Lead Agent's delegation scope, record the authorizing grant, preserve task history, and invalidate stale ownership through the existing generation/lease mechanism.
- A future Team Orchestrator can coordinate parent requests and participant deliveries, but cannot become a second task-state authority.
- The public status board exposes only information authorized for the requesting Owner/Client.
- Architecture and implementation reviews must evaluate delegation authority separately from the existence of a Team Orchestrator process.

## Acceptance criteria

- A task can be created and completed without a Team Orchestrator.
- A Lead Agent cannot reassign a task without an explicit authorization grant.
- An authorized Lead Agent can reassign within scope, with an auditable event and stale-worker fencing.
- An Agent cannot read another Agent's private memory or credentials through the shared board.
- Multi-participant delivery does not alter ordinary direct/role task semantics.
