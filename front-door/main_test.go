package main

import "testing"

func TestClientIdentityDefaultsAreRoleBound(t *testing.T) {
    if got := ownerIDForClient(Client{Name: "owner-console", Role: "commander"}); got != "owner-console" {
        t.Fatalf("commander Owner ID = %q, want owner-console", got)
    }
    if got := ownerIDForClient(Client{Name: "research-worker", Role: "researcher"}); got != "" {
        t.Fatalf("Worker unexpectedly received Owner ID %q", got)
    }
    if got := agentIDForClient(Client{Name: "research-worker", Role: "researcher"}); got != "research-worker" {
        t.Fatalf("default Agent ID = %q, want research-worker", got)
    }
    if got := agentIDForClient(Client{Name: "worker-client", AgentID: "agent-instance-17"}); got != "agent-instance-17" {
        t.Fatalf("configured Agent ID = %q, want agent-instance-17", got)
    }
}
