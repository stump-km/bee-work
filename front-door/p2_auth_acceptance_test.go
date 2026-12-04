package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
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
