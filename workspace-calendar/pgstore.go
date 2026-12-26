package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore persists workspace-calendar state strictly inside app_workspace_calendar.*.
type PGStore struct {
	pool                  *suitekit.TenantPool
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
		pool:                  suitekit.NewTenantPool(pool),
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

func optionalUUID(raw string) string {
	raw = strings.TrimSpace(raw)
	if suitekit.IsUUID(raw) {
		return raw
	}
	return ""
}

func filterUUIDs(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if u := optionalUUID(s); u != "" {
			out = append(out, u)
		}
	}
	return out
}

func pgTimestampStrings(localISO []string) []string {
	out := make([]string, 0, len(localISO))
	for _, item := range localISO {
		if t, ok := parseLocalWall(item); ok {
			out = append(out, t.Format("2006-01-02 15:04:05"))
		}
	}
	return out
}

func pgDateSpanFor(ev Event) *string {
	if !ev.IsAllDay || ev.StartDate == "" || ev.EndDate == "" {
		return nil
	}
	ds := fmt.Sprintf("[%s,%s)", ev.StartDate, ev.EndDate)
	return &ds
}

func (s *PGStore) CreateCalendar(ctx context.Context, cal Calendar) (*Calendar, error) {
	if err := validateCalendarCreate(&cal); err != nil {
		return nil, err
	}
	if !suitekit.IsUUID(cal.ID) {
		cal.ID = suitekit.NewUUID()
	}
	if !suitekit.IsUUID(cal.OrgID) {
		cal.OrgID = suitekit.NewUUID()
	}
	if !suitekit.IsUUID(cal.SpaceID) {
		cal.SpaceID = suitekit.NewUUID()
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, cal.OrgID, "")
	ownerUUID := optionalUUID(cal.OwnerID)

	var err error
	if s.calendarsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_calendar.calendars
  (id, org_id, space_id, space_slug, owner_id, name, description, color_token, timezone, visibility, provider, feed_url, is_read_only)
VALUES ($1::uuid, $2::uuid, $3::uuid, $4, NULLIF($5, '')::uuid, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			cal.ID, cal.OrgID, cal.SpaceID, cal.SpaceSlug, ownerUUID,
			cal.Name, cal.Description, cal.ColorToken, cal.Timezone, cal.Visibility, cal.Provider, cal.FeedURL, cal.IsReadOnly,
		).Scan(&cal.CreatedAt, &cal.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_calendar.calendars
  (id, org_id, space_id, owner_id, name, description, color_token, timezone, visibility, provider, feed_url, is_read_only)
VALUES ($1::uuid, $2::uuid, $3::uuid, NULLIF($4, '')::uuid, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			cal.ID, cal.OrgID, cal.SpaceID, ownerUUID,
			cal.Name, cal.Description, cal.ColorToken, cal.Timezone, cal.Visibility, cal.Provider, cal.FeedURL, cal.IsReadOnly,
		).Scan(&cal.CreatedAt, &cal.UpdatedAt)
	}
	if err != nil {
		return nil, fmt.Errorf("insert calendar: %w", err)
	}
	cal.OwnerID = ownerUUID
	cal.URI = CalendarURI(cal.SpaceSlug, cal.ID)
	return &cal, nil
}

func (s *PGStore) GetCalendar(ctx context.Context, id string) (*Calendar, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, COALESCE(owner_id::text, ''),
       name, description, color_token, timezone, visibility, provider, feed_url, is_read_only, created_at, updated_at
FROM app_workspace_calendar.calendars
WHERE id = $1::uuid AND deleted_at IS NULL`, s.calendarSpaceSlugExpr())
	var cal Calendar
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&cal.ID, &cal.OrgID, &cal.SpaceID, &cal.SpaceSlug, &cal.OwnerID,
		&cal.Name, &cal.Description, &cal.ColorToken, &cal.Timezone, &cal.Visibility,
		&cal.Provider, &cal.FeedURL, &cal.IsReadOnly, &cal.CreatedAt, &cal.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	cal.URI = CalendarURI(cal.SpaceSlug, cal.ID)
	return &cal, nil
}

func (s *PGStore) UpdateCalendar(ctx context.Context, id string, patch CalendarPatch) (*Calendar, error) {
	cur, err := s.GetCalendar(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := applyCalendarPatch(cur, patch); err != nil {
		return nil, err
	}
	const q = `
UPDATE app_workspace_calendar.calendars
SET name = $2, description = $3, color_token = $4, timezone = $5, visibility = $6, is_read_only = $7, updated_at = now()
WHERE id = $1::uuid AND deleted_at IS NULL
RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, cur.ID, cur.Name, cur.Description, cur.ColorToken, cur.Timezone, cur.Visibility, cur.IsReadOnly).Scan(&cur.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return cur, nil
}

func (s *PGStore) DeleteCalendar(ctx context.Context, id string) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ct, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendars
SET deleted_at = now(), updated_at = now()
WHERE id = $1::uuid AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_calendar.event_occurrences WHERE calendar_id = $1::uuid`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET deleted_at = now(), updated_at = now()
WHERE calendar_id = $1::uuid AND deleted_at IS NULL`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (s *PGStore) ListCalendars(ctx context.Context, filter CalendarFilter) ([]Calendar, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, filter.OrgID, "")
	if filter.FilterPrivate && strings.TrimSpace(filter.OrgID) == "" {
		return []Calendar{}, nil
	}
	if filter.OrgID != "" && !suitekit.IsUUID(filter.OrgID) {
		return []Calendar{}, nil
	}
	if filter.SpaceID != "" && !suitekit.IsUUID(filter.SpaceID) {
		return []Calendar{}, nil
	}
	viewerUUID := optionalUUID(filter.ViewerUserID)
	spaceUUIDs := filterUUIDs(filter.SpaceIDs)
	spaceSlugs := filter.SpaceSlugs
	if spaceSlugs == nil {
		spaceSlugs = []string{}
	}

	var (
		rows pgx.Rows
		err  error
	)
	if s.calendarsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, COALESCE(owner_id::text, ''),
       name, description, color_token, timezone, visibility, provider, feed_url, is_read_only, created_at, updated_at
FROM app_workspace_calendar.calendars
WHERE deleted_at IS NULL
  AND ($1 = '' OR org_id = NULLIF($1, '')::uuid)
  AND ($2 = '' OR space_slug = $2)
  AND ($3 = '' OR space_id = NULLIF($3, '')::uuid)
  AND (
    (COALESCE(cardinality($4::text[]), 0) = 0 AND COALESCE(cardinality($5::uuid[]), 0) = 0)
    OR (COALESCE(cardinality($4::text[]), 0) > 0 AND space_slug = ANY($4::text[]))
    OR (COALESCE(cardinality($5::uuid[]), 0) > 0 AND space_id = ANY($5::uuid[]))
  )
  AND (NOT $6::boolean OR visibility <> 'private' OR $7::boolean OR ($8 <> '' AND owner_id = NULLIF($8, '')::uuid))
ORDER BY created_at ASC`
		rows, err = s.pool.Query(ctx, q,
			filter.OrgID, filter.SpaceSlug, filter.SpaceID,
			spaceSlugs, spaceUUIDs,
			filter.FilterPrivate, filter.ViewerIsAdmin, viewerUUID,
		)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, COALESCE(owner_id::text, ''),
       name, description, color_token, timezone, visibility, provider, feed_url, is_read_only, created_at, updated_at
FROM app_workspace_calendar.calendars
WHERE deleted_at IS NULL
  AND ($1 = '' OR org_id = NULLIF($1, '')::uuid)
  AND ($2 = '' OR space_id = NULLIF($2, '')::uuid)
  AND (COALESCE(cardinality($3::uuid[]), 0) = 0 OR space_id = ANY($3::uuid[]))
  AND (NOT $4::boolean OR visibility <> 'private' OR $5::boolean OR ($6 <> '' AND owner_id = NULLIF($6, '')::uuid))
ORDER BY created_at ASC`
		rows, err = s.pool.Query(ctx, q,
			filter.OrgID, filter.SpaceID, spaceUUIDs,
			filter.FilterPrivate, filter.ViewerIsAdmin, viewerUUID,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Calendar, 0)
	for rows.Next() {
		var cal Calendar
		if err := rows.Scan(
			&cal.ID, &cal.OrgID, &cal.SpaceID, &cal.SpaceSlug, &cal.OwnerID,
			&cal.Name, &cal.Description, &cal.ColorToken, &cal.Timezone, &cal.Visibility,
			&cal.Provider, &cal.FeedURL, &cal.IsReadOnly, &cal.CreatedAt, &cal.UpdatedAt,
		); err != nil {
			return nil, err
		}
		cal.URI = CalendarURI(cal.SpaceSlug, cal.ID)
		out = append(out, cal)
	}
	return out, rows.Err()
}

func (s *PGStore) eventSelectColumns(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	slugExpr := "''::text"
	if s.eventsHasSpaceSlug {
		slugExpr = p + "space_slug"
	}
	return fmt.Sprintf(`
%sid::text, %sorg_id::text, %sspace_id::text, %s, %scalendar_id::text,
COALESCE(%smaster_event_id::text, ''),
COALESCE(to_char(%srecurrence_id, 'YYYY-MM-DD"T"HH24:MI:SS'), ''),
%sis_cancelled, %stitle, %sdescription, %slocation, %sconference_url,
%sstart_utc, %send_utc,
to_char(%sdtstart_local, 'YYYY-MM-DD"T"HH24:MI:SS'),
to_char(%sdtend_local, 'YYYY-MM-DD"T"HH24:MI:SS'),
COALESCE(to_char(lower(%sdate_span), 'YYYY-MM-DD'), ''),
COALESCE(to_char(upper(%sdate_span), 'YYYY-MM-DD'), ''),
%sstart_tz, %send_tz, %sis_floating, %sis_all_day,
%srrule,
COALESCE((SELECT array_agg(to_char(x, 'YYYY-MM-DD"T"HH24:MI:SS')) FROM unnest(%sexdates) x), '{}'::text[]),
COALESCE((SELECT array_agg(to_char(x, 'YYYY-MM-DD"T"HH24:MI:SS')) FROM unnest(%srdates) x), '{}'::text[]),
%srecurrence_horizon_until,
%sical_uid, %ssequence, %setag, %sstatus, %stransparency,
%sattendees::text, %slinked_uris, %sreminder_minutes, %strust_level, %sical_extra::text,
COALESCE(%sidempotency_key, ''), COALESCE(%screated_by::text, ''), %screated_at, %supdated_at`,
		p, p, p, slugExpr, p,
		p, p, p, p, p, p, p,
		p, p, p, p, p, p,
		p, p, p, p, p, p, p,
		p, p, p, p, p, p,
		p, p, p, p, p, p, p, p, p,
	)
}

func scanEventRow(scanner interface{ Scan(dest ...any) error }) (Event, error) {
	var (
		ev           Event
		attJSON      string
		extraJSON    string
		exDates      []string
		rDates       []string
		linkedURIs   []string
		reminderMins []int
	)
	err := scanner.Scan(
		&ev.ID, &ev.OrgID, &ev.SpaceID, &ev.SpaceSlug, &ev.CalendarID,
		&ev.MasterEventID, &ev.RecurrenceID,
		&ev.IsCancelled, &ev.Title, &ev.Description, &ev.Location, &ev.ConferenceURL,
		&ev.StartUTC, &ev.EndUTC,
		&ev.DTStartLocal, &ev.DTEndLocal,
		&ev.StartDate, &ev.EndDate,
		&ev.StartTZ, &ev.EndTZ, &ev.IsFloating, &ev.IsAllDay,
		&ev.RRule, &exDates, &rDates, &ev.RecurrenceHorizonUntil,
		&ev.ICalUID, &ev.Sequence, &ev.ETag, &ev.Status, &ev.Transparency,
		&attJSON, &linkedURIs, &reminderMins, &ev.TrustLevel, &extraJSON,
		&ev.IdempotencyKey, &ev.CreatedBy, &ev.CreatedAt, &ev.UpdatedAt,
	)
	if err != nil {
		return Event{}, err
	}
	ev.ExDates = exDates
	ev.RDates = rDates
	if linkedURIs == nil {
		linkedURIs = []string{}
	}
	ev.LinkedURIs = linkedURIs
	if reminderMins == nil {
		reminderMins = []int{}
	}
	ev.ReminderMinutes = reminderMins
	if strings.TrimSpace(attJSON) != "" {
		_ = json.Unmarshal([]byte(attJSON), &ev.Attendees)
	}
	if ev.Attendees == nil {
		ev.Attendees = []Attendee{}
	}
	if strings.TrimSpace(extraJSON) != "" {
		_ = json.Unmarshal([]byte(extraJSON), &ev.ICalExtra)
	}
	if ev.ICalExtra == nil {
		ev.ICalExtra = map[string]any{}
	}
	ev.URI = EventURI(ev.SpaceSlug, ev.ID)
	return ev, nil
}

func (s *PGStore) getEventQuerier(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, id string) (*Event, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	sql := fmt.Sprintf(`SELECT %s FROM app_workspace_calendar.calendar_events e WHERE e.id = $1::uuid AND e.deleted_at IS NULL`, s.eventSelectColumns("e"))
	ev, err := scanEventRow(q.QueryRow(ctx, sql, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &ev, nil
}

func (s *PGStore) GetEvent(ctx context.Context, id string) (*Event, error) {
	return s.getEventQuerier(ctx, s.pool, id)
}

func (s *PGStore) FindEventByICalUID(ctx context.Context, calendarID, icalUID string) (*Event, error) {
	if !suitekit.IsUUID(calendarID) || strings.TrimSpace(icalUID) == "" {
		return nil, ErrNotFound
	}
	var id string
	err := s.pool.QueryRow(ctx, `
SELECT id::text FROM app_workspace_calendar.calendar_events
WHERE calendar_id = $1::uuid AND ical_uid = $2 AND recurrence_id IS NULL AND deleted_at IS NULL`,
		calendarID, icalUID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetEvent(ctx, id)
}

func (s *PGStore) CreateEvent(ctx context.Context, ev Event) (*Event, error) {
	cal, err := s.GetCalendar(ctx, ev.CalendarID)
	if err != nil {
		return nil, err
	}
	if cal.IsReadOnly {
		return nil, fmt.Errorf("%w: calendar %q is read-only", ErrReadOnly, cal.Name)
	}

	idemKey := strings.TrimSpace(ev.IdempotencyKey)
	if idemKey != "" {
		var existingID string
		qErr := s.pool.QueryRow(ctx, `
SELECT id::text FROM app_workspace_calendar.calendar_events
WHERE calendar_id = $1::uuid AND idempotency_key = $2 AND deleted_at IS NULL`,
			cal.ID, idemKey,
		).Scan(&existingID)
		if qErr == nil && existingID != "" {
			return s.GetEvent(ctx, existingID)
		}
	}

	if err := prepareEventForStorage(&ev, cal); err != nil {
		return nil, err
	}
	if !suitekit.IsUUID(ev.ID) {
		ev.ID = suitekit.NewUUID()
	}
	if ev.ICalUID == "" {
		ev.ICalUID = ev.ID + "@workspace.fdbase.local"
	}
	if !suitekit.IsUUID(ev.OrgID) {
		ev.OrgID = cal.OrgID
	}
	if !suitekit.IsUUID(ev.SpaceID) {
		ev.SpaceID = cal.SpaceID
	}
	if ev.SpaceSlug == "" {
		ev.SpaceSlug = cal.SpaceSlug
	}
	ev.ETag = computeEventETag(ev.ICalUID, ev.Sequence, ev.Title, ev.DTStartLocal, ev.DTEndLocal, ev.RRule)

	attJSON, _ := json.Marshal(ev.Attendees)
	extraJSON, _ := json.Marshal(ev.ICalExtra)
	exDatesSQL := pgTimestampStrings(ev.ExDates)
	rDatesSQL := pgTimestampStrings(ev.RDates)
	dateSpanSQL := pgDateSpanFor(ev)
	dtStartSQL := strings.Replace(ev.DTStartLocal, "T", " ", 1)
	dtEndSQL := strings.Replace(ev.DTEndLocal, "T", " ", 1)
	createdByUUID := optionalUUID(ev.CreatedBy)
	var idemPtr *string
	if idemKey != "" {
		idemPtr = &idemKey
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
   dtstart_local, dtend_local, start_tz, end_tz, is_floating, is_all_day, date_span, start_utc, end_utc,
   rrule, exdates, rdates, ical_uid, sequence, etag, status, transparency,
   attendees, linked_uris, reminder_minutes, trust_level, ical_extra, idempotency_key, created_by)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5::uuid,$6,$7,$8,$9,
        $10::timestamp,$11::timestamp,$12,$13,$14,$15,$16::daterange,$17,$18,
        $19,$20::timestamp[],$21::timestamp[],$22,$23,$24,$25,$26,
        $27::jsonb,$28::text[],$29::int[],$30,$31::jsonb,$32,NULLIF($33,'')::uuid)
RETURNING created_at, updated_at`
		err = tx.QueryRow(ctx, insEvent,
			ev.ID, ev.OrgID, ev.SpaceID, ev.SpaceSlug, ev.CalendarID,
			ev.Title, ev.Description, ev.Location, ev.ConferenceURL,
			dtStartSQL, dtEndSQL, ev.StartTZ, ev.EndTZ, ev.IsFloating, ev.IsAllDay, dateSpanSQL,
			ev.StartUTC, ev.EndUTC, ev.RRule, exDatesSQL, rDatesSQL,
			ev.ICalUID, ev.Sequence, ev.ETag, ev.Status, ev.Transparency,
			string(attJSON), ev.LinkedURIs, ev.ReminderMinutes, ev.TrustLevel, string(extraJSON), idemPtr, createdByUUID,
		).Scan(&ev.CreatedAt, &ev.UpdatedAt)
	} else {
		const insEvent = `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, calendar_id, title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_floating, is_all_day, date_span, start_utc, end_utc,
   rrule, exdates, rdates, ical_uid, sequence, etag, status, transparency,
   attendees, linked_uris, reminder_minutes, trust_level, ical_extra, idempotency_key, created_by)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7,$8,
        $9::timestamp,$10::timestamp,$11,$12,$13,$14,$15::daterange,$16,$17,
        $18,$19::timestamp[],$20::timestamp[],$21,$22,$23,$24,$25,
        $26::jsonb,$27::text[],$28::int[],$29,$30::jsonb,$31,NULLIF($32,'')::uuid)
RETURNING created_at, updated_at`
		err = tx.QueryRow(ctx, insEvent,
			ev.ID, ev.OrgID, ev.SpaceID, ev.CalendarID,
			ev.Title, ev.Description, ev.Location, ev.ConferenceURL,
			dtStartSQL, dtEndSQL, ev.StartTZ, ev.EndTZ, ev.IsFloating, ev.IsAllDay, dateSpanSQL,
			ev.StartUTC, ev.EndUTC, ev.RRule, exDatesSQL, rDatesSQL,
			ev.ICalUID, ev.Sequence, ev.ETag, ev.Status, ev.Transparency,
			string(attJSON), ev.LinkedURIs, ev.ReminderMinutes, ev.TrustLevel, string(extraJSON), idemPtr, createdByUUID,
		).Scan(&ev.CreatedAt, &ev.UpdatedAt)
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, fmt.Errorf("%w: event already exists", ErrConflict)
		}
		return nil, fmt.Errorf("insert calendar_events: %w", err)
	}

	if err := s.rematerializeMasterTx(ctx, tx, ev); err != nil {
		return nil, err
	}

	payload, _ := json.Marshal(map[string]any{"event_id": ev.ID, "title": ev.Title})
	if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'upsert',$4::jsonb)`, ev.OrgID, ev.CalendarID, ev.ID, string(payload)); err != nil {
		return nil, fmt.Errorf("insert calendar_sync_outbox: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetEvent(ctx, ev.ID)
}

func (s *PGStore) UpdateEvent(ctx context.Context, id string, patch EventUpdatePatch) (*Event, error) {
	cur, err := s.GetEvent(ctx, id)
	if err != nil {
		return nil, err
	}
	cal, err := s.GetCalendar(ctx, cur.CalendarID)
	if err != nil {
		return nil, err
	}
	if cal.IsReadOnly {
		return nil, fmt.Errorf("%w: calendar %q is read-only", ErrReadOnly, cal.Name)
	}

	scope := strings.ToLower(strings.TrimSpace(patch.Scope))
	if scope == "" {
		if strings.TrimSpace(patch.RecurrenceID) != "" && cur.RRule != "" {
			scope = ScopeSingle
		} else {
			scope = ScopeSeries
		}
	}
	switch scope {
	case ScopeSingle, ScopeSeries, ScopeThisAndFollowing:
	default:
		return nil, fmt.Errorf("%w: invalid update scope %q", ErrInvalidInput, patch.Scope)
	}

	if cur.MasterEventID != "" && (scope == ScopeSeries || scope == ScopeThisAndFollowing) {
		if scope == ScopeThisAndFollowing && strings.TrimSpace(patch.RecurrenceID) == "" {
			patch.RecurrenceID = cur.RecurrenceID
		}
		masterEv, mErr := s.GetEvent(ctx, cur.MasterEventID)
		if mErr != nil {
			return nil, mErr
		}
		cur = masterEv
	}

	if scope == ScopeSingle && cur.RRule != "" && cur.MasterEventID == "" {
		recWall, ok := parseLocalWall(patch.RecurrenceID)
		if !ok {
			return nil, fmt.Errorf("%w: valid recurrence_id is required when scope=single on a recurring event", ErrInvalidInput)
		}
		return s.upsertOccurrenceOverridePG(ctx, cal, cur, recWall, patch)
	}

	if scope == ScopeThisAndFollowing && cur.RRule != "" && cur.MasterEventID == "" {
		recWall, ok := parseLocalWall(patch.RecurrenceID)
		if !ok {
			return nil, fmt.Errorf("%w: valid recurrence_id is required when scope=this_and_following", ErrInvalidInput)
		}
		return s.splitRecurringSeriesPG(ctx, cal, cur, recWall, patch)
	}

	updated, err := applyEventPatchFields(*cur, patch, cal)
	if err != nil {
		return nil, err
	}
	updated.Sequence = cur.Sequence + 1
	updated.ETag = computeEventETag(updated.ICalUID, updated.Sequence, updated.Title, updated.DTStartLocal, updated.DTEndLocal, updated.RRule)

	attJSON, _ := json.Marshal(updated.Attendees)
	exDatesSQL := pgTimestampStrings(updated.ExDates)
	rDatesSQL := pgTimestampStrings(updated.RDates)
	dateSpanSQL := pgDateSpanFor(updated)
	dtStartSQL := strings.Replace(updated.DTStartLocal, "T", " ", 1)
	dtEndSQL := strings.Replace(updated.DTEndLocal, "T", " ", 1)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const q = `
UPDATE app_workspace_calendar.calendar_events
SET title=$2, description=$3, location=$4, conference_url=$5,
    dtstart_local=$6::timestamp, dtend_local=$7::timestamp,
    start_tz=$8, end_tz=$9, is_floating=$10, is_all_day=$11, date_span=$12::daterange,
    start_utc=$13::timestamptz, end_utc=$14::timestamptz,
    rrule=$15, exdates=$16::timestamp[], rdates=$17::timestamp[],
    status=$18, transparency=$19, attendees=$20::jsonb, linked_uris=$21::text[],
    reminder_minutes=$22::int[], sequence=$23, etag=$24, updated_at=now()
WHERE id=$1::uuid AND deleted_at IS NULL
RETURNING updated_at`
	if err := tx.QueryRow(ctx, q,
		updated.ID, updated.Title, updated.Description, updated.Location, updated.ConferenceURL,
		dtStartSQL, dtEndSQL,
		updated.StartTZ, updated.EndTZ, updated.IsFloating, updated.IsAllDay, dateSpanSQL,
		updated.StartUTC, updated.EndUTC,
		updated.RRule, exDatesSQL, rDatesSQL,
		updated.Status, updated.Transparency, string(attJSON), updated.LinkedURIs,
		updated.ReminderMinutes, updated.Sequence, updated.ETag,
	).Scan(&updated.UpdatedAt); err != nil {
		return nil, err
	}

	masterID := updated.ID
	if updated.MasterEventID != "" {
		masterID = updated.MasterEventID
	}
	masterEv, err := s.getEventQuerier(ctx, tx, masterID)
	if err != nil {
		return nil, err
	}
	if err := s.rematerializeMasterTx(ctx, tx, *masterEv); err != nil {
		return nil, err
	}

	payload, _ := json.Marshal(map[string]any{"event_id": updated.ID, "title": updated.Title, "sequence": updated.Sequence})
	if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'upsert',$4::jsonb)`, updated.OrgID, updated.CalendarID, updated.ID, string(payload)); err != nil {
		return nil, fmt.Errorf("insert calendar_sync_outbox: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetEvent(ctx, updated.ID)
}

func (s *PGStore) upsertOccurrenceOverridePG(ctx context.Context, cal *Calendar, master *Event, recWall time.Time, patch EventUpdatePatch) (*Event, error) {
	recKey := recWall.Format(LocalTimeLayout)
	recSQL := recWall.Format("2006-01-02 15:04:05")

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existingID string
	qErr := tx.QueryRow(ctx, `
SELECT id::text FROM app_workspace_calendar.calendar_events
WHERE master_event_id = $1::uuid AND recurrence_id = $2::timestamp AND deleted_at IS NULL`,
		master.ID, recSQL,
	).Scan(&existingID)

	baseCopy := *master
	baseCopy.RRule = ""
	if qErr == nil && existingID != "" {
		if exEv, gErr := s.getEventQuerier(ctx, tx, existingID); gErr == nil {
			baseCopy = *exEv
		}
	} else {
		origStart, _ := parseLocalWall(master.DTStartLocal)
		origEnd, _ := parseLocalWall(master.DTEndLocal)
		dur := origEnd.Sub(origStart)
		if dur <= 0 {
			dur = time.Hour
		}
		baseCopy.DTStartLocal = recKey
		baseCopy.DTEndLocal = recWall.Add(dur).Format(LocalTimeLayout)
		baseCopy.StartUTC = time.Time{}
		baseCopy.EndUTC = time.Time{}
		if baseCopy.IsAllDay {
			days := int(origEnd.Truncate(24*time.Hour).Sub(origStart.Truncate(24*time.Hour)).Hours() / 24)
			if days <= 0 {
				days = 1
			}
			baseCopy.StartDate = recWall.Format(DateOnlyLayout)
			baseCopy.EndDate = recWall.AddDate(0, 0, days).Format(DateOnlyLayout)
		}
	}

	ov, err := applyEventPatchFields(baseCopy, patch, cal)
	if err != nil {
		return nil, err
	}
	ov.RRule = ""
	ov.MasterEventID = master.ID
	ov.RecurrenceID = recKey
	ov.ICalUID = master.ICalUID

	attJSON, _ := json.Marshal(ov.Attendees)
	extraJSON, _ := json.Marshal(ov.ICalExtra)
	dateSpanSQL := pgDateSpanFor(ov)
	dtStartSQL := strings.Replace(ov.DTStartLocal, "T", " ", 1)
	dtEndSQL := strings.Replace(ov.DTEndLocal, "T", " ", 1)

	var overrideID string
	if errors.Is(qErr, pgx.ErrNoRows) {
		overrideID = suitekit.NewUUID()
		etag := computeEventETag(master.ICalUID, master.Sequence+1, ov.Title, ov.DTStartLocal, ov.DTEndLocal, "")
		if s.eventsHasSpaceSlug {
			_, err = tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, space_slug, calendar_id, master_event_id, recurrence_id,
   title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_floating, is_all_day, date_span,
   start_utc, end_utc, rrule, ical_uid, sequence, etag, status, transparency,
   attendees, linked_uris, reminder_minutes, trust_level, ical_extra)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5::uuid,$6::uuid,$7::timestamp,
        $8,$9,$10,$11,
        $12::timestamp,$13::timestamp,$14,$15,$16,$17,$18::daterange,
        $19,$20,'',$21,$22,$23,$24,$25,
        $26::jsonb,$27::text[],$28::int[],$29,$30::jsonb)`,
				overrideID, cal.OrgID, cal.SpaceID, cal.SpaceSlug, cal.ID, master.ID, recSQL,
				ov.Title, ov.Description, ov.Location, ov.ConferenceURL,
				dtStartSQL, dtEndSQL, ov.StartTZ, ov.EndTZ, ov.IsFloating, ov.IsAllDay, dateSpanSQL,
				ov.StartUTC, ov.EndUTC, master.ICalUID, master.Sequence+1, etag, ov.Status, ov.Transparency,
				string(attJSON), ov.LinkedURIs, ov.ReminderMinutes, ov.TrustLevel, string(extraJSON),
			)
		} else {
			_, err = tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, calendar_id, master_event_id, recurrence_id,
   title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_floating, is_all_day, date_span,
   start_utc, end_utc, rrule, ical_uid, sequence, etag, status, transparency,
   attendees, linked_uris, reminder_minutes, trust_level, ical_extra)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::timestamp,
        $7,$8,$9,$10,
        $11::timestamp,$12::timestamp,$13,$14,$15,$16,$17::daterange,
        $18,$19,'',$20,$21,$22,$23,$24,
        $25::jsonb,$26::text[],$27::int[],$28,$29::jsonb)`,
				overrideID, cal.OrgID, cal.SpaceID, cal.ID, master.ID, recSQL,
				ov.Title, ov.Description, ov.Location, ov.ConferenceURL,
				dtStartSQL, dtEndSQL, ov.StartTZ, ov.EndTZ, ov.IsFloating, ov.IsAllDay, dateSpanSQL,
				ov.StartUTC, ov.EndUTC, master.ICalUID, master.Sequence+1, etag, ov.Status, ov.Transparency,
				string(attJSON), ov.LinkedURIs, ov.ReminderMinutes, ov.TrustLevel, string(extraJSON),
			)
		}
		if err != nil {
			return nil, err
		}
	} else if qErr == nil {
		overrideID = existingID
		etag := computeEventETag(master.ICalUID, ov.Sequence+1, ov.Title, ov.DTStartLocal, ov.DTEndLocal, "")
		_, err = tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET title=$2, description=$3, location=$4, conference_url=$5,
    dtstart_local=$6::timestamp, dtend_local=$7::timestamp,
    start_tz=$8, end_tz=$9, is_floating=$10, is_all_day=$11, date_span=$12::daterange,
    start_utc=$13, end_utc=$14, status=$15, transparency=$16,
    attendees=$17::jsonb, linked_uris=$18::text[], reminder_minutes=$19::int[],
    sequence=sequence+1, etag=$20, updated_at=now()
WHERE id=$1::uuid`,
			overrideID, ov.Title, ov.Description, ov.Location, ov.ConferenceURL,
			dtStartSQL, dtEndSQL, ov.StartTZ, ov.EndTZ, ov.IsFloating, ov.IsAllDay, dateSpanSQL,
			ov.StartUTC, ov.EndUTC, ov.Status, ov.Transparency,
			string(attJSON), ov.LinkedURIs, ov.ReminderMinutes, etag,
		)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, qErr
	}

	if err := s.rematerializeMasterTx(ctx, tx, *master); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"event_id": overrideID, "master_event_id": master.ID, "recurrence_id": recKey})
	if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'upsert',$4::jsonb)`, cal.OrgID, cal.ID, overrideID, string(payload)); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetEvent(ctx, overrideID)
}

func (s *PGStore) splitRecurringSeriesPG(ctx context.Context, cal *Calendar, master *Event, recWall time.Time, patch EventUpdatePatch) (*Event, error) {
	startLoc, _ := LoadLocationSafe(master.StartTZ)
	cutoffUTC := ResolveWallClockInLocation(recWall, startLoc).UTC().Add(-time.Second)
	truncatedRRule := AddUntilToRRule(master.RRule, cutoffUTC)

	baseNew := *master
	origStart, _ := parseLocalWall(master.DTStartLocal)
	origEnd, _ := parseLocalWall(master.DTEndLocal)
	dur := origEnd.Sub(origStart)
	if dur <= 0 {
		dur = time.Hour
	}
	baseNew.DTStartLocal = recWall.Format(LocalTimeLayout)
	baseNew.DTEndLocal = recWall.Add(dur).Format(LocalTimeLayout)
	baseNew.StartUTC = time.Time{}
	baseNew.EndUTC = time.Time{}
	if baseNew.IsAllDay {
		days := int(origEnd.Truncate(24*time.Hour).Sub(origStart.Truncate(24*time.Hour)).Hours() / 24)
		if days <= 0 {
			days = 1
		}
		baseNew.StartDate = recWall.Format(DateOnlyLayout)
		baseNew.EndDate = recWall.AddDate(0, 0, days).Format(DateOnlyLayout)
	}
	newEv, err := applyEventPatchFields(baseNew, patch, cal)
	if err != nil {
		return nil, err
	}
	newEv.ID = suitekit.NewUUID()
	newEv.MasterEventID = ""
	newEv.RecurrenceID = ""
	newEv.ICalUID = newEv.ID + "@workspace.fdbase.local"
	newEv.Sequence = 0
	newEv.ETag = computeEventETag(newEv.ICalUID, 0, newEv.Title, newEv.DTStartLocal, newEv.DTEndLocal, newEv.RRule)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events SET rrule=$2, sequence=sequence+1, updated_at=now()
WHERE id=$1::uuid`, master.ID, truncatedRRule); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events SET deleted_at=now(), updated_at=now()
WHERE master_event_id=$1::uuid AND recurrence_id >= $2::timestamp AND deleted_at IS NULL`,
		master.ID, recWall.Format("2006-01-02 15:04:05")); err != nil {
		return nil, err
	}
	oldMaster, err := s.getEventQuerier(ctx, tx, master.ID)
	if err != nil {
		return nil, err
	}
	if err := s.rematerializeMasterTx(ctx, tx, *oldMaster); err != nil {
		return nil, err
	}

	attJSON, _ := json.Marshal(newEv.Attendees)
	extraJSON, _ := json.Marshal(newEv.ICalExtra)
	exDatesSQL := pgTimestampStrings(newEv.ExDates)
	rDatesSQL := pgTimestampStrings(newEv.RDates)
	dateSpanSQL := pgDateSpanFor(newEv)
	dtStartSQL := strings.Replace(newEv.DTStartLocal, "T", " ", 1)
	dtEndSQL := strings.Replace(newEv.DTEndLocal, "T", " ", 1)

	if s.eventsHasSpaceSlug {
		_, err = tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, space_slug, calendar_id, title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_floating, is_all_day, date_span, start_utc, end_utc,
   rrule, exdates, rdates, ical_uid, sequence, etag, status, transparency,
   attendees, linked_uris, reminder_minutes, trust_level, ical_extra)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5::uuid,$6,$7,$8,$9,
        $10::timestamp,$11::timestamp,$12,$13,$14,$15,$16::daterange,$17,$18,
        $19,$20::timestamp[],$21::timestamp[],$22,0,$23,$24,$25,
        $26::jsonb,$27::text[],$28::int[],$29,$30::jsonb)`,
			newEv.ID, cal.OrgID, cal.SpaceID, cal.SpaceSlug, cal.ID,
			newEv.Title, newEv.Description, newEv.Location, newEv.ConferenceURL,
			dtStartSQL, dtEndSQL, newEv.StartTZ, newEv.EndTZ, newEv.IsFloating, newEv.IsAllDay, dateSpanSQL,
			newEv.StartUTC, newEv.EndUTC, newEv.RRule, exDatesSQL, rDatesSQL,
			newEv.ICalUID, newEv.ETag, newEv.Status, newEv.Transparency,
			string(attJSON), newEv.LinkedURIs, newEv.ReminderMinutes, newEv.TrustLevel, string(extraJSON),
		)
	} else {
		_, err = tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_events
  (id, org_id, space_id, calendar_id, title, description, location, conference_url,
   dtstart_local, dtend_local, start_tz, end_tz, is_floating, is_all_day, date_span, start_utc, end_utc,
   rrule, exdates, rdates, ical_uid, sequence, etag, status, transparency,
   attendees, linked_uris, reminder_minutes, trust_level, ical_extra)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7,$8,
        $9::timestamp,$10::timestamp,$11,$12,$13,$14,$15::daterange,$16,$17,
        $18,$19::timestamp[],$20::timestamp[],$21,0,$22,$23,$24,
        $25::jsonb,$26::text[],$27::int[],$28,$29::jsonb)`,
			newEv.ID, cal.OrgID, cal.SpaceID, cal.ID,
			newEv.Title, newEv.Description, newEv.Location, newEv.ConferenceURL,
			dtStartSQL, dtEndSQL, newEv.StartTZ, newEv.EndTZ, newEv.IsFloating, newEv.IsAllDay, dateSpanSQL,
			newEv.StartUTC, newEv.EndUTC, newEv.RRule, exDatesSQL, rDatesSQL,
			newEv.ICalUID, newEv.ETag, newEv.Status, newEv.Transparency,
			string(attJSON), newEv.LinkedURIs, newEv.ReminderMinutes, newEv.TrustLevel, string(extraJSON),
		)
	}
	if err != nil {
		return nil, err
	}

	newMaster, err := s.getEventQuerier(ctx, tx, newEv.ID)
	if err != nil {
		return nil, err
	}
	if err := s.rematerializeMasterTx(ctx, tx, *newMaster); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"event_id": newEv.ID, "split_from_id": master.ID})
	if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'upsert',$4::jsonb)`, cal.OrgID, cal.ID, newEv.ID, string(payload)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetEvent(ctx, newEv.ID)
}

func (s *PGStore) DeleteEvent(ctx context.Context, id, scope, recurrenceID string) error {
	cur, err := s.GetEvent(ctx, id)
	if err != nil {
		return err
	}
	cal, err := s.GetCalendar(ctx, cur.CalendarID)
	if err != nil {
		return err
	}
	if cal.IsReadOnly {
		return fmt.Errorf("%w: calendar %q is read-only", ErrReadOnly, cal.Name)
	}

	sc := strings.ToLower(strings.TrimSpace(scope))
	if sc == "" {
		if strings.TrimSpace(recurrenceID) != "" && cur.RRule != "" {
			sc = ScopeSingle
		} else {
			sc = ScopeSeries
		}
	}
	if cur.MasterEventID != "" && sc == ScopeSeries {
		masterEv, mErr := s.GetEvent(ctx, cur.MasterEventID)
		if mErr != nil {
			return mErr
		}
		cur = masterEv
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if sc == ScopeSingle && cur.RRule != "" && cur.MasterEventID == "" {
		recWall, ok := parseLocalWall(recurrenceID)
		if !ok {
			return fmt.Errorf("%w: valid recurrence_id is required to delete a single recurring occurrence", ErrInvalidInput)
		}
		recSQL := recWall.Format("2006-01-02 15:04:05")
		if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET exdates = array_append(exdates, $2::timestamp), sequence = sequence + 1, updated_at = now()
WHERE id = $1::uuid`, cur.ID, recSQL); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET is_cancelled = true, status = 'cancelled', deleted_at = now(), updated_at = now()
WHERE master_event_id = $1::uuid AND recurrence_id = $2::timestamp AND deleted_at IS NULL`, cur.ID, recSQL); err != nil {
			return err
		}
		updatedMaster, err := s.getEventQuerier(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		if err := s.rematerializeMasterTx(ctx, tx, *updatedMaster); err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"event_id": cur.ID, "excluded_recurrence_id": recWall.Format(LocalTimeLayout)})
		if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'upsert',$4::jsonb)`, cur.OrgID, cur.CalendarID, cur.ID, string(payload)); err != nil {
			return err
		}
	} else if cur.MasterEventID != "" {
		if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events SET is_cancelled = true, deleted_at = now(), updated_at = now()
WHERE id = $1::uuid`, cur.ID); err != nil {
			return err
		}
		if cur.RecurrenceID != "" {
			if recWall, ok := parseLocalWall(cur.RecurrenceID); ok {
				_, _ = tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET exdates = array_append(exdates, $2::timestamp), sequence = sequence + 1, updated_at = now()
WHERE id = $1::uuid`, cur.MasterEventID, recWall.Format("2006-01-02 15:04:05"))
			}
		}
		if master, mErr := s.getEventQuerier(ctx, tx, cur.MasterEventID); mErr == nil {
			if err := s.rematerializeMasterTx(ctx, tx, *master); err != nil {
				return err
			}
		}
		payload, _ := json.Marshal(map[string]any{"event_id": cur.ID})
		if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'delete',$4::jsonb)`, cur.OrgID, cur.CalendarID, cur.ID, string(payload)); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_calendar.event_occurrences WHERE master_event_id = $1::uuid`, cur.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events
SET deleted_at = now(), updated_at = now()
WHERE (id = $1::uuid OR master_event_id = $1::uuid) AND deleted_at IS NULL`, cur.ID); err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"event_id": cur.ID})
		if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_calendar.calendar_sync_outbox (org_id, calendar_id, event_id, operation, payload)
VALUES ($1::uuid,$2::uuid,$3::uuid,'delete',$4::jsonb)`, cur.OrgID, cur.CalendarID, cur.ID, string(payload)); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

func (s *PGStore) rematerializeMasterTx(ctx context.Context, tx pgx.Tx, master Event) error {
	// Load active overrides for this master inside the same transaction.
	ovSQL := fmt.Sprintf(`SELECT %s FROM app_workspace_calendar.calendar_events e WHERE e.master_event_id = $1::uuid AND e.deleted_at IS NULL`, s.eventSelectColumns("e"))
	rows, err := tx.Query(ctx, ovSQL, master.ID)
	if err != nil {
		return fmt.Errorf("load recurrence overrides: %w", err)
	}
	overrides := make(map[string]Event)
	for rows.Next() {
		ov, sErr := scanEventRow(rows)
		if sErr != nil {
			rows.Close()
			return sErr
		}
		if ov.RecurrenceID != "" {
			overrides[ov.RecurrenceID] = ov
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	winStart, winEnd := materializationWindowFor(master, time.Now().UTC())
	expanded, err := ExpandEventOccurrences(master, overrides, winStart, winEnd, MaxMaterializedOccurrences)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_calendar.event_occurrences WHERE master_event_id = $1::uuid`, master.ID); err != nil {
		return fmt.Errorf("clear event_occurrences: %w", err)
	}

	const insOcc = `
INSERT INTO app_workspace_calendar.event_occurrences
  (org_id, space_id, calendar_id, event_id, master_event_id, recurrence_id, start_utc, end_utc, is_all_day, date_span, status, transparency)
VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::timestamp,$7,$8,$9,$10::daterange,$11,$12)`
	for _, x := range expanded {
		var recPtr *string
		if x.RecurrenceID != nil {
			r := x.RecurrenceID.Format("2006-01-02 15:04:05")
			recPtr = &r
		}
		var dsPtr *string
		if x.IsAllDay && x.StartDate != "" && x.EndDate != "" {
			ds := fmt.Sprintf("[%s,%s)", x.StartDate, x.EndDate)
			dsPtr = &ds
		}
		if _, err := tx.Exec(ctx, insOcc,
			master.OrgID, master.SpaceID, master.CalendarID, x.EventID, master.ID,
			recPtr, x.StartUTC, x.EndUTC, x.IsAllDay, dsPtr, x.Status, x.Transparency,
		); err != nil {
			return fmt.Errorf("insert event_occurrences: %w", err)
		}
	}

	if master.RRule != "" {
		if _, err := tx.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_events SET recurrence_horizon_until = $2 WHERE id = $1::uuid`,
			master.ID, winEnd); err != nil {
			return err
		}
	}
	return nil
}

func (s *PGStore) ListEvents(ctx context.Context, filter EventFilter) ([]Event, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, filter.OrgID, "")
	if filter.FilterPrivate && strings.TrimSpace(filter.OrgID) == "" {
		return []Event{}, nil
	}
	if filter.OrgID != "" && !suitekit.IsUUID(filter.OrgID) {
		return []Event{}, nil
	}
	if filter.CalendarID != "" && !suitekit.IsUUID(filter.CalendarID) {
		return []Event{}, nil
	}
	if filter.SpaceID != "" && !suitekit.IsUUID(filter.SpaceID) {
		return []Event{}, nil
	}
	calUUIDs := filterUUIDs(filter.CalendarIDs)
	if len(filter.CalendarIDs) > 0 && len(calUUIDs) == 0 {
		return []Event{}, nil
	}
	spaceUUIDs := filterUUIDs(filter.SpaceIDs)
	spaceSlugs := filter.SpaceSlugs
	if spaceSlugs == nil {
		spaceSlugs = []string{}
	}
	viewerUUID := optionalUUID(filter.ViewerUserID)
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	qText := strings.TrimSpace(filter.Query)
	likePat := "%" + escapeLikePattern(qText) + "%"

	var (
		rows pgx.Rows
		err  error
	)
	if s.eventsHasSpaceSlug {
		q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_calendar.calendar_events e
JOIN app_workspace_calendar.calendars c ON c.id = e.calendar_id AND c.deleted_at IS NULL
WHERE e.deleted_at IS NULL
  AND ($1 = '' OR e.org_id = NULLIF($1, '')::uuid)
  AND ($2 = '' OR e.space_slug = $2)
  AND ($3 = '' OR e.space_id = NULLIF($3, '')::uuid)
  AND (
    (COALESCE(cardinality($4::text[]), 0) = 0 AND COALESCE(cardinality($5::uuid[]), 0) = 0)
    OR (COALESCE(cardinality($4::text[]), 0) > 0 AND e.space_slug = ANY($4::text[]))
    OR (COALESCE(cardinality($5::uuid[]), 0) > 0 AND e.space_id = ANY($5::uuid[]))
  )
  AND ($6 = '' OR e.calendar_id = NULLIF($6, '')::uuid)
  AND (COALESCE(cardinality($7::uuid[]), 0) = 0 OR e.calendar_id = ANY($7::uuid[]))
  AND ($8 = '' OR e.title ILIKE $9 ESCAPE '\' OR e.description ILIKE $9 ESCAPE '\' OR e.location ILIKE $9 ESCAPE '\')
  AND ($10::timestamptz IS NULL OR e.end_utc >= $10::timestamptz)
  AND ($11::timestamptz IS NULL OR e.start_utc <= $11::timestamptz)
  AND ($12::boolean OR (NOT e.is_cancelled AND e.status <> 'cancelled'))
  AND (NOT $13::boolean OR c.visibility <> 'private' OR $14::boolean OR ($15 <> '' AND c.owner_id = NULLIF($15, '')::uuid))
ORDER BY e.start_utc ASC
LIMIT $16`, s.eventSelectColumns("e"))
		rows, err = s.pool.Query(ctx, q,
			filter.OrgID, filter.SpaceSlug, filter.SpaceID,
			spaceSlugs, spaceUUIDs,
			filter.CalendarID, calUUIDs,
			qText, likePat, filter.FromUTC, filter.ToUTC,
			filter.IncludeCancelled, filter.FilterPrivate, filter.ViewerIsAdmin, viewerUUID, limit,
		)
	} else {
		q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_calendar.calendar_events e
JOIN app_workspace_calendar.calendars c ON c.id = e.calendar_id AND c.deleted_at IS NULL
WHERE e.deleted_at IS NULL
  AND ($1 = '' OR e.org_id = NULLIF($1, '')::uuid)
  AND ($2 = '' OR e.space_id = NULLIF($2, '')::uuid)
  AND (COALESCE(cardinality($3::uuid[]), 0) = 0 OR e.space_id = ANY($3::uuid[]))
  AND ($4 = '' OR e.calendar_id = NULLIF($4, '')::uuid)
  AND (COALESCE(cardinality($5::uuid[]), 0) = 0 OR e.calendar_id = ANY($5::uuid[]))
  AND ($6 = '' OR e.title ILIKE $7 ESCAPE '\' OR e.description ILIKE $7 ESCAPE '\' OR e.location ILIKE $7 ESCAPE '\')
  AND ($8::timestamptz IS NULL OR e.end_utc >= $8::timestamptz)
  AND ($9::timestamptz IS NULL OR e.start_utc <= $9::timestamptz)
  AND ($10::boolean OR (NOT e.is_cancelled AND e.status <> 'cancelled'))
  AND (NOT $11::boolean OR c.visibility <> 'private' OR $12::boolean OR ($13 <> '' AND c.owner_id = NULLIF($13, '')::uuid))
ORDER BY e.start_utc ASC
LIMIT $14`, s.eventSelectColumns("e"))
		rows, err = s.pool.Query(ctx, q,
			filter.OrgID, filter.SpaceID, spaceUUIDs,
			filter.CalendarID, calUUIDs,
			qText, likePat, filter.FromUTC, filter.ToUTC,
			filter.IncludeCancelled, filter.FilterPrivate, filter.ViewerIsAdmin, viewerUUID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Event, 0)
	for rows.Next() {
		ev, err := scanEventRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PGStore) ListOccurrences(ctx context.Context, filter EventFilter) ([]EventOccurrence, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, filter.OrgID, "")
	if filter.FromUTC == nil || filter.ToUTC == nil {
		return nil, fmt.Errorf("%w: from_utc and to_utc are required for occurrence expansion", ErrInvalidInput)
	}
	winStart := filter.FromUTC.UTC()
	winEnd := filter.ToUTC.UTC()
	if !winEnd.After(winStart) {
		return nil, fmt.Errorf("%w: end must be after start", ErrInvalidInput)
	}
	if winEnd.Sub(winStart) > MaxWindowDays*24*time.Hour {
		return nil, fmt.Errorf("%w: window exceeds %d days", ErrInvalidInput, MaxWindowDays)
	}

	cals, err := s.ListCalendars(ctx, CalendarFilter{
		OrgID:         filter.OrgID,
		SpaceSlug:     filter.SpaceSlug,
		SpaceID:       filter.SpaceID,
		SpaceSlugs:    filter.SpaceSlugs,
		SpaceIDs:      filter.SpaceIDs,
		FilterPrivate: filter.FilterPrivate,
		ViewerUserID:  filter.ViewerUserID,
		ViewerIsAdmin: filter.ViewerIsAdmin,
	})
	if err != nil {
		return nil, err
	}
	calSet := buildIDSet(filter.CalendarID, filter.CalendarIDs)
	calMap := make(map[string]Calendar, len(cals))
	calIDs := make([]string, 0, len(cals))
	for _, cal := range cals {
		if len(calSet) > 0 && !calSet[cal.ID] {
			continue
		}
		calMap[cal.ID] = cal
		calIDs = append(calIDs, cal.ID)
	}
	if len(calIDs) == 0 {
		return []EventOccurrence{}, nil
	}

	// Fetch candidate events (masters that overlap or carry RRULE/RDATE, plus their overrides).
	q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_calendar.calendar_events e
WHERE e.deleted_at IS NULL
  AND e.calendar_id = ANY($1::uuid[])
  AND (
    e.master_event_id IS NOT NULL
    OR e.rrule <> ''
    OR COALESCE(cardinality(e.rdates), 0) > 0
    OR (e.end_utc > $2::timestamptz AND e.start_utc < $3::timestamptz)
  )`, s.eventSelectColumns("e"))
	rows, err := s.pool.Query(ctx, q, calIDs, winStart, winEnd)
	if err != nil {
		return nil, err
	}
	var masters []Event
	overridesByMaster := make(map[string]map[string]Event)
	byID := make(map[string]Event)
	for rows.Next() {
		ev, sErr := scanEventRow(rows)
		if sErr != nil {
			rows.Close()
			return nil, sErr
		}
		byID[ev.ID] = ev
		if ev.MasterEventID != "" && ev.RecurrenceID != "" {
			if overridesByMaster[ev.MasterEventID] == nil {
				overridesByMaster[ev.MasterEventID] = make(map[string]Event)
			}
			overridesByMaster[ev.MasterEventID][ev.RecurrenceID] = ev
		} else if ev.MasterEventID == "" {
			masters = append(masters, ev)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	displayLoc, _ := LoadLocationSafe(filter.Timezone)
	lowerQ := strings.ToLower(strings.TrimSpace(filter.Query))
	var out []EventOccurrence
	for _, master := range masters {
		cal := calMap[master.CalendarID]
		expanded, err := ExpandEventOccurrences(master, overridesByMaster[master.ID], winStart, winEnd, MaxMaterializedOccurrences)
		if err != nil {
			return nil, err
		}
		for _, x := range expanded {
			src := master
			if ov, exists := byID[x.EventID]; exists {
				src = ov
			}
			if !filter.IncludeCancelled && (src.IsCancelled || x.Status == StatusCancelled) {
				continue
			}
			if lowerQ != "" && !matchesEventText(src, lowerQ) {
				continue
			}
			recStr := ""
			if x.RecurrenceID != nil {
				recStr = x.RecurrenceID.Format(LocalTimeLayout)
			}
			occID := fmt.Sprintf("%s:%s", src.ID, x.StartUTC.UTC().Format(time.RFC3339))
			out = append(out, EventOccurrence{
				ID:              occID,
				OccurrenceID:    occID,
				CalendarID:      cal.ID,
				CalendarName:    cal.Name,
				ColorToken:      cal.ColorToken,
				SpaceID:         cal.SpaceID,
				SpaceSlug:       cal.SpaceSlug,
				EventID:         src.ID,
				MasterEventID:   master.ID,
				RecurrenceID:    recStr,
				Title:           src.Title,
				Description:     src.Description,
				Location:        src.Location,
				ConferenceURL:   src.ConferenceURL,
				StartUTC:        x.StartUTC,
				EndUTC:          x.EndUTC,
				StartLocal:      x.StartUTC.In(displayLoc).Format(time.RFC3339),
				EndLocal:        x.EndUTC.In(displayLoc).Format(time.RFC3339),
				StartDate:       x.StartDate,
				EndDate:         x.EndDate,
				StartTZ:         src.StartTZ,
				EndTZ:           src.EndTZ,
				IsAllDay:        x.IsAllDay,
				IsRecurring:     master.RRule != "" || len(master.RDates) > 0,
				Status:          x.Status,
				Transparency:    x.Transparency,
				RRule:           master.RRule,
				Attendees:       src.Attendees,
				LinkedURIs:      src.LinkedURIs,
				ReminderMinutes: src.ReminderMinutes,
				TrustLevel:      src.TrustLevel,
				URI:             EventURI(cal.SpaceSlug, src.ID),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartUTC.Equal(out[j].StartUTC) {
			return out[i].StartUTC.Before(out[j].StartUTC)
		}
		return out[i].EventID < out[j].EventID
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (s *PGStore) SearchEvents(ctx context.Context, filter SearchFilter) ([]Event, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, filter.OrgID, "")
	if filter.FilterPrivate && strings.TrimSpace(filter.OrgID) == "" {
		return []Event{}, nil
	}
	if filter.OrgID != "" && !suitekit.IsUUID(filter.OrgID) {
		return []Event{}, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	spaceSlugs := filter.SpaceSlugs
	if spaceSlugs == nil {
		spaceSlugs = []string{}
	}
	spaceUUIDs := filterUUIDs(filter.SpaceIDs)
	viewerUUID := optionalUUID(filter.ViewerUserID)
	qText := strings.TrimSpace(filter.Query)
	likePat := "%" + escapeLikePattern(qText) + "%"

	var (
		rows pgx.Rows
		err  error
	)
	if s.eventsHasSpaceSlug {
		q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_calendar.calendar_events e
JOIN app_workspace_calendar.calendars c ON c.id = e.calendar_id AND c.deleted_at IS NULL
WHERE e.deleted_at IS NULL
  AND NOT e.is_cancelled
  AND e.status <> 'cancelled'
  AND ($1 = '' OR e.org_id = NULLIF($1, '')::uuid)
  AND (
    (COALESCE(cardinality($2::text[]), 0) = 0 AND COALESCE(cardinality($3::uuid[]), 0) = 0)
    OR (COALESCE(cardinality($2::text[]), 0) > 0 AND e.space_slug = ANY($2::text[]))
    OR (COALESCE(cardinality($3::uuid[]), 0) > 0 AND e.space_id = ANY($3::uuid[]))
  )
  AND (NOT $4::boolean OR c.visibility <> 'private' OR $5::boolean OR ($6 <> '' AND c.owner_id = NULLIF($6, '')::uuid))
  AND (
    $7 = ''
    OR to_tsvector('simple', coalesce(e.title,'') || ' ' || coalesce(e.description,'') || ' ' || coalesce(e.location,'')) @@ plainto_tsquery('simple', $7)
    OR e.title ILIKE $8 ESCAPE '\'
    OR e.description ILIKE $8 ESCAPE '\'
    OR e.location ILIKE $8 ESCAPE '\'
  )
ORDER BY e.updated_at DESC
LIMIT $9`, s.eventSelectColumns("e"))
		rows, err = s.pool.Query(ctx, q,
			filter.OrgID, spaceSlugs, spaceUUIDs,
			filter.FilterPrivate, filter.ViewerIsAdmin, viewerUUID,
			qText, likePat, limit,
		)
	} else {
		q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_calendar.calendar_events e
JOIN app_workspace_calendar.calendars c ON c.id = e.calendar_id AND c.deleted_at IS NULL
WHERE e.deleted_at IS NULL
  AND NOT e.is_cancelled
  AND e.status <> 'cancelled'
  AND ($1 = '' OR e.org_id = NULLIF($1, '')::uuid)
  AND (COALESCE(cardinality($2::uuid[]), 0) = 0 OR e.space_id = ANY($2::uuid[]))
  AND (NOT $3::boolean OR c.visibility <> 'private' OR $4::boolean OR ($5 <> '' AND c.owner_id = NULLIF($5, '')::uuid))
  AND (
    $6 = ''
    OR to_tsvector('simple', coalesce(e.title,'') || ' ' || coalesce(e.description,'') || ' ' || coalesce(e.location,'')) @@ plainto_tsquery('simple', $6)
    OR e.title ILIKE $7 ESCAPE '\'
    OR e.description ILIKE $7 ESCAPE '\'
    OR e.location ILIKE $7 ESCAPE '\'
  )
ORDER BY e.updated_at DESC
LIMIT $8`, s.eventSelectColumns("e"))
		rows, err = s.pool.Query(ctx, q,
			filter.OrgID, spaceUUIDs,
			filter.FilterPrivate, filter.ViewerIsAdmin, viewerUUID,
			qText, likePat, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Event, 0)
	for rows.Next() {
		ev, err := scanEventRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PGStore) FreeBusy(ctx context.Context, query FreeBusyQuery) (*FreeBusyResult, error) {
	if !query.End.After(query.Start) {
		return nil, fmt.Errorf("%w: end must be after start", ErrInvalidInput)
	}
	if query.End.Sub(query.Start) > MaxWindowDays*24*time.Hour {
		return nil, fmt.Errorf("%w: freebusy window exceeds %d days", ErrInvalidInput, MaxWindowDays)
	}
	_, resolvedTZ, err := ValidateTimezone(query.Timezone)
	if err != nil {
		return nil, err
	}
	start := query.Start.UTC()
	end := query.End.UTC()
	if len(query.CalendarIDs) == 0 {
		return &FreeBusyResult{
			Start:      start,
			End:        end,
			Timezone:   resolvedTZ,
			Calendars:  map[string][]BusyInterval{},
			MergedBusy: []BusyInterval{},
		}, nil
	}
	occs, err := s.ListOccurrences(ctx, EventFilter{
		OrgID:       query.OrgID,
		CalendarIDs: query.CalendarIDs,
		FromUTC:     &start,
		ToUTC:       &end,
		Timezone:    resolvedTZ,
	})
	if err != nil {
		return nil, err
	}
	return buildFreeBusyFromOccurrences(query.CalendarIDs, start, end, resolvedTZ, occs), nil
}

func (s *PGStore) ClaimDueReminders(ctx context.Context, now time.Time, limit int) ([]DueReminder, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	slugExpr := "''::text"
	if s.calendarsHasSpaceSlug {
		slugExpr = "c.space_slug"
	}
	q := fmt.Sprintf(`
SELECT
  o.org_id::text, o.space_id::text, %s,
  o.calendar_id::text, o.event_id::text,
  COALESCE(to_char(o.recurrence_id, 'YYYY-MM-DD"T"HH24:MI:SS'), ''),
  o.start_utc, o.end_utc,
  e.title, e.location, e.conference_url, e.start_tz, e.linked_uris, e.reminder_minutes, e.trust_level
FROM app_workspace_calendar.event_occurrences o
JOIN app_workspace_calendar.calendar_events e ON e.id = o.event_id AND e.deleted_at IS NULL
JOIN app_workspace_calendar.calendars c ON c.id = o.calendar_id AND c.deleted_at IS NULL
WHERE o.status <> 'cancelled'
  AND o.start_utc >= $1
  AND o.start_utc <= $2
  AND array_length(e.reminder_minutes, 1) > 0
ORDER BY o.start_utc ASC
LIMIT $3`, slugExpr)

	rows, err := s.pool.Query(ctx, q, now.Add(-time.Minute), now.Add(31*24*time.Hour), limit)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		rem   DueReminder
		leads []int
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(
			&c.rem.OrgID, &c.rem.SpaceID, &c.rem.SpaceSlug,
			&c.rem.CalendarID, &c.rem.EventID, &c.rem.RecurrenceID,
			&c.rem.OccurrenceStartUTC, &c.rem.OccurrenceEndUTC,
			&c.rem.Title, &c.rem.Location, &c.rem.ConferenceURL, &c.rem.StartTZ,
			&c.rem.LinkedURIs, &c.leads, &c.rem.TrustLevel,
		); err != nil {
			rows.Close()
			return nil, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	claimed := make([]DueReminder, 0)
	for _, c := range cands {
		for _, lead := range c.leads {
			triggerAt := c.rem.OccurrenceStartUTC.Add(-time.Duration(lead) * time.Minute)
			if now.Before(triggerAt) {
				continue
			}
			var recPtr *string
			if c.rem.RecurrenceID != "" {
				if t, ok := parseLocalWall(c.rem.RecurrenceID); ok {
					recSQL := t.Format("2006-01-02 15:04:05")
					recPtr = &recSQL
				}
			}
			var insertedID string
			err := s.pool.QueryRow(ctx, `
INSERT INTO app_workspace_calendar.calendar_reminder_dispatches
  (org_id, event_id, recurrence_id, lead_minutes, occurrence_start_utc)
VALUES ($1::uuid, $2::uuid, $3::timestamp, $4, $5)
ON CONFLICT (event_id, recurrence_id, lead_minutes) DO NOTHING
RETURNING id::text`,
				c.rem.OrgID, c.rem.EventID, recPtr, lead, c.rem.OccurrenceStartUTC,
			).Scan(&insertedID)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return claimed, err
			}
			rem := c.rem
			rem.LeadMinutes = lead
			claimed = append(claimed, rem)
		}
	}
	return claimed, nil
}

func (s *PGStore) ClaimSyncOutboxBatch(ctx context.Context, now time.Time, limit int) ([]SyncOutboxEntry, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const q = `
WITH due AS (
  SELECT id
  FROM app_workspace_calendar.calendar_sync_outbox
  WHERE status IN ('pending', 'failed')
    AND attempts < 10
    AND next_attempt_at <= $1
  ORDER BY next_attempt_at ASC, created_at ASC
  LIMIT $2
  FOR UPDATE SKIP LOCKED
)
UPDATE app_workspace_calendar.calendar_sync_outbox o
SET status = 'processing', updated_at = now()
FROM due
WHERE o.id = due.id
RETURNING o.id::text, o.org_id::text, o.calendar_id::text, COALESCE(o.event_id::text, ''),
          o.operation, o.payload::text, o.attempts, o.next_attempt_at, o.last_error, o.status, o.created_at, o.updated_at`
	rows, err := tx.Query(ctx, q, now, limit)
	if err != nil {
		return nil, err
	}
	var batch []SyncOutboxEntry
	for rows.Next() {
		var e SyncOutboxEntry
		var payloadStr string
		if err := rows.Scan(
			&e.ID, &e.OrgID, &e.CalendarID, &e.EventID,
			&e.Operation, &payloadStr, &e.Attempts, &e.NextAttemptAt, &e.LastError, &e.Status, &e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			rows.Close()
			return nil, err
		}
		if strings.TrimSpace(payloadStr) != "" {
			e.Payload = json.RawMessage(payloadStr)
		}
		batch = append(batch, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return batch, nil
}

func (s *PGStore) CompleteSyncOutbox(ctx context.Context, id string, syncErr error) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	if syncErr == nil {
		ct, err := s.pool.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_sync_outbox
SET status = 'done', last_error = '', updated_at = now()
WHERE id = $1::uuid`, id)
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	}
	ct, err := s.pool.Exec(ctx, `
UPDATE app_workspace_calendar.calendar_sync_outbox
SET attempts = attempts + 1,
    status = 'failed',
    last_error = $2,
    next_attempt_at = now() + (LEAST(power(2, attempts + 1)::int, 256) * interval '5 seconds'),
    updated_at = now()
WHERE id = $1::uuid`, id, syncErr.Error())
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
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
