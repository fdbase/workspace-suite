package calendar

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const mobileSummaryMaxEvents = 10

func (p *Plugin) handleHTTPMobileSummary(ctx context.Context, req wireclient.HTTPInvokeParams) wireclient.HTTPInvokeResult {
	spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
	spaceID := suitekit.ParseQueryParam(req.Query, "space_id")
	scope, err := buildReadScope(req.Principal, spaceID, spaceSlug, nil)
	if err != nil {
		return mapCalendarStoreErr(err)
	}

	tzParam := suitekit.ParseQueryParam(req.Query, "timezone")
	loc, tzName, err := ValidateTimezone(tzParam)
	if err != nil {
		return mapCalendarStoreErr(err)
	}

	cals, err := p.store.ListCalendars(ctx, CalendarFilter{
		OrgID:         scope.OrgID,
		SpaceSlug:     scope.SpaceSlug,
		SpaceID:       scope.SpaceID,
		SpaceSlugs:    scope.SpaceSlugs,
		SpaceIDs:      scope.SpaceIDs,
		FilterPrivate: scope.FilterPrivate,
		ViewerUserID:  scope.ViewerUserID,
		ViewerIsAdmin: scope.ViewerIsAdmin,
	})
	if err != nil {
		return mapCalendarStoreErr(err)
	}

	nowLocal := time.Now().In(loc)
	todayStart := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	todayEnd := todayStart.Add(24 * time.Hour)
	windowEnd := todayStart.Add(7 * 24 * time.Hour)

	fromUTC := todayStart.UTC()
	toUTC := windowEnd.UTC()
	occs, err := p.store.ListOccurrences(ctx, EventFilter{
		OrgID:         scope.OrgID,
		SpaceSlug:     scope.SpaceSlug,
		SpaceID:       scope.SpaceID,
		SpaceSlugs:    scope.SpaceSlugs,
		SpaceIDs:      scope.SpaceIDs,
		FromUTC:       &fromUTC,
		ToUTC:         &toUTC,
		Timezone:      tzName,
		FilterPrivate: scope.FilterPrivate,
		ViewerUserID:  scope.ViewerUserID,
		ViewerIsAdmin: scope.ViewerIsAdmin,
	})
	if err != nil {
		return mapCalendarStoreErr(err)
	}

	sort.SliceStable(occs, func(i, j int) bool {
		if !occs[i].StartUTC.Equal(occs[j].StartUTC) {
			return occs[i].StartUTC.Before(occs[j].StartUTC)
		}
		return occs[i].Title < occs[j].Title
	})

	todayCount := 0
	for _, occ := range occs {
		startLocal := occ.StartUTC.In(loc)
		endLocal := occ.EndUTC.In(loc)
		if startLocal.Before(todayEnd) && (endLocal.After(todayStart) || startLocal.Equal(todayStart)) {
			todayCount++
		}
	}

	schemaVersion := suitekit.ResolveToneIRSchemaVersion(req.Query)
	isV2 := schemaVersion == extsdk.ToneBlocksSchemaVersionV2

	calNameByID := make(map[string]string, len(cals))
	for _, c := range cals {
		calNameByID[c.ID] = suitekit.SanitizeToneIRText(c.Name, 48)
	}

	safeSpaceSlug := suitekit.SanitizeToneIRText(spaceSlug, 64)
	safeTZ := suitekit.SanitizeToneIRText(tzName, 64)
	routeBase := fmt.Sprintf("/api/v1/ext/routes/%s", p.cfg.Slug)

	metricsBlock := &suitekit.ToneIRBlock{
		ID:    "calendar_metrics",
		Type:  "MetricStrip",
		Title: "日程概览",
		Binding: map[string]any{
			"metrics": []map[string]any{
				{"field_key": "fld_today_events", "aggregate": "count", "label": "今日日程"},
				{"field_key": "fld_upcoming_events", "aggregate": "count", "label": "未来 7 天"},
				{"field_key": "fld_calendar_count", "aggregate": "count", "label": "可见日历"},
			},
		},
		Items: []map[string]any{
			{"field_key": "fld_today_events", "label": "今日日程", "value": strconv.Itoa(todayCount)},
			{"field_key": "fld_upcoming_events", "label": "未来 7 天", "value": strconv.Itoa(len(occs))},
			{"field_key": "fld_calendar_count", "label": "可见日历", "value": strconv.Itoa(len(cals))},
		},
	}
	if isV2 {
		metricsBlock.DataQuery = &extsdk.ToneDataQuery{
			Source: routeBase + "/mobile/summary",
			Method: "GET",
			Params: map[string]any{
				"schema":     "v2",
				"space_slug": safeSpaceSlug,
				"timezone":   safeTZ,
			},
			FieldKeys:      []string{"fld_today_events", "fld_upcoming_events", "fld_calendar_count"},
			RefreshSeconds: 60,
			CacheKey:       "workspace_calendar_summary",
		}
	}

	children := []*suitekit.ToneIRBlock{metricsBlock}

	if len(occs) == 0 {
		children = append(children, &suitekit.ToneIRBlock{
			ID:    "calendar_empty_state",
			Type:  "PropertyDrawer",
			Title: "未来 7 天暂无日程安排",
			Items: []map[string]any{
				{"field_key": "fld_empty_hint", "label": "当前状态", "value": "所选空间内近期没有待参加的日程事件"},
				{"field_key": "fld_timezone", "label": "当前时区", "value": safeTZ},
				{"field_key": "fld_desktop_tip", "label": "完整操作", "value": "可在 Web 端或桌面端创建日程、管理循环事件与导出 ICS"},
			},
		})
	} else {
		limit := len(occs)
		if limit > mobileSummaryMaxEvents {
			limit = mobileSummaryMaxEvents
		}
		rows := make([][]any, 0, limit)
		for _, occ := range occs[:limit] {
			title := suitekit.SanitizeToneIRText(occ.Title, 80)
			if title == "" {
				title = "未命名日程"
			}
			timeLabel := formatOccurrenceTime(occ, loc)
			locText := suitekit.SanitizeToneIRText(occ.Location, 60)
			if locText == "" {
				if cn := calNameByID[occ.CalendarID]; cn != "" {
					locText = cn
				} else {
					locText = "线上 / 未填写"
				}
			}
			statusLabel := translateCalendarStatus(occ.Status)
			rows = append(rows, []any{title, timeLabel, locText, statusLabel})
		}
		gridBlock := &suitekit.ToneIRBlock{
			ID:    "calendar_upcoming_grid",
			Type:  "DataGridBlock",
			Title: "今日与近期日程",
			Binding: map[string]any{
				"field_keys": []string{"fld_event_title", "fld_event_time", "fld_event_location", "fld_event_status"},
			},
			Columns: []suitekit.ToneIRColumn{
				{FieldKey: "fld_event_title", Label: "日程主题"},
				{FieldKey: "fld_event_time", Label: "时间"},
				{FieldKey: "fld_event_location", Label: "地点 / 日历"},
				{FieldKey: "fld_event_status", Label: "状态"},
			},
			Rows: rows,
		}
		if isV2 {
			gridBlock.DataQuery = &extsdk.ToneDataQuery{
				Source: routeBase + "/events",
				Method: "GET",
				Params: map[string]any{
					"space_slug": safeSpaceSlug,
					"timezone":   safeTZ,
				},
				FieldKeys:      []string{"fld_event_title", "fld_event_time", "fld_event_location", "fld_event_status"},
				RefreshSeconds: 60,
				CacheKey:       "workspace_calendar_events",
			}
		}
		children = append(children, gridBlock)
	}

	refreshTarget := routeBase + "/mobile/summary"
	actionBlock := &suitekit.ToneIRBlock{
		ID:    "calendar_refresh_action",
		Type:  "RunAgentButton",
		Title: "刷新日程摘要",
		Action: map[string]any{
			"target": refreshTarget,
			"params": map[string]any{
				"space_slug": safeSpaceSlug,
				"timezone":   safeTZ,
			},
		},
	}
	if isV2 {
		actionBlock.ActionSubmit = &extsdk.ToneActionSubmit{
			Target:        routeBase + "/events",
			Method:        "POST",
			PayloadFields: []string{"fld_event_title", "fld_event_time", "fld_event_location"},
			StaticPayload: map[string]any{
				"space_slug": safeSpaceSlug,
				"timezone":   safeTZ,
			},
			RefreshQueries: []string{"workspace_calendar_summary", "workspace_calendar_events"},
		}
	}
	children = append(children, actionBlock)

	desc := fmt.Sprintf("展示当前权限范围内今日与未来 7 天日程（时区：%s）。", safeTZ)
	return suitekit.ToneIRResponse(suitekit.ToneIRDocument{
		SchemaVersion: schemaVersion,
		Title:         "协作日历",
		Description:   desc,
		Root: &suitekit.ToneIRBlock{
			ID:          "workspace_calendar_mobile_summary",
			Type:        "AppPage",
			Title:       "协作日历摘要",
			Description: desc,
			Children:    children,
		},
	})
}

func formatOccurrenceTime(occ EventOccurrence, loc *time.Location) string {
	if occ.IsAllDay {
		if d := strings.TrimSpace(occ.StartDate); d != "" {
			return suitekit.SanitizeToneIRText(d+" 全天", 40)
		}
		return occ.StartUTC.In(loc).Format("01-02") + " 全天"
	}
	start := occ.StartUTC.In(loc)
	end := occ.EndUTC.In(loc)
	if start.Format("2006-01-02") == end.Format("2006-01-02") {
		return fmt.Sprintf("%s %s-%s", start.Format("01-02"), start.Format("15:04"), end.Format("15:04"))
	}
	return fmt.Sprintf("%s - %s", start.Format("01-02 15:04"), end.Format("01-02 15:04"))
}

func translateCalendarStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusConfirmed:
		return "已确认"
	case StatusTentative:
		return "待定"
	case StatusCancelled:
		return "已取消"
	default:
		return "已确认"
	}
}
