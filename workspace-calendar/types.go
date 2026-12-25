package calendar

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // Embed IANA timezone database for static CGO_ENABLED=0 binaries.
	"unicode"
)

const (
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-calendar.
	SchemaName  = "app_workspace_calendar"
	DefaultSlug = "workspace-calendar"
)

// CloudEvents emitted by workspace-calendar.
const (
	EventCreated  = "fdb.calendar.event.created"
	EventUpdated  = "fdb.calendar.event.updated"
	EventDeleted  = "fdb.calendar.event.deleted"
	EventUpcoming = "fdb.calendar.event.upcoming"
)

// Limits and rolling materialization horizon constants.
const (
	MaxWindowDays              = 366
	MaxToolWindowDays          = 90
	MaxMaterializedOccurrences = 1000
	MaterializePastWindow      = 180 * 24 * time.Hour // ~6 months
	MaterializeFutureWindow    = 548 * 24 * time.Hour // ~18 months
	MaxICSPayloadBytes         = 4 << 20              // 4 MiB
	MaxICSEventsPerImport      = 2000
	MaxTitleLength             = 500
	MaxDescriptionLength       = 32768
	MaxLocationLength          = 1000
	LocalTimeLayout            = "2006-01-02T15:04:05"
	DateOnlyLayout             = "2006-01-02"
)

// Visibility levels for calendars.
const (
	VisibilityPrivate = "private"
	VisibilityShared  = "shared"
	VisibilityPublic  = "public"
)

// Supported calendar provider identifiers.
const (
	ProviderLocal     = "local"
	ProviderICS       = "ics"
	ProviderCalDAV    = "caldav"
	ProviderGoogle    = "google"
	ProviderMicrosoft = "microsoft"
	ProviderFeishu    = "feishu"
)

// Event statuses, transparency, trust levels, and recurrence mutation scopes.
const (
	StatusConfirmed = "confirmed"
	StatusTentative = "tentative"
	StatusCancelled = "cancelled"

	TransparencyOpaque      = "opaque"
	TransparencyTransparent = "transparent"

	TrustInternal          = "internal"
	TrustUntrustedExternal = "untrusted_external"

	ScopeSingle           = "single"
	ScopeSeries           = "series"
	ScopeThisAndFollowing = "this_and_following"
)

var (
	ErrNotFound        = errors.New("workspace-calendar: resource not found")
	ErrInvalidInput    = errors.New("workspace-calendar: invalid input")
	ErrForbidden       = errors.New("workspace-calendar: forbidden")
	ErrReadOnly        = errors.New("workspace-calendar: calendar is read-only")
	ErrConflict        = errors.New("workspace-calendar: conflict")
	ErrPayloadTooLarge = errors.New("workspace-calendar: payload too large")
)

// ValidColorTokens defines the Tone UI v1.3 semantic palette tokens (zero raw #hex allowed).
var ValidColorTokens = map[string]bool{
	"accent":  true,
	"info":    true,
	"success": true,
	"warning": true,
	"danger":  true,
	"neutral": true,
}

// Calendar represents a workspace calendar owned inside app_workspace_calendar.calendars.
type Calendar struct {
	ID            string    `json:"id"`
	OrgID         string    `json:"org_id"`
	SpaceID       string    `json:"space_id"`
	SpaceSlug     string    `json:"space_slug"`
	OwnerID       string    `json:"owner_id,omitempty"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	ColorToken    string    `json:"color_token"`
	ExternalColor string    `json:"external_color,omitempty"`
	Timezone      string    `json:"timezone"`
	Visibility    string    `json:"visibility"`
	Provider      string    `json:"provider"`
	ExternalID    string    `json:"external_id,omitempty"`
	FeedURL       string    `json:"feed_url,omitempty"`
	IsReadOnly    bool      `json:"is_read_only"`
	URI           string    `json:"uri,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// CalendarPatch specifies mutable fields for updating a calendar.
type CalendarPatch struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	ColorToken  *string `json:"color_token,omitempty"`
	Timezone    *string `json:"timezone,omitempty"`
	Visibility  *string `json:"visibility,omitempty"`
	IsReadOnly  *bool   `json:"is_read_only,omitempty"`
}

// Attendee models a calendar event participant with external-domain provenance.
type Attendee struct {
	Email      string `json:"email"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"` // needs-action | accepted | declined | tentative
	Role       string `json:"role,omitempty"`   // chair | req-participant | opt-participant
	IsExternal bool   `json:"is_external,omitempty"`
}

// Event represents an event inside app_workspace_calendar.calendar_events.
type Event struct {
	ID                     string         `json:"id"`
	OrgID                  string         `json:"org_id"`
	SpaceID                string         `json:"space_id"`
	SpaceSlug              string         `json:"space_slug"`
	CalendarID             string         `json:"calendar_id"`
	MasterEventID          string         `json:"master_event_id,omitempty"`
	RecurrenceID           string         `json:"recurrence_id,omitempty"`
	IsCancelled            bool           `json:"is_cancelled,omitempty"`
	Title                  string         `json:"title"`
	Description            string         `json:"description,omitempty"`
	Location               string         `json:"location,omitempty"`
	ConferenceURL          string         `json:"conference_url,omitempty"`
	StartUTC               time.Time      `json:"start_utc"`
	EndUTC                 time.Time      `json:"end_utc"`
	DTStartLocal           string         `json:"dtstart_local,omitempty"`
	DTEndLocal             string         `json:"dtend_local,omitempty"`
	StartDate              string         `json:"start_date,omitempty"`
	EndDate                string         `json:"end_date,omitempty"`
	StartTZ                string         `json:"start_tz"`
	EndTZ                  string         `json:"end_tz"`
	IsFloating             bool           `json:"is_floating,omitempty"`
	IsAllDay               bool           `json:"is_all_day"`
	RRule                  string         `json:"rrule,omitempty"`
	ExDates                []string       `json:"exdates,omitempty"`
	RDates                 []string       `json:"rdates,omitempty"`
	RecurrenceHorizonUntil *time.Time     `json:"recurrence_horizon_until,omitempty"`
	ICalUID                string         `json:"ical_uid"`
	Sequence               int            `json:"sequence"`
	ETag                   string         `json:"etag,omitempty"`
	Status                 string         `json:"status"`
	Transparency           string         `json:"transparency"`
	Attendees              []Attendee     `json:"attendees,omitempty"`
	LinkedURIs             []string       `json:"linked_uris,omitempty"`
	ReminderMinutes        []int          `json:"reminder_minutes,omitempty"`
	TrustLevel             string         `json:"trust_level,omitempty"`
	ICalExtra              map[string]any `json:"ical_extra,omitempty"`
	IdempotencyKey         string         `json:"idempotency_key,omitempty"`
	URI                    string         `json:"uri,omitempty"`
	CreatedBy              string         `json:"created_by,omitempty"`
	CreatedAt              time.Time      `json:"created_at"`
	UpdatedAt              time.Time      `json:"updated_at"`
}

// EventUpdatePatch updates a standalone event, recurring series, single occurrence override, or series split.
type EventUpdatePatch struct {
	Scope           string      `json:"scope,omitempty"` // single | series | this_and_following
	RecurrenceID    string      `json:"recurrence_id,omitempty"`
	Title           *string     `json:"title,omitempty"`
	Description     *string     `json:"description,omitempty"`
	Location        *string     `json:"location,omitempty"`
	ConferenceURL   *string     `json:"conference_url,omitempty"`
	Start           *string     `json:"start,omitempty"`
	End             *string     `json:"end,omitempty"`
	StartUTC        *time.Time  `json:"start_utc,omitempty"`
	EndUTC          *time.Time  `json:"end_utc,omitempty"`
	StartTZ         *string     `json:"start_tz,omitempty"`
	EndTZ           *string     `json:"end_tz,omitempty"`
	IsFloating      *bool       `json:"is_floating,omitempty"`
	IsAllDay        *bool       `json:"is_all_day,omitempty"`
	RRule           *string     `json:"rrule,omitempty"`
	ExDates         *[]string   `json:"exdates,omitempty"`
	RDates          *[]string   `json:"rdates,omitempty"`
	Status          *string     `json:"status,omitempty"`
	Transparency    *string     `json:"transparency,omitempty"`
	Attendees       *[]Attendee `json:"attendees,omitempty"`
	LinkedURIs      *[]string   `json:"linked_uris,omitempty"`
	ReminderMinutes *[]int      `json:"reminder_minutes,omitempty"`
}

// EventOccurrence represents a materialized or expanded occurrence instance.
type EventOccurrence struct {
	ID              string     `json:"id"`
	OccurrenceID    string     `json:"occurrence_id,omitempty"`
	CalendarID      string     `json:"calendar_id"`
	CalendarName    string     `json:"calendar_name,omitempty"`
	ColorToken      string     `json:"color_token,omitempty"`
	SpaceID         string     `json:"space_id,omitempty"`
	SpaceSlug       string     `json:"space_slug,omitempty"`
	EventID         string     `json:"event_id"`
	MasterEventID   string     `json:"master_event_id,omitempty"`
	RecurrenceID    string     `json:"recurrence_id,omitempty"`
	Title           string     `json:"title,omitempty"`
	Description     string     `json:"description,omitempty"`
	Location        string     `json:"location,omitempty"`
	ConferenceURL   string     `json:"conference_url,omitempty"`
	StartUTC        time.Time  `json:"start_utc"`
	EndUTC          time.Time  `json:"end_utc"`
	StartLocal      string     `json:"start_local,omitempty"`
	EndLocal        string     `json:"end_local,omitempty"`
	StartDate       string     `json:"start_date,omitempty"`
	EndDate         string     `json:"end_date,omitempty"`
	StartTZ         string     `json:"start_tz,omitempty"`
	EndTZ           string     `json:"end_tz,omitempty"`
	IsAllDay        bool       `json:"is_all_day"`
	IsRecurring     bool       `json:"is_recurring"`
	Status          string     `json:"status"`
	Transparency    string     `json:"transparency"`
	RRule           string     `json:"rrule,omitempty"`
	Attendees       []Attendee `json:"attendees,omitempty"`
	LinkedURIs      []string   `json:"linked_uris,omitempty"`
	ReminderMinutes []int      `json:"reminder_minutes,omitempty"`
	TrustLevel      string     `json:"trust_level,omitempty"`
	URI             string     `json:"uri,omitempty"`
}

// SyncOutboxEntry represents an outbound calendar sync queue item.
type SyncOutboxEntry struct {
	ID            string          `json:"id"`
	OrgID         string          `json:"org_id,omitempty"`
	CalendarID    string          `json:"calendar_id"`
	EventID       string          `json:"event_id"`
	Operation     string          `json:"operation"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	Attempts      int             `json:"attempts"`
	NextAttemptAt time.Time       `json:"next_attempt_at"`
	LastError     string          `json:"last_error,omitempty"`
	Status        string          `json:"status"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// DueReminder represents an atomically claimed upcoming event reminder ready for dispatch.
type DueReminder struct {
	OrgID              string    `json:"org_id"`
	SpaceID            string    `json:"space_id"`
	SpaceSlug          string    `json:"space_slug"`
	CalendarID         string    `json:"calendar_id"`
	EventID            string    `json:"event_id"`
	RecurrenceID       string    `json:"recurrence_id,omitempty"`
	LeadMinutes        int       `json:"lead_minutes"`
	OccurrenceStartUTC time.Time `json:"occurrence_start_utc"`
	OccurrenceEndUTC   time.Time `json:"occurrence_end_utc"`
	Title              string    `json:"title"`
	Location           string    `json:"location,omitempty"`
	ConferenceURL      string    `json:"conference_url,omitempty"`
	StartTZ            string    `json:"start_tz"`
	LinkedURIs         []string  `json:"linked_uris,omitempty"`
	TrustLevel         string    `json:"trust_level"`
}

// BusyInterval represents an opaque busy time span for FreeBusy responses (no titles/descriptions).
type BusyInterval struct {
	StartUTC time.Time `json:"start_utc"`
	EndUTC   time.Time `json:"end_utc"`
}

// FreeBusyResult returns opaque busy intervals per calendar plus merged busy spans.
type FreeBusyResult struct {
	Start      time.Time                 `json:"start"`
	End        time.Time                 `json:"end"`
	Timezone   string                    `json:"timezone"`
	Calendars  map[string][]BusyInterval `json:"calendars"`
	MergedBusy []BusyInterval            `json:"merged_busy"`
}

// AvailableSlot is a deterministic free slot carrying the explicit four-tuple for LLM grounding.
type AvailableSlot struct {
	StartUTC   time.Time `json:"start_utc"`
	EndUTC     time.Time `json:"end_utc"`
	StartLocal string    `json:"start_local"`
	EndLocal   string    `json:"end_local"`
	Timezone   string    `json:"timezone"`
	Weekday    string    `json:"weekday"`
}

// FindSlotsResult is returned by FindSlots.
type FindSlotsResult struct {
	Timezone        string          `json:"timezone"`
	DurationMinutes int             `json:"duration_minutes"`
	Slots           []AvailableSlot `json:"slots"`
}

// TimeFourTuple echoes UTC, local wall time, IANA TZID, and weekday to prevent LLM calendar hallucination.
type TimeFourTuple struct {
	UTC      string `json:"utc"`
	Local    string `json:"local"`
	Timezone string `json:"timezone"`
	Weekday  string `json:"weekday"`
}

// ImportICSResult summarizes an RFC 5545 import operation.
type ImportICSResult struct {
	Imported int      `json:"imported"`
	Updated  int      `json:"updated"`
	Skipped  int      `json:"skipped"`
	Events   []Event  `json:"events"`
	Warnings []string `json:"warnings"`
}

// CalendarFilter narrows calendar queries with tenant & visibility isolation.
type CalendarFilter struct {
	OrgID         string
	SpaceSlug     string
	SpaceID       string
	SpaceSlugs    []string
	SpaceIDs      []string
	FilterPrivate bool
	ViewerUserID  string
	ViewerIsAdmin bool
}

// EventFilter narrows event and occurrence queries with tenant & visibility isolation.
type EventFilter struct {
	OrgID            string
	SpaceSlug        string
	SpaceID          string
	SpaceSlugs       []string
	SpaceIDs         []string
	CalendarID       string
	CalendarIDs      []string
	FromUTC          *time.Time
	ToUTC            *time.Time
	Timezone         string
	Query            string
	IncludeCancelled bool
	Limit            int
	FilterPrivate    bool
	ViewerUserID     string
	ViewerIsAdmin    bool
}

// SearchFilter narrows full-text event search with tenant & private-calendar ACL.
type SearchFilter struct {
	OrgID         string
	Query         string
	SpaceSlugs    []string
	SpaceIDs      []string
	Limit         int
	FilterPrivate bool
	ViewerUserID  string
	ViewerIsAdmin bool
}

// FreeBusyQuery queries opaque busy intervals across authorized calendars.
type FreeBusyQuery struct {
	OrgID       string
	CalendarIDs []string
	Start       time.Time
	End         time.Time
	Timezone    string
}

// FindSlotsQuery deterministically finds available time slots across authorized calendars.
type FindSlotsQuery struct {
	OrgID           string
	CalendarIDs     []string
	Start           time.Time
	End             time.Time
	DurationMinutes int
	Timezone        string
	WorkdayStart    string
	WorkdayEnd      string
	WeekdaysOnly    *bool
	MaxResults      int
}

// BuildTimeFourTuple formats t into an explicit four-tuple in tzName (falling back to UTC).
func BuildTimeFourTuple(t time.Time, tzName string) TimeFourTuple {
	loc, resolvedTZ := LoadLocationSafe(tzName)
	localT := t.In(loc)
	return TimeFourTuple{
		UTC:      t.UTC().Format(time.RFC3339),
		Local:    localT.Format(time.RFC3339),
		Timezone: resolvedTZ,
		Weekday:  localT.Weekday().String(),
	}
}

// EventURI returns the canonical fdb://<space>/workspace-calendar/event/<id> URI.
func EventURI(spaceSlug, eventID string) string {
	sp := strings.TrimSpace(spaceSlug)
	if sp == "" {
		sp = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/event/%s", sp, DefaultSlug, eventID)
}

// CalendarURI returns the canonical fdb://<space>/workspace-calendar/calendar/<id> URI.
func CalendarURI(spaceSlug, calendarID string) string {
	sp := strings.TrimSpace(spaceSlug)
	if sp == "" {
		sp = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/calendar/%s", sp, DefaultSlug, calendarID)
}

// ValidateColorToken validates Tone UI v1.3 semantic tokens and rejects raw #hex colors.
func ValidateColorToken(token string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(token))
	if t == "" {
		return "accent", nil
	}
	if strings.HasPrefix(t, "#") {
		return "", fmt.Errorf("%w: raw hex color %q is forbidden; use a Tone UI semantic color_token (accent|info|success|warning|danger|neutral)", ErrInvalidInput, token)
	}
	if !ValidColorTokens[t] {
		return "", fmt.Errorf("%w: invalid color_token %q", ErrInvalidInput, token)
	}
	return t, nil
}

// ValidateTimezone verifies an IANA timezone name against the embedded tzdata database.
func ValidateTimezone(tz string) (*time.Location, string, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.UTC, "UTC", nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, "", fmt.Errorf("%w: unknown IANA timezone %q", ErrInvalidInput, tz)
	}
	return loc, loc.String(), nil
}

// LoadLocationSafe loads tz or falls back to time.UTC.
func LoadLocationSafe(tz string) (*time.Location, string) {
	loc, resolved, err := ValidateTimezone(tz)
	if err != nil {
		return time.UTC, "UTC"
	}
	return loc, resolved
}

var (
	reScriptOrStyleBlock = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	reHTMLComment        = regexp.MustCompile(`(?s)<!--.*?-->`)
	reHTMLTag            = regexp.MustCompile(`(?s)<[^>]+>`)
)

// ValidateConferenceURL ensures conference_url uses http(s) and contains no CR/LF characters.
func ValidateConferenceURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return "", fmt.Errorf("%w: conference_url must not contain CR/LF control characters", ErrInvalidInput)
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%w: invalid conference_url %q", ErrInvalidInput, raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("%w: conference_url scheme %q not allowed (http/https only)", ErrInvalidInput, u.Scheme)
	}
	return s, nil
}

// SanitizeUntrustedText strips hidden HTML, script/style blocks, HTML comments, zero-width
// characters, and Unicode bidi override characters to mitigate indirect prompt injection.
func SanitizeUntrustedText(raw string) string {
	if raw == "" {
		return ""
	}
	s := reScriptOrStyleBlock.ReplaceAllString(raw, "")
	s = reHTMLComment.ReplaceAllString(s, "")
	s = reHTMLTag.ReplaceAllString(s, "")

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isHiddenOrBidiRune(r) {
			continue
		}
		if r != '\n' && r != '\t' && r != '\r' && unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func isHiddenOrBidiRune(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2060 && r <= 0x206F:
		return true
	case r == 0xFEFF:
		return true
	case r == 0x00AD:
		return true
	case r >= 0xE0000 && r <= 0xE007F:
		return true
	default:
		return false
	}
}

// ParseWallOrRFC3339 parses either an RFC 3339 timestamp or a wall-clock local time in loc.
func ParseWallOrRFC3339(raw string, loc *time.Location) (wall time.Time, utc time.Time, err error) {
	if loc == nil {
		loc = time.UTC
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: timestamp is required", ErrInvalidInput)
	}
	if t, e := time.Parse(time.RFC3339Nano, s); e == nil {
		inLoc := t.In(loc)
		wall = time.Date(inLoc.Year(), inLoc.Month(), inLoc.Day(), inLoc.Hour(), inLoc.Minute(), inLoc.Second(), 0, time.UTC)
		return wall, t.UTC(), nil
	}
	for _, layout := range []string{
		LocalTimeLayout,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04",
	} {
		if parsed, e := time.Parse(layout, s); e == nil {
			zoned := ResolveWallClockInLocation(parsed, loc)
			wall = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), 0, time.UTC)
			return wall, zoned.UTC(), nil
		}
	}
	return time.Time{}, time.Time{}, fmt.Errorf("%w: invalid timestamp %q (expected RFC 3339 or YYYY-MM-DDTHH:MM:SS)", ErrInvalidInput, raw)
}

// ParseWindowBound parses a query window bound (RFC 3339 or YYYY-MM-DD in loc).
func ParseWindowBound(raw string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("%w: window bound is required", ErrInvalidInput)
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if d, err := time.Parse(DateOnlyLayout, s); err == nil {
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("%w: invalid window timestamp %q", ErrInvalidInput, raw)
}

// ResolveWallClockInLocation converts a naive wall-clock time (stored in UTC container) into loc.
func ResolveWallClockInLocation(wall time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	return time.Date(
		wall.Year(), wall.Month(), wall.Day(),
		wall.Hour(), wall.Minute(), wall.Second(), 0,
		loc,
	)
}

// LocalWallFromUTC projects a UTC instant into loc and returns the wall-clock timestamp
// formatted as "2006-01-02T15:04:05" (matching TIMESTAMP WITHOUT TIME ZONE).
func LocalWallFromUTC(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	inLoc := t.In(loc)
	return time.Date(inLoc.Year(), inLoc.Month(), inLoc.Day(), inLoc.Hour(), inLoc.Minute(), inLoc.Second(), 0, time.UTC)
}

// SanitizeICSFilename strips all unsafe characters from a calendar name for Content-Disposition headers.
func SanitizeICSFilename(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-_")
	if len(res) > 64 {
		res = strings.Trim(res[:64], "-_")
	}
	if res == "" {
		return "calendar"
	}
	return res
}

func parseDateOnly(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if len(s) >= 10 {
		if d, err := time.Parse(DateOnlyLayout, s[:10]); err == nil {
			return d, nil
		}
	}
	return time.Parse(DateOnlyLayout, s)
}

func normalizeAttendees(in []Attendee) []Attendee {
	if len(in) == 0 {
		return []Attendee{}
	}
	out := make([]Attendee, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, a := range in {
		email := sanitizeICSSingleLine(a.Email)
		if email == "" {
			continue
		}
		key := strings.ToLower(email)
		if seen[key] {
			continue
		}
		seen[key] = true
		status := strings.ToLower(strings.TrimSpace(a.Status))
		switch status {
		case "needs-action", "accepted", "declined", "tentative":
		default:
			status = "needs-action"
		}
		role := strings.ToLower(strings.TrimSpace(a.Role))
		switch role {
		case "chair", "req-participant", "opt-participant":
		default:
			role = "req-participant"
		}
		out = append(out, Attendee{
			Email:      email,
			Name:       sanitizeICSSingleLine(a.Name),
			Status:     status,
			Role:       role,
			IsExternal: a.IsExternal,
		})
	}
	return out
}

func normalizeLinkedURIs(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, u := range in {
		u = strings.TrimSpace(u)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

func normalizeReminders(in []int) []int {
	if len(in) == 0 {
		return []int{15}
	}
	out := make([]int, 0, len(in))
	seen := make(map[int]bool, len(in))
	for _, m := range in {
		if m < 0 || m > 43200 || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	if len(out) == 0 {
		return []int{15}
	}
	return out
}

func hasExternalAttendees(atts []Attendee) bool {
	for _, a := range atts {
		if a.IsExternal || strings.Contains(strings.TrimSpace(a.Email), "@") {
			return true
		}
	}
	return false
}
