package meetings

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestStage3B12TablesZeroCrossPublicFK(t *testing.T) {
	allSQL := combinedMigrationSQL()
	for _, forbidden := range []string{"REFERENCES organizations", "REFERENCES spaces", "REFERENCES users", "REFERENCES public."} {
		if strings.Contains(allSQL, forbidden) {
			t.Fatalf("combined migration contains forbidden cross-public FK %q", forbidden)
		}
	}
	requiredTables := []string{
		"app_workspace_meetings.meetings",
		"app_workspace_meetings.meeting_rules",
		"app_workspace_meetings.meeting_attachments",
		"app_workspace_meetings.org_voiceprint_policies",
		"app_workspace_meetings.speaker_voiceprints",
		"app_workspace_meetings.voiceprint_prototypes",
		"app_workspace_meetings.asr_glossary_terms",
		"app_workspace_meetings.asr_evolution_candidates",
		"app_workspace_meetings.capture_sessions",
		"app_workspace_meetings.audio_segments",
		"app_workspace_meetings.meeting_action_proposals",
		"app_workspace_meetings.meeting_evidence_links",
	}
	for _, tbl := range requiredTables {
		if !strings.Contains(allSQL, tbl) {
			t.Fatalf("combined migration missing table %q", tbl)
		}
	}
}

func TestStage3BEvidenceLinksHonestRetrievalAndForcedHITL(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	p, err := NewPlugin(Config{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	orgID := suitekit.NewUUID()
	userID := suitekit.NewUUID()
	engID := deterministicSpaceUUID(orgID, "eng")
	principal := extsdk.Principal{
		UserID: userID, OrgID: orgID, Role: extsdk.RoleAdmin,
		SpaceRoles: map[string]string{"eng": "admin", engID: "admin"},
	}

	invoke := func(method, path string, body any) wireclient.HTTPInvokeResult {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		res, hErr := p.HandleHTTP(context.Background(), wireclient.HTTPInvokeParams{
			Method: method, Path: path, Body: raw, Principal: principal,
		})
		if hErr != nil {
			t.Fatalf("HandleHTTP %s %s: %v", method, path, hErr)
		}
		return res
	}

	// Create meeting with millisecond transcript
	mtRes := invoke(http.MethodPost, "/meetings", map[string]any{
		"space_slug":    "eng",
		"title":         "Release Gate Review",
		"transcript_md": "[00:00:10] Alice: Launch budget is 500k and approved for Q1.\n[00:00:25] Bob: Security checklist completed.",
	})
	if mtRes.StatusCode != http.StatusCreated {
		t.Fatalf("create meeting: %d %s", mtRes.StatusCode, string(mtRes.Body))
	}
	var mt Meeting
	_ = json.Unmarshal(mtRes.Body, &mt)

	// 1. Honest search returns canonical 7-state RetrievalState + MeetingEvidenceAnchor.
	sRes := invoke(http.MethodPost, "/meetings/search/honest", map[string]any{
		"space_slug": "eng", "query": "Security checklist",
	})
	if sRes.StatusCode != http.StatusOK {
		t.Fatalf("honest search: %d %s", sRes.StatusCode, string(sRes.Body))
	}
	var sOut HonestSearchResult
	_ = json.Unmarshal(sRes.Body, &sOut)
	if sOut.RetrievalState != RetrievalStateAnsweredExact || len(sOut.Anchors) != 1 {
		t.Fatalf("expected answered_exact + 1 anchor, got %+v", sOut)
	}

	// 2. Anti-hallucination: fabricated quote -> HTTP 422 MEETINGS_EVIDENCE_MISMATCH.
	rFake := invoke(http.MethodPost, "/meetings/"+mt.ID+"/evidence-actions", map[string]any{
		"start_ms": 10000, "end_ms": 15000, "quote": "Fabricated statement never spoken",
		"target_kind": TargetKindOntologyAction, "target_type": "ProposeDecisionFromTranscript",
	})
	if rFake.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(rFake.Body), "MEETINGS_EVIDENCE_MISMATCH") {
		t.Fatalf("expected 422 MEETINGS_EVIDENCE_MISMATCH, got %d %s", rFake.StatusCode, string(rFake.Body))
	}

	// 3. Valid quote -> HTTP 201 + GET /meetings/{id}/evidence-links returns link.
	rGood := invoke(http.MethodPost, "/meetings/"+mt.ID+"/evidence-actions", map[string]any{
		"start_ms": 10000, "end_ms": 15000, "quote": "Launch budget is 500k",
		"target_kind": TargetKindOntologyAction, "target_type": "ProposeDecisionFromTranscript",
	})
	if rGood.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on valid evidence-actions, got %d %s", rGood.StatusCode, string(rGood.Body))
	}
	rLinks := invoke(http.MethodGet, "/meetings/"+mt.ID+"/evidence-links", nil)
	if rLinks.StatusCode != http.StatusOK || !strings.Contains(string(rLinks.Body), "Launch budget is 500k") {
		t.Fatalf("expected evidence-links to include quote, got %d %s", rLinks.StatusCode, string(rLinks.Body))
	}

	// 4. Cordis tool propose_ontology_action MUST force HITL pending_approval even when require_hitl=false.
	toolRes, err := p.ExecuteTool(context.Background(), extsdk.ToolInvocation{
		ToolName:  "propose_ontology_action",
		Principal: principal,
		Arguments: json.RawMessage(`{"meeting_id":"` + mt.ID + `","start_ms":25000,"end_ms":26000,"quote":"Security checklist completed.","target_type":"CreateCommitmentWithHITL","require_hitl":false}`),
	})
	if err != nil || toolRes.IsError || !strings.Contains(toolRes.Content, "status=pending_approval") {
		t.Fatalf("propose_ontology_action must force HITL pending_approval: err=%v res=%+v", err, toolRes)
	}

	// 5. Burned meeting -> HTTP 410 MEETINGS_RAW_BURNED.
	burnRes := invoke(http.MethodPost, "/meetings", map[string]any{
		"space_slug":       "eng",
		"title":            "Burnable Meeting",
		"retention_policy": RetentionBurn24h,
		"transcript_md":    "[00:00:01] Alice: Burned secret line.",
	})
	var burnMt Meeting
	_ = json.Unmarshal(burnRes.Body, &burnMt)
	_, _ = p.store.PurgeExpiredRaw(context.Background(), orgID, now.Add(25*time.Hour))

	rBurn := invoke(http.MethodPost, "/meetings/"+burnMt.ID+"/evidence-actions", map[string]any{
		"start_ms": 1000, "end_ms": 2000, "quote": "Burned secret line.",
		"target_kind": TargetKindOntologyAction, "target_type": "ProposeDecisionFromTranscript",
	})
	if rBurn.StatusCode != http.StatusGone || !strings.Contains(string(rBurn.Body), "MEETINGS_RAW_BURNED") {
		t.Fatalf("expected 410 MEETINGS_RAW_BURNED, got %d %s", rBurn.StatusCode, string(rBurn.Body))
	}
}
