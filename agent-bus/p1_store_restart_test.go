package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTaskLeaseAndArtifactSurviveBusStoreRestart(t *testing.T) {
	dbPath:=filepath.Join(t.TempDir(),"restart.db")
	store,err:=NewBusStore(dbPath,2*time.Minute)
	if err!=nil{t.Fatal(err)}
	owner:=testBusClient(t,store)
	worker:=testBusClient(t,store)
	posted,err:=callBusTool[PostTaskOutput](t,owner,"post_task",map[string]any{
		"title":"restart recovery","target_role":"tester","payload":"complete after BusStore restart",
		"owner_id":"owner-a","client_id":"owner-client","artifact_key":"restart-artifact",
	})
	if err!=nil{t.Fatal(err)}
	claimed,err:=callBusTool[ClaimTaskOutput](t,worker,"claim_next_task",map[string]any{"role":"tester","agent_id":"worker-a"})
	if err!=nil{t.Fatal(err)}
	if !claimed.Found||claimed.Task==nil||claimed.Task.ID!=posted.ID{t.Fatalf("task was not claimed: %#v",claimed)}
	generation:=claimed.Task.ClaimGeneration
	_ = owner.Close()
	_ = worker.Close()
	if err:=store.Close();err!=nil{t.Fatal(err)}

	reopened,err:=NewBusStore(dbPath,2*time.Minute)
	if err!=nil{t.Fatalf("reopen BusStore: %v",err)}
	defer reopened.Close()
	var status,claimedBy,lease string
	var persistedGeneration,attempts int64
	if err:=reopened.db.QueryRow(`SELECT status,claimed_by,lease_expires,claim_generation,attempt_count FROM tasks WHERE id=?`,posted.ID).Scan(&status,&claimedBy,&lease,&persistedGeneration,&attempts);err!=nil{t.Fatal(err)}
	if status!="in_progress"||claimedBy!="worker-a"||lease==""||persistedGeneration!=generation||attempts!=1{
		t.Fatalf("reopened task lost active claim state: status=%s owner=%s lease=%q generation=%d attempts=%d",status,claimedBy,lease,persistedGeneration,attempts)
	}

	workerAfterRestart:=testBusClient(t,reopened)
	completed,err:=callBusTool[CompleteTaskOutput](t,workerAfterRestart,"complete_task",map[string]any{
		"task_id":posted.ID,"agent_id":"worker-a","claim_generation":generation,
		"summary":"completed after restart","full_content":"artifact persisted across BusStore restart",
	})
	if err!=nil{t.Fatal(err)}
	if completed.Status!="completed"{t.Fatalf("completion after restart returned %q",completed.Status)}
	var artifact string
	if err:=reopened.db.QueryRow(`SELECT content FROM artifacts WHERE artifact_key=?`,"restart-artifact").Scan(&artifact);err!=nil{t.Fatal(err)}
	if artifact!="artifact persisted across BusStore restart"{t.Fatalf("artifact content after restart=%q",artifact)}
}
