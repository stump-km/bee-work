package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type TeamParticipant struct {
	AgentID string `json:"agent_id"`
	Role    string `json:"role"`
}

type TeamResponsePolicy struct {
	WakeTimeoutSeconds  int    `json:"wake_timeout_seconds"`
	ClaimTimeoutSeconds int    `json:"claim_timeout_seconds"`
	RunTimeoutSeconds   int    `json:"run_timeout_seconds"`
	DeadlineAt          string `json:"deadline_at,omitempty"`
	SuccessPolicy       string `json:"success_policy"`
	Quorum              int    `json:"quorum,omitempty"`
	RequireSynthesis    bool   `json:"require_synthesis,omitempty"`
}

type CreateTeamRequestInput struct {
	OwnerID             string
	ClientID            string
	SessionID           string
	Instruction         string
	DispatchMode        string
	Recipients          []TeamParticipant
	CoordinatorID       string
	ResponsePolicy      string
	IdempotencyKey      string
	RequestHash         string
	WakeTimeoutSeconds  int
	ClaimTimeoutSeconds int
	RunTimeoutSeconds   int
	DeadlineAt          string
	SuccessPolicy       string
	Quorum              int
	RequireSynthesis    bool
	CreatedBy           string
}

type TeamRequestRecord struct {
	ID                  string            `json:"id"`
	OwnerID             string            `json:"owner_id"`
	ClientID            string            `json:"client_id"`
	SessionID           string            `json:"session_id"`
	Instruction         string            `json:"instruction"`
	DispatchMode        string            `json:"dispatch_mode"`
	AudienceSnapshot    []TeamParticipant `json:"audience_snapshot"`
	CoordinatorID       string            `json:"coordinator_id,omitempty"`
	ResponsePolicy      string            `json:"response_policy"`
	IdempotencyKey      string            `json:"idempotency_key,omitempty"`
	WakeTimeoutSeconds  int               `json:"wake_timeout_seconds,omitempty"`
	ClaimTimeoutSeconds int               `json:"claim_timeout_seconds,omitempty"`
	RunTimeoutSeconds   int               `json:"run_timeout_seconds,omitempty"`
	DeadlineAt          string            `json:"deadline_at,omitempty"`
	SuccessPolicy       string            `json:"success_policy,omitempty"`
	Quorum              int               `json:"quorum,omitempty"`
	RequireSynthesis    bool              `json:"require_synthesis,omitempty"`
	Status              string            `json:"status"`
	CreatedBy           string            `json:"created_by"`
	CreatedAt           string            `json:"created_at"`
	UpdatedAt           string            `json:"updated_at"`
}

type TeamDeliveryRecord struct {
	ID              string `json:"id"`
	ParentRequestID string `json:"parent_request_id"`
	ParticipantID   string `json:"participant_id"`
	RoleSnapshot    string `json:"role_snapshot"`
	ChildTaskID     string `json:"child_task_id"`
	State           string `json:"state"`
	ResultRef       string `json:"result_ref,omitempty"`
	WakeRequestedAt string `json:"wake_requested_at,omitempty"`
	WakeDeadlineAt  string `json:"wake_deadline_at,omitempty"`
	WokenAt         string `json:"woken_at,omitempty"`
	ClaimDeadlineAt string `json:"claim_deadline_at,omitempty"`
	ClaimedAt       string `json:"claimed_at,omitempty"`
	RunDeadlineAt   string `json:"run_deadline_at,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	CompletedAt     string `json:"completed_at,omitempty"`
	FailureStage    string `json:"failure_stage,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

type TeamCommandInput struct {
	OwnerID             string   `json:"owner_id,omitempty"`
	ClientID            string   `json:"client_id,omitempty"`
	SessionID           string   `json:"session_id,omitempty"`
	Instruction         string   `json:"instruction"`
	DispatchMode        string   `json:"dispatch_mode"`
	RecipientAgentIDs   []string `json:"recipient_agent_ids,omitempty"`
	TargetRoles         []string `json:"target_roles,omitempty"`
	IncludeOffline      bool     `json:"include_offline,omitempty"`
	CoordinatorID       string   `json:"coordinator_id,omitempty"`
	IdempotencyKey      string   `json:"idempotency_key"`
	WakeTimeoutSeconds  int      `json:"wake_timeout_seconds"`
	ClaimTimeoutSeconds int      `json:"claim_timeout_seconds"`
	RunTimeoutSeconds   int      `json:"run_timeout_seconds"`
	DeadlineAt          string   `json:"deadline_at,omitempty"`
	SuccessPolicy       string   `json:"success_policy"`
	Quorum              int      `json:"quorum,omitempty"`
	RequireSynthesis    bool     `json:"require_synthesis,omitempty"`
}

type TeamCommandOutput struct {
	Request    TeamRequestRecord    `json:"request"`
	Deliveries []TeamDeliveryRecord `json:"deliveries"`
	NextStep   string               `json:"next_step"`
}

type TeamStatusInput struct {
	OwnerID   string `json:"owner_id,omitempty"`
	ClientID  string `json:"client_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type TeamDeliveryStatus struct {
	Delivery       TeamDeliveryRecord `json:"delivery"`
	TaskStatus     string             `json:"task_status"`
	Summary        string             `json:"summary,omitempty"`
	ArtifactKey    string             `json:"artifact_key,omitempty"`
	ResultAvailable bool              `json:"result_available"`
}

type TeamStatusOutput struct {
	Roster       []AgentPresence      `json:"roster"`
	Request      *TeamRequestRecord   `json:"request,omitempty"`
	Deliveries   []TeamDeliveryStatus `json:"deliveries"`
	SuccessCount int                  `json:"success_count"`
	FailedCount  int                  `json:"failed_count"`
	PendingCount int                  `json:"pending_count"`
	Quorum       int                  `json:"quorum"`
	QuorumMet    bool                 `json:"quorum_met"`
}

type PollTeamWakeInput struct {
	AgentID string `json:"agent_id,omitempty"`
}

type TeamWakeNotification struct {
	ParentRequestID string `json:"parent_request_id"`
	DeliveryID      string `json:"delivery_id"`
	TaskID          string `json:"task_id"`
	Title           string `json:"title"`
	Role            string `json:"role"`
}

type PollTeamWakeOutput struct {
	Notifications []TeamWakeNotification `json:"notifications"`
}

type TeamResultInput struct {
	OwnerID    string `json:"owner_id,omitempty"`
	ClientID   string `json:"client_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	RequestID  string `json:"request_id"`
	DeliveryID string `json:"delivery_id,omitempty"`
}

type TeamResultItem struct {
	DeliveryID      string `json:"delivery_id"`
	ParticipantID   string `json:"participant_id"`
	RoleSnapshot    string `json:"role_snapshot"`
	TaskID          string `json:"task_id"`
	TaskStatus      string `json:"task_status"`
	Summary         string `json:"summary,omitempty"`
	ArtifactKey     string `json:"artifact_key,omitempty"`
	FullContent     string `json:"full_content,omitempty"`
	ResultAvailable bool   `json:"result_available"`
	ResultError     string `json:"result_error,omitempty"`
	CompletedAt     string `json:"completed_at,omitempty"`
}

type TeamResultOutput struct {
	RequestID string           `json:"request_id"`
	Status    string           `json:"status"`
	Results   []TeamResultItem `json:"results"`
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


func (s *BusStore) ownerRoster(ctx context.Context, ownerID string) ([]AgentPresence, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" { return nil, errors.New("owner_id is required") }
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	ownerRows, err := s.listOwnerPresenceLocked(ctx, now, ownerID, "")
	if err != nil { return nil, err }
	globalRows, err := s.listPresenceLocked(ctx, now)
	if err != nil { return nil, err }
	global := make(map[string]AgentPresence, len(globalRows))
	for _, item := range globalRows { global[item.AgentID] = item }
	for i := range ownerRows {
		if item, ok := global[ownerRows[i].AgentID]; ok {
			// Availability is global: a Worker busy on another Owner's live
			// lease must not be advertised as available to this Owner.
			ownerRows[i].Tier = item.Tier
			ownerRows[i].Alive = item.Alive
			// Keep tenant-specific LastSeen and strike counters private. Only
			// the coarse global availability tier is needed for audience selection.
		} else {
			ownerRows[i].Tier = "registered"
			ownerRows[i].Alive = false
		}
	}
	if ownerRows == nil { ownerRows = []AgentPresence{} }
	return ownerRows, nil
}

func selectTeamRecipients(mode string, requestedIDs, requestedRoles []string, includeOffline bool, roster []AgentPresence) ([]TeamParticipant, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	byID := make(map[string]AgentPresence, len(roster))
	for _, item := range roster { byID[item.AgentID] = item }
	eligible := func(item AgentPresence) bool {
		if includeOffline { return true }
		return item.Tier == "available" || item.Tier == "recently_active"
	}
	selected := make([]TeamParticipant, 0)
	switch mode {
	case "direct":
		if len(requestedIDs) != 1 || len(requestedRoles) != 0 {
			return nil, errors.New("direct dispatch requires exactly one recipient_agent_id and no target_roles")
		}
		id := strings.TrimSpace(requestedIDs[0])
		item, ok := byID[id]
		if !ok { return nil, fmt.Errorf("unknown participant %q for this Owner", id) }
		selected = append(selected, TeamParticipant{AgentID:item.AgentID,Role:item.Role})
	case "role":
		if len(requestedIDs) != 0 || len(requestedRoles) == 0 {
			return nil, errors.New("role dispatch requires target_roles and no recipient_agent_ids")
		}
		roles := make(map[string]bool, len(requestedRoles))
		for _, role := range requestedRoles {
			role = strings.ToLower(strings.TrimSpace(role))
			if role == "" { return nil, errors.New("target_roles cannot contain empty values") }
			roles[role] = true
		}
		for _, item := range roster {
			if roles[strings.ToLower(strings.TrimSpace(item.Role))] && eligible(item) {
				selected = append(selected, TeamParticipant{AgentID:item.AgentID,Role:item.Role})
			}
		}
	case "broadcast":
		if len(requestedIDs) != 0 || len(requestedRoles) != 0 {
			return nil, errors.New("broadcast dispatch does not accept recipient_agent_ids or target_roles")
		}
		for _, item := range roster {
			if eligible(item) { selected = append(selected, TeamParticipant{AgentID:item.AgentID,Role:item.Role}) }
		}
	default:
		return nil, fmt.Errorf("unsupported dispatch_mode %q", mode)
	}
	if len(selected) == 0 { return nil, errors.New("no_eligible_participants") }
	return selected, nil
}

func validateTeamActor(ctx context.Context, ownerID, clientID, sessionID string) error {
	actor, ok := actorFromContext(ctx)
	if !ok {
		// Direct in-process MCP tests and trusted internal calls have no HTTP
		// actor envelope. Production Bus HTTP requests always pass the signed
		// actor middleware before reaching these handlers.
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(actor.Role), "commander") {
		return errors.New("team operations require a commander identity")
	}
	if strings.TrimSpace(actor.OwnerID) == "" || strings.TrimSpace(actor.OwnerID) != strings.TrimSpace(ownerID) {
		return errors.New("team Owner identity does not match the signed actor")
	}
	if strings.TrimSpace(actor.ClientID) != strings.TrimSpace(clientID) {
		return errors.New("team Client identity does not match the signed actor")
	}
	if strings.TrimSpace(sessionID) != "mcp-client:"+strings.TrimSpace(actor.ClientID) {
		return errors.New("team Session identity does not match the signed Client")
	}
	return nil
}

func (s *BusStore) teamStatus(ctx context.Context, ownerID, clientID, sessionID, requestID string) (TeamStatusOutput, error) {
	ownerID, clientID, sessionID = strings.TrimSpace(ownerID), strings.TrimSpace(clientID), strings.TrimSpace(sessionID)
	if ownerID == "" || clientID == "" || sessionID == "" { return TeamStatusOutput{}, errors.New("owner_id, client_id, and session_id are required") }
	roster, err := s.ownerRoster(ctx, ownerID)
	if err != nil { return TeamStatusOutput{}, err }
	out := TeamStatusOutput{Roster:roster,Deliveries:[]TeamDeliveryStatus{}}
	requestID = strings.TrimSpace(requestID)
	if requestID == "" { return out,nil }

	s.mu.Lock()
	defer s.mu.Unlock()
	var parent TeamRequestRecord
	var audienceJSON string
	err = s.db.QueryRowContext(ctx, `
		SELECT id, owner_id, client_id, session_id, instruction, dispatch_mode, audience_snapshot,
		       coordinator_id, response_policy, status, created_by, created_at, updated_at
		FROM team_requests WHERE id=? AND owner_id=? AND client_id=? AND session_id=?
	`, requestID, ownerID, clientID, sessionID).Scan(
		&parent.ID,&parent.OwnerID,&parent.ClientID,&parent.SessionID,&parent.Instruction,&parent.DispatchMode,&audienceJSON,
		&parent.CoordinatorID,&parent.ResponsePolicy,&parent.Status,&parent.CreatedBy,&parent.CreatedAt,&parent.UpdatedAt,
	)
	if errors.Is(err,sql.ErrNoRows) { return TeamStatusOutput{}, errors.New("team request not found") }
	if err != nil { return TeamStatusOutput{},err }
	if err := json.Unmarshal([]byte(audienceJSON),&parent.AudienceSnapshot); err != nil { return TeamStatusOutput{},fmt.Errorf("decode audience snapshot: %w",err) }
	rows,err:=s.db.QueryContext(ctx,`
		SELECT d.id,d.parent_request_id,d.participant_id,d.role_snapshot,d.child_task_id,d.state,d.result_ref,d.created_at,d.updated_at,
		       t.status,t.summary,t.artifact_key
		FROM team_deliveries d JOIN tasks t ON t.id=d.child_task_id
		WHERE d.parent_request_id=? ORDER BY d.seq ASC
	`,requestID)
	if err!=nil{return TeamStatusOutput{},err}
	defer rows.Close()
	for rows.Next(){
		var item TeamDeliveryStatus
		d:=&item.Delivery
		if err:=rows.Scan(&d.ID,&d.ParentRequestID,&d.ParticipantID,&d.RoleSnapshot,&d.ChildTaskID,&d.State,&d.ResultRef,&d.CreatedAt,&d.UpdatedAt,
			&item.TaskStatus,&item.Summary,&item.ArtifactKey);err!=nil{return TeamStatusOutput{},err}
		item.Summary=truncateRunes(item.Summary,200)
		out.Deliveries=append(out.Deliveries,item)
	}
	if err:=rows.Err();err!=nil{return TeamStatusOutput{},err}
	out.Request=&parent
	return out,nil
}
