package calendar

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

//go:embed fdbase-extension.json
var embeddedManifest []byte

//go:embed migrations/0001_init.sql
var embeddedMigrationSQL string

//go:embed ui/*
var embeddedUIAssets embed.FS

const (
	DefaultSlug = "workspace-calendar"

	ToolListCalendars  = "calendar.list_calendars"
	ToolCreateCalendar = "calendar.create_calendar"
	ToolListEvents     = "calendar.list_events"
	ToolCreateEvent    = "calendar.create_event"
	ToolUpdateEvent    = "calendar.update_event"
	ToolDeleteEvent    = "calendar.delete_event"
	ToolExportICS      = "calendar.export_ics"
)

// Config configures the workspace-calendar sidecar plugin.
type Config struct {
	Slug              string
	Version           string
	Transport         string
	Endpoint          string
	SocketPath        string
	Token             string
	HeartbeatInterval time.Duration
	Store             Store
	Dialer            func(ctx context.Context) (wireclient.Transport, error)
}

// Plugin implements the FDBase workspace-calendar out-of-process sidecar over ext/wire v2.
type Plugin struct {
	cfg      Config
	manifest *extsdk.ManifestV2
	store    Store
	client   *wireclient.Client
}

// NewPlugin parses the embedded ManifestV2 and wires all ext/wire v2 handlers.
func NewPlugin(cfg Config) (*Plugin, error) {
	m, err := extsdk.ParseManifestV2(embeddedManifest)
	if err != nil {
		return nil, fmt.Errorf("parse workspace-calendar manifest: %w", err)
	}
	if strings.TrimSpace(cfg.Slug) == "" {
		cfg.Slug = m.Slug
	}
	if strings.TrimSpace(cfg.Version) == "" {
		cfg.Version = m.Version
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = suitekit.DefaultHeartbeatInterval
	}
	if cfg.Store == nil {
		cfg.Store = NewMemoryStore()
	}

	suitekit.NormalizePluginTransport(&cfg.Transport, &cfg.Endpoint, &cfg.SocketPath, m.Runtime.Transport)
	mCopy := suitekit.ApplyRuntimeOverrides(m, cfg.Slug, cfg.Version, cfg.Transport, cfg.Endpoint)
	p := &Plugin{
		cfg:      cfg,
		manifest: mCopy,
		store:    cfg.Store,
	}

	p.client = wireclient.New(wireclient.Config{
		Slug:              cfg.Slug,
		Version:           cfg.Version,
		Transport:         cfg.Transport,
		Endpoint:          cfg.Endpoint,
		SocketPath:        cfg.SocketPath,
		Token:             cfg.Token,
		HeartbeatInterval: cfg.HeartbeatInterval,
		Manifest:          mCopy,
		Capabilities: []string{
			"fdb.tool.provider",
			"fdb.search.provider",
			"fdb.resource.resolver",
			"cap.workspace.calendar/v1",
			wireclient.MethodToolList,
			wireclient.MethodToolInvoke,
			wireclient.MethodSearchQuery,
			wireclient.MethodResourceResolve,
			wireclient.MethodEventDeliver,
			wireclient.MethodHTTPInvoke,
			suitekit.CapabilityHTTPAssets,
			suitekit.CapabilityUIAssets,
			wireclient.MethodPluginHealth,
		},
		SearchProvider:    DefaultSlug,
		ResourceProviders: []string{DefaultSlug},
		Reconnect:         true,
		Dialer:            suitekit.WrapTransparentDialer(cfg.Transport, cfg.Endpoint, cfg.SocketPath, cfg.Token, cfg.Dialer),
	})

	p.client.HandleHealth(p.Health).
		HandleTools(p.ToolSpecs(), p.ExecuteTool).
		HandleSearch(DefaultSlug, p.Search).
		HandleResource([]string{DefaultSlug}, p.ResolveResource).
		HandleEvent(p.HandleEvent).
		HandleHTTP(p.HandleHTTP)

	return p, nil
}

// Manifest returns a copy of the validated ManifestV2.
func (p *Plugin) Manifest() *extsdk.ManifestV2 { return p.manifest }

// Store returns the backing calendar store.
func (p *Plugin) Store() Store { return p.store }

// Client returns the configured wireclient.Client.
func (p *Plugin) Client() *wireclient.Client { return p.client }

// Run connects to fdbased over ext/wire v2 and blocks until ctx is canceled.
func (p *Plugin) Run(ctx context.Context) error { return p.client.Run(ctx) }

// Close releases store resources.
func (p *Plugin) Close() {
	if p.store != nil {
		p.store.Close()
	}
}

// Health returns sidecar readiness status.
func (p *Plugin) Health(ctx context.Context) extsdk.HealthStatus {
	if err := p.store.Ping(ctx); err != nil {
		return extsdk.HealthStatus{Healthy: false, State: "degraded", Message: err.Error()}
	}
	return extsdk.HealthStatus{
		Healthy: true,
		State:   "ready",
		Details: map[string]string{"schema": SchemaName, "version": p.cfg.Version},
	}
}

// ToolSpecs returns all unified Agent + MCP tools exposed by workspace-calendar.
func (p *Plugin) ToolSpecs() []extsdk.ToolSpec {
	return []extsdk.ToolSpec{
		{
			Name:           ToolListCalendars,
			Title:          "List Calendars",
			Description:    "List active workspace calendars in a space.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_slug": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolCreateCalendar,
			Title:          "Create Calendar",
			Description:    "Create a new calendar in a workspace space.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"space_slug":  map[string]any{"type": "string"},
					"name":        map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
					"timezone":    map[string]any{"type": "string"},
					"visibility":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolListEvents,
			Title:          "List Calendar Events",
			Description:    "List calendar events with optional calendar, time window, and query filters.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_slug":  map[string]any{"type": "string"},
					"calendar_id": map[string]any{"type": "string"},
					"query":       map[string]any{"type": "string"},
					"limit":       map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolCreateEvent,
			Title:          "Create Calendar Event",
			Description:    "Create a calendar event and materialize its occurrence and sync outbox item.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"calendar_id", "title", "start_utc", "end_utc"},
				"properties": map[string]any{
					"calendar_id": map[string]any{"type": "string"},
					"title":       map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
					"location":    map[string]any{"type": "string"},
					"start_utc":   map[string]any{"type": "string"},
					"end_utc":     map[string]any{"type": "string"},
					"is_all_day":  map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:           ToolUpdateEvent,
			Title:          "Update Calendar Event",
			Description:    "Update an existing calendar event title, schedule, location, or status.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"title":       map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
					"location":    map[string]any{"type": "string"},
					"start_utc":   map[string]any{"type": "string"},
					"end_utc":     map[string]any{"type": "string"},
					"status":      map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolDeleteEvent,
			Title:          "Delete Calendar Event",
			Description:    "Delete a calendar event by ID.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL2,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolExportICS,
			Title:          "Export Calendar ICS",
			Description:    "Export a calendar and all of its active events in RFC 5545 iCalendar (.ics) format.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"calendar_id"},
				"properties": map[string]any{
					"calendar_id": map[string]any{"type": "string"},
				},
			},
		},
	}
}

// ExecuteTool dispatches tool calls from fdbased.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	switch inv.ToolName {
	case ToolListCalendars:
		var in struct {
			SpaceSlug string `json:"space_slug"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		cals, err := p.store.ListCalendars(ctx, in.SpaceSlug)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d calendar(s)", len(cals)), map[string]any{"calendars": cals})

	case ToolCreateCalendar:
		var in Calendar
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid create_calendar payload: " + err.Error()), nil
		}
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if in.OrgID == "" {
			in.OrgID = inv.Principal.OrgID
		}
		if in.OwnerID == "" {
			in.OwnerID = inv.Principal.UserID
		}
		cal, err := p.store.CreateCalendar(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("created calendar %q (%s)", cal.Name, cal.ID), cal)

	case ToolListEvents:
		var in EventFilter
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		evs, err := p.store.ListEvents(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d event(s)", len(evs)), map[string]any{"events": evs})

	case ToolCreateEvent:
		var in Event
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid create_event payload: " + err.Error()), nil
		}
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if in.OrgID == "" {
			in.OrgID = inv.Principal.OrgID
		}
		if in.CreatedBy == "" {
			in.CreatedBy = inv.Principal.UserID
		}
		ev, err := p.store.CreateEvent(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("created event %q (%s)", ev.Title, ev.ID), ev)

	case ToolUpdateEvent:
		var in Event
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid update_event payload: " + err.Error()), nil
		}
		ev, err := p.store.UpdateEvent(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("updated event %q (%s)", ev.Title, ev.ID), ev)

	case ToolDeleteEvent:
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("event id is required"), nil
		}
		if err := p.store.DeleteEvent(ctx, in.ID); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("deleted event "+in.ID, map[string]any{"deleted": true, "id": in.ID})

	case ToolExportICS:
		var in struct {
			CalendarID string `json:"calendar_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.CalendarID) == "" {
			return suitekit.ToolErr("calendar_id is required"), nil
		}
		ics, err := p.ExportCalendarICS(ctx, in.CalendarID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(ics, map[string]any{"calendar_id": in.CalendarID, "ics": ics})

	default:
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// Search implements the SearchProvider handler over workspace-calendar events.
func (p *Plugin) Search(ctx context.Context, _ extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	evs, err := p.store.SearchEvents(ctx, q.Query, q.SpaceSlugs, q.Limit)
	if err != nil {
		return nil, err
	}
	hits := make([]extsdk.SearchHit, 0, len(evs))
	for _, ev := range evs {
		hits = append(hits, extsdk.SearchHit{
			URI:       EventURI(ev.SpaceSlug, ev.ID),
			Title:     ev.Title,
			Snippet:   strings.TrimSpace(ev.Description + " " + ev.Location),
			Kind:      "event",
			Provider:  DefaultSlug,
			SpaceSlug: ev.SpaceSlug,
			Score:     1.0,
			UpdatedAt: ev.UpdatedAt,
			Metadata: map[string]any{
				"calendar_id": ev.CalendarID,
				"start_utc":   ev.StartUTC.Format(time.RFC3339),
				"end_utc":     ev.EndUTC.Format(time.RFC3339),
			},
		})
	}
	return &extsdk.SearchResponse{Hits: hits, TotalHint: len(hits)}, nil
}

// EventURI returns the canonical fdb://<space>/workspace-calendar/event/<id> URI.
func EventURI(spaceSlug, eventID string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		spaceSlug = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/event/%s", spaceSlug, DefaultSlug, eventID)
}

// ResolveResource resolves fdb://<space>/workspace-calendar/event/<id> URIs.
func (p *Plugin) ResolveResource(ctx context.Context, _ extsdk.Principal, rawURI string) (*extsdk.ResolvedResource, error) {
	parsed, err := extsdk.ParseURI(rawURI)
	if err != nil {
		return nil, err
	}
	if parsed.Provider != DefaultSlug || parsed.Kind != "event" {
		return nil, fmt.Errorf("unsupported workspace-calendar URI %q", rawURI)
	}
	ev, err := p.store.GetEvent(ctx, parsed.ResourceID)
	if err != nil {
		return nil, err
	}
	if parsed.Space != "" && ev.SpaceSlug != "" && parsed.Space != ev.SpaceSlug {
		return nil, ErrNotFound
	}
	return &extsdk.ResolvedResource{
		URI:       EventURI(ev.SpaceSlug, ev.ID),
		Title:     ev.Title,
		Kind:      "event",
		Provider:  DefaultSlug,
		SpaceSlug: ev.SpaceSlug,
		MimeType:  "text/calendar",
		Summary:   fmt.Sprintf("%s (%s - %s)", ev.Title, ev.StartUTC.Format(time.RFC3339), ev.EndUTC.Format(time.RFC3339)),
		UpdatedAt: ev.UpdatedAt,
		Metadata: map[string]any{
			"calendar_id": ev.CalendarID,
			"location":    ev.Location,
			"status":      ev.Status,
			"ical_uid":    ev.ICalUID,
		},
	}, nil
}

// HandleEvent reacts to CloudEvents such as space.deleted for asynchronous cleanup.
func (p *Plugin) HandleEvent(ctx context.Context, evt *extsdk.DomainEvent) error {
	if evt == nil {
		return nil
	}
	if evt.Type == extsdk.EventSpaceDeleted {
		spaceID, spaceSlug := suitekit.ExtractSpaceKeysFromEvent(evt)
		if spaceID != "" || spaceSlug != "" {
			_, err := p.store.DeleteBySpace(ctx, spaceID, spaceSlug)
			return err
		}
	}
	return nil
}

// ExportCalendarICS renders an RFC 5545 compliant iCalendar document for the given calendar.
func (p *Plugin) ExportCalendarICS(ctx context.Context, calendarID string) (string, error) {
	cal, err := p.store.GetCalendar(ctx, calendarID)
	if err != nil {
		return "", err
	}
	evs, err := p.store.ListEvents(ctx, EventFilter{CalendarID: calendarID})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\n")
	b.WriteString("VERSION:2.0\r\n")
	b.WriteString("PRODID:-//FDBase//Workspace Calendar 0.9.0//EN\r\n")
	b.WriteString("CALSCALE:GREGORIAN\r\n")
	b.WriteString("X-WR-CALNAME:" + escapeICSText(cal.Name) + "\r\n")
	b.WriteString("X-WR-TIMEZONE:" + escapeICSText(cal.Timezone) + "\r\n")
	for _, ev := range evs {
		b.WriteString("BEGIN:VEVENT\r\n")
		b.WriteString("UID:" + escapeICSText(ev.ICalUID) + "\r\n")
		b.WriteString("DTSTAMP:" + ev.UpdatedAt.UTC().Format("20060102T150405Z") + "\r\n")
		if ev.IsAllDay {
			b.WriteString("DTSTART;VALUE=DATE:" + ev.StartUTC.UTC().Format("20060102") + "\r\n")
			b.WriteString("DTEND;VALUE=DATE:" + ev.EndUTC.UTC().Format("20060102") + "\r\n")
		} else {
			b.WriteString("DTSTART:" + ev.StartUTC.UTC().Format("20060102T150405Z") + "\r\n")
			b.WriteString("DTEND:" + ev.EndUTC.UTC().Format("20060102T150405Z") + "\r\n")
		}
		b.WriteString("SUMMARY:" + escapeICSText(ev.Title) + "\r\n")
		if ev.Description != "" {
			b.WriteString("DESCRIPTION:" + escapeICSText(ev.Description) + "\r\n")
		}
		if ev.Location != "" {
			b.WriteString("LOCATION:" + escapeICSText(ev.Location) + "\r\n")
		}
		if ev.RRule != "" {
			b.WriteString("RRULE:" + strings.TrimSpace(ev.RRule) + "\r\n")
		}
		b.WriteString("STATUS:" + strings.ToUpper(ev.Status) + "\r\n")
		b.WriteString(fmt.Sprintf("SEQUENCE:%d\r\n", ev.Sequence))
		b.WriteString("END:VEVENT\r\n")
	}
	b.WriteString("END:VCALENDAR\r\n")
	return b.String(), nil
}

func escapeICSText(s string) string {
	repl := strings.NewReplacer(
		`\`, `\\`,
		";", `\;`,
		",", `\,`,
		"\r\n", `\n`,
		"\n", `\n`,
		"\r", `\n`,
	)
	return repl.Replace(s)
}

// HandleHTTP serves ext/wire v2 http.invoke routes for workspace-calendar,
// including read-only embedded Tone UI v1.3 assets under /apps/<slug>/*.
func (p *Plugin) HandleHTTP(ctx context.Context, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, error) {
	if res, ok := suitekit.ServeStaticAsset(p.cfg.Slug, embeddedUIAssets, req); ok {
		return res, nil
	}
	segs := suitekit.PathSegments(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))

	if len(segs) == 1 && segs[0] == "calendars" {
		switch method {
		case http.MethodGet:
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			cals, err := p.store.ListCalendars(ctx, spaceSlug)
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"calendars": cals}), nil
		case http.MethodPost:
			var cal Calendar
			if err := json.Unmarshal(req.Body, &cal); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			if cal.OrgID == "" {
				cal.OrgID = req.Principal.OrgID
			}
			if cal.OwnerID == "" {
				cal.OwnerID = req.Principal.UserID
			}
			created, err := p.store.CreateCalendar(ctx, cal)
			if err != nil {
				return mapCalendarStoreErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) == 3 && segs[0] == "calendars" && segs[2] == "export.ics" && method == http.MethodGet {
		ics, err := p.ExportCalendarICS(ctx, segs[1])
		if err != nil {
			return mapCalendarStoreErr(err), nil
		}
		return suitekit.TextResponse(http.StatusOK, "text/calendar; charset=utf-8", map[string]string{
			"Content-Disposition": fmt.Sprintf("attachment; filename=\"%s.ics\"", segs[1]),
		}, ics), nil
	}

	if len(segs) == 1 && segs[0] == "events" {
		switch method {
		case http.MethodGet:
			evs, err := p.store.ListEvents(ctx, EventFilter{
				SpaceSlug:  suitekit.ParseQueryParam(req.Query, "space_slug"),
				CalendarID: suitekit.ParseQueryParam(req.Query, "calendar_id"),
				Query:      suitekit.ParseQueryParam(req.Query, "q"),
			})
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"events": evs}), nil
		case http.MethodPost:
			var ev Event
			if err := json.Unmarshal(req.Body, &ev); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			if ev.CreatedBy == "" {
				ev.CreatedBy = req.Principal.UserID
			}
			created, err := p.store.CreateEvent(ctx, ev)
			if err != nil {
				return mapCalendarStoreErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) == 2 && segs[0] == "events" {
		id := segs[1]
		switch method {
		case http.MethodGet:
			ev, err := p.store.GetEvent(ctx, id)
			if err != nil {
				return mapCalendarStoreErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, ev), nil
		case http.MethodPatch, http.MethodPut:
			var ev Event
			if err := json.Unmarshal(req.Body, &ev); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			ev.ID = id
			updated, err := p.store.UpdateEvent(ctx, ev)
			if err != nil {
				return mapCalendarStoreErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, updated), nil
		case http.MethodDelete:
			if err := p.store.DeleteEvent(ctx, id); err != nil {
				return mapCalendarStoreErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": id}), nil
		}
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path)), nil
}

func mapCalendarStoreErr(err error) wireclient.HTTPInvokeResult {
	switch {
	case errors.Is(err, ErrNotFound):
		return suitekit.HTTPError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidInput):
		return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", err.Error())
	default:
		return suitekit.HTTPError(http.StatusInternalServerError, "internal_error", err.Error())
	}
}
