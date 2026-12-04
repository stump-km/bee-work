package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestSnapshotForIdentityUsesDatabaseScopeAndPreservesOwnerPrecedence(t *testing.T) {
	store := newTestStore(t, time.Minute)
	now := formatUTC(time.Now().UTC())
	rows := []struct {
		id, owner, client, artifact string
	}{
		{"task-a1", "owner-a", "shared-client", "artifact-a1"},
		{"task-a2", "owner-a", "client-a", "artifact-a2"},
		{"task-b1", "owner-b", "shared-client", "artifact-b1"},
	}
	for _, row := range rows {
		_, err := store.db.Exec(`
			INSERT INTO tasks (id, session_id, owner_id, client_id, title, target_role, payload, created_by, status, updated_at)
			VALUES (?, '', ?, ?, ?, 'tester', '', 'test', 'completed', ?)
		`, row.id, row.owner, row.client, row.id, now)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.db.Exec(`
			INSERT INTO artifacts (artifact_key, task_id, owner_id, session_id, content, updated_at)
			VALUES (?, ?, ?, '', 'content', ?)
		`, row.artifact, row.id, row.owner, now)
		if err != nil {
			t.Fatal(err)
		}
	}

	store.mu.Lock()
	ownerSnapshot, err := store.snapshotForIdentityLocked(context.Background(), "owner-a", "shared-client")
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(ownerSnapshot.Tasks) != 2 || len(ownerSnapshot.ArtifactKeys) != 2 {
		t.Fatalf("owner scope returned %d tasks and %d artifacts; want 2 and 2", len(ownerSnapshot.Tasks), len(ownerSnapshot.ArtifactKeys))
	}
	if ownerSnapshot.Tasks[0].ID != "task-a1" || ownerSnapshot.Tasks[1].ID != "task-a2" {
		t.Fatalf("owner task order/scope mismatch: %+v", ownerSnapshot.Tasks)
	}
	if ownerSnapshot.ArtifactKeys[0] != "artifact-a1" || ownerSnapshot.ArtifactKeys[1] != "artifact-a2" {
		t.Fatalf("owner artifact scope mismatch: %v", ownerSnapshot.ArtifactKeys)
	}

	store.mu.Lock()
	clientSnapshot, err := store.snapshotForIdentityLocked(context.Background(), "", "shared-client")
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(clientSnapshot.Tasks) != 2 || len(clientSnapshot.ArtifactKeys) != 2 {
		t.Fatalf("client scope returned %d tasks and %d artifacts; want 2 and 2", len(clientSnapshot.Tasks), len(clientSnapshot.ArtifactKeys))
	}
	if clientSnapshot.Tasks[0].ID != "task-a1" || clientSnapshot.Tasks[1].ID != "task-b1" {
		t.Fatalf("client scope mismatch: %+v", clientSnapshot.Tasks)
	}
}

func BenchmarkSnapshotForIdentity(b *testing.B) {
	store, err := NewBusStore(filepath.Join(b.TempDir(), "snapshot-bench.db"), time.Minute)
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()

	tx, err := store.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	now := formatUTC(time.Now().UTC())
	const total = 10000
	for i := 0; i < total; i++ {
		owner := "other-owner"
		client := "other-client"
		if i%100 == 0 {
			owner = "target-owner"
			client = "target-client"
		}
		taskID := fmt.Sprintf("bench-task-%05d", i)
		artifactKey := fmt.Sprintf("bench-artifact-%05d", i)
		if _, err := tx.Exec(`
			INSERT INTO tasks (id, session_id, owner_id, client_id, title, target_role, payload, created_by, status, updated_at)
			VALUES (?, '', ?, ?, 'benchmark', 'tester', '', 'bench', 'completed', ?)
		`, taskID, owner, client, now); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Exec(`
			INSERT INTO artifacts (artifact_key, task_id, owner_id, session_id, content, updated_at)
			VALUES (?, ?, ?, '', 'payload', ?)
		`, artifactKey, taskID, owner, now); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		store.mu.Lock()
		_, err := store.snapshotForIdentityLocked(ctx, "target-owner", "")
		store.mu.Unlock()
		if err != nil {
			b.Fatal(err)
		}
	}
}
