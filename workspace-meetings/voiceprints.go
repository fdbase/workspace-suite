package meetings

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// Supported tenant-level voiceprint governance policies (ADR-0011 Decision 1A).
const (
	VoiceprintPolicyDisabled     = "disabled"
	VoiceprintPolicyPersonalOnly = "personal_only"
	VoiceprintPolicyOrgOptIn     = "org_opt_in"

	VoiceprintRoleMe      = "me"
	VoiceprintRoleContact = "contact"

	VoiceprintConsentEnroll = "explicit_enroll"
	VoiceprintConsentClaim  = "meeting_claim"

	MaxVoiceprintPrototypes   = 12
	DefaultVoiceprintEMAAlpha = 0.08
	MinVoiceprintVectorDim    = 16
	MaxVoiceprintVectorDim    = 1024
)

// VoiceprintPolicyState represents the tenant-level voiceprint governance switch.
type VoiceprintPolicyState struct {
	OrgID     string     `json:"org_id"`
	Policy    string     `json:"policy"` // disabled | personal_only | org_opt_in
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// SpeakerVoiceprint represents a governed speaker voiceprint profile.
type SpeakerVoiceprint struct {
	ID               string    `json:"id"`
	OrgID            string    `json:"org_id"`
	OwnerUserID      string    `json:"owner_user_id,omitempty"`
	LinkedUserID     string    `json:"linked_user_id,omitempty"`
	DisplayName      string    `json:"display_name"`
	Role             string    `json:"role"` // me | contact
	Aliases          []string  `json:"aliases"`
	EmbeddingModelID string    `json:"embedding_model_id"`
	CentroidDim      int       `json:"centroid_dim"`
	PrototypeCount   int       `json:"prototype_count"`
	AutoUpdate       bool      `json:"auto_update"`
	ConsentSource    string    `json:"consent_source"` // explicit_enroll | meeting_claim
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`

	// Internal vectors omitted from public JSON responses to avoid leaking raw biometric embeddings.
	Centroid   []float32   `json:"-"`
	Prototypes [][]float32 `json:"-"`
}

// VoiceprintPrototypeRecord represents one persisted cross-environment prototype vector.
type VoiceprintPrototypeRecord struct {
	ID           string
	VoiceprintID string
	OrgID        string
	SourceTag    string
	Vector       []float32
	CreatedAt    time.Time
}

// EnrollVoiceprintInput configures explicit speaker voiceprint enrollment.
type EnrollVoiceprintInput struct {
	DisplayName      string    `json:"display_name"`
	Role             string    `json:"role,omitempty"`
	Aliases          []string  `json:"aliases,omitempty"`
	OwnerUserID      string    `json:"owner_user_id,omitempty"`
	LinkedUserID     string    `json:"linked_user_id,omitempty"`
	EmbeddingModelID string    `json:"embedding_model_id,omitempty"`
	Embedding192D    []float32 `json:"embedding_192d,omitempty"`
	SourceTag        string    `json:"source_tag,omitempty"`
	AutoUpdate       *bool     `json:"auto_update,omitempty"`
	ConsentSource    string    `json:"consent_source,omitempty"`
	SpaceSlug        string    `json:"space_slug,omitempty"`
	RelPath          string    `json:"rel_path,omitempty"`
	AudioFileID      string    `json:"audio_file_id,omitempty"`
	StartSec         *float64  `json:"start_sec,omitempty"`
	EndSec           *float64  `json:"end_sec,omitempty"`
}

// ClaimSpeakerInput claims a detected speaker in a meeting and optionally persists
// their centroid vector into the governed voiceprint library + triggers 0-GPU asr.reprocess.
type ClaimSpeakerInput struct {
	SpeakerID      string    `json:"speaker_id"`
	DisplayName    string    `json:"display_name"`
	Role           string    `json:"role,omitempty"`
	Aliases        []string  `json:"aliases,omitempty"`
	LinkedUserID   string    `json:"linked_user_id,omitempty"`
	SaveVoiceprint bool      `json:"save_voiceprint,omitempty"`
	SourceTag      string    `json:"source_tag,omitempty"`
	Embedding192D  []float32 `json:"embedding_192d,omitempty"`
}

// ClaimSpeakerResult returns the refreshed meeting and optional enrolled/updated voiceprint.
type ClaimSpeakerResult struct {
	Meeting              *Meeting           `json:"meeting"`
	Voiceprint           *SpeakerVoiceprint `json:"voiceprint,omitempty"`
	ReprocessedViaPlugin bool               `json:"reprocessed_via_plugin"`
	ElapsedMS            int64              `json:"elapsed_ms"`
}

func isValidVoiceprintPolicy(p string) bool {
	switch p {
	case VoiceprintPolicyDisabled, VoiceprintPolicyPersonalOnly, VoiceprintPolicyOrgOptIn:
		return true
	default:
		return false
	}
}

// GetVoiceprintPolicy returns the tenant's voiceprint governance policy (defaults conservatively to 'disabled').
func (p *Plugin) GetVoiceprintPolicy(ctx context.Context, principal extsdk.Principal) (VoiceprintPolicyState, error) {
	if err := authorizeAccess(principal, principal.OrgID, "", "", accessRead); err != nil {
		return VoiceprintPolicyState{}, err
	}
	return p.store.GetVoiceprintPolicy(ctx, principal.OrgID)
}

// SetVoiceprintPolicy updates the tenant's voiceprint governance policy (admin/owner only).
func (p *Plugin) SetVoiceprintPolicy(ctx context.Context, principal extsdk.Principal, policy string) (VoiceprintPolicyState, error) {
	if err := authorizeAccess(principal, principal.OrgID, "", "", accessAdmin); err != nil {
		return VoiceprintPolicyState{}, err
	}
	pol := strings.ToLower(strings.TrimSpace(policy))
	if !isValidVoiceprintPolicy(pol) {
		return VoiceprintPolicyState{}, fmt.Errorf("%w: voiceprint_policy must be disabled|personal_only|org_opt_in, got %q", ErrInvalidInput, policy)
	}
	return p.store.SetVoiceprintPolicy(ctx, principal.OrgID, pol, principal.UserID, p.now().UTC())
}

// CheckVoiceprintPolicyAllowed enforces tenant voiceprint_policy before biometric writes or matching.
func (p *Plugin) CheckVoiceprintPolicyAllowed(ctx context.Context, orgID, actorUserID string) (string, error) {
	st, err := p.store.GetVoiceprintPolicy(ctx, orgID)
	if err != nil {
		return "", err
	}
	switch st.Policy {
	case VoiceprintPolicyDisabled, "":
		return VoiceprintPolicyDisabled, ErrVoiceprintForbidden
	case VoiceprintPolicyPersonalOnly:
		if strings.TrimSpace(actorUserID) == "" {
			return st.Policy, ErrVoiceprintForbidden
		}
		return st.Policy, nil
	case VoiceprintPolicyOrgOptIn:
		return st.Policy, nil
	default:
		return VoiceprintPolicyDisabled, ErrVoiceprintForbidden
	}
}

// ListVoiceprints returns voiceprints visible to principal under the org's voiceprint_policy.
func (p *Plugin) ListVoiceprints(ctx context.Context, principal extsdk.Principal) ([]SpeakerVoiceprint, string, error) {
	if err := authorizeAccess(principal, principal.OrgID, "", "", accessRead); err != nil {
		return nil, VoiceprintPolicyDisabled, err
	}
	st, err := p.store.GetVoiceprintPolicy(ctx, principal.OrgID)
	if err != nil {
		return nil, VoiceprintPolicyDisabled, err
	}
	if st.Policy == VoiceprintPolicyDisabled {
		return []SpeakerVoiceprint{}, st.Policy, nil
	}
	ownerFilter := ""
	if st.Policy == VoiceprintPolicyPersonalOnly {
		ownerFilter = strings.TrimSpace(principal.UserID)
		if ownerFilter == "" {
			return []SpeakerVoiceprint{}, st.Policy, nil
		}
	}
	items, err := p.store.ListVoiceprints(ctx, principal.OrgID, ownerFilter)
	if err != nil {
		return nil, st.Policy, err
	}
	return items, st.Policy, nil
}

// EnrollVoiceprint explicitly enrolls a speaker voiceprint subject to tenant voiceprint_policy.
func (p *Plugin) EnrollVoiceprint(ctx context.Context, principal extsdk.Principal, in EnrollVoiceprintInput, authHeaders map[string]string) (*SpeakerVoiceprint, error) {
	if err := authorizeAccess(principal, principal.OrgID, "", strings.TrimSpace(in.SpaceSlug), accessWrite); err != nil {
		return nil, err
	}
	policy, err := p.CheckVoiceprintPolicyAllowed(ctx, principal.OrgID, principal.UserID)
	if err != nil {
		return nil, err
	}

	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		return nil, fmt.Errorf("%w: display_name is required", ErrInvalidInput)
	}
	role := strings.ToLower(strings.TrimSpace(in.Role))
	if role == "" {
		role = VoiceprintRoleContact
	}
	if role != VoiceprintRoleMe && role != VoiceprintRoleContact {
		return nil, fmt.Errorf("%w: role must be me|contact, got %q", ErrInvalidInput, in.Role)
	}
	consentSource := strings.TrimSpace(in.ConsentSource)
	if consentSource == "" {
		consentSource = VoiceprintConsentEnroll
	}
	if consentSource != VoiceprintConsentEnroll && consentSource != VoiceprintConsentClaim {
		return nil, fmt.Errorf("%w: unsupported consent_source %q", ErrInvalidInput, consentSource)
	}

	modelID := strings.TrimSpace(in.EmbeddingModelID)
	if modelID == "" {
		modelID = DefaultEmbeddingModelID
	}

	vec := in.Embedding192D
	if len(vec) == 0 && (strings.TrimSpace(in.RelPath) != "" || strings.TrimSpace(in.AudioFileID) != "") {
		extracted, extractedModel, exErr := p.extractVoiceprintViaPlugin(ctx, principal, in, authHeaders)
		if exErr != nil {
			return nil, exErr
		}
		vec = extracted
		if extractedModel != "" {
			modelID = extractedModel
		}
	}
	if len(vec) < MinVoiceprintVectorDim || len(vec) > MaxVoiceprintVectorDim {
		return nil, fmt.Errorf("%w: embedding dimension %d out of range [%d,%d]", ErrInvalidInput, len(vec), MinVoiceprintVectorDim, MaxVoiceprintVectorDim)
	}
	vec = l2Normalize(vec)

	ownerUserID := strings.TrimSpace(in.OwnerUserID)
	if policy == VoiceprintPolicyPersonalOnly || !isOrgAdminRole(principal.Role) {
		ownerUserID = strings.TrimSpace(principal.UserID)
	} else if ownerUserID == "" {
		ownerUserID = strings.TrimSpace(principal.UserID)
	}

	autoUpdate := true
	if in.AutoUpdate != nil {
		autoUpdate = *in.AutoUpdate
	}

	vp := SpeakerVoiceprint{
		OrgID:            principal.OrgID,
		OwnerUserID:      ownerUserID,
		LinkedUserID:     strings.TrimSpace(in.LinkedUserID),
		DisplayName:      displayName,
		Role:             role,
		Aliases:          normalizeUniqueStrings(in.Aliases),
		EmbeddingModelID: modelID,
		Centroid:         vec,
		CentroidDim:      len(vec),
		AutoUpdate:       autoUpdate,
		ConsentSource:    consentSource,
		CreatedAt:        p.now().UTC(),
		UpdatedAt:        p.now().UTC(),
	}
	return p.store.CreateVoiceprint(ctx, vp, strings.TrimSpace(in.SourceTag))
}

// AddVoiceprintPrototype appends a cross-environment prototype (enforcing <= 12 prototypes & EMA centroid).
func (p *Plugin) AddVoiceprintPrototype(ctx context.Context, principal extsdk.Principal, voiceprintID, sourceTag string, vec []float32, emaAlpha float64) (*SpeakerVoiceprint, error) {
	if err := authorizeAccess(principal, principal.OrgID, "", "", accessWrite); err != nil {
		return nil, err
	}
	if _, err := p.CheckVoiceprintPolicyAllowed(ctx, principal.OrgID, principal.UserID); err != nil {
		return nil, err
	}
	existing, err := p.store.GetVoiceprint(ctx, principal.OrgID, voiceprintID)
	if err != nil {
		return nil, err
	}
	if !isOrgAdminRole(principal.Role) && (strings.TrimSpace(principal.UserID) == "" || existing.OwnerUserID != strings.TrimSpace(principal.UserID)) {
		return nil, ErrVoiceprintAccessDenied
	}
	if len(vec) < MinVoiceprintVectorDim || len(vec) > MaxVoiceprintVectorDim {
		return nil, fmt.Errorf("%w: invalid prototype vector dim %d", ErrInvalidInput, len(vec))
	}
	if emaAlpha <= 0 || emaAlpha >= 1 {
		emaAlpha = DefaultVoiceprintEMAAlpha
	}
	return p.store.AddVoiceprintPrototype(ctx, principal.OrgID, voiceprintID, strings.TrimSpace(sourceTag), l2Normalize(vec), emaAlpha, p.now().UTC())
}

// DeleteVoiceprint enforces Right to Erasure: physically hard-deletes voiceprint + all prototypes.
func (p *Plugin) DeleteVoiceprint(ctx context.Context, principal extsdk.Principal, voiceprintID string) error {
	if err := authorizeAccess(principal, principal.OrgID, "", "", accessWrite); err != nil {
		return err
	}
	existing, err := p.store.GetVoiceprint(ctx, principal.OrgID, voiceprintID)
	if err != nil {
		return err
	}
	if !isOrgAdminRole(principal.Role) && (strings.TrimSpace(principal.UserID) == "" || existing.OwnerUserID != strings.TrimSpace(principal.UserID)) {
		return ErrVoiceprintAccessDenied
	}
	return p.store.DeleteVoiceprint(ctx, principal.OrgID, voiceprintID)
}

// ClaimSpeaker claims a detected speaker in a meeting, optionally enrolls/updates their voiceprint,
// and invokes 0-GPU asr.reprocess (when connected) to refresh segments, speaker_matches, and search_tokens.
func (p *Plugin) ClaimSpeaker(ctx context.Context, principal extsdk.Principal, meetingID string, in ClaimSpeakerInput) (*ClaimSpeakerResult, error) {
	started := time.Now()
	speakerID := strings.TrimSpace(in.SpeakerID)
	displayName := strings.TrimSpace(in.DisplayName)
	if speakerID == "" || displayName == "" {
		return nil, fmt.Errorf("%w: speaker_id and display_name are required", ErrInvalidInput)
	}

	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}

	var savedVP *SpeakerVoiceprint
	if in.SaveVoiceprint {
		policy, pErr := p.CheckVoiceprintPolicyAllowed(ctx, mt.OrgID, principal.UserID)
		if pErr != nil {
			return nil, pErr
		}
		vec := in.Embedding192D
		if len(vec) == 0 && len(mt.SpeakerCentroids) > 0 {
			if c, ok := mt.SpeakerCentroids[speakerID]; ok && len(c) > 0 {
				vec = c
			}
		}
		if len(vec) < MinVoiceprintVectorDim {
			return nil, fmt.Errorf("%w: no centroid vector cached for speaker %q (provide embedding_192d or transcribe with voiceprint-capable ASR plugin)", ErrInvalidInput, speakerID)
		}
		ownerFilter := ""
		if policy == VoiceprintPolicyPersonalOnly {
			ownerFilter = principal.UserID
		}
		existingVP, _ := p.store.FindVoiceprintByDisplayName(ctx, mt.OrgID, displayName, ownerFilter)
		sourceTag := strings.TrimSpace(in.SourceTag)
		if sourceTag == "" {
			sourceTag = "meeting:" + mt.ID
		}
		if existingVP != nil {
			savedVP, err = p.store.AddVoiceprintPrototype(ctx, mt.OrgID, existingVP.ID, sourceTag, l2Normalize(vec), DefaultVoiceprintEMAAlpha, p.now().UTC())
			if err != nil {
				return nil, err
			}
		} else {
			savedVP, err = p.EnrollVoiceprint(ctx, principal, EnrollVoiceprintInput{
				DisplayName:   displayName,
				Role:          in.Role,
				Aliases:       in.Aliases,
				LinkedUserID:  in.LinkedUserID,
				Embedding192D: vec,
				SourceTag:     sourceTag,
				ConsentSource: VoiceprintConsentClaim,
				SpaceSlug:     mt.SpaceSlug,
			}, nil)
			if err != nil {
				return nil, err
			}
		}
	}

	reprocessedViaPlugin := false
	var updatedSegments []TranscriptSegment
	updatedMatches := make(map[string]ASRPluginSpeakerMatch, len(mt.SpeakerMatches)+1)
	for k, v := range mt.SpeakerMatches {
		updatedMatches[k] = v
	}

	if p.asrPlugin != nil {
		if _, ok := p.asrPlugin.Available(ctx); ok {
			rawSegs := mt.RawSegments
			if len(rawSegs) == 0 {
				rawSegs = transcriptSegmentsToPluginSegments(effectiveSegments(*mt))
			}
			asrCtx, _ := p.BuildASRContextForMeeting(ctx, principal, mt.OrgID, mt.SpaceID, mt.SpaceSlug, nil, in.SaveVoiceprint)
			var vpCands []ASRPluginVoiceprintCandidate
			var corrRules []ASRPluginCorrectionRule
			var zhEntities []string
			if asrCtx != nil {
				vpCands = asrCtx.Voiceprints
				corrRules = asrCtx.Corrections
				zhEntities = asrCtx.ChineseEntities
			}
			reprocRes, rErr := p.asrPlugin.Reprocess(ctx, ASRPluginReprocessRequest{
				RawSegments:          rawSegs,
				SpeakerCentroids:     mt.SpeakerCentroids,
				Voiceprints:          vpCands,
				VoiceprintCandidates: vpCands,
				SpeakerOverrides:     map[string]string{speakerID: displayName},
				Corrections:          corrRules,
				CorrectionRules:      corrRules,
				ChineseEntities:      zhEntities,
			})
			if rErr == nil && reprocRes != nil && len(reprocRes.Segments) > 0 {
				updatedSegments = pluginSegmentsToTranscriptSegments(reprocRes.Segments)
				if len(reprocRes.SpeakerMatches) > 0 {
					updatedMatches = reprocRes.SpeakerMatches
				}
				reprocessedViaPlugin = true
			}
		}
	}

	if len(updatedSegments) == 0 {
		segs := effectiveSegments(*mt)
		for i := range segs {
			curName := strings.TrimSpace(firstNonEmpty(segs[i].SpeakerName, segs[i].Speaker))
			if strings.EqualFold(segs[i].SpeakerID, speakerID) || strings.EqualFold(curName, speakerID) {
				segs[i].SpeakerName = displayName
				segs[i].Speaker = displayName
			}
		}
		updatedSegments = normalizeSegments(segs)
	}

	vpID := ""
	if savedVP != nil {
		vpID = savedVP.ID
	}
	updatedMatches[speakerID] = ASRPluginSpeakerMatch{
		Status:       "confirmed",
		Matched:      true,
		VoiceprintID: vpID,
		Name:         displayName,
		Source:       "override",
	}

	actions := append([]ActionItem(nil), mt.ActionItems...)
	for i := range actions {
		if strings.EqualFold(strings.TrimSpace(actions[i].Owner), speakerID) {
			actions[i].Owner = displayName
		}
	}

	md := renderSegmentsMarkdown(updatedSegments)
	summary := mt.SummaryJSON
	summary.Speakers = collectSpeakers(updatedSegments)
	keywords := extractKeywordsFromSegments(updatedSegments, 12)

	updated, err := p.store.UpdateSegmentsMatchesAndActions(ctx, mt.ID, md, updatedSegments, mt.RawSegments, mt.SpeakerCentroids, updatedMatches, summary, keywords, actions)
	if err != nil {
		return nil, err
	}

	return &ClaimSpeakerResult{
		Meeting:              updated,
		Voiceprint:           savedVP,
		ReprocessedViaPlugin: reprocessedViaPlugin,
		ElapsedMS:            time.Since(started).Milliseconds(),
	}, nil
}

func (p *Plugin) extractVoiceprintViaPlugin(ctx context.Context, principal extsdk.Principal, in EnrollVoiceprintInput, authHeaders map[string]string) ([]float32, string, error) {
	if p.asrPlugin == nil {
		return nil, "", fmt.Errorf("%w: no fdbase.asr/v1 plugin connected for audio voiceprint extraction", ErrASRNotConfigured)
	}
	pluginSlug, ok := p.asrPlugin.Available(ctx)
	if !ok {
		return nil, "", fmt.Errorf("%w: ASR plugin is offline", ErrASRNotConfigured)
	}
	spaceSlug := firstNonEmpty(strings.TrimSpace(in.SpaceSlug), strings.TrimSpace(principal.SpaceSlug))
	relPath := strings.TrimSpace(in.RelPath)
	if relPath == "" && strings.TrimSpace(in.AudioFileID) != "" {
		relPath = "meetings/voiceprint/" + strings.TrimSpace(in.AudioFileID)
	}
	if spaceSlug == "" || relPath == "" {
		return nil, "", fmt.Errorf("%w: space_slug and rel_path (or audio_file_id) are required for audio voiceprint extraction", ErrInvalidInput)
	}
	ticketResp, err := p.ticketClient.IssueScopedTicket(ctx, ScopedTicketRequest{
		SpaceSlug:   spaceSlug,
		RelPath:     relPath,
		PluginID:    pluginSlug,
		Mode:        "read",
		TTLSeconds:  int(p.ticketTTL.Seconds()),
		AuthHeaders: authHeaders,
	})
	if err != nil {
		return nil, "", err
	}
	res, err := p.asrPlugin.ExtractVoiceprint(ctx, ASRPluginExtractVoiceprintRequest{
		AudioTicketURL: ticketResp.StreamURL,
		StartSec:       in.StartSec,
		EndSec:         in.EndSec,
	})
	if err != nil {
		return nil, "", err
	}
	if res == nil || len(res.Embedding192D) == 0 {
		return nil, "", fmt.Errorf("%w: ASR plugin returned empty voiceprint embedding", ErrASRFailed)
	}
	return res.Embedding192D, strings.TrimSpace(res.EmbeddingModelID), nil
}

// --- Pure float32 vector & prototype math matching ADR-0011 / local-asr ---

func encodeFloat32Vec(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:(i+1)*4], math.Float32bits(v))
	}
	return buf
}

func decodeFloat32Vec(raw []byte) []float32 {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil
	}
	n := len(raw) / 4
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : (i+1)*4]))
	}
	return out
}

func l2Normalize(vec []float32) []float32 {
	out := make([]float32, len(vec))
	var sum float64
	for _, v := range vec {
		f := float64(v)
		sum += f * f
	}
	norm := math.Sqrt(sum)
	if norm <= 1e-12 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		copy(out, vec)
		return out
	}
	for i, v := range vec {
		out[i] = float32(float64(v) / norm)
	}
	return out
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		na += fa * fa
		nb += fb * fb
	}
	denom := math.Sqrt(na) * math.Sqrt(nb)
	if denom <= 1e-12 {
		return 0
	}
	return dot / denom
}

func emaUpdateCentroid(existing, incoming []float32, alpha float64) []float32 {
	if len(existing) == 0 || len(existing) != len(incoming) {
		return l2Normalize(incoming)
	}
	merged := make([]float32, len(existing))
	oneMinus := 1.0 - alpha
	for i := range existing {
		merged[i] = float32(oneMinus*float64(existing[i]) + alpha*float64(incoming[i]))
	}
	return l2Normalize(merged)
}

func findMostRedundantOlderIndex(vecs [][]float32) int {
	if len(vecs) <= 1 {
		return 0
	}
	bestSim := -2.0
	dropIdx := 0
	for i := 0; i < len(vecs); i++ {
		for j := i + 1; j < len(vecs); j++ {
			sim := cosineSimilarity(vecs[i], vecs[j])
			if sim > bestSim {
				bestSim = sim
				dropIdx = i // i < j, so i is older
			}
		}
	}
	return dropIdx
}

func normalizeUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}
