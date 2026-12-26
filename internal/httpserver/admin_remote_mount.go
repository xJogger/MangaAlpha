// Remote mount account CRUD, instance identity, mount-chain anti-loop validation,
// and SSRF-hardened pinned-origin connectivity probes for MangaAlpha and Suwayomi.
// INVARIANT(§3.4, §5.13, §5.15)

package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
)

const (
	HeaderMAInstanceID = "X-MA-Instance-ID"
	HeaderMAMountChain = "X-MA-Mount-Chain"
	MaxRemoteMountHops = 3

	remoteMountProductName      = "MangaAlpha"
	remoteMountProtocolVersion  = 1
	remoteMountTestTimeout      = 10 * time.Second
	remoteMountTargetsTimeout   = 15 * time.Second
	remoteMountTestMaxBodyBytes = 64 << 10
	remoteAccountDefaultRate    = 6.0
	remoteAccountMaxRate        = 60.0
)

var errRemoteMountCycle = errors.New("remote mount cycle or max hop depth exceeded")

func (s *Server) registerRemoteMountAdminRoutes(ar chi.Router) {
	ar.Get("/remote-accounts", s.listRemoteAccounts)
	ar.Post("/remote-accounts", s.createRemoteAccount)
	ar.Put("/remote-accounts/{accountID}", s.updateRemoteAccount)
	ar.Delete("/remote-accounts/{accountID}", s.deleteRemoteAccount)
	ar.Get("/remote-accounts/{accountID}/targets", s.listRemoteAccountTargets)
	ar.Post("/remote-accounts/test", s.testRemoteAccount)
}

func (s *Server) refreshRemoteMountWatchers() {
	if s != nil && s.remoteMount != nil {
		s.remoteMount.RefreshWatchers()
	}
}

// validateMountChain parses a comma-separated X-MA-Mount-Chain header and rejects
// any chain containing localInstanceID, duplicate hops, or more than MaxRemoteMountHops hops.
func validateMountChain(localInstanceID, rawHeader string) ([]string, error) {
	local := strings.TrimSpace(localInstanceID)
	if strings.TrimSpace(rawHeader) == "" {
		return nil, nil
	}
	parts := strings.Split(rawHeader, ",")
	hops := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		hop := strings.TrimSpace(part)
		if hop == "" {
			continue
		}
		if local != "" && strings.EqualFold(hop, local) {
			return nil, errRemoteMountCycle
		}
		key := strings.ToLower(hop)
		if _, dup := seen[key]; dup {
			return nil, errRemoteMountCycle
		}
		seen[key] = struct{}{}
		hops = append(hops, hop)
		if len(hops) > MaxRemoteMountHops {
			return nil, errRemoteMountCycle
		}
	}
	return hops, nil
}

func (s *Server) validateRequestMountChain(w http.ResponseWriter, r *http.Request, localInstanceID string) ([]string, bool) {
	rawChain := strings.Join(r.Header.Values(HeaderMAMountChain), ",")
	hops, err := validateMountChain(localInstanceID, rawChain)
	if err != nil {
		writeError(w, http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED", "检测到远端套娃挂载环路或超过最大跳数限制（最多 3 跳）。")
		return nil, false
	}
	return hops, true
}

func (s *Server) getInstanceIdentity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	localID, err := s.store.InstanceIdentityID(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	w.Header().Set(HeaderMAInstanceID, localID)
	if _, ok := s.validateRequestMountChain(w, r, localID); !ok {
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instanceId":    localID,
		"product":       remoteMountProductName,
		"mountProtocol": remoteMountProtocolVersion,
	})
}

func (s *Server) newRemoteMountClient(baseURL string, timeout time.Duration, insecureTLS bool) (*http.Client, error) {
	opts := []netguard.ClientOption{
		netguard.WithAllowPrivateLAN(true),
		netguard.WithInsecureSkipVerify(insecureTLS),
	}
	if s != nil && s.remoteMountAllowLoopbackForTest {
		opts = append(opts, netguard.WithAllowLoopbackForTest(true))
	}
	return netguard.NewPinnedOriginClient(baseURL, timeout, opts...)
}

func sameRemoteOrigin(rawA, rawB string) bool {
	sA, hA, pA, errA := netguard.NormalizeOrigin(rawA)
	sB, hB, pB, errB := netguard.NormalizeOrigin(rawB)
	return errA == nil && errB == nil && sA == sB && hA == hB && pA == pB
}

func normalizeRemoteAccountBaseURL(raw string) (string, error) {
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "", errors.New("baseUrl must not contain control characters")
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("baseUrl is required")
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) {
			return "", errors.New("baseUrl must not contain whitespace")
		}
	}
	if strings.ContainsAny(trimmed, "?#") {
		return "", errors.New("baseUrl must not contain query parameters or fragments")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", err
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", errors.New("baseUrl must not contain query parameters or fragments")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	cleanURL := strings.TrimRight(parsed.String(), "/")
	if _, _, _, err := netguard.NormalizeOrigin(cleanURL); err != nil {
		return "", err
	}
	return cleanURL, nil
}

func (s *Server) validateRemoteAccountBaseURL(raw string, insecureTLS bool) (string, error) {
	cleanURL, err := normalizeRemoteAccountBaseURL(raw)
	if err != nil {
		return "", err
	}
	client, err := s.newRemoteMountClient(cleanURL, remoteMountTestTimeout, insecureTLS)
	if err != nil {
		return "", err
	}
	client.CloseIdleConnections()
	return cleanURL, nil
}

func validateRemoteAccountRate(rate *float64, fallback float64) (float64, error) {
	if rate == nil {
		if fallback > 0 && fallback <= remoteAccountMaxRate {
			return fallback, nil
		}
		return remoteAccountDefaultRate, nil
	}
	v := *rate
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > remoteAccountMaxRate {
		return 0, fmt.Errorf("ratePerSecond must be greater than 0 and at most %.0f", remoteAccountMaxRate)
	}
	return v, nil
}

func resolveRemoteAuthMode(kind, raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" && kind == database.RemoteAccountKindSuwayomi {
		return database.RemoteAuthModeNone, true
	}
	mode, ok := database.NormalizeRemoteAuthMode(raw)
	if !ok {
		return "", false
	}
	if kind == database.RemoteAccountKindMangaAlpha && mode == database.RemoteAuthModeSimpleLogin {
		return "", false
	}
	return mode, true
}

func applyRemoteAccountAuth(req *http.Request, authMode, username, secret string) {
	switch authMode {
	case database.RemoteAuthModeAPIKey:
		if secret != "" {
			req.Header.Set("X-API-Key", secret)
		}
	case database.RemoteAuthModeBearer:
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	case database.RemoteAuthModeBasic:
		if username != "" || secret != "" {
			req.SetBasicAuth(username, secret)
		}
	}
}

type remoteAccountRequest struct {
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	BaseURL          string   `json:"baseUrl"`
	AuthMode         string   `json:"authMode"`
	Username         string   `json:"username"`
	Secret           string   `json:"secret"`
	ClearSecret      bool     `json:"clearSecret"`
	RemoteInstanceID string   `json:"remoteInstanceId"`
	InsecureTLS      bool     `json:"insecureTls"`
	RatePerSecond    *float64 `json:"ratePerSecond"`
}

func (s *Server) listRemoteAccounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	items, err := s.store.RemoteAccounts(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) createRemoteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	var req remoteAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "name is required")
		return
	}
	kind, ok := database.NormalizeRemoteAccountKind(req.Kind)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "kind must be 'mangaalpha' or 'suwayomi'")
		return
	}
	cleanURL, err := s.validateRemoteAccountBaseURL(req.BaseURL, req.InsecureTLS)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
		return
	}
	authMode, ok := resolveRemoteAuthMode(kind, req.AuthMode)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "unsupported authMode")
		return
	}
	rate, err := validateRemoteAccountRate(req.RatePerSecond, remoteAccountDefaultRate)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", err.Error())
		return
	}
	remoteInstID := strings.TrimSpace(req.RemoteInstanceID)
	if kind != database.RemoteAccountKindMangaAlpha {
		remoteInstID = ""
	}
	if remoteInstID != "" {
		localID, idErr := s.store.InstanceIdentityID(r.Context())
		if idErr != nil {
			s.writeDBError(w, r, idErr)
			return
		}
		if strings.EqualFold(remoteInstID, localID) {
			writeError(w, http.StatusBadRequest, "REMOTE_SELF_MOUNT_LOOP", "禁止将本机 MangaAlpha 实例挂载为自身的远端源。")
			return
		}
	}

	secret := req.Secret
	if req.ClearSecret {
		secret = ""
	}
	item, err := s.store.UpsertRemoteAccount(r.Context(), database.RemoteAccount{
		Name:             name,
		Kind:             kind,
		BaseURL:          cleanURL,
		AuthMode:         authMode,
		Username:         strings.TrimSpace(req.Username),
		Secret:           secret,
		RemoteInstanceID: remoteInstID,
		InsecureTLS:      req.InsecureTLS,
		RatePerSecond:    rate,
	}, false)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.refreshRemoteMountWatchers()
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) updateRemoteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	accountID := strings.TrimSpace(chi.URLParam(r, "accountID"))
	existing, err := s.store.RemoteAccount(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Remote account not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req remoteAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "name is required")
		return
	}
	rawKind := strings.TrimSpace(req.Kind)
	if rawKind == "" {
		rawKind = existing.Kind
	}
	kind, ok := database.NormalizeRemoteAccountKind(rawKind)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "kind must be 'mangaalpha' or 'suwayomi'")
		return
	}
	cleanURL, err := s.validateRemoteAccountBaseURL(req.BaseURL, req.InsecureTLS)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
		return
	}
	rawAuth := strings.TrimSpace(req.AuthMode)
	if rawAuth == "" {
		rawAuth = existing.AuthMode
	}
	authMode, ok := resolveRemoteAuthMode(kind, rawAuth)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "unsupported authMode")
		return
	}
	rate, err := validateRemoteAccountRate(req.RatePerSecond, existing.RatePerSecond)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", err.Error())
		return
	}
	urlChanged := !sameRemoteOrigin(cleanURL, existing.BaseURL) || cleanURL != existing.BaseURL
	remoteInstID := strings.TrimSpace(req.RemoteInstanceID)
	if kind != database.RemoteAccountKindMangaAlpha {
		remoteInstID = ""
	} else if urlChanged && (remoteInstID == "" || strings.EqualFold(remoteInstID, existing.RemoteInstanceID)) {
		remoteInstID = ""
	}
	if remoteInstID != "" {
		localID, idErr := s.store.InstanceIdentityID(r.Context())
		if idErr != nil {
			s.writeDBError(w, r, idErr)
			return
		}
		if strings.EqualFold(remoteInstID, localID) {
			writeError(w, http.StatusBadRequest, "REMOTE_SELF_MOUNT_LOOP", "禁止将本机 MangaAlpha 实例挂载为自身的远端源。")
			return
		}
	}

	keepExistingSecret := req.Secret == "" && !req.ClearSecret
	if keepExistingSecret && existing.HasSecret && !sameRemoteOrigin(cleanURL, existing.BaseURL) {
		writeError(w, http.StatusBadRequest, "TOKEN_REQUIRED", "修改远端服务器地址后，请重新输入凭据密钥或勾选清空已保存密钥。")
		return
	}
	secret := req.Secret
	if req.ClearSecret {
		secret = ""
	}
	item, err := s.store.UpsertRemoteAccount(r.Context(), database.RemoteAccount{
		ID:               accountID,
		Name:             name,
		Kind:             kind,
		BaseURL:          cleanURL,
		AuthMode:         authMode,
		Username:         strings.TrimSpace(req.Username),
		Secret:           secret,
		RemoteInstanceID: remoteInstID,
		InsecureTLS:      req.InsecureTLS,
		RatePerSecond:    rate,
	}, keepExistingSecret)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.refreshRemoteMountWatchers()
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) deleteRemoteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	accountID := strings.TrimSpace(chi.URLParam(r, "accountID"))
	err := s.store.DeleteRemoteAccount(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "远端挂载账号不存在或已被删除。")
			return
		}
		var inUseErr *database.RemoteAccountInUseError
		if errors.As(err, &inUseErr) {
			msg := "无法删除该远端挂载账号：仍有书库正在使用，请先在「书库管理」中移除对应书库。"
			if len(inUseErr.Libraries) > 0 {
				msg = "无法删除该远端挂载账号，以下书库仍在使用：" + strings.Join(inUseErr.Libraries, "、") + "。请先在「书库管理」中移除对应书库。"
			}
			writeError(w, http.StatusConflict, "REMOTE_ACCOUNT_IN_USE", msg)
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	s.refreshRemoteMountWatchers()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listRemoteAccountTargets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	accountID := strings.TrimSpace(chi.URLParam(r, "accountID"))
	if accountID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "accountID is required")
		return
	}
	acct, err := s.store.RemoteAccountSecret(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Remote account not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	mgr := s.remoteMount
	if mgr == nil {
		var opts []remotemount.Option
		if s.remoteMountAllowLoopbackForTest {
			opts = append(opts, remotemount.WithAllowLoopbackForTest(true))
		}
		mgr = remotemount.New(s.store, s.cache, s.logger, opts...)
		defer func() { _ = mgr.Close() }()
	}
	queryCtx, cancel := context.WithTimeout(r.Context(), remoteMountTargetsTimeout)
	defer cancel()
	targets, err := mgr.ListTargets(queryCtx, acct)
	if err != nil {
		switch {
		case errors.Is(err, remotemount.ErrSelfMountLoop):
			writeError(w, http.StatusBadRequest, "REMOTE_SELF_MOUNT_LOOP", "禁止将本机 MangaAlpha 实例挂载为自身的远端源。")
		case errors.Is(err, remotemount.ErrMountCycleDetected):
			writeError(w, http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED", "上游检测到远端套娃挂载环路或超过最大跳数限制。")
		default:
			writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", "加载上游书库/分类列表失败："+diagnostics.SanitizeText(err.Error()))
		}
		return
	}
	if targets == nil {
		targets = []remotemount.RemoteTarget{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": targets})
}

func (s *Server) testRemoteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	var req struct {
		ID            string   `json:"id"`
		Kind          string   `json:"kind"`
		BaseURL       string   `json:"baseUrl"`
		AuthMode      string   `json:"authMode"`
		Username      string   `json:"username"`
		Secret        string   `json:"secret"`
		ClearSecret   bool     `json:"clearSecret"`
		InsecureTLS   *bool    `json:"insecureTls"`
		RatePerSecond *float64 `json:"ratePerSecond"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	var (
		existing    database.RemoteAccount
		hasExisting bool
	)
	if acctID := strings.TrimSpace(req.ID); acctID != "" {
		loaded, err := s.store.RemoteAccountSecret(r.Context(), acctID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Remote account not found.")
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		existing = loaded
		hasExisting = true
	}

	rawKind := strings.TrimSpace(req.Kind)
	if rawKind == "" && hasExisting {
		rawKind = existing.Kind
	}
	kind, ok := database.NormalizeRemoteAccountKind(rawKind)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "kind must be 'mangaalpha' or 'suwayomi'")
		return
	}

	rawBaseURL := req.BaseURL
	if strings.TrimSpace(rawBaseURL) == "" && hasExisting {
		rawBaseURL = existing.BaseURL
	}
	insecureTLS := false
	if hasExisting {
		insecureTLS = existing.InsecureTLS
	}
	if req.InsecureTLS != nil {
		insecureTLS = *req.InsecureTLS
	}
	cleanURL, err := normalizeRemoteAccountBaseURL(rawBaseURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
		return
	}

	rawAuth := strings.TrimSpace(req.AuthMode)
	if rawAuth == "" && hasExisting {
		rawAuth = existing.AuthMode
	}
	authMode, ok := resolveRemoteAuthMode(kind, rawAuth)
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "unsupported authMode")
		return
	}
	if req.RatePerSecond != nil {
		if _, err := validateRemoteAccountRate(req.RatePerSecond, remoteAccountDefaultRate); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", err.Error())
			return
		}
	}

	username := strings.TrimSpace(req.Username)
	if username == "" && hasExisting && existing.Username != "" && sameRemoteOrigin(cleanURL, existing.BaseURL) {
		username = existing.Username
	}
	secret := req.Secret
	if req.ClearSecret {
		secret = ""
	} else if secret == "" && hasExisting && existing.Secret != "" {
		if sameRemoteOrigin(cleanURL, existing.BaseURL) {
			secret = existing.Secret
		} else {
			writeError(w, http.StatusBadRequest, "TOKEN_REQUIRED", "修改远端服务器地址后，请重新输入凭据密钥再测试连接。")
			return
		}
	}

	client, err := s.newRemoteMountClient(cleanURL, remoteMountTestTimeout, insecureTLS)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
		return
	}
	defer client.CloseIdleConnections()

	testCtx, cancel := context.WithTimeout(r.Context(), remoteMountTestTimeout)
	defer cancel()

	switch kind {
	case database.RemoteAccountKindMangaAlpha:
		s.probeRemoteMangaAlpha(w, r, testCtx, client, cleanURL, authMode, username, secret, existing, hasExisting)
	case database.RemoteAccountKindSuwayomi:
		s.probeRemoteSuwayomi(w, testCtx, client, cleanURL, authMode, username, secret)
	default:
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", "kind must be 'mangaalpha' or 'suwayomi'")
	}
}

func (s *Server) probeRemoteMangaAlpha(
	w http.ResponseWriter,
	r *http.Request,
	testCtx context.Context,
	client *http.Client,
	cleanURL, authMode, username, secret string,
	existing database.RemoteAccount,
	hasExisting bool,
) {
	localID, err := s.store.InstanceIdentityID(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	probeReq, err := http.NewRequestWithContext(testCtx, http.MethodGet, cleanURL+"/api/v1/instance-identity", nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
		return
	}
	probeReq.Header.Set("Accept", "application/json")
	probeReq.Header.Set(HeaderMAMountChain, localID)
	applyRemoteAccountAuth(probeReq, authMode, username, secret)

	resp, err := client.Do(probeReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", "连接上游 MangaAlpha 失败："+diagnostics.SanitizeText(err.Error()))
		return
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, remoteMountTestMaxBodyBytes))
	var payload struct {
		InstanceID    string `json:"instanceId"`
		Product       string `json:"product"`
		MountProtocol int    `json:"mountProtocol"`
		Code          string `json:"code"`
		Error         string `json:"error"`
	}
	_ = json.Unmarshal(bodyBytes, &payload)

	upstreamInstanceID := strings.TrimSpace(payload.InstanceID)
	if upstreamInstanceID == "" {
		upstreamInstanceID = strings.TrimSpace(resp.Header.Get(HeaderMAInstanceID))
	}
	if upstreamInstanceID != "" && strings.EqualFold(upstreamInstanceID, localID) {
		writeError(w, http.StatusBadRequest, "REMOTE_SELF_MOUNT_LOOP", "禁止将本机 MangaAlpha 实例挂载为自身的远端源。")
		return
	}
	if resp.StatusCode == http.StatusBadRequest && (payload.Code == "REMOTE_MOUNT_CYCLE_DETECTED" || payload.Error == "REMOTE_MOUNT_CYCLE_DETECTED") {
		writeError(w, http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED", "上游检测到远端套娃挂载环路或超过最大跳数限制。")
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", fmt.Sprintf("上游 MangaAlpha 探测返回 HTTP %d。", resp.StatusCode))
		return
	}
	if upstreamInstanceID == "" {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", "目标服务未返回有效的 instanceId / X-MA-Instance-ID，请确认地址指向支持远端挂载的 MangaAlpha 实例。")
		return
	}

	if authMode != database.RemoteAuthModeNone {
		authReq, err := http.NewRequestWithContext(testCtx, http.MethodGet, cleanURL+"/api/v1/series?size=1", nil)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
			return
		}
		authReq.Header.Set("Accept", "application/json")
		authReq.Header.Set(HeaderMAMountChain, localID)
		applyRemoteAccountAuth(authReq, authMode, username, secret)

		authResp, err := client.Do(authReq)
		if err != nil {
			writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", "验证上游 MangaAlpha 凭据失败："+diagnostics.SanitizeText(err.Error()))
			return
		}
		authBody, _ := io.ReadAll(io.LimitReader(authResp.Body, remoteMountTestMaxBodyBytes))
		_ = authResp.Body.Close()

		if authResp.StatusCode == http.StatusUnauthorized || authResp.StatusCode == http.StatusForbidden {
			writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", fmt.Sprintf("上游 MangaAlpha 凭据鉴权失败（HTTP %d），请检查认证方式与凭据。", authResp.StatusCode))
			return
		}
		if authResp.StatusCode == http.StatusBadRequest {
			var authErrPayload struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			_ = json.Unmarshal(authBody, &authErrPayload)
			if authErrPayload.Code == "REMOTE_MOUNT_CYCLE_DETECTED" || authErrPayload.Error == "REMOTE_MOUNT_CYCLE_DETECTED" {
				writeError(w, http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED", "上游检测到远端套娃挂载环路或超过最大跳数限制。")
				return
			}
		}
		if authResp.StatusCode < 200 || authResp.StatusCode >= 300 {
			writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", fmt.Sprintf("上游 MangaAlpha 鉴权探测返回 HTTP %d。", authResp.StatusCode))
			return
		}
	}

	if hasExisting && existing.ID != "" && strings.TrimRight(existing.BaseURL, "/") == cleanURL && existing.Kind == database.RemoteAccountKindMangaAlpha {
		_ = s.store.UpdateRemoteAccountInstanceID(r.Context(), existing.ID, upstreamInstanceID)
	}

	product := strings.TrimSpace(payload.Product)
	if product == "" {
		product = remoteMountProductName
	}
	mountProtocol := payload.MountProtocol
	if mountProtocol <= 0 {
		mountProtocol = remoteMountProtocolVersion
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"kind":          database.RemoteAccountKindMangaAlpha,
		"instanceId":    upstreamInstanceID,
		"product":       product,
		"mountProtocol": mountProtocol,
	})
}

func (s *Server) probeRemoteSuwayomi(
	w http.ResponseWriter,
	testCtx context.Context,
	client *http.Client,
	cleanURL, authMode, username, secret string,
) {
	probeBody := []byte(`{"query":"{ __typename }"}`)
	probeReq, err := http.NewRequestWithContext(testCtx, http.MethodPost, cleanURL+"/api/graphql", bytes.NewReader(probeBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REMOTE_ACCOUNT", diagnostics.SanitizeText(err.Error()))
		return
	}
	probeReq.Header.Set("Content-Type", "application/json")
	probeReq.Header.Set("Accept", "application/json")
	applyRemoteAccountAuth(probeReq, authMode, username, secret)

	resp, err := client.Do(probeReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", "连接 Suwayomi 失败："+diagnostics.SanitizeText(err.Error()))
		return
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, remoteMountTestMaxBodyBytes))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", fmt.Sprintf("Suwayomi 鉴权失败（HTTP %d），请检查认证方式与凭据。", resp.StatusCode))
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", fmt.Sprintf("Suwayomi 探测返回 HTTP %d，请检查服务器地址。", resp.StatusCode))
		return
	}
	var gqlResp struct {
		Data   map[string]any   `json:"data"`
		Errors []map[string]any `json:"errors"`
	}
	if err := json.Unmarshal(bodyBytes, &gqlResp); err != nil || (len(gqlResp.Data) == 0 && len(gqlResp.Errors) > 0) {
		writeError(w, http.StatusBadGateway, "REMOTE_TEST_FAILED", "目标地址未返回有效的 Suwayomi GraphQL 响应。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"kind":   database.RemoteAccountKindSuwayomi,
	})
}
