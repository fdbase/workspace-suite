package projects

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-projects.
	SchemaName = "app_workspace_projects"

	// Project statuses.
	StatusActive   = "active"
	StatusPaused   = "paused"
	StatusArchived = "archived"

	// Project visibilities.
	VisibilitySpace   = "space"
	VisibilityPrivate = "private"

	// Project member roles.
	MemberRoleOwner  = "owner"
	MemberRoleEditor = "editor"
	MemberRoleViewer = "viewer"

	// Project link relations.
	RelationSource      = "source"
	RelationDeliverable = "deliverable"
	RelationDecision    = "decision"
	RelationReference   = "reference"
	RelationTask        = "task"
	RelationStakeholder = "stakeholder"

	// Project memory kinds.
	MemoryKindDecision     = "decision"
	MemoryKindConstraint   = "constraint"
	MemoryKindFact         = "fact"
	MemoryKindGlossary     = "glossary"
	MemoryKindStakeholder  = "stakeholder"
	MemoryKindLesson       = "lesson"
	MemoryKindOpenQuestion = "open_question"

	// Project memory statuses.
	MemoryStatusProposed   = "proposed"
	MemoryStatusActive     = "active"
	MemoryStatusSuperseded = "superseded"
	MemoryStatusRejected   = "rejected"
	MemoryStatusArchived   = "archived"

	// Memory authority levels.
	AuthorityHuman    = "human"
	AuthorityAgent    = "agent"
	AuthorityInferred = "inferred"

	// Context Pack item freshness states.
	FreshnessFresh   = "fresh"
	FreshnessStale   = "stale"
	FreshnessUnknown = "unknown"

	// Context Pack 7 canonical section keys.
	SectionBrief       = "brief"
	SectionDecisions   = "decisions"
	SectionConstraints = "constraints"
	SectionGlossary    = "glossary"
	SectionSources     = "sources"
	SectionSessions    = "sessions"
	SectionTasks       = "tasks"

	// DefaultRecencyDays is the default lookback window for project sessions/evidence.
	DefaultRecencyDays = 90

	// DefaultWorkItemInterface is the industry-neutral L2-07 Ontology Interface queried
	// in Context Pack Section 7 ("tasks") to integrate ext-pm and external PM connectors.
	DefaultWorkItemInterface = "work_item"
)

var (
	ErrNotFound     = errors.New("workspace-projects: resource not found")
	ErrInvalidInput = errors.New("workspace-projects: invalid input")
	ErrForbidden    = errors.New("workspace-projects: access denied")
	ErrInvalidState = errors.New("workspace-projects: invalid state transition")
	ErrConflict     = errors.New("workspace-projects: conflict")

	reProjectSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

	// OrderedContextSections defines the canonical order of the 7 Context Pack IR sections.
	OrderedContextSections = []string{
		SectionBrief,
		SectionDecisions,
		SectionConstraints,
		SectionGlossary,
		SectionSources,
		SectionSessions,
		SectionTasks,
	}
)

// ContextPolicy controls Context Pack token budgeting and 7-section weight distribution.
type ContextPolicy struct {
	BudgetTokens int                `json:"budget_tokens"`
	RecencyDays  int                `json:"recency_days"`
	Sections     map[string]float64 `json:"sections"`
}

// DefaultContextPolicy returns the canonical default Context Pack budget and 7-section weights.
func DefaultContextPolicy() ContextPolicy {
	return ContextPolicy{
		BudgetTokens: DefaultContextBudget,
		RecencyDays:  DefaultRecencyDays,
		Sections: map[string]float64{
			SectionBrief:       0.08,
			SectionDecisions:   0.18,
			SectionConstraints: 0.10,
			SectionGlossary:    0.05,
			SectionSources:     0.34,
			SectionSessions:    0.15,
			SectionTasks:       0.10,
		},
	}
}

// ParseContextPolicy normalizes a loose map[string]any policy representation into ContextPolicy.
func ParseContextPolicy(raw map[string]any) ContextPolicy {
	def := DefaultContextPolicy()
	out := ContextPolicy{
		BudgetTokens: def.BudgetTokens,
		RecencyDays:  def.RecencyDays,
		Sections:     make(map[string]float64, len(OrderedContextSections)),
	}
	for k, v := range def.Sections {
		out.Sections[k] = v
	}
	if raw == nil {
		return out
	}
	if v, ok := asInt(raw["budget_tokens"]); ok && v > 0 {
		out.BudgetTokens = v
	}
	if v, ok := asInt(raw["recency_days"]); ok && v > 0 {
		out.RecencyDays = v
	}
	if secMap, ok := raw["sections"].(map[string]any); ok {
		for _, key := range OrderedContextSections {
			if w, ok := asFloat64(secMap[key]); ok && w > 0 {
				out.Sections[key] = w
			}
		}
	} else if secFloatMap, ok := raw["sections"].(map[string]float64); ok {
		for _, key := range OrderedContextSections {
			if w, ok := secFloatMap[key]; ok && w > 0 {
				out.Sections[key] = w
			}
		}
	}
	return out
}

// NormalizeContextPolicyMap returns a canonical map[string]any suitable for JSONB storage.
func NormalizeContextPolicyMap(raw map[string]any) map[string]any {
	p := ParseContextPolicy(raw)
	secOut := make(map[string]any, len(p.Sections))
	for _, key := range OrderedContextSections {
		secOut[key] = p.Sections[key]
	}
	return map[string]any{
		"budget_tokens": p.BudgetTokens,
		"recency_days":  p.RecencyDays,
		"sections":      secOut,
	}
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case float32:
		return int(x), true
	default:
		return 0, false
	}
}

func asFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

// Project represents a row in app_workspace_projects.projects.
type Project struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"org_id"`
	SpaceID       string         `json:"space_id"`
	SpaceSlug     string         `json:"space_slug"`
	Slug          string         `json:"slug"`
	Name          string         `json:"name"`
	BriefMD       string         `json:"brief_md,omitempty"`
	Status        string         `json:"status"`
	Visibility    string         `json:"visibility"` // "space" | "private"
	OwnerID       string         `json:"owner_id,omitempty"`
	ContextPolicy map[string]any `json:"context_policy,omitempty"`
	MemoryVersion int            `json:"memory_version"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// UpdateProjectInput patches mutable fields on an existing project.
type UpdateProjectInput struct {
	Name          *string        `json:"name,omitempty"`
	BriefMD       *string        `json:"brief_md,omitempty"`
	Status        *string        `json:"status,omitempty"`
	Visibility    *string        `json:"visibility,omitempty"`
	ContextPolicy map[string]any `json:"context_policy,omitempty"`
	ActorID       string         `json:"-"`
}

// ProjectMember represents a row in app_workspace_projects.project_members.
type ProjectMember struct {
	ProjectID string    `json:"project_id"`
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"` // "owner" | "editor" | "viewer"
	AddedBy   string    `json:"added_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// ProjectLink represents a polymorphic URI link in app_workspace_projects.project_links.
type ProjectLink struct {
	ID        string    `json:"id"`
	OrgID     string    `json:"org_id"`
	SpaceID   string    `json:"space_id"`
	ProjectID string    `json:"project_id"`
	TargetURI string    `json:"target_uri"`
	Relation  string    `json:"relation"`
	Pinned    bool      `json:"pinned"`
	Weight    float32   `json:"weight"`
	Note      string    `json:"note,omitempty"`
	AddedBy   string    `json:"added_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// UpdateLinkInput patches mutable attributes on a mounted project link.
type UpdateLinkInput struct {
	ProjectID string   `json:"project_id"`
	LinkID    string   `json:"link_id"`
	Relation  *string  `json:"relation,omitempty"`
	Pinned    *bool    `json:"pinned,omitempty"`
	Weight    *float32 `json:"weight,omitempty"`
	Note      *string  `json:"note,omitempty"`
}

// ProjectMemory represents a governed knowledge record in app_workspace_projects.project_memory.
type ProjectMemory struct {
	ID           string     `json:"id"`
	OrgID        string     `json:"org_id"`
	ProjectID    string     `json:"project_id"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	ContentMD    string     `json:"content_md"`
	Status       string     `json:"status"` // "proposed" | "active" | "superseded" | "rejected" | "archived"
	Authority    string     `json:"authority"`
	Confidence   float32    `json:"confidence"`
	SourceLinks  []string   `json:"source_links,omitempty"`
	SupersedesID string     `json:"supersedes_id,omitempty"`
	Version      int        `json:"version"`
	Stale        bool       `json:"stale"`
	StaleReason  string     `json:"stale_reason,omitempty"`
	ProposedBy   string     `json:"proposed_by,omitempty"`
	ApprovedBy   string     `json:"approved_by,omitempty"`
	ApprovedAt   *time.Time `json:"approved_at,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ListMemoriesFilter filters project memories returned by ListMemoriesFiltered.
type ListMemoriesFilter struct {
	ProjectID      string
	Status         string
	Kind           string
	StaleOnly      bool
	IncludeExpired bool
	Query          string
}

// DiffLine is a single line in a unified memory diff.
type DiffLine struct {
	Op   string `json:"op"` // "equal" | "add" | "del"
	Text string `json:"text"`
}

// MemoryDiff compares two versions of a project memory entry.
type MemoryDiff struct {
	ProjectID        string     `json:"project_id"`
	FromMemoryID     string     `json:"from_memory_id,omitempty"`
	ToMemoryID       string     `json:"to_memory_id"`
	FromVersion      int        `json:"from_version"`
	ToVersion        int        `json:"to_version"`
	TitleChanged     bool       `json:"title_changed"`
	FromTitle        string     `json:"from_title,omitempty"`
	ToTitle          string     `json:"to_title"`
	KindChanged      bool       `json:"kind_changed"`
	FromKind         string     `json:"from_kind,omitempty"`
	ToKind           string     `json:"to_kind"`
	AuthorityChanged bool       `json:"authority_changed"`
	FromAuthority    string     `json:"from_authority,omitempty"`
	ToAuthority      string     `json:"to_authority"`
	AddedSources     []string   `json:"added_sources"`
	RemovedSources   []string   `json:"removed_sources"`
	Lines            []DiffLine `json:"lines"`
	UnifiedDiff      string     `json:"unified_diff"`
}

// OntologyInterfaceFilter is an industry-neutral filter clause for L2-07 polymorphic Interface queries.
type OntologyInterfaceFilter struct {
	Property string `json:"property"`
	Op       string `json:"op"`
	Value    any    `json:"value"`
}

// OntologyInterfaceQuery configures a polymorphic query over an Ontology Interface (e.g. "work_item").
type OntologyInterfaceQuery struct {
	Namespace string                    `json:"namespace,omitempty"`
	Interface string                    `json:"interface"`
	Filters   []OntologyInterfaceFilter `json:"filters,omitempty"`
	Limit     int                       `json:"limit,omitempty"`
}

// OntologyInterfaceItem is a single OSP-filtered, PSP-masked entity projected onto an Ontology Interface.
type OntologyInterfaceItem struct {
	URI         string         `json:"uri"`
	OntologyURI string         `json:"ontology_uri,omitempty"`
	Namespace   string         `json:"namespace,omitempty"`
	ObjectType  string         `json:"object_type,omitempty"`
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	BackingKind string         `json:"backing_kind,omitempty"`
	Properties  map[string]any `json:"properties,omitempty"`
	UpdatedAt   *time.Time     `json:"updated_at,omitempty"`
}

// OntologyInterfaceQuerier resolves polymorphic work items from ext-pm or external PM connectors
// for Context Pack Section 7 ("tasks") without hardcoding any PM implementation.
type OntologyInterfaceQuerier interface {
	QueryInterface(ctx context.Context, spaceID, spaceSlug string, principal extsdk.Principal, query OntologyInterfaceQuery) ([]OntologyInterfaceItem, error)
}

// SourceACLChecker optionally checks whether principal may read a linked source URI.
type SourceACLChecker func(ctx context.Context, principal extsdk.Principal, project *Project, targetURI string) bool

// EvidenceFetcher optionally resolves live source evidence items for ACL-authorized links.
type EvidenceFetcher func(ctx context.Context, principal extsdk.Principal, project *Project, links []ProjectLink, query string) ([]ContextSectionItem, error)

// SessionSummary represents a read-only conversation summary contributed to Context Pack Section 6.
type SessionSummary struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	SummaryText   string `json:"summary_text"`
	MemoryVersion int    `json:"memory_version"`
	Citation      string `json:"citation,omitempty"`
}

// SessionSummaryFetcher optionally supplies recent conversation summaries for Section 6 ("sessions").
type SessionSummaryFetcher func(ctx context.Context, principal extsdk.Principal, project *Project, recencyDays, limit int) ([]SessionSummary, error)

// Validation helpers.

func IsValidStatus(s string) bool {
	return s == StatusActive || s == StatusPaused || s == StatusArchived
}

func IsValidVisibility(v string) bool {
	return v == VisibilitySpace || v == VisibilityPrivate
}

func IsValidMemberRole(r string) bool {
	return r == MemberRoleOwner || r == MemberRoleEditor || r == MemberRoleViewer
}

func IsValidLinkRelation(r string) bool {
	switch r {
	case RelationSource, RelationDeliverable, RelationDecision, RelationReference, RelationTask, RelationStakeholder:
		return true
	default:
		return false
	}
}

func IsValidMemoryKind(k string) bool {
	switch k {
	case MemoryKindDecision, MemoryKindConstraint, MemoryKindFact, MemoryKindGlossary,
		MemoryKindStakeholder, MemoryKindLesson, MemoryKindOpenQuestion:
		return true
	default:
		return false
	}
}

func IsValidMemoryStatus(s string) bool {
	switch s {
	case MemoryStatusProposed, MemoryStatusActive, MemoryStatusSuperseded, MemoryStatusRejected, MemoryStatusArchived:
		return true
	default:
		return false
	}
}

func IsValidAuthority(a string) bool {
	return a == AuthorityHuman || a == AuthorityAgent || a == AuthorityInferred
}

// ValidateTargetURI strictly validates that raw is either a canonical fdb:// ResourceURI
// or a safe https:// URL without control characters or embedded credentials.
func ValidateTargetURI(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w: target_uri is required", ErrInvalidInput)
	}
	if len(trimmed) > 2048 {
		return fmt.Errorf("%w: target_uri exceeds 2048 bytes", ErrInvalidInput)
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c <= 0x20 || c == 0x7f {
			return fmt.Errorf("%w: target_uri contains control or whitespace character", ErrInvalidInput)
		}
	}
	if strings.HasPrefix(trimmed, extsdk.URIScheme) {
		if _, err := extsdk.ParseURI(trimmed); err != nil {
			return fmt.Errorf("%w: invalid fdb:// URI: %v", ErrInvalidInput, err)
		}
		return nil
	}
	if strings.HasPrefix(trimmed, "https://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return fmt.Errorf("%w: invalid https:// URL: %v", ErrInvalidInput, err)
		}
		if u.Scheme != "https" || strings.TrimSpace(u.Host) == "" {
			return fmt.Errorf("%w: https:// URL requires a valid host", ErrInvalidInput)
		}
		if u.User != nil {
			return fmt.Errorf("%w: https:// URL must not embed credentials", ErrInvalidInput)
		}
		return nil
	}
	return fmt.Errorf("%w: target_uri must start with fdb:// or https://", ErrInvalidInput)
}

// StripURIAnchor removes a trailing #fragment from a URI.
func StripURIAnchor(uri string) string {
	if idx := strings.IndexByte(uri, '#'); idx >= 0 {
		return uri[:idx]
	}
	return uri
}

// EscapeSQLLike escapes %, _, and \ for safe SQL ILIKE ... ESCAPE '\' queries.
func EscapeSQLLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ComputeMemoryDiff builds a deterministic structured diff between from (optional) and to.
func ComputeMemoryDiff(projectID string, from, to *ProjectMemory) *MemoryDiff {
	diff := &MemoryDiff{
		ProjectID:      projectID,
		ToMemoryID:     to.ID,
		ToVersion:      to.Version,
		ToTitle:        to.Title,
		ToKind:         to.Kind,
		ToAuthority:    to.Authority,
		AddedSources:   []string{},
		RemovedSources: []string{},
		Lines:          []DiffLine{},
	}

	var fromContent string
	fromSources := make(map[string]struct{})
	if from != nil {
		diff.FromMemoryID = from.ID
		diff.FromVersion = from.Version
		diff.FromTitle = from.Title
		diff.FromKind = from.Kind
		diff.FromAuthority = from.Authority
		diff.TitleChanged = from.Title != to.Title
		diff.KindChanged = from.Kind != to.Kind
		diff.AuthorityChanged = from.Authority != to.Authority
		fromContent = from.ContentMD
		for _, s := range from.SourceLinks {
			fromSources[s] = struct{}{}
		}
	} else {
		diff.TitleChanged = true
		diff.KindChanged = true
		diff.AuthorityChanged = true
	}

	toSources := make(map[string]struct{}, len(to.SourceLinks))
	for _, s := range to.SourceLinks {
		toSources[s] = struct{}{}
		if _, exists := fromSources[s]; !exists {
			diff.AddedSources = append(diff.AddedSources, s)
		}
	}
	if from != nil {
		for _, s := range from.SourceLinks {
			if _, exists := toSources[s]; !exists {
				diff.RemovedSources = append(diff.RemovedSources, s)
			}
		}
	}

	diff.Lines = computeLineDiff(splitDiffLines(fromContent), splitDiffLines(to.ContentMD))
	var b strings.Builder
	fromLabel := "empty"
	if from != nil {
		fromLabel = fmt.Sprintf("v%d:%s", from.Version, from.ID)
	}
	fmt.Fprintf(&b, "--- %s\n+++ v%d:%s\n", fromLabel, to.Version, to.ID)
	for _, ln := range diff.Lines {
		switch ln.Op {
		case "add":
			b.WriteString("+ " + ln.Text + "\n")
		case "del":
			b.WriteString("- " + ln.Text + "\n")
		default:
			b.WriteString("  " + ln.Text + "\n")
		}
	}
	diff.UnifiedDiff = strings.TrimRight(b.String(), "\n")
	return diff
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(s, "\n")
}

// computeLineDiff computes an LCS line diff (bounded for huge inputs to stay O(1) memory).
func computeLineDiff(a, b []string) []DiffLine {
	const maxMatrixCells = 250000
	if len(a) == 0 {
		out := make([]DiffLine, 0, len(b))
		for _, ln := range b {
			out = append(out, DiffLine{Op: "add", Text: ln})
		}
		return out
	}
	if len(b) == 0 {
		out := make([]DiffLine, 0, len(a))
		for _, ln := range a {
			out = append(out, DiffLine{Op: "del", Text: ln})
		}
		return out
	}
	if len(a)*len(b) > maxMatrixCells {
		out := make([]DiffLine, 0, len(a)+len(b))
		for _, ln := range a {
			out = append(out, DiffLine{Op: "del", Text: ln})
		}
		for _, ln := range b {
			out = append(out, DiffLine{Op: "add", Text: ln})
		}
		return out
	}

	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	out := make([]DiffLine, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		if a[i] == b[j] {
			out = append(out, DiffLine{Op: "equal", Text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			out = append(out, DiffLine{Op: "del", Text: a[i]})
			i++
		} else {
			out = append(out, DiffLine{Op: "add", Text: b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, DiffLine{Op: "del", Text: a[i]})
	}
	for ; j < m; j++ {
		out = append(out, DiffLine{Op: "add", Text: b[j]})
	}
	return out
}
