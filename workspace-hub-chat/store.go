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
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-hub-chat.
	SchemaName = "app_workspace_hub_chat"
)

var (
	ErrNotFound     = errors.New("workspace-hub-chat: resource not found")
	ErrInvalidInput = errors.New("workspace-hub-chat: invalid input")
	ErrForbidden    = errors.New("workspace-hub-chat: access denied")
)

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
}

// Conversation represents a DM, group, channel, or multi-agent room.
type Conversation struct {
	ID            string     `json:"id"`
	OrgID         string     `json:"org_id"`
	SpaceID       string     `json:"space_id"`
	SpaceSlug     string     `json:"space_slug"`
	GroupID       string     `json:"group_id,omitempty"`
	Slug          string     `json:"slug"`
	Title         string     `json:"title"`
	Topic         string     `json:"topic,omitempty"`
	Kind          string     `json:"kind"`       // "dm" | "group" | "panel" | "war_room" | "channel"
	Mode          string     `json:"mode"`       // "direct" | "mention" | "round_robin" | "moderator" | ...
	Visibility    string     `json:"visibility"` // "private" | "space"
	PostingPolicy string     `json:"posting_policy"`
	Status        string     `json:"status"`
	OwnerID       string     `json:"owner_id,omitempty"`
	Pinned        bool       `json:"pinned"`
	LastSeq       int64      `json:"last_seq"`
	LastMessageAt *time.Time `json:"last_message_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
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

// Message represents an append-only message row; RunID is a soft reference to core Headless Agent Run API.
type Message struct {
	ID              int64      `json:"id"`
	ConversationID  string     `json:"conversation_id"`
	Seq             int64      `json:"seq"`
	SenderType      string     `json:"sender_type"` // "user" | "agent" | "contact" | "system"
	SenderID        string     `json:"sender_id,omitempty"`
	MessageKind     string     `json:"message_kind"`
	ContentMD       string     `json:"content_md"`
	RunID           string     `json:"run_id,omitempty"` // Soft UUID only, zero FK to host agent_runs
	Status          string     `json:"status"`           // "streaming" | "complete" | "failed" | "redacted"
	Error           string     `json:"error,omitempty"`
	ParentMessageID int64      `json:"parent_message_id,omitempty"`
	ReplyCount      int        `json:"reply_count,omitempty"`
	SentAt          time.Time  `json:"sent_at"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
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

// AgentProfile represents an agent persona & engine profile in app_workspace_hub_chat.agent_profiles.
type AgentProfile struct {
	ID          string         `json:"id"`
	OrgID       string         `json:"org_id"`
	SpaceID     string         `json:"space_id,omitempty"`
	SpaceSlug   string         `json:"space_slug,omitempty"`
	Slug        string         `json:"slug"`
	Name        string         `json:"name"`
	Kind        string         `json:"kind"`
	Engine      string         `json:"engine"`
	ModelAlias  string         `json:"model_alias,omitempty"`
	BillingMode string         `json:"billing_mode"`
	PersonaMD   string         `json:"persona_md,omitempty"`
	ToolScope   map[string]any `json:"tool_scope,omitempty"`
	Status      string         `json:"status"`
	CreatedBy   string         `json:"created_by,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// Store defines the persistence contract for workspace-hub-chat.
type Store interface {
	CreateGroup(ctx context.Context, g ConversationGroup) (*ConversationGroup, error)
	ListGroups(ctx context.Context, spaceSlug string) ([]ConversationGroup, error)
	CreateConversation(ctx context.Context, c Conversation, initialParticipants []Participant) (*Conversation, error)
	GetConversation(ctx context.Context, id string) (*Conversation, error)
	ListConversations(ctx context.Context, spaceSlug string) ([]Conversation, error)
	UpsertParticipant(ctx context.Context, p Participant) (*Participant, error)
	IsParticipant(ctx context.Context, conversationID, userID string) (bool, error)
	AppendMessage(ctx context.Context, msg Message) (*Message, error)
	ListMessages(ctx context.Context, conversationID string, limit int) ([]Message, error)
	CompleteRunMessage(ctx context.Context, runID, contentMD, status, errMsg string) (*Message, error)
	MarkRead(ctx context.Context, conversationID, userID string, lastReadSeq int64, rootMessageID int64) (unreadCount int64, err error)
	GetUnreadCount(ctx context.Context, conversationID, userID string) (int64, error)
	UpsertAgentProfile(ctx context.Context, prof AgentProfile) (*AgentProfile, error)
	GetAgentProfileBySlug(ctx context.Context, slug string) (*AgentProfile, error)
	ListAgentProfiles(ctx context.Context, spaceSlug string) ([]AgentProfile, error)
	SearchConversations(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Conversation, error)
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
	agents        map[string]AgentProfile           // slug -> profile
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
	g.CreatedAt = time.Now().UTC()
	m.mu.Lock()
	m.groups[g.ID] = g
	m.mu.Unlock()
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
	sort.Slice(out, func(i, j int) bool { return out[i].SortOrder < out[j].SortOrder })
	return out, nil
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
	c.CreatedAt = now
	c.UpdatedAt = now

	m.mu.Lock()
	defer m.mu.Unlock()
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
	cp := c
	return &cp, nil
}

func (m *MemoryStore) GetConversation(_ context.Context, id string) (*Conversation, error) {
	m.mu.RLock()
	c, ok := m.conversations[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := c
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
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryStore) UpsertParticipant(_ context.Context, p Participant) (*Participant, error) {
	if p.ConversationID == "" || p.SubjectID == "" {
		return nil, fmt.Errorf("%w: conversation_id and subject_id are required", ErrInvalidInput)
	}
	if p.SubjectType == "" {
		p.SubjectType = "user"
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
	} else {
		p.ID = suitekit.NewUUID()
		p.JoinedAt = time.Now().UTC()
	}
	m.participants[p.ConversationID][key] = p
	cp := p
	return &cp, nil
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
	if msg.Status == "" {
		msg.Status = "complete"
	}
	now := time.Now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conversations[msg.ConversationID]
	if !ok {
		return nil, ErrNotFound
	}
	m.nextMsgID++
	c.LastSeq++
	c.LastMessageAt = &now
	c.UpdatedAt = now
	m.conversations[c.ID] = c

	msg.ID = m.nextMsgID
	msg.Seq = c.LastSeq
	msg.SentAt = now
	if msg.Status == "complete" {
		msg.CompletedAt = &now
	}
	if msg.ParentMessageID > 0 {
		msgs := m.messages[c.ID]
		for i := range msgs {
			if msgs[i].ID == msg.ParentMessageID {
				msgs[i].ReplyCount++
				break
			}
		}
		m.messages[c.ID] = msgs
	}
	m.messages[c.ID] = append(m.messages[c.ID], msg)
	cp := msg
	return &cp, nil
}

func (m *MemoryStore) ListMessages(_ context.Context, conversationID string, limit int) ([]Message, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.conversations[conversationID]; !ok {
		return nil, ErrNotFound
	}
	msgs := m.messages[conversationID]
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	return append([]Message(nil), msgs...), nil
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
				cp := list[i]
				return &cp, nil
			}
		}
	}
	return nil, ErrNotFound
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
		m.threadReads[key] = ThreadReadCursor{
			ConversationID: conversationID,
			RootMessageID:  rootMessageID,
			UserID:         userID,
			LastReadSeq:    lastReadSeq,
			Following:      true,
			UpdatedAt:      time.Now().UTC(),
		}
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
	if existing, ok := m.agents[prof.Slug]; ok {
		prof.ID = existing.ID
		prof.CreatedAt = existing.CreatedAt
	} else {
		prof.ID = suitekit.NewUUID()
		prof.CreatedAt = now
	}
	prof.UpdatedAt = now
	m.agents[prof.Slug] = prof
	cp := prof
	return &cp, nil
}

func (m *MemoryStore) GetAgentProfileBySlug(_ context.Context, slug string) (*AgentProfile, error) {
	m.mu.RLock()
	prof, ok := m.agents[slug]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := prof
	return &cp, nil
}

func (m *MemoryStore) ListAgentProfiles(_ context.Context, spaceSlug string) ([]AgentProfile, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AgentProfile, 0, len(m.agents))
	for _, a := range m.agents {
		if spaceSlug != "" && a.SpaceSlug != "" && a.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (m *MemoryStore) SearchConversations(_ context.Context, query string, spaceSlugs []string, limit int) ([]Conversation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(query))
	allowed := make(map[string]struct{}, len(spaceSlugs))
	for _, s := range spaceSlugs {
		if s = strings.TrimSpace(s); s != "" {
			allowed[s] = struct{}{}
		}
	}
	out := make([]Conversation, 0)
	for _, c := range m.conversations {
		if len(allowed) > 0 {
			if _, ok := allowed[c.SpaceSlug]; !ok {
				continue
			}
		}
		matched := q == "" || strings.Contains(strings.ToLower(c.Title), q) || strings.Contains(strings.ToLower(c.Topic), q)
		if !matched {
			for _, msg := range m.messages[c.ID] {
				if strings.Contains(strings.ToLower(msg.ContentMD), q) {
					matched = true
					break
				}
			}
		}
		if matched {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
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
	for slug, a := range m.agents {
		if (spaceID != "" && a.SpaceID == spaceID) || (spaceSlug != "" && a.SpaceSlug == spaceSlug) {
			delete(m.agents, slug)
			removed++
		}
	}
	return removed, nil
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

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

// PGStore persists workspace-hub-chat strictly inside app_workspace_hub_chat.*.
type PGStore struct {
	pool                        *pgxpool.Pool
	groupsHasSpaceSlug          bool
	conversationsHasSpaceSlug   bool
	agentProfilesHasSpaceSlug   bool
	agentProfilesHasBillingMode bool
}

// NewPGStore connects to PostgreSQL, applies the isolated app_workspace_hub_chat migration
// (safely tolerating non-owner DDL on tables adopted via migrate-adopt-external), and inspects
// actual column metadata to support both fresh and legacy adopted schemas.
func NewPGStore(ctx context.Context, dsn string) (*PGStore, error) {
	pool, err := suitekit.OpenPGPool(ctx, dsn, SchemaName, embeddedMigrationSQL)
	if err != nil {
		return nil, err
	}
	cols, err := suitekit.InspectSchemaColumns(ctx, pool, SchemaName)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return newPGStoreWithColumns(pool, cols), nil
}

func newPGStoreWithColumns(pool *pgxpool.Pool, cols suitekit.SchemaColumns) *PGStore {
	return &PGStore{
		pool:                        pool,
		groupsHasSpaceSlug:          cols.Has("conversation_groups", "space_slug"),
		conversationsHasSpaceSlug:   cols.Has("conversations", "space_slug"),
		agentProfilesHasSpaceSlug:   cols.Has("agent_profiles", "space_slug"),
		agentProfilesHasBillingMode: cols.Has("agent_profiles", "billing_mode"),
	}
}

func (s *PGStore) conversationSpaceSlugExpr() string {
	if s.conversationsHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) agentProfileSpaceSlugExpr() string {
	if s.agentProfilesHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) agentProfileBillingModeExpr() string {
	if s.agentProfilesHasBillingMode {
		return "billing_mode"
	}
	return "'byok_api'::text"
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close()                         { s.pool.Close() }

func (s *PGStore) CreateGroup(ctx context.Context, g ConversationGroup) (*ConversationGroup, error) {
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return nil, fmt.Errorf("%w: group name is required", ErrInvalidInput)
	}
	if g.ID == "" {
		g.ID = suitekit.NewUUID()
	}
	if g.OrgID == "" {
		g.OrgID = suitekit.NewUUID()
	}
	if g.SpaceID == "" {
		g.SpaceID = suitekit.NewUUID()
	}
	if g.Slug == "" {
		g.Slug = slugify(g.Name) + "-" + g.ID[:6]
	}
	var err error
	if s.groupsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_hub_chat.conversation_groups
  (id, org_id, space_id, space_slug, slug, name, sort_order, collapsed_default)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
RETURNING created_at`
		err = s.pool.QueryRow(ctx, q, g.ID, g.OrgID, g.SpaceID, g.SpaceSlug, g.Slug, g.Name, g.SortOrder, g.CollapsedDefault).Scan(&g.CreatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_hub_chat.conversation_groups
  (id, org_id, space_id, slug, name, sort_order, collapsed_default)
VALUES ($1,$2,$3,$4,$5,$6,$7)
RETURNING created_at`
		err = s.pool.QueryRow(ctx, q, g.ID, g.OrgID, g.SpaceID, g.Slug, g.Name, g.SortOrder, g.CollapsedDefault).Scan(&g.CreatedAt)
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *PGStore) ListGroups(ctx context.Context, spaceSlug string) ([]ConversationGroup, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if s.groupsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, slug, name, sort_order, collapsed_default, created_at
FROM app_workspace_hub_chat.conversation_groups
WHERE ($1 = '' OR space_slug = $1)
ORDER BY sort_order ASC, created_at ASC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, slug, name, sort_order, collapsed_default, created_at
FROM app_workspace_hub_chat.conversation_groups
ORDER BY sort_order ASC, created_at ASC`
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationGroup
	for rows.Next() {
		var g ConversationGroup
		if err := rows.Scan(&g.ID, &g.OrgID, &g.SpaceID, &g.SpaceSlug, &g.Slug, &g.Name, &g.SortOrder, &g.CollapsedDefault, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PGStore) CreateConversation(ctx context.Context, c Conversation, initialParticipants []Participant) (*Conversation, error) {
	if strings.TrimSpace(c.Title) == "" {
		c.Title = "New Conversation"
	}
	if c.ID == "" {
		c.ID = suitekit.NewUUID()
	}
	if c.OrgID == "" {
		c.OrgID = suitekit.NewUUID()
	}
	if c.SpaceID == "" {
		c.SpaceID = suitekit.NewUUID()
	}
	if c.Slug == "" {
		c.Slug = slugify(c.Title) + "-" + c.ID[:6]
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

	var err error
	if s.conversationsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_hub_chat.conversations
  (id, org_id, space_id, space_slug, group_id, slug, title, topic, kind, mode, visibility, posting_policy, status, owner_id, pinned)
VALUES ($1,$2,$3,$4,NULLIF($5,'')::uuid,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14,'')::uuid,$15)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			c.ID, c.OrgID, c.SpaceID, c.SpaceSlug, c.GroupID, c.Slug, c.Title, c.Topic,
			c.Kind, c.Mode, c.Visibility, c.PostingPolicy, c.Status, c.OwnerID, c.Pinned,
		).Scan(&c.CreatedAt, &c.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_hub_chat.conversations
  (id, org_id, space_id, group_id, slug, title, topic, kind, mode, visibility, posting_policy, status, owner_id, pinned)
VALUES ($1,$2,$3,NULLIF($4,'')::uuid,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13,'')::uuid,$14)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			c.ID, c.OrgID, c.SpaceID, c.GroupID, c.Slug, c.Title, c.Topic,
			c.Kind, c.Mode, c.Visibility, c.PostingPolicy, c.Status, c.OwnerID, c.Pinned,
		).Scan(&c.CreatedAt, &c.UpdatedAt)
	}
	if err != nil {
		return nil, err
	}
	if c.OwnerID != "" {
		_, _ = s.UpsertParticipant(ctx, Participant{ConversationID: c.ID, SubjectType: "user", SubjectID: c.OwnerID, Role: "owner"})
	}
	for _, p := range initialParticipants {
		p.ConversationID = c.ID
		_, _ = s.UpsertParticipant(ctx, p)
	}
	return &c, nil
}

func (s *PGStore) GetConversation(ctx context.Context, id string) (*Conversation, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, COALESCE(group_id::text, ''), slug, title, topic,
       kind, mode, visibility, posting_policy, status, COALESCE(owner_id::text, ''), pinned, last_seq, last_message_at, created_at, updated_at
FROM app_workspace_hub_chat.conversations
WHERE id = $1::uuid`, s.conversationSpaceSlugExpr())
	var c Conversation
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&c.ID, &c.OrgID, &c.SpaceID, &c.SpaceSlug, &c.GroupID, &c.Slug, &c.Title, &c.Topic,
		&c.Kind, &c.Mode, &c.Visibility, &c.PostingPolicy, &c.Status, &c.OwnerID, &c.Pinned,
		&c.LastSeq, &c.LastMessageAt, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *PGStore) ListConversations(ctx context.Context, spaceSlug string) ([]Conversation, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if s.conversationsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, COALESCE(group_id::text, ''), slug, title, topic,
       kind, mode, visibility, posting_policy, status, COALESCE(owner_id::text, ''), pinned, last_seq, last_message_at, created_at, updated_at
FROM app_workspace_hub_chat.conversations
WHERE ($1 = '' OR space_slug = $1)
ORDER BY pinned DESC, updated_at DESC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, COALESCE(group_id::text, ''), slug, title, topic,
       kind, mode, visibility, posting_policy, status, COALESCE(owner_id::text, ''), pinned, last_seq, last_message_at, created_at, updated_at
FROM app_workspace_hub_chat.conversations
ORDER BY pinned DESC, updated_at DESC`
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanConversations(rows)
}

func (s *PGStore) UpsertParticipant(ctx context.Context, p Participant) (*Participant, error) {
	if p.ConversationID == "" || p.SubjectID == "" {
		return nil, fmt.Errorf("%w: conversation_id and subject_id are required", ErrInvalidInput)
	}
	if p.SubjectType == "" {
		p.SubjectType = "user"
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
	const q = `
INSERT INTO app_workspace_hub_chat.conversation_participants
  (conversation_id, subject_type, subject_id, role, status, notification_level, display_name)
VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6, $7)
ON CONFLICT (conversation_id, subject_type, subject_id) DO UPDATE
SET role = EXCLUDED.role,
    status = EXCLUDED.status,
    notification_level = EXCLUDED.notification_level,
    display_name = CASE WHEN COALESCE(EXCLUDED.display_name, '') <> '' THEN EXCLUDED.display_name ELSE app_workspace_hub_chat.conversation_participants.display_name END
RETURNING id::text, last_read_seq, joined_at`
	if err := s.pool.QueryRow(ctx, q, p.ConversationID, p.SubjectType, p.SubjectID, p.Role, p.Status, p.NotificationLevel, p.DisplayName).Scan(&p.ID, &p.LastReadSeq, &p.JoinedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *PGStore) IsParticipant(ctx context.Context, conversationID, userID string) (bool, error) {
	if !suitekit.IsUUID(conversationID) {
		return false, ErrNotFound
	}
	if !suitekit.IsUUID(strings.TrimSpace(userID)) {
		return false, nil
	}
	const q = `
SELECT EXISTS (
  SELECT 1 FROM app_workspace_hub_chat.conversations WHERE id = $1::uuid AND owner_id = NULLIF($2, '')::uuid
  UNION ALL
  SELECT 1 FROM app_workspace_hub_chat.conversation_participants WHERE conversation_id = $1::uuid AND subject_type = 'user' AND subject_id = NULLIF($2, '')::uuid AND status <> 'left'
)`
	var ok bool
	if err := s.pool.QueryRow(ctx, q, conversationID, userID).Scan(&ok); err != nil {
		return false, err
	}
	return ok, nil
}

func (s *PGStore) AppendMessage(ctx context.Context, msg Message) (*Message, error) {
	if msg.ConversationID == "" {
		return nil, fmt.Errorf("%w: conversation_id is required", ErrInvalidInput)
	}
	if msg.SenderType == "" {
		msg.SenderType = "user"
	}
	if msg.MessageKind == "" {
		msg.MessageKind = "text"
	}
	if msg.Status == "" {
		msg.Status = "complete"
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var nextSeq int64
	if err := tx.QueryRow(ctx, `
UPDATE app_workspace_hub_chat.conversations
SET last_seq = last_seq + 1, last_message_at = now(), updated_at = now()
WHERE id = $1::uuid
RETURNING last_seq`, msg.ConversationID).Scan(&nextSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	msg.Seq = nextSeq

	const ins = `
INSERT INTO app_workspace_hub_chat.conversation_messages
  (conversation_id, seq, sender_type, message_kind, content_md, run_id, status, parent_message_id, search_tokens, completed_at)
VALUES ($1::uuid, $2, $3, $4, $5, NULLIF($6,'')::uuid, $7, NULLIF($8, 0), to_tsvector('simple', $5), CASE WHEN $7 = 'complete' THEN now() ELSE NULL END)
RETURNING id, sent_at, completed_at`
	if err := tx.QueryRow(ctx, ins, msg.ConversationID, msg.Seq, msg.SenderType, msg.MessageKind, msg.ContentMD, msg.RunID, msg.Status, msg.ParentMessageID).Scan(&msg.ID, &msg.SentAt, &msg.CompletedAt); err != nil {
		return nil, err
	}
	if msg.ParentMessageID > 0 {
		_, _ = tx.Exec(ctx, `UPDATE app_workspace_hub_chat.conversation_messages SET reply_count = reply_count + 1, last_reply_at = now(), last_reply_seq = $2 WHERE id = $1`, msg.ParentMessageID, msg.Seq)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &msg, nil
}

func (s *PGStore) ListMessages(ctx context.Context, conversationID string, limit int) ([]Message, error) {
	if _, err := s.GetConversation(ctx, conversationID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	const q = `
SELECT id, conversation_id, seq, sender_type, message_kind, content_md,
       run_id, status, error, parent_message_id, reply_count, sent_at, completed_at
FROM (
  SELECT id, conversation_id::text AS conversation_id, seq, sender_type, message_kind, content_md,
         COALESCE(run_id::text, '') AS run_id, status, COALESCE(error, '') AS error,
         COALESCE(parent_message_id, 0) AS parent_message_id, reply_count, sent_at, completed_at
  FROM app_workspace_hub_chat.conversation_messages
  WHERE conversation_id = $1::uuid AND deleted_at IS NULL
  ORDER BY seq DESC
  LIMIT $2
) sub
ORDER BY seq ASC`
	rows, err := s.pool.Query(ctx, q, conversationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Seq, &m.SenderType, &m.MessageKind, &m.ContentMD, &m.RunID, &m.Status, &m.Error, &m.ParentMessageID, &m.ReplyCount, &m.SentAt, &m.CompletedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PGStore) CompleteRunMessage(ctx context.Context, runID, contentMD, status, errMsg string) (*Message, error) {
	if !suitekit.IsUUID(strings.TrimSpace(runID)) {
		return nil, ErrNotFound
	}
	if status == "" {
		status = "complete"
	}
	const q = `
UPDATE app_workspace_hub_chat.conversation_messages
SET content_md = CASE WHEN $2 <> '' THEN $2 ELSE content_md END,
    status = $3,
    error = NULLIF($4, ''),
    completed_at = now()
WHERE run_id = $1::uuid
RETURNING id, conversation_id::text, seq, sender_type, message_kind, content_md, COALESCE(run_id::text, ''), status, COALESCE(error, ''), sent_at, completed_at`
	var m Message
	err := s.pool.QueryRow(ctx, q, runID, contentMD, status, errMsg).Scan(
		&m.ID, &m.ConversationID, &m.Seq, &m.SenderType, &m.MessageKind, &m.ContentMD, &m.RunID, &m.Status, &m.Error, &m.SentAt, &m.CompletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PGStore) MarkRead(ctx context.Context, conversationID, userID string, lastReadSeq int64, rootMessageID int64) (int64, error) {
	if strings.TrimSpace(userID) == "" {
		return 0, fmt.Errorf("%w: user_id is required", ErrInvalidInput)
	}
	c, err := s.GetConversation(ctx, conversationID)
	if err != nil {
		return 0, err
	}
	if lastReadSeq <= 0 || lastReadSeq > c.LastSeq {
		lastReadSeq = c.LastSeq
	}
	if rootMessageID > 0 {
		_, err = s.pool.Exec(ctx, `
INSERT INTO app_workspace_hub_chat.conversation_thread_reads (conversation_id, root_message_id, user_id, last_read_seq, updated_at)
VALUES ($1::uuid, $2, $3::uuid, $4, now())
ON CONFLICT (conversation_id, root_message_id, user_id) DO UPDATE
SET last_read_seq = GREATEST(app_workspace_hub_chat.conversation_thread_reads.last_read_seq, EXCLUDED.last_read_seq), updated_at = now()`,
			conversationID, rootMessageID, userID, lastReadSeq)
		if err != nil {
			return 0, err
		}
	}
	var effectiveReadSeq int64
	err = s.pool.QueryRow(ctx, `
INSERT INTO app_workspace_hub_chat.conversation_participants (conversation_id, subject_type, subject_id, last_read_seq, last_read_at)
VALUES ($1::uuid, 'user', $2::uuid, $3, now())
ON CONFLICT (conversation_id, subject_type, subject_id) DO UPDATE
SET last_read_seq = GREATEST(app_workspace_hub_chat.conversation_participants.last_read_seq, EXCLUDED.last_read_seq), last_read_at = now()
RETURNING last_read_seq`,
		conversationID, userID, lastReadSeq).Scan(&effectiveReadSeq)
	if err != nil {
		return 0, err
	}
	unread := c.LastSeq - effectiveReadSeq
	if unread < 0 {
		unread = 0
	}
	return unread, nil
}

func (s *PGStore) GetUnreadCount(ctx context.Context, conversationID, userID string) (int64, error) {
	if !suitekit.IsUUID(conversationID) {
		return 0, ErrNotFound
	}
	if !suitekit.IsUUID(strings.TrimSpace(userID)) {
		userID = ""
	}
	const q = `
SELECT GREATEST(c.last_seq - COALESCE(p.last_read_seq, 0), 0)
FROM app_workspace_hub_chat.conversations c
LEFT JOIN app_workspace_hub_chat.conversation_participants p
  ON p.conversation_id = c.id AND p.subject_type = 'user' AND p.subject_id = NULLIF($2, '')::uuid
WHERE c.id = $1::uuid`
	var unread int64
	err := s.pool.QueryRow(ctx, q, conversationID, userID).Scan(&unread)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return unread, err
}

func (s *PGStore) UpsertAgentProfile(ctx context.Context, prof AgentProfile) (*AgentProfile, error) {
	prof.Slug = strings.TrimSpace(prof.Slug)
	prof.Name = strings.TrimSpace(prof.Name)
	if prof.Slug == "" || prof.Name == "" {
		return nil, fmt.Errorf("%w: agent slug and name are required", ErrInvalidInput)
	}
	if prof.OrgID == "" {
		prof.OrgID = suitekit.NewUUID()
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
	if prof.ToolScope == nil {
		prof.ToolScope = map[string]any{}
	}
	toolScopeRaw, _ := json.Marshal(prof.ToolScope)
	var err error
	switch {
	case s.agentProfilesHasSpaceSlug && s.agentProfilesHasBillingMode:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, space_slug, slug, name, kind, engine, model_alias, billing_mode, persona_md, tool_scope, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, NULLIF($8,''), $9, $10, $11, $12, NULLIF($13,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias, persona_md = EXCLUDED.persona_md, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.SpaceSlug, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.BillingMode, prof.PersonaMD, toolScopeRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	case !s.agentProfilesHasSpaceSlug && s.agentProfilesHasBillingMode:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, slug, name, kind, engine, model_alias, billing_mode, persona_md, tool_scope, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, NULLIF($7,''), $8, $9, $10, $11, NULLIF($12,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias, persona_md = EXCLUDED.persona_md, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.BillingMode, prof.PersonaMD, toolScopeRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	case s.agentProfilesHasSpaceSlug && !s.agentProfilesHasBillingMode:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, space_slug, slug, name, kind, engine, model_alias, persona_md, tool_scope, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, NULLIF($8,''), $9, $10, $11, NULLIF($12,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias, persona_md = EXCLUDED.persona_md, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.SpaceSlug, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.PersonaMD, toolScopeRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	default:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, slug, name, kind, engine, model_alias, persona_md, tool_scope, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, NULLIF($7,''), $8, $9, $10, NULLIF($11,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias, persona_md = EXCLUDED.persona_md, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.PersonaMD, toolScopeRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	}
	if err != nil {
		return nil, err
	}
	return &prof, nil
}

func (s *PGStore) GetAgentProfileBySlug(ctx context.Context, slug string) (*AgentProfile, error) {
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), %s, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, tool_scope, status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
WHERE slug = $1
LIMIT 1`, s.agentProfileSpaceSlugExpr(), s.agentProfileBillingModeExpr())
	var a AgentProfile
	var toolScopeRaw []byte
	err := s.pool.QueryRow(ctx, q, slug).Scan(
		&a.ID, &a.OrgID, &a.SpaceID, &a.SpaceSlug, &a.Slug, &a.Name, &a.Kind, &a.Engine,
		&a.ModelAlias, &a.BillingMode, &a.PersonaMD, &toolScopeRaw, &a.Status, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(toolScopeRaw, &a.ToolScope)
	return &a, nil
}

func (s *PGStore) ListAgentProfiles(ctx context.Context, spaceSlug string) ([]AgentProfile, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if s.agentProfilesHasSpaceSlug {
		q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), space_slug, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, tool_scope, status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
WHERE ($1 = '' OR space_slug = '' OR space_slug = $1)
ORDER BY slug ASC`, s.agentProfileBillingModeExpr())
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), ''::text, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, tool_scope, status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
ORDER BY slug ASC`, s.agentProfileBillingModeExpr())
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentProfile
	for rows.Next() {
		var a AgentProfile
		var toolScopeRaw []byte
		if err := rows.Scan(
			&a.ID, &a.OrgID, &a.SpaceID, &a.SpaceSlug, &a.Slug, &a.Name, &a.Kind, &a.Engine,
			&a.ModelAlias, &a.BillingMode, &a.PersonaMD, &toolScopeRaw, &a.Status, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(toolScopeRaw, &a.ToolScope)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) SearchConversations(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Conversation, error) {
	if limit <= 0 {
		limit = 20
	}
	if spaceSlugs == nil {
		spaceSlugs = []string{}
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.conversationsHasSpaceSlug {
		const q = `
SELECT c.id::text, c.org_id::text, c.space_id::text, c.space_slug, COALESCE(c.group_id::text, ''), c.slug, c.title, c.topic,
       c.kind, c.mode, c.visibility, c.posting_policy, c.status, COALESCE(c.owner_id::text, ''), c.pinned, c.last_seq, c.last_message_at, c.created_at, c.updated_at
FROM app_workspace_hub_chat.conversations c
WHERE (COALESCE(cardinality($1::text[]), 0) = 0 OR c.space_slug = ANY($1::text[]))
  AND (
    $2 = ''
    OR c.title ILIKE '%' || $2 || '%'
    OR c.topic ILIKE '%' || $2 || '%'
    OR EXISTS (
      SELECT 1
      FROM app_workspace_hub_chat.conversation_messages m
      WHERE m.conversation_id = c.id
        AND m.deleted_at IS NULL
        AND m.content_md ILIKE '%' || $2 || '%'
    )
  )
ORDER BY c.updated_at DESC
LIMIT $3`
		rows, err = s.pool.Query(ctx, q, spaceSlugs, query, limit)
	} else {
		const q = `
SELECT c.id::text, c.org_id::text, c.space_id::text, ''::text, COALESCE(c.group_id::text, ''), c.slug, c.title, c.topic,
       c.kind, c.mode, c.visibility, c.posting_policy, c.status, COALESCE(c.owner_id::text, ''), c.pinned, c.last_seq, c.last_message_at, c.created_at, c.updated_at
FROM app_workspace_hub_chat.conversations c
WHERE (
    $1 = ''
    OR c.title ILIKE '%' || $1 || '%'
    OR c.topic ILIKE '%' || $1 || '%'
    OR EXISTS (
      SELECT 1
      FROM app_workspace_hub_chat.conversation_messages m
      WHERE m.conversation_id = c.id
        AND m.deleted_at IS NULL
        AND m.content_md ILIKE '%' || $1 || '%'
    )
  )
ORDER BY c.updated_at DESC
LIMIT $2`
		rows, err = s.pool.Query(ctx, q, query, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanConversations(rows)
}

func (s *PGStore) DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error) {
	if !suitekit.IsUUID(spaceID) {
		spaceID = ""
	}
	spaceSlug = strings.TrimSpace(spaceSlug)
	if spaceID == "" && spaceSlug == "" {
		return 0, nil
	}
	var total int64
	if s.conversationsHasSpaceSlug {
		ct1, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.conversations WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct1.RowsAffected()
	} else if spaceID != "" {
		ct1, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.conversations WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct1.RowsAffected()
	}

	if s.groupsHasSpaceSlug {
		ct2, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.conversation_groups WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct2.RowsAffected()
	} else if spaceID != "" {
		ct2, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.conversation_groups WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct2.RowsAffected()
	}

	if s.agentProfilesHasSpaceSlug {
		ct3, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.agent_profiles WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct3.RowsAffected()
	} else if spaceID != "" {
		ct3, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.agent_profiles WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct3.RowsAffected()
	}
	return int(total), nil
}

func scanConversations(rows pgx.Rows) ([]Conversation, error) {
	var out []Conversation
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(
			&c.ID, &c.OrgID, &c.SpaceID, &c.SpaceSlug, &c.GroupID, &c.Slug, &c.Title, &c.Topic,
			&c.Kind, &c.Mode, &c.Visibility, &c.PostingPolicy, &c.Status, &c.OwnerID, &c.Pinned,
			&c.LastSeq, &c.LastMessageAt, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
