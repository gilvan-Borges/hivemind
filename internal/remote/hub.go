package remote

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gilvan-Borges/HiveMind/internal/jev"
)

// StreamEvent is one SSE message mirrored to mobile clients. Types:
// "lane_event", "activity", "autoreview_status", "approval_resolved", "provider_health", "ping".
type StreamEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// ProviderHealthItem is the secret-safe provider status entry published over SSE
// when circuits change or on periodic idle checks (§11).
type ProviderHealthItem struct {
	Provider           string `json:"provider"`
	State              string `json:"state"`
	Reason             string `json:"reason,omitempty"`
	Until              string `json:"until,omitempty"`
	DailySpentMicroUSD int64  `json:"dailySpentMicroUsd,omitempty"`
	DailyCapMicroUSD   int64  `json:"dailyCapMicroUsd,omitempty"`
}

// ProviderHealthPayload is the JSON body of the "provider_health" SSE event.
type ProviderHealthPayload struct {
	Providers []ProviderHealthItem `json:"providers"`
}

// ApprovalInfo is a pending approval gate visible to the mobile app.
type ApprovalInfo struct {
	ApprovalID string    `json:"approvalId"`
	LaneID     string    `json:"laneId"`
	Workspace  string    `json:"workspace"`
	Prompt     string    `json:"prompt"`
	Label      string    `json:"label,omitempty"`
	ToolName   string    `json:"toolName,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	RiskTier   string    `json:"riskTier,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// LaneEventItem is a capped transcript entry of a lane's active turn.
type LaneEventItem struct {
	Kind              string                   `json:"kind"`
	Stage             string                   `json:"stage,omitempty"`
	Author            string                   `json:"author,omitempty"`
	Label             string                   `json:"label,omitempty"`
	Text              string                   `json:"text,omitempty"`
	ToolName          string                   `json:"toolName,omitempty"`
	Tokens            int64                    `json:"tokens,omitempty"`
	Provider          string                   `json:"provider,omitempty"`
	Model             string                   `json:"model,omitempty"`
	FromProvider      string                   `json:"fromProvider,omitempty"`
	FromModel         string                   `json:"fromModel,omitempty"`
	Tier              string                   `json:"tier,omitempty"`
	Reasons           []string                 `json:"reasons,omitempty"`
	EstimatedMicroUSD int64                    `json:"estimatedMicroUsd,omitempty"`
	DecisionMicros    int64                    `json:"decisionMicros,omitempty"`
	Health            []jev.ProviderHealthView `json:"health,omitempty"`
	At                string                   `json:"at,omitempty"`
}

// LaneSnapshot is the live state of one (workspace, laneId) pair.
type LaneSnapshot struct {
	Workspace        string          `json:"workspace"`
	LaneID           string          `json:"laneId"`
	TeamName         string          `json:"teamName,omitempty"`
	SessionID        string          `json:"sessionId,omitempty"`
	RunMode          string          `json:"runMode,omitempty"`
	Objective        string          `json:"objective,omitempty"`
	Running          bool            `json:"running"`
	Stage            string          `json:"stage,omitempty"`
	LastError        string          `json:"lastError,omitempty"`
	StartedAt        string          `json:"startedAt,omitempty"`
	TurnTokens       int64           `json:"turnTokens"`
	RecentEvents     []LaneEventItem `json:"recentEvents"`
	PendingApprovals []ApprovalInfo  `json:"pendingApprovals"`
}

// ProjectSummary describes one open/recent workspace for GET /api/v1/projects.
type ProjectSummary struct {
	Workspace        string `json:"workspace"`
	Name             string `json:"name"`
	Branch           string `json:"branch,omitempty"`
	Stack            string `json:"stack,omitempty"`
	ActiveTeam       string `json:"activeTeam,omitempty"`
	ComposerMode     string `json:"composerMode,omitempty"`
	RunningLanes     int    `json:"runningLanes"`
	PendingApprovals int    `json:"pendingApprovals"`
	PermissionMode   string `json:"permissionMode,omitempty"`
}

const (
	maxRecentEvents     = 60
	maxApprovalsPerLane = 16
	// maxLaneWks limita o mapa laneID -> workspace. As entradas sobrevivem à
	// remoção da lane de propósito (um evento tardio ainda precisa saber de
	// que workspace é), então o mapa só é enxugado quando passa deste teto.
	maxLaneWks = 512
)

type laneState struct {
	snapshot  LaneSnapshot
	approvals map[string]ApprovalInfo
}

func keyFor(workspace, laneID string) string {
	return workspace + "\x00" + laneID
}

func sameWorkspace(a, b string) bool {
	key := func(raw string) string {
		raw = strings.TrimSpace(raw)
		raw = strings.ReplaceAll(raw, `\`, "/")
		return strings.TrimRight(strings.ToLower(raw), "/")
	}
	left, right := key(a), key(b)
	return left != "" && left == right
}

// Hub keeps the live (workspace, laneId) buffer consumed by the HTTP API and
// fans events out to SSE subscribers.
type Hub struct {
	mu               sync.Mutex
	lanes            map[string]*laneState
	laneWks          map[string]string // laneID -> workspace (events carry no workspace)
	autoreview       map[string]AutoReviewStatus
	projects         map[string]ProjectSummary
	focusWorkspace   string
	recentWorkspaces func() []string
	providerHealth   []ProviderHealthItem
	lastHealthEmitAt time.Time
	subscribers      map[chan StreamEvent]struct{}
}

// NewHub creates an empty Hub.
func NewHub() *Hub {
	return &Hub{
		lanes:       make(map[string]*laneState),
		laneWks:     make(map[string]string),
		autoreview:  make(map[string]AutoReviewStatus),
		projects:    make(map[string]ProjectSummary),
		subscribers: make(map[chan StreamEvent]struct{}),
	}
}

func (h *Hub) stateForLocked(workspace, laneID string) *laneState {
	st, ok := h.lanes[keyFor(workspace, laneID)]
	if !ok {
		st = &laneState{
			snapshot:  LaneSnapshot{Workspace: workspace, LaneID: laneID},
			approvals: make(map[string]ApprovalInfo),
		}
		h.lanes[keyFor(workspace, laneID)] = st
	}
	return st
}

// setLaneWorkspaceLocked grava a atribuição laneID -> workspace. Quando o mapa
// passa do teto, descarta as atribuições de lanes que já não têm estado no
// hub (limpas ou podadas); antes essas entradas ficavam para sempre.
func (h *Hub) setLaneWorkspaceLocked(laneID, workspace string) {
	if _, known := h.laneWks[laneID]; !known && len(h.laneWks) >= maxLaneWks {
		for id, ws := range h.laneWks {
			if id == "lane-autoreview" {
				continue // mantida por HandleAutoReviewStatus, sem RegisterRun
			}
			if _, live := h.lanes[keyFor(ws, id)]; !live {
				delete(h.laneWks, id)
			}
		}
	}
	h.laneWks[laneID] = workspace
}

// RegisterRun records a run about to start (called for both IDE- and
// mobile-initiated turns) so the Hub can attribute subsequent LaneEvents to
// the right workspace.
func (h *Hub) RegisterRun(laneID, workspace, teamName, objective, sessionID, runMode string) {
	h.mu.Lock()
	h.setLaneWorkspaceLocked(laneID, workspace)
	st := h.stateForLocked(workspace, laneID)
	s := &st.snapshot
	s.TeamName = teamName
	// Keep the bound session when the client omits sessionId (mobile start is
	// async and often sends blank). Overwriting with "" forced a new .hivemind
	// sessions file on every App message.
	if sid := strings.TrimSpace(sessionID); sid != "" {
		s.SessionID = sid
	}
	s.RunMode = runMode
	s.Objective = objective
	s.Running = true
	s.Stage = ""
	s.LastError = ""
	s.StartedAt = time.Now().UTC().Format(time.RFC3339)
	s.TurnTokens = 0
	s.RecentEvents = nil
	s.PendingApprovals = nil
	st.approvals = make(map[string]ApprovalInfo)
	h.mu.Unlock()
}

// LaneSessionID returns the session currently bound to laneID, if any.
func (h *Hub) LaneSessionID(laneID string) string {
	if h == nil {
		return ""
	}
	laneID = strings.TrimSpace(laneID)
	if laneID == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ws := h.laneWks[laneID]
	if ws == "" {
		return ""
	}
	return strings.TrimSpace(h.stateForLocked(ws, laneID).snapshot.SessionID)
}

// SetSessionID records the persisted session ID associated with laneID once
// a turn creates or resumes one, so mobile clients replying on the same lane
// continue the active session instead of starting a blank one.
func (h *Hub) SetSessionID(laneID, sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if h == nil || strings.TrimSpace(laneID) == "" || sessionID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ws := h.laneWks[laneID]
	if ws == "" {
		return
	}
	st := h.stateForLocked(ws, laneID)
	st.snapshot.SessionID = sessionID
}

// HandleLaneEvent consumes every LaneEvent emitted by the
// SessionManager, updating the live snapshot and broadcasting to SSE clients.
func (h *Hub) HandleLaneEvent(ev LaneEvent) {
	e := ev.Event
	at := time.Now().UTC().Format(time.RFC3339)

	h.mu.Lock()
	ws := h.laneWks[ev.LaneID]
	st := h.stateForLocked(ws, ev.LaneID)
	s := &st.snapshot
	if sid := strings.TrimSpace(e.SessionID); sid != "" {
		s.SessionID = sid
	}
	// As aprovações só mudam em três tipos de evento; nos demais a lista
	// guardada já está igual ao mapa e não precisa ser refeita e reordenada.
	approvalsChanged := false
	switch e.Kind {
	case "session":
		if id := strings.TrimSpace(e.Text); id != "" {
			s.SessionID = id
		}
	case "stage":
		s.Stage = e.Stage
		if !s.Running {
			s.Running = true
			s.StartedAt = at
		}
	case "usage":
		if e.Tokens > 0 {
			s.TurnTokens += int64(e.Tokens)
		} else {
			s.TurnTokens += int64(e.InputTokens) + int64(e.OutputTokens)
		}
	case "approval_required":
		if _, dup := st.approvals[e.ApprovalID]; !dup && len(st.approvals) < maxApprovalsPerLane {
			st.approvals[e.ApprovalID] = ApprovalInfo{
				ApprovalID: e.ApprovalID,
				LaneID:     ev.LaneID,
				Workspace:  ws,
				Prompt:     e.Text,
				Label:      e.Label,
				ToolName:   e.ToolName,
				Detail:     e.Detail,
				RiskTier:   e.Gate,
				CreatedAt:  time.Now().UTC(),
			}
			approvalsChanged = true
		}
	case "finish":
		s.Running = false
		s.Stage = "done"
		st.approvals = make(map[string]ApprovalInfo)
		approvalsChanged = true
	case "error":
		s.Running = false
		s.LastError = e.Text
		st.approvals = make(map[string]ApprovalInfo)
		approvalsChanged = true
	}
	if e.Kind != "usage" && e.Kind != "session" {
		item := LaneEventItem{
			Kind:              e.Kind,
			Stage:             e.Stage,
			Author:            e.Author,
			Label:             e.Label,
			Text:              jev.RedactSecrets(e.Text),
			ToolName:          e.ToolName,
			Tokens:            int64(e.Tokens),
			Provider:          e.Provider,
			Model:             e.Model,
			FromProvider:      e.FromProvider,
			FromModel:         e.FromModel,
			Tier:              e.Tier,
			Reasons:           append([]string(nil), e.Reasons...),
			EstimatedMicroUSD: e.EstimatedMicroUSD,
			DecisionMicros:    e.DecisionMicros,
			Health:            append([]jev.ProviderHealthView(nil), e.Health...),
			At:                at,
		}
		s.RecentEvents = append(s.RecentEvents, item)
		if len(s.RecentEvents) > maxRecentEvents {
			s.RecentEvents = s.RecentEvents[len(s.RecentEvents)-maxRecentEvents:]
		}
	}
	if approvalsChanged || s.PendingApprovals == nil {
		s.PendingApprovals = approvalsSlice(st.approvals)
	}
	sessionID := s.SessionID
	listening := len(h.subscribers) > 0
	h.mu.Unlock()

	// O estado acima é sempre atualizado (um telefone que conectar depois lê o
	// mesmo snapshot). Serializar e difundir só faz sentido com assinante: sem
	// nenhum, cada delta de texto pagava um json.Marshal à toa — e sob o lock.
	if !listening {
		return
	}
	raw, _ := json.Marshal(ev)
	h.broadcast(StreamEvent{Type: "lane_event", Data: raw})
	if e.Kind == "tool_call" || strings.HasPrefix(e.Kind, "loop_") {
		phase, target := activityPhase(e.ToolName, e.Detail)
		tool := e.ToolName
		if strings.HasPrefix(e.Kind, "loop_") {
			tool = e.Kind
			if strings.TrimSpace(e.Stage) != "" {
				phase = e.Stage
			} else {
				phase = "other"
			}
			if strings.TrimSpace(e.Text) != "" {
				target = e.Text
			}
		}
		act, _ := json.Marshal(Activity{
			LaneID:    ev.LaneID,
			Team:      ev.Team,
			Author:    e.Author,
			Tool:      tool,
			Phase:     phase,
			Target:    target,
			SessionID: sessionID,
			LoopID:    e.LoopID,
			Iteration: e.Iteration,
		})
		h.broadcast(StreamEvent{Type: "activity", Data: act})
	}
}

// HandleRunError marks a lane whose turn failed to start (e.g. no team
// configured) so mobile clients see the error even without any event.
func (h *Hub) HandleRunError(laneID, workspace string, err error) {
	h.mu.Lock()
	h.setLaneWorkspaceLocked(laneID, workspace)
	st := h.stateForLocked(workspace, laneID)
	st.snapshot.Running = false
	st.snapshot.LastError = err.Error()
	item := LaneEventItem{Kind: "error", Author: "sistema", Label: "Erro", Text: err.Error(), At: time.Now().UTC().Format(time.RFC3339)}
	st.snapshot.RecentEvents = append(st.snapshot.RecentEvents, item)
	if len(st.snapshot.RecentEvents) > maxRecentEvents {
		st.snapshot.RecentEvents = st.snapshot.RecentEvents[len(st.snapshot.RecentEvents)-maxRecentEvents:]
	}
	st.snapshot.PendingApprovals = approvalsSlice(st.approvals)
	h.mu.Unlock()

	ev := LaneEvent{
		LaneID: laneID,
		Event:  newErrorEvent(err.Error()),
	}
	raw, _ := json.Marshal(ev)
	h.broadcast(StreamEvent{Type: "lane_event", Data: raw})
}

// MarkCancel records an explicit cancel of a lane and notifies connected mobile clients.
func (h *Hub) MarkCancel(laneID string) {
	h.mu.Lock()
	ws := h.laneWks[laneID]
	st := h.stateForLocked(ws, laneID)
	wasRunning := st.snapshot.Running
	var cleared []ApprovalInfo
	for _, ai := range st.approvals {
		cleared = append(cleared, ai)
	}
	st.snapshot.Running = false
	st.approvals = make(map[string]ApprovalInfo)
	st.snapshot.PendingApprovals = nil
	h.mu.Unlock()
	for _, ai := range cleared {
		raw, _ := json.Marshal(map[string]any{
			"approvalId": ai.ApprovalID,
			"laneId":     laneID,
			"workspace":  ws,
			"approved":   false,
		})
		h.broadcast(StreamEvent{Type: "approval_resolved", Data: raw})
	}
	if wasRunning {
		raw, _ := json.Marshal(LaneEvent{
			LaneID: laneID,
			Event:  newErrorEvent("Execução cancelada."),
		})
		h.broadcast(StreamEvent{Type: "lane_event", Data: raw})
	}
}

// MarkApprovalResolved removes a resolved approval from every lane and
// broadcasts an approval_resolved event to all SSE clients.
func (h *Hub) MarkApprovalResolved(approvalID string, approved bool) {
	h.mu.Lock()
	var found *ApprovalInfo
	for _, st := range h.lanes {
		if ai, ok := st.approvals[approvalID]; ok {
			cp := ai
			found = &cp
			delete(st.approvals, approvalID)
			st.snapshot.PendingApprovals = approvalsSlice(st.approvals)
		}
	}
	h.mu.Unlock()

	payload := struct {
		ApprovalID string `json:"approvalId"`
		Approved   bool   `json:"approved"`
	}{ApprovalID: approvalID, Approved: approved}
	raw, _ := json.Marshal(payload)
	h.broadcast(StreamEvent{Type: "approval_resolved", Data: raw})

	// The resolved approval must disappear on the other device too: re-emit an
	// approval_resolved lane event so open chats (IDE and mobile) refresh.
	if found != nil {
		ev := LaneEvent{
			LaneID: found.LaneID,
			Team:   "",
			Event:  approvalResolvedEvent(approvalID, approved),
		}
		rawEv, _ := json.Marshal(ev)
		h.broadcast(StreamEvent{Type: "lane_event", Data: rawEv})
	}
}

// HandleAutoReviewStatus records the auto-review snapshot for a workspace and
// keeps the dedicated lane-attribution for lane-autoreview events.
func (h *Hub) HandleAutoReviewStatus(st AutoReviewStatus) {
	h.mu.Lock()
	h.autoreview[st.Workspace] = st
	if st.Workspace != "" {
		h.laneWks["lane-autoreview"] = st.Workspace
	}
	raw, _ := json.Marshal(st)
	h.mu.Unlock()
	h.broadcast(StreamEvent{Type: "autoreview_status", Data: raw})
}

// HandleProviderHealth updates the cached provider circuit snapshot and broadcasts
// a "provider_health" SSE event. Periodic idle updates are rate-limited to at most
// once every 60s unless force is true (when a circuit opens or all circuits close).
func (h *Hub) HandleProviderHealth(views []jev.ProviderHealthView, force bool) bool {
	items := make([]ProviderHealthItem, 0, len(views))
	for _, v := range views {
		items = append(items, ProviderHealthItem{
			Provider:           v.Provider,
			State:              string(v.State),
			Reason:             jev.RedactSecrets(v.Reason),
			Until:              v.Until,
			DailySpentMicroUSD: v.DailySpentMicro,
			DailyCapMicroUSD:   v.DailyCapMicro,
		})
	}
	now := time.Now()
	h.mu.Lock()
	h.providerHealth = items
	if !force && !h.lastHealthEmitAt.IsZero() && now.Sub(h.lastHealthEmitAt) < 60*time.Second {
		h.mu.Unlock()
		return false
	}
	h.lastHealthEmitAt = now
	h.mu.Unlock()

	raw, _ := json.Marshal(ProviderHealthPayload{Providers: items})
	h.broadcast(StreamEvent{Type: "provider_health", Data: raw})
	return true
}

// ProviderHealth returns the last published provider health snapshot.
func (h *Hub) ProviderHealth() []ProviderHealthItem {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ProviderHealthItem(nil), h.providerHealth...)
}

// RegisterProject records metadata about an open workspace (branch, stack,
// active team) for GET /api/v1/projects.
func (h *Hub) RegisterProject(workspace, name, branch, stack, activeTeam string) {
	h.mu.Lock()
	p := h.projects[workspace]
	p.Workspace = workspace
	p.Name = name
	if branch != "" {
		p.Branch = branch
	}
	if stack != "" {
		p.Stack = stack
	}
	if activeTeam != "" {
		p.ActiveTeam = activeTeam
	}
	h.projects[workspace] = p
	h.focusWorkspace = workspace
	h.mu.Unlock()
}

// SetRecentWorkspaces tells the hub how to list projects the user opened in
// earlier sessions of the IDE. The app may still show one of them before the
// IDE reopens it. The list comes from this computer, never from a request.
func (h *Hub) SetRecentWorkspaces(fn func() []string) {
	h.mu.Lock()
	h.recentWorkspaces = fn
	h.mu.Unlock()
}

// ResolveWorkspace maps a workspace named by a paired phone to a project the
// user opened on this computer, and returns the path the host itself recorded.
// Any other folder is refused: pairing gives access to the projects, not to
// the whole disk.
func (h *Hub) ResolveWorkspace(requested string) (string, bool) {
	if h == nil || strings.TrimSpace(requested) == "" {
		return "", false
	}
	h.mu.Lock()
	known := make([]string, 0, len(h.projects)+len(h.lanes))
	for ws := range h.projects {
		known = append(known, ws)
	}
	for _, st := range h.lanes {
		known = append(known, st.snapshot.Workspace)
	}
	recent := h.recentWorkspaces
	h.mu.Unlock()
	if ws, ok := matchWorkspace(known, requested); ok {
		return ws, true
	}
	if recent == nil {
		return "", false
	}
	return matchWorkspace(recent(), requested) // reads a file: outside the lock
}

// matchWorkspace prefers the exact path: on Linux two projects may differ only
// by letter case, which sameWorkspace ignores.
func matchWorkspace(known []string, requested string) (string, bool) {
	for _, ws := range known {
		if ws == requested {
			return ws, true
		}
	}
	for _, ws := range known {
		if sameWorkspace(ws, requested) {
			return ws, true
		}
	}
	return "", false
}

// FocusProject is the workspace the IDE opened last, preferring one with a live lane.
func (h *Hub) FocusProject() (ProjectSummary, bool) {
	if h == nil {
		return ProjectSummary{}, false
	}
	projects := h.Projects()
	if len(projects) == 0 {
		return ProjectSummary{}, false
	}
	h.mu.Lock()
	focus := h.focusWorkspace
	h.mu.Unlock()
	for _, p := range projects {
		if p.RunningLanes > 0 {
			return p, true
		}
	}
	for _, p := range projects {
		if p.Workspace == focus {
			return p, true
		}
	}
	return projects[0], true
}

// PendingApprovals lists approval cards the app can answer.
func (h *Hub) PendingApprovals(workspace string) []ApprovalInfo {
	if h == nil {
		return nil
	}
	snaps := h.Snapshots(workspace)
	out := make([]ApprovalInfo, 0)
	for _, snap := range snaps {
		out = append(out, snap.PendingApprovals...)
	}
	return out
}

// SetComposerMode stores the IDE composer's current run mode for a workspace
// the hub already knows. Mobile clients read it from GET /api/v1/projects.
func (h *Hub) SetComposerMode(workspace, mode string) {
	if h == nil {
		return
	}
	workspace = strings.TrimSpace(workspace)
	mode = strings.ToLower(strings.TrimSpace(mode))
	if workspace == "" || mode == "" || mode == "resident" || !isAllowedRunMode(mode) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.projects[workspace]
	if !ok {
		return
	}
	p.ComposerMode = mode
	h.projects[workspace] = p
}

// Projects returns the registered projects with live lane/approval counters.
func (h *Hub) Projects() []ProjectSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]ProjectSummary, 0, len(h.projects))
	for ws, p := range h.projects {
		cp := p
		cp.RunningLanes = 0
		cp.PendingApprovals = 0
		for _, st := range h.lanes {
			if !sameWorkspace(st.snapshot.Workspace, ws) {
				continue
			}
			if st.snapshot.Running {
				cp.RunningLanes++
			}
			cp.PendingApprovals += len(st.approvals)
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ClearSession removes non-running lanes bound to sessionID in workspace and
// broadcasts a lanes_cleared event so connected mobile clients drop stale UI.
func (h *Hub) ClearSession(workspace, sessionID string) {
	if h == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	var removed bool
	h.mu.Lock()
	for k, st := range h.lanes {
		if workspace != "" && !sameWorkspace(st.snapshot.Workspace, workspace) {
			continue
		}
		if st.snapshot.Running {
			continue
		}
		if sessionID == "" || st.snapshot.SessionID == sessionID || st.snapshot.SessionID == "" {
			delete(h.lanes, k)
			removed = true
		}
	}
	h.mu.Unlock()
	if removed {
		raw, _ := json.Marshal(map[string]string{
			"workspace": workspace,
			"sessionId": sessionID,
		})
		h.broadcast(StreamEvent{Type: "lanes_cleared", Data: raw})
	}
}

// ClearWorkspaceLanes removes all non-running lanes for workspace and notifies subscribers.
func (h *Hub) ClearWorkspaceLanes(workspace string) {
	h.ClearSession(workspace, "")
}

// ConversationBusy reports a running lane for this session or lane in the workspace.
func (h *Hub) ConversationBusy(workspace, sessionID, laneID string) bool {
	if h == nil {
		return false
	}
	sessionID = strings.TrimSpace(sessionID)
	laneID = strings.TrimSpace(laneID)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, st := range h.lanes {
		if !st.snapshot.Running {
			continue
		}
		if workspace != "" && !sameWorkspace(st.snapshot.Workspace, workspace) {
			continue
		}
		if laneID != "" && st.snapshot.LaneID == laneID {
			return true
		}
		if sessionID != "" && st.snapshot.SessionID == sessionID {
			return true
		}
	}
	return false
}

// DropIdleLane removes one stopped lane and tells subscribers to refresh.
func (h *Hub) DropIdleLane(workspace, laneID string) {
	if h == nil {
		return
	}
	laneID = strings.TrimSpace(laneID)
	if laneID == "" {
		return
	}
	var removed bool
	h.mu.Lock()
	for k, st := range h.lanes {
		if st.snapshot.LaneID != laneID || st.snapshot.Running {
			continue
		}
		if workspace != "" && !sameWorkspace(st.snapshot.Workspace, workspace) {
			continue
		}
		delete(h.lanes, k)
		removed = true
	}
	h.mu.Unlock()
	if !removed {
		return
	}
	raw, _ := json.Marshal(map[string]string{
		"workspace": workspace,
		"laneId":    laneID,
	})
	h.broadcast(StreamEvent{Type: "lanes_cleared", Data: raw})
}

// PruneDeletedSessions drops finished/idle lanes in workspace whose persisted
// session no longer exists on disk (or all finished lanes when the workspace
// has zero saved sessions).
func (h *Hub) PruneDeletedSessions(workspace string, activeSessionIDs map[string]bool) {
	if h == nil || strings.TrimSpace(workspace) == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, st := range h.lanes {
		if !sameWorkspace(st.snapshot.Workspace, workspace) || st.snapshot.Running {
			continue
		}
		if len(activeSessionIDs) == 0 {
			delete(h.lanes, k)
			continue
		}
		if sid := strings.TrimSpace(st.snapshot.SessionID); sid != "" && !activeSessionIDs[sid] {
			delete(h.lanes, k)
		}
	}
}

// Snapshots returns the live lane snapshots, optionally filtered by workspace.
func (h *Hub) Snapshots(workspace string) []LaneSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]LaneSnapshot, 0, len(h.lanes))
	for _, st := range h.lanes {
		s := st.snapshot
		s.PendingApprovals = approvalsSlice(st.approvals)
		if s.RecentEvents == nil {
			s.RecentEvents = []LaneEventItem{}
		}
		if s.PendingApprovals == nil {
			s.PendingApprovals = []ApprovalInfo{}
		}
		if workspace != "" && !sameWorkspace(s.Workspace, workspace) {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Workspace != out[j].Workspace {
			return out[i].Workspace < out[j].Workspace
		}
		return out[i].LaneID < out[j].LaneID
	})
	return out
}

// AutoReviewSnapshot returns the last known auto-review status for a workspace.
func (h *Hub) AutoReviewSnapshot(workspace string) (AutoReviewStatus, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.autoreview[workspace]
	return st, ok
}

// Subscribe registers an SSE subscriber. The returned cancel function
// unregisters and closes the channel.
func (h *Hub) Subscribe() (<-chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 64)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subscribers, ch)
		h.mu.Unlock()
		close(ch)
	}
}

func (h *Hub) broadcast(ev StreamEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subscribers {
		select {
		case ch <- ev:
		default:
			// Slow consumer: drop the event rather than blocking the emitter.
		}
	}
}

// ReplayEvents returns the lane events the hub already retained.
// It does not allocate a second buffer and does not raise maxRecentEvents.
func (h *Hub) ReplayEvents() []StreamEvent {
	if h == nil {
		return []StreamEvent{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.lanes))
	for k := range h.lanes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]StreamEvent, 0)
	for _, k := range keys {
		st := h.lanes[k]
		for _, item := range st.snapshot.RecentEvents {
			raw, err := json.Marshal(struct {
				Workspace string        `json:"workspace"`
				LaneID    string        `json:"laneId"`
				Item      LaneEventItem `json:"item"`
			}{st.snapshot.Workspace, st.snapshot.LaneID, item})
			if err != nil {
				continue
			}
			out = append(out, StreamEvent{Type: "lane_event", Data: raw})
		}
	}
	return out
}

func approvalsSlice(m map[string]ApprovalInfo) []ApprovalInfo {
	out := make([]ApprovalInfo, 0, len(m))
	for _, ai := range m {
		out = append(out, ai)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}
