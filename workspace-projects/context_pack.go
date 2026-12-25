package projects

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	// WireMethodContextBuild is the primary ext/wire v2 callback method for fdb.context.provider.
	WireMethodContextBuild = "context.build"
	// WireMethodContextProvide is an accepted alias for fdb.context.provider callbacks.
	WireMethodContextProvide = "context.provide"
)

// AssembleContextPackInput configures deterministic 7-section Context Pack IR assembly.
type AssembleContextPackInput struct {
	ProjectID         string           `json:"project_id"`
	Query             string           `json:"query,omitempty"`
	BudgetTokens      int              `json:"budget_tokens,omitempty"`
	L1Invariants      []string         `json:"l1_invariants,omitempty"`
	WorkItemInterface string           `json:"work_item_interface,omitempty"`
	Principal         extsdk.Principal `json:"-"`
}

// ContextSectionItem is a single cited, authority- and freshness-tagged entry inside a ContextSection.
type ContextSectionItem struct {
	ID          string `json:"id,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	Citation    string `json:"citation"`
	Authority   string `json:"authority"` // human | agent | inferred
	Freshness   string `json:"freshness"` // fresh | stale | unknown
	StaleReason string `json:"stale_reason,omitempty"`
	SourceRev   string `json:"source_rev,omitempty"`
	Pinned      bool   `json:"pinned,omitempty"`
	Compressed  bool   `json:"compressed,omitempty"`
	Tokens      int    `json:"tokens"`
}

// ContextSection represents one of the 7 canonical sections of a Context Pack IR.
type ContextSection struct {
	Key             string               `json:"key"`
	Title           string               `json:"title"`
	Weight          float64              `json:"weight"`
	AllocatedTokens int                  `json:"allocated_tokens"`
	Tokens          int                  `json:"tokens"`
	CompressedCount int                  `json:"compressed_count,omitempty"`
	DroppedCount    int                  `json:"dropped_count,omitempty"`
	Items           []ContextSectionItem `json:"items"`
}

// ContextManifest records reproducible provenance and budget accounting for a ContextPack.
type ContextManifest struct {
	ProjectID       string            `json:"project_id"`
	SpaceID         string            `json:"space_id,omitempty"`
	SpaceSlug       string            `json:"space_slug,omitempty"`
	MemoryVersion   int               `json:"memory_version"`
	QueryHash       string            `json:"query_hash"`
	PackHash        string            `json:"pack_hash"`
	BudgetTokens    int               `json:"budget_tokens"`
	UsedTokens      int               `json:"used_tokens"`
	L1Tokens        int               `json:"l1_tokens"`
	SourceRevisions map[string]string `json:"source_revisions"`
}

// ContextPack is the canonical 7-section Context Pack IR delivered to Agent harnesses and preview UIs,
// while also exposing flattened extsdk.ContextItem entries for wire compatibility.
type ContextPack struct {
	ProjectID     string               `json:"project_id"`
	ProjectURI    string               `json:"project_uri"`
	MemoryVersion int                  `json:"memory_version"`
	BudgetTokens  int                  `json:"budget_tokens"`
	UsedTokens    int                  `json:"used_tokens"`
	TotalTokens   int                  `json:"total_tokens"`
	Manifest      ContextManifest      `json:"manifest"`
	L1Invariants  []string             `json:"l1_invariants"`
	Sections      []ContextSection     `json:"sections"`
	Items         []extsdk.ContextItem `json:"items"`
}

var sectionTitles = map[string]string{
	SectionBrief:       "Project Brief",
	SectionDecisions:   "Decisions & Lessons",
	SectionConstraints: "Constraints & Stakeholders",
	SectionGlossary:    "Glossary & Facts",
	SectionSources:     "Source Evidence",
	SectionSessions:    "Recent Session Summaries",
	SectionTasks:       "Open Questions & Work Items",
}

// EstimateTokens computes a conservative UTF-8-aware token estimate for mixed ASCII/English and CJK text.
func EstimateTokens(text string) int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	var cjkCount, otherBytes int
	for _, r := range trimmed {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			cjkCount++
		} else {
			n := utf8.RuneLen(r)
			if n < 1 {
				n = 1
			}
			otherBytes += n
		}
	}
	return calcEstimateTokens(cjkCount, otherBytes)
}

func calcEstimateTokens(cjkCount, otherBytes int) int {
	tokens := (cjkCount*3+3)/4 + (otherBytes+3)/4
	if tokens < 1 {
		return 1
	}
	return tokens
}

// TruncateToTokens truncates text along valid UTF-8 rune boundaries so EstimateTokens(result) <= maxTokens.
func TruncateToTokens(text string, maxTokens int) string {
	if maxTokens <= 0 || text == "" {
		return ""
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}

	const ellipsis = "…"
	const ellipsisBytes = len(ellipsis)

	var (
		cjkCount          int
		otherBytes        int
		bestNoEllipsisEnd int
		bestEllipsisEnd   int
		hasInvalidUTF8    bool
	)

	sliceOut := func(end int) string {
		if end == 0 {
			return ""
		}
		sub := trimmed[:end]
		if hasInvalidUTF8 {
			return string([]rune(sub))
		}
		return sub
	}

	for i := 0; i < len(trimmed); {
		b := trimmed[i]
		var sz int
		var isSpace bool
		if b < utf8.RuneSelf {
			sz = 1
			otherBytes++
			isSpace = b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
		} else {
			var r rune
			r, sz = utf8.DecodeRuneInString(trimmed[i:])
			if r == utf8.RuneError && sz == 1 {
				hasInvalidUTF8 = true
			}
			isSpace = unicode.IsSpace(r)
			if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
				cjkCount++
			} else {
				n := utf8.RuneLen(r)
				if n < 1 {
					n = 1
				}
				otherBytes += n
			}
		}

		next := i + sz
		if !isSpace {
			toks := calcEstimateTokens(cjkCount, otherBytes)
			if toks > maxTokens {
				if maxTokens <= 2 {
					return sliceOut(bestNoEllipsisEnd)
				}
				if bestEllipsisEnd == 0 {
					return ""
				}
				return sliceOut(bestEllipsisEnd) + ellipsis
			}
			bestNoEllipsisEnd = next
			if maxTokens > 2 && calcEstimateTokens(cjkCount, otherBytes+ellipsisBytes) <= maxTokens {
				bestEllipsisEnd = next
			}
		} else if maxTokens <= 2 && bestNoEllipsisEnd > 0 {
			bestNoEllipsisEnd = next
		}
		i = next
	}
	return trimmed
}

func estimateSectionItemTokens(item ContextSectionItem) int {
	t := EstimateTokens(item.Title) + EstimateTokens(item.Content)
	if t < 1 && (strings.TrimSpace(item.Title) != "" || strings.TrimSpace(item.Content) != "") {
		return 1
	}
	return t
}

// BuildContextPack is a convenience wrapper around AssembleContextPack for simple callers.
func (p *Plugin) BuildContextPack(ctx context.Context, principal extsdk.Principal, projectID string, budgetTokens int) (*ContextPack, error) {
	return p.AssembleContextPack(ctx, AssembleContextPackInput{
		ProjectID:    projectID,
		BudgetTokens: budgetTokens,
		Principal:    principal,
	})
}

// AssembleContextPack builds the canonical, deterministic, budget-bounded 7-section Context Pack IR:
//   1. brief
//   2. decisions (decision, lesson)
//   3. constraints (constraint, stakeholder)
//   4. glossary (glossary, fact)
//   5. sources (ACL-filtered fdb:///https:// links + optional EvidenceFetcher)
//   6. sessions (optional SessionSummaryFetcher bounded by recency_days)
//   7. tasks (open_question memories, task-relation links, and L2-07 polymorphic work_item via ext-pm)
func (p *Plugin) AssembleContextPack(ctx context.Context, in AssembleContextPackInput) (*ContextPack, error) {
	proj, err := p.store.GetProject(ctx, strings.TrimSpace(in.ProjectID))
	if err != nil {
		return nil, err
	}
	if err := p.authorizeProject(ctx, in.Principal, proj, actionRead); err != nil {
		return nil, err
	}

	policy := ParseContextPolicy(proj.ContextPolicy)
	budget := in.BudgetTokens
	if budget <= 0 {
		budget = policy.BudgetTokens
	}
	if budget <= 0 {
		budget = DefaultContextBudget
	}

	// Preserve L1 safety & approval invariants verbatim (never compressed or evicted).
	l1Invariants := make([]string, 0, len(in.L1Invariants))
	l1Tokens := 0
	for _, inv := range in.L1Invariants {
		clean := strings.TrimSpace(inv)
		if clean == "" {
			continue
		}
		l1Invariants = append(l1Invariants, clean)
		l1Tokens += EstimateTokens(clean)
	}

	// Fetch active, non-expired memories only.
	memories, err := p.store.ListMemoriesFiltered(ctx, ListMemoriesFilter{
		ProjectID:      proj.ID,
		Status:         MemoryStatusActive,
		IncludeExpired: false,
	})
	if err != nil {
		return nil, err
	}

	// Fetch mounted project links and enforce per-source ACL filtering.
	rawLinks, err := p.store.ListLinks(ctx, proj.ID)
	if err != nil {
		return nil, err
	}
	links := p.filterLinksForPrincipal(ctx, in.Principal, proj, rawLinks)

	sourceRevisions := make(map[string]string)

	// Initialize the 7 canonical sections.
	sectionMap := make(map[string]*ContextSection, len(OrderedContextSections))
	sections := make([]ContextSection, len(OrderedContextSections))
	for i, key := range OrderedContextSections {
		weight := policy.Sections[key]
		alloc := int(math.Floor(float64(budget) * weight))
		sections[i] = ContextSection{
			Key:             key,
			Title:           sectionTitles[key],
			Weight:          weight,
			AllocatedTokens: alloc,
			Items:           make([]ContextSectionItem, 0),
		}
		sectionMap[key] = &sections[i]
	}

	projURI := ProjectURI(proj.SpaceSlug, proj.ID)

	// Section 1: brief
	if brief := strings.TrimSpace(proj.BriefMD); brief != "" {
		item := ContextSectionItem{
			ID:        proj.ID,
			Kind:      "brief",
			Title:     proj.Name + " — Project Brief",
			Content:   brief,
			Citation:  projURI + "#brief",
			Authority: AuthorityHuman,
			Freshness: FreshnessFresh,
			Pinned:    true,
		}
		item.Tokens = estimateSectionItemTokens(item)
		sectionMap[SectionBrief].Items = append(sectionMap[SectionBrief].Items, item)
	}

	// Sections 2, 3, 4, and open_question portion of Section 7 from active non-expired memories.
	for _, mem := range memories {
		freshness := FreshnessFresh
		if mem.Stale {
			freshness = FreshnessStale
		}
		memRev := fmt.Sprintf("v%d:%s", mem.Version, freshness)
		citation := MemoryURI(proj.SpaceSlug, mem.ID)
		sourceRevisions[citation] = memRev

		item := ContextSectionItem{
			ID:          mem.ID,
			Kind:        mem.Kind,
			Title:       mem.Title,
			Content:     mem.ContentMD,
			Citation:    citation,
			Authority:   mem.Authority,
			Freshness:   freshness,
			StaleReason: mem.StaleReason,
			SourceRev:   memRev,
			Pinned:      mem.Authority == AuthorityHuman && !mem.Stale,
		}
		item.Tokens = estimateSectionItemTokens(item)

		switch mem.Kind {
		case MemoryKindDecision, MemoryKindLesson:
			sectionMap[SectionDecisions].Items = append(sectionMap[SectionDecisions].Items, item)
		case MemoryKindConstraint, MemoryKindStakeholder:
			sectionMap[SectionConstraints].Items = append(sectionMap[SectionConstraints].Items, item)
		case MemoryKindGlossary, MemoryKindFact:
			sectionMap[SectionGlossary].Items = append(sectionMap[SectionGlossary].Items, item)
		case MemoryKindOpenQuestion:
			sectionMap[SectionTasks].Items = append(sectionMap[SectionTasks].Items, item)
		default:
			sectionMap[SectionGlossary].Items = append(sectionMap[SectionGlossary].Items, item)
		}
	}

	// Section 5: sources (ACL-filtered links + optional EvidenceFetcher).
	sourceItems := p.buildSourceSectionItems(ctx, in.Principal, proj, links, in.Query, sourceRevisions)
	sectionMap[SectionSources].Items = append(sectionMap[SectionSources].Items, sourceItems...)

	// Section 6: sessions (read-only recent summaries bounded by recency_days).
	sessionItems := p.buildSessionSectionItems(ctx, in.Principal, proj, policy.RecencyDays, sourceRevisions)
	sectionMap[SectionSessions].Items = append(sectionMap[SectionSessions].Items, sessionItems...)

	// Section 7: tasks (task-relation links + L2-07 QueryInterface polymorphic work items from ext-pm).
	for _, l := range links {
		if l.Relation != RelationTask {
			continue
		}
		content := strings.TrimSpace(l.Note)
		if content == "" {
			content = l.TargetURI
		}
		item := ContextSectionItem{
			ID:        l.ID,
			Kind:      "task_link",
			Title:     "Task: " + l.TargetURI,
			Content:   content,
			Citation:  l.TargetURI,
			Authority: AuthorityHuman,
			Freshness: FreshnessUnknown,
			Pinned:    l.Pinned,
		}
		item.Tokens = estimateSectionItemTokens(item)
		sourceRevisions[l.TargetURI] = fmt.Sprintf("link:%s:%v", l.Relation, l.Pinned)
		sectionMap[SectionTasks].Items = append(sectionMap[SectionTasks].Items, item)
	}

	workItems := p.loadInterfaceWorkItems(ctx, proj, in.Principal, in.WorkItemInterface, sourceRevisions)
	sectionMap[SectionTasks].Items = append(sectionMap[SectionTasks].Items, workItems...)

	// Sort each section's items deterministically.
	for i := range sections {
		sortSectionItemsDeterministic(sections[i].Items)
	}

	// Enforce hard token budget while preserving L1 invariants verbatim.
	enforceSectionBudget(sections, budget, l1Tokens)

	// Recompute section totals, grand total, and flattened extsdk.ContextItem list.
	sectionsTotal := 0
	flatItems := make([]extsdk.ContextItem, 0)
	for i := range sections {
		secTok := 0
		secPriority := sectionKeepPriorityValue(sections[i].Key) * 10
		for _, it := range sections[i].Items {
			secTok += it.Tokens
			prio := secPriority
			if it.Pinned {
				prio += 20
			}
			flatItems = append(flatItems, extsdk.ContextItem{
				URI:        it.Citation,
				Title:      it.Title,
				Content:    it.Content,
				TokenCount: it.Tokens,
				Priority:   prio,
				Metadata: map[string]any{
					"section":    sections[i].Key,
					"kind":       it.Kind,
					"authority":  it.Authority,
					"freshness":  it.Freshness,
					"stale":      it.Freshness == FreshnessStale,
					"pinned":     it.Pinned,
					"compressed": it.Compressed,
				},
			})
		}
		sections[i].Tokens = secTok
		sectionsTotal += secTok
	}
	totalTokens := l1Tokens + sectionsTotal

	manifest := ContextManifest{
		ProjectID:       proj.ID,
		SpaceID:         proj.SpaceID,
		SpaceSlug:       proj.SpaceSlug,
		MemoryVersion:   proj.MemoryVersion,
		QueryHash:       sha256Hex(strings.TrimSpace(in.Query)),
		BudgetTokens:    budget,
		UsedTokens:      totalTokens,
		L1Tokens:        l1Tokens,
		SourceRevisions: sourceRevisions,
	}
	manifest.PackHash = computePackHash(manifest, l1Invariants, sections)

	return &ContextPack{
		ProjectID:     proj.ID,
		ProjectURI:    projURI,
		MemoryVersion: proj.MemoryVersion,
		BudgetTokens:  budget,
		UsedTokens:    totalTokens,
		TotalTokens:   totalTokens,
		Manifest:      manifest,
		L1Invariants:  l1Invariants,
		Sections:      sections,
		Items:         flatItems,
	}, nil
}

// filterLinksForPrincipal removes any linked source URI the caller is not authorized to read.
// Enforces cross-space fdb:// ACLs, public-channel isolation, and optional SourceACLChecker callbacks.
func (p *Plugin) filterLinksForPrincipal(ctx context.Context, principal extsdk.Principal, proj *Project, links []ProjectLink) []ProjectLink {
	out := make([]ProjectLink, 0, len(links))
	for _, l := range links {
		if !p.canReadLinkedURI(ctx, principal, proj, l.TargetURI) {
			continue
		}
		out = append(out, l)
	}
	return out
}

func (p *Plugin) canReadLinkedURI(ctx context.Context, principal extsdk.Principal, proj *Project, targetURI string) bool {
	targetURI = strings.TrimSpace(targetURI)
	if targetURI == "" {
		return false
	}
	if strings.HasPrefix(targetURI, extsdk.URIScheme) {
		parsed, err := extsdk.ParseURI(targetURI)
		if err != nil {
			return false
		}
		// Enforce space ACL for cross-space fdb:// links.
		if parsed.Space != "" && proj.SpaceSlug != "" && parsed.Space != proj.SpaceSlug {
			if principal.IsPublicChannelPrincipal() {
				return false
			}
			if len(principal.SpaceRoles) > 0 {
				if !principalHasSpaceRead(principal, "", parsed.Space) {
					return false
				}
			} else if strings.TrimSpace(principal.SpaceSlug) != "" && principal.SpaceSlug != parsed.Space {
				return false
			}
		}
		// If link targets another workspace-projects private project or memory, enforce its project ACL too.
		if parsed.Provider == DefaultSlug || parsed.Provider == "projects" || parsed.Provider == "ext:projects" {
			switch parsed.Kind {
			case "project":
				if parsed.ResourceID != proj.ID {
					if linkedProj, err := p.store.GetProject(ctx, parsed.ResourceID); err == nil {
						if err := p.authorizeProject(ctx, principal, linkedProj, actionRead); err != nil {
							return false
						}
					}
				}
			case "memory":
				if linkedMem, err := p.store.GetMemoryByID(ctx, parsed.ResourceID); err == nil {
					if linkedProj, err := p.store.GetProject(ctx, linkedMem.ProjectID); err == nil {
						if err := p.authorizeProject(ctx, principal, linkedProj, actionRead); err != nil {
							return false
						}
					}
				}
			}
		}
	}
	if p.cfg.SourceACLChecker != nil {
		if !p.cfg.SourceACLChecker(ctx, principal, proj, targetURI) {
			return false
		}
	}
	return true
}

func (p *Plugin) buildSourceSectionItems(
	ctx context.Context,
	principal extsdk.Principal,
	proj *Project,
	links []ProjectLink,
	query string,
	sourceRevisions map[string]string,
) []ContextSectionItem {
	items := make([]ContextSectionItem, 0, len(links))
	seen := make(map[string]struct{})

	if p.cfg.EvidenceFetcher != nil {
		fetched, err := p.cfg.EvidenceFetcher(ctx, principal, proj, links, query)
		if err == nil {
			for _, raw := range fetched {
				if raw.Citation != "" && !p.canReadLinkedURI(ctx, principal, proj, raw.Citation) {
					continue
				}
				it := normalizeSectionItem(raw, proj.SpaceSlug)
				if it.Citation != "" {
					seen[it.Citation] = struct{}{}
					if it.SourceRev != "" {
						sourceRevisions[it.Citation] = it.SourceRev
					} else {
						sourceRevisions[it.Citation] = it.Freshness
					}
				}
				items = append(items, it)
			}
		}
	}

	for _, l := range links {
		if l.Relation == RelationTask {
			continue
		}
		if _, exists := seen[l.TargetURI]; exists {
			continue
		}
		content := strings.TrimSpace(l.Note)
		if content == "" {
			content = fmt.Sprintf("Relation: %s | URI: %s", l.Relation, l.TargetURI)
		} else {
			content = fmt.Sprintf("Relation: %s | URI: %s | Note: %s", l.Relation, l.TargetURI, content)
		}
		it := ContextSectionItem{
			ID:        l.ID,
			Kind:      l.Relation,
			Title:     fmt.Sprintf("Linked %s: %s", l.Relation, l.TargetURI),
			Content:   content,
			Citation:  l.TargetURI,
			Authority: AuthorityHuman,
			Freshness: FreshnessUnknown,
			Pinned:    l.Pinned,
		}
		it.Tokens = estimateSectionItemTokens(it)
		sourceRevisions[l.TargetURI] = fmt.Sprintf("link:%s:%v", l.Relation, l.Pinned)
		items = append(items, it)
	}
	return items
}

func (p *Plugin) buildSessionSectionItems(
	ctx context.Context,
	principal extsdk.Principal,
	proj *Project,
	recencyDays int,
	sourceRevisions map[string]string,
) []ContextSectionItem {
	if p.cfg.SessionFetcher == nil {
		return nil
	}
	if recencyDays <= 0 {
		recencyDays = DefaultRecencyDays
	}
	summaries, err := p.cfg.SessionFetcher(ctx, principal, proj, recencyDays, 10)
	if err != nil || len(summaries) == 0 {
		return nil
	}
	items := make([]ContextSectionItem, 0, len(summaries))
	for _, sm := range summaries {
		if strings.TrimSpace(sm.SummaryText) == "" {
			continue
		}
		citation := strings.TrimSpace(sm.Citation)
		if citation == "" {
			citation = fmt.Sprintf("fdb://%s/workspace-hub-chat/session/%s", defaultSpaceSlug(proj.SpaceSlug), sm.ID)
		}
		rev := fmt.Sprintf("conv-v%d", sm.MemoryVersion)
		sourceRevisions[citation] = rev
		it := ContextSectionItem{
			ID:        sm.ID,
			Kind:      "session_summary",
			Title:     sm.Title,
			Content:   sm.SummaryText,
			Citation:  citation,
			Authority: AuthorityAgent,
			Freshness: FreshnessFresh,
			SourceRev: rev,
		}
		it.Tokens = estimateSectionItemTokens(it)
		items = append(items, it)
	}
	return items
}

func (p *Plugin) loadInterfaceWorkItems(
	ctx context.Context,
	proj *Project,
	principal extsdk.Principal,
	ifaceName string,
	sourceRevisions map[string]string,
) []ContextSectionItem {
	querier := p.resolveInterfaceQuerier()
	if querier == nil || proj == nil {
		return nil
	}
	iface := strings.TrimSpace(ifaceName)
	if iface == "" {
		iface = DefaultWorkItemInterface
	}
	if strings.TrimSpace(principal.OrgID) == "" {
		principal.OrgID = proj.OrgID
	}
	if strings.TrimSpace(principal.SpaceSlug) == "" {
		principal.SpaceSlug = proj.SpaceSlug
	}
	projURI := ProjectURI(proj.SpaceSlug, proj.ID)
	rawItems, err := querier.QueryInterface(ctx, proj.SpaceID, proj.SpaceSlug, principal, OntologyInterfaceQuery{
		Interface: iface,
		Filters: []OntologyInterfaceFilter{
			{Property: "context_project_uri", Op: "eq", Value: projURI},
		},
		Limit: 20,
	})
	if err != nil || len(rawItems) == 0 {
		// Silent graceful degradation when ext-pm or ontology querier is absent/offline (ADR-0008).
		return nil
	}

	items := make([]ContextSectionItem, 0, len(rawItems))
	for _, wi := range rawItems {
		citation := strings.TrimSpace(wi.URI)
		if citation == "" {
			citation = fmt.Sprintf("fdb://%s/ontology/%s/%s:%s", defaultSpaceSlug(proj.SpaceSlug), wi.ObjectType, wi.Namespace, wi.ID)
		}
		itemKey := strings.TrimSpace(fmt.Sprint(wi.Properties["item_key"]))
		if itemKey == "<nil>" {
			itemKey = ""
		}
		title := strings.TrimSpace(wi.Title)
		if title == "" {
			if rawT, ok := wi.Properties["title"]; ok && rawT != nil {
				title = strings.TrimSpace(fmt.Sprint(rawT))
			}
		}
		if title == "" {
			title = wi.ID
		}
		if itemKey != "" && !strings.HasPrefix(title, itemKey) {
			title = itemKey + " " + title
		}

		var parts []string
		for _, field := range []struct {
			key   string
			label string
		}{
			{"status_category", "status"},
			{"priority", "priority"},
			{"due_date", "due"},
			{"assignee_id", "assignee"},
			{"source_system", "source"},
		} {
			if val, ok := wi.Properties[field.key]; ok && val != nil {
				str := strings.TrimSpace(fmt.Sprint(val))
				if str != "" && str != "<nil>" {
					parts = append(parts, field.label+"="+str)
				}
			}
		}
		content := strings.Join(parts, " | ")
		if content == "" {
			content = title
		}

		rev := wi.Namespace + ":" + wi.ObjectType
		if etag, ok := wi.Properties["source_etag"]; ok && etag != nil && strings.TrimSpace(fmt.Sprint(etag)) != "" {
			rev += ":" + strings.TrimSpace(fmt.Sprint(etag))
		} else if wi.UpdatedAt != nil && !wi.UpdatedAt.IsZero() {
			rev += ":" + wi.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
		} else {
			rev += ":" + wi.ID
		}
		sourceRevisions[citation] = rev

		statusCat := strings.ToLower(strings.TrimSpace(fmt.Sprint(wi.Properties["status_category"])))
		prio := strings.ToUpper(strings.TrimSpace(fmt.Sprint(wi.Properties["priority"])))
		pinned := statusCat == "blocked" || prio == "P0"

		kind := "work_item"
		if strings.TrimSpace(wi.ObjectType) != "" {
			kind = "work_item:" + strings.TrimSpace(wi.ObjectType)
		}
		it := ContextSectionItem{
			ID:        wi.ID,
			Kind:      kind,
			Title:     title,
			Content:   content,
			Citation:  citation,
			Authority: AuthorityHuman,
			Freshness: FreshnessFresh,
			SourceRev: rev,
			Pinned:    pinned,
		}
		it.Tokens = estimateSectionItemTokens(it)
		items = append(items, it)
	}
	return items
}

func (p *Plugin) resolveInterfaceQuerier() OntologyInterfaceQuerier {
	if p.cfg.InterfaceQuerier != nil {
		return p.cfg.InterfaceQuerier
	}
	if strings.TrimSpace(p.cfg.HostAPIURL) != "" {
		return &HTTPInterfaceQuerier{
			BaseURL: strings.TrimRight(strings.TrimSpace(p.cfg.HostAPIURL), "/"),
			Token:   p.cfg.Token,
		}
	}
	return nil
}

// HTTPInterfaceQuerier calls the FDBase host L2-07 polymorphic QueryInterface HTTP API
// with strict SSRF validation via suitekit.ValidateHTTPServiceURL.
type HTTPInterfaceQuerier struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func (q *HTTPInterfaceQuerier) QueryInterface(
	ctx context.Context,
	_, spaceSlug string,
	principal extsdk.Principal,
	query OntologyInterfaceQuery,
) ([]OntologyInterfaceItem, error) {
	if strings.TrimSpace(spaceSlug) == "" || strings.TrimSpace(query.Interface) == "" {
		return nil, nil
	}
	target := strings.TrimRight(q.BaseURL, "/") +
		"/api/v1/ontology/spaces/" + url.PathEscape(spaceSlug) +
		"/interfaces/" + url.PathEscape(query.Interface) + "/query"
	if _, err := suitekit.ValidateHTTPServiceURL(target, "host_api_url"); err != nil {
		return nil, err
	}

	payload, err := json.Marshal(map[string]any{
		"namespace": query.Namespace,
		"filters":   query.Filters,
		"limit":     query.Limit,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(q.Token) != "" {
		req.Header.Set("X-FDBase-Plugin-Token", strings.TrimSpace(q.Token))
	}
	if strings.TrimSpace(principal.UserID) != "" {
		req.Header.Set("X-FDBase-User-ID", strings.TrimSpace(principal.UserID))
	}
	if strings.TrimSpace(principal.OrgID) != "" {
		req.Header.Set("X-FDBase-Org-ID", strings.TrimSpace(principal.OrgID))
	}
	if strings.TrimSpace(principal.Role) != "" {
		req.Header.Set("X-FDBase-Role", strings.TrimSpace(principal.Role))
	}

	hc := q.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 3 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ontology query_interface HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Items []OntologyInterfaceItem `json:"items"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return parsed.Items, nil
}

// --- fdb.context.provider implementation & ext/wire v2 callback ---

var _ extsdk.ContextProvider = (*Plugin)(nil)

// ContextProviderName returns the registered ContextProvider slug.
func (p *Plugin) ContextProviderName() string {
	return p.cfg.Slug
}

// BuildContext implements extsdk.ContextProvider for fdb.context.provider callbacks.
// Resolves explicitly cited project URIs or matching authorized space projects within req.TokenBudget.
func (p *Plugin) BuildContext(ctx context.Context, req extsdk.ContextRequest) ([]extsdk.ContextItem, error) {
	budget := req.TokenBudget
	if budget <= 0 {
		budget = DefaultContextBudget
	}

	projectIDs := make([]string, 0)
	seen := make(map[string]struct{})
	for _, rawURI := range req.URIs {
		parsed, err := extsdk.ParseURI(strings.TrimSpace(rawURI))
		if err != nil {
			continue
		}
		if (parsed.Provider == DefaultSlug || parsed.Provider == "projects" || parsed.Provider == "ext:projects") && parsed.Kind == "project" && parsed.ResourceID != "" {
			if _, dup := seen[parsed.ResourceID]; !dup {
				seen[parsed.ResourceID] = struct{}{}
				projectIDs = append(projectIDs, parsed.ResourceID)
			}
		}
	}

	if len(projectIDs) == 0 {
		var spaceFilter []string
		if s := strings.TrimSpace(req.SpaceSlug); s != "" {
			spaceFilter = []string{s}
		}
		found, err := p.store.SearchProjectsAuthorized(ctx, req.Principal, req.Query, spaceFilter, 5)
		if err != nil {
			return nil, err
		}
		for _, proj := range found {
			if _, dup := seen[proj.ID]; !dup {
				seen[proj.ID] = struct{}{}
				projectIDs = append(projectIDs, proj.ID)
			}
		}
	}

	if len(projectIDs) == 0 {
		return []extsdk.ContextItem{}, nil
	}

	perProjectBudget := budget / len(projectIDs)
	if perProjectBudget < 128 {
		perProjectBudget = budget
	}

	out := make([]extsdk.ContextItem, 0)
	used := 0
	for _, pid := range projectIDs {
		rem := budget - used
		if rem <= 0 {
			break
		}
		alloc := perProjectBudget
		if alloc > rem {
			alloc = rem
		}
		pack, err := p.AssembleContextPack(ctx, AssembleContextPackInput{
			ProjectID:    pid,
			Query:        req.Query,
			BudgetTokens: alloc,
			Principal:    req.Principal,
		})
		if err != nil {
			// Skip unauthorized or missing projects silently on multi-URI fan-out.
			continue
		}
		for _, it := range pack.Items {
			if used+it.TokenCount > budget {
				continue
			}
			if it.Metadata == nil {
				it.Metadata = map[string]any{}
			}
			it.Metadata["project_id"] = pack.ProjectID
			it.Metadata["pack_hash"] = pack.Manifest.PackHash
			it.Metadata["memory_version"] = pack.MemoryVersion
			out = append(out, it)
			used += it.TokenCount
		}
	}
	return out, nil
}

// ContextBuildWireResult is the structured JSON-RPC response for fdb.context.provider wire callbacks.
type ContextBuildWireResult struct {
	Provider    string               `json:"provider"`
	Items       []extsdk.ContextItem `json:"items"`
	TotalTokens int                  `json:"total_tokens"`
}

func (p *Plugin) handleContextWireRPC(ctx context.Context, rawParams json.RawMessage) (json.RawMessage, error) {
	var envelope struct {
		Principal extsdk.Principal       `json:"principal"`
		Request   *extsdk.ContextRequest `json:"request"`
		SpaceSlug string                 `json:"space_slug"`
		Query     string                 `json:"query"`
		URIs      []string               `json:"uris"`
		Budget    int                    `json:"token_budget"`
	}
	if len(bytes.TrimSpace(rawParams)) > 0 {
		if err := json.Unmarshal(rawParams, &envelope); err != nil {
			return nil, fmt.Errorf("invalid context.build params: %w", err)
		}
	}
	var req extsdk.ContextRequest
	if envelope.Request != nil {
		req = *envelope.Request
		if req.Principal.UserID == "" && envelope.Principal.UserID != "" {
			req.Principal = envelope.Principal
		}
	} else {
		req = extsdk.ContextRequest{
			SpaceSlug:   envelope.SpaceSlug,
			Query:       envelope.Query,
			URIs:        envelope.URIs,
			TokenBudget: envelope.Budget,
			Principal:   envelope.Principal,
		}
	}
	items, err := p.BuildContext(ctx, req)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, it := range items {
		total += it.TokenCount
	}
	raw, err := json.Marshal(&ContextBuildWireResult{
		Provider:    p.ContextProviderName(),
		Items:       items,
		TotalTokens: total,
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// --- Budget enforcement & deterministic sorting helpers ---

func normalizeSectionItem(item ContextSectionItem, spaceSlug string) ContextSectionItem {
	item.Title = strings.TrimSpace(item.Title)
	item.Content = strings.TrimSpace(item.Content)
	item.Citation = strings.TrimSpace(item.Citation)
	if item.Citation == "" && item.ID != "" {
		item.Citation = fmt.Sprintf("fdb://%s/%s/source/%s", defaultSpaceSlug(spaceSlug), DefaultSlug, item.ID)
	}
	switch strings.ToLower(strings.TrimSpace(item.Authority)) {
	case AuthorityHuman, AuthorityAgent, AuthorityInferred:
		item.Authority = strings.ToLower(strings.TrimSpace(item.Authority))
	default:
		item.Authority = AuthorityInferred
	}
	switch strings.ToLower(strings.TrimSpace(item.Freshness)) {
	case FreshnessFresh, FreshnessStale, FreshnessUnknown:
		item.Freshness = strings.ToLower(strings.TrimSpace(item.Freshness))
	default:
		item.Freshness = FreshnessUnknown
	}
	item.Tokens = estimateSectionItemTokens(item)
	return item
}

func freshnessRank(f string) int {
	switch f {
	case FreshnessFresh:
		return 2
	case FreshnessUnknown:
		return 1
	default:
		return 0
	}
}

func authorityRank(a string) int {
	switch a {
	case AuthorityHuman:
		return 2
	case AuthorityAgent:
		return 1
	default:
		return 0
	}
}

func sectionKeepPriorityValue(secKey string) int {
	switch secKey {
	case SectionSessions:
		return 1
	case SectionSources:
		return 2
	case SectionTasks:
		return 3
	case SectionGlossary:
		return 4
	case SectionBrief:
		return 5
	case SectionDecisions:
		return 6
	case SectionConstraints:
		return 7
	default:
		return 1
	}
}

func itemKeepScore(secKey string, item ContextSectionItem) int {
	staleBand := 1
	if item.Freshness == FreshnessStale {
		staleBand = 0
	}
	pinnedBoost := 0
	if item.Pinned {
		pinnedBoost = 1
	}
	return staleBand*10000 +
		authorityRank(item.Authority)*1000 +
		freshnessRank(item.Freshness)*100 +
		pinnedBoost*20 +
		sectionKeepPriorityValue(secKey)
}

func sortSectionItemsDeterministic(items []ContextSectionItem) {
	if len(items) <= 1 {
		return
	}
	slices.SortStableFunc(items, func(a, b ContextSectionItem) int {
		sa := itemKeepScore(SectionSources, a)
		sb := itemKeepScore(SectionSources, b)
		if sa != sb {
			if sa > sb {
				return -1
			}
			return 1
		}
		if a.Title != b.Title {
			if a.Title < b.Title {
				return -1
			}
			return 1
		}
		if a.Citation != b.Citation {
			if a.Citation < b.Citation {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
}

type sectionItemRef struct {
	secIdx  int
	itemIdx int
	score   int
}

func totalSectionTokens(sections []ContextSection) int {
	total := 0
	for i := range sections {
		for _, item := range sections[i].Items {
			total += item.Tokens
		}
	}
	return total
}

func enforceSectionBudget(sections []ContextSection, budget, l1Tokens int) {
	remainingBudget := budget - l1Tokens
	if remainingBudget < 0 {
		remainingBudget = 0
	}
	globalTokens := totalSectionTokens(sections)
	if globalTokens <= remainingBudget {
		return
	}
	if remainingBudget == 0 {
		for i := range sections {
			sections[i].DroppedCount += len(sections[i].Items)
			sections[i].Items = []ContextSectionItem{}
		}
		return
	}

	buildRefs := func() []sectionItemRef {
		totalItems := 0
		for si := range sections {
			totalItems += len(sections[si].Items)
		}
		refs := make([]sectionItemRef, 0, totalItems)
		for si := range sections {
			secKey := sections[si].Key
			for ii := range sections[si].Items {
				refs = append(refs, sectionItemRef{
					secIdx:  si,
					itemIdx: ii,
					score:   itemKeepScore(secKey, sections[si].Items[ii]),
				})
			}
		}
		slices.SortStableFunc(refs, func(a, b sectionItemRef) int {
			if a.score != b.score {
				if a.score < b.score {
					return -1
				}
				return 1
			}
			ia := &sections[a.secIdx].Items[a.itemIdx]
			ib := &sections[b.secIdx].Items[b.itemIdx]
			if ia.Tokens != ib.Tokens {
				if ia.Tokens > ib.Tokens {
					return -1
				}
				return 1
			}
			if ia.Citation != ib.Citation {
				return strings.Compare(ib.Citation, ia.Citation)
			}
			return strings.Compare(ib.ID, ia.ID)
		})
		return refs
	}

	const minCompactContentTokens = 24
	// Phase 0: Per-section soft compression respecting AllocatedTokens weights.
	for si := range sections {
		if globalTokens <= remainingBudget {
			return
		}
		alloc := sections[si].AllocatedTokens
		if alloc <= 0 || len(sections[si].Items) == 0 {
			continue
		}
		secTok := 0
		for _, it := range sections[si].Items {
			secTok += it.Tokens
		}
		if secTok <= alloc {
			continue
		}
		secKey := sections[si].Key
		secItems := sections[si].Items
		secRefs := make([]sectionItemRef, len(secItems))
		for ii := range secItems {
			secRefs[ii] = sectionItemRef{secIdx: si, itemIdx: ii, score: itemKeepScore(secKey, secItems[ii])}
		}
		slices.SortStableFunc(secRefs, func(a, b sectionItemRef) int {
			if a.score != b.score {
				if a.score < b.score {
					return -1
				}
				return 1
			}
			if secItems[a.itemIdx].Tokens > secItems[b.itemIdx].Tokens {
				return -1
			}
			if secItems[a.itemIdx].Tokens < secItems[b.itemIdx].Tokens {
				return 1
			}
			return 0
		})
		for _, ref := range secRefs {
			secExcess := secTok - alloc
			globalExcess := globalTokens - remainingBudget
			if secExcess <= 0 || globalExcess <= 0 {
				break
			}
			trimNeed := min(secExcess, globalExcess)
			item := &secItems[ref.itemIdx]
			if item.Tokens <= minCompactContentTokens {
				continue
			}
			titleTokens := EstimateTokens(item.Title)
			contentTokens := item.Tokens - titleTokens
			if contentTokens <= minCompactContentTokens {
				contentTokens = EstimateTokens(item.Content)
				if contentTokens <= minCompactContentTokens {
					continue
				}
			}
			target := max(contentTokens-trimNeed, minCompactContentTokens)
			if target < contentTokens {
				newContent := TruncateToTokens(item.Content, target)
				if newContent != item.Content && utf8.ValidString(newContent) {
					oldTok := item.Tokens
					item.Content = newContent
					item.Compressed = true
					item.Tokens = titleTokens + EstimateTokens(item.Content)
					delta := oldTok - item.Tokens
					secTok -= delta
					globalTokens -= delta
					sections[si].CompressedCount++
				}
			}
		}
	}

	if globalTokens <= remainingBudget {
		return
	}

	// Phase 1: Global soft compression of lowest-priority verbose items.
	for _, ref := range buildRefs() {
		excess := globalTokens - remainingBudget
		if excess <= 0 {
			return
		}
		item := &sections[ref.secIdx].Items[ref.itemIdx]
		if item.Tokens <= minCompactContentTokens {
			continue
		}
		titleTokens := EstimateTokens(item.Title)
		contentTokens := item.Tokens - titleTokens
		if contentTokens <= minCompactContentTokens {
			contentTokens = EstimateTokens(item.Content)
			if contentTokens <= minCompactContentTokens {
				continue
			}
		}
		target := max(contentTokens-excess, minCompactContentTokens)
		if target < contentTokens {
			newContent := TruncateToTokens(item.Content, target)
			if newContent != item.Content && utf8.ValidString(newContent) {
				oldTok := item.Tokens
				item.Content = newContent
				item.Compressed = true
				item.Tokens = titleTokens + EstimateTokens(item.Content)
				globalTokens -= (oldTok - item.Tokens)
				sections[ref.secIdx].CompressedCount++
			}
		}
	}

	if globalTokens <= remainingBudget {
		return
	}

	// Phase 2: Deterministic eviction of lowest-priority items.
	refs := buildRefs()
	if len(refs) == 0 {
		return
	}
	dropped := make([][]bool, len(sections))
	anyDropped := make([]bool, len(sections))
	remainingCount := len(refs)

	for _, victim := range refs {
		if globalTokens <= remainingBudget {
			break
		}
		if remainingCount == 1 {
			item := &sections[victim.secIdx].Items[victim.itemIdx]
			titleTokens := EstimateTokens(item.Title)
			if remainingBudget > titleTokens {
				oldTok := item.Tokens
				item.Content = TruncateToTokens(item.Content, remainingBudget-titleTokens)
				item.Compressed = true
				item.Tokens = estimateSectionItemTokens(*item)
				globalTokens -= (oldTok - item.Tokens)
				sections[victim.secIdx].CompressedCount++
				if globalTokens <= remainingBudget {
					break
				}
			}
			if remainingBudget >= 3 {
				oldTok := item.Tokens
				item.Title = TruncateToTokens(item.Title, remainingBudget)
				item.Content = ""
				item.Compressed = true
				item.Tokens = estimateSectionItemTokens(*item)
				globalTokens -= (oldTok - item.Tokens)
				sections[victim.secIdx].CompressedCount++
				if globalTokens <= remainingBudget {
					break
				}
			}
		}
		if dropped[victim.secIdx] == nil {
			dropped[victim.secIdx] = make([]bool, len(sections[victim.secIdx].Items))
		}
		dropped[victim.secIdx][victim.itemIdx] = true
		anyDropped[victim.secIdx] = true
		globalTokens -= sections[victim.secIdx].Items[victim.itemIdx].Tokens
		sections[victim.secIdx].DroppedCount++
		remainingCount--
	}

	for si := range sections {
		if !anyDropped[si] {
			continue
		}
		mask := dropped[si]
		items := sections[si].Items
		dst := items[:0]
		for ii := range items {
			if !mask[ii] {
				dst = append(dst, items[ii])
			}
		}
		sections[si].Items = dst
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func computePackHash(manifest ContextManifest, l1Invariants []string, sections []ContextSection) string {
	type hashPayload struct {
		ProjectID       string            `json:"project_id"`
		MemoryVersion   int               `json:"memory_version"`
		QueryHash       string            `json:"query_hash"`
		BudgetTokens    int               `json:"budget_tokens"`
		UsedTokens      int               `json:"used_tokens"`
		L1Tokens        int               `json:"l1_tokens"`
		L1Invariants    []string          `json:"l1_invariants"`
		SourceRevisions map[string]string `json:"source_revisions"`
		Sections        []ContextSection  `json:"sections"`
	}
	raw, _ := json.Marshal(hashPayload{
		ProjectID:       manifest.ProjectID,
		MemoryVersion:   manifest.MemoryVersion,
		QueryHash:       manifest.QueryHash,
		BudgetTokens:    manifest.BudgetTokens,
		UsedTokens:      manifest.UsedTokens,
		L1Tokens:        manifest.L1Tokens,
		L1Invariants:    l1Invariants,
		SourceRevisions: manifest.SourceRevisions,
		Sections:        sections,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
