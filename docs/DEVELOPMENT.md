# Local development

This repository contains three independent Go modules and one Python worker. Run commands from the repository root unless a command explicitly changes directory.

## Prerequisites

- Go versions declared by each module's `go.mod` (use the module-specific version; do not force one toolchain across all modules).
- Python 3.12 or newer.
- Make.
- Rust stable / Cargo for `gemini-worker`.

## Build and validation

```sh
make install-python
make fmt-check
make test
make vet
make build
make python-check
# or run the complete baseline:
make check
```

The three Go modules are tested and built independently. Go dependency versions are pinned in each `go.mod` and verified by its corresponding `go.sum`. The Python worker dependency is pinned in `deepseek-worker/requirements.txt`.

## Runtime state and secrets

Never place runtime state in source directories or commit it. Keep SQLite databases, tokens, OAuth state, client registries, provider credentials, and logs in deployment-specific data directories outside the repository. Do not copy real deployment credentials into local development or CI.

The CI workflow performs build, test, vet, formatting, and Python syntax checks only. It does not contact an external model provider and does not require deployment secrets.

For local HTTP-only Chat Gateway testing, set `COOKIE_SECURE=false` explicitly; the default is `true` and should remain enabled behind HTTPS in deployed environments.

## Internal service credentials

The Bus HTTP bearer token is an internal Front Door credential. Only Front Door receives `MCP_BUS_TOKEN` / `BUS_TOKEN`. Do not distribute it to Workers or Chat Gateway: Bus tool arguments contain identity fields, so a direct Bus-token holder could otherwise impersonate another Agent or Owner.

Workers connect to `GATE_URL` with their own registry-issued `GATE_TOKEN`. Front Door binds their role and Agent ID from the registry and exposes only explicitly allowlisted tools. Chat Gateway also connects through Front Door using a dedicated `chat-gateway` identity. Its artifact reads must include the browser `session_id`; Front Door forwards those reads as session-scoped, not owner-wide, operations.

The local stack provisions three independent tokens under `.dev-data/`: `local-owner.token`, `local-chat-gateway.token`, and `local-test-worker.token`. Only the internal Bus token is shared between Bus and Front Door. The deterministic Worker and Chat Gateway must not receive it.

## Current scope

This document establishes the local build/test baseline and the internal credential boundary. Runtime startup configuration and isolated integration fixtures are verified by the local-stack smoke test.


## Team Orchestrator M2 owner tools

The local owner client is provisioned with `team_command` and `team_status`. Worker clients remain default-deny for these tools. To make a Worker eligible for an Owner's Team audience, its Front Door registry entry must bind the intended `OwnerID`, stable `AgentID`, role, and minimum tool allowlist. The Worker must call `ping_presence` while idle; presence is scoped to that Owner and does not grant the Worker any additional authority. A role or broadcast command selects available/recently-active participants by default; `include_offline=true` explicitly includes registered but stale participants. Direct assignment may address a registered offline participant, whose delivery remains queued until claimed.
