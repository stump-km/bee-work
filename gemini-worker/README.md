# Gemini Worker (VPS)

A Rust HTTP worker for bee-work event-wake tasks. It receives a minimal signed wake envelope, verifies it, records a short-lived receipt, coalesces concurrent in-process execution, and relies on the Bus claim to fence replays across restarts; it claims only the exact task through Front Door, heartbeats during model execution, invokes Gemini, and commits through `complete_task`. The Bus remains authoritative; an HTTP 202 is only wake receipt.

## Required environment

`AGENT_ID`, `WAKE_KEY_ID`, `WAKE_SHARED_SECRET` (at least 32 bytes), `FRONT_DOOR_MCP_URL`, `FRONT_DOOR_TOKEN`, and `GEMINI_API_KEY`. Optional: `LISTEN_ADDR` (default `127.0.0.1:8787`), `AGENT_ROLE` (default `gemini`), `GEMINI_MODEL` (default `gemini-2.5-flash`), `GEMINI_API_BASE_URL` (default `https://generativelanguage.googleapis.com/v1beta/models`; override only for a trusted compatible endpoint or local test fixture), `HEARTBEAT_INTERVAL_SECS` (default 300), `PRESENCE_INTERVAL_SECS` (default 60, bounded to 30–90), `MAX_CONCURRENT_TASKS` (default 2, bounded to 1–8), `GEMINI_REQUEST_TIMEOUT_SECS` (default 1800), and `WAKE_DB_PATH`.

The raw wake secret must be identical to the corresponding key value in the Bus `BEE_WAKE_SIGNING_KEYS` JSON map. Never commit secrets or put them in task payloads. The Front Door token must belong to the configured Agent and allow only `claim_next_task`, `heartbeat_task`, and `complete_task`.

## Build and run

```sh
cd gemini-worker
cargo test
cargo build --release
```

Run behind a TLS reverse proxy. Expose only `POST /wake` and `GET /healthz`; do not expose the Bus HTTP listener publicly. The reverse proxy must preserve the exact request body and the three `X-Bee-Wake-* ` headers. Use a dedicated Unix user and a private data directory for `wake-receipts.sqlite`.

This worker is an initial runtime implementation. Live Gemini execution requires a valid API key, a reachable Front Door, an Agent registry entry, a wake endpoint configuration in the Bus database, and a running Bus dispatcher. Do not treat compilation or a local fixture as proof of production deployment.
