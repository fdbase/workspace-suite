package projects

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

const mobileSummaryMaxProjects = 10

func (p *Plugin) handleHTTPMobileSummary(ctx context.Context, req wireclient.HTTPInvokeParams) wireclient.HTTPInvokeResult {
	if strings.TrimSpace(req.Principal.UserID) == "" {
		return suitekit.HTTPError(http.StatusForbidden, "forbidden", ErrForbidden.Error())
	}
	if strings.TrimSpace(req.Principal.Role) != "" && !isRecognizedOrgRole(req.Principal.Role) && !req.Principal.IsPublicChannelPrincipal() {
		return suitekit.HTTPError(http.StatusForbidden, "forbidden", ErrForbidden.Error())
	}
	if len(req.Principal.Scopes) > 0 && !req.Principal.HasScope("space:read") && !req.Principal.HasScope("read") {
		return suitekit.HTTPError(http.StatusForbidden, "forbidden", ErrForbidden.Error())
	}

	spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
	spaceID := suitekit.ParseQueryParam(req.Query, "space_id")
	if spaceSlug != "" || spaceID != "" {
		if !principalCanReadRequestedSpace(req.Principal, spaceID, spaceSlug) {
			return suitekit.HTTPError(http.StatusForbidden, "forbidden", ErrForbidden.Error())
		}
	}

	all, err := p.store.ListProjects(ctx, spaceSlug)
	if err != nil {
		return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error())
	}

	visible := make([]Project, 0, len(all))
	activeCount := 0
	for i := range all {
		proj := &all[i]
		if spaceID != "" && strings.TrimSpace(proj.SpaceID) != spaceID {
			continue
		}
		if err := p.authorizeProject(ctx, req.Principal, proj, actionRead); err != nil {
			continue
		}
		visible = append(visible, *proj)
		if proj.Status == StatusActive {
			activeCount++
		}
	}

	sort.SliceStable(visible, func(i, j int) bool {
		ai := visible[i].Status == StatusActive
		aj := visible[j].Status == StatusActive
		if ai != aj {
			return ai
		}
		if !visible[i].UpdatedAt.Equal(visible[j].UpdatedAt) {
			return visible[i].UpdatedAt.After(visible[j].UpdatedAt)
		}
		return visible[i].Name < visible[j].Name
	})

	pendingMemories := 0
	activeMemoriesByProj := make(map[string]int, len(visible))
	for _, proj := range visible {
		mems, mErr := p.store.ListMemoriesFiltered(ctx, ListMemoriesFilter{
			ProjectID:      proj.ID,
			IncludeExpired: false,
		})
		if mErr != nil {
			continue
		}
		for _, m := range mems {
			switch m.Status {
			case MemoryStatusProposed:
				pendingMemories++
			case MemoryStatusActive:
				activeMemoriesByProj[proj.ID]++
			}
		}
	}

	schemaVersion := suitekit.ResolveToneIRSchemaVersion(req.Query)
	isV2 := schemaVersion == extsdk.ToneBlocksSchemaVersionV2
	safeSpaceSlug := suitekit.SanitizeToneIRText(spaceSlug, 64)
	routeBase := fmt.Sprintf("/api/v1/ext/routes/%s", p.cfg.Slug)

	metricsBlock := &suitekit.ToneIRBlock{
		ID:    "projects_metrics",
		Type:  "MetricStrip",
		Title: "协作项目概览",
		Binding: map[string]any{
			"metrics": []map[string]any{
				{"field_key": "fld_active_projects", "aggregate": "count", "label": "活跃项目"},
				{"field_key": "fld_total_projects", "aggregate": "count", "label": "可见项目"},
				{"field_key": "fld_pending_memories", "aggregate": "sum", "label": "待审记忆"},
			},
		},
		Items: []map[string]any{
			{"field_key": "fld_active_projects", "label": "活跃项目", "value": strconv.Itoa(activeCount)},
			{"field_key": "fld_total_projects", "label": "可见项目", "value": strconv.Itoa(len(visible))},
			{"field_key": "fld_pending_memories", "label": "待审记忆", "value": strconv.Itoa(pendingMemories)},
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
			FieldKeys:      []string{"fld_active_projects", "fld_total_projects", "fld_pending_memories"},
			RefreshSeconds: 60,
			CacheKey:       "workspace_projects_summary",
		}
	}

	children := []*suitekit.ToneIRBlock{metricsBlock}

	if len(visible) == 0 {
		children = append(children, &suitekit.ToneIRBlock{
			ID:    "projects_empty_state",
			Type:  "PropertyDrawer",
			Title: "暂无可见协作项目",
			Items: []map[string]any{
				{"field_key": "fld_empty_hint", "label": "当前状态", "value": "所选空间内还没有活跃或已加入的协作项目"},
				{"field_key": "fld_desktop_tip", "label": "完整操作", "value": "可在 Web 端或桌面端创建项目空间、关联资料与编排 AI 上下文包"},
			},
		})
	} else {
		limit := len(visible)
		if limit > mobileSummaryMaxProjects {
			limit = mobileSummaryMaxProjects
		}
		rows := make([][]any, 0, limit)
		for _, proj := range visible[:limit] {
			name := suitekit.SanitizeToneIRText(proj.Name, 80)
			if name == "" {
				name = suitekit.SanitizeToneIRText(proj.Slug, 48)
			}
			if name == "" {
				name = "未命名项目"
			}
			memSummary := fmt.Sprintf("v%d · %d 条记忆", proj.MemoryVersion, activeMemoriesByProj[proj.ID])
			rows = append(rows, []any{
				name,
				translateProjectStatus(proj.Status),
				translateProjectVisibility(proj.Visibility),
				memSummary,
			})
		}
		gridBlock := &suitekit.ToneIRBlock{
			ID:    "projects_active_grid",
			Type:  "DataGridBlock",
			Title: "活跃项目进度",
			Binding: map[string]any{
				"field_keys": []string{"fld_project_name", "fld_project_status", "fld_project_visibility", "fld_memory_summary"},
			},
			Columns: []suitekit.ToneIRColumn{
				{FieldKey: "fld_project_name", Label: "项目名称"},
				{FieldKey: "fld_project_status", Label: "状态"},
				{FieldKey: "fld_project_visibility", Label: "可见范围"},
				{FieldKey: "fld_memory_summary", Label: "受控记忆"},
			},
			Rows: rows,
		}
		if isV2 {
			gridBlock.DataQuery = &extsdk.ToneDataQuery{
				Source: routeBase + "/projects",
				Method: "GET",
				Params: map[string]any{
					"space_slug": safeSpaceSlug,
				},
				FieldKeys:      []string{"fld_project_name", "fld_project_status", "fld_project_visibility", "fld_memory_summary"},
				RefreshSeconds: 60,
				CacheKey:       "workspace_projects_list",
			}
		}
		children = append(children, gridBlock)
	}

	refreshTarget := routeBase + "/mobile/summary"
	actionBlock := &suitekit.ToneIRBlock{
		ID:    "projects_refresh_action",
		Type:  "RunAgentButton",
		Title: "刷新项目摘要",
		Action: map[string]any{
			"target": refreshTarget,
			"params": map[string]any{
				"space_slug": safeSpaceSlug,
			},
		},
	}
	if isV2 {
		actionBlock.ActionSubmit = &extsdk.ToneActionSubmit{
			Target:        routeBase + "/projects",
			Method:        "POST",
			PayloadFields: []string{"fld_project_name", "fld_project_status"},
			StaticPayload: map[string]any{
				"space_slug": safeSpaceSlug,
			},
			RefreshQueries: []string{"workspace_projects_summary", "workspace_projects_list"},
		}
	}
	children = append(children, actionBlock)

	desc := "展示当前权限范围内活跃协作项目、受控项目记忆与待审状态。"
	return suitekit.ToneIRResponse(suitekit.ToneIRDocument{
		SchemaVersion: schemaVersion,
		Title:         "协作项目",
		Description:   desc,
		Root: &suitekit.ToneIRBlock{
			ID:          "workspace_projects_mobile_summary",
			Type:        "AppPage",
			Title:       "协作项目摘要",
			Description: desc,
			Children:    children,
		},
	})
}

func principalCanReadRequestedSpace(principal extsdk.Principal, spaceID, spaceSlug string) bool {
	if principal.IsPublicChannelPrincipal() {
		if rawID, ok := principal.Attr("public_space_id"); ok && rawID != nil {
			pubSpaceID := strings.TrimSpace(fmt.Sprint(rawID))
			if pubSpaceID != "" && spaceID != "" && pubSpaceID != spaceID {
				return false
			}
		}
		if ps := strings.TrimSpace(principal.SpaceSlug); ps != "" && spaceSlug != "" && ps != spaceSlug {
			return false
		}
		if len(principal.SpaceRoles) > 0 {
			perm, ok := resolveSpaceRole(principal, spaceID, spaceSlug)
			return ok && spacePermAllowsRead(perm)
		}
		return (spaceSlug != "" && strings.TrimSpace(principal.SpaceSlug) == spaceSlug) ||
			(spaceID != "" && principal.SpaceRoles == nil)
	}
	return principalHasSpaceRead(principal, spaceID, spaceSlug)
}

func translateProjectStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusActive:
		return "进行中"
	case StatusPaused:
		return "已暂停"
	case StatusArchived:
		return "已归档"
	default:
		return "进行中"
	}
}

func translateProjectVisibility(vis string) string {
	switch strings.ToLower(strings.TrimSpace(vis)) {
	case VisibilityPrivate:
		return "私有成员"
	default:
		return "空间可见"
	}
}
