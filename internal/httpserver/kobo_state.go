package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

type koboBookmark struct {
	LastModified    time.Time       `json:"LastModified"`
	ProgressPercent *float64        `json:"ProgressPercent,omitempty"`
	ContentPercent  *float64        `json:"ContentSourceProgressPercent,omitempty"`
	Location        json.RawMessage `json:"Location,omitempty"`
}

type koboStatus struct {
	LastModified time.Time `json:"LastModified"`
	Status       string    `json:"Status"`
	TimesStarted int       `json:"TimesStartedReading"`
}

type koboReadingState struct {
	EntitlementID     string          `json:"EntitlementId"`
	Created           time.Time       `json:"Created"`
	LastModified      time.Time       `json:"LastModified"`
	PriorityTimestamp time.Time       `json:"PriorityTimestamp"`
	StatusInfo        koboStatus      `json:"StatusInfo"`
	CurrentBookmark   koboBookmark    `json:"CurrentBookmark"`
	Statistics        json.RawMessage `json:"Statistics,omitempty"`
}

func koboProgressHasPosition(progress database.BookReadProgress) bool {
	return progress.Completed || progress.Page != nil && *progress.Page > 0
}

func normalizeKoboStatisticsTimestamp(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	if lm, ok := obj["LastModified"].(string); ok && lm != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, lm); err == nil {
			obj["LastModified"] = koboTime(parsed)
			if encoded, err := json.Marshal(obj); err == nil {
				return encoded
			}
		}
	}
	return raw
}

func (s *Server) koboReadingState(i koboItem, progress database.BookReadProgress, pages []int) json.RawMessage {
	created, updated := i.created(), i.created()
	status := "ReadyToRead"
	percent, page := 0.0, 0
	var location json.RawMessage
	wireID := i.aliasID()
	if u := i.upload; u.ID != "" {
		var stored koboReadingState
		if u.LastReadAt > 0 {
			if json.Unmarshal([]byte(u.ReadingStateJSON), &stored) == nil && !stored.LastModified.IsZero() {
				stored.EntitlementID = wireID
				stored.LastModified = koboTime(stored.LastModified)
				if stored.Created.IsZero() {
					stored.Created = created
				} else {
					stored.Created = koboTime(stored.Created)
				}
				if stored.PriorityTimestamp.IsZero() {
					stored.PriorityTimestamp = stored.LastModified
				} else {
					stored.PriorityTimestamp = koboTime(stored.PriorityTimestamp)
				}
				if stored.StatusInfo.LastModified.IsZero() {
					stored.StatusInfo.LastModified = stored.LastModified
				} else {
					stored.StatusInfo.LastModified = koboTime(stored.StatusInfo.LastModified)
				}
				if stored.CurrentBookmark.LastModified.IsZero() {
					stored.CurrentBookmark.LastModified = stored.LastModified
				} else {
					stored.CurrentBookmark.LastModified = koboTime(stored.CurrentBookmark.LastModified)
				}
				stored.Statistics = normalizeKoboStatisticsTimestamp(stored.Statistics)
				raw, _ := json.Marshal(stored)
				return raw
			}
			updated, percent = koboTime(time.Unix(u.LastReadAt, 0)), u.ProgressPercent
			status = "Reading"
			if u.Completed {
				status = "Finished"
			}
		}
	} else if !progress.UpdatedAt.IsZero() {
		updated = koboTime(progress.UpdatedAt)
		if progress.Page != nil {
			page = *progress.Page
			status = "Reading"
		}
		total := i.book.PageCount
		isEPUB := archive.IsEPUB(i.book.Name)
		if !isEPUB && len(pages) > 0 {
			total = len(pages)
			// A source page with two halves resumes at the first half.
			index, _ := slices.BinarySearch(pages, page)
			page = min(index+1, total)
		}
		if total > 0 {
			percent = min(100, 100*float64(page)/float64(total))
		} else if isEPUB && !progress.Completed && page > 0 && page <= 100 {
			percent = float64(page)
		}
		if progress.Completed {
			status, percent = "Finished", 100
			page = max(page, total)
		}
		if !isEPUB && page > 0 {
			location, _ = json.Marshal(map[string]string{
				"Type": "KoboSpan", "Value": "kobo.1.1", "Source": fmt.Sprintf("OEBPS/page-%d.xhtml", page),
			})
		}
	}
	state := koboReadingState{
		EntitlementID: wireID, Created: created, LastModified: updated, PriorityTimestamp: updated,
		StatusInfo:      koboStatus{LastModified: updated, Status: status},
		CurrentBookmark: koboBookmark{LastModified: updated, ProgressPercent: &percent, ContentPercent: new(float64), Location: location},
	}
	if status != "ReadyToRead" {
		state.StatusInfo.TimesStarted = 1
	}
	state.Statistics, _ = json.Marshal(map[string]any{"LastModified": updated, "SpentReadingMinutes": 0, "RemainingTimeMinutes": 0})
	raw, _ := json.Marshal(state)
	return raw
}

func (s *Server) koboGetState(w http.ResponseWriter, r *http.Request) {
	i, err := s.koboLookup(r)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	var progress database.BookReadProgress
	var pages []int
	if i.book.ID != "" {
		progresses, err := s.store.KoboBookReadProgresses(r.Context(), []string{i.book.ID})
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		progress = progresses[i.book.ID]
		if koboProgressHasPosition(progress) {
			pages = s.kobo.CachedComicPageMap(r.Context(), i.book, koboDevice(r))
		}
	}
	writeJSON(w, 200, []json.RawMessage{s.koboReadingState(i, progress, pages)})
}

func (s *Server) koboPutState(w http.ResponseWriter, r *http.Request) {
	i, err := s.koboLookup(r)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	var request struct {
		koboReadingState
		ReadingStates []koboReadingState `json:"ReadingStates"`
	}
	// Kobo adds firmware-specific state fields. Preserve bookmark and statistics
	// payloads while accepting additional fields in the envelope.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, 400, "INVALID_KOBO_STATE", "Invalid Kobo reading state.")
		return
	}
	state := request.koboReadingState
	if len(request.ReadingStates) == 1 {
		state = request.ReadingStates[0]
	}
	percent := 0.0
	if state.CurrentBookmark.ProgressPercent != nil {
		percent = *state.CurrentBookmark.ProgressPercent
	}
	status := state.StatusInfo.Status
	state.LastModified = state.LastModified.UTC()
	validEntitlementID := state.EntitlementID == "" ||
		state.EntitlementID == i.aliasID() ||
		state.EntitlementID == i.legacyID() ||
		state.EntitlementID == i.rawID()
	if len(request.ReadingStates) > 1 || !validEntitlementID ||
		state.LastModified.Unix() <= 0 || percent < 0 ||
		(status != "ReadyToRead" && status != "Reading" && status != "Finished") {
		writeError(w, 400, "INVALID_KOBO_STATE", "Invalid Kobo reading state.")
		return
	}
	if status == "Finished" || percent >= 100 {
		percent = 100
	}
	if status == "ReadyToRead" {
		percent = 0
	}
	wireID := i.aliasID()
	state.EntitlementID = wireID
	if state.Created.IsZero() {
		state.Created = i.created()
	}
	if state.PriorityTimestamp.IsZero() {
		state.PriorityTimestamp = state.LastModified
	}
	if state.StatusInfo.LastModified.IsZero() {
		state.StatusInfo.LastModified = state.LastModified
	}
	if state.CurrentBookmark.LastModified.IsZero() {
		state.CurrentBookmark.LastModified = state.LastModified
	}
	ctx := r.Context()
	if i.upload.ID != "" {
		state.CurrentBookmark.ProgressPercent = &percent
		err = s.updateKoboUploadState(ctx, koboDevice(r).ID, i.upload.ID, state, percent)
	} else {
		var updated, finished bool
		device := koboDevice(r)
		updated, finished, err = s.updateKoboComicState(ctx, i.book, device, state, percent)
		if err == nil && updated {
			userID := database.UserIDFromContext(ctx)
			s.sse.PublishForUser(userID, "ReadProgressChanged", map[string]any{"bookId": i.book.PublicID(), "userId": userID})
			if finished {
				s.notifyBangumiTracker(ctx, i.book.SeriesID)
				s.triggerKoboAutoPreconvertForDevice(device.UserID, device.ID)
			}
		}
	}
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	success := map[string]string{"Result": "Success"}
	writeJSON(w, 200, map[string]any{"RequestResult": "Success", "UpdateResults": []any{map[string]any{
		"EntitlementId": wireID, "CurrentBookmarkResult": success, "StatusInfoResult": success,
		"StatisticsResult": map[string]string{"Result": "Ignored"},
	}}})
}

func koboLocationPage(raw json.RawMessage) int {
	var location struct{ Source, Value string }
	if json.Unmarshal(raw, &location) != nil {
		_ = json.Unmarshal(raw, &location.Value)
	}
	for _, value := range []string{location.Source, location.Value} {
		filename, _, _ := strings.Cut(value, "#")
		if stem, ok := strings.CutPrefix(strings.TrimSuffix(path.Base(filename), ".xhtml"), "page-"); ok {
			if n, err := strconv.Atoi(stem); err == nil && n > 0 {
				return n
			}
		}
	}
	n, _ := strconv.Atoi(location.Value)
	return n
}

func (s *Server) updateKoboComicState(ctx context.Context, book database.Book, device database.KoboDevice, state koboReadingState, percent float64) (bool, bool, error) {
	status, stamp := state.StatusInfo.Status, state.LastModified.Format(time.RFC3339Nano)
	page := koboLocationPage(state.CurrentBookmark.Location)
	completed := status == "Finished" || percent >= 100
	total := book.PageCount
	if status != "ReadyToRead" {
		if archive.IsEPUB(book.Name) {
			if total > 0 {
				if page >= 1 && page <= total {
					completed = completed || page == total
				} else if state.CurrentBookmark.ProgressPercent != nil {
					page = int(math.Round(percent * float64(total) / 100))
				}
				page = min(max(1, page), total)
			} else if !completed && state.CurrentBookmark.ProgressPercent != nil && percent > 0 {
				// Cold or reflow EPUB with unknown page count: safely persist rounded percentage (1..99).
				page = min(99, max(1, int(math.Round(percent))))
			} else if !completed {
				page = 0
			}
		} else {
			pages := s.kobo.CachedComicPageMap(ctx, book, device)
			switch {
			case len(pages) > 0:
				total = pages[len(pages)-1]
				if page >= 1 && page <= len(pages) {
					completed = completed || page == len(pages)
					page = pages[page-1]
				} else if state.CurrentBookmark.ProgressPercent != nil {
					generated := int(math.Round(percent * float64(len(pages)) / 100))
					page = pages[max(1, generated)-1]
				} else {
					page = 0
				}
			case kobo.ComicSplitsSpreads(device):
				// Without a generated map, the reported percentage is the safer estimate.
				if state.CurrentBookmark.ProgressPercent != nil && total > 0 {
					page = int(math.Round(percent * float64(total) / 100))
				}
			default:
				completed = completed || total > 0 && page == total
				if state.CurrentBookmark.ProgressPercent != nil && (page <= 0 || page > total) && total > 0 {
					page = int(math.Round(percent * float64(total) / 100))
				}
			}
			if total > 0 {
				page = min(max(1, page), total)
			}
		}
	}
	var pageValue, completedAt any
	if completed {
		completedAt = stamp
		page = max(page, total)
	}
	if page > 0 {
		pageValue = page
	}
	var applied, becameCompleted bool
	err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
		// Compare RFC3339 instants in Go to retain nanosecond precision and honor resets.
		rows, err := tx.QueryContext(ctx, `
WITH targets AS (
 SELECT id,series_id FROM books WHERE id=?
 UNION
 SELECT b.id,b.series_id FROM union_book_sources u JOIN books b ON b.id=u.source_book_id WHERE u.union_book_id=?
)
SELECT t.id,t.series_id,p.updated_at,COALESCE(p.completed,0),d.deleted_at
FROM targets t LEFT JOIN book_read_progress p ON p.book_id=t.id AND p.user_id=?
LEFT JOIN book_read_progress_tombstones d ON d.book_id=t.id AND d.user_id=?`,
			book.ID, book.ID, database.UserIDFromContext(ctx), database.UserIDFromContext(ctx))
		if err != nil {
			return err
		}
		defer rows.Close()
		type target struct {
			id, series       string
			updated, deleted sql.NullString
			completed        bool
		}
		var targets []target
		for rows.Next() {
			var t target
			if err := rows.Scan(&t.id, &t.series, &t.updated, &t.completed, &t.deleted); err != nil {
				return err
			}
			if t.id == book.ID {
				targets = append([]target{t}, targets...)
			} else {
				targets = append(targets, t)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(targets) == 0 || targets[0].id != book.ID {
			return sql.ErrNoRows
		}

		userID := database.UserIDFromContext(ctx)
		for index, t := range targets {
			updated, _ := time.Parse(time.RFC3339Nano, t.updated.String)
			deleted, _ := time.Parse(time.RFC3339Nano, t.deleted.String)
			if !state.LastModified.After(updated) || !state.LastModified.After(deleted) {
				if index == 0 {
					return nil
				}
				continue
			}
			if status == "ReadyToRead" {
				if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at) VALUES(?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET series_id=excluded.series_id,deleted_at=excluded.deleted_at`,
					userID, t.id, t.series, stamp); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress WHERE user_id=? AND book_id=?`, userID, t.id); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET series_id=excluded.series_id,completed=excluded.completed,
 page=excluded.page,read_date=excluded.read_date,completed_at=excluded.completed_at,updated_at=excluded.updated_at`,
				userID, t.id, t.series, completed, pageValue, stamp, completedAt, stamp); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`, userID, t.id); err != nil {
				return err
			}
		}
		applied = true
		becameCompleted = completed && !targets[0].completed
		return nil
	})
	if err != nil {
		return false, false, err
	}
	return applied, becameCompleted, nil
}

func (s *Server) updateKoboUploadState(ctx context.Context, deviceID, id string, state koboReadingState, percent float64) error {
	return s.store.WithTx(ctx, func(tx *sql.Tx) error {
		userID := database.UserIDFromContext(ctx)
		var lastRead int64
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT last_read_at,reading_state_json FROM kobo_uploads
WHERE user_id=? AND id=? AND deleted_at=0 AND (target_device_id='' OR target_device_id=?)`, userID, id, deviceID).Scan(&lastRead, &raw)
		if err != nil {
			return err
		}
		last := time.Unix(lastRead, 0)
		var old koboReadingState
		if json.Unmarshal([]byte(raw), &old) == nil && old.LastModified.Unix() == lastRead {
			last = old.LastModified
		}
		if !state.LastModified.After(last) {
			return nil
		}
		data, err := json.Marshal(state)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE kobo_uploads SET progress_percent=?,completed=?,reading_state_json=?,last_read_at=?,updated_at=?
WHERE user_id=? AND id=?`, percent, state.StatusInfo.Status == "Finished", string(data), state.LastModified.Unix(), time.Now().Unix(), userID, id)
		return err
	})
}

func (s *Server) writeKoboItemError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	s.writeDBError(w, r, err)
}
