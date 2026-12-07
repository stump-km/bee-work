package main

import (
	"context"
	"testing"
	"time"
)

func TestWakeIntentIsCreatedAtomicallyForConfiguredAgent(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := formatUTC(time.Now().UTC())
	if _, err := store.db.Exec(`INSERT INTO agent_wake_configs(agent_id,endpoint_url,key_id,enabled,created_at,updated_at) VALUES('gemini-1','https://worker.example/wake','gemini-key-1',1,?,?)`,now,now); err != nil { t.Fatal(err) }
	parent, deliveries, err := store.createTeamRequest(context.Background(), CreateTeamRequestInput{
		OwnerID:"owner",ClientID:"client",SessionID:"session",Instruction:"run Gemini task",DispatchMode:"direct",
		Recipients:[]TeamParticipant{{AgentID:"gemini-1",Role:"gemini"}},
	})
	if err != nil { t.Fatal(err) }
	if len(deliveries)!=1 { t.Fatalf("deliveries=%d, want 1",len(deliveries)) }
	var eventID, agentID, taskID, deliveryID, state string
	if err:=store.db.QueryRow(`SELECT event_id,agent_id,task_id,delivery_id,state FROM wake_outbox WHERE task_id=?`,deliveries[0].ChildTaskID).Scan(&eventID,&agentID,&taskID,&deliveryID,&state);err!=nil{t.Fatal(err)}
	if eventID!="wake-"+taskID || agentID!="gemini-1" || deliveryID!=deliveries[0].ID || state!="pending" { t.Fatalf("invalid wake intent: %s %s %s %s %s",eventID,agentID,taskID,deliveryID,state) }
	var migration int
	if err:=store.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=6`).Scan(&migration);err!=nil{t.Fatal(err)}
	if migration!=1 {t.Fatalf("migration 6 rows=%d, want 1",migration)}
	if parent.ID=="" {t.Fatal("missing parent request")}
}

func TestWakeIntentFailureRollsBackTeamFanout(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := formatUTC(time.Now().UTC())
	if _,err:=store.db.Exec(`INSERT INTO agent_wake_configs(agent_id,endpoint_url,key_id,enabled,created_at,updated_at) VALUES('gemini-1','https://worker.example/wake','gemini-key-1',1,?,?)`,now,now);err!=nil{t.Fatal(err)}
	if _,err:=store.db.Exec(`CREATE TRIGGER reject_wake_intent BEFORE INSERT ON wake_outbox BEGIN SELECT RAISE(ABORT,'injected outbox failure'); END`);err!=nil{t.Fatal(err)}
	_,_,err:=store.createTeamRequest(context.Background(),CreateTeamRequestInput{
		OwnerID:"owner",ClientID:"client",SessionID:"session",Instruction:"atomic wake",DispatchMode:"direct",
		Recipients:[]TeamParticipant{{AgentID:"gemini-1",Role:"gemini"}},
	})
	if err==nil{t.Fatal("injected outbox failure did not abort fanout")}
	for name,q:=range map[string]string{"parents":`SELECT COUNT(*) FROM team_requests`,"deliveries":`SELECT COUNT(*) FROM team_deliveries`,"tasks":`SELECT COUNT(*) FROM tasks`,"events":`SELECT COUNT(*) FROM task_events`,"outbox":`SELECT COUNT(*) FROM wake_outbox`}{
		var n int;if e:=store.db.QueryRow(q).Scan(&n);e!=nil{t.Fatal(e)};if n!=0{t.Fatalf("%s rows survived rollback: %d",name,n)}
	}
}
