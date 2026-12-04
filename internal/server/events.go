package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/lonelyman0108/ferry/internal/events"
)

const defaultSSEHeartbeat = 25 * time.Second

// sseEvent 是经由 SSE 推送给管理界面的非敏感轻量事件，仅包含类型、关联对象 ID 与时间。
type sseEvent struct {
	Type           string    `json:"type"`
	SourceID       uint      `json:"source_id,omitempty"`
	IdentityID     uint      `json:"identity_id,omitempty"`
	SubscriptionID uint      `json:"subscription_id,omitempty"`
	DestinationID  uint      `json:"destination_id,omitempty"`
	Time           time.Time `json:"time"`
}

// eventHub 维护当前在线的 SSE 连接集合，将进程内事件总线广播给所有已连接客户端。
type eventHub struct {
	now     func() time.Time
	mu      sync.Mutex
	clients map[chan sseEvent]struct{}
}

func newEventHub(now func() time.Time) *eventHub {
	return &eventHub{
		now:     now,
		clients: make(map[chan sseEvent]struct{}),
	}
}

func (h *eventHub) subscribe() (chan sseEvent, func()) {
	ch := make(chan sseEvent, 32)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.clients, ch)
		h.mu.Unlock()
	}
}

func (h *eventHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *eventHub) broadcast(e events.Event) {
	at := e.At
	if at.IsZero() && h.now != nil {
		at = h.now()
	}
	msg := sseEvent{
		Type:           e.Type,
		SourceID:       e.SourceID,
		IdentityID:     e.IdentityID,
		SubscriptionID: e.SubscriptionID,
		DestinationID:  e.DestinationID,
		Time:           at,
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

// handleEvents 提供管理界面 SSE 实时事件流，仅推送非敏感元数据，每 25 秒发送一次心跳注释。
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "当前连接不支持事件流")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	ch, unsubscribe := s.sseHub.subscribe()
	defer unsubscribe()

	interval := s.sseHeartbeat
	if interval <= 0 {
		interval = defaultSSEHeartbeat
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.baseCtx.Done():
			return
		case ev := <-ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
