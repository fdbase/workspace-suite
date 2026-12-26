package meetings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

// Enhancer generates structured dual-ink meeting notes from meeting context.
type Enhancer interface {
	Enhance(ctx context.Context, req EnhanceRequest) (*EnhanceOutput, error)
}

// LLMConfig configures an optional OpenAI-compatible Chat Completions endpoint for note enhancement.
type LLMConfig struct {
	BaseURL    string
	APIKey     string
	Model      string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// OpenAICompatibleLLMEnhancer enhances meetings using an OpenAI-compatible /v1/chat/completions endpoint.
type OpenAICompatibleLLMEnhancer struct {
	endpoint   string
	apiKey     string
	model      string
	httpClient *http.Client
}

var _ Enhancer = (*OpenAICompatibleLLMEnhancer)(nil)

func buildChatEndpoint(u *url.URL) string {
	cloned := *u
	p := strings.TrimRight(strings.TrimSpace(cloned.Path), "/")
	switch {
	case strings.HasSuffix(p, "/v1/chat/completions"):
		cloned.Path = p
	case strings.HasSuffix(p, "/v1"):
		cloned.Path = p + "/chat/completions"
	default:
		cloned.Path = p + "/v1/chat/completions"
	}
	return cloned.String()
}

// NewOpenAICompatibleLLMEnhancer creates a validated LLM enhancer.
func NewOpenAICompatibleLLMEnhancer(cfg LLMConfig) (*OpenAICompatibleLLMEnhancer, error) {
	u, err := suitekit.ValidateHTTPServiceURL(cfg.BaseURL, "llm_base_url")
	if err != nil {
		return nil, fmt.Errorf("%w: %w: %v", ErrInvalidInput, ErrUnsafeServiceURL, err)
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = "gpt-4o-mini"
	}
	client := cfg.HTTPClient
	if client == nil {
		to := cfg.Timeout
		if to <= 0 {
			to = 60 * time.Second
		}
		client = newSafeHTTPClient(to)
	}
	key := strings.TrimSpace(cfg.APIKey)
	return &OpenAICompatibleLLMEnhancer{
		endpoint:   buildChatEndpoint(u),
		apiKey:     key,
		model:      model,
		httpClient: client,
	}, nil
}

// Enhance invokes /v1/chat/completions and returns structured EnhanceOutput.
func (e *OpenAICompatibleLLMEnhancer) Enhance(ctx context.Context, req EnhanceRequest) (*EnhanceOutput, error) {
	if e == nil {
		return nil, nil
	}
	sysPrompt, userPrompt := buildEnhancePrompts(req)

	payload, err := json.Marshal(map[string]any{
		"model": e.model,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.2,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+e.apiKey)
	}

	resp, err := e.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &chatResp); err != nil || len(chatResp.Choices) == 0 {
		return nil, fmt.Errorf("invalid LLM response")
	}
	return parseEnhanceLLMContent(chatResp.Choices[0].Message.Content, req.TemplateKey)
}

// WireLLMEnhancer routes meeting note synthesis through Wire v2 `host.llm.invoke` when a live
// Wire host is attached, keeping legacy direct LLMAPIKey endpoints strictly as an optional fallback.
type WireLLMEnhancer struct {
	wire      *wireclient.Client
	runToken  string
	modelHint string
	fallback  Enhancer
}

var _ Enhancer = (*WireLLMEnhancer)(nil)

// NewWireLLMEnhancer builds a Wire v2 host.llm.invoke enhancer with an optional explicit fallback.
func NewWireLLMEnhancer(wire *wireclient.Client, runToken, modelHint string, fallback Enhancer) *WireLLMEnhancer {
	return &WireLLMEnhancer{
		wire:      wire,
		runToken:  strings.TrimSpace(runToken),
		modelHint: strings.TrimSpace(modelHint),
		fallback:  fallback,
	}
}

// Enhance invokes `host.llm.invoke` over Wire v2 when connected, falling back to an optional
// explicit OpenAI-compatible enhancer only when the Wire session is not attached.
func (e *WireLLMEnhancer) Enhance(ctx context.Context, req EnhanceRequest) (*EnhanceOutput, error) {
	if e == nil {
		return nil, nil
	}
	if e.wire != nil {
		sysPrompt, userPrompt := buildEnhancePrompts(req)
		temp := 0.2
		res, err := e.wire.HostLLMInvoke(ctx, extsdk.WireHostLLMInvokeParams{
			RunToken:  e.runToken,
			ModelHint: e.modelHint,
			Messages: []extsdk.WireHostLLMMessage{
				{Role: "system", Content: sysPrompt},
				{Role: "user", Content: userPrompt},
			},
			JSONMode:    true,
			Temperature: &temp,
		})
		if err == nil {
			return parseEnhanceLLMContent(res.Content, req.TemplateKey)
		}
		if errors.Is(err, wireclient.ErrNotConnected) && e.fallback != nil {
			return e.fallback.Enhance(ctx, req)
		}
		return nil, fmt.Errorf("wire host.llm.invoke: %w", err)
	}
	if e.fallback != nil {
		return e.fallback.Enhance(ctx, req)
	}
	return nil, wireclient.ErrNotConnected
}

func buildEnhancePrompts(req EnhanceRequest) (string, string) {
	sysPrompt := "You are an expert meeting notes synthesizer. Return strict JSON with keys: enhanced_md (string), summary ({overview, key_points, decisions, risks, speakers}), chapters ([{title, summary, start_ms, end_ms}]), keywords ([{term, count}]), action_items ([{title, owner, due_date, priority, timestamp}])."
	var userSB strings.Builder
	fmt.Fprintf(&userSB, "Meeting Title: %s\nTemplate: %s\n", req.Meeting.Title, req.TemplateKey)
	if req.Template != nil && strings.TrimSpace(req.Template.PromptTemplate) != "" {
		fmt.Fprintf(&userSB, "Custom Template Prompt:\n%s\n\n", req.Template.PromptTemplate)
	}
	if strings.TrimSpace(req.Meeting.UserNotesMD) != "" {
		fmt.Fprintf(&userSB, "User Handwritten Anchors:\n%s\n\n", req.Meeting.UserNotesMD)
	}
	if strings.TrimSpace(req.Meeting.TranscriptMD) != "" {
		fmt.Fprintf(&userSB, "Transcript:\n%s\n\n", clipRunesSimple(req.Meeting.TranscriptMD, 24000))
	}
	if req.IncludeAttachments && len(req.Attachments) > 0 {
		userSB.WriteString("Attachments:\n")
		for _, a := range req.Attachments {
			if strings.TrimSpace(a.ExtractedText) != "" {
				fmt.Fprintf(&userSB, "- %s: %s\n", a.Filename, clipRunesSimple(a.ExtractedText, 2000))
			}
		}
	}
	return sysPrompt, userSB.String()
}

func parseEnhanceLLMContent(rawContent, templateKey string) (*EnhanceOutput, error) {
	content := strings.TrimSpace(rawContent)
	if content == "" {
		return nil, fmt.Errorf("empty LLM content")
	}

	jsonCandidate := content
	if m := reJSONFence.FindStringSubmatch(content); len(m) == 2 {
		jsonCandidate = m[1]
	}
	var out EnhanceOutput
	if err := json.Unmarshal([]byte(jsonCandidate), &out); err == nil && strings.TrimSpace(out.EnhancedMD) != "" {
		out.UsedLLM = true
		return &out, nil
	}
	// If LLM returned clean markdown instead of JSON, still use it and merge with deterministic baseline.
	return &EnhanceOutput{
		EnhancedMD:  content,
		TemplateKey: templateKey,
		UsedLLM:     true,
	}, nil
}

// --- Built-in zero-API-Key structured dual-ink enhancer ---

var (
	reDueDate    = regexp.MustCompile(`(?i)\b(20\d{2}-\d{2}-\d{2}|(?:by|before|due)\s+(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday|eod|tomorrow|next\s+week))\b|(下周[一二三四五六日天]?|本周[一二三四五六日天]?|周[一二三四五六日天]前?|明天|后天|\d{1,2}月\d{1,2}日)`)
	reOwnerHint  = regexp.MustCompile(`(?i)(?:@([A-Za-z0-9_\-\p{Han}]{2,24})|\b(?:owner|assignee)\s*[:：]\s*([A-Za-z0-9_\-\p{Han}]{2,24})|由\s*([\p{Han}A-Za-z0-9_-]{2,16})\s*(?:负责|跟进|处理|确认|完成)|([\p{Han}A-Za-z]{2,12})\s*(?:负责|跟进|安排|起草|发送))`)
	reFilterHint = regexp.MustCompile(`(?i)filter\s*[:：]\s*([^\n]+)`)
)

// DeterministicEnhance exposes the built-in zero-API-Key structured enhancer.
func DeterministicEnhance(m Meeting, tpl *MeetingRule) *EnhanceOutput {
	bt, _ := LookupBuiltinTemplate(m.TemplateKey)
	return deterministicEnhanceReq(EnhanceRequest{
		Meeting:            m,
		Template:           tpl,
		BuiltinTemplate:    bt,
		TemplateKey:        bt.Key,
		Attachments:        m.Attachments,
		IncludeAttachments: true,
	})
}

func mergeEnhanceWithBaseline(m Meeting, tpl *MeetingRule, builtinTpl BuiltinTemplate, llmOut, baseline *EnhanceOutput) *EnhanceOutput {
	merged := &EnhanceOutput{
		EnhancedMD:  strings.TrimSpace(llmOut.EnhancedMD),
		Summary:     normalizeSummaryData(llmOut.Summary),
		Chapters:    llmOut.Chapters,
		Keywords:    llmOut.Keywords,
		ActionItems: llmOut.ActionItems,
		TemplateKey: firstNonEmpty(llmOut.TemplateKey, builtinTpl.Key),
		UsedLLM:     llmOut.UsedLLM,
	}
	if merged.Summary.Overview == "" {
		merged.Summary.Overview = baseline.Summary.Overview
	}
	if len(merged.Summary.KeyPoints) == 0 {
		merged.Summary.KeyPoints = baseline.Summary.KeyPoints
	}
	if len(merged.Summary.Decisions) == 0 {
		merged.Summary.Decisions = baseline.Summary.Decisions
	}
	if len(merged.Summary.Risks) == 0 {
		merged.Summary.Risks = baseline.Summary.Risks
	}
	if len(merged.Summary.Speakers) == 0 {
		merged.Summary.Speakers = baseline.Summary.Speakers
	}
	if len(merged.Chapters) == 0 {
		merged.Chapters = baseline.Chapters
	} else {
		for i := range merged.Chapters {
			if strings.TrimSpace(merged.Chapters[i].ID) == "" {
				merged.Chapters[i].ID = fmt.Sprintf("chap_%d", i+1)
			}
			if merged.Chapters[i].Timestamp == "" {
				merged.Chapters[i].Timestamp = FormatTimestamp(int(merged.Chapters[i].StartMS / 1000))
			}
		}
	}
	if len(merged.Keywords) == 0 {
		merged.Keywords = baseline.Keywords
	} else {
		segs := effectiveSegments(m)
		for i := range merged.Keywords {
			if len(merged.Keywords[i].SegmentIDs) == 0 && merged.Keywords[i].Term != "" {
				ids, times := matchKeywordSegments(merged.Keywords[i].Term, segs)
				merged.Keywords[i].SegmentIDs = ids
				merged.Keywords[i].TimestampsMS = times
				if merged.Keywords[i].Count <= 0 {
					merged.Keywords[i].Count = len(ids)
					if merged.Keywords[i].Count == 0 {
						merged.Keywords[i].Count = 1
					}
				}
			}
		}
	}
	if tpl != nil {
		if merged.Summary.TemplateID == "" {
			merged.Summary.TemplateID = tpl.ID
		}
		if merged.Summary.TemplateName == "" {
			merged.Summary.TemplateName = tpl.Name
		}
	} else if merged.Summary.TemplateName == "" {
		merged.Summary.TemplateName = baseline.Summary.TemplateName
	}
	merged.Summary.TemplateKey = merged.TemplateKey
	if merged.Summary.EnhancedAt == "" {
		merged.Summary.EnhancedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if len(merged.ActionItems) == 0 {
		merged.ActionItems = baseline.ActionItems
	} else {
		for i := range merged.ActionItems {
			it := &merged.ActionItems[i]
			if strings.TrimSpace(it.ID) == "" {
				h := sha256.Sum256([]byte(m.ID + "|" + strings.ToLower(strings.TrimSpace(it.Title))))
				it.ID = "act_" + hex.EncodeToString(h[:])[:10]
			}
			if it.Status == "" {
				if it.Done {
					it.Status = "done"
				} else {
					it.Status = "open"
				}
			}
			it.Done = strings.EqualFold(it.Status, "done")
			if it.Priority == "" {
				it.Priority = "medium"
			}
			if it.MeetingID == "" {
				it.MeetingID = m.ID
			}
			if it.MeetingTitle == "" {
				it.MeetingTitle = m.Title
			}
			if it.StartMS == 0 && it.Timestamp != "" {
				if ms, ok := ParseTimestampMS(it.Timestamp); ok {
					it.StartMS = ms
				}
			}
			if it.SourceURI == "" {
				it.SourceURI = MeetingURIWithAnchor(m.SpaceSlug, m.ID, it.StartMS, it.Timestamp)
			}
			if it.Confidence == 0 {
				it.Confidence = 0.90
			}
		}
	}
	return merged
}

func isChineseText(s string) bool {
	hanCount := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			hanCount++
			if hanCount >= 2 {
				return true
			}
		}
	}
	return false
}

func isChineseMeeting(m Meeting, tpl *MeetingRule) bool {
	if isChineseText(m.Title) || isChineseText(m.UserNotesMD) || isChineseText(m.TranscriptMD) {
		return true
	}
	if tpl != nil && (isChineseText(tpl.Name) || isChineseText(tpl.PromptTemplate)) {
		return true
	}
	return false
}

func deterministicEnhanceReq(req EnhanceRequest) *EnhanceOutput {
	m := req.Meeting
	tpl := req.Template
	builtinTpl := req.BuiltinTemplate
	if builtinTpl.Key == "" {
		builtinTpl, _ = LookupBuiltinTemplate(req.TemplateKey)
	}

	segments := effectiveSegments(m)
	userAnchors := extractUserNoteAnchors(m.UserNotesMD)

	speakers := collectSpeakers(segments)
	if len(speakers) == 0 {
		speakers = m.SummaryJSON.Speakers
	}

	decisions := make([]string, 0)
	risks := make([]string, 0)
	keyPoints := make([]string, 0)
	actions := make([]ActionItem, 0)
	seenActions := make(map[string]struct{})

	addAction := func(title, owner, due, priority, ts string, startMS int64, conf float64) {
		cleanTitle := strings.TrimSpace(title)
		if cleanTitle == "" {
			return
		}
		key := strings.ToLower(cleanTitle)
		if _, exists := seenActions[key]; exists {
			return
		}
		seenActions[key] = struct{}{}
		h := sha256.Sum256([]byte(m.ID + "|" + key))
		if startMS == 0 && ts != "" {
			if ms, ok := ParseTimestampMS(ts); ok {
				startMS = ms
			}
		}
		actions = append(actions, ActionItem{
			ID:           "act_" + hex.EncodeToString(h[:])[:10],
			Title:        cleanTitle,
			Owner:        strings.TrimSpace(owner),
			DueDate:      strings.TrimSpace(due),
			Priority:     priority,
			Status:       "open",
			Done:         false,
			Timestamp:    ts,
			StartMS:      startMS,
			SourceURI:    MeetingURIWithAnchor(m.SpaceSlug, m.ID, startMS, ts),
			MeetingID:    m.ID,
			MeetingTitle: m.Title,
			Confidence:   conf,
		})
	}

	for _, seg := range segments {
		low := strings.ToLower(seg.Text)
		spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if seg.Bookmarked {
			keyPoints = appendUniqueStr(keyPoints, fmt.Sprintf("[%s] %s", seg.Timestamp, seg.Text))
		}
		if isDecisionLine(low, seg.Text) {
			decisions = appendUniqueStr(decisions, fmt.Sprintf("[%s] %s", seg.Timestamp, seg.Text))
		}
		if isRiskLine(low, seg.Text) {
			risks = appendUniqueStr(risks, fmt.Sprintf("[%s] %s", seg.Timestamp, seg.Text))
		}
		if isActionLine(low, seg.Text) {
			owner := extractOwner(seg.Text, spk)
			due := extractDueDate(seg.Text)
			prio := detectPriority(low, seg.Text)
			addAction(cleanActionTitle(seg.Text), owner, due, prio, seg.Timestamp, seg.StartMS, 0.90)
		}
	}

	attHighlights := make([]string, 0)
	if req.IncludeAttachments && len(req.Attachments) > 0 {
		for _, att := range req.Attachments {
			txt := strings.TrimSpace(att.ExtractedText)
			if txt == "" {
				continue
			}
			firstSnippet := clipRunesSimple(collapseSpace(txt), 180)
			attHighlights = append(attHighlights, fmt.Sprintf("**%s**: %s", att.Filename, firstSnippet))
			for _, rawLine := range nonEmptyTrimmedLines(txt) {
				if utf8.RuneCountInString(rawLine) < 4 {
					continue
				}
				low := strings.ToLower(rawLine)
				if isDecisionLine(low, rawLine) && len(decisions) < 12 {
					decisions = appendUniqueStr(decisions, fmt.Sprintf("[Attachment:%s] %s", att.Filename, clipRunesSimple(rawLine, 140)))
				}
				if isRiskLine(low, rawLine) && len(risks) < 12 {
					risks = appendUniqueStr(risks, fmt.Sprintf("[Attachment:%s] %s", att.Filename, clipRunesSimple(rawLine, 140)))
				}
			}
		}
	}

	type alignedAnchor struct {
		Note    string
		Matches []TranscriptSegment
	}
	aligned := make([]alignedAnchor, 0, len(userAnchors))
	for _, note := range userAnchors {
		matches := findMatchingSegments(note, segments, 2)
		aligned = append(aligned, alignedAnchor{Note: note, Matches: matches})
		keyPoints = appendUniqueStr(keyPoints, note)

		low := strings.ToLower(note)
		if isActionLine(low, note) || strings.HasPrefix(note, "[ ]") {
			ts := "00:00:00"
			var startMS int64
			defaultSpeaker := ""
			if len(matches) > 0 {
				ts = matches[0].Timestamp
				startMS = matches[0].StartMS
				defaultSpeaker = firstNonEmpty(matches[0].SpeakerName, matches[0].Speaker)
			}
			owner := extractOwner(note, defaultSpeaker)
			due := extractDueDate(note)
			prio := detectPriority(low, note)
			addAction(cleanActionTitle(note), owner, due, prio, ts, startMS, 0.94)
		}
	}

	if len(keyPoints) == 0 {
		for i := 0; i < len(segments) && i < 3; i++ {
			keyPoints = append(keyPoints, fmt.Sprintf("[%s] %s", segments[i].Timestamp, segments[i].Text))
		}
	}

	isZh := isChineseMeeting(m, tpl)
	tplName := builtinTpl.NameEN
	if isZh {
		tplName = builtinTpl.NameZH
	}
	tplID := ""
	tplStyle := ""
	if tpl != nil {
		tplName = tpl.Name
		tplID = tpl.ID
		tplStyle = strings.TrimSpace(tpl.PromptTemplate)
	}

	chapters := buildDeterministicChapters(segments, m.Title, isZh)
	keywords := extractKeywordsFromSegments(segments, 12)

	var md strings.Builder
	fmt.Fprintf(&md, "# %s\n\n", m.Title)
	if isZh {
		fmt.Fprintf(&md, "> 纪要模板：%s (`%s`)\n\n", tplName, builtinTpl.Key)
	} else {
		fmt.Fprintf(&md, "> Template: %s (`%s`)\n\n", tplName, builtinTpl.Key)
	}

	if tplStyle != "" {
		firstLine := strings.TrimSpace(strings.Split(tplStyle, "\n")[0])
		if firstLine != "" {
			if isZh {
				fmt.Fprintf(&md, "> 模板重点：%s\n\n", firstLine)
			} else {
				fmt.Fprintf(&md, "> Template Focus: %s\n\n", firstLine)
			}
		}
	}

	if builtinTpl.Key != TemplateGeneral {
		sections := builtinTpl.SectionsEN
		if isZh {
			sections = builtinTpl.SectionsZH
		}
		if len(sections) > 0 {
			fmt.Fprintf(&md, "## %s\n\n", sections[0])
			for _, kp := range keyPoints {
				fmt.Fprintf(&md, "- %s\n", kp)
			}
			md.WriteString("\n")
		}
	}

	if len(aligned) > 0 {
		if isZh {
			md.WriteString("## 手写要点扩写\n\n")
		} else {
			md.WriteString("## Anchored Notes Expansion\n\n")
		}
		for _, a := range aligned {
			fmt.Fprintf(&md, "### %s\n", a.Note)
			if len(a.Matches) > 0 {
				for _, seg := range a.Matches {
					uri := MeetingURIWithAnchor(m.SpaceSlug, m.ID, seg.StartMS, seg.Timestamp)
					fmt.Fprintf(&md, "<!-- anchor: t=%s -->\n", seg.Timestamp)
					spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
					if spk != "" {
						fmt.Fprintf(&md, "- **[%s](%s)** (%s): %s\n", seg.Timestamp, uri, spk, seg.Text)
					} else {
						fmt.Fprintf(&md, "- **[%s](%s)**: %s\n", seg.Timestamp, uri, seg.Text)
					}
				}
			} else {
				md.WriteString("<!-- anchor: t=00:00:00 -->\n")
				if isZh {
					md.WriteString("- 记录自手写会议锚点。\n")
				} else {
					md.WriteString("- Captured from handwritten meeting anchor.\n")
				}
			}
			md.WriteString("\n")
		}
	} else if len(segments) > 0 {
		if isZh {
			md.WriteString("## 核心讨论要点\n\n")
		} else {
			md.WriteString("## Key Discussion Highlights\n\n")
		}
		limit := len(segments)
		if limit > 6 {
			limit = 6
		}
		for i := 0; i < limit; i++ {
			seg := segments[i]
			uri := MeetingURIWithAnchor(m.SpaceSlug, m.ID, seg.StartMS, seg.Timestamp)
			fmt.Fprintf(&md, "<!-- anchor: t=%s -->\n", seg.Timestamp)
			spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
			if spk != "" {
				fmt.Fprintf(&md, "- **[%s](%s)** (%s): %s\n", seg.Timestamp, uri, spk, seg.Text)
			} else {
				fmt.Fprintf(&md, "- **[%s](%s)**: %s\n", seg.Timestamp, uri, seg.Text)
			}
		}
		md.WriteString("\n")
	}

	if len(attHighlights) > 0 {
		if isZh {
			md.WriteString("## 会议附件要点融合\n\n")
		} else {
			md.WriteString("## Reference Attachments Context\n\n")
		}
		for _, h := range attHighlights {
			fmt.Fprintf(&md, "- %s\n", h)
		}
		md.WriteString("\n")
	}

	if len(decisions) > 0 {
		if isZh {
			md.WriteString("## 关键决策\n\n")
		} else {
			md.WriteString("## Decisions\n\n")
		}
		for _, d := range decisions {
			fmt.Fprintf(&md, "- %s\n", d)
		}
		md.WriteString("\n")
	}

	if len(risks) > 0 {
		if isZh {
			md.WriteString("## 风险与待确认项\n\n")
		} else {
			md.WriteString("## Risks & Open Questions\n\n")
		}
		for _, r := range risks {
			fmt.Fprintf(&md, "- %s\n", r)
		}
		md.WriteString("\n")
	}

	if isZh {
		md.WriteString("## 行动项\n\n")
	} else {
		md.WriteString("## Action Items\n\n")
	}
	if len(actions) == 0 {
		if isZh {
			md.WriteString("- 暂未识别出明确行动项。\n")
		} else {
			md.WriteString("- No explicit action items detected.\n")
		}
	} else {
		for _, act := range actions {
			if act.Timestamp != "" {
				fmt.Fprintf(&md, "<!-- anchor: t=%s -->\n", act.Timestamp)
			}
			fmt.Fprintf(&md, "- [ ] **%s**", act.Title)
			if act.Owner != "" {
				if isZh {
					fmt.Fprintf(&md, " · 负责人：`%s`", act.Owner)
				} else {
					fmt.Fprintf(&md, " · Owner: `%s`", act.Owner)
				}
			}
			if act.DueDate != "" {
				if isZh {
					fmt.Fprintf(&md, " · 截止：`%s`", act.DueDate)
				} else {
					fmt.Fprintf(&md, " · Due: `%s`", act.DueDate)
				}
			}
			if act.Timestamp != "" {
				fmt.Fprintf(&md, " · [%s](%s)", act.Timestamp, act.SourceURI)
			}
			md.WriteString("\n")
		}
	}

	if customSections := extractCustomTemplateHeadings(tplStyle); len(customSections) > 0 {
		md.WriteString("\n")
		for _, sec := range customSections {
			fmt.Fprintf(&md, "## %s\n\n", sec)
			if len(decisions) > 0 {
				if isZh {
					fmt.Fprintf(&md, "- 已沉淀决策：%d 条\n", len(decisions))
				} else {
					fmt.Fprintf(&md, "- Decisions captured: %d\n", len(decisions))
				}
			}
			if len(actions) > 0 {
				if isZh {
					fmt.Fprintf(&md, "- 待跟进行动项：%d 项\n", len(actions))
				} else {
					fmt.Fprintf(&md, "- Follow-up actions queued: %d\n", len(actions))
				}
			}
			if len(risks) > 0 {
				if isZh {
					fmt.Fprintf(&md, "- 已标记风险：%d 项\n", len(risks))
				} else {
					fmt.Fprintf(&md, "- Risks flagged: %d\n", len(risks))
				}
			}
			md.WriteString("\n")
		}
	}

	overview := fmt.Sprintf("Meeting %q (%d segments, %d chapters, %d handwritten anchors, %d action items).",
		m.Title, len(segments), len(chapters), len(userAnchors), len(actions))
	if isZh {
		overview = fmt.Sprintf("会议「%s」（%d 条逐字稿片段，%d 个智能章节，%d 条手写锚点，%d 项行动项）。",
			m.Title, len(segments), len(chapters), len(userAnchors), len(actions))
	}

	summary := normalizeSummaryData(SummaryData{
		Overview:     overview,
		KeyPoints:    keyPoints,
		Decisions:    decisions,
		Risks:        risks,
		Speakers:     speakers,
		TemplateID:   tplID,
		TemplateKey:  builtinTpl.Key,
		TemplateName: tplName,
		EnhancedAt:   time.Now().UTC().Format(time.RFC3339),
	})

	return &EnhanceOutput{
		EnhancedMD:  strings.TrimSpace(md.String()),
		Summary:     summary,
		Chapters:    chapters,
		Keywords:    keywords,
		ActionItems: actions,
		TemplateKey: builtinTpl.Key,
	}
}

func extractUserNoteAnchors(notes string) []string {
	lines := strings.Split(normalizeLineEndings(notes), "\n")
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		l = strings.TrimLeft(l, "#-*• ")
		l = strings.TrimSpace(l)
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func findMatchingSegments(note string, segments []TranscriptSegment, maxMatches int) []TranscriptSegment {
	if len(segments) == 0 || maxMatches <= 0 {
		return nil
	}
	noteTokens := tokenSet(note)
	if len(noteTokens) == 0 {
		return nil
	}

	type scored struct {
		seg   TranscriptSegment
		score int
		idx   int
	}
	candidates := make([]scored, 0, len(segments))
	for i, seg := range segments {
		spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		segTokens := tokenSet(spk + " " + seg.Text + " " + seg.BookmarkNote)
		overlap := 0
		for tok := range noteTokens {
			if _, ok := segTokens[tok]; ok {
				overlap++
			}
		}
		if seg.Bookmarked && overlap > 0 {
			overlap += 2
		}
		if overlap > 0 {
			candidates = append(candidates, scored{seg: seg, score: overlap, idx: i})
		}
	}

	for i := 0; i < len(candidates); i++ {
		for j := i + 1; j < len(candidates); j++ {
			if candidates[j].score > candidates[i].score ||
				(candidates[j].score == candidates[i].score && candidates[j].idx < candidates[i].idx) {
				candidates[i], candidates[j] = candidates[j], candidates[i]
			}
		}
	}
	if len(candidates) > maxMatches {
		candidates = candidates[:maxMatches]
	}
	out := make([]TranscriptSegment, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.seg)
	}
	return out
}

func tokenSet(text string) map[string]struct{} {
	set := make(map[string]struct{})
	low := strings.ToLower(text)
	for _, w := range reLatinWord.FindAllString(low, -1) {
		set[w] = struct{}{}
	}
	// Extract CJK bigrams for Chinese overlap matching without external tokenizer deps.
	var hanRun []rune
	flushHan := func() {
		if len(hanRun) == 1 {
			set[string(hanRun)] = struct{}{}
		}
		for i := 0; i+1 < len(hanRun); i++ {
			set[string(hanRun[i:i+2])] = struct{}{}
		}
		hanRun = hanRun[:0]
	}
	for _, r := range low {
		if unicode.Is(unicode.Han, r) {
			hanRun = append(hanRun, r)
		} else if len(hanRun) > 0 {
			flushHan()
		}
	}
	if len(hanRun) > 0 {
		flushHan()
	}
	return set
}

func collectSpeakers(segments []TranscriptSegment) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, seg := range segments {
		spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if spk == "" {
			continue
		}
		if _, ok := seen[spk]; !ok {
			seen[spk] = struct{}{}
			out = append(out, spk)
		}
	}
	return out
}

func isDecisionLine(low, orig string) bool {
	for _, kw := range []string{"decided", "decision", "agreed", "approved", "confirm", "finalize", "finalized"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	for _, kw := range []string{"决定", "决策", "达成一致", "拍板", "确认采用", "定下来"} {
		if strings.Contains(orig, kw) {
			return true
		}
	}
	return false
}

func isRiskLine(low, orig string) bool {
	for _, kw := range []string{"risk", "blocker", "blocked", "delay", "delayed", "concern", "warning"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	for _, kw := range []string{"风险", "阻塞", "延期", "卡点", "隐患", "担心"} {
		if strings.Contains(orig, kw) {
			return true
		}
	}
	return false
}

func isActionLine(low, orig string) bool {
	for _, kw := range []string{"todo", "action:", "action item", "follow up", "follow-up", "need to ", "will send", "will prepare", "will update", "please ", "assign ", "deadline", "by friday", "by monday"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	for _, kw := range []string{"待办", "跟进", "负责", "需要", "请", "下周", "周五前", "发给", "整理", "提交", "安排", "起草", "确认一下", "更新"} {
		if strings.Contains(orig, kw) {
			return true
		}
	}
	return false
}

func extractOwner(text, fallbackSpeaker string) string {
	if m := reOwnerHint.FindStringSubmatch(text); len(m) > 1 {
		for _, g := range m[1:] {
			if t := strings.TrimSpace(g); t != "" {
				return t
			}
		}
	}
	return strings.TrimSpace(fallbackSpeaker)
}

func extractDueDate(text string) string {
	if m := reDueDate.FindString(text); m != "" {
		return strings.TrimSpace(m)
	}
	return ""
}

func detectPriority(low, orig string) string {
	for _, kw := range []string{"urgent", "asap", "critical", "p0", "blocker", "immediately"} {
		if strings.Contains(low, kw) {
			return "high"
		}
	}
	for _, kw := range []string{"紧急", "立刻", "今天", "务必", "高优", "优先"} {
		if strings.Contains(orig, kw) {
			return "high"
		}
	}
	return "medium"
}

func cleanActionTitle(raw string) string {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"[ ] ", "TODO:", "todo:", "Action:", "action:", "Action Item:", "待办：", "待办:"} {
		s = strings.TrimPrefix(s, prefix)
		s = strings.TrimSpace(s)
	}
	return s
}

func extractCustomTemplateHeadings(tpl string) []string {
	if strings.TrimSpace(tpl) == "" {
		return nil
	}
	lines := strings.Split(normalizeLineEndings(tpl), "\n")
	out := make([]string, 0)
	for _, line := range lines {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "## ") {
			h := strings.TrimSpace(strings.TrimPrefix(l, "## "))
			if h != "" {
				out = append(out, h)
			}
		}
	}
	return out
}

func matchesRecipeFilter(promptTemplate string, item ActionItem) bool {
	m := reFilterHint.FindStringSubmatch(promptTemplate)
	if len(m) < 2 {
		return true
	}
	rawTerms := strings.Split(m[1], ",")
	haystack := strings.ToLower(item.Title + " " + item.Owner + " " + item.MeetingTitle + " " + item.Priority)
	hasNonEmpty := false
	for _, term := range rawTerms {
		t := strings.ToLower(strings.TrimSpace(term))
		if t == "" {
			continue
		}
		hasNonEmpty = true
		if strings.Contains(haystack, t) {
			return true
		}
	}
	return !hasNonEmpty
}

func appendUniqueStr(dst []string, val string) []string {
	for _, existing := range dst {
		if existing == val {
			return dst
		}
	}
	return append(dst, val)
}
