package main

import (
	"context"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

type Task struct {
	ID           string `json:"id"`
	SessionID    string `json:"session_id,omitempty"`
	OwnerID      string `json:"owner_id,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	Title        string `json:"title"`
	TargetRole   string `json:"target_role"`
	Payload      string `json:"payload"`
	CreatedBy    string `json:"created_by"`
	ClaimedBy    string `json:"claimed_by,omitempty"`
	Status       string `json:"status"` // pending | in_progress | completed | failed | cancelled
	Summary      string `json:"summary,omitempty"`
	ArtifactKey      string `json:"artifact_key,omitempty"`
	RoutingKind      string `json:"routing_kind"`
	RecipientAgentID string `json:"recipient_agent_id,omitempty"`
	ParentRequestID  string `json:"parent_request_id,omitempty"`
	DeliveryID       string `json:"delivery_id,omitempty"`
	LeaseExpires     string `json:"lease_expires,omitempty"`
	ClaimGeneration int64  `json:"claim_generation"`
	AttemptCount    int64  `json:"attempt_count"`
	LastError       string `json:"last_error,omitempty"`
	UpdatedAt       string `json:"updated_at"`
}

type BusStore struct {
	db          *sql.DB
	mu          sync.Mutex
	leaseTTL    time.Duration
	presenceTTL time.Duration
	now         func() time.Time
}

func NewBusStore(dbPath string, leaseTTL time.Duration) (*BusStore, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	schema := `
	CREATE TABLE IF NOT EXISTS tasks (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		session_id TEXT NOT NULL DEFAULT '',
		owner_id TEXT NOT NULL DEFAULT '',
		client_id TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL,
		target_role TEXT NOT NULL,
		payload TEXT NOT NULL,
		created_by TEXT NOT NULL,
		claimed_by TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL,
		summary TEXT NOT NULL DEFAULT '',
		artifact_key TEXT NOT NULL DEFAULT '',
		routing_kind TEXT NOT NULL DEFAULT 'role_queue',
		recipient_agent_id TEXT NOT NULL DEFAULT '',
		parent_request_id TEXT NOT NULL DEFAULT '',
		delivery_id TEXT NOT NULL DEFAULT '',
		lease_expires TEXT NOT NULL DEFAULT '',
		claim_generation INTEGER NOT NULL DEFAULT 0,
		attempt_count INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS task_events (
		event_id INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id TEXT NOT NULL,
		event_type TEXT NOT NULL,
		actor_id TEXT NOT NULL DEFAULT '',
		owner_id TEXT NOT NULL DEFAULT '',
		client_id TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL DEFAULT '',
		claim_generation INTEGER NOT NULL DEFAULT 0,
		reason_code TEXT NOT NULL DEFAULT '',
		occurred_at TEXT NOT NULL,
		details TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS idx_task_events_task ON task_events(task_id, event_id);
	CREATE TRIGGER IF NOT EXISTS task_events_no_update BEFORE UPDATE ON task_events BEGIN SELECT RAISE(ABORT, 'task_events is append-only'); END;
	CREATE TRIGGER IF NOT EXISTS task_events_no_delete BEFORE DELETE ON task_events BEGIN SELECT RAISE(ABORT, 'task_events is append-only'); END;

	CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS completion_receipts (
		idempotency_key TEXT PRIMARY KEY,
		task_id TEXT NOT NULL,
		claim_generation INTEGER NOT NULL,
		actor_id TEXT NOT NULL,
		status TEXT NOT NULL,
		artifact_key TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS artifacts (
		artifact_key TEXT PRIMARY KEY,
		task_id TEXT NOT NULL DEFAULT '',
		owner_id TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL DEFAULT '',
		content TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS agents (
		agent_id TEXT PRIMARY KEY,
		role TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		last_seen TEXT NOT NULL
	);

	-- Tenant-scoped roster: one agent may be visible to multiple Owners,
	-- but each Owner sees only agents that have touched its tasks.
	CREATE TABLE IF NOT EXISTS owner_agent_presence (
		agent_id TEXT NOT NULL,
		owner_id TEXT NOT NULL DEFAULT '',
		client_id TEXT NOT NULL DEFAULT '',
		role TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		last_seen TEXT NOT NULL,
		PRIMARY KEY(agent_id, owner_id, client_id)
	);
	CREATE INDEX IF NOT EXISTS idx_owner_agent_presence_owner ON owner_agent_presence(owner_id, agent_id);
	CREATE INDEX IF NOT EXISTS idx_owner_agent_presence_client ON owner_agent_presence(client_id, agent_id);

	CREATE TABLE IF NOT EXISTS team_requests (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		owner_id TEXT NOT NULL,
		client_id TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL DEFAULT '',
		instruction TEXT NOT NULL,
		dispatch_mode TEXT NOT NULL,
		audience_snapshot TEXT NOT NULL,
		coordinator_id TEXT NOT NULL DEFAULT '',
		response_policy TEXT NOT NULL DEFAULT '{}',
		idempotency_key TEXT NOT NULL DEFAULT '',
		request_hash TEXT NOT NULL DEFAULT '',
		wake_timeout_seconds INTEGER NOT NULL DEFAULT 0,
		claim_timeout_seconds INTEGER NOT NULL DEFAULT 0,
		run_timeout_seconds INTEGER NOT NULL DEFAULT 0,
		deadline_at TEXT NOT NULL DEFAULT '',
		success_policy TEXT NOT NULL DEFAULT 'all',
		quorum INTEGER NOT NULL DEFAULT 0,
		require_synthesis INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL,
		created_by TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_team_requests_owner ON team_requests(owner_id, seq);

	CREATE TABLE IF NOT EXISTS team_deliveries (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		parent_request_id TEXT NOT NULL,
		participant_id TEXT NOT NULL,
		role_snapshot TEXT NOT NULL,
		child_task_id TEXT NOT NULL UNIQUE,
		state TEXT NOT NULL,
		result_ref TEXT NOT NULL DEFAULT '',
		wake_requested_at TEXT NOT NULL DEFAULT '',
		wake_deadline_at TEXT NOT NULL DEFAULT '',
		woken_at TEXT NOT NULL DEFAULT '',
		claim_deadline_at TEXT NOT NULL DEFAULT '',
		claimed_at TEXT NOT NULL DEFAULT '',
		run_deadline_at TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL DEFAULT '',
		completed_at TEXT NOT NULL DEFAULT '',
		failure_stage TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		UNIQUE(parent_request_id, participant_id)
	);
	CREATE INDEX IF NOT EXISTS idx_team_deliveries_parent ON team_deliveries(parent_request_id, seq);

	CREATE INDEX IF NOT EXISTS idx_tasks_claim ON tasks(status, target_role, seq);

	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}

	// Migration (wave-1, gap 4): agents.empty_strikes counts server-side
	// rejected empty completions per agent. Older DBs lack the column.
	hasStrikes := false
	if prows, perr := db.Query(`PRAGMA table_info(agents)`); perr == nil {
		for prows.Next() {
			var cid int
			var cname, ctype string
			var notnull, pk int
			var dflt sql.NullString
			if serr := prows.Scan(&cid, &cname, &ctype, &notnull, &dflt, &pk); serr == nil && cname == "empty_strikes" {
				hasStrikes = true
			}
		}
		_ = prows.Close()
	}
	if !hasStrikes {
		if _, err := db.Exec(`ALTER TABLE agents ADD COLUMN empty_strikes INTEGER NOT NULL DEFAULT 0`); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	// P1 migration: add fencing and attempt metadata to databases created by earlier versions.
	taskColumns := map[string]bool{}
	trows, terr := db.Query(`PRAGMA table_info(tasks)`)
	if terr != nil { _ = db.Close(); return nil, terr }
	for trows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := trows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil { _ = trows.Close(); _ = db.Close(); return nil, err }
		taskColumns[name] = true
	}
	if err := trows.Err(); err != nil { _ = trows.Close(); _ = db.Close(); return nil, err }
	_ = trows.Close()
	for name, ddl := range map[string]string{
		"claim_generation": `ALTER TABLE tasks ADD COLUMN claim_generation INTEGER NOT NULL DEFAULT 0`,
		"attempt_count": `ALTER TABLE tasks ADD COLUMN attempt_count INTEGER NOT NULL DEFAULT 0`,
		"last_error": `ALTER TABLE tasks ADD COLUMN last_error TEXT NOT NULL DEFAULT ''`,
		"routing_kind": `ALTER TABLE tasks ADD COLUMN routing_kind TEXT NOT NULL DEFAULT 'role_queue'`,
		"recipient_agent_id": `ALTER TABLE tasks ADD COLUMN recipient_agent_id TEXT NOT NULL DEFAULT ''`,
		"parent_request_id": `ALTER TABLE tasks ADD COLUMN parent_request_id TEXT NOT NULL DEFAULT ''`,
		"delivery_id": `ALTER TABLE tasks ADD COLUMN delivery_id TEXT NOT NULL DEFAULT ''`,
		"owner_id": `ALTER TABLE tasks ADD COLUMN owner_id TEXT NOT NULL DEFAULT ''`,
		"client_id": `ALTER TABLE tasks ADD COLUMN client_id TEXT NOT NULL DEFAULT ''`,
	} {
		if !taskColumns[name] {
			if _, err := db.Exec(ddl); err != nil { _ = db.Close(); return nil, fmt.Errorf("migrate tasks.%s: %w", name, err) }
		}
	}

	eventColumns := map[string]bool{}
	eventRows, err := db.Query(`PRAGMA table_info(task_events)`)
	if err != nil { _ = db.Close(); return nil, err }
	for eventRows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := eventRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil { _ = eventRows.Close(); _ = db.Close(); return nil, err }
		eventColumns[name] = true
	}
	if err := eventRows.Err(); err != nil { _ = eventRows.Close(); _ = db.Close(); return nil, err }
	_ = eventRows.Close()
	for name, ddl := range map[string]string{
		"owner_id": `ALTER TABLE task_events ADD COLUMN owner_id TEXT NOT NULL DEFAULT ''`,
		"client_id": `ALTER TABLE task_events ADD COLUMN client_id TEXT NOT NULL DEFAULT ''`,
		"session_id": `ALTER TABLE task_events ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
		"reason_code": `ALTER TABLE task_events ADD COLUMN reason_code TEXT NOT NULL DEFAULT ''`,
	} {
		if !eventColumns[name] { if _, err := db.Exec(ddl); err != nil { _ = db.Close(); return nil, fmt.Errorf("migrate task_events.%s: %w", name, err) } }
	}

	artifactColumns := map[string]bool{}
	arows, err := db.Query(`PRAGMA table_info(artifacts)`)
	if err != nil { _ = db.Close(); return nil, err }
	for arows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := arows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil { _ = arows.Close(); _ = db.Close(); return nil, err }
		artifactColumns[name] = true
	}
	if err := arows.Err(); err != nil { _ = arows.Close(); _ = db.Close(); return nil, err }
	_ = arows.Close()
	for name, ddl := range map[string]string{
		"task_id": `ALTER TABLE artifacts ADD COLUMN task_id TEXT NOT NULL DEFAULT ''`,
		"owner_id": `ALTER TABLE artifacts ADD COLUMN owner_id TEXT NOT NULL DEFAULT ''`,
		"session_id": `ALTER TABLE artifacts ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
	} {
		if !artifactColumns[name] {
			if _, err := db.Exec(ddl); err != nil { _ = db.Close(); return nil, fmt.Errorf("migrate artifacts.%s: %w", name, err) }
		}
	}

	if err := ensureSQLiteColumns(db, "team_requests", map[string]string{
		"idempotency_key": `ALTER TABLE team_requests ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT ''`,
		"request_hash": `ALTER TABLE team_requests ADD COLUMN request_hash TEXT NOT NULL DEFAULT ''`,
		"wake_timeout_seconds": `ALTER TABLE team_requests ADD COLUMN wake_timeout_seconds INTEGER NOT NULL DEFAULT 0`,
		"claim_timeout_seconds": `ALTER TABLE team_requests ADD COLUMN claim_timeout_seconds INTEGER NOT NULL DEFAULT 0`,
		"run_timeout_seconds": `ALTER TABLE team_requests ADD COLUMN run_timeout_seconds INTEGER NOT NULL DEFAULT 0`,
		"deadline_at": `ALTER TABLE team_requests ADD COLUMN deadline_at TEXT NOT NULL DEFAULT ''`,
		"success_policy": `ALTER TABLE team_requests ADD COLUMN success_policy TEXT NOT NULL DEFAULT 'all'`,
		"quorum": `ALTER TABLE team_requests ADD COLUMN quorum INTEGER NOT NULL DEFAULT 0`,
		"require_synthesis": `ALTER TABLE team_requests ADD COLUMN require_synthesis INTEGER NOT NULL DEFAULT 0`,
	}); err != nil { _ = db.Close(); return nil, fmt.Errorf("migrate team_requests: %w", err) }
	if err := ensureSQLiteColumns(db, "team_deliveries", map[string]string{
		"wake_requested_at": `ALTER TABLE team_deliveries ADD COLUMN wake_requested_at TEXT NOT NULL DEFAULT ''`,
		"wake_deadline_at": `ALTER TABLE team_deliveries ADD COLUMN wake_deadline_at TEXT NOT NULL DEFAULT ''`,
		"woken_at": `ALTER TABLE team_deliveries ADD COLUMN woken_at TEXT NOT NULL DEFAULT ''`,
		"claim_deadline_at": `ALTER TABLE team_deliveries ADD COLUMN claim_deadline_at TEXT NOT NULL DEFAULT ''`,
		"claimed_at": `ALTER TABLE team_deliveries ADD COLUMN claimed_at TEXT NOT NULL DEFAULT ''`,
		"run_deadline_at": `ALTER TABLE team_deliveries ADD COLUMN run_deadline_at TEXT NOT NULL DEFAULT ''`,
		"started_at": `ALTER TABLE team_deliveries ADD COLUMN started_at TEXT NOT NULL DEFAULT ''`,
		"completed_at": `ALTER TABLE team_deliveries ADD COLUMN completed_at TEXT NOT NULL DEFAULT ''`,
		"failure_stage": `ALTER TABLE team_deliveries ADD COLUMN failure_stage TEXT NOT NULL DEFAULT ''`,
		"last_error": `ALTER TABLE team_deliveries ADD COLUMN last_error TEXT NOT NULL DEFAULT ''`,
	}); err != nil { _ = db.Close(); return nil, fmt.Errorf("migrate team_deliveries: %w", err) }
	if _, err := db.Exec(`UPDATE tasks SET artifact_key='team/' || parent_request_id || '/' || delivery_id WHERE parent_request_id!='' AND artifact_key=''`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_team_requests_idempotency ON team_requests(owner_id, client_id, session_id, idempotency_key) WHERE idempotency_key!=''`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_team_deliveries_wake ON team_deliveries(participant_id, state, wake_deadline_at)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_task_events_owner ON task_events(owner_id, event_id)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_recipient_claim ON tasks(status, routing_kind, recipient_agent_id, target_role, seq)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_parent_delivery ON tasks(parent_request_id, delivery_id)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_owner_seq ON tasks(owner_id, seq)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_client_seq ON tasks(client_id, seq)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_artifacts_task_key ON artifacts(task_id, artifact_key)`); err != nil { _ = db.Close(); return nil, err }
	if _, err := db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, ?), (2, ?), (3, ?), (4, ?), (5, ?)`, formatUTC(time.Now().UTC()), formatUTC(time.Now().UTC()), formatUTC(time.Now().UTC()), formatUTC(time.Now().UTC()), formatUTC(time.Now().UTC())); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("record schema migration: %w", err)
	}
	if err := normalizeLeaseTimestampsOnce(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("normalize lease timestamps: %w", err)
	}

	return &BusStore{
		db:          db,
		leaseTTL:    leaseTTL,
		presenceTTL: 2 * time.Minute,
		now:         time.Now,
	}, nil
}


func ensureSQLiteColumns(db *sql.DB, table string, additions map[string]string) error {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil { return err }
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid,&name,&ctype,&notnull,&dflt,&pk); err != nil { _ = rows.Close(); return err }
		columns[name] = true
	}
	if err := rows.Err(); err != nil { _ = rows.Close(); return err }
	_ = rows.Close()
	for name, ddl := range additions {
		if columns[name] { continue }
		if _, err := db.Exec(ddl); err != nil { return fmt.Errorf("add %s.%s: %w",table,name,err) }
	}
	return nil
}

func (s *BusStore) Close() error {
	return s.db.Close()
}

// Use a fixed-width UTC representation because lease comparisons are
// performed lexically by SQLite. RFC3339Nano trims trailing fractional
// zeros, which makes variable-width timestamp strings unsafe to order.
func formatUTC(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func (s *BusStore) currentTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

// normalizeLeaseTimestampsOnce is migration 5. It normalizes legacy lease
// strings exactly once; doing a full scan and rewrite on every process start
// makes startup time grow with the number of active tasks.
func normalizeLeaseTimestampsOnce(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var applied int
	err = tx.QueryRow(`SELECT 1 FROM schema_migrations WHERE version = 5`).Scan(&applied)
	if err == nil {
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	rows, err := tx.Query(`SELECT id, lease_expires FROM tasks WHERE lease_expires != ''`)
	if err != nil {
		return err
	}
	type leaseRow struct{ id, value string }
	var updates []leaseRow
	for rows.Next() {
		var item leaseRow
		if err := rows.Scan(&item.id, &item.value); err != nil {
			_ = rows.Close()
			return err
		}
		parsed, err := time.Parse(time.RFC3339Nano, item.value)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("invalid lease_expires for task %s: %w", item.id, err)
		}
		item.value = formatUTC(parsed)
		updates = append(updates, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	for _, item := range updates {
		if _, err := tx.Exec(`UPDATE tasks SET lease_expires=? WHERE id=?`, item.value, item.id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(5, ?)`, formatUTC(time.Now().UTC())); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *BusStore) reclaimExpiredLeasesLocked(ctx context.Context, now time.Time) error {
	nowStr := formatUTC(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil { return err }
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id, claim_generation, claimed_by, owner_id, client_id, session_id FROM tasks WHERE status = 'in_progress' AND lease_expires != '' AND lease_expires < ? ORDER BY seq ASC`, nowStr)
	if err != nil { return err }
	type expiredTask struct { id string; generation int64; owner string; ownerID string; clientID string; sessionID string }
	var expired []expiredTask
	for rows.Next() {
		var item expiredTask
		if err := rows.Scan(&item.id, &item.generation, &item.owner, &item.ownerID, &item.clientID, &item.sessionID); err != nil { _ = rows.Close(); return err }
		expired = append(expired, item)
	}
	if err := rows.Err(); err != nil { _ = rows.Close(); return err }
	_ = rows.Close()
	for _, item := range expired {
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET status='pending', claimed_by='', lease_expires='', claim_generation=claim_generation+1, last_error='lease_expired', updated_at=? WHERE id=? AND status='in_progress' AND claim_generation=? AND lease_expires < ?`, nowStr, item.id, item.generation, nowStr)
		if err != nil { return err }
		n, err := res.RowsAffected()
		if err != nil { return err }
		if n == 1 {
			_, err = tx.ExecContext(ctx, `INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details) VALUES(?,?,?,?,?,?,?,?,?,?)`, item.id, "lease_expired", item.owner, item.ownerID, item.clientID, item.sessionID, item.generation+1, "lease_expired", nowStr, "expired lease reclaimed")
			if err != nil { return err }
		}
	}
	return tx.Commit()
}

// --- Presence Registry ---

// AgentPresence is one row of the presence registry as exposed in the
// state snapshot: who exists, what role they last claimed, and whether
// they have been seen within the presence TTL.
type AgentPresence struct {
	AgentID string `json:"agent_id"`
	Role    string `json:"role,omitempty"`
	Note    string `json:"note,omitempty"`
	LastSeen string `json:"last_seen"`
	Alive   bool   `json:"alive"`
	// Tier is the three-level presence derived per revamp plan S1:
	// "available" (seen within the presence TTL AND holding no
	// in_progress task with a live lease), "recently_active" (seen
	// within 30 minutes), otherwise "registered".
	Tier string `json:"tier"`
	// EmptyStrikes counts server-side rejected empty completions
	// (wave-1, gap 4). Surfaced only; enforcement is the watcher's job.
	EmptyStrikes int `json:"empty_strikes"`
}

// touchPresenceLocked upserts the caller's presence row. Callers must hold
// s.mu. An empty role or note preserves the previously recorded value, so
// task tools can refresh last_seen without knowing the registered role.
func (s *BusStore) touchPresenceLocked(ctx context.Context, agentID, role, note string, now time.Time) error {
	if strings.TrimSpace(agentID) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agents (agent_id, role, note, last_seen) VALUES (?, ?, ?, ?)
		ON CONFLICT(agent_id) DO UPDATE SET
			role = CASE WHEN excluded.role != '' THEN excluded.role ELSE agents.role END,
			note = CASE WHEN excluded.note != '' THEN excluded.note ELSE agents.note END,
			last_seen = excluded.last_seen
	`, agentID, role, note, formatUTC(now))
	return err
}

// listPresenceLocked returns every registered agent with a computed alive
// flag (seen within the presence TTL), a derived three-tier presence
// (revamp plan S1) and the empty-completion strike count. An agent counts
// as busy — and therefore not "available" — while it holds an in_progress
// task whose lease has not expired. Callers must hold s.mu.
func (s *BusStore) listPresenceLocked(ctx context.Context, now time.Time) ([]AgentPresence, error) {
	busy := make(map[string]bool)
	brows, berr := s.db.QueryContext(ctx, `
		SELECT DISTINCT claimed_by FROM tasks
		WHERE status = 'in_progress' AND claimed_by != '' AND lease_expires != '' AND lease_expires > ?
	`, formatUTC(now))
	if berr != nil {
		return nil, berr
	}
	for brows.Next() {
		var id string
		if err := brows.Scan(&id); err != nil {
			_ = brows.Close()
			return nil, err
		}
		busy[id] = true
	}
	if err := brows.Err(); err != nil {
		_ = brows.Close()
		return nil, err
	}
	_ = brows.Close()

	rows, err := s.db.QueryContext(ctx, `SELECT agent_id, role, note, last_seen, empty_strikes FROM agents ORDER BY agent_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AgentPresence, 0)
	for rows.Next() {
		var a AgentPresence
		if err := rows.Scan(&a.AgentID, &a.Role, &a.Note, &a.LastSeen, &a.EmptyStrikes); err != nil {
			return nil, err
		}
		a.Tier = "registered"
		if seen, perr := time.Parse(time.RFC3339Nano, a.LastSeen); perr == nil {
			age := now.Sub(seen)
			a.Alive = age <= s.presenceTTL
			switch {
			case age <= s.presenceTTL && !busy[a.AgentID]:
				a.Tier = "available"
			case age <= 30*time.Minute:
				a.Tier = "recently_active"
			}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// touchOwnerPresenceLocked records an Agent under the task's trusted tenant
// identity. The global agents table remains the internal/admin roster.
func (s *BusStore) touchOwnerPresenceLocked(ctx context.Context, agentID, ownerID, clientID, role, note string, now time.Time) error {
	if strings.TrimSpace(agentID) == "" || (strings.TrimSpace(ownerID) == "" && strings.TrimSpace(clientID) == "") {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO owner_agent_presence(agent_id, owner_id, client_id, role, note, last_seen)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_id, owner_id, client_id) DO UPDATE SET
			role=CASE WHEN excluded.role!='' THEN excluded.role ELSE owner_agent_presence.role END,
			note=CASE WHEN excluded.note!='' THEN excluded.note ELSE owner_agent_presence.note END,
			last_seen=excluded.last_seen
	`, strings.TrimSpace(agentID), strings.TrimSpace(ownerID), strings.TrimSpace(clientID), strings.TrimSpace(role), strings.TrimSpace(note), formatUTC(now))
	return err
}

func (s *BusStore) listOwnerPresenceLocked(ctx context.Context, now time.Time, ownerID, clientID string) ([]AgentPresence, error) {
	query := `
		SELECT p.agent_id, p.role, p.note, p.last_seen, 0
		FROM owner_agent_presence p
		WHERE (? != '' AND p.owner_id=?) OR (? = '' AND ? != '' AND p.client_id=?)
		ORDER BY p.agent_id ASC, p.last_seen DESC
	`
	busy := make(map[string]bool)
	busyRows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT claimed_by FROM tasks
		WHERE status='in_progress' AND claimed_by!='' AND lease_expires!='' AND lease_expires>?
		  AND ((? != '' AND owner_id=?) OR (? = '' AND ? != '' AND client_id=?))
	`, formatUTC(now), ownerID, ownerID, ownerID, clientID, clientID)
	if err != nil { return nil, err }
	for busyRows.Next() {
		var id string
		if err := busyRows.Scan(&id); err != nil { _ = busyRows.Close(); return nil, err }
		busy[id] = true
	}
	if err := busyRows.Err(); err != nil { _ = busyRows.Close(); return nil, err }
	_ = busyRows.Close()
	rows, err := s.db.QueryContext(ctx, query, ownerID, ownerID, ownerID, clientID, clientID)
	if err != nil { return nil, err }
	defer rows.Close()
	out := make([]AgentPresence, 0)
	seen := make(map[string]bool)
	for rows.Next() {
		var a AgentPresence
		if err := rows.Scan(&a.AgentID, &a.Role, &a.Note, &a.LastSeen, &a.EmptyStrikes); err != nil { return nil, err }
		if seen[a.AgentID] { continue }
		seen[a.AgentID] = true
		a.Tier = "registered"
		if ts, parseErr := time.Parse(time.RFC3339Nano, a.LastSeen); parseErr == nil {
			age := now.Sub(ts)
			a.Alive = age <= s.presenceTTL
			switch {
			case age <= s.presenceTTL && !busy[a.AgentID]: a.Tier = "available"
			case age <= 30*time.Minute: a.Tier = "recently_active"
			}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil { return nil, err }
	return out, nil
}

// --- Tool I/O Schemas ---

type PostTaskInput struct {
	SessionID   string `json:"session_id,omitempty" jsonschema:"可选：关联的业务/对话会话 ID"`
	OwnerID     string `json:"owner_id,omitempty" jsonschema:"可信的人类 Owner 标识，由 Front Door 注入"`
	ClientID    string `json:"client_id,omitempty" jsonschema:"可信调用 Client 标识，由 Front Door 注入"`
	Title       string `json:"title" jsonschema:"任务标题"`
	TargetRole  string `json:"target_role" jsonschema:"负责该任务的角色，例如 researcher、coder、reviewer"`
	Payload     string `json:"payload" jsonschema:"任务详细指令或上下文"`
	ArtifactKey string `json:"artifact_key,omitempty" jsonschema:"可选：任务完成后写入共享产物的键名"`
	CreatedBy   string `json:"created_by,omitempty" jsonschema:"派发者标识，默认 orchestrator"`
}

type PostTaskOutput struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	TargetRole string `json:"target_role"`
}

type ClaimTaskInput struct {
	Role    string `json:"role" jsonschema:"当前 Agent 承担的角色"`
	AgentID string `json:"agent_id" jsonschema:"当前 Agent 唯一实例 ID"`
}

type ClaimTaskOutput struct {
	Found   bool   `json:"found"`
	Task    *Task  `json:"task,omitempty"`
	Message string `json:"message,omitempty"`
}

type HeartbeatTaskInput struct {
	TaskID          string `json:"task_id" jsonschema:"正在执行的任务 ID"`
	AgentID         string `json:"agent_id" jsonschema:"当前认领该任务的 Agent ID"`
	ClaimGeneration int64  `json:"claim_generation,omitempty" jsonschema:"可选：本次认领返回的代次令牌；旧 Worker 仅在首次认领时可省略"`
}

type HeartbeatTaskOutput struct {
	TaskID       string `json:"task_id"`
	LeaseExpires string `json:"lease_expires"`
}

type CompleteTaskInput struct {
	TaskID          string `json:"task_id" jsonschema:"要更新的任务 ID"`
	AgentID         string `json:"agent_id" jsonschema:"执行该任务的 Agent ID"`
	ClaimGeneration int64  `json:"claim_generation,omitempty" jsonschema:"可选：本次认领返回的代次令牌；旧 Worker 仅在首次认领时可省略"`
	Summary     string `json:"summary" jsonschema:"简短执行摘要（建议控制在几百字内，避免撑爆下游上下文）"`
	FullContent string `json:"full_content,omitempty" jsonschema:"可选：完整输出/报告/代码正文，存入共享产物供按需读取"`
	ArtifactKey string `json:"artifact_key,omitempty" jsonschema:"可选：存入共享产物的键名（若未填则沿用任务预设键名）"`
	Failed      bool   `json:"failed,omitempty" jsonschema:"若任务失败设为 true，否则视为 completed"`
}

type CompleteTaskOutput struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	ArtifactKey string `json:"artifact_key,omitempty"`
}

type CancelTaskInput struct {
	TaskID  string `json:"task_id" jsonschema:"要取消的任务 ID"`
	OwnerID string `json:"owner_id,omitempty" jsonschema:"由 Front Door 注入的可信 Owner ID"`
}

type CancelTaskOutput struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type GetArtifactInput struct {
	ArtifactKey string `json:"artifact_key" jsonschema:"要读取的共享产物键名"`
	OwnerID     string `json:"owner_id,omitempty" jsonschema:"授权 Owner 标识"`
	SessionID   string `json:"session_id,omitempty" jsonschema:"授权 Session 标识"`
}

type GetArtifactOutput struct {
	Found       bool   `json:"found"`
	ArtifactKey string `json:"artifact_key"`
	Content     string `json:"content,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type PingPresenceInput struct {
	AgentID  string `json:"agent_id" jsonschema:"当前 Agent 唯一实例 ID"`
	OwnerID  string `json:"owner_id,omitempty" jsonschema:"由 Front Door 注入的可信 Owner ID"`
	ClientID string `json:"client_id,omitempty" jsonschema:"由 Front Door 注入的可信 Client ID"`
	Role     string `json:"role,omitempty" jsonschema:"可选：当前 Agent 承担的角色；为空则保留已登记的角色"`
	Note     string `json:"note,omitempty" jsonschema:"可选：状态备注，如 idle、busy、offline；为空则保留已有备注"`
}

type PingPresenceOutput struct {
	AgentID  string `json:"agent_id"`
	LastSeen string `json:"last_seen"`
}

// SlimTask is a task as exposed in the bus_state snapshot: NO payload
// (full task text is fetched via claim/get flows, not the board), and
// the summary truncated to at most 200 characters.
type SlimTask struct {
	ID              string `json:"id"`
	OwnerID         string `json:"owner_id,omitempty"`
	ClientID        string `json:"client_id,omitempty"`
	ClaimGeneration int64  `json:"claim_generation"`
	SessionID    string `json:"session_id,omitempty"`
	Title        string `json:"title"`
	TargetRole   string `json:"target_role"`
	CreatedBy    string `json:"created_by"`
	ClaimedBy    string `json:"claimed_by,omitempty"`
	Status       string `json:"status"`
	Summary      string `json:"summary,omitempty"`
	ArtifactKey      string `json:"artifact_key,omitempty"`
	RoutingKind      string `json:"routing_kind"`
	RecipientAgentID string `json:"recipient_agent_id,omitempty"`
	ParentRequestID  string `json:"parent_request_id,omitempty"`
	DeliveryID       string `json:"delivery_id,omitempty"`
	LeaseExpires     string `json:"lease_expires,omitempty"`
	UpdatedAt    string `json:"updated_at"`
}

// BusStateSnapshot is the slim board snapshot shared by the bus://state
// resource and the bus_state tool.
type BusStateSnapshot struct {
	Tasks        []SlimTask      `json:"tasks"`
	ArtifactKeys []string        `json:"artifact_keys"`
	Agents       []AgentPresence `json:"agents"`
}

type BusStateInput struct {
	OwnerID  string `json:"owner_id,omitempty" jsonschema:"Front Door 注入的可信 Owner ID"`
	ClientID string `json:"client_id,omitempty" jsonschema:"内部服务的可信 Client ID"`
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// snapshotLocked builds the slim state snapshot. Callers must hold s.mu.
func (s *BusStore) snapshotLocked(ctx context.Context) (BusStateSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, owner_id, client_id, title, target_role, created_by, claimed_by, status, summary, artifact_key, routing_kind, recipient_agent_id, parent_request_id, delivery_id, lease_expires, claim_generation, updated_at
		FROM tasks
		ORDER BY seq ASC
	`)
	if err != nil {
		return BusStateSnapshot{}, err
	}
	tasks := make([]SlimTask, 0)
	for rows.Next() {
		var t SlimTask
		if err := rows.Scan(
			&t.ID, &t.SessionID, &t.OwnerID, &t.ClientID, &t.Title, &t.TargetRole,
			&t.CreatedBy, &t.ClaimedBy, &t.Status, &t.Summary,
			&t.ArtifactKey, &t.RoutingKind, &t.RecipientAgentID, &t.ParentRequestID, &t.DeliveryID,
			&t.LeaseExpires, &t.ClaimGeneration, &t.UpdatedAt,
		); err != nil {
			_ = rows.Close()
			return BusStateSnapshot{}, err
		}
		t.Summary = truncateRunes(t.Summary, 200)
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return BusStateSnapshot{}, err
	}
	_ = rows.Close()

	artRows, err := s.db.QueryContext(ctx, `SELECT artifact_key FROM artifacts ORDER BY artifact_key ASC`)
	if err != nil {
		return BusStateSnapshot{}, err
	}
	artifactKeys := make([]string, 0)
	for artRows.Next() {
		var k string
		if err := artRows.Scan(&k); err != nil {
			_ = artRows.Close()
			return BusStateSnapshot{}, err
		}
		artifactKeys = append(artifactKeys, k)
	}
	if err := artRows.Err(); err != nil {
		_ = artRows.Close()
		return BusStateSnapshot{}, err
	}
	_ = artRows.Close()

	agents, err := s.listPresenceLocked(ctx, s.currentTime())
	if err != nil {
		return BusStateSnapshot{}, err
	}
	if agents == nil {
		agents = []AgentPresence{}
	}

	return BusStateSnapshot{
		Tasks:        tasks,
		ArtifactKeys: artifactKeys,
		Agents:       agents,
	}, nil
}

func (s *BusStore) snapshotForIdentityLocked(ctx context.Context, ownerID, clientID string) (BusStateSnapshot, error) {
	ownerID = strings.TrimSpace(ownerID)
	clientID = strings.TrimSpace(clientID)
	if ownerID == "" && clientID == "" {
		return BusStateSnapshot{}, errors.New("owner_id or client_id is required")
	}
	if ownerID == "*" {
		return s.snapshotLocked(ctx)
	}

	// Apply tenant scope in SQLite. Loading the global board and filtering it
	// in Go makes every tenant request proportional to total database size.
	taskQuery := `
		SELECT id, session_id, owner_id, client_id, title, target_role, created_by, claimed_by,
		       status, summary, artifact_key, routing_kind, recipient_agent_id, parent_request_id,
		       delivery_id, lease_expires, claim_generation, updated_at
		FROM tasks
		WHERE owner_id = ?
		ORDER BY seq ASC
	`
	scopeID := ownerID
	if scopeID == "" {
		taskQuery = strings.Replace(taskQuery, "owner_id = ?", "client_id = ?", 1)
		scopeID = clientID
	}

	rows, err := s.db.QueryContext(ctx, taskQuery, scopeID)
	if err != nil {
		return BusStateSnapshot{}, err
	}
	tasks := make([]SlimTask, 0)
	for rows.Next() {
		var t SlimTask
		if err := rows.Scan(
			&t.ID, &t.SessionID, &t.OwnerID, &t.ClientID, &t.Title, &t.TargetRole,
			&t.CreatedBy, &t.ClaimedBy, &t.Status, &t.Summary, &t.ArtifactKey,
			&t.RoutingKind, &t.RecipientAgentID, &t.ParentRequestID, &t.DeliveryID,
			&t.LeaseExpires, &t.ClaimGeneration, &t.UpdatedAt,
		); err != nil {
			_ = rows.Close()
			return BusStateSnapshot{}, err
		}
		t.Summary = truncateRunes(t.Summary, 200)
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return BusStateSnapshot{}, err
	}
	_ = rows.Close()

	// Join artifacts to their owning task in one indexed query. This replaces
	// the previous per-artifact lookup (N+1) and preserves the old visibility
	// rule: only artifacts attached to a task in this tenant are exposed.
	artifactQuery := `
		SELECT a.artifact_key
		FROM artifacts AS a
		INNER JOIN tasks AS t ON t.id = a.task_id
		WHERE t.owner_id = ?
		ORDER BY a.artifact_key ASC
	`
	if ownerID == "" {
		artifactQuery = strings.Replace(artifactQuery, "t.owner_id = ?", "t.client_id = ?", 1)
	}
	artRows, err := s.db.QueryContext(ctx, artifactQuery, scopeID)
	if err != nil {
		return BusStateSnapshot{}, err
	}
	artifactKeys := make([]string, 0)
	for artRows.Next() {
		var key string
		if err := artRows.Scan(&key); err != nil {
			_ = artRows.Close()
			return BusStateSnapshot{}, err
		}
		artifactKeys = append(artifactKeys, key)
	}
	if err := artRows.Err(); err != nil {
		_ = artRows.Close()
		return BusStateSnapshot{}, err
	}
	_ = artRows.Close()

	agents, err := s.listOwnerPresenceLocked(ctx, s.currentTime(), ownerID, clientID)
	if err != nil {
		return BusStateSnapshot{}, err
	}
	if agents == nil {
		agents = []AgentPresence{}
	}
	return BusStateSnapshot{Tasks: tasks, ArtifactKeys: artifactKeys, Agents: agents}, nil
}

func buildServer(store *BusStore) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "multi-agent-bus",
		Version: "0.3.0",
	}, nil)

	// 1. Dispatch task (monotonic ID via AUTOINCREMENT + temporary placeholder)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "post_task",
		Description: "向共享总线派发一个交给特定角色 Agent 处理的任务",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PostTaskInput) (*mcp.CallToolResult, PostTaskOutput, error) {
		title := strings.TrimSpace(in.Title)
		role := strings.TrimSpace(in.TargetRole)
		if title == "" {
			return nil, PostTaskOutput{}, errors.New("title is required")
		}
		if role == "" {
			return nil, PostTaskOutput{}, errors.New("target_role is required")
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		creator := strings.TrimSpace(in.CreatedBy)
		if creator == "" {
			creator = "orchestrator"
		}
		now := store.currentTime()
		nowStr := formatUTC(now)
		tempID := fmt.Sprintf("tmp-%d", now.UnixNano())

		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, PostTaskOutput{}, err
		}
		defer func() { _ = tx.Rollback() }()

		res, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (id, session_id, owner_id, client_id, title, target_role, payload, created_by, status, artifact_key, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?)
		`, tempID, strings.TrimSpace(in.SessionID), strings.TrimSpace(in.OwnerID), strings.TrimSpace(in.ClientID), title, role, in.Payload, creator, strings.TrimSpace(in.ArtifactKey), nowStr)
		if err != nil {
			return nil, PostTaskOutput{}, err
		}

		seq, err := res.LastInsertId()
		if err != nil {
			return nil, PostTaskOutput{}, err
		}
		id := fmt.Sprintf("task-%04d", seq)

		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET id = ? WHERE seq = ?`, id, seq); err != nil {
			return nil, PostTaskOutput{}, err
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details) VALUES(?,?,?,?,?,?,?,?,?,?)`, id, "created", creator, strings.TrimSpace(in.OwnerID), strings.TrimSpace(in.ClientID), strings.TrimSpace(in.SessionID), 0, "task_created", nowStr, "task created"); err != nil {
			return nil, PostTaskOutput{}, err
		}
		if err := tx.Commit(); err != nil {
			return nil, PostTaskOutput{}, err
		}

		return nil, PostTaskOutput{
			ID:         id,
			Status:     "pending",
			TargetRole: role,
		}, nil
	})

	// 2. Atomically claim next pending task (also reclaims expired leases)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "claim_next_task",
		Description: "按角色原子认领最早一条 pending 任务（会自动回收超时未续约的卡死任务）",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ClaimTaskInput) (*mcp.CallToolResult, ClaimTaskOutput, error) {
		role := strings.TrimSpace(in.Role)
		agentID := strings.TrimSpace(in.AgentID)
		if role == "" || agentID == "" {
			return nil, ClaimTaskOutput{}, errors.New("role and agent_id are required")
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		now := store.currentTime()
		if err := store.reclaimExpiredLeasesLocked(ctx, now); err != nil {
			return nil, ClaimTaskOutput{}, err
		}

		var t Task
		err := store.db.QueryRowContext(ctx, `
			SELECT id, session_id, owner_id, client_id, title, target_role, payload, created_by, claimed_by, status, summary, artifact_key, routing_kind, recipient_agent_id, parent_request_id, delivery_id, lease_expires, claim_generation, attempt_count, last_error, updated_at
			FROM tasks
			WHERE status = 'pending' AND (
				(routing_kind = 'role_queue' AND target_role = ?) OR
				(routing_kind = 'participant' AND recipient_agent_id = ? AND target_role = ?)
			)
			ORDER BY seq ASC
			LIMIT 1
		`, role, agentID, role).Scan(
			&t.ID, &t.SessionID, &t.OwnerID, &t.ClientID, &t.Title, &t.TargetRole, &t.Payload,
			&t.CreatedBy, &t.ClaimedBy, &t.Status, &t.Summary,
			&t.ArtifactKey, &t.RoutingKind, &t.RecipientAgentID, &t.ParentRequestID, &t.DeliveryID,
			&t.LeaseExpires, &t.ClaimGeneration, &t.AttemptCount, &t.LastError, &t.UpdatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ClaimTaskOutput{
				Found:   false,
				Message: fmt.Sprintf("no pending task for role %q", role),
			}, nil
		}
		if err != nil {
			return nil, ClaimTaskOutput{}, err
		}

		leaseExp := formatUTC(now.Add(store.leaseTTL))
		nowStr := formatUTC(now)

		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, ClaimTaskOutput{}, err
		}
		defer func() { _ = tx.Rollback() }()
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET status = 'in_progress',
			    claimed_by = ?,
			    lease_expires = ?,
			    claim_generation = claim_generation + 1,
			    attempt_count = attempt_count + 1,
			    last_error = '',
			    updated_at = ?
			WHERE id = ? AND status = 'pending' AND (
				(routing_kind = 'role_queue' AND target_role = ?) OR
				(routing_kind = 'participant' AND recipient_agent_id = ? AND target_role = ?)
			)
		`, agentID, leaseExp, nowStr, t.ID, role, agentID, role)
		if err != nil {
			return nil, ClaimTaskOutput{}, err
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return nil, ClaimTaskOutput{}, err
		}
		if rows == 0 {
			return nil, ClaimTaskOutput{
				Found:   false,
				Message: "task was claimed concurrently, please retry",
			}, nil
		}
		t.ClaimGeneration++
		t.AttemptCount++
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details) VALUES(?,?,?,?,?,?,?,?,?,?)`, t.ID, "claimed", agentID, t.OwnerID, t.ClientID, t.SessionID, t.ClaimGeneration, "task_claimed", nowStr, "task claimed"); err != nil {
			return nil, ClaimTaskOutput{}, err
		}
		if err := tx.Commit(); err != nil {
			return nil, ClaimTaskOutput{}, err
		}
		t.Status = "in_progress"
		t.ClaimedBy = agentID
		t.LeaseExpires = leaseExp
		t.LastError = ""
		t.UpdatedAt = nowStr

		// Claiming is proof of life: refresh global and task-tenant presence.
		_ = store.touchPresenceLocked(ctx, agentID, role, "", now)
		_ = store.touchOwnerPresenceLocked(ctx, agentID, t.OwnerID, t.ClientID, role, "", now)

		return nil, ClaimTaskOutput{
			Found: true,
			Task:  &t,
		}, nil
	})

	// 3. Extend lease for long-running tasks
	mcp.AddTool(server, &mcp.Tool{
		Name:        "heartbeat_task",
		Description: "为长时间运行的 in_progress 任务续期租约，防止超时被其他 Agent 回收",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in HeartbeatTaskInput) (*mcp.CallToolResult, HeartbeatTaskOutput, error) {
		taskID := strings.TrimSpace(in.TaskID)
		agentID := strings.TrimSpace(in.AgentID)
		if taskID == "" || agentID == "" {
			return nil, HeartbeatTaskOutput{}, errors.New("task_id and agent_id are required")
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		generation := in.ClaimGeneration
		if generation <= 0 {
			var attempts int64
			err := store.db.QueryRowContext(ctx, `SELECT claim_generation, attempt_count FROM tasks WHERE id=? AND status='in_progress' AND claimed_by=?`, taskID, agentID).Scan(&generation, &attempts)
			if err != nil || attempts != 1 {
				return nil, HeartbeatTaskOutput{}, errors.New("claim_generation is required after the first claim attempt")
			}
		}
		now := store.currentTime()
		leaseExp := formatUTC(now.Add(store.leaseTTL))
		nowStr := formatUTC(now)

		res, err := store.db.ExecContext(ctx, `
			UPDATE tasks
			SET lease_expires = CASE WHEN lease_expires > ? THEN lease_expires ELSE ? END, updated_at = ?
			WHERE id = ? AND status = 'in_progress' AND claimed_by = ?
			  AND claim_generation = ? AND lease_expires > ?
		`, leaseExp, leaseExp, nowStr, taskID, agentID, generation, nowStr)
		if err != nil {
			return nil, HeartbeatTaskOutput{}, err
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return nil, HeartbeatTaskOutput{}, err
		}
		if rows == 0 {
			return nil, HeartbeatTaskOutput{}, fmt.Errorf("active task %q not owned by %q", taskID, agentID)
		}

		// A heartbeat renews global presence and the task's tenant roster.
		_ = store.touchPresenceLocked(ctx, agentID, "", "", now)
		var ownerID, clientID string
		if err := store.db.QueryRowContext(ctx, `SELECT lease_expires, owner_id, client_id FROM tasks WHERE id=?`, taskID).Scan(&leaseExp, &ownerID, &clientID); err != nil {
			return nil, HeartbeatTaskOutput{}, err
		}
		_ = store.touchOwnerPresenceLocked(ctx, agentID, ownerID, clientID, "", "", now)
		return nil, HeartbeatTaskOutput{
			TaskID:       taskID,
			LeaseExpires: leaseExp,
		}, nil
	})

	// 4. Complete task + store optional artifact
	mcp.AddTool(server, &mcp.Tool{
		Name:        "complete_task",
		Description: "提交任务短摘要；如有长正文/大产物，请传入 full_content 与 artifact_key 供下游按需读取。注意：空交会被服务端拒绝（摘要为空、或有 artifact_key 却无正文、或无产物且摘要不足 20 字），任务保持 in_progress 并给提交者记一次空交 strike；如实失败请用 failed=true",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in CompleteTaskInput) (*mcp.CallToolResult, CompleteTaskOutput, error) {
		taskID := strings.TrimSpace(in.TaskID)
		agentID := strings.TrimSpace(in.AgentID)
		if taskID == "" || agentID == "" {
			return nil, CompleteTaskOutput{}, errors.New("task_id and agent_id are required")
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		generationToken := in.ClaimGeneration
		if generationToken <= 0 {
			var attempts int64
			err := store.db.QueryRowContext(ctx, `SELECT claim_generation, attempt_count FROM tasks WHERE id=? AND claimed_by=?`, taskID, agentID).Scan(&generationToken, &attempts)
			if err != nil || attempts != 1 {
				return nil, CompleteTaskOutput{}, errors.New("claim_generation is required after the first claim attempt")
			}
		}
		now := store.currentTime()
		nowStr := formatUTC(now)
		idempotencyKey := fmt.Sprintf("%s:%d:complete", taskID, generationToken)
		var receiptActor, receiptStatus, receiptArtifact string
		receiptErr := store.db.QueryRowContext(ctx, `SELECT actor_id, status, artifact_key FROM completion_receipts WHERE idempotency_key = ?`, idempotencyKey).Scan(&receiptActor, &receiptStatus, &receiptArtifact)
		if receiptErr == nil {
			if receiptActor != agentID { return nil, CompleteTaskOutput{}, errors.New("completion receipt belongs to another agent") }
			return nil, CompleteTaskOutput{ID: taskID, Status: receiptStatus, ArtifactKey: receiptArtifact}, nil
		}
		if !errors.Is(receiptErr, sql.ErrNoRows) { return nil, CompleteTaskOutput{}, receiptErr }
		var existingArtifactKey, statusNow, claimedNow, leaseExpires, ownerID, clientID, sessionID string
		var generation int64
		err := store.db.QueryRowContext(ctx, `SELECT artifact_key, status, claimed_by, claim_generation, lease_expires, owner_id, client_id, session_id FROM tasks WHERE id = ?`, taskID).Scan(&existingArtifactKey, &statusNow, &claimedNow, &generation, &leaseExpires, &ownerID, &clientID, &sessionID)
		if errors.Is(err, sql.ErrNoRows) { return nil, CompleteTaskOutput{}, fmt.Errorf("task %q not found", taskID) }
		if err != nil { return nil, CompleteTaskOutput{}, err }
		if statusNow != "in_progress" || claimedNow != agentID || generation != generationToken {
			return nil, CompleteTaskOutput{}, fmt.Errorf("stale claim rejected for task %q (owner=%q generation=%d)", taskID, claimedNow, generation)
		}
		if leaseExpires == "" || leaseExpires <= nowStr {
			return nil, CompleteTaskOutput{}, fmt.Errorf("lease expired for task %q; claim cannot be completed", taskID)
		}
		if in.Failed && strings.TrimSpace(in.Summary) == "" {
			return nil, CompleteTaskOutput{}, errors.New("failed completion requires a non-empty failure reason in summary")
		}
		if !in.Failed {
			summaryTrim := strings.TrimSpace(in.Summary)
			effKey := strings.TrimSpace(in.ArtifactKey)
			if effKey == "" { effKey = strings.TrimSpace(existingArtifactKey) }
			rejectReason := ""
			switch {
			case summaryTrim == "": rejectReason = "summary is empty"
			case effKey != "" && strings.TrimSpace(in.FullContent) == "": rejectReason = fmt.Sprintf("artifact_key %q applies but full_content is empty", effKey)
			case effKey == "" && len([]rune(summaryTrim)) < 20: rejectReason = "no artifact and summary shorter than 20 characters"
			}
			if rejectReason != "" {
				_, _ = store.db.ExecContext(ctx, `INSERT INTO agents (agent_id, role, note, last_seen, empty_strikes) VALUES (?, '', '', ?, 1) ON CONFLICT(agent_id) DO UPDATE SET empty_strikes=agents.empty_strikes+1,last_seen=excluded.last_seen`, agentID, nowStr)
				return nil, CompleteTaskOutput{}, fmt.Errorf("completion rejected (empty completion: %s); task %s remains in_progress", rejectReason, taskID)
			}
		}
		status := "completed"
		if in.Failed { status = "failed" }
		artKey := strings.TrimSpace(in.ArtifactKey)
		if artKey == "" { artKey = existingArtifactKey }
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil { return nil, CompleteTaskOutput{}, err }
		defer func() { _ = tx.Rollback() }()
		lastError := ""
		if in.Failed { lastError = strings.TrimSpace(in.Summary) }
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?, claimed_by=?, summary=?, artifact_key=?, lease_expires='', last_error=?, updated_at=? WHERE id=? AND status='in_progress' AND claimed_by=? AND claim_generation=? AND lease_expires > ?`, status, agentID, in.Summary, artKey, lastError, nowStr, taskID, agentID, generationToken, nowStr)
		if err != nil { return nil, CompleteTaskOutput{}, err }
		n, err := res.RowsAffected()
		if err != nil { return nil, CompleteTaskOutput{}, err }
		if n != 1 { return nil, CompleteTaskOutput{}, fmt.Errorf("claim became stale before completion for task %q", taskID) }
		if artKey != "" && in.FullContent != "" {
			artifactResult, err := tx.ExecContext(ctx, `INSERT INTO artifacts (artifact_key, task_id, owner_id, session_id, content, updated_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(artifact_key) DO UPDATE SET task_id=excluded.task_id,owner_id=excluded.owner_id,session_id=excluded.session_id,content=excluded.content,updated_at=excluded.updated_at WHERE artifacts.task_id=excluded.task_id`, artKey, taskID, ownerID, sessionID, in.FullContent, nowStr)
			if err != nil { return nil, CompleteTaskOutput{}, err }
			if affected, err := artifactResult.RowsAffected(); err != nil { return nil, CompleteTaskOutput{}, err } else if affected != 1 { return nil, CompleteTaskOutput{}, fmt.Errorf("artifact key %q is already owned by another task", artKey) }
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details) VALUES(?,?,?,?,?,?,?,?,?,?)`, taskID, status, agentID, ownerID, clientID, sessionID, generationToken, map[bool]string{true: "worker_reported_failure", false: "task_completed"}[in.Failed], nowStr, "task terminal transition"); err != nil { return nil, CompleteTaskOutput{}, err }
		if _, err := tx.ExecContext(ctx, `INSERT INTO completion_receipts(idempotency_key,task_id,claim_generation,actor_id,status,artifact_key,created_at) VALUES(?,?,?,?,?,?,?)`, idempotencyKey, taskID, generationToken, agentID, status, artKey, nowStr); err != nil { return nil, CompleteTaskOutput{}, err }
		if err := tx.Commit(); err != nil { return nil, CompleteTaskOutput{}, err }
		// Completing a task is also proof of life for its tenant roster.
		now = store.currentTime()
		_ = store.touchPresenceLocked(ctx, agentID, "", "", now)
		_ = store.touchOwnerPresenceLocked(ctx, agentID, ownerID, clientID, "", "", now)

		return nil, CompleteTaskOutput{
			ID:          taskID,
			Status:      status,
			ArtifactKey: artKey,
		}, nil
	})

	// 5. Cancel a task owned by the authenticated commander.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "cancel_task",
		Description: "取消由当前 Owner 派发的 pending 或 in_progress 任务；取消会使当前 claim generation 失效，终态任务不可取消",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in CancelTaskInput) (*mcp.CallToolResult, CancelTaskOutput, error) {
		taskID := strings.TrimSpace(in.TaskID)
		ownerID := strings.TrimSpace(in.OwnerID)
		if taskID == "" || ownerID == "" {
			return nil, CancelTaskOutput{}, errors.New("task_id and authenticated owner_id are required")
		}
		store.mu.Lock()
		defer store.mu.Unlock()

		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil { return nil, CancelTaskOutput{}, err }
		defer func() { _ = tx.Rollback() }()
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=? AND owner_id=?`, taskID, ownerID).Scan(&status); err != nil {
			if errors.Is(err, sql.ErrNoRows) { return nil, CancelTaskOutput{}, errors.New("task not found or not owned by authenticated owner") }
			return nil, CancelTaskOutput{}, err
		}
		if status == "cancelled" { return nil, CancelTaskOutput{ID: taskID, Status: status}, nil }
		if status != "pending" && status != "in_progress" {
			return nil, CancelTaskOutput{}, fmt.Errorf("task %q is terminal (%s) and cannot be cancelled", taskID, status)
		}
		nowStr := formatUTC(store.currentTime())
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET status='cancelled', claimed_by='', lease_expires='',
			    claim_generation=claim_generation+1, updated_at=?
			WHERE id=? AND owner_id=? AND status IN ('pending','in_progress')
		`, nowStr, taskID, ownerID)
		if err != nil { return nil, CancelTaskOutput{}, err }
		rows, err := res.RowsAffected()
		if err != nil { return nil, CancelTaskOutput{}, err }
		if rows != 1 { return nil, CancelTaskOutput{}, errors.New("task state changed while cancellation was being applied") }
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details)
			SELECT id,'cancelled',?,owner_id,client_id,session_id,claim_generation,'owner_cancelled',?,'task cancelled by authenticated owner'
			FROM tasks WHERE id=?`, ownerID, nowStr, taskID); err != nil { return nil, CancelTaskOutput{}, err }
		if err := tx.Commit(); err != nil { return nil, CancelTaskOutput{}, err }
		return nil, CancelTaskOutput{ID: taskID, Status: "cancelled"}, nil
	})

	// 6. Fetch full artifact on demand
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_artifact",
		Description: "按 artifact_key 读取上游 Agent 写入的完整共享产物内容",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in GetArtifactInput) (*mcp.CallToolResult, GetArtifactOutput, error) {
		key := strings.TrimSpace(in.ArtifactKey)
		ownerID := strings.TrimSpace(in.OwnerID)
		sessionID := strings.TrimSpace(in.SessionID)
		if key == "" {
			return nil, GetArtifactOutput{}, errors.New("artifact_key is required")
		}
		if ownerID == "" && sessionID == "" {
			return nil, GetArtifactOutput{}, errors.New("owner_id or session_id is required to authorize artifact access")
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		var content, updatedAt string
		err := store.db.QueryRowContext(ctx, `
			SELECT content, updated_at FROM artifacts
			WHERE artifact_key = ?
			  AND ((? = '*') OR (? != '' AND owner_id = ?) OR (? != '' AND session_id = ?))
		`, key, ownerID, ownerID, ownerID, sessionID, sessionID).Scan(&content, &updatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, GetArtifactOutput{
				Found:       false,
				ArtifactKey: key,
			}, nil
		}
		if err != nil {
			return nil, GetArtifactOutput{}, err
		}

		return nil, GetArtifactOutput{
			Found:       true,
			ArtifactKey: key,
			Content:     content,
			UpdatedAt:   updatedAt,
		}, nil
	})

	// 6. Presence ping (register / refresh last_seen for an agent)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "ping_presence",
		Description: "登记或刷新当前 Agent 的在线状态（claim / heartbeat / complete 也会自动刷新；空闲时定期 ping 即可保持 alive）",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PingPresenceInput) (*mcp.CallToolResult, PingPresenceOutput, error) {
		agentID := strings.TrimSpace(in.AgentID)
		if agentID == "" {
			return nil, PingPresenceOutput{}, errors.New("agent_id is required")
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		now := store.currentTime()
		if err := store.touchPresenceLocked(ctx, agentID, strings.TrimSpace(in.Role), strings.TrimSpace(in.Note), now); err != nil {
			return nil, PingPresenceOutput{}, err
		}
		if err := store.touchOwnerPresenceLocked(ctx, agentID, in.OwnerID, in.ClientID, strings.TrimSpace(in.Role), strings.TrimSpace(in.Note), now); err != nil {
			return nil, PingPresenceOutput{}, err
		}

		return nil, PingPresenceOutput{
			AgentID:  agentID,
			LastSeen: formatUTC(now),
		}, nil
	})

	// 7. Slim snapshot as a tool (same snapshot as the resource below;
	// direct-bus clients get bus_state without needing the gate facade)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "bus_state",
		Description: "读取共享总线的任务概况快照（精简版：任务不含 payload、摘要截断，含产物键与在线状态）",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in BusStateInput) (*mcp.CallToolResult, BusStateSnapshot, error) {
		store.mu.Lock()
		defer store.mu.Unlock()
		snap, err := store.snapshotForIdentityLocked(ctx, in.OwnerID, in.ClientID)
		if err != nil {
			return nil, BusStateSnapshot{}, err
		}
		return nil, snap, nil
	})

	// 8. Snapshot resource (slim tasks + artifact keys + presence)
	server.AddResource(&mcp.Resource{
		URI:         "bus://state",
		Name:        "agent-bus-state",
		Description: "当前任务队列与可用共享产物键列表（完整产物请调 get_artifact）",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		store.mu.Lock()
		defer store.mu.Unlock()

		snap, err := store.snapshotLocked(ctx)
		if err != nil {
			return nil, err
		}

		raw, err := json.Marshal(snap)
		if err != nil {
			return nil, err
		}

		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      req.Params.URI,
					MIMEType: "application/json",
					Text:     string(raw),
				},
			},
		}, nil
	})

	// Team M2: owner-scoped command and status surface. The Gate injects
	// the signed Owner/Client identity and binds the session to that Client.
	mcp.AddTool(server, &mcp.Tool{
		Name: "team_command",
		Description: "向当前 Owner 的已登记参与者定向派发、按角色广播或全体广播；每位参与者获得独立 delivery 和子任务",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in TeamCommandInput) (*mcp.CallToolResult, TeamCommandOutput, error) {
		in.OwnerID = strings.TrimSpace(in.OwnerID)
		in.ClientID = strings.TrimSpace(in.ClientID)
		in.SessionID = strings.TrimSpace(in.SessionID)
		if in.OwnerID == "" || in.ClientID == "" || in.SessionID == "" {
			return nil, TeamCommandOutput{}, errors.New("owner_id, client_id, and session_id are required")
		}
		if err := validateTeamActor(ctx, in.OwnerID, in.ClientID, in.SessionID); err != nil {
			return nil, TeamCommandOutput{}, err
		}
		in.IdempotencyKey = strings.TrimSpace(in.IdempotencyKey)
		in.SuccessPolicy = strings.ToLower(strings.TrimSpace(in.SuccessPolicy))
		if in.IdempotencyKey == "" || len(in.IdempotencyKey) > 128 { return nil, TeamCommandOutput{}, errors.New("idempotency_key is required and must be at most 128 characters") }
		if in.WakeTimeoutSeconds <= 0 || in.ClaimTimeoutSeconds <= 0 || in.RunTimeoutSeconds <= 0 ||
			in.WakeTimeoutSeconds > 604800 || in.ClaimTimeoutSeconds > 604800 || in.RunTimeoutSeconds > 604800 {
			return nil, TeamCommandOutput{}, errors.New("wake_timeout_seconds, claim_timeout_seconds, and run_timeout_seconds must be positive and no more than 604800")
		}
		if in.SuccessPolicy != "all" && in.SuccessPolicy != "quorum" && in.SuccessPolicy != "best_effort" {
			return nil, TeamCommandOutput{}, errors.New("success_policy must be all, quorum, or best_effort")
		}
		if in.RequireSynthesis { return nil, TeamCommandOutput{}, errors.New("required synthesis is deferred to Team M4") }
		if in.DeadlineAt != "" {
			deadline, parseErr := time.Parse(time.RFC3339Nano,in.DeadlineAt)
			if parseErr != nil || !deadline.After(store.currentTime()) { return nil, TeamCommandOutput{}, errors.New("deadline_at must be a future RFC3339 timestamp") }
		}
		requestHash, err := teamCommandFingerprint(in)
		if err != nil { return nil, TeamCommandOutput{}, err }
		if existing, found, lookupErr := store.lookupTeamRequestByIdempotency(ctx,in.OwnerID,in.ClientID,in.SessionID,in.IdempotencyKey,requestHash); lookupErr != nil {
			return nil,TeamCommandOutput{},lookupErr
		} else if found { return nil,existing,nil }
		roster, err := store.ownerRoster(ctx, in.OwnerID)
		if err != nil { return nil, TeamCommandOutput{}, err }
		recipients, err := selectTeamRecipients(in.DispatchMode, in.RecipientAgentIDs, in.TargetRoles, in.IncludeOffline, roster)
		if err != nil { return nil, TeamCommandOutput{}, err }
		policy, _ := json.Marshal(TeamResponsePolicy{WakeTimeoutSeconds:in.WakeTimeoutSeconds,ClaimTimeoutSeconds:in.ClaimTimeoutSeconds,RunTimeoutSeconds:in.RunTimeoutSeconds,DeadlineAt:in.DeadlineAt,SuccessPolicy:in.SuccessPolicy,Quorum:in.Quorum,RequireSynthesis:in.RequireSynthesis})
		parent, deliveries, err := store.createTeamRequest(ctx, CreateTeamRequestInput{
			OwnerID: in.OwnerID, ClientID: in.ClientID, SessionID: in.SessionID,
			Instruction: in.Instruction, DispatchMode: in.DispatchMode, Recipients: recipients,
			CoordinatorID: in.CoordinatorID, ResponsePolicy: string(policy), CreatedBy: in.ClientID,
			IdempotencyKey:in.IdempotencyKey,RequestHash:requestHash,WakeTimeoutSeconds:in.WakeTimeoutSeconds,
			ClaimTimeoutSeconds:in.ClaimTimeoutSeconds,RunTimeoutSeconds:in.RunTimeoutSeconds,DeadlineAt:in.DeadlineAt,
			SuccessPolicy:in.SuccessPolicy,Quorum:in.Quorum,RequireSynthesis:in.RequireSynthesis,
		})
		if err != nil { return nil, TeamCommandOutput{}, err }
		return nil, TeamCommandOutput{Request: parent, Deliveries: deliveries, NextStep:"Call team_status with this request_id to inspect participant progress."}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "team_status",
		Description: "查看当前 Owner 可见的参与者 roster；提供 request_id 时返回该团队请求及每位参与者的 delivery/子任务状态",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in TeamStatusInput) (*mcp.CallToolResult, TeamStatusOutput, error) {
		in.OwnerID = strings.TrimSpace(in.OwnerID)
		in.ClientID = strings.TrimSpace(in.ClientID)
		in.SessionID = strings.TrimSpace(in.SessionID)
		if in.OwnerID == "" || in.ClientID == "" || in.SessionID == "" {
			return nil, TeamStatusOutput{}, errors.New("owner_id, client_id, and session_id are required")
		}
		if err := validateTeamActor(ctx, in.OwnerID, in.ClientID, in.SessionID); err != nil {
			return nil, TeamStatusOutput{}, err
		}
		out, err := store.teamStatus(ctx, in.OwnerID, in.ClientID, in.SessionID, in.RequestID)
		return nil, out, err
	})

	return server
}

func bearerAuthMiddleware(token string, next http.Handler) http.Handler {
	token = strings.TrimSpace(token)
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		got := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type busActorClaims struct {
	ClientID string `json:"client_id"`
	AgentID string `json:"agent_id"`
	OwnerID string `json:"owner_id"`
	Role string `json:"role"`
	Method string `json:"method"`
	RequestURI string `json:"request_uri"`
	Timestamp string `json:"timestamp"`
	Nonce string `json:"nonce"`
	BodySHA256 string `json:"body_sha256"`
}

type busActorContextKey struct{}

func actorSigningKey(busToken string) []byte {
	sum:=sha256.Sum256([]byte("bee-work:gate-bus-actor:v1:"+busToken))
	return sum[:]
}

func actorFromContext(ctx context.Context)(busActorClaims,bool){
	actor,ok:=ctx.Value(busActorContextKey{}).(busActorClaims)
	return actor,ok
}

// signedActorAuthMiddleware accepts only requests signed by the trusted Gate
// process. The signature covers the complete JSON-RPC body and routing data.
func signedActorAuthMiddleware(busToken string,next http.Handler) http.Handler {
	key:=actorSigningKey(busToken)
	var mu sync.Mutex
	seen:=map[string]int64{}
	return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		body,err:=io.ReadAll(io.LimitReader(r.Body,8<<20))
		if err!=nil||len(body)>=8<<20 { http.Error(w,"invalid actor request body",http.StatusBadRequest);return }
		if r.Body!=nil { _=r.Body.Close() }
		r.Body=io.NopCloser(bytes.NewReader(body))
		r.ContentLength=int64(len(body))
		bodyHash:=sha256.Sum256(body)
		claims:=busActorClaims{
			ClientID:r.Header.Get("X-Bee-Actor-Client-ID"),
			AgentID:r.Header.Get("X-Bee-Actor-Agent-ID"),
			OwnerID:r.Header.Get("X-Bee-Actor-Owner-ID"),
			Role:r.Header.Get("X-Bee-Actor-Role"),
			Method:r.Method,RequestURI:r.URL.RequestURI(),
			Timestamp:r.Header.Get("X-Bee-Actor-Timestamp"),
			Nonce:r.Header.Get("X-Bee-Actor-Nonce"),
			BodySHA256:r.Header.Get("X-Bee-Actor-Body-SHA256"),
		}
		if strings.TrimSpace(claims.ClientID)==""||strings.TrimSpace(claims.Role)==""||len(claims.Nonce)<16 {
			http.Error(w,"missing trusted actor context",http.StatusUnauthorized);return
		}
		stamp,err:=strconv.ParseInt(claims.Timestamp,10,64)
		now:=time.Now().Unix()
		if err!=nil||stamp<now-60||stamp>now+60 {
			http.Error(w,"expired actor context",http.StatusUnauthorized);return
		}
		if claims.BodySHA256!=hex.EncodeToString(bodyHash[:]) {
			http.Error(w,"actor body hash mismatch",http.StatusUnauthorized);return
		}
		payload,_:=json.Marshal(claims)
		mac:=hmac.New(sha256.New,key)
		_,_=mac.Write(payload)
		supplied,err:=hex.DecodeString(r.Header.Get("X-Bee-Actor-Signature"))
		if err!=nil||!hmac.Equal(supplied,mac.Sum(nil)) {
			http.Error(w,"invalid actor signature",http.StatusUnauthorized);return
		}
		mu.Lock()
		for nonce,seenAt:=range seen { if seenAt<now-120 { delete(seen,nonce) } }
		if _,exists:=seen[claims.Nonce];exists {
			mu.Unlock()
			http.Error(w,"replayed actor request",http.StatusUnauthorized);return
		}
		seen[claims.Nonce]=now
		mu.Unlock()
		ctx:=context.WithValue(r.Context(),busActorContextKey{},claims)
		next.ServeHTTP(w,r.WithContext(ctx))
	})
}

func main() {
	httpAddr := flag.String("http", "", "若指定监听地址（如 :8080），则以 Streamable HTTP 启动；留空则使用 stdio")
	dbPath := flag.String("db", "./agent_bus.db", "SQLite 数据库文件路径")
	leaseSec := flag.Int("lease-sec", 900, "任务认领租约超时秒数（超时未续约或完成会自动回退为 pending）")
	authToken := flag.String("token", os.Getenv("MCP_BUS_TOKEN"), "可选：HTTP Bearer Token（也可通过 MCP_BUS_TOKEN 环境变量传入）")
	flag.Parse()

	if *leaseSec <= 0 {
		log.Fatalf("lease-sec must be positive, got %d", *leaseSec)
	}
	if *httpAddr != "" && strings.TrimSpace(*authToken) == "" {
		log.Fatal("MCP_BUS_TOKEN (or --token) is required when HTTP transport is enabled; refusing to start without authentication")
	}

	store, err := NewBusStore(*dbPath, time.Duration(*leaseSec)*time.Second)
	if err != nil {
		log.Fatalf("init store error: %v", err)
	}
	defer func() { _ = store.Close() }()

	if *httpAddr != "" {
		mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
			return buildServer(store)
		}, nil)

		mux := http.NewServeMux()
		mux.Handle("/mcp", bearerAuthMiddleware(*authToken, signedActorAuthMiddleware(*authToken, mcpHandler)))

		srv := &http.Server{
			Addr:              *httpAddr,
			Handler:           mux,
			ReadHeaderTimeout: 15 * time.Second,
		}

		log.Printf("MCP Multi-Agent Bus listening on http://localhost%s/mcp (db=%s)", *httpAddr, *dbPath)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server error: %v", err)
		}
		return
	}

	server := buildServer(store)
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatalf("stdio server error: %v", err)
	}
}
