package httpserver

import (
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// --- Admin User Management Handlers ---

func (s *Server) adminListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libMap := s.libraryPublicIDMap(r.Context())
	for i := range users {
		users[i] = publicUserWithMap(users[i], libMap)
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username            string   `json:"username"`
		Password            string   `json:"password"`
		AllLibraries        *bool    `json:"allLibraries"`
		AllowedLibraryIDs   []string `json:"allowedLibraryIds"`
		MountableLibraryIDs []string `json:"mountableLibraryIds"`
		AllowNSFW           bool     `json:"allowNsfw"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	allowedIDs, err := s.resolveOptionalLibraryIDs(r.Context(), req.AllowedLibraryIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	mountableIDs, err := s.resolveOptionalLibraryIDs(r.Context(), req.MountableLibraryIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	allLibs := false
	if req.AllLibraries != nil {
		allLibs = *req.AllLibraries
	}
	created, err := s.store.CreateUser(r.Context(), database.CreateUserInput{
		Username:            req.Username,
		Password:            req.Password,
		AllLibraries:        allLibs,
		AllowedLibraryIDs:   allowedIDs,
		MountableLibraryIDs: mountableIDs,
		AllowNSFW:           req.AllowNSFW,
	})
	if err != nil {
		switch {
		case errors.Is(err, database.ErrDuplicateUsername):
			writeError(w, http.StatusConflict, "DUPLICATE_USERNAME", "该用户名已存在")
		case errors.Is(err, database.ErrInvalidUsername), errors.Is(err, database.ErrWeakPassword):
			writeError(w, http.StatusBadRequest, "INVALID_CREDENTIALS", err.Error())
		case errors.Is(err, database.ErrAdminOnlyLibraryForbidden):
			writeError(w, http.StatusBadRequest, "ADMIN_ONLY_LIBRARY_FORBIDDEN", "远端挂载的 MangaAlpha 书库仅对管理员可见，不可分配给普通子账号。")
		case errors.Is(err, database.ErrLibraryNotMountable):
			writeError(w, http.StatusBadRequest, "MOUNT_FORBIDDEN", "仅实体物理书库允许开放下级挂载（联合库与远端挂载库不支持）。")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, publicUserWithMap(created, s.libraryPublicIDMap(r.Context())))
}

func (s *Server) adminUpdateUser(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(chi.URLParam(r, "userID"))
	var req struct {
		Username            *string   `json:"username"`
		Enabled             *bool     `json:"enabled"`
		AllLibraries        *bool     `json:"allLibraries"`
		AllowedLibraryIDs   *[]string `json:"allowedLibraryIds"`
		MountableLibraryIDs *[]string `json:"mountableLibraryIds"`
		AllowNSFW           *bool     `json:"allowNsfw"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var allowedIDs *[]string
	if req.AllowedLibraryIDs != nil {
		resolved, err := s.resolveOptionalLibraryIDs(r.Context(), *req.AllowedLibraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		allowedIDs = &resolved
	}
	var mountableIDs *[]string
	if req.MountableLibraryIDs != nil {
		resolved, err := s.resolveOptionalLibraryIDs(r.Context(), *req.MountableLibraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		mountableIDs = &resolved
	}
	updated, err := s.store.UpdateUser(r.Context(), userID, database.UpdateUserInput{
		Username:            req.Username,
		Enabled:             req.Enabled,
		AllLibraries:        req.AllLibraries,
		AllowedLibraryIDs:   allowedIDs,
		MountableLibraryIDs: mountableIDs,
		AllowNSFW:           req.AllowNSFW,
	})
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "用户不存在")
		case errors.Is(err, database.ErrCannotModifyAdmin):
			writeError(w, http.StatusBadRequest, "CANNOT_MODIFY_ADMIN", "主管理员账号不允许被停用或降权")
		case errors.Is(err, database.ErrDuplicateUsername):
			writeError(w, http.StatusConflict, "DUPLICATE_USERNAME", "该用户名已存在")
		case errors.Is(err, database.ErrInvalidUsername):
			writeError(w, http.StatusBadRequest, "INVALID_USERNAME", err.Error())
		case errors.Is(err, database.ErrAdminOnlyLibraryForbidden):
			writeError(w, http.StatusBadRequest, "ADMIN_ONLY_LIBRARY_FORBIDDEN", "远端挂载的 MangaAlpha 书库仅对管理员可见，不可分配给普通子账号。")
		case errors.Is(err, database.ErrLibraryNotMountable):
			writeError(w, http.StatusBadRequest, "MOUNT_FORBIDDEN", "仅实体物理书库允许开放下级挂载（联合库与远端挂载库不支持）。")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	if !updated.Enabled || req.AllLibraries != nil || req.AllowedLibraryIDs != nil || req.MountableLibraryIDs != nil || req.AllowNSFW != nil {
		s.sse.DisconnectUser(updated.ID)
	}
	writeJSON(w, http.StatusOK, publicUserWithMap(updated, s.libraryPublicIDMap(r.Context())))
}

func (s *Server) adminResetUserPassword(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(chi.URLParam(r, "userID"))
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.store.ResetUserPassword(r.Context(), userID, req.Password); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "用户不存在")
		case errors.Is(err, database.ErrCannotModifyAdmin):
			writeError(w, http.StatusBadRequest, "CANNOT_MODIFY_ADMIN", "主管理员密码请通过「账号与 API Key」使用当前密码修改")
		case errors.Is(err, database.ErrWeakPassword):
			writeError(w, http.StatusBadRequest, "WEAK_PASSWORD", err.Error())
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	s.clearClientConnectionThrottleForUser(userID)
	s.sse.DisconnectUser(userID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) adminKickUserSessions(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(chi.URLParam(r, "userID"))
	if _, err := s.store.UserByID(r.Context(), userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "用户不存在")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	n, err := s.store.KickUserSessions(r.Context(), userID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.sse.DisconnectUser(userID)
	writeJSON(w, http.StatusOK, map[string]any{"kickedSessions": n})
}

func (s *Server) adminDeleteUser(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(chi.URLParam(r, "userID"))
	if err := s.store.DeleteUser(r.Context(), userID); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "用户不存在")
		case errors.Is(err, database.ErrCannotModifyAdmin):
			writeError(w, http.StatusBadRequest, "CANNOT_MODIFY_ADMIN", "主管理员账号不允许删除")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	s.clearClientConnectionThrottleForUser(userID)
	s.sse.DisconnectUser(userID)
	w.WriteHeader(http.StatusNoContent)
}

// --- Authenticated Self-Service Handlers (/admin/api/me*) ---

func (s *Server) getMyAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	principal, _ := s.currentPrincipal(r)
	user, err := s.store.UserByID(r.Context(), principal.UserID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	mode, policy, err := s.store.UserLowBandwidth(r.Context(), user.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	scope := user.Scope()
	libs, err := s.store.AuthorizedVisibleLibrariesBasic(database.WithUserScope(r.Context(), scope))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libMap := s.libraryPublicIDMap(r.Context())
	authorizedLibs := make([]map[string]any, 0, len(libs))
	visibleLibs := make([]map[string]any, 0, len(libs))
	hiddenLibIDs := make([]string, 0)
	for _, lib := range libs {
		pubID := lib.PublicID()
		info := map[string]any{
			"id":                pubID,
			"name":              lib.Name,
			"providerType":      lib.ProviderType,
			"webdavAccountName": lib.WebDAVAccountName,
			"gdriveAccountName": lib.GDriveAccountName,
			"remoteAccountName": lib.RemoteAccountName,
		}
		_, hidden := scope.HiddenLibraries[lib.ID]
		if hidden {
			hiddenLibIDs = append(hiddenLibIDs, pubID)
		} else {
			visibleLibs = append(visibleLibs, info)
		}
		entry := maps.Clone(info)
		entry["hidden"] = hidden
		authorizedLibs = append(authorizedLibs, entry)
	}
	origin := s.requestOrigin(r)
	rt := s.RuntimeInfo()
	localURL := localServiceURL(rt.Host, rt.Port)
	lanURLs := mihonAddresses(rt.Host, rt.Port)
	baseURL := origin
	if baseURL == "" {
		baseURL = localURL
	}
	device, err := s.store.UserDeviceProfile(r.Context(), principal.UserID, requestDeviceID(r))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	result := map[string]any{
		"user": publicUserWithMap(user, libMap),
		"preferences": accountPreferences(database.UserPreferences{
			AllowNSFW: user.AllowNSFW, ShowNSFW: user.ShowNSFW,
			HiddenLibraryIDs: hiddenLibIDs, LowBandwidthMode: mode,
		}, policy),
		"isAdmin":             user.IsAdmin(),
		"effectiveNsfw":       user.EffectiveShowNSFW(),
		"visibleLibraries":    visibleLibs,
		"authorizedLibraries": authorizedLibs,
		"hiddenLibraryIds":    hiddenLibIDs,
		"clients": map[string]any{
			"origin":          origin,
			"localUrl":        localURL,
			"lanUrls":         lanURLs,
			"komgaUrl":        baseURL,
			"koreaderOpdsUrl": strings.TrimRight(baseURL, "/") + "/api/opds/v1.2",
			"komgaOpdsUrl":    strings.TrimRight(baseURL, "/") + "/opds/v1.2/catalog",
		},
	}
	if device != nil {
		result["currentDevice"] = device
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) putMyPreferences(w http.ResponseWriter, r *http.Request) {
	principal, _ := s.currentPrincipal(r)
	var req struct {
		ShowNSFW              *bool     `json:"showNsfw"`
		HiddenLibraryIDs      *[]string `json:"hiddenLibraryIds"`
		LowBandwidthMode      *bool     `json:"lowBandwidthMode"`
		ClearLowBandwidthMode *bool     `json:"clearLowBandwidthMode"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var hiddenIDs *[]string
	if req.HiddenLibraryIDs != nil {
		resolved, err := s.resolveOptionalLibraryIDs(r.Context(), *req.HiddenLibraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		hiddenIDs = &resolved
	}
	prefs, err := s.store.UpdateUserPreferences(r.Context(), principal.UserID, req.ShowNSFW, hiddenIDs, req.LowBandwidthMode, req.ClearLowBandwidthMode != nil && *req.ClearLowBandwidthMode)
	if err != nil {
		if errors.Is(err, database.ErrNSFWNotAllowed) {
			writeError(w, http.StatusForbidden, "NSFW_NOT_ALLOWED", "管理员未向当前账号授予 NSFW 访问权限")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if prefs.HiddenLibraryIDs != nil {
		prefs.HiddenLibraryIDs = publicIDSlice(s.libraryPublicIDMap(r.Context()), prefs.HiddenLibraryIDs)
	}
	policy, err := s.store.LowBandwidthPolicy(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	response := accountPreferences(prefs, policy)
	writeJSON(w, http.StatusOK, struct {
		accountPreferenceResponse
		Preferences accountPreferenceResponse `json:"preferences"`
	}{response, response})
}

type accountPreferenceResponse struct {
	database.UserPreferences
	LowBandwidthMode      *bool  `json:"lowBandwidthMode"`
	LowBandwidthPolicy    string `json:"lowBandwidthPolicy"`
	LowBandwidthEffective bool   `json:"lowBandwidthEffective"`
}

func accountPreferences(prefs database.UserPreferences, policy string) accountPreferenceResponse {
	return accountPreferenceResponse{
		UserPreferences: prefs, LowBandwidthMode: prefs.LowBandwidthMode,
		LowBandwidthPolicy: policy, LowBandwidthEffective: database.EffectiveLowBandwidth(policy, prefs.LowBandwidthMode),
	}
}
