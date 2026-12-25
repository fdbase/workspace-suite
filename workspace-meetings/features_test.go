package meetings

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func buildTestPCM16WAV(sampleRate uint32, seconds int) []byte {
	numChannels := uint16(1)
	bitsPerSample := uint16(16)
	blockAlign := numChannels * (bitsPerSample / 8)
	byteRate := sampleRate * uint32(blockAlign)
	pcmLen := int(byteRate) * seconds
	pcm := make([]byte, pcmLen)
	for i := 0; i < len(pcm); i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:i+2], uint16(i%1000))
	}
	return encodeWAVChunk(wavInfo{
		audioFormat:   1,
		numChannels:   numChannels,
		sampleRate:    sampleRate,
		byteRate:      byteRate,
		blockAlign:    blockAlign,
		bitsPerSample: bitsPerSample,
	}, pcm)
}

func buildMinimalDOCX(t *testing.T, paraText string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatalf("create docx entry: %v", err)
	}
	xmlDoc := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>%s</w:t></w:r></w:p>
    <w:tbl><w:tr><w:tc><w:p><w:r><w:t>Metric</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>99.9%%</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
  </w:body>
</w:document>`, paraText)
	if _, err := fw.Write([]byte(xmlDoc)); err != nil {
		t.Fatalf("write docx xml: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close docx zip: %v", err)
	}
	return buf.Bytes()
}

func buildMinimalFlatePDF(t *testing.T, text string) []byte {
	t.Helper()
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(fmt.Sprintf("BT /F1 12 Tf (%s) Tj ET", text)))
	_ = zw.Close()

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n1 0 obj\n<< /Length ")
	pdf.WriteString(fmt.Sprintf("%d", zbuf.Len()))
	pdf.WriteString(" /Filter /FlateDecode >>\nstream\n")
	pdf.Write(zbuf.Bytes())
	pdf.WriteString("\nendstream\nendobj\n%%EOF\n")
	return pdf.Bytes()
}

func TestMeetingsASRTranscriptionAndWAVChunkingStateMachine(t *testing.T) {
	ctx := context.Background()

	// Build a 4-second 8kHz mono PCM WAV (64,044 bytes) and chunk at 20,000 bytes -> 4 valid WAV chunks.
	wavData := buildTestPCM16WAV(8000, 4)
	if !IsWAVPayload(wavData) {
		t.Fatalf("expected valid WAV payload")
	}
	if dur := ProbeWAVDurationMS(wavData); dur != 4000 {
		t.Fatalf("expected 4000ms WAV duration, got %d", dur)
	}
	chunks, didSplit, err := SplitWAVIfNeeded(wavData, 20000)
	if err != nil || !didSplit || len(chunks) < 3 {
		t.Fatalf("SplitWAVIfNeeded failed: err=%v didSplit=%v chunks=%d", err, didSplit, len(chunks))
	}

	// Mock host DECISIONS #26 scoped-ticket + vfs-stream server serving wavData.
	const testTicket = "fdft_v1.wav_audio_ticket.sig"
	hostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/files/scoped-ticket"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(HostScopedFileTicketResponse{
				Ticket:    testTicket,
				ExpiresAt: time.Now().Add(5 * time.Minute),
				Mode:      "read",
				SpaceSlug: "eng",
				RelPath:   "meetings/sync/audio.wav",
				PluginID:  DefaultSlug,
				MimeType:  "audio/wav",
				SizeBytes: int64(len(wavData)),
				StreamURL: "/api/v1/ext/vfs-stream/" + testTicket,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ext/vfs-stream/"+testTicket:
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wavData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer hostSrv.Close()

	// Mock OpenAI Whisper ASR endpoint counting chunk requests.
	var (
		mu         sync.Mutex
		chunkCalls int
	)
	asrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		chunkCalls++
		idx := chunkCalls
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"language": "en",
			"duration": 1.0,
			"text":     fmt.Sprintf("Chunk %d decided to ship workspace meetings.", idx),
			"segments": []map[string]any{
				{
					"id":      idx,
					"start":   0.0,
					"end":     0.9,
					"speaker": "Speaker 1",
					"text":    fmt.Sprintf("Chunk %d: TODO Alice will ship release by Friday.", idx),
				},
			},
		})
	}))
	defer asrSrv.Close()

	asrClient, err := NewOpenAICompatibleASRClient(ASRConfig{
		BaseURL:       asrSrv.URL,
		Model:         "whisper-1",
		MaxChunkBytes: 20000,
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleASRClient: %v", err)
	}

	p, err := NewPlugin(Config{
		VFSBaseURL: hostSrv.URL,
		Token:      "plug-tok",
		ASRClient:  asrClient,
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	member := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      suitekit.NewUUID(),
		Role:       extsdk.RoleMember,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{"eng": "write"},
	}

	// Check ASR status endpoint (no secrets exposed).
	stRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: member, Method: http.MethodGet, Path: "/asr/status"})
	if stRes.StatusCode != http.StatusOK || !strings.Contains(string(stRes.Body), `"configured":true`) {
		t.Fatalf("unexpected /asr/status: %d %s", stRes.StatusCode, string(stRes.Body))
	}

	// Create meeting without consent_ack -> transcribe must reject with ErrConsentRequired (400).
	mt, err := p.Store().CreateMeeting(ctx, Meeting{
		OrgID:       member.OrgID,
		SpaceID:     suitekit.NewUUID(),
		SpaceSlug:   "eng",
		Title:       "Chunked WAV Sync",
		ConsentMode: ConsentExplicitBanner,
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}
	noConsentRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/transcribe",
		Body:      json.RawMessage(`{"rel_path":"meetings/sync/audio.wav"}`),
	})
	if noConsentRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 without consent_ack, got %d %s", noConsentRes.StatusCode, string(noConsentRes.Body))
	}

	// Transcribe with consent_ack + auto_enhance using host DECISIONS #26 rel_path -> vfs-stream.
	trRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/transcribe",
		Body:      json.RawMessage(`{"rel_path":"meetings/sync/audio.wav","consent_ack":true,"auto_enhance":true}`),
	})
	if err != nil || trRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /meetings/{id}/transcribe failed: err=%v status=%d body=%s", err, trRes.StatusCode, string(trRes.Body))
	}
	var transcribed Meeting
	_ = json.Unmarshal(trRes.Body, &transcribed)
	if transcribed.Status != StatusReady || transcribed.ProgressPct != 100 {
		t.Fatalf("expected status=ready progress=100, got %s (%d)", transcribed.Status, transcribed.ProgressPct)
	}
	if len(transcribed.Segments) < 3 {
		t.Fatalf("expected >= 3 stitched WAV chunk segments, got %d", len(transcribed.Segments))
	}
	if transcribed.Segments[1].StartMS <= transcribed.Segments[0].StartMS {
		t.Fatalf("expected monotonically increasing chunk timestamps: seg0=%d seg1=%d", transcribed.Segments[0].StartMS, transcribed.Segments[1].StartMS)
	}
	if transcribed.EnhancedMD == "" || len(transcribed.ActionItems) == 0 || len(transcribed.Chapters) == 0 {
		t.Fatalf("expected auto_enhance to populate enhanced_md, action_items, and chapters")
	}
	mu.Lock()
	if chunkCalls < 3 {
		t.Fatalf("expected >= 3 ASR chunk HTTP calls, got %d", chunkCalls)
	}
	mu.Unlock()

	// Unconfigured ASR degrades cleanly to status=audio_only.
	pNoASR, _ := NewPlugin(Config{VFSBaseURL: hostSrv.URL, Token: "plug-tok"})
	defer pNoASR.Close()
	mt2, _ := pNoASR.Store().CreateMeeting(ctx, Meeting{
		OrgID: member.OrgID, SpaceID: suitekit.NewUUID(), SpaceSlug: "eng", Title: "Audio Only",
	})
	aoRes, _ := pNoASR.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt2.ID + "/transcribe",
		Body:      json.RawMessage(`{"rel_path":"meetings/sync/audio.wav","consent_ack":true}`),
	})
	if aoRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 audio_only fallback, got %d %s", aoRes.StatusCode, string(aoRes.Body))
	}
	var ao Meeting
	_ = json.Unmarshal(aoRes.Body, &ao)
	if ao.Status != StatusAudioOnly {
		t.Fatalf("expected status=audio_only when ASR unconfigured, got %q", ao.Status)
	}
}

func TestMeetingsEnhanceTemplatesLLMRecipesSpeakersExportAttachmentsPushAndPurge(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	curNow := t0

	// Mock LLM server (returns structured JSON first, then 500 to test deterministic fallback)
	// and host table/project push endpoints.
	var (
		mu             sync.Mutex
		llmCalls       int
		pushedTableHit bool
		pushedProjHit  bool
	)
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/chat/completions"):
			llmCalls++
			if llmCalls == 1 {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{
							"message": map[string]any{
								"content": `{"enhanced_md":"# LLM Enhanced Summary\n- Shipped v0.9.0","summary":{"overview":"LLM overview"},"action_items":[{"title":"Finalize security sign-off","owner":"Alice","due_date":"2026-12-30","priority":"high"}]}`,
							},
						},
					},
				})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream timeout"}`))

		case strings.Contains(r.URL.Path, "/api/v1/tables/") && strings.HasSuffix(r.URL.Path, "/records"):
			pushedTableHit = true
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "rec-table-001"})

		case strings.Contains(r.URL.Path, "/workspace-projects/projects/") && strings.HasSuffix(r.URL.Path, "/links"):
			pushedProjHit = true
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "lnk-proj-001"})

		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSrv.Close()

	p, err := NewPlugin(Config{
		VFSBaseURL: mockSrv.URL,
		Token:      "plug-tok",
		LLMBaseURL: mockSrv.URL,
		LLMModel:   "gpt-4o-mini",
		Now:        func() time.Time { return curNow },
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	admin := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      orgID,
		Role:       extsdk.RoleAdmin,
		SpaceSlug:  "product",
		Scopes:     []string{"*"},
		SpaceRoles: map[string]string{spaceID: "admin", "product": "admin"},
	}

	// 1. GET /templates returns all 5 built-in templates.
	tplRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: admin, Method: http.MethodGet, Path: "/templates"})
	if tplRes.StatusCode != http.StatusOK || !strings.Contains(string(tplRes.Body), `"sales"`) || !strings.Contains(string(tplRes.Body), `"interview"`) {
		t.Fatalf("unexpected /templates: %d %s", tplRes.StatusCode, string(tplRes.Body))
	}

	// 2. Create meeting with SRT transcript, handwritten notes, and burn_24h retention.
	srt := "1\n00:00:01,000 --> 00:00:05,000\nSpeaker A: Decided to migrate audio to scoped-ticket.\n\n2\n00:00:06,000 --> 00:00:12,000\nSpeaker B: Risk of delay if tests are flaky. TODO Speaker A will finalize security sign-off by Friday.\n"
	createBody, _ := json.Marshal(map[string]any{
		"space_id":         spaceID,
		"space_slug":       "product",
		"title":            "Security & Parity Review",
		"transcript_raw":   srt,
		"format":           "srt",
		"user_notes_md":    "- Keep handwritten anchor intact\n- [ ] Finalize security sign-off",
		"retention_policy": RetentionBurn24h,
		"consent_ack":      true,
	})
	cRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: admin, Method: http.MethodPost, Path: "/meetings", Body: createBody})
	if err != nil || cRes.StatusCode != http.StatusCreated {
		t.Fatalf("create meeting failed: err=%v status=%d body=%s", err, cRes.StatusCode, string(cRes.Body))
	}
	var mt Meeting
	_ = json.Unmarshal(cRes.Body, &mt)
	if len(mt.Segments) != 2 || mt.PurgeRawAt == nil {
		t.Fatalf("expected 2 SRT segments and purge_raw_at set: segs=%d purge=%v", len(mt.Segments), mt.PurgeRawAt)
	}

	// 3. Upload & parse DOCX and PDF attachments in pure Go.
	docxB64 := base64.StdEncoding.EncodeToString(buildMinimalDOCX(t, "Architecture decision approved for release"))
	att1Res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/attachments",
		Body:      json.RawMessage(`{"filename":"spec.docx","content_base64":"` + docxB64 + `"}`),
	})
	if att1Res.StatusCode != http.StatusCreated {
		t.Fatalf("DOCX attachment failed: %d %s", att1Res.StatusCode, string(att1Res.Body))
	}
	var att1 MeetingAttachment
	_ = json.Unmarshal(att1Res.Body, &att1)
	if att1.ParseStatus != AttachmentParseReady || !strings.Contains(att1.ExtractedText, "Architecture decision approved") {
		t.Fatalf("DOCX extraction failed: %+v", att1)
	}

	pdfB64 := base64.StdEncoding.EncodeToString(buildMinimalFlatePDF(t, "Quarterly Risk Assessment"))
	att2Res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/attachments",
		Body:      json.RawMessage(`{"filename":"risk.pdf","content_base64":"` + pdfB64 + `"}`),
	})
	if att2Res.StatusCode != http.StatusCreated {
		t.Fatalf("PDF attachment failed: %d %s", att2Res.StatusCode, string(att2Res.Body))
	}
	var att2 MeetingAttachment
	_ = json.Unmarshal(att2Res.Body, &att2)
	if att2.ParseStatus != AttachmentParseReady || !strings.Contains(att2.ExtractedText, "Quarterly Risk Assessment") {
		t.Fatalf("PDF extraction failed: %+v", att2)
	}

	// 4. Enhance with LLM (call #1), mark action item done + push to table & project, then re-enhance with deterministic fallback (call #2 -> 500)
	// and verify user_notes_md, done status, and pushed_targets are all preserved!
	enh1Res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/enhance",
		Body:      json.RawMessage(`{"template_key":"review"}`),
	})
	if enh1Res.StatusCode != http.StatusOK {
		t.Fatalf("LLM enhance failed: %d %s", enh1Res.StatusCode, string(enh1Res.Body))
	}
	var mtEnh1 Meeting
	_ = json.Unmarshal(enh1Res.Body, &mtEnh1)
	if !strings.Contains(mtEnh1.EnhancedMD, "LLM Enhanced Summary") || len(mtEnh1.ActionItems) == 0 {
		t.Fatalf("expected LLM enhanced output and action item, got %+v", mtEnh1)
	}
	actID := mtEnh1.ActionItems[0].ID

	// Mark action item done via PATCH /action-items/{item_id}
	patchActRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPatch,
		Path:      "/meetings/" + mt.ID + "/action-items/" + actID,
		Body:      json.RawMessage(`{"done":true,"priority":"high"}`),
	})
	if patchActRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH action item failed: %d %s", patchActRes.StatusCode, string(patchActRes.Body))
	}

	// Push action item to table & project
	tableID := suitekit.NewUUID()
	projID := suitekit.NewUUID()
	pushTRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/action-items/" + actID + "/push",
		Body:      json.RawMessage(`{"target_kind":"table","target_id":"` + tableID + `"}`),
	})
	if pushTRes.StatusCode != http.StatusOK || !strings.Contains(string(pushTRes.Body), "rec-table-001") {
		t.Fatalf("push to table failed: %d %s", pushTRes.StatusCode, string(pushTRes.Body))
	}
	pushPRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/action-items/" + actID + "/push",
		Body:      json.RawMessage(`{"target_kind":"project","target_id":"` + projID + `"}`),
	})
	if pushPRes.StatusCode != http.StatusOK || !strings.Contains(string(pushPRes.Body), "lnk-proj-001") {
		t.Fatalf("push to project failed: %d %s", pushPRes.StatusCode, string(pushPRes.Body))
	}
	mu.Lock()
	if !pushedTableHit || !pushedProjHit {
		t.Fatalf("expected host table and project push endpoints to be called")
	}
	mu.Unlock()

	// Re-enhance with template_key=weekly (LLM returns 500 -> deterministic fallback).
	// Verify handwritten user_notes_md is untouched AND done/pushed_targets preserved!
	enh2Res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/enhance",
		Body:      json.RawMessage(`{"template_key":"weekly"}`),
	})
	if enh2Res.StatusCode != http.StatusOK {
		t.Fatalf("deterministic fallback enhance failed: %d %s", enh2Res.StatusCode, string(enh2Res.Body))
	}
	var mtEnh2 Meeting
	_ = json.Unmarshal(enh2Res.Body, &mtEnh2)
	if mtEnh2.UserNotesMD != "- Keep handwritten anchor intact\n- [ ] Finalize security sign-off" {
		t.Fatalf("template switch mutated user_notes_md: %q", mtEnh2.UserNotesMD)
	}
	if mtEnh2.TemplateKey != TemplateWeekly || !strings.Contains(mtEnh2.EnhancedMD, "Architecture decision approved") {
		t.Fatalf("expected weekly deterministic enhancement with attachment fusion, got %q", mtEnh2.EnhancedMD)
	}
	foundPreserved := false
	for _, ai := range mtEnh2.ActionItems {
		if strings.EqualFold(ai.Title, "Finalize security sign-off") && ai.Done && len(ai.PushedTargets) == 2 {
			foundPreserved = true
		}
	}
	if !foundPreserved {
		t.Fatalf("expected done=true and 2 pushed_targets preserved across re-enhance, got %+v", mtEnh2.ActionItems)
	}

	// 5. Speaker rename & single-segment refinement.
	renRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/speakers/rename",
		Body:      json.RawMessage(`{"from":"Speaker A","to":"Alice Chen"}`),
	})
	if renRes.StatusCode != http.StatusOK {
		t.Fatalf("rename speaker failed: %d %s", renRes.StatusCode, string(renRes.Body))
	}
	var mtRen Meeting
	_ = json.Unmarshal(renRes.Body, &mtRen)
	if mtRen.Segments[0].SpeakerName != "Alice Chen" || !strings.Contains(mtRen.TranscriptMD, "Alice Chen") {
		t.Fatalf("speaker rename did not propagate: seg0=%+v", mtRen.Segments[0])
	}

	segRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPatch,
		Path:      "/meetings/" + mt.ID + "/segments/" + mtRen.Segments[0].ID,
		Body:      json.RawMessage(`{"text":"Refined decision text","bookmarked":true}`),
	})
	if segRes.StatusCode != http.StatusOK {
		t.Fatalf("update segment failed: %d %s", segRes.StatusCode, string(segRes.Body))
	}
	var mtSeg Meeting
	_ = json.Unmarshal(segRes.Body, &mtSeg)
	if !mtSeg.Segments[0].Edited || !mtSeg.Segments[0].Bookmarked || mtSeg.Segments[0].Text != "Refined decision text" {
		t.Fatalf("segment refinement failed: %+v", mtSeg.Segments[0])
	}

	// 6. Multi-format export (MD, SRT, VTT, JSON).
	for _, tc := range []struct {
		format string
		want   string
	}{
		{"md", "# Security & Parity Review"},
		{"srt", "00:00:01,000 --> 00:00:05,000"},
		{"vtt", "<v Alice Chen>Refined decision text</v>"},
		{"json", `"Alice Chen"`},
	} {
		expRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: admin,
			Method:    http.MethodGet,
			Path:      "/meetings/" + mt.ID + "/export",
			Query:     "format=" + tc.format,
		})
		if expRes.StatusCode != http.StatusOK {
			t.Fatalf("export %s failed: %d %s", tc.format, expRes.StatusCode, string(expRes.Body))
		}
		raw, _ := suitekit.DecodeTransparentBody(expRes)
		if !strings.Contains(string(raw), tc.want) {
			t.Fatalf("export %s missing %q: %s", tc.format, tc.want, string(raw))
		}
	}

	// 7. Cross-meeting Recipe run.
	recRuleRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/rules",
		Body:      json.RawMessage(`{"space_id":"` + spaceID + `","space_slug":"product","kind":"recipe","name":"Security Actions","prompt_template":"Filter: security","enabled":true}`),
	})
	var recRule MeetingRule
	_ = json.Unmarshal(recRuleRes.Body, &recRule)

	runRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/recipes/run",
		Body:      json.RawMessage(`{"recipe_id":"` + recRule.ID + `","meeting_ids":["` + mt.ID + `"]}`),
	})
	if runRes.StatusCode != http.StatusOK {
		t.Fatalf("run recipe failed: %d %s", runRes.StatusCode, string(runRes.Body))
	}
	var runOut RecipeRunResult
	_ = json.Unmarshal(runRes.Body, &runOut)
	if len(runOut.ActionItems) == 0 || len(runOut.ProposedRows) == 0 {
		t.Fatalf("expected recipe action items and proposed_rows, got %+v", runOut)
	}

	// 8. Delete attachment + Delete action item + Update meeting metadata.
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: admin, Method: http.MethodDelete, Path: "/meetings/" + mt.ID + "/attachments/" + att2.ID}); r.StatusCode != http.StatusOK {
		t.Fatalf("delete attachment failed: %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: admin, Method: http.MethodPatch, Path: "/meetings/" + mt.ID, Body: json.RawMessage(`{"title":"Renamed Review"}`)}); r.StatusCode != http.StatusOK {
		t.Fatalf("patch meeting failed: %d", r.StatusCode)
	}

	// 9. purge_raw_at retention compliance sweep (+25h clears burn_24h transcript/segments/audio while preserving notes/enhanced/actions).
	keepMt, _ := p.Store().CreateMeeting(ctx, Meeting{
		OrgID: orgID, SpaceID: spaceID, SpaceSlug: "product", Title: "Keep Forever",
		TranscriptMD: "[00:00:01] Bob: Keep me.", RetentionPolicy: RetentionKeep, CreatedAt: t0,
	})
	curNow = t0.Add(25 * time.Hour)
	purgeRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/maintenance/purge-raw",
	})
	if purgeRes.StatusCode != http.StatusOK {
		t.Fatalf("purge-raw failed: %d %s", purgeRes.StatusCode, string(purgeRes.Body))
	}
	var pOut PurgeResult
	_ = json.Unmarshal(purgeRes.Body, &pOut)
	if pOut.PurgedCount != 1 || pOut.PurgedMeetingIDs[0] != mt.ID {
		t.Fatalf("expected exactly 1 purged meeting (%s), got %+v", mt.ID, pOut)
	}
	afterPurge, _ := p.Store().GetMeeting(ctx, mt.ID)
	if afterPurge.TranscriptMD != "" || len(afterPurge.Segments) != 0 || afterPurge.RawPurgedAt == nil {
		t.Fatalf("expected raw transcript/segments purged, got %+v", afterPurge)
	}
	if afterPurge.UserNotesMD == "" || afterPurge.EnhancedMD == "" || len(afterPurge.ActionItems) == 0 {
		t.Fatalf("purge must preserve user_notes_md, enhanced_md, and action_items")
	}
	keepAfter, _ := p.Store().GetMeeting(ctx, keepMt.ID)
	if keepAfter.TranscriptMD == "" || keepAfter.RawPurgedAt != nil {
		t.Fatalf("keep meeting should not be purged")
	}

	// Downloading audio from a purged meeting returns 410 Gone.
	goneRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      json.RawMessage(`{"operation":"audio_download"}`),
	})
	if goneRes.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 Gone on audio download after purge, got %d %s", goneRes.StatusCode, string(goneRes.Body))
	}
}
