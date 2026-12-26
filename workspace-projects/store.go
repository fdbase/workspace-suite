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

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store defines the persistence contract for workspace-projects.
type Store interface {
	CreateProject(ctx context.Context, proj Project) (*Project, error)
	GetProject(ctx context.Context, id string) (*Project, error)
	ListProjects(ctx context.Context, spaceSlug string) ([]Project, error)
	UpdateProject(ctx context.Context, projectID string, in UpdateProjectInput) (*Project, error)
	DeleteProject(ctx context.Context, projectID string) error

	UpsertMember(ctx context.Context, member ProjectMember) (*ProjectMember, error)
	RemoveMember(ctx context.Context, projectID, userID string) error
	ListMembers(ctx context.Context, projectID string) ([]ProjectMember, error)
	IsMember(ctx context.Context, projectID, userID string) (bool, error)
	GetMemberRole(ctx context.Context, projectID, userID string) (role string, isMember bool, err error)

	AddLink(ctx context.Context, link ProjectLink) (*ProjectLink, error)
	UpdateLink(ctx context.Context, in UpdateLinkInput) (*ProjectLink, error)
	DeleteLink(ctx context.Context, projectID, linkID string) error
	ListLinks(ctx context.Context, projectID string) ([]ProjectLink, error)

	ProposeMemory(ctx context.Context, mem ProjectMemory) (*ProjectMemory, error)
	GetMemory(ctx context.Context, projectID, memoryID string) (*ProjectMemory, error)
	GetMemoryByID(ctx context.Context, memoryID string) (*ProjectMemory, error)
	ApproveMemory(ctx context.Context, projectID, memoryID, approverID string) (*ProjectMemory, error)
	RejectMemory(ctx context.Context, projectID, memoryID, reviewerID string) (*ProjectMemory, error)
	ArchiveMemory(ctx context.Context, projectID, memoryID, actorID string) (*ProjectMemory, error)
	UpdateMemoryExpiry(ctx context.Context, projectID, memoryID string, expiresAt *time.Time) (*ProjectMemory, error)
	ListMemories(ctx context.Context, projectID, status string) ([]ProjectMemory, error)
	ListMemoriesFiltered(ctx context.Context, filter ListMemoriesFilter) ([]ProjectMemory, error)
	MarkMemoryStaleBySourceURI(ctx context.Context, sourceURI, reason string) (int, error)

	SearchProjects(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Project, error)
	SearchProjectsAuthorized(ctx context.Context, principal extsdk.Principal, query string, spaceSlugs []string, limit int) ([]Project, error)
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
	} else {
		proj.Slug = strings.ToLower(strings.TrimSpace(proj.Slug))
		if !reProjectSlug.MatchString(proj.Slug) {
			return nil, fmt.Errorf("%w: invalid project slug %q", ErrInvalidInput, proj.Slug)
		}
	}
	if proj.Status == "" {
		proj.Status = StatusActive
	}
	if !IsValidStatus(proj.Status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, proj.Status)
	}
	if proj.Visibility == "" {
		proj.Visibility = VisibilitySpace
	}
	if !IsValidVisibility(proj.Visibility) {
		return nil, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, proj.Visibility)
	}
	proj.ContextPolicy = NormalizeContextPolicyMap(proj.ContextPolicy)
	proj.CreatedAt = now
	proj.UpdatedAt = now

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.projects[proj.ID]; exists {
		return nil, fmt.Errorf("%w: project id %q already exists", ErrConflict, proj.ID)
	}
	m.projects[proj.ID] = proj
	if proj.OwnerID != "" {
		if m.members[proj.ID] == nil {
			m.members[proj.ID] = make(map[string]ProjectMember)
		}
		m.members[proj.ID][proj.OwnerID] = ProjectMember{
			ProjectID: proj.ID,
			UserID:    proj.OwnerID,
			Role:      MemberRoleOwner,
			AddedBy:   proj.OwnerID,
			CreatedAt: now,
			UpdatedAt: now,
		}
	}
	cp := cloneProject(proj)
	return &cp, nil
}

func (m *MemoryStore) GetProject(_ context.Context, id string) (*Project, error) {
	m.mu.RLock()
	proj, ok := m.projects[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneProject(proj)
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
		out = append(out, cloneProject(p))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) UpdateProject(_ context.Context, projectID string, in UpdateProjectInput) (*Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	proj, ok := m.projects[projectID]
	if !ok {
		return nil, ErrNotFound
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: project name cannot be empty", ErrInvalidInput)
		}
		proj.Name = name
	}
	if in.BriefMD != nil {
		proj.BriefMD = *in.BriefMD
	}
	if in.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*in.Status))
		if !IsValidStatus(st) {
			return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, *in.Status)
		}
		proj.Status = st
	}
	if in.Visibility != nil {
		vis := strings.ToLower(strings.TrimSpace(*in.Visibility))
		if !IsValidVisibility(vis) {
			return nil, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, *in.Visibility)
		}
		proj.Visibility = vis
	}
	if in.ContextPolicy != nil {
		proj.ContextPolicy = NormalizeContextPolicyMap(in.ContextPolicy)
	}
	now := time.Now().UTC()
	proj.UpdatedAt = now
	m.projects[projectID] = proj

	// Guard against locking everyone out when switching a project to private.
	if proj.Visibility == VisibilityPrivate {
		hasOwner := false
		for _, mem := range m.members[projectID] {
			if mem.Role == MemberRoleOwner {
				hasOwner = true
				break
			}
		}
		if !hasOwner {
			seedOwner := strings.TrimSpace(in.ActorID)
			if seedOwner == "" {
				seedOwner = strings.TrimSpace(proj.OwnerID)
			}
			if seedOwner != "" {
				if m.members[projectID] == nil {
					m.members[projectID] = make(map[string]ProjectMember)
				}
				m.members[projectID][seedOwner] = ProjectMember{
					ProjectID: projectID,
					UserID:    seedOwner,
					Role:      MemberRoleOwner,
					AddedBy:   seedOwner,
					CreatedAt: now,
					UpdatedAt: now,
				}
			}
		}
	}

	cp := cloneProject(proj)
	return &cp, nil
}

func (m *MemoryStore) DeleteProject(_ context.Context, projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[projectID]; !ok {
		return ErrNotFound
	}
	delete(m.projects, projectID)
	delete(m.members, projectID)
	delete(m.links, projectID)
	delete(m.memories, projectID)
	return nil
}

func (m *MemoryStore) UpsertMember(_ context.Context, member ProjectMember) (*ProjectMember, error) {
	member.ProjectID = strings.TrimSpace(member.ProjectID)
	member.UserID = strings.TrimSpace(member.UserID)
	if member.ProjectID == "" || member.UserID == "" {
		return nil, fmt.Errorf("%w: project_id and user_id are required", ErrInvalidInput)
	}
	member.Role = strings.ToLower(strings.TrimSpace(member.Role))
	if member.Role == "" {
		member.Role = MemberRoleViewer
	}
	if !IsValidMemberRole(member.Role) {
		return nil, fmt.Errorf("%w: invalid member role %q", ErrInvalidInput, member.Role)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	proj, ok := m.projects[member.ProjectID]
	if !ok {
		return nil, ErrNotFound
	}
	if m.members[member.ProjectID] == nil {
		m.members[member.ProjectID] = make(map[string]ProjectMember)
	}
	// Protect last owner of a private project from demotion, and transfer proj.OwnerID if demoting owner_id.
	if existing, exists := m.members[member.ProjectID][member.UserID]; exists && existing.Role == MemberRoleOwner && member.Role != MemberRoleOwner {
		nextOwner := ""
		for uid, mem := range m.members[member.ProjectID] {
			if uid != member.UserID && mem.Role == MemberRoleOwner {
				if nextOwner == "" || uid < nextOwner {
					nextOwner = uid
				}
			}
		}
		if proj.Visibility == VisibilityPrivate && nextOwner == "" {
			return nil, fmt.Errorf("%w: cannot demote the last owner of a private project", ErrInvalidState)
		}
		if strings.EqualFold(proj.OwnerID, member.UserID) {
			proj.OwnerID = nextOwner
			m.projects[member.ProjectID] = proj
		}
	}
	now := time.Now().UTC()
	if existing, exists := m.members[member.ProjectID][member.UserID]; exists {
		member.CreatedAt = existing.CreatedAt
	} else {
		member.CreatedAt = now
	}
	member.UpdatedAt = now
	m.members[member.ProjectID][member.UserID] = member
	cp := member
	return &cp, nil
}

func (m *MemoryStore) RemoveMember(_ context.Context, projectID, userID string) error {
	projectID = strings.TrimSpace(projectID)
	userID = strings.TrimSpace(userID)
	if projectID == "" || userID == "" {
		return fmt.Errorf("%w: project_id and user_id are required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	proj, ok := m.projects[projectID]
	if !ok {
		return ErrNotFound
	}
	existing, ok := m.members[projectID][userID]
	if !ok {
		return ErrNotFound
	}
	if existing.Role == MemberRoleOwner {
		nextOwner := ""
		for uid, mem := range m.members[projectID] {
			if uid != userID && mem.Role == MemberRoleOwner {
				if nextOwner == "" || uid < nextOwner {
					nextOwner = uid
				}
			}
		}
		if proj.Visibility == VisibilityPrivate && nextOwner == "" {
			return fmt.Errorf("%w: cannot remove the last owner of a private project", ErrInvalidState)
		}
		if strings.EqualFold(proj.OwnerID, userID) {
			proj.OwnerID = nextOwner
			proj.UpdatedAt = time.Now().UTC()
			m.projects[projectID] = proj
		}
	} else if strings.EqualFold(proj.OwnerID, userID) {
		proj.OwnerID = ""
		proj.UpdatedAt = time.Now().UTC()
		m.projects[projectID] = proj
	}
	delete(m.members[projectID], userID)
	return nil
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
	_, ok, err := m.GetMemberRole(context.Background(), projectID, userID)
	return ok, err
}

func (m *MemoryStore) GetMemberRole(_ context.Context, projectID, userID string) (string, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	proj, ok := m.projects[projectID]
	if !ok {
		return "", false, ErrNotFound
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "", false, nil
	}
	if mem, exists := m.members[projectID][userID]; exists {
		return mem.Role, true, nil
	}
	if proj.OwnerID != "" && proj.OwnerID == userID {
		return MemberRoleOwner, true, nil
	}
	return "", false, nil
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
			link.ID = existing.ID
			link.CreatedAt = existing.CreatedAt
			m.links[link.ProjectID][i] = link
			cp := link
			return &cp, nil
		}
	}
	m.links[link.ProjectID] = append(m.links[link.ProjectID], link)
	cp := link
	return &cp, nil
}

func (m *MemoryStore) UpdateLink(_ context.Context, in UpdateLinkInput) (*ProjectLink, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[in.ProjectID]; !ok {
		return nil, ErrNotFound
	}
	links := m.links[in.ProjectID]
	for i := range links {
		if links[i].ID == in.LinkID {
			if in.Relation != nil {
				rel := strings.ToLower(strings.TrimSpace(*in.Relation))
				if !IsValidLinkRelation(rel) {
					return nil, fmt.Errorf("%w: invalid link relation %q", ErrInvalidInput, *in.Relation)
				}
				links[i].Relation = rel
			}
			if in.Pinned != nil {
				links[i].Pinned = *in.Pinned
			}
			if in.Weight != nil {
				if *in.Weight < 0 {
					return nil, fmt.Errorf("%w: link weight must be >= 0", ErrInvalidInput)
				}
				links[i].Weight = *in.Weight
			}
			if in.Note != nil {
				links[i].Note = strings.TrimSpace(*in.Note)
			}
			cp := links[i]
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) DeleteLink(_ context.Context, projectID, linkID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[projectID]; !ok {
		return ErrNotFound
	}
	links := m.links[projectID]
	for i := range links {
		if links[i].ID == linkID {
			m.links[projectID] = append(links[:i], links[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryStore) ListLinks(_ context.Context, projectID string) ([]ProjectLink, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := append([]ProjectLink(nil), m.links[projectID]...)
	if out == nil {
		out = []ProjectLink{}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		if out[i].TargetURI != out[j].TargetURI {
			return out[i].TargetURI < out[j].TargetURI
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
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
	for _, mm := range m.memories {
		if _, exists := mm[mem.ID]; exists {
			return nil, fmt.Errorf("%w: memory id %q already exists", ErrConflict, mem.ID)
		}
	}
	mem.Status = MemoryStatusProposed
	// Always derive version server-side (prevent version spoofing).
	mem.Version = 1
	if mem.SupersedesID != "" {
		prev, exists := m.memories[mem.ProjectID][mem.SupersedesID]
		if !exists {
			return nil, fmt.Errorf("%w: superseded memory %q not found in project", ErrNotFound, mem.SupersedesID)
		}
		mem.Version = prev.Version + 1
	}
	mem.Stale = false
	mem.StaleReason = ""
	mem.ApprovedBy = ""
	mem.ApprovedAt = nil
	mem.CreatedAt = now
	mem.UpdatedAt = now
	if m.memories[mem.ProjectID] == nil {
		m.memories[mem.ProjectID] = make(map[string]ProjectMemory)
	}
	m.memories[mem.ProjectID][mem.ID] = cloneMemory(mem)
	cp := cloneMemory(mem)
	return &cp, nil
}

func (m *MemoryStore) GetMemory(_ context.Context, projectID, memoryID string) (*ProjectMemory, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	mem, ok := m.memories[projectID][memoryID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneMemory(mem)
	return &cp, nil
}

func (m *MemoryStore) GetMemoryByID(_ context.Context, memoryID string) (*ProjectMemory, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, memMap := range m.memories {
		if mem, ok := memMap[memoryID]; ok {
			cp := cloneMemory(mem)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) ApproveMemory(_ context.Context, projectID, memoryID, approverID string) (*ProjectMemory, error) {
	approverID = strings.TrimSpace(approverID)
	if approverID == "" {
		return nil, fmt.Errorf("%w: approver_id is required", ErrForbidden)
	}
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
	if mem.Status != MemoryStatusProposed {
		return nil, fmt.Errorf("%w: memory %q is in status %q, expected %q", ErrInvalidState, memoryID, mem.Status, MemoryStatusProposed)
	}
	if strings.TrimSpace(mem.ProposedBy) != "" && strings.EqualFold(strings.TrimSpace(mem.ProposedBy), approverID) {
		return nil, fmt.Errorf("%w: self-approval is forbidden; proposer cannot approve own memory", ErrForbidden)
	}
	now := time.Now().UTC()
	if mem.ExpiresAt != nil && !mem.ExpiresAt.After(now) {
		return nil, fmt.Errorf("%w: proposed memory %q has expired", ErrInvalidState, memoryID)
	}
	if mem.SupersedesID != "" {
		if old, exists := memMap[mem.SupersedesID]; exists {
			if old.Version+1 > mem.Version {
				mem.Version = old.Version + 1
			}
			if old.Status == MemoryStatusActive {
				old.Status = MemoryStatusSuperseded
				old.UpdatedAt = now
				memMap[old.ID] = old
			}
		}
	}
	mem.Status = MemoryStatusActive
	mem.ApprovedBy = approverID
	mem.ApprovedAt = &now
	mem.UpdatedAt = now
	memMap[mem.ID] = cloneMemory(mem)
	proj.MemoryVersion++
	proj.UpdatedAt = now
	m.projects[projectID] = proj
	cp := cloneMemory(mem)
	return &cp, nil
}

func (m *MemoryStore) RejectMemory(_ context.Context, projectID, memoryID, reviewerID string) (*ProjectMemory, error) {
	reviewerID = strings.TrimSpace(reviewerID)
	if reviewerID == "" {
		return nil, fmt.Errorf("%w: reviewer_id is required", ErrForbidden)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[projectID]; !ok {
		return nil, ErrNotFound
	}
	memMap := m.memories[projectID]
	mem, ok := memMap[memoryID]
	if !ok {
		return nil, ErrNotFound
	}
	if mem.Status != MemoryStatusProposed {
		return nil, fmt.Errorf("%w: memory %q is in status %q, expected %q", ErrInvalidState, memoryID, mem.Status, MemoryStatusProposed)
	}
	now := time.Now().UTC()
	mem.Status = MemoryStatusRejected
	mem.ApprovedBy = reviewerID
	mem.UpdatedAt = now
	memMap[mem.ID] = cloneMemory(mem)
	cp := cloneMemory(mem)
	return &cp, nil
}

func (m *MemoryStore) ArchiveMemory(_ context.Context, projectID, memoryID, _ string) (*ProjectMemory, error) {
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
	if mem.Status != MemoryStatusActive && mem.Status != MemoryStatusProposed {
		return nil, fmt.Errorf("%w: memory %q in status %q cannot be archived", ErrInvalidState, memoryID, mem.Status)
	}
	wasActive := mem.Status == MemoryStatusActive
	now := time.Now().UTC()
	mem.Status = MemoryStatusArchived
	mem.UpdatedAt = now
	memMap[mem.ID] = cloneMemory(mem)
	if wasActive {
		proj.MemoryVersion++
		proj.UpdatedAt = now
		m.projects[projectID] = proj
	}
	cp := cloneMemory(mem)
	return &cp, nil
}

func (m *MemoryStore) UpdateMemoryExpiry(_ context.Context, projectID, memoryID string, expiresAt *time.Time) (*ProjectMemory, error) {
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
	if expiresAt != nil {
		t := expiresAt.UTC()
		mem.ExpiresAt = &t
	} else {
		mem.ExpiresAt = nil
	}
	mem.UpdatedAt = now
	memMap[mem.ID] = cloneMemory(mem)
	if mem.Status == MemoryStatusActive {
		proj.MemoryVersion++
		proj.UpdatedAt = now
		m.projects[projectID] = proj
	}
	cp := cloneMemory(mem)
	return &cp, nil
}

func (m *MemoryStore) ListMemories(ctx context.Context, projectID, status string) ([]ProjectMemory, error) {
	return m.ListMemoriesFiltered(ctx, ListMemoriesFilter{
		ProjectID:      projectID,
		Status:         status,
		IncludeExpired: true,
	})
}

func (m *MemoryStore) ListMemoriesFiltered(_ context.Context, filter ListMemoriesFilter) ([]ProjectMemory, error) {
	status := strings.ToLower(strings.TrimSpace(filter.Status))
	if status != "" && !IsValidMemoryStatus(status) {
		return nil, fmt.Errorf("%w: invalid memory status %q", ErrInvalidInput, filter.Status)
	}
	kind := strings.ToLower(strings.TrimSpace(filter.Kind))
	if kind != "" && !IsValidMemoryKind(kind) {
		return nil, fmt.Errorf("%w: invalid memory kind %q", ErrInvalidInput, filter.Kind)
	}
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	now := time.Now().UTC()

	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ProjectMemory, 0, len(m.memories[filter.ProjectID]))
	for _, mem := range m.memories[filter.ProjectID] {
		if status != "" && mem.Status != status {
			continue
		}
		if kind != "" && mem.Kind != kind {
			continue
		}
		if filter.StaleOnly && !mem.Stale {
			continue
		}
		if !filter.IncludeExpired && mem.ExpiresAt != nil && !mem.ExpiresAt.After(now) {
			continue
		}
		if q != "" && !matchesMemoryText(mem, q) {
			continue
		}
		out = append(out, cloneMemory(mem))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) MarkMemoryStaleBySourceURI(_ context.Context, sourceURI, reason string) (int, error) {
	sourceURI = strings.TrimSpace(sourceURI)
	if sourceURI == "" {
		return 0, nil
	}
	baseURI := StripURIAnchor(sourceURI)
	anchorPrefix := baseURI + "#"
	if strings.TrimSpace(reason) == "" {
		reason = "source updated: " + sourceURI
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	marked := 0
	now := time.Now().UTC()
	for pid, memMap := range m.memories {
		for mid, mem := range memMap {
			if mem.Status != MemoryStatusActive {
				continue
			}
			for _, src := range mem.SourceLinks {
				if src == sourceURI || src == baseURI || strings.HasPrefix(src, anchorPrefix) {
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

func (m *MemoryStore) SearchProjects(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Project, error) {
	return m.searchProjectsInternal(query, spaceSlugs, limit, nil)
}

func (m *MemoryStore) SearchProjectsAuthorized(_ context.Context, principal extsdk.Principal, query string, spaceSlugs []string, limit int) ([]Project, error) {
	return m.searchProjectsInternal(query, spaceSlugs, limit, &principal)
}

func (m *MemoryStore) searchProjectsInternal(query string, spaceSlugs []string, limit int, principal *extsdk.Principal) ([]Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(query))
	reqSpaces := make(map[string]struct{}, len(spaceSlugs))
	for _, s := range spaceSlugs {
		if s = strings.TrimSpace(s); s != "" {
			reqSpaces[s] = struct{}{}
		}
	}
	now := time.Now().UTC()
	out := make([]Project, 0)
	for _, p := range m.projects {
		if len(reqSpaces) > 0 {
			if _, ok := reqSpaces[p.SpaceSlug]; !ok {
				continue
			}
		}
		if principal != nil {
			if !m.canReadProjectLocked(*principal, &p) {
				continue
			}
		}
		matched := q == "" ||
			strings.Contains(strings.ToLower(p.Name), q) ||
			strings.Contains(strings.ToLower(p.Slug), q) ||
			strings.Contains(strings.ToLower(p.BriefMD), q)
		if !matched {
			for _, mem := range m.memories[p.ID] {
				if mem.Status == MemoryStatusActive &&
					(mem.ExpiresAt == nil || mem.ExpiresAt.After(now)) &&
					matchesMemoryText(mem, q) {
					matched = true
					break
				}
			}
		}
		if matched {
			out = append(out, cloneProject(p))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) canReadProjectLocked(principal extsdk.Principal, proj *Project) bool {
	if err := checkPrincipalTenantAndSpace(principal, proj, actionRead); err != nil {
		return false
	}
	if proj.Visibility != VisibilityPrivate {
		return true
	}
	if principal.IsPublicChannelPrincipal() {
		return false
	}
	uid := strings.TrimSpace(principal.UserID)
	if uid == "" {
		return false
	}
	if _, ok := m.members[proj.ID][uid]; ok {
		return true
	}
	return proj.OwnerID != "" && proj.OwnerID == uid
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

func matchesMemoryText(mem ProjectMemory, lowerQuery string) bool {
	if lowerQuery == "" {
		return true
	}
	combined := strings.ToLower(mem.Title + " " + mem.ContentMD)
	if strings.Contains(combined, lowerQuery) {
		return true
	}
	fields := strings.Fields(lowerQuery)
	if len(fields) <= 1 {
		return false
	}
	for _, tok := range fields {
		if !strings.Contains(combined, tok) {
			return false
		}
	}
	return true
}

func cloneProject(p Project) Project {
	cp := p
	if p.ContextPolicy != nil {
		raw, _ := json.Marshal(p.ContextPolicy)
		var pol map[string]any
		if err := json.Unmarshal(raw, &pol); err == nil {
			cp.ContextPolicy = pol
		}
	}
	return cp
}

func cloneMemory(mem ProjectMemory) ProjectMemory {
	cp := mem
	if len(mem.SourceLinks) > 0 {
		cp.SourceLinks = append([]string(nil), mem.SourceLinks...)
	} else {
		cp.SourceLinks = []string{}
	}
	if mem.ApprovedAt != nil {
		t := *mem.ApprovedAt
		cp.ApprovedAt = &t
	}
	if mem.ExpiresAt != nil {
		t := *mem.ExpiresAt
		cp.ExpiresAt = &t
	}
	return cp
}

func validateProjectLink(link *ProjectLink) error {
	link.ProjectID = strings.TrimSpace(link.ProjectID)
	link.TargetURI = strings.TrimSpace(link.TargetURI)
	if link.ProjectID == "" {
		return fmt.Errorf("%w: project_id is required", ErrInvalidInput)
	}
	if err := ValidateTargetURI(link.TargetURI); err != nil {
		return err
	}
	link.Relation = strings.ToLower(strings.TrimSpace(link.Relation))
	if link.Relation == "" {
		link.Relation = RelationSource
	}
	if !IsValidLinkRelation(link.Relation) {
		return fmt.Errorf("%w: invalid link relation %q", ErrInvalidInput, link.Relation)
	}
	if link.Weight < 0 {
		return fmt.Errorf("%w: link weight must be >= 0", ErrInvalidInput)
	}
	if link.Weight == 0 {
		link.Weight = 1.0
	}
	link.Note = strings.TrimSpace(link.Note)
	return nil
}

func validateProjectMemory(mem *ProjectMemory) error {
	mem.ProjectID = strings.TrimSpace(mem.ProjectID)
	mem.Title = strings.TrimSpace(mem.Title)
	mem.ContentMD = strings.TrimSpace(mem.ContentMD)
	if mem.ProjectID == "" || mem.Title == "" || mem.ContentMD == "" {
		return fmt.Errorf("%w: project_id, title, and content_md are required", ErrInvalidInput)
	}
	mem.Kind = strings.ToLower(strings.TrimSpace(mem.Kind))
	if mem.Kind == "" {
		mem.Kind = MemoryKindDecision
	}
	if !IsValidMemoryKind(mem.Kind) {
		return fmt.Errorf("%w: invalid memory kind %q", ErrInvalidInput, mem.Kind)
	}
	mem.Authority = strings.ToLower(strings.TrimSpace(mem.Authority))
	if mem.Authority == "" {
		mem.Authority = AuthorityAgent
	}
	if !IsValidAuthority(mem.Authority) {
		return fmt.Errorf("%w: invalid authority %q", ErrInvalidInput, mem.Authority)
	}
	if mem.Confidence < 0 || mem.Confidence > 1 {
		return fmt.Errorf("%w: confidence must be in [0, 1]", ErrInvalidInput)
	}
	if mem.Confidence == 0 {
		mem.Confidence = 0.7
	}
	cleanSources := make([]string, 0, len(mem.SourceLinks))
	seen := make(map[string]struct{}, len(mem.SourceLinks))
	for _, raw := range mem.SourceLinks {
		uri := strings.TrimSpace(raw)
		if uri == "" {
			continue
		}
		if err := ValidateTargetURI(uri); err != nil {
			return fmt.Errorf("%w: invalid source_links URI %q: %v", ErrInvalidInput, raw, err)
		}
		if _, dup := seen[uri]; !dup {
			seen[uri] = struct{}{}
			cleanSources = append(cleanSources, uri)
		}
	}
	mem.SourceLinks = cleanSources
	mem.SupersedesID = strings.TrimSpace(mem.SupersedesID)
	return nil
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if r == ' ' || r == '-' || r == '_' {
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 48 {
			break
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
	pool                 *suitekit.TenantPool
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
		pool:                 suitekit.NewTenantPool(pool),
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
	ctx = suitekit.WithTenantContextIfMissing(ctx, proj.OrgID, "")
	proj.Name = strings.TrimSpace(proj.Name)
	if proj.Name == "" {
		return nil, fmt.Errorf("%w: project name is required", ErrInvalidInput)
	}
	if proj.ID == "" {
		proj.ID = suitekit.NewUUID()
	} else if !suitekit.IsUUID(proj.ID) {
		return nil, fmt.Errorf("%w: invalid project id", ErrInvalidInput)
	}
	if proj.OrgID == "" {
		proj.OrgID = suitekit.NewUUID()
	} else if !suitekit.IsUUID(proj.OrgID) {
		return nil, fmt.Errorf("%w: invalid org_id", ErrInvalidInput)
	}
	if proj.SpaceID == "" {
		proj.SpaceID = suitekit.NewUUID()
	} else if !suitekit.IsUUID(proj.SpaceID) {
		return nil, fmt.Errorf("%w: invalid space_id", ErrInvalidInput)
	}
	if proj.OwnerID != "" && !suitekit.IsUUID(proj.OwnerID) {
		return nil, fmt.Errorf("%w: invalid owner_id", ErrInvalidInput)
	}
	if proj.Slug == "" {
		proj.Slug = slugify(proj.Name) + "-" + proj.ID[:6]
	} else {
		proj.Slug = strings.ToLower(strings.TrimSpace(proj.Slug))
		if !reProjectSlug.MatchString(proj.Slug) {
			return nil, fmt.Errorf("%w: invalid project slug %q", ErrInvalidInput, proj.Slug)
		}
	}
	if proj.Status == "" {
		proj.Status = StatusActive
	}
	if !IsValidStatus(proj.Status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, proj.Status)
	}
	if proj.Visibility == "" {
		proj.Visibility = VisibilitySpace
	}
	if !IsValidVisibility(proj.Visibility) {
		return nil, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, proj.Visibility)
	}
	proj.ContextPolicy = NormalizeContextPolicyMap(proj.ContextPolicy)
	policyRaw, _ := json.Marshal(proj.ContextPolicy)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if s.projectsHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_projects.projects
  (id, org_id, space_id, space_slug, slug, name, brief_md, status, visibility, owner_id, context_policy)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::uuid,$11)
RETURNING created_at, updated_at`
		err = tx.QueryRow(ctx, q,
			proj.ID, proj.OrgID, proj.SpaceID, proj.SpaceSlug, proj.Slug, proj.Name,
			proj.BriefMD, proj.Status, proj.Visibility, proj.OwnerID, policyRaw,
		).Scan(&proj.CreatedAt, &proj.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_projects.projects
  (id, org_id, space_id, slug, name, brief_md, status, visibility, owner_id, context_policy)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,'')::uuid,$10)
RETURNING created_at, updated_at`
		err = tx.QueryRow(ctx, q,
			proj.ID, proj.OrgID, proj.SpaceID, proj.Slug, proj.Name,
			proj.BriefMD, proj.Status, proj.Visibility, proj.OwnerID, policyRaw,
		).Scan(&proj.CreatedAt, &proj.UpdatedAt)
	}
	if err != nil {
		return nil, fmt.Errorf("insert project: %w", err)
	}
	if proj.OwnerID != "" {
		const mq = `
INSERT INTO app_workspace_projects.project_members (project_id, user_id, role, added_by)
VALUES ($1::uuid, $2::uuid, 'owner', $2::uuid)
ON CONFLICT (project_id, user_id) DO NOTHING`
		if _, err := tx.Exec(ctx, mq, proj.ID, proj.OwnerID); err != nil {
			return nil, fmt.Errorf("seed project owner: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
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
ORDER BY updated_at DESC, id ASC`
		rows, err = s.pool.Query(ctx, q, spaceSlug)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, slug, name, brief_md,
       status, visibility, COALESCE(owner_id::text, ''), context_policy, memory_version, created_at, updated_at
FROM app_workspace_projects.projects
ORDER BY updated_at DESC, id ASC`
		rows, err = s.pool.Query(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjects(rows)
}

func (s *PGStore) UpdateProject(ctx context.Context, projectID string, in UpdateProjectInput) (*Project, error) {
	if !suitekit.IsUUID(projectID) {
		return nil, ErrNotFound
	}
	cur, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	name := cur.Name
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: project name cannot be empty", ErrInvalidInput)
		}
	}
	briefMD := cur.BriefMD
	if in.BriefMD != nil {
		briefMD = *in.BriefMD
	}
	status := cur.Status
	if in.Status != nil {
		status = strings.ToLower(strings.TrimSpace(*in.Status))
		if !IsValidStatus(status) {
			return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, *in.Status)
		}
	}
	visibility := cur.Visibility
	if in.Visibility != nil {
		visibility = strings.ToLower(strings.TrimSpace(*in.Visibility))
		if !IsValidVisibility(visibility) {
			return nil, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, *in.Visibility)
		}
	}
	policy := cur.ContextPolicy
	if in.ContextPolicy != nil {
		policy = NormalizeContextPolicyMap(in.ContextPolicy)
	} else if policy == nil {
		policy = NormalizeContextPolicyMap(nil)
	}
	policyRaw, _ := json.Marshal(policy)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := fmt.Sprintf(`
UPDATE app_workspace_projects.projects
SET name = $2, brief_md = $3, status = $4, visibility = $5, context_policy = $6::jsonb, updated_at = now()
WHERE id = $1::uuid
RETURNING id::text, org_id::text, space_id::text, %s, slug, name, brief_md,
          status, visibility, COALESCE(owner_id::text, ''), context_policy, memory_version, created_at, updated_at`,
		s.projectSpaceSlugExpr())
	var updated Project
	var outPolicy []byte
	err = tx.QueryRow(ctx, q, projectID, name, briefMD, status, visibility, policyRaw).Scan(
		&updated.ID, &updated.OrgID, &updated.SpaceID, &updated.SpaceSlug, &updated.Slug, &updated.Name, &updated.BriefMD,
		&updated.Status, &updated.Visibility, &updated.OwnerID, &outPolicy, &updated.MemoryVersion, &updated.CreatedAt, &updated.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(outPolicy, &updated.ContextPolicy)

	if visibility == VisibilityPrivate {
		var ownerCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND role = 'owner'`, projectID).Scan(&ownerCount); err != nil {
			return nil, err
		}
		if ownerCount == 0 {
			seedOwner := strings.TrimSpace(in.ActorID)
			if !suitekit.IsUUID(seedOwner) {
				seedOwner = strings.TrimSpace(cur.OwnerID)
			}
			if suitekit.IsUUID(seedOwner) {
				if _, err := tx.Exec(ctx, `
INSERT INTO app_workspace_projects.project_members (project_id, user_id, role, added_by)
VALUES ($1::uuid, $2::uuid, 'owner', $2::uuid)
ON CONFLICT (project_id, user_id) DO UPDATE SET role = 'owner', updated_at = now()`,
					projectID, seedOwner); err != nil {
					return nil, err
				}
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &updated, nil
}

func (s *PGStore) DeleteProject(ctx context.Context, projectID string) error {
	if !suitekit.IsUUID(projectID) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_projects.projects WHERE id = $1::uuid`, projectID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) UpsertMember(ctx context.Context, member ProjectMember) (*ProjectMember, error) {
	member.ProjectID = strings.TrimSpace(member.ProjectID)
	member.UserID = strings.TrimSpace(member.UserID)
	if !suitekit.IsUUID(member.ProjectID) || !suitekit.IsUUID(member.UserID) {
		return nil, fmt.Errorf("%w: valid UUID project_id and user_id are required", ErrInvalidInput)
	}
	if member.AddedBy != "" && !suitekit.IsUUID(member.AddedBy) {
		return nil, fmt.Errorf("%w: invalid added_by", ErrInvalidInput)
	}
	member.Role = strings.ToLower(strings.TrimSpace(member.Role))
	if member.Role == "" {
		member.Role = MemberRoleViewer
	}
	if !IsValidMemberRole(member.Role) {
		return nil, fmt.Errorf("%w: invalid member role %q", ErrInvalidInput, member.Role)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var projVis, projOwnerID string
	if err := tx.QueryRow(ctx, `SELECT visibility, COALESCE(owner_id::text, '') FROM app_workspace_projects.projects WHERE id = $1::uuid FOR UPDATE`, member.ProjectID).Scan(&projVis, &projOwnerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	if member.Role != MemberRoleOwner {
		var curRole string
		if err := tx.QueryRow(ctx, `SELECT role FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND user_id = $2::uuid`, member.ProjectID, member.UserID).Scan(&curRole); err == nil && curRole == MemberRoleOwner {
			var nextOwner string
			_ = tx.QueryRow(ctx, `SELECT user_id::text FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND role = 'owner' AND user_id <> $2::uuid ORDER BY user_id ASC LIMIT 1`, member.ProjectID, member.UserID).Scan(&nextOwner)
			if projVis == VisibilityPrivate && nextOwner == "" {
				return nil, fmt.Errorf("%w: cannot demote the last owner of a private project", ErrInvalidState)
			}
			if strings.EqualFold(projOwnerID, member.UserID) {
				if _, err := tx.Exec(ctx, `UPDATE app_workspace_projects.projects SET owner_id = NULLIF($2,'')::uuid, updated_at = now() WHERE id = $1::uuid`, member.ProjectID, nextOwner); err != nil {
					return nil, err
				}
			}
		}
	}

	const q = `
INSERT INTO app_workspace_projects.project_members (project_id, user_id, role, added_by)
VALUES ($1::uuid, $2::uuid, $3, NULLIF($4,'')::uuid)
ON CONFLICT (project_id, user_id) DO UPDATE SET role = EXCLUDED.role, updated_at = now()
RETURNING created_at, updated_at`
	if err := tx.QueryRow(ctx, q, member.ProjectID, member.UserID, member.Role, member.AddedBy).Scan(&member.CreatedAt, &member.UpdatedAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &member, nil
}

func (s *PGStore) RemoveMember(ctx context.Context, projectID, userID string) error {
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(userID) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var projVis, projOwnerID string
	if err := tx.QueryRow(ctx, `SELECT visibility, COALESCE(owner_id::text, '') FROM app_workspace_projects.projects WHERE id = $1::uuid FOR UPDATE`, projectID).Scan(&projVis, &projOwnerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	var curRole string
	if err := tx.QueryRow(ctx, `SELECT role FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND user_id = $2::uuid FOR UPDATE`, projectID, userID).Scan(&curRole); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	var nextOwner string
	if curRole == MemberRoleOwner || strings.EqualFold(projOwnerID, userID) {
		_ = tx.QueryRow(ctx, `SELECT user_id::text FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND role = 'owner' AND user_id <> $2::uuid ORDER BY user_id ASC LIMIT 1`, projectID, userID).Scan(&nextOwner)
	}
	if projVis == VisibilityPrivate && curRole == MemberRoleOwner && nextOwner == "" {
		return fmt.Errorf("%w: cannot remove the last owner of a private project", ErrInvalidState)
	}
	ct, err := tx.Exec(ctx, `DELETE FROM app_workspace_projects.project_members WHERE project_id = $1::uuid AND user_id = $2::uuid`, projectID, userID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	if strings.EqualFold(projOwnerID, userID) {
		if _, err := tx.Exec(ctx, `UPDATE app_workspace_projects.projects SET owner_id = NULLIF($2,'')::uuid, updated_at = now() WHERE id = $1::uuid`, projectID, nextOwner); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *PGStore) ListMembers(ctx context.Context, projectID string) ([]ProjectMember, error) {
	if !suitekit.IsUUID(projectID) {
		return []ProjectMember{}, nil
	}
	const q = `
SELECT project_id::text, user_id::text, role, COALESCE(added_by::text, ''), created_at, updated_at
FROM app_workspace_projects.project_members
WHERE project_id = $1::uuid
ORDER BY user_id ASC`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectMember, 0)
	for rows.Next() {
		var mem ProjectMember
		if err := rows.Scan(&mem.ProjectID, &mem.UserID, &mem.Role, &mem.AddedBy, &mem.CreatedAt, &mem.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, mem)
	}
	return out, rows.Err()
}

func (s *PGStore) IsMember(ctx context.Context, projectID, userID string) (bool, error) {
	_, ok, err := s.GetMemberRole(ctx, projectID, userID)
	return ok, err
}

func (s *PGStore) GetMemberRole(ctx context.Context, projectID, userID string) (string, bool, error) {
	if !suitekit.IsUUID(projectID) {
		return "", false, ErrNotFound
	}
	var ownerID string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(owner_id::text, '') FROM app_workspace_projects.projects WHERE id = $1::uuid`, projectID).Scan(&ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotFound
	}
	if err != nil {
		return "", false, err
	}
	uid := strings.TrimSpace(userID)
	if !suitekit.IsUUID(uid) {
		return "", false, nil
	}
	var role string
	err = s.pool.QueryRow(ctx, `
SELECT role FROM app_workspace_projects.project_members
WHERE project_id = $1::uuid AND user_id = $2::uuid`, projectID, uid).Scan(&role)
	if err == nil {
		return role, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	if ownerID != "" && strings.EqualFold(ownerID, uid) {
		return MemberRoleOwner, true, nil
	}
	return "", false, nil
}

func (s *PGStore) AddLink(ctx context.Context, link ProjectLink) (*ProjectLink, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, link.OrgID, "")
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
	if link.AddedBy != "" && !suitekit.IsUUID(link.AddedBy) {
		return nil, fmt.Errorf("%w: invalid added_by", ErrInvalidInput)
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

func (s *PGStore) UpdateLink(ctx context.Context, in UpdateLinkInput) (*ProjectLink, error) {
	if !suitekit.IsUUID(in.ProjectID) || !suitekit.IsUUID(in.LinkID) {
		return nil, ErrNotFound
	}
	var cur ProjectLink
	err := s.pool.QueryRow(ctx, `
SELECT id::text, org_id::text, space_id::text, project_id::text, target_uri, relation, pinned, weight, note, COALESCE(added_by::text, ''), created_at
FROM app_workspace_projects.project_links
WHERE id = $1::uuid AND project_id = $2::uuid`, in.LinkID, in.ProjectID).Scan(
		&cur.ID, &cur.OrgID, &cur.SpaceID, &cur.ProjectID, &cur.TargetURI, &cur.Relation,
		&cur.Pinned, &cur.Weight, &cur.Note, &cur.AddedBy, &cur.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if in.Relation != nil {
		rel := strings.ToLower(strings.TrimSpace(*in.Relation))
		if !IsValidLinkRelation(rel) {
			return nil, fmt.Errorf("%w: invalid link relation %q", ErrInvalidInput, *in.Relation)
		}
		cur.Relation = rel
	}
	if in.Pinned != nil {
		cur.Pinned = *in.Pinned
	}
	if in.Weight != nil {
		if *in.Weight < 0 {
			return nil, fmt.Errorf("%w: link weight must be >= 0", ErrInvalidInput)
		}
		cur.Weight = *in.Weight
	}
	if in.Note != nil {
		cur.Note = strings.TrimSpace(*in.Note)
	}
	err = s.pool.QueryRow(ctx, `
UPDATE app_workspace_projects.project_links
SET relation = $3, pinned = $4, weight = $5, note = $6
WHERE id = $1::uuid AND project_id = $2::uuid
RETURNING id::text, org_id::text, space_id::text, project_id::text, target_uri, relation, pinned, weight, note, COALESCE(added_by::text, ''), created_at`,
		in.LinkID, in.ProjectID, cur.Relation, cur.Pinned, cur.Weight, cur.Note).Scan(
		&cur.ID, &cur.OrgID, &cur.SpaceID, &cur.ProjectID, &cur.TargetURI, &cur.Relation,
		&cur.Pinned, &cur.Weight, &cur.Note, &cur.AddedBy, &cur.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &cur, nil
}

func (s *PGStore) DeleteLink(ctx context.Context, projectID, linkID string) error {
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(linkID) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_projects.project_links WHERE id = $1::uuid AND project_id = $2::uuid`, linkID, projectID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) ListLinks(ctx context.Context, projectID string) ([]ProjectLink, error) {
	if !suitekit.IsUUID(projectID) {
		return []ProjectLink{}, nil
	}
	const q = `
SELECT id::text, org_id::text, space_id::text, project_id::text, target_uri, relation, pinned, weight, note, COALESCE(added_by::text, ''), created_at
FROM app_workspace_projects.project_links
WHERE project_id = $1::uuid
ORDER BY pinned DESC, weight DESC, target_uri ASC, created_at ASC`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectLink, 0)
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
	ctx = suitekit.WithTenantContextIfMissing(ctx, mem.OrgID, "")
	if err := validateProjectMemory(&mem); err != nil {
		return nil, err
	}
	proj, err := s.GetProject(ctx, mem.ProjectID)
	if err != nil {
		return nil, err
	}
	if mem.ID == "" {
		mem.ID = suitekit.NewUUID()
	} else if !suitekit.IsUUID(mem.ID) {
		return nil, fmt.Errorf("%w: invalid memory id", ErrInvalidInput)
	}
	if mem.OrgID == "" {
		mem.OrgID = proj.OrgID
	}
	if mem.ProposedBy != "" && !suitekit.IsUUID(mem.ProposedBy) {
		return nil, fmt.Errorf("%w: invalid proposed_by", ErrInvalidInput)
	}
	mem.Status = MemoryStatusProposed
	// Always derive version server-side (prevent version spoofing).
	mem.Version = 1
	if mem.SupersedesID != "" {
		if !suitekit.IsUUID(mem.SupersedesID) {
			return nil, fmt.Errorf("%w: invalid supersedes_id", ErrInvalidInput)
		}
		var prevVersion int
		err := s.pool.QueryRow(ctx, `SELECT version FROM app_workspace_projects.project_memory WHERE id = $1::uuid AND project_id = $2::uuid`, mem.SupersedesID, mem.ProjectID).Scan(&prevVersion)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: superseded memory %q not found in project", ErrNotFound, mem.SupersedesID)
		}
		if err != nil {
			return nil, err
		}
		mem.Version = prevVersion + 1
	}
	mem.Stale = false
	mem.StaleReason = ""
	mem.ApprovedBy = ""
	mem.ApprovedAt = nil

	sourcesJSON, _ := json.Marshal(mem.SourceLinks)
	const q = `
INSERT INTO app_workspace_projects.project_memory
  (id, org_id, project_id, kind, title, content_md, status, authority, confidence, source_links, supersedes_id, version, search_tokens, proposed_by, expires_at)
VALUES (
  $1,$2,$3,$4,$5,$6,'proposed',$7,$8,$9,NULLIF($10,'')::uuid,$11,
  to_tsvector('simple', $5 || ' ' || $6) || to_tsvector('english', $5 || ' ' || $6),
  NULLIF($12,'')::uuid,$13
)
RETURNING created_at, updated_at`
	if err := s.pool.QueryRow(ctx, q,
		mem.ID, mem.OrgID, mem.ProjectID, mem.Kind, mem.Title, mem.ContentMD,
		mem.Authority, mem.Confidence, sourcesJSON, mem.SupersedesID, mem.Version, mem.ProposedBy, mem.ExpiresAt,
	).Scan(&mem.CreatedAt, &mem.UpdatedAt); err != nil {
		return nil, err
	}
	return &mem, nil
}

func (s *PGStore) GetMemory(ctx context.Context, projectID, memoryID string) (*ProjectMemory, error) {
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	const q = `
SELECT id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
       source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
       COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at
FROM app_workspace_projects.project_memory
WHERE id = $1::uuid AND project_id = $2::uuid`
	return scanPGMemoryRow(s.pool.QueryRow(ctx, q, memoryID, projectID))
}

func (s *PGStore) GetMemoryByID(ctx context.Context, memoryID string) (*ProjectMemory, error) {
	if !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	const q = `
SELECT id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
       source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
       COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at
FROM app_workspace_projects.project_memory
WHERE id = $1::uuid`
	return scanPGMemoryRow(s.pool.QueryRow(ctx, q, memoryID))
}

func (s *PGStore) ApproveMemory(ctx context.Context, projectID, memoryID, approverID string) (*ProjectMemory, error) {
	approverID = strings.TrimSpace(approverID)
	if approverID == "" {
		return nil, fmt.Errorf("%w: approver_id is required", ErrForbidden)
	}
	if !suitekit.IsUUID(approverID) {
		return nil, fmt.Errorf("%w: invalid approver_id", ErrInvalidInput)
	}
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock project first to establish deterministic lock ordering.
	var memVersion int
	if err := tx.QueryRow(ctx, `SELECT memory_version FROM app_workspace_projects.projects WHERE id = $1::uuid FOR UPDATE`, projectID).Scan(&memVersion); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	const sel = `
SELECT id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
       source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
       COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at
FROM app_workspace_projects.project_memory
WHERE id = $1::uuid AND project_id = $2::uuid
FOR UPDATE`
	mem, err := scanPGMemoryRow(tx.QueryRow(ctx, sel, memoryID, projectID))
	if err != nil {
		return nil, err
	}
	if mem.Status != MemoryStatusProposed {
		return nil, fmt.Errorf("%w: memory %q is in status %q, expected %q", ErrInvalidState, memoryID, mem.Status, MemoryStatusProposed)
	}
	if strings.TrimSpace(mem.ProposedBy) != "" && strings.EqualFold(strings.TrimSpace(mem.ProposedBy), approverID) {
		return nil, fmt.Errorf("%w: self-approval is forbidden; proposer cannot approve own memory", ErrForbidden)
	}
	now := time.Now().UTC()
	if mem.ExpiresAt != nil && !mem.ExpiresAt.After(now) {
		return nil, fmt.Errorf("%w: proposed memory %q has expired", ErrInvalidState, memoryID)
	}

	newVersion := mem.Version
	if mem.SupersedesID != "" {
		var oldVersion int
		var oldStatus string
		if err := tx.QueryRow(ctx, `
SELECT version, status FROM app_workspace_projects.project_memory
WHERE id = $1::uuid AND project_id = $2::uuid
FOR UPDATE`, mem.SupersedesID, projectID).Scan(&oldVersion, &oldStatus); err == nil {
			if oldVersion+1 > newVersion {
				newVersion = oldVersion + 1
			}
			if oldStatus == MemoryStatusActive {
				if _, err := tx.Exec(ctx, `
UPDATE app_workspace_projects.project_memory
SET status = 'superseded', updated_at = now()
WHERE id = $1::uuid AND project_id = $2::uuid`, mem.SupersedesID, projectID); err != nil {
					return nil, err
				}
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}

	var approvedAt time.Time
	err = tx.QueryRow(ctx, `
UPDATE app_workspace_projects.project_memory
SET status = 'active', version = $3, approved_by = $4::uuid, approved_at = now(), updated_at = now()
WHERE id = $1::uuid AND project_id = $2::uuid
RETURNING approved_at, updated_at`, memoryID, projectID, newVersion, approverID).Scan(&approvedAt, &mem.UpdatedAt)
	if err != nil {
		return nil, err
	}
	mem.Status = MemoryStatusActive
	mem.Version = newVersion
	mem.ApprovedBy = approverID
	mem.ApprovedAt = &approvedAt

	if _, err := tx.Exec(ctx, `
UPDATE app_workspace_projects.projects
SET memory_version = $2, updated_at = now()
WHERE id = $1::uuid`, projectID, memVersion+1); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return mem, nil
}

func (s *PGStore) RejectMemory(ctx context.Context, projectID, memoryID, reviewerID string) (*ProjectMemory, error) {
	reviewerID = strings.TrimSpace(reviewerID)
	if reviewerID == "" {
		return nil, fmt.Errorf("%w: reviewer_id is required", ErrForbidden)
	}
	if !suitekit.IsUUID(reviewerID) {
		return nil, fmt.Errorf("%w: invalid reviewer_id", ErrInvalidInput)
	}
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var curStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM app_workspace_projects.project_memory WHERE id = $1::uuid AND project_id = $2::uuid FOR UPDATE`, memoryID, projectID).Scan(&curStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if curStatus != MemoryStatusProposed {
		return nil, fmt.Errorf("%w: memory %q is in status %q, expected %q", ErrInvalidState, memoryID, curStatus, MemoryStatusProposed)
	}
	mem, err := scanPGMemoryRow(tx.QueryRow(ctx, `
UPDATE app_workspace_projects.project_memory
SET status = 'rejected', approved_by = $3::uuid, updated_at = now()
WHERE id = $1::uuid AND project_id = $2::uuid
RETURNING id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
          source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
          COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at`,
		memoryID, projectID, reviewerID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return mem, nil
}

func (s *PGStore) ArchiveMemory(ctx context.Context, projectID, memoryID, _ string) (*ProjectMemory, error) {
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var memVersion int
	if err := tx.QueryRow(ctx, `SELECT memory_version FROM app_workspace_projects.projects WHERE id = $1::uuid FOR UPDATE`, projectID).Scan(&memVersion); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var curStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM app_workspace_projects.project_memory WHERE id = $1::uuid AND project_id = $2::uuid FOR UPDATE`, memoryID, projectID).Scan(&curStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if curStatus != MemoryStatusActive && curStatus != MemoryStatusProposed {
		return nil, fmt.Errorf("%w: memory %q in status %q cannot be archived", ErrInvalidState, memoryID, curStatus)
	}
	mem, err := scanPGMemoryRow(tx.QueryRow(ctx, `
UPDATE app_workspace_projects.project_memory
SET status = 'archived', updated_at = now()
WHERE id = $1::uuid AND project_id = $2::uuid
RETURNING id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
          source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
          COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at`,
		memoryID, projectID))
	if err != nil {
		return nil, err
	}
	if curStatus == MemoryStatusActive {
		if _, err := tx.Exec(ctx, `UPDATE app_workspace_projects.projects SET memory_version = $2, updated_at = now() WHERE id = $1::uuid`, projectID, memVersion+1); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return mem, nil
}

func (s *PGStore) UpdateMemoryExpiry(ctx context.Context, projectID, memoryID string, expiresAt *time.Time) (*ProjectMemory, error) {
	if !suitekit.IsUUID(projectID) || !suitekit.IsUUID(memoryID) {
		return nil, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var memVersion int
	if err := tx.QueryRow(ctx, `SELECT memory_version FROM app_workspace_projects.projects WHERE id = $1::uuid FOR UPDATE`, projectID).Scan(&memVersion); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var expArg any
	if expiresAt != nil {
		expArg = expiresAt.UTC()
	}
	mem, err := scanPGMemoryRow(tx.QueryRow(ctx, `
UPDATE app_workspace_projects.project_memory
SET expires_at = $3, updated_at = now()
WHERE id = $1::uuid AND project_id = $2::uuid
RETURNING id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
          source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
          COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at`,
		memoryID, projectID, expArg))
	if err != nil {
		return nil, err
	}
	if mem.Status == MemoryStatusActive {
		if _, err := tx.Exec(ctx, `UPDATE app_workspace_projects.projects SET memory_version = $2, updated_at = now() WHERE id = $1::uuid`, projectID, memVersion+1); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return mem, nil
}

func (s *PGStore) ListMemories(ctx context.Context, projectID, status string) ([]ProjectMemory, error) {
	return s.ListMemoriesFiltered(ctx, ListMemoriesFilter{
		ProjectID:      projectID,
		Status:         status,
		IncludeExpired: true,
	})
}

func (s *PGStore) ListMemoriesFiltered(ctx context.Context, filter ListMemoriesFilter) ([]ProjectMemory, error) {
	if !suitekit.IsUUID(filter.ProjectID) {
		return []ProjectMemory{}, nil
	}
	status := strings.ToLower(strings.TrimSpace(filter.Status))
	if status != "" && !IsValidMemoryStatus(status) {
		return nil, fmt.Errorf("%w: invalid memory status %q", ErrInvalidInput, filter.Status)
	}
	kind := strings.ToLower(strings.TrimSpace(filter.Kind))
	if kind != "" && !IsValidMemoryKind(kind) {
		return nil, fmt.Errorf("%w: invalid memory kind %q", ErrInvalidInput, filter.Kind)
	}

	var b strings.Builder
	args := make([]any, 0, 6)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	b.WriteString(`
SELECT id::text, org_id::text, project_id::text, kind, title, content_md, status, authority, confidence,
       source_links, COALESCE(supersedes_id::text, ''), version, stale, stale_reason,
       COALESCE(proposed_by::text, ''), COALESCE(approved_by::text, ''), approved_at, expires_at, created_at, updated_at
FROM app_workspace_projects.project_memory
WHERE project_id = ` + addArg(filter.ProjectID) + `::uuid`)

	if status != "" {
		b.WriteString(` AND status = ` + addArg(status))
	}
	if kind != "" {
		b.WriteString(` AND kind = ` + addArg(kind))
	}
	if filter.StaleOnly {
		b.WriteString(` AND stale = true`)
	}
	if !filter.IncludeExpired {
		b.WriteString(` AND (expires_at IS NULL OR expires_at > now())`)
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		qArg := addArg(q)
		patArg := addArg("%" + EscapeSQLLike(q) + "%")
		b.WriteString(` AND (
			(NULLIF(plainto_tsquery('simple', ` + qArg + `), ''::tsquery) IS NOT NULL AND search_tokens @@ plainto_tsquery('simple', ` + qArg + `))
			OR (NULLIF(plainto_tsquery('english', ` + qArg + `), ''::tsquery) IS NOT NULL AND search_tokens @@ plainto_tsquery('english', ` + qArg + `))
			OR title ILIKE ` + patArg + ` ESCAPE '\'
			OR content_md ILIKE ` + patArg + ` ESCAPE '\'
		)`)
	}
	b.WriteString(` ORDER BY updated_at DESC, id ASC`)

	rows, err := s.pool.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectMemory, 0)
	for rows.Next() {
		mem, err := scanPGMemoryRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *mem)
	}
	return out, rows.Err()
}

func (s *PGStore) MarkMemoryStaleBySourceURI(ctx context.Context, sourceURI, reason string) (int, error) {
	sourceURI = strings.TrimSpace(sourceURI)
	if sourceURI == "" {
		return 0, nil
	}
	baseURI := StripURIAnchor(sourceURI)
	if strings.TrimSpace(reason) == "" {
		reason = "source updated: " + sourceURI
	}
	anchorLike := EscapeSQLLike(baseURI) + "#%"
	const q = `
UPDATE app_workspace_projects.project_memory
SET stale = true, stale_reason = $3, updated_at = now()
WHERE status = 'active'
  AND (
    source_links @> jsonb_build_array($1::text)
    OR source_links @> jsonb_build_array($2::text)
    OR EXISTS (
      SELECT 1
      FROM jsonb_array_elements_text(source_links) AS elem
      WHERE elem = $2 OR elem LIKE $4 ESCAPE '\'
    )
  )`
	ct, err := s.pool.Exec(ctx, q, sourceURI, baseURI, reason, anchorLike)
	if err != nil {
		return 0, err
	}
	return int(ct.RowsAffected()), nil
}

func (s *PGStore) SearchProjects(ctx context.Context, query string, spaceSlugs []string, limit int) ([]Project, error) {
	return s.searchProjectsSQL(ctx, nil, query, spaceSlugs, limit)
}

func (s *PGStore) SearchProjectsAuthorized(ctx context.Context, principal extsdk.Principal, query string, spaceSlugs []string, limit int) ([]Project, error) {
	return s.searchProjectsSQL(ctx, &principal, query, spaceSlugs, limit)
}

func (s *PGStore) searchProjectsSQL(ctx context.Context, principal *extsdk.Principal, query string, spaceSlugs []string, limit int) ([]Project, error) {
	if limit <= 0 {
		limit = 20
	}
	var b strings.Builder
	args := make([]any, 0, 8)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	b.WriteString(fmt.Sprintf(`
SELECT p.id::text, p.org_id::text, p.space_id::text, %s, p.slug, p.name, p.brief_md,
       p.status, p.visibility, COALESCE(p.owner_id::text, ''), p.context_policy, p.memory_version, p.created_at, p.updated_at
FROM app_workspace_projects.projects p
WHERE 1=1`, s.projectSpaceSlugExpr()))

	// Enforce tenant + space + visibility/membership authorization in SQL BEFORE LIMIT.
	if principal != nil {
		if strings.TrimSpace(principal.UserID) == "" {
			return []Project{}, nil
		}
		if principal.Role != "" && !isRecognizedOrgRole(principal.Role) && !principal.IsPublicChannelPrincipal() {
			return []Project{}, nil
		}
		if len(principal.Scopes) > 0 && !principal.HasScope("space:read") && !principal.HasScope("read") {
			return []Project{}, nil
		}
		// Fail closed on empty or invalid OrgID (projects.org_id is NOT NULL).
		orgID := strings.TrimSpace(principal.OrgID)
		if orgID == "" || !suitekit.IsUUID(orgID) {
			return []Project{}, nil
		}
		b.WriteString(` AND p.org_id = ` + addArg(orgID) + `::uuid`)

		// Space ACL filtering in SQL (strictly mirroring checkPrincipalTenantAndSpace AND semantics).
		if principal.IsPublicChannelPrincipal() {
			matchedSpace := false
			if rawID, ok := principal.Attr("public_space_id"); ok && rawID != nil {
				pubSpaceID := strings.TrimSpace(fmt.Sprint(rawID))
				if pubSpaceID != "" {
					if !suitekit.IsUUID(pubSpaceID) {
						return []Project{}, nil
					}
					b.WriteString(` AND p.space_id = ` + addArg(pubSpaceID) + `::uuid`)
					matchedSpace = true
				}
			}
			if len(principal.SpaceRoles) > 0 {
				allowedIDs, allowedSlugs, wildcard := extractReadableSpaces(*principal)
				if !wildcard {
					if len(allowedIDs) == 0 && len(allowedSlugs) == 0 {
						return []Project{}, nil
					}
					appendSpaceACLClause(&b, addArg, s.projectsHasSpaceSlug, allowedIDs, allowedSlugs)
				}
				matchedSpace = true
			}
			if ps := strings.TrimSpace(principal.SpaceSlug); ps != "" {
				if s.projectsHasSpaceSlug {
					b.WriteString(` AND p.space_slug = ` + addArg(ps))
				}
				matchedSpace = true
			}
			if !matchedSpace {
				return []Project{}, nil
			}
			b.WriteString(` AND p.visibility = 'space'`)
		} else {
			if len(principal.SpaceRoles) > 0 {
				allowedIDs, allowedSlugs, wildcard := extractReadableSpaces(*principal)
				if !wildcard {
					if len(allowedIDs) == 0 && len(allowedSlugs) == 0 {
						return []Project{}, nil
					}
					appendSpaceACLClause(&b, addArg, s.projectsHasSpaceSlug, allowedIDs, allowedSlugs)
				}
			} else if ps := strings.TrimSpace(principal.SpaceSlug); ps != "" && s.projectsHasSpaceSlug {
				b.WriteString(` AND p.space_slug = ` + addArg(ps))
			}

			uid := strings.TrimSpace(principal.UserID)
			if suitekit.IsUUID(uid) {
				uidArg := addArg(uid)
				b.WriteString(` AND (p.visibility = 'space' OR p.owner_id = ` + uidArg + `::uuid OR EXISTS (SELECT 1 FROM app_workspace_projects.project_members pm WHERE pm.project_id = p.id AND pm.user_id = ` + uidArg + `::uuid))`)
			} else {
				b.WriteString(` AND p.visibility = 'space'`)
			}
		}
	}

	// Optional requested spaceSlugs filter.
	cleanSlugs := make([]string, 0, len(spaceSlugs))
	for _, sl := range spaceSlugs {
		if sl = strings.TrimSpace(sl); sl != "" {
			cleanSlugs = append(cleanSlugs, sl)
		}
	}
	if len(cleanSlugs) > 0 && s.projectsHasSpaceSlug {
		b.WriteString(` AND p.space_slug = ANY(` + addArg(cleanSlugs) + `::text[])`)
	}

	// Search query matching project fields + active non-expired project_memory (search_tokens FTS + ILIKE).
	if q := strings.TrimSpace(query); q != "" {
		qArg := addArg(q)
		patArg := addArg("%" + EscapeSQLLike(q) + "%")
		b.WriteString(` AND (
			p.name ILIKE ` + patArg + ` ESCAPE '\'
			OR p.slug ILIKE ` + patArg + ` ESCAPE '\'
			OR p.brief_md ILIKE ` + patArg + ` ESCAPE '\'
			OR EXISTS (
				SELECT 1
				FROM app_workspace_projects.project_memory m
				WHERE m.project_id = p.id
				  AND m.status = 'active'
				  AND (m.expires_at IS NULL OR m.expires_at > now())
				  AND (
				    (NULLIF(plainto_tsquery('simple', ` + qArg + `), ''::tsquery) IS NOT NULL AND m.search_tokens @@ plainto_tsquery('simple', ` + qArg + `))
				    OR (NULLIF(plainto_tsquery('english', ` + qArg + `), ''::tsquery) IS NOT NULL AND m.search_tokens @@ plainto_tsquery('english', ` + qArg + `))
				    OR m.title ILIKE ` + patArg + ` ESCAPE '\'
				    OR m.content_md ILIKE ` + patArg + ` ESCAPE '\'
				  )
			)
		)`)
	}

	b.WriteString(` ORDER BY p.updated_at DESC, p.id ASC LIMIT ` + addArg(limit))

	rows, err := s.pool.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjects(rows)
}

func appendSpaceACLClause(b *strings.Builder, addArg func(any) string, hasSpaceSlug bool, allowedIDs, allowedSlugs []string) {
	var parts []string
	if len(allowedIDs) > 0 {
		parts = append(parts, `p.space_id = ANY(`+addArg(allowedIDs)+`::uuid[])`)
	}
	if len(allowedSlugs) > 0 && hasSpaceSlug {
		parts = append(parts, `p.space_slug = ANY(`+addArg(allowedSlugs)+`::text[])`)
	}
	if len(parts) == 0 {
		b.WriteString(` AND false`)
		return
	}
	b.WriteString(` AND (` + strings.Join(parts, ` OR `) + `)`)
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
	out := make([]Project, 0)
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

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPGMemoryRow(row rowScanner) (*ProjectMemory, error) {
	var mem ProjectMemory
	var srcRaw []byte
	err := row.Scan(
		&mem.ID, &mem.OrgID, &mem.ProjectID, &mem.Kind, &mem.Title, &mem.ContentMD, &mem.Status,
		&mem.Authority, &mem.Confidence, &srcRaw, &mem.SupersedesID, &mem.Version, &mem.Stale, &mem.StaleReason,
		&mem.ProposedBy, &mem.ApprovedBy, &mem.ApprovedAt, &mem.ExpiresAt, &mem.CreatedAt, &mem.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(srcRaw, &mem.SourceLinks)
	if mem.SourceLinks == nil {
		mem.SourceLinks = []string{}
	}
	return &mem, nil
}
