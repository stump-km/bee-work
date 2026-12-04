package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLeaseTimestampNormalizationRunsOnce(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lease-migration.db")
	store, err := NewBusStore(dbPath, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	legacyTime := time.Now().UTC().Truncate(time.Second).Add(123 * time.Millisecond)
	legacyValue := legacyTime.Format(time.RFC3339Nano)
	if _, err := store.db.Exec(`DELETE FROM schema_migrations WHERE version = 5`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`
		INSERT INTO tasks (id, session_id, owner_id, client_id, title, target_role, payload, created_by, status, lease_expires, updated_at)
		VALUES ('lease-test', '', 'owner', 'client', 'legacy lease', 'tester', '', 'test', 'in_progress', ?, ?)
	`, legacyValue, formatUTC(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = NewBusStore(dbPath, time.Minute)
	if err != nil {
		t.Fatalf("first migration startup: %v", err)
	}
	var normalized string
	if err := store.db.QueryRow(`SELECT lease_expires FROM tasks WHERE id='lease-test'`).Scan(&normalized); err != nil {
		t.Fatal(err)
	}
	if want := formatUTC(legacyTime); normalized != want {
		t.Fatalf("normalized lease = %q, want %q", normalized, want)
	}

	// Any later rewrite of this row would fail startup. A successful second
	// startup proves migration 5 is recorded and the table is not rescanned.
	if _, err := store.db.Exec(`
		CREATE TRIGGER reject_repeated_lease_normalization
		BEFORE UPDATE OF lease_expires ON tasks
		WHEN OLD.id = 'lease-test'
		BEGIN SELECT RAISE(ABORT, 'lease timestamp was rewritten after migration'); END
	`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = NewBusStore(dbPath, time.Minute)
	if err != nil {
		t.Fatalf("second startup must skip lease normalization: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}
