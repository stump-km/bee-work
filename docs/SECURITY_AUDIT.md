# Security audit — bee-work

**Review scope:** Front Door authentication and authorization, Bus trust boundary, Worker/Chat Gateway credentials, Owner/Session isolation, OAuth lifecycle, task state transitions, and audit logging.

**Result:** source-level P2 controls and the P4 M2 owner-team authorization boundary are implemented and covered by CI. Production deployment acceptance remains conditional on the deployment checklist below.

## Verified controls

- **Credential separation:** only Front Door receives the internal Bus bearer token. Workers and Chat Gateway connect through Front Door using distinct registry-issued credentials. The local stack follows the same topology.
- **Signed actor context:** every Front Door → Bus HTTP exchange carries an HMAC envelope binding Client/Agent/Owner/Role, method, request URI, timestamp, nonce, and full request-body hash. Bus verifies the signature and body hash before MCP dispatch, enforces a 60-second timestamp window, and rejects nonce replay. Unsigned and tampered requests are rejected.
- **Worker identity:** Front Door binds Worker role and Agent ID from the registry and overwrites caller-supplied values. Worker allowlists expose only task execution and presence tools.
- **Chat Gateway scope:** its dedicated service identity receives an owner-scoped task feed. Artifact reads require the browser Session ID and are forwarded as session-only reads. Ordinary owner clients cannot invoke the internal Chat Gateway feed.
- **Owner isolation:** Owner ID takes precedence over a shared Client ID in tenant state and roster filtering. Cross-owner artifact/state tests cover the boundary.
- **Team command authority:** `team_command` and `team_status` are exposed only to Commander clients with a registry-bound Owner ID. Front Door overwrites Owner/Client/session fields; Bus verifies those fields against the signed actor context. Worker roles remain denied even if their allowlist includes the tool names.
- **Team audience privacy:** Team audience resolution uses only the current Owner's associated presence records. The global roster contributes only a coarse availability tier; global timestamps and empty-completion strike counts are not returned to tenant clients.
- **OAuth:** access-token revocation invalidates the associated refresh-token family; unknown and foreign tokens are handled without disclosing token existence.
- **Task integrity:** cancellation/completion races across independent BusStore instances have one terminal winner; stale claim generations cannot complete a reclaimed task; authorization rejection tests assert no state side effects.
- **Audit:** Front Door emits structured JSONL events with event identity/time, actor Client/Agent/Owner, Session/Task/Parent Request/Artifact identifiers, decision, reason code, request correlation ID, method/tool/path/status. Tests verify that bearer credentials, OAuth client secrets, access/refresh tokens, and task payloads are not written to the audit log.

## Deployment requirements

1. Bind the Bus HTTP listener to loopback or an equivalently private service network. The Bus bearer token must exist only in the Bus and Front Door service environments.
2. Configure each Worker with GATE_URL and a per-Agent GATE_TOKEN_FILE. Its registry entry must bind the correct Agent ID, role, minimum tool allowlist, and the Owner ID whose Team roster it is allowed to join. Workers should call `ping_presence` while idle to refresh that Owner-scoped association.
3. Configure Chat Gateway with GATE_URL and its own GATE_TOKEN; its registry role must be chat-gateway, with the owner-scoped task feed and artifact-read permissions only.
4. Do not pass MCP_BUS_TOKEN / BUS_TOKEN to Worker or Chat Gateway service units. Do not publish the Bus listener through a tunnel or reverse proxy.
5. Restrict the audit log file and runtime state directory to the service account. Configure retention and backup outside the repository.

## Residual risks and explicit trust assumptions

- **HMAC key derivation:** the actor-signing key is domain-separated and derived from the internal Bus bearer token rather than stored as a second secret. A process that obtains the Bus token can therefore forge actor envelopes. Keep that token exclusively in Bus and Front Door service environments; never distribute it to Workers, Chat Gateway, or other services.
- **Audit tamper evidence:** audit events are structured and appended by the application, but the local file is not a WORM store or hash-chained ledger. A host administrator with filesystem access can alter it. Deployments requiring forensic-grade immutability need external append-only log shipping or tamper-evident storage.
- **Team session granularity:** owner-facing MCP team sessions are currently scoped to the registered Client ID (`mcp-client:<client_id>`), not to an individual ChatGPT conversation ID. Multiple conversations using the same registered Client share the same Team request visibility. A future trusted per-conversation session binding would be required for finer isolation.
- **Production unit files:** this repository does not contain the private production systemd/service definitions. The deployment requirements above therefore need operator verification before declaring production deployment acceptance.

## Acceptance decision

P2 source-code controls and the local-stack topology are complete. CI verifies the signed Gate → Bus boundary and the end-to-end local stack. Production deployment acceptance remains conditional: if a separate production deployment is introduced, its service environments and network boundary must be checked against the deployment requirements.
