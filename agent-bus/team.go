package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type TeamParticipant struct {
	AgentID string `json:"agent_id"`
	Role    string `json:"role"`
}

type CreateTeamRequestInput struct {
	OwnerID         string
	ClientID        string
	SessionID       string
	Instruction     string
	DispatchMode    string
	Recipients      []TeamParticipant
	CoordinatorID   string
	ResponsePolicy  string
	CreatedBy       string
}

type TeamRequestRecord struct {
	ID               string
	OwnerID          string
	ClientID         string
	SessionID        string
	Instruction      string
	DispatchMode     string
	AudienceSnapshot []TeamParticipant
	CoordinatorID    string
	ResponsePolicy   string
	Status           string
	CreatedBy        string
	CreatedAt        string
	UpdatedAt        string
}

type TeamDeliveryRecord struct {
	ID              string
	ParentRequestID string
	ParticipantID   string
	RoleSnapshot    string
	ChildTaskID     string
	State           string
	ResultRef       string
	CreatedAt       string
	UpdatedAt       string
}

// createTeamRequest is the M0/M1 transactional primitive. It deliberately
// has no public MCP tool yet: M2 will expose the owner-facing command after
// recipient-aware claim behavior and its invariants have been accepted.
func (s *BusStore) createTeamRequest(ctx context.Context, in CreateTeamRequestInput) (TeamRequestRecord, []TeamDeliveryRecord, error) {
	in.OwnerID = strings.TrimSpace(in.OwnerID)
	in.ClientID = strings.TrimSpace(in.ClientID)
	in.SessionID = strings.TrimSpace(in.SessionID)
	in.Instruction = strings.TrimSpace(in.Instruction)
	in.DispatchMode = strings.ToLower(strings.TrimSpace(in.DispatchMode))
	in.CoordinatorID = strings.TrimSpace(in.CoordinatorID)
	in.CreatedBy = strings.TrimSpace(in.CreatedBy)
	if in.OwnerID == "" {
		return TeamRequestRecord{}, nil, errors.New("owner_id is required")
	}
	if in.Instruction == "" {
		return TeamRequestRecord{}, nil, errors.New("instruction is required")
	}
	if in.DispatchMode != "direct" && in.DispatchMode != "role" && in.DispatchMode != "broadcast" {
		return TeamRequestRecord{}, nil, fmt.Errorf("unsupported dispatch_mode %q", in.DispatchMode)
	}
	if len(in.Recipients) == 0 {
		return TeamRequestRecord{}, nil, errors.New("no_eligible_participants")
	}
	if in.DispatchMode == "direct" && len(in.Recipients) != 1 {
		return TeamRequestRecord{}, nil, errors.New("direct dispatch requires exactly one recipient")
	}
	seen := make(map[string]bool, len(in.Recipients))
	for i := range in.Recipients {
		in.Recipients[i].AgentID = strings.TrimSpace(in.Recipients[i].AgentID)
		in.Recipients[i].Role = strings.TrimSpace(in.Recipients[i].Role)
		if in.Recipients[i].AgentID == "" || in.Recipients[i].Role == "" {
			return TeamRequestRecord{}, nil, errors.New("every recipient requires agent_id and role")
		}
		if seen[in.Recipients[i].AgentID] {
			return TeamRequestRecord{}, nil, fmt.Errorf("duplicate recipient %q", in.Recipients[i].AgentID)
		}
		seen[in.Recipients[i].AgentID] = true
	}
	if in.ResponsePolicy == "" {
		in.ResponsePolicy = "{}"
	}
	if !json.Valid([]byte(in.ResponsePolicy)) {
		return TeamRequestRecord{}, nil, errors.New("response_policy must be valid JSON")
	}
	if in.CreatedBy == "" {
		in.CreatedBy = "team-orchestrator"
	}

	audienceJSON, err := json.Marshal(in.Recipients)
	if err != nil {
		return TeamRequestRecord{}, nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	nowStr := formatUTC(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TeamRequestRecord{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	parentRes, err := tx.ExecContext(ctx, `
		INSERT INTO team_requests
		(id, owner_id, client_id, session_id, instruction, dispatch_mode, audience_snapshot, coordinator_id, response_policy, status, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', ?, ?, ?)
	`, fmt.Sprintf("tmp-team-%d", now.UnixNano()), in.OwnerID, in.ClientID, in.SessionID, in.Instruction, in.DispatchMode, string(audienceJSON), in.CoordinatorID, in.ResponsePolicy, in.CreatedBy, nowStr, nowStr)
	if err != nil {
		return TeamRequestRecord{}, nil, err
	}
	parentSeq, err := parentRes.LastInsertId()
	if err != nil {
		return TeamRequestRecord{}, nil, err
	}
	parentID := fmt.Sprintf("team-%06d", parentSeq)
	if _, err := tx.ExecContext(ctx, `UPDATE team_requests SET id=? WHERE seq=?`, parentID, parentSeq); err != nil {
		return TeamRequestRecord{}, nil, err
	}

	title := truncateRunes(strings.ReplaceAll(in.Instruction, "\n", " "), 80)
	if title == "" {
		title = "Team delivery"
	}
	deliveries := make([]TeamDeliveryRecord, 0, len(in.Recipients))
	for i, recipient := range in.Recipients {
		deliveryRes, err := tx.ExecContext(ctx, `
			INSERT INTO team_deliveries
			(id, parent_request_id, participant_id, role_snapshot, child_task_id, state, result_ref, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'queued', '', ?, ?)
		`, fmt.Sprintf("tmp-delivery-%d-%d", parentSeq, i), parentID, recipient.AgentID, recipient.Role, fmt.Sprintf("tmp-child-%d-%d", parentSeq, i), nowStr, nowStr)
		if err != nil {
			return TeamRequestRecord{}, nil, err
		}
		deliverySeq, err := deliveryRes.LastInsertId()
		if err != nil {
			return TeamRequestRecord{}, nil, err
		}
		deliveryID := fmt.Sprintf("delivery-%06d", deliverySeq)
		if _, err := tx.ExecContext(ctx, `UPDATE team_deliveries SET id=? WHERE seq=?`, deliveryID, deliverySeq); err != nil {
			return TeamRequestRecord{}, nil, err
		}

		taskRes, err := tx.ExecContext(ctx, `
			INSERT INTO tasks
			(id, session_id, owner_id, client_id, title, target_role, payload, created_by, status, artifact_key,
			 routing_kind, recipient_agent_id, parent_request_id, delivery_id, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', '', 'participant', ?, ?, ?, ?)
		`, fmt.Sprintf("tmp-team-task-%d-%d", parentSeq, i), in.SessionID, in.OwnerID, in.ClientID, title, recipient.Role, in.Instruction, in.CreatedBy, recipient.AgentID, parentID, deliveryID, nowStr)
		if err != nil {
			return TeamRequestRecord{}, nil, err
		}
		taskSeq, err := taskRes.LastInsertId()
		if err != nil {
			return TeamRequestRecord{}, nil, err
		}
		taskID := fmt.Sprintf("task-%04d", taskSeq)
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET id=? WHERE seq=?`, taskID, taskSeq); err != nil {
			return TeamRequestRecord{}, nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE team_deliveries SET child_task_id=? WHERE seq=?`, taskID, deliverySeq); err != nil {
			return TeamRequestRecord{}, nil, err
		}
		details := fmt.Sprintf("team_request_id=%s;delivery_id=%s", parentID, deliveryID)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details)
			VALUES(?, 'created', ?, ?, ?, ?, 0, 'team_delivery_created', ?, ?)
		`, taskID, in.CreatedBy, in.OwnerID, in.ClientID, in.SessionID, nowStr, details); err != nil {
			return TeamRequestRecord{}, nil, err
		}
		deliveries = append(deliveries, TeamDeliveryRecord{
			ID: deliveryID, ParentRequestID: parentID, ParticipantID: recipient.AgentID,
			RoleSnapshot: recipient.Role, ChildTaskID: taskID, State: "queued",
			CreatedAt: nowStr, UpdatedAt: nowStr,
		})
	}
	if err := tx.Commit(); err != nil {
		return TeamRequestRecord{}, nil, err
	}
	return TeamRequestRecord{
		ID: parentID, OwnerID: in.OwnerID, ClientID: in.ClientID, SessionID: in.SessionID,
		Instruction: in.Instruction, DispatchMode: in.DispatchMode, AudienceSnapshot: in.Recipients,
		CoordinatorID: in.CoordinatorID, ResponsePolicy: in.ResponsePolicy, Status: "running",
		CreatedBy: in.CreatedBy, CreatedAt: nowStr, UpdatedAt: nowStr,
	}, deliveries, nil
}

func (s *BusStore) teamRequestOwner(ctx context.Context, requestID string) (string, error) {
	var ownerID string
	err := s.db.QueryRowContext(ctx, `SELECT owner_id FROM team_requests WHERE id=?`, requestID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("team request not found")
	}
	return ownerID, err
}
