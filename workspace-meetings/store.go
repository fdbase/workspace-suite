package meetings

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
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-meetings.
	SchemaName = "app_workspace_meetings"
)

var (
	ErrNotFound     = errors.New("workspace-meetings: resource not found")
	ErrInvalidInput = errors.New("workspace-meetings: invalid input")
)

// ActionItem represents a single structured follow-up task extracted from a meeting.
type ActionItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Owner    string `json:"owner,omitempty"`
	DueDate  string `json:"due_date,omitempty"`
	Done     bool   `json:"done"`
	Priority string `json:"priority,omitempty"`
}

// Meeting represents a meeting record in app_workspace_meetings.meetings.
type Meeting struct {
	ID              string       `json:"id"`
	OrgID           string       `json:"org_id"`
	SpaceID         string       `json:"space_id"`
	SpaceSlug       string       `json:"space_slug"`
	Title           string       `json:"title"`
	Source          string       `json:"source"`
	Status          string       `json:"status"`
	AudioFilename   string       `json:"audio_filename,omitempty"`
	AudioMimeType   string       `json:"audio_mime_type,omitempty"`
	AudioSizeBytes  int64        `json:"audio_size_bytes,omitempty"`
	TranscriptMD    string       `json:"transcript_md,omitempty"`
	UserNotesMD     string       `json:"user_notes_md,omitempty"`
	EnhancedMD      string       `json:"enhanced_md,omitempty"`
	ActionItems     []ActionItem `json:"action_items,omitempty"`
	TemplateKey     string       `json:"template_key"`
	ConsentMode     string       `json:"consent_mode"`
	RetentionPolicy string       `json:"retention_policy"`
	DurationSec     int          `json:"duration_sec"`
	CreatedBy       string       `json:"created_by,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

// MeetingRule represents a scene template or extraction recipe in app_workspace_meetings.meeting_rules.
type MeetingRule struct {
	ID             string    `json:"id"`
	OrgID          string    `json:"org_id"`
	SpaceID        string    `json:"space_id"`
	SpaceSlug      string    `json:"space_slug"`
	Kind           string    `json:"kind"` // "template" | "recipe"
	Name           string    `json:"name"`
	PromptTemplate string    `json:"prompt_template"`
	AutoExtract    bool      `json:"auto_extract"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MeetingAttachment represents a supporting file linked to a meeting.
type MeetingAttachment struct {
	ID            string    `json:"id"`
	MeetingID     string    `json:"meeting_id"`
	OrgID         string    `json:"org_id"`
	SpaceID       string    `json:"space_id"`
	Filename      string    `json:"filename"`
	MimeType      string    `json:"mime_type,omitempty"`
	SizeBytes     int64     `json:"size_bytes,omitempty"`
	Kind          string    `json:"kind"`
	ParseStatus   string    `json:"parse_status"`
	ExtractedText string    `json:"extracted_text,omitempty"`
	CreatedBy     string    `json:"created_by,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// Store defines the persistence contract for workspace-meetings.
type Store interface {
	CreateMeeting(ctx context.Context, mt Meeting) (*Meeting, error)
	GetMeeting(ctx context.Context, id string) (*Meeting, error)
	ListMeetings(ctx context.Context, spaceSlug string, limit int) ([]Meeting, error)
	UpdateNotes(ctx context.Context, id, transcriptMD, userNotesMD, enhancedMD string) (*Meeting, error)
	UpsertActionItems(ctx context.Context, id string, items []ActionItem) (*Meeting, error)
	AddAttachment(ctx context.Context, att MeetingAttachment) (*MeetingAttachment, error)
	ListAttachments(ctx context.Context, meetingID string) ([]MeetingAttachment, error)
	CreateRule(ctx context.Context, rule MeetingRule) (*MeetingRule, error)
	ListRules(ctx context.Context, spaceSlug string) ([]MeetingRule, error)
	SearchMeetings(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Meeting, error)
	DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error)
	Ping(ctx context.Context) error
	Close()
}

// MemoryStore is a concurrency-safe in-memory Store for unit testing and local execution.
type MemoryStore struct {
	mu          sync.RWMutex
	meetings    map[string]Meeting
	rules       map[string]MeetingRule
	attachments map[string][]MeetingAttachment
}

// NewMemoryStore creates an initialized MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		meetings:    make(map[string]Meeting),
		rules:       make(map[string]MeetingRule),
		attachments: make(map[string][]MeetingAttachment),
	}
}

func (m *MemoryStore) CreateMeeting(_ context.Context, mt Meeting) (*Meeting, error) {
	mt.Title = strings.TrimSpace(mt.Title)
	if mt.Title == "" {
		return nil, fmt.Errorf("%w: meeting title is required", ErrInvalidInput)
	}
	now := time.Now().UTC()
	if mt.ID == "" {
		mt.ID = suitekit.NewUUID()
	}
	if mt.Source == "" {
		mt.Source = "upload"
	}
	if mt.Status == "" {
		mt.Status = "ready"
	}
	if mt.TemplateKey == "" {
		mt.TemplateKey = "general"
	}
	if mt.ConsentMode == "" {
		mt.ConsentMode = "explicit_banner"
	}
	if mt.RetentionPolicy == "" {
		mt.RetentionPolicy = "keep"
	}
	mt.CreatedAt = now
	mt.UpdatedAt = now
	mt.ActionItems = normalizeActionItems(mt.ActionItems)

	m.mu.Lock()
	m.meetings[mt.ID] = mt
	m.mu.Unlock()
	cp := mt
	return &cp, nil
}

func (m *MemoryStore) GetMeeting(_ context.Context, id string) (*Meeting, error) {
	m.mu.RLock()
	mt, ok := m.meetings[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := mt
	cp.ActionItems = append([]ActionItem(nil), mt.ActionItems...)
	return &cp, nil
}

func (m *MemoryStore) ListMeetings(_ context.Context, spaceSlug string, limit int) ([]Meeting, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Meeting, 0, len(m.meetings))
	for _, mt := range m.meetings {
		if spaceSlug != "" && mt.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, mt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) UpdateNotes(_ context.Context, id, transcriptMD, userNotesMD, enhancedMD string) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	if transcriptMD != "" {
		mt.TranscriptMD = transcriptMD
	}
	if userNotesMD != "" {
		mt.UserNotesMD = userNotesMD
	}
	if enhancedMD != "" {
		mt.EnhancedMD = enhancedMD
	}
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	cp := mt
	return &cp, nil
}

func (m *MemoryStore) UpsertActionItems(_ context.Context, id string, items []ActionItem) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.ActionItems = normalizeActionItems(items)
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	cp := mt
	cp.ActionItems = append([]ActionItem(nil), mt.ActionItems...)
	return &cp, nil
}

func (m *MemoryStore) AddAttachment(_ context.Context, att MeetingAttachment) (*MeetingAttachment, error) {
	att.Filename = strings.TrimSpace(att.Filename)
	if att.MeetingID == "" || att.Filename == "" {
		return nil, fmt.Errorf("%w: meeting_id and filename are required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[att.MeetingID]
	if !ok {
		return nil, ErrNotFound
	}
	if att.ID == "" {
		att.ID = suitekit.NewUUID()
	}
	if att.OrgID == "" {
		att.OrgID = mt.OrgID
	}
	if att.SpaceID == "" {
		att.SpaceID = mt.SpaceID
	}
	kind, err := normalizeAttachmentKind(att.Kind, true)
	if err != nil {
		return nil, err
	}
	att.Kind = kind
	if att.ParseStatus == "" {
		att.ParseStatus = "ready"
	}
	att.CreatedAt = time.Now().UTC()
	m.attachments[att.MeetingID] = append(m.attachments[att.MeetingID], att)
	cp := att
	return &cp, nil
}

func (m *MemoryStore) ListAttachments(_ context.Context, meetingID string) ([]MeetingAttachment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]MeetingAttachment(nil), m.attachments[meetingID]...), nil
}

func (m *MemoryStore) CreateRule(_ context.Context, rule MeetingRule) (*MeetingRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return nil, fmt.Errorf("%w: rule name is required", ErrInvalidInput)
	}
	if rule.Kind != "template" && rule.Kind != "recipe" {
		rule.Kind = "template"
	}
	now := time.Now().UTC()
	if rule.ID == "" {
		rule.ID = suitekit.NewUUID()
	}
	rule.CreatedAt = now
	rule.UpdatedAt = now
	m.mu.Lock()
	m.rules[rule.ID] = rule
	m.mu.Unlock()
	cp := rule
	return &cp, nil
}

func (m *MemoryStore) ListRules(_ context.Context, spaceSlug string) ([]MeetingRule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]MeetingRule, 0, len(m.rules))
	for _, r := range m.rules {
		if spaceSlug != "" && r.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) SearchMeetings(_ context.Context, query string, spaceSlugs []string, limit int) ([]Meeting, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(query))
	allowed := make(map[string]struct{}, len(spaceSlugs))
	for _, s := range spaceSlugs {
		if s = strings.TrimSpace(s); s != "" {
			allowed[s] = struct{}{}
		}
	}
	out := make([]Meeting, 0)
	for _, mt := range m.meetings {
		if len(allowed) > 0 {
			if _, ok := allowed[mt.SpaceSlug]; !ok {
				continue
			}
		}
		if q != "" && !matchesMeetingText(mt, q) {
			continue
		}
		out = append(out, mt)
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
	for id, mt := range m.meetings {
		if (spaceID != "" && mt.SpaceID == spaceID) || (spaceSlug != "" && mt.SpaceSlug == spaceSlug) {
			delete(m.meetings, id)
			delete(m.attachments, id)
			removed++
		}
	}
	for id, rule := range m.rules {
		if (spaceID != "" && rule.SpaceID == spaceID) || (spaceSlug != "" && rule.SpaceSlug == spaceSlug) {
			delete(m.rules, id)
			removed++
		}
	}
	return removed, nil
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

func matchesMeetingText(mt Meeting, q string) bool {
	return strings.Contains(strings.ToLower(mt.Title), q) ||
		strings.Contains(strings.ToLower(mt.TranscriptMD), q) ||
		strings.Contains(strings.ToLower(mt.UserNotesMD), q) ||
		strings.Contains(strings.ToLower(mt.EnhancedMD), q)
}

func normalizeActionItems(items []ActionItem) []ActionItem {
	out := make([]ActionItem, 0, len(items))
	for _, item := range items {
		item.Title = strings.TrimSpace(item.Title)
		if item.Title == "" {
			continue
		}
		if item.ID == "" {
			item.ID = suitekit.NewUUID()
		}
		out = append(out, item)
	}
	return out
}

func normalizeAttachmentKind(kind string, allowAudio bool) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return "document", nil
	}
	switch k {
	case "document", "transcript", "slides", "notes":
		return k, nil
	case "audio":
		if allowAudio {
			return "audio", nil
		}
		return "document", nil
	default:
		return "", fmt.Errorf("%w: unsupported attachment kind %q", ErrInvalidInput, kind)
	}
}

// PGStore persists workspace-meetings strictly inside app_workspace_meetings.*.
type PGStore struct {
	pool                  *pgxpool.Pool
	meetingsHasSpaceSlug  bool
	rulesHasSpaceSlug     bool
	attachmentsAllowAudio bool
}

// NewPGStore opens a pgxpool.Pool, applies app_workspace_meetings migration SQL (tolerating
// non-owner DDL on tables adopted via migrate-adopt-external), and inspects actual columns
// and attachment CHECK constraints for full fresh + legacy adopted compatibility.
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
	allowAudio, err := suitekit.TableCheckConstraintAllows(ctx, pool, SchemaName, "meeting_attachments", "kind", "audio")
	if err != nil {
		pool.Close()
		return nil, err
	}
	return newPGStoreWithMetadata(pool, cols, allowAudio), nil
}

func newPGStoreWithMetadata(pool *pgxpool.Pool, cols suitekit.SchemaColumns, allowAudio bool) *PGStore {
	return &PGStore{
		pool:                  pool,
		meetingsHasSpaceSlug:  cols.Has("meetings", "space_slug"),
		rulesHasSpaceSlug:     cols.Has("meeting_rules", "space_slug"),
		attachmentsAllowAudio: allowAudio,
	}
}

func (s *PGStore) meetingSpaceSlugExpr() string {
	if s.meetingsHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close()                         { s.pool.Close() }

func (s *PGStore) CreateMeeting(ctx context.Context, mt Meeting) (*Meeting, error) {
	mt.Title = strings.TrimSpace(mt.Title)
	if mt.Title == "" {
		return nil, fmt.Errorf("%w: meeting title is required", ErrInvalidInput)
	}
	if mt.ID == "" {
		mt.ID = suitekit.NewUUID()
	}
	if mt.OrgID == "" {
		mt.OrgID = suitekit.NewUUID()
	}
	if mt.SpaceID == "" {
		mt.SpaceID = suitekit.NewUUID()
	}
	if mt.Source == "" {
		mt.Source = "upload"
	}
	if mt.Status == "" {
		mt.Status = "ready"
	}
	if mt.TemplateKey == "" {
		mt.TemplateKey = "general"
	}
	if mt.ConsentMode == "" {
		mt.ConsentMode = "explicit_banner"
	}
	if mt.RetentionPolicy == "" {
		mt.RetentionPolicy = "keep"
	}
	mt.ActionItems = normalizeActionItems(mt.ActionItems)
	itemsJSON, _ := json.Marshal(mt.ActionItems)

	var err error
	if s.meetingsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_meetings.meetings
  (id, org_id, space_id, space_slug, title, source, status, audio_filename, audio_mime_type, audio_size_bytes,
   transcript_md, user_notes_md, enhanced_md, action_items, template_key, consent_mode, retention_policy, duration_sec, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,NULLIF($19,'')::uuid)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			mt.ID, mt.OrgID, mt.SpaceID, mt.SpaceSlug, mt.Title, mt.Source, mt.Status,
			mt.AudioFilename, mt.AudioMimeType, mt.AudioSizeBytes, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD,
			itemsJSON, mt.TemplateKey, mt.ConsentMode, mt.RetentionPolicy, mt.DurationSec, mt.CreatedBy,
		).Scan(&mt.CreatedAt, &mt.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_meetings.meetings
  (id, org_id, space_id, title, source, status, audio_filename, audio_mime_type, audio_size_bytes,
   transcript_md, user_notes_md, enhanced_md, action_items, template_key, consent_mode, retention_policy, duration_sec, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,NULLIF($18,'')::uuid)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			mt.ID, mt.OrgID, mt.SpaceID, mt.Title, mt.Source, mt.Status,
			mt.AudioFilename, mt.AudioMimeType, mt.AudioSizeBytes, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD,
			itemsJSON, mt.TemplateKey, mt.ConsentMode, mt.RetentionPolicy, mt.DurationSec, mt.CreatedBy,
		).Scan(&mt.CreatedAt, &mt.UpdatedAt)
	}
	if err != nil {
		return nil, fmt.Errorf("insert meeting: %w", err)
	}
	return &mt, nil
}

func (s *PGStore) GetMeeting(ctx context.Context, id string) (*Meeting, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, title, source, status,
       audio_filename, audio_mime_type, audio_size_bytes, transcript_md, user_notes_md, enhanced_md,
       action_items, template_key, consent_mode, retention_policy, duration_sec,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_meetings.meetings
WHERE id = $1::uuid`, s.meetingSpaceSlugExpr())
	var mt Meeting
	var itemsRaw []byte
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&mt.ID, &mt.OrgID, &mt.SpaceID, &mt.SpaceSlug, &mt.Title, &mt.Source, &mt.Status,
		&mt.AudioFilename, &mt.AudioMimeType, &mt.AudioSizeBytes, &mt.TranscriptMD, &mt.UserNotesMD, &mt.EnhancedMD,
		&itemsRaw, &mt.TemplateKey, &mt.ConsentMode, &mt.RetentionPolicy, &mt.DurationSec,
		&mt.CreatedBy, &mt.CreatedAt, &mt.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(itemsRaw, &mt.ActionItems)
	return &mt, nil
}

func (s *PGStore) ListMeetings(ctx context.Context, spaceSlug string, limit int) ([]Meeting, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.meetingsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, title, source, status,
       audio_filename, audio_mime_type, audio_size_bytes, transcript_md, user_notes_md, enhanced_md,
       action_items, template_key, consent_mode, retention_policy, duration_sec,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_meetings.meetings
WHERE ($1 = '' OR space_slug = $1)
ORDER BY created_at DESC
LIMIT $2`
		rows, err = s.pool.Query(ctx, q, spaceSlug, limit)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, title, source, status,
       audio_filename, audio_mime_type, audio_size_bytes, transcript_md, user_notes_md, enhanced_md,
       action_items, template_key, consent_mode, retention_policy, duration_sec,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_meetings.meetings
ORDER BY created_at DESC
LIMIT $1`
		rows, err = s.pool.Query(ctx, q, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMeetings(rows)
}

func (s *PGStore) UpdateNotes(ctx context.Context, id, transcriptMD, userNotesMD, enhancedMD string) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	if transcriptMD != "" {
		mt.TranscriptMD = transcriptMD
	}
	if userNotesMD != "" {
		mt.UserNotesMD = userNotesMD
	}
	if enhancedMD != "" {
		mt.EnhancedMD = enhancedMD
	}
	const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, user_notes_md=$3, enhanced_md=$4, updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, mt.ID, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD).Scan(&mt.UpdatedAt); err != nil {
		return nil, err
	}
	return mt, nil
}

func (s *PGStore) UpsertActionItems(ctx context.Context, id string, items []ActionItem) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	mt.ActionItems = normalizeActionItems(items)
	raw, _ := json.Marshal(mt.ActionItems)
	const q = `UPDATE app_workspace_meetings.meetings SET action_items=$2, updated_at=now() WHERE id=$1::uuid RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, mt.ID, raw).Scan(&mt.UpdatedAt); err != nil {
		return nil, err
	}
	return mt, nil
}

func (s *PGStore) AddAttachment(ctx context.Context, att MeetingAttachment) (*MeetingAttachment, error) {
	att.Filename = strings.TrimSpace(att.Filename)
	if att.MeetingID == "" || att.Filename == "" {
		return nil, fmt.Errorf("%w: meeting_id and filename are required", ErrInvalidInput)
	}
	kind, err := normalizeAttachmentKind(att.Kind, s.attachmentsAllowAudio)
	if err != nil {
		return nil, err
	}
	att.Kind = kind
	mt, err := s.GetMeeting(ctx, att.MeetingID)
	if err != nil {
		return nil, err
	}
	if att.ID == "" {
		att.ID = suitekit.NewUUID()
	}
	if att.OrgID == "" {
		att.OrgID = mt.OrgID
	}
	if att.SpaceID == "" {
		att.SpaceID = mt.SpaceID
	}
	if att.ParseStatus == "" {
		att.ParseStatus = "ready"
	}
	const q = `
INSERT INTO app_workspace_meetings.meeting_attachments
  (id, meeting_id, org_id, space_id, filename, mime_type, size_bytes, kind, parse_status, extracted_text, char_count, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,'')::uuid)
RETURNING created_at`
	if err := s.pool.QueryRow(ctx, q,
		att.ID, att.MeetingID, att.OrgID, att.SpaceID, att.Filename, att.MimeType, att.SizeBytes,
		att.Kind, att.ParseStatus, att.ExtractedText, len([]rune(att.ExtractedText)), att.CreatedBy,
	).Scan(&att.CreatedAt); err != nil {
		return nil, err
	}
	return &att, nil
}

func (s *PGStore) ListAttachments(ctx context.Context, meetingID string) ([]MeetingAttachment, error) {
	if !suitekit.IsUUID(meetingID) {
		return []MeetingAttachment{}, nil
	}
	const q = `
SELECT id::text, meeting_id::text, org_id::text, space_id::text, filename, mime_type, size_bytes,
       kind, parse_status, extracted_text, COALESCE(created_by::text, ''), created_at
FROM app_workspace_meetings.meeting_attachments
WHERE meeting_id = $1::uuid
ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q, meetingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MeetingAttachment
	for rows.Next() {
		var a MeetingAttachment
		if err := rows.Scan(
			&a.ID, &a.MeetingID, &a.OrgID, &a.SpaceID, &a.Filename, &a.MimeType, &a.SizeBytes,
			&a.Kind, &a.ParseStatus, &a.ExtractedText, &a.CreatedBy, &a.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) CreateRule(ctx context.Context, rule MeetingRule) (*MeetingRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return nil, fmt.Errorf("%w: rule name is required", ErrInvalidInput)
	}
	if rule.ID == "" {
		rule.ID = suitekit.NewUUID()
	}
	if rule.OrgID == "" {
		rule.OrgID = suitekit.NewUUID()
	}
	if rule.SpaceID == "" {
		rule.SpaceID = suitekit.NewUUID()
	}
	if rule.Kind != "template" && rule.Kind != "recipe" {
		rule.Kind = "template"
	}
	var err error
	if s.rulesHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_meetings.meeting_rules
  (id, org_id, space_id, space_slug, kind, name, prompt_template, auto_extract, enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			rule.ID, rule.OrgID, rule.SpaceID, rule.SpaceSlug, rule.Kind, rule.Name, rule.PromptTemplate, rule.AutoExtract, rule.Enabled,
		).Scan(&rule.CreatedAt, &rule.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_meetings.meeting_rules
  (id, org_id, space_id, kind, name, prompt_template, auto_extract, enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			rule.ID, rule.OrgID, rule.SpaceID, rule.Kind, rule.Name, rule.PromptTemplate, rule.AutoExtract, rule.Enabled,
		).Scan(&rule.CreatedAt, &rule.UpdatedAt)
	}
	if err != nil {
		return nil, err
	}
	return &rule, nil
}

func (s *PGStore) ListRules(ctx context.Context, spaceSlug string) ([]MeetingRule, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if s.rulesHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, kind, name, prompt_template, auto_extract, enabled, created_at, updated_at
FROM app_workspace_meetings.meeting_rules
WHERE ($1 = '' OR space_slug = $1)
ORDER BY created_at DESC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, kind, name, prompt_template, auto_extract, enabled, created_at, updated_at
FROM app_workspace_meetings.meeting_rules
ORDER BY created_at DESC`
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MeetingRule
	for rows.Next() {
		var r MeetingRule
		if err := rows.Scan(&r.ID, &r.OrgID, &r.SpaceID, &r.SpaceSlug, &r.Kind, &r.Name, &r.PromptTemplate, &r.AutoExtract, &r.Enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PGStore) SearchMeetings(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Meeting, error) {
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
	if s.meetingsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, title, source, status,
       audio_filename, audio_mime_type, audio_size_bytes, transcript_md, user_notes_md, enhanced_md,
       action_items, template_key, consent_mode, retention_policy, duration_sec,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_meetings.meetings
WHERE (COALESCE(cardinality($1::text[]), 0) = 0 OR space_slug = ANY($1::text[]))
  AND ($2 = '' OR to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(transcript_md,'') || ' ' || coalesce(user_notes_md,'') || ' ' || coalesce(enhanced_md,'')) @@ plainto_tsquery('simple', $2))
ORDER BY updated_at DESC
LIMIT $3`
		rows, err = s.pool.Query(ctx, q, spaceSlugs, query, limit)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, title, source, status,
       audio_filename, audio_mime_type, audio_size_bytes, transcript_md, user_notes_md, enhanced_md,
       action_items, template_key, consent_mode, retention_policy, duration_sec,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_meetings.meetings
WHERE ($1 = '' OR to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(transcript_md,'') || ' ' || coalesce(user_notes_md,'') || ' ' || coalesce(enhanced_md,'')) @@ plainto_tsquery('simple', $1))
ORDER BY updated_at DESC
LIMIT $2`
		rows, err = s.pool.Query(ctx, q, query, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMeetings(rows)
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
	if s.meetingsHasSpaceSlug {
		ct1, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meetings WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct1.RowsAffected()
	} else if spaceID != "" {
		ct1, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meetings WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct1.RowsAffected()
	}

	if s.rulesHasSpaceSlug {
		ct2, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_rules WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct2.RowsAffected()
	} else if spaceID != "" {
		ct2, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_rules WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct2.RowsAffected()
	}
	return int(total), nil
}

func scanMeetings(rows pgx.Rows) ([]Meeting, error) {
	var out []Meeting
	for rows.Next() {
		var mt Meeting
		var itemsRaw []byte
		if err := rows.Scan(
			&mt.ID, &mt.OrgID, &mt.SpaceID, &mt.SpaceSlug, &mt.Title, &mt.Source, &mt.Status,
			&mt.AudioFilename, &mt.AudioMimeType, &mt.AudioSizeBytes, &mt.TranscriptMD, &mt.UserNotesMD, &mt.EnhancedMD,
			&itemsRaw, &mt.TemplateKey, &mt.ConsentMode, &mt.RetentionPolicy, &mt.DurationSec,
			&mt.CreatedBy, &mt.CreatedAt, &mt.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(itemsRaw, &mt.ActionItems)
		out = append(out, mt)
	}
	return out, rows.Err()
}
