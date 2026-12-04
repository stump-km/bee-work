#!/usr/bin/env python3
"""Exercise the local web login -> task -> test worker -> result path."""
import http.cookiejar
import json
import pathlib
import time
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
DATA = pathlib.Path(__import__("os").environ.get("BEE_WORK_DATA_DIR", ROOT / ".dev-data"))
BASE = "http://127.0.0.1:9000"


def request(opener, path, payload=None):
    data = None if payload is None else json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(
        BASE + path,
        data=data,
        headers={"Content-Type": "application/json"},
        method="GET" if data is None else "POST",
    )
    with opener.open(req, timeout=10) as response:
        return response.status, json.loads(response.read().decode("utf-8")) if path.startswith("/api/") else response.read()


def main():
    code = (DATA / "web-code").read_text(encoding="utf-8").strip()
    cookies = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cookies))

    status, _ = request(opener, "/api/login", {"code": code})
    if status != 200:
        raise SystemExit(f"login failed: HTTP {status}")

    status, submitted = request(opener, "/api/chat", {"message": "local stack smoke test"})
    if status != 200 or not submitted.get("job_id"):
        raise SystemExit(f"chat submission failed: HTTP {status}, response={submitted}")

    job_id = submitted["job_id"]
    deadline = time.monotonic() + 45
    while time.monotonic() < deadline:
        status, job = request(opener, "/api/jobs/" + job_id)
        if status != 200:
            raise SystemExit(f"job polling failed: HTTP {status}")
        if job.get("status") != "running":
            if job.get("status") != "done":
                raise SystemExit(f"job did not complete: {job}")
            if "Local test worker completed this task" not in job.get("reply", ""):
                raise SystemExit(f"unexpected worker reply: {job.get('reply')!r}")
            print("local end-to-end smoke test passed")
            return
        time.sleep(0.5)

    diagnostics = []
    for name in ("test-worker.log", "front-door.log", "chat-gateway.log", "agent-bus.log"):
        path = DATA / name
        if path.exists():
            tail = "\\n".join(path.read_text(encoding="utf-8", errors="replace").splitlines()[-35:])
            diagnostics.append(f"--- {name} ---\\n{tail}")
    raise SystemExit(
        f"timed out waiting for test worker; diagnostics:\\n" + "\\n".join(diagnostics)
    )


if __name__ == "__main__":
    main()
