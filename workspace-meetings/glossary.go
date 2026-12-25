package meetings

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	GlossaryKindHotword    = "hotword"
	GlossaryKindCorrection = "correction"

	GlossaryModeLiteral    = "literal"
	GlossaryModeIgnoreCase = "ignorecase"
	GlossaryModeRegex      = "regex"

	EvolutionStatusPending  = "pending"
	EvolutionStatusApplied  = "applied"
	EvolutionStatusRejected = "rejected"

	MaxDynamicHotwords = 24
)

// GlossaryTerm maps to `asr_glossary_terms` (tenant/space hotwords and exact/regex correction rules).
type GlossaryTerm struct {
	ID           string    `json:"id"`
	OrgID        string    `json:"org_id"`
	SpaceID      string    `json:"space_id,omitempty"`
	SpaceSlug    string    `json:"space_slug,omitempty"`
	Kind         string    `json:"kind"` // hotword | correction
	Term         string    `json:"term,omitempty"`
	WrongPattern string    `json:"wrong_pattern,omitempty"`
	RightText    string    `json:"right_text,omitempty"`
	MatchMode    string    `json:"match_mode"` // literal | ignorecase | regex
	Weight       float64   `json:"weight"`
	Hits         int       `json:"hits"`
	Enabled      bool      `json:"enabled"`
	CreatedBy    string    `json:"created_by,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CreateGlossaryTermInput creates a hotword or correction rule in `asr_glossary_terms`.
type CreateGlossaryTermInput struct {
	SpaceID      string  `json:"space_id,omitempty"`
	SpaceSlug    string  `json:"space_slug,omitempty"`
	Kind         string  `json:"kind,omitempty"`
	Term         string  `json:"term,omitempty"`
	WrongPattern string  `json:"wrong_pattern,omitempty"`
	RightText    string  `json:"right_text,omitempty"`
	MatchMode    string  `json:"match_mode,omitempty"`
	Weight       float64 `json:"weight,omitempty"`
	Enabled      *bool   `json:"enabled,omitempty"`
}

// EvolutionCandidate maps to `asr_evolution_candidates`.
type EvolutionCandidate struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"org_id"`
	SpaceID     string    `json:"space_id,omitempty"`
	SpaceSlug   string    `json:"space_slug,omitempty"`
	MeetingID   string    `json:"meeting_id,omitempty"`
	WrongText   string    `json:"wrong_text"`
	RightText   string    `json:"right_text"`
	Occurrences int       `json:"occurrences"`
	PinyinMatch bool      `json:"pinyin_match"`
	PinyinNear  bool      `json:"pinyin_near"`
	Status      string    `json:"status"` // pending | applied | rejected
	ReviewedBy  string    `json:"reviewed_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ApplyEvolutionPair describes an inline wrong->right pair to apply directly into the glossary.
type ApplyEvolutionPair struct {
	WrongText string `json:"wrong_text"`
	RightText string `json:"right_text"`
	MatchMode string `json:"match_mode,omitempty"`
}

// ApplyEvolutionInput approves pending evolution candidates, or extracts & applies diff pairs.
type ApplyEvolutionInput struct {
	SpaceID      string               `json:"space_id,omitempty"`
	SpaceSlug    string               `json:"space_slug,omitempty"`
	MeetingID    string               `json:"meeting_id,omitempty"`
	CandidateIDs []string             `json:"candidate_ids,omitempty"`
	Pairs        []ApplyEvolutionPair `json:"pairs,omitempty"`
	RawText      string               `json:"raw_text,omitempty"`
	EditedText   string               `json:"edited_text,omitempty"`
	Reject       bool                 `json:"reject,omitempty"`
}

// ApplyEvolutionResult summarizes glossary terms created/updated from evolution candidates.
type ApplyEvolutionResult struct {
	AppliedCount  int            `json:"applied_count"`
	RejectedCount int            `json:"rejected_count"`
	Terms         []GlossaryTerm `json:"terms"`
}

// ASRContextBundle aggregates Top-24 hotwords, correction rules, Chinese entities,
// and policy-filtered voiceprint candidates for one transcription/reprocess call.
type ASRContextBundle struct {
	Hotwords        []string                       `json:"hotwords"`
	Corrections     []ASRPluginCorrectionRule      `json:"corrections"`
	ChineseEntities []string                       `json:"chinese_entities"`
	Voiceprints     []ASRPluginVoiceprintCandidate `json:"voiceprints"`
}

func validateAndNormalizeGlossaryTerm(orgID, spaceID, spaceSlug, createdBy string, in CreateGlossaryTermInput) (GlossaryTerm, error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		if strings.TrimSpace(in.WrongPattern) != "" && strings.TrimSpace(in.RightText) != "" {
			kind = GlossaryKindCorrection
		} else {
			kind = GlossaryKindHotword
		}
	}
	if kind != GlossaryKindHotword && kind != GlossaryKindCorrection {
		return GlossaryTerm{}, fmt.Errorf("%w: kind must be hotword|correction, got %q", ErrInvalidInput, kind)
	}

	term := strings.TrimSpace(in.Term)
	wrong := strings.TrimSpace(in.WrongPattern)
	right := strings.TrimSpace(in.RightText)
	if kind == GlossaryKindHotword {
		if term == "" {
			term = right
		}
		if term == "" {
			return GlossaryTerm{}, fmt.Errorf("%w: term is required for hotword", ErrInvalidInput)
		}
	} else {
		if wrong == "" || right == "" {
			return GlossaryTerm{}, fmt.Errorf("%w: wrong_pattern and right_text are required for correction", ErrInvalidInput)
		}
		if term == "" {
			term = right
		}
	}

	matchMode := strings.ToLower(strings.TrimSpace(in.MatchMode))
	if matchMode == "" {
		matchMode = GlossaryModeLiteral
	}
	if matchMode != GlossaryModeLiteral && matchMode != GlossaryModeIgnoreCase && matchMode != GlossaryModeRegex {
		return GlossaryTerm{}, fmt.Errorf("%w: invalid match_mode %q", ErrInvalidInput, matchMode)
	}
	if matchMode == GlossaryModeRegex {
		if len(wrong) > 256 {
			return GlossaryTerm{}, fmt.Errorf("%w: regex wrong_pattern exceeds 256 bytes", ErrInvalidInput)
		}
		if _, err := regexp.Compile(wrong); err != nil {
			return GlossaryTerm{}, fmt.Errorf("%w: invalid regex wrong_pattern: %v", ErrInvalidInput, err)
		}
	}
	weight := in.Weight
	if weight <= 0 {
		weight = 1.0
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	return GlossaryTerm{
		OrgID:        orgID,
		SpaceID:      strings.TrimSpace(spaceID),
		SpaceSlug:    strings.TrimSpace(spaceSlug),
		Kind:         kind,
		Term:         term,
		WrongPattern: wrong,
		RightText:    right,
		MatchMode:    matchMode,
		Weight:       weight,
		Enabled:      enabled,
		CreatedBy:    strings.TrimSpace(createdBy),
	}, nil
}

// ListGlossary lists glossary terms and pending evolution candidates for principal's org/space.
func (p *Plugin) ListGlossary(ctx context.Context, principal extsdk.Principal, spaceID, spaceSlug, kind string) ([]GlossaryTerm, []EvolutionCandidate, error) {
	spaceID = strings.TrimSpace(spaceID)
	spaceSlug = strings.TrimSpace(spaceSlug)
	if err := authorizeAccess(principal, principal.OrgID, spaceID, spaceSlug, accessRead); err != nil {
		return nil, nil, err
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind != "" && kind != GlossaryKindHotword && kind != GlossaryKindCorrection {
		return nil, nil, fmt.Errorf("%w: invalid glossary kind %q", ErrInvalidInput, kind)
	}
	items, err := p.store.ListGlossaryTerms(ctx, principal.OrgID, spaceID, spaceSlug, kind)
	if err != nil {
		return nil, nil, err
	}
	cands, err := p.store.ListEvolutionCandidates(ctx, principal.OrgID, EvolutionStatusPending)
	if err != nil {
		return nil, nil, err
	}
	return items, cands, nil
}

// CreateGlossaryTerm adds a hotword or correction rule for the org (admin) or a specific space (write).
func (p *Plugin) CreateGlossaryTerm(ctx context.Context, principal extsdk.Principal, in CreateGlossaryTermInput) (*GlossaryTerm, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	var orgID, spaceID, spaceSlug string
	if strings.TrimSpace(in.SpaceID) != "" || strings.TrimSpace(in.SpaceSlug) != "" {
		var err error
		orgID, spaceID, spaceSlug, err = resolveCreateTenantScope(principal, principal.OrgID, in.SpaceID, in.SpaceSlug)
		if err != nil {
			return nil, err
		}
	} else {
		// Org-global glossary term requires admin/owner role.
		if err := authorizeAccess(principal, principal.OrgID, "", "", accessAdmin); err != nil {
			return nil, err
		}
		orgID = principal.OrgID
	}
	term, err := validateAndNormalizeGlossaryTerm(orgID, spaceID, spaceSlug, principal.UserID, in)
	if err != nil {
		return nil, err
	}
	return p.store.CreateGlossaryTerm(ctx, term)
}

// DeleteGlossaryTerm removes a glossary term by ID with ACL enforcement.
func (p *Plugin) DeleteGlossaryTerm(ctx context.Context, principal extsdk.Principal, termID string) error {
	if err := requireAuthenticated(principal); err != nil {
		return err
	}
	term, err := p.store.GetGlossaryTerm(ctx, principal.OrgID, termID)
	if err != nil {
		return err
	}
	if term.SpaceID == "" && term.SpaceSlug == "" {
		if err := authorizeAccess(principal, term.OrgID, "", "", accessAdmin); err != nil {
			return err
		}
	} else {
		if err := authorizeAccess(principal, term.OrgID, term.SpaceID, term.SpaceSlug, accessWrite); err != nil {
			return err
		}
	}
	return p.store.DeleteGlossaryTerm(ctx, principal.OrgID, termID)
}

// ApplyEvolutionCandidates approves (or rejects) pending evolution candidates or inline/diff pairs into asr_glossary_terms.
func (p *Plugin) ApplyEvolutionCandidates(ctx context.Context, principal extsdk.Principal, in ApplyEvolutionInput) (*ApplyEvolutionResult, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}

	orgID := principal.OrgID
	spaceID := strings.TrimSpace(in.SpaceID)
	spaceSlug := strings.TrimSpace(in.SpaceSlug)
	if spaceID != "" || spaceSlug != "" {
		var err error
		orgID, spaceID, spaceSlug, err = resolveCreateTenantScope(principal, orgID, spaceID, spaceSlug)
		if err != nil {
			return nil, err
		}
	}
	if (spaceID == "" && spaceSlug == "") || len(in.CandidateIDs) > 0 {
		if err := authorizeAccess(principal, orgID, "", "", accessAdmin); err != nil {
			return nil, err
		}
	}

	res := &ApplyEvolutionResult{
		Terms: make([]GlossaryTerm, 0),
	}

	pairs := append([]ApplyEvolutionPair(nil), in.Pairs...)
	if strings.TrimSpace(in.RawText) != "" && strings.TrimSpace(in.EditedText) != "" {
		extractedFromPlugin := false
		if p.asrPlugin != nil {
			if _, ok := p.asrPlugin.Available(ctx); ok {
				if diffRes, dErr := p.asrPlugin.EvolveDiff(ctx, ASRPluginEvolveDiffRequest{
					RawText:    in.RawText,
					EditedText: in.EditedText,
				}); dErr == nil && diffRes != nil {
					extractedFromPlugin = true
					for _, dc := range diffRes.DiffCandidates {
						if strings.TrimSpace(dc.Wrong) != "" && strings.TrimSpace(dc.Right) != "" {
							pairs = append(pairs, ApplyEvolutionPair{
								WrongText: dc.Wrong,
								RightText: dc.Right,
								MatchMode: GlossaryModeLiteral,
							})
						}
					}
				}
			}
		}
		if !extractedFromPlugin {
			for _, dc := range ExtractDeterministicDiffCandidates(in.RawText, in.EditedText) {
				if strings.TrimSpace(dc.Wrong) != "" && strings.TrimSpace(dc.Right) != "" {
					pairs = append(pairs, ApplyEvolutionPair{
						WrongText: dc.Wrong,
						RightText: dc.Right,
						MatchMode: GlossaryModeLiteral,
					})
				}
			}
		}
	}

	now := p.now().UTC()
	nextStatus := EvolutionStatusApplied
	if in.Reject {
		nextStatus = EvolutionStatusRejected
	}

	for _, cid := range in.CandidateIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		cand, err := p.store.UpdateEvolutionCandidateStatus(ctx, orgID, cid, nextStatus, principal.UserID, now)
		if err != nil {
			return nil, err
		}
		if in.Reject {
			res.RejectedCount++
			continue
		}
		targetSpaceID := firstNonEmpty(spaceID, cand.SpaceID)
		targetSpaceSlug := firstNonEmpty(spaceSlug, cand.SpaceSlug)
		gt, err := validateAndNormalizeGlossaryTerm(orgID, targetSpaceID, targetSpaceSlug, principal.UserID, CreateGlossaryTermInput{
			Kind:         GlossaryKindCorrection,
			Term:         cand.RightText,
			WrongPattern: cand.WrongText,
			RightText:    cand.RightText,
			MatchMode:    GlossaryModeLiteral,
			Weight:       2.0,
		})
		if err != nil {
			return nil, err
		}
		created, err := p.store.CreateGlossaryTerm(ctx, gt)
		if err != nil {
			return nil, err
		}
		res.Terms = append(res.Terms, *created)
		res.AppliedCount++
	}

	for _, pair := range pairs {
		w := strings.TrimSpace(pair.WrongText)
		r := strings.TrimSpace(pair.RightText)
		if w == "" || r == "" || w == r {
			continue
		}
		gt, err := validateAndNormalizeGlossaryTerm(orgID, spaceID, spaceSlug, principal.UserID, CreateGlossaryTermInput{
			Kind:         GlossaryKindCorrection,
			Term:         r,
			WrongPattern: w,
			RightText:    r,
			MatchMode:    firstNonEmpty(pair.MatchMode, GlossaryModeLiteral),
			Weight:       2.0,
		})
		if err != nil {
			return nil, err
		}
		created, err := p.store.CreateGlossaryTerm(ctx, gt)
		if err != nil {
			return nil, err
		}
		res.Terms = append(res.Terms, *created)
		res.AppliedCount++
	}

	return res, nil
}

// BuildASRContextForMeeting assembles Top-24 dynamic hotwords, correction rules, Chinese 3+ Han entities,
// and policy-filtered voiceprint candidates for one transcription/reprocess call.
func (p *Plugin) BuildASRContextForMeeting(
	ctx context.Context,
	principal extsdk.Principal,
	orgID, spaceID, spaceSlug string,
	explicitHotwords []string,
	enableVoiceprint bool,
) (*ASRContextBundle, error) {
	bundle := &ASRContextBundle{
		Hotwords:        []string{},
		Corrections:     []ASRPluginCorrectionRule{},
		ChineseEntities: []string{},
		Voiceprints:     []ASRPluginVoiceprintCandidate{},
	}

	type scoredHW struct {
		term  string
		score float64
	}
	hwMap := make(map[string]float64)
	addHotword := func(raw string, score float64) {
		t := strings.TrimSpace(raw)
		if t == "" {
			return
		}
		if cur, ok := hwMap[t]; !ok || score > cur {
			hwMap[t] = score
		}
	}

	for _, hw := range explicitHotwords {
		addHotword(hw, 10.0)
	}

	if terms, err := p.store.ListGlossaryTerms(ctx, orgID, spaceID, spaceSlug, ""); err == nil {
		entitySeen := make(map[string]struct{})
		for _, g := range terms {
			if !g.Enabled {
				continue
			}
			score := g.Weight + math.Min(5.0, float64(g.Hits)*0.25)
			if g.Kind == GlossaryKindHotword && g.Term != "" {
				addHotword(g.Term, score)
				if isAllHanMinLen(g.Term, 3) {
					if _, ok := entitySeen[g.Term]; !ok {
						entitySeen[g.Term] = struct{}{}
						bundle.ChineseEntities = append(bundle.ChineseEntities, g.Term)
					}
				}
			} else if g.Kind == GlossaryKindCorrection && g.WrongPattern != "" && g.RightText != "" {
				bundle.Corrections = append(bundle.Corrections, ASRPluginCorrectionRule{
					Wrong: g.WrongPattern,
					Right: g.RightText,
					Mode:  g.MatchMode,
				})
				addHotword(g.RightText, score+1.0)
				if isAllHanMinLen(g.RightText, 3) {
					if _, ok := entitySeen[g.RightText]; !ok {
						entitySeen[g.RightText] = struct{}{}
						bundle.ChineseEntities = append(bundle.ChineseEntities, g.RightText)
					}
				}
			}
		}
	}

	if pol, pErr := p.store.GetVoiceprintPolicy(ctx, orgID); pErr == nil && pol.Policy != VoiceprintPolicyDisabled && (enableVoiceprint || pol.Policy == VoiceprintPolicyOrgOptIn || pol.Policy == VoiceprintPolicyPersonalOnly) {
		ownerFilter := ""
		if pol.Policy == VoiceprintPolicyPersonalOnly {
			ownerFilter = strings.TrimSpace(principal.UserID)
		}
		if vps, vErr := p.store.ListVoiceprintsWithPrototypes(ctx, orgID, ownerFilter); vErr == nil {
			for _, vp := range vps {
				if len(vp.Centroid) == 0 {
					continue
				}
				for _, alias := range vp.Aliases {
					addHotword(alias, 6.0)
				}
				addHotword(vp.DisplayName, 6.5)
				bundle.Voiceprints = append(bundle.Voiceprints, ASRPluginVoiceprintCandidate{
					ID:               vp.ID,
					Name:             vp.DisplayName,
					Role:             vp.Role,
					Aliases:          vp.Aliases,
					Centroid:         vp.Centroid,
					Prototypes:       vp.Prototypes,
					EmbeddingModelID: vp.EmbeddingModelID,
				})
			}
		}
	}

	scored := make([]scoredHW, 0, len(hwMap))
	for t, sc := range hwMap {
		scored = append(scored, scoredHW{term: t, score: sc})
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].term < scored[j].term
	})
	if len(scored) > MaxDynamicHotwords {
		scored = scored[:MaxDynamicHotwords]
	}
	for _, item := range scored {
		bundle.Hotwords = append(bundle.Hotwords, item.term)
	}
	return bundle, nil
}

func isAllHanMinLen(s string, minRunes int) bool {
	count := 0
	for _, r := range s {
		if !unicode.Is(unicode.Han, r) {
			return false
		}
		count++
	}
	return count >= minRunes
}
