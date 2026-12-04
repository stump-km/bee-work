package main

import (
	"testing"
	"time"
)

func TestArtifactKeyCollisionCannotOverwriteOrCompleteSecondTask(t *testing.T) {
	store := newTestStore(t, time.Minute)
	owner := testBusClient(t, store)
	worker := testBusClient(t, store)

	firstTask, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "artifact owner", "target_role": "artifact-collision", "payload": "original artifact owner",
		"owner_id": "owner-one", "session_id": "session-one", "artifact_key": "shared-artifact-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	firstClaim, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
		"role": "artifact-collision", "agent_id": "worker-one",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !firstClaim.Found {
		t.Fatal("first task was not claimed")
	}
	if _, err := callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
		"task_id": firstTask.ID, "agent_id": "worker-one", "claim_generation": firstClaim.Task.ClaimGeneration,
		"summary": "first task stored the artifact successfully", "full_content": "original content",
	}); err != nil {
		t.Fatal(err)
	}

	secondTask, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "artifact collision", "target_role": "artifact-collision", "payload": "attempt to reuse an owned key",
		"owner_id": "owner-two", "session_id": "session-two", "artifact_key": "shared-artifact-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	secondClaim, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
		"role": "artifact-collision", "agent_id": "worker-two",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !secondClaim.Found {
		t.Fatal("second task was not claimed")
	}
	_, err = callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
		"task_id": secondTask.ID, "agent_id": "worker-two", "claim_generation": secondClaim.Task.ClaimGeneration,
		"summary": "second task must not replace the first task's artifact", "full_content": "attacker overwrite",
	})
	if err == nil {
		t.Fatal("second task overwrote an artifact key owned by another task")
	}

	var taskStatus, artifactTaskID, artifactContent string
	if err := store.db.QueryRow("SELECT status FROM tasks WHERE id=?", secondTask.ID).Scan(&taskStatus); err != nil {
		t.Fatal(err)
	}
	if taskStatus != "in_progress" {
		t.Fatalf("collision task status = %q, want in_progress after rollback", taskStatus)
	}
	if err := store.db.QueryRow("SELECT task_id, content FROM artifacts WHERE artifact_key='shared-artifact-key'").Scan(&artifactTaskID, &artifactContent); err != nil {
		t.Fatal(err)
	}
	if artifactTaskID != firstTask.ID || artifactContent != "original content" {
		t.Fatalf("original artifact was changed: task=%q content=%q", artifactTaskID, artifactContent)
	}
	var receiptCount int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM completion_receipts WHERE task_id=?", secondTask.ID).Scan(&receiptCount); err != nil {
		t.Fatal(err)
	}
	if receiptCount != 0 {
		t.Fatalf("failed collision created %d completion receipts", receiptCount)
	}
}
