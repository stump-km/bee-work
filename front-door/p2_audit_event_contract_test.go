package main

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuditEventIncludesRequiredSecurityContext(t *testing.T) {
	var output bytes.Buffer
	audit := &Audit{out: &output}
	audit.LogEvent(AuditEvent{
		EventType: "tool_call", ActorClientID: "client-1", ActorAgentID: "agent-1",
		OwnerID: "owner-1", SessionID: "session-1", TaskID: "task-1",
		ArtifactKey: "artifact-1", Decision: "deny", ReasonCode: "not_owner",
		RequestID: "rpc-1", Method: "tools/call", Tool: "complete_task",
		Path: "/mcp", Status: 403,
	})
	line := strings.TrimSpace(output.String())
	for _, field := range []string{
		"event_id=", "event_type=tool_call", "actor_client_id=client-1",
		"actor_agent_id=agent-1", "owner_id=owner-1", "session_id=session-1",
		"task_id=task-1", "artifact_key=artifact-1", "decision=deny",
		"reason_code=not_owner", "request_id=rpc-1", "method=tools/call",
		"tool=complete_task", "path=/mcp", "status=403",
	} {
		if !strings.Contains(line, field) { t.Errorf("audit record missing %q: %s", field, line) }
	}
}

func TestRPCMetaExtractsIdentifiersWithoutTaskContent(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"complete_task","arguments":{"task_id":"task-7","session_id":"session-3","artifact_key":"artifact-9","summary":"private task body must not be logged"}}}`
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	meta := rpcAuditMeta(req)
	if meta.Method != "tools/call" || meta.Tool != "complete_task" || meta.RequestID != "42" {
		t.Fatalf("unexpected RPC metadata: %#v", meta)
	}
	if meta.TaskID != "task-7" || meta.SessionID != "session-3" || meta.ArtifactKey != "artifact-9" {
		t.Fatalf("resource identifiers missing from metadata: %#v", meta)
	}
	if strings.Contains(meta.Tool, "private task body") { t.Fatal("task body leaked into audit metadata") }
	if req.Body == nil { t.Fatal("rpcAuditMeta did not restore the request body") }
}
