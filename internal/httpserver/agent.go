package httpserver

import (
	"database/sql"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

func (s *Server) agentRoutes(r chi.Router) {
	// Public read-only discovery & device-auth handshake routes
	r.Get("/guide", s.agentGuideWithExtMeta)
	r.Get("/playbooks/bangumi-match", s.agentGuideWithExtMeta)
	r.Post("/auth/requests", s.createAgentAuthRequest)
	r.Get("/auth/requests/{requestID}", s.pollAgentAuthRequest)

	// Administrator-only Agent management API
	r.Group(func(ar chi.Router) {
		ar.Use(s.requireAdmin)

		ar.Get("/manifest", s.agentManifest)
		ar.Get("/overview", s.agentOverview)

		ar.Get("/libraries", s.agentListLibraries)
		ar.Post("/libraries", s.createLibrary)
		ar.Patch("/libraries/{libraryID}", s.agentPatchLibrary)
		ar.Delete("/libraries/{libraryID}", s.deleteLibrary)
		ar.Post("/libraries/{libraryID}/scan", s.agentScanLibrary)
		ar.Post("/libraries/{libraryID}/ingest", s.agentIngestLibrary)
		ar.Post("/ingest/notify", s.agentIngestNotify)
		ar.Get("/ingest/{ingestID}", s.agentGetIngestStatus)
		ar.Post("/scans", s.startScan)

		ar.Get("/series", s.agentListSeries)
		ar.Get("/series/{seriesID}", s.agentGetSeries)
		ar.Get("/series/{seriesID}/bangumi/candidates", s.agentSearchSeriesBangumi)
		ar.Post("/series/batch", s.agentBatchSeries)
		s.registerBookBangumiRoutes(ar, "agent")
		s.registerAgentExtMetaRoutes(ar)

		ar.Post("/bangumi/scrape", s.startBangumiRun)
		ar.Get("/bangumi/archive/source", s.getBangumiArchiveSource)
		ar.Put("/bangumi/archive/source", s.putBangumiArchiveSource)
		ar.Post("/bangumi/archive/update", s.startBangumiArchiveUpdate)
		ar.Get("/bangumi/archive/schedule", s.getBangumiArchiveSchedule)
		ar.Put("/bangumi/archive/schedule", s.putBangumiArchiveSchedule)

		ar.Get("/update", s.getUpdateStatus)
		ar.Post("/update/check", s.postUpdateCheck)
		ar.Put("/update/config", s.putUpdateConfig)

		ar.Get("/diagnostics", s.getDiagnostics)
		ar.Put("/diagnostics/config", s.putDiagnosticsConfig)
		ar.Get("/diagnostics/export", s.exportDiagnostics)
		ar.Delete("/diagnostics", s.clearDiagnostics)

		ar.Get("/jobs", s.agentListJobs)
		ar.Post("/jobs/{jobType}/{runID}/cancel", s.agentCancelJob)

		ar.Get("/settings", s.getSettings)
		ar.Patch("/settings", s.agentPatchSettings)
	})
}

const (
	agentIssueURL            = "https://github.com/xJogger/MangaAlpha/issues/new"
	agentBugURL              = agentIssueURL + "?template=bug_report.yml"
	agentFeatureURL          = agentIssueURL + "?template=feature_request.yml"
	agentSecurityURL         = "https://github.com/xJogger/MangaAlpha/security/advisories/new"
	agentDiagnosticsEndpoint = "/api/agent/v1/diagnostics"
	agentFeedbackCenterURL   = "https://malpha.cc/feedback"
	agentInAppFeedbackPath   = "/admin?tab=settings#diagnostics"
)

func agentFeedback() map[string]any {
	return map[string]any{
		"newIssueUrl":         agentIssueURL,
		"bugUrl":              agentBugURL,
		"featureUrl":          agentFeatureURL,
		"securityUrl":         agentSecurityURL,
		"draftOnly":           true,
		"diagnosticsEndpoint": agentDiagnosticsEndpoint,
		"feedbackCenterUrl":   agentFeedbackCenterURL,
		"inAppFeedbackPath":   agentInAppFeedbackPath,
	}
}

func (s *Server) agentManifest(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":       "MangaAlpha Agent API",
		"apiVersion": "v1",
		"appVersion": buildinfo.Version,
		"basePath":   "/api/agent/v1",
		"feedback":   agentFeedback(),
		"auth": map[string]any{
			"headers": []string{
				"Authorization: Bearer <api-key>",
				"X-API-Key: <api-key>",
				"Authorization: Basic <base64(username:password)>",
			},
			"note": "Create an API key in /admin -> 账号与安全, then send it via Authorization: Bearer or X-API-Key.",
		},
		"providers":           []string{database.Provider115, database.ProviderLocal, database.ProviderWebDAV, database.ProviderGDrive, database.ProviderRemoteMA, database.ProviderSuwayomi, database.ProviderUnion},
		"scrapeModes":         []string{bangumi.ScrapeModeIncremental, bangumi.ScrapeModeRetryUnmatched, bangumi.ScrapeModeForce},
		"nsfwFilters":         []string{"all", "only", "exclude"},
		"metadataSourceKinds": []string{extmeta.KindBangumiArchive, extmeta.KindOfflineSQLite, extmeta.KindTagDictionary, extmeta.KindMappingPack},
		"batchActions":        []string{"bind_bangumi", "bind_extmeta", "patch_metadata", "auto_scrape", "clear_bangumi", "clear_extmeta"},
		"jobTypes":            []string{"scan", "bangumi", "metadata", "cover"},
		"endpoints": []map[string]string{
			{"method": "GET", "path": "/api/agent/v1/guide", "summary": "Public read-only Agent onboarding guide, Bangumi & multi-source extmeta matching SOP (Markdown or ?format=json)"},
			{"method": "GET", "path": "/api/agent/v1/playbooks/bangumi-match", "summary": "Alias of /api/agent/v1/guide focused on Bangumi & multi-source unmatched series curation"},
			{"method": "POST", "path": "/api/agent/v1/auth/requests", "summary": "Public rate-limited Device Auth request returning an admin approval link + verification code"},
			{"method": "GET", "path": "/api/agent/v1/auth/requests/{requestID}", "summary": "Poll authorization status with X-Poll-Token and receive the approved API key once"},
			{"method": "GET", "path": "/api/agent/v1/manifest", "summary": "Self-describing capability and endpoint manifest"},
			{"method": "GET", "path": "/api/agent/v1/overview", "summary": "Compact library, Bangumi scrape, external metadata, and NSFW visibility summary"},
			{"method": "GET", "path": "/api/agent/v1/libraries", "summary": "List libraries (includes hidden libraries by default)"},
			{"method": "POST", "path": "/api/agent/v1/libraries", "summary": "Create a 115, local/SMB, or WebDAV library"},
			{"method": "PATCH", "path": "/api/agent/v1/libraries/{libraryID}", "summary": "Update library name, hidden/enabled state, or oneShot mode"},
			{"method": "DELETE", "path": "/api/agent/v1/libraries/{libraryID}", "summary": "Delete a library"},
			{"method": "POST", "path": "/api/agent/v1/libraries/{libraryID}/scan", "summary": "Queue a directory scan for one library"},
			{"method": "POST", "path": "/api/agent/v1/libraries/{libraryID}/ingest", "summary": "Queue debounced incremental path refresh for one physical library"},
			{"method": "POST", "path": "/api/agent/v1/ingest/notify", "summary": "Notify external file/folder arrival or deletion for debounced incremental refresh (auto-matches library by longest root prefix when libraryId omitted)"},
			{"method": "GET", "path": "/api/agent/v1/ingest/{ingestID}", "summary": "Query status and counters of an external incremental ingest notification"},
			{"method": "GET", "path": "/api/agent/v1/libraries/{libraryID}/metadata-sources", "summary": "Read effective per-library multi-source metadata fallback chain and readiness"},
			{"method": "POST", "path": "/api/agent/v1/scans", "summary": "Queue scans for one libraryId or all unhidden libraries"},
			{"method": "GET", "path": "/api/agent/v1/metadata/sources", "summary": "List configured external metadata sources (sanitized DTO, optional ?kind= filter)"},
			{"method": "POST", "path": "/api/agent/v1/metadata/scrape", "summary": "Start multi-source fallback scrape (mode: incremental | retry_unmatched | force, allowOnline: false)"},
			{"method": "GET", "path": "/api/agent/v1/metadata/scrape-runs", "summary": "List multi-source metadata scrape runs and online enrichment status"},
			{"method": "GET", "path": "/api/agent/v1/metadata/scrape-runs/{runID}", "summary": "Get details of a multi-source metadata scrape run and online enrichment status"},
			{"method": "GET", "path": "/api/agent/v1/series", "summary": "Compact paginated series query (search, scrape_status, nsfw=all|only|exclude, include_hidden)"},
			{"method": "GET", "path": "/api/agent/v1/series/{seriesID}", "summary": "Full series metadata, field locks, external source bindings summary, and book list"},
			{"method": "GET", "path": "/api/agent/v1/series/{seriesID}/bangumi/candidates", "summary": "Search Bangumi candidates or subject ID for a series (?q=...)"},
			{"method": "GET", "path": "/api/agent/v1/series/{seriesID}/metadata/candidates", "summary": "Search sanitized candidates for a series in an external metadata source (?sourceId=...&q=...)"},
			{"method": "GET", "path": "/api/agent/v1/series/{seriesID}/metadata/bindings", "summary": "List current external metadata and sparse source bindings for a series"},
			{"method": "PUT", "path": "/api/agent/v1/series/{seriesID}/metadata/binding", "summary": "Bind a series to an external metadata source entry (matchOrigin forced to agent)"},
			{"method": "DELETE", "path": "/api/agent/v1/series/{seriesID}/metadata/binding", "summary": "Clear external metadata bindings for a series (preserves manual/agent volume bindings)"},
			{"method": "GET", "path": "/api/agent/v1/books/{bookID}/bangumi/candidates", "summary": "List the parent series and its related Bangumi books (?live=1 refreshes online)"},
			{"method": "PUT", "path": "/api/agent/v1/books/{bookID}/bangumi/binding", "summary": "Bind an eligible Bangumi book (subjectId) to this volume"},
			{"method": "DELETE", "path": "/api/agent/v1/books/{bookID}/bangumi/binding", "summary": "Clear the Bangumi volume binding and suppress automatic rematching"},
			{"method": "POST", "path": "/api/agent/v1/series/batch", "summary": "Batch bind_bangumi, bind_extmeta, patch_metadata, auto_scrape, clear_bangumi, or clear_extmeta (up to 200 items)"},
			{"method": "POST", "path": "/api/agent/v1/bangumi/scrape", "summary": "Start batch Bangumi scrape (mode: incremental | retry_unmatched | force)"},
			{"method": "GET", "path": "/api/agent/v1/bangumi/archive/source", "summary": "Read active Bangumi offline archive source (zh_cn | official | custom)"},
			{"method": "PUT", "path": "/api/agent/v1/bangumi/archive/source", "summary": "Switch Bangumi offline archive source (zh_cn | official | custom + customUrl)"},
			{"method": "POST", "path": "/api/agent/v1/bangumi/archive/update", "summary": "Trigger online update check of local Bangumi offline archive index (optional {\"force\":true})"},
			{"method": "GET", "path": "/api/agent/v1/bangumi/archive/schedule", "summary": "Read scheduled Bangumi offline archive update config and last check status"},
			{"method": "PUT", "path": "/api/agent/v1/bangumi/archive/schedule", "summary": "Update scheduled Bangumi offline archive update config (weekly/monthly, local timezone)"},
			{"method": "GET", "path": "/api/agent/v1/update", "summary": "Read cached latest release update check status"},
			{"method": "POST", "path": "/api/agent/v1/update/check", "summary": "Check GitHub Releases now for a newer MangaAlpha version"},
			{"method": "PUT", "path": "/api/agent/v1/update/config", "summary": "Toggle 24h auto update check or dismiss a release version"},
			{"method": "GET", "path": "/api/agent/v1/diagnostics", "summary": "Preview sanitized diagnostic events and logging mode"},
			{"method": "PUT", "path": "/api/agent/v1/diagnostics/config", "summary": "Toggle verbose sanitized diagnostic logging"},
			{"method": "GET", "path": "/api/agent/v1/diagnostics/export", "summary": "Download sanitized diagnostic log report"},
			{"method": "DELETE", "path": "/api/agent/v1/diagnostics", "summary": "Clear stored diagnostic log files"},
			{"method": "GET", "path": "/api/agent/v1/jobs", "summary": "Unified view of scan, Bangumi scrape, multi-source metadata scrape, cover, and maintenance jobs"},
			{"method": "POST", "path": "/api/agent/v1/jobs/{jobType}/{runID}/cancel", "summary": "Cancel a queued/running job (jobType: scan | bangumi | metadata | cover)"},
			{"method": "GET", "path": "/api/agent/v1/settings", "summary": "Read runtime settings"},
			{"method": "PATCH", "path": "/api/agent/v1/settings", "summary": "Update runtime settings (including show_nsfw)"},
		},
	})
}

func (s *Server) agentOverview(w http.ResponseWriter, r *http.Request) {
	ctx := adminCatalogContext(r.Context())
	libraries, series, books, comicBytes, err := s.store.Counts(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	hiddenLibs, _ := s.store.HiddenLibraryCount(ctx)
	nsfwSeries, _ := s.store.NSFWSeriesCount(ctx)
	showNSFW := s.store.ShowNSFW(ctx)
	matched, unmatched, total, _ := s.store.ScrapeSummary(ctx)
	var arch bangumi.ArchiveStatus
	if s.bangumi != nil {
		arch = s.bangumi.ArchiveStatus()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":  buildinfo.Version,
		"showNsfw": showNSFW,
		"counts": map[string]any{
			"activeLibraries": libraries,
			"hiddenLibraries": hiddenLibs,
			"visibleSeries":   series,
			"visibleBooks":    books,
			"comicBytes":      comicBytes,
			"nsfwSeries":      nsfwSeries,
		},
		"bangumi": map[string]any{
			"archive":   arch,
			"matched":   matched,
			"unmatched": unmatched,
			"pending":   max(int64(0), total-matched-unmatched),
			"total":     total,
		},
		"extmeta": s.buildAgentExtMetaOverview(ctx),
	})
}

func (s *Server) agentListLibraries(w http.ResponseWriter, r *http.Request) {
	enabledOnly := r.URL.Query().Get("include_hidden") == "false"
	items, err := s.store.Libraries(adminCatalogContext(r.Context()), enabledOnly)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, lib := range items {
		out = append(out, map[string]any{
			"id":                  lib.PublicID(),
			"name":                lib.Name,
			"providerType":        lib.EffectiveProvider(),
			"rootCid":             lib.RootCID,
			"rootPath":            lib.RootPath,
			"webdavAccountId":     lib.WebDAVAccountID,
			"gdriveAccountId":     lib.GDriveAccountID,
			"remoteAccountId":     lib.RemoteAccountID,
			"remoteTargetId":      lib.RemoteTargetID,
			"cryptEnabled":        lib.CryptEnabled,
			"enabled":             lib.Enabled,
			"hidden":              !lib.Enabled,
			"oneShot":             lib.OneShot,
			"oneshotsDirectory":   lib.OneshotsDirectory,
			"coverPolicy":         lib.CoverPolicy,
			"seriesCount":         lib.SeriesCount,
			"bookCount":           lib.BookCount,
			"comicBytes":          lib.ComicBytes,
			"lastScanStatus":      lib.LastScanStatus,
			"lastScanCompletedAt": lib.LastScanCompletedAt,
			"lastScanError":       lib.LastScanError,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) agentPatchLibrary(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.LibraryBasic(r.Context(), chi.URLParam(r, "libraryID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req struct {
		Name              *string `json:"name"`
		Enabled           *bool   `json:"enabled"`
		Hidden            *bool   `json:"hidden"`
		OneShot           *bool   `json:"oneShot"`
		OneshotsDirectory *string `json:"oneshotsDirectory"`
		CoverPolicy       *string `json:"coverPolicy"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil && req.Hidden != nil {
		enabled := !*req.Hidden
		req.Enabled = &enabled
	}
	s.saveLibraryUpdate(w, r, item, req.Name, req.Enabled, req.OneShot, req.OneshotsDirectory, req.CoverPolicy, nil)
}

func (s *Server) agentScanLibrary(w http.ResponseWriter, r *http.Request) {
	libraryID := strings.TrimSpace(chi.URLParam(r, "libraryID"))
	resolved, err := s.store.ResolveLibraryID(r.Context(), libraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	run, err := s.scanner.StartLibrary(r.Context(), resolved, "agent")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		writeError(w, http.StatusConflict, "SCAN_START_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.publicScanRun(r.Context(), run))
}

func (s *Server) agentListSeries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := max(0, intQuery(r, "page", 0))
	size := intQuery(r, "size", 50)
	if size <= 0 {
		size = 50
	}
	if size > 200 {
		size = 200
	}
	nsfwMode := strings.ToLower(strings.TrimSpace(q.Get("nsfw")))
	switch nsfwMode {
	case "only", "exclude", "all":
	case "":
		// Default to "all" on Agent API so agents can inspect and curate NSFW items even when hidden on UI.
		nsfwMode = "all"
	default:
		writeError(w, http.StatusBadRequest, "INVALID_NSFW_FILTER", "nsfw must be all, only, or exclude")
		return
	}
	includeHidden := q.Get("include_hidden") == "true"

	searchTerm := strings.TrimSpace(q.Get("search"))
	if searchTerm == "" {
		searchTerm = strings.TrimSpace(q.Get("q"))
	}
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	queryCtx := adminCatalogContext(r.Context())
	if sc, ok := database.UserScopeFromContext(queryCtx); ok && sc.IsAdmin {
		// Agent endpoints are strictly admin-only (requireAdmin) and intentionally allow
		// inspecting/curating NSFW items via explicit ?nsfw=all|only even when UI show_nsfw=false.
		sc.AllowNSFW = true
		sc.ShowNSFW = true
		queryCtx = database.WithUserScope(queryCtx, sc)
	}
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.SeriesPage(queryCtx, database.SeriesQuery{
		LibraryIDs:     libIDs,
		Search:         searchTerm,
		Publishers:     listQuery(r, "publisher"),
		Genres:         listQuery(r, "genre"),
		Tags:           listQuery(r, "tag"),
		Authors:        listQuery(r, "author"),
		Statuses:       listQuery(r, "status"),
		ScrapeStatus:   q.Get("scrape_status"),
		IncludeHidden:  includeHidden,
		NSFWMode:       nsfwMode,
		Page:           page,
		Size:           size,
		Sort:           q.Get("sort"),
		SearchFallback: &fallback,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	metaMap, err := s.store.SeriesMetadatas(r.Context(), items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libMap := s.libraryPublicIDMap(r.Context())
	compact := make([]map[string]any, 0, len(items))
	for _, item := range items {
		meta := metaMap[item.ID]
		title := strings.TrimSpace(meta.Title)
		if title == "" {
			title = item.Name
		}
		scrapeSt := meta.ScrapeStatus
		if scrapeSt == "" {
			scrapeSt = database.ScrapeStatusNone
		}
		compact = append(compact, map[string]any{
			"id":               item.PublicID(),
			"libraryId":        publicIDOr(libMap, item.LibraryID),
			"folderName":       item.Name,
			"relativePath":     item.RelativePath,
			"title":            title,
			"booksCount":       item.BooksCount,
			"oneShot":          item.EffectiveOneShot(),
			"scrapeStatus":     scrapeSt,
			"scrapeConfidence": meta.ScrapeConfidence,
			"bgmSubjectId":     meta.BgmSubjectID,
			"bgmScore":         meta.BgmScore,
			"extSourceId":      meta.ExtSourceID,
			"extEntryId":       meta.ExtEntryID,
			"matchOrigin":      meta.MatchOrigin,
			"publisher":        meta.Publisher,
			"status":           meta.Status,
			"isNsfw":           meta.IsNSFW,
			"nsfwLock":         meta.NSFWLock,
			"authors":          meta.Authors,
			"genres":           meta.Genres,
			"tags":             meta.Tags,
			"updatedAt":        item.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	totalPages := 0
	if total > 0 {
		totalPages = int((total + int64(size) - 1) / int64(size))
	}
	resp := map[string]any{
		"items":         compact,
		"page":          page,
		"size":          size,
		"totalElements": total,
		"totalPages":    totalPages,
	}
	if fallback.FallbackApplied {
		applySearchFallbackHeaders(w, fallback)
		resp["searchFallback"] = newSearchFallbackDTO(fallback)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) agentGetSeries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	series, err := s.store.SeriesByIDAny(ctx, chi.URLParam(r, "seriesID"), true)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	lib, _ := s.store.LibraryBasic(ctx, series.LibraryID)
	meta, err := s.store.SeriesMetadataByID(ctx, series)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	meta = sanitizeAgentSeriesMetadata(meta)
	meta.SeriesID = series.PublicID()
	progress, _ := s.store.SeriesReadProgress(ctx, series.ID)
	var books []map[string]any
	bRows, qErr := s.store.DB().QueryContext(ctx, `
SELECT b.id,b.short_id,b.name,b.size,b.number_sort,coalesce(z.page_count,0)
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.series_id=?
ORDER BY b.number_sort ASC,b.name COLLATE NOCASE ASC,b.id ASC`, series.ID)
	if qErr == nil {
		defer bRows.Close()
		for bRows.Next() {
			var id, shortID, name string
			var sz int64
			var num float64
			var pages int
			if bRows.Scan(&id, &shortID, &name, &sz, &num, &pages) == nil {
				pubBookID := shortID
				if pubBookID == "" {
					pubBookID = id
				}
				books = append(books, map[string]any{
					"id": pubBookID, "name": name, "size": sz, "numberSort": num, "pageCount": pages,
				})
			}
		}
		_ = bRows.Err()
		_ = bRows.Close()
	}
	if books == nil {
		books = []map[string]any{}
	}
	bindings := s.agentSeriesSourceBindings(ctx, series.ID)
	pubLibID := lib.PublicID()
	if pubLibID == "" {
		pubLibID = s.publicLibraryID(ctx, series.LibraryID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":               series.PublicID(),
		"libraryId":        pubLibID,
		"libraryName":      lib.Name,
		"libraryHidden":    !lib.Enabled,
		"folderName":       series.Name,
		"relativePath":     series.RelativePath,
		"oneShot":          series.EffectiveOneShot(),
		"booksCount":       series.BooksCount,
		"extSourceId":      meta.ExtSourceID,
		"extEntryId":       meta.ExtEntryID,
		"matchOrigin":      meta.MatchOrigin,
		"metadataBindings": bindings,
		"progress":         progress,
		"metadata":         meta,
		"books":            books,
	})
}

func (s *Server) agentSearchSeriesBangumi(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	series, err := s.store.SeriesByIDAny(r.Context(), chi.URLParam(r, "seriesID"), false)
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found in active libraries.")
		return
	}
	candidates, parsed, err := s.bangumi.SearchCandidates(r.Context(), series, r.URL.Query().Get("q"))
	if err != nil {
		writeError(w, http.StatusBadGateway, "BANGUMI_SEARCH_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"parsed":     parsed,
		"candidates": candidates,
	})
}

type agentSeriesBatchOp struct {
	SeriesID  string                        `json:"seriesId"`
	Action    string                        `json:"action"`
	SubjectID int64                         `json:"subjectId,omitempty"`
	SourceID  string                        `json:"sourceId,omitempty"`
	EntryID   string                        `json:"entryId,omitempty"`
	Patch     *database.SeriesMetadataPatch `json:"patch,omitempty"`
}

func (s *Server) agentBatchSeries(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action     string                        `json:"action"`
		SeriesIDs  []string                      `json:"seriesIds"`
		SubjectID  int64                         `json:"subjectId"`
		SourceID   string                        `json:"sourceId"`
		EntryID    string                        `json:"entryId"`
		Patch      *database.SeriesMetadataPatch `json:"patch"`
		Operations []agentSeriesBatchOp          `json:"operations"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ops := make([]agentSeriesBatchOp, 0, len(req.Operations)+len(req.SeriesIDs))
	ops = append(ops, req.Operations...)
	for _, sid := range req.SeriesIDs {
		ops = append(ops, agentSeriesBatchOp{
			SeriesID:  sid,
			Action:    req.Action,
			SubjectID: req.SubjectID,
			SourceID:  req.SourceID,
			EntryID:   req.EntryID,
			Patch:     req.Patch,
		})
	}
	if len(ops) == 0 {
		writeError(w, http.StatusBadRequest, "EMPTY_BATCH", "Provide operations or seriesIds + action.")
		return
	}
	if len(ops) > 200 {
		writeError(w, http.StatusBadRequest, "BATCH_TOO_LARGE", "Maximum 200 operations per batch call.")
		return
	}

	ctx := r.Context()
	results := make([]map[string]any, 0, len(ops))
	succeeded := 0
	failed := 0

	for _, op := range ops {
		sid := strings.TrimSpace(op.SeriesID)
		action := strings.ToLower(strings.TrimSpace(op.Action))
		series, err := s.store.SeriesByIDAny(ctx, sid, false)
		if err != nil {
			failed++
			results = append(results, map[string]any{
				"seriesId": sid, "action": action, "ok": false, "error": "series not found or library is hidden",
			})
			continue
		}

		pubSID := series.PublicID()
		switch action {
		case "bind_bangumi":
			if s.bangumi == nil || op.SubjectID <= 0 {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": "positive subjectId is required",
				})
				continue
			}
			meta, bErr := s.bangumi.BindSubjectWithOrigin(ctx, series, op.SubjectID, "agent")
			if bErr != nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": bErr.Error(),
				})
				continue
			}
			succeeded++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": true,
				"title": meta.Title, "bgmSubjectId": meta.BgmSubjectID, "isNsfw": meta.IsNSFW,
			})
		case "auto_scrape":
			if s.bangumi == nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": "bangumi service unavailable",
				})
				continue
			}
			matched, meta, aErr := s.bangumi.AutoScrapeOne(ctx, series)
			if aErr != nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": aErr.Error(),
				})
				continue
			}
			succeeded++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": true, "matched": matched,
				"title": meta.Title, "bgmSubjectId": meta.BgmSubjectID, "isNsfw": meta.IsNSFW,
			})
		case "clear_bangumi":
			meta, cErr := s.store.ClearSeriesBangumiBinding(ctx, series)
			if cErr != nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": cErr.Error(),
				})
				continue
			}
			succeeded++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": true, "title": meta.Title,
			})
		case "bind_extmeta":
			sourceID := strings.TrimSpace(op.SourceID)
			entryID := strings.TrimSpace(op.EntryID)
			if s.metadata == nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": "metadata service unavailable",
				})
				continue
			}
			if sourceID == "" || entryID == "" {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": "sourceId and entryId are required",
				})
				continue
			}
			meta, bErr := s.metadata.BindSeriesExternal(ctx, series.ID, sourceID, entryID, "agent")
			if bErr != nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": sanitizeAgentMetadataBatchError(bErr),
				})
				continue
			}
			succeeded++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": true,
				"title": meta.Title, "extSourceId": meta.ExtSourceID, "extEntryId": meta.ExtEntryID,
				"bgmSubjectId": meta.BgmSubjectID, "matchOrigin": meta.MatchOrigin, "isNsfw": meta.IsNSFW,
			})
		case "clear_extmeta":
			if s.metadata == nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": "metadata service unavailable",
				})
				continue
			}
			meta, cErr := s.metadata.ClearSeriesExternal(ctx, series.ID)
			if cErr != nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": sanitizeAgentMetadataBatchError(cErr),
				})
				continue
			}
			succeeded++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": true,
				"title": meta.Title, "extSourceId": meta.ExtSourceID, "extEntryId": meta.ExtEntryID,
				"matchOrigin": meta.MatchOrigin,
			})
		case "patch_metadata":
			if op.Patch == nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": "patch object is required",
				})
				continue
			}
			meta, pErr := s.store.PatchSeriesMetadata(ctx, series, *op.Patch)
			if pErr != nil {
				failed++
				results = append(results, map[string]any{
					"seriesId": pubSID, "action": action, "ok": false, "error": pErr.Error(),
				})
				continue
			}
			succeeded++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": true,
				"title": meta.Title, "isNsfw": meta.IsNSFW, "nsfwLock": meta.NSFWLock,
			})
		default:
			failed++
			results = append(results, map[string]any{
				"seriesId": pubSID, "action": action, "ok": false,
				"error": "unsupported action (expected bind_bangumi, bind_extmeta, auto_scrape, clear_bangumi, clear_extmeta, or patch_metadata)",
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total":     len(ops),
		"succeeded": succeeded,
		"failed":    failed,
		"results":   results,
	})
}

func (s *Server) agentListJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit := min(100, max(1, intQuery(r, "limit", 20)))
	scans, _ := s.scanner.Runs(ctx, limit)
	var bgmRuns []database.BangumiScrapeRun
	var arch bangumi.ArchiveStatus
	if s.bangumi != nil {
		bgmRuns, _ = s.bangumi.Runs(ctx, limit)
		arch = s.bangumi.ArchiveStatus()
	}
	metadataRuns := []extmeta.ScrapeRun{}
	if s.metadata != nil {
		runs := s.metadata.ScrapeRuns()
		if len(runs) > limit {
			runs = runs[:limit]
		}
		if runs != nil {
			metadataRuns = runs
		}
	}
	coverRuns, _ := s.covers.Runs(ctx, limit)
	maintRuns, _ := s.tasks.Runs(ctx, maintenance.ListFilter{Limit: limit})
	writeJSON(w, http.StatusOK, map[string]any{
		"scans":           s.publicScanRuns(ctx, scans),
		"bangumiRuns":     s.publicBangumiRuns(ctx, bgmRuns),
		"bangumiArchive":  arch,
		"metadataRuns":    s.publicExtMetaScrapeRuns(ctx, metadataRuns),
		"coverRuns":       s.publicCoverRuns(ctx, coverRuns),
		"maintenanceRuns": s.publicMaintenanceRuns(ctx, maintRuns),
	})
}

func (s *Server) agentCancelJob(w http.ResponseWriter, r *http.Request) {
	jobType := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "jobType")))
	runID := strings.TrimSpace(chi.URLParam(r, "runID"))
	var err error
	switch jobType {
	case "scan", "scans":
		err = s.scanner.Cancel(r.Context(), runID)
	case "bangumi":
		if s.bangumi == nil {
			err = sql.ErrNoRows
		} else {
			err = s.bangumi.CancelBatch(r.Context(), runID)
		}
	case "metadata":
		if s.metadata == nil {
			err = sql.ErrNoRows
		} else {
			err = s.metadata.CancelScrape(runID)
		}
	case "cover", "covers":
		err = s.covers.Cancel(r.Context(), runID)
	default:
		writeError(w, http.StatusBadRequest, "INVALID_JOB_TYPE", "jobType must be scan, bangumi, metadata, or cover")
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) agentPatchSettings(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	if !decodeJSON(w, r, &raw) {
		return
	}
	normalizeShowNSFWSettingAlias(raw)
	converted := make(map[string]string, len(raw))
	for k, v := range raw {
		switch typed := v.(type) {
		case string:
			converted[k] = typed
		case bool:
			if k == database.DefaultCoverPolicyKey {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "default_cover_policy must be metadata_first or local_first")
				return
			}
			converted[k] = strconv.FormatBool(typed)
		case float64:
			if k == database.DefaultCoverPolicyKey {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "default_cover_policy must be metadata_first or local_first")
				return
			}
			if k == database.EinkServerOffloadEnabledKey || k == database.AllowDownstreamMountKey {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", k+" must be true or false")
				return
			}
			if k == "api_rate_burst" && (math.IsNaN(typed) || math.IsInf(typed, 0) || math.Trunc(typed) != typed) {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "api_rate_burst must be an integer between 1 and 20")
				return
			}
			converted[k] = strconv.FormatInt(int64(typed), 10)
		default:
			writeError(w, http.StatusBadRequest, "INVALID_SETTING", "Unsupported value type for "+k)
			return
		}
	}
	allowedBool := map[string]bool{
		"show_nsfw": true, "volume_index_prefetch_enabled": true,
	}
	allowedInt := map[string]bool{
		"range_block_size":      true,
		"range_cache_max_bytes": true, "page_cache_max_bytes": true,
		"page_prefetch_count": true, "max_page_size": true,
		"volume_index_prefetch_remaining_pages": true, "downurl_ttl_seconds": true,
		"rar_index_block_size": true, "rar_max_dictionary_size": true,
	}
	for k, v := range converted {
		switch {
		case k == database.DefaultCoverPolicyKey:
			if !database.IsValidDefaultCoverPolicy(v) {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "default_cover_policy must be metadata_first or local_first")
				return
			}
			converted[k] = database.NormalizeDefaultCoverPolicy(v)
		case k == database.EinkServerOffloadEnabledKey || k == database.AllowDownstreamMountKey:
			parsed, ok := database.ParseStrictBoolSetting(v)
			if !ok {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", k+" must be true or false")
				return
			}
			converted[k] = strconv.FormatBool(parsed)
		case allowedBool[k]:
			parsed, err := strconv.ParseBool(v)
			if err != nil {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", k+" must be boolean")
				return
			}
			converted[k] = strconv.FormatBool(parsed)
		case allowedInt[k]:
			num, err := strconv.ParseInt(v, 10, 64)
			if err != nil || num < 0 {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", k+" must be a non-negative integer")
				return
			}
			converted[k] = strconv.FormatInt(num, 10)
		case k == "api_rate_per_second":
			num, err := strconv.ParseFloat(v, 64)
			if err != nil || num <= 0 {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "api_rate_per_second must be positive")
				return
			}
		case k == "api_rate_burst":
			num, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil || num < oneonefive.MinRateBurst || num > oneonefive.MaxRateBurst {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "api_rate_burst must be an integer between 1 and 20")
				return
			}
			converted[k] = strconv.FormatInt(num, 10)
		default:
			writeError(w, http.StatusBadRequest, "INVALID_SETTING", "Unknown setting: "+k)
			return
		}
	}
	for k, v := range converted {
		if err := s.store.SetSetting(r.Context(), k, v); err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	if val, ok := converted[database.AllowDownstreamMountKey]; ok && !database.NormalizeAllowDownstreamMount(val) {
		s.sse.DisconnectMountSubscribers()
	}
	if s.client != nil {
		s.client.Reload(r.Context())
	}
	s.getSettings(w, r)
}
