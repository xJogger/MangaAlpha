package httpserver

// INVARIANT(§1.3)

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/scanner"
)

const (
	maxSSEClients             = 64
	sseReplayBufferSize       = 1024
	maxTrackedProgressStreams = 512
)

type sseChannelKind uint8

const (
	sseChannelKomga sseChannelKind = iota
	sseChannelMount
)

type sseVisibilityKind uint8

const (
	sseVisibilityBroadcast sseVisibilityKind = iota
	sseVisibilityUser
	sseVisibilityCatalog
	sseVisibilityAdminOnly
	sseVisibilityCustom
)

type sseReplayDecision uint8

const (
	sseReplayNone sseReplayDecision = iota
	sseReplayEvents
	sseReplayResyncWindow
	sseReplayResyncReset
	sseReplayResyncInvalid
)

func (d sseReplayDecision) resyncReason() string {
	switch d {
	case sseReplayResyncWindow:
		return "window_exceeded"
	case sseReplayResyncReset:
		return "server_restarted"
	case sseReplayResyncInvalid:
		return "invalid_last_event_id"
	default:
		return ""
	}
}

type sseSubscriber struct {
	userID    string
	kind      sseChannelKind
	libraryID string
}

type sseEvent struct {
	ID    uint64
	RawID string
	Event string
	Data  string
}

type sseEventMeta struct {
	visibility   sseVisibilityKind
	targetUserID string
	libraryID    string
	providerType string
	isNSFW       bool
	allow        func(sub sseSubscriber) bool
}

type sseBufferedEvent struct {
	seq      uint64
	komgaEvt sseEvent
	mountEvt sseEvent
	meta     sseEventMeta
}

type sseReplaySnapshot struct {
	decision   sseReplayDecision
	bootEpoch  string
	currentSeq uint64
	events     []sseBufferedEvent
}

type sseHub struct {
	mu        sync.Mutex
	closed    bool
	bootEpoch string
	clients   map[chan sseEvent]sseSubscriber
	nextSeq   uint64
	ring      [sseReplayBufferSize]sseBufferedEvent
	ringHead  int
	ringCount int
}

var sseBootEpochSeq atomic.Uint64

func newSSEBootEpoch() string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	n := sseBootEpochSeq.Add(1)
	return fmt.Sprintf("%x-%x-%x", time.Now().UnixMilli(), n, raw[:])
}

func formatSSEEventID(bootEpoch string, seq uint64) string {
	if bootEpoch == "" {
		return strconv.FormatUint(seq, 10)
	}
	return bootEpoch + ":" + strconv.FormatUint(seq, 10)
}

func isValidSSEEpochToken(epoch string) bool {
	if epoch == "" || len(epoch) > 64 {
		return false
	}
	for i := 0; i < len(epoch); i++ {
		c := epoch[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func newSSEHub() *sseHub {
	return &sseHub{
		bootEpoch: newSSEBootEpoch(),
		clients:   make(map[chan sseEvent]sseSubscriber),
	}
}

func (h *sseHub) isClosed() bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	return closed
}

// marshalSSEEvents encodes payload for mount streams while stripping internal
// "isNsfw" hints from payloads delivered over normal /sse/v1/events streams.
func marshalSSEEvents(eventType string, payload any) (komgaEvt sseEvent, mountEvt sseEvent, isNSFW bool, ok bool) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return sseEvent{}, sseEvent{}, false, false
	}
	mountEvt = sseEvent{Event: eventType, Data: string(raw)}
	komgaData := string(raw)
	if m, isMap := payload.(map[string]any); isMap {
		if rawNSFW, has := m["isNsfw"]; has {
			if b, isBool := rawNSFW.(bool); isBool && b {
				isNSFW = true
			}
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
			if rawNSFW, has := obj["isNsfw"]; has {
				if b, isBool := rawNSFW.(bool); isBool && b {
					isNSFW = true
				}
				delete(obj, "isNsfw")
				if cleaned, cErr := json.Marshal(obj); cErr == nil {
					komgaData = string(cleaned)
				}
			}
		}
	}
	komgaEvt = sseEvent{Event: eventType, Data: komgaData}
	return komgaEvt, mountEvt, isNSFW, true
}

func (h *sseHub) appendRingLocked(komgaEvt, mountEvt sseEvent, meta sseEventMeta) (uint64, sseEvent, sseEvent) {
	h.nextSeq++
	seq := h.nextSeq
	rawID := formatSSEEventID(h.bootEpoch, seq)
	komgaEvt.ID = seq
	komgaEvt.RawID = rawID
	mountEvt.ID = seq
	mountEvt.RawID = rawID
	rec := sseBufferedEvent{
		seq:      seq,
		komgaEvt: komgaEvt,
		mountEvt: mountEvt,
		meta:     meta,
	}
	if h.ringCount < sseReplayBufferSize {
		idx := (h.ringHead + h.ringCount) % sseReplayBufferSize
		h.ring[idx] = rec
		h.ringCount++
	} else {
		h.ring[h.ringHead] = rec
		h.ringHead = (h.ringHead + 1) % sseReplayBufferSize
	}
	return seq, komgaEvt, mountEvt
}

func (h *sseHub) Publish(eventType string, payload any) {
	if h == nil || eventType == "" {
		return
	}
	komgaEvt, mountEvt, payloadNSFW, ok := marshalSSEEvents(eventType, payload)
	if !ok {
		return
	}
	meta := sseEventMeta{
		visibility: sseVisibilityBroadcast,
		isNSFW:     payloadNSFW,
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	_, kEvt, mEvt := h.appendRingLocked(komgaEvt, mountEvt, meta)
	for ch, sub := range h.clients {
		evt := kEvt
		if sub.kind == sseChannelMount {
			evt = mEvt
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
	meta := sseEventMeta{
		visibility:   sseVisibilityUser,
		targetUserID: targetUID,
	}
	h.publishWithMeta(eventType, payload, meta, func(sub sseSubscriber) bool {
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
		h.Publish(eventType, payload)
		return
	}
	h.PublishMatchingSubscriber(eventType, payload, func(sub sseSubscriber) bool {
		return allow(sub.userID)
	})
}

func (h *sseHub) PublishMatchingSubscriber(eventType string, payload any, allow func(sub sseSubscriber) bool) {
	if allow == nil {
		h.Publish(eventType, payload)
		return
	}
	meta := sseEventMeta{
		visibility: sseVisibilityCustom,
		allow:      allow,
	}
	h.publishWithMeta(eventType, payload, meta, allow)
}

func (h *sseHub) publishWithMeta(eventType string, payload any, meta sseEventMeta, allow func(sub sseSubscriber) bool) uint64 {
	if h == nil || eventType == "" {
		return 0
	}
	komgaEvt, mountEvt, payloadNSFW, ok := marshalSSEEvents(eventType, payload)
	if !ok {
		return 0
	}
	if payloadNSFW {
		meta.isNSFW = true
	}
	// Visibility checks may query SQLite. Do not hold the hub mutex while
	// checking permissions or shutdown can block behind an in-flight publish. INVARIANT(§3.5)
	allowed := make(map[sseSubscriber]bool)
	for attempt := 0; attempt < 8; attempt++ {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return 0
		}
		var unchecked []sseSubscriber
		for _, sub := range h.clients {
			if _, checked := allowed[sub]; !checked {
				allowed[sub] = false
				unchecked = append(unchecked, sub)
			}
		}
		if len(unchecked) == 0 {
			seq, kEvt, mEvt := h.appendRingLocked(komgaEvt, mountEvt, meta)
			for ch, sub := range h.clients {
				if !allowed[sub] {
					continue
				}
				evt := kEvt
				if sub.kind == sseChannelMount {
					evt = mEvt
				}
				select {
				case ch <- evt:
				default:
				}
			}
			h.mu.Unlock()
			return seq
		}
		h.mu.Unlock()
		for _, sub := range unchecked {
			allowed[sub] = allow == nil || allow(sub)
		}
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return 0
	}
	seq, kEvt, mEvt := h.appendRingLocked(komgaEvt, mountEvt, meta)
	for ch, sub := range h.clients {
		if !allowed[sub] {
			continue
		}
		evt := kEvt
		if sub.kind == sseChannelMount {
			evt = mEvt
		}
		select {
		case ch <- evt:
		default:
		}
	}
	h.mu.Unlock()
	return seq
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
	ch, unsub, _, ok := h.subscribeWithReplay(userID, sseChannelKomga, "", "", false)
	return ch, unsub, ok
}

func (h *sseHub) subscribeMount(userID, libraryID string) (chan sseEvent, func(), bool) {
	ch, unsub, _, ok := h.subscribeWithReplay(userID, sseChannelMount, strings.TrimSpace(libraryID), "", false)
	return ch, unsub, ok
}

func (h *sseHub) snapshotReplayLocked(rawLastID string, hasLastID bool) sseReplaySnapshot {
	snap := sseReplaySnapshot{
		decision:   sseReplayNone,
		bootEpoch:  h.bootEpoch,
		currentSeq: h.nextSeq,
	}
	if !hasLastID {
		return snap
	}
	var lastID uint64
	if epoch, seqStr, hasColon := strings.Cut(rawLastID, ":"); hasColon {
		parsedSeq, err := strconv.ParseUint(seqStr, 10, 64)
		if !isValidSSEEpochToken(epoch) || err != nil {
			snap.decision = sseReplayResyncInvalid
			return snap
		}
		if epoch != h.bootEpoch {
			snap.decision = sseReplayResyncReset
			return snap
		}
		lastID = parsedSeq
	} else {
		parsedSeq, err := strconv.ParseUint(rawLastID, 10, 64)
		if err != nil || parsedSeq == 0 {
			snap.decision = sseReplayResyncInvalid
			return snap
		}
		// Bare integer Last-Event-ID lacks current bootEpoch; force resync to align client epoch.
		snap.decision = sseReplayResyncReset
		return snap
	}
	if lastID > h.nextSeq {
		snap.decision = sseReplayResyncReset
		return snap
	}
	if lastID == h.nextSeq {
		snap.decision = sseReplayEvents
		return snap
	}
	if h.ringCount == 0 {
		snap.decision = sseReplayResyncWindow
		return snap
	}
	oldestSeq := h.ring[h.ringHead].seq
	if oldestSeq > 1 && lastID < oldestSeq-1 {
		snap.decision = sseReplayResyncWindow
		return snap
	}
	snap.decision = sseReplayEvents
	out := make([]sseBufferedEvent, 0, int(h.nextSeq-lastID))
	for i := 0; i < h.ringCount; i++ {
		rec := h.ring[(h.ringHead+i)%sseReplayBufferSize]
		if rec.seq > lastID {
			out = append(out, rec)
		}
	}
	snap.events = out
	return snap
}

// subscribeWithReplay atomically snapshots any buffered replay candidates and
// registers the live channel under h.mu so reconnects never lose or duplicate events.
func (h *sseHub) subscribeWithReplay(
	userID string,
	kind sseChannelKind,
	libraryID string,
	rawLastID string,
	hasLastID bool,
) (chan sseEvent, func(), sseReplaySnapshot, bool) {
	userID = normalizeSSEUserID(userID)
	libraryID = strings.TrimSpace(libraryID)
	h.mu.Lock()
	if h.closed || len(h.clients) >= maxSSEClients {
		h.mu.Unlock()
		return nil, nil, sseReplaySnapshot{}, false
	}
	snap := h.snapshotReplayLocked(rawLastID, hasLastID)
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
	return ch, unsubscribe, snap, true
}

func extractRawLastEventID(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		return raw, true
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("lastEventId")); raw != "" {
		return raw, true
	}
	return "", false
}

func writeSSEFrame(w io.Writer, evt sseEvent) error {
	if evt.RawID != "" {
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\nid: %s\n\n", evt.Event, evt.Data, evt.RawID)
		return err
	}
	if evt.ID > 0 {
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\nid: %d\n\n", evt.Event, evt.Data, evt.ID)
		return err
	}
	_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Event, evt.Data)
	return err
}

func writeSSEResync(w io.Writer, decision sseReplayDecision, bootEpoch string, currentSeq uint64) error {
	reason := decision.resyncReason()
	if reason == "" {
		return nil
	}
	data := fmt.Sprintf(`{"reason":%q}`, reason)
	return writeSSEFrame(w, sseEvent{
		ID:    currentSeq,
		RawID: formatSSEEventID(bootEpoch, currentSeq),
		Event: "resync",
		Data:  data,
	})
}

type sseReplayLibAccess struct {
	allowed      bool
	providerType string
}

type sseReplayAuthCache struct {
	userLoaded bool
	userOK     bool
	user       database.User
	libs       map[string]sseReplayLibAccess
}

func (s *Server) allowSSECatalogEventForUser(
	ctx context.Context,
	sub sseSubscriber,
	u database.User,
	libraryID, providerType string,
	isNSFW bool,
	cache *sseReplayAuthCache,
) bool {
	if !u.Enabled {
		return false
	}
	libraryID = strings.TrimSpace(libraryID)
	effectiveProvider := strings.TrimSpace(providerType)
	if libraryID != "" {
		if s == nil || s.store == nil {
			return false
		}
		var access sseReplayLibAccess
		if cache != nil {
			if cache.libs == nil {
				cache.libs = make(map[string]sseReplayLibAccess)
			}
			if cached, ok := cache.libs[libraryID]; ok {
				access = cached
			} else {
				enabled, dbProvider, isUnionMember, found, err := s.store.LibrarySSEAccessInfo(ctx, libraryID)
				if err == nil && found && enabled && !isUnionMember {
					access = sseReplayLibAccess{allowed: true, providerType: dbProvider}
				}
				cache.libs[libraryID] = access
			}
		} else {
			enabled, dbProvider, isUnionMember, found, err := s.store.LibrarySSEAccessInfo(ctx, libraryID)
			if err == nil && found && enabled && !isUnionMember {
				access = sseReplayLibAccess{allowed: true, providerType: dbProvider}
			}
		}
		// Fail closed on lookup errors, deleted libraries (!found), disabled
		// libraries (!enabled), or hidden union physical members (isUnionMember).
		if !access.allowed {
			return false
		}
		if access.providerType != "" {
			effectiveProvider = access.providerType
		}
	}
	scope := u.Scope()
	if libraryID != "" && !scope.AllowsLibraryWithProvider(libraryID, effectiveProvider) {
		return false
	}
	if sub.kind == sseChannelMount {
		if sub.libraryID != "" && sub.libraryID != libraryID {
			return false
		}
		if libraryID != "" && !scope.CanMountLibrary(libraryID) {
			return false
		}
		if isNSFW && !scope.AllowNSFW {
			return false
		}
		return true
	}
	if isNSFW && !scope.EffectiveShowNSFW() {
		return false
	}
	return true
}

func (s *Server) allowReplayedSSEEvent(
	ctx context.Context,
	sub sseSubscriber,
	meta sseEventMeta,
	cache *sseReplayAuthCache,
) bool {
	loadUser := func() (database.User, bool) {
		if s == nil || s.store == nil {
			return database.User{}, false
		}
		if cache != nil && cache.userLoaded {
			return cache.user, cache.userOK
		}
		u, err := s.store.UserByID(ctx, sub.userID)
		ok := err == nil && u.Enabled
		if cache != nil {
			cache.userLoaded = true
			cache.userOK = ok
			cache.user = u
		}
		return u, ok
	}

	switch meta.visibility {
	case sseVisibilityBroadcast:
		if !meta.isNSFW {
			return true
		}
		u, ok := loadUser()
		if !ok {
			return false
		}
		return s.allowSSECatalogEventForUser(ctx, sub, u, meta.libraryID, meta.providerType, true, cache)
	case sseVisibilityUser:
		return sub.userID == meta.targetUserID
	case sseVisibilityAdminOnly:
		if sub.kind != sseChannelKomga {
			return false
		}
		u, ok := loadUser()
		return ok && u.IsAdmin()
	case sseVisibilityCatalog:
		if strings.TrimSpace(meta.libraryID) == "" {
			return false
		}
		u, ok := loadUser()
		if !ok {
			return false
		}
		return s.allowSSECatalogEventForUser(ctx, sub, u, meta.libraryID, meta.providerType, meta.isNSFW, cache)
	case sseVisibilityCustom:
		return meta.allow == nil || meta.allow(sub)
	default:
		return false
	}
}

func (s *Server) publishCatalogSSEEvent(ctx context.Context, eventType string, payload any, libraryID, providerType string, isNSFW bool) {
	libraryID = strings.TrimSpace(libraryID)
	if s == nil || s.sse == nil || eventType == "" || libraryID == "" {
		return
	}
	meta := sseEventMeta{
		visibility:   sseVisibilityCatalog,
		libraryID:    libraryID,
		providerType: strings.TrimSpace(providerType),
		isNSFW:       isNSFW,
	}
	s.sse.publishWithMeta(eventType, payload, meta, func(sub sseSubscriber) bool {
		return s.allowCatalogSSEEvent(ctx, sub, meta.libraryID, meta.providerType, meta.isNSFW)
	})
}

func (s *Server) publishAdminSSEEvent(ctx context.Context, eventType string, payload any) {
	if s == nil || s.sse == nil || eventType == "" {
		return
	}
	meta := sseEventMeta{
		visibility: sseVisibilityAdminOnly,
	}
	s.sse.publishWithMeta(eventType, payload, meta, func(sub sseSubscriber) bool {
		if sub.kind != sseChannelKomga || s.store == nil {
			return false
		}
		u, err := s.store.UserByID(ctx, sub.userID)
		return err == nil && u.Enabled && u.IsAdmin()
	})
}

func (s *Server) komgaSSEEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "SSE_UNSUPPORTED", "Streaming is not supported by this response writer.")
		return
	}
	userID := normalizeSSEUserID(database.UserIDFromContext(r.Context()))
	rawLastID, hasLastID := extractRawLastEventID(r)
	ch, unsubscribe, replay, ok := s.sse.subscribeWithReplay(userID, sseChannelKomga, "", rawLastID, hasLastID)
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

	var lastDeliveredSeq uint64
	switch replay.decision {
	case sseReplayResyncWindow, sseReplayResyncReset, sseReplayResyncInvalid:
		if err := writeSSEResync(w, replay.decision, replay.bootEpoch, replay.currentSeq); err != nil {
			return
		}
		flusher.Flush()
		lastDeliveredSeq = replay.currentSeq
	case sseReplayEvents:
		sub := sseSubscriber{userID: userID, kind: sseChannelKomga}
		var authCache sseReplayAuthCache
		for _, rec := range replay.events {
			if r.Context().Err() != nil {
				return
			}
			if !s.allowReplayedSSEEvent(r.Context(), sub, rec.meta, &authCache) {
				continue
			}
			if err := writeSSEFrame(w, rec.komgaEvt); err != nil {
				return
			}
			flusher.Flush()
			lastDeliveredSeq = rec.seq
		}
		if replay.currentSeq > lastDeliveredSeq {
			lastDeliveredSeq = replay.currentSeq
		}
	}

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
			if evt.ID > 0 && evt.ID <= lastDeliveredSeq {
				continue
			}
			if err := writeSSEFrame(w, evt); err != nil {
				return
			}
			flusher.Flush()
			if evt.ID > lastDeliveredSeq {
				lastDeliveredSeq = evt.ID
			}
		case <-ticker.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// --- KM-8#7 High-frequency SSE progress source throttler (<= 10 Hz) ---

type sseProgressFrame struct {
	eventType string
	payload   any
}

type trackedProgressStream struct {
	throttle *scanner.ProgressThrottle[sseProgressFrame]
	touched  time.Time
}

type sseProgressThrottler struct {
	mu       sync.Mutex
	interval time.Duration
	nowFn    func() time.Time
	streams  map[string]*trackedProgressStream
}

func newSSEProgressThrottler(interval time.Duration, nowFn func() time.Time) *sseProgressThrottler {
	if interval <= 0 {
		interval = scanner.DefaultProgressThrottleInterval
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &sseProgressThrottler{
		interval: interval,
		nowFn:    nowFn,
		streams:  make(map[string]*trackedProgressStream),
	}
}

func (t *sseProgressThrottler) Emit(key, eventType string, payload any, terminal bool, publish func(eventType string, payload any)) bool {
	if t == nil || publish == nil || key == "" || eventType == "" {
		return false
	}
	now := t.nowFn()
	t.mu.Lock()
	entry, exists := t.streams[key]
	var th *scanner.ProgressThrottle[sseProgressFrame]
	if !exists {
		if !terminal && len(t.streams) >= maxTrackedProgressStreams {
			// Sweep finished entries first; if still full, evict the stalest stream to bound memory.
			for k, existing := range t.streams {
				if existing.throttle.State() == scanner.ProgressStateFinished {
					delete(t.streams, k)
				}
			}
			if len(t.streams) >= maxTrackedProgressStreams {
				var (
					oldestKey  string
					oldestTime time.Time
					hasOldest  bool
				)
				for k, existing := range t.streams {
					if !hasOldest || existing.touched.Before(oldestTime) {
						oldestKey = k
						oldestTime = existing.touched
						hasOldest = true
					}
				}
				if hasOldest {
					delete(t.streams, oldestKey)
				}
			}
		}
		th = scanner.NewProgressThrottle[sseProgressFrame](t.interval, t.nowFn)
		if !terminal {
			t.streams[key] = &trackedProgressStream{throttle: th, touched: now}
		}
	} else {
		th = entry.throttle
		entry.touched = now
		if terminal {
			delete(t.streams, key)
		}
	}
	t.mu.Unlock()

	frame := sseProgressFrame{eventType: eventType, payload: payload}
	if terminal {
		emitted := false
		_ = th.EmitTerminal(frame, func(f sseProgressFrame) error {
			emitted = true
			publish(f.eventType, f.payload)
			return nil
		})
		return emitted
	}
	emitted, _ := th.Emit(frame, func(f sseProgressFrame) error {
		publish(f.eventType, f.payload)
		return nil
	})
	return emitted
}

func (t *sseProgressThrottler) ActiveStreams() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	n := len(t.streams)
	t.mu.Unlock()
	return n
}

// PublishAdminProgressSSE emits a source-throttled (<= 10 Hz) admin-only progress
// SSE event, guaranteeing immediate delivery of the first and terminal frames.
func (s *Server) PublishAdminProgressSSE(ctx context.Context, streamKey, eventType string, payload any, terminal bool) bool {
	if s == nil || s.sse == nil || s.sse.isClosed() || s.progressThrottler == nil {
		return false
	}
	return s.progressThrottler.Emit(streamKey, eventType, payload, terminal, func(ev string, data any) {
		s.publishAdminSSEEvent(ctx, ev, data)
	})
}

func (s *Server) publishScanProgressEvent(evt scanner.ScanProgressEvent) {
	if s == nil || s.sse == nil || s.sse.isClosed() || evt.RunID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	libPub := evt.LibraryID
	if s.store != nil && evt.LibraryID != "" {
		libPub = s.publicLibraryID(ctx, evt.LibraryID)
	}
	payload := map[string]any{
		"runId":           evt.RunID,
		"libraryId":       libPub,
		"trigger":         evt.Trigger,
		"status":          evt.Status,
		"directoriesSeen": evt.Directories,
		"filesSeen":       evt.Files,
		"seriesSeen":      evt.Series,
		"booksSeen":       evt.Books,
		"terminal":        evt.Terminal,
	}
	s.PublishAdminProgressSSE(ctx, "scan:"+evt.RunID, "ScanProgress", payload, evt.Terminal)
}
