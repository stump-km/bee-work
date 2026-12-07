# bee-work — a multi-agent cowork framework

Several AI agents sharing one task board and one information layer,
working under explicit roles and claim/review rules, instead of relying
on chat alone — like bees in a hive: one board, many workers, every task
claimed, heartbeated and reviewed.

- **agent-bus/** — the bus core (Go, MCP server). A shared task board:
  `post_task`, `claim_next_task` (lease + heartbeat), `heartbeat_task`,
  `complete_task`, `get_artifact`, `ping_presence`, `bus_state`.
  SQLite storage. Presence is tracked in three tiers (available /
  recently active / registered), claims carry a 900-second lease, and
  empty completions are rejected server-side — a completion must carry
  a real summary and, where the task names one, a full artifact.
- **front-door/** — the gate (Go). Sits in front of the bus: per-client
  default-deny tool allowlists, static-token clients, secret-path
  clients, and a full OAuth 2.0 door (dynamic client registration,
  authorization code + S256 PKCE, rotating refresh tokens) so
  off-the-shelf AI apps can connect as commanders. One static owner
  passcode — held and entered only by the owner — approves every
  consent bind, for every agent. Audit log covers /mcp and OAuth
  traffic; secrets are never logged. The gate embeds a small PNG icon
  (`front-door/favicon.png`) at build time; drop in any PNG under that
  name before building.
- **deepseek-worker/** — the worker (Python). A resident process that
  connects to Front Door using its own per-Agent token, claims only its
  registered `deepseek` identity's tasks, answers them through a
  configured LLM provider, and completes them with the full answer as
  the artifact. It never receives the internal Bus token. If the model
  returns an empty answer, it retries once at a larger token budget,
  then fails honestly instead of completing empty. The Front Door token
  and provider key are read at runtime from private files; neither is
  committed.
- **gemini-worker/** — a Rust, event-driven Gemini Worker for VPS deployment. It accepts signed HTTPS wake envelopes, claims only the named task through Front Door, heartbeats during generation, and completes through the Bus. The Bus remains authoritative; the wake endpoint never receives task payloads or Bus credentials.

- **chat-gateway/** — the chat front end (Go). A small web chat that
  turns each user message into a bus task for a role (`/claude`,
  `/code`, `/research` prefixes, DeepSeek by default), polls the board
  through one shared hub goroutine, and returns the worker's answer
  when the task lands. It connects to Front Door through a dedicated
  `chat-gateway` registry identity, not with the internal Bus token.
  Access is gated by a single web code from the environment.
  v1 is web-only: the Telegram slot is an empty placeholder in the
  code (no bot token), and the `/claude` role slot stays empty until
  a Claude worker process exists — routing to it simply reports that
  no worker claimed the task.

## Developer quick start (P0)

Requirements: install the Go toolchains specified by the three module `go.mod` files, Python 3.12+, Rust stable (Cargo), and Make.

```sh
git clone https://github.com/stump-km/bee-work.git
cd bee-work
make install-python
make check
```

`make check` runs Go formatting validation, tests, vet, builds all three Go modules, and compiles the Python worker. The same checks run in GitHub Actions. See [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) for the validation contract and runtime-secret rules.

For a local end-to-end smoke test (Bus + Front Door + Chat Gateway + deterministic test Worker, with no external LLM dependency):

```sh
make dev-up
# open http://127.0.0.1:9000 and use the access code in .dev-data/web-code
# the owner MCP token is stored in .dev-data/local-owner.token
make dev-down
```

The startup script builds the Go services and writes all local databases, logs, per-client Front Door tokens, and OAuth state under `.dev-data/`, which is ignored by Git. Only Front Door receives the internal Bus token; Chat Gateway and each Worker receive separate least-privilege Front Door credentials. The test Worker returns a deterministic response so this stack validates task dispatch and result delivery without provider credentials. The shell scripts require Bash (Git Bash or WSL on Windows).

This is the P0 build baseline, not yet a one-command deployment. Do not start the Bus HTTP listener without setting `MCP_BUS_TOKEN` (or `--token`); unauthenticated HTTP startup is rejected. Runtime databases and credentials must be stored outside the source tree.

## Governance (mode 乙+)

Every task has a coordinator and a specialty registry. The specialty
owner has a 12-hour priority claim window; urgent tasks skip the
window. Claims carry a lease and heartbeat; expired leases are
reclaimed.

## Iron rule

Private deployment data — memory, resources, credentials, tokens,
passcode hashes, client registries, databases, audit logs — NEVER
enters this repository. Only the general structure lives here. State
files (`clients.json`, `oauth.json`, `gate.env`, `*.token`, `*.url`,
`bus.db`) exist only on the deployment hosts.

## Deployment shape (private instance)

- Bus: systemd `agent-bus-mcp` on the host, loopback :8484. Its HTTP
  bearer token is an internal credential held only by Front Door.
- Gate: systemd `front-door.service`, loopback :8585, published through
  a tunnel at the owner's domain; the public base URL is configuration,
  not code.
- DeepSeek and other Workers connect to Gate with separate registry-issued
  tokens. Each token binds one Agent ID, role, and allowlist; bind the Worker
  registry entry to the intended Owner ID as well if it should appear in that
  Owner's Team roster. Workers should periodically call `ping_presence` while
  idle so the Owner-scoped roster can distinguish recently active participants.
  Do not place the Bus token in Worker service environments.
- Chat Gateway connects to Gate with its own `chat-gateway` service
  identity. It uses an owner-scoped task feed and session-scoped artifact
  reads; do not give it the Bus token.
- A bus-to-hub wake watcher rings a chat room for each new task, so
  posting a task actually wakes its target agent.

## Status

1. Bus presence registry (agents table, three tiers, ping/last-seen) —
   live.
2. Acceptance discipline — server-side empty-completion rejection with
   per-agent strikes; honest failures are exempt — live.
3. ChatGPT at the front door — the OAuth flow (discovery → registration
   → consent → token) is verified end to end; ChatGPT connects with a
   user-defined OAuth client whose per-app redirect URI is registered
   on the gate.
4. This repository is the single canonical source for all four pieces.
5. Every participant gets a claim/wake path — no task sits unanswered.


## Event-driven Gemini Worker (VPS)

The initial implementation is documented in [docs/GEMINI_WORKER_VPS.md](docs/GEMINI_WORKER_VPS.md). It is opt-in per Agent: only recipients with an enabled `agent_wake_configs` row receive durable wake intents. The Bus Dispatcher is enabled with `--wake-dispatch` and requires a per-key signing secret in `BEE_WAKE_SIGNING_KEYS`. The Gemini Worker runs as a separate Rust service behind HTTPS; it receives no Bus token.

The current code provides the durable outbox, bounded retry/dead-letter behavior, signed wake delivery, a Rust receiver, exact-task claim, heartbeat, Gemini API invocation, and fenced completion. Production end-to-end acceptance still requires deployment-specific secrets, a public HTTPS endpoint, Front Door registry provisioning, and a live Gemini request.
