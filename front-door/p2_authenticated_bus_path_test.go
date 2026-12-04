package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAuthenticatedFrontDoorRequestReachesBusWithRegistryIdentity(t *testing.T) {
	var receivedPost PostTaskInput
	var receivedCancel CancelTaskInput

	busMCP := mcp.NewServer(&mcp.Implementation{Name: "bus-test", Version: "test"}, nil)
	mcp.AddTool(busMCP, &mcp.Tool{Name: "post_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in PostTaskInput) (*mcp.CallToolResult, PostTaskOutput, error) {
		receivedPost = in
		return nil, PostTaskOutput{ID: "task-0001", Status: "pending", TargetRole: in.TargetRole}, nil
	})
	mcp.AddTool(busMCP, &mcp.Tool{Name: "cancel_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in CancelTaskInput) (*mcp.CallToolResult, CancelTaskOutput, error) {
		receivedCancel = in
		return nil, CancelTaskOutput{ID: in.TaskID, Status: "cancelled"}, nil
	})
	busHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return busMCP }, nil)
	busHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bus-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		busHandler.ServeHTTP(w, r)
	}))
	defer busHTTP.Close()

	registry := &RegistryStore{path: filepath.Join(t.TempDir(), "clients.json")}
	if err := registry.Upsert(Client{
		Name: "owner-console", ClientID: "client-real", OwnerID: "owner-real",
		TokenHash: hashToken("owner-token"), Role: "commander",
		AllowedTools: []string{"post_task", "cancel_task"},
	}); err != nil { t.Fatal(err) }
	if err := registry.Upsert(Client{
		Name: "worker-client", ClientID: "worker-client", AgentID: "worker-1",
		TokenHash: hashToken("worker-token"), Role: "researcher",
		AllowedTools: []string{"cancel_task"},
	}); err != nil { t.Fatal(err) }

	audit, err := NewAudit(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil { t.Fatal(err) }
	gate := &Gate{bus: &Bus{url: busHTTP.URL, tok: "bus-secret"}, registry: registry, audit: audit}
	gateHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		client, ok := clientFromContext(r.Context())
		if !ok { return gate.buildServer(Client{}) }
		return gate.buildServer(client)
	}, nil)
	gateHTTP := httptest.NewServer(gate.authAudit(gateHandler))
	defer gateHTTP.Close()

	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "gate-integration-test", Version: "test"}, nil)
		session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
			Endpoint: gateHTTP.URL,
			HTTPClient: &http.Client{Transport: authRT{tok: token, base: http.DefaultTransport}},
		}, nil)
		if err != nil { t.Fatalf("connect through Front Door: %v", err) }
		t.Cleanup(func() { _ = session.Close() })
		return session
	}

	ownerSession := connect("owner-token")
	postResult, err := ownerSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "post_task",
		Arguments: map[string]any{
			"title": "integration task", "target_role": "researcher", "payload": "verify identity binding",
			"owner_id": "attacker-owner", "client_id": "attacker-client", "created_by": "attacker",
		},
	})
	if err != nil { t.Fatalf("authenticated post_task through Gate failed: %v", err) }
	if postResult.IsError { t.Fatalf("post_task returned MCP error: %#v", postResult.Content) }
	if receivedPost.OwnerID != "owner-real" || receivedPost.ClientID != "client-real" || receivedPost.CreatedBy != "owner-console" {
		t.Fatalf("Bus received untrusted task identity: owner=%q client=%q creator=%q", receivedPost.OwnerID, receivedPost.ClientID, receivedPost.CreatedBy)
	}

	cancelResult, err := ownerSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "cancel_task", Arguments: map[string]any{"task_id": "task-0001", "owner_id": "attacker-owner"},
	})
	if err != nil { t.Fatalf("authenticated cancel_task through Gate failed: %v", err) }
	if cancelResult.IsError { t.Fatalf("cancel_task returned MCP error: %#v", cancelResult.Content) }
	if receivedCancel.OwnerID != "owner-real" || receivedCancel.TaskID != "task-0001" {
		t.Fatalf("Bus received untrusted cancellation identity: %#v", receivedCancel)
	}

	workerSession := connect("worker-token")
	_, err = workerSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "cancel_task", Arguments: map[string]any{"task_id": "task-0001", "owner_id": "owner-real"},
	})
	if err == nil { t.Fatal("Worker role was allowed to invoke cancel_task through Front Door") }

	unauthorizedClient := mcp.NewClient(&mcp.Implementation{Name: "unauthorized-test", Version: "test"}, nil)
	_, err = unauthorizedClient.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: gateHTTP.URL,
		HTTPClient: &http.Client{Transport: authRT{tok: "not-a-token", base: http.DefaultTransport}},
	}, nil)
	if err == nil { t.Fatal("unauthenticated client connected to Front Door") }

	// Keep JSON serialization in this test as an explicit assertion that
	// the identity-bearing inputs remain ordinary MCP structured payloads.
	if _, err := json.Marshal(receivedPost); err != nil { t.Fatalf("marshal forwarded Bus input: %v", err) }
}
