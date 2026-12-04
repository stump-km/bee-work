package main

import (
	"testing"\n\t"time"\n\n\t"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBusStateReturnsOnlyOwnerScopedAgentPresence(t *testing.T) {
	store := newTestStore(t, time.Minute)
	ownerA := testBusClient(t, store)
	ownerB := testBusClient(t, store)
	workerA := testBusClient(t, store)
	workerB := testBusClient(t, store)

	taskA, err := callBusTool[PostTaskOutput](t, ownerA, "post_task", map[string]any{
		"title": "owner A task", "target_role": "researcher", "payload": "owner A payload",
		"owner_id": "owner-a", "client_id": "client-a",
	})
	if err != nil { t.Fatal(err) }
	taskB, err := callBusTool[PostTaskOutput](t, ownerB, "post_task", map[string]any{
		"title": "owner B task", "target_role": "researcher", "payload": "owner B payload",
		"owner_id": "owner-b", "client_id": "client-b",
	})
	if err != nil { t.Fatal(err) }

	for _, tc := range []struct {
		client *mcp.ClientSession
		agent string
		task string
	}{{workerA, "worker-a", taskA.ID}, {workerB, "worker-b", taskB.ID}} {
		claimed, err := callBusTool[ClaimTaskOutput](t, tc.client, "claim_next_task", map[string]any{
			"role": "researcher", "agent_id": tc.agent,
		})
		if err != nil { t.Fatal(err) }
		if !claimed.Found || claimed.Task == nil || claimed.Task.ID != tc.task {
			t.Fatalf("%s claimed unexpected task: %#v", tc.agent, claimed.Task)
		}
	}

	stateA, err := callBusTool[BusStateSnapshot](t, ownerA, "bus_state", map[string]any{
		"owner_id": "owner-a", "client_id": "client-a",
	})
	if err != nil { t.Fatal(err) }
	if len(stateA.Agents) != 1 || stateA.Agents[0].AgentID != "worker-a" {
		t.Fatalf("owner A roster leaked or missed agents: %#v", stateA.Agents)
	}
	stateB, err := callBusTool[BusStateSnapshot](t, ownerB, "bus_state", map[string]any{
		"owner_id": "owner-b", "client_id": "client-b",
	})
	if err != nil { t.Fatal(err) }
	if len(stateB.Agents) != 1 || stateB.Agents[0].AgentID != "worker-b" {
		t.Fatalf("owner B roster leaked or missed agents: %#v", stateB.Agents)
	}
	global, err := callBusTool[BusStateSnapshot](t, ownerA, "bus_state", map[string]any{"owner_id": "*"})
	if err != nil { t.Fatal(err) }
	if len(global.Agents) != 2 {
		t.Fatalf("admin/global roster count = %d, want 2", len(global.Agents))
	}
}
