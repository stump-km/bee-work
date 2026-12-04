package main

import (
	"testing"
	"time"
)

func TestEmptyCompletionRejectedWithoutTaskMutationAndFailureAddsNoStrike(t *testing.T) {
	store:=newTestStore(t,time.Minute)
	owner:=testBusClient(t,store)
	worker:=testBusClient(t,store)
	posted,err:=callBusTool[PostTaskOutput](t,owner,"post_task",map[string]any{
		"title":"empty completion guard","target_role":"tester","payload":"verify strike accounting",
		"owner_id":"owner-a","client_id":"owner-client",
	})
	if err!=nil{t.Fatal(err)}
	claimed,err:=callBusTool[ClaimTaskOutput](t,worker,"claim_next_task",map[string]any{"role":"tester","agent_id":"worker-a"})
	if err!=nil{t.Fatal(err)}
	if !claimed.Found||claimed.Task==nil{t.Fatal("worker did not claim task")}
	generation:=claimed.Task.ClaimGeneration
	leaseBefore:=claimed.Task.LeaseExpires

	_,err=callBusTool[CompleteTaskOutput](t,worker,"complete_task",map[string]any{
		"task_id":posted.ID,"agent_id":"worker-a","claim_generation":generation,"summary":" ",
	})
	if err==nil{t.Fatal("empty successful completion was accepted")}
	var status,claimedBy,lease string
	var currentGeneration,strikes int64
	if err:=store.db.QueryRow("SELECT status,claimed_by,lease_expires,claim_generation FROM tasks WHERE id=?",posted.ID).Scan(&status,&claimedBy,&lease,&currentGeneration);err!=nil{t.Fatal(err)}
	if status!="in_progress"||claimedBy!="worker-a"||lease!=leaseBefore||currentGeneration!=generation{
		t.Fatalf("empty completion mutated task state: status=%s claimant=%s lease=%q generation=%d",status,claimedBy,lease,currentGeneration)
	}
	if err:=store.db.QueryRow("SELECT empty_strikes FROM agents WHERE agent_id=?","worker-a").Scan(&strikes);err!=nil{t.Fatal(err)}
	if strikes!=1{t.Fatalf("empty completion strikes=%d, want 1",strikes)}

	failed,err:=callBusTool[CompleteTaskOutput](t,worker,"complete_task",map[string]any{
		"task_id":posted.ID,"agent_id":"worker-a","claim_generation":generation,
		"failed":true,"summary":"provider request timed out",
	})
	if err!=nil{t.Fatal(err)}
	if failed.Status!="failed"{t.Fatalf("failed submission status=%q, want failed",failed.Status)}
	if err:=store.db.QueryRow("SELECT empty_strikes FROM agents WHERE agent_id=?","worker-a").Scan(&strikes);err!=nil{t.Fatal(err)}
	if strikes!=1{t.Fatalf("failure submission increased empty strikes: got=%d want=1",strikes)}
}
