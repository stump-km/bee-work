package main

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Separate BusStore instances model separate OS processes: their in-memory
// mutexes do not coordinate, so SQLite must provide the serialization.
func TestCrossStoreConcurrentClaimsHaveSingleWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	storeA, err := NewBusStore(path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer storeA.Close()
	storeB, err := NewBusStore(path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer storeB.Close()

	owner := testBusClient(t, storeA)
	if _, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "cross-store race", "target_role": "race", "payload": "exactly one claimant",
	}); err != nil {
		t.Fatal(err)
	}

	workerA := testBusClient(t, storeA)
	workerB := testBusClient(t, storeB)
	start := make(chan struct{})
	type result struct {
		out ClaimTaskOutput
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i, session := range []*mcp.ClientSession{workerA, workerB} {
		wg.Add(1)
		go func(i int, session *mcp.ClientSession) {
			defer wg.Done()
			<-start
			out, err := callBusTool[ClaimTaskOutput](t, session, "claim_next_task", map[string]any{
				"role": "race", "agent_id": fmt.Sprintf("cross-store-%d", i),
			})
			results <- result{out: out, err: err}
		}(i, session)
	}
	close(start)
	wg.Wait()
	close(results)

	winners := 0
	for r := range results {
		if r.err != nil {
			t.Fatalf("cross-store claim failed instead of resolving the race: %v", r.err)
		}
		if r.out.Found {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("successful claims = %d, want exactly one", winners)
	}
	var status string
	var attempts int64
	if err := storeA.db.QueryRow("SELECT status, attempt_count FROM tasks WHERE target_role='race'").Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "in_progress" || attempts != 1 {
		t.Fatalf("persisted state status=%q attempts=%d, want in_progress/1", status, attempts)
	}
}

func TestCompletionTransactionRollsBackTaskArtifactAndAudit(t *testing.T) {
	store := newTestStore(t, time.Minute)
	owner := testBusClient(t, store)
	worker := testBusClient(t, store)
	posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
		"title": "atomic completion", "target_role": "atomic", "payload": "rollback all completion writes",
		"owner_id": "owner-atomic", "session_id": "session-atomic", "artifact_key": "atomic-artifact",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
		"role": "atomic", "agent_id": "atomic-worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !claimed.Found {
		t.Fatal("worker did not claim task")
	}

	// Fail the final write in complete_task, after task, artifact and event
	// writes have been attempted inside the same transaction.
	if _, err := store.db.Exec("CREATE TRIGGER reject_completion_receipt BEFORE INSERT ON completion_receipts BEGIN SELECT RAISE(ABORT, 'injected receipt failure'); END"); err != nil {
		t.Fatal(err)
	}
	_, err = callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
		"task_id": posted.ID, "agent_id": "atomic-worker", "claim_generation": claimed.Task.ClaimGeneration,
		"summary": "completion transaction rollback test", "full_content": "must not persist",
		"artifact_key": "atomic-artifact",
	})
	if err == nil {
		t.Fatal("injected receipt failure did not fail completion")
	}

	var status, lease string
	if err := store.db.QueryRow("SELECT status, lease_expires FROM tasks WHERE id=?", posted.ID).Scan(&status, &lease); err != nil {
		t.Fatal(err)
	}
	if status != "in_progress" || lease == "" {
		t.Fatalf("task partially transitioned: status=%q lease=%q", status, lease)
	}
	checks := []struct {
		name, query string
		args        []any
	}{
		{"artifact", "SELECT COUNT(*) FROM artifacts WHERE artifact_key='atomic-artifact'", nil},
		{"completion event", "SELECT COUNT(*) FROM task_events WHERE task_id=? AND event_type='completed'", []any{posted.ID}},
		{"receipt", "SELECT COUNT(*) FROM completion_receipts WHERE task_id=?", []any{posted.ID}},
	}
	for _, check := range checks {
		var count int
		if err := store.db.QueryRow(check.query, check.args...).Scan(&count); err != nil {
			t.Fatalf("%s query: %v", check.name, err)
		}
		if count != 0 {
			t.Fatalf("%s leaked from rolled-back completion: count=%d", check.name, count)
		}
	}
}


func TestFormatUTCIsLexicallySortableAtSubsecondPrecision(t *testing.T) {
	base := time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)
	times := []time.Time{
		base.Add(100 * time.Millisecond),
		base.Add(110 * time.Millisecond),
		base.Add(900 * time.Millisecond),
		base.Add(time.Second),
	}
	var previous string
	for _, value := range times {
		current := formatUTC(value)
		if previous != "" && current <= previous {
			t.Fatalf("formatted timestamps are not lexically increasing: previous=%q current=%q", previous, current)
		}
		previous = current
	}
	if got, want := formatUTC(times[0]), "2026-12-04T11:00:00.100000000Z"; got != want {
		t.Fatalf("fixed-width timestamp = %q, want %q", got, want)
	}
}

func TestLegacyLeaseTimestampIsNormalizedOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-lease.db")
	store, err := NewBusStore(path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.Exec("INSERT INTO tasks (id,title,target_role,payload,created_by,status,lease_expires,updated_at) VALUES ('legacy-lease','legacy','test','payload','test','in_progress','2026-12-04T11:00:00.1Z','2026-12-04T10:59:00Z')")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewBusStore(path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var got string
	if err := reopened.db.QueryRow("SELECT lease_expires FROM tasks WHERE id='legacy-lease'").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "2026-12-04T11:00:00.100000000Z"; got != want {
		t.Fatalf("normalized lease = %q, want %q", got, want)
	}
}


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
