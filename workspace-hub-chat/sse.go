package hubchat

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultSSEReplayBufferBytes caps per-conversation SSE replay memory at 256 KiB.
	DefaultSSEReplayBufferBytes = 256 * 1024
	// DefaultSSESubscriberQueueSize bounds per-subscriber channel buffering.
	DefaultSSESubscriberQueueSize = 64
	// DefaultSSEMaxStreams caps retained conversation streams in LRU cache.
	DefaultSSEMaxStreams = 512
	// DefaultSSEIdleTTL evicts inactive subscriber-less conversation streams.
	DefaultSSEIdleTTL = 15 * time.Minute
	// DefaultSSEHeartbeatInterval is the keep-alive interval for native SSE streams.
	DefaultSSEHeartbeatInterval = 15 * time.Second
	// PGNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel for cross-instance hub-chat events.
	PGNotifyChannel = "app_workspace_hub_chat_events"
)

// StreamEvent represents a single SSE event on a conversation stream.
type StreamEvent struct {
	ID             int64           `json:"id"`
	ConversationID string          `json:"conversation_id"`
	Type           string          `json:"type"`
	Seq            int64           `json:"seq,omitempty"`
	Data           json.RawMessage `json:"data"`
	Timestamp      time.Time       `json:"timestamp"`
}

// PGNotifyPayload is the compact JSON payload published via PG NOTIFY (< 8000 bytes).
type PGNotifyPayload struct {
	NodeID         string `json:"node_id"`
	ConversationID string `json:"conversation_id"`
	EventType      string `json:"event_type"`
	Seq            int64  `json:"seq,omitempty"`
	MessageID      int64  `json:"message_id,omitempty"`
}

type bufferedSSEEvent struct {
	event StreamEvent
	bytes int
}

type sseSubscriber struct {
	convID string
	stream *convSSEStream
	ch     chan StreamEvent
	closed bool
}

type convSSEStream struct {
	convID           string
	lruElem          *list.Element
	activeSubs       atomic.Int64
	lastActivityNano atomic.Int64

	mu       sync.Mutex
	nextID   int64
	buf      []bufferedSSEEvent
	bufBytes int
	subs     map[*sseSubscriber]struct{}
}

// EventHub manages real-time per-conversation SSE fan-out, Last-Event-ID replay buffers,
// and bounded LRU/TTL stream eviction.
type EventHub struct {
	maxBufferBytes int
	maxStreams     int
	idleTTL        time.Duration
	heartbeat      time.Duration
	now            func() time.Time

	mu      sync.Mutex
	streams map[string]*convSSEStream
	lru     *list.List
}

// NewEventHub constructs a bounded EventHub.
func NewEventHub() *EventHub {
	return &EventHub{
		maxBufferBytes: DefaultSSEReplayBufferBytes,
		maxStreams:     DefaultSSEMaxStreams,
		idleTTL:        DefaultSSEIdleTTL,
		heartbeat:      DefaultSSEHeartbeatInterval,
		now:            func() time.Time { return time.Now().UTC() },
		streams:        make(map[string]*convSSEStream),
		lru:            list.New(),
	}
}

func (h *EventHub) getOrCreateStream(convID string) *convSSEStream {
	now := h.now()
	nowNano := now.UnixNano()
	h.mu.Lock()
	defer h.mu.Unlock()

	if st, ok := h.streams[convID]; ok {
		st.lastActivityNano.Store(nowNano)
		h.lru.MoveToFront(st.lruElem)
		return st
	}

	h.evictLocked(now)
	st := &convSSEStream{
		convID: convID,
		subs:   make(map[*sseSubscriber]struct{}),
	}
	st.lastActivityNano.Store(nowNano)
	st.lruElem = h.lru.PushFront(st)
	h.streams[convID] = st
	return st
}

func (h *EventHub) evictLocked(now time.Time) {
	cutoff := now.Add(-h.idleTTL).UnixNano()
	for elem := h.lru.Back(); elem != nil; {
		prev := elem.Prev()
		st := elem.Value.(*convSSEStream)
		overCap := len(h.streams) >= h.maxStreams
		expired := st.lastActivityNano.Load() < cutoff
		if st.activeSubs.Load() == 0 && (expired || overCap) {
			delete(h.streams, st.convID)
			h.lru.Remove(elem)
		} else if !overCap && !expired {
			break
		}
		elem = prev
	}
}

// Publish appends an event to the conversation's ring buffer and fans it out to live subscribers.
func (h *EventHub) Publish(convID, eventType string, seq int64, payload any) StreamEvent {
	convID = strings.TrimSpace(convID)
	if h == nil || convID == "" {
		return StreamEvent{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = json.RawMessage(`{}`)
	}

	st := h.getOrCreateStream(convID)
	now := h.now()

	st.mu.Lock()
	st.nextID++
	evt := StreamEvent{
		ID:             st.nextID,
		ConversationID: convID,
		Type:           eventType,
		Seq:            seq,
		Data:           raw,
		Timestamp:      now,
	}
	evtBytes := len(raw) + len(eventType) + 64
	st.buf = append(st.buf, bufferedSSEEvent{event: evt, bytes: evtBytes})
	st.bufBytes += evtBytes
	for len(st.buf) > 1 && st.bufBytes > h.maxBufferBytes {
		st.bufBytes -= st.buf[0].bytes
		st.buf = st.buf[1:]
	}
	st.lastActivityNano.Store(now.UnixNano())
	for sub := range st.subs {
		if sub.closed {
			continue
		}
		select {
		case sub.ch <- evt:
		default:
			// Slow consumer: drop oldest queued item to avoid blocking publisher.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- evt:
			default:
			}
		}
	}
	st.mu.Unlock()
	return evt
}

// Replay returns all buffered events for convID with ID > lastEventID.
func (h *EventHub) Replay(convID string, lastEventID int64) (events []StreamEvent, latestID int64) {
	if h == nil || strings.TrimSpace(convID) == "" {
		return nil, 0
	}
	h.mu.Lock()
	st, ok := h.streams[convID]
	if ok {
		st.lastActivityNano.Store(h.now().UnixNano())
		h.lru.MoveToFront(st.lruElem)
	}
	h.mu.Unlock()
	if !ok {
		return nil, 0
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	latestID = st.nextID
	for _, be := range st.buf {
		if be.event.ID > lastEventID {
			events = append(events, be.event)
		}
	}
	return events, latestID
}

// Subscribe returns buffered events with ID > lastEventID, a live event channel, and an unsubscribe function.
func (h *EventHub) Subscribe(convID string, lastEventID int64) (replay []StreamEvent, ch <-chan StreamEvent, unsubscribe func()) {
	st := h.getOrCreateStream(convID)
	sub := &sseSubscriber{
		convID: convID,
		stream: st,
		ch:     make(chan StreamEvent, DefaultSSESubscriberQueueSize),
	}

	st.mu.Lock()
	for _, be := range st.buf {
		if be.event.ID > lastEventID {
			replay = append(replay, be.event)
		}
	}
	st.subs[sub] = struct{}{}
	st.activeSubs.Add(1)
	st.lastActivityNano.Store(h.now().UnixNano())
	st.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			st.mu.Lock()
			if !sub.closed {
				sub.closed = true
				delete(st.subs, sub)
				st.activeSubs.Add(-1)
				close(sub.ch)
			}
			st.lastActivityNano.Store(h.now().UnixNano())
			st.mu.Unlock()
		})
	}
	return replay, sub.ch, unsub
}

// FormatSSEFrame formats a single StreamEvent as a standards-compliant SSE block.
func FormatSSEFrame(evt StreamEvent) string {
	data := strings.TrimSpace(string(evt.Data))
	if data == "" {
		data = "{}"
	}
	// Protect against embedded newlines splitting SSE data frames.
	data = strings.ReplaceAll(data, "\r\n", "\n")
	lines := strings.Split(data, "\n")
	var b strings.Builder
	b.WriteString("id: ")
	b.WriteString(strconv.FormatInt(evt.ID, 10))
	b.WriteByte('\n')
	if evt.Type != "" {
		b.WriteString("event: ")
		b.WriteString(evt.Type)
		b.WriteByte('\n')
	}
	for _, line := range lines {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.String()
}

// FormatSSEBatch encodes a slice of StreamEvents into an SSE text payload.
func FormatSSEBatch(events []StreamEvent) string {
	if len(events) == 0 {
		return ": keepalive\n\n"
	}
	var b strings.Builder
	for _, evt := range events {
		b.WriteString(FormatSSEFrame(evt))
	}
	return b.String()
}

func parseLastEventID(headers map[string]string, query string) int64 {
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), "Last-Event-ID") {
			if id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && id >= 0 {
				return id
			}
		}
	}
	if raw := parseQueryParamLocal(query, "last_event_id"); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id >= 0 {
			return id
		}
	}
	return 0
}

func parseQueryParamLocal(rawQuery, key string) string {
	for _, part := range strings.Split(rawQuery, "&") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 && kv[0] == key {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// ServeSSE serves a long-lived HTTP Server-Sent Events stream for a conversation with
// full Last-Event-ID replay and periodic keep-alive comments.
func (p *Plugin) ServeSSE(w http.ResponseWriter, r *http.Request, convID string, lastEventID int64) {
	if lastEventID <= 0 {
		if hdr := strings.TrimSpace(r.Header.Get("Last-Event-ID")); hdr != "" {
			if parsed, err := strconv.ParseInt(hdr, 10, 64); err == nil && parsed > 0 {
				lastEventID = parsed
			}
		}
	}
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	replay, ch, unsub := p.hub.Subscribe(convID, lastEventID)
	defer unsub()

	if len(replay) == 0 {
		_, _ = fmt.Fprint(w, ": connected\n\n")
	} else {
		for _, evt := range replay {
			_, _ = fmt.Fprint(w, FormatSSEFrame(evt))
		}
	}
	if flusher != nil {
		flusher.Flush()
	}

	hb := time.NewTicker(p.hub.heartbeat)
	defer hb.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-ch:
			if !ok {
				return
			}
			_, _ = fmt.Fprint(w, FormatSSEFrame(evt))
			if flusher != nil {
				flusher.Flush()
			}
		case <-hb.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// CollectEventsSnapshot returns missed events (replaying from EventHub and optionally waiting up to waitDur
// for the next live event) for request/response ext/wire http.invoke SSE/polling endpoints.
func (p *Plugin) CollectEventsSnapshot(ctx context.Context, convID string, lastEventID int64, afterSeq int64, waitDur time.Duration) ([]StreamEvent, int64) {
	replay, latestID := p.hub.Replay(convID, lastEventID)
	if len(replay) > 0 {
		return replay, replay[len(replay)-1].ID
	}

	// Cold-buffer fallback when caller specifies after_seq (or reconnects after restart)
	if afterSeq > 0 {
		if msgs, err := p.store.ListMessagesPage(ctx, convID, MessageListFilter{AfterSeq: afterSeq, Limit: 50}); err == nil && len(msgs) > 0 {
			events := make([]StreamEvent, 0, len(msgs))
			for _, m := range msgs {
				raw, _ := json.Marshal(m)
				events = append(events, StreamEvent{
					ID:             m.Seq,
					ConversationID: convID,
					Type:           "message.created",
					Seq:            m.Seq,
					Data:           raw,
					Timestamp:      m.SentAt,
				})
			}
			return events, events[len(events)-1].ID
		}
	}

	if waitDur <= 0 {
		return nil, latestID
	}
	if waitDur > 5*time.Second {
		waitDur = 5 * time.Second
	}

	replay, ch, unsub := p.hub.Subscribe(convID, lastEventID)
	defer unsub()
	if len(replay) > 0 {
		return replay, replay[len(replay)-1].ID
	}

	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return nil, latestID
	case <-timer.C:
		return nil, latestID
	case evt, ok := <-ch:
		if !ok {
			return nil, latestID
		}
		events := []StreamEvent{evt}
		// Drain any immediately queued events without blocking.
		for len(events) < 32 {
			select {
			case next, ok := <-ch:
				if !ok {
					return events, events[len(events)-1].ID
				}
				events = append(events, next)
			default:
				return events, events[len(events)-1].ID
			}
		}
		return events, events[len(events)-1].ID
	}
}
