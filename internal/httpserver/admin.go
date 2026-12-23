// Admin and account management routes enforce requireAdmin RBAC, CSRF/session boundaries,
// outbound timeout budgets, and redacted diagnostics/feedback responses.
// INVARIANT(§3.4, §5.6, §5.14)

package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/updater"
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
		"configured":      account.RefreshToken != "" || len(webdavAccounts) > 0 || (libraries+hiddenLibraries) > 0,
		"configured115":   account.RefreshToken != "",
		"webdavAccounts":  len(webdavAccounts),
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

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request) {
	account, err := s.store.Account(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"hasAccessToken":  account.AccessToken != "",
		"hasRefreshToken": account.RefreshToken != "",
		"updatedAt":       account.UpdatedAt,
	})
}

func (s *Server) putAccount(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	existing, _ := s.store.Account(r.Context())
	newRefreshProvided := strings.TrimSpace(request.RefreshToken) != ""
	if strings.TrimSpace(request.AccessToken) == "" && !newRefreshProvided {
		request.AccessToken = existing.AccessToken
	}
	if strings.TrimSpace(request.RefreshToken) == "" {
		request.RefreshToken = existing.RefreshToken
	}
	info, err := s.client.SaveAndTest(r.Context(), request.AccessToken, request.RefreshToken)
	if err != nil {
		writeError(w, http.StatusBadGateway, "ONEONEFIVE_AUTH_FAILED", err.Error())
		return
	}
	writeJSON(w, 200, info)
}

func (s *Server) testAccount(w http.ResponseWriter, r *http.Request) {
	info, err := s.client.Test(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "ONEONEFIVE_AUTH_FAILED", err.Error())
		return
	}
	writeJSON(w, 200, info)
}

func (s *Server) refreshAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.client.RefreshToken(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, "ONEONEFIVE_AUTH_FAILED", err.Error())
		return
	}
	info, err := s.client.Test(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "ONEONEFIVE_AUTH_FAILED", err.Error())
		return
	}
	writeJSON(w, 200, info)
}

type folder115Item struct {
	ID       string `json:"id"`
	FileID   string `json:"fileId"`
	ParentID string `json:"parentId"`
	Name     string `json:"name"`
	PickCode string `json:"pickCode"`
	IsDir    bool   `json:"isDir"`
}

func filter115Folders(files []oneonefive.File) []folder115Item {
	folders := make([]folder115Item, 0)
	for _, file := range files {
		if !file.IsDir {
			continue
		}
		fid := strings.TrimSpace(file.ID)
		if fid == "" {
			continue
		}
		folders = append(folders, folder115Item{
			ID:       fid,
			FileID:   fid,
			ParentID: file.ParentID,
			Name:     file.Name,
			PickCode: file.PickCode,
			IsDir:    true,
		})
	}
	return folders
}

func (s *Server) list115Folders(w http.ResponseWriter, r *http.Request) {
	cid := strings.TrimSpace(r.URL.Query().Get("cid"))
	if cid == "" {
		cid = "0"
	}
	files, err := s.client.ListDirectory(r.Context(), cid)
	if err != nil {
		writeError(w, http.StatusBadGateway, "ONEONEFIVE_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"cid": cid, "folders": filter115Folders(files)})
}

func (s *Server) listLocalFolders(w http.ResponseWriter, r *http.Request) {
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	current, parent, folders, err := localfs.BrowseDirectories(rawPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, "LOCAL_BROWSE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current": current,
		"parent":  parent,
		"folders": folders,
	})
}

// --- WebDAV Account Management ---

func (s *Server) listWebDAVAccounts(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.WebDAVAccounts(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

type webdavAccountRequest struct {
	Name          string  `json:"name"`
	BaseURL       string  `json:"baseUrl"`
	Username      string  `json:"username"`
	Password      string  `json:"password"`
	InsecureTLS   bool    `json:"insecureTls"`
	RatePerSecond float64 `json:"ratePerSecond"`
}

func (s *Server) createWebDAVAccount(w http.ResponseWriter, r *http.Request) {
	var req webdavAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	cleanURL, err := webdav.ValidateBaseURL(req.BaseURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_WEBDAV_URL", err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_WEBDAV_NAME", "name is required")
		return
	}
	item, err := s.store.UpsertWebDAVAccount(r.Context(), database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			Name:          strings.TrimSpace(req.Name),
			BaseURL:       cleanURL,
			Username:      strings.TrimSpace(req.Username),
			InsecureTLS:   req.InsecureTLS,
			RatePerSecond: req.RatePerSecond,
		},
		Password: req.Password,
	}, false)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) updateWebDAVAccount(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountID")
	if _, err := s.store.WebDAVAccount(r.Context(), accountID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "WebDAV account not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req webdavAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	cleanURL, err := webdav.ValidateBaseURL(req.BaseURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_WEBDAV_URL", err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_WEBDAV_NAME", "name is required")
		return
	}
	item, err := s.store.UpsertWebDAVAccount(r.Context(), database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            accountID,
			Name:          strings.TrimSpace(req.Name),
			BaseURL:       cleanURL,
			Username:      strings.TrimSpace(req.Username),
			InsecureTLS:   req.InsecureTLS,
			RatePerSecond: req.RatePerSecond,
		},
		Password: req.Password,
	}, true)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) deleteWebDAVAccount(w http.ResponseWriter, r *http.Request) {
	err := s.store.DeleteWebDAVAccount(r.Context(), chi.URLParam(r, "accountID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "WebDAV 账号不存在或已被删除。")
			return
		}
		var inUseErr *database.WebDAVAccountInUseError
		if errors.As(err, &inUseErr) {
			msg := "无法删除该 WebDAV 账号：仍有书库正在使用，请先在「书库管理」中移除对应书库。"
			if len(inUseErr.Libraries) > 0 {
				msg = "无法删除该 WebDAV 账号，以下书库仍在使用：" + strings.Join(inUseErr.Libraries, "、") + "。请先在「书库管理」中移除对应书库。"
			}
			writeError(w, http.StatusConflict, "WEBDAV_IN_USE", msg)
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testWebDAVAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID            string  `json:"id"`
		BaseURL       string  `json:"baseUrl"`
		Username      string  `json:"username"`
		Password      string  `json:"password"`
		InsecureTLS   bool    `json:"insecureTls"`
		RatePerSecond float64 `json:"ratePerSecond"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var secret database.WebDAVAccountSecret
	if req.ID != "" && req.BaseURL == "" {
		var err error
		secret, err = s.store.WebDAVAccountSecret(r.Context(), req.ID)
		if err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "WebDAV account not found.")
			return
		}
	} else {
		cleanURL, err := webdav.ValidateBaseURL(req.BaseURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_WEBDAV_URL", err.Error())
			return
		}
		password := req.Password
		if password == "" && req.ID != "" {
			if existing, err := s.store.WebDAVAccountSecret(r.Context(), req.ID); err == nil {
				if sameSchemeAndHost(cleanURL, existing.BaseURL) {
					password = existing.Password
				} else if existing.Password != "" {
					writeError(w, http.StatusBadRequest, "PASSWORD_REQUIRED", "修改 WebDAV 服务器地址后，请重新输入密码再测试连接。")
					return
				}
			}
		}
		secret = database.WebDAVAccountSecret{
			WebDAVAccount: database.WebDAVAccount{
				BaseURL:       cleanURL,
				Username:      strings.TrimSpace(req.Username),
				InsecureTLS:   req.InsecureTLS,
				RatePerSecond: req.RatePerSecond,
			},
			Password: password,
		}
	}
	if err := s.webdav.TestConnection(r.Context(), secret); err != nil {
		writeError(w, http.StatusBadGateway, "WEBDAV_TEST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) listWebDAVFolders(w http.ResponseWriter, r *http.Request) {
	secret, err := s.store.WebDAVAccountSecret(r.Context(), chi.URLParam(r, "accountID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "WebDAV account not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	remoteDir := r.URL.Query().Get("path")
	current, parent, folders, err := s.webdav.ListFolders(r.Context(), secret, remoteDir)
	if err != nil {
		writeError(w, http.StatusBadGateway, "WEBDAV_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current": current,
		"parent":  parent,
		"folders": folders,
	})
}

// --- Libraries ---

type adminLibraryResponse struct {
	database.Library
	WatchStatus *fswatch.LibraryWatchStatus `json:"watchStatus,omitempty"`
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
		resp[i] = row
	}
	writeJSON(w, 200, resp)
}

func (s *Server) createLibrary(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name              string   `json:"name"`
		ProviderType      string   `json:"providerType"`
		RootCID           string   `json:"rootCid"`
		WebDAVAccountID   string   `json:"webdavAccountId"`
		RootPath          string   `json:"rootPath"`
		Enabled           *bool    `json:"enabled"`
		WatchEnabled      bool     `json:"watchEnabled"`
		OneShot           bool     `json:"oneShot"`
		OneshotsDirectory string   `json:"oneshotsDirectory"`
		CoverPolicy       string   `json:"coverPolicy"`
		MemberLibraryIDs  []string `json:"memberLibraryIds"`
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
		if s.sse != nil {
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
		} else if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, 409, "LIBRARY_EXISTS", "This library root is already configured.")
		} else {
			s.writeDBError(w, r, err)
		}
		return
	}
	item, _ = s.store.Library(r.Context(), item.ID)
	if item.WatchEnabled && item.Enabled {
		s.syncFSWatchAsync()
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
		Name              *string   `json:"name"`
		Enabled           *bool     `json:"enabled"`
		WatchEnabled      *bool     `json:"watchEnabled"`
		OneShot           *bool     `json:"oneShot"`
		OneshotsDirectory *string   `json:"oneshotsDirectory"`
		CoverPolicy       *string   `json:"coverPolicy"`
		MemberLibraryIDs  *[]string `json:"memberLibraryIds"`
	}
	if !decodeJSON(w, r, &request) {
		return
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
	s.saveLibraryUpdateWithWatch(w, r, item, request.Name, request.Enabled, request.WatchEnabled, request.OneShot, request.OneshotsDirectory, request.CoverPolicy, memberIDs)
}

func (s *Server) saveLibraryUpdate(w http.ResponseWriter, r *http.Request, item database.Library,
	name *string, enabled, oneShot *bool, directory, coverPolicy *string, memberIDs []string) {
	s.saveLibraryUpdateWithWatch(w, r, item, name, enabled, nil, oneShot, directory, coverPolicy, memberIDs)
}

func (s *Server) saveLibraryUpdateWithWatch(w http.ResponseWriter, r *http.Request, item database.Library,
	name *string, enabled, watchEnabled, oneShot *bool, directory, coverPolicy *string, memberIDs []string) {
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
	if watchEnabled != nil && *watchEnabled {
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
	case errors.Is(err, database.ErrLibraryScanActive):
		writeError(w, 409, "SCAN_ACTIVE", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "NOT_FOUND", "Library not found.")
	case errors.Is(err, database.ErrUnionMemberOneShot), errors.Is(err, database.ErrInvalidUnionMembers),
		errors.Is(err, database.ErrUnionNestedMember), errors.Is(err, database.ErrUnionMemberOwned),
		errors.Is(err, database.ErrUnionOneShotMismatch):
		writeError(w, 400, invalidCode, err.Error())
	case err != nil:
		s.writeDBError(w, r, err)
	default:
		if watchEnabled != nil && !isUnion {
			if wErr := s.store.SetLibraryWatchEnabled(ctx, updated.ID, *watchEnabled); wErr != nil {
				if errors.Is(wErr, database.ErrLibraryWatchUnsupportedProvider) {
					writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_PROVIDER", wErr.Error())
					return
				}
				s.writeDBError(w, r, wErr)
				return
			}
			if refreshed, rErr := s.store.Library(ctx, updated.ID); rErr == nil {
				updated = refreshed
			}
		}
		if item.Enabled && !updated.Enabled {
			s.cancelLibraryJobs(ctx, updated.ID)
			if isUnion {
				s.cancelUnionMemberPipelines(ctx, item.UnionLayers, updated.UnionLayers)
			}
		} else if !item.Enabled && updated.Enabled && s.metadata != nil {
			s.metadata.RefreshGalleryTitlesAsync()
		}
		if !isUnion && (watchEnabled != nil || item.Enabled != updated.Enabled) {
			if !updated.Enabled || !updated.WatchEnabled {
				s.stopLibraryWatch(updated.ID)
			} else {
				s.syncFSWatchAsync()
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
	var unionLayers []database.UnionLayer
	if lib, err := s.store.LibraryBasic(ctx, libraryID); err == nil && lib.EffectiveProvider() == database.ProviderUnion {
		unionLayers = lib.UnionLayers
	}
	retainUserRecords, err := parseDeleteLibraryRetainOption(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	s.cancelLibraryJobs(ctx, libraryID)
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

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.Settings(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	settings[database.LowBandwidthPolicyKey] = database.NormalizeLowBandwidthPolicy(settings[database.LowBandwidthPolicyKey])
	settings[database.DefaultCoverPolicyKey] = database.NormalizeDefaultCoverPolicy(settings[database.DefaultCoverPolicyKey])
	settings[database.EinkServerOffloadEnabledKey] = strconv.FormatBool(database.NormalizeEinkServerOffloadEnabled(settings[database.EinkServerOffloadEnabledKey]))
	for key, fallback := range koboSettingDefaults {
		if _, ok := settings[key]; !ok {
			settings[key] = fallback
		}
	}
	rt := s.RuntimeInfo()
	portStr := strconv.Itoa(rt.Port)
	settings["listen_port"] = portStr
	settings["port"] = portStr
	settings["listenPort"] = portStr
	settings["portManagedBy"] = rt.PortManagedBy
	settings["portEditable"] = strconv.FormatBool(rt.PortManagedBy == "")
	writeJSON(w, 200, settings)
}

func portManagedReason(managedBy string) string {
	switch managedBy {
	case "cli":
		return "当前监听端口由启动参数 --port 指定，不支持在管理后台修改。"
	case "env":
		return "当前监听端口由环境变量 FK115_PORT 指定，不支持在管理后台修改。"
	case "docker":
		return "当前运行在 Docker 容器中，监听端口由容器映射管理，不支持在管理后台修改。"
	case "android":
		return "当前运行在 Android 本机内置模式，监听端口由客户端管理，不支持在管理后台修改。"
	default:
		return "当前监听端口由运行环境托管，不支持在管理后台修改。"
	}
}

func (s *Server) postSystemPort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port int `json:"port"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	rt := s.RuntimeInfo()
	if rt.PortManagedBy != "" {
		writeError(w, http.StatusConflict, "PORT_MANAGED", portManagedReason(rt.PortManagedBy))
		return
	}
	if req.Port < 1024 || req.Port > 65535 {
		writeError(w, http.StatusBadRequest, "INVALID_PORT", "监听端口必须在 1024 到 65535 之间。")
		return
	}
	prevPort := rt.Port
	if req.Port == prevPort {
		writeJSON(w, http.StatusOK, map[string]any{
			"port":         prevPort,
			"previousPort": prevPort,
			"restarted":    false,
		})
		return
	}
	switcher := s.portSwitcher()
	if switcher == nil {
		writeError(w, http.StatusServiceUnavailable, "PORT_SWITCH_UNAVAILABLE", "当前运行模式不支持在线切换端口。")
		return
	}
	if err := switcher(r.Context(), req.Port); err != nil {
		switch {
		case errors.Is(err, ErrPortManaged):
			writeError(w, http.StatusConflict, "PORT_MANAGED", portManagedReason(s.RuntimeInfo().PortManagedBy))
		case errors.Is(err, ErrPortInvalid):
			writeError(w, http.StatusBadRequest, "INVALID_PORT", "监听端口必须在 1024 到 65535 之间。")
		case errors.Is(err, ErrPortInUse):
			writeError(w, http.StatusConflict, "PORT_IN_USE", fmt.Sprintf("端口 %d 已被占用，请更换其他端口。", req.Port))
		case errors.Is(err, ErrServerShuttingDown):
			writeError(w, http.StatusServiceUnavailable, "SERVER_SHUTTING_DOWN", "服务正在关闭或重启，请稍后再试。")
		default:
			writeError(w, http.StatusInternalServerError, "PORT_SWITCH_FAILED", "切换监听端口失败。")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"port":         req.Port,
		"previousPort": prevPort,
		"restarted":    false,
	})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if !decodeJSON(w, r, &raw) {
		return
	}
	normalizeShowNSFWSettingAlias(raw)
	request := make(map[string]string, len(raw))
	for key, value := range raw {
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			var flag bool
			if _, isKobo := koboSettingDefaults[key]; isKobo && string(value) != "null" {
				text = string(value)
				request[key] = text
				continue
			}
			if key == "api_rate_burst" {
				var burstNum int64
				if json.Unmarshal(value, &burstNum) == nil {
					request[key] = strconv.FormatInt(burstNum, 10)
					continue
				}
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "api_rate_burst must be an integer between 1 and 20")
				return
			}
			if (key != "show_nsfw" && key != database.EinkServerOffloadEnabledKey) || json.Unmarshal(value, &flag) != nil {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "Invalid value for "+key)
				return
			}
			text = strconv.FormatBool(flag)
		}
		request[key] = text
	}
	allowed := map[string]bool{
		"api_rate_per_second":                   true,
		"api_rate_burst":                        true,
		"range_block_size":                      true,
		"range_cache_max_bytes":                 true,
		"page_cache_max_bytes":                  true,
		"page_prefetch_count":                   true,
		"max_page_size":                         true,
		"volume_index_prefetch_enabled":         true,
		"volume_index_prefetch_remaining_pages": true,
		"downurl_ttl_seconds":                   true,
		"rar_index_block_size":                  true,
		"rar_max_dictionary_size":               true,
		"show_nsfw":                             true,
		database.LowBandwidthPolicyKey:          true,
		database.DefaultCoverPolicyKey:          true,
		database.EinkServerOffloadEnabledKey:    true,
	}
	nonNegativeIntegers := map[string]bool{
		"range_block_size": true, "range_cache_max_bytes": true,
		"page_cache_max_bytes": true, "page_prefetch_count": true,
		"max_page_size": true, "downurl_ttl_seconds": true,
		"rar_index_block_size": true, "rar_max_dictionary_size": true,
	}
	for key, value := range request {
		if _, isKobo := koboSettingDefaults[key]; isKobo {
			normalized, ok := normalizeKoboSetting(key, value)
			if !ok {
				writeError(w, 400, "INVALID_SETTING", "Invalid value for "+key)
				return
			}
			request[key] = normalized
			continue
		}
		if !allowed[key] {
			writeError(w, 400, "INVALID_SETTING", "Unknown setting: "+key)
			return
		}
		if strings.TrimSpace(value) == "" {
			writeError(w, 400, "INVALID_SETTING", "Setting value cannot be empty: "+key)
			return
		}
		if key == database.LowBandwidthPolicyKey && value != database.NormalizeLowBandwidthPolicy(value) {
			writeError(w, http.StatusBadRequest, "INVALID_SETTING", "low_bandwidth_policy must be off, default_on or force_on")
			return
		}
		if key == database.DefaultCoverPolicyKey {
			if !database.IsValidDefaultCoverPolicy(value) {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "default_cover_policy must be metadata_first or local_first")
				return
			}
			request[key] = database.NormalizeDefaultCoverPolicy(value)
			continue
		}
		if key == database.EinkServerOffloadEnabledKey {
			parsed, ok := database.ParseStrictBoolSetting(value)
			if !ok {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", key+" must be true or false")
				return
			}
			request[key] = strconv.FormatBool(parsed)
			continue
		}
		if key == "volume_index_prefetch_enabled" || key == "show_nsfw" {
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				writeError(w, 400, "INVALID_SETTING", key+" must be true or false")
				return
			}
			request[key] = strconv.FormatBool(parsed)
			continue
		}
		if key == "api_rate_burst" {
			number, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil || number < oneonefive.MinRateBurst || number > oneonefive.MaxRateBurst {
				writeError(w, http.StatusBadRequest, "INVALID_SETTING", "api_rate_burst must be an integer between 1 and 20")
				return
			}
			request[key] = strconv.FormatInt(number, 10)
			continue
		}
		if key == "volume_index_prefetch_remaining_pages" {
			number, err := strconv.ParseInt(value, 10, 64)
			if err != nil || number < 1 || number > 100 {
				writeError(w, 400, "INVALID_SETTING",
					"Volume index prefetch remaining pages must be between 1 and 100.")
				return
			}
			continue
		}
		if nonNegativeIntegers[key] {
			number, err := strconv.ParseInt(value, 10, 64)
			if err != nil || number < 0 {
				writeError(w, 400, "INVALID_SETTING", "Setting must be a non-negative integer: "+key)
				return
			}
		}
	}
	s.koboSettingsMu.Lock()
	defer s.koboSettingsMu.Unlock()
	for key, value := range request {
		if err := s.store.SetSetting(r.Context(), key, value); err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	if value, ok := request["range_cache_max_bytes"]; ok {
		limit, _ := strconv.ParseInt(value, 10, 64)
		if err := s.cache.EnforceLimit(r.Context(), cache.TypeRange, limit); err != nil {
			writeError(w, 500, "CACHE_LIMIT_FAILED", err.Error())
			return
		}
	}
	if value, ok := request["page_cache_max_bytes"]; ok {
		limit, _ := strconv.ParseInt(value, 10, 64)
		if err := s.cache.EnforceLimit(r.Context(), cache.TypePage, limit); err != nil {
			writeError(w, 500, "CACHE_LIMIT_FAILED", err.Error())
			return
		}
	}
	if s.kobo != nil {
		if value, ok := request["kobo_convert_qps"]; ok {
			qps, _ := strconv.ParseFloat(value, 64)
			if err := s.kobo.Queue.SetQPS(qps); err != nil {
				writeError(w, 500, "KOBO_QUEUE_FAILED", "Unable to update Kobo conversion QPS.")
				return
			}
		}
		if value, ok := request["kobo_cache_max_gib"]; ok {
			gib, _ := strconv.ParseInt(value, 10, 64)
			err := s.kobo.Cache.SetMaxBytes(gib * koboGiB)
			// A failed eviction can still change the reported usage.
			s.InvalidateAdminCacheUsage()
			if err != nil {
				writeError(w, 500, "CACHE_LIMIT_FAILED", "Unable to update the Kobo cache limit.")
				return
			}
		}
	}
	if s.client != nil {
		s.client.Reload(r.Context())
	}
	s.getSettings(w, r)
}

func normalizeShowNSFWSettingAlias[T any](settings map[string]T) {
	if value, ok := settings["showNsfw"]; ok {
		if _, canonical := settings["show_nsfw"]; !canonical {
			settings["show_nsfw"] = value
		}
		delete(settings, "showNsfw")
	}
}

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

const adminCacheUsageTTL = 15 * time.Second

type adminCacheUsage struct {
	mu      sync.Mutex
	cleanup atomic.Uint64
	load    singleflight.Group
	entry   adminCacheUsageEntry
}

type adminCacheUsageRevision struct {
	pages, covers, indexes, admin uint64
}

type adminCacheUsageEntry struct {
	revision adminCacheUsageRevision
	until    time.Time
	value    map[string]any
}

func (c *adminCacheUsage) lookup(revision adminCacheUsageRevision) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry.revision == revision && time.Now().Before(c.entry.until) {
		return c.entry.value
	}
	return nil
}

func (s *Server) cacheUsageRevision() adminCacheUsageRevision {
	return adminCacheUsageRevision{
		s.cache.StatsCleanupRevision(), s.thumbs.StatsCleanupRevision(),
		s.store.ArchiveIndexCleanupRevision(), s.cacheUsage.cleanup.Load(),
	}
}

// InvalidateAdminCacheUsage forces the next cache stats request to recompute usage.
func (s *Server) InvalidateAdminCacheUsage() {
	s.cacheUsage.cleanup.Add(1)
}

func (s *Server) cacheStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	revision := s.cacheUsageRevision()
	if hit := s.cacheUsage.lookup(revision); hit != nil {
		writeJSON(w, 200, hit)
		return
	}
	ch := s.cacheUsage.load.DoChan(fmt.Sprint(revision), func() (any, error) {
		if hit := s.cacheUsage.lookup(revision); hit != nil {
			return hit, nil
		}
		calc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		stats, err := s.queryCacheStats(calc)
		if err == nil {
			s.cacheUsage.mu.Lock()
			if revision == s.cacheUsageRevision() {
				s.cacheUsage.entry = adminCacheUsageEntry{revision, time.Now().Add(adminCacheUsageTTL), stats}
			}
			s.cacheUsage.mu.Unlock()
		}
		return stats, err
	})
	select {
	case <-ctx.Done():
	case res := <-ch:
		if res.Err != nil {
			s.writeDBError(w, r, res.Err)
			return
		}
		writeJSON(w, 200, res.Val)
	}
}

func (s *Server) queryCacheStats(ctx context.Context) (map[string]any, error) {
	rollup, err := s.store.AdminCacheDBRollup(ctx)
	if err != nil {
		return nil, err
	}
	stats := []database.CacheStats{
		{Type: cache.TypeRange, Files: rollup.RangeFiles, Bytes: rollup.RangeBytes},
		{Type: cache.TypePage, Files: rollup.PageFiles, Bytes: rollup.PageBytes},
	}
	thumbnailStats := thumbnail.Stats{
		Files: rollup.ThumbFiles,
		Bytes: rollup.ThumbBytes,
	}
	bgmThumbStats, _ := s.thumbs.BangumiStats(ctx)
	var koboCache any
	if s.kobo != nil {
		kStats := s.kobo.Cache.Stats()
		koboCache = map[string]any{"count": kStats.FileCount, "sizeBytes": kStats.TotalBytes, "maxBytes": kStats.MaxBytes}
	}
	return map[string]any{
		"entries":          stats,
		"archiveIndexes":   rollup.ArchiveIndexes,
		"zipIndexes":       rollup.ArchiveIndexes,
		"seriesThumbnails": thumbnailStats,
		"bangumiCovers":    bgmThumbStats,
		"koboCache":        koboCache,
	}, nil
}

func (s *Server) writeCacheClearError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || (r != nil && errors.Is(r.Context().Err(), context.Canceled)) ||
		errors.Is(err, context.DeadlineExceeded) || (r != nil && errors.Is(r.Context().Err(), context.DeadlineExceeded)) ||
		database.SQLiteErrorCode(err) != 0 {
		s.writeDBErrorMessage(w, r, err, "failed to clear cache")
		return
	}
	method, urlPath, routePath := "", "", ""
	if r != nil {
		method, urlPath = r.Method, redactRequestLogPath(r)
		routePath = diagnosticRouteForRequest(r, urlPath)
	}
	if s.logger != nil {
		s.logger.Error("cache clear failed", "method", method, "path", urlPath, "error", err)
	}
	if rec := s.diagnosticsRecorder(); rec != nil {
		rec.Record(diagnostics.Event{
			Level:     diagnostics.LevelError,
			Component: "http",
			Stage:     "cache_clear",
			Action:    "clear",
			Code:      "CACHE_CLEAR_FAILED",
			Status:    http.StatusInternalServerError,
			Detail:    "failed to clear cache",
			Meta: map[string]any{
				"method": method,
				"route":  routePath,
			},
		})
	}
	writeError(w, http.StatusInternalServerError, "CACHE_CLEAR_FAILED", "failed to clear cache")
}

func (s *Server) clearCache(w http.ResponseWriter, r *http.Request) {
	cacheType := chi.URLParam(r, "cacheType")
	if cacheType == "kobo" || (cacheType == "all" && s.kobo != nil) {
		if s.kobo == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer s.InvalidateAdminCacheUsage()
		if err := s.kobo.Cache.Clear(); err != nil {
			s.writeCacheClearError(w, r, err)
			return
		}
		if cacheType == "kobo" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if cacheType == "archive" || cacheType == "zip" {
		defer s.InvalidateAdminCacheUsage()
		err := s.store.ClearArchiveIndexes(r.Context())
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if cacheType == "thumbnail" {
		defer s.InvalidateAdminCacheUsage()
		if err := s.thumbs.Clear(r.Context()); err != nil {
			s.writeCacheClearError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if cacheType == "bangumi" {
		defer s.InvalidateAdminCacheUsage()
		if err := s.thumbs.ClearBangumiCovers(r.Context()); err != nil {
			s.writeCacheClearError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if cacheType != cache.TypeRange && cacheType != cache.TypePage && cacheType != "all" {
		writeError(w, 400, "INVALID_CACHE_TYPE", "Use range, page, archive, thumbnail, bangumi, or all.")
		return
	}
	defer s.InvalidateAdminCacheUsage()
	if err := s.cache.Clear(r.Context(), cacheType); err != nil {
		s.writeCacheClearError(w, r, err)
		return
	}
	if cacheType == "all" {
		_ = s.store.ClearArchiveIndexes(r.Context())
		_, _ = s.store.DB().ExecContext(r.Context(), `DELETE FROM downurl_cache`)
		if err := s.thumbs.Clear(r.Context()); err != nil {
			s.writeCacheClearError(w, r, err)
			return
		}
		_ = s.thumbs.ClearBangumiCovers(r.Context())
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

	bookDTOList := make([]any, 0, len(books))
	bookExtras := make(map[string]any, len(books))
	libPubID := library.PublicID()
	for _, b := range books {
		bm := bookMetas[b.ID]
		bookProgress, hasProgress := bookProgresses[b.ID]
		dto := bookDTOWithLibraryPublicID(b, series, libPubID, meta, bookProgress, hasProgress, bm)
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
	return map[string]any{
		"book":                 bookDTOWithLibraryPublicID(book, series, libPubID, seriesMeta, progress, hasProgress, bookMeta),
		"rawBookMeta":          rawBookMeta,
		"seriesId":             series.PublicID(),
		"seriesTitle":          seriesMeta.Title,
		"seriesBangumiBound":   seriesMeta.BgmSubjectID != nil && *seriesMeta.BgmSubjectID > 0,
		"originalSeries":       series.Name,
		"libraryId":            libPubID,
		"libraryName":          library.Name,
		"providerType":         library.ProviderType,
		"webdavAccountName":    library.WebDAVAccountName,
		"unionSources":         unionSources,
		"relativePath":         webBookPath(series, book),
		"archiveType":          webArchiveType(book.Name),
		"bookFormat":           inferBookFormat(book.Name),
		"epubLayout":           epubLayout,
		"epubModeOverride":     bookEPUBModeOverride(book),
		"readingDirectionHint": bookReadingDirectionHint(book),
		"fileDownloadUrl":      bookEPUBFileDownloadURL(book),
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
		s.archiveErrorForBook(w, book.PublicID(), listErr)
		return
	}
	book, err = s.store.BookByID(ctx, book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"bookId":               book.PublicID(),
		"epubModeOverride":     bookEPUBModeOverride(book),
		"epubLayout":           bookEPUBLayout(book),
		"pageCount":            len(pages),
		"readingDirectionHint": bookReadingDirectionHint(book),
		"fileDownloadUrl":      bookEPUBFileDownloadURL(book),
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
