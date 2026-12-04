package main

import (
	"context"
	"testing"
	"time"
)

func TestTeamCommandResolvesOwnerRosterAndCreatesModeSpecificFanout(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	ownerA := testBusClient(t, store)
	ownerB := testBusClient(t, store)
	participants := []struct{ id, role, owner, client string }{
		{"agent-a", "architect", "owner-a", "worker-a"},
		{"agent-b", "architect", "owner-a", "worker-b"},
		{"agent-c", "reviewer", "owner-a", "worker-c"},
		{"agent-d", "architect", "owner-b", "worker-d"},
	}
	for _, p := range participants {
		if _, err := callBusTool[PingPresenceOutput](t, ownerA, "ping_presence", map[string]any{
			"agent_id":p.id,"role":p.role,"owner_id":p.owner,"client_id":p.client,"note":"idle",
		}); err != nil { t.Fatalf("register %s: %v",p.id,err) }
	}
	// Make agent-b a stale but still registered member of Owner A's roster.
	stale := formatUTC(now.Add(-2*time.Hour))
	if _, err := store.db.Exec(`UPDATE agents SET last_seen=?, empty_strikes=9 WHERE agent_id='agent-b'`,stale); err != nil { t.Fatal(err) }
	if _, err := store.db.Exec(`UPDATE owner_agent_presence SET last_seen=? WHERE agent_id='agent-b' AND owner_id='owner-a'`,stale); err != nil { t.Fatal(err) }

	roster, err := callBusTool[TeamStatusOutput](t, ownerA, "team_status", map[string]any{
		"owner_id":"owner-a","client_id":"owner-client","session_id":"mcp-client:owner-client",
	})
	if err != nil { t.Fatal(err) }
	if len(roster.Roster) != 3 { t.Fatalf("Owner A roster exposed %d agents, want 3: %+v",len(roster.Roster),roster.Roster) }
	for _, item := range roster.Roster {
		if item.AgentID == "agent-d" { t.Fatal("Owner A roster leaked Owner B participant") }
		if item.AgentID == "agent-b" {
			if item.Tier != "registered" { t.Fatalf("stale participant tier=%q, want registered",item.Tier) }
			if item.EmptyStrikes != 0 { t.Fatalf("Owner roster leaked global empty strikes: %d",item.EmptyStrikes) }
			if item.LastSeen != stale { t.Fatalf("Owner roster leaked global LastSeen: %s",item.LastSeen) }
		}
	}

	roleActive, err := callBusTool[TeamCommandOutput](t, ownerA, "team_command", map[string]any{
		"owner_id":"owner-a","client_id":"owner-client","session_id":"mcp-client:owner-client",
		"instruction":"inspect architecture independently","dispatch_mode":"role","target_roles":[]string{"architect"},
	})
	if err != nil { t.Fatal(err) }
	if len(roleActive.Deliveries) != 1 || roleActive.Deliveries[0].ParticipantID != "agent-a" {
		t.Fatalf("default role fanout should include only active Owner A architects: %+v",roleActive.Deliveries)
	}

	roleAll, err := callBusTool[TeamCommandOutput](t, ownerA, "team_command", map[string]any{
		"owner_id":"owner-a","client_id":"owner-client","session_id":"mcp-client:owner-client",
		"instruction":"include registered offline architects","dispatch_mode":"role","target_roles":[]string{"architect"},"include_offline":true,
	})
	if err != nil { t.Fatal(err) }
	if len(roleAll.Deliveries) != 2 || roleAll.Deliveries[0].ParticipantID != "agent-a" || roleAll.Deliveries[1].ParticipantID != "agent-b" {
		t.Fatalf("include_offline role fanout mismatch: %+v",roleAll.Deliveries)
	}

	broadcast, err := callBusTool[TeamCommandOutput](t, ownerA, "team_command", map[string]any{
		"owner_id":"owner-a","client_id":"owner-client","session_id":"mcp-client:owner-client",
		"instruction":"broadcast to active owner participants","dispatch_mode":"broadcast",
	})
	if err != nil { t.Fatal(err) }
	if len(broadcast.Deliveries) != 2 { t.Fatalf("active broadcast deliveries=%d, want 2",len(broadcast.Deliveries)) }
	for _, d := range broadcast.Deliveries {
		if d.ParticipantID == "agent-b" || d.ParticipantID == "agent-d" { t.Fatalf("broadcast included offline or foreign participant: %+v",d) }
	}

	directOffline, err := callBusTool[TeamCommandOutput](t, ownerA, "team_command", map[string]any{
		"owner_id":"owner-a","client_id":"owner-client","session_id":"mcp-client:owner-client",
		"instruction":"directly assign to offline participant","dispatch_mode":"direct","recipient_agent_ids":[]string{"agent-b"},
	})
	if err != nil { t.Fatal(err) }
	if len(directOffline.Deliveries) != 1 || directOffline.Deliveries[0].ParticipantID != "agent-b" {
		t.Fatalf("direct assignment to registered offline participant failed: %+v",directOffline.Deliveries)
	}

	status, err := callBusTool[TeamStatusOutput](t, ownerA, "team_status", map[string]any{
		"owner_id":"owner-a","client_id":"owner-client","session_id":"mcp-client:owner-client","request_id":directOffline.Request.ID,
	})
	if err != nil { t.Fatal(err) }
	if status.Request == nil || status.Request.ID != directOffline.Request.ID || len(status.Deliveries) != 1 ||
		status.Deliveries[0].Delivery.ParticipantID != "agent-b" || status.Deliveries[0].TaskStatus != "pending" {
		t.Fatalf("team_status did not return the scoped parent/delivery state: %+v",status)
	}

	if _, err := callBusTool[TeamStatusOutput](t, ownerB, "team_status", map[string]any{
		"owner_id":"owner-b","client_id":"other-owner-client","session_id":"mcp-client:other-owner-client","request_id":directOffline.Request.ID,
	}); err == nil { t.Fatal("another Owner read a foreign team request") }
	if _, err := callBusTool[TeamStatusOutput](t, ownerA, "team_status", map[string]any{
		"owner_id":"owner-a","client_id":"other-client","session_id":"mcp-client:other-client","request_id":directOffline.Request.ID,
	}); err == nil { t.Fatal("another Client session read a foreign team request") }

	if _, err := callBusTool[TeamCommandOutput](t, ownerA, "team_command", map[string]any{
		"owner_id":"owner-empty","client_id":"empty-client","session_id":"mcp-client:empty-client",
		"instruction":"must not silently succeed","dispatch_mode":"broadcast",
	}); err == nil { t.Fatal("empty audience was reported as a successful broadcast") }
}

func TestTeamActorMustMatchSignedOwnerClientAndSession(t *testing.T) {
	base := busActorClaims{ClientID:"owner-client",OwnerID:"owner-a",Role:"commander"}
	ctx := context.WithValue(context.Background(),busActorContextKey{},base)
	if err := validateTeamActor(ctx,"owner-a","owner-client","mcp-client:owner-client"); err != nil {
		t.Fatalf("valid signed team actor rejected: %v",err)
	}
	cases := []struct{name string; actor busActorClaims; owner,client,session string}{
		{"wrong owner",base,"owner-b","owner-client","mcp-client:owner-client"},
		{"wrong client",base,"owner-a","other-client","mcp-client:owner-client"},
		{"wrong session",base,"owner-a","owner-client","mcp-client:other-client"},
		{"worker role",busActorClaims{ClientID:"owner-client",OwnerID:"owner-a",Role:"researcher"},"owner-a","owner-client","mcp-client:owner-client"},
		{"missing owner",busActorClaims{ClientID:"owner-client",Role:"commander"},"owner-a","owner-client","mcp-client:owner-client"},
	}
	for _, tc := range cases {
		t.Run(tc.name,func(t *testing.T){
			ctx:=context.WithValue(context.Background(),busActorContextKey{},tc.actor)
			if err:=validateTeamActor(ctx,tc.owner,tc.client,tc.session);err==nil { t.Fatal("invalid signed team actor was accepted") }
		})
	}
}
