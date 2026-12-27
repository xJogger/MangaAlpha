// Admin route registration, library CRUD, union member management, and schedule/pipeline
// controls enforce requireAdmin RBAC, CSRF/session boundaries, and library cover policy.
// INVARIANT(§5.14)

package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func (s *Server) adminRoutes(r chi.Router) {
	// Auth, self-service account & personal API key / session routes (available to any authenticated user;
	// /auth/status, /auth/setup, /auth/login, /auth/logout are gated by authMiddleware)
	r.Get("/auth/status", s.authStatusHandler)
	r.Post("/auth/setup", s.authSetupHandler)
	r.Post("/auth/login", s.authLoginHandler)
	r.Post("/auth/logout", s.authLogoutHandler)
	r.Put("/auth/credentials", s.updateCredentialsHandler)
	r.Get("/auth/sessions", s.listSessionsHandler)
	r.Delete("/auth/sessions/{sessionID}", s.deleteSessionHandler)
	r.Get("/auth/api-keys", s.listAPIKeysHandler)
	r.Post("/auth/api-keys", s.createAPIKeyHandler)
	r.Delete("/auth/api-keys/{keyID}", s.deleteAPIKeyHandler)

	// Personal account overview & preferences
	r.Get("/me", s.getMyAccount)
	r.Route("/me/kobo", s.koboAccountRoutes)
	r.Route("/kobo-send", s.koboSendRoutes)
	r.Put("/me/preferences", s.putMyPreferences)
	r.Get("/me/devices", s.listMyDevices)
	r.Post("/me/devices/register", s.registerMyDevice)
	r.Patch("/me/devices/{deviceID}", s.patchMyDevice)
	r.Delete("/me/devices/{deviceID}", s.deleteMyDevice)
	r.Get("/me/client-connections", s.listMyClientConnections)
	r.Patch("/me/client-connections/{connID}", s.patchMyClientConnection)
	r.Delete("/me/client-connections/{connID}", s.deleteMyClientConnection)

	// Built-in bookshelf & reader endpoints available to any authorized user (library & NSFW visibility enforced per user)
	r.Group(func(cr chi.Router) {
		cr.Use(s.withCatalogRevisionHeader)
		cr.Get("/bookshelf/series", s.bookshelfSeries)
		cr.Get("/bookshelf/tags", s.bookshelfTags)
		cr.Get("/bookshelf/genres", s.bookshelfGenres)
		cr.Get("/bookshelf/versions/{seriesID}", s.bookshelfVersions)
		cr.Get("/bookshelf/series/{seriesID}/versions", s.bookshelfVersions)
		cr.Get("/bookshelf/continue-reading", s.bookshelfContinueReading)
		cr.Get("/bookshelf/history", s.bookshelfHistory)
		cr.Get("/series/{seriesID}/detail", s.seriesRichDetail)
		cr.Get("/books/{bookID}/detail", s.bookRichDetail)
	})
	r.Post("/books/{bookID}/unlock", s.unlockBookArchiveHandler)

	// Per-user Bangumi userscript pairing & Bangumi progress tracker
	r.Get("/bangumi/userscript.user.js", s.downloadBangumiUserscript)
	r.Post("/bangumi/userscript/pair-key", s.createUserscriptPairKey)
	r.Get("/bangumi/tracker", s.getBangumiTracker)
	r.Put("/bangumi/tracker/config", s.putBangumiTrackerConfig)
	r.Post("/bangumi/tracker/test", s.testBangumiTracker)
	r.Post("/bangumi/tracker/oauth/start", s.startBangumiTrackerOAuth)
	r.Get("/bangumi/tracker/oauth/callback", s.bangumiTrackerOAuthCallback)
	r.Get("/gdrive-accounts/oauth/callback", s.gdriveOAuthCallback)
	r.Post("/bangumi/tracker/oauth/exchange", s.exchangeBangumiTrackerOAuthCode)
	r.Post("/bangumi/tracker/oauth/refresh", s.refreshBangumiTrackerOAuth)
	r.Post("/series/{seriesID}/bangumi/tracker/retry", s.retrySeriesBangumiTracker)

	// Administrator-only management routes
	r.Group(func(ar chi.Router) {
		ar.Use(s.requireAdmin)
		s.metadataRoutes(ar)
		ar.Patch("/series/{seriesID}/oneshot-metadata", s.patchOneShotSeriesMetadata)

		// Multi-user management
		ar.Get("/users", s.adminListUsers)
		ar.Post("/users", s.adminCreateUser)
		ar.Put("/users/{userID}", s.adminUpdateUser)
		ar.Post("/users/{userID}/reset-password", s.adminResetUserPassword)
		ar.Post("/users/{userID}/kick", s.adminKickUserSessions)
		ar.Delete("/users/{userID}", s.adminDeleteUser)

		// Encrypted archive password vault management (plaintext passwords are admin-only)
		ar.Get("/archive-passwords", s.listArchivePasswordsHandler)
		ar.Delete("/archive-passwords", s.clearArchivePasswordsHandler)
		ar.Delete("/archive-passwords/{passwordID}", s.deleteArchivePasswordHandler)
		ar.Delete("/archive-passwords/bindings/{bookID}", s.deleteArchivePasswordBindingHandler)

		// Retained user data vault (admin-only full history management & restore)
		ar.Get("/retained-records", s.listRetainedRecordsHandler)
		ar.Post("/retained-records/restore-matched", s.restoreMatchedRetainedRecordsHandler)
		ar.Post("/retained-records/{recordID}/restore", s.restoreRetainedRecordHandler)
		ar.Delete("/retained-records/{recordID}", s.deleteRetainedRecordHandler)
		ar.Delete("/retained-records", s.clearRetainedRecordsHandler)

		// Agent Device Auth approval
		ar.Get("/agent/auth-requests/{requestID}", s.getAdminAgentAuthRequest)
		ar.Post("/agent/auth-requests/{requestID}/approve", s.approveAdminAgentAuthRequest)
		ar.Post("/agent/auth-requests/{requestID}/reject", s.rejectAdminAgentAuthRequest)

		// Status & 115 account
		ar.Get("/status", s.adminStatus)
		ar.Get("/account", s.getAccount)
		ar.Put("/account", s.putAccount)
		ar.Post("/account/test", s.testAccount)
		ar.Post("/account/refresh", s.refreshAccount)
		ar.Get("/115/folders", s.list115Folders)

		// Local & WebDAV storage sources
		ar.Get("/local/folders", s.listLocalFolders)
		s.registerWatchAdminRoutes(ar)
		ar.Get("/webdav-accounts", s.listWebDAVAccounts)
		ar.Post("/webdav-accounts", s.createWebDAVAccount)
		ar.Put("/webdav-accounts/{accountID}", s.updateWebDAVAccount)
		ar.Delete("/webdav-accounts/{accountID}", s.deleteWebDAVAccount)
		ar.Post("/webdav-accounts/test", s.testWebDAVAccount)
		ar.Get("/webdav-accounts/{accountID}/folders", s.listWebDAVFolders)

		// Google Drive storage sources
		ar.Get("/gdrive-accounts", s.listGDriveAccounts)
		ar.Post("/gdrive-accounts", s.createGDriveAccount)
		ar.Put("/gdrive-accounts/{accountID}", s.updateGDriveAccount)
		ar.Delete("/gdrive-accounts/{accountID}", s.deleteGDriveAccount)
		ar.Post("/gdrive-accounts/test", s.testGDriveAccount)
		ar.Post("/gdrive-accounts/oauth/start", s.startGDriveOAuth)
		ar.Get("/gdrive-accounts/{accountID}/folders", s.listGDriveFolders)

		// Remote mount upstream accounts (MangaAlpha / Suwayomi)
		s.registerRemoteMountAdminRoutes(ar)

		// Libraries, union refresh, schedules, pipelines, settings, scans, covers, maintenance, cache
		ar.With(s.withCatalogRevisionHeader).Get("/libraries", s.listLibraries)
		ar.Post("/libraries", s.createLibrary)
		ar.Put("/libraries/{libraryID}", s.updateLibrary)
		ar.Delete("/libraries/{libraryID}", s.deleteLibrary)
		ar.Post("/libraries/{libraryID}/union-refresh", s.refreshUnionLibrary)
		ar.Get("/schedules", s.listLibrarySchedules)
		ar.Put("/libraries/{libraryID}/schedule", s.putLibrarySchedule)
		ar.Get("/sweep-prefs", s.listLibrarySweepPrefs)
		ar.Put("/libraries/{libraryID}/sweep-pref", s.putLibrarySweepPref)
		ar.Post("/libraries/sweep", s.startLibrariesSweep)
		ar.Get("/pipelines", s.listPipelineRuns)
		ar.Post("/pipelines", s.startPipelineRun)
		ar.Post("/pipelines/{runID}/cancel", s.cancelPipelineRun)
		ar.Get("/settings", s.getSettings)
		ar.Put("/settings", s.putSettings)
		ar.Post("/system/port", s.postSystemPort)
		ar.Get("/scans", s.listScans)
		ar.Post("/scans", s.startScan)
		ar.Post("/scans/{runID}/cancel", s.cancelScan)
		ar.Get("/ingest-logs", s.listIngestLogs)
		ar.Get("/cover-jobs", s.listCoverJobs)
		ar.Post("/cover-jobs", s.startCoverJob)
		ar.Post("/cover-jobs/{runID}/cancel", s.cancelCoverJob)
		ar.Get("/maintenance-jobs", s.listMaintenanceJobs)
		ar.Post("/maintenance-jobs", s.startMaintenanceJob)
		ar.Post("/maintenance-jobs/{runID}/cancel", s.cancelMaintenanceJob)
		ar.Patch("/series/{seriesID}/oneshot", s.patchSeriesOneShot)
		ar.Post("/books/{bookID}/cover", s.putBookCustomCover)
		ar.Delete("/books/{bookID}/cover", s.deleteBookCustomCover)
		ar.Patch("/books/{bookID}/cover-source", s.patchBookCoverSource)
		ar.Post("/books/{bookID}/comicinfo/refresh", s.refreshBookComicInfo)
		ar.Post("/books/{bookID}/epub-mode", s.postBookEPUBMode)
		s.registerBookBangumiRoutes(ar, "manual")
		ar.Get("/cache", s.cacheStats)
		ar.Get("/kobo/queue", s.koboQueueStatus)
		ar.Delete("/cache/{cacheType}", s.clearCache)

		// Sanitized diagnostics log preview, verbose toggle, export & clear
		ar.Get("/diagnostics", s.getDiagnostics)
		ar.Put("/diagnostics/config", s.putDiagnosticsConfig)
		ar.Get("/diagnostics/export", s.exportDiagnostics)
		ar.Delete("/diagnostics", s.clearDiagnostics)

		// Official feedback center status, code binding, submission & telemetry
		ar.Get("/feedback/status", s.getFeedbackStatus)
		ar.Post("/feedback/bind", s.bindFeedbackCode)
		ar.Delete("/feedback/bind", s.unbindFeedbackCode)
		ar.Post("/feedback/submit", s.submitFeedback)
		ar.Put("/feedback/telemetry", s.putFeedbackTelemetry)
		ar.Get("/feedback/telemetry/preview", s.getFeedbackTelemetryPreview)

		// Cross-platform release update detection & self-update
		ar.Get("/update", s.getUpdateStatus)
		ar.Get("/update/status", s.getUpdateStatus)
		ar.Post("/update/check", s.postUpdateCheck)
		ar.Put("/update/config", s.putUpdateConfig)
		ar.Post("/update/apply", s.postUpdateApply)

		// Global Bangumi scraping, proxy & offline archive management
		ar.Get("/bangumi/status", s.bangumiStatus)
		ar.Put("/bangumi/config", s.putBangumiConfig)
		ar.Post("/bangumi/proxy/test", s.testBangumiProxy)
		ar.Get("/bangumi/subjects/{subjectID}/cover", s.bangumiSubjectCover)
		ar.Get("/bangumi/archive/source", s.getBangumiArchiveSource)
		ar.Put("/bangumi/archive/source", s.putBangumiArchiveSource)
		ar.Get("/bangumi/archive/schedule", s.getBangumiArchiveSchedule)
		ar.Put("/bangumi/archive/schedule", s.putBangumiArchiveSchedule)
		ar.Post("/bangumi/archive/update", s.startBangumiArchiveUpdate)
		ar.Post("/bangumi/archive/cancel", s.cancelBangumiArchiveUpdate)
		ar.Get("/bangumi/runs", s.listBangumiRuns)
		ar.Post("/bangumi/runs", s.startBangumiRun)
		ar.Post("/bangumi/runs/{runID}/cancel", s.cancelBangumiRun)
		ar.Get("/series/{seriesID}/bangumi/candidates", s.searchSeriesBangumi)
		ar.Post("/series/{seriesID}/bangumi/bind", s.bindSeriesBangumi)
		ar.Post("/series/{seriesID}/bangumi/auto", s.autoMatchSeriesBangumi)
		ar.Delete("/series/{seriesID}/bangumi/bind", s.clearSeriesBangumi)
	})
}

func (s *Server) adminStatus(w http.ResponseWriter, r *http.Request) {
	account, _ := s.store.Account(r.Context())
	webdavAccounts, _ := s.store.WebDAVAccounts(r.Context())
	gdriveAccounts, _ := s.store.GDriveAccounts(r.Context())
	remoteAccounts, _ := s.store.RemoteAccounts(r.Context())
	adminCtx := adminCatalogContext(r.Context())
	libraries, series, books, comicBytes, err := s.store.Counts(adminCtx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	hiddenLibraries, _ := s.store.HiddenLibraryCount(r.Context())
	nsfwSeries, _ := s.store.NSFWSeriesCount(adminCtx)
	showNSFW := s.store.ShowNSFW(r.Context())
	performance, err := s.store.GlobalPerformance(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	matched, unmatched, _, _ := s.store.ScrapeSummary(adminCtx)
	rt := s.RuntimeInfo()
	writeJSON(w, 200, map[string]any{
		"configured":      account.RefreshToken != "" || len(webdavAccounts) > 0 || len(gdriveAccounts) > 0 || len(remoteAccounts) > 0 || (libraries+hiddenLibraries) > 0,
		"configured115":   account.RefreshToken != "",
		"webdavAccounts":  len(webdavAccounts),
		"gdriveAccounts":  len(gdriveAccounts),
		"remoteAccounts":  len(remoteAccounts),
		"libraries":       libraries,
		"hiddenLibraries": hiddenLibraries,
		"series":          series,
		"books":           books,
		"comicBytes":      comicBytes,
		"bgmMatched":      matched,
		"bgmUnmatched":    unmatched,
		"showNsfw":        showNSFW,
		"nsfwSeries":      nsfwSeries,
		"version":         buildinfo.Version,
		"dataDir":         rt.DataDir,
		"port":            rt.Port,
		"listenPort":      rt.Port,
		"portManagedBy":   rt.PortManagedBy,
		"portEditable":    rt.PortManagedBy == "",
		"adminUrl":        localServiceURL(rt.Host, rt.Port),
		"mihonAddresses":  mihonAddresses(rt.Host, rt.Port),
		"performance":     performance,
	})
}

func localServiceURL(host string, port int) string {
	host = strings.TrimSpace(host)
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::", "[::]":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

func mihonAddresses(host string, port int) []string {
	host = strings.TrimSpace(host)
	if host != "" && host != "0.0.0.0" && host != "::" && host != "[::]" {
		return []string{localServiceURL(host, port)}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var result []string
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 ||
			isVirtualInterface(iface.Name) {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err != nil {
				continue
			}
			ip = ip.To4()
			if ip == nil || !ip.IsPrivate() {
				continue
			}
			url := "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(port))
			if _, ok := seen[url]; ok {
				continue
			}
			seen[url] = struct{}{}
			result = append(result, url)
		}
	}
	sort.Strings(result)
	return result
}

func isVirtualInterface(name string) bool {
	name = strings.ToLower(name)
	for _, prefix := range []string{
		"br-", "docker", "veth", "virbr", "vmnet", "vboxnet", "vethernet", "wsl",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// --- Libraries ---

type adminLibraryResponse struct {
	database.Library
	WatchStatus        *fswatch.LibraryWatchStatus         `json:"watchStatus,omitempty"`
	MountAccessSummary *database.LibraryMountAccessSummary `json:"mountAccessSummary,omitempty"`
}

func (s *Server) listLibraries(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.Libraries(r.Context(), false)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var statuses map[string]fswatch.LibraryWatchStatus
	if s.fsWatch != nil {
		statuses = s.fsWatch.Statuses()
	}
	accessSummaries, err := s.store.LibraryMountAccessSummaries(r.Context(), items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libMap := s.libraryPublicIDMap(r.Context())
	resp := make([]adminLibraryResponse, len(items))
	for i, item := range items {
		row := adminLibraryResponse{Library: publicLibraryWithMap(item, libMap)}
		if statuses != nil {
			if st, ok := statuses[item.ID]; ok {
				stCopy := st
				stCopy.LibraryID = item.PublicID()
				if stCopy.LastError != "" {
					stCopy.LastError = diagnostics.SanitizeText(stCopy.LastError)
				}
				row.WatchStatus = &stCopy
			}
		}
		if summary, ok := accessSummaries[item.ID]; ok {
			sumCopy := summary
			row.MountAccessSummary = &sumCopy
		}
		resp[i] = row
	}
	writeJSON(w, 200, resp)
}

func (s *Server) createLibrary(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name              string               `json:"name"`
		ProviderType      string               `json:"providerType"`
		RootCID           string               `json:"rootCid"`
		WebDAVAccountID   string               `json:"webdavAccountId"`
		GDriveAccountID   string               `json:"gdriveAccountId"`
		RemoteAccountID   string               `json:"remoteAccountId"`
		RemoteTargetID    string               `json:"remoteTargetId"`
		RootFolderID      string               `json:"rootFolderId"`
		RootPath          string               `json:"rootPath"`
		Enabled           *bool                `json:"enabled"`
		WatchEnabled      bool                 `json:"watchEnabled"`
		OneShot           bool                 `json:"oneShot"`
		OneshotsDirectory string               `json:"oneshotsDirectory"`
		CoverPolicy       string               `json:"coverPolicy"`
		MemberLibraryIDs  []string             `json:"memberLibraryIds"`
		Crypt             *libraryCryptRequest `json:"crypt"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	request.Name = strings.TrimSpace(request.Name)
	if request.Name == "" {
		writeError(w, 400, "INVALID_LIBRARY", "name is required")
		return
	}
	if !database.IsValidLibraryCoverPolicy(request.CoverPolicy) {
		writeError(w, 400, "INVALID_COVER_POLICY", "coverPolicy must be empty, metadata_first, or local_first")
		return
	}
	coverPolicy := database.NormalizeLibraryCoverPolicy(request.CoverPolicy)
	provider := strings.ToLower(strings.TrimSpace(request.ProviderType))
	if provider == "" {
		provider = database.Provider115
	}
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}

	if provider == database.ProviderUnion {
		memberIDs, err := s.store.ResolveLibraryIDs(r.Context(), request.MemberLibraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		lib, stats, err := s.store.CreateUnionLibraryWithCoverPolicy(r.Context(), request.Name, enabled, memberIDs, coverPolicy)
		if err != nil {
			writeError(w, 400, "INVALID_UNION_LIBRARY", err.Error())
			return
		}
		pubLib := s.publicLibrary(r.Context(), lib)
		stats.UnionLibraryID = pubLib.ID
		s.refreshRemoteMountWatchers()
		if s.sse != nil {
			s.sse.DisconnectLibraryMountSubscribers(memberIDs...)
			s.sse.PublishMatching("LibraryAdded", map[string]any{"libraryId": pubLib.ID}, func(uid string) bool {
				u, uErr := s.store.UserByID(r.Context(), uid)
				if uErr != nil || !u.Enabled {
					return false
				}
				return u.IsAdmin() || u.AllLibraries
			})
		}
		writeJSON(w, 201, map[string]any{
			"library": pubLib,
			"stats":   stats,
		})
		return
	}

	if database.IsRemoteMountProvider(provider) {
		if request.Crypt != nil && request.Crypt.Enabled {
			writeError(w, http.StatusBadRequest, "CRYPT_UNSUPPORTED_PROVIDER", "远端挂载书库不支持 Rclone Crypt 透明解密。")
			return
		}
		if request.WatchEnabled {
			writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_PROVIDER", "远端挂载书库不支持本地实时目录监听。")
			return
		}
		if request.OneShot || strings.TrimSpace(request.OneshotsDirectory) != "" {
			writeError(w, http.StatusBadRequest, "REMOTE_MOUNT_REGROUP_UNSUPPORTED", database.ErrRemoteMountRegroupUnsupported.Error())
			return
		}
	}

	var cryptSecret *database.LibraryCryptSecret
	if request.Crypt != nil && !database.IsRemoteMountProvider(provider) {
		sec, cErr := resolveLibraryCryptSecret(request.Crypt, nil)
		if cErr != nil {
			writeError(w, 400, "INVALID_CRYPT_CONFIG", cErr.Error())
			return
		}
		cryptSecret = &sec
	}
	if request.WatchEnabled && cryptSecret != nil && cryptSecret.Enabled {
		writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_CRYPT", "加密书库不支持实时单目录监听，请使用定时或手动全量扫库。")
		return
	}

	var item database.Library
	var dupQuery string
	var dupArgs []any
	newLibID := id.NewTSID()
	switch provider {
	case database.Provider115:
		rootCID := strings.TrimSpace(request.RootCID)
		if rootCID == "" {
			writeError(w, 400, "INVALID_LIBRARY", "rootCid is required for 115 libraries")
			return
		}
		item = database.Library{
			ID:           newLibID,
			ShortID:      newLibID,
			Name:         request.Name,
			ProviderType: database.Provider115,
			RootCID:      rootCID,
			Enabled:      enabled,
			OneShot:      request.OneShot,
		}
		dupQuery = `SELECT count(*) FROM libraries WHERE provider_type='115' AND root_cid=?`
		dupArgs = []any{rootCID}
	case database.ProviderLocal:
		cleanRoot, err := localfs.CleanRoot(request.RootPath)
		if err != nil {
			writeError(w, 400, "INVALID_LOCAL_PATH", err.Error())
			return
		}
		if status, code, msg, ok := s.validateLibraryWatchEnabled(database.ProviderLocal, cleanRoot, request.WatchEnabled); !ok {
			writeError(w, status, code, msg)
			return
		}
		locator := "local:" + cleanRoot
		item = database.Library{
			ID:           newLibID,
			ShortID:      newLibID,
			Name:         request.Name,
			ProviderType: database.ProviderLocal,
			RootCID:      locator,
			RootPath:     cleanRoot,
			Enabled:      enabled,
			WatchEnabled: request.WatchEnabled,
			OneShot:      request.OneShot,
		}
		dupQuery = `SELECT count(*) FROM libraries WHERE provider_type='local' AND (root_cid=? OR root_path=?)`
		dupArgs = []any{locator, cleanRoot}
	case database.ProviderWebDAV:
		accountID := strings.TrimSpace(request.WebDAVAccountID)
		if accountID == "" {
			writeError(w, 400, "INVALID_LIBRARY", "webdavAccountId is required for WebDAV libraries")
			return
		}
		if _, err := s.store.WebDAVAccount(r.Context(), accountID); err != nil {
			writeError(w, 400, "INVALID_WEBDAV_ACCOUNT", "Selected WebDAV account does not exist")
			return
		}
		cleanRemote := webdav.CleanRemotePath(request.RootPath)
		locator := "webdav:" + accountID + ":" + cleanRemote
		item = database.Library{
			ID:              newLibID,
			ShortID:         newLibID,
			Name:            request.Name,
			ProviderType:    database.ProviderWebDAV,
			RootCID:         locator,
			WebDAVAccountID: accountID,
			RootPath:        cleanRemote,
			Enabled:         enabled,
			OneShot:         request.OneShot,
		}
		dupQuery = `SELECT count(*) FROM libraries WHERE provider_type='webdav' AND (root_cid=? OR (webdav_account_id=? AND root_path=?))`
		dupArgs = []any{locator, accountID, cleanRemote}
	case database.ProviderGDrive:
		accountID := strings.TrimSpace(request.GDriveAccountID)
		if accountID == "" {
			writeError(w, 400, "INVALID_LIBRARY", "gdriveAccountId is required for Google Drive libraries")
			return
		}
		if _, err := s.store.GDriveAccount(r.Context(), accountID); err != nil {
			writeError(w, 400, "INVALID_GDRIVE_ACCOUNT", "Selected Google Drive account does not exist")
			return
		}
		cleanPath := "/" + strings.Trim(strings.ReplaceAll(strings.TrimSpace(request.RootPath), "\\", "/"), "/")
		rootFolderID := strings.TrimSpace(request.RootFolderID)
		var locator string
		if rootFolderID != "" && rootFolderID != "root" {
			locator = "gdrive:" + accountID + ":id:" + rootFolderID
		} else {
			locator = "gdrive:" + accountID + ":" + cleanPath
		}
		item = database.Library{
			ID:              newLibID,
			ShortID:         newLibID,
			Name:            request.Name,
			ProviderType:    database.ProviderGDrive,
			RootCID:         locator,
			GDriveAccountID: accountID,
			RootPath:        cleanPath,
			Enabled:         enabled,
			OneShot:         request.OneShot,
		}
		dupQuery = `SELECT count(*) FROM libraries WHERE provider_type='gdrive' AND root_cid=?`
		dupArgs = []any{locator}
	case database.ProviderRemoteMA, database.ProviderSuwayomi:
		accountID := strings.TrimSpace(request.RemoteAccountID)
		if accountID == "" {
			writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "remoteAccountId is required for remote mount libraries")
			return
		}
		acct, err := s.store.RemoteAccount(r.Context(), accountID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "Selected remote account does not exist")
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		if !database.RemoteAccountKindMatchesProvider(acct.Kind, provider) {
			writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "Selected remote account kind does not match library providerType")
			return
		}
		targetID := strings.TrimSpace(request.RemoteTargetID)
		if targetID == "" {
			writeError(w, http.StatusBadRequest, "INVALID_LIBRARY", "remoteTargetId is required for remote mount libraries")
			return
		}
		prefix := "remotema:"
		if provider == database.ProviderSuwayomi {
			prefix = "suwayomi:"
		}
		locator := prefix + accountID + ":" + targetID
		item = database.Library{
			ID:              newLibID,
			ShortID:         newLibID,
			Name:            request.Name,
			ProviderType:    provider,
			RootCID:         locator,
			RemoteAccountID: accountID,
			RemoteTargetID:  targetID,
			Enabled:         enabled,
		}
		dupQuery = `SELECT count(*) FROM libraries WHERE provider_type=? AND (root_cid=? OR (remote_account_id=? AND remote_target_id=?))`
		dupArgs = []any{provider, locator, accountID, targetID}
	default:
		writeError(w, 400, "INVALID_PROVIDER", "Unsupported providerType: "+provider)
		return
	}

	if request.WatchEnabled && provider != database.ProviderLocal {
		status, code, msg, _ := s.validateLibraryWatchEnabled(provider, "", true)
		writeError(w, status, code, msg)
		return
	}
	item.OneshotsDirectory = strings.TrimSpace(request.OneshotsDirectory)
	item.CoverPolicy = coverPolicy

	var existing int
	_ = s.store.DB().QueryRowContext(r.Context(), dupQuery, dupArgs...).Scan(&existing)
	if existing > 0 {
		writeError(w, 409, "LIBRARY_EXISTS", "This library root is already configured.")
		return
	}

	if err := s.store.UpsertLibrary(r.Context(), item); err != nil {
		if errors.Is(err, database.ErrWebDAVAccountNotFound) {
			writeError(w, 400, "INVALID_WEBDAV_ACCOUNT", "Selected WebDAV account does not exist")
		} else if errors.Is(err, database.ErrGDriveAccountNotFound) {
			writeError(w, 400, "INVALID_GDRIVE_ACCOUNT", "Selected Google Drive account does not exist")
		} else if errors.Is(err, database.ErrRemoteAccountNotFound) || errors.Is(err, database.ErrRemoteAccountKindMismatch) {
			writeError(w, 400, "INVALID_REMOTE_ACCOUNT", err.Error())
		} else if errors.Is(err, database.ErrCryptUnsupportedProvider) {
			writeError(w, 400, "CRYPT_UNSUPPORTED_PROVIDER", err.Error())
		} else if errors.Is(err, database.ErrLibraryWatchUnsupportedProvider) {
			writeError(w, 400, "WATCH_UNSUPPORTED_PROVIDER", err.Error())
		} else if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, 409, "LIBRARY_EXISTS", "This library root is already configured.")
		} else {
			s.writeDBError(w, r, err)
		}
		return
	}
	if cryptSecret != nil {
		if err := s.store.UpdateLibraryCryptSecret(r.Context(), item.ID, *cryptSecret, false); err != nil {
			if errors.Is(err, database.ErrCryptUnsupportedProvider) {
				writeError(w, 400, "CRYPT_UNSUPPORTED_PROVIDER", err.Error())
				return
			}
			s.writeDBError(w, r, err)
			return
		}
	}
	item, _ = s.store.Library(r.Context(), item.ID)
	if item.WatchEnabled && item.Enabled {
		s.syncFSWatchAsync()
	}
	if item.IsRemoteMount() {
		s.refreshRemoteMountWatchers()
	}
	writeJSON(w, 201, s.publicLibrary(r.Context(), item))
}

type libraryUpdateResponse struct {
	database.Library
	Regrouped          bool `json:"regrouped,omitempty"`
	RegroupMovedBooks  int  `json:"regroupMovedBooks,omitempty"`
	RegroupNeedsRescan bool `json:"regroupNeedsRescan,omitempty"`
}

func (s *Server) updateLibrary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	item, err := s.store.LibraryBasic(ctx, chi.URLParam(r, "libraryID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var request struct {
		Name              *string              `json:"name"`
		Enabled           *bool                `json:"enabled"`
		WatchEnabled      *bool                `json:"watchEnabled"`
		OneShot           *bool                `json:"oneShot"`
		OneshotsDirectory *string              `json:"oneshotsDirectory"`
		CoverPolicy       *string              `json:"coverPolicy"`
		MemberLibraryIDs  *[]string            `json:"memberLibraryIds"`
		Crypt             *libraryCryptRequest `json:"crypt"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	var cryptSecret *database.LibraryCryptSecret
	if request.Crypt != nil && item.EffectiveProvider() != database.ProviderUnion {
		if database.IsRemoteMountProvider(item.EffectiveProvider()) {
			if request.Crypt.Enabled {
				writeError(w, http.StatusBadRequest, "CRYPT_UNSUPPORTED_PROVIDER", "远端挂载书库不支持 Rclone Crypt 透明解密。")
				return
			}
		} else {
			existingSec, _ := s.store.LibraryCryptSecret(ctx, item.ID)
			sec, cErr := resolveLibraryCryptSecret(request.Crypt, &existingSec)
			if cErr != nil {
				writeError(w, 400, "INVALID_CRYPT_CONFIG", cErr.Error())
				return
			}
			cryptSecret = &sec
		}
	}
	var memberIDs []string
	if request.MemberLibraryIDs != nil {
		resolved, rErr := s.store.ResolveLibraryIDs(ctx, *request.MemberLibraryIDs)
		if rErr != nil {
			s.writeDBError(w, r, rErr)
			return
		}
		memberIDs = resolved
	}
	s.saveLibraryUpdateWithCrypt(w, r, item, request.Name, request.Enabled, request.WatchEnabled, request.OneShot, request.OneshotsDirectory, request.CoverPolicy, memberIDs, cryptSecret)
}

func (s *Server) saveLibraryUpdate(w http.ResponseWriter, r *http.Request, item database.Library,
	name *string, enabled, oneShot *bool, directory, coverPolicy *string, memberIDs []string) {
	s.saveLibraryUpdateWithCrypt(w, r, item, name, enabled, nil, oneShot, directory, coverPolicy, memberIDs, nil)
}

func (s *Server) saveLibraryUpdateWithCrypt(w http.ResponseWriter, r *http.Request, item database.Library,
	name *string, enabled, watchEnabled, oneShot *bool, directory, coverPolicy *string, memberIDs []string, cryptSecret *database.LibraryCryptSecret) {
	ctx := r.Context()
	isUnion := item.EffectiveProvider() == database.ProviderUnion
	invalidCode := "INVALID_LIBRARY"
	if isUnion {
		invalidCode = "INVALID_UNION_LIBRARY"
	}
	if name != nil && strings.TrimSpace(*name) == "" {
		writeError(w, 400, invalidCode, "name is required")
		return
	}
	if coverPolicy != nil {
		if !database.IsValidLibraryCoverPolicy(*coverPolicy) {
			writeError(w, 400, "INVALID_COVER_POLICY", "coverPolicy must be empty, metadata_first, or local_first")
			return
		}
		normalized := database.NormalizeLibraryCoverPolicy(*coverPolicy)
		coverPolicy = &normalized
	}
	effectiveCryptEnabled := item.CryptEnabled
	if cryptSecret != nil {
		effectiveCryptEnabled = cryptSecret.Enabled
	}
	if watchEnabled != nil && *watchEnabled {
		if effectiveCryptEnabled {
			writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_CRYPT", "加密书库不支持实时单目录监听，请使用定时或手动全量扫库。")
			return
		}
		if status, code, msg, ok := s.validateLibraryWatchEnabled(item.EffectiveProvider(), item.RootPath, true); !ok {
			writeError(w, status, code, msg)
			return
		}
	}

	var updated database.Library
	var regroup database.RegroupResult
	var err error
	if isUnion {
		updated, _, regroup, err = s.store.UpdateUnionLibraryWithCoverPolicy(ctx, item.ID, name, enabled,
			memberIDs, oneShot, directory, coverPolicy)
	} else {
		updated, regroup, err = s.store.UpdatePhysicalLibraryWithCoverPolicy(ctx, item.ID, name, enabled, oneShot, directory, coverPolicy)
	}
	switch {
	case errors.Is(err, database.ErrInvalidCoverPolicy):
		writeError(w, 400, "INVALID_COVER_POLICY", err.Error())
	case errors.Is(err, database.ErrRemoteMountRegroupUnsupported):
		writeError(w, 400, "REMOTE_MOUNT_REGROUP_UNSUPPORTED", err.Error())
	case errors.Is(err, database.ErrLibraryScanActive):
		writeError(w, 409, "SCAN_ACTIVE", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "NOT_FOUND", "Library not found.")
	case errors.Is(err, database.ErrUnionMemberOneShot), errors.Is(err, database.ErrInvalidUnionMembers),
		errors.Is(err, database.ErrUnionNestedMember), errors.Is(err, database.ErrUnionMemberOwned),
		errors.Is(err, database.ErrUnionOneShotMismatch), errors.Is(err, database.ErrUnionVirtualMember):
		writeError(w, 400, invalidCode, err.Error())
	case err != nil:
		s.writeDBError(w, r, err)
	default:
		if cryptSecret != nil && !isUnion {
			if cErr := s.store.UpdateLibraryCryptSecret(ctx, updated.ID, *cryptSecret, false); cErr != nil {
				if errors.Is(cErr, database.ErrCryptUnsupportedProvider) {
					writeError(w, http.StatusBadRequest, "CRYPT_UNSUPPORTED_PROVIDER", cErr.Error())
					return
				}
				s.writeDBError(w, r, cErr)
				return
			}
		}
		if watchEnabled != nil && !isUnion {
			if wErr := s.store.SetLibraryWatchEnabled(ctx, updated.ID, *watchEnabled); wErr != nil {
				if errors.Is(wErr, database.ErrLibraryWatchUnsupportedProvider) {
					writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_PROVIDER", wErr.Error())
					return
				}
				if errors.Is(wErr, database.ErrLibraryWatchUnsupportedCrypt) {
					writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_CRYPT", wErr.Error())
					return
				}
				s.writeDBError(w, r, wErr)
				return
			}
		}
		if (watchEnabled != nil || cryptSecret != nil) && !isUnion {
			if refreshed, rErr := s.store.Library(ctx, updated.ID); rErr == nil {
				updated = refreshed
			}
		}
		if item.Enabled && !updated.Enabled {
			s.cancelLibraryJobs(ctx, updated.ID)
			s.sse.DisconnectLibraryMountSubscribers(updated.ID)
			if isUnion {
				s.cancelUnionMemberPipelines(ctx, item.UnionLayers, updated.UnionLayers)
			}
		} else if !item.Enabled && updated.Enabled && s.metadata != nil {
			s.metadata.RefreshGalleryTitlesAsync()
		}
		if isUnion && len(updated.UnionLayers) > 0 {
			enrolledIDs := make([]string, 0, len(updated.UnionLayers))
			for _, layer := range updated.UnionLayers {
				if layer.MemberLibraryID != "" {
					enrolledIDs = append(enrolledIDs, layer.MemberLibraryID)
				}
			}
			s.sse.DisconnectLibraryMountSubscribers(enrolledIDs...)
		}
		if !isUnion && (watchEnabled != nil || item.Enabled != updated.Enabled || item.WatchEnabled != updated.WatchEnabled) {
			if !updated.Enabled || !updated.WatchEnabled {
				s.stopLibraryWatch(updated.ID)
			} else {
				s.syncFSWatchAsync()
			}
		}
		if isUnion || item.IsRemoteMount() || updated.IsRemoteMount() {
			s.refreshRemoteMountWatchers()
		}
		if isUnion || regroup.Regrouped {
			s.NotifyRemoteLibrarySynced(updated.ID)
			if !isUnion && regroup.Regrouped {
				if parentID, isSub, pErr := s.store.UnionParentLibraryID(ctx, updated.ID); pErr == nil && isSub && parentID != "" {
					s.NotifyRemoteLibrarySynced(parentID)
				}
			}
		}
		writeJSON(w, 200, libraryUpdateResponse{
			Library: s.publicLibrary(ctx, updated), Regrouped: regroup.Regrouped, RegroupMovedBooks: regroup.MovedBooks, RegroupNeedsRescan: regroup.NeedsRescan,
		})
	}
}

func (s *Server) cancelUnionMemberPipelines(ctx context.Context, layerGroups ...[]database.UnionLayer) {
	if s.pipelines == nil {
		return
	}
	seen := make(map[string]struct{})
	for _, layers := range layerGroups {
		for _, layer := range layers {
			if layer.MemberLibraryID == "" {
				continue
			}
			if _, ok := seen[layer.MemberLibraryID]; ok {
				continue
			}
			seen[layer.MemberLibraryID] = struct{}{}
			s.pipelines.CancelLibrary(ctx, layer.MemberLibraryID)
		}
	}
}

func (s *Server) cancelLibraryJobs(ctx context.Context, libraryID string) {
	s.stopLibraryWatch(libraryID)
	if s.pipelines != nil {
		s.pipelines.CancelLibrary(ctx, libraryID)
	}
	if s.metadata != nil {
		s.metadata.CancelLibrary(libraryID)
	}
	if s.scanner != nil {
		s.scanner.CancelLibrary(ctx, libraryID)
	}
	if s.ingest != nil {
		s.ingest.CancelLibrary(libraryID)
	}
	if s.covers != nil {
		s.covers.CancelLibrary(ctx, libraryID)
	}
	if s.bangumi != nil {
		s.bangumi.CancelLibrary(ctx, libraryID)
	}
	if s.tasks != nil {
		s.tasks.CancelLibrary(ctx, libraryID)
	}
}

func (s *Server) deleteLibrary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rawLibraryID := chi.URLParam(r, "libraryID")
	libraryID, err := s.store.ResolveLibraryID(ctx, rawLibraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			libraryID = rawLibraryID
		} else {
			s.writeDBError(w, r, err)
			return
		}
	}
	var active int
	if err := s.store.DB().QueryRowContext(ctx, `
SELECT count(*) FROM scan_runs WHERE library_id=? AND status IN ('queued','running')`,
		libraryID).Scan(&active); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if active > 0 {
		writeError(w, 409, "SCAN_ACTIVE", "Cancel the active or queued scan before deleting this Library.")
		return
	}
	var inUnion int
	if err := s.store.DB().QueryRowContext(ctx, `
SELECT count(*) FROM union_layers WHERE member_library_id=?`,
		libraryID).Scan(&inUnion); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if inUnion > 0 {
		writeError(w, 409, "LIBRARY_IN_UNION", database.ErrLibraryInUnion.Error())
		return
	}
	var (
		unionLayers []database.UnionLayer
		wasRemote   bool
	)
	if lib, err := s.store.LibraryBasic(ctx, libraryID); err == nil {
		if lib.EffectiveProvider() == database.ProviderUnion {
			unionLayers = lib.UnionLayers
			wasRemote = true
		} else if lib.IsRemoteMount() {
			wasRemote = true
		}
	}
	retainUserRecords, err := parseDeleteLibraryRetainOption(w, r)
	if err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	s.cancelLibraryJobs(ctx, libraryID)
	s.sse.DisconnectLibraryMountSubscribers(libraryID)
	if len(unionLayers) > 0 {
		s.cancelUnionMemberPipelines(ctx, unionLayers)
	}
	if err := s.store.DeleteLibraryWithOptions(ctx, libraryID, database.DeleteLibraryOptions{
		RetainUserRecords: retainUserRecords,
	}); err != nil {
		if errors.Is(err, database.ErrLibraryInUnion) {
			writeError(w, 409, "LIBRARY_IN_UNION", err.Error())
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	s.stopLibraryWatch(libraryID)
	if wasRemote {
		s.refreshRemoteMountWatchers()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) refreshUnionLibrary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	libraryID := chi.URLParam(r, "libraryID")
	lib, err := s.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if lib.EffectiveProvider() != database.ProviderUnion {
		writeError(w, 400, "NOT_UNION_LIBRARY", "Target library is not a union library.")
		return
	}
	stats, err := s.store.RefreshUnionLibrary(ctx, lib.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.NotifyRemoteLibrarySynced(lib.ID)
	updated, _ := s.store.Library(ctx, lib.ID)
	pubUpdated := s.publicLibrary(ctx, updated)
	stats.UnionLibraryID = pubUpdated.ID
	writeJSON(w, 200, map[string]any{
		"library": pubUpdated,
		"stats":   stats,
	})
}

func (s *Server) listLibrarySchedules(w http.ResponseWriter, r *http.Request) {
	schedules, err := s.store.LibrarySchedules(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"timezone":  time.Now().Location().String(),
		"schedules": s.publicLibrarySchedules(r.Context(), schedules),
	})
}

func (s *Server) putLibrarySchedule(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	libraryID, err := s.store.ResolveLibraryID(ctx, chi.URLParam(r, "libraryID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req database.LibrarySchedule
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.ScanMemberLibraryIDs) > 0 {
		resolved, rErr := s.store.ResolveLibraryIDs(ctx, req.ScanMemberLibraryIDs)
		if rErr != nil {
			s.writeDBError(w, r, rErr)
			return
		}
		req.ScanMemberLibraryIDs = resolved
	}
	req.LibraryID = libraryID
	saved, err := s.store.UpsertLibrarySchedule(ctx, req)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Library not found.")
			return
		}
		writeError(w, 400, "INVALID_SCHEDULE", err.Error())
		return
	}
	writeJSON(w, 200, s.publicLibrarySchedule(ctx, saved))
}

func (s *Server) listPipelineRuns(w http.ResponseWriter, r *http.Request) {
	if s.pipelines == nil {
		runs, err := s.store.PipelineRuns(r.Context(), intQuery(r, "limit", 30))
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		writeJSON(w, 200, s.publicPipelineRuns(r.Context(), runs))
		return
	}
	runs, err := s.pipelines.Runs(r.Context(), intQuery(r, "limit", 30))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, s.publicPipelineRuns(r.Context(), runs))
}

func (s *Server) startPipelineRun(w http.ResponseWriter, r *http.Request) {
	if s.pipelines == nil {
		writeError(w, 503, "PIPELINE_UNAVAILABLE", "Pipeline service is not initialized.")
		return
	}
	var req struct {
		LibraryID string `json:"libraryId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.LibraryID) == "" {
		writeError(w, 400, "INVALID_REQUEST", "libraryId is required")
		return
	}
	ctx := r.Context()
	internalLibID, err := s.store.ResolveLibraryID(ctx, req.LibraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	run, err := s.pipelines.Start(ctx, internalLibID, "manual")
	if err != nil {
		status, code := 409, "PIPELINE_START_FAILED"
		if errors.Is(err, sql.ErrNoRows) {
			status, code = 404, "NOT_FOUND"
		} else if errors.Is(err, pipeline.ErrAlreadyQueued) {
			status, code = 409, "PIPELINE_ACTIVE"
		}
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, 202, s.publicPipelineRun(ctx, run))
}

func (s *Server) cancelPipelineRun(w http.ResponseWriter, r *http.Request) {
	if s.pipelines == nil {
		writeError(w, 404, "NOT_FOUND", "Pipeline service unavailable.")
		return
	}
	if err := s.pipelines.Cancel(r.Context(), chi.URLParam(r, "runID")); err != nil {
		writeError(w, 404, "NOT_FOUND", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
