package hubchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore persists workspace-hub-chat strictly inside app_workspace_hub_chat.*.
type PGStore struct {
	pool                        *suitekit.TenantPool
	nodeID                      string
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
		pool:                        suitekit.NewTenantPool(pool),
		nodeID:                      suitekit.NewUUID(),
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

func (s *PGStore) groupSpaceSlugExpr() string {
	if s.groupsHasSpaceSlug {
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

// NodeID returns this PGStore instance's unique node identifier for PG LISTEN/NOTIFY echo suppression.
func (s *PGStore) NodeID() string { return s.nodeID }

// StartListener opens a dedicated PG connection, subscribes to PGNotifyChannel via LISTEN,
// and dispatches remote notifications to onNotify until ctx is canceled.
func (s *PGStore) StartListener(ctx context.Context, onNotify func(PGNotifyPayload)) error {
	if s == nil || s.pool == nil || onNotify == nil {
		return nil
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := s.listenOnce(ctx, onNotify)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
}

func (s *PGStore) listenOnce(ctx context.Context, onNotify func(PGNotifyPayload)) error {
	conn, err := s.pool.RawPool().Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "LISTEN "+PGNotifyChannel); err != nil {
		return err
	}
	for {
		notif, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var payload PGNotifyPayload
		if err := json.Unmarshal([]byte(notif.Payload), &payload); err != nil {
			continue
		}
		if payload.NodeID == s.nodeID {
			continue
		}
		onNotify(payload)
	}
}

func (s *PGStore) notifyTx(ctx context.Context, tx pgx.Tx, convID, eventType string, seq, msgID int64) {
	if tx == nil || convID == "" || eventType == "" {
		return
	}
	raw, err := json.Marshal(PGNotifyPayload{
		NodeID:         s.nodeID,
		ConversationID: convID,
		EventType:      eventType,
		Seq:            seq,
		MessageID:      msgID,
	})
	if err != nil || len(raw) > 7500 {
		return
	}
	_, _ = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, PGNotifyChannel, string(raw))
}

func (s *PGStore) notifyPool(ctx context.Context, convID, eventType string, seq, msgID int64) {
	if s.pool == nil || convID == "" || eventType == "" {
		return
	}
	raw, err := json.Marshal(PGNotifyPayload{
		NodeID:         s.nodeID,
		ConversationID: convID,
		EventType:      eventType,
		Seq:            seq,
		MessageID:      msgID,
	})
	if err != nil || len(raw) > 7500 {
		return
	}
	_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, PGNotifyChannel, string(raw))
}

// --- Groups ---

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
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q, g.ID, g.OrgID, g.SpaceID, g.SpaceSlug, g.Slug, g.Name, g.SortOrder, g.CollapsedDefault).Scan(&g.CreatedAt, &g.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_hub_chat.conversation_groups
  (id, org_id, space_id, slug, name, sort_order, collapsed_default)
VALUES ($1,$2,$3,$4,$5,$6,$7)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q, g.ID, g.OrgID, g.SpaceID, g.Slug, g.Name, g.SortOrder, g.CollapsedDefault).Scan(&g.CreatedAt, &g.UpdatedAt)
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *PGStore) GetGroup(ctx context.Context, id string) (*ConversationGroup, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, slug, name, sort_order, collapsed_default, created_at, updated_at
FROM app_workspace_hub_chat.conversation_groups
WHERE id = $1::uuid`, s.groupSpaceSlugExpr())
	var g ConversationGroup
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&g.ID, &g.OrgID, &g.SpaceID, &g.SpaceSlug, &g.Slug, &g.Name,
		&g.SortOrder, &g.CollapsedDefault, &g.CreatedAt, &g.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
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
SELECT id::text, org_id::text, space_id::text, space_slug, slug, name, sort_order, collapsed_default, created_at, updated_at
FROM app_workspace_hub_chat.conversation_groups
WHERE ($1 = '' OR space_slug = $1)
ORDER BY sort_order ASC, created_at ASC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, slug, name, sort_order, collapsed_default, created_at, updated_at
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
		if err := rows.Scan(&g.ID, &g.OrgID, &g.SpaceID, &g.SpaceSlug, &g.Slug, &g.Name, &g.SortOrder, &g.CollapsedDefault, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PGStore) UpdateGroup(ctx context.Context, id string, in UpdateGroupInput) (*ConversationGroup, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	g, err := s.GetGroup(ctx, id)
	if err != nil {
		return nil, err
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
	const q = `
UPDATE app_workspace_hub_chat.conversation_groups
SET name = $2, sort_order = $3, collapsed_default = $4, updated_at = now()
WHERE id = $1::uuid
RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, g.ID, g.Name, g.SortOrder, g.CollapsedDefault).Scan(&g.UpdatedAt); err != nil {
		return nil, err
	}
	return g, nil
}

func (s *PGStore) DeleteGroup(ctx context.Context, id string) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.conversation_groups WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Conversations ---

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
	policyRaw := marshalJSONDefault(c.Policy, "{}")

	var err error
	if s.conversationsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_hub_chat.conversations
  (id, org_id, space_id, space_slug, group_id, origin, source_driver, slug, title, topic, description_md, icon,
   kind, mode, visibility, posting_policy, status, owner_id, pinned, policy)
VALUES ($1,$2,$3,$4,NULLIF($5,'')::uuid,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,NULLIF($18,'')::uuid,$19,$20)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			c.ID, c.OrgID, c.SpaceID, c.SpaceSlug, c.GroupID, c.Origin, c.SourceDriver, c.Slug, c.Title, c.Topic,
			c.DescriptionMD, c.Icon, c.Kind, c.Mode, c.Visibility, c.PostingPolicy, c.Status, c.OwnerID, c.Pinned, policyRaw,
		).Scan(&c.CreatedAt, &c.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_hub_chat.conversations
  (id, org_id, space_id, group_id, origin, source_driver, slug, title, topic, description_md, icon,
   kind, mode, visibility, posting_policy, status, owner_id, pinned, policy)
VALUES ($1,$2,$3,NULLIF($4,'')::uuid,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,NULLIF($17,'')::uuid,$18,$19)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			c.ID, c.OrgID, c.SpaceID, c.GroupID, c.Origin, c.SourceDriver, c.Slug, c.Title, c.Topic,
			c.DescriptionMD, c.Icon, c.Kind, c.Mode, c.Visibility, c.PostingPolicy, c.Status, c.OwnerID, c.Pinned, policyRaw,
		).Scan(&c.CreatedAt, &c.UpdatedAt)
	}
	if err != nil {
		return nil, err
	}
	if suitekit.IsUUID(c.OwnerID) {
		_, _ = s.UpsertParticipant(ctx, Participant{ConversationID: c.ID, SubjectType: "user", SubjectID: c.OwnerID, Role: "owner"})
	}
	for _, p := range initialParticipants {
		p.ConversationID = c.ID
		_, _ = s.UpsertParticipant(ctx, p)
	}
	return &c, nil
}

func (s *PGStore) selectConversationCols(alias string) string {
	pref := ""
	if alias != "" {
		pref = alias + "."
	}
	spaceSlugExpr := "''::text"
	if s.conversationsHasSpaceSlug {
		spaceSlugExpr = pref + "space_slug"
	}
	return fmt.Sprintf(`
%sid::text, %sorg_id::text, %sspace_id::text, %s, COALESCE(%sgroup_id::text, ''), %sorigin, %ssource_driver,
%sslug, %stitle, %stopic, %sdescription_md, %sicon, %skind, %smode, %svisibility, %sposting_policy,
%sstatus, COALESCE(%sowner_id::text, ''), %spinned, %spolicy, %smemory_md, %smemory_version,
COALESCE(%ssummary_text, ''), %spinned_message_ids, %slast_seq, %slast_message_at, %sarchived_at,
%screated_at, %supdated_at`,
		pref, pref, pref, spaceSlugExpr, pref, pref, pref,
		pref, pref, pref, pref, pref, pref, pref, pref, pref,
		pref, pref, pref, pref, pref, pref,
		pref, pref, pref, pref, pref,
		pref, pref)
}

func scanConversationRow(scanner interface{ Scan(dest ...any) error }) (Conversation, error) {
	var c Conversation
	var policyRaw []byte
	err := scanner.Scan(
		&c.ID, &c.OrgID, &c.SpaceID, &c.SpaceSlug, &c.GroupID, &c.Origin, &c.SourceDriver,
		&c.Slug, &c.Title, &c.Topic, &c.DescriptionMD, &c.Icon, &c.Kind, &c.Mode, &c.Visibility, &c.PostingPolicy,
		&c.Status, &c.OwnerID, &c.Pinned, &policyRaw, &c.MemoryMD, &c.MemoryVersion,
		&c.SummaryText, &c.PinnedMessageIDs, &c.LastSeq, &c.LastMessageAt, &c.ArchivedAt,
		&c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return Conversation{}, err
	}
	if len(policyRaw) > 0 {
		_ = json.Unmarshal(policyRaw, &c.Policy)
	}
	c.Policy = c.Policy.Normalize()
	return c, nil
}

func scanConversations(rows pgx.Rows) ([]Conversation, error) {
	var out []Conversation
	for rows.Next() {
		c, err := scanConversationRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PGStore) GetConversation(ctx context.Context, id string) (*Conversation, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`SELECT %s FROM app_workspace_hub_chat.conversations WHERE id = $1::uuid`, s.selectConversationCols(""))
	c, err := scanConversationRow(s.pool.QueryRow(ctx, q, id))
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
	cols := s.selectConversationCols("")
	if s.conversationsHasSpaceSlug {
		q := fmt.Sprintf(`SELECT %s FROM app_workspace_hub_chat.conversations WHERE ($1 = '' OR space_slug = $1) ORDER BY pinned DESC, updated_at DESC`, cols)
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		q := fmt.Sprintf(`SELECT %s FROM app_workspace_hub_chat.conversations ORDER BY pinned DESC, updated_at DESC`, cols)
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanConversations(rows)
}

func (s *PGStore) UpdateConversation(ctx context.Context, id string, in UpdateConversationInput) (*Conversation, error) {
	c, err := s.GetConversation(ctx, id)
	if err != nil {
		return nil, err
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
	policyRaw := marshalJSONDefault(c.Policy, "{}")
	const q = `
UPDATE app_workspace_hub_chat.conversations
SET title = $2, topic = $3, description_md = $4, icon = $5, group_id = NULLIF($6, '')::uuid,
    mode = $7, visibility = $8, posting_policy = $9, status = $10, pinned = $11,
    policy = $12, archived_at = $13, updated_at = now()
WHERE id = $1::uuid
RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q,
		c.ID, c.Title, c.Topic, c.DescriptionMD, c.Icon, c.GroupID,
		c.Mode, c.Visibility, c.PostingPolicy, c.Status, c.Pinned,
		policyRaw, c.ArchivedAt,
	).Scan(&c.UpdatedAt); err != nil {
		return nil, err
	}
	s.notifyPool(ctx, c.ID, "conversation.updated", c.LastSeq, 0)
	return c, nil
}

func (s *PGStore) UpdateConversationMemory(ctx context.Context, id, memoryMD string) (*Conversation, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
UPDATE app_workspace_hub_chat.conversations
SET memory_md = $2, memory_version = memory_version + 1, updated_at = now()
WHERE id = $1::uuid
RETURNING %s`, s.selectConversationCols(""))
	c, err := scanConversationRow(s.pool.QueryRow(ctx, q, id, memoryMD))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *PGStore) UpdateConversationSummary(ctx context.Context, id, summaryText string) (*Conversation, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
UPDATE app_workspace_hub_chat.conversations
SET summary_text = $2, updated_at = now()
WHERE id = $1::uuid
RETURNING %s`, s.selectConversationCols(""))
	c, err := scanConversationRow(s.pool.QueryRow(ctx, q, id, summaryText))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *PGStore) DeleteConversation(ctx context.Context, id string) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_hub_chat.conversations WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Participants ---

func (s *PGStore) ListParticipants(ctx context.Context, conversationID string) ([]Participant, error) {
	if !suitekit.IsUUID(conversationID) {
		return nil, ErrNotFound
	}
	if _, err := s.GetConversation(ctx, conversationID); err != nil {
		return nil, err
	}
	const q = `
SELECT id::text, conversation_id::text, subject_type, subject_id::text, role, status,
       notification_level, COALESCE(display_name, ''), last_read_seq, joined_at
FROM app_workspace_hub_chat.conversation_participants
WHERE conversation_id = $1::uuid
ORDER BY joined_at ASC`
	rows, err := s.pool.Query(ctx, q, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Participant
	for rows.Next() {
		var p Participant
		if err := rows.Scan(&p.ID, &p.ConversationID, &p.SubjectType, &p.SubjectID, &p.Role, &p.Status, &p.NotificationLevel, &p.DisplayName, &p.LastReadSeq, &p.JoinedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PGStore) GetParticipant(ctx context.Context, conversationID, subjectType, subjectID string) (*Participant, error) {
	if !suitekit.IsUUID(conversationID) || !suitekit.IsUUID(strings.TrimSpace(subjectID)) {
		return nil, ErrNotFound
	}
	const q = `
SELECT id::text, conversation_id::text, subject_type, subject_id::text, role, status,
       notification_level, COALESCE(display_name, ''), last_read_seq, joined_at
FROM app_workspace_hub_chat.conversation_participants
WHERE conversation_id = $1::uuid AND subject_type = $2 AND subject_id = $3::uuid`
	var p Participant
	err := s.pool.QueryRow(ctx, q, conversationID, subjectType, subjectID).Scan(
		&p.ID, &p.ConversationID, &p.SubjectType, &p.SubjectID, &p.Role, &p.Status,
		&p.NotificationLevel, &p.DisplayName, &p.LastReadSeq, &p.JoinedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *PGStore) UpsertParticipant(ctx context.Context, p Participant) (*Participant, error) {
	if !suitekit.IsUUID(p.ConversationID) || !suitekit.IsUUID(p.SubjectID) {
		return nil, fmt.Errorf("%w: valid UUID conversation_id and subject_id are required", ErrInvalidInput)
	}
	if err := normalizeParticipantFields(&p); err != nil {
		return nil, err
	}
	const q = `
INSERT INTO app_workspace_hub_chat.conversation_participants
  (conversation_id, subject_type, subject_id, role, status, notification_level, display_name)
VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6, $7)
ON CONFLICT (conversation_id, subject_type, subject_id) DO UPDATE
SET role = EXCLUDED.role,
    status = EXCLUDED.status,
    notification_level = EXCLUDED.notification_level,
    display_name = CASE WHEN COALESCE(EXCLUDED.display_name, '') <> '' THEN EXCLUDED.display_name ELSE app_workspace_hub_chat.conversation_participants.display_name END,
    left_at = CASE WHEN EXCLUDED.status = 'left' THEN now() ELSE NULL END
RETURNING id::text, last_read_seq, joined_at`
	if err := s.pool.QueryRow(ctx, q, p.ConversationID, p.SubjectType, p.SubjectID, p.Role, p.Status, p.NotificationLevel, p.DisplayName).Scan(&p.ID, &p.LastReadSeq, &p.JoinedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *PGStore) UpdateParticipant(ctx context.Context, conversationID, participantID string, in UpdateParticipantInput) (*Participant, error) {
	if !suitekit.IsUUID(conversationID) || !suitekit.IsUUID(participantID) {
		return nil, ErrNotFound
	}
	const fetchQ = `
SELECT id::text, conversation_id::text, subject_type, subject_id::text, role, status,
       notification_level, COALESCE(display_name, ''), last_read_seq, joined_at
FROM app_workspace_hub_chat.conversation_participants
WHERE conversation_id = $1::uuid AND (id = $2::uuid OR subject_id = $2::uuid)
LIMIT 1`
	var p Participant
	err := s.pool.QueryRow(ctx, fetchQ, conversationID, participantID).Scan(
		&p.ID, &p.ConversationID, &p.SubjectType, &p.SubjectID, &p.Role, &p.Status,
		&p.NotificationLevel, &p.DisplayName, &p.LastReadSeq, &p.JoinedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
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
	const updQ = `
UPDATE app_workspace_hub_chat.conversation_participants
SET role = $2, status = $3, notification_level = $4, display_name = $5,
    left_at = CASE WHEN $3 = 'left' THEN now() ELSE NULL END
WHERE id = $1::uuid`
	if _, err := s.pool.Exec(ctx, updQ, p.ID, p.Role, p.Status, p.NotificationLevel, p.DisplayName); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *PGStore) RemoveParticipant(ctx context.Context, conversationID, participantID string) error {
	if !suitekit.IsUUID(conversationID) || !suitekit.IsUUID(participantID) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversation_participants
SET status = 'left', left_at = now()
WHERE conversation_id = $1::uuid AND (id = $2::uuid OR subject_id = $2::uuid)`, conversationID, participantID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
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

// --- Messages & Threads ---

const selectMessageCols = `
m.id, m.conversation_id::text, m.seq, COALESCE(m.external_message_id, ''), m.direction,
m.sender_type, COALESCE(NULLIF(m.tool_meta->>'sender_id', ''), cp.subject_id::text, ''),
m.message_kind, m.content_md, m.refs, m.citations, m.reactions, m.tool_meta, m.token_usage,
COALESCE(m.run_id::text, ''), m.status, COALESCE(m.error, ''), m.pinned,
COALESCE(m.parent_message_id, 0), m.broadcast_to_channel, m.reply_count, m.last_reply_at,
m.last_reply_seq, m.thread_status, m.thread_title, m.thread_summary,
m.sent_at, m.edited_at, m.deleted_at, m.completed_at, m.redacted_at`

func scanMessageRow(scanner interface{ Scan(dest ...any) error }) (Message, error) {
	var (
		m                                              Message
		refsRaw, citationsRaw, reactionsRaw            []byte
		toolMetaRaw, tokenUsageRaw                     []byte
	)
	err := scanner.Scan(
		&m.ID, &m.ConversationID, &m.Seq, &m.ExternalMessageID, &m.Direction,
		&m.SenderType, &m.SenderID,
		&m.MessageKind, &m.ContentMD, &refsRaw, &citationsRaw, &reactionsRaw, &toolMetaRaw, &tokenUsageRaw,
		&m.RunID, &m.Status, &m.Error, &m.Pinned,
		&m.ParentMessageID, &m.BroadcastToChannel, &m.ReplyCount, &m.LastReplyAt,
		&m.LastReplySeq, &m.ThreadStatus, &m.ThreadTitle, &m.ThreadSummary,
		&m.SentAt, &m.EditedAt, &m.DeletedAt, &m.CompletedAt, &m.RedactedAt,
	)
	if err != nil {
		return Message{}, err
	}
	if len(refsRaw) > 0 {
		_ = json.Unmarshal(refsRaw, &m.Refs)
	}
	if len(citationsRaw) > 0 {
		_ = json.Unmarshal(citationsRaw, &m.Citations)
	}
	if len(reactionsRaw) > 0 {
		_ = json.Unmarshal(reactionsRaw, &m.Reactions)
	}
	if len(toolMetaRaw) > 0 {
		_ = json.Unmarshal(toolMetaRaw, &m.ToolMeta)
	}
	if len(tokenUsageRaw) > 0 {
		_ = json.Unmarshal(tokenUsageRaw, &m.TokenUsage)
	}
	return m, nil
}

func (s *PGStore) AppendMessage(ctx context.Context, msg Message) (*Message, error) {
	if !suitekit.IsUUID(msg.ConversationID) {
		return nil, fmt.Errorf("%w: valid conversation_id is required", ErrInvalidInput)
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

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if msg.ParentMessageID > 0 {
		var parentExists bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM app_workspace_hub_chat.conversation_messages
  WHERE id = $1 AND conversation_id = $2::uuid AND deleted_at IS NULL
)`, msg.ParentMessageID, msg.ConversationID).Scan(&parentExists); err != nil {
			return nil, err
		}
		if !parentExists {
			return nil, fmt.Errorf("%w: parent_message_id %d not found in conversation", ErrInvalidInput, msg.ParentMessageID)
		}
	}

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

	// Resolve sender_participant_id when SenderID is a UUID matching an existing participant.
	var senderPartID string
	if suitekit.IsUUID(strings.TrimSpace(msg.SenderID)) &&
		(msg.SenderType == "user" || msg.SenderType == "agent" || msg.SenderType == "contact") {
		_ = tx.QueryRow(ctx, `
SELECT id::text
FROM app_workspace_hub_chat.conversation_participants
WHERE conversation_id = $1::uuid AND subject_type = $2 AND subject_id = $3::uuid
LIMIT 1`, msg.ConversationID, msg.SenderType, msg.SenderID).Scan(&senderPartID)
	}

	// Persist SenderID in tool_meta JSONB as well so both UUIDs and non-UUID slugs round-trip losslessly.
	toolMeta := make(map[string]any, len(msg.ToolMeta)+1)
	for k, v := range msg.ToolMeta {
		toolMeta[k] = v
	}
	if strings.TrimSpace(msg.SenderID) != "" {
		toolMeta["sender_id"] = strings.TrimSpace(msg.SenderID)
	}
	toolMetaRaw := marshalJSONDefault(toolMeta, "{}")
	refsRaw := marshalJSONDefault(msg.Refs, "[]")
	citationsRaw := marshalJSONDefault(msg.Citations, "[]")
	reactionsRaw := marshalJSONDefault(msg.Reactions, "{}")
	tokenUsageRaw := marshalJSONDefault(msg.TokenUsage, "{}")

	validMentions := make([]string, 0, len(msg.Mentions))
	for _, mu := range msg.Mentions {
		if suitekit.IsUUID(strings.TrimSpace(mu)) {
			validMentions = append(validMentions, strings.TrimSpace(mu))
		}
	}
	runID := strings.TrimSpace(msg.RunID)
	if !suitekit.IsUUID(runID) {
		runID = ""
	}

	const ins = `
INSERT INTO app_workspace_hub_chat.conversation_messages
  (conversation_id, seq, external_message_id, direction, sender_participant_id, sender_type,
   message_kind, content_md, mentions, refs, citations, reactions, tool_meta, token_usage,
   run_id, status, parent_message_id, broadcast_to_channel, search_tokens, completed_at)
VALUES ($1::uuid, $2, NULLIF($3,''), $4, NULLIF($5,'')::uuid, $6,
        $7, $8, $9::uuid[], $10::jsonb, $11::jsonb, $12::jsonb, $13::jsonb, $14::jsonb,
        NULLIF($15,'')::uuid, $16, NULLIF($17, 0), $18, to_tsvector('simple', $8),
        CASE WHEN $16 = 'complete' THEN now() ELSE NULL END)
RETURNING id, sent_at, completed_at`
	if err := tx.QueryRow(ctx, ins,
		msg.ConversationID, msg.Seq, msg.ExternalMessageID, msg.Direction, senderPartID, msg.SenderType,
		msg.MessageKind, msg.ContentMD, validMentions, refsRaw, citationsRaw, reactionsRaw, toolMetaRaw, tokenUsageRaw,
		runID, msg.Status, msg.ParentMessageID, msg.BroadcastToChannel,
	).Scan(&msg.ID, &msg.SentAt, &msg.CompletedAt); err != nil {
		return nil, err
	}
	if msg.ParentMessageID > 0 {
		_, _ = tx.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversation_messages
SET reply_count = reply_count + 1, last_reply_at = now(), last_reply_seq = $2
WHERE id = $1`, msg.ParentMessageID, msg.Seq)
	}
	s.notifyTx(ctx, tx, msg.ConversationID, "message.created", msg.Seq, msg.ID)
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	msg.ToolMeta = toolMeta
	return &msg, nil
}

func (s *PGStore) GetMessage(ctx context.Context, conversationID string, msgID int64) (*Message, error) {
	if !suitekit.IsUUID(conversationID) || msgID <= 0 {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_hub_chat.conversation_messages m
LEFT JOIN app_workspace_hub_chat.conversation_participants cp ON cp.id = m.sender_participant_id
WHERE m.conversation_id = $1::uuid AND m.id = $2 AND m.deleted_at IS NULL`, selectMessageCols)
	m, err := scanMessageRow(s.pool.QueryRow(ctx, q, conversationID, msgID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PGStore) ListMessages(ctx context.Context, conversationID string, limit int) ([]Message, error) {
	return s.ListMessagesPage(ctx, conversationID, MessageListFilter{Limit: limit})
}

func (s *PGStore) ListMessagesPage(ctx context.Context, conversationID string, filter MessageListFilter) ([]Message, error) {
	if _, err := s.GetConversation(ctx, conversationID); err != nil {
		return nil, err
	}
	limit := normalizeMessageLimit(filter.Limit)

	var (
		conds = []string{"m.conversation_id = $1::uuid", "m.deleted_at IS NULL"}
		args  = []any{conversationID}
		argN  = 2
	)
	if filter.AfterSeq > 0 {
		conds = append(conds, fmt.Sprintf("m.seq > $%d", argN))
		args = append(args, filter.AfterSeq)
		argN++
	}
	if filter.BeforeSeq > 0 {
		conds = append(conds, fmt.Sprintf("m.seq < $%d", argN))
		args = append(args, filter.BeforeSeq)
		argN++
	}
	if filter.ParentMessageID > 0 {
		conds = append(conds, fmt.Sprintf("m.parent_message_id = $%d", argN))
		args = append(args, filter.ParentMessageID)
		argN++
	} else if filter.TopLevelOnly {
		conds = append(conds, "(m.parent_message_id IS NULL OR m.broadcast_to_channel = true)")
	}
	if filter.PinnedOnly {
		conds = append(conds, "m.pinned = true")
	}

	whereClause := strings.Join(conds, " AND ")
	args = append(args, limit)
	limitPlaceholder := fmt.Sprintf("$%d", argN)

	var q string
	if filter.AfterSeq > 0 {
		q = fmt.Sprintf(`
SELECT %s
FROM app_workspace_hub_chat.conversation_messages m
LEFT JOIN app_workspace_hub_chat.conversation_participants cp ON cp.id = m.sender_participant_id
WHERE %s
ORDER BY m.seq ASC
LIMIT %s`, selectMessageCols, whereClause, limitPlaceholder)
	} else {
		q = fmt.Sprintf(`
SELECT * FROM (
  SELECT %s
  FROM app_workspace_hub_chat.conversation_messages m
  LEFT JOIN app_workspace_hub_chat.conversation_participants cp ON cp.id = m.sender_participant_id
  WHERE %s
  ORDER BY m.seq DESC
  LIMIT %s
) sub
ORDER BY seq ASC`, selectMessageCols, whereClause, limitPlaceholder)
	}

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessageRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PGStore) EditMessage(ctx context.Context, conversationID string, msgID int64, contentMD string) (*Message, error) {
	contentMD = strings.TrimSpace(contentMD)
	if contentMD == "" {
		return nil, fmt.Errorf("%w: content_md is required", ErrInvalidInput)
	}
	if !suitekit.IsUUID(conversationID) || msgID <= 0 {
		return nil, ErrNotFound
	}
	cur, err := s.GetMessage(ctx, conversationID, msgID)
	if err != nil {
		return nil, err
	}
	if cur.Status == "redacted" {
		return nil, fmt.Errorf("%w: cannot edit redacted message", ErrConflict)
	}
	const q = `
UPDATE app_workspace_hub_chat.conversation_messages
SET content_md = $3, search_tokens = to_tsvector('simple', $3), edited_at = now()
WHERE conversation_id = $1::uuid AND id = $2 AND deleted_at IS NULL`
	if _, err := s.pool.Exec(ctx, q, conversationID, msgID, contentMD); err != nil {
		return nil, err
	}
	updated, err := s.GetMessage(ctx, conversationID, msgID)
	if err != nil {
		return nil, err
	}
	s.notifyPool(ctx, conversationID, "message.updated", updated.Seq, updated.ID)
	return updated, nil
}

func (s *PGStore) RetractMessage(ctx context.Context, conversationID string, msgID int64) (*Message, error) {
	if !suitekit.IsUUID(conversationID) || msgID <= 0 {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var seq int64
	err = tx.QueryRow(ctx, `
UPDATE app_workspace_hub_chat.conversation_messages
SET content_md = '[message retracted]', search_tokens = ''::tsvector,
    status = 'redacted', redacted_at = now(), pinned = false
WHERE conversation_id = $1::uuid AND id = $2 AND deleted_at IS NULL
RETURNING seq`, conversationID, msgID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_, _ = tx.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversations
SET pinned_message_ids = array_remove(pinned_message_ids, $2), updated_at = now()
WHERE id = $1::uuid`, conversationID, msgID)
	s.notifyTx(ctx, tx, conversationID, "message.retracted", seq, msgID)
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, conversationID, msgID)
}

func (s *PGStore) ToggleReaction(ctx context.Context, conversationID string, msgID int64, emoji, userID string) (*Message, error) {
	emoji = strings.TrimSpace(emoji)
	userID = strings.TrimSpace(userID)
	if emoji == "" || userID == "" {
		return nil, fmt.Errorf("%w: emoji and user_id are required", ErrInvalidInput)
	}
	cur, err := s.GetMessage(ctx, conversationID, msgID)
	if err != nil {
		return nil, err
	}
	nextReactions := toggleReactionMap(cur.Reactions, emoji, userID)
	raw := marshalJSONDefault(nextReactions, "{}")
	if _, err := s.pool.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversation_messages
SET reactions = $3::jsonb
WHERE conversation_id = $1::uuid AND id = $2 AND deleted_at IS NULL`, conversationID, msgID, raw); err != nil {
		return nil, err
	}
	cur.Reactions = nextReactions
	s.notifyPool(ctx, conversationID, "message.reaction", cur.Seq, cur.ID)
	return cur, nil
}

func (s *PGStore) SetMessagePinned(ctx context.Context, conversationID string, msgID int64, pinned bool) (*Message, error) {
	if !suitekit.IsUUID(conversationID) || msgID <= 0 {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var seq int64
	err = tx.QueryRow(ctx, `
UPDATE app_workspace_hub_chat.conversation_messages
SET pinned = $3
WHERE conversation_id = $1::uuid AND id = $2 AND deleted_at IS NULL
RETURNING seq`, conversationID, msgID, pinned).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if pinned {
		_, _ = tx.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversations
SET pinned_message_ids = CASE
      WHEN $2 = ANY(pinned_message_ids) THEN pinned_message_ids
      ELSE array_append(pinned_message_ids, $2)
    END,
    updated_at = now()
WHERE id = $1::uuid`, conversationID, msgID)
	} else {
		_, _ = tx.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversations
SET pinned_message_ids = array_remove(pinned_message_ids, $2), updated_at = now()
WHERE id = $1::uuid`, conversationID, msgID)
	}
	s.notifyTx(ctx, tx, conversationID, "message.pinned", seq, msgID)
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, conversationID, msgID)
}

func (s *PGStore) UpdateThreadMeta(ctx context.Context, conversationID string, rootMsgID int64, in ThreadMetaUpdate) (*Message, error) {
	cur, err := s.GetMessage(ctx, conversationID, rootMsgID)
	if err != nil {
		return nil, err
	}
	if in.ThreadStatus != nil {
		st := strings.ToLower(strings.TrimSpace(*in.ThreadStatus))
		if st != "open" && st != "resolved" && st != "archived" {
			return nil, fmt.Errorf("%w: invalid thread_status %q", ErrInvalidInput, *in.ThreadStatus)
		}
		cur.ThreadStatus = st
	}
	if in.ThreadTitle != nil {
		cur.ThreadTitle = strings.TrimSpace(*in.ThreadTitle)
	}
	if in.ThreadSummary != nil {
		cur.ThreadSummary = strings.TrimSpace(*in.ThreadSummary)
	}
	if _, err := s.pool.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversation_messages
SET thread_status = $3, thread_title = $4, thread_summary = $5
WHERE conversation_id = $1::uuid AND id = $2 AND deleted_at IS NULL`,
		conversationID, rootMsgID, cur.ThreadStatus, cur.ThreadTitle, cur.ThreadSummary,
	); err != nil {
		return nil, err
	}
	return cur, nil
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
    search_tokens = CASE WHEN $2 <> '' THEN to_tsvector('simple', $2) ELSE search_tokens END,
    status = $3,
    error = NULLIF($4, ''),
    completed_at = now()
WHERE run_id = $1::uuid
RETURNING id, conversation_id::text, seq`
	var msgID, seq int64
	var convID string
	err := s.pool.QueryRow(ctx, q, runID, contentMD, status, errMsg).Scan(&msgID, &convID, &seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	s.notifyPool(ctx, convID, "agent.run.completed", seq, msgID)
	return s.GetMessage(ctx, convID, msgID)
}

func (s *PGStore) HasExternalMessage(ctx context.Context, conversationID, externalMessageID string) (bool, error) {
	externalMessageID = strings.TrimSpace(externalMessageID)
	if !suitekit.IsUUID(conversationID) || externalMessageID == "" {
		return false, nil
	}
	var exists bool
	err := s.pool.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM app_workspace_hub_chat.conversation_messages
  WHERE conversation_id = $1::uuid AND external_message_id = $2
)`, conversationID, externalMessageID).Scan(&exists)
	return exists, err
}

// --- Read cursors & Unread Summary ---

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

func (s *PGStore) UnreadSummary(ctx context.Context, orgID, userID, spaceSlug string) (*UnreadSummary, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	orgID = strings.TrimSpace(orgID)
	userID = strings.TrimSpace(userID)
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(userID) {
		return &UnreadSummary{Conversations: []UnreadSummaryItem{}}, nil
	}
	spaceSlugExpr := "''::text"
	spaceFilter := "true"
	if s.conversationsHasSpaceSlug {
		spaceSlugExpr = "c.space_slug"
		spaceFilter = "($3 = '' OR c.space_slug = $3)"
	}
	q := fmt.Sprintf(`
SELECT c.id::text, %s, c.title, c.last_seq, COALESCE(p.last_read_seq, 0),
       GREATEST(c.last_seq - COALESCE(p.last_read_seq, 0), 0) AS unread_count
FROM app_workspace_hub_chat.conversations c
LEFT JOIN app_workspace_hub_chat.conversation_participants p
  ON p.conversation_id = c.id AND p.subject_type = 'user' AND p.subject_id = $2::uuid
WHERE c.org_id = $1::uuid
  AND %s
  AND (
    c.visibility = 'space'
    OR c.owner_id = $2::uuid
    OR (p.id IS NOT NULL AND p.status <> 'left')
  )
ORDER BY unread_count DESC, c.updated_at DESC`, spaceSlugExpr, spaceFilter)
	rows, err := s.pool.Query(ctx, q, orgID, userID, spaceSlug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &UnreadSummary{Conversations: make([]UnreadSummaryItem, 0)}
	for rows.Next() {
		var item UnreadSummaryItem
		if err := rows.Scan(&item.ConversationID, &item.SpaceSlug, &item.Title, &item.LastSeq, &item.LastReadSeq, &item.UnreadCount); err != nil {
			return nil, err
		}
		out.TotalUnread += item.UnreadCount
		out.Conversations = append(out.Conversations, item)
	}
	return out, rows.Err()
}

// --- Agent Profiles (strictly org-scoped) ---

func (s *PGStore) UpsertAgentProfile(ctx context.Context, prof AgentProfile) (*AgentProfile, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, prof.OrgID, "")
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
	toolScopeRaw := marshalJSONDefault(prof.ToolScope, "{}")
	defaultPolicyRaw := marshalJSONDefault(prof.DefaultPolicy, "{}")
	capabilitiesRaw := marshalJSONDefault(prof.Capabilities, "{}")
	nodeSelectorRaw := marshalJSONDefault(prof.NodeSelector, "{}")

	var err error
	switch {
	case s.agentProfilesHasSpaceSlug && s.agentProfilesHasBillingMode:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, space_slug, slug, name, kind, engine, model_alias, billing_mode, persona_md, avatar_ref, capabilities, tool_scope, default_policy, node_selector, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, NULLIF($8,''), $9, $10, NULLIF($11,''), $12, $13, $14, $15, $16, NULLIF($17,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, kind = EXCLUDED.kind, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias,
    billing_mode = EXCLUDED.billing_mode, persona_md = EXCLUDED.persona_md, avatar_ref = EXCLUDED.avatar_ref,
    capabilities = EXCLUDED.capabilities, tool_scope = EXCLUDED.tool_scope, default_policy = EXCLUDED.default_policy,
    node_selector = EXCLUDED.node_selector, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.SpaceSlug, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.BillingMode, prof.PersonaMD, prof.AvatarRef, capabilitiesRaw, toolScopeRaw, defaultPolicyRaw, nodeSelectorRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	case !s.agentProfilesHasSpaceSlug && s.agentProfilesHasBillingMode:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, slug, name, kind, engine, model_alias, billing_mode, persona_md, avatar_ref, capabilities, tool_scope, default_policy, node_selector, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, NULLIF($7,''), $8, $9, NULLIF($10,''), $11, $12, $13, $14, $15, NULLIF($16,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, kind = EXCLUDED.kind, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias,
    billing_mode = EXCLUDED.billing_mode, persona_md = EXCLUDED.persona_md, avatar_ref = EXCLUDED.avatar_ref,
    capabilities = EXCLUDED.capabilities, tool_scope = EXCLUDED.tool_scope, default_policy = EXCLUDED.default_policy,
    node_selector = EXCLUDED.node_selector, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.BillingMode, prof.PersonaMD, prof.AvatarRef, capabilitiesRaw, toolScopeRaw, defaultPolicyRaw, nodeSelectorRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	case s.agentProfilesHasSpaceSlug && !s.agentProfilesHasBillingMode:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, space_slug, slug, name, kind, engine, model_alias, persona_md, avatar_ref, capabilities, tool_scope, default_policy, node_selector, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, NULLIF($8,''), $9, NULLIF($10,''), $11, $12, $13, $14, $15, NULLIF($16,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, kind = EXCLUDED.kind, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias,
    persona_md = EXCLUDED.persona_md, avatar_ref = EXCLUDED.avatar_ref,
    capabilities = EXCLUDED.capabilities, tool_scope = EXCLUDED.tool_scope, default_policy = EXCLUDED.default_policy,
    node_selector = EXCLUDED.node_selector, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.SpaceSlug, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.PersonaMD, prof.AvatarRef, capabilitiesRaw, toolScopeRaw, defaultPolicyRaw, nodeSelectorRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	default:
		const q = `
INSERT INTO app_workspace_hub_chat.agent_profiles
  (org_id, space_id, slug, name, kind, engine, model_alias, persona_md, avatar_ref, capabilities, tool_scope, default_policy, node_selector, status, created_by)
VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, NULLIF($7,''), $8, NULLIF($9,''), $10, $11, $12, $13, $14, NULLIF($15,'')::uuid)
ON CONFLICT (org_id, slug) DO UPDATE
SET name = EXCLUDED.name, kind = EXCLUDED.kind, engine = EXCLUDED.engine, model_alias = EXCLUDED.model_alias,
    persona_md = EXCLUDED.persona_md, avatar_ref = EXCLUDED.avatar_ref,
    capabilities = EXCLUDED.capabilities, tool_scope = EXCLUDED.tool_scope, default_policy = EXCLUDED.default_policy,
    node_selector = EXCLUDED.node_selector, status = EXCLUDED.status, updated_at = now()
RETURNING id::text, created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			prof.OrgID, prof.SpaceID, prof.Slug, prof.Name, prof.Kind, prof.Engine,
			prof.ModelAlias, prof.PersonaMD, prof.AvatarRef, capabilitiesRaw, toolScopeRaw, defaultPolicyRaw, nodeSelectorRaw, prof.Status, prof.CreatedBy,
		).Scan(&prof.ID, &prof.CreatedAt, &prof.UpdatedAt)
	}
	if err != nil {
		return nil, err
	}
	return &prof, nil
}

func scanAgentProfileRow(scanner interface{ Scan(dest ...any) error }) (AgentProfile, error) {
	var (
		a                                                                AgentProfile
		capabilitiesRaw, toolScopeRaw, defaultPolicyRaw, nodeSelectorRaw []byte
	)
	err := scanner.Scan(
		&a.ID, &a.OrgID, &a.SpaceID, &a.SpaceSlug, &a.Slug, &a.Name, &a.Kind, &a.Engine,
		&a.ModelAlias, &a.BillingMode, &a.PersonaMD, &a.AvatarRef,
		&capabilitiesRaw, &toolScopeRaw, &defaultPolicyRaw, &nodeSelectorRaw,
		&a.Status, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return AgentProfile{}, err
	}
	_ = json.Unmarshal(capabilitiesRaw, &a.Capabilities)
	_ = json.Unmarshal(toolScopeRaw, &a.ToolScope)
	_ = json.Unmarshal(defaultPolicyRaw, &a.DefaultPolicy)
	_ = json.Unmarshal(nodeSelectorRaw, &a.NodeSelector)
	return a, nil
}

func (s *PGStore) GetAgentProfileByID(ctx context.Context, orgID, id string) (*AgentProfile, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), %s, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, COALESCE(avatar_ref, ''),
       capabilities, tool_scope, default_policy, node_selector,
       status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
WHERE org_id = $1::uuid AND id = $2::uuid`, s.agentProfileSpaceSlugExpr(), s.agentProfileBillingModeExpr())
	a, err := scanAgentProfileRow(s.pool.QueryRow(ctx, q, orgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetAgentProfileBySlug strictly enforces org_id tenant scoping to prevent cross-tenant leakage/collision.
func (s *PGStore) GetAgentProfileBySlug(ctx context.Context, orgID, slug string) (*AgentProfile, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	orgID = strings.TrimSpace(orgID)
	slug = strings.TrimSpace(slug)
	if !suitekit.IsUUID(orgID) || slug == "" {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), %s, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, COALESCE(avatar_ref, ''),
       capabilities, tool_scope, default_policy, node_selector,
       status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
WHERE org_id = $1::uuid AND slug = $2
LIMIT 1`, s.agentProfileSpaceSlugExpr(), s.agentProfileBillingModeExpr())
	a, err := scanAgentProfileRow(s.pool.QueryRow(ctx, q, orgID, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *PGStore) ListAgentProfiles(ctx context.Context, orgID, spaceSlug string) ([]AgentProfile, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return []AgentProfile{}, nil
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.agentProfilesHasSpaceSlug {
		q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), space_slug, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, COALESCE(avatar_ref, ''),
       capabilities, tool_scope, default_policy, node_selector,
       status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
WHERE org_id = $1::uuid
  AND ($2 = '' OR space_slug = '' OR space_slug = $2)
ORDER BY slug ASC`, s.agentProfileBillingModeExpr())
		rows, err = s.pool.Query(ctx, q, orgID, spaceSlug)
	} else {
		q := fmt.Sprintf(`
SELECT id::text, org_id::text, COALESCE(space_id::text, ''), ''::text, slug, name, kind, engine,
       COALESCE(model_alias, ''), %s, persona_md, COALESCE(avatar_ref, ''),
       capabilities, tool_scope, default_policy, node_selector,
       status, COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_hub_chat.agent_profiles
WHERE org_id = $1::uuid
ORDER BY slug ASC`, s.agentProfileBillingModeExpr())
		rows, err = s.pool.Query(ctx, q, orgID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentProfile
	for rows.Next() {
		a, err := scanAgentProfileRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) DeleteAgentProfile(ctx context.Context, orgID, id string) error {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `
DELETE FROM app_workspace_hub_chat.agent_profiles
WHERE org_id = $1::uuid AND id = $2::uuid`, orgID, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Search (uses search_tokens TSVECTOR and pushes authorization BEFORE LIMIT) ---

func escapeILIKE(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func (s *PGStore) SearchConversations(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Conversation, error) {
	return s.searchConversationsSQL(ctx, ConversationSearchFilter{
		Query:      query,
		SpaceSlugs: spaceSlugs,
		IsOrgAdmin: true,
		Limit:      limit,
	}, true)
}

func (s *PGStore) SearchConversationsAuthorized(ctx context.Context, filter ConversationSearchFilter) ([]Conversation, error) {
	if !suitekit.IsUUID(strings.TrimSpace(filter.OrgID)) {
		return []Conversation{}, nil
	}
	return s.searchConversationsSQL(ctx, filter, false)
}

func (s *PGStore) searchConversationsSQL(ctx context.Context, filter ConversationSearchFilter, allowUnscopedOrg bool) ([]Conversation, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	var (
		conds = []string{"true"}
		args  = []any{}
		argN  = 1
	)
	if !allowUnscopedOrg {
		orgID := strings.TrimSpace(filter.OrgID)
		if !suitekit.IsUUID(orgID) {
			return []Conversation{}, nil
		}
		conds = append(conds, fmt.Sprintf("c.org_id = $%d::uuid", argN))
		args = append(args, orgID)
		argN++
	} else if orgID := strings.TrimSpace(filter.OrgID); orgID != "" {
		if !suitekit.IsUUID(orgID) {
			return []Conversation{}, nil
		}
		conds = append(conds, fmt.Sprintf("c.org_id = $%d::uuid", argN))
		args = append(args, orgID)
		argN++
	}
	if len(filter.SpaceSlugs) > 0 && s.conversationsHasSpaceSlug {
		conds = append(conds, fmt.Sprintf("c.space_slug = ANY($%d::text[])", argN))
		args = append(args, filter.SpaceSlugs)
		argN++
	}
	if filter.RestrictSpaces && !filter.IsOrgAdmin {
		if len(filter.AllowedSpaceKeys) == 0 {
			return []Conversation{}, nil
		}
		if s.conversationsHasSpaceSlug {
			conds = append(conds, fmt.Sprintf("(c.space_slug = ANY($%d::text[]) OR c.space_id::text = ANY($%d::text[]))", argN, argN))
		} else {
			conds = append(conds, fmt.Sprintf("c.space_id::text = ANY($%d::text[])", argN))
		}
		args = append(args, filter.AllowedSpaceKeys)
		argN++
	}
	// Visibility & participant ACL pushdown BEFORE LIMIT.
	userID := strings.TrimSpace(filter.UserID)
	if !filter.IsOrgAdmin || userID != "" {
		if suitekit.IsUUID(userID) {
			conds = append(conds, fmt.Sprintf(`(
				c.visibility = 'space'
				OR c.owner_id = $%d::uuid
				OR EXISTS (
					SELECT 1 FROM app_workspace_hub_chat.conversation_participants cp
					WHERE cp.conversation_id = c.id
					  AND cp.subject_type = 'user'
					  AND cp.subject_id = $%d::uuid
					  AND cp.status <> 'left'
				)
			)`, argN, argN))
			args = append(args, userID)
			argN++
		} else if !filter.IsOrgAdmin {
			conds = append(conds, "c.visibility = 'space'")
		}
	}

	if q := strings.TrimSpace(filter.Query); q != "" {
		escaped := escapeILIKE(q)
		conds = append(conds, fmt.Sprintf(`(
			c.title ILIKE '%%' || $%d || '%%' ESCAPE '\'
			OR c.topic ILIKE '%%' || $%d || '%%' ESCAPE '\'
			OR EXISTS (
				SELECT 1
				FROM app_workspace_hub_chat.conversation_messages m
				WHERE m.conversation_id = c.id
				  AND m.deleted_at IS NULL
				  AND m.status <> 'redacted'
				  AND (
				    m.search_tokens @@ plainto_tsquery('simple', $%d)
				    OR m.content_md ILIKE '%%' || $%d || '%%' ESCAPE '\'
				  )
			)
		)`, argN, argN, argN+1, argN))
		args = append(args, escaped, q)
		argN += 2
	}

	args = append(args, limit)
	sqlQuery := fmt.Sprintf(`
SELECT %s
FROM app_workspace_hub_chat.conversations c
WHERE %s
ORDER BY c.updated_at DESC
LIMIT $%d`, s.selectConversationCols("c"), strings.Join(conds, " AND "), argN)

	rows, err := s.pool.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanConversations(rows)
}

// --- DSAR ---

func (s *PGStore) ExportUserDSAR(ctx context.Context, orgID, userID string) (*DSARExportData, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(userID) {
		return nil, fmt.Errorf("%w: valid org_id and user_id UUIDs are required", ErrInvalidInput)
	}
	out := &DSARExportData{
		OrgID:         orgID,
		UserID:        userID,
		ExportedAt:    time.Now().UTC(),
		Conversations: make([]Conversation, 0),
		Messages:      make([]Message, 0),
	}
	convQ := fmt.Sprintf(`
SELECT DISTINCT %s
FROM app_workspace_hub_chat.conversations c
LEFT JOIN app_workspace_hub_chat.conversation_participants cp ON cp.conversation_id = c.id
WHERE c.org_id = $1::uuid
  AND (c.owner_id = $2::uuid OR (cp.subject_type = 'user' AND cp.subject_id = $2::uuid))
ORDER BY c.created_at DESC`, s.selectConversationCols("c"))
	convRows, err := s.pool.Query(ctx, convQ, orgID, userID)
	if err != nil {
		return nil, err
	}
	defer convRows.Close()
	convs, err := scanConversations(convRows)
	if err != nil {
		return nil, err
	}
	out.Conversations = convs

	msgQ := fmt.Sprintf(`
SELECT %s
FROM app_workspace_hub_chat.conversation_messages m
JOIN app_workspace_hub_chat.conversations c ON c.id = m.conversation_id
LEFT JOIN app_workspace_hub_chat.conversation_participants cp ON cp.id = m.sender_participant_id
WHERE c.org_id = $1::uuid
  AND (
    (cp.subject_type = 'user' AND cp.subject_id = $2::uuid)
    OR (m.sender_type = 'user' AND m.tool_meta->>'sender_id' = $2::text)
  )
ORDER BY m.sent_at ASC, m.seq ASC`, selectMessageCols)
	msgRows, err := s.pool.Query(ctx, msgQ, orgID, userID)
	if err != nil {
		return nil, err
	}
	defer msgRows.Close()
	for msgRows.Next() {
		m, err := scanMessageRow(msgRows)
		if err != nil {
			return nil, err
		}
		out.Messages = append(out.Messages, m)
	}
	return out, msgRows.Err()
}

func (s *PGStore) EraseUserDSAR(ctx context.Context, orgID, userID string) (*DSAREraseResult, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(userID) {
		return nil, fmt.Errorf("%w: valid org_id and user_id UUIDs are required", ErrInvalidInput)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := time.Now().UTC()
	msgTag, err := tx.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversation_messages m
SET content_md = $3,
    content_json = NULL,
    search_tokens = ''::tsvector,
    status = 'redacted',
    redacted_at = $4
FROM app_workspace_hub_chat.conversations c
LEFT JOIN app_workspace_hub_chat.conversation_participants cp ON cp.conversation_id = c.id AND cp.subject_type = 'user' AND cp.subject_id = $2::uuid
WHERE m.conversation_id = c.id
  AND c.org_id = $1::uuid
  AND (
    (m.sender_participant_id IS NOT NULL AND m.sender_participant_id = cp.id)
    OR (m.sender_type = 'user' AND m.tool_meta->>'sender_id' = $2::text)
  )
  AND (m.status <> 'redacted' OR m.content_md <> $3)`, orgID, userID, DSARRedactedMessageText, now)
	if err != nil {
		return nil, err
	}
	partTag, err := tx.Exec(ctx, `
UPDATE app_workspace_hub_chat.conversation_participants cp
SET display_name = 'Deleted User',
    external_handle = NULL,
    avatar_ref = NULL,
    status = 'left',
    left_at = COALESCE(cp.left_at, $3)
FROM app_workspace_hub_chat.conversations c
WHERE cp.conversation_id = c.id
  AND c.org_id = $1::uuid
  AND cp.subject_type = 'user'
  AND cp.subject_id = $2::uuid`, orgID, userID, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &DSAREraseResult{
		OrgID:                  orgID,
		UserID:                 userID,
		MessagesRedacted:       msgTag.RowsAffected(),
		ParticipantsAnonymized: partTag.RowsAffected(),
		ErasedAt:               now,
	}, nil
}

// --- Space cleanup ---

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
