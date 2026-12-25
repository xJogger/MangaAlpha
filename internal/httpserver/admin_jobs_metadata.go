// Admin scan/cover/maintenance job handlers, rich series/book detail endpoints, and Bangumi
// proxy/tracker/scraping routes enforce outbound timeout budgets and zero-implicit-unpacking.
// INVARIANT(§3.4)

package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/updater"
)

func (s *Server) listScans(w http.ResponseWriter, r *http.Request) {
	runs, err := s.scanner.Runs(r.Context(), intQuery(r, "limit", 50))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, s.publicScanRuns(r.Context(), runs))
}

func (s *Server) startScan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		LibraryID  string   `json:"libraryId"`
		LibraryIDs []string `json:"libraryIds"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	ctx := r.Context()
	if request.LibraryIDs != nil {
		if request.LibraryID != "" {
			writeError(w, 400, "INVALID_SCAN_SELECTION", "Provide either libraryId or libraryIds.")
			return
		}
		resolvedIDs, err := s.store.ResolveLibraryIDs(ctx, request.LibraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		runs, alreadyQueued, failed := s.scanner.StartLibraries(ctx, resolvedIDs, "manual")
		writeJSON(w, 202, map[string]any{
			"started": len(runs), "alreadyQueued": alreadyQueued, "failed": failed,
		})
		return
	}
	if request.LibraryID == "" {
		runs, err := s.scanner.StartAll(ctx, "manual")
		if err != nil {
			writeError(w, 409, "SCAN_START_FAILED", err.Error())
			return
		}
		writeJSON(w, 202, s.publicScanRuns(ctx, runs))
		return
	}
	internalLibID := s.resolveLibraryIDOrRaw(ctx, request.LibraryID)
	run, err := s.scanner.StartLibrary(ctx, internalLibID, "manual")
	if err != nil {
		if errors.Is(err, scanner.ErrUnionLibraryNotScannable) {
			writeError(w, 400, "UNION_NOT_SCANNABLE", err.Error())
			return
		}
		writeError(w, 409, "SCAN_START_FAILED", err.Error())
		return
	}
	writeJSON(w, 202, s.publicScanRun(ctx, run))
}

func (s *Server) cancelScan(w http.ResponseWriter, r *http.Request) {
	if err := s.scanner.Cancel(r.Context(), chi.URLParam(r, "runID")); err != nil {
		writeError(w, 404, "NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listCoverJobs(w http.ResponseWriter, r *http.Request) {
	runs, err := s.covers.Runs(r.Context(), intQuery(r, "limit", 50))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, s.publicCoverRuns(r.Context(), runs))
}

func (s *Server) startCoverJob(w http.ResponseWriter, r *http.Request) {
	var request struct {
		LibraryID      string `json:"libraryId"`
		All            bool   `json:"all"`
		Limit          int    `json:"limit"`
		MissingUnbound bool   `json:"missingUnbound"`
		IncludeMatched bool   `json:"includeMatched"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	request.LibraryID = strings.TrimSpace(request.LibraryID)
	if request.LibraryID == "" {
		writeError(w, 400, "INVALID_LIBRARY", "libraryId is required")
		return
	}
	ctx := r.Context()
	internalLibID, err := s.store.ResolveLibraryID(ctx, request.LibraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	run, err := s.covers.StartWithOptions(ctx, internalLibID, thumbnail.BatchOptions{
		All:            request.All,
		Limit:          request.Limit,
		MissingUnbound: request.MissingUnbound,
		IncludeMatched: request.IncludeMatched,
	})
	if err != nil {
		status := http.StatusConflict
		code := "COVER_JOB_START_FAILED"
		if errors.Is(err, sql.ErrNoRows) {
			status, code = http.StatusNotFound, "NOT_FOUND"
		} else if !errors.Is(err, thumbnail.ErrBatchAlreadyQueued) &&
			strings.Contains(err.Error(), "limit") {
			status, code = http.StatusBadRequest, "INVALID_LIMIT"
		}
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.publicCoverRun(ctx, run))
}

func (s *Server) cancelCoverJob(w http.ResponseWriter, r *http.Request) {
	if err := s.covers.Cancel(r.Context(), chi.URLParam(r, "runID")); err != nil {
		writeError(w, 404, "NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listMaintenanceJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetType := strings.TrimSpace(r.URL.Query().Get("targetType"))
	targetID := strings.TrimSpace(r.URL.Query().Get("targetId"))
	if targetID != "" {
		var resolved string
		var rErr error
		switch targetType {
		case maintenance.TargetBook:
			resolved, rErr = s.store.ResolveBookID(ctx, targetID)
		case maintenance.TargetSeries:
			resolved, rErr = s.store.ResolveSeriesID(ctx, targetID)
		case maintenance.TargetLibrary:
			resolved, rErr = s.store.ResolveLibraryID(ctx, targetID)
		}
		if rErr == nil && resolved != "" {
			targetID = resolved
		}
	}
	runs, err := s.tasks.Runs(ctx, maintenance.ListFilter{
		TargetType: targetType,
		TargetID:   targetID,
		Limit:      intQuery(r, "limit", 20),
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, s.publicMaintenanceRuns(ctx, runs))
}

func (s *Server) startMaintenanceJob(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Operation  string `json:"operation"`
		TargetType string `json:"targetType"`
		TargetID   string `json:"targetId"`
		SeriesID   string `json:"seriesId"`
		BookID     string `json:"bookId"`
		LibraryID  string `json:"libraryId"`
		maintenance.JobOptions
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	operation := strings.TrimSpace(request.Operation)
	targetType := strings.TrimSpace(request.TargetType)
	switch operation {
	case maintenance.OperationBookIndex:
		if targetType == "" {
			targetType = maintenance.TargetBook
		}
	case maintenance.OperationSeriesIndex, maintenance.OperationSeriesThumbnail:
		if targetType == "" {
			targetType = maintenance.TargetSeries
		}
	case maintenance.OperationBatchBookCovers, maintenance.OperationBatchComicInfo:
		if targetType != maintenance.TargetSeries && targetType != maintenance.TargetLibrary {
			writeError(w, http.StatusBadRequest, "INVALID_TARGET", "targetType must be series or library.")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "INVALID_OPERATION", "Unknown maintenance operation.")
		return
	}
	targetID := strings.TrimSpace(request.TargetID)
	if targetID == "" {
		switch targetType {
		case maintenance.TargetBook:
			targetID = strings.TrimSpace(request.BookID)
		case maintenance.TargetSeries:
			targetID = strings.TrimSpace(request.SeriesID)
		case maintenance.TargetLibrary:
			targetID = strings.TrimSpace(request.LibraryID)
		}
	}
	if targetID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_TARGET", "A maintenance target ID is required.")
		return
	}
	ctx := r.Context()
	var resolvedTargetID string
	var rErr error
	switch targetType {
	case maintenance.TargetBook:
		resolvedTargetID, rErr = s.store.ResolveBookID(ctx, targetID)
	case maintenance.TargetSeries:
		resolvedTargetID, rErr = s.store.ResolveSeriesID(ctx, targetID)
	case maintenance.TargetLibrary:
		resolvedTargetID, rErr = s.store.ResolveLibraryID(ctx, targetID)
	}
	if rErr != nil {
		if errors.Is(rErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Maintenance target not found.")
			return
		}
		s.writeDBError(w, r, rErr)
		return
	}
	if resolvedTargetID != "" {
		targetID = resolvedTargetID
	}
	run, err := s.tasks.StartJob(ctx, operation, targetType, targetID, request.JobOptions)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Maintenance target not found.")
		case errors.Is(err, maintenance.ErrJobAlreadyQueued):
			writeError(w, http.StatusConflict, "JOB_ALREADY_RUNNING", maintenance.ErrJobAlreadyQueued.Error())
		case errors.Is(err, maintenance.ErrInvalidOperation):
			writeError(w, http.StatusBadRequest, "INVALID_OPERATION", maintenance.ErrInvalidOperation.Error())
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	writeJSON(w, http.StatusAccepted, s.publicMaintenanceRun(ctx, run))
}

func (s *Server) cancelMaintenanceJob(w http.ResponseWriter, r *http.Request) {
	if err := s.tasks.Cancel(r.Context(), chi.URLParam(r, "runID")); err != nil {
		writeError(w, 404, "NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Rich Detail & Bangumi Handlers ---

func (s *Server) patchOneShotSeriesMetadata(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var patch struct {
		database.SeriesMetadataPatch
		BookPatch *database.OneShotBookMetadataPatch `json:"bookPatch"`
	}
	if !decodeJSON(w, r, &patch) {
		return
	}
	if patch.BookPatch == nil || strings.TrimSpace(patch.BookPatch.BookID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "bookPatch.bookId is required.")
		return
	}
	if resolvedBookID, rErr := s.store.ResolveBookID(r.Context(), patch.BookPatch.BookID); rErr == nil && resolvedBookID != "" {
		patch.BookPatch.BookID = resolvedBookID
	}
	_, err = s.store.PatchOneShotMetadata(r.Context(), series, patch.SeriesMetadataPatch, *patch.BookPatch)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
	case errors.Is(err, database.ErrInvalidOneShotBook):
		writeError(w, http.StatusConflict, "INVALID_ONESHOT_BOOK", err.Error())
	case errors.Is(err, database.ErrBookBangumiNSFWConflict):
		writeError(w, http.StatusConflict, "BANGUMI_NSFW_CONFLICT", "请先清除手工绑定的 NSFW 单卷，再将所属系列锁定为非 NSFW。")
	case err != nil:
		s.writeDBError(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) seriesRichDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.Query().Get("maintOnly") == "1" {
		s.requireAdmin(http.HandlerFunc(s.seriesMaintDetail)).ServeHTTP(w, r)
		return
	}
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	booksOnly := q.Get("booksOnly") == "1"
	includeMaint := q.Get("includeMaint") != "0" && !booksOnly
	limit := max(0, min(500, intQuery(r, "booksLimit", 0)))
	offset := max(0, intQuery(r, "booksOffset", 0))
	if limit == 0 {
		offset = 0
	}
	query := database.BookQuery{SeriesID: series.ID, DirectSeriesAccess: true, Unpaged: limit == 0, Size: limit, Offset: offset}
	library, _ := s.store.LibraryBasic(ctx, series.LibraryID)
	meta, err := s.store.SeriesMetadataByID(ctx, series)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	books, total, err := s.store.BooksPage(ctx, query)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	bookIDs := make([]string, len(books))
	for i, book := range books {
		bookIDs[i] = book.ID
	}
	bookMetas, err := s.store.BookMetadataMap(r.Context(), bookIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	showNSFW := s.store.ShowNSFW(ctx)
	var coverCandidates map[string][]database.BookCoverCandidate
	var externalCovers map[string]bool
	var bookMaint map[string]seriesBookMaintenance
	if includeMaint {
		coverCandidates, err = s.store.ListBookCoverCandidatesBySeries(ctx, series.ID)
		bookMaint = s.seriesBookMaintenanceStats(ctx, series.ID, books)
	} else {
		externalCovers, err = s.store.BooksWithExternalCover(ctx, bookIDs, showNSFW)
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	bookProgresses, err := s.store.BookReadProgresses(ctx, bookIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	var unionSeriesSources []database.UnionSeriesSource
	var unionBookSources map[string][]database.UnionBookSource
	if library.EffectiveProvider() == database.ProviderUnion {
		unionSeriesSources, unionBookSources, _ = s.store.UnionSeriesSourceDetails(ctx, series.ID, bookIDs, !booksOnly)
		if series.ShortID != "" {
			for i := range unionSeriesSources {
				if unionSeriesSources[i].UnionSeriesShortID == "" {
					unionSeriesSources[i].UnionSeriesShortID = series.ShortID
				}
			}
		}
		for _, b := range books {
			if b.ShortID == "" {
				continue
			}
			if srcs := unionBookSources[b.ID]; len(srcs) > 0 {
				for i := range srcs {
					if srcs[i].UnionBookShortID == "" {
						srcs[i].UnionBookShortID = b.ShortID
					}
				}
				unionBookSources[b.ID] = srcs
			}
		}
		unionSeriesSources = s.publicUnionSeriesSources(ctx, unionSeriesSources, nil)
		unionBookSources = s.publicUnionBookSourcesMap(ctx, unionBookSources, nil)
	}

	var virtualBooks map[string]bool
	var epubBookIDs []string
	for _, b := range books {
		if bookEPUBFileDownloadURL(b) != "" {
			epubBookIDs = append(epubBookIDs, b.ID)
		}
	}
	if len(epubBookIDs) > 0 {
		if s.isLibraryVirtualRemoteOnly(ctx, library) {
			virtualBooks = make(map[string]bool, len(epubBookIDs))
			for _, id := range epubBookIDs {
				virtualBooks[id] = true
			}
		} else if library.EffectiveProvider() == database.ProviderUnion && s.libraryHasRemoteMountLayer(ctx, library) {
			if byBook, vErr := s.store.UnionBookSourcesByIDs(ctx, epubBookIDs); vErr == nil {
				virtualBooks = make(map[string]bool, len(epubBookIDs))
				for _, id := range epubBookIDs {
					if !unionBookHasPhysicalSource(byBook[id]) {
						virtualBooks[id] = true
					}
				}
			}
		}
	}

	bookDTOList := make([]any, 0, len(books))
	bookExtras := make(map[string]any, len(books))
	libPubID := library.PublicID()
	for _, b := range books {
		bm := bookMetas[b.ID]
		bookProgress, hasProgress := bookProgresses[b.ID]
		dto := bookDTOWithLibraryPublicID(b, series, libPubID, meta, bookProgress, hasProgress, bm)
		if virtualBooks[b.ID] {
			dto["fileDownloadUrl"] = ""
		}
		if hasProgress {
			progressDTO := dto["readProgress"].(map[string]any)
			// Match julianday's millisecond rounding, which caps the fraction at .999.
			updated := bookProgress.UpdatedAt.UTC()
			second := updated.Truncate(time.Second)
			fraction := min(updated.Sub(second).Round(time.Millisecond), 999*time.Millisecond)
			progressDTO["lastModified"] = second.Add(fraction).Format(time.RFC3339Nano)
			if !bookProgress.Completed && (bookProgress.Page == nil || *bookProgress.Page <= 0) {
				progressDTO["page"] = 0
			}
		}
		bookDTOList = append(bookDTOList, dto)
		extra := bookMetadataSummary(bm, coverCandidates[b.ID], showNSFW)
		bookPubID := b.PublicID()
		if includeMaint {
			stats := bookMaint[bookPubID]
			extra["inferredProgress"] = stats.InferredProgress
			extra["indexStatus"] = stats.IndexStatus
			extra["downloadStat"] = stats.DownloadStat
		} else if externalCovers[b.ID] {
			extra["hasExtCover"] = true
		}
		if len(unionBookSources) > 0 {
			if srcs := unionBookSources[b.ID]; len(srcs) > 0 {
				extra["unionSources"] = srcs
			}
		}
		bookExtras[bookPubID] = extra
	}
	payload := map[string]any{
		"books": bookDTOList, "bookExtras": bookExtras,
		"booksTotal": total, "booksOffset": offset, "booksLimit": limit,
		"hasMoreBooks": int64(offset) < total-int64(len(books)),
	}
	if booksOnly {
		writeJSON(w, http.StatusOK, payload)
		return
	}
	booksMeta, err := s.store.SeriesBooksMetadataByID(ctx, series.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	summary, err := s.store.SeriesDetailSummary(ctx, series.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	progress := summary.Progress
	targetID := summary.BookID
	var startTarget map[string]any
	if targetID != "" {
		var target database.Book
		for _, book := range books {
			if book.ID == targetID {
				target = book
				break
			}
		}
		if target.ID == "" {
			target, err = s.store.BookByID(ctx, targetID)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
		}
		bm, ok := bookMetas[targetID]
		if !ok {
			bm, _, err = s.store.BookMetadataByID(ctx, targetID)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
		}
		dto := bookDTOWithLibraryPublicID(target, series, libPubID, meta, database.BookReadProgress{}, false, bm)
		targetMeta := dto["metadata"].(map[string]any)
		startTarget = map[string]any{
			"bookId": target.PublicID(), "bookName": target.Name, "bookTitle": targetMeta["title"],
			"number": targetMeta["number"], "page": summary.Page, "pagesCount": target.PageCount,
			"inProgress": summary.InProgress, "completed": summary.Completed,
			"allRead": progress.BooksReadCount == progress.BooksCount,
		}
	}
	libPayload := map[string]any{
		"id":                libPubID,
		"name":              library.Name,
		"providerType":      library.ProviderType,
		"webdavAccountName": library.WebDAVAccountName,
		"gdriveAccountName": library.GDriveAccountName,
		"remoteAccountName": library.RemoteAccountName,
		"oneShot":           library.OneShot,
		"oneshotsDirectory": library.OneshotsDirectory,
		"coverPolicy":       library.CoverPolicy,
	}
	if len(library.UnionLayers) > 0 {
		libPayload["unionLayers"] = publicUnionLayers(library.UnionLayers, nil)
	}
	var trackerSummary *bangumi.SeriesTrackerSummary
	if s.bangumi != nil && meta.BgmSubjectID != nil && *meta.BgmSubjectID > 0 {
		trackerSummary = s.bangumi.SeriesTrackerSummary(r.Context(), *meta.BgmSubjectID)
	}
	rawMeta := meta
	rawMeta.SeriesID = series.PublicID()
	for key, value := range map[string]any{
		"series":             seriesDTOFull(series, progress, meta, booksMeta, libPubID),
		"rawMeta":            rawMeta,
		"oneShotOverride":    series.OneShotOverride,
		"fileBackedOneShot":  series.OneShot,
		"effectiveOneShot":   series.EffectiveOneShot(),
		"canToggleOneShot":   !series.OneShot && series.BooksCount == 1,
		"tracker":            trackerSummary,
		"originalName":       series.Name,
		"relativePath":       series.RelativePath,
		"library":            libPayload,
		"unionSeriesSources": unionSeriesSources,
		"totalSize":          formatBytes(summary.Size),
		"readBooksCount":     progress.BooksReadCount,
		"startTarget":        startTarget,
	} {
		payload[key] = value
	}
	if includeMaint {
		allBooks := books
		if limit > 0 {
			allBooks, _, err = s.store.BooksPage(ctx, database.BookQuery{SeriesID: series.ID, DirectSeriesAccess: true, Unpaged: true})
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
		}
		for key, value := range s.seriesMaintenanceStats(ctx, series.ID, allBooks) {
			payload[key] = value
		}
	}
	if series.EffectiveOneShot() && total == 1 && len(books) == 1 {
		book := books[0]
		candidates := coverCandidates[book.ID]
		if !includeMaint {
			candidates, err = s.store.ListBookCoverCandidates(ctx, book.ID)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
		}
		detail, err := s.buildBookRichDetail(r, book, series, library, meta, bookMetas[book.ID], candidates)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		payload["oneShotBookDetail"] = detail
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) seriesMaintDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	series, err := s.store.SeriesByID(ctx, chi.URLParam(r, "seriesID"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	books, _, err := s.store.BooksPage(ctx, database.BookQuery{SeriesID: series.ID, DirectSeriesAccess: true, Unpaged: true})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	payload := s.seriesMaintenanceStats(ctx, series.ID, books)
	payload["bookMaint"] = s.seriesBookMaintenanceStats(ctx, series.ID, books)
	writeJSON(w, http.StatusOK, payload)
}

type seriesBookMaintenance struct {
	IndexStatus      string `json:"indexStatus"`
	DownloadStat     string `json:"downloadStat"`
	InferredProgress string `json:"inferredProgress"`
}

func (s *Server) seriesBookMaintenanceStats(ctx context.Context, seriesID string, books []database.Book) map[string]seriesBookMaintenance {
	pageProgresses, _ := s.store.BookPageProgressesBySeries(ctx, seriesID)
	indexStats, _ := s.store.ArchiveIndexStatsBySeries(ctx, seriesID)
	downloadStats, _ := s.store.BookDownloadStatsBySeries(ctx, seriesID)
	result := make(map[string]seriesBookMaintenance, len(books))
	for _, book := range books {
		result[book.PublicID()] = seriesBookMaintenance{
			IndexStatus:      indexStatusInlineForBook(book, indexStats[book.ID], archive.BookVersion(book)),
			DownloadStat:     downloadStatInline(downloadStats[book.ID]),
			InferredProgress: pageProgressInline(pageProgresses[book.ID]),
		}
	}
	return result
}

func (s *Server) seriesMaintenanceStats(ctx context.Context, seriesID string, books []database.Book) map[string]any {
	currentVersions := make(map[string]string, len(books))
	bookPubByID := make(map[string]string, len(books))
	for _, book := range books {
		currentVersions[book.ID] = archive.BookVersion(book)
		bookPubByID[book.ID] = book.PublicID()
	}
	perf, _ := s.store.SeriesPerformance(ctx, seriesID, currentVersions)
	if s.thumbs != nil {
		if coverStats, hasCover, _ := s.thumbs.SeriesStats(ctx, seriesID); hasCover && coverStats.GenerationDuration > 0 {
			perf.HasCoverDuration = true
			perf.CoverDuration = coverStats.GenerationDuration
			perf.CoverCompletedAt = coverStats.UpdatedAt
		}
	}
	var inferred map[string]any
	if latest, hasLatest, _ := s.store.LatestBookPageProgressInSeries(ctx, seriesID); hasLatest {
		latestBookPubID := bookPubByID[latest.BookID]
		if latestBookPubID == "" {
			latestBookPubID = s.publicBookID(ctx, latest.BookID)
		}
		inferred = map[string]any{
			"bookId":   latestBookPubID,
			"bookName": latest.BookName,
			"last":     inferredProgressText(latest.BookName, latest.LastLoadedPage, latest.PageCount),
			"max":      inferredProgressText(latest.BookName, latest.MaxLoadedPage, latest.PageCount),
			"updated":  latest.UpdatedAt.UTC().Format(time.RFC3339),
		}
	}
	return map[string]any{
		"inferred": inferred, "indexSummary": seriesIndexSummary(perf),
		"coverSummary": seriesCoverSummary(perf), "downloadStat": seriesDownloadSummary(perf),
	}
}

func (s *Server) bookRichDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	series, err := s.store.SeriesByID(r.Context(), book.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	library, _ := s.store.LibraryBasic(r.Context(), book.LibraryID)
	seriesMeta, _ := s.store.SeriesMetadataByID(r.Context(), series)
	bookMeta, _, err := s.store.BookMetadataByID(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	coverCandidates, err := s.store.ListBookCoverCandidates(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	detail, err := s.buildBookRichDetail(r, book, series, library, seriesMeta, bookMeta, coverCandidates)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) buildBookRichDetail(
	r *http.Request, book database.Book, series database.Series, library database.Library,
	seriesMeta database.SeriesMetadata, bookMeta database.BookMetadata, coverCandidates []database.BookCoverCandidate,
) (map[string]any, error) {
	progress, hasProgress, _ := s.store.BookReadProgress(r.Context(), book.ID)
	pageProgress, hasPageProgress, _ := s.store.BookPageProgress(r.Context(), book.ID)
	indexStats, hasIndexStats, _ := s.store.ArchiveIndexStats(r.Context(), book.ID)
	downloadStats, hasDownloadStats, _ := s.store.BookDownloadStats(r.Context(), book.ID)

	var prevBookID, nextBookID string
	if prev, err := s.store.PreviousBookInSeries(r.Context(), book); err == nil {
		prevBookID = prev.PublicID()
	}
	if next, err := s.store.NextBookInSeries(r.Context(), book); err == nil {
		nextBookID = next.PublicID()
	}

	currentVer := archive.BookVersion(book)
	epubLayout := bookEPUBLayout(book)
	indexText := "尚未建立当前文件版本索引"
	indexDuration := ""
	indexUpdated := ""
	if archive.IsEPUB(book.Name) && (epubLayout == database.EPUBLayoutReflow || epubLayout == database.EPUBLayoutDRM) {
		if epubLayout == database.EPUBLayoutReflow {
			indexText = "文字重排 EPUB（已探明，暂不支持漫画分页）"
		} else {
			indexText = "DRM 受保护 EPUB（暂不支持在线阅读）"
		}
		if hasIndexStats && indexStats.Version == currentVer {
			if indexStats.HasDuration {
				indexDuration = formatDuration(indexStats.Duration)
			}
			indexUpdated = webTime(indexStats.CompletedAt)
		}
	} else if hasIndexStats && indexStats.Version == currentVer {
		indexText = strconv.Itoa(indexStats.PageCount) + " 页（已建索引）"
		if indexStats.HasDuration {
			indexDuration = formatDuration(indexStats.Duration)
		}
		indexUpdated = webTime(indexStats.CompletedAt)
	} else if hasIndexStats {
		indexText = "已有旧文件版本索引，打开或重建后自动更新"
	}

	dlSpeed := "尚无真实 Range 下载统计"
	dlBytes := ""
	dlUpdated := ""
	if hasDownloadStats && downloadStats.HasDownload {
		dlSpeed = formatSpeed(downloadStats.Bytes, downloadStats.Duration)
		dlBytes = formatBytes(downloadStats.Bytes)
		dlUpdated = webTime(downloadStats.UpdatedAt)
	}

	var inferred map[string]any
	if hasPageProgress {
		inferred = map[string]any{
			"last":    pageNumberText(pageProgress.LastLoadedPage, pageProgress.PageCount),
			"max":     pageNumberText(pageProgress.MaxLoadedPage, pageProgress.PageCount),
			"updated": webTime(pageProgress.UpdatedAt),
		}
	}

	ctx := r.Context()
	scope, scoped := database.UserScopeFromContext(ctx)
	showNSFW := s.store.ShowNSFW(ctx)
	var unionSources []database.UnionBookSource
	indexBook, indexMeta := book, bookMeta
	if library.EffectiveProvider() == database.ProviderUnion {
		physicalBooks, allSources, err := s.store.UnionBookSourceBooks(ctx, book.ID)
		if err != nil {
			return nil, err
		}
		for i, src := range allSources {
			if src.Active {
				indexBook = physicalBooks[i]
				indexMeta, _, err = s.store.BookMetadataByID(ctx, indexBook.ID)
				if err != nil {
					return nil, err
				}
			}
			if scoped && !scope.AllowsLibrary(src.SourceLibraryID) {
				continue
			}
			src.UnionBookShortID = book.ShortID
			unionSources = append(unionSources, src)
		}
		if len(unionSources) > 0 {
			unionSources = s.publicUnionBookSourcesSlice(ctx, unionSources, nil)
		}
	}
	encrypted, unlocked, err := s.cachedBookEncryption(ctx, indexBook, indexMeta)
	if err != nil {
		return nil, err
	}
	rawBookMeta := bookMetadataSummary(bookMeta, coverCandidates, showNSFW)
	rawBookMeta["title"] = bookMeta.Title
	rawBookMeta["hasTitle"] = bookMeta.HasTitle()
	rawBookMeta["summary"], rawBookMeta["number"], rawBookMeta["numberSort"] = bookMeta.Summary, bookMeta.Number, bookMeta.NumberSort
	rawBookMeta["releaseDate"], rawBookMeta["isbn"] = bookMeta.ReleaseDate, bookMeta.ISBN
	rawBookMeta["authors"], rawBookMeta["tags"], rawBookMeta["links"] = bookMeta.Authors, bookMeta.Tags, bookMeta.Links
	rawBookMeta["titleLock"], rawBookMeta["summaryLock"] = bookMeta.TitleLock, bookMeta.SummaryLock
	rawBookMeta["numberLock"], rawBookMeta["numberSortLock"] = bookMeta.NumberLock, bookMeta.NumberSortLock
	rawBookMeta["releaseDateLock"], rawBookMeta["isbnLock"] = bookMeta.ReleaseDateLock, bookMeta.ISBNLock
	rawBookMeta["authorsLock"], rawBookMeta["tagsLock"], rawBookMeta["linksLock"] = bookMeta.AuthorsLock, bookMeta.TagsLock, bookMeta.LinksLock
	rawBookMeta["customCoverUrl"] = ""
	rawBookMeta["extSourceId"] = ""
	rawBookMeta["extEntryId"] = ""
	rawBookMeta["matchOrigin"] = ""
	var bgmVolume, extSource map[string]any
	if bookMeta.BgmSubjectID > 0 && (showNSFW || !bookMeta.BgmIsNSFW) {
		bgmVolume = map[string]any{
			"subjectId": bookMeta.BgmSubjectID, "seriesSubjectId": seriesMeta.BgmSubjectID, "isNsfw": bookMeta.BgmIsNSFW,
		}
	}
	candidateDetails := make([]map[string]any, 0, len(coverCandidates)+1)
	if rawBookMeta["hasCustomCover"] == true {
		candidateDetails = append(candidateDetails, map[string]any{"coverKind": "custom"})
	}
	if scoped && scope.IsAdmin {
		for _, c := range coverCandidates {
			if showNSFW || (c.NSFWKnown && !c.IsNSFW) {
				candidateDetails = append(candidateDetails, map[string]any{
					"sourceId": c.SourceID, "entryId": c.EntryID, "seriesEntryId": c.SeriesEntryID,
					"coverKind": c.CoverKind, "rankOrder": c.RankOrder, "isNsfw": c.IsNSFW,
				})
			}
		}
		if bookMeta.ExtSourceID != "" && bookMeta.ExtEntryID != "" {
			name := bookMeta.ExtSourceID
			if source, err := s.store.GetMetadataSource(ctx, bookMeta.ExtSourceID); err == nil && source.Name != "" {
				name = source.Name
			}
			extSource = map[string]any{
				"sourceId": bookMeta.ExtSourceID, "entryId": bookMeta.ExtEntryID, "sourceName": name, "matchOrigin": bookMeta.MatchOrigin,
			}
		}
		if bgmVolume != nil || extSource != nil {
			bindings, err := s.store.ListBookSourceBindings(ctx, book.ID)
			if err != nil {
				return nil, err
			}
			for _, binding := range bindings {
				binding.BookID = book.PublicID()
				if bgmVolume != nil && binding.EntryID == strconv.FormatInt(bookMeta.BgmSubjectID, 10) &&
					seriesMeta.BgmSubjectID != nil && binding.SeriesEntryID == strconv.FormatInt(*seriesMeta.BgmSubjectID, 10) {
					if binding.SourceID == "bangumi" {
						bgmVolume["binding"] = binding
					} else if bgmVolume["binding"] == nil {
						if src, err := s.store.GetMetadataSource(ctx, binding.SourceID); err == nil && src.Kind == "bangumi_archive" {
							bgmVolume["binding"] = binding
						}
					}
				}
				if extSource != nil && binding.SourceID == bookMeta.ExtSourceID && binding.EntryID == bookMeta.ExtEntryID {
					extSource["binding"] = binding
				}
			}
		}
		if bgmVolume != nil {
			bgmVolume["matchOrigin"] = bookMeta.MatchOrigin
		}
		rawBookMeta["customCoverUrl"] = bookMeta.CustomCoverURL
		rawBookMeta["extSourceId"] = bookMeta.ExtSourceID
		rawBookMeta["extEntryId"] = bookMeta.ExtEntryID
		rawBookMeta["matchOrigin"] = bookMeta.MatchOrigin
	}
	rawBookMeta["seriesGroup"] = bookMeta.SeriesGroup
	rawBookMeta["storyArc"] = bookMeta.StoryArc
	rawBookMeta["storyArcNumber"] = bookMeta.StoryArcNumber
	rawBookMeta["updatedAt"] = webTime(bookMeta.UpdatedAt)
	s.addEffectiveBookCover(r, book.ID, rawBookMeta)

	libPubID := library.PublicID()
	bookDTO := bookDTOWithLibraryPublicID(book, series, libPubID, seriesMeta, progress, hasProgress, bookMeta)
	fileDownloadURL := bookEPUBFileDownloadURL(book)
	if fileDownloadURL != "" && s.isBookVirtualRemoteWithLibrary(ctx, book, library) {
		fileDownloadURL = ""
		bookDTO["fileDownloadUrl"] = ""
	}
	return map[string]any{
		"book":                 bookDTO,
		"rawBookMeta":          rawBookMeta,
		"seriesId":             series.PublicID(),
		"seriesTitle":          seriesMeta.Title,
		"seriesBangumiBound":   seriesMeta.BgmSubjectID != nil && *seriesMeta.BgmSubjectID > 0,
		"originalSeries":       series.Name,
		"libraryId":            libPubID,
		"libraryName":          library.Name,
		"providerType":         library.ProviderType,
		"webdavAccountName":    library.WebDAVAccountName,
		"gdriveAccountName":    library.GDriveAccountName,
		"remoteAccountName":    library.RemoteAccountName,
		"unionSources":         unionSources,
		"relativePath":         webBookPath(series, book),
		"archiveType":          webArchiveType(book.Name),
		"bookFormat":           inferBookFormat(book.Name),
		"epubLayout":           epubLayout,
		"epubModeOverride":     bookEPUBModeOverride(book),
		"readingDirectionHint": bookReadingDirectionHint(book),
		"fileDownloadUrl":      fileDownloadURL,
		"encrypted":            encrypted,
		"unlocked":             unlocked,
		"coverCandidates":      candidateDetails,
		"bgmVolume":            bgmVolume,
		"extSource":            extSource,
		"previousBookId":       prevBookID,
		"nextBookId":           nextBookID,
		"indexStatus":          indexText,
		"indexDuration":        indexDuration,
		"indexUpdated":         indexUpdated,
		"downloadSpeed":        dlSpeed,
		"downloadBytes":        dlBytes,
		"downloadAt":           dlUpdated,
		"inferred":             inferred,
	}, nil
}

// cachedBookEncryption reports the known state of the current archive version.
func (s *Server) cachedBookEncryption(ctx context.Context, book database.Book, meta database.BookMetadata) (encrypted, unlocked bool, err error) {
	if archive.IsPDF(book.Name) || archive.IsEPUB(book.Name) {
		return false, false, nil
	}
	version := archive.BookVersion(book)
	raw, found, err := s.store.ArchiveIndexRawForVersion(ctx, book.ID, version)
	if err != nil {
		return false, false, err
	}
	if found {
		var pages []struct {
			Encrypted bool `json:"encrypted"`
		}
		if json.Unmarshal([]byte(raw), &pages) == nil && len(pages) > 0 {
			for _, page := range pages {
				if page.Encrypted {
					return true, true, nil
				}
			}
			return false, false, nil
		}
	}
	return meta.ComicInfoVersion == version && meta.ComicInfoStatus == archive.ComicInfoSkippedEncrypted, false, nil
}

func (s *Server) postBookEPUBMode(w http.ResponseWriter, r *http.Request) {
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
	if !archive.IsEPUB(book.Name) {
		writeError(w, http.StatusBadRequest, "NOT_EPUB", "仅 EPUB/KEPUB 书卷支持切换图像提取模式。")
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "Invalid request body.")
		return
	}
	if _, ok := database.NormalizeEPUBModeOverride(req.Mode); !ok || strings.TrimSpace(req.Mode) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_EPUB_MODE", `mode must be "auto" or "force_images".`)
		return
	}
	if err := s.store.SetBookEPUBModeOverride(ctx, book.ID, req.Mode); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	affectedIDs := []string{book.ID}
	if srcIDs, uErr := s.store.UnionBookSourceIDs(ctx, book.ID); uErr == nil && len(srcIDs) > 0 {
		affectedIDs = append(affectedIDs, srcIDs...)
	}
	if s.cache != nil {
		if err := s.cache.DeleteBookPages(ctx, affectedIDs); err != nil {
			s.logger.Warn("purge epub page cache after mode switch", "book", book.ID, "error", err)
		}
	}
	book, err = s.store.BookByID(ctx, book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	pages, listErr := s.archive.ListPages(ctx, book)
	if listErr != nil && !errors.Is(listErr, archive.ErrEPUBReflowUnsupported) && !errors.Is(listErr, archive.ErrEPUBDRMUnsupported) {
		s.archiveErrorForBookModel(ctx, w, book, listErr)
		return
	}
	book, err = s.store.BookByID(ctx, book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	epubDownloadURL := bookEPUBFileDownloadURL(book)
	if s.isBookVirtualRemote(ctx, book) {
		epubDownloadURL = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"bookId":               book.PublicID(),
		"epubModeOverride":     bookEPUBModeOverride(book),
		"epubLayout":           bookEPUBLayout(book),
		"pageCount":            len(pages),
		"readingDirectionHint": bookReadingDirectionHint(book),
		"fileDownloadUrl":      epubDownloadURL,
	})
}

func (s *Server) bangumiStatus(w http.ResponseWriter, r *http.Request) {
	matched, unmatched, ambiguous, total, _ := s.store.ScrapeSummaryDetailed(r.Context())
	nsfwCount, _ := s.store.NSFWSeriesCount(r.Context())
	showNSFW := s.store.ShowNSFW(r.Context())
	var arch bangumi.ArchiveStatus
	var archSched bangumi.ArchiveSchedule
	var archSource bangumi.ArchiveSourceConfig
	proxyURL := ""
	if s.bangumi != nil {
		arch = s.bangumi.ArchiveStatus()
		archSched = s.bangumi.ArchiveSchedule(r.Context())
		archSource = s.bangumi.ArchiveSource(r.Context())
		proxyURL = s.bangumi.RedactedProxyURL(r.Context())
	} else {
		archSched = bangumi.DefaultArchiveSchedule()
		archSource, _ = bangumi.ResolveArchiveSource(bangumi.ArchiveSourceZH, "")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"archive":         arch,
		"archiveSchedule": archSched,
		"archiveSource":   archSource,
		"proxyUrl":        proxyURL,
		"showNsfw":        showNSFW,
		"nsfwCount":       nsfwCount,
		"matchedCount":    matched,
		"unmatchedCount":  unmatched,
		"ambiguousCount":  ambiguous,
		"pendingCount":    max(int64(0), total-matched-unmatched-ambiguous),
		"totalSeries":     total,
	})
}

func (s *Server) putBangumiConfig(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req struct {
		ProxyURL         *string `json:"proxyUrl"`
		ShowNSFW         *bool   `json:"showNsfw"`
		LegacyShowNSFW   *bool   `json:"show_nsfw"`
		ArchiveSource    *string `json:"archiveSource"`
		ArchiveCustomURL *string `json:"archiveCustomUrl"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	redacted := s.bangumi.RedactedProxyURL(r.Context())
	if req.ProxyURL != nil {
		var err error
		redacted, err = s.bangumi.SetProxyURL(r.Context(), *req.ProxyURL)
		if err != nil {
			if errors.Is(err, bangumi.ErrInvalidProxyURL) {
				writeError(w, http.StatusBadRequest, "INVALID_PROXY_URL", err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "BANGUMI_CONFIG_FAILED", err.Error())
			return
		}
	}
	if req.ArchiveSource != nil {
		customURL := ""
		if req.ArchiveCustomURL != nil {
			customURL = *req.ArchiveCustomURL
		}
		if _, err := s.bangumi.SetArchiveSource(r.Context(), *req.ArchiveSource, customURL); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_ARCHIVE_SOURCE", err.Error())
			return
		}
	}
	showNSFW := s.store.ShowNSFW(r.Context())
	if req.ShowNSFW == nil && req.LegacyShowNSFW != nil {
		req.ShowNSFW = req.LegacyShowNSFW
	}
	if req.ShowNSFW != nil {
		var err error
		showNSFW, err = s.store.SetUserShowNSFW(r.Context(), database.PrimaryAdminUserID, *req.ShowNSFW)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"proxyUrl":      redacted,
		"showNsfw":      showNSFW,
		"archiveSource": s.bangumi.ArchiveSource(r.Context()),
	})
}

var githubReleaseProbeURL = updater.DefaultReleaseHTMLFallbackURL

type proxyConnectivityResponse struct {
	bangumi.ConnectivityReport
	GitHubRelease bangumi.EndpointProbe `json:"githubRelease"`
}

func probeGitHubReleaseConnectivity(ctx context.Context, proxyRaw, targetURL string) bangumi.EndpointProbe {
	var probe bangumi.EndpointProbe
	_, normalized, err := bangumi.ValidateProxyURL(proxyRaw)
	if err != nil {
		probe.Error = err.Error()
		return probe
	}
	tr, err := bangumi.NewBangumiTransport(normalized, 12*time.Second)
	if err != nil {
		probe.Error = bangumi.SanitizeProxyError(err, normalized)
		return probe
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if strings.TrimSpace(targetURL) == "" {
		targetURL = updater.DefaultReleaseHTMLFallbackURL
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		probe.Error = bangumi.SanitizeProxyError(err, normalized)
		return probe
	}
	req.Header.Set("User-Agent", "MangaAlpha-Updater/4.5 (https://github.com/xJogger/MangaAlpha)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, doErr := client.Do(req)
	probe.LatencyMs = time.Since(started).Milliseconds()
	if doErr != nil {
		probe.Error = bangumi.SanitizeProxyError(doErr, normalized)
		return probe
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		probe.OK = true
		probe.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return probe
	}
	probe.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	return probe
}

func (s *Server) testBangumiProxy(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req struct {
		ProxyURL *string `json:"proxyUrl"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	report, err := s.bangumi.TestConnectivity(r.Context(), req.ProxyURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROXY_URL", err.Error())
		return
	}
	effectiveProxy := ""
	if s.store != nil {
		existing, _ := s.store.GetSetting(r.Context(), bangumi.SettingProxyURL)
		effectiveProxy = existing
		if req.ProxyURL != nil {
			if merged, mErr := bangumi.MergeProxyURLUpdate(*req.ProxyURL, existing); mErr == nil {
				effectiveProxy = merged
			}
		}
	} else if req.ProxyURL != nil {
		effectiveProxy = strings.TrimSpace(*req.ProxyURL)
	}
	ghProbe := probeGitHubReleaseConnectivity(r.Context(), effectiveProxy, githubReleaseProbeURL)
	writeJSON(w, http.StatusOK, proxyConnectivityResponse{
		ConnectivityReport: report,
		GitHubRelease:      ghProbe,
	})
}

func (s *Server) bangumiSubjectCover(w http.ResponseWriter, r *http.Request) {
	subjectID, err := strconv.ParseInt(chi.URLParam(r, "subjectID"), 10, 64)
	if err != nil || subjectID <= 0 {
		writeError(w, http.StatusBadRequest, "INVALID_SUBJECT", "Invalid Bangumi subject ID.")
		return
	}
	coverURL := strings.TrimSpace(r.URL.Query().Get("u"))
	if coverURL == bangumi.CoverEndpointURL(subjectID) || !bangumi.IsAllowedBangumiCoverURL(coverURL) {
		coverURL = ""
	}
	data, err := s.thumbs.GetOrFetchBangumiCover(r.Context(), subjectID, coverURL)
	if err != nil {
		if writeThumbnailCanceled(w, r, err) {
			return
		}
		s.writeUncachedPlaceholder(w)
		return
	}
	if writeThumbnailCanceled(w, r, nil) {
		return
	}
	w.Header().Set("Content-Type", data.MediaType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data.Bytes)))
	_, _ = w.Write(data.Bytes)
}

func (s *Server) startBangumiArchiveUpdate(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req struct {
		Force         bool `json:"force"`
		AllowCellular bool `json:"allowCellular"`
	}
	if r != nil && r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	}
	st, err := s.bangumi.StartArchiveDownload(offlineDownloadContext(r, req.AllowCellular), req.Force)
	if errors.Is(err, netguard.ErrCellularConfirmRequired) {
		writeCellularConfirmation(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, "ARCHIVE_UPDATE_ACTIVE", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) cancelBangumiArchiveUpdate(w http.ResponseWriter, _ *http.Request) {
	if s.bangumi == nil || !s.bangumi.CancelArchiveUpdate() {
		writeError(w, http.StatusNotFound, "NOT_RUNNING", "No active Bangumi archive download.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listBangumiRuns(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	runs, err := s.bangumi.Runs(r.Context(), intQuery(r, "limit", 30))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.publicBangumiRuns(r.Context(), runs))
}

func (s *Server) startBangumiRun(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req struct {
		LibraryID string `json:"libraryId"`
		Mode      string `json:"mode"`
		Force     bool   `json:"force"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	libID := strings.TrimSpace(req.LibraryID)
	if libID != "" {
		resolved, err := s.store.ResolveLibraryID(ctx, libID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		libID = resolved
	}
	run, err := s.bangumi.StartBatchWithMode(ctx, libID, bangumi.NormalizeScrapeMode(req.Mode, req.Force))
	if err != nil {
		status := http.StatusConflict
		code := "BANGUMI_SCRAPE_CONFLICT"
		if errors.Is(err, sql.ErrNoRows) {
			status, code = http.StatusNotFound, "NOT_FOUND"
		}
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.publicBangumiRun(ctx, run))
}

func (s *Server) cancelBangumiRun(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Bangumi service unavailable.")
		return
	}
	if err := s.bangumi.CancelBatch(r.Context(), chi.URLParam(r, "runID")); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) searchSeriesBangumi(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	series, err := s.store.SeriesByIDAny(r.Context(), chi.URLParam(r, "seriesID"), false)
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	candidates, parsed, err := s.bangumi.SearchCandidates(r.Context(), series, r.URL.Query().Get("q"))
	if err != nil {
		if errors.Is(err, bangumi.ErrNSFWBlocked) {
			writeError(w, http.StatusUnprocessableEntity, "NSFW_BLOCKED", "NSFW Bangumi 条目已被禁用。")
			return
		}
		writeError(w, http.StatusBadGateway, "BANGUMI_SEARCH_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"parsed":     parsed,
		"candidates": candidates,
	})
}

func (s *Server) bindSeriesBangumi(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	series, err := s.store.SeriesByIDAny(r.Context(), chi.URLParam(r, "seriesID"), false)
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	var req struct {
		SubjectID int64 `json:"subjectId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.SubjectID <= 0 {
		writeError(w, http.StatusBadRequest, "INVALID_SUBJECT", "subjectId must be positive.")
		return
	}
	meta, err := s.bangumi.BindSubjectWithOrigin(r.Context(), series, req.SubjectID, "manual")
	if err != nil {
		if errors.Is(err, bangumi.ErrNSFWBlocked) {
			writeError(w, http.StatusUnprocessableEntity, "NSFW_BLOCKED", "不支持绑定 NSFW 条目。")
			return
		}
		writeError(w, http.StatusBadGateway, "BANGUMI_BIND_FAILED", err.Error())
		return
	}
	meta.SeriesID = series.PublicID()
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) autoMatchSeriesBangumi(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	series, err := s.store.SeriesByIDAny(r.Context(), chi.URLParam(r, "seriesID"), false)
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	matched, meta, candidates, err := s.bangumi.AutoScrapeOneDetailed(r.Context(), series)
	if err != nil {
		writeError(w, http.StatusBadGateway, "BANGUMI_SCRAPE_FAILED", err.Error())
		return
	}
	meta.SeriesID = series.PublicID()
	payload := map[string]any{
		"matched":  matched,
		"metadata": meta,
	}
	if !matched && len(candidates) > 0 {
		payload["candidates"] = candidates
		payload["threshold"] = bangumi.AutoMatchMinConfidence
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) clearSeriesBangumi(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	meta, err := s.store.ClearSeriesBangumiBinding(r.Context(), series)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	meta.SeriesID = series.PublicID()
	writeJSON(w, http.StatusOK, meta)
}

// --- Bangumi Progress Tracker Handlers ---

func (s *Server) getBangumiTracker(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	st, err := s.bangumi.TrackerStatus(r.Context(), intQuery(r, "limit", 30))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if principal, ok := s.currentPrincipal(r); ok && !principal.IsAdmin {
		st.CustomOAuthClientID = ""
		st.HasCustomOAuthSecret = false
	}
	st.Records = s.publicBangumiTrackerRecords(r.Context(), st.Records)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) putBangumiTrackerConfig(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req bangumi.TrackerConfigUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	if principal, ok := s.currentPrincipal(r); ok && !principal.IsAdmin {
		if req.CustomOAuthClientID != nil || req.CustomOAuthClientSecret != nil || req.ClearCustomOAuthApp {
			writeError(w, http.StatusForbidden, "FORBIDDEN", "仅管理员可修改全局自定义 Bangumi OAuth 应用配置。")
			return
		}
	}
	st, err := s.bangumi.UpdateTrackerConfig(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, bangumi.ErrTrackerTokenInvalid):
			writeError(w, http.StatusBadRequest, "INVALID_BGM_TOKEN", err.Error())
		case errors.Is(err, bangumi.ErrTrackerNotBound):
			writeError(w, http.StatusBadRequest, "TRACKER_NOT_BOUND", err.Error())
		default:
			writeError(w, http.StatusBadRequest, "INVALID_TRACKER_CONFIG", err.Error())
		}
		return
	}
	if principal, ok := s.currentPrincipal(r); ok && !principal.IsAdmin {
		st.CustomOAuthClientID = ""
		st.HasCustomOAuthSecret = false
	}
	st.Records = s.publicBangumiTrackerRecords(r.Context(), st.Records)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) testBangumiTracker(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req struct {
		AccessToken *string `json:"accessToken"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	res := s.bangumi.TestTrackerToken(r.Context(), req.AccessToken)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) retrySeriesBangumiTracker(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	rec, err := s.bangumi.SyncSeriesTrackerNow(r.Context(), series.ID)
	if err != nil {
		status := http.StatusBadGateway
		code := "TRACKER_SYNC_FAILED"
		switch {
		case errors.Is(err, bangumi.ErrTrackerNotBound), errors.Is(err, bangumi.ErrTrackerUnboundItem):
			status, code = http.StatusBadRequest, "TRACKER_UNAVAILABLE"
		case errors.Is(err, bangumi.ErrTrackerTokenInvalid):
			status, code = http.StatusUnauthorized, "INVALID_BGM_TOKEN"
		}
		writeError(w, status, code, err.Error())
		return
	}
	rec.SeriesID = series.PublicID()
	writeJSON(w, http.StatusOK, rec)
}
