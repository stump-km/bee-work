package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ensureWakeOutboxSchema is migration 6. It is safe to run at every startup;
// schema changes are transactional and the version row is written last.
func ensureWakeOutboxSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil { return err }
	defer func() { _ = tx.Rollback() }()
	var applied int
	err = tx.QueryRow(`SELECT 1 FROM schema_migrations WHERE version=6`).Scan(&applied)
	if err == nil { return tx.Commit() }
	if !errors.Is(err, sql.ErrNoRows) { return err }
	statements := []string{
		`CREATE TABLE IF NOT EXISTS agent_wake_configs (
			agent_id TEXT PRIMARY KEY,
			endpoint_url TEXT NOT NULL,
			key_id TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS wake_outbox (
			event_id TEXT PRIMARY KEY,
			agent_id TEXT NOT NULL,
			task_id TEXT NOT NULL UNIQUE,
			delivery_id TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','leased','sent','dead_letter')),
			attempts INTEGER NOT NULL DEFAULT 0,
			next_attempt_at TEXT NOT NULL,
			lease_owner TEXT NOT NULL DEFAULT '',
			lease_expires TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_wake_outbox_due ON wake_outbox(state,next_attempt_at,created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_wake_outbox_agent ON wake_outbox(agent_id,state,created_at)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil { return fmt.Errorf("wake migration: %w", err) }
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(6, strftime('%Y-%m-%dT%H:%M:%f000000Z','now'))`); err != nil {
		return fmt.Errorf("record wake migration: %w", err)
	}
	return tx.Commit()
}

// enqueueWakeIntentTx writes only a minimal identifier envelope. Provider
// prompts and credentials remain in the task store / Worker configuration.
// No row is created for Agents that have not explicitly enabled event wake.
func enqueueWakeIntentTx(ctx context.Context, tx *sql.Tx, agentID, taskID, deliveryID, now string) error {
	var enabled int
	err := tx.QueryRowContext(ctx, `SELECT enabled FROM agent_wake_configs WHERE agent_id=?`, agentID).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && enabled != 1) { return nil }
	if err != nil { return err }
	eventID := "wake-" + taskID
	_, err = tx.ExecContext(ctx, `
		INSERT INTO wake_outbox(event_id,agent_id,task_id,delivery_id,state,attempts,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,'pending',0,?,?,?)
	`, eventID, agentID, taskID, deliveryID, now, now, now)
	return err
}
