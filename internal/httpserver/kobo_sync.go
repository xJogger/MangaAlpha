package httpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	koboSyncPageSize     = 100
	koboSyncTokenVersion = 2
)

// Each committed page retains its change IDs for a retry of the previous cursor.
type koboSyncPoint struct {
	Cursor            string                     `json:"cursor"`
	Previous          string                     `json:"previous,omitempty"`
	PreviousRawSHA256 string                     `json:"previousRawSha256,omitempty"`
	LegacyRemovals    []database.KoboEntitlement `json:"legacyRemovals,omitempty"`
	Page              []database.KoboEntitlement `json:"page,omitempty"`
	StateOnly         map[string]bool            `json:"stateOnly,omitempty"`
	More              bool                       `json:"more,omitempty"`
	SentAt            *time.Time                 `json:"sentAt,omitempty"`
}

func koboCursor(cursor string) string {
	raw, _ := json.Marshal(struct {
		Version int    `json:"v"`
		Cursor  string `json:"cursor"`
	}{Version: koboSyncTokenVersion, Cursor: cursor})
	return base64.StdEncoding.EncodeToString(raw)
}

func parseKoboSyncToken(raw string) (cursor string, isEmpty bool, degradeReason string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true, ""
	}
	jsonCursor, ok := decodeKoboCursor(raw)
	if !ok {
		return "", false, "malformed_token"
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jsonCursor), &obj); err != nil {
		return "", false, "malformed_token"
	}
	if len(obj) == 0 {
		return "", true, ""
	}
	if _, hasVersion := obj["version"]; hasVersion {
		return "", false, "foreign_token"
	}
	if rawVer, hasV := obj["v"]; hasV {
		var ver int
		if err := json.Unmarshal(rawVer, &ver); err != nil || (ver != 1 && ver != koboSyncTokenVersion) {
			return "", false, "version_mismatch"
		}
	}
	for key := range obj {
		if key != "cursor" && key != "v" {
			return "", false, "foreign_token"
		}
	}
	rawCursor, hasCursor := obj["cursor"]
	if !hasCursor {
		return "", false, "foreign_token"
	}
	if err := json.Unmarshal(rawCursor, &cursor); err != nil || strings.TrimSpace(cursor) == "" {
		return "", false, "foreign_token"
	}
	return cursor, false, ""
}

func (s *Server) recordKoboSyncDegrade(deviceID, reason string) {
	if rec := s.diagnosticsRecorder(); rec != nil {
		rec.Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "kobo",
			Stage:     "kobo_sync",
			Action:    "degrade_full_sync",
			Detail:    "Degraded incompatible or stale x-kobo-synctoken to full sync.",
			Meta: map[string]any{
				"deviceId": deviceID,
				"reason":   reason,
			},
		})
	}
	if s.logger != nil {
		s.logger.Debug("Kobo sync token degraded to full sync", "deviceId", deviceID, "reason", reason)
	}
}

func (s *Server) koboSync(w http.ResponseWriter, r *http.Request) {
	rawSyncHeader := strings.TrimSpace(r.Header.Get("x-kobo-synctoken"))
	var rawHeaderHash string
	if rawSyncHeader != "" {
		sum := sha256.Sum256([]byte(rawSyncHeader))
		rawHeaderHash = hex.EncodeToString(sum[:])
	}
	receivedCursor, isEmptyToken, degradeReason := parseKoboSyncToken(rawSyncHeader)

	ctx := r.Context()
	device := koboDevice(r)
	plan, err := s.kobo.PlanSync(ctx, device.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	var current koboSyncPoint
	_ = json.Unmarshal([]byte(plan.PreviousPoint), &current)

	degraded := degradeReason != ""
	var replay bool
	var full bool
	if current.Cursor != "" && rawHeaderHash != "" && rawHeaderHash == current.PreviousRawSHA256 {
		replay = true
		degraded = false
		full = false
	} else if !degraded {
		if isEmptyToken {
			if current.Cursor != "" && current.Previous == "" && current.PreviousRawSHA256 == "" {
				replay = true
			} else {
				full = true
			}
		} else {
			if current.Cursor != "" && receivedCursor == current.Previous {
				replay = true
			} else if current.Cursor != "" && receivedCursor == current.Cursor {
				full = false
			} else {
				degraded = true
				degradeReason = "unknown_sync_point"
				full = true
			}
		}
	} else {
		full = true
	}
	if degraded {
		s.recordKoboSyncDegrade(device.ID, degradeReason)
	}

	items := make(map[string]koboItem, len(plan.Books)+len(plan.Uploads))
	for _, book := range plan.Books {
		i := koboItem{book: book}
		items[i.legacyID()] = i
	}
	for _, upload := range plan.Uploads {
		i := koboItem{upload: upload}
		items[i.legacyID()] = i
	}

	now := koboTime(time.Now())
	next := current
	more := current.More || len(plan.Changes) > 0
	var pendingRemovals []string
	var commitChanges []database.KoboEntitlement
	resetExisting := full
	upgradeToV2 := false

	if !replay {
		previous := current.Cursor
		if full || degraded || isEmptyToken {
			previous = ""
		}

		if plan.IDFormatVersion < database.KoboDeviceFormatVersionV2 {
			// Legacy v1 device migration: tombstone any old non-removed v1 items
			// using their original wire IDs ("comic:<id>" / "upload:<id>"), then
			// emit fresh v2 aliasID entitlements and upgrade id_format_version to 2.
			var legacyTombstones []database.KoboEntitlement
			for _, e := range plan.Previous {
				if !e.IsRemoved {
					removed := e
					removed.IsRemoved = true
					legacyTombstones = append(legacyTombstones, removed)
				}
			}
			switch {
			case len(legacyTombstones) == 0:
				upgradeToV2 = true
				resetExisting = true
				cs := plan.Active
				more = len(cs) > koboSyncPageSize
				if more {
					cs = cs[:koboSyncPageSize]
				}
				next = koboSyncPoint{
					Cursor:            rand.Text(),
					Previous:          previous,
					PreviousRawSHA256: rawHeaderHash,
					Page:              cs,
					More:              more,
					StateOnly:         make(map[string]bool),
					SentAt:            &now,
				}
				commitChanges = next.Page
			case len(legacyTombstones) > koboSyncPageSize:
				upgradeToV2 = false
				resetExisting = false
				legacyPage := legacyTombstones[:koboSyncPageSize]
				more = true
				next = koboSyncPoint{
					Cursor:            rand.Text(),
					Previous:          previous,
					PreviousRawSHA256: rawHeaderHash,
					LegacyRemovals:    legacyPage,
					More:              true,
					StateOnly:         make(map[string]bool),
					SentAt:            &now,
				}
				commitChanges = legacyPage
			default:
				upgradeToV2 = true
				resetExisting = true
				rem := koboSyncPageSize - len(legacyTombstones)
				cs := plan.Active
				more = len(cs) > rem
				if more {
					cs = cs[:rem]
				}
				next = koboSyncPoint{
					Cursor:            rand.Text(),
					Previous:          previous,
					PreviousRawSHA256: rawHeaderHash,
					LegacyRemovals:    legacyTombstones,
					Page:              cs,
					More:              more,
					StateOnly:         make(map[string]bool),
					SentAt:            &now,
				}
				commitChanges = next.Page
			}
		} else {
			cs := plan.Changes
			if full {
				// Active and removed items are disjoint and each list contains unique IDs.
				var removals []database.KoboEntitlement
				for _, change := range plan.Changes {
					if change.IsRemoved {
						removals = append(removals, change)
					}
				}
				if len(removals) > koboSyncPageSize {
					for _, change := range removals[koboSyncPageSize:] {
						pendingRemovals = append(pendingRemovals, change.ItemType+":"+change.ItemID)
					}
				}
				cs = append(removals, plan.Active...)
			}
			more = len(cs) > koboSyncPageSize
			if more {
				cs = cs[:koboSyncPageSize]
			}
			next = koboSyncPoint{
				Cursor:            rand.Text(),
				Previous:          previous,
				PreviousRawSHA256: rawHeaderHash,
				Page:              cs,
				More:              more,
				StateOnly:         make(map[string]bool),
				SentAt:            &now,
			}
			if !full {
				for _, c := range cs {
					key := c.ItemType + ":" + c.ItemID
					if plan.StateOnly[key] {
						next.StateOnly[key] = true
					}
				}
			}
			commitChanges = next.Page
		}
	}

	base := s.koboEndpoint(r)
	sentAt := now
	if next.SentAt != nil {
		sentAt = koboTime(*next.SentAt)
	}
	var positionedBooks []database.Book
	for _, c := range next.Page {
		i := items[c.ItemType+":"+c.ItemID]
		if !c.IsRemoved && i.book.ID != "" && koboProgressHasPosition(plan.Progress[i.book.ID]) {
			positionedBooks = append(positionedBooks, i.book)
		}
	}
	pageMaps := s.kobo.CachedComicPageMaps(ctx, positionedBooks, device, !replay)
	results := make([]any, 0, len(next.LegacyRemovals)+len(next.Page))
	for _, c := range next.LegacyRemovals {
		legacyID := c.ItemType + ":" + c.ItemID
		results = append(results, map[string]any{"ChangedEntitlement": map[string]any{
			"BookEntitlement": koboEntitlement(legacyID, sentAt, sentAt, true),
			"BookMetadata": map[string]any{
				"Title": legacyID, "RevisionId": legacyID, "EntitlementId": legacyID,
				"CrossRevisionId": legacyID, "WorkId": legacyID,
			},
		}})
	}
	for _, c := range next.Page {
		key := c.ItemType + ":" + c.ItemID
		wireID := database.KoboAliasID(c.ItemType, c.ItemID)
		i, active := items[key]
		if c.IsRemoved || !active {
			results = append(results, map[string]any{"ChangedEntitlement": map[string]any{
				"BookEntitlement": koboEntitlement(wireID, sentAt, sentAt, true),
				"BookMetadata": map[string]any{
					"Title": wireID, "RevisionId": wireID, "EntitlementId": wireID,
					"CrossRevisionId": wireID, "WorkId": wireID,
				},
			}})
			continue
		}
		progress := plan.Progress[i.book.ID]
		if next.StateOnly[key] {
			results = append(results, map[string]any{"ChangedReadingState": map[string]any{
				"ReadingState": s.koboReadingState(i, progress, pageMaps[i.book.ID]),
			}})
			continue
		}
		var seriesMeta database.KoboSeriesMeta
		if i.upload.ID == "" && i.book.SeriesID != "" {
			seriesMeta = plan.SeriesMeta[i.book.SeriesID]
		}
		results = append(results, map[string]any{"NewEntitlement": map[string]any{
			"BookEntitlement": koboEntitlement(wireID, i.created(), i.modified(), false),
			"BookMetadata":    s.koboItemMetadata(i, base, device, seriesMeta),
			"ReadingState":    s.koboReadingState(i, progress, pageMaps[i.book.ID]),
		}})
	}
	if !replay {
		encoded, err := json.Marshal(next)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		newFormatVersion := 0
		if upgradeToV2 {
			newFormatVersion = database.KoboDeviceFormatVersionV2
		}
		err = s.store.CommitKoboSyncWithFormatVersion(ctx, device.ID, plan.PreviousPoint, string(encoded), now.Unix(), commitChanges, resetExisting, newFormatVersion, pendingRemovals...)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusConflict, "KOBO_SYNC_CONFLICT", "Another request updated this device's sync.")
			return
		}
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	w.Header().Set("x-kobo-synctoken", koboCursor(next.Cursor))
	if more {
		w.Header().Set("x-kobo-sync", "continue")
	}
	writeJSON(w, 200, results)
}

func (i koboItem) created() time.Time {
	if i.upload.ID != "" {
		return koboTime(time.Unix(i.upload.CreatedAt, 0))
	}
	return koboTime(i.book.CreatedAt)
}

func koboEntitlement(id string, created, modified time.Time, removed bool) map[string]any {
	created = koboTime(created)
	modified = koboTime(modified)
	return map[string]any{
		"Id": id, "CrossRevisionId": id, "RevisionId": id, "IsRemoved": removed, "Created": created,
		"LastModified": modified, "Accessibility": "Full", "Status": "Active", "OriginCategory": "Imported",
		"IsHiddenFromArchive": false, "IsLocked": false, "ActivePeriod": map[string]any{"From": created},
	}
}
