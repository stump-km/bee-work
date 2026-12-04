package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAuthenticatedFrontDoorBindsIdentityAndRevocationIsImmediate(t *testing.T) {
	registry := &RegistryStore{path: filepath.Join(t.TempDir(), "clients.json")}
	enabled := true
	client := Client{
		Name: "owner-console", ClientID: "client-console", OwnerID: "owner-primary",
		Role: "commander", TokenHash: hashToken("static-secret"),
		AllowedTools: []string{"post_task", "bus_state"}, AllowedResources: []string{"bus://state"},
		Enabled: &enabled,
	}
	if err := registry.Upsert(client); err != nil {
		t.Fatal(err)
	}
	audit, err := NewAudit(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	gate := &Gate{registry: registry, audit: audit, publicBaseURL: "https://gate.example.test"}

	called := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		bound, ok := clientFromContext(r.Context())
		if !ok {
			t.Error("authenticated request did not receive client identity")
		}
		if bound.ClientID != "client-console" || bound.OwnerID != "owner-primary" || bound.Role != "commander" {
			t.Errorf("unexpected authenticated identity: %+v", bound)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	handler := gate.authAudit(next)

	request := func(token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if got := request("static-secret"); got.Code != http.StatusNoContent {
		t.Fatalf("valid token status = %d, want 204", got.Code)
	}
	if called != 1 {
		t.Fatalf("authenticated downstream calls = %d, want 1", called)
	}

	disabled := false
	client.Enabled = &disabled
	if err := registry.Upsert(client); err != nil {
		t.Fatal(err)
	}
	if got := request("static-secret"); got.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", got.Code)
	}
	if called != 1 {
		t.Fatalf("revoked request reached downstream handler; calls=%d", called)
	}
	if got := request("wrong-secret"); got.Code != http.StatusUnauthorized {
		t.Fatalf("invalid token status = %d, want 401", got.Code)
	}
}

func TestClientRoleAndAllowlistRemainDefaultDeny(t *testing.T) {
	commander := Client{
		Name: "commander", Role: "commander",
		AllowedTools:     []string{"post_task", "bus_state"},
		AllowedResources: []string{"bus://state"},
	}
	if ownerIDForClient(commander) != "commander" {
		t.Fatal("commander did not resolve to its default Owner ID")
	}
	if !commander.allowsTool("post_task") || !commander.allowsTool("bus_state") {
		t.Fatal("explicitly allowed commander tools were denied")
	}
	for _, denied := range []string{"claim_next_task", "complete_task", "get_artifact"} {
		if commander.allowsTool(denied) {
			t.Errorf("commander unexpectedly allowed %s", denied)
		}
	}
	if !commander.allowsResource("bus://state") || commander.allowsResource("bus://private") {
		t.Fatal("resource allowlist did not enforce exact-match default-deny behavior")
	}

	worker := Client{Name: "worker-1", Role: "researcher", AllowedTools: []string{"claim_next_task", "complete_task"}}
	if ownerIDForClient(worker) != "" {
		t.Fatal("worker unexpectedly acquired an Owner ID")
	}
	if worker.allowsTool("post_task") || worker.allowsTool("bus_state") {
		t.Fatal("worker unexpectedly received owner-facing tools")
	}
	if !worker.allowsTool("claim_next_task") || !worker.allowsTool("complete_task") {
		t.Fatal("worker's explicit execution tools were denied")
	}
}


func TestAuthenticatedMCPIdentityFlowsThroughFrontDoorToBus(t *testing.T) {
	postedTasks := make(chan PostTaskInput, 1)
	claimedTasks := make(chan ClaimTaskInput, 1)
	busMCP := mcp.NewServer(&mcp.Implementation{Name: "test-bus", Version: "test"}, nil)
	mcp.AddTool(busMCP, &mcp.Tool{Name: "post_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in PostTaskInput) (*mcp.CallToolResult, PostTaskOutput, error) {
		postedTasks <- in
		return nil, PostTaskOutput{ID: "task-1", Status: "pending", TargetRole: in.TargetRole}, nil
	})
	mcp.AddTool(busMCP, &mcp.Tool{Name: "claim_next_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in ClaimTaskInput) (*mcp.CallToolResult, ClaimTaskOutput, error) {
		claimedTasks <- in
		return nil, ClaimTaskOutput{Found: false}, nil
	})
	busHTTP := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return busMCP }, nil))
	defer busHTTP.Close()

	registry := &RegistryStore{path: filepath.Join(t.TempDir(), "clients.json")}
	enabled := true
	commander := Client{
		Name: "owner-console", ClientID: "client-owner", OwnerID: "owner-1", Role: "commander",
		TokenHash: hashToken("owner-token"), AllowedTools: []string{"post_task"}, Enabled: &enabled,
	}
	worker := Client{
		Name: "research-worker", ClientID: "client-worker", AgentID: "agent-research-1", Role: "researcher",
		TokenHash: hashToken("worker-token"), AllowedTools: []string{"claim_next_task"}, Enabled: &enabled,
	}
	if err := registry.Upsert(commander); err != nil { t.Fatal(err) }
	if err := registry.Upsert(worker); err != nil { t.Fatal(err) }
	audit, err := NewAudit(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil { t.Fatal(err) }
	gate := &Gate{bus: &Bus{url: busHTTP.URL, tok: "bus-test-token"}, registry: registry, audit: audit}
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		client, ok := clientFromContext(r.Context())
		if !ok { return gate.buildServer(Client{}) }
		return gate.buildServer(client)
	}, nil)
	// Keep this integration test focused on MCP identity forwarding. The
	// authAudit middleware's token rejection and revocation behavior is
	// independently covered above; rpcMeta body inspection is not needed here.
	authenticatedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, ok := gate.resolveClient(requestToken(r))
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), clientCtxKey{}, client)
		mcpHandler.ServeHTTP(w, r.WithContext(ctx))
	})
	gateHTTP := httptest.NewServer(authenticatedHandler)
	defer gateHTTP.Close()

	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		base := http.DefaultTransport.(*http.Transport).Clone()
		client := mcp.NewClient(&mcp.Implementation{Name: "front-door-e2e-test", Version: "test"}, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: gateHTTP.URL,
			HTTPClient: &http.Client{Transport: authRT{tok: token, base: base}},
		}, nil)
		if err != nil { t.Fatalf("connect authenticated MCP client: %v", err) }
		t.Cleanup(func() { _ = session.Close() })
		return session
	}

	ownerSession := connect("owner-token")
	ownerCtx, ownerCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer ownerCancel()
	ownerResult, err := ownerSession.CallTool(ownerCtx, &mcp.CallToolParams{Name: "post_task", Arguments: map[string]any{
		"title": "identity binding", "target_role": "researcher", "payload": "test",
		"owner_id": "forged-owner", "client_id": "forged-client", "created_by": "forged-creator",
	}})
	if err != nil { t.Fatal(err) }
	if ownerResult.IsError { t.Fatalf("owner post_task failed: %+v", ownerResult) }
	gotPost := <-postedTasks
	if gotPost.OwnerID != "owner-1" || gotPost.ClientID != "client-owner" || gotPost.CreatedBy != "owner-console" {
		t.Fatalf("Front Door forwarded caller-controlled identity: owner=%q client=%q creator=%q", gotPost.OwnerID, gotPost.ClientID, gotPost.CreatedBy)
	}

	workerSession := connect("worker-token")
	workerCtx, workerCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer workerCancel()
	workerResult, err := workerSession.CallTool(workerCtx, &mcp.CallToolParams{Name: "claim_next_task", Arguments: map[string]any{
		"role": "admin", "agent_id": "forged-agent",
	}})
	if err != nil { t.Fatal(err) }
	if workerResult.IsError { t.Fatalf("worker claim_next_task failed: %+v", workerResult) }
	gotClaim := <-claimedTasks
	if gotClaim.Role != "researcher" || gotClaim.AgentID != "agent-research-1" {
		t.Fatalf("Front Door forwarded caller-controlled worker identity: role=%q agent=%q", gotClaim.Role, gotClaim.AgentID)
	}

}
