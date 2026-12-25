package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/cd2watch"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

func (s *Server) WithFSWatch(mgr *fswatch.Manager) *Server {
	s.fsWatch = mgr
	return s
}

func (s *Server) WithCD2Watch(sub *cd2watch.Subscriber) *Server {
	s.cd2Watch = sub
	return s
}

func (s *Server) registerWatchAdminRoutes(ar chi.Router) {
	ar.Post("/localfs/probe", s.probeLocalFS)
	ar.Get("/cd2-watch", s.getCD2Watch)
	ar.Put("/cd2-watch", s.putCD2Watch)
	ar.Post("/cd2-watch/test", s.testCD2Watch)
}

func (s *Server) validateLibraryWatchEnabled(provider, rootPath string, watchEnabled bool) (int, string, string, bool) {
	if !watchEnabled {
		return 0, "", "", true
	}
	if database.IsRemoteMountProvider(provider) {
		return http.StatusBadRequest, "WATCH_UNSUPPORTED_PROVIDER", "远端挂载书库不支持本地实时目录监听。", false
	}
	if provider != database.ProviderLocal {
		return http.StatusBadRequest, "WATCH_UNSUPPORTED_PROVIDER", "仅本地目录书库支持开启本地实时监听。", false
	}
	probe := localfs.ProbeMount(rootPath)
	if !probe.WatchSupported {
		reason := probe.Reason
		if reason == "" {
			reason = "当前目录挂载类型不支持本地实时监听。"
		}
		return http.StatusBadRequest, "WATCH_UNSUPPORTED_MOUNT", reason, false
	}
	return 0, "", "", true
}

func (s *Server) syncFSWatchAsync() {
	if s.fsWatch == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.fsWatch.Sync(ctx); err != nil {
			s.logger.Warn("sync local filesystem watchers failed", "error", diagnostics.SanitizeText(err.Error()))
		}
	}()
}

func (s *Server) stopLibraryWatch(libraryID string) {
	if s.fsWatch != nil {
		s.fsWatch.StopLibrary(libraryID)
	}
}

func (s *Server) probeLocalFS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	var req struct {
		Path     string `json:"path"`
		RootPath string `json:"rootPath"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	target := strings.TrimSpace(req.Path)
	if target == "" {
		target = strings.TrimSpace(req.RootPath)
	}
	if target == "" {
		writeError(w, http.StatusBadRequest, "INVALID_LOCAL_PATH", "path is required")
		return
	}
	res := localfs.ProbeMount(target)
	writeJSON(w, http.StatusOK, res)
}

type cd2WatchResponse struct {
	Enabled     bool                       `json:"enabled"`
	BaseURL     string                     `json:"baseUrl"`
	InsecureTLS bool                       `json:"insecureTls"`
	Mappings    []database.CD2WatchMapping `json:"mappings"`
	HasToken    bool                       `json:"hasToken"`
	Status      cd2watch.SubscriberStatus  `json:"status"`
}

func (s *Server) cd2WatchStatusSnapshot() cd2watch.SubscriberStatus {
	if s.cd2Watch == nil {
		return cd2watch.SubscriberStatus{State: "disabled"}
	}
	return s.cd2Watch.Status()
}

func (s *Server) getCD2Watch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	cfg, err := s.store.GetCD2WatchConfig(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	hasToken, err := s.store.HasCD2WatchToken(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cd2WatchResponse{
		Enabled:     cfg.Enabled,
		BaseURL:     cfg.BaseURL,
		InsecureTLS: cfg.InsecureTLS,
		Mappings:    s.publicCD2Mappings(r.Context(), cfg.Mappings),
		HasToken:    hasToken,
		Status:      s.cd2WatchStatusSnapshot(),
	})
}

func (s *Server) putCD2Watch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	var req struct {
		Enabled     bool                       `json:"enabled"`
		BaseURL     string                     `json:"baseUrl"`
		InsecureTLS bool                       `json:"insecureTls"`
		Token       *string                    `json:"token"`
		ClearToken  bool                       `json:"clearToken"`
		Mappings    []database.CD2WatchMapping `json:"mappings"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	cleanURL := strings.TrimSpace(req.BaseURL)
	if req.Enabled || cleanURL != "" {
		validated, err := cd2watch.ValidateBaseURL(cleanURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CD2_URL", err.Error())
			return
		}
		cleanURL = validated
	}

	for i, m := range req.Mappings {
		prefix := strings.TrimSpace(m.CD2Prefix)
		libID := strings.TrimSpace(m.LibraryID)
		if prefix == "" && libID == "" {
			continue
		}
		if prefix == "" || libID == "" {
			writeError(w, http.StatusBadRequest, "INVALID_CD2_MAPPING", "每条映射必须同时填写 CD2 路径前缀与目标物理书库。")
			return
		}
		if _, ok := cd2watch.NormalizeCD2POSIXPath(prefix); !ok {
			writeError(w, http.StatusBadRequest, "INVALID_CD2_MAPPING", "CD2 路径前缀格式无效，禁止包含 '..' 路径穿越。")
			return
		}
		lib, err := s.store.LibraryBasic(r.Context(), libID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusBadRequest, "INVALID_CD2_MAPPING", "映射目标书库不存在："+libID)
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		if lib.EffectiveProvider() == database.ProviderUnion {
			writeError(w, http.StatusBadRequest, "INVALID_CD2_MAPPING", "CD2 映射目标必须是物理书库，不能直接指向联合库。")
			return
		}
		if lib.CryptEnabled {
			writeError(w, http.StatusBadRequest, "INVALID_CD2_MAPPING", "加密书库不支持实时单目录增量监听，请使用定时或手动全量扫库。")
			return
		}
		if lib.EffectiveProvider() == database.ProviderGDrive {
			writeError(w, http.StatusBadRequest, "INVALID_CD2_MAPPING", "Google Drive 书库不支持实时单目录增量监听，请使用定时或手动全量扫库。")
			return
		}
		if database.IsRemoteMountProvider(lib.EffectiveProvider()) {
			writeError(w, http.StatusBadRequest, "WATCH_UNSUPPORTED_PROVIDER", "远端挂载书库不支持实时目录监听或 CloudDrive2 增量映射。")
			return
		}
		req.Mappings[i].LibraryID = lib.ID
	}

	existingCfg, err := s.store.GetCD2WatchConfig(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	hasSavedToken, err := s.store.HasCD2WatchToken(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	clearToken := req.ClearToken
	if hasSavedToken && !clearToken && (req.Token == nil || strings.TrimSpace(*req.Token) == "") && !sameSchemeAndHost(cleanURL, existingCfg.BaseURL) {
		if cleanURL != "" {
			writeError(w, http.StatusBadRequest, "TOKEN_REQUIRED", "修改 CloudDrive2 服务器地址后，请重新输入 API Token 或勾选清空已保存 Token。")
			return
		}
		clearToken = true
	}

	saved, err := s.store.SaveCD2WatchConfig(r.Context(), database.CD2WatchConfig{
		Enabled:     req.Enabled,
		BaseURL:     cleanURL,
		InsecureTLS: req.InsecureTLS,
		Mappings:    req.Mappings,
	}, req.Token, clearToken)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	hasToken, err := s.store.HasCD2WatchToken(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if s.cd2Watch != nil {
		s.cd2Watch.Reload()
	}

	writeJSON(w, http.StatusOK, cd2WatchResponse{
		Enabled:     saved.Enabled,
		BaseURL:     saved.BaseURL,
		InsecureTLS: saved.InsecureTLS,
		Mappings:    s.publicCD2Mappings(r.Context(), saved.Mappings),
		HasToken:    hasToken,
		Status:      s.cd2WatchStatusSnapshot(),
	})
}

func (s *Server) testCD2Watch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	var req struct {
		BaseURL     string `json:"baseUrl"`
		Token       string `json:"token"`
		InsecureTLS *bool  `json:"insecureTls"`
		ClearToken  bool   `json:"clearToken"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	existingCfg, _ := s.store.GetCD2WatchConfig(r.Context())
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = existingCfg.BaseURL
	}
	cleanURL, err := cd2watch.ValidateBaseURL(baseURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_CD2_URL", err.Error())
		return
	}
	insecureTLS := existingCfg.InsecureTLS
	if req.InsecureTLS != nil {
		insecureTLS = *req.InsecureTLS
	}

	token := strings.TrimSpace(req.Token)
	if token == "" && !req.ClearToken {
		savedTok, _ := s.store.GetCD2WatchToken(r.Context())
		if savedTok != "" {
			if sameSchemeAndHost(cleanURL, existingCfg.BaseURL) {
				token = savedTok
			} else {
				writeError(w, http.StatusBadRequest, "TOKEN_REQUIRED", "修改 CloudDrive2 服务器地址后，请重新输入 API Token 再测试连接。")
				return
			}
		}
	}

	client, err := cd2watch.NewClient(cleanURL, token, insecureTLS)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_CD2_URL", err.Error())
		return
	}
	defer client.CloseIdleConnections()

	testCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	info, err := client.GetSystemInfo(testCtx)
	if err != nil {
		writeError(w, http.StatusBadGateway, "CD2_TEST_FAILED", diagnostics.SanitizeText(err.Error()))
		return
	}

	mounts, mErr := client.GetMountPoints(testCtx)
	resp := map[string]any{
		"status":      "ok",
		"systemInfo":  info,
		"mountPoints": mounts,
	}
	if mounts == nil {
		resp["mountPoints"] = []cd2watch.MountPoint{}
	}
	if mErr != nil {
		resp["mountPointsError"] = diagnostics.SanitizeText(mErr.Error())
	}
	writeJSON(w, http.StatusOK, resp)
}
