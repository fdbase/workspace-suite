package meetings

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	ToolTranscriptQuery = "meetings.transcript_query"
	ToolTranscriptSeek  = "meetings.transcript_seek"
	ToolPromoteMeeting  = "meetings.promote"
	ToolProposeAction         = "meetings.propose_action"
	ToolProposeOntologyAction = "meetings.propose_ontology_action"
	ToolEvolveDiff            = "meetings.evolve_diff"
	ToolClaimSpeaker    = "meetings.claim_speaker"
)

func (p *Plugin) adr0011ToolSpecs() []extsdk.ToolSpec {
	return []extsdk.ToolSpec{
		{
			Name:           ToolTranscriptQuery,
			Title:          "Honest Transcript Query (7-State)",
			Description:    "Deterministic 7-state honest retrieval across meeting transcripts (found|truncated|not_found|disabled|privacy_off|no_permission|no_coverage) with coverage_gaps detection and #t=start_ms-end_ms evidence anchors.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_id":                 map[string]any{"type": "string"},
					"space_slug":               map[string]any{"type": "string"},
					"space_ids":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"query":                    map[string]any{"type": "string"},
					"speaker":                  map[string]any{"type": "string"},
					"from_utc_ms":              map[string]any{"type": "integer"},
					"to_utc_ms":                map[string]any{"type": "integer"},
					"limit":                    map[string]any{"type": "integer"},
					"include_private_personal": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:           ToolTranscriptSeek,
			Title:          "Seek Meeting Transcript Window",
			Description:    "Locate transcript segments around a millisecond offset or HH:MM:SS timestamp with canonical evidence anchor.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id"},
				"properties": map[string]any{
					"meeting_id": map[string]any{"type": "string"},
					"start_ms":   map[string]any{"type": "integer"},
					"end_ms":     map[string]any{"type": "integer"},
					"timestamp":  map[string]any{"type": "string"},
					"window_ms":  map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolPromoteMeeting,
			Title:          "Promote Meeting to Target Space",
			Description:    "Explicitly promote a meeting (e.g. from personal-* space) into a target space with optional raw audio stripping, speaker anonymization, PII redaction, and voiceprint policy gating.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id"},
				"properties": map[string]any{
					"meeting_id":                 map[string]any{"type": "string"},
					"target_space_id":            map[string]any{"type": "string"},
					"target_space_slug":          map[string]any{"type": "string"},
					"strip_raw_audio":            map[string]any{"type": "boolean"},
					"redact_speakers":            map[string]any{"type": "boolean"},
					"redact_pii":                 map[string]any{"type": "boolean"},
					"include_voiceprint_matches": map[string]any{"type": "boolean"},
					"note":                       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolProposeAction,
			Title:          "Propose Ontology Action from Meeting Evidence",
			Description:    "Create a millisecond-evidence-anchored Ontology action proposal with Tone IR ApprovalActionCard and 15-second audio playback window.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL2,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id", "evidence_uri", "action_uri"},
				"properties": map[string]any{
					"meeting_id":   map[string]any{"type": "string"},
					"title":        map[string]any{"type": "string"},
					"summary":      map[string]any{"type": "string"},
					"evidence_uri": map[string]any{"type": "string"},
					"action_uri":   map[string]any{"type": "string"},
					"risk_level":   map[string]any{"type": "string"},
					"payload":      map[string]any{"type": "object"},
					"draft":        map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:           ToolProposeOntologyAction,
			Title:          "Propose Evidence-Backed Ontology Action (HITL)",
			Description:    "Verify a verbatim millisecond quote anchor against the meeting transcript and propose an Ontology action strictly gated by L1 HITL approval (never silently commits).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL2,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id", "start_ms", "end_ms", "quote", "target_type"},
				"properties": map[string]any{
					"meeting_id":  map[string]any{"type": "string"},
					"segment_idx": map[string]any{"type": "integer"},
					"start_ms":    map[string]any{"type": "integer"},
					"end_ms":      map[string]any{"type": "integer"},
					"speaker":     map[string]any{"type": "string"},
					"quote":       map[string]any{"type": "string"},
					"namespace":   map[string]any{"type": "string"},
					"target_kind": map[string]any{"type": "string", "enum": []string{TargetKindOntologyObject, TargetKindOntologyAction, TargetKindApprovalCard}},
					"target_type": map[string]any{"type": "string"},
					"target_id":   map[string]any{"type": "string"},
					"risk_level":  map[string]any{"type": "string", "enum": []string{"low", "medium", "high", "critical"}},
					"title":       map[string]any{"type": "string"},
					"parameters":  map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:           ToolEvolveDiff,
			Title:          "Extract ASR Glossary Evolution Diff",
			Description:    "Diff original ASR raw segments against manually revised transcript and queue correction candidates into asr_evolution_candidates.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id"},
				"properties": map[string]any{
					"meeting_id":      map[string]any{"type": "string"},
					"raw_text":        map[string]any{"type": "string"},
					"edited_text":     map[string]any{"type": "string"},
					"min_occurrences": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolClaimSpeaker,
			Title:          "Claim Meeting Speaker & Optional Voiceprint",
			Description:    "Claim a detected speaker in a meeting, optionally save/update their governed voiceprint prototype, and run 0-GPU asr.reprocess.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id", "speaker_id", "display_name"},
				"properties": map[string]any{
					"meeting_id":      map[string]any{"type": "string"},
					"speaker_id":      map[string]any{"type": "string"},
					"display_name":    map[string]any{"type": "string"},
					"role":            map[string]any{"type": "string"},
					"save_voiceprint": map[string]any{"type": "boolean"},
					"source_tag":      map[string]any{"type": "string"},
				},
			},
		},
	}
}

func (p *Plugin) executeADR0011Tool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, bool) {
	switch inv.ToolName {
	case ToolTranscriptQuery, "transcript_query":
		var in HonestSearchInput
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid transcript_query payload: " + err.Error()), true
		}
		if in.SpaceSlug == "" && in.SpaceID == "" && len(in.SpaceIDs) == 0 {
			in.SpaceSlug = firstNonEmpty(inv.SpaceSlug, inv.Principal.SpaceSlug)
		}
		res, err := p.SearchMeetingsHonest(ctx, inv.Principal, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		content := fmt.Sprintf("[honest_retrieval status=%s total_hits=%d truncated=%t] %s", res.Status, res.TotalHits, res.Truncated, res.Message)
		if res.PromptDataBlock != "" {
			content += "\n" + res.PromptDataBlock
		}
		tr, _ := suitekit.ToolOK(content, res)
		return tr, true

	case ToolTranscriptSeek, "transcript_seek":
		var in struct {
			MeetingID string `json:"meeting_id"`
			StartMS   int64  `json:"start_ms"`
			EndMS     int64  `json:"end_ms"`
			Timestamp string `json:"timestamp"`
			WindowMS  int64  `json:"window_ms"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id is required"), true
		}
		mt, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.MeetingID, accessRead)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		targetStart := in.StartMS
		if targetStart <= 0 && strings.TrimSpace(in.Timestamp) != "" {
			if parsed, ok := ParseTimestampMS(in.Timestamp); ok {
				targetStart = parsed
			}
		}
		windowMS := in.WindowMS
		if windowMS <= 0 {
			windowMS = 30_000
		}
		lo := targetStart - windowMS
		if lo < 0 {
			lo = 0
		}
		hi := in.EndMS
		if hi <= targetStart {
			hi = targetStart + windowMS
		}
		slug := firstNonEmpty(mt.SpaceSlug, inv.SpaceSlug, "default")
		windowSegs := make([]TranscriptSegment, 0)
		var rawSB strings.Builder
		for _, seg := range mt.Segments {
			if seg.EndMS >= lo && seg.StartMS <= hi {
				windowSegs = append(windowSegs, seg)
				spk := firstNonEmpty(seg.SpeakerName, seg.Speaker, "Speaker")
				fmt.Fprintf(&rawSB, "- [%s] %s: %s (`%s`)\n", seg.Timestamp, spk, seg.Text, BuildCanonicalEvidenceURI(slug, mt.ID, seg.StartMS, seg.EndMS))
			}
		}
		evURI := BuildCanonicalEvidenceURI(slug, mt.ID, targetStart, hi)
		content := fmt.Sprintf("# %s (`%s`)\n", mt.Title, evURI)
		if len(windowSegs) == 0 {
			content += "No transcript segments in requested window."
		} else {
			content += FormatUntrustedTranscriptBlock("transcript_seek:"+mt.ID, rawSB.String())
		}
		tr, _ := suitekit.ToolOK(strings.TrimSpace(content), map[string]any{
			"meeting_id":   mt.ID,
			"evidence_uri": evURI,
			"start_ms":     lo,
			"end_ms":       hi,
			"segments":     windowSegs,
		})
		return tr, true

	case ToolPromoteMeeting:
		var in struct {
			MeetingID string `json:"meeting_id"`
			PromoteMeetingInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id is required"), true
		}
		promoted, err := p.PromoteMeeting(ctx, inv.Principal, in.MeetingID, in.PromoteMeetingInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		tr, _ := suitekit.ToolOK("promoted meeting "+promoted.ID, promoted)
		return tr, true

	case ToolProposeOntologyAction, "propose_ontology_action":
		var in struct {
			MeetingID string `json:"meeting_id"`
			ProposeEvidenceActionInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id, start_ms, end_ms, quote, and target_type are required"), true
		}
		in.ActorType = "agent" // AI agents ALWAYS require L1 HITL approval.
		res, err := p.ProposeEvidenceAction(ctx, inv.Principal, in.MeetingID, in.ProposeEvidenceActionInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		tr, _ := suitekit.ToolOK(fmt.Sprintf("proposed %s (status=%s approval_id=%s deep_link=%s)", res.Link.TargetType, res.Status, res.ApprovalID, res.DeepLink), res)
		return tr, true

	case ToolProposeAction:
		var in struct {
			MeetingID string `json:"meeting_id"`
			CreateActionProposalInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id, evidence_uri, and action_uri are required"), true
		}
		prop, err := p.CreateActionProposal(ctx, inv.Principal, in.MeetingID, in.CreateActionProposalInput, nil)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		tr, _ := suitekit.ToolOK("created action proposal "+prop.ID, prop)
		return tr, true

	case ToolEvolveDiff:
		var in struct {
			MeetingID string `json:"meeting_id"`
			EvolveDiffInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id is required"), true
		}
		res, err := p.ExtractAndQueueEvolveDiff(ctx, inv.Principal, in.MeetingID, in.EvolveDiffInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		tr, _ := suitekit.ToolOK(fmt.Sprintf("queued %d evolution candidate(s)", res.QueuedCount), res)
		return tr, true

	case ToolClaimSpeaker:
		var in struct {
			MeetingID string `json:"meeting_id"`
			ClaimSpeakerInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id, speaker_id, and display_name are required"), true
		}
		res, err := p.ClaimSpeaker(ctx, inv.Principal, in.MeetingID, in.ClaimSpeakerInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), true
		}
		tr, _ := suitekit.ToolOK("claimed speaker "+in.DisplayName, res)
		return tr, true

	default:
		return nil, false
	}
}

// handleADR0011HTTP routes all ADR-0011 Step 1-3 HTTP endpoints (supporting both concise paths
// like `/voiceprints`, `/glossary`, `/capture-sessions`, `/search/honest` and legacy `/meetings/...` aliases).
func (p *Plugin) handleADR0011HTTP(ctx context.Context, req wireclient.HTTPInvokeParams, segs []string, method string) (wireclient.HTTPInvokeResult, bool) {
	// Normalize optional `/meetings/` prefix for static ADR-0011 sub-collections so both
	// `/voiceprints/...` and `/meetings/voiceprints/...` (legacy host path parity) work identically.
	norm := segs
	if len(segs) >= 2 && segs[0] == "meetings" {
		switch segs[1] {
		case "voiceprints", "glossary", "capture-sessions", "search":
			norm = segs[1:]
		}
	}

	// --- Step 1: Voiceprint Policy & Library ---

	// GET/PUT /voiceprints/policy
	if len(norm) == 2 && norm[0] == "voiceprints" && norm[1] == "policy" {
		switch method {
		case http.MethodGet:
			st, err := p.GetVoiceprintPolicy(ctx, req.Principal)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusOK, st), true
		case http.MethodPut, http.MethodPatch:
			var in struct {
				Policy string `json:"policy"`
			}
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
			st, err := p.SetVoiceprintPolicy(ctx, req.Principal, in.Policy)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusOK, st), true
		}
	}

	// GET/POST /voiceprints
	if len(norm) == 1 && norm[0] == "voiceprints" {
		switch method {
		case http.MethodGet:
			items, policy, err := p.ListVoiceprints(ctx, req.Principal)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{
				"policy": policy,
				"items":  items,
			}), true
		case http.MethodPost:
			var in EnrollVoiceprintInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
			vp, err := p.EnrollVoiceprint(ctx, req.Principal, in, req.Headers)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusCreated, vp), true
		}
	}

	// DELETE /voiceprints/{id}
	if len(norm) == 2 && norm[0] == "voiceprints" && norm[1] != "policy" && method == http.MethodDelete {
		if err := p.DeleteVoiceprint(ctx, req.Principal, norm[1]); err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": norm[1]}), true
	}

	// POST /voiceprints/{id}/prototypes
	if len(norm) == 3 && norm[0] == "voiceprints" && norm[2] == "prototypes" && method == http.MethodPost {
		var in struct {
			Embedding192D []float32 `json:"embedding_192d"`
			SourceTag     string    `json:"source_tag,omitempty"`
			EMAAlpha      float64   `json:"ema_alpha,omitempty"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		vp, err := p.AddVoiceprintPrototype(ctx, req.Principal, norm[1], in.SourceTag, in.Embedding192D, in.EMAAlpha)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, vp), true
	}

	// POST /meetings/{id}/speakers/claim
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "speakers" && segs[3] == "claim" && method == http.MethodPost {
		var in ClaimSpeakerInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		res, err := p.ClaimSpeaker(ctx, req.Principal, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, res), true
	}

	// --- Step 1 & Step 3: Glossary & Evolution Flywheel ---

	// GET/POST /glossary
	if len(norm) == 1 && norm[0] == "glossary" {
		switch method {
		case http.MethodGet:
			spaceID := suitekit.ParseQueryParam(req.Query, "space_id")
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			kind := suitekit.ParseQueryParam(req.Query, "kind")
			items, cands, err := p.ListGlossary(ctx, req.Principal, spaceID, spaceSlug, kind)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{
				"items":      items,
				"candidates": cands,
			}), true
		case http.MethodPost:
			var in CreateGlossaryTermInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
			term, err := p.CreateGlossaryTerm(ctx, req.Principal, in)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusCreated, term), true
		}
	}

	// DELETE /glossary/{id}
	if len(norm) == 2 && norm[0] == "glossary" && norm[1] != "evolve" && method == http.MethodDelete {
		if err := p.DeleteGlossaryTerm(ctx, req.Principal, norm[1]); err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": norm[1]}), true
	}

	// POST /glossary/evolve/apply
	if len(norm) == 3 && norm[0] == "glossary" && norm[1] == "evolve" && norm[2] == "apply" && method == http.MethodPost {
		var in ApplyEvolutionInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		res, err := p.ApplyEvolutionCandidates(ctx, req.Principal, in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, res), true
	}

	// POST /meetings/{id}/evolve-diff
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "evolve-diff" && method == http.MethodPost {
		var in EvolveDiffInput
		if len(req.Body) > 0 {
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
		}
		res, err := p.ExtractAndQueueEvolveDiff(ctx, req.Principal, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, res), true
	}

	// --- Step 2: Capture Sessions & Explicit Promotion ---

	// GET/POST /capture-sessions
	if len(norm) == 1 && norm[0] == "capture-sessions" {
		switch method {
		case http.MethodGet:
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			limit, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "limit"))
			items, err := p.ListCaptureSessions(ctx, req.Principal, spaceSlug, limit)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"capture_sessions": items, "items": items}), true
		case http.MethodPost:
			var in CreateCaptureSessionInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
			cs, err := p.CreateCaptureSession(ctx, req.Principal, in)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusCreated, cs), true
		}
	}

	// GET /capture-sessions/{id}
	if len(norm) == 2 && norm[0] == "capture-sessions" && method == http.MethodGet {
		detail, err := p.GetCaptureSession(ctx, req.Principal, norm[1])
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, detail), true
	}

	// POST /capture-sessions/{id}/segments
	if len(norm) == 3 && norm[0] == "capture-sessions" && norm[2] == "segments" && method == http.MethodPost {
		var in AddCaptureSegmentInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		seg, err := p.AddCaptureSegment(ctx, req.Principal, norm[1], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusCreated, seg), true
	}

	// POST /capture-sessions/{id}/finalize
	if len(norm) == 3 && norm[0] == "capture-sessions" && norm[2] == "finalize" && method == http.MethodPost {
		var in FinalizeCaptureSessionInput
		if len(req.Body) > 0 {
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
		}
		res, err := p.FinalizeCaptureSession(ctx, req.Principal, norm[1], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, res), true
	}

	// POST /meetings/{id}/promote
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "promote" && method == http.MethodPost {
		var in PromoteMeetingInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		promoted, err := p.PromoteMeeting(ctx, req.Principal, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusCreated, promoted), true
	}

	// --- Step 3: 7-State Honest Retrieval & Action Proposals ---

	// POST /search/honest
	if len(norm) == 2 && norm[0] == "search" && norm[1] == "honest" && method == http.MethodPost {
		var in HonestSearchInput
		if len(req.Body) > 0 {
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
		}
		res, err := p.SearchMeetingsHonest(ctx, req.Principal, in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, res), true
	}

	// POST /meetings/{id}/evidence-actions
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "evidence-actions" && method == http.MethodPost {
		var in ProposeEvidenceActionInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		in.ActorType = "user"
		res, err := p.ProposeEvidenceAction(ctx, req.Principal, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusCreated, res), true
	}

	// GET /meetings/{id}/evidence-links
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "evidence-links" && method == http.MethodGet {
		items, err := p.ListEvidenceLinks(ctx, req.Principal, segs[1])
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"items": items, "total": len(items)}), true
	}

	// GET/POST /meetings/{id}/action-proposals
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "action-proposals" {
		switch method {
		case http.MethodGet:
			items, err := p.ListActionProposals(ctx, req.Principal, segs[1])
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"items": items}), true
		case http.MethodPost:
			var in CreateActionProposalInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
			}
			prop, err := p.CreateActionProposal(ctx, req.Principal, segs[1], in, req.Headers)
			if err != nil {
				return mapMeetingErr(err), true
			}
			return wireclient.JSONResponse(http.StatusCreated, prop), true
		}
	}

	// POST /meetings/{id}/action-proposals/{proposal_id}/decide
	if len(segs) == 5 && segs[0] == "meetings" && segs[2] == "action-proposals" && segs[4] == "decide" && method == http.MethodPost {
		var in DecideActionProposalInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), true
		}
		prop, err := p.DecideActionProposal(ctx, req.Principal, segs[1], segs[3], in)
		if err != nil {
			return mapMeetingErr(err), true
		}
		return wireclient.JSONResponse(http.StatusOK, prop), true
	}

	return wireclient.HTTPInvokeResult{}, false
}

func (p *Plugin) handleApprovalDecidedEvent(ctx context.Context, evt *extsdk.DomainEvent) error {
	var payload struct {
		ApprovalID string    `json:"approval_id"`
		ID         string    `json:"id"`
		Kind       string    `json:"kind"`
		Status     string    `json:"status"`
		Decision   string    `json:"decision"`
		ActorID    string    `json:"actor_id"`
		DecidedBy  string    `json:"decided_by"`
		SpaceID    string    `json:"space_id"`
		Note       string    `json:"note"`
		DecidedAt  time.Time `json:"decided_at"`
	}
	if len(evt.Data) > 0 {
		if err := json.Unmarshal(evt.Data, &payload); err != nil {
			return nil
		}
	}
	if kind := strings.TrimSpace(payload.Kind); kind != "" && kind != ApprovalKindMeetingActionProposal {
		return nil
	}
	approvalID := firstNonEmpty(payload.ApprovalID, payload.ID)
	if approvalID == "" {
		return nil
	}
	decision := firstNonEmpty(payload.Status, payload.Decision)
	actorID := firstNonEmpty(payload.ActorID, payload.DecidedBy)
	spaceID := firstNonEmpty(payload.SpaceID, evt.SpaceID)
	decidedAt := payload.DecidedAt
	if decidedAt.IsZero() {
		decidedAt = p.now().UTC()
	}
	return p.handleApprovalDecision(ctx, approvalID, spaceID, decision, actorID, payload.Note, decidedAt)
}
