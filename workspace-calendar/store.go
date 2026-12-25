package calendar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

// Store defines the persistence contract for workspace-calendar.
type Store interface {
	CreateCalendar(ctx context.Context, cal Calendar) (*Calendar, error)
	GetCalendar(ctx context.Context, id string) (*Calendar, error)
	UpdateCalendar(ctx context.Context, id string, patch CalendarPatch) (*Calendar, error)
	DeleteCalendar(ctx context.Context, id string) error
	ListCalendars(ctx context.Context, filter CalendarFilter) ([]Calendar, error)

	CreateEvent(ctx context.Context, ev Event) (*Event, error)
	GetEvent(ctx context.Context, id string) (*Event, error)
	FindEventByICalUID(ctx context.Context, calendarID, icalUID string) (*Event, error)
	UpdateEvent(ctx context.Context, id string, patch EventUpdatePatch) (*Event, error)
	DeleteEvent(ctx context.Context, id, scope, recurrenceID string) error
	ListEvents(ctx context.Context, filter EventFilter) ([]Event, error)
	ListOccurrences(ctx context.Context, filter EventFilter) ([]EventOccurrence, error)
	SearchEvents(ctx context.Context, filter SearchFilter) ([]Event, error)
	FreeBusy(ctx context.Context, query FreeBusyQuery) (*FreeBusyResult, error)

	ClaimDueReminders(ctx context.Context, now time.Time, limit int) ([]DueReminder, error)
	ClaimSyncOutboxBatch(ctx context.Context, now time.Time, limit int) ([]SyncOutboxEntry, error)
	CompleteSyncOutbox(ctx context.Context, id string, syncErr error) error

	DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error)
	Ping(ctx context.Context) error
	Close()
}

func validateCalendarCreate(cal *Calendar) error {
	cal.Name = strings.TrimSpace(cal.Name)
	if cal.Name == "" || len([]rune(cal.Name)) > 200 {
		return fmt.Errorf("%w: calendar name must be 1..200 characters", ErrInvalidInput)
	}
	cal.Description = strings.TrimSpace(cal.Description)
	ct, err := ValidateColorToken(cal.ColorToken)
	if err != nil {
		return err
	}
	cal.ColorToken = ct

	_, resolvedTZ, err := ValidateTimezone(cal.Timezone)
	if err != nil {
		return err
	}
	cal.Timezone = resolvedTZ

	vis := strings.ToLower(strings.TrimSpace(cal.Visibility))
	if vis == "" {
		vis = VisibilityShared
	}
	switch vis {
	case VisibilityPrivate, VisibilityShared, VisibilityPublic:
		cal.Visibility = vis
	default:
		return fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, cal.Visibility)
	}

	prov := strings.ToLower(strings.TrimSpace(cal.Provider))
	if prov == "" {
		prov = ProviderLocal
	}
	switch prov {
	case ProviderLocal, ProviderICS, ProviderCalDAV, ProviderGoogle, ProviderMicrosoft, ProviderFeishu:
		cal.Provider = prov
	default:
		return fmt.Errorf("%w: invalid provider %q", ErrInvalidInput, cal.Provider)
	}
	if strings.TrimSpace(cal.FeedURL) != "" {
		if _, err := suitekit.ValidateHTTPServiceURL(cal.FeedURL, "feed_url"); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
	}
	return nil
}

func applyCalendarPatch(cur *Calendar, patch CalendarPatch) error {
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" || len([]rune(name)) > 200 {
			return fmt.Errorf("%w: calendar name must be 1..200 characters", ErrInvalidInput)
		}
		cur.Name = name
	}
	if patch.Description != nil {
		cur.Description = strings.TrimSpace(*patch.Description)
	}
	if patch.ColorToken != nil {
		ct, err := ValidateColorToken(*patch.ColorToken)
		if err != nil {
			return err
		}
		cur.ColorToken = ct
	}
	if patch.Timezone != nil {
		_, tz, err := ValidateTimezone(*patch.Timezone)
		if err != nil {
			return err
		}
		cur.Timezone = tz
	}
	if patch.Visibility != nil {
		vis := strings.ToLower(strings.TrimSpace(*patch.Visibility))
		switch vis {
		case VisibilityPrivate, VisibilityShared, VisibilityPublic:
			cur.Visibility = vis
		default:
			return fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, *patch.Visibility)
		}
	}
	if patch.IsReadOnly != nil {
		cur.IsReadOnly = *patch.IsReadOnly
	}
	return nil
}

func prepareEventForStorage(ev *Event, cal *Calendar) error {
	trust := strings.ToLower(strings.TrimSpace(ev.TrustLevel))
	if trust == "" {
		trust = TrustInternal
	}
	if trust != TrustInternal && trust != TrustUntrustedExternal {
		return fmt.Errorf("%w: invalid trust_level %q", ErrInvalidInput, ev.TrustLevel)
	}
	ev.TrustLevel = trust

	ev.Title = strings.TrimSpace(ev.Title)
	ev.Description = strings.TrimSpace(ev.Description)
	ev.Location = strings.TrimSpace(ev.Location)
	if trust == TrustUntrustedExternal {
		ev.Title = SanitizeUntrustedText(ev.Title)
		ev.Description = SanitizeUntrustedText(ev.Description)
		ev.Location = SanitizeUntrustedText(ev.Location)
	}
	if ev.Title == "" || len([]rune(ev.Title)) > MaxTitleLength {
		return fmt.Errorf("%w: event title must be 1..%d characters", ErrInvalidInput, MaxTitleLength)
	}
	if len(ev.Description) > MaxDescriptionLength {
		return fmt.Errorf("%w: description exceeds %d bytes", ErrInvalidInput, MaxDescriptionLength)
	}
	if len(ev.Location) > MaxLocationLength {
		return fmt.Errorf("%w: location exceeds %d bytes", ErrInvalidInput, MaxLocationLength)
	}
	if strings.TrimSpace(ev.CalendarID) == "" {
		return fmt.Errorf("%w: calendar_id is required", ErrInvalidInput)
	}

	startTZ := strings.TrimSpace(ev.StartTZ)
	if startTZ == "" && cal != nil {
		startTZ = cal.Timezone
	}
	startLoc, resolvedStartTZ, err := ValidateTimezone(startTZ)
	if err != nil {
		return err
	}
	ev.StartTZ = resolvedStartTZ

	endTZ := strings.TrimSpace(ev.EndTZ)
	if endTZ == "" {
		endTZ = resolvedStartTZ
	}
	endLoc, resolvedEndTZ, err := ValidateTimezone(endTZ)
	if err != nil {
		return err
	}
	ev.EndTZ = resolvedEndTZ

	if ev.IsAllDay {
		var sd, ed time.Time
		if strings.TrimSpace(ev.StartDate) != "" {
			sd, err = parseDateOnly(ev.StartDate)
			if err != nil {
				return fmt.Errorf("%w: all-day start_date: %v", ErrInvalidInput, err)
			}
		} else if t, ok := parseLocalWall(ev.DTStartLocal); ok {
			sd = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		} else if !ev.StartUTC.IsZero() {
			inLoc := ev.StartUTC.In(startLoc)
			sd = time.Date(inLoc.Year(), inLoc.Month(), inLoc.Day(), 0, 0, 0, 0, time.UTC)
		} else {
			return fmt.Errorf("%w: start time is required for all-day event", ErrInvalidInput)
		}

		if strings.TrimSpace(ev.EndDate) != "" {
			ed, err = parseDateOnly(ev.EndDate)
			if err != nil {
				return fmt.Errorf("%w: all-day end_date: %v", ErrInvalidInput, err)
			}
		} else if t, ok := parseLocalWall(ev.DTEndLocal); ok {
			ed = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		} else if !ev.EndUTC.IsZero() {
			inLoc := ev.EndUTC.In(startLoc)
			ed = time.Date(inLoc.Year(), inLoc.Month(), inLoc.Day(), 0, 0, 0, 0, time.UTC)
		} else {
			ed = sd.AddDate(0, 0, 1)
		}
		if ed.Equal(sd) {
			ed = sd.AddDate(0, 0, 1)
		} else if ed.Before(sd) {
			return fmt.Errorf("%w: end date must not be before start date", ErrInvalidInput)
		}
		ev.StartDate = sd.Format(DateOnlyLayout)
		ev.EndDate = ed.Format(DateOnlyLayout)
		ev.DTStartLocal = sd.Format(LocalTimeLayout)
		ev.DTEndLocal = ed.Format(LocalTimeLayout)
		ev.StartUTC = time.Date(sd.Year(), sd.Month(), sd.Day(), 0, 0, 0, 0, startLoc).UTC()
		ev.EndUTC = time.Date(ed.Year(), ed.Month(), ed.Day(), 0, 0, 0, 0, startLoc).UTC()
	} else {
		var stWall, etWall time.Time
		if !ev.StartUTC.IsZero() && strings.TrimSpace(ev.DTStartLocal) == "" {
			ev.StartUTC = ev.StartUTC.UTC()
			stWall = LocalWallFromUTC(ev.StartUTC, startLoc)
		} else if strings.TrimSpace(ev.DTStartLocal) != "" {
			w, u, err := ParseWallOrRFC3339(ev.DTStartLocal, startLoc)
			if err != nil {
				return fmt.Errorf("%w: start: %v", ErrInvalidInput, err)
			}
			stWall = w
			ev.StartUTC = u
		} else {
			return fmt.Errorf("%w: start_utc is required", ErrInvalidInput)
		}

		if !ev.EndUTC.IsZero() && strings.TrimSpace(ev.DTEndLocal) == "" {
			ev.EndUTC = ev.EndUTC.UTC()
			etWall = LocalWallFromUTC(ev.EndUTC, endLoc)
		} else if strings.TrimSpace(ev.DTEndLocal) != "" {
			w, u, err := ParseWallOrRFC3339(ev.DTEndLocal, endLoc)
			if err != nil {
				return fmt.Errorf("%w: end: %v", ErrInvalidInput, err)
			}
			etWall = w
			ev.EndUTC = u
		} else {
			return fmt.Errorf("%w: end_utc is required", ErrInvalidInput)
		}

		if !ev.EndUTC.After(ev.StartUTC) {
			return fmt.Errorf("%w: end_utc must be after start_utc", ErrInvalidInput)
		}
		ev.DTStartLocal = stWall.Format(LocalTimeLayout)
		ev.DTEndLocal = etWall.Format(LocalTimeLayout)
		ev.StartDate = ""
		ev.EndDate = ""
	}

	rr := strings.TrimSpace(ev.RRule)
	if rr != "" {
		if strings.HasPrefix(strings.ToUpper(rr), "RRULE:") {
			rr = strings.TrimSpace(rr[len("RRULE:"):])
		}
		if _, err := ParseRRule(rr); err != nil {
			return err
		}
	}
	ev.RRule = rr

	normEx := make([]string, 0, len(ev.ExDates))
	for _, ex := range ev.ExDates {
		t, ok := parseLocalWall(ex)
		if !ok {
			return fmt.Errorf("%w: invalid exdate %q", ErrInvalidInput, ex)
		}
		normEx = append(normEx, t.Format(LocalTimeLayout))
	}
	ev.ExDates = normEx

	normRD := make([]string, 0, len(ev.RDates))
	for _, rd := range ev.RDates {
		t, ok := parseLocalWall(rd)
		if !ok {
			return fmt.Errorf("%w: invalid rdate %q", ErrInvalidInput, rd)
		}
		normRD = append(normRD, t.Format(LocalTimeLayout))
	}
	ev.RDates = normRD

	status := strings.ToLower(strings.TrimSpace(ev.Status))
	if status == "" {
		status = StatusConfirmed
	}
	switch status {
	case StatusConfirmed, StatusTentative, StatusCancelled:
		ev.Status = status
	default:
		return fmt.Errorf("%w: invalid status %q", ErrInvalidInput, ev.Status)
	}

	transp := strings.ToLower(strings.TrimSpace(ev.Transparency))
	if transp == "" {
		transp = TransparencyOpaque
	}
	switch transp {
	case TransparencyOpaque, TransparencyTransparent:
		ev.Transparency = transp
	default:
		return fmt.Errorf("%w: invalid transparency %q", ErrInvalidInput, ev.Transparency)
	}

	confURL, err := ValidateConferenceURL(ev.ConferenceURL)
	if err != nil {
		return err
	}
	ev.ConferenceURL = confURL

	ev.Attendees = normalizeAttendees(ev.Attendees)
	ev.LinkedURIs = normalizeLinkedURIs(ev.LinkedURIs)
	ev.ReminderMinutes = normalizeReminders(ev.ReminderMinutes)
	if ev.ICalExtra == nil {
		ev.ICalExtra = map[string]any{}
	}
	return nil
}

func computeEventETag(uid string, seq int, title, dtStart, dtEnd, rrule string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s|%s|%s|%s", uid, seq, title, dtStart, dtEnd, rrule)))
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func materializationWindowFor(master Event, now time.Time) (time.Time, time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	winStart := now.Add(-MaterializePastWindow)
	if !master.StartUTC.IsZero() && master.StartUTC.Before(winStart) {
		winStart = master.StartUTC.Add(-24 * time.Hour)
	}
	anchor := now
	if !master.StartUTC.IsZero() && master.StartUTC.After(anchor) {
		anchor = master.StartUTC
	}
	winEnd := anchor.Add(MaterializeFutureWindow)
	if !master.EndUTC.IsZero() && master.EndUTC.After(winEnd) {
		winEnd = master.EndUTC.Add(24 * time.Hour)
	}
	return winStart, winEnd
}

func applyEventPatchFields(base Event, patch EventUpdatePatch, cal *Calendar) (Event, error) {
	out := base
	if patch.Title != nil {
		out.Title = *patch.Title
	}
	if patch.Description != nil {
		out.Description = *patch.Description
	}
	if patch.Location != nil {
		out.Location = *patch.Location
	}
	if patch.ConferenceURL != nil {
		out.ConferenceURL = *patch.ConferenceURL
	}
	if patch.IsFloating != nil {
		out.IsFloating = *patch.IsFloating
	}
	if patch.IsAllDay != nil {
		out.IsAllDay = *patch.IsAllDay
	}
	if patch.StartTZ != nil {
		out.StartTZ = *patch.StartTZ
	}
	if patch.EndTZ != nil {
		out.EndTZ = *patch.EndTZ
	}
	if patch.Start != nil && strings.TrimSpace(*patch.Start) != "" {
		if out.IsAllDay {
			out.StartDate = strings.TrimSpace(*patch.Start)
			out.DTStartLocal = ""
			out.StartUTC = time.Time{}
		} else {
			out.DTStartLocal = strings.TrimSpace(*patch.Start)
			out.StartUTC = time.Time{}
		}
	} else if patch.StartUTC != nil && !patch.StartUTC.IsZero() {
		out.StartUTC = patch.StartUTC.UTC()
		out.DTStartLocal = ""
		out.StartDate = ""
	}
	if patch.End != nil && strings.TrimSpace(*patch.End) != "" {
		if out.IsAllDay {
			out.EndDate = strings.TrimSpace(*patch.End)
			out.DTEndLocal = ""
			out.EndUTC = time.Time{}
		} else {
			out.DTEndLocal = strings.TrimSpace(*patch.End)
			out.EndUTC = time.Time{}
		}
	} else if patch.EndUTC != nil && !patch.EndUTC.IsZero() {
		out.EndUTC = patch.EndUTC.UTC()
		out.DTEndLocal = ""
		out.EndDate = ""
	}
	if patch.RRule != nil {
		out.RRule = *patch.RRule
	}
	if patch.ExDates != nil {
		out.ExDates = append([]string(nil), (*patch.ExDates)...)
	}
	if patch.RDates != nil {
		out.RDates = append([]string(nil), (*patch.RDates)...)
	}
	if patch.Status != nil {
		out.Status = *patch.Status
	}
	if patch.Transparency != nil {
		out.Transparency = *patch.Transparency
	}
	if patch.Attendees != nil {
		out.Attendees = append([]Attendee(nil), (*patch.Attendees)...)
	}
	if patch.LinkedURIs != nil {
		out.LinkedURIs = append([]string(nil), (*patch.LinkedURIs)...)
	}
	if patch.ReminderMinutes != nil {
		out.ReminderMinutes = append([]int(nil), (*patch.ReminderMinutes)...)
	}
	if err := prepareEventForStorage(&out, cal); err != nil {
		return Event{}, err
	}
	return out, nil
}

// MemoryStore is a concurrency-safe in-memory Store used for unit tests and local dry runs.
type MemoryStore struct {
	mu          sync.RWMutex
	calendars   map[string]Calendar
	events      map[string]Event
	occurrences map[string][]EventOccurrence // keyed by master_event_id
	outbox      []SyncOutboxEntry
	dispatches  map[string]time.Time // keyed by eventID|recID|leadMinutes
}

// NewMemoryStore creates an initialized MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		calendars:   make(map[string]Calendar),
		events:      make(map[string]Event),
		occurrences: make(map[string][]EventOccurrence),
		dispatches:  make(map[string]time.Time),
	}
}

func (m *MemoryStore) CreateCalendar(_ context.Context, cal Calendar) (*Calendar, error) {
	if err := validateCalendarCreate(&cal); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if cal.ID == "" {
		cal.ID = suitekit.NewUUID()
	}
	cal.URI = CalendarURI(cal.SpaceSlug, cal.ID)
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

func (m *MemoryStore) UpdateCalendar(_ context.Context, id string, patch CalendarPatch) (*Calendar, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.calendars[id]
	if !ok {
		return nil, ErrNotFound
	}
	if err := applyCalendarPatch(&cur, patch); err != nil {
		return nil, err
	}
	cur.UpdatedAt = time.Now().UTC()
	m.calendars[id] = cur
	cp := cur
	return &cp, nil
}

func (m *MemoryStore) DeleteCalendar(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.calendars[id]; !ok {
		return ErrNotFound
	}
	delete(m.calendars, id)
	for eid, ev := range m.events {
		if ev.CalendarID == id {
			delete(m.events, eid)
			delete(m.occurrences, eid)
		}
	}
	return nil
}

func (m *MemoryStore) ListCalendars(_ context.Context, filter CalendarFilter) ([]Calendar, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Calendar, 0, len(m.calendars))
	for _, cal := range m.calendars {
		if !calendarMatchesFilter(cal, filter) {
			continue
		}
		out = append(out, cal)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func calendarMatchesFilter(cal Calendar, filter CalendarFilter) bool {
	if filter.FilterPrivate && strings.TrimSpace(filter.OrgID) == "" && cal.OrgID != "" {
		return false
	}
	if filter.OrgID != "" && cal.OrgID != "" && !strings.EqualFold(cal.OrgID, filter.OrgID) {
		return false
	}
	if filter.OrgID != "" && cal.OrgID == "" {
		return false
	}
	if filter.SpaceSlug != "" && !strings.EqualFold(cal.SpaceSlug, filter.SpaceSlug) {
		return false
	}
	if filter.SpaceID != "" && !strings.EqualFold(cal.SpaceID, filter.SpaceID) {
		return false
	}
	if len(filter.SpaceSlugs) > 0 || len(filter.SpaceIDs) > 0 {
		matched := false
		for _, s := range filter.SpaceSlugs {
			if strings.EqualFold(cal.SpaceSlug, s) {
				matched = true
				break
			}
		}
		if !matched {
			for _, sid := range filter.SpaceIDs {
				if strings.EqualFold(cal.SpaceID, sid) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	if filter.FilterPrivate && cal.Visibility == VisibilityPrivate && !filter.ViewerIsAdmin {
		if strings.TrimSpace(cal.OwnerID) == "" || !strings.EqualFold(cal.OwnerID, filter.ViewerUserID) {
			return false
		}
	}
	return true
}

func (m *MemoryStore) CreateEvent(_ context.Context, ev Event) (*Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cal, ok := m.calendars[ev.CalendarID]
	if !ok {
		return nil, fmt.Errorf("%w: calendar %q not found", ErrNotFound, ev.CalendarID)
	}
	if cal.IsReadOnly {
		return nil, fmt.Errorf("%w: calendar %q is read-only", ErrReadOnly, cal.Name)
	}

	// Idempotency deduplication.
	if idem := strings.TrimSpace(ev.IdempotencyKey); idem != "" {
		for _, existing := range m.events {
			if existing.CalendarID == cal.ID && existing.IdempotencyKey == idem {
				cp := existing
				return &cp, nil
			}
		}
	}

	if err := prepareEventForStorage(&ev, &cal); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if ev.ID == "" {
		ev.ID = suitekit.NewUUID()
	}
	if ev.ICalUID == "" {
		ev.ICalUID = ev.ID + "@workspace.fdbase.local"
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
	ev.ETag = computeEventETag(ev.ICalUID, ev.Sequence, ev.Title, ev.DTStartLocal, ev.DTEndLocal, ev.RRule)
	ev.URI = EventURI(ev.SpaceSlug, ev.ID)
	ev.CreatedAt = now
	ev.UpdatedAt = now

	m.events[ev.ID] = ev
	if err := m.rematerializeMasterLocked(ev, cal, now); err != nil {
		delete(m.events, ev.ID)
		return nil, err
	}
	m.enqueueOutboxLocked(ev.OrgID, ev.CalendarID, ev.ID, "upsert", map[string]any{"event_id": ev.ID, "title": ev.Title}, now)
	cp := m.events[ev.ID]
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

func (m *MemoryStore) FindEventByICalUID(_ context.Context, calendarID, icalUID string) (*Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ev := range m.events {
		if ev.CalendarID == calendarID && ev.ICalUID == icalUID && ev.MasterEventID == "" && ev.RecurrenceID == "" {
			cp := ev
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpdateEvent(_ context.Context, id string, patch EventUpdatePatch) (*Event, error) {
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%w: event id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, ok := m.events[id]
	if !ok {
		return nil, ErrNotFound
	}
	cal, ok := m.calendars[cur.CalendarID]
	if !ok {
		return nil, ErrNotFound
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

	// Redirect override row to master when editing series or this_and_following.
	if cur.MasterEventID != "" && (scope == ScopeSeries || scope == ScopeThisAndFollowing) {
		if scope == ScopeThisAndFollowing && strings.TrimSpace(patch.RecurrenceID) == "" {
			patch.RecurrenceID = cur.RecurrenceID
		}
		master, ok := m.events[cur.MasterEventID]
		if !ok {
			return nil, ErrNotFound
		}
		cur = master
	}

	now := time.Now().UTC()

	// Single occurrence override on a recurring master.
	if scope == ScopeSingle && cur.RRule != "" && cur.MasterEventID == "" {
		recWall, ok := parseLocalWall(patch.RecurrenceID)
		if !ok {
			return nil, fmt.Errorf("%w: valid recurrence_id is required when scope=single on a recurring event", ErrInvalidInput)
		}
		return m.upsertOccurrenceOverrideLocked(cal, cur, recWall, patch, now)
	}

	// Split recurring series from recurrence_id onward.
	if scope == ScopeThisAndFollowing && cur.RRule != "" && cur.MasterEventID == "" {
		recWall, ok := parseLocalWall(patch.RecurrenceID)
		if !ok {
			return nil, fmt.Errorf("%w: valid recurrence_id is required when scope=this_and_following", ErrInvalidInput)
		}
		return m.splitRecurringSeriesLocked(cal, cur, recWall, patch, now)
	}

	// Standard full-event or series-master update.
	updated, err := applyEventPatchFields(cur, patch, &cal)
	if err != nil {
		return nil, err
	}
	updated.Sequence = cur.Sequence + 1
	updated.UpdatedAt = now
	updated.ETag = computeEventETag(updated.ICalUID, updated.Sequence, updated.Title, updated.DTStartLocal, updated.DTEndLocal, updated.RRule)
	updated.URI = EventURI(updated.SpaceSlug, updated.ID)
	m.events[updated.ID] = updated

	master := updated
	if updated.MasterEventID != "" {
		if mv, exists := m.events[updated.MasterEventID]; exists {
			master = mv
		}
	}
	if err := m.rematerializeMasterLocked(master, cal, now); err != nil {
		return nil, err
	}
	m.enqueueOutboxLocked(updated.OrgID, updated.CalendarID, updated.ID, "upsert", map[string]any{"event_id": updated.ID, "title": updated.Title, "sequence": updated.Sequence}, now)
	cp := m.events[updated.ID]
	return &cp, nil
}

func (m *MemoryStore) upsertOccurrenceOverrideLocked(cal Calendar, master Event, recWall time.Time, patch EventUpdatePatch, now time.Time) (*Event, error) {
	recKey := recWall.Format(LocalTimeLayout)
	baseCopy := master
	baseCopy.RRule = ""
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

	// Check if an override already exists for this slot.
	var existing *Event
	for _, ev := range m.events {
		if ev.MasterEventID == master.ID && ev.RecurrenceID == recKey {
			cp := ev
			existing = &cp
			break
		}
	}
	if existing != nil {
		baseCopy = *existing
	}

	ov, err := applyEventPatchFields(baseCopy, patch, &cal)
	if err != nil {
		return nil, err
	}
	ov.RRule = ""
	ov.MasterEventID = master.ID
	ov.RecurrenceID = recKey
	ov.ICalUID = master.ICalUID
	if existing != nil {
		ov.ID = existing.ID
		ov.Sequence = existing.Sequence + 1
		ov.CreatedAt = existing.CreatedAt
	} else {
		ov.ID = suitekit.NewUUID()
		ov.Sequence = master.Sequence + 1
		ov.CreatedAt = now
	}
	ov.UpdatedAt = now
	ov.ETag = computeEventETag(ov.ICalUID, ov.Sequence, ov.Title, ov.DTStartLocal, ov.DTEndLocal, "")
	ov.URI = EventURI(ov.SpaceSlug, ov.ID)

	m.events[ov.ID] = ov
	if err := m.rematerializeMasterLocked(master, cal, now); err != nil {
		return nil, err
	}
	m.enqueueOutboxLocked(ov.OrgID, ov.CalendarID, ov.ID, "upsert", map[string]any{"event_id": ov.ID, "master_event_id": master.ID, "recurrence_id": recKey}, now)
	cp := ov
	return &cp, nil
}

func (m *MemoryStore) splitRecurringSeriesLocked(cal Calendar, master Event, recWall time.Time, patch EventUpdatePatch, now time.Time) (*Event, error) {
	startLoc, _ := LoadLocationSafe(master.StartTZ)
	cutoffUTC := ResolveWallClockInLocation(recWall, startLoc).UTC().Add(-time.Second)
	truncatedRRule := AddUntilToRRule(master.RRule, cutoffUTC)

	baseNew := master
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
	newEv, err := applyEventPatchFields(baseNew, patch, &cal)
	if err != nil {
		return nil, err
	}
	newEv.ID = suitekit.NewUUID()
	newEv.MasterEventID = ""
	newEv.RecurrenceID = ""
	newEv.ICalUID = newEv.ID + "@workspace.fdbase.local"
	newEv.Sequence = 0
	newEv.CreatedAt = now
	newEv.UpdatedAt = now
	newEv.ETag = computeEventETag(newEv.ICalUID, 0, newEv.Title, newEv.DTStartLocal, newEv.DTEndLocal, newEv.RRule)
	newEv.URI = EventURI(newEv.SpaceSlug, newEv.ID)

	// Truncate old master and remove future overrides from it.
	master.RRule = truncatedRRule
	master.Sequence++
	master.UpdatedAt = now
	m.events[master.ID] = master
	for oid, ov := range m.events {
		if ov.MasterEventID == master.ID {
			if ovRec, ok := parseLocalWall(ov.RecurrenceID); ok && !ovRec.Before(recWall) {
				delete(m.events, oid)
			}
		}
	}
	if err := m.rematerializeMasterLocked(master, cal, now); err != nil {
		return nil, err
	}

	m.events[newEv.ID] = newEv
	if err := m.rematerializeMasterLocked(newEv, cal, now); err != nil {
		return nil, err
	}
	m.enqueueOutboxLocked(newEv.OrgID, newEv.CalendarID, newEv.ID, "upsert", map[string]any{"event_id": newEv.ID, "split_from_id": master.ID}, now)
	cp := m.events[newEv.ID]
	return &cp, nil
}

func (m *MemoryStore) DeleteEvent(_ context.Context, id, scope, recurrenceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, ok := m.events[id]
	if !ok {
		return ErrNotFound
	}
	cal, ok := m.calendars[cur.CalendarID]
	if !ok {
		return ErrNotFound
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
		if master, exists := m.events[cur.MasterEventID]; exists {
			cur = master
		}
	}

	now := time.Now().UTC()
	if sc == ScopeSingle && cur.RRule != "" && cur.MasterEventID == "" {
		recWall, ok := parseLocalWall(recurrenceID)
		if !ok {
			return fmt.Errorf("%w: valid recurrence_id is required to delete a single recurring occurrence", ErrInvalidInput)
		}
		recKey := recWall.Format(LocalTimeLayout)
		cur.ExDates = append(cur.ExDates, recKey)
		cur.Sequence++
		cur.UpdatedAt = now
		m.events[cur.ID] = cur
		for oid, ov := range m.events {
			if ov.MasterEventID == cur.ID && ov.RecurrenceID == recKey {
				delete(m.events, oid)
			}
		}
		if err := m.rematerializeMasterLocked(cur, cal, now); err != nil {
			return err
		}
		m.enqueueOutboxLocked(cur.OrgID, cur.CalendarID, cur.ID, "upsert", map[string]any{"event_id": cur.ID, "excluded_recurrence_id": recKey}, now)
		return nil
	}

	if cur.MasterEventID != "" {
		delete(m.events, cur.ID)
		if master, exists := m.events[cur.MasterEventID]; exists {
			if cur.RecurrenceID != "" {
				master.ExDates = append(master.ExDates, cur.RecurrenceID)
				master.Sequence++
				master.UpdatedAt = now
				m.events[master.ID] = master
			}
			_ = m.rematerializeMasterLocked(master, cal, now)
		}
		m.enqueueOutboxLocked(cur.OrgID, cur.CalendarID, cur.ID, "delete", map[string]any{"event_id": cur.ID}, now)
		return nil
	}

	// Delete entire event / series and all its overrides.
	delete(m.events, cur.ID)
	delete(m.occurrences, cur.ID)
	for oid, ov := range m.events {
		if ov.MasterEventID == cur.ID {
			delete(m.events, oid)
		}
	}
	m.enqueueOutboxLocked(cur.OrgID, cur.CalendarID, cur.ID, "delete", map[string]any{"event_id": cur.ID}, now)
	return nil
}

func (m *MemoryStore) rematerializeMasterLocked(master Event, cal Calendar, now time.Time) error {
	overrides := make(map[string]Event)
	for _, ev := range m.events {
		if ev.MasterEventID == master.ID && ev.RecurrenceID != "" {
			overrides[ev.RecurrenceID] = ev
		}
	}
	winStart, winEnd := materializationWindowFor(master, now)
	expanded, err := ExpandEventOccurrences(master, overrides, winStart, winEnd, MaxMaterializedOccurrences)
	if err != nil {
		return err
	}
	occs := make([]EventOccurrence, 0, len(expanded))
	for _, x := range expanded {
		recStr := ""
		if x.RecurrenceID != nil {
			recStr = x.RecurrenceID.Format(LocalTimeLayout)
		}
		occID := suitekit.NewUUID()
		occs = append(occs, EventOccurrence{
			ID:            occID,
			OccurrenceID:  occID,
			CalendarID:    cal.ID,
			CalendarName:  cal.Name,
			ColorToken:    cal.ColorToken,
			SpaceID:       cal.SpaceID,
			SpaceSlug:     cal.SpaceSlug,
			EventID:       x.EventID,
			MasterEventID: master.ID,
			RecurrenceID:  recStr,
			StartUTC:      x.StartUTC,
			EndUTC:        x.EndUTC,
			StartDate:     x.StartDate,
			EndDate:       x.EndDate,
			IsAllDay:      x.IsAllDay,
			IsRecurring:   master.RRule != "" || len(master.RDates) > 0,
			Status:        x.Status,
			Transparency:  x.Transparency,
		})
	}
	m.occurrences[master.ID] = occs
	if master.RRule != "" {
		h := winEnd
		master.RecurrenceHorizonUntil = &h
		m.events[master.ID] = master
	}
	return nil
}

func (m *MemoryStore) enqueueOutboxLocked(orgID, calendarID, eventID, op string, payload map[string]any, now time.Time) {
	raw, _ := json.Marshal(payload)
	m.outbox = append(m.outbox, SyncOutboxEntry{
		ID:            suitekit.NewUUID(),
		OrgID:         orgID,
		CalendarID:    calendarID,
		EventID:       eventID,
		Operation:     op,
		Payload:       raw,
		Attempts:      0,
		NextAttemptAt: now,
		Status:        "pending",
		CreatedAt:     now,
		UpdatedAt:     now,
	})
}

func (m *MemoryStore) ListEvents(_ context.Context, filter EventFilter) ([]Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	q := strings.ToLower(strings.TrimSpace(filter.Query))
	calSet := buildIDSet(filter.CalendarID, filter.CalendarIDs)
	calFilter := CalendarFilter{
		OrgID:         filter.OrgID,
		SpaceSlug:     filter.SpaceSlug,
		SpaceID:       filter.SpaceID,
		SpaceSlugs:    filter.SpaceSlugs,
		SpaceIDs:      filter.SpaceIDs,
		FilterPrivate: filter.FilterPrivate,
		ViewerUserID:  filter.ViewerUserID,
		ViewerIsAdmin: filter.ViewerIsAdmin,
	}

	out := make([]Event, 0, len(m.events))
	for _, ev := range m.events {
		cal, ok := m.calendars[ev.CalendarID]
		if !ok || !calendarMatchesFilter(cal, calFilter) {
			continue
		}
		if len(calSet) > 0 && !calSet[ev.CalendarID] {
			continue
		}
		if !filter.IncludeCancelled && (ev.IsCancelled || ev.Status == StatusCancelled) {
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

func (m *MemoryStore) ListOccurrences(_ context.Context, filter EventFilter) ([]EventOccurrence, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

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
	displayLoc, _ := LoadLocationSafe(filter.Timezone)
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	calSet := buildIDSet(filter.CalendarID, filter.CalendarIDs)
	calFilter := CalendarFilter{
		OrgID:         filter.OrgID,
		SpaceSlug:     filter.SpaceSlug,
		SpaceID:       filter.SpaceID,
		SpaceSlugs:    filter.SpaceSlugs,
		SpaceIDs:      filter.SpaceIDs,
		FilterPrivate: filter.FilterPrivate,
		ViewerUserID:  filter.ViewerUserID,
		ViewerIsAdmin: filter.ViewerIsAdmin,
	}

	// Index overrides by master ID.
	overridesByMaster := make(map[string]map[string]Event)
	for _, ev := range m.events {
		if ev.MasterEventID != "" && ev.RecurrenceID != "" {
			if overridesByMaster[ev.MasterEventID] == nil {
				overridesByMaster[ev.MasterEventID] = make(map[string]Event)
			}
			overridesByMaster[ev.MasterEventID][ev.RecurrenceID] = ev
		}
	}

	var out []EventOccurrence
	for _, ev := range m.events {
		if ev.MasterEventID != "" {
			continue // handled via master expansion
		}
		cal, ok := m.calendars[ev.CalendarID]
		if !ok || !calendarMatchesFilter(cal, calFilter) {
			continue
		}
		if len(calSet) > 0 && !calSet[ev.CalendarID] {
			continue
		}
		expanded, err := ExpandEventOccurrences(ev, overridesByMaster[ev.ID], winStart, winEnd, MaxMaterializedOccurrences)
		if err != nil {
			return nil, err
		}
		for _, x := range expanded {
			src := ev
			if ov, exists := m.events[x.EventID]; exists {
				src = ov
			}
			if !filter.IncludeCancelled && (src.IsCancelled || x.Status == StatusCancelled) {
				continue
			}
			if q != "" && !matchesEventText(src, q) {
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
				MasterEventID:   ev.ID,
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
				IsRecurring:     ev.RRule != "" || len(ev.RDates) > 0,
				Status:          x.Status,
				Transparency:    x.Transparency,
				RRule:           ev.RRule,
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

func (m *MemoryStore) SearchEvents(_ context.Context, filter SearchFilter) ([]Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	q := strings.ToLower(strings.TrimSpace(filter.Query))
	calFilter := CalendarFilter{
		OrgID:         filter.OrgID,
		SpaceSlugs:    filter.SpaceSlugs,
		SpaceIDs:      filter.SpaceIDs,
		FilterPrivate: filter.FilterPrivate,
		ViewerUserID:  filter.ViewerUserID,
		ViewerIsAdmin: filter.ViewerIsAdmin,
	}

	out := make([]Event, 0)
	for _, ev := range m.events {
		if ev.IsCancelled || ev.Status == StatusCancelled {
			continue
		}
		cal, ok := m.calendars[ev.CalendarID]
		if !ok || !calendarMatchesFilter(cal, calFilter) {
			continue
		}
		if q != "" && !matchesEventText(ev, q) {
			continue
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (m *MemoryStore) FreeBusy(ctx context.Context, query FreeBusyQuery) (*FreeBusyResult, error) {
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
	occs, err := m.ListOccurrences(ctx, EventFilter{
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

func buildFreeBusyFromOccurrences(calIDs []string, start, end time.Time, tz string, occs []EventOccurrence) *FreeBusyResult {
	perCal := make(map[string][]BusyInterval, len(calIDs))
	for _, cid := range calIDs {
		perCal[cid] = []BusyInterval{}
	}
	var allBusy []BusyInterval
	for _, o := range occs {
		if o.Status == StatusCancelled || o.Transparency == TransparencyTransparent {
			continue
		}
		s := o.StartUTC.UTC()
		e := o.EndUTC.UTC()
		if s.Before(start) {
			s = start
		}
		if e.After(end) {
			e = end
		}
		if !e.After(s) {
			continue
		}
		iv := BusyInterval{StartUTC: s, EndUTC: e}
		perCal[o.CalendarID] = append(perCal[o.CalendarID], iv)
		allBusy = append(allBusy, iv)
	}
	for cid, ivs := range perCal {
		perCal[cid] = MergeBusyIntervals(ivs)
	}
	return &FreeBusyResult{
		Start:      start,
		End:        end,
		Timezone:   tz,
		Calendars:  perCal,
		MergedBusy: MergeBusyIntervals(allBusy),
	}
}

func (m *MemoryStore) ClaimDueReminders(_ context.Context, now time.Time, limit int) ([]DueReminder, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	windowMin := now.Add(-time.Minute)
	windowMax := now.Add(31 * 24 * time.Hour)

	var claimed []DueReminder
	for _, occs := range m.occurrences {
		for _, occ := range occs {
			if occ.Status == StatusCancelled {
				continue
			}
			if occ.StartUTC.Before(windowMin) || occ.StartUTC.After(windowMax) {
				continue
			}
			ev, ok := m.events[occ.EventID]
			if !ok {
				continue
			}
			cal := m.calendars[ev.CalendarID]
			for _, lead := range ev.ReminderMinutes {
				triggerAt := occ.StartUTC.Add(-time.Duration(lead) * time.Minute)
				if now.Before(triggerAt) {
					continue
				}
				key := fmt.Sprintf("%s|%s|%d", ev.ID, occ.RecurrenceID, lead)
				if _, already := m.dispatches[key]; already {
					continue
				}
				m.dispatches[key] = now
				claimed = append(claimed, DueReminder{
					OrgID:              ev.OrgID,
					SpaceID:            ev.SpaceID,
					SpaceSlug:          cal.SpaceSlug,
					CalendarID:         ev.CalendarID,
					EventID:            ev.ID,
					RecurrenceID:       occ.RecurrenceID,
					LeadMinutes:        lead,
					OccurrenceStartUTC: occ.StartUTC,
					OccurrenceEndUTC:   occ.EndUTC,
					Title:              ev.Title,
					Location:           ev.Location,
					ConferenceURL:      ev.ConferenceURL,
					StartTZ:            ev.StartTZ,
					LinkedURIs:         ev.LinkedURIs,
					TrustLevel:         ev.TrustLevel,
				})
				if len(claimed) >= limit {
					return claimed, nil
				}
			}
		}
	}
	return claimed, nil
}

func (m *MemoryStore) ClaimSyncOutboxBatch(_ context.Context, now time.Time, limit int) ([]SyncOutboxEntry, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	var batch []SyncOutboxEntry
	for i := range m.outbox {
		entry := &m.outbox[i]
		if (entry.Status == "pending" || entry.Status == "failed") && entry.Attempts < 10 && !entry.NextAttemptAt.After(now) {
			entry.Status = "processing"
			entry.UpdatedAt = now
			batch = append(batch, *entry)
			if len(batch) >= limit {
				break
			}
		}
	}
	return batch, nil
}

func (m *MemoryStore) CompleteSyncOutbox(_ context.Context, id string, syncErr error) error {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.outbox {
		if m.outbox[i].ID == id {
			if syncErr == nil {
				m.outbox[i].Status = "done"
				m.outbox[i].LastError = ""
				m.outbox[i].UpdatedAt = now
			} else {
				m.outbox[i].Attempts++
				m.outbox[i].Status = "failed"
				m.outbox[i].LastError = syncErr.Error()
				backoff := time.Duration(1<<minInt(m.outbox[i].Attempts, 8)) * 5 * time.Second
				m.outbox[i].NextAttemptAt = now.Add(backoff)
				m.outbox[i].UpdatedAt = now
			}
			return nil
		}
	}
	return ErrNotFound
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

// OutboxLen returns total queued outbox count for diagnostics/tests.
func (m *MemoryStore) OutboxLen() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.outbox)
}

// OutboxEntries returns a snapshot of outbox entries for diagnostics/tests.
func (m *MemoryStore) OutboxEntries() []SyncOutboxEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := make([]SyncOutboxEntry, len(m.outbox))
	copy(cp, m.outbox)
	return cp
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

func matchesEventText(ev Event, lowerQuery string) bool {
	return strings.Contains(strings.ToLower(ev.Title), lowerQuery) ||
		strings.Contains(strings.ToLower(ev.Description), lowerQuery) ||
		strings.Contains(strings.ToLower(ev.Location), lowerQuery)
}

func buildIDSet(single string, many []string) map[string]bool {
	set := make(map[string]bool, len(many)+1)
	if s := strings.TrimSpace(single); s != "" {
		set[s] = true
	}
	for _, id := range many {
		if s := strings.TrimSpace(id); s != "" {
			set[s] = true
		}
	}
	return set
}
