package main

import (
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOwnerScopeTakesPrecedenceOverSharedClientID(t *testing.T) {
	store := newTestStore(t, time.Minute)
	ownerA := testBusClient(t, store)
	ownerB := testBusClient(t, store)
	workerA := testBusClient(t, store)
	workerB := testBusClient(t, store)

	postedA, err := callBusTool[PostTaskOutput](t, ownerA, "post_task", map[string]any{
		"title": "private owner A task", "target_role": "researcher", "payload": "owner A",
		"owner_id": "owner-a", "client_id": "shared-client",
	})
	if err != nil { t.Fatal(err) }
	postedB, err := callBusTool[PostTaskOutput](t, ownerB, "post_task", map[string]any{
		"title": "private owner B task", "target_role": "researcher", "payload": "owner B",
		"owner_id": "owner-b", "client_id": "shared-client",
	})
	if err != nil { t.Fatal(err) }

	for _, tc := range []struct {
		client *mcp.ClientSession
		agent string
		want string
	}{{workerA, "worker-a", postedA.ID}, {workerB, "worker-b", postedB.ID}} {
		claimed, err := callBusTool[ClaimTaskOutput](t, tc.client, "claim_next_task", map[string]any{"role":"researcher","agent_id":tc.agent})
		if err != nil { t.Fatal(err) }
		if !claimed.Found || claimed.Task == nil || claimed.Task.ID != tc.want {
			t.Fatalf("%s claimed unexpected task: %#v", tc.agent, claimed.Task)
		}
	}

	stateA, err := callBusTool[BusStateSnapshot](t, ownerA, "bus_state", map[string]any{
		"owner_id": "owner-a", "client_id": "shared-client",
	})
	if err != nil { t.Fatal(err) }
	if len(stateA.Tasks) != 1 || stateA.Tasks[0].ID != postedA.ID {
		t.Fatalf("owner A state leaked tasks through shared Client ID: %#v", stateA.Tasks)
	}
	if len(stateA.Agents) != 1 || stateA.Agents[0].AgentID != "worker-a" {
		t.Fatalf("owner A roster leaked agents through shared Client ID: %#v", stateA.Agents)
	}

	clientState, err := callBusTool[BusStateSnapshot](t, ownerA, "bus_state", map[string]any{"client_id":"shared-client"})
	if err != nil { t.Fatal(err) }
	if len(clientState.Tasks) != 2 || len(clientState.Agents) != 2 {
		t.Fatalf("client-scoped view should include both records: tasks=%d agents=%d", len(clientState.Tasks), len(clientState.Agents))
	}
}
