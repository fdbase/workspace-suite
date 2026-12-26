package meetings

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const mobileSummaryMaxMeetings = 10

func (p *Plugin) handleHTTPMobileSummary(ctx context.Context, req wireclient.HTTPInvokeParams) wireclient.HTTPInvokeResult {
	spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
	spaceID := suitekit.ParseQueryParam(req.Query, "space_id")
	if spaceSlug != "" || spaceID != "" {
		if err := authorizeAccess(req.Principal, req.Principal.OrgID, spaceID, spaceSlug, accessRead); err != nil {
			return mapMeetingErr(err)
		}
	} else if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessRead); err != nil {
		return mapMeetingErr(err)
	}

	mts, err := p.store.ListMeetings(ctx, ListMeetingsFilter{
		OrgID:     req.Principal.OrgID,
		SpaceSlug: spaceSlug,
	})
	if err != nil {
		return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error())
	}

	readable := filterReadableMeetings(req.Principal, mts)
	if spaceID != "" {
		filtered := make([]Meeting, 0, len(readable))
		for _, m := range readable {
			if strings.TrimSpace(m.SpaceID) == spaceID {
				filtered = append(filtered, m)
			}
		}
		readable = filtered
	}

	sort.SliceStable(readable, func(i, j int) bool {
		if !readable[i].UpdatedAt.Equal(readable[j].UpdatedAt) {
			return readable[i].UpdatedAt.After(readable[j].UpdatedAt)
		}
		return readable[i].Title < readable[j].Title
	})

	pendingNotes := 0
	openActions := 0
	for _, m := range readable {
		if m.Status == StatusUploaded || m.Status == StatusTranscribing || m.Status == StatusAnalyzing || m.Status == StatusAudioOnly {
			pendingNotes++
		}
		for _, ai := range m.ActionItems {
			if !ai.Done && !strings.EqualFold(strings.TrimSpace(ai.Status), "done") {
				openActions++
			}
		}
	}

	schemaVersion := suitekit.ResolveToneIRSchemaVersion(req.Query)
	isV2 := schemaVersion == extsdk.ToneBlocksSchemaVersionV2
	safeSpaceSlug := suitekit.SanitizeToneIRText(spaceSlug, 64)
	routeBase := fmt.Sprintf("/api/v1/ext/routes/%s", p.cfg.Slug)

	metricsBlock := &suitekit.ToneIRBlock{
		ID:    "meetings_metrics",
		Type:  "MetricStrip",
		Title: "会议与纪要概览",
		Binding: map[string]any{
			"metrics": []map[string]any{
				{"field_key": "fld_meeting_count", "aggregate": "count", "label": "近期会议"},
				{"field_key": "fld_pending_notes", "aggregate": "count", "label": "待处理纪要"},
				{"field_key": "fld_open_actions", "aggregate": "sum", "label": "待办行动项"},
			},
		},
		Items: []map[string]any{
			{"field_key": "fld_meeting_count", "label": "近期会议", "value": strconv.Itoa(len(readable))},
			{"field_key": "fld_pending_notes", "label": "待处理纪要", "value": strconv.Itoa(pendingNotes)},
			{"field_key": "fld_open_actions", "label": "待办行动项", "value": strconv.Itoa(openActions)},
		},
	}
	if isV2 {
		metricsBlock.DataQuery = &extsdk.ToneDataQuery{
			Source: routeBase + "/mobile/summary",
			Method: "GET",
			Params: map[string]any{
				"schema":     "v2",
				"space_slug": safeSpaceSlug,
			},
			FieldKeys:      []string{"fld_meeting_count", "fld_pending_notes", "fld_open_actions"},
			RefreshSeconds: 60,
			CacheKey:       "workspace_meetings_summary",
		}
	}

	children := []*suitekit.ToneIRBlock{metricsBlock}

	if len(readable) == 0 {
		children = append(children, &suitekit.ToneIRBlock{
			ID:    "meetings_empty_state",
			Type:  "PropertyDrawer",
			Title: "暂无会议纪要记录",
			Items: []map[string]any{
				{"field_key": "fld_empty_hint", "label": "当前状态", "value": "当前权限范围内尚未录入任何会议或转写记录"},
				{"field_key": "fld_desktop_tip", "label": "完整操作", "value": "可在桌面端或 Web 端上传录音、导入字幕并生成结构化纪要"},
			},
		})
	} else {
		limit := len(readable)
		if limit > mobileSummaryMaxMeetings {
			limit = mobileSummaryMaxMeetings
		}
		rows := make([][]any, 0, limit)
		for _, m := range readable[:limit] {
			title := suitekit.SanitizeToneIRText(m.Title, 80)
			if title == "" {
				title = "未命名会议"
			}
			openCount := 0
			for _, ai := range m.ActionItems {
				if !ai.Done && !strings.EqualFold(strings.TrimSpace(ai.Status), "done") {
					openCount++
				}
			}
			actionSummary := "无待办"
			if openCount > 0 {
				actionSummary = fmt.Sprintf("%d 项待办", openCount)
			}
			rows = append(rows, []any{
				title,
				translateMeetingStatus(m.Status),
				actionSummary,
				m.UpdatedAt.UTC().Format("01-02 15:04"),
			})
		}
		gridBlock := &suitekit.ToneIRBlock{
			ID:    "meetings_recent_grid",
			Type:  "DataGridBlock",
			Title: "最近会议与待处理纪要",
			Binding: map[string]any{
				"field_keys": []string{"fld_meeting_title", "fld_meeting_status", "fld_open_actions", "fld_meeting_time"},
			},
			Columns: []suitekit.ToneIRColumn{
				{FieldKey: "fld_meeting_title", Label: "会议主题"},
				{FieldKey: "fld_meeting_status", Label: "纪要状态"},
				{FieldKey: "fld_open_actions", Label: "待办行动项"},
				{FieldKey: "fld_meeting_time", Label: "更新时间 (UTC)"},
			},
			Rows: rows,
		}
		if isV2 {
			gridBlock.DataQuery = &extsdk.ToneDataQuery{
				Source: routeBase + "/meetings",
				Method: "GET",
				Params: map[string]any{
					"space_slug": safeSpaceSlug,
				},
				FieldKeys:      []string{"fld_meeting_title", "fld_meeting_status", "fld_open_actions", "fld_meeting_time"},
				RefreshSeconds: 60,
				CacheKey:       "workspace_meetings_list",
			}
		}
		children = append(children, gridBlock)
	}

	refreshTarget := routeBase + "/mobile/summary"
	actionBlock := &suitekit.ToneIRBlock{
		ID:    "meetings_refresh_action",
		Type:  "RunAgentButton",
		Title: "刷新会议摘要",
		Action: map[string]any{
			"target": refreshTarget,
			"params": map[string]any{
				"space_slug": safeSpaceSlug,
			},
		},
	}
	if isV2 {
		actionBlock.ActionSubmit = &extsdk.ToneActionSubmit{
			Target:        routeBase + "/meetings",
			Method:        "POST",
			PayloadFields: []string{"fld_meeting_title"},
			StaticPayload: map[string]any{
				"space_slug": safeSpaceSlug,
			},
			RefreshQueries: []string{"workspace_meetings_summary", "workspace_meetings_list"},
		}
	}
	children = append(children, actionBlock)

	desc := "展示当前权限范围内最近会议、待处理纪要与待办行动项汇总。"
	return suitekit.ToneIRResponse(suitekit.ToneIRDocument{
		SchemaVersion: schemaVersion,
		Title:         "协作会议",
		Description:   desc,
		Root: &suitekit.ToneIRBlock{
			ID:          "workspace_meetings_mobile_summary",
			Type:        "AppPage",
			Title:       "协作会议摘要",
			Description: desc,
			Children:    children,
		},
	})
}

func translateMeetingStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusReady:
		return "纪要已就绪"
	case StatusUploaded:
		return "待转写"
	case StatusTranscribing:
		return "转写中"
	case StatusAnalyzing:
		return "整理中"
	case StatusAudioOnly:
		return "仅录音"
	case StatusFailed:
		return "处理失败"
	default:
		return "待处理"
	}
}
