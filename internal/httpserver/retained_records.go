// Retained user records HTTP handlers enforce admin-only global vault controls
// and per-user progress-only recovery with library/NSFW isolation for non-admin accounts.
// INVARIANT(§2.8, §5.14)

package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func parseDeleteLibraryRetainOption(w http.ResponseWriter, r *http.Request) (bool, error) {
	for _, key := range []string{"retain_user_records", "retainUserRecords"} {
		if raw := strings.TrimSpace(r.URL.Query().Get(key)); raw != "" {
			v, err := strconv.ParseBool(raw)
			if err != nil {
				return false, errors.New("retain_user_records must be a boolean")
			}
			return v, nil
		}
	}
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		if err != nil {
			return false, err
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			var body struct {
				RetainSnake *bool `json:"retain_user_records"`
				RetainCamel *bool `json:"retainUserRecords"`
			}
			if err := json.Unmarshal(trimmed, &body); err != nil {
				return false, errors.New("invalid request body")
			}
			if body.RetainSnake != nil {
				return *body.RetainSnake, nil
			}
			if body.RetainCamel != nil {
				return *body.RetainCamel, nil
			}
		}
	}
	return true, nil
}

func publicTargetID(internalID, shortID string) string {
	if shortID != "" {
		return shortID
	}
	return internalID
}

func (s *Server) listRetainedRecordsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	size, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("size")))
	if page < 0 {
		page = 0
	}
	if size <= 0 {
		size = 20
	}
	if size > 100 {
		size = 100
	}
	if page > math.MaxInt/size {
		page = math.MaxInt / size
	}

	res, err := s.store.ListRetainedRecords(ctx, q, page, size)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	items := make([]map[string]any, 0, len(res.Items))
	for _, item := range res.Items {
		rec := item.Record
		dto := map[string]any{
			"id":                 rec.ID,
			"recordKind":         rec.RecordKind,
			"origLibraryId":      rec.OrigLibraryID,
			"origLibraryName":    rec.OrigLibraryName,
			"origName":           rec.OrigName,
			"origFileName":       rec.OrigFileName,
			"fileSize":           rec.FileSize,
			"bgmSubjectId":       rec.BgmSubjectID,
			"extSourceId":        rec.ExtSourceID,
			"extEntryId":         rec.ExtEntryID,
			"hasProgress":        rec.HasProgress,
			"hasManualMeta":      rec.HasManualMeta,
			"hasCustomCover":     item.HasCustomCover,
			"hasCollections":     rec.HasCollections,
			"progressUserCount":  item.ProgressUserCount,
			"collectionCount":    item.CollectionCount,
			"readListCount":      item.ReadListCount,
			"matchedSeriesId":    "",
			"matchedBookId":      "",
			"matchedLibraryName": "",
			"deletedAt":          rec.DeletedAt,
			"updatedAt":          rec.UpdatedAt,
		}
		if item.MatchedTarget != nil {
			t := item.MatchedTarget
			pubSeries := publicTargetID(t.SeriesID, t.SeriesShort)
			pubBook := publicTargetID(t.BookID, t.BookShort)
			pubID := publicTargetID(t.ID, t.ShortID)
			dto["matchedSeriesId"] = pubSeries
			dto["matchedBookId"] = pubBook
			dto["matchedLibraryName"] = t.LibraryName
			dto["matchedTarget"] = map[string]any{
				"kind":        t.Kind,
				"id":          pubID,
				"seriesId":    pubSeries,
				"bookId":      pubBook,
				"name":        t.Name,
				"libraryName": t.LibraryName,
				"matchReason": t.MatchReason,
			}
		}
		items = append(items, dto)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"items":              items,
		"total":              res.Total,
		"page":               page,
		"size":               size,
		"matchedCount":       res.MatchedCount,
		"matchedCountApprox": res.MatchedCountApprox,
	})
}

func (s *Server) restoreMatchedRetainedRecordsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	res, err := s.store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	outResults := make([]map[string]any, 0, len(res.Results))
	for _, item := range res.Results {
		outResults = append(outResults, s.publicRetainedRestoreDTO(ctx, item))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"restoredCount": res.RestoredCount,
		"skippedCount":  res.SkippedCount,
		"results":       outResults,
	})
}

func (s *Server) restoreRetainedRecordHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	recordID := strings.TrimSpace(chi.URLParam(r, "recordID"))
	var req struct {
		TargetID string `json:"targetId"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		if err != nil {
			if writeMaxBytesError(w, err) {
				return
			}
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "Invalid request body.")
			return
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
			if err := json.Unmarshal(trimmed, &req); err != nil {
				writeError(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload.")
				return
			}
		}
	}
	res, err := s.store.RestoreRetainedRecord(ctx, recordID, strings.TrimSpace(req.TargetID))
	if err != nil {
		switch {
		case errors.Is(err, database.ErrRetainedRecordNotFound):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Retained user record not found.")
		case errors.Is(err, database.ErrRetainedNoTarget):
			writeError(w, http.StatusNotFound, "NO_MATCHED_TARGET", "No matching live series or book found.")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, s.publicRetainedRestoreDTO(ctx, res))
}

func (s *Server) deleteRetainedRecordHandler(w http.ResponseWriter, r *http.Request) {
	recordID := strings.TrimSpace(chi.URLParam(r, "recordID"))
	if err := s.store.DeleteRetainedRecord(r.Context(), recordID); err != nil {
		if errors.Is(err, database.ErrRetainedRecordNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Retained user record not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) clearRetainedRecordsHandler(w http.ResponseWriter, r *http.Request) {
	deleted, err := s.store.ClearRetainedRecords(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"cleared":      true,
		"deletedCount": deleted,
	})
}

func (s *Server) publicRetainedRestoreDTO(ctx context.Context, res database.RetainedRestoreResult) map[string]any {
	pubSeries := s.publicSeriesID(ctx, res.TargetSeriesID)
	pubBook := s.publicBookID(ctx, res.TargetBookID)
	pubTarget := pubSeries
	if res.RecordKind == database.RetainedKindBook {
		pubTarget = pubBook
	}
	return map[string]any{
		"id":                  res.RecordID,
		"recordKind":          res.RecordKind,
		"restored":            res.Restored,
		"consumed":            res.Consumed,
		"targetId":            pubTarget,
		"targetSeriesId":      pubSeries,
		"targetBookId":        pubBook,
		"metaRestored":        res.MetaRestored,
		"coverRestored":       res.CoverRestored,
		"progressRestored":    res.ProgressRestored,
		"collectionsRestored": res.CollectionsRestored,
		"readListsRestored":   res.ReadListsRestored,
	}
}

// buildRetainedMatchesResponse enforces strict 2A isolation:
//   - Admin sees full retained summaries (meta/cover/progress user counts/collections/readlists).
//   - Non-admin users ONLY see minimal entries for their own reading progress (zero metadata,
//     zero original library names/paths, zero other users' progress, zero collections/readlists).
func (s *Server) buildRetainedMatchesResponse(principal authPrincipal, matches []database.RetainedEntityMatch) map[string]any {
	if !principal.IsAdmin {
		ownRecords := make([]map[string]any, 0)
		for _, m := range matches {
			if m.Record.RecordKind != database.RetainedKindBook {
				continue
			}
			for _, p := range m.Payload.Progress {
				if p.UserID != principal.UserID {
					continue
				}
				pageVal := 0
				if p.Page != nil {
					pageVal = *p.Page
				}
				ownRecords = append(ownRecords, map[string]any{
					"id":             m.Record.ID,
					"recordKind":     database.RetainedKindBook,
					"origName":       m.Record.OrigName,
					"targetBookId":   publicTargetID(m.TargetBookID, m.TargetBookShort),
					"targetBookName": m.TargetBookName,
					"page":           pageVal,
					"completed":      p.Completed,
					"updatedAt":      p.UpdatedAt,
				})
				break
			}
		}
		return map[string]any{
			"isAdmin":               false,
			"canRestore":            false,
			"canRestoreOwnProgress": len(ownRecords) > 0,
			"records":               ownRecords,
		}
	}

	records := make([]map[string]any, 0, len(matches))
	seriesCount := 0
	bookCount := 0
	progressUsers := make(map[string]struct{})
	hasManualMeta := false
	hasCustomCover := false
	collectionCount := 0
	readListCount := 0
	for _, m := range matches {
		if m.Record.RecordKind == database.RetainedKindSeries {
			seriesCount++
		} else {
			bookCount++
		}
		if m.Record.HasManualMeta {
			hasManualMeta = true
		}
		if m.HasCustomCover {
			hasCustomCover = true
		}
		collectionCount += m.CollectionCount
		readListCount += m.ReadListCount
		for _, p := range m.Payload.Progress {
			if p.UserID != "" {
				progressUsers[p.UserID] = struct{}{}
			}
		}
		records = append(records, map[string]any{
			"id":                m.Record.ID,
			"recordKind":        m.Record.RecordKind,
			"origName":          m.Record.OrigName,
			"origFileName":      m.Record.OrigFileName,
			"origLibraryName":   m.Record.OrigLibraryName,
			"targetSeriesId":    publicTargetID(m.TargetSeriesID, m.TargetSeriesShort),
			"targetBookId":      publicTargetID(m.TargetBookID, m.TargetBookShort),
			"targetBookName":    m.TargetBookName,
			"hasProgress":       m.Record.HasProgress,
			"hasManualMeta":     m.Record.HasManualMeta,
			"hasCustomCover":    m.HasCustomCover,
			"hasCollections":    m.Record.HasCollections,
			"progressUserCount": m.ProgressUserCount,
			"collectionCount":   m.CollectionCount,
			"readListCount":     m.ReadListCount,
			"matchReason":       m.MatchReason,
			"deletedAt":         m.Record.DeletedAt,
		})
	}
	return map[string]any{
		"isAdmin":               true,
		"canRestore":            len(records) > 0,
		"canRestoreOwnProgress": false,
		"seriesRecordsCount":    seriesCount,
		"bookRecordsCount":      bookCount,
		"progressUserCount":     len(progressUsers),
		"hasManualMeta":         hasManualMeta,
		"hasCustomCover":        hasCustomCover,
		"collectionCount":       collectionCount,
		"readListCount":         readListCount,
		"records":               records,
	}
}

func parseOptionalRecordIDs(w http.ResponseWriter, r *http.Request) ([]string, error) {
	if r.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var req struct {
		RecordIDs []string `json:"recordIds"`
	}
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return nil, err
	}
	return req.RecordIDs, nil
}

func (s *Server) writeDetailRetainedRestoreResponse(w http.ResponseWriter, ctx context.Context, principal authPrincipal, res database.RetainedBatchRestoreResult) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !principal.IsAdmin {
		progCount := 0
		for _, item := range res.Results {
			progCount += item.ProgressRestored
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"restoredCount":    res.RestoredCount,
			"progressRestored": progCount,
		})
		return
	}
	outResults := make([]map[string]any, 0, len(res.Results))
	for _, item := range res.Results {
		outResults = append(outResults, s.publicRetainedRestoreDTO(ctx, item))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"restoredCount": res.RestoredCount,
		"results":       outResults,
	})
}

func (s *Server) getSeriesRetainedMatchesHandler(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.currentPrincipal(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return
	}
	ctx := r.Context()
	// SeriesByID enforces TSID normalization, UserScope library allowlist, hidden-library & NSFW fail-closed isolation.
	series, err := s.store.SeriesByID(ctx, chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	matches, err := s.store.MatchRetainedForSeries(ctx, series)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, s.buildRetainedMatchesResponse(principal, matches))
}

func (s *Server) postSeriesRetainedRestoreHandler(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.currentPrincipal(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return
	}
	ctx := r.Context()
	series, err := s.store.SeriesByID(ctx, chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	recordIDs, err := parseOptionalRecordIDs(w, r)
	if err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload.")
		return
	}
	matches, err := s.store.MatchRetainedForSeries(ctx, series)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	res, err := s.store.RestoreRetainedRecordsForUser(ctx, principal.UserID, principal.IsAdmin, matches, recordIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.writeDetailRetainedRestoreResponse(w, ctx, principal, res)
}

func (s *Server) getBookRetainedMatchesHandler(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.currentPrincipal(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return
	}
	ctx := r.Context()
	// BookByID enforces TSID normalization, UserScope library allowlist, hidden-library & NSFW fail-closed isolation.
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	matches, err := s.store.MatchRetainedForBook(ctx, book)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, s.buildRetainedMatchesResponse(principal, matches))
}

func (s *Server) postBookRetainedRestoreHandler(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.currentPrincipal(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return
	}
	ctx := r.Context()
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	recordIDs, err := parseOptionalRecordIDs(w, r)
	if err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload.")
		return
	}
	matches, err := s.store.MatchRetainedForBook(ctx, book)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	res, err := s.store.RestoreRetainedRecordsForUser(ctx, principal.UserID, principal.IsAdmin, matches, recordIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.writeDetailRetainedRestoreResponse(w, ctx, principal, res)
}
