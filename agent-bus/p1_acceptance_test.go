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
