package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestTeamBroadcastCreatesIndependentDeliveriesAndRecipientClaims(t *testing.T) {
	store := newTestStore(t, time.Minute)
	input := CreateTeamRequestInput{
		OwnerID: "owner-team", ClientID: "owner-client", SessionID: "session-team",
		Instruction: "independently inspect the architecture and report risks",
		DispatchMode: "broadcast", CreatedBy: "owner-console",
		Recipients: []TeamParticipant{
			{AgentID: "agent-a", Role: "architect"},
			{AgentID: "agent-b", Role: "architect"},
			{AgentID: "agent-c", Role: "reviewer"},
		},
	}
	parent, deliveries, err := store.createTeamRequest(context.Background(), input)
	if err != nil { t.Fatal(err) }
	if parent.ID == "" || parent.Status != "running" { t.Fatalf("unexpected parent record: %+v", parent) }
	if len(parent.AudienceSnapshot) != 3 || len(deliveries) != 3 { t.Fatalf("audience=%d deliveries=%d, want 3", len(parent.AudienceSnapshot), len(deliveries)) }

	seenTasks := map[string]bool{}
	seenDeliveries := map[string]bool{}
	for _, delivery := range deliveries {
		if delivery.ID == "" || delivery.ChildTaskID == "" { t.Fatalf("delivery missing stable IDs: %+v", delivery) }
		if seenTasks[delivery.ChildTaskID] || seenDeliveries[delivery.ID] { t.Fatalf("duplicate delivery/task identity: %+v", delivery) }
		seenTasks[delivery.ChildTaskID] = true
		seenDeliveries[delivery.ID] = true
		var routing, recipient, owner, session, parentID, deliveryID string
		if err := store.db.QueryRow(`SELECT routing_kind, recipient_agent_id, owner_id, session_id, parent_request_id, delivery_id FROM tasks WHERE id=?`, delivery.ChildTaskID).
			Scan(&routing, &recipient, &owner, &session, &parentID, &deliveryID); err != nil { t.Fatal(err) }
		if routing != "participant" || recipient != delivery.ParticipantID || owner != "owner-team" || session != "session-team" || parentID != parent.ID || deliveryID != delivery.ID {
			t.Fatalf("child task routing/ownership mismatch: routing=%s recipient=%s owner=%s session=%s parent=%s delivery=%s", routing, recipient, owner, session, parentID, deliveryID)
		}
	}
	var taskCount, deliveryCount int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE parent_request_id=?`, parent.ID).Scan(&taskCount); err != nil { t.Fatal(err) }
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM team_deliveries WHERE parent_request_id=?`, parent.ID).Scan(&deliveryCount); err != nil { t.Fatal(err) }
	if taskCount != 3 || deliveryCount != 3 { t.Fatalf("persisted child tasks=%d deliveries=%d, want 3 each", taskCount, deliveryCount) }
	var snapshot string
	if err := store.db.QueryRow(`SELECT audience_snapshot FROM team_requests WHERE id=?`, parent.ID).Scan(&snapshot); err != nil { t.Fatal(err) }
	var audience []TeamParticipant
	if err := json.Unmarshal([]byte(snapshot), &audience); err != nil || len(audience) != 3 || audience[0].AgentID != "agent-a" {
		t.Fatalf("persisted audience snapshot is invalid: %#v err=%v", audience, err)
	}

	for _, agent := range []struct{ id, role string }{{"agent-a","architect"},{"agent-b","architect"},{"agent-c","reviewer"}} {
		worker := testBusClient(t, store)
		claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{"role":agent.role,"agent_id":agent.id})
		if err != nil { t.Fatal(err) }
		if !claimed.Found || claimed.Task == nil { t.Fatalf("%s did not receive its targeted delivery", agent.id) }
		if claimed.Task.RecipientAgentID != agent.id || claimed.Task.RoutingKind != "participant" {
			t.Fatalf("%s claimed another participant's task: %+v", agent.id, claimed.Task)
		}
		second, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{"role":agent.role,"agent_id":agent.id})
		if err != nil { t.Fatal(err) }
		if second.Found { t.Fatalf("%s claimed a second participant's delivery: %+v", agent.id, second.Task) }
	}

	// Legacy role-queue tasks remain claimable by any Worker with the role.
	owner := testBusClient(t, store)
	legacy, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title":"legacy queue task","target_role":"architect","payload":"preserve old role queue behavior",
	})
	if err != nil { t.Fatal(err) }
	worker := testBusClient(t, store)
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{"role":"architect","agent_id":"legacy-worker"})
	if err != nil { t.Fatal(err) }
	if !claimed.Found || claimed.Task == nil || claimed.Task.ID != legacy.ID || claimed.Task.RoutingKind != "role_queue" || claimed.Task.RecipientAgentID != "" {
		t.Fatalf("legacy role-queue task was not preserved: %+v", claimed.Task)
	}
}

func TestTeamRequestRejectsEmptyOrDuplicateAudience(t *testing.T) {
	store := newTestStore(t, time.Minute)
	base := CreateTeamRequestInput{OwnerID:"owner",Instruction:"do the work",DispatchMode:"broadcast"}
	if _, _, err := store.createTeamRequest(context.Background(), base); err == nil {
		t.Fatal("empty audience was accepted")
	}
	base.Recipients = []TeamParticipant{{AgentID:"agent-a",Role:"researcher"},{AgentID:"agent-a",Role:"reviewer"}}
	if _, _, err := store.createTeamRequest(context.Background(), base); err == nil {
		t.Fatal("duplicate participant was accepted")
	}
	base.DispatchMode = "direct"
	base.Recipients = []TeamParticipant{{AgentID:"agent-a",Role:"researcher"},{AgentID:"agent-b",Role:"researcher"}}
	if _, _, err := store.createTeamRequest(context.Background(), base); err == nil {
		t.Fatal("direct dispatch with multiple recipients was accepted")
	}
	var parents, deliveries, tasks int
	_ = store.db.QueryRow(`SELECT COUNT(*) FROM team_requests`).Scan(&parents)
	_ = store.db.QueryRow(`SELECT COUNT(*) FROM team_deliveries`).Scan(&deliveries)
	_ = store.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&tasks)
	if parents != 0 || deliveries != 0 || tasks != 0 { t.Fatalf("invalid audience wrote partial state: parents=%d deliveries=%d tasks=%d", parents, deliveries, tasks) }
}

func TestTeamFanoutTransactionRollsBackOnDeliveryInsertFailure(t *testing.T) {
	store := newTestStore(t, time.Minute)
	if _, err := store.db.Exec(`CREATE TRIGGER reject_team_delivery BEFORE INSERT ON team_deliveries BEGIN SELECT RAISE(ABORT, 'injected delivery failure'); END`); err != nil { t.Fatal(err) }
	_, _, err := store.createTeamRequest(context.Background(), CreateTeamRequestInput{
		OwnerID:"owner-rollback",Instruction:"atomic fanout",DispatchMode:"broadcast",
		Recipients:[]TeamParticipant{{AgentID:"agent-a",Role:"researcher"},{AgentID:"agent-b",Role:"researcher"}},
	})
	if err == nil { t.Fatal("injected delivery failure did not abort fanout") }
	for name, query := range map[string]string{
		"parent":`SELECT COUNT(*) FROM team_requests`,
		"delivery":`SELECT COUNT(*) FROM team_deliveries`,
		"child task":`SELECT COUNT(*) FROM tasks`,
		"task event":`SELECT COUNT(*) FROM task_events`,
	} {
		var count int
		if err := store.db.QueryRow(query).Scan(&count); err != nil { t.Fatal(err) }
		if count != 0 { t.Fatalf("%s rows escaped failed fanout transaction: %d", name, count) }
	}
}

func TestLegacyTasksMigrateToRoleQueueRouting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre-team.db")
	db, err := sql.Open("sqlite", path)
	if err != nil { t.Fatal(err) }
	_, err = db.Exec(`
		CREATE TABLE tasks (
			seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
			session_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL,
			target_role TEXT NOT NULL, payload TEXT NOT NULL, created_by TEXT NOT NULL,
			claimed_by TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
			summary TEXT NOT NULL DEFAULT '', artifact_key TEXT NOT NULL DEFAULT '',
			lease_expires TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL
		);
		CREATE TABLE artifacts (artifact_key TEXT PRIMARY KEY, content TEXT NOT NULL, updated_at TEXT NOT NULL);
		CREATE TABLE task_events (event_id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL, event_type TEXT NOT NULL, actor_id TEXT NOT NULL DEFAULT '', claim_generation INTEGER NOT NULL DEFAULT 0, occurred_at TEXT NOT NULL, details TEXT NOT NULL DEFAULT '');
		CREATE TABLE agents (agent_id TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '', last_seen TEXT NOT NULL);
		INSERT INTO tasks(id,title,target_role,payload,created_by,status,updated_at) VALUES('legacy-task','legacy','researcher','old payload','old-worker','pending','2026-01-01T00:00:00Z');
	`)
	if err != nil { t.Fatal(err) }
	_ = db.Close()

	store, err := NewBusStore(path, time.Minute)
	if err != nil { t.Fatalf("migrate pre-team database: %v", err) }
	defer store.Close()
	var routing, recipient string
	if err := store.db.QueryRow(`SELECT routing_kind, recipient_agent_id FROM tasks WHERE id='legacy-task'`).Scan(&routing,&recipient); err != nil { t.Fatal(err) }
	if routing != "role_queue" || recipient != "" { t.Fatalf("legacy task migrated to routing=%q recipient=%q",routing,recipient) }
	worker := testBusClient(t, store)
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{"role":"researcher","agent_id":"legacy-worker"})
	if err != nil { t.Fatal(err) }
	if !claimed.Found || claimed.Task == nil || claimed.Task.ID != "legacy-task" || claimed.Task.RoutingKind != "role_queue" {
		t.Fatalf("pre-team task was not claimable after migration: %+v", claimed.Task)
	}
	var version4, teamTables int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=4`).Scan(&version4); err != nil { t.Fatal(err) }
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('team_requests','team_deliveries')`).Scan(&teamTables); err != nil { t.Fatal(err) }
	if version4 != 1 || teamTables != 2 { t.Fatalf("team migration incomplete: version4=%d teamTables=%d",version4,teamTables) }
}
