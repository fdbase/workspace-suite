package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// SchemaName is the dedicated isolated PostgreSQL schema for workspace-projects.
	SchemaName = "app_workspace_projects"
)

var (
	ErrNotFound     = errors.New("workspace-projects: resource not found")
	ErrInvalidInput = errors.New("workspace-projects: invalid input")
	ErrForbidden    = errors.New("workspace-projects: access denied")
)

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

// ProjectMember represents a row in app_workspace_projects.project_members.
type ProjectMember struct {
	ProjectID string    `json:"project_id"`
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"` // "owner" | "editor" | "viewer"
	AddedBy   string    `json:"added_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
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
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// Store defines the persistence contract for workspace-projects.
type Store interface {
	CreateProject(ctx context.Context, proj Project) (*Project, error)
	GetProject(ctx context.Context, id string) (*Project, error)
	ListProjects(ctx context.Context, spaceSlug string) ([]Project, error)
	UpsertMember(ctx context.Context, member ProjectMember) (*ProjectMember, error)
	ListMembers(ctx context.Context, projectID string) ([]ProjectMember, error)
	IsMember(ctx context.Context, projectID, userID string) (bool, error)
	AddLink(ctx context.Context, link ProjectLink) (*ProjectLink, error)
	ListLinks(ctx context.Context, projectID string) ([]ProjectLink, error)
	ProposeMemory(ctx context.Context, mem ProjectMemory) (*ProjectMemory, error)
	ApproveMemory(ctx context.Context, projectID, memoryID, approverID string) (*ProjectMemory, error)
	ListMemories(ctx context.Context, projectID, status string) ([]ProjectMemory, error)
	MarkMemoryStaleBySourceURI(ctx context.Context, sourceURI, reason string) (int, error)
	SearchProjects(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Project, error)
	DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error)
	Ping(ctx context.Context) error
	Close()
}

// MemoryStore is a concurrency-safe in-memory Store for unit tests and local execution.
type MemoryStore struct {
	mu       sync.RWMutex
	projects map[string]Project
	members  map[string]map[string]ProjectMember
	links    map[string][]ProjectLink
	memories map[string]map[string]ProjectMemory
}

// NewMemoryStore initializes a new MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		projects: make(map[string]Project),
		members:  make(map[string]map[string]ProjectMember),
		links:    make(map[string][]ProjectLink),
		memories: make(map[string]map[string]ProjectMemory),
	}
}

func (m *MemoryStore) CreateProject(_ context.Context, proj Project) (*Project, error) {
	proj.Name = strings.TrimSpace(proj.Name)
	if proj.Name == "" {
		return nil, fmt.Errorf("%w: project name is required", ErrInvalidInput)
	}
	now := time.Now().UTC()
	if proj.ID == "" {
		proj.ID = suitekit.NewUUID()
	}
	if proj.Slug == "" {
		proj.Slug = slugify(proj.Name) + "-" + proj.ID[:6]
	}
	if proj.Status == "" {
		proj.Status = "active"
	}
	if proj.Visibility == "" {
		proj.Visibility = "space"
	}
	if proj.ContextPolicy == nil {
		proj.ContextPolicy = map[string]any{"budget_tokens": 32000, "recency_days": 90}
	}
	proj.CreatedAt = now
	proj.UpdatedAt = now

	m.mu.Lock()
	defer m.mu.Unlock()
	m.projects[proj.ID] = proj
	if proj.OwnerID != "" {
		if m.members[proj.ID] == nil {
			m.members[proj.ID] = make(map[string]ProjectMember)
		}
		m.members[proj.ID][proj.OwnerID] = ProjectMember{
			ProjectID: proj.ID,
			UserID:    proj.OwnerID,
			Role:      "owner",
			AddedBy:   proj.OwnerID,
			CreatedAt: now,
		}
	}
	cp := proj
	return &cp, nil
}

func (m *MemoryStore) GetProject(_ context.Context, id string) (*Project, error) {
	m.mu.RLock()
	proj, ok := m.projects[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := proj
	return &cp, nil
}

func (m *MemoryStore) ListProjects(_ context.Context, spaceSlug string) ([]Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Project, 0, len(m.projects))
	for _, p := range m.projects {
		if spaceSlug != "" && p.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryStore) UpsertMember(_ context.Context, member ProjectMember) (*ProjectMember, error) {
	if member.ProjectID == "" || member.UserID == "" {
		return nil, fmt.Errorf("%w: project_id and user_id are required", ErrInvalidInput)
	}
	if member.Role == "" {
		member.Role = "viewer"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[member.ProjectID]; !ok {
		return nil, ErrNotFound
	}
	if m.members[member.ProjectID] == nil {
		m.members[member.ProjectID] = make(map[string]ProjectMember)
	}
	member.CreatedAt = time.Now().UTC()
	m.members[member.ProjectID][member.UserID] = member
	cp := member
	return &cp, nil
}

func (m *MemoryStore) ListMembers(_ context.Context, projectID string) ([]ProjectMember, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ProjectMember, 0, len(m.members[projectID]))
	for _, mem := range m.members[projectID] {
		out = append(out, mem)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out, nil
}

func (m *MemoryStore) IsMember(_ context.Context, projectID, userID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	proj, ok := m.projects[projectID]
	if !ok {
		return false, ErrNotFound
	}
	if userID != "" && proj.OwnerID == userID {
		return true, nil
	}
	_, ok = m.members[projectID][userID]
	return ok, nil
}

func (m *MemoryStore) AddLink(_ context.Context, link ProjectLink) (*ProjectLink, error) {
	if err := validateProjectLink(&link); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	proj, ok := m.projects[link.ProjectID]
	if !ok {
		return nil, ErrNotFound
	}
	if link.ID == "" {
		link.ID = suitekit.NewUUID()
	}
	if link.OrgID == "" {
		link.OrgID = proj.OrgID
	}
	if link.SpaceID == "" {
		link.SpaceID = proj.SpaceID
	}
	link.CreatedAt = time.Now().UTC()
	for i, existing := range m.links[link.ProjectID] {
		if existing.TargetURI == link.TargetURI {
			m.links[link.ProjectID][i] = link
			cp := link
			return &cp, nil
		}
	}
	m.links[link.ProjectID] = append(m.links[link.ProjectID], link)
	cp := link
	return &cp, nil
}

func (m *MemoryStore) ListLinks(_ context.Context, projectID string) ([]ProjectLink, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := append([]ProjectLink(nil), m.links[projectID]...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) ProposeMemory(_ context.Context, mem ProjectMemory) (*ProjectMemory, error) {
	if err := validateProjectMemory(&mem); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	proj, ok := m.projects[mem.ProjectID]
	if !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	if mem.ID == "" {
		mem.ID = suitekit.NewUUID()
	}
	if mem.OrgID == "" {
		mem.OrgID = proj.OrgID
	}
	mem.Status = "proposed"
	if mem.Version <= 0 {
		mem.Version = 1
	}
	mem.CreatedAt = now
	mem.UpdatedAt = now
	if m.memories[mem.ProjectID] == nil {
		m.memories[mem.ProjectID] = make(map[string]ProjectMemory)
	}
	m.memories[mem.ProjectID][mem.ID] = mem
	cp := mem
	return &cp, nil
}

func (m *MemoryStore) ApproveMemory(_ context.Context, projectID, memoryID, approverID string) (*ProjectMemory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	proj, ok := m.projects[projectID]
	if !ok {
		return nil, ErrNotFound
	}
	memMap := m.memories[projectID]
	mem, ok := memMap[memoryID]
	if !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	if mem.SupersedesID != "" {
		if old, exists := memMap[mem.SupersedesID]; exists {
			old.Status = "superseded"
			old.UpdatedAt = now
			memMap[old.ID] = old
		}
	}
	mem.Status = "active"
	mem.ApprovedBy = approverID
	mem.ApprovedAt = &now
	mem.UpdatedAt = now
	memMap[mem.ID] = mem
	proj.MemoryVersion++
	proj.UpdatedAt = now
	m.projects[projectID] = proj
	cp := mem
	return &cp, nil
}

func (m *MemoryStore) ListMemories(_ context.Context, projectID, status string) ([]ProjectMemory, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ProjectMemory, 0, len(m.memories[projectID]))
	for _, mem := range m.memories[projectID] {
		if status != "" && mem.Status != status {
			continue
		}
		out = append(out, mem)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryStore) MarkMemoryStaleBySourceURI(_ context.Context, sourceURI, reason string) (int, error) {
	sourceURI = strings.TrimSpace(sourceURI)
	if sourceURI == "" {
		return 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	marked := 0
	now := time.Now().UTC()
	for pid, memMap := range m.memories {
		for mid, mem := range memMap {
			if mem.Status != "active" {
				continue
			}
			for _, src := range mem.SourceLinks {
				if src == sourceURI {
					mem.Stale = true
					mem.StaleReason = reason
					mem.UpdatedAt = now
					memMap[mid] = mem
					m.memories[pid] = memMap
					marked++
					break
				}
			}
		}
	}
	return marked, nil
}

func (m *MemoryStore) SearchProjects(_ context.Context, query string, spaceSlugs []string, limit int) ([]Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(query))
	allowed := make(map[string]struct{}, len(spaceSlugs))
	for _, s := range spaceSlugs {
		if s = strings.TrimSpace(s); s != "" {
			allowed[s] = struct{}{}
		}
	}
	out := make([]Project, 0)
	for _, p := range m.projects {
		if len(allowed) > 0 {
			if _, ok := allowed[p.SpaceSlug]; !ok {
				continue
			}
		}
		matched := q == "" || strings.Contains(strings.ToLower(p.Name), q) || strings.Contains(strings.ToLower(p.BriefMD), q)
		if !matched {
			for _, mem := range m.memories[p.ID] {
				if mem.Status == "active" && (strings.Contains(strings.ToLower(mem.Title), q) || strings.Contains(strings.ToLower(mem.ContentMD), q)) {
					matched = true
					break
				}
			}
		}
		if matched {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) DeleteBySpace(_ context.Context, spaceID, spaceSlug string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for id, p := range m.projects {
		if (spaceID != "" && p.SpaceID == spaceID) || (spaceSlug != "" && p.SpaceSlug == spaceSlug) {
			delete(m.projects, id)
			delete(m.members, id)
			delete(m.links, id)
			delete(m.memories, id)
			removed++
		}
	}
	return removed, nil
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

func validateProjectLink(link *ProjectLink) error {
	link.TargetURI = strings.TrimSpace(link.TargetURI)
	if link.ProjectID == "" || link.TargetURI == "" {
		return fmt.Errorf("%w: project_id and target_uri are required", ErrInvalidInput)
	}
	if !strings.HasPrefix(link.TargetURI, "fdb://") && !strings.HasPrefix(link.TargetURI, "https://") {
		return fmt.Errorf("%w: target_uri must start with fdb:// or https://", ErrInvalidInput)
	}
	if link.Relation == "" {
		link.Relation = "source"
	}
	if link.Weight <= 0 {
		link.Weight = 1.0
	}
	return nil
}

func validateProjectMemory(mem *ProjectMemory) error {
	mem.Title = strings.TrimSpace(mem.Title)
	mem.ContentMD = strings.TrimSpace(mem.ContentMD)
	if mem.ProjectID == "" || mem.Title == "" || mem.ContentMD == "" {
		return fmt.Errorf("%w: project_id, title, and content_md are required", ErrInvalidInput)
	}
	if mem.Kind == "" {
		mem.Kind = "decision"
	}
	if mem.Authority == "" {
		mem.Authority = "agent"
	}
	if mem.Confidence <= 0 {
		mem.Confidence = 0.7
	}
	if mem.SourceLinks == nil {
		mem.SourceLinks = []string{}
	}
	return nil
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == ' ' || r == '-' || r == '_' {
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "project"
	}
	return out
}

// PGStore persists workspace-projects strictly inside app_workspace_projects.*.
type PGStore struct {
	pool                 *pgxpool.Pool
	projectsHasSpaceSlug bool
}

// NewPGStore opens a pgxpool.Pool, applies app_workspace_projects migration SQL (safely
// tolerating non-owner DDL on tables adopted via migrate-adopt-external), and inspects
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
		pool:                 pool,
		projectsHasSpaceSlug: cols.Has("projects", "space_slug"),
	}
}

func (s *PGStore) projectSpaceSlugExpr() string {
	if s.projectsHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close()                         { s.pool.Close() }

func (s *PGStore) CreateProject(ctx context.Context, proj Project) (*Project, error) {
	proj.Name = strings.TrimSpace(proj.Name)
	if proj.Name == "" {
		return nil, fmt.Errorf("%w: project name is required", ErrInvalidInput)
	}
	if proj.ID == "" {
		proj.ID = suitekit.NewUUID()
	}
	if proj.OrgID == "" {
		proj.OrgID = suitekit.NewUUID()
	}
	if proj.SpaceID == "" {
		proj.SpaceID = suitekit.NewUUID()
	}
	if proj.Slug == "" {
		proj.Slug = slugify(proj.Name) + "-" + proj.ID[:6]
	}
	if proj.Status == "" {
		proj.Status = "active"
	}
	if proj.Visibility == "" {
		proj.Visibility = "space"
	}
	if proj.ContextPolicy == nil {
		proj.ContextPolicy = map[string]any{"budget_tokens": 32000, "recency_days": 90}
	}
	policyRaw, _ := json.Marshal(proj.ContextPolicy)

	var err error
	if s.projectsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_projects.projects
  (id, org_id, space_id, space_slug, slug, name, brief_md, status, visibility, owner_id, context_policy)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::uuid,$11)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			proj.ID, proj.OrgID, proj.SpaceID, proj.SpaceSlug, proj.Slug, proj.Name,
			proj.BriefMD, proj.Status, proj.Visibility, proj.OwnerID, policyRaw,
		).Scan(&proj.CreatedAt, &proj.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_projects.projects
  (id, org_id, space_id, slug, name, brief_md, status, visibility, owner_id, context_policy)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,'')::uuid,$10)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			proj.ID, proj.OrgID, proj.SpaceID, proj.Slug, proj.Name,
			proj.BriefMD, proj.Status, proj.Visibility, proj.OwnerID, policyRaw,
		).Scan(&proj.CreatedAt, &proj.UpdatedAt)
	}
	if err != nil {
		return nil, fmt.Errorf("insert project: %w", err)
	}
	if proj.OwnerID != "" {
		_, _ = s.UpsertMember(ctx, ProjectMember{
			ProjectID: proj.ID,
			UserID:    proj.OwnerID,
			Role:      "owner",
			AddedBy:   proj.OwnerID,
		})
	}
	return &proj, nil
}

func (s *PGStore) GetProject(ctx context.Context, id string) (*Project, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, slug, name, brief_md,
       status, visibility, COALESCE(owner_id::text, ''), context_policy, memory_version, created_at, updated_at
FROM app_workspace_projects.projects
WHERE id = $1::uuid`, s.projectSpaceSlugExpr())
	var p Project
	var policyRaw []byte
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&p.ID, &p.OrgID, &p.SpaceID, &p.SpaceSlug, &p.Slug, &p.Name, &p.BriefMD,
		&p.Status, &p.Visibility, &p.OwnerID, &policyRaw, &p.MemoryVersion, &p.CreatedAt, &p.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(policyRaw, &p.ContextPolicy)
	return &p, nil
}

func (s *PGStore) ListProjects(ctx context.Context, spaceSlug string) ([]Project, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if s.projectsHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, slug, name, brief_md,
       status, visibility, COALESCE(owner_id::text, ''), context_policy, memory_version, created_at, updated_at
FROM app_workspace_projects.projects
WHERE ($1 = '' OR space_slug = $1)
ORDER BY updated_at DESC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, slug, name, brief_md,
       status, visibility, COALESCE(owner_id::text, ''), context_policy, memory_version, created_at, updated_at
FROM app_workspace_projects.projects
ORDER BY updated_at DESC`
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjects(rows)
}

func (s *PGStore) UpsertMember(ctx context.Context, member ProjectMember) (*ProjectMember, error) {
	if member.ProjectID == "" || member.UserID == "" {
		return nil, fmt.Errorf("%w: project_id and user_id are required", ErrInvalidInput)
	}
	if member.Role == "" {
		member.Role = "viewer"
	}
	const q = `
INSERT INTO app_workspace_projects.project_members (project_id, user_id, role, added_by)
VALUES ($1::uuid, $2::uuid, $3, NULLIF($4,'')::uuid)
ON CONFLICT (project_id, user_id) DO UPDATE SET role = EXCLUDED.role, updated_at = now()
RETURNING created_at`
	if err := s.pool.QueryRow(ctx, q, member.ProjectID, member.UserID, member.Role, member.AddedBy).Scan(&member.CreatedAt); err != nil {
		return nil, err
	}
	return &member, nil
}

func (s *PGStore) ListMembers(ctx context.Context, projectID string) ([]ProjectMember, error) {
	if !suitekit.IsUUID(projectID) {
		return []ProjectMember{}, nil
	}
	const q = `
SELECT project_id::text, user_id::text, role, COALESCE(added_by::text, ''), created_at
FROM app_workspace_projects.project_members
WHERE project_id = $1::uuid
ORDER BY user_id ASC`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectMember
	for rows.Next() {
		var mem ProjectMember
		if err := rows.Scan(&mem.ProjectID, &mem.UserID, &mem.Role, &mem.AddedBy, &mem.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, mem)
	}
	return out, rows.Err()
}

func (s *PGStore) IsMember(ctx context.Context, projectID, userID string) (bool, error) {
	if !suitekit.IsUUID(projectID) {
		return false, ErrNotFound
	}
	if !suitekit.IsUUID(strings.TrimSpace(userID)) {
		return false, nil
	}
	const q = `
SELECT EXISTS (
  SELECT 1 FROM app_workspace_projects.projects WHERE id = $1::uuid AND owner_id = NULLIF($2, '')::uuid
  UNION ALL
  SELECT 1 FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND user_id = NULLIF($2, '')::uuid
)`
	var exists bool
	if err := s.pool.QueryRow(ctx, q, projectID, userID).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func (s *PGStore) AddLink(ctx context.Context, link ProjectLink) (*ProjectLink, error) {
	if err := validateProjectLink(&link); err != nil {
		return nil, err
	}
	proj, err := s.GetProject(ctx, link.ProjectID)
	if err != nil {
		return nil, err
	}
	if link.ID == "" {
		link.ID = suitekit.NewUUID()
	}
	if link.OrgID == "" {
		link.OrgID = proj.OrgID
	}
	if link.SpaceID == "" {
		link.SpaceID = proj.SpaceID
	}
	const q = `
INSERT INTO app_workspace_projects.project_links
  (id, org_id, space_id, project_id, target_uri, relation, pinned, weight, note, added_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::uuid)
ON CONFLICT (project_id, target_uri) DO UPDATE
SET relation = EXCLUDED.relation, pinned = EXCLUDED.pinned, weight = EXCLUDED.weight, note = EXCLUDED.note
RETURNING id::text, created_at`
	if err := s.pool.QueryRow(ctx, q,
		link.ID, link.OrgID, link.SpaceID, link.ProjectID, link.TargetURI, link.Relation,
		link.Pinned, link.Weight, link.Note, link.AddedBy,
	).Scan(&link.ID, &link.CreatedAt); err != nil {
		return nil, err
	}
	return &link, nil
}

func (s *PGStore) ListLinks(ctx context.Context, projectID string) ([]ProjectLink, error) {
	if !suitekit.IsUUID(projectID) {
		return []ProjectLink{}, nil
	}
	const q = `
SELECT id::text, org_id::text, space_id::text, project_id::text, target_uri, relation, pinned, weight, note, COALESCE(added_by::text, ''), created_at
FROM app_workspace_projects.project_links
WHERE project_id = $1::uuid
ORDER BY pinned DESC, weight DESC, created_at DESC`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectLink
	for rows.Next() {
		var l ProjectLink
		if err := rows.Scan(&l.ID, &l.OrgID, &l.SpaceID, &l.ProjectID, &l.TargetURI, &l.Relation, &l.Pinned, &l.Weight, &l.Note, &l.AddedBy, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *PGStore) ProposeMemory(ctx context.Context, mem ProjectMemory) (*ProjectMemory, error) {
	if err := validateProjectMemory(&mem); err != nil {
		return nil, err
	}
	proj, err := s.GetProject(ctx, mem.ProjectID)
	if err != nil {
		return nil, err
	}
	if mem.ID == "" {
		mem.ID = suitekit.NewUUID()
	}
	if mem.OrgID == "" {
		mem.OrgID = proj.OrgID
	}
	mem.Status = "proposed"
	if mem.Version <= 0 {
		mem.Version = 1
	}
	sourcesJSON, _ := json.Marshal(mem.SourceLinks)
	const q = `
INSERT INTO app_workspace_projects.project_memory
  (id, org_id, project_id, kind, title, content_md, status, authority, confidence, source_links, supersedes_id, version, search_tokens, proposed_by)
VALUES ($1,$2,$3,$4,$5,$6,'proposed',$7,$8,$9,NULLIF($10,'')::uuid,$11,to_tsvector('simple', $5 || ' ' || $6),NULLIF($12,'')::uuid)
RETURNING created_at, updated_at`
	if err := s.pool.QueryRow(ctx, q,
		mem.ID, mem.OrgID, mem.ProjectID, mem.Kind, mem.Title, mem.ContentMD,
		mem.Authority, mem.Confidence, sourcesJSON, mem.SupersedesID, mem.Version, mem.ProposedBy,
	).Scan(&mem.CreatedAt, &mem.UpdatedAt); err != nil {
		return nil, err
	}
	return &mem, nil
}

func (s *PGStore) ApproveMemory(ctx context.Context, projectID, memoryID, approverID string) (*ProjectMemory, error) {
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const sel = `
SELECT id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
       source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason, COALESCE(proposed_by::text, ''), created_at
FROM app_workspace_projects.project_memory
WHERE id = $1::uuid AND project_id = $2::uuid`
	var mem ProjectMemory
	var srcRaw []byte
	err = tx.QueryRow(ctx, sel, memoryID, projectID).Scan(
		&mem.ID, &mem.OrgID, &mem.ProjectID, &mem.Kind, &mem.Title, &mem.ContentMD, &mem.Status,
		&mem.Authority, &mem.Confidence, &srcRaw, &mem.SupersedesID, &mem.Version, &mem.Stale, &mem.StaleReason, &mem.ProposedBy, &mem.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(srcRaw, &mem.SourceLinks)

	if mem.SupersedesID != "" {
		_, err = tx.Exec(ctx, `UPDATE app_workspace_projects.project_memory SET status='superseded', updated_at=now() WHERE id=$1::uuid`, mem.SupersedesID)
		if err != nil {
			return nil, err
		}
	}
	var approvedAt time.Time
	err = tx.QueryRow(ctx, `
UPDATE app_workspace_projects.project_memory
SET status='active', approved_by=NULLIF($2,'')::uuid, approved_at=now(), updated_at=now()
WHERE id=$1::uuid
RETURNING approved_at, updated_at`, memoryID, approverID).Scan(&approvedAt, &mem.UpdatedAt)
	if err != nil {
		return nil, err
	}
	mem.Status = "active"
	mem.ApprovedBy = approverID
	mem.ApprovedAt = &approvedAt

	if _, err := tx.Exec(ctx, `UPDATE app_workspace_projects.projects SET memory_version = memory_version + 1, updated_at = now() WHERE id = $1::uuid`, projectID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &mem, nil
}

func (s *PGStore) ListMemories(ctx context.Context, projectID, status string) ([]ProjectMemory, error) {
	if !suitekit.IsUUID(projectID) {
		return []ProjectMemory{}, nil
	}
	const q = `
SELECT id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
       source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
       COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, created_at, updated_at
FROM app_workspace_projects.project_memory
WHERE project_id = $1::uuid AND ($2 = '' OR status = $2)
ORDER BY updated_at DESC`
	rows, err := s.pool.Query(ctx, q, projectID, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectMemory
	for rows.Next() {
		var mem ProjectMemory
		var srcRaw []byte
		if err := rows.Scan(
			&mem.ID, &mem.OrgID, &mem.ProjectID, &mem.Kind, &mem.Title, &mem.ContentMD, &mem.Status,
			&mem.Authority, &mem.Confidence, &srcRaw, &mem.SupersedesID, &mem.Version, &mem.Stale, &mem.StaleReason,
			&mem.ProposedBy, &mem.ApprovedBy, &mem.ApprovedAt, &mem.CreatedAt, &mem.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(srcRaw, &mem.SourceLinks)
		out = append(out, mem)
	}
	return out, rows.Err()
}

func (s *PGStore) MarkMemoryStaleBySourceURI(ctx context.Context, sourceURI, reason string) (int, error) {
	raw, _ := json.Marshal([]string{sourceURI})
	const q = `
UPDATE app_workspace_projects.project_memory
SET stale = true, stale_reason = $2, updated_at = now()
WHERE status = 'active' AND source_links @> $1::jsonb`
	ct, err := s.pool.Exec(ctx, q, raw, reason)
	if err != nil {
		return 0, err
	}
	return int(ct.RowsAffected()), nil
}

func (s *PGStore) SearchProjects(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Project, error) {
	if limit <= 0 {
		limit = 20
	}
	if spaceSlugs == nil {
		spaceSlugs = []string{}
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.projectsHasSpaceSlug {
		const q = `
SELECT p.id::text, p.org_id::text, p.space_id::text, p.space_slug, p.slug, p.name, p.brief_md,
       p.status, p.visibility, COALESCE(p.owner_id::text, ''), p.context_policy, p.memory_version, p.created_at, p.updated_at
FROM app_workspace_projects.projects p
WHERE (COALESCE(cardinality($1::text[]), 0) = 0 OR p.space_slug = ANY($1::text[]))
  AND (
    $2 = ''
    OR p.name ILIKE '%' || $2 || '%'
    OR p.brief_md ILIKE '%' || $2 || '%'
    OR EXISTS (
      SELECT 1
      FROM app_workspace_projects.project_memory m
      WHERE m.project_id = p.id
        AND m.status = 'active'
        AND (m.title ILIKE '%' || $2 || '%' OR m.content_md ILIKE '%' || $2 || '%')
    )
  )
ORDER BY p.updated_at DESC
LIMIT $3`
		rows, err = s.pool.Query(ctx, q, spaceSlugs, query, limit)
	} else {
		const q = `
SELECT p.id::text, p.org_id::text, p.space_id::text, ''::text, p.slug, p.name, p.brief_md,
       p.status, p.visibility, COALESCE(p.owner_id::text, ''), p.context_policy, p.memory_version, p.created_at, p.updated_at
FROM app_workspace_projects.projects p
WHERE (
    $1 = ''
    OR p.name ILIKE '%' || $1 || '%'
    OR p.brief_md ILIKE '%' || $1 || '%'
    OR EXISTS (
      SELECT 1
      FROM app_workspace_projects.project_memory m
      WHERE m.project_id = p.id
        AND m.status = 'active'
        AND (m.title ILIKE '%' || $1 || '%' OR m.content_md ILIKE '%' || $1 || '%')
    )
  )
ORDER BY p.updated_at DESC
LIMIT $2`
		rows, err = s.pool.Query(ctx, q, query, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjects(rows)
}

func (s *PGStore) DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error) {
	if !suitekit.IsUUID(spaceID) {
		spaceID = ""
	}
	spaceSlug = strings.TrimSpace(spaceSlug)
	if s.projectsHasSpaceSlug {
		if spaceID == "" && spaceSlug == "" {
			return 0, nil
		}
		const q = `DELETE FROM app_workspace_projects.projects WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`
		ct, err := s.pool.Exec(ctx, q, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		return int(ct.RowsAffected()), nil
	}
	if spaceID == "" {
		return 0, nil
	}
	const q = `DELETE FROM app_workspace_projects.projects WHERE space_id = $1::uuid`
	ct, err := s.pool.Exec(ctx, q, spaceID)
	if err != nil {
		return 0, err
	}
	return int(ct.RowsAffected()), nil
}

func scanProjects(rows pgx.Rows) ([]Project, error) {
	var out []Project
	for rows.Next() {
		var p Project
		var policyRaw []byte
		if err := rows.Scan(
			&p.ID, &p.OrgID, &p.SpaceID, &p.SpaceSlug, &p.Slug, &p.Name, &p.BriefMD,
			&p.Status, &p.Visibility, &p.OwnerID, &policyRaw, &p.MemoryVersion, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(policyRaw, &p.ContextPolicy)
		out = append(out, p)
	}
	return out, rows.Err()
}
