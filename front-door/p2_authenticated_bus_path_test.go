package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAuthenticatedFrontDoorRequestReachesBusWithRegistryIdentity(t *testing.T) {
	var receivedPost PostTaskInput
	var receivedCancel CancelTaskInput
	var receivedPing PingPresenceInput

	busMCP := mcp.NewServer(&mcp.Implementation{Name: "bus-test", Version: "test"}, nil)
	mcp.AddTool(busMCP, &mcp.Tool{Name: "post_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in PostTaskInput) (*mcp.CallToolResult, PostTaskOutput, error) {
		receivedPost = in
		return nil, PostTaskOutput{ID: "task-0001", Status: "pending", TargetRole: in.TargetRole}, nil
	})
	mcp.AddTool(busMCP, &mcp.Tool{Name: "cancel_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in CancelTaskInput) (*mcp.CallToolResult, CancelTaskOutput, error) {
		receivedCancel = in
		return nil, CancelTaskOutput{ID: in.TaskID, Status: "cancelled"}, nil
	})
	mcp.AddTool(busMCP, &mcp.Tool{Name: "ping_presence"}, func(ctx context.Context, req *mcp.CallToolRequest, in PingPresenceInput) (*mcp.CallToolResult, PingPresenceOutput, error) {
		receivedPing = in
		return nil, PingPresenceOutput{AgentID: in.AgentID, LastSeen: "2026-12-04T00:00:00Z"}, nil
	})
	busHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return busMCP }, nil)
	busHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bus-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		busHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(busHTTP.Close)

	registry := &RegistryStore{path: filepath.Join(t.TempDir(), "clients.json")}
	if err := registry.Upsert(Client{
		Name: "owner-console", ClientID: "client-real", OwnerID: "owner-real",
		TokenHash: hashToken("owner-token"), Role: "commander",
		AllowedTools: []string{"post_task", "cancel_task", "ping_presence"},
	}); err != nil { t.Fatal(err) }
	if err := registry.Upsert(Client{
		Name: "worker-client", ClientID: "worker-client", AgentID: "worker-1",
		TokenHash: hashToken("worker-token"), Role: "researcher",
		AllowedTools: []string{"cancel_task", "ping_presence"},
	}); err != nil { t.Fatal(err) }
	oauthStore, oauthAccess, _ := newOAuthRevocationTestStore(t)
	if err := registry.Upsert(Client{
		Name: "registry-owner", ClientID: "oauth-client-1", OwnerID: "oauth-owner",
		Role: "commander", AllowedTools: []string{"post_task"},
	}); err != nil { t.Fatal(err) }

	audit, err := NewAudit(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil { t.Fatal(err) }
	gate := &Gate{bus: &Bus{url: busHTTP.URL, tok: "bus-secret"}, registry: registry, audit: audit, oauth: oauthStore}
	if bound, ok := oauthStore.ResolveAccess(oauthAccess); !ok || bound != "registry-owner" {
		t.Fatalf("OAuth test fixture access token did not resolve: bound=%q ok=%v", bound, ok)
	}
	if _, ok := registry.Get("registry-owner"); !ok {
		t.Fatal("OAuth-bound registry identity was not persisted")
	}
	if _, ok := gate.resolveClient(oauthAccess); !ok {
		t.Fatal("Gate could not resolve the OAuth access token to its registry identity")
	}
	if _, ok := registry.Lookup("owner-token"); !ok {
		t.Fatal("static commander token disappeared from registry")
	}
	if _, ok := registry.Lookup("worker-token"); !ok {
		t.Fatal("static Worker token disappeared from registry")
	}
	if _, ok := gate.resolveClient("worker-token"); !ok {
		t.Fatal("Gate could not resolve the static Worker token")
	}
	gateHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		client, ok := clientFromContext(r.Context())
		if !ok { return gate.buildServer(Client{}) }
		return gate.buildServer(client)
	}, nil)
	mux := http.NewServeMux()
	mux.Handle("/mcp", gate.authAudit(gateHandler))
	mux.Handle("/revoke", gate.oauthAudit(gate.handleRevoke))
	gateHTTP := httptest.NewServer(mux)
	t.Cleanup(gateHTTP.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "gate-integration-test", Version: "test"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: gateHTTP.URL,
			HTTPClient: &http.Client{Transport: authRT{tok: token, base: http.DefaultTransport}},
		}, nil)
		if err != nil { t.Fatalf("connect through Front Door: %v", err) }
		t.Cleanup(func() { _ = session.Close() })
		return session
	}

	ownerSession := connect("owner-token")
	postResult, err := ownerSession.CallTool(ctx, &mcp.CallToolParams{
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

	cancelResult, err := ownerSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "cancel_task", Arguments: map[string]any{"task_id": "task-0001", "owner_id": "attacker-owner"},
	})
	if err != nil { t.Fatalf("authenticated cancel_task through Gate failed: %v", err) }
	if cancelResult.IsError { t.Fatalf("cancel_task returned MCP error: %#v", cancelResult.Content) }
	if receivedCancel.OwnerID != "owner-real" || receivedCancel.TaskID != "task-0001" {
		t.Fatalf("Bus received untrusted cancellation identity: %#v", receivedCancel)
	}

	pingResult, err := ownerSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "ping_presence", Arguments: map[string]any{"agent_id": "spoofed-agent", "owner_id": "spoofed-owner", "client_id": "spoofed-client", "role": "commander"},
	})
	if err != nil || pingResult.IsError { t.Fatalf("authenticated ping_presence failed: err=%v result=%#v", err, pingResult) }
	if receivedPing.AgentID != "client-real" || receivedPing.OwnerID != "owner-real" || receivedPing.ClientID != "client-real" {
		t.Fatalf("Bus received untrusted presence identity: %#v", receivedPing)
	}

	// A tool absent from a client's allowlist is not registered on that
	// client's MCP server, even when the caller knows the tool name.
	ownerDisallowed, ownerDisallowedErr := ownerSession.CallTool(ctx, &mcp.CallToolParams{Name: "claim_next_task", Arguments: map[string]any{"role":"admin","agent_id":"spoofed"}})
	if ownerDisallowedErr == nil && (ownerDisallowed == nil || !ownerDisallowed.IsError) {
		t.Fatal("commander invoked a tool absent from its allowlist")
	}

	workerSession := connect("worker-token")
	workerResult, err := workerSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "cancel_task", Arguments: map[string]any{"task_id": "task-0001", "owner_id": "owner-real"},
	})
	if err != nil { t.Fatalf("worker call failed at transport layer: %v", err) }
	if !workerResult.IsError { t.Fatal("Worker role was allowed to invoke cancel_task through Front Door") }
	workerPost, err := workerSession.CallTool(ctx, &mcp.CallToolParams{Name:"post_task",Arguments:map[string]any{"title":"spoof","target_role":"admin","payload":"should be blocked"}})
	if err == nil && (workerPost == nil || !workerPost.IsError) {
		t.Fatal("Worker invoked post_task although it is not allowlisted")
	}

	// OAuth bearer credentials traverse the same MCP gate and are revoked
	// through the registered /revoke endpoint; an already-open session is
	// rejected on its next request.
	oauthSession := connect(oauthAccess)
	oauthPost, err := oauthSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "post_task", Arguments: map[string]any{"title":"oauth task","target_role":"researcher","payload":"OAuth request identity binding"},
	})
	if err != nil || oauthPost.IsError { t.Fatalf("OAuth MCP request failed: err=%v result=%#v", err, oauthPost) }
	if receivedPost.OwnerID != "oauth-owner" || receivedPost.ClientID != "oauth-client-1" {
		t.Fatalf("OAuth registry identity was not bound: owner=%q client=%q", receivedPost.OwnerID, receivedPost.ClientID)
	}
	revokeForm := url.Values{"client_id":{"oauth-client-1"},"client_secret":{"client-secret"},"token":{oauthAccess}}
	revokeResp, err := http.PostForm(gateHTTP.URL+"/revoke", revokeForm)
	if err != nil { t.Fatalf("OAuth revoke request failed: %v", err) }
	_ = revokeResp.Body.Close()
	if revokeResp.StatusCode != http.StatusOK { t.Fatalf("OAuth revoke status=%d, want 200", revokeResp.StatusCode) }
	revokedCall, revokedErr := oauthSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "post_task", Arguments: map[string]any{"title":"after revoke","target_role":"researcher","payload":"must not reach Bus"},
	})
	if revokedErr == nil && (revokedCall == nil || !revokedCall.IsError) {
		t.Fatal("revoked OAuth token was accepted by an existing MCP session")
	}

	unauthorizedClient := mcp.NewClient(&mcp.Implementation{Name: "unauthorized-test", Version: "test"}, nil)
	_, err = unauthorizedClient.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: gateHTTP.URL,
		HTTPClient: &http.Client{Transport: authRT{tok: "not-a-token", base: http.DefaultTransport}},
	}, nil)
	if err == nil { t.Fatal("unauthenticated client connected to Front Door") }

}
