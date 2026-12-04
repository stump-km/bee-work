#!/usr/bin/env python3
"""Local-only deterministic worker for exercising the bus without an LLM provider."""
import json
import os
import time
import urllib.request

GATE_URL = os.environ.get("GATE_URL", "http://127.0.0.1:8585/mcp")
GATE_TOKEN = os.environ["GATE_TOKEN"]
ROLE = os.environ.get("WORKER_ROLE", "deepseek")
AGENT_ID = os.environ.get("WORKER_AGENT_ID", "local-test-worker")


class MCP:
    def __init__(self):
        self.session_id = None
        self.request_id = 0
        self.rpc("initialize", {
            "protocolVersion": "2025-03-26",
            "capabilities": {},
            "clientInfo": {"name": "bee-work-local-test-worker", "version": "1.0"},
        })
        self.rpc("notifications/initialized", {}, notification=True)

    def rpc(self, method, params=None, notification=False):
        self.request_id += 1
        body = {"jsonrpc": "2.0", "method": method}
        if not notification:
            body["id"] = self.request_id
        if params is not None:
            body["params"] = params
        request = urllib.request.Request(
            GATE_URL, data=json.dumps(body).encode("utf-8"), method="POST"
        )
        request.add_header("Authorization", "Bearer " + GATE_TOKEN)
        request.add_header("Content-Type", "application/json")
        request.add_header("Accept", "application/json, text/event-stream")
        if self.session_id:
            request.add_header("Mcp-Session-Id", self.session_id)
        with urllib.request.urlopen(request, timeout=30) as response:
            self.session_id = response.headers.get("Mcp-Session-Id", self.session_id)
            text = response.read().decode("utf-8")
        for line in text.splitlines():
            if line.startswith("data: "):
                return json.loads(line[6:])
        return None

    def call(self, name, arguments):
        result = self.rpc("tools/call", {"name": name, "arguments": arguments})
        if not result or "result" not in result:
            raise RuntimeError("MCP call returned no result: " + name)
        payload = result["result"]
        if payload.get("isError"):
            raise RuntimeError("MCP tool error: " + json.dumps(payload))
        if "structuredContent" in payload:
            return payload["structuredContent"]
        return payload


def main():
    print(f"local test worker online: role={ROLE} agent_id={AGENT_ID}", flush=True)
    bus = MCP()
    while True:
        try:
            claimed = bus.call("claim_next_task", {"role": ROLE, "agent_id": AGENT_ID})
            if not claimed or not claimed.get("found"):
                bus.call("ping_presence", {
                    "agent_id": AGENT_ID, "role": ROLE, "note": "idle"
                })
                time.sleep(2)
                continue
            task = claimed["task"]
            generation = task["claim_generation"]
            print("claimed", task["id"], task["title"], flush=True)
            answer = (
                "Local test worker completed this task. "
                "This deterministic response verifies claim, completion, and result delivery."
            )
            result = bus.call("complete_task", {
                "task_id": task["id"],
                "agent_id": AGENT_ID,
                "claim_generation": generation,
                "summary": answer,
                "full_content": answer,
                "artifact_key": task.get("artifact_key", ""),
            })
            print("completed", result, flush=True)
        except Exception as error:
            print("worker error:", type(error).__name__, str(error), flush=True)
            time.sleep(3)


if __name__ == "__main__":
    main()
