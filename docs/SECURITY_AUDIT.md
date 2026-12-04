# Security audit — bee-work

**Review scope:** Front Door authentication and authorization, Bus trust boundary, Worker/Chat Gateway credentials, Owner/Session isolation, OAuth lifecycle, task state transitions, and audit logging.

**Result:** source-level P2 controls are implemented and covered by CI. Production deployment acceptance remains conditional on the deployment checklist below.

## Verified controls

- **Credential separation:** only Front Door receives the internal Bus bearer token. Workers and Chat Gateway connect through Front Door using distinct registry-issued credentials. The local stack follows the same topology.
- **Worker identity:** Front Door binds Worker role and Agent ID from the registry and overwrites caller-supplied values. Worker allowlists expose only task execution and presence tools.
- **Chat Gateway scope:** its dedicated service identity receives an owner-scoped task feed. Artifact reads require the browser Session ID and are forwarded as session-only reads. Ordinary owner clients cannot invoke the internal Chat Gateway feed.
- **Owner isolation:** Owner ID takes precedence over a shared Client ID in tenant state and roster filtering. Cross-owner artifact/state tests cover the boundary.
- **OAuth:** access-token revocation invalidates the associated refresh-token family; unknown and foreign tokens are handled without disclosing token existence.
- **Task integrity:** cancellation/completion races across independent BusStore instances have one terminal winner; stale claim generations cannot complete a reclaimed task; authorization rejection tests assert no state side effects.
- **Audit:** Front Door emits structured JSONL events with event identity/time, actor Client/Agent/Owner, Session/Task/Parent Request/Artifact identifiers, decision, reason code, request correlation ID, method/tool/path/status. Tests verify that bearer credentials, OAuth client secrets, access/refresh tokens, and task payloads are not written to the audit log.

## Deployment requirements

1. Bind the Bus HTTP listener to loopback or an equivalently private service network. The Bus bearer token must exist only in the Bus and Front Door service environments.
2. Configure each Worker with GATE_URL and a per-Agent GATE_TOKEN_FILE. Its registry entry must bind the correct Agent ID, role, and minimum tool allowlist.
3. Configure Chat Gateway with GATE_URL and its own GATE_TOKEN; its registry role must be chat-gateway, with the owner-scoped task feed and artifact-read permissions only.
4. Do not pass MCP_BUS_TOKEN / BUS_TOKEN to Worker or Chat Gateway service units. Do not publish the Bus listener through a tunnel or reverse proxy.
5. Restrict the audit log file and runtime state directory to the service account. Configure retention and backup outside the repository.

## Residual risks and explicit trust assumptions

- **No signed per-request actor envelope:** Bus authenticates the Front Door process with its internal bearer token; it does not independently validate a cryptographic actor claim on every tool call. This is acceptable only while Bus remains private to Front Door and the token is not distributed. Any design that exposes Bus to additional services or networks must add signed, time-bounded actor claims and Bus-side verification first.
- **Audit tamper evidence:** audit events are structured and appended by the application, but the local file is not a WORM store or hash-chained ledger. A host administrator with filesystem access can alter it. Deployments requiring forensic-grade immutability need external append-only log shipping or tamper-evident storage.
- **Production unit files:** this repository does not contain the private production systemd/service definitions. The deployment requirements above therefore need operator verification before declaring production deployment acceptance.

## Acceptance decision

P2 source-code controls are complete. Production deployment acceptance is **not** inferred from CI or the local-stack smoke test; it remains open until the production service environment and network boundary are checked against the deployment requirements.
