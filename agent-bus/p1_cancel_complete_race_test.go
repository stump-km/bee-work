package main

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCancellationAndCompletionRaceAcrossBusStores(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shared-bus.db")
	storeA, err := NewBusStore(dbPath, time.Minute)
	if err != nil { t.Fatal(err) }
	storeB, err := NewBusStore(dbPath, time.Minute)
	if err != nil { _ = storeA.Close(); t.Fatal(err) }
	t.Cleanup(func() { _ = storeA.Close() })
	t.Cleanup(func() { _ = storeB.Close() })

	owner := testBusClient(t, storeB)
	worker := testBusClient(t, storeA)
	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "cross-store terminal race", "target_role": "tester", "payload": "race cancellation against completion",
		"owner_id": "owner-a", "client_id": "client-a",
	})
	if err != nil { t.Fatal(err) }
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
		"role": "tester", "agent_id": "worker-a",
	})
	if err != nil { t.Fatal(err) }
	if !claimed.Found || claimed.Task == nil { t.Fatal("worker did not claim task") }

	start := make(chan struct{})
	type outcome struct { operation string; err error }
	outcomes := make(chan outcome, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, callErr := callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
			"task_id": posted.ID, "agent_id": "worker-a", "claim_generation": claimed.Task.ClaimGeneration,
			"summary": "completion won only if the task is still actively owned",
		})
		outcomes <- outcome{operation: "complete", err: callErr}
	}()
	go func() {
		defer wg.Done()
		<-start
		_, callErr := callBusTool[CancelTaskOutput](t, owner, "cancel_task", map[string]any{
			"task_id": posted.ID, "owner_id": "owner-a",
		})
		outcomes <- outcome{operation: "cancel", err: callErr}
	}()
	close(start)
	wg.Wait()
	close(outcomes)

	successes := 0
	results := make(map[string]error)
	for result := range outcomes {
		results[result.operation] = result.err
		if result.err == nil { successes++ }
	}
	if successes != 1 {
		t.Fatalf("exactly one terminal transition must win across stores; outcomes=%v", results)
	}

	var status, claimedBy, lease string
	var generation, receipts, terminalEvents int64
	if err := storeA.db.QueryRow(`SELECT status, claimed_by, lease_expires, claim_generation FROM tasks WHERE id=?`, posted.ID).Scan(&status, &claimedBy, &lease, &generation); err != nil { t.Fatal(err) }
	if err := storeA.db.QueryRow(`SELECT COUNT(*) FROM completion_receipts WHERE task_id=?`, posted.ID).Scan(&receipts); err != nil { t.Fatal(err) }
	if err := storeA.db.QueryRow(`SELECT COUNT(*) FROM task_events WHERE task_id=? AND event_type IN ('completed','cancelled','failed')`, posted.ID).Scan(&terminalEvents); err != nil { t.Fatal(err) }
	if terminalEvents != 1 { t.Fatalf("terminal event count = %d, want 1", terminalEvents) }
	switch status {
	case "cancelled":
		if claimedBy != "" || lease != "" || generation != claimed.Task.ClaimGeneration+1 || receipts != 0 {
			t.Fatalf("cancelled state inconsistent: claimant=%q lease=%q generation=%d receipts=%d", claimedBy, lease, generation, receipts)
		}
	case "completed":
		if claimedBy != "worker-a" || lease != "" || generation != claimed.Task.ClaimGeneration || receipts != 1 {
			t.Fatalf("completed state inconsistent: claimant=%q lease=%q generation=%d receipts=%d", claimedBy, lease, generation, receipts)
		}
	default:
		t.Fatalf("unexpected terminal race state %q", status)
	}
}
