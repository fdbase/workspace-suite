package hubchat

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const mobileSummaryMaxChannels = 10

func (p *Plugin) handleHTTPMobileSummary(ctx context.Context, req wireclient.HTTPInvokeParams) wireclient.HTTPInvokeResult {
	spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
	spaceID := suitekit.ParseQueryParam(req.Query, "space_id")
	if spaceSlug != "" || spaceID != "" {
		if err := authorizeSpace(req.Principal, spaceID, spaceSlug, false); err != nil {
			return mapHubErr(err)
		}
	}

	all, err := p.store.ListConversations(ctx, spaceSlug)
	if err != nil {
		return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error())
	}

	visible := make([]Conversation, 0, len(all))
	allowedIDs := make(map[string]bool, len(all))
	agentRoomCount := 0
	for i := range all {
		c := &all[i]
		if spaceID != "" && strings.TrimSpace(c.SpaceID) != spaceID {
			continue
		}
		if err := p.authorizeConversation(ctx, req.Principal, c); err != nil {
			continue
		}
		visible = append(visible, *c)
		allowedIDs[c.ID] = true
		if c.Kind == "panel" || c.Kind == "war_room" {
			agentRoomCount++
		}
	}

	unreadByConv := make(map[string]int64, len(visible))
	var totalUnread int64
	if !req.Principal.IsPublicChannelPrincipal() {
		if summary, uErr := p.store.UnreadSummary(ctx, req.Principal.OrgID, req.Principal.UserID, spaceSlug); uErr == nil && summary != nil {
			for _, it := range summary.Conversations {
				if allowedIDs[it.ConversationID] {
					unreadByConv[it.ConversationID] = it.UnreadCount
					totalUnread += it.UnreadCount
				}
			}
		}
	}

	sort.SliceStable(visible, func(i, j int) bool {
		if visible[i].Pinned != visible[j].Pinned {
			return visible[i].Pinned
		}
		ti := conversationActivityTime(visible[i])
		tj := conversationActivityTime(visible[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return visible[i].Title < visible[j].Title
	})

	schemaVersion := suitekit.ResolveToneIRSchemaVersion(req.Query)
	isV2 := schemaVersion == extsdk.ToneBlocksSchemaVersionV2
	safeSpaceSlug := suitekit.SanitizeToneIRText(spaceSlug, 64)
	routeBase := fmt.Sprintf("/api/v1/ext/routes/%s", p.cfg.Slug)

	metricsBlock := &suitekit.ToneIRBlock{
		ID:    "hub_chat_metrics",
		Type:  "MetricStrip",
		Title: "协作频道概览",
		Binding: map[string]any{
			"metrics": []map[string]any{
				{"field_key": "fld_channel_count", "aggregate": "count", "label": "可见频道"},
				{"field_key": "fld_unread_count", "aggregate": "sum", "label": "未读消息"},
				{"field_key": "fld_agent_room_count", "aggregate": "count", "label": "多 Agent 编排室"},
			},
		},
		Items: []map[string]any{
			{"field_key": "fld_channel_count", "label": "可见频道", "value": strconv.Itoa(len(visible))},
			{"field_key": "fld_unread_count", "label": "未读消息", "value": strconv.FormatInt(totalUnread, 10)},
			{"field_key": "fld_agent_room_count", "label": "多 Agent 编排室", "value": strconv.Itoa(agentRoomCount)},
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
			FieldKeys:      []string{"fld_channel_count", "fld_unread_count", "fld_agent_room_count"},
			RefreshSeconds: 30,
			CacheKey:       "workspace_hub_chat_summary",
		}
	}

	children := []*suitekit.ToneIRBlock{metricsBlock}

	if len(visible) == 0 {
		children = append(children, &suitekit.ToneIRBlock{
			ID:    "hub_chat_empty_state",
			Type:  "PropertyDrawer",
			Title: "当前暂无活跃频道",
			Items: []map[string]any{
				{"field_key": "fld_empty_hint", "label": "当前状态", "value": "所选空间内还没有可访问的协作频道或编排室"},
				{"field_key": "fld_desktop_tip", "label": "完整操作", "value": "可在 Web 端或桌面端创建团队频道、私聊会话与多 Agent 编排室"},
			},
		})
	} else {
		limit := len(visible)
		if limit > mobileSummaryMaxChannels {
			limit = mobileSummaryMaxChannels
		}
		rows := make([][]any, 0, limit)
		for _, c := range visible[:limit] {
			title := suitekit.SanitizeToneIRText(c.Title, 80)
			if title == "" {
				title = suitekit.SanitizeToneIRText(c.Slug, 48)
			}
			if title == "" {
				title = "未命名频道"
			}
			kindLabel := translateConversationKind(c.Kind)
			unread := unreadByConv[c.ID]
			unreadLabel := "已读"
			if unread > 0 {
				unreadLabel = fmt.Sprintf("%d 条未读", unread)
			}
			updated := conversationActivityTime(c).UTC().Format("01-02 15:04")
			rows = append(rows, []any{title, kindLabel, unreadLabel, updated})
		}
		gridBlock := &suitekit.ToneIRBlock{
			ID:    "hub_chat_recent_grid",
			Type:  "DataGridBlock",
			Title: "近期活跃频道",
			Binding: map[string]any{
				"field_keys": []string{"fld_channel_title", "fld_channel_kind", "fld_unread_status", "fld_channel_updated"},
			},
			Columns: []suitekit.ToneIRColumn{
				{FieldKey: "fld_channel_title", Label: "频道 / 会话"},
				{FieldKey: "fld_channel_kind", Label: "类型"},
				{FieldKey: "fld_unread_status", Label: "未读"},
				{FieldKey: "fld_channel_updated", Label: "最近活跃 (UTC)"},
			},
			Rows: rows,
		}
		if isV2 {
			gridBlock.DataQuery = &extsdk.ToneDataQuery{
				Source: routeBase + "/conversations",
				Method: "GET",
				Params: map[string]any{
					"space_slug": safeSpaceSlug,
				},
				FieldKeys:      []string{"fld_channel_title", "fld_channel_kind", "fld_unread_status", "fld_channel_updated"},
				RefreshSeconds: 30,
				CacheKey:       "workspace_hub_chat_conversations",
			}
		}
		children = append(children, gridBlock)
	}

	refreshTarget := routeBase + "/mobile/summary"
	actionBlock := &suitekit.ToneIRBlock{
		ID:    "hub_chat_refresh_action",
		Type:  "RunAgentButton",
		Title: "刷新频道摘要",
		Action: map[string]any{
			"target": refreshTarget,
			"params": map[string]any{
				"space_slug": safeSpaceSlug,
			},
		},
	}
	if isV2 {
		actionBlock.ActionSubmit = &extsdk.ToneActionSubmit{
			Target:        routeBase + "/conversations",
			Method:        "POST",
			PayloadFields: []string{"fld_channel_title", "fld_channel_kind"},
			StaticPayload: map[string]any{
				"space_slug": safeSpaceSlug,
			},
			RefreshQueries: []string{"workspace_hub_chat_summary", "workspace_hub_chat_conversations"},
		}
	}
	children = append(children, actionBlock)

	desc := "展示当前权限范围内可见频道、未读动态与多 Agent 编排室摘要。"
	return suitekit.ToneIRResponse(suitekit.ToneIRDocument{
		SchemaVersion: schemaVersion,
		Title:         "协作频道与编排室",
		Description:   desc,
		Root: &suitekit.ToneIRBlock{
			ID:          "workspace_hub_chat_mobile_summary",
			Type:        "AppPage",
			Title:       "协作频道摘要",
			Description: desc,
			Children:    children,
		},
	})
}

func conversationActivityTime(c Conversation) time.Time {
	if c.LastMessageAt != nil && !c.LastMessageAt.IsZero() {
		return c.LastMessageAt.UTC()
	}
	if !c.UpdatedAt.IsZero() {
		return c.UpdatedAt.UTC()
	}
	return c.CreatedAt.UTC()
}

func translateConversationKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "channel":
		return "协作频道"
	case "dm":
		return "私聊"
	case "group":
		return "群聊"
	case "panel":
		return "专家圆桌"
	case "war_room":
		return "作战室"
	default:
		return "会话"
	}
}
