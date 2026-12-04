package main

import (
	"testing"
	"time"
)

func TestCancelPendingTaskIsOwnerScopedAndIdempotent(t *testing.T) {
	store := newTestStore(t, time.Minute)
	owner := testBusClient(t, store)
	other := testBusClient(t, store)

	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "pending cancellation", "target_role": "tester", "payload": "cancel before claim", "owner_id": "owner-a",
	})
	if err != nil { t.Fatal(err) }

	if _, err := callBusTool[CancelTaskOutput](t, other, "cancel_task", map[string]any{
		"task_id": posted.ID, "owner_id": "owner-b",
	}); err == nil { t.Fatal("foreign owner cancelled task") }

	var preStatus string
	var preGeneration int64
	var preEvents int
	if err := store.db.QueryRow(`SELECT status, claim_generation FROM tasks WHERE id=?`, posted.ID).Scan(&preStatus, &preGeneration); err != nil { t.Fatal(err) }
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM task_events WHERE task_id=? AND event_type='cancelled'`, posted.ID).Scan(&preEvents); err != nil { t.Fatal(err) }
	if preStatus != "pending" || preGeneration != 0 || preEvents != 0 {
		t.Fatalf("unauthorized cancellation had side effects: status=%s generation=%d events=%d", preStatus, preGeneration, preEvents)
	}

	cancelled, err := callBusTool[CancelTaskOutput](t, owner, "cancel_task", map[string]any{
		"task_id": posted.ID, "owner_id": "owner-a",
	})
	if err != nil { t.Fatal(err) }
	if cancelled.Status != "cancelled" { t.Fatalf("status = %q, want cancelled", cancelled.Status) }

	replay, err := callBusTool[CancelTaskOutput](t, owner, "cancel_task", map[string]any{
		"task_id": posted.ID, "owner_id": "owner-a",
	})
	if err != nil { t.Fatalf("idempotent cancellation failed: %v", err) }
	if replay.Status != "cancelled" { t.Fatalf("replay status = %q", replay.Status) }

	var status string
	var generation int64
	if err := store.db.QueryRow(`SELECT status, claim_generation FROM tasks WHERE id=?`, posted.ID).Scan(&status, &generation); err != nil { t.Fatal(err) }
	if status != "cancelled" || generation != 1 { t.Fatalf("stored state = %s generation=%d, want cancelled/1", status, generation) }
	var events int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM task_events WHERE task_id=? AND event_type='cancelled'`, posted.ID).Scan(&events); err != nil { t.Fatal(err) }
	if events != 1 { t.Fatalf("cancellation events = %d, want exactly 1", events) }

	if _, err := callBusTool[ClaimTaskOutput](t, owner, "claim_next_task", map[string]any{"role":"tester","agent_id":"worker-a"}); err != nil { t.Fatal(err) }
	var claimed int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE id=? AND status='in_progress'`, posted.ID).Scan(&claimed); err != nil { t.Fatal(err) }
	if claimed != 0 { t.Fatal("cancelled pending task was claimable") }
}

func TestCancelInProgressTaskFencesWorkerAndRejectsTerminalCancellation(t *testing.T) {
	store := newTestStore(t, time.Minute)
	owner := testBusClient(t, store)
	worker := testBusClient(t, store)

	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "running cancellation", "target_role": "tester", "payload": "cancel while running", "owner_id": "owner-a",
	})
	if err != nil { t.Fatal(err) }
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
		"role": "tester", "agent_id": "worker-a",
	})
	if err != nil { t.Fatal(err) }
	if !claimed.Found || claimed.Task == nil { t.Fatal("worker did not claim task") }
	generation := claimed.Task.ClaimGeneration

	cancelled, err := callBusTool[CancelTaskOutput](t, owner, "cancel_task", map[string]any{
		"task_id": posted.ID, "owner_id": "owner-a",
	})
	if err != nil { t.Fatal(err) }
	if cancelled.Status != "cancelled" { t.Fatalf("status = %q, want cancelled", cancelled.Status) }

	var claimedBy, lease string
	var nextGeneration int64
	if err := store.db.QueryRow(`SELECT claimed_by, lease_expires, claim_generation FROM tasks WHERE id=?`, posted.ID).Scan(&claimedBy, &lease, &nextGeneration); err != nil { t.Fatal(err) }
	if claimedBy != "" || lease != "" || nextGeneration != generation+1 {
		t.Fatalf("cancellation did not clear/fence claim: claimed_by=%q lease=%q generation=%d old=%d", claimedBy, lease, nextGeneration, generation)
	}

	if _, err := callBusTool[HeartbeatTaskOutput](t, worker, "heartbeat_task", map[string]any{
		"task_id": posted.ID, "agent_id": "worker-a", "claim_generation": generation,
	}); err == nil { t.Fatal("cancelled worker heartbeat was accepted") }
	if _, err := callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
		"task_id": posted.ID, "agent_id": "worker-a", "claim_generation": generation,
		"summary": "late worker completion after owner cancellation",
	}); err == nil { t.Fatal("late worker completion was accepted") }
}

func TestCompletedTaskCannotBeCancelled(t *testing.T) {
	store := newTestStore(t, time.Minute)
	owner := testBusClient(t, store)
	worker := testBusClient(t, store)
	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "terminal task", "target_role": "tester", "payload": "complete first", "owner_id": "owner-a",
	})
	if err != nil { t.Fatal(err) }
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{"role":"tester","agent_id":"worker-a"})
	if err != nil { t.Fatal(err) }
	if _, err := callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
		"task_id": posted.ID, "agent_id": "worker-a", "claim_generation": claimed.Task.ClaimGeneration,
		"summary": "completed task with a valid summary",
	}); err != nil { t.Fatal(err) }
	if _, err := callBusTool[CancelTaskOutput](t, owner, "cancel_task", map[string]any{
		"task_id": posted.ID, "owner_id": "owner-a",
	}); err == nil { t.Fatal("completed task was cancelled") }
}
