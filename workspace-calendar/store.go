package calendar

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
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-calendar.
	SchemaName = "app_workspace_calendar"
)

var (
	ErrNotFound     = errors.New("workspace-calendar: resource not found")
	ErrInvalidInput = errors.New("workspace-calendar: invalid input")
)

// Calendar represents a workspace calendar owned inside app_workspace_calendar.calendars.
type Calendar struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"org_id"`
	SpaceID     string    `json:"space_id"`
	SpaceSlug   string    `json:"space_slug"`
	OwnerID     string    `json:"owner_id,omitempty"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	ColorToken  string    `json:"color_token"`
	Timezone    string    `json:"timezone"`
	Visibility  string    `json:"visibility"`
	Provider    string    `json:"provider"`
	IsReadOnly  bool      `json:"is_read_only"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Event represents an event inside app_workspace_calendar.calendar_events.
type Event struct {
	ID              string    `json:"id"`
	OrgID           string    `json:"org_id"`
	SpaceID         string    `json:"space_id"`
	SpaceSlug       string    `json:"space_slug"`
	CalendarID      string    `json:"calendar_id"`
	Title           string    `json:"title"`
	Description     string    `json:"description,omitempty"`
	Location        string    `json:"location,omitempty"`
	ConferenceURL   string    `json:"conference_url,omitempty"`
	StartUTC        time.Time `json:"start_utc"`
	EndUTC          time.Time `json:"end_utc"`
	StartTZ         string    `json:"start_tz"`
	EndTZ           string    `json:"end_tz"`
	IsAllDay        bool      `json:"is_all_day"`
	RRule           string    `json:"rrule,omitempty"`
	ICalUID         string    `json:"ical_uid"`
	Sequence        int       `json:"sequence"`
	Status          string    `json:"status"`
	Transparency    string    `json:"transparency"`
	LinkedURIs      []string  `json:"linked_uris,omitempty"`
	ReminderMinutes []int     `json:"reminder_minutes,omitempty"`
	CreatedBy       string    `json:"created_by,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// EventOccurrence represents a materialized occurrence row.
type EventOccurrence struct {
	ID         string    `json:"id"`
	CalendarID string    `json:"calendar_id"`
	EventID    string    `json:"event_id"`
	StartUTC   time.Time `json:"start_utc"`
	EndUTC     time.Time `json:"end_utc"`
	Status     string    `json:"status"`
}

// SyncOutboxEntry represents an outbound calendar sync queue item.
type SyncOutboxEntry struct {
	ID         string    `json:"id"`
	CalendarID string    `json:"calendar_id"`
	EventID    string    `json:"event_id"`
	Operation  string    `json:"operation"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

// EventFilter narrows event queries.
type EventFilter struct {
	SpaceSlug  string
	CalendarID string
	FromUTC    *time.Time
	ToUTC      *time.Time
	Query      string
	Limit      int
}

// Store defines the persistence contract for workspace-calendar.
type Store interface {
	CreateCalendar(ctx context.Context, cal Calendar) (*Calendar, error)
	GetCalendar(ctx context.Context, id string) (*Calendar, error)
	ListCalendars(ctx context.Context, spaceSlug string) ([]Calendar, error)
	CreateEvent(ctx context.Context, ev Event) (*Event, error)
	GetEvent(ctx context.Context, id string) (*Event, error)
	UpdateEvent(ctx context.Context, ev Event) (*Event, error)
	DeleteEvent(ctx context.Context, id string) error
	ListEvents(ctx context.Context, filter EventFilter) ([]Event, error)
	SearchEvents(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Event, error)
	DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error)
	Ping(ctx context.Context) error
	Close()
}

// MemoryStore is a concurrency-safe in-memory Store used for unit tests and local dry runs.
type MemoryStore struct {
	mu          sync.RWMutex
	calendars   map[string]Calendar
	events      map[string]Event
	occurrences map[string][]EventOccurrence
	outbox      []SyncOutboxEntry
}

// NewMemoryStore creates an initialized MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		calendars:   make(map[string]Calendar),
		events:      make(map[string]Event),
		occurrences: make(map[string][]EventOccurrence),
	}
}

func (m *MemoryStore) CreateCalendar(_ context.Context, cal Calendar) (*Calendar, error) {
	cal.Name = strings.TrimSpace(cal.Name)
	if cal.Name == "" {
		return nil, fmt.Errorf("%w: calendar name is required", ErrInvalidInput)
	}
	now := time.Now().UTC()
	if cal.ID == "" {
		cal.ID = suitekit.NewUUID()
	}
	if cal.ColorToken == "" {
		cal.ColorToken = "accent"
	}
	if cal.Timezone == "" {
		cal.Timezone = "UTC"
	}
	if cal.Visibility == "" {
		cal.Visibility = "shared"
	}
	if cal.Provider == "" {
		cal.Provider = "local"
	}
	cal.CreatedAt = now
	cal.UpdatedAt = now

	m.mu.Lock()
	m.calendars[cal.ID] = cal
	m.mu.Unlock()
	cp := cal
	return &cp, nil
}

func (m *MemoryStore) GetCalendar(_ context.Context, id string) (*Calendar, error) {
	m.mu.RLock()
	cal, ok := m.calendars[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := cal
	return &cp, nil
}

func (m *MemoryStore) ListCalendars(_ context.Context, spaceSlug string) ([]Calendar, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Calendar, 0, len(m.calendars))
	for _, cal := range m.calendars {
		if spaceSlug != "" && cal.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, cal)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) CreateEvent(_ context.Context, ev Event) (*Event, error) {
	if err := validateEventInput(&ev); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if ev.ID == "" {
		ev.ID = suitekit.NewUUID()
	}
	if ev.ICalUID == "" {
		ev.ICalUID = ev.ID + "@workspace.fdbase.local"
	}
	ev.CreatedAt = now
	ev.UpdatedAt = now

	m.mu.Lock()
	defer m.mu.Unlock()
	cal, ok := m.calendars[ev.CalendarID]
	if !ok {
		return nil, fmt.Errorf("%w: calendar %q not found", ErrNotFound, ev.CalendarID)
	}
	if ev.OrgID == "" {
		ev.OrgID = cal.OrgID
	}
	if ev.SpaceID == "" {
		ev.SpaceID = cal.SpaceID
	}
	if ev.SpaceSlug == "" {
		ev.SpaceSlug = cal.SpaceSlug
	}
	m.events[ev.ID] = ev
	m.occurrences[ev.ID] = []EventOccurrence{{
		ID:         suitekit.NewUUID(),
		CalendarID: ev.CalendarID,
		EventID:    ev.ID,
		StartUTC:   ev.StartUTC,
		EndUTC:     ev.EndUTC,
		Status:     ev.Status,
	}}
	m.outbox = append(m.outbox, SyncOutboxEntry{
		ID:         suitekit.NewUUID(),
		CalendarID: ev.CalendarID,
		EventID:    ev.ID,
		Operation:  "upsert",
		Status:     "pending",
		CreatedAt:  now,
	})
	cp := ev
	return &cp, nil
}

func (m *MemoryStore) GetEvent(_ context.Context, id string) (*Event, error) {
	m.mu.RLock()
	ev, ok := m.events[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := ev
	return &cp, nil
}

func (m *MemoryStore) UpdateEvent(_ context.Context, ev Event) (*Event, error) {
	if strings.TrimSpace(ev.ID) == "" {
		return nil, fmt.Errorf("%w: event id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.events[ev.ID]
	if !ok {
		return nil, ErrNotFound
	}
	if strings.TrimSpace(ev.Title) != "" {
		cur.Title = strings.TrimSpace(ev.Title)
	}
	if ev.Description != "" {
		cur.Description = ev.Description
	}
	if ev.Location != "" {
		cur.Location = ev.Location
	}
	if ev.ConferenceURL != "" {
		cur.ConferenceURL = ev.ConferenceURL
	}
	if !ev.StartUTC.IsZero() {
		cur.StartUTC = ev.StartUTC.UTC()
	}
	if !ev.EndUTC.IsZero() {
		cur.EndUTC = ev.EndUTC.UTC()
	}
	if !cur.EndUTC.After(cur.StartUTC) {
		return nil, fmt.Errorf("%w: end_utc must be after start_utc", ErrInvalidInput)
	}
	if ev.Status != "" {
		cur.Status = ev.Status
	}
	cur.Sequence++
	cur.UpdatedAt = time.Now().UTC()
	m.events[cur.ID] = cur
	m.occurrences[cur.ID] = []EventOccurrence{{
		ID:         suitekit.NewUUID(),
		CalendarID: cur.CalendarID,
		EventID:    cur.ID,
		StartUTC:   cur.StartUTC,
		EndUTC:     cur.EndUTC,
		Status:     cur.Status,
	}}
	m.outbox = append(m.outbox, SyncOutboxEntry{
		ID:         suitekit.NewUUID(),
		CalendarID: cur.CalendarID,
		EventID:    cur.ID,
		Operation:  "upsert",
		Status:     "pending",
		CreatedAt:  cur.UpdatedAt,
	})
	cp := cur
	return &cp, nil
}

func (m *MemoryStore) DeleteEvent(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev, ok := m.events[id]
	if !ok {
		return ErrNotFound
	}
	delete(m.events, id)
	delete(m.occurrences, id)
	m.outbox = append(m.outbox, SyncOutboxEntry{
		ID:         suitekit.NewUUID(),
		CalendarID: ev.CalendarID,
		EventID:    ev.ID,
		Operation:  "delete",
		Status:     "pending",
		CreatedAt:  time.Now().UTC(),
	})
	return nil
}

func (m *MemoryStore) ListEvents(_ context.Context, filter EventFilter) ([]Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	out := make([]Event, 0, len(m.events))
	for _, ev := range m.events {
		if filter.SpaceSlug != "" && ev.SpaceSlug != filter.SpaceSlug {
			continue
		}
		if filter.CalendarID != "" && ev.CalendarID != filter.CalendarID {
			continue
		}
		if filter.FromUTC != nil && ev.EndUTC.Before(*filter.FromUTC) {
			continue
		}
		if filter.ToUTC != nil && ev.StartUTC.After(*filter.ToUTC) {
			continue
		}
		if q != "" && !matchesEventText(ev, q) {
			continue
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartUTC.Before(out[j].StartUTC) })
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (m *MemoryStore) SearchEvents(_ context.Context, query string, spaceSlugs []string, limit int) ([]Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(query))
	allowed := make(map[string]struct{}, len(spaceSlugs))
	for _, s := range spaceSlugs {
		if s = strings.TrimSpace(s); s != "" {
			allowed[s] = struct{}{}
		}
	}
	out := make([]Event, 0)
	for _, ev := range m.events {
		if len(allowed) > 0 {
			if _, ok := allowed[ev.SpaceSlug]; !ok {
				continue
			}
		}
		if q != "" && !matchesEventText(ev, q) {
			continue
		}
		out = append(out, ev)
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
	for id, ev := range m.events {
		if (spaceID != "" && ev.SpaceID == spaceID) || (spaceSlug != "" && ev.SpaceSlug == spaceSlug) {
			delete(m.events, id)
			delete(m.occurrences, id)
			removed++
		}
	}
	for id, cal := range m.calendars {
		if (spaceID != "" && cal.SpaceID == spaceID) || (spaceSlug != "" && cal.SpaceSlug == spaceSlug) {
			delete(m.calendars, id)
			removed++
		}
	}
	return removed, nil
}

// OutboxLen returns queued outbox count for diagnostics/tests.
func (m *MemoryStore) OutboxLen() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.outbox)
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

func matchesEventText(ev Event, lowerQuery string) bool {
	return strings.Contains(strings.ToLower(ev.Title), lowerQuery) ||
		strings.Contains(strings.ToLower(ev.Description), lowerQuery) ||
		strings.Contains(strings.ToLower(ev.Location), lowerQuery)
}

func validateEventInput(ev *Event) error {
	ev.Title = strings.TrimSpace(ev.Title)
	if ev.Title == "" {
		return fmt.Errorf("%w: event title is required", ErrInvalidInput)
	}
	if strings.TrimSpace(ev.CalendarID) == "" {
		return fmt.Errorf("%w: calendar_id is required", ErrInvalidInput)
	}
	if ev.StartUTC.IsZero() || ev.EndUTC.IsZero() {
		return fmt.Errorf("%w: start_utc and end_utc are required", ErrInvalidInput)
	}
	ev.StartUTC = ev.StartUTC.UTC()
	ev.EndUTC = ev.EndUTC.UTC()
	if !ev.EndUTC.After(ev.StartUTC) {
		return fmt.Errorf("%w: end_utc must be after start_utc", ErrInvalidInput)
	}
	if ev.StartTZ == "" {
		ev.StartTZ = "UTC"
	}
	if ev.EndTZ == "" {
		ev.EndTZ = ev.StartTZ
	}
	if ev.Status == "" {
		ev.Status = "confirmed"
	}
	if ev.Transparency == "" {
		ev.Transparency = "opaque"
	}
	if len(ev.ReminderMinutes) == 0 {
		ev.ReminderMinutes = []int{15}
	}
	if ev.LinkedURIs == nil {
		ev.LinkedURIs = []string{}
	}
	return nil
}

// PGStore persists workspace-calendar state strictly inside app_workspace_calendar.*.
type PGStore struct {
	pool                  *pgxpool.Pool
	calendarsHasSpaceSlug bool
	eventsHasSpaceSlug    bool
}

// NewPGStore connects to PostgreSQL, applies the isolated app_workspace_calendar migration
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
		pool:                  pool,
		calendarsHasSpaceSlug: cols.Has("calendars", "space_slug"),
		eventsHasSpaceSlug:    cols.Has("calendar_events", "space_slug"),
	}
}

func (s *PGStore) calendarSpaceSlugExpr() string {
	if s.calendarsHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) eventSpaceSlugExpr() string {
	if s.eventsHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close()                         { s.pool.Close() }

func (s *PGStore) CreateCalendar(ctx context.Context, cal Calendar) (*Calendar, error) {
	cal.Name = strings.TrimSpace(cal.Name)
	if cal.Name == "" {
		return nil, fmt.Errorf("%w: calendar name is required", ErrInvalidInput)
	}
	if cal.ID == "" {
		cal.ID = suitekit.NewUUID()
	}
	if cal.OrgID == "" {
		cal.OrgID = suitekit.NewUUID()
	}
	if cal.SpaceID == "" {
		cal.SpaceID = suitekit.NewUUID()
	}
	if cal.ColorToken == "" {
		cal.ColorToken = "accent"
	}
	if cal.Timezone == "" {
		cal.Timezone = "UTC"
	}
	if cal.Visibility == "" {
		cal.Visibility = "shared"
	}
	if cal.Provider == "" {
		cal.Provider = "local"
	}
	var err error
	if s.calendarsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_calendar.calendars
  (id, org_id, space_id, space_slug, owner_id, name, description, color_token, timezone, visibility, provider, is_read_only)
VALUES ($1, $2, $3, $4, NULLIF($5, '')::uuid, $6, $7, $8, $9, $10, $11, $12)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			cal.ID, cal.OrgID, cal.SpaceID, cal.SpaceSlug, cal.OwnerID,
			cal.Name, cal.Description, cal.ColorToken, cal.Timezone, cal.Visibility, cal.Provider, cal.IsReadOnly,
		).Scan(&cal.CreatedAt, &cal.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_calendar.calendars
  (id, org_id, space_id, owner_id, name, description, color_token, timezone, visibility, provider, is_read_only)
VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5, $6, $7, $8, $9, $10, $11)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			cal.ID, cal.OrgID, cal.SpaceID, cal.OwnerID,
			cal.Name, cal.Description, cal.ColorToken, cal.Timezone, cal.Visibility, cal.Provider, cal.IsReadOnly,
		).Scan(&cal.CreatedAt, &cal.UpdatedAt)
	}
	if err != nil {
		return nil, fmt.Errorf("insert calendar: %w", err)
	}
	return &cal, nil
}

func (s *PGStore) GetCalendar(ctx context.Context, id string) (*Calendar, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, COALESCE(owner_id::text, ''),
       name, description, color_token, timezone, visibility, provider, is_read_only, created_at, updated_at
FROM app_workspace_calendar.calendars
WHERE id = $1::uuid AND deleted_at IS NULL`, s.calendarSpaceSlugExpr())
	var cal Calendar
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&cal.ID, &cal.OrgID, &cal.SpaceID, &cal.SpaceSlug, &cal.OwnerID,
		&cal.Name, &cal.Description, &cal.ColorToken, &cal.Timezone, &cal.Visibility,
		&cal.Provider, &cal.IsReadOnly, &cal.CreatedAt, &cal.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &cal, nil
}

func (s *PGStore) ListCalendars(ctx context.Context, spaceSlug string) ([]Calendar, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if s.calendarsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, COALESCE(owner_id::text, ''),
       name, description, color_token, timezone, visibility, provider, is_read_only, created_at, updated_at
FROM app_workspace_calendar.calendars
WHERE deleted_at IS NULL AND ($1 = '' OR space_slug = $1)
ORDER BY created_at ASC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, COALESCE(owner_id::text, ''),
       name, description, color_token, timezone, visibility, provider, is_read_only, created_at, updated_at
FROM app_workspace_calendar.calendars
WHERE deleted_at IS NULL
ORDER BY created_at ASC`
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Calendar
	for rows.Next() {
		var cal Calendar
		if err := rows.Scan(
			&cal.ID, &cal.OrgID, &cal.SpaceID, &cal.SpaceSlug, &cal.OwnerID,
			&cal.Name, &cal.Description, &cal.ColorToken, &cal.Timezone, &cal.Visibility,
			&cal.Provider, &cal.IsReadOnly, &cal.CreatedAt, &cal.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, cal)
	}
	return out, rows.Err()
}

func (s *PGStore) CreateEvent(ctx context.Context, ev Event) (*Event, error) {
	if err := validateEventInput(&ev); err != nil {
		return nil, err
	}
	if ev.ID == "" {
		ev.ID = suitekit.NewUUID()
	}
	if ev.ICalUID == "" {
		ev.ICalUID = ev.ID + "@workspace.fdbase.local"
	}
	cal, err := s.GetCalendar(ctx, ev.CalendarID)
	if err != nil {
		return nil, err
	}
	if ev.OrgID == "" {
		ev.OrgID = cal.OrgID
	}
	if ev.SpaceID == "" {
		ev.SpaceID = cal.SpaceID
	}
	if ev.SpaceSlug == "" {
		ev.SpaceSlug = cal.SpaceSlug
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if s.eventsHasSpaceSlug {
		const insEvent = `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, space_slug, calendar_id, title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_all_day, start_utc, end_utc, rrule,
   ical_uid, sequence, status, transparency, linked_uris, reminder_minutes, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,NULLIF($24,'')::uuid)
RETURNING created_at, updated_at`
		err = tx.QueryRow(ctx, insEvent,
			ev.ID, ev.OrgID, ev.SpaceID, ev.SpaceSlug, ev.CalendarID,
			ev.Title, ev.Description, ev.Location, ev.ConferenceURL,
			ev.StartUTC.UTC(), ev.EndUTC.UTC(), ev.StartTZ, ev.EndTZ, ev.IsAllDay,
			ev.StartUTC, ev.EndUTC, ev.RRule, ev.ICalUID, ev.Sequence, ev.Status,
			ev.Transparency, ev.LinkedURIs, ev.ReminderMinutes, ev.CreatedBy,
		).Scan(&ev.CreatedAt, &ev.UpdatedAt)
	} else {
		const insEvent = `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, calendar_id, title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_all_day, start_utc, end_utc, rrule,
   ical_uid, sequence, status, transparency, linked_uris, reminder_minutes, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,NULLIF($23,'')::uuid)
RETURNING created_at, updated_at`
		err = tx.QueryRow(ctx, insEvent,
			ev.ID, ev.OrgID, ev.SpaceID, ev.CalendarID,
			ev.Title, ev.Description, ev.Location, ev.ConferenceURL,
			ev.StartUTC.UTC(), ev.EndUTC.UTC(), ev.StartTZ, ev.EndTZ, ev.IsAllDay,
			ev.StartUTC, ev.EndUTC, ev.RRule, ev.ICalUID, ev.Sequence, ev.Status,
			ev.Transparency, ev.LinkedURIs, ev.ReminderMinutes, ev.CreatedBy,
		).Scan(&ev.CreatedAt, &ev.UpdatedAt)
	}
	if err != nil {
		return nil, fmt.Errorf("insert calendar_events: %w", err)
	}

	const insOcc = `
INSERT INTO app_workspace_calendar.event_occurrences
  (org_id, space_id, calendar_id, event_id, master_event_id, start_utc, end_utc, is_all_day, status, transparency)
VALUES ($1,$2,$3,$4,$4,$5,$6,$7,$8,$9)`
	if _, err := tx.Exec(ctx, insOcc,
		ev.OrgID, ev.SpaceID, ev.CalendarID, ev.ID, ev.StartUTC, ev.EndUTC, ev.IsAllDay, ev.Status, ev.Transparency,
	); err != nil {
		return nil, fmt.Errorf("insert event_occurrences: %w", err)
	}

	payload, _ := json.Marshal(map[string]any{"event_id": ev.ID, "title": ev.Title})
	const insOutbox = `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1,$2,$3,'upsert',$4)`
	if _, err := tx.Exec(ctx, insOutbox, ev.OrgID, ev.CalendarID, ev.ID, payload); err != nil {
		return nil, fmt.Errorf("insert calendar_sync_outbox: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &ev, nil
}

func (s *PGStore) GetEvent(ctx context.Context, id string) (*Event, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, calendar_id::text,
       title, description, location, conference_url, start_utc, end_utc, start_tz, end_tz,
       is_all_day, rrule, ical_uid, sequence, status, transparency, linked_uris, reminder_minutes,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_calendar.calendar_events
WHERE id = $1::uuid AND deleted_at IS NULL`, s.eventSpaceSlugExpr())
	var ev Event
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&ev.ID, &ev.OrgID, &ev.SpaceID, &ev.SpaceSlug, &ev.CalendarID,
		&ev.Title, &ev.Description, &ev.Location, &ev.ConferenceURL, &ev.StartUTC, &ev.EndUTC,
		&ev.StartTZ, &ev.EndTZ, &ev.IsAllDay, &ev.RRule, &ev.ICalUID, &ev.Sequence,
		&ev.Status, &ev.Transparency, &ev.LinkedURIs, &ev.ReminderMinutes, &ev.CreatedBy,
		&ev.CreatedAt, &ev.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &ev, nil
}

func (s *PGStore) UpdateEvent(ctx context.Context, ev Event) (*Event, error) {
	cur, err := s.GetEvent(ctx, ev.ID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(ev.Title) != "" {
		cur.Title = strings.TrimSpace(ev.Title)
	}
	if ev.Description != "" {
		cur.Description = ev.Description
	}
	if ev.Location != "" {
		cur.Location = ev.Location
	}
	if ev.ConferenceURL != "" {
		cur.ConferenceURL = ev.ConferenceURL
	}
	if !ev.StartUTC.IsZero() {
		cur.StartUTC = ev.StartUTC.UTC()
	}
	if !ev.EndUTC.IsZero() {
		cur.EndUTC = ev.EndUTC.UTC()
	}
	if !cur.EndUTC.After(cur.StartUTC) {
		return nil, fmt.Errorf("%w: end_utc must be after start_utc", ErrInvalidInput)
	}
	if ev.Status != "" {
		cur.Status = ev.Status
	}
	cur.Sequence++

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const q = `
UPDATE app_workspace_calendar.calendar_events
SET title=$2, description=$3, location=$4, conference_url=$5, start_utc=$6::timestamptz, end_utc=$7::timestamptz,
    dtstart_local=($6::timestamptz AT TIME ZONE 'UTC'), dtend_local=($7::timestamptz AT TIME ZONE 'UTC'),
    status=$8, sequence=$9, updated_at=now()
WHERE id=$1::uuid AND deleted_at IS NULL
RETURNING updated_at`
	if err := tx.QueryRow(ctx, q, cur.ID, cur.Title, cur.Description, cur.Location, cur.ConferenceURL, cur.StartUTC, cur.EndUTC, cur.Status, cur.Sequence).Scan(&cur.UpdatedAt); err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_calendar.event_occurrences WHERE event_id = $1::uuid`, cur.ID); err != nil {
		return nil, fmt.Errorf("clear event_occurrences: %w", err)
	}
	const insOcc = `
INSERT INTO app_workspace_calendar.event_occurrences
  (org_id, space_id, calendar_id, event_id, master_event_id, start_utc, end_utc, is_all_day, status, transparency)
VALUES ($1,$2,$3,$4,$4,$5,$6,$7,$8,$9)`
	if _, err := tx.Exec(ctx, insOcc,
		cur.OrgID, cur.SpaceID, cur.CalendarID, cur.ID, cur.StartUTC, cur.EndUTC, cur.IsAllDay, cur.Status, cur.Transparency,
	); err != nil {
		return nil, fmt.Errorf("refresh event_occurrences: %w", err)
	}

	payload, _ := json.Marshal(map[string]any{"event_id": cur.ID, "title": cur.Title, "sequence": cur.Sequence})
	const insOutbox = `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1,$2,$3,'upsert',$4)`
	if _, err := tx.Exec(ctx, insOutbox, cur.OrgID, cur.CalendarID, cur.ID, payload); err != nil {
		return nil, fmt.Errorf("insert calendar_sync_outbox: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return cur, nil
}

func (s *PGStore) DeleteEvent(ctx context.Context, id string) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var orgID, calendarID string
	err = tx.QueryRow(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET deleted_at = now(), updated_at = now()
WHERE id = $1::uuid AND deleted_at IS NULL
RETURNING org_id::text, calendar_id::text`, id).Scan(&orgID, &calendarID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_calendar.event_occurrences WHERE event_id = $1::uuid`, id); err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]any{"event_id": id})
	if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1,$2,$3,'delete',$4)`, orgID, calendarID, id, payload); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PGStore) ListEvents(ctx context.Context, filter EventFilter) ([]Event, error) {
	if filter.CalendarID != "" && !suitekit.IsUUID(filter.CalendarID) {
		return []Event{}, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.eventsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, calendar_id::text,
       title, description, location, conference_url, start_utc, end_utc, start_tz, end_tz,
       is_all_day, rrule, ical_uid, sequence, status, transparency, linked_uris, reminder_minutes,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_calendar.calendar_events
WHERE deleted_at IS NULL
  AND ($1 = '' OR space_slug = $1)
  AND ($2 = '' OR calendar_id = NULLIF($2, '')::uuid)
  AND ($3 = '' OR title ILIKE '%' || $3 || '%' OR description ILIKE '%' || $3 || '%' OR location ILIKE '%' || $3 || '%')
  AND ($4::timestamptz IS NULL OR end_utc >= $4::timestamptz)
  AND ($5::timestamptz IS NULL OR start_utc <= $5::timestamptz)
ORDER BY start_utc ASC
LIMIT $6`
		rows, err = s.pool.Query(ctx, q, filter.SpaceSlug, filter.CalendarID, filter.Query, filter.FromUTC, filter.ToUTC, limit)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, calendar_id::text,
       title, description, location, conference_url, start_utc, end_utc, start_tz, end_tz,
       is_all_day, rrule, ical_uid, sequence, status, transparency, linked_uris, reminder_minutes,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_calendar.calendar_events
WHERE deleted_at IS NULL
  AND ($1 = '' OR calendar_id = NULLIF($1, '')::uuid)
  AND ($2 = '' OR title ILIKE '%' || $2 || '%' OR description ILIKE '%' || $2 || '%' OR location ILIKE '%' || $2 || '%')
  AND ($3::timestamptz IS NULL OR end_utc >= $3::timestamptz)
  AND ($4::timestamptz IS NULL OR start_utc <= $4::timestamptz)
ORDER BY start_utc ASC
LIMIT $5`
		rows, err = s.pool.Query(ctx, q, filter.CalendarID, filter.Query, filter.FromUTC, filter.ToUTC, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		if err := rows.Scan(
			&ev.ID, &ev.OrgID, &ev.SpaceID, &ev.SpaceSlug, &ev.CalendarID,
			&ev.Title, &ev.Description, &ev.Location, &ev.ConferenceURL, &ev.StartUTC, &ev.EndUTC,
			&ev.StartTZ, &ev.EndTZ, &ev.IsAllDay, &ev.RRule, &ev.ICalUID, &ev.Sequence,
			&ev.Status, &ev.Transparency, &ev.LinkedURIs, &ev.ReminderMinutes, &ev.CreatedBy,
			&ev.CreatedAt, &ev.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PGStore) SearchEvents(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Event, error) {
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
	if s.eventsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, calendar_id::text,
       title, description, location, conference_url, start_utc, end_utc, start_tz, end_tz,
       is_all_day, rrule, ical_uid, sequence, status, transparency, linked_uris, reminder_minutes,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_calendar.calendar_events
WHERE deleted_at IS NULL
  AND (COALESCE(cardinality($1::text[]), 0) = 0 OR space_slug = ANY($1::text[]))
  AND ($2 = '' OR to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(description,'') || ' ' || coalesce(location,'')) @@ plainto_tsquery('simple', $2))
ORDER BY updated_at DESC
LIMIT $3`
		rows, err = s.pool.Query(ctx, q, spaceSlugs, query, limit)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, calendar_id::text,
       title, description, location, conference_url, start_utc, end_utc, start_tz, end_tz,
       is_all_day, rrule, ical_uid, sequence, status, transparency, linked_uris, reminder_minutes,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_calendar.calendar_events
WHERE deleted_at IS NULL
  AND ($1 = '' OR to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(description,'') || ' ' || coalesce(location,'')) @@ plainto_tsquery('simple', $1))
ORDER BY updated_at DESC
LIMIT $2`
		rows, err = s.pool.Query(ctx, q, query, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		if err := rows.Scan(
			&ev.ID, &ev.OrgID, &ev.SpaceID, &ev.SpaceSlug, &ev.CalendarID,
			&ev.Title, &ev.Description, &ev.Location, &ev.ConferenceURL, &ev.StartUTC, &ev.EndUTC,
			&ev.StartTZ, &ev.EndTZ, &ev.IsAllDay, &ev.RRule, &ev.ICalUID, &ev.Sequence,
			&ev.Status, &ev.Transparency, &ev.LinkedURIs, &ev.ReminderMinutes, &ev.CreatedBy,
			&ev.CreatedAt, &ev.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PGStore) DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error) {
	if !suitekit.IsUUID(spaceID) {
		spaceID = ""
	}
	spaceSlug = strings.TrimSpace(spaceSlug)
	if s.calendarsHasSpaceSlug {
		if spaceID == "" && spaceSlug == "" {
			return 0, nil
		}
		const q = `
DELETE FROM app_workspace_calendar.calendars
WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`
		ct, err := s.pool.Exec(ctx, q, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		return int(ct.RowsAffected()), nil
	}
	if spaceID == "" {
		return 0, nil
	}
	const q = `DELETE FROM app_workspace_calendar.calendars WHERE space_id = $1::uuid`
	ct, err := s.pool.Exec(ctx, q, spaceID)
	if err != nil {
		return 0, err
	}
	return int(ct.RowsAffected()), nil
}
