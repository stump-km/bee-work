#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DATA_DIR="${BEE_WORK_DATA_DIR:-"$ROOT/.dev-data"}"
BIN_DIR="$DATA_DIR/bin"
PID_FILE="$DATA_DIR/pids"
mkdir -p "$BIN_DIR"
cd "$ROOT"

for tool in go python3; do
  command -v "$tool" >/dev/null 2>&1 || { echo "Missing prerequisite: $tool" >&2; exit 1; }
done

if [[ -f "$PID_FILE" ]]; then
  echo "A local instance may already be running (PID file: $PID_FILE)." >&2
  echo "Run scripts/dev-down.sh first, or set BEE_WORK_DATA_DIR to another directory." >&2
  exit 1
fi

if [[ ! -f "$DATA_DIR/bus-token" ]]; then
  python3 -c 'import secrets,sys; open(sys.argv[1],"w").write(secrets.token_hex(32)+"\n")' "$DATA_DIR/bus-token"
  chmod 600 "$DATA_DIR/bus-token"
fi
BUS_TOKEN="$(tr -d '\r\n' < "$DATA_DIR/bus-token")"

if [[ ! -f "$DATA_DIR/web-code" ]]; then
  python3 -c 'import secrets,sys; open(sys.argv[1],"w").write(secrets.token_urlsafe(18)+"\n")' "$DATA_DIR/web-code"
  chmod 600 "$DATA_DIR/web-code"
fi
WEB_CODE="$(tr -d '\r\n' < "$DATA_DIR/web-code")"

if [[ ! -f "$DATA_DIR/local-owner.token" ]]; then
  (cd "$ROOT/front-door" && go run . gatectl add local-owner \
    --role commander \
    --tools post_task,bus_state,get_artifact,team_command,team_status \
    --resources bus://state \
    --registry "$DATA_DIR/clients.json" \
    --token-dir "$DATA_DIR")
fi
if [[ ! -f "$DATA_DIR/local-chat-gateway.token" ]]; then
  (cd "$ROOT/front-door" && go run . gatectl add local-chat-gateway \
    --role chat-gateway --owner-id local-chat-gateway \
    --tools post_task,chat_state,get_artifact \
    --resources bus://state \
    --registry "$DATA_DIR/clients.json" \
    --token-dir "$DATA_DIR")
fi
if [[ ! -f "$DATA_DIR/local-test-worker.token" ]]; then
  (cd "$ROOT/front-door" && go run . gatectl add local-test-worker \
    --role deepseek --agent-id local-test-worker --owner-id local-owner \
    --tools claim_next_task,heartbeat_task,complete_task,ping_presence \
    --registry "$DATA_DIR/clients.json" \
    --token-dir "$DATA_DIR")
fi

echo "Building local services..."
(cd "$ROOT/agent-bus" && go build -o "$BIN_DIR/agent-bus" .)
(cd "$ROOT/front-door" && go build -o "$BIN_DIR/front-door" .)
(cd "$ROOT/chat-gateway" && go build -o "$BIN_DIR/chat-gateway" .)

: > "$PID_FILE"
start_service() {
  local name="$1"; shift
  "$@" > "$DATA_DIR/$name.log" 2>&1 &
  local pid=$!
  echo "$pid $name" >> "$PID_FILE"
}

export BUS_TOKEN
start_service agent-bus env MCP_BUS_TOKEN="$BUS_TOKEN" \
  "$BIN_DIR/agent-bus" --http 127.0.0.1:8484 --db "$DATA_DIR/bus.db"
sleep 2
start_service front-door env BUS_URL="http://127.0.0.1:8484/mcp" \
  BUS_TOKEN="$BUS_TOKEN" REGISTRY_PATH="$DATA_DIR/clients.json" \
  GATE_ADDR="127.0.0.1:8585" AUDIT_LOG_PATH="$DATA_DIR/audit.log" \
  OAUTH_STORE_PATH="$DATA_DIR/oauth.json" "$BIN_DIR/front-door"
CHAT_GATE_TOKEN="$(tr -d '\r\n' < "$DATA_DIR/local-chat-gateway.token")"
WORKER_GATE_TOKEN="$(tr -d '\r\n' < "$DATA_DIR/local-test-worker.token")"
start_service chat-gateway env GATE_URL="http://127.0.0.1:8585/mcp" \
  GATE_TOKEN="$CHAT_GATE_TOKEN" WEB_CODE="$WEB_CODE" LISTEN="127.0.0.1:9000" \
  COOKIE_SECURE=false "$BIN_DIR/chat-gateway"
start_service test-worker env GATE_URL="http://127.0.0.1:8585/mcp" \
  GATE_TOKEN="$WORKER_GATE_TOKEN" WORKER_ROLE=deepseek WORKER_AGENT_ID=local-test-worker \
  python3 "$ROOT/scripts/dev_worker.py"

for attempt in $(seq 1 30); do
  if python3 -c 'import urllib.request; urllib.request.urlopen("http://127.0.0.1:8585/healthz",timeout=1)' >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
if ! python3 -c 'import urllib.request; urllib.request.urlopen("http://127.0.0.1:8585/healthz",timeout=2)' >/dev/null 2>&1; then
  echo "Front Door did not become healthy. Inspect $DATA_DIR/front-door.log" >&2
  "$ROOT/scripts/dev-down.sh" || true
  exit 1
fi

echo "bee-work local stack is running."
echo "Chat Gateway: http://127.0.0.1:9000"
echo "Front Door:   http://127.0.0.1:8585/mcp"
echo "Owner token:  $DATA_DIR/local-owner.token"
echo "Web code:     $DATA_DIR/web-code"
echo "Runtime data: $DATA_DIR"
echo "Stop with:    scripts/dev-down.sh"
