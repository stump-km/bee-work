# Gemini Worker VPS deployment

## Topology

```text
Owner MCP client
  -> Front Door (Owner identity)
  -> Bus / SQLite
       | atomic team delivery + wake_outbox
       v
  Bus wake dispatcher (--wake-dispatch)
       | signed HTTPS envelope (IDs only)
       v
  TLS reverse proxy
       -> Rust Gemini Worker (/wake)
            | exact task claim / heartbeat / complete
            v
          Front Door (Gemini Worker identity)
            -> Bus
```

The dispatcher runs alongside the Bus process on the same VPS and uses the Bus database locally. It does not expose an additional public API. Only Front Door is exposed for MCP traffic. The Worker is exposed only through a public HTTPS reverse proxy on its dedicated wake path.

## 1. Build the Worker

Install Rust stable and build:

```sh
cd gemini-worker
cargo test
cargo build --release
sudo install -m 0755 target/release/bee-gemini-worker /opt/bee-work/bin/bee-gemini-worker
```

Create a dedicated service account and state directory:

```sh
sudo useradd --system --home /nonexistent --shell /usr/sbin/nologin bee-worker
sudo install -d -o bee-worker -g bee-worker -m 0750 /var/lib/bee-work/gemini-worker
sudo install -d -o root -g root -m 0755 /etc/bee-work
```

## 2. Provision the Front Door Agent identity

Create a Worker client in the private Front Door registry with a stable Agent ID, role `gemini`, the intended Owner ID, and only these tools: `claim_next_task`, `heartbeat_task`, `complete_task`, and `ping_presence`. The Worker refreshes Owner-scoped presence every 60 seconds while idle; it does not poll for tasks. Concurrent Gemini executions are bounded by `MAX_CONCURRENT_TASKS` (default 2, allowed range 1–8). When at capacity, the Worker returns HTTP 429; the Dispatcher defers the outbox row for 30 seconds without consuming the delivery retry budget, then retries. For example, run the existing Front Door admin CLI on the host (replace the Owner ID and registry paths with the deployment's actual values):

```sh
./front-door gatectl add gemini-worker \
  --role gemini \
  --agent-id gemini-agent-1 \
  --owner-id <OWNER_ID> \
  --tools claim_next_task,heartbeat_task,complete_task,ping_presence
```

The command writes a one-time token file in the registry directory (or the configured token directory). Copy its contents into the private Worker environment file as `FRONT_DOOR_TOKEN`; do not commit the token file. The Worker token must be a dedicated Front Door credential; never give it `MCP_BUS_TOKEN`.

The Bus claim input now accepts an optional `task_id`. The Front Door wrapper injects the registered role and Agent ID and forwards that exact task ID. This prevents a wake for one delivery from accidentally claiming an older role-queue task.

## 3. Configure the endpoint and signing key

Choose a unique key ID, for example `gemini-vps-2026-01`. Generate at least 32 random bytes and store the same secret in two private places: the Bus service environment as a JSON map under `BEE_WAKE_SIGNING_KEYS`, and the Worker environment as `WAKE_SHARED_SECRET`. The raw secret must never be committed or stored in the Bus database.

Example Bus environment value (replace the placeholder locally; do not paste a real secret into Git):

```sh
BEE_WAKE_SIGNING_KEYS='{"gemini-vps-2026-01":"REPLACE_WITH_32_BYTE_OR_LONGER_RANDOM_SECRET"}'
```

Register the HTTPS endpoint in the Bus database using an administrator shell on the VPS. This is trusted deployment configuration, not a task or Owner command:

```sql
INSERT INTO agent_wake_configs
  (agent_id, endpoint_url, key_id, enabled, created_at, updated_at)
VALUES
  ('gemini-agent-1', 'https://gemini-worker.example.com/wake',
   'gemini-vps-2026-01', 1,
   strftime('%Y-%m-%dT%H:%M:%f000000Z','now'),
   strftime('%Y-%m-%dT%H:%M:%f000000Z','now'))
ON CONFLICT(agent_id) DO UPDATE SET
  endpoint_url=excluded.endpoint_url,
  key_id=excluded.key_id,
  enabled=excluded.enabled,
  updated_at=excluded.updated_at;
```

Only use a public HTTPS hostname. The dispatcher rejects loopback, private, link-local, multicast, and unspecified DNS answers; it pins the resolved public IP for the connection and does not follow redirects. Endpoint changes require trusted host administration and should be audited operationally.

## 4. Configure TLS reverse proxy

Bind the Worker to loopback where possible:

```
LISTEN_ADDR=127.0.0.1:8787
```

Example Caddy site:

```
gemini-worker.example.com {
    reverse_proxy 127.0.0.1:8787
}
```

Restrict the public firewall to HTTPS. Do not expose port 8787 directly. The reverse proxy must preserve the request body and the `X-Bee-Wake-Key-ID`, `X-Bee-Wake-Timestamp`, and `X-Bee-Wake-Signature` headers.

## 5. Worker environment and systemd

Create `/etc/bee-work/gemini-worker.env` with root-only permissions:

```sh
LISTEN_ADDR=127.0.0.1:8787
AGENT_ID=gemini-agent-1
AGENT_ROLE=gemini
WAKE_KEY_ID=gemini-vps-2026-01
WAKE_SHARED_SECRET=REPLACE_WITH_THE_SAME_RANDOM_SECRET
FRONT_DOOR_MCP_URL=https://gate.example.com/mcp
FRONT_DOOR_TOKEN=REPLACE_WITH_DEDICATED_WORKER_TOKEN
GEMINI_API_KEY=REPLACE_WITH_GEMINI_API_KEY
GEMINI_MODEL=gemini-2.5-flash
HEARTBEAT_INTERVAL_SECS=300
PRESENCE_INTERVAL_SECS=60
MAX_CONCURRENT_TASKS=2
GEMINI_REQUEST_TIMEOUT_SECS=1800
WAKE_DB_PATH=/var/lib/bee-work/gemini-worker/wake-receipts.sqlite
```

```sh
sudo chmod 0600 /etc/bee-work/gemini-worker.env
sudo chown root:root /etc/bee-work/gemini-worker.env
sudo cp deploy/systemd/bee-gemini-worker.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now bee-gemini-worker
```

Install the Bus with `--wake-dispatch` and set `BEE_WAKE_SIGNING_KEYS` in its private environment file. Restart the Bus after changing dispatcher environment values. The dispatcher is opt-in; without the flag or signing-key map it does not deliver wake requests.

## 6. Acceptance matrix

Before enabling a production Agent, run the Worker-side signed-wake integration fixture with `cd gemini-worker && cargo test m34_signed_wake_runs_claim_gemini_and_completion_pipeline`. This test uses local mock Front Door and Gemini endpoints; `GEMINI_API_BASE_URL` exists to support this deterministic fixture and should remain at its Google default in production.

Before enabling a production Agent, test:

1. A direct Owner team command creates exactly one delivery, one child task, and one outbox row in a single transaction.
2. The Worker appears in the intended Owner's roster as available/recently active while its presence heartbeat is healthy; it does not poll the task queue while idle.
3. A role/broadcast command creates one independent child task and outbox row per configured event-wake participant; non-event Agents do not receive outbox rows.
4. A valid wake reaches the Worker and returns HTTP 202; the Worker claims only the named task and verifies Agent and delivery IDs.
5. The Worker heartbeats during a long model call and completes with the exact claim generation.
6. Duplicate, malformed, expired, wrong-key, wrong-Agent, and tampered-body wake requests are rejected or idempotently acknowledged as appropriate.
7. When the Worker is at its concurrency limit, it returns HTTP 429; the Dispatcher defers the outbox row for 30 seconds without consuming a retry attempt, then retries after capacity is available.
8. Dispatcher timeout, non-2xx response, process restart, expired dispatcher lease, and dead-letter budget behave as specified.
9. Kill the Worker during model execution; after the Bus lease expires, dispatcher reconciliation reissues a wake and the next claim generation fences the old attempt.
10. A stale completion from the previous generation is rejected; a different Owner/Client cannot read the task or artifact.
11. Verify no prompt, artifact body, task title, Front Door token, Gemini key, or wake secret appears in wake envelopes or logs.

M3.4 is accepted only after this matrix passes on the actual VPS with the real Front Door registry and an Owner MCP session. A local unit test or a successful build is not a substitute.

## 7. Operations and dead-letter recovery

Check the Worker service and public health endpoint:

```sh
sudo systemctl status bee-gemini-worker
sudo journalctl -u bee-gemini-worker -n 100 --no-pager
curl -fsS https://gemini-worker.example.com/healthz
```

Inspect outbox state using the Bus SQLite database on the Bus host:

```sql
SELECT state, COUNT(*) FROM wake_outbox GROUP BY state;
SELECT event_id, agent_id, task_id, state, attempts, next_attempt_at, last_error
FROM wake_outbox
WHERE state IN ('pending', 'leased', 'dead_letter')
ORDER BY updated_at DESC
LIMIT 100;
```

A dead-letter row is not proof that the task failed; it means wake delivery exhausted its retry budget. First correct the endpoint, DNS/TLS, signing key, or Worker availability. Then verify that the Bus task is still pending or has an expired lease before requeueing that specific event. Example, after replacing the event ID with the inspected value:

```sql
UPDATE wake_outbox
SET state='pending', attempts=0, next_attempt_at=strftime('%Y-%m-%dT%H:%M:%f000000Z','now'),
    lease_owner='', lease_expires='', last_error='', updated_at=strftime('%Y-%m-%dT%H:%M:%f000000Z','now')
WHERE event_id='wake-REPLACE_WITH_TASK_ID' AND state='dead_letter';
```

Do not requeue every dead-letter row indiscriminately. Never place prompt text or credentials in the outbox.

