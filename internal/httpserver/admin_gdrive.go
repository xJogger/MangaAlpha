// Admin Google Drive account management, OAuth2 CSRF-bound callback flow, folder picker,
// and Rclone / OpenList Crypt library configuration validation.
// INVARIANT(§3.4, §5.1)

package httpserver

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
)

const (
	gdriveOAuthStateTTL     = 10 * time.Minute
	gdriveOAuthMaxStates    = 32
	gdriveOAuthCallbackPath = "/admin/api/gdrive-accounts/oauth/callback"
)

type gdriveOAuthPending struct {
	UserID        string
	SessionHash   string
	Origin        string
	CallbackURL   string
	AccountID     string
	Name          string
	ClientID      string
	ClientSecret  string
	TeamDriveID   string
	RatePerSecond float64
	UseProxy      bool
	ExpiresAt     time.Time
}

type gdriveOAuthStateStore struct {
	mu    sync.Mutex
	items map[string]gdriveOAuthPending
}

func newGDriveOAuthStateStore() *gdriveOAuthStateStore {
	return &gdriveOAuthStateStore{
		items: make(map[string]gdriveOAuthPending),
	}
}

func (st *gdriveOAuthStateStore) Create(pending gdriveOAuthPending) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	state := hex.EncodeToString(raw[:])
	now := time.Now()
	pending.ExpiresAt = now.Add(gdriveOAuthStateTTL)

	st.mu.Lock()
	defer st.mu.Unlock()
	for k, v := range st.items {
		if now.After(v.ExpiresAt) {
			delete(st.items, k)
		}
	}
	for len(st.items) >= gdriveOAuthMaxStates {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range st.items {
			if oldestKey == "" || v.ExpiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.ExpiresAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(st.items, oldestKey)
	}
	st.items[state] = pending
	return state, nil
}

func (st *gdriveOAuthStateStore) ConsumeFor(state, userID, sessionHash string) (gdriveOAuthPending, oauthConsumeResult) {
	state = strings.TrimSpace(state)
	if state == "" {
		return gdriveOAuthPending{}, oauthConsumeNotFound
	}
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	item, ok := st.items[state]
	if !ok {
		return gdriveOAuthPending{}, oauthConsumeNotFound
	}
	if now.After(item.ExpiresAt) {
		delete(st.items, state)
		return gdriveOAuthPending{}, oauthConsumeNotFound
	}
	if item.UserID != "" && item.UserID != userID {
		return gdriveOAuthPending{}, oauthConsumeMismatch
	}
	if item.SessionHash != "" && item.SessionHash != sessionHash {
		return gdriveOAuthPending{}, oauthConsumeMismatch
	}
	delete(st.items, state)
	return item, oauthConsumeOK
}

func isGDriveOAuthCallbackPath(p, method string) bool {
	return method == http.MethodGet && p == gdriveOAuthCallbackPath
}

func (s *Server) gdriveManager() *gdrive.Manager {
	if s.gdrive == nil {
		s.gdrive = gdrive.NewManager(s.store)
	}
	return s.gdrive
}

type gdriveAccountRequest struct {
	Name          string  `json:"name"`
	AuthMode      string  `json:"authMode"`
	ClientID      string  `json:"clientId"`
	ClientSecret  string  `json:"clientSecret"`
	TokenJSON     string  `json:"tokenJson"`
	TeamDriveID   string  `json:"teamDriveId"`
	RatePerSecond float64 `json:"ratePerSecond"`
	UseProxy      *bool   `json:"useProxy"`
}

func (s *Server) listGDriveAccounts(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.GDriveAccounts(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) createGDriveAccount(w http.ResponseWriter, r *http.Request) {
	var req gdriveAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_NAME", "name is required")
		return
	}
	authMode := strings.ToLower(strings.TrimSpace(req.AuthMode))
	if authMode == "" {
		if strings.TrimSpace(req.TokenJSON) != "" && strings.TrimSpace(req.ClientID) == "" {
			authMode = database.GDriveAuthModeTokenJSON
		} else {
			authMode = database.GDriveAuthModeOAuth
		}
	}
	var canonicalToken string
	if strings.TrimSpace(req.TokenJSON) != "" {
		_, parsed, err := gdrive.ParseAndValidateTokenJSON(req.TokenJSON)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_TOKEN", err.Error())
			return
		}
		canonicalToken = parsed
	} else if authMode == database.GDriveAuthModeTokenJSON {
		writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_TOKEN", "Token JSON is required for rclone authorize import mode")
		return
	} else if strings.TrimSpace(req.ClientID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_CLIENT", "clientId is required for OAuth mode")
		return
	}

	useProxy := true
	if req.UseProxy != nil {
		useProxy = *req.UseProxy
	}

	item, err := s.store.UpsertGDriveAccount(r.Context(), database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name:          req.Name,
			AuthMode:      authMode,
			ClientID:      strings.TrimSpace(req.ClientID),
			TeamDriveID:   strings.TrimSpace(req.TeamDriveID),
			RatePerSecond: req.RatePerSecond,
			UseProxy:      useProxy,
		},
		ClientSecret: strings.TrimSpace(req.ClientSecret),
		TokenJSON:    canonicalToken,
	}, false)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if s.gdrive != nil {
		s.gdrive.InvalidateAccount(item.ID)
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) updateGDriveAccount(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountID")
	existing, err := s.store.GDriveAccount(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Google Drive account not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req gdriveAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_NAME", "name is required")
		return
	}
	authMode := strings.ToLower(strings.TrimSpace(req.AuthMode))
	if authMode == "" {
		authMode = existing.AuthMode
	}
	var canonicalToken string
	if strings.TrimSpace(req.TokenJSON) != "" {
		_, parsed, err := gdrive.ParseAndValidateTokenJSON(req.TokenJSON)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_TOKEN", err.Error())
			return
		}
		canonicalToken = parsed
	}

	useProxy := existing.UseProxy
	if req.UseProxy != nil {
		useProxy = *req.UseProxy
	}

	item, err := s.store.UpsertGDriveAccount(r.Context(), database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			ID:            accountID,
			Name:          req.Name,
			AuthMode:      authMode,
			ClientID:      strings.TrimSpace(req.ClientID),
			TeamDriveID:   strings.TrimSpace(req.TeamDriveID),
			RatePerSecond: req.RatePerSecond,
			UseProxy:      useProxy,
		},
		ClientSecret: strings.TrimSpace(req.ClientSecret),
		TokenJSON:    canonicalToken,
	}, true)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if s.gdrive != nil {
		s.gdrive.InvalidateAccount(accountID)
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) deleteGDriveAccount(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountID")
	err := s.store.DeleteGDriveAccount(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Google Drive 账号不存在或已被删除。")
			return
		}
		var inUseErr *database.GDriveAccountInUseError
		if errors.As(err, &inUseErr) {
			msg := "无法删除该 Google Drive 账号：仍有书库正在使用，请先在「书库管理」中移除对应书库。"
			if len(inUseErr.Libraries) > 0 {
				msg = "无法删除该 Google Drive 账号，以下书库仍在使用：" + strings.Join(inUseErr.Libraries, "、") + "。请先在「书库管理」中移除对应书库。"
			}
			writeError(w, http.StatusConflict, "GDRIVE_IN_USE", msg)
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if s.gdrive != nil {
		s.gdrive.InvalidateAccount(accountID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testGDriveAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID            string  `json:"id"`
		ClientID      string  `json:"clientId"`
		ClientSecret  string  `json:"clientSecret"`
		TokenJSON     string  `json:"tokenJson"`
		TeamDriveID   string  `json:"teamDriveId"`
		RatePerSecond float64 `json:"ratePerSecond"`
		UseProxy      *bool   `json:"useProxy"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var secret database.GDriveAccountSecret
	if req.ID != "" && strings.TrimSpace(req.TokenJSON) == "" {
		var err error
		secret, err = s.store.GDriveAccountSecret(r.Context(), req.ID)
		if err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Google Drive account not found.")
			return
		}
		if strings.TrimSpace(req.ClientID) != "" {
			secret.ClientID = strings.TrimSpace(req.ClientID)
		}
		if strings.TrimSpace(req.ClientSecret) != "" {
			secret.ClientSecret = strings.TrimSpace(req.ClientSecret)
		}
		if strings.TrimSpace(req.TeamDriveID) != "" {
			secret.TeamDriveID = strings.TrimSpace(req.TeamDriveID)
		}
		if req.UseProxy != nil {
			secret.UseProxy = *req.UseProxy
		}
	} else {
		_, canonical, err := gdrive.ParseAndValidateTokenJSON(req.TokenJSON)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_TOKEN", err.Error())
			return
		}
		useProxy := true
		if req.UseProxy != nil {
			useProxy = *req.UseProxy
		}
		secret = database.GDriveAccountSecret{
			GDriveAccount: database.GDriveAccount{
				ID:            strings.TrimSpace(req.ID),
				ClientID:      strings.TrimSpace(req.ClientID),
				TeamDriveID:   strings.TrimSpace(req.TeamDriveID),
				RatePerSecond: req.RatePerSecond,
				UseProxy:      useProxy,
			},
			ClientSecret: strings.TrimSpace(req.ClientSecret),
			TokenJSON:    canonical,
		}
		if secret.ID != "" && (secret.ClientSecret == "" || secret.ClientID == "" || req.UseProxy == nil) {
			if existing, err := s.store.GDriveAccountSecret(r.Context(), secret.ID); err == nil {
				if secret.ClientSecret == "" {
					secret.ClientSecret = existing.ClientSecret
				}
				if secret.ClientID == "" {
					secret.ClientID = existing.ClientID
				}
				if req.UseProxy == nil {
					secret.UseProxy = existing.UseProxy
				}
			}
		}
	}
	if strings.TrimSpace(secret.TokenJSON) == "" {
		writeError(w, http.StatusBadRequest, "GDRIVE_NOT_AUTHORIZED", "请先完成 OAuth 网页授权或粘贴 rclone Token JSON。")
		return
	}
	email, err := s.gdriveManager().TestConnection(r.Context(), secret)
	if err != nil {
		writeError(w, http.StatusBadGateway, "GDRIVE_TEST_FAILED", "Google Drive 连接测试失败，请检查授权凭据或代理配置。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
		"email":  email,
	})
}

func (s *Server) listGDriveFolders(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountID")
	if _, err := s.store.GDriveAccount(r.Context(), accountID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Google Drive account not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	parentID := strings.TrimSpace(r.URL.Query().Get("parentId"))
	current, folders, err := s.gdriveManager().ListFolders(r.Context(), accountID, parentID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "GDRIVE_LIST_FAILED", "读取 Google Drive 目录失败，请检查账号授权状态或网络代理。")
		return
	}
	if folders == nil {
		folders = []gdrive.FolderItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current": current,
		"folders": folders,
	})
}

func (s *Server) startGDriveOAuth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID     string  `json:"accountId"`
		Name          string  `json:"name"`
		ClientID      string  `json:"clientId"`
		ClientSecret  string  `json:"clientSecret"`
		TeamDriveID   string  `json:"teamDriveId"`
		RatePerSecond float64 `json:"ratePerSecond"`
		UseProxy      *bool   `json:"useProxy"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	clientID := strings.TrimSpace(req.ClientID)
	clientSecret := strings.TrimSpace(req.ClientSecret)
	name := strings.TrimSpace(req.Name)
	teamDriveID := strings.TrimSpace(req.TeamDriveID)
	rate := req.RatePerSecond
	useProxy := true
	if req.AccountID != "" {
		existing, err := s.store.GDriveAccountSecret(r.Context(), req.AccountID)
		if err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Google Drive account not found.")
			return
		}
		if clientID == "" {
			clientID = existing.ClientID
		}
		if clientSecret == "" {
			clientSecret = existing.ClientSecret
		}
		if name == "" {
			name = existing.Name
		}
		if teamDriveID == "" {
			teamDriveID = existing.TeamDriveID
		}
		if rate <= 0 {
			rate = existing.RatePerSecond
		}
		useProxy = existing.UseProxy
	}
	if req.UseProxy != nil {
		useProxy = *req.UseProxy
	}
	if clientID == "" || clientSecret == "" {
		writeError(w, http.StatusBadRequest, "INVALID_GDRIVE_CLIENT", "自建网页授权模式需要提供 clientId 与 clientSecret。")
		return
	}
	if name == "" {
		name = "Google Drive"
	}
	origin := s.requestOrigin(r)
	if origin == "" {
		writeError(w, http.StatusBadRequest, "INVALID_ORIGIN", "Unable to determine server origin from Host header.")
		return
	}
	principal, _ := s.currentPrincipal(r)
	callbackURL := origin + gdriveOAuthCallbackPath
	state, err := s.gdriveOAuthStates.Create(gdriveOAuthPending{
		UserID:        principal.UserID,
		SessionHash:   oauthSessionHash(principal.RawSession),
		Origin:        origin,
		CallbackURL:   callbackURL,
		AccountID:     strings.TrimSpace(req.AccountID),
		Name:          name,
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		TeamDriveID:   teamDriveID,
		RatePerSecond: rate,
		UseProxy:      useProxy,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "OAUTH_STATE_FAILED", "Failed to initialize OAuth state.")
		return
	}
	authURL, err := s.gdriveManager().BuildAuthURL(clientID, clientSecret, callbackURL, state)
	if err != nil {
		writeError(w, http.StatusBadRequest, "OAUTH_CONFIG_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authorizeUrl":     authURL,
		"callbackUrl":      callbackURL,
		"state":            state,
		"expiresInSeconds": int(gdriveOAuthStateTTL.Seconds()),
	})
}

func (s *Server) gdriveOAuthCallback(w http.ResponseWriter, r *http.Request) {
	principal, authed, _, _ := s.authenticateRequest(r)
	if !authed || !principal.IsAdmin {
		writeGDriveOAuthCallbackPage(w, http.StatusForbidden, "", false, "", "管理员会话无效或已过期，请先登录管理员账号后重新发起 Google Drive 授权。")
		return
	}
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	pending, res := s.gdriveOAuthStates.ConsumeFor(state, principal.UserID, oauthSessionHash(principal.RawSession))
	if res == oauthConsumeMismatch {
		writeGDriveOAuthCallbackPage(w, http.StatusForbidden, "", false, "", "该 OAuth 回调与当前管理员会话不匹配，已拒绝绑定。")
		return
	}
	if res != oauthConsumeOK {
		writeGDriveOAuthCallbackPage(w, http.StatusBadRequest, "", false, "", "授权状态已过期或无效，请返回后台重新发起授权。")
		return
	}
	if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
		writeGDriveOAuthCallbackPage(w, http.StatusBadRequest, pending.Origin, false, "", "Google Drive 授权未完成："+errCode)
		return
	}
	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		writeGDriveOAuthCallbackPage(w, http.StatusBadRequest, pending.Origin, false, "", "回调缺少授权码（code），请重试。")
		return
	}
	tok, canonicalToken, err := s.gdriveManager().ExchangeAuthCode(
		r.Context(), pending.ClientID, pending.ClientSecret, pending.CallbackURL, code, pending.UseProxy,
	)
	if err != nil {
		writeGDriveOAuthCallbackPage(w, http.StatusBadGateway, pending.Origin, false, "", "换取 Google Drive OAuth Token 失败，请核对回调地址与代理配置。")
		return
	}
	email, _ := s.gdriveManager().ProbeUserEmail(r.Context(), tok.AccessToken, pending.UseProxy)
	acct, err := s.store.UpsertGDriveAccount(r.Context(), database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			ID:            pending.AccountID,
			Name:          pending.Name,
			AuthMode:      database.GDriveAuthModeOAuth,
			Email:         email,
			ClientID:      pending.ClientID,
			TeamDriveID:   pending.TeamDriveID,
			RatePerSecond: pending.RatePerSecond,
			UseProxy:      pending.UseProxy,
		},
		ClientSecret: pending.ClientSecret,
		TokenJSON:    canonicalToken,
	}, pending.AccountID != "")
	if err != nil {
		writeGDriveOAuthCallbackPage(w, http.StatusInternalServerError, pending.Origin, false, "", "保存 Google Drive 账号失败。")
		return
	}
	s.gdriveManager().InvalidateAccount(acct.ID)
	msg := "已成功完成 Google Drive OAuth 只读授权"
	if email != "" {
		msg = fmt.Sprintf("已成功绑定 Google Drive 账号（%s）", email)
	}
	writeGDriveOAuthCallbackPage(w, http.StatusOK, pending.Origin, true, acct.ID, msg)
}

func writeGDriveOAuthCallbackPage(w http.ResponseWriter, status int, origin string, ok bool, accountID, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	payloadJSON, _ := json.Marshal(map[string]any{
		"type":      "mangaalpha-gdrive-oauth",
		"ok":        ok,
		"accountId": accountID,
		"message":   message,
	})
	originJSON, _ := json.Marshal(origin)
	title := "Google Drive 授权失败"
	if ok {
		title = "Google Drive 授权成功"
	}
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>%s</title></head>
<body style="font-family:system-ui,sans-serif;padding:2rem;line-height:1.6;">
<h2>%s</h2><p>%s</p>
<script>
(function(){
  var payload = %s;
  var targetOrigin = %s;
  try {
    if (window.opener && targetOrigin) {
      window.opener.postMessage(payload, targetOrigin);
    }
  } catch (e) {}
  if (payload.ok) {
    setTimeout(function(){ window.close(); }, 600);
  }
})();
</script>
</body></html>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(message), string(payloadJSON), string(originJSON))
}

type libraryCryptRequest struct {
	Enabled                 bool   `json:"enabled"`
	Password                string `json:"password"`
	Password2               string `json:"password2"`
	ClearPassword2          bool   `json:"clearPassword2"`
	PasswordsObscured       bool   `json:"passwordsObscured"`
	FilenameEncryption      string `json:"filenameEncryption"`
	DirectoryNameEncryption *bool  `json:"directoryNameEncryption"`
	FilenameEncoding        string `json:"filenameEncoding"`
	EncryptedSuffix         string `json:"encryptedSuffix"`
}

func resolveLibraryCryptSecret(
	req *libraryCryptRequest,
	existing *database.LibraryCryptSecret,
) (database.LibraryCryptSecret, error) {
	if req == nil {
		return database.LibraryCryptSecret{}, nil
	}
	dirEnc := true
	if req.DirectoryNameEncryption != nil {
		dirEnc = *req.DirectoryNameEncryption
	} else if existing != nil && existing.Enabled {
		dirEnc = existing.DirectoryNameEncryption
	}

	pw := req.Password
	pw2 := req.Password2
	if req.ClearPassword2 {
		pw2 = ""
	}
	passwordsObscured := req.PasswordsObscured

	// When updating an existing library and leaving password(s) blank, keep stored obscured secrets.
	if existing != nil {
		if pw == "" && existing.Password != "" {
			pw = existing.Password
			if pw2 == "" && !req.ClearPassword2 {
				pw2 = existing.Password2
				passwordsObscured = true
			} else if pw2 != "" {
				// Primary password is already obscured while user supplied a new salt; normalize salt independently.
				normPW2, err := cryptwrap.NormalizeObscuredPassword(pw2, req.PasswordsObscured)
				if err != nil {
					return database.LibraryCryptSecret{}, err
				}
				pw2 = normPW2
				passwordsObscured = true
			} else {
				passwordsObscured = true
			}
		} else if pw != "" && pw2 == "" && !req.ClearPassword2 && existing.Password2 != "" {
			normPW, err := cryptwrap.NormalizeObscuredPassword(pw, req.PasswordsObscured)
			if err != nil {
				return database.LibraryCryptSecret{}, err
			}
			pw = normPW
			pw2 = existing.Password2
			passwordsObscured = true
		}
	}

	normalized, err := cryptwrap.ValidateAndNormalizeConfig(cryptwrap.Config{
		Enabled:                 req.Enabled,
		Password:                pw,
		Password2:               pw2,
		FilenameEncryption:      req.FilenameEncryption,
		DirectoryNameEncryption: dirEnc,
		FilenameEncoding:        req.FilenameEncoding,
		EncryptedSuffix:         req.EncryptedSuffix,
	}, passwordsObscured)
	if err != nil {
		return database.LibraryCryptSecret{}, err
	}
	return database.LibraryCryptSecret{
		Enabled:                 normalized.Enabled,
		Password:                normalized.Password,
		Password2:               normalized.Password2,
		FilenameEncryption:      normalized.FilenameEncryption,
		DirectoryNameEncryption: normalized.DirectoryNameEncryption,
		FilenameEncoding:        normalized.FilenameEncoding,
		EncryptedSuffix:         normalized.EncryptedSuffix,
	}, nil
}
