package hubchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	ModeDirect            = "direct"
	ModeMention           = "mention"
	ModeRoundRobin        = "round_robin"
	ModeModerator         = "moderator"
	ModeParallelSynthesis = "parallel_synthesis"
	ModeDebate            = "debate"
	ModeRelay             = "relay"

	StepRoleResponder          = "responder"
	StepRoleRoundRobin         = "round_robin"
	StepRoleModeratorDispatch  = "moderator_dispatch"
	StepRoleAssigned           = "assigned"
	StepRolePanelist           = "panelist"
	StepRoleModeratorSynthesis = "moderator_synthesis"
	StepRolePro                = "pro"
	StepRoleCon                = "con"
	StepRoleJudge              = "judge"

	MaxImportPayloadBytes = 2 << 20 // 2 MiB
	MaxImportMessages     = 500
)

var reMentionSlug = regexp.MustCompile(`@([a-zA-Z0-9][a-zA-Z0-9_-]{0,63})`)

// PlannedStep describes one deterministic step in an orchestration plan.
type PlannedStep struct {
	Round       int            `json:"round"`
	StepRole    string         `json:"step_role"`
	Parallel    bool           `json:"parallel"`
	Agents      []AgentProfile `json:"agents"`
	MessageKind string         `json:"message_kind"`
}

// OrchestrationPlan is produced before executing any agent steps.
type OrchestrationPlan struct {
	Mode            string        `json:"mode"`
	Steps           []PlannedStep `json:"steps"`
	TruncatedAgents int           `json:"truncated_agents,omitempty"`
	EffectiveRounds int           `json:"effective_rounds"`
}

// RoomTurnRequest configures a multi-agent room turn execution.
type RoomTurnRequest struct {
	Content           string   `json:"content"`
	Mode              string   `json:"mode,omitempty"`
	Mentions          []string `json:"mentions,omitempty"`
	Rounds            int      `json:"rounds,omitempty"`
	ModeratorID       string   `json:"moderator_id,omitempty"`
	AgentSlugs        []string `json:"agent_slugs,omitempty"`
	TriggerSenderType string   `json:"-"` // always derived server-side ("user" or internal "agent")
}

// RoomAgentOutput captures one agent's output inside an orchestrated room turn.
type RoomAgentOutput struct {
	Round       int      `json:"round"`
	StepRole    string   `json:"step_role"`
	AgentID     string   `json:"agent_id"`
	AgentSlug   string   `json:"agent_slug"`
	AgentName   string   `json:"agent_name"`
	Message     *Message `json:"message,omitempty"`
	ContentMD   string   `json:"content_md"`
	RunID       string   `json:"run_id,omitempty"`
	Status      string   `json:"status"`
}

// RoomTurnResult summarizes an entire multi-agent orchestration turn.
type RoomTurnResult struct {
	ConversationID        string            `json:"conversation_id"`
	Mode                  string            `json:"mode"`
	RoundsExecuted        int               `json:"rounds_executed"`
	VisibilityScope       VisibilityScope   `json:"visibility_scope"`
	TriggerMessage        *Message          `json:"trigger_message,omitempty"`
	Outputs               []RoomAgentOutput `json:"outputs"`
	Synthesis             *RoomAgentOutput  `json:"synthesis,omitempty"`
	TruncatedAgents       int               `json:"truncated_agents,omitempty"`
	ConsecutiveAgentTurns int               `json:"consecutive_agent_turns"`
	LastSeq               int64             `json:"last_seq"`
}

// StopRoomResult reports the effect of a room or global Kill Switch stop.
type StopRoomResult struct {
	ConversationID string `json:"conversation_id,omitempty"`
	CancelledCount int    `json:"cancelled_count"`
	RunsCancelled  int    `json:"runs_cancelled"`
	ElapsedMs      int64  `json:"elapsed_ms"`
	AllStopped     bool   `json:"all_stopped"`
}

// PromoteKBRequest selects messages to promote to a KB document payload.
type PromoteKBRequest struct {
	Seq   int64   `json:"seq,omitempty"`
	Seqs  []int64 `json:"seqs,omitempty"`
	Title string  `json:"title,omitempty"`
}

// PromotedKBItem records a single promoted message reference.
type PromotedKBItem struct {
	MessageID int64  `json:"message_id"`
	Seq       int64  `json:"seq"`
	Sender    string `json:"sender"`
	Excerpt   string `json:"excerpt"`
}

// PromoteKBResult is returned by POST /conversations/{id}/promote-kb.
type PromoteKBResult struct {
	ConversationID string           `json:"conversation_id"`
	SourceURI      string           `json:"source_uri"`
	Title          string           `json:"title"`
	Count          int              `json:"count"`
	Promoted       []PromotedKBItem `json:"promoted"`
	DocumentMD     string           `json:"document_md"`
}

// ImportHistoryRequest imports external chat history into a new or existing conversation.
type ImportHistoryRequest struct {
	ConversationID string          `json:"conversation_id,omitempty"`
	SpaceID        string          `json:"space_id,omitempty"`
	SpaceSlug      string          `json:"space_slug,omitempty"`
	Title          string          `json:"title,omitempty"`
	Kind           string          `json:"kind,omitempty"`
	Visibility     string          `json:"visibility,omitempty"`
	SourceDriver   string          `json:"source_driver,omitempty"`
	Format         string          `json:"format"` // "json" | "markdown" | "slack_json"
	Content        string          `json:"content,omitempty"`
	Messages       json.RawMessage `json:"messages,omitempty"`
}

// ImportHistoryResult reports imported vs deduplicated message counts.
type ImportHistoryResult struct {
	Conversation *Conversation `json:"conversation"`
	Format       string        `json:"format"`
	Imported     int           `json:"imported"`
	Skipped      int           `json:"skipped"`
}

type activeRoomRun struct {
	id      uint64
	orgID   string
	convID  string
	cancel  context.CancelFunc
	done    chan struct{}
	stopped atomic.Bool
	mu      sync.Mutex
	runIDs  []string
}

func (a *activeRoomRun) addRunID(runID string) {
	if strings.TrimSpace(runID) == "" {
		return
	}
	a.mu.Lock()
	a.runIDs = append(a.runIDs, runID)
	a.mu.Unlock()
}

func (a *activeRoomRun) snapshotRunIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.runIDs...)
}

type roomTracker struct {
	mu     sync.Mutex
	nextID uint64
	rooms  map[string]map[uint64]*activeRoomRun
}

func newRoomTracker() *roomTracker {
	return &roomTracker{
		rooms: make(map[string]map[uint64]*activeRoomRun),
	}
}

func (rt *roomTracker) register(ctx context.Context, orgID, convID string) (context.Context, *activeRoomRun, func()) {
	rctx, cancel := context.WithCancel(ctx)
	rt.mu.Lock()
	rt.nextID++
	rec := &activeRoomRun{
		id:     rt.nextID,
		orgID:  orgID,
		convID: convID,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	if rt.rooms[convID] == nil {
		rt.rooms[convID] = make(map[uint64]*activeRoomRun)
	}
	rt.rooms[convID][rec.id] = rec
	rt.mu.Unlock()

	cleanup := func() {
		cancel()
		close(rec.done)
		rt.mu.Lock()
		if m := rt.rooms[convID]; m != nil {
			delete(m, rec.id)
			if len(m) == 0 {
				delete(rt.rooms, convID)
			}
		}
		rt.mu.Unlock()
	}
	return rctx, rec, cleanup
}

func (rt *roomTracker) stopConversation(convID string) []*activeRoomRun {
	rt.mu.Lock()
	m := rt.rooms[convID]
	list := make([]*activeRoomRun, 0, len(m))
	for _, rec := range m {
		rec.stopped.Store(true)
		rec.cancel()
		list = append(list, rec)
	}
	rt.mu.Unlock()
	return list
}

func (rt *roomTracker) stopOrg(orgID string) []*activeRoomRun {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil
	}
	rt.mu.Lock()
	list := make([]*activeRoomRun, 0)
	for _, m := range rt.rooms {
		for _, rec := range m {
			if rec.orgID != orgID {
				continue
			}
			rec.stopped.Store(true)
			rec.cancel()
			list = append(list, rec)
		}
	}
	rt.mu.Unlock()
	return list
}

func isSupportedRoomMode(mode string) bool {
	switch mode {
	case ModeMention, ModeRoundRobin, ModeModerator, ModeParallelSynthesis, ModeDebate, ModeRelay:
		return true
	default:
		return false
	}
}

// PlanRoomTurn deterministically builds an execution plan for all 6 AgentRooms orchestration modes.
func PlanRoomTurn(mode string, content string, mentions []string, rounds int, moderatorID string, agents []AgentProfile, history []Message, policy RoomPolicy) (OrchestrationPlan, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" || mode == ModeDirect {
		mode = ModeMention
	}
	if !isSupportedRoomMode(mode) {
		return OrchestrationPlan{}, fmt.Errorf("%w: unsupported orchestration mode %q", ErrInvalidInput, mode)
	}
	pol := policy.Normalize()
	active := make([]AgentProfile, 0, len(agents))
	for _, a := range agents {
		if a.Status == "" || strings.EqualFold(a.Status, "active") {
			active = append(active, a)
		}
	}
	if len(active) == 0 {
		return OrchestrationPlan{Mode: mode, Steps: []PlannedStep{}, EffectiveRounds: 0}, nil
	}
	if rounds <= 0 {
		rounds = 1
	}
	if rounds > pol.MaxRounds {
		rounds = pol.MaxRounds
	}
	plan := OrchestrationPlan{
		Mode:            mode,
		Steps:           []PlannedStep{},
		EffectiveRounds: rounds,
	}

	switch mode {
	case ModeMention:
		matched := resolveMentionedAgents(active, mentions, content)
		if len(matched) == 0 {
			matched = active[:1]
		}
		if len(matched) > pol.MaxAgentsPerTurn {
			plan.TruncatedAgents = len(matched) - pol.MaxAgentsPerTurn
			matched = matched[:pol.MaxAgentsPerTurn]
		}
		plan.Steps = append(plan.Steps, PlannedStep{
			Round:       1,
			StepRole:    StepRoleResponder,
			Parallel:    false,
			Agents:      matched,
			MessageKind: "text",
		})

	case ModeRoundRobin:
		ordered := rotateRoundRobinAgents(active, history)
		if len(ordered) > pol.MaxAgentsPerTurn {
			plan.TruncatedAgents = len(ordered) - pol.MaxAgentsPerTurn
			ordered = ordered[:pol.MaxAgentsPerTurn]
		}
		for r := 1; r <= rounds; r++ {
			plan.Steps = append(plan.Steps, PlannedStep{
				Round:       r,
				StepRole:    StepRoleRoundRobin,
				Parallel:    false,
				Agents:      ordered,
				MessageKind: "text",
			})
		}

	case ModeModerator:
		mod, others := pickModeratorAndPeers(active, moderatorID)
		if pol.MaxAgentsPerTurn > 1 && len(others) > pol.MaxAgentsPerTurn-1 {
			plan.TruncatedAgents = len(others) - (pol.MaxAgentsPerTurn - 1)
			others = others[:pol.MaxAgentsPerTurn-1]
		}
		plan.Steps = append(plan.Steps, PlannedStep{
			Round:       1,
			StepRole:    StepRoleModeratorDispatch,
			Parallel:    false,
			Agents:      []AgentProfile{mod},
			MessageKind: "text",
		})
		if len(others) > 0 {
			plan.Steps = append(plan.Steps, PlannedStep{
				Round:       1,
				StepRole:    StepRoleAssigned,
				Parallel:    false,
				Agents:      others,
				MessageKind: "text",
			})
		}

	case ModeParallelSynthesis:
		mod, peers, explicitMod := pickModeratorForSynthesis(active, moderatorID)
		panelists := peers
		if !explicitMod || len(panelists) == 0 {
			panelists = active
		}
		if len(panelists) > pol.MaxAgentsPerTurn {
			plan.TruncatedAgents = len(panelists) - pol.MaxAgentsPerTurn
			panelists = panelists[:pol.MaxAgentsPerTurn]
		}
		if len(panelists) > 0 {
			plan.Steps = append(plan.Steps, PlannedStep{
				Round:       1,
				StepRole:    StepRolePanelist,
				Parallel:    true,
				Agents:      panelists,
				MessageKind: "text",
			})
		}
		plan.Steps = append(plan.Steps, PlannedStep{
			Round:       1,
			StepRole:    StepRoleModeratorSynthesis,
			Parallel:    false,
			Agents:      []AgentProfile{mod},
			MessageKind: "summary",
		})

	case ModeDebate:
		pro, con, judge := pickDebateAgents(active, moderatorID)
		for r := 1; r <= rounds; r++ {
			if pro != nil {
				plan.Steps = append(plan.Steps, PlannedStep{
					Round:       r,
					StepRole:    StepRolePro,
					Parallel:    false,
					Agents:      []AgentProfile{*pro},
					MessageKind: "text",
				})
			}
			if con != nil {
				plan.Steps = append(plan.Steps, PlannedStep{
					Round:       r,
					StepRole:    StepRoleCon,
					Parallel:    false,
					Agents:      []AgentProfile{*con},
					MessageKind: "text",
				})
			}
		}
		if judge != nil {
			plan.Steps = append(plan.Steps, PlannedStep{
				Round:       rounds,
				StepRole:    StepRoleJudge,
				Parallel:    false,
				Agents:      []AgentProfile{*judge},
				MessageKind: "summary",
			})
		}

	case ModeRelay:
		chain := active
		if len(chain) > pol.MaxAgentsPerTurn {
			plan.TruncatedAgents = len(chain) - pol.MaxAgentsPerTurn
			chain = chain[:pol.MaxAgentsPerTurn]
		}
		relayRoles := []string{"research", "write", "review"}
		for i, ag := range chain {
			role := fmt.Sprintf("relay_step_%d", i+1)
			if i < len(relayRoles) {
				role = relayRoles[i]
			}
			msgKind := "handoff"
			if i == len(chain)-1 {
				msgKind = "text"
			}
			plan.Steps = append(plan.Steps, PlannedStep{
				Round:       1,
				StepRole:    role,
				Parallel:    false,
				Agents:      []AgentProfile{ag},
				MessageKind: msgKind,
			})
		}
	}
	return plan, nil
}

func resolveMentionedAgents(active []AgentProfile, explicit []string, content string) []AgentProfile {
	wanted := make([]string, 0, len(explicit)+4)
	seen := make(map[string]struct{})
	addToken := func(tok string) {
		tok = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(tok), "@"))
		if tok == "" {
			return
		}
		if _, ok := seen[tok]; !ok {
			seen[tok] = struct{}{}
			wanted = append(wanted, tok)
		}
	}
	for _, m := range explicit {
		addToken(m)
	}
	for _, sub := range reMentionSlug.FindAllStringSubmatch(content, -1) {
		if len(sub) > 1 {
			addToken(sub[1])
		}
	}
	out := make([]AgentProfile, 0, len(wanted))
	added := make(map[string]struct{})
	for _, tok := range wanted {
		for _, a := range active {
			if strings.EqualFold(a.Slug, tok) || strings.EqualFold(a.ID, tok) {
				if _, dup := added[a.ID]; !dup {
					added[a.ID] = struct{}{}
					out = append(out, a)
				}
			}
		}
	}
	return out
}

func rotateRoundRobinAgents(active []AgentProfile, history []Message) []AgentProfile {
	if len(active) <= 1 {
		return active
	}
	lastSpeaker := ""
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].SenderType == "agent" && history[i].SenderID != "" {
			lastSpeaker = history[i].SenderID
			break
		}
	}
	if lastSpeaker == "" {
		return active
	}
	startIdx := 0
	for i, a := range active {
		if strings.EqualFold(a.Slug, lastSpeaker) || strings.EqualFold(a.ID, lastSpeaker) {
			startIdx = (i + 1) % len(active)
			break
		}
	}
	out := make([]AgentProfile, 0, len(active))
	out = append(out, active[startIdx:]...)
	out = append(out, active[:startIdx]...)
	return out
}

func pickModeratorAndPeers(active []AgentProfile, moderatorID string) (AgentProfile, []AgentProfile) {
	modIdx := 0
	if moderatorID != "" {
		for i, a := range active {
			if strings.EqualFold(a.ID, moderatorID) || strings.EqualFold(a.Slug, moderatorID) {
				modIdx = i
				break
			}
		}
	}
	mod := active[modIdx]
	peers := make([]AgentProfile, 0, len(active)-1)
	for i, a := range active {
		if i != modIdx {
			peers = append(peers, a)
		}
	}
	return mod, peers
}

func pickModeratorForSynthesis(active []AgentProfile, moderatorID string) (AgentProfile, []AgentProfile, bool) {
	if moderatorID != "" {
		for i, a := range active {
			if strings.EqualFold(a.ID, moderatorID) || strings.EqualFold(a.Slug, moderatorID) {
				peers := make([]AgentProfile, 0, len(active)-1)
				for j, b := range active {
					if j != i {
						peers = append(peers, b)
					}
				}
				return a, peers, true
			}
		}
	}
	return active[0], active[1:], false
}

func pickDebateAgents(active []AgentProfile, moderatorID string) (pro, con, judge *AgentProfile) {
	if len(active) == 1 {
		a := active[0]
		return &a, nil, nil
	}
	if len(active) == 2 {
		a, b := active[0], active[1]
		return &a, &b, nil
	}
	mod, peers := pickModeratorAndPeers(active, moderatorID)
	j := mod
	var p, c *AgentProfile
	if len(peers) > 0 {
		cp := peers[0]
		p = &cp
	}
	if len(peers) > 1 {
		cc := peers[1]
		c = &cc
	}
	return p, c, &j
}

func countTrailingAgentTurns(history []Message) int {
	n := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].SenderType == "agent" {
			n++
		} else {
			break
		}
	}
	return n
}

// RunRoomTurn executes a 6-mode multi-agent orchestration turn with DECISIONS #20 visibility guard,
// loop circuit breaker, Kill Switch tracking, and SSE live event publishing.
func (p *Plugin) RunRoomTurn(ctx context.Context, principal extsdk.Principal, conversationID string, req RoomTurnRequest) (*RoomTurnResult, error) {
	req.Content = strings.TrimSpace(req.Content)
	if conversationID == "" || req.Content == "" {
		return nil, fmt.Errorf("%w: conversation_id and content are required", ErrInvalidInput)
	}
	conv, err := p.store.GetConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeConversationPost(ctx, principal, conv); err != nil {
		return nil, err
	}
	if strings.EqualFold(conv.Status, "paused") {
		return nil, ErrRoomStopped
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(conv.Mode))
	}
	if mode == "" || mode == ModeDirect {
		mode = ModeMention
	}

	policy := conv.Policy.Normalize()
	history, err := p.store.ListMessages(ctx, conv.ID, 50)
	if err != nil {
		return nil, err
	}
	trailingAgents := countTrailingAgentTurns(history)
	if req.TriggerSenderType == "agent" && trailingAgents >= policy.MaxConsecutiveAgentTurns {
		return nil, ErrLoopCircuitTripped
	}

	// Resolve available agents scoped to the conversation's org & space.
	agents, err := p.resolveRoomAgents(ctx, conv, req.AgentSlugs)
	if err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		// Fallback default pi agent when no custom profiles exist yet.
		agents = []AgentProfile{{
			ID:          suitekit.NewUUID(),
			OrgID:       conv.OrgID,
			SpaceID:     conv.SpaceID,
			SpaceSlug:   conv.SpaceSlug,
			Slug:        "assistant",
			Name:        "Assistant",
			Engine:      "pi",
			ModelAlias:  "default",
			BillingMode: "byok_api",
			Status:      "active",
		}}
	}

	plan, err := PlanRoomTurn(mode, req.Content, req.Mentions, req.Rounds, req.ModeratorID, agents, history, policy)
	if err != nil {
		return nil, err
	}

	// Persist authenticated human trigger message first.
	triggerMsg, err := p.store.AppendMessage(ctx, Message{
		ConversationID: conv.ID,
		SenderType:     "user",
		SenderID:       principal.UserID,
		MessageKind:    "text",
		ContentMD:      req.Content,
		Status:         "complete",
	})
	if err != nil {
		return nil, err
	}
	p.publishEvent(conv.ID, "message.created", triggerMsg.Seq, triggerMsg)
	p.publishEvent(conv.ID, "room.turn.started", triggerMsg.Seq, map[string]any{
		"conversation_id": conv.ID,
		"mode":            plan.Mode,
		"steps":           len(plan.Steps),
	})

	runCtx, rec, cleanup := p.rooms.register(ctx, conv.OrgID, conv.ID)
	defer cleanup()

	scope := BuildEffectiveVisibilityScope(conv, principal)
	result := &RoomTurnResult{
		ConversationID:  conv.ID,
		Mode:            plan.Mode,
		RoundsExecuted:  plan.EffectiveRounds,
		VisibilityScope: scope,
		TriggerMessage:  triggerMsg,
		Outputs:         make([]RoomAgentOutput, 0),
		LastSeq:         triggerMsg.Seq,
		TruncatedAgents: plan.TruncatedAgents,
	}

	var priorOutputs []RoomAgentOutput

	executeAgent := func(step PlannedStep, ag AgentProfile) (RoomAgentOutput, error) {
		if runCtx.Err() != nil || rec.stopped.Load() {
			return RoomAgentOutput{}, ErrRoomStopped
		}
		prompt := buildOrchestrationStepPrompt(plan.Mode, step.Round, step.StepRole, ag, req.Content, priorOutputs)
		ontPrincipal := principal
		if scope.ConversationVisibility == "space" {
			ontPrincipal = extsdk.DerivePublicChannelPrincipal(principal, conv.SpaceSlug, nil)
		}
		runResp, runErr := p.headlessClient.StartRun(runCtx, HeadlessRunRequest{
			SpaceID:                conv.SpaceID,
			SpaceSlug:              conv.SpaceSlug,
			ConversationID:         conv.ID,
			Prompt:                 prompt,
			Engine:                 defaultNonEmpty(ag.Engine, "pi"),
			ModelAlias:             defaultNonEmpty(ag.ModelAlias, "default"),
			Mode:                   "execute",
			BillingMode:            defaultNonEmpty(ag.BillingMode, "byok_api"),
			AgentProfileID:         ag.ID,
			AgentSlug:              ag.Slug,
			Wait:                   true,
			TimeoutSeconds:         60,
			TriggeredByUserID:      principal.UserID,
			ConversationVisibility: scope.ConversationVisibility,
			EffectivePrincipals:    scope.EffectivePrincipals,
			GuardPolicy:            scope.GuardPolicy,
			OntologyQuery:          extractOntologyQueryFromPrompt(req.Content, conv.SpaceID, conv.SpaceSlug, ontPrincipal),
		})
		if runErr != nil {
			if rec.stopped.Load() || errors.Is(runErr, context.Canceled) {
				return RoomAgentOutput{}, ErrRoomStopped
			}
			return RoomAgentOutput{}, runErr
		}
		rec.addRunID(runResp.RunID)
		content := strings.TrimSpace(runResp.Output)
		if content == "" {
			content = strings.TrimSpace(runResp.Summary)
		}
		msgStatus := "streaming"
		if runResp.Status == "completed" || runResp.Status == "complete" {
			msgStatus = "complete"
		} else if runResp.Status == "failed" || runResp.Status == "aborted" {
			msgStatus = "failed"
		}
		msg, mErr := p.store.AppendMessage(runCtx, Message{
			ConversationID: conv.ID,
			SenderType:     "agent",
			SenderID:       ag.Slug,
			MessageKind:    defaultNonEmpty(step.MessageKind, "text"),
			ContentMD:      content,
			RunID:          runResp.RunID,
			Status:         msgStatus,
			Error:          runResp.Error,
			ToolMeta: map[string]any{
				"agent_id":   ag.ID,
				"agent_slug": ag.Slug,
				"agent_name": ag.Name,
				"room_mode":  plan.Mode,
				"round":      step.Round,
				"step_role":  step.StepRole,
			},
		})
		if mErr != nil {
			return RoomAgentOutput{}, mErr
		}
		p.publishEvent(conv.ID, "message.created", msg.Seq, msg)
		out := RoomAgentOutput{
			Round:     step.Round,
			StepRole:  step.StepRole,
			AgentID:   ag.ID,
			AgentSlug: ag.Slug,
			AgentName: ag.Name,
			Message:   msg,
			ContentMD: content,
			RunID:     runResp.RunID,
			Status:    msgStatus,
		}
		p.publishEvent(conv.ID, "room.turn.step", msg.Seq, map[string]any{
			"mode":       plan.Mode,
			"round":      step.Round,
			"step_role":  step.StepRole,
			"agent_slug": ag.Slug,
			"run_id":     runResp.RunID,
			"seq":        msg.Seq,
		})
		return out, nil
	}

	for _, step := range plan.Steps {
		if runCtx.Err() != nil || rec.stopped.Load() {
			return nil, ErrRoomStopped
		}
		if step.Parallel && len(step.Agents) > 1 {
			stepOuts := make([]RoomAgentOutput, len(step.Agents))
			stepErrs := make([]error, len(step.Agents))
			var wg sync.WaitGroup
			for i, ag := range step.Agents {
				wg.Add(1)
				go func(idx int, agent AgentProfile) {
					defer wg.Done()
					out, e := executeAgent(step, agent)
					stepOuts[idx] = out
					stepErrs[idx] = e
				}(i, ag)
			}
			wg.Wait()
			for _, e := range stepErrs {
				if e != nil {
					return nil, e
				}
			}
			for _, out := range stepOuts {
				result.Outputs = append(result.Outputs, out)
				priorOutputs = append(priorOutputs, out)
				if out.Message != nil && out.Message.Seq > result.LastSeq {
					result.LastSeq = out.Message.Seq
				}
			}
		} else {
			for _, ag := range step.Agents {
				out, e := executeAgent(step, ag)
				if e != nil {
					return nil, e
				}
				if step.StepRole == StepRoleModeratorSynthesis || step.StepRole == StepRoleJudge {
					cp := out
					result.Synthesis = &cp
				}
				result.Outputs = append(result.Outputs, out)
				priorOutputs = append(priorOutputs, out)
				if out.Message != nil && out.Message.Seq > result.LastSeq {
					result.LastSeq = out.Message.Seq
				}
			}
		}
	}

	result.ConsecutiveAgentTurns = len(result.Outputs)
	p.publishEvent(conv.ID, "room.turn.completed", result.LastSeq, map[string]any{
		"conversation_id": conv.ID,
		"mode":            plan.Mode,
		"outputs":         len(result.Outputs),
		"last_seq":        result.LastSeq,
	})
	return result, nil
}

func (p *Plugin) resolveRoomAgents(ctx context.Context, conv *Conversation, requestedSlugs []string) ([]AgentProfile, error) {
	all, err := p.store.ListAgentProfiles(ctx, conv.OrgID, conv.SpaceSlug)
	if err != nil {
		return nil, err
	}
	if len(requestedSlugs) > 0 {
		wanted := toStringSet(requestedSlugs)
		filtered := make([]AgentProfile, 0, len(requestedSlugs))
		for _, a := range all {
			if _, ok := wanted[a.Slug]; ok {
				filtered = append(filtered, a)
			}
		}
		if len(filtered) > 0 {
			return filtered, nil
		}
	}
	// Check if specific agent participants are enrolled in the conversation.
	parts, err := p.store.ListParticipants(ctx, conv.ID)
	if err == nil && len(parts) > 0 {
		byID := make(map[string]AgentProfile, len(all))
		for _, a := range all {
			byID[a.ID] = a
		}
		enrolled := make([]AgentProfile, 0)
		for _, part := range parts {
			if part.SubjectType == "agent" && part.Status != "left" {
				if prof, ok := byID[part.SubjectID]; ok {
					enrolled = append(enrolled, prof)
				}
			}
		}
		if len(enrolled) > 0 {
			return enrolled, nil
		}
	}
	return all, nil
}

func buildOrchestrationStepPrompt(mode string, round int, stepRole string, agent AgentProfile, userContent string, prior []RoomAgentOutput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Room Mode: %s | Round: %d | Role: %s | Agent: %s (@%s)]\n", mode, round, stepRole, agent.Name, agent.Slug)
	if strings.TrimSpace(agent.PersonaMD) != "" {
		fmt.Fprintf(&b, "Persona: %s\n", strings.TrimSpace(agent.PersonaMD))
	}
	fmt.Fprintf(&b, "User Request: %s\n", userContent)
	if len(prior) > 0 {
		b.WriteString("\nPrior Agent Outputs:\n")
		for _, po := range prior {
			fmt.Fprintf(&b, "- [%s / @%s]: %s\n", po.StepRole, po.AgentSlug, po.ContentMD)
		}
	}
	return b.String()
}

// StopRoom cancels all active orchestration turns and in-flight headless runs for a conversation.
func (p *Plugin) StopRoom(ctx context.Context, convID, reason string) *StopRoomResult {
	start := time.Now()
	recs := p.rooms.stopConversation(convID)
	runsCanceled := p.cancelTrackedRuns(ctx, recs, reason)
	allStopped := waitRoomRecords(recs, 2500*time.Millisecond)
	p.publishEvent(convID, "room.stopped", 0, map[string]any{
		"conversation_id": convID,
		"cancelled_count": len(recs),
		"runs_cancelled":  runsCanceled,
		"reason":          defaultNonEmpty(reason, "emergency_stop"),
	})
	return &StopRoomResult{
		ConversationID: convID,
		CancelledCount: len(recs),
		RunsCancelled:  runsCanceled,
		ElapsedMs:      time.Since(start).Milliseconds(),
		AllStopped:     allStopped,
	}
}

// KillSwitchAll cancels all active orchestration turns and in-flight runs across an org.
func (p *Plugin) KillSwitchAll(ctx context.Context, orgID, reason string) *StopRoomResult {
	start := time.Now()
	recs := p.rooms.stopOrg(orgID)
	runsCanceled := p.cancelTrackedRuns(ctx, recs, defaultNonEmpty(reason, "org_kill_switch"))
	allStopped := waitRoomRecords(recs, 2500*time.Millisecond)
	return &StopRoomResult{
		CancelledCount: len(recs),
		RunsCancelled:  runsCanceled,
		ElapsedMs:      time.Since(start).Milliseconds(),
		AllStopped:     allStopped,
	}
}

func (p *Plugin) cancelTrackedRuns(ctx context.Context, recs []*activeRoomRun, reason string) int {
	ctrl, ok := p.headlessClient.(HeadlessRunController)
	if !ok {
		return 0
	}
	canceled := 0
	for _, r := range recs {
		for _, runID := range r.snapshotRunIDs() {
			if err := ctrl.CancelRun(ctx, runID, reason); err == nil {
				canceled++
			}
		}
	}
	return canceled
}

func waitRoomRecords(recs []*activeRoomRun, timeout time.Duration) bool {
	if len(recs) == 0 {
		return true
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for _, r := range recs {
		select {
		case <-r.done:
		case <-deadline.C:
			return false
		}
	}
	return true
}

// PromoteConversationKB builds a structured Knowledge Base document from selected conversation messages.
func (p *Plugin) PromoteConversationKB(ctx context.Context, principal extsdk.Principal, conversationID string, req PromoteKBRequest) (*PromoteKBResult, error) {
	conv, err := p.store.GetConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeConversationPost(ctx, principal, conv); err != nil {
		return nil, err
	}

	allMsgs, err := p.store.ListMessages(ctx, conv.ID, 200)
	if err != nil {
		return nil, err
	}
	wantSeqs := make(map[int64]struct{})
	if req.Seq > 0 {
		wantSeqs[req.Seq] = struct{}{}
	}
	for _, s := range req.Seqs {
		if s > 0 {
			wantSeqs[s] = struct{}{}
		}
	}

	selected := make([]Message, 0)
	for _, m := range allMsgs {
		if m.Status == "redacted" || m.DeletedAt != nil {
			continue
		}
		if len(wantSeqs) > 0 {
			if _, ok := wantSeqs[m.Seq]; ok {
				selected = append(selected, m)
			}
		} else if m.Pinned {
			selected = append(selected, m)
		}
	}
	if len(selected) == 0 && len(wantSeqs) == 0 {
		for _, m := range allMsgs {
			if m.Status != "redacted" && m.DeletedAt == nil {
				selected = append(selected, m)
			}
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("%w: no eligible messages found to promote", ErrNotFound)
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = conv.Title + " — Knowledge Summary"
	}
	sourceURI := ConversationURI(conv.SpaceSlug, conv.ID)

	var md strings.Builder
	fmt.Fprintf(&md, "# %s\n\n", title)
	fmt.Fprintf(&md, "- Source: `%s`\n", sourceURI)
	fmt.Fprintf(&md, "- Visibility: `%s`\n\n", conv.Visibility)

	items := make([]PromotedKBItem, 0, len(selected))
	for _, m := range selected {
		sender := defaultNonEmpty(m.SenderID, m.SenderType)
		excerpt := strings.TrimSpace(m.ContentMD)
		if len(excerpt) > 160 {
			excerpt = excerpt[:160] + "..."
		}
		items = append(items, PromotedKBItem{
			MessageID: m.ID,
			Seq:       m.Seq,
			Sender:    sender,
			Excerpt:   excerpt,
		})
		fmt.Fprintf(&md, "### #%d · %s (%s)\n\n%s\n\n", m.Seq, sender, m.SenderType, m.ContentMD)
	}

	res := &PromoteKBResult{
		ConversationID: conv.ID,
		SourceURI:      sourceURI,
		Title:          title,
		Count:          len(items),
		Promoted:       items,
		DocumentMD:     md.String(),
	}
	p.publishEvent(conv.ID, "conversation.promoted_kb", conv.LastSeq, map[string]any{
		"conversation_id": conv.ID,
		"count":           res.Count,
		"source_uri":      sourceURI,
	})
	return res, nil
}

// CompactConversation summarizes older messages into conversation.summary_text.
func (p *Plugin) CompactConversation(ctx context.Context, principal extsdk.Principal, conversationID string, keepRecent int) (*CompactionResult, error) {
	conv, err := p.store.GetConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeConversationManage(ctx, principal, conv); err != nil {
		return nil, err
	}
	if keepRecent <= 0 {
		keepRecent = 10
	}
	msgs, err := p.store.ListMessages(ctx, conv.ID, 200)
	if err != nil {
		return nil, err
	}
	if len(msgs) <= keepRecent {
		return &CompactionResult{
			ConversationID:    conv.ID,
			CompactedMessages: 0,
			KeptMessages:      len(msgs),
			SummaryText:       conv.SummaryText,
		}, nil
	}
	toCompact := msgs[:len(msgs)-keepRecent]
	var b strings.Builder
	if strings.TrimSpace(conv.SummaryText) != "" {
		b.WriteString(strings.TrimSpace(conv.SummaryText))
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Compacted %d messages (seq %d..%d):\n", len(toCompact), toCompact[0].Seq, toCompact[len(toCompact)-1].Seq)
	for _, m := range toCompact {
		if m.Status == "redacted" {
			continue
		}
		line := strings.ReplaceAll(strings.TrimSpace(m.ContentMD), "\n", " ")
		if len(line) > 120 {
			line = line[:120] + "..."
		}
		fmt.Fprintf(&b, "- [#%d %s] %s\n", m.Seq, defaultNonEmpty(m.SenderID, m.SenderType), line)
	}
	summary := b.String()
	if _, err := p.store.UpdateConversationSummary(ctx, conv.ID, summary); err != nil {
		return nil, err
	}
	p.publishEvent(conv.ID, "conversation.compacted", conv.LastSeq, map[string]any{
		"conversation_id":    conv.ID,
		"compacted_messages": len(toCompact),
		"kept_messages":      keepRecent,
	})
	return &CompactionResult{
		ConversationID:    conv.ID,
		CompactedMessages: len(toCompact),
		KeptMessages:      keepRecent,
		SummaryText:       summary,
	}, nil
}

// ImportHistory parses json / markdown / slack_json history and appends messages idempotently.
func (p *Plugin) ImportHistory(ctx context.Context, principal extsdk.Principal, req ImportHistoryRequest) (*ImportHistoryResult, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	if len(req.Content)+len(req.Messages) > MaxImportPayloadBytes {
		return nil, ErrPayloadTooLarge
	}

	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		if len(req.Messages) > 0 {
			format = "json"
		} else {
			format = "markdown"
		}
	}

	type importedItem struct {
		ExternalID string `json:"external_message_id"`
		Sender     string `json:"sender"`
		User       string `json:"user"`
		Content    string `json:"content"`
		Text       string `json:"text"`
		TS         string `json:"ts"`
	}

	var items []importedItem
	switch format {
	case "json", "slack_json":
		raw := req.Messages
		if len(raw) == 0 && strings.TrimSpace(req.Content) != "" {
			raw = json.RawMessage(req.Content)
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("%w: invalid %s import payload: %v", ErrInvalidInput, format, err)
		}
	case "markdown", "md":
		lines := strings.Split(strings.ReplaceAll(req.Content, "\r\n", "\n"), "\n")
		for idx, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			sender := "import"
			body := line
			if strings.HasPrefix(line, "**") {
				if end := strings.Index(line[2:], "**"); end > 0 {
					sender = strings.TrimSpace(line[2 : 2+end])
					body = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[2+end+2:]), ":"))
				}
			} else if colon := strings.Index(line, ":"); colon > 0 && colon < 32 && !strings.Contains(line[:colon], " ") {
				sender = strings.TrimSpace(line[:colon])
				body = strings.TrimSpace(line[colon+1:])
			}
			if body != "" {
				items = append(items, importedItem{
					ExternalID: fmt.Sprintf("md-line-%d", idx+1),
					Sender:     sender,
					Content:    body,
				})
			}
		}
	default:
		return nil, fmt.Errorf("%w: unsupported import format %q (supported: json, markdown, slack_json)", ErrInvalidInput, req.Format)
	}

	if len(items) == 0 {
		return nil, fmt.Errorf("%w: no messages found in import payload", ErrInvalidInput)
	}
	if len(items) > MaxImportMessages {
		return nil, ErrPayloadTooLarge
	}

	var conv *Conversation
	var err error
	if strings.TrimSpace(req.ConversationID) != "" {
		conv, err = p.store.GetConversation(ctx, req.ConversationID)
		if err != nil {
			return nil, err
		}
		if err := p.authorizeConversationManage(ctx, principal, conv); err != nil {
			return nil, err
		}
	} else {
		if strings.TrimSpace(principal.OrgID) == "" {
			return nil, ErrForbidden
		}
		spaceSlug := strings.TrimSpace(req.SpaceSlug)
		if spaceSlug == "" {
			spaceSlug = strings.TrimSpace(principal.SpaceSlug)
		}
		if err := authorizeSpace(principal, req.SpaceID, spaceSlug, true); err != nil {
			return nil, err
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = "Imported Conversation"
		}
		conv, err = p.store.CreateConversation(ctx, Conversation{
			OrgID:        principal.OrgID,
			SpaceID:      req.SpaceID,
			SpaceSlug:    spaceSlug,
			Title:        title,
			Kind:         defaultNonEmpty(req.Kind, "group"),
			Visibility:   defaultNonEmpty(req.Visibility, "private"),
			Origin:       "import",
			SourceDriver: defaultNonEmpty(req.SourceDriver, format),
			OwnerID:      principal.UserID,
		}, nil)
		if err != nil {
			return nil, err
		}
	}

	imported, skipped := 0, 0
	for i, it := range items {
		content := strings.TrimSpace(defaultNonEmpty(it.Content, it.Text))
		if content == "" {
			skipped++
			continue
		}
		extID := strings.TrimSpace(defaultNonEmpty(it.ExternalID, it.TS))
		if extID == "" {
			extID = fmt.Sprintf("imp-%s-%d", format, i+1)
		}
		if exists, _ := p.store.HasExternalMessage(ctx, conv.ID, extID); exists {
			skipped++
			continue
		}
		sender := defaultNonEmpty(it.Sender, it.User, "imported")
		msg, err := p.store.AppendMessage(ctx, Message{
			ConversationID:    conv.ID,
			ExternalMessageID: extID,
			Direction:         "inbound",
			SenderType:        "contact",
			SenderID:          sender,
			MessageKind:       "text",
			ContentMD:         content,
			Status:            "complete",
		})
		if err != nil {
			return nil, err
		}
		imported++
		p.publishEvent(conv.ID, "message.created", msg.Seq, msg)
	}

	// Refresh conversation last_seq
	if latest, err := p.store.GetConversation(ctx, conv.ID); err == nil {
		conv = latest
	}
	return &ImportHistoryResult{
		Conversation: conv,
		Format:       format,
		Imported:     imported,
		Skipped:      skipped,
	}, nil
}

func defaultNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// Unused import safeguard for sort (used in deterministic agent ordering if needed).
var _ = sort.Slice
