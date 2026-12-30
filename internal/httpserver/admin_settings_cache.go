// Admin storage source accounts, system settings, port hot-switch, and cache usage/clear
// handlers enforce redacted error/diagnostics responses and credential boundaries.
// INVARIANT(§5.6)

package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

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

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.Settings(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	settings[database.LowBandwidthPolicyKey] = database.NormalizeLowBandwidthPolicy(settings[database.LowBandwidthPolicyKey])
	settings[database.DefaultCoverPolicyKey] = database.NormalizeDefaultCoverPolicy(settings[database.DefaultCoverPolicyKey])
	settings[database.CoverSizePresetKey] = database.NormalizeCoverSizePreset(settings[database.CoverSizePresetKey])
	settings[database.EinkServerOffloadEnabledKey] = strconv.FormatBool(database.NormalizeEinkServerOffloadEnabled(settings[database.EinkServerOffloadEnabledKey]))
	settings[database.AllowDownstreamMountKey] = strconv.FormatBool(database.NormalizeAllowDownstreamMount(settings[database.AllowDownstreamMountKey]))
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

const (
	minAPIRatePerSecond = 0.05
	maxAPIRatePerSecond = 1000.0
)

var nonNegativeIntSettings = map[string]bool{
	"range_block_size":        true,
	"range_cache_max_bytes":   true,
	"page_cache_max_bytes":    true,
	"page_prefetch_count":     true,
	"max_page_size":           true,
	"downurl_ttl_seconds":     true,
	"rar_index_block_size":    true,
	"rar_max_dictionary_size": true,
}

func decodeSettingsPatchMap(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, defaultMaxRequestBodyBytes))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		if writeMaxBytesError(w, err) {
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return nil, false
	}
	if raw == nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Settings payload must be a JSON object.")
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if writeMaxBytesError(w, err) {
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "unexpected trailing JSON content")
		return nil, false
	}
	normalizeShowNSFWSettingAlias(raw)
	return raw, true
}

func parseStrictInt64Setting(v any) (int64, bool) {
	var raw string
	switch typed := v.(type) {
	case string:
		raw = strings.TrimSpace(typed)
	case json.Number:
		raw = strings.TrimSpace(string(typed))
	default:
		return 0, false
	}
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil
}

func parseStrictFloat64Setting(v any) (float64, bool) {
	var raw string
	switch typed := v.(type) {
	case string:
		raw = strings.TrimSpace(typed)
	case json.Number:
		raw = strings.TrimSpace(string(typed))
	default:
		return 0, false
	}
	if raw == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func parseStrictBoolSettingValue(v any) (bool, bool) {
	switch typed := v.(type) {
	case bool:
		return typed, true
	case string:
		return database.ParseStrictBoolSetting(typed)
	default:
		return false, false
	}
}

func parseBoolSettingValue(v any) (bool, bool) {
	switch typed := v.(type) {
	case bool:
		return typed, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(typed))
		return b, err == nil
	default:
		return false, false
	}
}

func normalizeKoboSettingValue(key string, v any) (string, bool) {
	switch key {
	case "kobo_base_url", "kobo_compat_host":
		s, ok := v.(string)
		if !ok {
			return "", false
		}
		return normalizeKoboSetting(key, s)
	case "kobo_offline_compat_enabled", kobo.SettingAutoPreconvertEnabled:
		b, ok := parseBoolSettingValue(v)
		if !ok {
			return "", false
		}
		return strconv.FormatBool(b), true
	case "kobo_convert_qps":
		qps, ok := parseStrictFloat64Setting(v)
		if !ok || qps <= 0 {
			return "", false
		}
		return strconv.FormatFloat(qps, 'f', -1, 64), true
	default:
		n, ok := parseStrictInt64Setting(v)
		if !ok {
			return "", false
		}
		return normalizeKoboSetting(key, strconv.FormatInt(n, 10))
	}
}

type settingValidator func(v any) (string, string)

func validateAPIRatePerSecond(v any) (string, string) {
	num, ok := parseStrictFloat64Setting(v)
	if !ok || num < minAPIRatePerSecond || num > maxAPIRatePerSecond {
		return "", "api_rate_per_second must be a finite number between 0.05 and 1000"
	}
	return strconv.FormatFloat(num, 'f', -1, 64), ""
}

func validateAPIRateBurst(v any) (string, string) {
	num, ok := parseStrictInt64Setting(v)
	if !ok || num < oneonefive.MinRateBurst || num > oneonefive.MaxRateBurst {
		return "", "api_rate_burst must be an integer between 1 and 20"
	}
	return strconv.FormatInt(num, 10), ""
}

func validatePrefetchRemainingPages(v any) (string, string) {
	num, ok := parseStrictInt64Setting(v)
	if !ok || num < 1 || num > 100 {
		return "", "Volume index prefetch remaining pages must be between 1 and 100."
	}
	return strconv.FormatInt(num, 10), ""
}

func validateLowBandwidthPolicy(v any) (string, string) {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" || s != database.NormalizeLowBandwidthPolicy(s) {
		return "", "low_bandwidth_policy must be off, default_on or force_on"
	}
	return s, ""
}

func validateDefaultCoverPolicy(v any) (string, string) {
	s, ok := v.(string)
	if !ok || !database.IsValidDefaultCoverPolicy(s) {
		return "", "default_cover_policy must be metadata_first or local_first"
	}
	return database.NormalizeDefaultCoverPolicy(s), ""
}

func validateCoverSizePreset(v any) (string, string) {
	s, ok := v.(string)
	if !ok || !database.IsValidCoverSizePreset(s) {
		return "", "cover_size_preset must be compact, hd, or uhd"
	}
	return database.NormalizeCoverSizePreset(s), ""
}

func makeStrictBoolValidator(key string) settingValidator {
	return func(v any) (string, string) {
		b, ok := parseStrictBoolSettingValue(v)
		if !ok {
			return "", key + " must be true or false"
		}
		return strconv.FormatBool(b), ""
	}
}

func makeBoolValidator(key string) settingValidator {
	return func(v any) (string, string) {
		b, ok := parseBoolSettingValue(v)
		if !ok {
			return "", key + " must be true or false"
		}
		return strconv.FormatBool(b), ""
	}
}

var explicitSettingValidators = map[string]settingValidator{
	"api_rate_per_second":                   validateAPIRatePerSecond,
	"api_rate_burst":                        validateAPIRateBurst,
	"volume_index_prefetch_remaining_pages": validatePrefetchRemainingPages,
	database.LowBandwidthPolicyKey:          validateLowBandwidthPolicy,
	database.DefaultCoverPolicyKey:          validateDefaultCoverPolicy,
	database.CoverSizePresetKey:             validateCoverSizePreset,
	database.EinkServerOffloadEnabledKey:    makeStrictBoolValidator(database.EinkServerOffloadEnabledKey),
	database.AllowDownstreamMountKey:        makeStrictBoolValidator(database.AllowDownstreamMountKey),
	"show_nsfw":                             makeBoolValidator("show_nsfw"),
	"volume_index_prefetch_enabled":         makeBoolValidator("volume_index_prefetch_enabled"),
}

func validateSettingValue(key string, v any) (string, string) {
	if _, isKobo := koboSettingDefaults[key]; isKobo {
		normalized, ok := normalizeKoboSettingValue(key, v)
		if !ok {
			return "", "Invalid value for " + key
		}
		return normalized, ""
	}
	if fn, ok := explicitSettingValidators[key]; ok {
		return fn(v)
	}
	if nonNegativeIntSettings[key] {
		num, ok := parseStrictInt64Setting(v)
		if !ok || num < 0 {
			return "", "Setting must be a non-negative integer: " + key
		}
		return strconv.FormatInt(num, 10), ""
	}
	return "", "Unknown setting: " + key
}

func (s *Server) enforceCacheLimitsFromSettings(w http.ResponseWriter, r *http.Request, request map[string]string) bool {
	if s.cache == nil {
		return true
	}
	for _, target := range []struct {
		key       string
		cacheType string
	}{
		{"range_cache_max_bytes", cache.TypeRange},
		{"page_cache_max_bytes", cache.TypePage},
	} {
		value, ok := request[target.key]
		if !ok {
			continue
		}
		limit, _ := strconv.ParseInt(value, 10, 64)
		if err := s.cache.EnforceLimit(r.Context(), target.cacheType, limit); err != nil {
			writeError(w, 500, "CACHE_LIMIT_FAILED", err.Error())
			return false
		}
	}
	return true
}

func (s *Server) applyKoboHotReloadSettings(w http.ResponseWriter, request map[string]string) bool {
	if s.kobo == nil {
		return true
	}
	if value, ok := request["kobo_convert_qps"]; ok && s.kobo.Queue != nil {
		qps, _ := strconv.ParseFloat(value, 64)
		if err := s.kobo.Queue.SetQPS(qps); err != nil {
			writeError(w, 500, "KOBO_QUEUE_FAILED", "Unable to update Kobo conversion QPS.")
			return false
		}
	}
	if value, ok := request["kobo_cache_max_gib"]; ok && s.kobo.Cache != nil {
		gib, _ := strconv.ParseInt(value, 10, 64)
		err := s.kobo.Cache.SetMaxBytes(gib * koboGiB)
		// A failed eviction can still change the reported usage.
		s.InvalidateAdminCacheUsage()
		if err != nil {
			writeError(w, 500, "CACHE_LIMIT_FAILED", "Unable to update the Kobo cache limit.")
			return false
		}
	}
	return true
}

func (s *Server) applyHotReloadSettings(w http.ResponseWriter, r *http.Request, request map[string]string) bool {
	if !s.enforceCacheLimitsFromSettings(w, r, request) {
		return false
	}
	if !s.applyKoboHotReloadSettings(w, request) {
		return false
	}
	if val, ok := request[database.AllowDownstreamMountKey]; ok && !database.NormalizeAllowDownstreamMount(val) && s.sse != nil {
		s.sse.DisconnectMountSubscribers()
	}
	if s.client != nil {
		s.client.Reload(r.Context())
	}
	return true
}

func (s *Server) applySettingsUpdate(w http.ResponseWriter, r *http.Request) {
	raw, ok := decodeSettingsPatchMap(w, r)
	if !ok {
		return
	}
	request := make(map[string]string, len(raw))
	for key, val := range raw {
		normalized, errMsg := validateSettingValue(key, val)
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, "INVALID_SETTING", errMsg)
			return
		}
		request[key] = normalized
	}
	s.koboSettingsMu.Lock()
	defer s.koboSettingsMu.Unlock()
	var (
		coverPresetEpoch   uint64
		coverPresetUpdated bool
	)
	for key, value := range request {
		if key == database.CoverSizePresetKey {
			changed, newEpoch, err := s.store.SetCoverSizePreset(r.Context(), value)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
			coverPresetEpoch = newEpoch
			coverPresetUpdated = true
			if changed {
				s.InvalidateAdminCacheUsage()
			}
			continue
		}
		if err := s.store.SetSetting(r.Context(), key, value); err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	if coverPresetUpdated && s.thumbs != nil {
		s.thumbs.ApplyCoverPreset(request[database.CoverSizePresetKey], coverPresetEpoch)
	}
	if !s.applyHotReloadSettings(w, r, request) {
		return
	}
	s.getSettings(w, r)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	s.applySettingsUpdate(w, r)
}

func normalizeShowNSFWSettingAlias[T any](settings map[string]T) {
	if value, ok := settings["showNsfw"]; ok {
		if _, canonical := settings["show_nsfw"]; !canonical {
			settings["show_nsfw"] = value
		}
		delete(settings, "showNsfw")
	}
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
	derivedThumbStats := s.thumbs.DerivedStats()
	var koboCache any
	if s.kobo != nil {
		kStats := s.kobo.Cache.Stats()
		koboCache = map[string]any{"count": kStats.FileCount, "sizeBytes": kStats.TotalBytes, "maxBytes": kStats.MaxBytes}
	}
	return map[string]any{
		"entries":           stats,
		"archiveIndexes":    rollup.ArchiveIndexes,
		"zipIndexes":        rollup.ArchiveIndexes,
		"seriesThumbnails":  thumbnailStats,
		"derivedThumbnails": derivedThumbStats,
		"bangumiCovers":     bgmThumbStats,
		"koboCache":         koboCache,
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
	if cacheType == "thumbnail_derived" {
		defer s.InvalidateAdminCacheUsage()
		if err := s.thumbs.ClearDerived(r.Context()); err != nil {
			s.writeCacheClearError(w, r, err)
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
		writeError(w, 400, "INVALID_CACHE_TYPE", "Use range, page, archive, thumbnail, thumbnail_derived, bangumi, or all.")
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
