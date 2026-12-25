package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	DefaultASRModel         = "whisper-1"
	defaultASRTimeout       = 120 * time.Second
	maxASRResponseBodyBytes = 32 << 20 // 32 MiB
	maxNonWAVDirectBytes    = 24 << 20 // 24 MiB single-request OpenAI-compatible ASR cap
)

// ASRConfig configures an OpenAI Whisper-compatible transcription endpoint.
type ASRConfig struct {
	BaseURL       string
	APIKey        string
	Model         string
	Language      string
	Timeout       time.Duration
	MaxChunkBytes int
	HTTPClient    *http.Client
}

// TranscribeRequest holds raw audio bytes and optional ASR hints.
type TranscribeRequest struct {
	Filename string
	MimeType string
	Audio    []byte
	Language string
	Prompt   string
	Hotwords []string
}

// TranscribeResult holds normalized millisecond-timestamped segments returned by an ASRClient.
type TranscribeResult struct {
	Text        string              `json:"text"`
	Language    string              `json:"language,omitempty"`
	DurationSec int                 `json:"duration_sec"`
	DurationMS  int64               `json:"duration_ms"`
	Segments    []TranscriptSegment `json:"segments"`
	Model       string              `json:"model,omitempty"`
	ChunkCount  int                 `json:"chunk_count,omitempty"`
}

// ASRClient abstracts audio speech-to-text transcription backends.
type ASRClient interface {
	Transcribe(ctx context.Context, req TranscribeRequest) (*TranscribeResult, error)
}

// ASRHTTPError captures a non-2xx response returned by the upstream ASR service.
type ASRHTTPError struct {
	StatusCode int
	Message    string
}

func (e *ASRHTTPError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("ASR HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("ASR HTTP %d: %s", e.StatusCode, e.Message)
}

func (e *ASRHTTPError) Unwrap() error { return ErrASRFailed }

// OpenAICompatibleASRClient calls POST <BaseURL>/v1/audio/transcriptions with automatic WAV chunking.
type OpenAICompatibleASRClient struct {
	endpoint      string
	apiKey        string
	model         string
	language      string
	timeout       time.Duration
	maxChunkBytes int
	httpClient    *http.Client
}

var _ ASRClient = (*OpenAICompatibleASRClient)(nil)

func buildASREndpoint(u *url.URL) string {
	cloned := *u
	p := strings.TrimRight(strings.TrimSpace(cloned.Path), "/")
	switch {
	case strings.HasSuffix(p, "/v1/audio/transcriptions"):
		cloned.Path = p
	case strings.HasSuffix(p, "/v1"):
		cloned.Path = p + "/audio/transcriptions"
	default:
		cloned.Path = p + "/v1/audio/transcriptions"
	}
	return cloned.String()
}

// NewOpenAICompatibleASRClient validates ASRConfig and builds an OpenAI Whisper-compatible HTTP client.
func NewOpenAICompatibleASRClient(cfg ASRConfig) (*OpenAICompatibleASRClient, error) {
	parsedURL, err := suitekit.ValidateHTTPServiceURL(cfg.BaseURL, "asr_base_url")
	if err != nil {
		return nil, fmt.Errorf("%w: %w: %v", ErrInvalidInput, ErrUnsafeServiceURL, err)
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultASRModel
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultASRTimeout
	}
	maxChunk := cfg.MaxChunkBytes
	if maxChunk <= 0 {
		maxChunk = DefaultMaxASRChunkBytes
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = newSafeHTTPClient(timeout)
	}
	key := strings.TrimSpace(cfg.APIKey)
	return &OpenAICompatibleASRClient{
		endpoint:      buildASREndpoint(parsedURL),
		apiKey:        key,
		model:         model,
		language:      strings.TrimSpace(cfg.Language),
		timeout:       timeout,
		maxChunkBytes: maxChunk,
		httpClient:    httpClient,
	}, nil
}

func (c *OpenAICompatibleASRClient) Endpoint() string {
	if c == nil {
		return ""
	}
	return c.endpoint
}

func (c *OpenAICompatibleASRClient) Model() string {
	if c == nil {
		return ""
	}
	return c.model
}

type whisperVerboseResponse struct {
	Task       string                  `json:"task"`
	Language   string                  `json:"language"`
	Duration   float64                 `json:"duration"`
	Text       string                  `json:"text"`
	Segments   []whisperVerboseSegment `json:"segments"`
	Utterances []whisperVerboseSegment `json:"utterances"`
}

type whisperVerboseSegment struct {
	ID           int     `json:"id"`
	Start        float64 `json:"start"`
	End          float64 `json:"end"`
	Text         string  `json:"text"`
	Speaker      string  `json:"speaker"`
	SpeakerName  string  `json:"speaker_name"`
	SpeakerLabel string  `json:"speaker_label"`
}

type openAIErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// Transcribe uploads audio bytes to the configured ASR endpoint, automatically splitting
// oversized PCM WAV files into <= maxChunkBytes chunks and stitching millisecond timestamps.
func (c *OpenAICompatibleASRClient) Transcribe(ctx context.Context, req TranscribeRequest) (*TranscribeResult, error) {
	if c == nil {
		return nil, ErrASRNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(req.Audio) == 0 {
		return nil, fmt.Errorf("%w: audio payload is empty", ErrInvalidInput)
	}

	maxChunk := c.maxChunkBytes
	if maxChunk <= 0 {
		maxChunk = DefaultMaxASRChunkBytes
	}

	if len(req.Audio) > maxChunk {
		chunks, didSplit, splitErr := SplitWAVIfNeeded(req.Audio, maxChunk)
		if splitErr != nil {
			return nil, splitErr
		}
		if didSplit && len(chunks) > 1 {
			return c.transcribeWAVChunks(ctx, req, chunks)
		}
		if len(req.Audio) > maxNonWAVDirectBytes {
			return nil, fmt.Errorf("%w: non-WAV audio file (%d bytes) exceeds 24 MiB single-request ASR limit", ErrInvalidInput, len(req.Audio))
		}
	}

	res, err := c.transcribeSingle(ctx, req)
	if err != nil {
		return nil, err
	}
	res.ChunkCount = 1
	return res, nil
}

func (c *OpenAICompatibleASRClient) transcribeWAVChunks(ctx context.Context, req TranscribeRequest, chunks []WAVChunk) (*TranscribeResult, error) {
	baseName := strings.TrimSpace(path.Base(req.Filename))
	if baseName == "" || baseName == "." || baseName == "/" {
		baseName = "audio.wav"
	}
	ext := path.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	if ext == "" {
		ext = ".wav"
	}

	allSegments := make([]TranscriptSegment, 0, len(chunks)*8)
	var textParts []string
	var detectedLang string
	var maxEndMS int64

	for _, ch := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		partReq := req
		partReq.Filename = fmt.Sprintf("%s-part%02d%s", stem, ch.Index+1, ext)
		partReq.MimeType = "audio/wav"
		partReq.Audio = ch.Data

		partRes, err := c.transcribeSingle(ctx, partReq)
		if err != nil {
			return nil, fmt.Errorf("chunk %d/%d: %w", ch.Index+1, len(chunks), err)
		}
		if detectedLang == "" && partRes.Language != "" {
			detectedLang = partRes.Language
		}
		if strings.TrimSpace(partRes.Text) != "" {
			textParts = append(textParts, strings.TrimSpace(partRes.Text))
		}
		for _, seg := range partRes.Segments {
			startMS := seg.StartMS + ch.OffsetMS
			endMS := seg.EndMS + ch.OffsetMS
			if endMS < startMS {
				endMS = startMS
			}
			if endMS > maxEndMS {
				maxEndMS = endMS
			}
			seg.ID = "" // reassign cleanly after stitching
			seg.StartMS = startMS
			seg.EndMS = endMS
			seg.StartSec = int(startMS / 1000)
			seg.EndSec = int(math.Round(float64(endMS) / 1000.0))
			seg.Timestamp = FormatTimestamp(seg.StartSec)
			allSegments = append(allSegments, seg)
		}
		chunkEnd := ch.OffsetMS + ch.DurationMS
		if chunkEnd > maxEndMS {
			maxEndMS = chunkEnd
		}
	}

	allSegments = normalizeSegments(allSegments)
	return &TranscribeResult{
		Text:        strings.Join(textParts, "\n"),
		Language:    detectedLang,
		DurationMS:  maxEndMS,
		DurationSec: int(math.Round(float64(maxEndMS) / 1000.0)),
		Segments:    allSegments,
		Model:       c.model,
		ChunkCount:  len(chunks),
	}, nil
}

func (c *OpenAICompatibleASRClient) transcribeSingle(ctx context.Context, req TranscribeRequest) (*TranscribeResult, error) {
	filename := strings.TrimSpace(path.Base(req.Filename))
	if filename == "" || filename == "." || filename == "/" {
		filename = "audio.wav"
	}
	mimeType := strings.TrimSpace(req.MimeType)
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	partHdr := make(textproto.MIMEHeader)
	partHdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, filename))
	partHdr.Set("Content-Type", mimeType)
	fw, err := mw.CreatePart(partHdr)
	if err != nil {
		return nil, fmt.Errorf("create multipart file: %w", err)
	}
	if _, err := fw.Write(req.Audio); err != nil {
		return nil, fmt.Errorf("write multipart file: %w", err)
	}

	_ = mw.WriteField("model", c.model)
	respFmt := "verbose_json"
	if strings.Contains(strings.ToLower(c.model), "diarize") {
		respFmt = "diarized_json"
	}
	_ = mw.WriteField("response_format", respFmt)

	lang := strings.TrimSpace(req.Language)
	if lang == "" {
		lang = c.language
	}
	if lang != "" {
		_ = mw.WriteField("language", lang)
	}

	prompt := strings.TrimSpace(req.Prompt)
	if len(req.Hotwords) > 0 {
		hw := strings.Join(req.Hotwords, ", ")
		if prompt != "" {
			prompt += "\n" + hw
		} else {
			prompt = hw
		}
	}
	if prompt != "" {
		_ = mw.WriteField("prompt", prompt)
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("close multipart writer: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, &body)
	if err != nil {
		return nil, fmt.Errorf("build ASR request: %w", err)
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	httpReq.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrASRFailed, err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxASRResponseBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read response: %v", ErrASRFailed, err)
	}
	if len(rawResp) > maxASRResponseBodyBytes {
		return nil, fmt.Errorf("%w: response exceeds safety limit", ErrASRFailed)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var env openAIErrorEnvelope
		msg := strings.TrimSpace(string(rawResp))
		if json.Unmarshal(rawResp, &env) == nil && strings.TrimSpace(env.Error.Message) != "" {
			msg = strings.TrimSpace(env.Error.Message)
		}
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return nil, &ASRHTTPError{StatusCode: resp.StatusCode, Message: msg}
	}

	var parsed whisperVerboseResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return nil, fmt.Errorf("%w: decode verbose_json: %v", ErrASRFailed, err)
	}

	rawSegs := parsed.Segments
	if len(rawSegs) == 0 && len(parsed.Utterances) > 0 {
		rawSegs = parsed.Utterances
	}
	segs := make([]TranscriptSegment, 0, len(rawSegs))
	var maxEndMS int64
	for _, s := range rawSegs {
		txt := strings.TrimSpace(s.Text)
		if txt == "" {
			continue
		}
		startMS := int64(math.Round(s.Start * 1000.0))
		if startMS < 0 {
			startMS = 0
		}
		endMS := int64(math.Round(s.End * 1000.0))
		if endMS < startMS {
			endMS = startMS
		}
		if endMS > maxEndMS {
			maxEndMS = endMS
		}
		spk := firstNonEmpty(s.SpeakerName, s.Speaker, s.SpeakerLabel)
		segs = append(segs, TranscriptSegment{
			StartMS:     startMS,
			EndMS:       endMS,
			StartSec:    int(startMS / 1000),
			EndSec:      int(math.Round(float64(endMS) / 1000.0)),
			Timestamp:   FormatTimestamp(int(startMS / 1000)),
			Speaker:     spk,
			SpeakerName: spk,
			Text:        txt,
		})
	}
	if len(segs) == 0 && strings.TrimSpace(parsed.Text) != "" {
		durMS := int64(math.Round(parsed.Duration * 1000.0))
		if durMS < 0 {
			durMS = 0
		}
		maxEndMS = durMS
		segs = append(segs, TranscriptSegment{
			StartMS:   0,
			EndMS:     durMS,
			StartSec:  0,
			EndSec:    int(math.Round(float64(durMS) / 1000.0)),
			Timestamp: FormatTimestamp(0),
			Text:      strings.TrimSpace(parsed.Text),
		})
	}
	if parsed.Duration > 0 {
		d := int64(math.Round(parsed.Duration * 1000.0))
		if d > maxEndMS {
			maxEndMS = d
		}
	}
	segs = normalizeSegments(segs)
	text := strings.TrimSpace(parsed.Text)
	if text == "" {
		var parts []string
		for _, s := range segs {
			parts = append(parts, s.Text)
		}
		text = strings.Join(parts, " ")
	}
	return &TranscribeResult{
		Text:        text,
		Language:    strings.TrimSpace(parsed.Language),
		DurationMS:  maxEndMS,
		DurationSec: int(math.Round(float64(maxEndMS) / 1000.0)),
		Segments:    segs,
		Model:       c.model,
	}, nil
}
