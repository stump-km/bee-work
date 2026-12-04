package main

import (
    "context"
    "database/sql"
    "fmt"
    "encoding/json"
    "net/http"
    "net/http/httptest"
    "path/filepath"
    "sync"
    "testing"
    "time"

    "github.com/modelcontextprotocol/go-sdk/mcp"
)

func testBusClient(t *testing.T, store *BusStore) *mcp.ClientSession {
    t.Helper()
    handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
        return buildServer(store)
    }, nil)
    server := httptest.NewServer(handler)
    t.Cleanup(server.Close)

    client := mcp.NewClient(&mcp.Implementation{Name: "agent-bus-test", Version: "test"}, nil)
    session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL}, nil)
    if err != nil {
        t.Fatalf("connect MCP test client: %v", err)
    }
    t.Cleanup(func() { _ = session.Close() })
    return session
}

func callBusTool[T any](t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (T, error) {
    t.Helper()
    var out T
    result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
    if err != nil {
        return out, err
    }
    if result.IsError {
        return out, fmt.Errorf("tool %s returned an MCP error", name)
    }
    raw, err := json.Marshal(result.StructuredContent)
    if err != nil {
        return out, err
    }
    err = json.Unmarshal(raw, &out)
    return out, err
}

func newTestStore(t *testing.T, lease time.Duration) *BusStore {
    t.Helper()
    store, err := NewBusStore(filepath.Join(t.TempDir(), "bus.db"), lease)
    if err != nil {
        t.Fatalf("create bus store: %v", err)
    }
    t.Cleanup(func() { _ = store.Close() })
    return store
}

func TestClaimGenerationRejectsExpiredOwnerAndFencesLateCompletion(t *testing.T) {
    store := newTestStore(t, time.Minute)
    owner := testBusClient(t, store)
    workerA := testBusClient(t, store)
    workerB := testBusClient(t, store)

    posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
        "title": "fencing test", "target_role": "tester", "payload": "exercise lease fencing",
    })
    if err != nil { t.Fatal(err) }

    first, err := callBusTool[ClaimTaskOutput](t, workerA, "claim_next_task", map[string]any{
        "role": "tester", "agent_id": "worker-a",
    })
    if err != nil { t.Fatal(err) }
    if !first.Found || first.Task == nil { t.Fatal("worker A did not claim task") }
    oldGeneration := first.Task.ClaimGeneration
    if oldGeneration != 1 { t.Fatalf("first claim generation = %d, want 1", oldGeneration) }

    // Simulate a lease expiring while the old worker is still alive.
    if _, err := store.db.Exec(`UPDATE tasks SET lease_expires = ? WHERE id = ?`, formatUTC(time.Now().UTC().Add(-time.Second)), posted.ID); err != nil {
        t.Fatal(err)
    }
    _, err = callBusTool[HeartbeatTaskOutput](t, workerA, "heartbeat_task", map[string]any{
        "task_id": posted.ID, "agent_id": "worker-a", "claim_generation": oldGeneration,
    })
    if err == nil { t.Fatal("expired heartbeat was accepted") }

    second, err := callBusTool[ClaimTaskOutput](t, workerB, "claim_next_task", map[string]any{
        "role": "tester", "agent_id": "worker-b",
    })
    if err != nil { t.Fatal(err) }
    if !second.Found || second.Task == nil { t.Fatal("worker B did not reclaim task") }
    if second.Task.ClaimGeneration <= oldGeneration {
        t.Fatalf("new generation = %d, old generation = %d", second.Task.ClaimGeneration, oldGeneration)
    }

    _, err = callBusTool[CompleteTaskOutput](t, workerA, "complete_task", map[string]any{
        "task_id": posted.ID, "agent_id": "worker-a", "claim_generation": oldGeneration,
        "summary": "late result from stale owner must never win",
    })
    if err == nil { t.Fatal("stale owner completion was accepted") }
    var statusAfterStale, claimantAfterStale string
    var receiptsAfterStale int
    if err := store.db.QueryRow(`SELECT status, claimed_by FROM tasks WHERE id=?`, posted.ID).Scan(&statusAfterStale, &claimantAfterStale); err != nil { t.Fatal(err) }
    if err := store.db.QueryRow(`SELECT COUNT(*) FROM completion_receipts WHERE task_id=?`, posted.ID).Scan(&receiptsAfterStale); err != nil { t.Fatal(err) }
    if statusAfterStale != "in_progress" || claimantAfterStale != "worker-b" || receiptsAfterStale != 0 {
        t.Fatalf("stale completion had side effects: status=%s claimant=%s receipts=%d", statusAfterStale, claimantAfterStale, receiptsAfterStale)
    }

    completed, err := callBusTool[CompleteTaskOutput](t, workerB, "complete_task", map[string]any{
        "task_id": posted.ID, "agent_id": "worker-b", "claim_generation": second.Task.ClaimGeneration,
        "summary": "current owner completed the task correctly",
    })
    if err != nil { t.Fatal(err) }
    if completed.Status != "completed" { t.Fatalf("status = %q, want completed", completed.Status) }

    // A retry after a lost response must return the original completion.
    replay, err := callBusTool[CompleteTaskOutput](t, workerB, "complete_task", map[string]any{
        "task_id": posted.ID, "agent_id": "worker-b", "claim_generation": second.Task.ClaimGeneration,
        "summary": "current owner completed the task correctly",
    })
    if err != nil { t.Fatalf("idempotent completion retry failed: %v", err) }
    if replay.Status != completed.Status { t.Fatalf("retry status = %q, first status = %q", replay.Status, completed.Status) }

    var receiptCount int
    if err := store.db.QueryRow(`SELECT COUNT(*) FROM completion_receipts WHERE task_id = ?`, posted.ID).Scan(&receiptCount); err != nil { t.Fatal(err) }
    if receiptCount != 1 { t.Fatalf("completion receipts = %d, want 1", receiptCount) }

    var status, claimedBy string
    var generation int64
    if err := store.db.QueryRow(`SELECT status, claimed_by, claim_generation FROM tasks WHERE id = ?`, posted.ID).Scan(&status, &claimedBy, &generation); err != nil {
        t.Fatal(err)
    }
    if status != "completed" || claimedBy != "worker-b" || generation != second.Task.ClaimGeneration {
        t.Fatalf("final task state status=%s owner=%s generation=%d", status, claimedBy, generation)
    }
}

func TestConcurrentWorkersOnlyOneClaimsTask(t *testing.T) {
    store := newTestStore(t, time.Minute)
    owner := testBusClient(t, store)
    if _, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
        "title": "single claim", "target_role": "tester", "payload": "one worker only",
    }); err != nil { t.Fatal(err) }

    clients := []*mcp.ClientSession{testBusClient(t, store), testBusClient(t, store)}
    var wg sync.WaitGroup
    found := make(chan bool, len(clients))
    errs := make(chan error, len(clients))
    for i, client := range clients {
        wg.Add(1)
        go func(i int, client *mcp.ClientSession) {
            defer wg.Done()
            out, err := callBusTool[ClaimTaskOutput](t, client, "claim_next_task", map[string]any{
                "role": "tester", "agent_id": fmt.Sprintf("worker-%d", i),
            })
            if err != nil { errs <- err; return }
            found <- out.Found
        }(i, client)
    }
    wg.Wait()
    close(found)
    close(errs)
    for err := range errs { t.Fatal(err) }
    claims := 0
    for ok := range found { if ok { claims++ } }
    if claims != 1 { t.Fatalf("successful claims = %d, want exactly 1", claims) }
}

func TestArtifactAndStateAreScopedToOwnerOrSession(t *testing.T) {
    store := newTestStore(t, time.Minute)
    owner := testBusClient(t, store)
    worker := testBusClient(t, store)

    posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
        "title": "owner scoped artifact", "target_role": "tester", "payload": "artifact ownership test",
        "owner_id": "owner-a", "client_id": "client-a", "session_id": "session-a",
        "artifact_key": "artifact-owner-a",
    })
    if err != nil { t.Fatal(err) }
    claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
        "role": "tester", "agent_id": "worker-a",
    })
    if err != nil { t.Fatal(err) }
    if !claimed.Found { t.Fatal("worker did not claim owner-scoped task") }

    _, err = callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
        "task_id": posted.ID, "agent_id": "worker-a", "claim_generation": claimed.Task.ClaimGeneration,
        "summary": "artifact ownership completion passed", "full_content": "private artifact body",
        "artifact_key": "artifact-owner-a",
    })
    if err != nil { t.Fatal(err) }

    deniedOwner, err := callBusTool[GetArtifactOutput](t, owner, "get_artifact", map[string]any{
        "artifact_key": "artifact-owner-a", "owner_id": "owner-b",
    })
    if err != nil { t.Fatal(err) }
    if deniedOwner.Found { t.Fatal("foreign owner read another owner's artifact") }

    deniedSession, err := callBusTool[GetArtifactOutput](t, owner, "get_artifact", map[string]any{
        "artifact_key": "artifact-owner-a", "session_id": "session-b",
    })
    if err != nil { t.Fatal(err) }
    if deniedSession.Found { t.Fatal("foreign session read another session's artifact") }

    allowed, err := callBusTool[GetArtifactOutput](t, owner, "get_artifact", map[string]any{
        "artifact_key": "artifact-owner-a", "owner_id": "owner-a",
    })
    if err != nil { t.Fatal(err) }
    if !allowed.Found || allowed.Content != "private artifact body" {
        t.Fatalf("owner artifact read failed: %+v", allowed)
    }

    bySession, err := callBusTool[GetArtifactOutput](t, owner, "get_artifact", map[string]any{
        "artifact_key": "artifact-owner-a", "session_id": "session-a",
    })
    if err != nil { t.Fatal(err) }
    if !bySession.Found { t.Fatal("matching session could not read its artifact") }

    var eventOwner, eventClient, eventSession, reasonCode string
    if err := store.db.QueryRow(`SELECT owner_id, client_id, session_id, reason_code FROM task_events WHERE task_id=? AND event_type=?`, posted.ID, "completed").Scan(&eventOwner, &eventClient, &eventSession, &reasonCode); err != nil { t.Fatal(err) }
    if eventOwner != "owner-a" || eventClient != "client-a" || eventSession != "session-a" || reasonCode != "task_completed" {
        t.Fatalf("audit context mismatch: owner=%s client=%s session=%s reason=%s", eventOwner, eventClient, eventSession, reasonCode)
    }
    if _, err := store.db.Exec(`UPDATE task_events SET details='tampered' WHERE task_id=?`, posted.ID); err == nil {
        t.Fatal("append-only audit event was mutable")
    }

    if _, err := callBusTool[GetArtifactOutput](t, owner, "get_artifact", map[string]any{
        "artifact_key": "artifact-owner-a",
    }); err == nil {
        t.Fatal("artifact read without owner/session context was accepted")
    }

    if _, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
        "title": "other owner task", "target_role": "tester", "payload": "separate tenant",
        "owner_id": "owner-b", "client_id": "client-b",
    }); err != nil { t.Fatal(err) }

    ownerState, err := callBusTool[BusStateSnapshot](t, owner, "bus_state", map[string]any{"owner_id": "owner-a"})
    if err != nil { t.Fatal(err) }
    if len(ownerState.Tasks) != 1 || ownerState.Tasks[0].ID != posted.ID {
        t.Fatalf("owner-scoped state returned unexpected tasks: %+v", ownerState.Tasks)
    }
    clientState, err := callBusTool[BusStateSnapshot](t, owner, "bus_state", map[string]any{"client_id": "client-b"})
    if err != nil { t.Fatal(err) }
    if len(clientState.Tasks) != 1 || clientState.Tasks[0].OwnerID != "owner-b" {
        t.Fatalf("client-scoped state returned unexpected tasks: %+v", clientState.Tasks)
    }
    if len(ownerState.Agents) != 1 || ownerState.Agents[0].AgentID != "worker-a" {
        t.Fatalf("owner-scoped state did not return only its associated worker: %+v", ownerState.Agents)
    }
    if len(clientState.Agents) != 0 {
        t.Fatalf("client-scoped state leaked another tenant's worker presence: %+v", clientState.Agents)
    }
}

func TestLegacyWorkerCanHeartbeatAndCompleteFirstAttempt(t *testing.T) {
    store := newTestStore(t, time.Minute)
    owner := testBusClient(t, store)
    worker := testBusClient(t, store)
    posted, err := callBusTool[PostTaskOutput](t, owner, "post_task", map[string]any{
        "title": "legacy compatibility", "target_role": "legacy", "payload": "first-attempt compatibility",
    })
    if err != nil { t.Fatal(err) }
    claimed, err := callBusTool[ClaimTaskOutput](t, worker, "claim_next_task", map[string]any{
        "role": "legacy", "agent_id": "legacy-worker",
    })
    if err != nil { t.Fatal(err) }
    if !claimed.Found { t.Fatal("legacy worker did not claim task") }

    if _, err := callBusTool[HeartbeatTaskOutput](t, worker, "heartbeat_task", map[string]any{
        "task_id": posted.ID, "agent_id": "legacy-worker",
    }); err != nil { t.Fatalf("legacy first-attempt heartbeat rejected: %v", err) }

    result, err := callBusTool[CompleteTaskOutput](t, worker, "complete_task", map[string]any{
        "task_id": posted.ID, "agent_id": "legacy-worker",
        "summary": "legacy worker completed first attempt without a fencing token",
    })
    if err != nil { t.Fatalf("legacy first-attempt completion rejected: %v", err) }
    if result.Status != "completed" { t.Fatalf("status = %q, want completed", result.Status) }
}

func TestLegacyDatabaseReceivesFencingMigration(t *testing.T) {
    path := filepath.Join(t.TempDir(), "legacy.db")
    db, err := sql.Open("sqlite", path)
    if err != nil { t.Fatal(err) }
    _, err = db.Exec(`
        CREATE TABLE tasks (
            seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
            session_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL,
            target_role TEXT NOT NULL, payload TEXT NOT NULL, created_by TEXT NOT NULL,
            claimed_by TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
            summary TEXT NOT NULL DEFAULT '', artifact_key TEXT NOT NULL DEFAULT '',
            lease_expires TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL
        );
        CREATE TABLE artifacts (artifact_key TEXT PRIMARY KEY, content TEXT NOT NULL, updated_at TEXT NOT NULL);
        CREATE TABLE task_events (event_id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL, event_type TEXT NOT NULL, actor_id TEXT NOT NULL DEFAULT '', claim_generation INTEGER NOT NULL DEFAULT 0, occurred_at TEXT NOT NULL, details TEXT NOT NULL DEFAULT '');
        CREATE TABLE agents (agent_id TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '', last_seen TEXT NOT NULL);
    `)
    if err != nil { t.Fatal(err) }
    _ = db.Close()

    store, err := NewBusStore(path, time.Minute)
    if err != nil { t.Fatalf("open and migrate legacy database: %v", err) }
    defer store.Close()

    rows, err := store.db.Query(`PRAGMA table_info(tasks)`)
    if err != nil { t.Fatal(err) }
    defer rows.Close()
    columns := map[string]bool{}
    for rows.Next() {
        var cid, notnull, pk int
        var name, typ string
        var dflt sql.NullString
        if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil { t.Fatal(err) }
        columns[name] = true
    }
    for _, required := range []string{"claim_generation", "attempt_count", "last_error", "owner_id", "client_id"} {
        if !columns[required] { t.Errorf("migration did not add %s", required) }
    }
    eventRows, err := store.db.Query(`PRAGMA table_info(task_events)`)
    if err != nil { t.Fatal(err) }
    eventColumns := map[string]bool{}
    for eventRows.Next() {
        var cid, notnull, pk int
        var name, typ string
        var dflt sql.NullString
        if err := eventRows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil { t.Fatal(err) }
        eventColumns[name] = true
    }
    _ = eventRows.Close()
    for _, required := range []string{"owner_id", "client_id", "session_id", "reason_code"} {
        if !eventColumns[required] { t.Errorf("migration did not add task_events.%s", required) }
    }
    var versionCount int
    if err := store.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 1`).Scan(&versionCount); err != nil { t.Fatal(err) }
    if versionCount != 1 { t.Fatalf("schema migration version 1 rows = %d, want 1", versionCount) }
}
