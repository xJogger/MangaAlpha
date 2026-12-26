package httpserver

// INVARIANT(§1.3)

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const maxSSEClients = 64

type sseChannelKind uint8

const (
	sseChannelKomga sseChannelKind = iota
	sseChannelMount
)

type sseSubscriber struct {
	userID    string
	kind      sseChannelKind
	libraryID string
}

type sseEvent struct {
	Event string
	Data  string
}

type sseHub struct {
	mu      sync.Mutex
	closed  bool
	clients map[chan sseEvent]sseSubscriber
}

func newSSEHub() *sseHub {
	return &sseHub{
		clients: make(map[chan sseEvent]sseSubscriber),
	}
}

// marshalSSEEvents encodes payload for mount streams while stripping internal
// "isNsfw" hints from payloads delivered over normal /sse/v1/events streams.
func marshalSSEEvents(eventType string, payload any) (komgaEvt sseEvent, mountEvt sseEvent, ok bool) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return sseEvent{}, sseEvent{}, false
	}
	mountEvt = sseEvent{Event: eventType, Data: string(raw)}
	komgaData := string(raw)
	if m, isMap := payload.(map[string]any); isMap {
		if _, has := m["isNsfw"]; has {
			cleanedMap := make(map[string]any, len(m)-1)
			for k, v := range m {
				if k == "isNsfw" {
					continue
				}
				cleanedMap[k] = v
			}
			if cleaned, cErr := json.Marshal(cleanedMap); cErr == nil {
				komgaData = string(cleaned)
			}
		}
	} else if strings.Contains(komgaData, `"isNsfw"`) {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			if _, has := obj["isNsfw"]; has {
				delete(obj, "isNsfw")
				if cleaned, cErr := json.Marshal(obj); cErr == nil {
					komgaData = string(cleaned)
				}
			}
		}
	}
	komgaEvt = sseEvent{Event: eventType, Data: komgaData}
	return komgaEvt, mountEvt, true
}

func (h *sseHub) Publish(eventType string, payload any) {
	if h == nil || eventType == "" {
		return
	}
	komgaEvt, mountEvt, ok := marshalSSEEvents(eventType, payload)
	if !ok {
		return
	}
	h.mu.Lock()
	for ch, sub := range h.clients {
		evt := komgaEvt
		if sub.kind == sseChannelMount {
			evt = mountEvt
		}
		select {
		case ch <- evt:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *sseHub) PublishForUser(userID, eventType string, payload any) {
	targetUID := normalizeSSEUserID(userID)
	h.PublishMatchingSubscriber(eventType, payload, func(sub sseSubscriber) bool {
		return sub.userID == targetUID
	})
}

func normalizeSSEUserID(userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return database.PrimaryAdminUserID
	}
	return userID
}

func (h *sseHub) PublishMatching(eventType string, payload any, allow func(userID string) bool) {
	if allow == nil {
		h.PublishMatchingSubscriber(eventType, payload, nil)
		return
	}
	h.PublishMatchingSubscriber(eventType, payload, func(sub sseSubscriber) bool {
		return allow(sub.userID)
	})
}

func (h *sseHub) PublishMatchingSubscriber(eventType string, payload any, allow func(sub sseSubscriber) bool) {
	if h == nil || eventType == "" {
		return
	}
	komgaEvt, mountEvt, ok := marshalSSEEvents(eventType, payload)
	if !ok {
		return
	}
	// Visibility checks may query SQLite. Do not hold the hub mutex while
	// checking permissions or shutdown can block behind an in-flight publish. INVARIANT(§3.5)
	h.mu.Lock()
	clients := maps.Clone(h.clients)
	h.mu.Unlock()
	allowed := make(map[sseSubscriber]bool)
	for _, sub := range clients {
		if _, checked := allowed[sub]; !checked {
			allowed[sub] = allow == nil || allow(sub)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch, sub := range clients {
		if !allowed[sub] || h.clients[ch] != sub {
			continue
		}
		evt := komgaEvt
		if sub.kind == sseChannelMount {
			evt = mountEvt
		}
		select {
		case ch <- evt:
		default:
		}
	}
}

func (h *sseHub) DisconnectUser(userID string) {
	if h == nil {
		return
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return
	}
	h.mu.Lock()
	for ch, sub := range h.clients {
		if sub.userID == userID {
			delete(h.clients, ch)
			close(ch)
		}
	}
	h.mu.Unlock()
}

// DisconnectMountSubscribers closes all active upstream mount SSE streams immediately
// (e.g., when allow_downstream_mount is disabled).
func (h *sseHub) DisconnectMountSubscribers() {
	if h == nil {
		return
	}
	h.mu.Lock()
	for ch, sub := range h.clients {
		if sub.kind == sseChannelMount {
			delete(h.clients, ch)
			close(ch)
		}
	}
	h.mu.Unlock()
}

// DisconnectLibraryMountSubscribers closes active upstream mount SSE streams bound to
// any of libraryIDs (e.g., when a library is disabled, deleted, or enrolled into a union).
func (h *sseHub) DisconnectLibraryMountSubscribers(libraryIDs ...string) {
	if h == nil || len(libraryIDs) == 0 {
		return
	}
	targets := make(map[string]struct{}, len(libraryIDs))
	for _, id := range libraryIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			targets[trimmed] = struct{}{}
		}
	}
	if len(targets) == 0 {
		return
	}
	h.mu.Lock()
	for ch, sub := range h.clients {
		if sub.kind == sseChannelMount {
			if _, ok := targets[sub.libraryID]; ok {
				delete(h.clients, ch)
				close(ch)
			}
		}
	}
	h.mu.Unlock()
}

// DisconnectAll closes active streams and prevents new subscriptions during shutdown.
func (h *sseHub) DisconnectAll() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	for ch := range h.clients {
		delete(h.clients, ch)
		close(ch)
	}
	h.mu.Unlock()
}

func (h *sseHub) subscribe(userID string) (chan sseEvent, func(), bool) {
	return h.subscribeWithMeta(userID, sseChannelKomga, "")
}

func (h *sseHub) subscribeMount(userID, libraryID string) (chan sseEvent, func(), bool) {
	return h.subscribeWithMeta(userID, sseChannelMount, strings.TrimSpace(libraryID))
}

func (h *sseHub) subscribeWithMeta(userID string, kind sseChannelKind, libraryID string) (chan sseEvent, func(), bool) {
	userID = normalizeSSEUserID(userID)
	h.mu.Lock()
	if h.closed || len(h.clients) >= maxSSEClients {
		h.mu.Unlock()
		return nil, nil, false
	}
	ch := make(chan sseEvent, 64)
	h.clients[ch] = sseSubscriber{
		userID:    userID,
		kind:      kind,
		libraryID: libraryID,
	}
	h.mu.Unlock()
	unsubscribe := func() {
		h.mu.Lock()
		if _, ok := h.clients[ch]; ok {
			delete(h.clients, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
	return ch, unsubscribe, true
}

func (s *Server) komgaSSEEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "SSE_UNSUPPORTED", "Streaming is not supported by this response writer.")
		return
	}
	userID := database.UserIDFromContext(r.Context())
	ch, unsubscribe, ok := s.sse.subscribe(userID)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "SSE_CAPACITY_EXCEEDED", "Event streams are unavailable or at capacity.")
		return
	}
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(": connected\n\n"))
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case evt, open := <-ch:
			if !open {
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Event, evt.Data); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
