package hubchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-hub-chat.
	SchemaName = "app_workspace_hub_chat"

	// DSARRedactedMessageText replaces message content on GDPR Right to Erasure.
	DSARRedactedMessageText = "[redacted per DSAR request]"
)

var (
	ErrNotFound           = errors.New("workspace-hub-chat: resource not found")
	ErrInvalidInput       = errors.New("workspace-hub-chat: invalid input")
	ErrForbidden          = errors.New("workspace-hub-chat: access denied")
	ErrConflict           = errors.New("workspace-hub-chat: conflict")
	ErrArchived           = fmt.Errorf("%w: conversation is archived", ErrConflict)
	ErrRoomStopped        = fmt.Errorf("%w: room execution stopped", ErrConflict)
	ErrLoopCircuitTripped = errors.New("workspace-hub-chat: agent loop circuit breaker tripped")
	ErrPayloadTooLarge    = errors.New("workspace-hub-chat: payload too large")
)

// RoomPolicy configures orchestration caps for multi-agent rooms.
type RoomPolicy struct {
	MaxAgentsPerTurn         int  `json:"max_agents_per_turn,omitempty"`
	MaxRounds                int  `json:"max_rounds,omitempty"`
	ContextBudgetTokens      int  `json:"context_budget_tokens,omitempty"`
	AutoSummary              bool `json:"auto_summary,omitempty"`
	MaxConsecutiveAgentTurns int  `json:"max_consecutive_agent_turns,omitempty"`
}

// Normalize returns a copy of RoomPolicy with safe defaults and hard upper bounds.
func (p RoomPolicy) Normalize() RoomPolicy {
	out := p
	if out.MaxAgentsPerTurn <= 0 {
		out.MaxAgentsPerTurn = 4
	}
	if out.MaxAgentsPerTurn > 12 {
		out.MaxAgentsPerTurn = 12
	}
	if out.MaxRounds <= 0 {
		out.MaxRounds = 3
	}
	if out.MaxRounds > 6 {
		out.MaxRounds = 6
	}
	if out.ContextBudgetTokens <= 0 {
		out.ContextBudgetTokens = 24000
	}
	if out.MaxConsecutiveAgentTurns <= 0 {
		out.MaxConsecutiveAgentTurns = 6
	}
	if out.MaxConsecutiveAgentTurns > 20 {
		out.MaxConsecutiveAgentTurns = 20
	}
	return out
}

// ConversationGroup organizes sidebar channels in a space.
type ConversationGroup struct {
	ID               string    `json:"id"`
	OrgID            string    `json:"org_id"`
	SpaceID          string    `json:"space_id"`
	SpaceSlug        string    `json:"space_slug"`
	Slug             string    `json:"slug"`
	Name             string    `json:"name"`
	SortOrder        int       `json:"sort_order"`
	CollapsedDefault bool      `json:"collapsed_default"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// UpdateGroupInput updates mutable fields on a ConversationGroup.
type UpdateGroupInput struct {
	Name             *string `json:"name,omitempty"`
	SortOrder        *int    `json:"sort_order,omitempty"`
	CollapsedDefault *bool   `json:"collapsed_default,omitempty"`
}

// Conversation represents a DM, group, channel, or multi-agent room.
type Conversation struct {
	ID               string     `json:"id"`
	OrgID            string     `json:"org_id"`
	SpaceID          string     `json:"space_id"`
	SpaceSlug        string     `json:"space_slug"`
	GroupID          string     `json:"group_id,omitempty"`
	Origin           string     `json:"origin,omitempty"`
	SourceDriver     string     `json:"source_driver,omitempty"`
	Slug             string     `json:"slug"`
	Title            string     `json:"title"`
	Topic            string     `json:"topic,omitempty"`
	DescriptionMD    string     `json:"description_md,omitempty"`
	Icon             string     `json:"icon,omitempty"`
	Kind             string     `json:"kind"`       // "dm" | "group" | "panel" | "war_room" | "channel"
	Mode             string     `json:"mode"`       // "direct" | "mention" | "round_robin" | "moderator" | "parallel_synthesis" | "debate" | "relay"
	Visibility       string     `json:"visibility"` // "private" | "space"
	PostingPolicy    string     `json:"posting_policy"`
	Status           string     `json:"status"`
	OwnerID          string     `json:"owner_id,omitempty"`
	Pinned           bool       `json:"pinned"`
	Policy           RoomPolicy `json:"policy"`
	MemoryMD         string     `json:"memory_md,omitempty"`
	MemoryVersion    int        `json:"memory_version,omitempty"`
	SummaryText      string     `json:"summary_text,omitempty"`
	PinnedMessageIDs []int64    `json:"pinned_message_ids,omitempty"`
	LastSeq          int64      `json:"last_seq"`
	LastMessageAt    *time.Time `json:"last_message_at,omitempty"`
	ArchivedAt       *time.Time `json:"archived_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// UpdateConversationInput updates mutable fields on a Conversation.
type UpdateConversationInput struct {
	Title         *string     `json:"title,omitempty"`
	Topic         *string     `json:"topic,omitempty"`
	DescriptionMD *string     `json:"description_md,omitempty"`
	Icon          *string     `json:"icon,omitempty"`
	GroupID       *string     `json:"group_id,omitempty"`
	Mode          *string     `json:"mode,omitempty"`
	Visibility    *string     `json:"visibility,omitempty"`
	PostingPolicy *string     `json:"posting_policy,omitempty"`
	Status        *string     `json:"status,omitempty"`
	Pinned        *bool       `json:"pinned,omitempty"`
	Policy        *RoomPolicy `json:"policy,omitempty"`
}

// Participant represents a user, agent, or contact in a conversation.
type Participant struct {
	ID                string    `json:"id"`
	ConversationID    string    `json:"conversation_id"`
	SubjectType       string    `json:"subject_type"` // "user" | "agent" | "contact"
	SubjectID         string    `json:"subject_id"`
	Role              string    `json:"role"`
	Status            string    `json:"status"`
	NotificationLevel string    `json:"notification_level"`
	DisplayName       string    `json:"display_name,omitempty"`
	LastReadSeq       int64     `json:"last_read_seq"`
	JoinedAt          time.Time `json:"joined_at"`
}

// UpdateParticipantInput updates role/status/notification settings for a participant.
type UpdateParticipantInput struct {
	Role              *string `json:"role,omitempty"`
	Status            *string `json:"status,omitempty"`
	NotificationLevel *string `json:"notification_level,omitempty"`
	DisplayName       *string `json:"display_name,omitempty"`
}

// Message represents an append-only message row; RunID is a soft reference to core Headless Agent Run API.
type Message struct {
	ID                 int64               `json:"id"`
	ConversationID     string              `json:"conversation_id"`
	Seq                int64               `json:"seq"`
	ExternalMessageID  string              `json:"external_message_id,omitempty"`
	Direction          string              `json:"direction,omitempty"`
	SenderType         string              `json:"sender_type"` // "user" | "agent" | "contact" | "system"
	SenderID           string              `json:"sender_id,omitempty"`
	MessageKind        string              `json:"message_kind"`
	ContentMD          string              `json:"content_md"`
	Mentions           []string            `json:"mentions,omitempty"`
	Refs               []any               `json:"refs,omitempty"`
	Citations          []any               `json:"citations,omitempty"`
	Reactions          map[string][]string `json:"reactions,omitempty"`
	ToolMeta           map[string]any      `json:"tool_meta,omitempty"`
	TokenUsage         map[string]any      `json:"token_usage,omitempty"`
	RunID              string              `json:"run_id,omitempty"` // Soft UUID only, zero FK to host agent_runs
	Status             string              `json:"status"`           // "streaming" | "complete" | "failed" | "redacted"
	Error              string              `json:"error,omitempty"`
	Pinned             bool                `json:"pinned,omitempty"`
	ParentMessageID    int64               `json:"parent_message_id,omitempty"`
	BroadcastToChannel bool                `json:"broadcast_to_channel,omitempty"`
	ReplyCount         int                 `json:"reply_count,omitempty"`
	LastReplyAt        *time.Time          `json:"last_reply_at,omitempty"`
	LastReplySeq       int64               `json:"last_reply_seq,omitempty"`
	ThreadStatus       string              `json:"thread_status,omitempty"`
	ThreadTitle        string              `json:"thread_title,omitempty"`
	ThreadSummary      string              `json:"thread_summary,omitempty"`
	SentAt             time.Time           `json:"sent_at"`
	EditedAt           *time.Time          `json:"edited_at,omitempty"`
	DeletedAt          *time.Time          `json:"deleted_at,omitempty"`
	CompletedAt        *time.Time          `json:"completed_at,omitempty"`
	RedactedAt         *time.Time          `json:"redacted_at,omitempty"`
}

// MessageListFilter supports cursor-based and thread-scoped message pagination.
type MessageListFilter struct {
	AfterSeq        int64
	BeforeSeq       int64
	ParentMessageID int64
	TopLevelOnly    bool
	PinnedOnly      bool
	Limit           int
}

// ThreadMetaUpdate updates thread metadata on a root message.
type ThreadMetaUpdate struct {
	ThreadStatus  *string `json:"thread_status,omitempty"`
	ThreadTitle   *string `json:"thread_title,omitempty"`
	ThreadSummary *string `json:"thread_summary,omitempty"`
}

// ThreadReadCursor tracks per-user thread read state.
type ThreadReadCursor struct {
	ConversationID string    `json:"conversation_id"`
	RootMessageID  int64     `json:"root_message_id"`
	UserID         string    `json:"user_id"`
	LastReadSeq    int64     `json:"last_read_seq"`
	Following      bool      `json:"following"`
	Muted          bool      `json:"muted"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// UnreadSummaryItem reports unread counts for a single conversation.
type UnreadSummaryItem struct {
	ConversationID string `json:"conversation_id"`
	SpaceSlug      string `json:"space_slug"`
	Title          string `json:"title"`
	LastSeq        int64  `json:"last_seq"`
	LastReadSeq    int64  `json:"last_read_seq"`
	UnreadCount    int64  `json:"unread_count"`
}

// UnreadSummary aggregates unread counts across visible conversations for a user.
type UnreadSummary struct {
	TotalUnread   int64               `json:"total_unread"`
	Conversations []UnreadSummaryItem `json:"conversations"`
}

// AgentProfile represents an agent persona & engine profile in app_workspace_hub_chat.agent_profiles.
type AgentProfile struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"org_id"`
	SpaceID       string         `json:"space_id,omitempty"`
	SpaceSlug     string         `json:"space_slug,omitempty"`
	Slug          string         `json:"slug"`
	Name          string         `json:"name"`
	Kind          string         `json:"kind"`
	Engine        string         `json:"engine"`
	ModelAlias    string         `json:"model_alias,omitempty"`
	BillingMode   string         `json:"billing_mode"`
	PersonaMD     string         `json:"persona_md,omitempty"`
	AvatarRef     string         `json:"avatar_ref,omitempty"`
	Capabilities  map[string]any `json:"capabilities,omitempty"`
	ToolScope     map[string]any `json:"tool_scope,omitempty"`
	DefaultPolicy map[string]any `json:"default_policy,omitempty"`
	NodeSelector  map[string]any `json:"node_selector,omitempty"`
	Status        string         `json:"status"`
	CreatedBy     string         `json:"created_by,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// ConversationSearchFilter scopes conversation search with SQL-level authorization pushdown.
type ConversationSearchFilter struct {
	Query            string
	OrgID            string
	UserID           string
	SpaceSlugs       []string
	AllowedSpaceKeys []string
	RestrictSpaces   bool
	IsOrgAdmin       bool
	Limit            int
}

// CompactionResult summarizes a conversation compaction run.
type CompactionResult struct {
	ConversationID    string `json:"conversation_id"`
	CompactedMessages int    `json:"compacted_messages"`
	KeptMessages      int    `json:"kept_messages"`
	SummaryText       string `json:"summary_text"`
}

// DSARExportData holds all hub-chat data belonging to a user for GDPR portability.
type DSARExportData struct {
	OrgID         string         `json:"org_id"`
	UserID        string         `json:"user_id"`
	ExportedAt    time.Time      `json:"exported_at"`
	Conversations []Conversation `json:"conversations"`
	Messages      []Message      `json:"messages"`
}

// DSAREraseResult reports the counts affected by GDPR Right to Erasure.
type DSAREraseResult struct {
	OrgID                  string    `json:"org_id"`
	UserID                 string    `json:"user_id"`
	MessagesRedacted       int64     `json:"messages_redacted"`
	ParticipantsAnonymized int64     `json:"participants_anonymized"`
	ErasedAt               time.Time `json:"erased_at"`
}

// Store defines the persistence contract for workspace-hub-chat.
type Store interface {
	// Groups
	CreateGroup(ctx context.Context, g ConversationGroup) (*ConversationGroup, error)
	GetGroup(ctx context.Context, id string) (*ConversationGroup, error)
	ListGroups(ctx context.Context, spaceSlug string) ([]ConversationGroup, error)
	UpdateGroup(ctx context.Context, id string, in UpdateGroupInput) (*ConversationGroup, error)
	DeleteGroup(ctx context.Context, id string) error

	// Conversations
	CreateConversation(ctx context.Context, c Conversation, initialParticipants []Participant) (*Conversation, error)
	GetConversation(ctx context.Context, id string) (*Conversation, error)
	ListConversations(ctx context.Context, spaceSlug string) ([]Conversation, error)
	UpdateConversation(ctx context.Context, id string, in UpdateConversationInput) (*Conversation, error)
	UpdateConversationMemory(ctx context.Context, id, memoryMD string) (*Conversation, error)
	UpdateConversationSummary(ctx context.Context, id, summaryText string) (*Conversation, error)
	DeleteConversation(ctx context.Context, id string) error

	// Participants
	ListParticipants(ctx context.Context, conversationID string) ([]Participant, error)
	GetParticipant(ctx context.Context, conversationID, subjectType, subjectID string) (*Participant, error)
	UpsertParticipant(ctx context.Context, p Participant) (*Participant, error)
	UpdateParticipant(ctx context.Context, conversationID, participantID string, in UpdateParticipantInput) (*Participant, error)
	RemoveParticipant(ctx context.Context, conversationID, participantID string) error
	IsParticipant(ctx context.Context, conversationID, userID string) (bool, error)

	// Messages & Threads
	AppendMessage(ctx context.Context, msg Message) (*Message, error)
	GetMessage(ctx context.Context, conversationID string, msgID int64) (*Message, error)
	ListMessages(ctx context.Context, conversationID string, limit int) ([]Message, error)
	ListMessagesPage(ctx context.Context, conversationID string, filter MessageListFilter) ([]Message, error)
	EditMessage(ctx context.Context, conversationID string, msgID int64, contentMD string) (*Message, error)
	RetractMessage(ctx context.Context, conversationID string, msgID int64) (*Message, error)
	ToggleReaction(ctx context.Context, conversationID string, msgID int64, emoji, userID string) (*Message, error)
	SetMessagePinned(ctx context.Context, conversationID string, msgID int64, pinned bool) (*Message, error)
	UpdateThreadMeta(ctx context.Context, conversationID string, rootMsgID int64, in ThreadMetaUpdate) (*Message, error)
	CompleteRunMessage(ctx context.Context, runID, contentMD, status, errMsg string) (*Message, error)
	HasExternalMessage(ctx context.Context, conversationID, externalMessageID string) (bool, error)

	// Read cursors & unread summary
	MarkRead(ctx context.Context, conversationID, userID string, lastReadSeq int64, rootMessageID int64) (unreadCount int64, err error)
	GetUnreadCount(ctx context.Context, conversationID, userID string) (int64, error)
	UnreadSummary(ctx context.Context, orgID, userID, spaceSlug string) (*UnreadSummary, error)

	// Agent Profiles (strictly org-scoped)
	UpsertAgentProfile(ctx context.Context, prof AgentProfile) (*AgentProfile, error)
	GetAgentProfileByID(ctx context.Context, orgID, id string) (*AgentProfile, error)
	GetAgentProfileBySlug(ctx context.Context, orgID, slug string) (*AgentProfile, error)
	ListAgentProfiles(ctx context.Context, orgID, spaceSlug string) ([]AgentProfile, error)
	DeleteAgentProfile(ctx context.Context, orgID, id string) error

	// Search, DSAR, Lifecycle
	SearchConversations(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Conversation, error)
	SearchConversationsAuthorized(ctx context.Context, filter ConversationSearchFilter) ([]Conversation, error)
	ExportUserDSAR(ctx context.Context, orgID, userID string) (*DSARExportData, error)
	EraseUserDSAR(ctx context.Context, orgID, userID string) (*DSAREraseResult, error)
	DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error)
	Ping(ctx context.Context) error
	Close()
}

// MemoryStore is a concurrency-safe in-memory Store for tests and local runs.
type MemoryStore struct {
	mu            sync.RWMutex
	nextMsgID     int64
	groups        map[string]ConversationGroup
	conversations map[string]Conversation
	participants  map[string]map[string]Participant // convID -> subjectType:subjectID
	messages      map[string][]Message              // convID -> ordered messages
	threadReads   map[string]ThreadReadCursor       // convID:rootID:userID
	agents        map[string]AgentProfile           // id -> profile
}

// NewMemoryStore initializes a new MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		groups:        make(map[string]ConversationGroup),
		conversations: make(map[string]Conversation),
		participants:  make(map[string]map[string]Participant),
		messages:      make(map[string][]Message),
		threadReads:   make(map[string]ThreadReadCursor),
		agents:        make(map[string]AgentProfile),
	}
}

func (m *MemoryStore) CreateGroup(_ context.Context, g ConversationGroup) (*ConversationGroup, error) {
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return nil, fmt.Errorf("%w: group name is required", ErrInvalidInput)
	}
	if g.ID == "" {
		g.ID = suitekit.NewUUID()
	}
	if g.Slug == "" {
		g.Slug = slugify(g.Name) + "-" + g.ID[:6]
	}
	now := time.Now().UTC()
	g.CreatedAt = now
	g.UpdatedAt = now
	m.mu.Lock()
	if _, exists := m.groups[g.ID]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: group id %s already exists", ErrConflict, g.ID)
	}
	m.groups[g.ID] = g
	m.mu.Unlock()
	cp := g
	return &cp, nil
}

func (m *MemoryStore) GetGroup(_ context.Context, id string) (*ConversationGroup, error) {
	m.mu.RLock()
	g, ok := m.groups[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := g
	return &cp, nil
}

func (m *MemoryStore) ListGroups(_ context.Context, spaceSlug string) ([]ConversationGroup, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ConversationGroup, 0, len(m.groups))
	for _, g := range m.groups {
		if spaceSlug != "" && g.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateGroup(_ context.Context, id string, in UpdateGroupInput) (*ConversationGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.groups[id]
	if !ok {
		return nil, ErrNotFound
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: group name cannot be empty", ErrInvalidInput)
		}
		g.Name = name
	}
	if in.SortOrder != nil {
		g.SortOrder = *in.SortOrder
	}
	if in.CollapsedDefault != nil {
		g.CollapsedDefault = *in.CollapsedDefault
	}
	g.UpdatedAt = time.Now().UTC()
	m.groups[id] = g
	cp := g
	return &cp, nil
}

func (m *MemoryStore) DeleteGroup(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.groups[id]; !ok {
		return ErrNotFound
	}
	delete(m.groups, id)
	for cid, c := range m.conversations {
		if c.GroupID == id {
			c.GroupID = ""
			m.conversations[cid] = c
		}
	}
	return nil
}

func (m *MemoryStore) CreateConversation(_ context.Context, c Conversation, initialParticipants []Participant) (*Conversation, error) {
	c.Title = strings.TrimSpace(c.Title)
	if c.Title == "" {
		c.Title = "New Conversation"
	}
	now := time.Now().UTC()
	if c.ID == "" {
		c.ID = suitekit.NewUUID()
	}
	if c.Slug == "" {
		c.Slug = slugify(c.Title) + "-" + c.ID[:6]
	}
	if c.Origin == "" {
		c.Origin = "native"
	}
	if c.SourceDriver == "" {
		c.SourceDriver = "fdbase"
	}
	if c.Kind == "" {
		c.Kind = "dm"
	}
	if c.Mode == "" {
		c.Mode = "direct"
	}
	if c.Visibility == "" {
		if c.Kind == "channel" {
			c.Visibility = "space"
		} else {
			c.Visibility = "private"
		}
	}
	if c.PostingPolicy == "" {
		c.PostingPolicy = "everyone"
	}
	if c.Status == "" {
		c.Status = "active"
	}
	c.Policy = c.Policy.Normalize()
	c.CreatedAt = now
	c.UpdatedAt = now

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.conversations[c.ID]; exists {
		return nil, fmt.Errorf("%w: conversation id %s already exists", ErrConflict, c.ID)
	}
	m.conversations[c.ID] = c
	m.participants[c.ID] = make(map[string]Participant)
	if c.OwnerID != "" {
		m.participants[c.ID]["user:"+c.OwnerID] = Participant{
			ID:                suitekit.NewUUID(),
			ConversationID:    c.ID,
			SubjectType:       "user",
			SubjectID:         c.OwnerID,
			Role:              "owner",
			Status:            "active",
			NotificationLevel: "all",
			JoinedAt:          now,
		}
	}
	for _, p := range initialParticipants {
		if p.SubjectID == "" {
			continue
		}
		if p.SubjectType == "" {
			p.SubjectType = "user"
		}
		if p.ID == "" {
			p.ID = suitekit.NewUUID()
		}
		if p.Role == "" {
			p.Role = "member"
		}
		if p.Status == "" {
			p.Status = "active"
		}
		if p.NotificationLevel == "" {
			p.NotificationLevel = "all"
		}
		p.ConversationID = c.ID
		p.JoinedAt = now
		m.participants[c.ID][p.SubjectType+":"+p.SubjectID] = p
	}
	cp := cloneConversation(c)
	return &cp, nil
}

func (m *MemoryStore) GetConversation(_ context.Context, id string) (*Conversation, error) {
	m.mu.RLock()
	c, ok := m.conversations[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneConversation(c)
	return &cp, nil
}

func (m *MemoryStore) ListConversations(_ context.Context, spaceSlug string) ([]Conversation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Conversation, 0, len(m.conversations))
	for _, c := range m.conversations {
		if spaceSlug != "" && c.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, cloneConversation(c))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateConversation(_ context.Context, id string, in UpdateConversationInput) (*Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conversations[id]
	if !ok {
		return nil, ErrNotFound
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			return nil, fmt.Errorf("%w: title cannot be empty", ErrInvalidInput)
		}
		c.Title = t
	}
	if in.Topic != nil {
		c.Topic = strings.TrimSpace(*in.Topic)
	}
	if in.DescriptionMD != nil {
		c.DescriptionMD = *in.DescriptionMD
	}
	if in.Icon != nil {
		c.Icon = strings.TrimSpace(*in.Icon)
	}
	if in.GroupID != nil {
		c.GroupID = strings.TrimSpace(*in.GroupID)
	}
	if in.Mode != nil {
		mode := strings.ToLower(strings.TrimSpace(*in.Mode))
		if !isValidConversationMode(mode) {
			return nil, fmt.Errorf("%w: invalid mode %q", ErrInvalidInput, *in.Mode)
		}
		c.Mode = mode
	}
	if in.Visibility != nil {
		vis := strings.ToLower(strings.TrimSpace(*in.Visibility))
		if vis != "private" && vis != "space" {
			return nil, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, *in.Visibility)
		}
		c.Visibility = vis
	}
	if in.PostingPolicy != nil {
		pp := strings.ToLower(strings.TrimSpace(*in.PostingPolicy))
		if pp != "everyone" && pp != "moderators_only" {
			return nil, fmt.Errorf("%w: invalid posting_policy %q", ErrInvalidInput, *in.PostingPolicy)
		}
		c.PostingPolicy = pp
	}
	if in.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*in.Status))
		if st != "active" && st != "paused" && st != "archived" {
			return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, *in.Status)
		}
		c.Status = st
		if st == "archived" {
			now := time.Now().UTC()
			c.ArchivedAt = &now
		} else {
			c.ArchivedAt = nil
		}
	}
	if in.Pinned != nil {
		c.Pinned = *in.Pinned
	}
	if in.Policy != nil {
		c.Policy = in.Policy.Normalize()
	}
	c.UpdatedAt = time.Now().UTC()
	m.conversations[id] = c
	cp := cloneConversation(c)
	return &cp, nil
}

func (m *MemoryStore) UpdateConversationMemory(_ context.Context, id, memoryMD string) (*Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conversations[id]
	if !ok {
		return nil, ErrNotFound
	}
	c.MemoryMD = memoryMD
	c.MemoryVersion++
	c.UpdatedAt = time.Now().UTC()
	m.conversations[id] = c
	cp := cloneConversation(c)
	return &cp, nil
}

func (m *MemoryStore) UpdateConversationSummary(_ context.Context, id, summaryText string) (*Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conversations[id]
	if !ok {
		return nil, ErrNotFound
	}
	c.SummaryText = summaryText
	c.UpdatedAt = time.Now().UTC()
	m.conversations[id] = c
	cp := cloneConversation(c)
	return &cp, nil
}

func (m *MemoryStore) DeleteConversation(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.conversations[id]; !ok {
		return ErrNotFound
	}
	delete(m.conversations, id)
	delete(m.participants, id)
	delete(m.messages, id)
	for k := range m.threadReads {
		if strings.HasPrefix(k, id+":") {
			delete(m.threadReads, k)
		}
	}
	return nil
}

func (m *MemoryStore) ListParticipants(_ context.Context, conversationID string) ([]Participant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.conversations[conversationID]; !ok {
		return nil, ErrNotFound
	}
	pmap := m.participants[conversationID]
	out := make([]Participant, 0, len(pmap))
	for _, p := range pmap {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JoinedAt.Before(out[j].JoinedAt) })
	return out, nil
}

func (m *MemoryStore) GetParticipant(_ context.Context, conversationID, subjectType, subjectID string) (*Participant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.conversations[conversationID]; !ok {
		return nil, ErrNotFound
	}
	p, ok := m.participants[conversationID][subjectType+":"+subjectID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := p
	return &cp, nil
}

func normalizeParticipantFields(p *Participant) error {
	p.SubjectType = strings.ToLower(strings.TrimSpace(p.SubjectType))
	if p.SubjectType == "" {
		p.SubjectType = "user"
	}
	if p.SubjectType != "user" && p.SubjectType != "agent" && p.SubjectType != "contact" {
		return fmt.Errorf("%w: invalid subject_type %q", ErrInvalidInput, p.SubjectType)
	}
	p.Role = strings.ToLower(strings.TrimSpace(p.Role))
	if p.Role == "" {
		p.Role = "member"
	}
	if p.Role != "owner" && p.Role != "moderator" && p.Role != "member" && p.Role != "observer" {
		return fmt.Errorf("%w: invalid participant role %q", ErrInvalidInput, p.Role)
	}
	p.Status = strings.ToLower(strings.TrimSpace(p.Status))
	if p.Status == "" {
		p.Status = "active"
	}
	if p.Status != "active" && p.Status != "muted" && p.Status != "left" {
		return fmt.Errorf("%w: invalid participant status %q", ErrInvalidInput, p.Status)
	}
	p.NotificationLevel = strings.ToLower(strings.TrimSpace(p.NotificationLevel))
	if p.NotificationLevel == "" {
		p.NotificationLevel = "all"
	}
	if p.NotificationLevel != "all" && p.NotificationLevel != "mentions" && p.NotificationLevel != "muted" {
		return fmt.Errorf("%w: invalid notification_level %q", ErrInvalidInput, p.NotificationLevel)
	}
	return nil
}

func (m *MemoryStore) UpsertParticipant(_ context.Context, p Participant) (*Participant, error) {
	if p.ConversationID == "" || p.SubjectID == "" {
		return nil, fmt.Errorf("%w: conversation_id and subject_id are required", ErrInvalidInput)
	}
	if err := normalizeParticipantFields(&p); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.conversations[p.ConversationID]; !ok {
		return nil, ErrNotFound
	}
	if m.participants[p.ConversationID] == nil {
		m.participants[p.ConversationID] = make(map[string]Participant)
	}
	key := p.SubjectType + ":" + p.SubjectID
	if existing, ok := m.participants[p.ConversationID][key]; ok {
		p.ID = existing.ID
		p.JoinedAt = existing.JoinedAt
		if p.LastReadSeq == 0 {
			p.LastReadSeq = existing.LastReadSeq
		}
		if p.DisplayName == "" {
			p.DisplayName = existing.DisplayName
		}
	} else {
		p.ID = suitekit.NewUUID()
		p.JoinedAt = time.Now().UTC()
	}
	m.participants[p.ConversationID][key] = p
	cp := p
	return &cp, nil
}

func (m *MemoryStore) UpdateParticipant(_ context.Context, conversationID, participantID string, in UpdateParticipantInput) (*Participant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pmap, ok := m.participants[conversationID]
	if !ok {
		return nil, ErrNotFound
	}
	for k, p := range pmap {
		if p.ID == participantID || p.SubjectID == participantID {
			if in.Role != nil {
				r := strings.ToLower(strings.TrimSpace(*in.Role))
				if r != "owner" && r != "moderator" && r != "member" && r != "observer" {
					return nil, fmt.Errorf("%w: invalid participant role %q", ErrInvalidInput, *in.Role)
				}
				p.Role = r
			}
			if in.Status != nil {
				st := strings.ToLower(strings.TrimSpace(*in.Status))
				if st != "active" && st != "muted" && st != "left" {
					return nil, fmt.Errorf("%w: invalid participant status %q", ErrInvalidInput, *in.Status)
				}
				p.Status = st
			}
			if in.NotificationLevel != nil {
				nl := strings.ToLower(strings.TrimSpace(*in.NotificationLevel))
				if nl != "all" && nl != "mentions" && nl != "muted" {
					return nil, fmt.Errorf("%w: invalid notification_level %q", ErrInvalidInput, *in.NotificationLevel)
				}
				p.NotificationLevel = nl
			}
			if in.DisplayName != nil {
				p.DisplayName = strings.TrimSpace(*in.DisplayName)
			}
			pmap[k] = p
			cp := p
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) RemoveParticipant(_ context.Context, conversationID, participantID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pmap, ok := m.participants[conversationID]
	if !ok {
		return ErrNotFound
	}
	for k, p := range pmap {
		if p.ID == participantID || p.SubjectID == participantID {
			p.Status = "left"
			pmap[k] = p
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryStore) IsParticipant(_ context.Context, conversationID, userID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.conversations[conversationID]
	if !ok {
		return false, ErrNotFound
	}
	if userID != "" && c.OwnerID == userID {
		return true, nil
	}
	p, ok := m.participants[conversationID]["user:"+userID]
	return ok && p.Status != "left", nil
}

func (m *MemoryStore) AppendMessage(_ context.Context, msg Message) (*Message, error) {
	if msg.ConversationID == "" {
		return nil, fmt.Errorf("%w: conversation_id is required", ErrInvalidInput)
	}
	if msg.SenderType == "" {
		msg.SenderType = "user"
	}
	if msg.MessageKind == "" {
		msg.MessageKind = "text"
	}
	if msg.Direction == "" {
		msg.Direction = "internal"
	}
	if msg.Status == "" {
		msg.Status = "complete"
	}
	if msg.ThreadStatus == "" {
		msg.ThreadStatus = "open"
	}
	now := time.Now().UTC()
	if msg.SentAt.IsZero() {
		msg.SentAt = now
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conversations[msg.ConversationID]
	if !ok {
		return nil, ErrNotFound
	}
	if msg.ParentMessageID > 0 {
		foundParent := false
		msgs := m.messages[c.ID]
		for i := range msgs {
			if msgs[i].ID == msg.ParentMessageID && msgs[i].DeletedAt == nil {
				foundParent = true
				break
			}
		}
		if !foundParent {
			return nil, fmt.Errorf("%w: parent_message_id %d not found in conversation", ErrInvalidInput, msg.ParentMessageID)
		}
	}

	m.nextMsgID++
	c.LastSeq++
	c.LastMessageAt = &now
	c.UpdatedAt = now
	m.conversations[c.ID] = c

	msg.ID = m.nextMsgID
	msg.Seq = c.LastSeq
	if msg.Status == "complete" {
		msg.CompletedAt = &now
	}
	if msg.ParentMessageID > 0 {
		msgs := m.messages[c.ID]
		for i := range msgs {
			if msgs[i].ID == msg.ParentMessageID {
				msgs[i].ReplyCount++
				msgs[i].LastReplyAt = &now
				msgs[i].LastReplySeq = msg.Seq
				break
			}
		}
		m.messages[c.ID] = msgs
	}
	m.messages[c.ID] = append(m.messages[c.ID], cloneMessage(msg))
	cp := cloneMessage(msg)
	return &cp, nil
}

func (m *MemoryStore) GetMessage(_ context.Context, conversationID string, msgID int64) (*Message, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.conversations[conversationID]; !ok {
		return nil, ErrNotFound
	}
	for _, msg := range m.messages[conversationID] {
		if msg.ID == msgID && msg.DeletedAt == nil {
			cp := cloneMessage(msg)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) ListMessages(ctx context.Context, conversationID string, limit int) ([]Message, error) {
	return m.ListMessagesPage(ctx, conversationID, MessageListFilter{Limit: limit})
}

func (m *MemoryStore) ListMessagesPage(_ context.Context, conversationID string, filter MessageListFilter) ([]Message, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.conversations[conversationID]; !ok {
		return nil, ErrNotFound
	}
	limit := normalizeMessageLimit(filter.Limit)
	raw := m.messages[conversationID]
	filtered := make([]Message, 0, len(raw))
	for _, msg := range raw {
		if msg.DeletedAt != nil {
			continue
		}
		if filter.AfterSeq > 0 && msg.Seq <= filter.AfterSeq {
			continue
		}
		if filter.BeforeSeq > 0 && msg.Seq >= filter.BeforeSeq {
			continue
		}
		if filter.ParentMessageID > 0 && msg.ParentMessageID != filter.ParentMessageID {
			continue
		}
		if filter.TopLevelOnly && msg.ParentMessageID > 0 && !msg.BroadcastToChannel {
			continue
		}
		if filter.PinnedOnly && !msg.Pinned {
			continue
		}
		filtered = append(filtered, cloneMessage(msg))
	}
	if filter.AfterSeq > 0 {
		if len(filtered) > limit {
			filtered = filtered[:limit]
		}
		return filtered, nil
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return filtered, nil
}

func (m *MemoryStore) EditMessage(_ context.Context, conversationID string, msgID int64, contentMD string) (*Message, error) {
	contentMD = strings.TrimSpace(contentMD)
	if contentMD == "" {
		return nil, fmt.Errorf("%w: content_md is required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[conversationID]
	if !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	for i := range msgs {
		if msgs[i].ID == msgID && msgs[i].DeletedAt == nil {
			if msgs[i].Status == "redacted" {
				return nil, fmt.Errorf("%w: cannot edit redacted message", ErrConflict)
			}
			msgs[i].ContentMD = contentMD
			msgs[i].EditedAt = &now
			m.messages[conversationID] = msgs
			cp := cloneMessage(msgs[i])
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) RetractMessage(_ context.Context, conversationID string, msgID int64) (*Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[conversationID]
	if !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	for i := range msgs {
		if msgs[i].ID == msgID && msgs[i].DeletedAt == nil {
			msgs[i].ContentMD = "[message retracted]"
			msgs[i].Status = "redacted"
			msgs[i].RedactedAt = &now
			msgs[i].Pinned = false
			m.messages[conversationID] = msgs
			if c, exists := m.conversations[conversationID]; exists {
				c.PinnedMessageIDs = removeInt64(c.PinnedMessageIDs, msgID)
				m.conversations[conversationID] = c
			}
			cp := cloneMessage(msgs[i])
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) ToggleReaction(_ context.Context, conversationID string, msgID int64, emoji, userID string) (*Message, error) {
	emoji = strings.TrimSpace(emoji)
	userID = strings.TrimSpace(userID)
	if emoji == "" || userID == "" {
		return nil, fmt.Errorf("%w: emoji and user_id are required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[conversationID]
	if !ok {
		return nil, ErrNotFound
	}
	for i := range msgs {
		if msgs[i].ID == msgID && msgs[i].DeletedAt == nil {
			msgs[i].Reactions = toggleReactionMap(msgs[i].Reactions, emoji, userID)
			m.messages[conversationID] = msgs
			cp := cloneMessage(msgs[i])
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) SetMessagePinned(_ context.Context, conversationID string, msgID int64, pinned bool) (*Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[conversationID]
	if !ok {
		return nil, ErrNotFound
	}
	for i := range msgs {
		if msgs[i].ID == msgID && msgs[i].DeletedAt == nil {
			msgs[i].Pinned = pinned
			m.messages[conversationID] = msgs
			if c, exists := m.conversations[conversationID]; exists {
				if pinned {
					c.PinnedMessageIDs = addUniqueInt64(c.PinnedMessageIDs, msgID)
				} else {
					c.PinnedMessageIDs = removeInt64(c.PinnedMessageIDs, msgID)
				}
				c.UpdatedAt = time.Now().UTC()
				m.conversations[conversationID] = c
			}
			cp := cloneMessage(msgs[i])
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpdateThreadMeta(_ context.Context, conversationID string, rootMsgID int64, in ThreadMetaUpdate) (*Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs, ok := m.messages[conversationID]
	if !ok {
		return nil, ErrNotFound
	}
	for i := range msgs {
		if msgs[i].ID == rootMsgID && msgs[i].DeletedAt == nil {
			if in.ThreadStatus != nil {
				st := strings.ToLower(strings.TrimSpace(*in.ThreadStatus))
				if st != "open" && st != "resolved" && st != "archived" {
					return nil, fmt.Errorf("%w: invalid thread_status %q", ErrInvalidInput, *in.ThreadStatus)
				}
				msgs[i].ThreadStatus = st
			}
			if in.ThreadTitle != nil {
				msgs[i].ThreadTitle = strings.TrimSpace(*in.ThreadTitle)
			}
			if in.ThreadSummary != nil {
				msgs[i].ThreadSummary = strings.TrimSpace(*in.ThreadSummary)
			}
			m.messages[conversationID] = msgs
			cp := cloneMessage(msgs[i])
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) CompleteRunMessage(_ context.Context, runID, contentMD, status, errMsg string) (*Message, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, ErrNotFound
	}
	if status == "" {
		status = "complete"
	}
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for cid, list := range m.messages {
		for i := range list {
			if list[i].RunID == runID {
				if contentMD != "" {
					list[i].ContentMD = contentMD
				}
				list[i].Status = status
				list[i].Error = errMsg
				list[i].CompletedAt = &now
				m.messages[cid] = list
				cp := cloneMessage(list[i])
				return &cp, nil
			}
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) HasExternalMessage(_ context.Context, conversationID, externalMessageID string) (bool, error) {
	externalMessageID = strings.TrimSpace(externalMessageID)
	if externalMessageID == "" {
		return false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, msg := range m.messages[conversationID] {
		if msg.ExternalMessageID == externalMessageID {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) MarkRead(_ context.Context, conversationID, userID string, lastReadSeq int64, rootMessageID int64) (int64, error) {
	if strings.TrimSpace(userID) == "" {
		return 0, fmt.Errorf("%w: user_id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conversations[conversationID]
	if !ok {
		return 0, ErrNotFound
	}
	if lastReadSeq <= 0 || lastReadSeq > c.LastSeq {
		lastReadSeq = c.LastSeq
	}
	if rootMessageID > 0 {
		key := fmt.Sprintf("%s:%d:%s", conversationID, rootMessageID, userID)
		prev := m.threadReads[key]
		if lastReadSeq > prev.LastReadSeq {
			prev.LastReadSeq = lastReadSeq
		}
		prev.ConversationID = conversationID
		prev.RootMessageID = rootMessageID
		prev.UserID = userID
		prev.Following = true
		prev.UpdatedAt = time.Now().UTC()
		m.threadReads[key] = prev
	}
	if m.participants[conversationID] == nil {
		m.participants[conversationID] = make(map[string]Participant)
	}
	pkey := "user:" + userID
	p := m.participants[conversationID][pkey]
	if p.ID == "" {
		p = Participant{
			ID:                suitekit.NewUUID(),
			ConversationID:    conversationID,
			SubjectType:       "user",
			SubjectID:         userID,
			Role:              "member",
			Status:            "active",
			NotificationLevel: "all",
			JoinedAt:          time.Now().UTC(),
		}
	}
	if lastReadSeq > p.LastReadSeq {
		p.LastReadSeq = lastReadSeq
	}
	m.participants[conversationID][pkey] = p
	unread := c.LastSeq - p.LastReadSeq
	if unread < 0 {
		unread = 0
	}
	return unread, nil
}

func (m *MemoryStore) GetUnreadCount(_ context.Context, conversationID, userID string) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.conversations[conversationID]
	if !ok {
		return 0, ErrNotFound
	}
	p := m.participants[conversationID]["user:"+userID]
	unread := c.LastSeq - p.LastReadSeq
	if unread < 0 {
		unread = 0
	}
	return unread, nil
}

func (m *MemoryStore) UnreadSummary(_ context.Context, orgID, userID, spaceSlug string) (*UnreadSummary, error) {
	orgID = strings.TrimSpace(orgID)
	userID = strings.TrimSpace(userID)
	if orgID == "" || userID == "" {
		return &UnreadSummary{Conversations: []UnreadSummaryItem{}}, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := &UnreadSummary{Conversations: make([]UnreadSummaryItem, 0)}
	for _, c := range m.conversations {
		if c.OrgID != orgID {
			continue
		}
		if spaceSlug != "" && c.SpaceSlug != spaceSlug {
			continue
		}
		p, hasPart := m.participants[c.ID]["user:"+userID]
		if c.Visibility != "space" && c.OwnerID != userID && (!hasPart || p.Status == "left") {
			continue
		}
		unread := c.LastSeq - p.LastReadSeq
		if unread < 0 {
			unread = 0
		}
		out.TotalUnread += unread
		out.Conversations = append(out.Conversations, UnreadSummaryItem{
			ConversationID: c.ID,
			SpaceSlug:      c.SpaceSlug,
			Title:          c.Title,
			LastSeq:        c.LastSeq,
			LastReadSeq:    p.LastReadSeq,
			UnreadCount:    unread,
		})
	}
	sort.Slice(out.Conversations, func(i, j int) bool {
		return out.Conversations[i].UnreadCount > out.Conversations[j].UnreadCount
	})
	return out, nil
}

func (m *MemoryStore) UpsertAgentProfile(_ context.Context, prof AgentProfile) (*AgentProfile, error) {
	prof.Slug = strings.TrimSpace(prof.Slug)
	prof.Name = strings.TrimSpace(prof.Name)
	if prof.Slug == "" || prof.Name == "" {
		return nil, fmt.Errorf("%w: agent slug and name are required", ErrInvalidInput)
	}
	if prof.Kind == "" {
		prof.Kind = "internal"
	}
	if prof.Engine == "" {
		prof.Engine = "pi"
	}
	if prof.BillingMode == "" {
		prof.BillingMode = "byok_api"
	}
	if prof.Status == "" {
		prof.Status = "active"
	}
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	var existingID string
	for id, existing := range m.agents {
		if existing.OrgID == prof.OrgID && existing.Slug == prof.Slug {
			existingID = id
			prof.ID = existing.ID
			prof.CreatedAt = existing.CreatedAt
			break
		}
	}
	if existingID == "" {
		if prof.ID == "" {
			prof.ID = suitekit.NewUUID()
		}
		prof.CreatedAt = now
	}
	prof.UpdatedAt = now
	m.agents[prof.ID] = prof
	cp := prof
	return &cp, nil
}

func (m *MemoryStore) GetAgentProfileByID(_ context.Context, orgID, id string) (*AgentProfile, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	prof, ok := m.agents[id]
	if !ok {
		return nil, ErrNotFound
	}
	if orgID != "" && prof.OrgID != "" && prof.OrgID != orgID {
		return nil, ErrNotFound
	}
	cp := prof
	return &cp, nil
}

func (m *MemoryStore) GetAgentProfileBySlug(_ context.Context, orgID, slug string) (*AgentProfile, error) {
	orgID = strings.TrimSpace(orgID)
	slug = strings.TrimSpace(slug)
	if orgID == "" || slug == "" {
		return nil, ErrNotFound
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, prof := range m.agents {
		if prof.OrgID == orgID && prof.Slug == slug {
			cp := prof
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) ListAgentProfiles(_ context.Context, orgID, spaceSlug string) ([]AgentProfile, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return []AgentProfile{}, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AgentProfile, 0, len(m.agents))
	for _, a := range m.agents {
		if a.OrgID != orgID {
			continue
		}
		if spaceSlug != "" && a.SpaceSlug != "" && a.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (m *MemoryStore) DeleteAgentProfile(_ context.Context, orgID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prof, ok := m.agents[id]
	if !ok {
		return ErrNotFound
	}
	if orgID != "" && prof.OrgID != "" && prof.OrgID != orgID {
		return ErrNotFound
	}
	delete(m.agents, id)
	return nil
}

func (m *MemoryStore) SearchConversations(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Conversation, error) {
	return m.searchConversationsInternal(ConversationSearchFilter{
		Query:      query,
		SpaceSlugs: spaceSlugs,
		IsOrgAdmin: true,
		Limit:      limit,
	}, true)
}

func (m *MemoryStore) SearchConversationsAuthorized(_ context.Context, filter ConversationSearchFilter) ([]Conversation, error) {
	if strings.TrimSpace(filter.OrgID) == "" {
		return []Conversation{}, nil
	}
	return m.searchConversationsInternal(filter, false)
}

func (m *MemoryStore) searchConversationsInternal(filter ConversationSearchFilter, allowUnscopedOrg bool) ([]Conversation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	requestedSpaces := toStringSet(filter.SpaceSlugs)
	allowedKeys := toStringSet(filter.AllowedSpaceKeys)
	out := make([]Conversation, 0)
	for _, c := range m.conversations {
		if !allowUnscopedOrg && c.OrgID != strings.TrimSpace(filter.OrgID) {
			continue
		}
		if allowUnscopedOrg && filter.OrgID != "" && c.OrgID != "" && c.OrgID != filter.OrgID {
			continue
		}
		if len(requestedSpaces) > 0 {
			if _, ok := requestedSpaces[c.SpaceSlug]; !ok {
				continue
			}
		}
		if filter.RestrictSpaces && !filter.IsOrgAdmin {
			_, okSlug := allowedKeys[c.SpaceSlug]
			_, okID := allowedKeys[c.SpaceID]
			if !okSlug && !okID {
				continue
			}
		}
		// Visibility / participant authorization BEFORE limit
		if c.Visibility != "space" {
			if filter.UserID == "" {
				if !filter.IsOrgAdmin {
					continue
				}
			} else if c.OwnerID != filter.UserID {
				p, has := m.participants[c.ID]["user:"+filter.UserID]
				if !has || p.Status == "left" {
					continue
				}
			}
		}
		matched := q == "" || strings.Contains(strings.ToLower(c.Title), q) || strings.Contains(strings.ToLower(c.Topic), q)
		if !matched {
			for _, msg := range m.messages[c.ID] {
				if msg.DeletedAt != nil || msg.Status == "redacted" {
					continue
				}
				if strings.Contains(strings.ToLower(msg.ContentMD), q) {
					matched = true
					break
				}
			}
		}
		if matched {
			out = append(out, cloneConversation(c))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ExportUserDSAR(_ context.Context, orgID, userID string) (*DSARExportData, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	res := &DSARExportData{
		OrgID:         orgID,
		UserID:        userID,
		ExportedAt:    time.Now().UTC(),
		Conversations: make([]Conversation, 0),
		Messages:      make([]Message, 0),
	}
	for _, c := range m.conversations {
		if orgID != "" && c.OrgID != "" && c.OrgID != orgID {
			continue
		}
		_, isPart := m.participants[c.ID]["user:"+userID]
		if c.OwnerID == userID || isPart {
			res.Conversations = append(res.Conversations, cloneConversation(c))
		}
		for _, msg := range m.messages[c.ID] {
			if msg.SenderType == "user" && msg.SenderID == userID {
				res.Messages = append(res.Messages, cloneMessage(msg))
			}
		}
	}
	return res, nil
}

func (m *MemoryStore) EraseUserDSAR(_ context.Context, orgID, userID string) (*DSAREraseResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	res := &DSAREraseResult{
		OrgID:    orgID,
		UserID:   userID,
		ErasedAt: now,
	}
	for cid, c := range m.conversations {
		if orgID != "" && c.OrgID != "" && c.OrgID != orgID {
			continue
		}
		msgs := m.messages[cid]
		for i := range msgs {
			if msgs[i].SenderType == "user" && msgs[i].SenderID == userID && msgs[i].Status != "redacted" {
				msgs[i].ContentMD = DSARRedactedMessageText
				msgs[i].Status = "redacted"
				msgs[i].RedactedAt = &now
				res.MessagesRedacted++
			}
		}
		m.messages[cid] = msgs
		if pmap := m.participants[cid]; pmap != nil {
			if p, ok := pmap["user:"+userID]; ok {
				p.DisplayName = "Deleted User"
				p.Status = "left"
				pmap["user:"+userID] = p
				res.ParticipantsAnonymized++
			}
		}
	}
	return res, nil
}

func (m *MemoryStore) DeleteBySpace(_ context.Context, spaceID, spaceSlug string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for id, c := range m.conversations {
		if (spaceID != "" && c.SpaceID == spaceID) || (spaceSlug != "" && c.SpaceSlug == spaceSlug) {
			delete(m.conversations, id)
			delete(m.participants, id)
			delete(m.messages, id)
			removed++
		}
	}
	for id, g := range m.groups {
		if (spaceID != "" && g.SpaceID == spaceID) || (spaceSlug != "" && g.SpaceSlug == spaceSlug) {
			delete(m.groups, id)
			removed++
		}
	}
	for id, a := range m.agents {
		if (spaceID != "" && a.SpaceID == spaceID) || (spaceSlug != "" && a.SpaceSlug == spaceSlug) {
			delete(m.agents, id)
			removed++
		}
	}
	return removed, nil
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

// Shared helpers

func normalizeMessageLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 200 {
		return 200
	}
	return limit
}

func isValidConversationMode(mode string) bool {
	switch mode {
	case "direct", "mention", "round_robin", "moderator", "parallel_synthesis", "debate", "relay":
		return true
	default:
		return false
	}
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == ' ' || r == '-' || r == '_' {
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "conv"
	}
	return out
}

func toStringSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(items))
	for _, s := range items {
		if s = strings.TrimSpace(s); s != "" {
			set[s] = struct{}{}
		}
	}
	return set
}

func addUniqueInt64(list []int64, val int64) []int64 {
	for _, existing := range list {
		if existing == val {
			return list
		}
	}
	return append(list, val)
}

func removeInt64(list []int64, val int64) []int64 {
	out := list[:0]
	for _, existing := range list {
		if existing != val {
			out = append(out, existing)
		}
	}
	return out
}

func toggleReactionMap(existing map[string][]string, emoji, userID string) map[string][]string {
	out := make(map[string][]string, len(existing)+1)
	for k, v := range existing {
		out[k] = append([]string(nil), v...)
	}
	users := out[emoji]
	idx := -1
	for i, u := range users {
		if u == userID {
			idx = i
			break
		}
	}
	if idx >= 0 {
		users = append(users[:idx], users[idx+1:]...)
		if len(users) == 0 {
			delete(out, emoji)
		} else {
			out[emoji] = users
		}
	} else {
		out[emoji] = append(users, userID)
	}
	return out
}

func cloneConversation(c Conversation) Conversation {
	cp := c
	if len(c.PinnedMessageIDs) > 0 {
		cp.PinnedMessageIDs = append([]int64(nil), c.PinnedMessageIDs...)
	}
	return cp
}

func cloneMessage(m Message) Message {
	cp := m
	if len(m.Mentions) > 0 {
		cp.Mentions = append([]string(nil), m.Mentions...)
	}
	if len(m.Reactions) > 0 {
		cp.Reactions = make(map[string][]string, len(m.Reactions))
		for k, v := range m.Reactions {
			cp.Reactions[k] = append([]string(nil), v...)
		}
	}
	if len(m.ToolMeta) > 0 {
		cp.ToolMeta = make(map[string]any, len(m.ToolMeta))
		for k, v := range m.ToolMeta {
			cp.ToolMeta[k] = v
		}
	}
	if len(m.TokenUsage) > 0 {
		cp.TokenUsage = make(map[string]any, len(m.TokenUsage))
		for k, v := range m.TokenUsage {
			cp.TokenUsage[k] = v
		}
	}
	return cp
}

func marshalJSONDefault(v any, fallback string) []byte {
	if v == nil {
		return []byte(fallback)
	}
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 || string(b) == "null" {
		return []byte(fallback)
	}
	return b
}
