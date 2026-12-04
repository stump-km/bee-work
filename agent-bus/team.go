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
	OwnerID  string `json:"owner_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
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
	in.IdempotencyKey = strings.TrimSpace(in.IdempotencyKey)
	in.RequestHash = strings.TrimSpace(in.RequestHash)
	in.SuccessPolicy = strings.ToLower(strings.TrimSpace(in.SuccessPolicy))
	in.DeadlineAt = strings.TrimSpace(in.DeadlineAt)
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
	if in.IdempotencyKey != "" {
		if in.RequestHash == "" { return TeamRequestRecord{}, nil, errors.New("request_hash is required with idempotency_key") }
		if in.WakeTimeoutSeconds <= 0 || in.ClaimTimeoutSeconds <= 0 || in.RunTimeoutSeconds <= 0 {
			return TeamRequestRecord{}, nil, errors.New("wake, claim, and run timeouts must be explicitly positive")
		}
		if in.WakeTimeoutSeconds > 604800 || in.ClaimTimeoutSeconds > 604800 || in.RunTimeoutSeconds > 604800 {
			return TeamRequestRecord{}, nil, errors.New("team phase timeout exceeds the seven-day limit")
		}
		switch in.SuccessPolicy {
		case "all": in.Quorum = len(in.Recipients)
		case "best_effort": in.Quorum = 1
		case "quorum":
			if in.Quorum < 1 || in.Quorum > len(in.Recipients) { return TeamRequestRecord{}, nil, errors.New("quorum must be between 1 and the audience size") }
		default: return TeamRequestRecord{}, nil, errors.New("success_policy must be all, quorum, or best_effort")
		}
		if in.RequireSynthesis { return TeamRequestRecord{}, nil, errors.New("required synthesis is deferred to Team M4") }
		if in.DeadlineAt != "" {
			deadline, err := time.Parse(time.RFC3339Nano, in.DeadlineAt)
			if err != nil { return TeamRequestRecord{}, nil, errors.New("deadline_at must be RFC3339") }
			in.DeadlineAt = formatUTC(deadline)
		}
		if in.ResponsePolicy == "" {
			policy, _ := json.Marshal(TeamResponsePolicy{WakeTimeoutSeconds:in.WakeTimeoutSeconds,ClaimTimeoutSeconds:in.ClaimTimeoutSeconds,RunTimeoutSeconds:in.RunTimeoutSeconds,DeadlineAt:in.DeadlineAt,SuccessPolicy:in.SuccessPolicy,Quorum:in.Quorum,RequireSynthesis:in.RequireSynthesis})
			in.ResponsePolicy = string(policy)
		}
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
	if in.DeadlineAt != "" {
		deadline, _ := time.Parse(time.RFC3339Nano,in.DeadlineAt)
		if !deadline.After(now) { return TeamRequestRecord{},nil,errors.New("deadline_at must be in the future") }
	}
	nowStr := formatUTC(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TeamRequestRecord{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if in.IdempotencyKey != "" {
		var existingID, existingHash string
		err := tx.QueryRowContext(ctx, `SELECT id, request_hash FROM team_requests WHERE owner_id=? AND client_id=? AND session_id=? AND idempotency_key=?`,
			in.OwnerID,in.ClientID,in.SessionID,in.IdempotencyKey).Scan(&existingID,&existingHash)
		if err == nil {
			if existingHash != in.RequestHash { return TeamRequestRecord{},nil,errors.New("idempotency key was already used for a different request") }
			parent, deliveries, loadErr := loadTeamRequestForCommandTx(ctx,tx,existingID)
			return parent,deliveries,loadErr
		}
		if !errors.Is(err,sql.ErrNoRows) { return TeamRequestRecord{},nil,err }
	}
	wakeDeadlineAt := ""
	if in.IdempotencyKey != "" {
		wakeDeadline := now.Add(time.Duration(in.WakeTimeoutSeconds)*time.Second)
		if in.DeadlineAt != "" { if overall, parseErr := time.Parse(time.RFC3339Nano,in.DeadlineAt); parseErr == nil && overall.Before(wakeDeadline) { wakeDeadline=overall } }
		wakeDeadlineAt = formatUTC(wakeDeadline)
	}
	parentRes, err := tx.ExecContext(ctx, `
		INSERT INTO team_requests
		(id, owner_id, client_id, session_id, instruction, dispatch_mode, audience_snapshot, coordinator_id, response_policy,
		 idempotency_key, request_hash, wake_timeout_seconds, claim_timeout_seconds, run_timeout_seconds, deadline_at,
		 success_policy, quorum, require_synthesis, status, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', ?, ?, ?)
	`, fmt.Sprintf("tmp-team-%d", now.UnixNano()), in.OwnerID, in.ClientID, in.SessionID, in.Instruction, in.DispatchMode, string(audienceJSON), in.CoordinatorID, in.ResponsePolicy,
		in.IdempotencyKey,in.RequestHash,in.WakeTimeoutSeconds,in.ClaimTimeoutSeconds,in.RunTimeoutSeconds,in.DeadlineAt,in.SuccessPolicy,in.Quorum,in.RequireSynthesis,in.CreatedBy,nowStr,nowStr)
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
		initialState := "queued"
		wakeRequestedAt := ""
		if in.IdempotencyKey != "" { initialState = "wake_pending"; wakeRequestedAt = nowStr }
		deliveryRes, err := tx.ExecContext(ctx, `
			INSERT INTO team_deliveries
			(id, parent_request_id, participant_id, role_snapshot, child_task_id, state, result_ref,
			 wake_requested_at, wake_deadline_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?)
		`, fmt.Sprintf("tmp-delivery-%d-%d", parentSeq, i), parentID, recipient.AgentID, recipient.Role, fmt.Sprintf("tmp-child-%d-%d", parentSeq, i), initialState, wakeRequestedAt, wakeDeadlineAt, nowStr, nowStr)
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

		artifactKey := ""
		if in.IdempotencyKey != "" { artifactKey = "team/" + parentID + "/" + deliveryID }
		taskRes, err := tx.ExecContext(ctx, `
			INSERT INTO tasks
			(id, session_id, owner_id, client_id, title, target_role, payload, created_by, status, artifact_key,
			 routing_kind, recipient_agent_id, parent_request_id, delivery_id, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, 'participant', ?, ?, ?, ?)
		`, fmt.Sprintf("tmp-team-task-%d-%d", parentSeq, i), in.SessionID, in.OwnerID, in.ClientID, title, recipient.Role, in.Instruction, in.CreatedBy, artifactKey, recipient.AgentID, parentID, deliveryID, nowStr)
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
			RoleSnapshot: recipient.Role, ChildTaskID: taskID, State: initialState,
			WakeRequestedAt: wakeRequestedAt, WakeDeadlineAt: wakeDeadlineAt,
			CreatedAt: nowStr, UpdatedAt: nowStr,
		})
	}
	if err := tx.Commit(); err != nil {
		return TeamRequestRecord{}, nil, err
	}
	return TeamRequestRecord{
		ID: parentID, OwnerID: in.OwnerID, ClientID: in.ClientID, SessionID: in.SessionID,
		Instruction: in.Instruction, DispatchMode: in.DispatchMode, AudienceSnapshot: in.Recipients,
		CoordinatorID: in.CoordinatorID, ResponsePolicy: in.ResponsePolicy, IdempotencyKey: in.IdempotencyKey,
		WakeTimeoutSeconds:in.WakeTimeoutSeconds,ClaimTimeoutSeconds:in.ClaimTimeoutSeconds,RunTimeoutSeconds:in.RunTimeoutSeconds,
		DeadlineAt:in.DeadlineAt,SuccessPolicy:in.SuccessPolicy,Quorum:in.Quorum,RequireSynthesis:in.RequireSynthesis,
		Status: "running", CreatedBy: in.CreatedBy, CreatedAt: nowStr, UpdatedAt: nowStr,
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
	now:=s.currentTime()
	if err:=s.expireTeamDeliveriesLocked(ctx,now,requestID);err!=nil{return TeamStatusOutput{},err}
	var parent TeamRequestRecord
	var audienceJSON string
	var requireSynthesis int
	err = s.db.QueryRowContext(ctx, `
		SELECT id, owner_id, client_id, session_id, instruction, dispatch_mode, audience_snapshot,
		       coordinator_id, response_policy, idempotency_key, wake_timeout_seconds, claim_timeout_seconds,
		       run_timeout_seconds, deadline_at, success_policy, quorum, require_synthesis,
		       status, created_by, created_at, updated_at
		FROM team_requests WHERE id=? AND owner_id=? AND client_id=? AND session_id=?
	`, requestID, ownerID, clientID, sessionID).Scan(
		&parent.ID,&parent.OwnerID,&parent.ClientID,&parent.SessionID,&parent.Instruction,&parent.DispatchMode,&audienceJSON,
		&parent.CoordinatorID,&parent.ResponsePolicy,&parent.IdempotencyKey,&parent.WakeTimeoutSeconds,&parent.ClaimTimeoutSeconds,
		&parent.RunTimeoutSeconds,&parent.DeadlineAt,&parent.SuccessPolicy,&parent.Quorum,&requireSynthesis,
		&parent.Status,&parent.CreatedBy,&parent.CreatedAt,&parent.UpdatedAt,
	)
	if errors.Is(err,sql.ErrNoRows) { return TeamStatusOutput{}, errors.New("team request not found") }
	if err != nil { return TeamStatusOutput{},err }
	parent.RequireSynthesis=requireSynthesis!=0
	if err := json.Unmarshal([]byte(audienceJSON),&parent.AudienceSnapshot); err != nil { return TeamStatusOutput{},fmt.Errorf("decode audience snapshot: %w",err) }
	rows,err:=s.db.QueryContext(ctx,`
		SELECT d.id,d.parent_request_id,d.participant_id,d.role_snapshot,d.child_task_id,d.state,d.result_ref,
		       d.wake_requested_at,d.wake_deadline_at,d.woken_at,d.claim_deadline_at,d.claimed_at,d.run_deadline_at,
		       d.started_at,d.completed_at,d.failure_stage,d.last_error,d.created_at,d.updated_at,
		       t.status,t.summary,t.artifact_key,
		       CASE WHEN t.artifact_key!='' AND EXISTS(SELECT 1 FROM artifacts a WHERE a.artifact_key=t.artifact_key AND a.task_id=t.id AND a.owner_id=t.owner_id AND a.session_id=t.session_id) THEN 1 ELSE 0 END
		FROM team_deliveries d JOIN tasks t ON t.id=d.child_task_id
		WHERE d.parent_request_id=? ORDER BY d.seq ASC
	`,requestID)
	if err!=nil{return TeamStatusOutput{},err}
	defer rows.Close()
	for rows.Next(){
		var item TeamDeliveryStatus
		var resultAvailable int
		d:=&item.Delivery
		if err:=rows.Scan(&d.ID,&d.ParentRequestID,&d.ParticipantID,&d.RoleSnapshot,&d.ChildTaskID,&d.State,&d.ResultRef,
			&d.WakeRequestedAt,&d.WakeDeadlineAt,&d.WokenAt,&d.ClaimDeadlineAt,&d.ClaimedAt,&d.RunDeadlineAt,
			&d.StartedAt,&d.CompletedAt,&d.FailureStage,&d.LastError,&d.CreatedAt,&d.UpdatedAt,
			&item.TaskStatus,&item.Summary,&item.ArtifactKey,&resultAvailable);err!=nil{return TeamStatusOutput{},err}
		item.ResultAvailable=resultAvailable==1
		item.Summary=truncateRunes(item.Summary,200)
		out.Deliveries=append(out.Deliveries,item)
		if d.State=="completed" { out.SuccessCount++ }
		if d.State=="failed"||d.State=="unreachable" { out.FailedCount++ }
		if d.State!="completed"&&d.State!="failed"&&d.State!="unreachable" { out.PendingCount++ }
	}
	if err:=rows.Err();err!=nil{return TeamStatusOutput{},err}
	out.Request=&parent
	out.Quorum=parent.Quorum
	out.QuorumMet=parent.Quorum>0&&out.SuccessCount>=parent.Quorum
	return out,nil
}

func teamCommandFingerprint(in TeamCommandInput) (string,error) {
	ids:=append([]string(nil),in.RecipientAgentIDs...)
	roles:=append([]string(nil),in.TargetRoles...)
	for i:=range ids { ids[i]=strings.TrimSpace(ids[i]) }
	for i:=range roles { roles[i]=strings.ToLower(strings.TrimSpace(roles[i])) }
	sort.Strings(ids); sort.Strings(roles)
	canonical:=struct{
		Instruction string `json:"instruction"`
		DispatchMode string `json:"dispatch_mode"`
		RecipientAgentIDs []string `json:"recipient_agent_ids"`
		TargetRoles []string `json:"target_roles"`
		IncludeOffline bool `json:"include_offline"`
		CoordinatorID string `json:"coordinator_id"`
		WakeTimeoutSeconds int `json:"wake_timeout_seconds"`
		ClaimTimeoutSeconds int `json:"claim_timeout_seconds"`
		RunTimeoutSeconds int `json:"run_timeout_seconds"`
		DeadlineAt string `json:"deadline_at"`
		SuccessPolicy string `json:"success_policy"`
		Quorum int `json:"quorum"`
		RequireSynthesis bool `json:"require_synthesis"`
	}{
		Instruction:strings.TrimSpace(in.Instruction),DispatchMode:strings.ToLower(strings.TrimSpace(in.DispatchMode)),
		RecipientAgentIDs:ids,TargetRoles:roles,IncludeOffline:in.IncludeOffline,CoordinatorID:strings.TrimSpace(in.CoordinatorID),
		WakeTimeoutSeconds:in.WakeTimeoutSeconds,ClaimTimeoutSeconds:in.ClaimTimeoutSeconds,RunTimeoutSeconds:in.RunTimeoutSeconds,
		DeadlineAt:strings.TrimSpace(in.DeadlineAt),SuccessPolicy:strings.ToLower(strings.TrimSpace(in.SuccessPolicy)),
		Quorum:in.Quorum,RequireSynthesis:in.RequireSynthesis,
	}
	data,err:=json.Marshal(canonical);if err!=nil{return "",err}
	hash:=sha256.Sum256(data)
	return hex.EncodeToString(hash[:]),nil
}

func loadTeamRequestForCommandTx(ctx context.Context, tx *sql.Tx, requestID string) (TeamRequestRecord,[]TeamDeliveryRecord,error) {
	var p TeamRequestRecord
	var audience string
	var requireSynthesis int
	err:=tx.QueryRowContext(ctx,`
		SELECT id,owner_id,client_id,session_id,instruction,dispatch_mode,audience_snapshot,coordinator_id,response_policy,
		       idempotency_key,wake_timeout_seconds,claim_timeout_seconds,run_timeout_seconds,deadline_at,success_policy,quorum,require_synthesis,
		       status,created_by,created_at,updated_at
		FROM team_requests WHERE id=?
	`,requestID).Scan(&p.ID,&p.OwnerID,&p.ClientID,&p.SessionID,&p.Instruction,&p.DispatchMode,&audience,&p.CoordinatorID,&p.ResponsePolicy,
		&p.IdempotencyKey,&p.WakeTimeoutSeconds,&p.ClaimTimeoutSeconds,&p.RunTimeoutSeconds,&p.DeadlineAt,&p.SuccessPolicy,&p.Quorum,&requireSynthesis,
		&p.Status,&p.CreatedBy,&p.CreatedAt,&p.UpdatedAt)
	if err!=nil{return TeamRequestRecord{},nil,err}
	p.RequireSynthesis=requireSynthesis!=0
	if err:=json.Unmarshal([]byte(audience),&p.AudienceSnapshot);err!=nil{return TeamRequestRecord{},nil,err}
	rows,err:=tx.QueryContext(ctx,`SELECT id,parent_request_id,participant_id,role_snapshot,child_task_id,state,result_ref,wake_requested_at,wake_deadline_at,woken_at,claim_deadline_at,claimed_at,run_deadline_at,started_at,completed_at,failure_stage,last_error,created_at,updated_at FROM team_deliveries WHERE parent_request_id=? ORDER BY seq ASC`,requestID)
	if err!=nil{return TeamRequestRecord{},nil,err}
	defer rows.Close()
	deliveries:=make([]TeamDeliveryRecord,0)
	for rows.Next(){
		var d TeamDeliveryRecord
		if err:=rows.Scan(&d.ID,&d.ParentRequestID,&d.ParticipantID,&d.RoleSnapshot,&d.ChildTaskID,&d.State,&d.ResultRef,&d.WakeRequestedAt,&d.WakeDeadlineAt,&d.WokenAt,&d.ClaimDeadlineAt,&d.ClaimedAt,&d.RunDeadlineAt,&d.StartedAt,&d.CompletedAt,&d.FailureStage,&d.LastError,&d.CreatedAt,&d.UpdatedAt);err!=nil{return TeamRequestRecord{},nil,err}
		deliveries=append(deliveries,d)
	}
	if err:=rows.Err();err!=nil{return TeamRequestRecord{},nil,err}
	return p,deliveries,nil
}

func (s *BusStore) expireTeamDeliveriesLocked(ctx context.Context, now time.Time, requestID string) error {
	nowStr:=formatUTC(now)
	tx,err:=s.db.BeginTx(ctx,nil);if err!=nil{return err}
	defer func(){_ = tx.Rollback()}()
	query:=`SELECT d.id,d.parent_request_id,d.child_task_id,d.state,d.failure_stage,t.claimed_by,t.claim_generation,t.owner_id,t.client_id,t.session_id
		FROM team_deliveries d JOIN tasks t ON t.id=d.child_task_id
		WHERE d.state IN ('wake_pending','woken','claimed','running')
		AND ((d.state='wake_pending' AND d.wake_deadline_at!='' AND d.wake_deadline_at<=?)
		 OR (d.state='woken' AND d.claim_deadline_at!='' AND d.claim_deadline_at<=?)
		 OR (d.state IN ('claimed','running') AND d.run_deadline_at!='' AND d.run_deadline_at<=?))`
	args:=[]any{nowStr,nowStr,nowStr}
	if strings.TrimSpace(requestID)!=""{query+=` AND d.parent_request_id=?`;args=append(args,strings.TrimSpace(requestID))}
	rows,err:=tx.QueryContext(ctx,query,args...);if err!=nil{return err}
	type expired struct{id,parent,task,state,stage,claimed,owner,client,session string;generation int64}
	items:=[]expired{}
	for rows.Next(){var x expired;if err:=rows.Scan(&x.id,&x.parent,&x.task,&x.state,&x.stage,&x.claimed,&x.generation,&x.owner,&x.client,&x.session);err!=nil{_ = rows.Close();return err};items=append(items,x)}
	if err:=rows.Err();err!=nil{_ = rows.Close();return err};_ = rows.Close()
	parents:=map[string]bool{}
	for _,x:=range items{
		stage:="wake";reason:="wake_timeout"
		if x.state=="woken"{stage="claim";reason="claim_timeout"}
		if x.state=="claimed"||x.state=="running"{
			stage="run";reason="run_timeout"
			res,err:=tx.ExecContext(ctx,`UPDATE tasks SET status='failed',claimed_by='',lease_expires='',claim_generation=claim_generation+1,last_error=?,updated_at=? WHERE id=? AND status='in_progress' AND claim_generation=?`,reason,nowStr,x.task,x.generation)
			if err!=nil{return err}
			if n,_:=res.RowsAffected();n==1{
				if _,err:=tx.ExecContext(ctx,`INSERT INTO task_events(task_id,event_type,actor_id,owner_id,client_id,session_id,claim_generation,reason_code,occurred_at,details) VALUES(?,?,?,?,?,?,?,?,?,?)`,x.task,"failed","team-orchestrator",x.owner,x.client,x.session,x.generation+1,reason,nowStr,"team delivery deadline expired");err!=nil{return err}
			}
		}
		if _,err:=tx.ExecContext(ctx,`UPDATE team_deliveries SET state='unreachable',failure_stage=?,last_error=?,updated_at=? WHERE id=? AND state=?`,stage,reason,nowStr,x.id,x.state);err!=nil{return err}
		parents[x.parent]=true
	}
	for parent:=range parents{if err:=refreshTeamRequestStatusTx(ctx,tx,parent,nowStr);err!=nil{return err}}
	return tx.Commit()
}

func refreshTeamRequestStatusTx(ctx context.Context, tx *sql.Tx, parentID, nowStr string) error {
	var total,completed,active int
	if err:=tx.QueryRowContext(ctx,`SELECT COUNT(*),SUM(CASE WHEN state='completed' THEN 1 ELSE 0 END),SUM(CASE WHEN state NOT IN ('completed','failed','unreachable','cancelled') THEN 1 ELSE 0 END) FROM team_deliveries WHERE parent_request_id=?`,parentID).Scan(&total,&completed,&active);err!=nil{return err}
	status:="failed"
	if total>0{
		switch{case active>0:status="running";case completed==total:status="completed";case completed>0:status="partial";default:status="failed"}
	}
	_,err:=tx.ExecContext(ctx,`UPDATE team_requests SET status=?,updated_at=? WHERE id=?`,status,nowStr,parentID)
	return err
}


func (s *BusStore) pollTeamWake(ctx context.Context, agentID, ownerID string) (PollTeamWakeOutput,error) {
	agentID=strings.TrimSpace(agentID)
	ownerID=strings.TrimSpace(ownerID)
	if agentID==""||ownerID=="" { return PollTeamWakeOutput{},errors.New("agent_id and owner_id are required") }
	s.mu.Lock()
	defer s.mu.Unlock()
	now:=s.currentTime()
	if err:=s.expireTeamDeliveriesLocked(ctx,now,"");err!=nil{return PollTeamWakeOutput{},err}
	nowStr:=formatUTC(now)
	tx,err:=s.db.BeginTx(ctx,nil);if err!=nil{return PollTeamWakeOutput{},err}
	defer func(){_ = tx.Rollback()}()
	rows,err:=tx.QueryContext(ctx,`
		SELECT d.id,d.parent_request_id,d.child_task_id,t.title,t.target_role,r.claim_timeout_seconds,r.deadline_at
		FROM team_deliveries d JOIN tasks t ON t.id=d.child_task_id
		JOIN team_requests r ON r.id=d.parent_request_id
		WHERE d.participant_id=? AND r.owner_id=? AND d.state IN ('wake_pending','queued')
		ORDER BY d.seq ASC
	`,agentID,ownerID)
	if err!=nil{return PollTeamWakeOutput{},err}
	type wakeRow struct{delivery,parent,task,title,role string;claimTimeout int;deadline string}
	items:=[]wakeRow{}
	for rows.Next(){var x wakeRow;if err:=rows.Scan(&x.delivery,&x.parent,&x.task,&x.title,&x.role,&x.claimTimeout,&x.deadline);err!=nil{_ = rows.Close();return PollTeamWakeOutput{},err};items=append(items,x)}
	if err:=rows.Err();err!=nil{_ = rows.Close();return PollTeamWakeOutput{},err};_ = rows.Close()
	out:=PollTeamWakeOutput{Notifications:[]TeamWakeNotification{}}
	for _,x:=range items{
		claimDeadline:=""
		if x.claimTimeout>0{
			d:=now.Add(time.Duration(x.claimTimeout)*time.Second)
			if x.deadline!=""{if overall,parseErr:=time.Parse(time.RFC3339Nano,x.deadline);parseErr==nil&&overall.Before(d){d=overall}}
			claimDeadline=formatUTC(d)
		}
		res,err:=tx.ExecContext(ctx,`UPDATE team_deliveries SET state='woken',woken_at=?,claim_deadline_at=?,updated_at=? WHERE id=? AND state IN ('wake_pending','queued')`,nowStr,claimDeadline,nowStr,x.delivery)
		if err!=nil{return PollTeamWakeOutput{},err}
		if n,_:=res.RowsAffected();n==1{
			out.Notifications=append(out.Notifications,TeamWakeNotification{ParentRequestID:x.parent,DeliveryID:x.delivery,TaskID:x.task,Title:x.title,Role:x.role})
		}
	}
	if err:=tx.Commit();err!=nil{return PollTeamWakeOutput{},err}
	return out,nil
}

func (s *BusStore) teamResult(ctx context.Context, ownerID,clientID,sessionID,requestID,deliveryID string) (TeamResultOutput,error) {
	ownerID,clientID,sessionID=requestTrim(ownerID),requestTrim(clientID),requestTrim(sessionID)
	requestID,deliveryID=requestTrim(requestID),requestTrim(deliveryID)
	if ownerID==""||clientID==""||sessionID==""||requestID=="" { return TeamResultOutput{},errors.New("owner_id, client_id, session_id, and request_id are required") }
	s.mu.Lock()
	defer s.mu.Unlock()
	now:=s.currentTime()
	if err:=s.expireTeamDeliveriesLocked(ctx,now,requestID);err!=nil{return TeamResultOutput{},err}
	var status string
	err:=s.db.QueryRowContext(ctx,`SELECT status FROM team_requests WHERE id=? AND owner_id=? AND client_id=? AND session_id=?`,requestID,ownerID,clientID,sessionID).Scan(&status)
	if errors.Is(err,sql.ErrNoRows){return TeamResultOutput{},errors.New("team request not found")}
	if err!=nil{return TeamResultOutput{},err}
	query:=`
		SELECT d.id,d.participant_id,d.role_snapshot,d.state,d.result_ref,d.completed_at,d.last_error,d.failure_stage,
		       t.id,t.status,t.summary,t.artifact_key,COALESCE(a.content,'')
		FROM team_deliveries d JOIN tasks t ON t.id=d.child_task_id
		LEFT JOIN artifacts a ON a.artifact_key=t.artifact_key AND a.task_id=t.id AND a.owner_id=t.owner_id AND a.session_id=t.session_id
		WHERE d.parent_request_id=?`
	args:=[]any{requestID}
	if deliveryID!=""{query+=` AND d.id=?`;args=append(args,deliveryID)}
	query+=` ORDER BY d.seq ASC`
	rows,err:=s.db.QueryContext(ctx,query,args...);if err!=nil{return TeamResultOutput{},err}
	defer rows.Close()
	out:=TeamResultOutput{RequestID:requestID,Status:status,Results:[]TeamResultItem{}}
	for rows.Next(){
		var item TeamResultItem
		var state,resultRef,lastError,failureStage string
		if err:=rows.Scan(&item.DeliveryID,&item.ParticipantID,&item.RoleSnapshot,&state,&resultRef,&item.CompletedAt,&lastError,&failureStage,
			&item.TaskID,&item.TaskStatus,&item.Summary,&item.ArtifactKey,&item.FullContent);err!=nil{return TeamResultOutput{},err}
		if item.TaskStatus=="completed"&&item.ArtifactKey!=""&&item.FullContent!=""{item.ResultAvailable=true
		}else if item.TaskStatus=="completed"&&item.ArtifactKey!=""{item.ResultError="artifact_missing"
		}else if item.TaskStatus=="completed"&&item.Summary!=""{item.ResultAvailable=true
		}else if state=="unreachable"||item.TaskStatus=="failed"{item.ResultError=lastError;if item.ResultError==""{item.ResultError=failureStage}}
		out.Results=append(out.Results,item)
	}
	if err:=rows.Err();err!=nil{return TeamResultOutput{},err}
	if deliveryID!=""&&len(out.Results)==0{return TeamResultOutput{},errors.New("team delivery not found")}
	return out,nil
}

func requestTrim(value string) string { return strings.TrimSpace(value) }

func (s *BusStore) lookupTeamRequestByIdempotency(ctx context.Context, ownerID,clientID,sessionID,key,requestHash string) (TeamCommandOutput,bool,error) {
	key=strings.TrimSpace(key)
	if key=="" { return TeamCommandOutput{},false,nil }
	s.mu.Lock()
	defer s.mu.Unlock()
	var id,storedHash string
	err:=s.db.QueryRowContext(ctx,`SELECT id,request_hash FROM team_requests WHERE owner_id=? AND client_id=? AND session_id=? AND idempotency_key=?`,ownerID,clientID,sessionID,key).Scan(&id,&storedHash)
	if errors.Is(err,sql.ErrNoRows){return TeamCommandOutput{},false,nil}
	if err!=nil{return TeamCommandOutput{},false,err}
	if storedHash!=requestHash{return TeamCommandOutput{},false,errors.New("idempotency key was already used for a different request")}
	tx,err:=s.db.BeginTx(ctx,nil);if err!=nil{return TeamCommandOutput{},false,err}
	defer func(){_ = tx.Rollback()}()
	parent,deliveries,err:=loadTeamRequestForCommandTx(ctx,tx,id)
	if err!=nil{return TeamCommandOutput{},false,err}
	return TeamCommandOutput{Request:parent,Deliveries:deliveries,NextStep:"Call team_status with this request_id to inspect participant progress."},true,nil
}
