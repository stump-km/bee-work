package main

import (
	"context"
	"net"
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


func TestWakeOutboxLeaseRecoveryAndPendingTaskReconciliation(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := formatUTC(time.Now().UTC())
	if _, err := store.db.Exec(`INSERT INTO agent_wake_configs(agent_id,endpoint_url,key_id,enabled,created_at,updated_at) VALUES('gemini-1','https://worker.example/wake','key-1',1,?,?)`, now, now); err != nil { t.Fatal(err) }
	_, deliveries, err := store.createTeamRequest(context.Background(), CreateTeamRequestInput{
		OwnerID:"owner",ClientID:"client",SessionID:"session",Instruction:"recover wake",DispatchMode:"direct",
		Recipients:[]TeamParticipant{{AgentID:"gemini-1",Role:"gemini"}},
	})
	if err != nil { t.Fatal(err) }
	ctx := context.Background()
	first, err := store.leaseNextWake(ctx,"dispatcher-a")
	if err != nil || first == nil { t.Fatalf("first lease: item=%+v err=%v",first,err) }
	if first.Attempts != 1 { t.Fatalf("first attempt=%d, want 1",first.Attempts) }
	if _, err := store.db.Exec(`UPDATE wake_outbox SET lease_expires=? WHERE event_id=?`,formatUTC(time.Now().UTC().Add(-time.Second)),first.EventID);err!=nil{t.Fatal(err)}
	second, err := store.leaseNextWake(ctx,"dispatcher-b")
	if err != nil || second == nil { t.Fatalf("recovered lease: item=%+v err=%v",second,err) }
	if second.Attempts != 2 { t.Fatalf("recovered attempt=%d, want 2",second.Attempts) }
	store.finishWake(ctx,"dispatcher-b",second,nil,8)
	if _,err:=store.db.Exec(`UPDATE wake_outbox SET updated_at=? WHERE event_id=?`,formatUTC(time.Now().UTC().Add(-time.Minute)),second.EventID);err!=nil{t.Fatal(err)}
	reissued,err:=store.leaseNextWake(ctx,"dispatcher-c")
	if err!=nil||reissued==nil{t.Fatalf("reconciled wake: item=%+v err=%v",reissued,err)}
	if reissued.Attempts!=3||reissued.TaskID!=deliveries[0].ChildTaskID{t.Fatalf("unexpected reconciled item: %+v",reissued)}
}

func TestTeamDeliveryWithoutWakeConfigurationDoesNotCreateOutbox(t *testing.T) {
	store:=newTestStore(t,time.Minute)
	_,deliveries,err:=store.createTeamRequest(context.Background(),CreateTeamRequestInput{
		OwnerID:"owner",ClientID:"client",SessionID:"session",Instruction:"no event mode",DispatchMode:"direct",
		Recipients:[]TeamParticipant{{AgentID:"polling-agent",Role:"researcher"}},
	})
	if err!=nil{t.Fatal(err)}
	var count int
	if err:=store.db.QueryRow(`SELECT COUNT(*) FROM wake_outbox WHERE task_id=?`,deliveries[0].ChildTaskID).Scan(&count);err!=nil{t.Fatal(err)}
	if count!=0{t.Fatalf("non-event Agent unexpectedly got %d wake records",count)}
}

func TestExpiredDispatcherCannotAcknowledgeReclaimedLease(t *testing.T) {
	store:=newTestStore(t,time.Minute)
	now:=formatUTC(time.Now().UTC())
	if _,err:=store.db.Exec(`INSERT INTO agent_wake_configs(agent_id,endpoint_url,key_id,enabled,created_at,updated_at) VALUES('agent','https://worker.example/wake','key',1,?,?)`,now,now);err!=nil{t.Fatal(err)}
	_,_,err:=store.createTeamRequest(context.Background(),CreateTeamRequestInput{OwnerID:"o",ClientID:"c",SessionID:"s",Instruction:"fence dispatcher",DispatchMode:"direct",Recipients:[]TeamParticipant{{AgentID:"agent",Role:"gemini"}}})
	if err!=nil{t.Fatal(err)}
	first,err:=store.leaseNextWake(context.Background(),"dispatcher")
	if err!=nil||first==nil{t.Fatalf("lease: %+v %v",first,err)}
	if _,err:=store.db.Exec(`UPDATE wake_outbox SET lease_expires=? WHERE event_id=?`,formatUTC(time.Now().UTC().Add(-time.Second)),first.EventID);err!=nil{t.Fatal(err)}
	store.finishWake(context.Background(),"dispatcher",first,nil,8)
	var state string
	if err:=store.db.QueryRow(`SELECT state FROM wake_outbox WHERE event_id=?`,first.EventID).Scan(&state);err!=nil{t.Fatal(err)}
	if state!="leased"{t.Fatalf("expired dispatcher changed outbox state to %q",state)}
}


func TestClaimNextTaskCanTargetExactParticipantDelivery(t *testing.T) {
	store:=newTestStore(t,time.Minute)
	owner:=testBusClient(t,store)
	legacy,err:=callBusTool[PostTaskOutput](t,owner,"post_task",map[string]any{"title":"older role task","target_role":"gemini","payload":"must not be claimed by event wake"})
	if err!=nil{t.Fatal(err)}
	_,deliveries,err:=store.createTeamRequest(context.Background(),CreateTeamRequestInput{
		OwnerID:"owner",ClientID:"client",SessionID:"session",Instruction:"exact delivery",DispatchMode:"direct",
		Recipients:[]TeamParticipant{{AgentID:"gemini-agent",Role:"gemini"}},
	})
	if err!=nil{t.Fatal(err)}
	worker:=testBusClient(t,store)
	claimed,err:=callBusTool[ClaimTaskOutput](t,worker,"claim_next_task",map[string]any{"role":"gemini","agent_id":"gemini-agent","task_id":deliveries[0].ChildTaskID})
	if err!=nil{t.Fatal(err)}
	if !claimed.Found||claimed.Task==nil||claimed.Task.ID!=deliveries[0].ChildTaskID{t.Fatalf("exact delivery was not claimed: %+v",claimed)}
	if claimed.Task.ID==legacy.ID{t.Fatal("event worker accidentally claimed an older role-queue task")}
	wrongAgent:=testBusClient(t,store)
	wrong,err:=callBusTool[ClaimTaskOutput](t,wrongAgent,"claim_next_task",map[string]any{"role":"gemini","agent_id":"other-agent","task_id":"not-a-real-task"})
	if err!=nil{t.Fatal(err)}
	if wrong.Found{t.Fatalf("wrong Agent claimed task: %+v",wrong.Task)}
}


func TestWakeEndpointAddressValidationRejectsSpecialUseRanges(t *testing.T) {
 cases := []struct {
  ip string
  want bool
 }{
  {"8.8.8.8", true},
  {"0.1.2.3", false},
  {"1.1.1.1", true},
  {"10.0.0.1", false},
  {"100.64.0.1", false},
  {"127.0.0.1", false},
  {"169.254.1.1", false},
  {"192.0.2.10", false},
  {"192.88.99.1", false},
  {"198.18.0.1", false},
  {"198.51.100.1", false},
  {"203.0.113.1", false},
  {"240.0.0.1", false},
  {"2606:4700:4700::1111", true},
  {"fd00::1", false},
  {"fe80::1", false},
  {"2001:db8::1", false},
  {"2002::1", false},
  {"64:ff9b::808:808", false},
 }
 for _, tc := range cases {
  t.Run(tc.ip, func(t *testing.T) {
   if got := isPublicWakeIP(net.ParseIP(tc.ip)); got != tc.want {
    t.Fatalf("isPublicWakeIP(%s)=%v, want %v", tc.ip, got, tc.want)
   }
  })
 }
}


func TestCapacityDeferralDoesNotConsumeWakeRetryBudget(t *testing.T) {
 store := newTestStore(t, time.Minute)
 now := formatUTC(time.Now().UTC())
 if _, err := store.db.Exec(`INSERT INTO agent_wake_configs(agent_id,endpoint_url,key_id,enabled,created_at,updated_at) VALUES('gemini-1','https://worker.example/wake','key-1',1,?,?)`, now, now); err != nil { t.Fatal(err) }
 _, deliveries, err := store.createTeamRequest(context.Background(), CreateTeamRequestInput{
  OwnerID:"owner", ClientID:"client", SessionID:"session", Instruction:"capacity defer",
  DispatchMode:"direct", Recipients:[]TeamParticipant{{AgentID:"gemini-1",Role:"gemini"}},
 })
 if err != nil { t.Fatal(err) }
 item, err := store.leaseNextWake(context.Background(),"dispatcher")
 if err != nil || item == nil { t.Fatalf("lease: item=%+v err=%v",item,err) }
 if item.TaskID != deliveries[0].ChildTaskID || item.Attempts != 1 { t.Fatalf("unexpected lease: %+v",item) }
 store.finishWake(context.Background(),"dispatcher",item,errWakeDeferred,8)
 var state, owner, nextAttempt string
 var attempts int
 if err := store.db.QueryRow(`SELECT state,attempts,lease_owner,next_attempt_at FROM wake_outbox WHERE event_id=?`,item.EventID).Scan(&state,&attempts,&owner,&nextAttempt); err != nil { t.Fatal(err) }
 if state != "pending" || attempts != 0 || owner != "" { t.Fatalf("capacity deferral consumed retry or retained lease: state=%s attempts=%d owner=%q",state,attempts,owner) }
 if nextAttempt <= formatUTC(time.Now().UTC()) { t.Fatalf("capacity deferral did not schedule a future retry: %s",nextAttempt) }
}
