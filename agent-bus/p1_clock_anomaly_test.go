package main

import (
	"testing"
	"time"
)

func TestBackwardClockJumpDoesNotShortenLease(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	owner := testBusClient(t, store)
	worker := testBusClient(t, store)
	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "backward clock", "target_role": "clock", "payload": "lease must not shrink",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
		"role": "clock", "agent_id": "clock-worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !claimed.Found {
		t.Fatal("worker did not claim task")
	}
	originalExpiry := claimed.Task.LeaseExpires

	now = now.Add(-10 * time.Minute)
	heartbeat, err := callBusTool[HeartbeatTaskOutput](t, worker, "heartbeat_task", map[string]any{
		"task_id": posted.ID, "agent_id": "clock-worker", "claim_generation": claimed.Task.ClaimGeneration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if heartbeat.LeaseExpires != originalExpiry {
		t.Fatalf("backward clock jump shortened lease: before=%q after=%q", originalExpiry, heartbeat.LeaseExpires)
	}
	var persisted string
	if err := store.db.QueryRow("SELECT lease_expires FROM tasks WHERE id=?", posted.ID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != originalExpiry {
		t.Fatalf("persisted lease changed after backward clock jump: got=%q want=%q", persisted, originalExpiry)
	}
}

func TestForwardClockJumpReclaimsLeaseAndFencesOldWorker(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	owner := testBusClient(t, store)
	workerA := testBusClient(t, store)
	workerB := testBusClient(t, store)
	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "forward clock", "target_role": "clock-forward", "payload": "fence old attempt",
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := callBusTool[ClaimTaskOutput](t, workerA, "claim_next_task", map[string]any{
		"role": "clock-forward", "agent_id": "clock-worker-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Found {
		t.Fatal("first worker did not claim task")
	}

	expiry, err := time.Parse(time.RFC3339Nano, first.Task.LeaseExpires)
	if err != nil {
		t.Fatal(err)
	}
	now = expiry.Add(time.Second)
	second, err := callBusTool[ClaimTaskOutput](t, workerB, "claim_next_task", map[string]any{
		"role": "clock-forward", "agent_id": "clock-worker-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Found || second.Task == nil {
		t.Fatal("second worker did not reclaim the task after the forward clock step")
	}
	if second.Task.ClaimGeneration <= first.Task.ClaimGeneration {
		t.Fatalf("claim generation did not advance: old=%d new=%d", first.Task.ClaimGeneration, second.Task.ClaimGeneration)
	}

	_, err = callBusTool[CompleteTaskOutput](t, workerA, "complete_task", map[string]any{
		"task_id": posted.ID, "agent_id": "clock-worker-a",
		"claim_generation": first.Task.ClaimGeneration,
		"summary": "stale worker must not commit after clock jump",
	})
	if err == nil {
		t.Fatal("old worker completed after lease was reclaimed")
	}
	completed, err := callBusTool[CompleteTaskOutput](t, workerB, "complete_task", map[string]any{
		"task_id": posted.ID, "agent_id": "clock-worker-b",
		"claim_generation": second.Task.ClaimGeneration,
		"summary": "current worker completed after safe reclaim",
	})
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != "completed" {
		t.Fatalf("completion status = %q, want completed", completed.Status)
	}
}
