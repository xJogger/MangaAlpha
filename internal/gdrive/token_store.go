// Single SQLite-backed OAuth2 TokenStore with singleflight refresh serialization and
// in-memory configmap.Mapper bridge for rclone/backend/drive (zero rclone.conf).
// INVARIANT(§3.4, §5.1)

package gdrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs/config/configmap"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const tokenExpirySafetyMargin = 60 * time.Second

// AccountStore is the minimal persistence contract required by TokenStore and Manager.
type AccountStore interface {
	GDriveAccountSecret(ctx context.Context, id string) (database.GDriveAccountSecret, error)
	UpdateGDriveAccountToken(ctx context.Context, id, tokenJSON, email string) error
}

// TokenStore centralizes Google Drive OAuth2 access token retrieval, singleflight refresh,
// and atomic SQLite writeback across both scan (rclone ListR) and read (fileId Range) paths.
type TokenStore struct {
	store      AccountStore
	httpClient func(useProxy bool) *http.Client
	authURL    string
	tokenURL   string

	mu           sync.RWMutex
	tokens       map[string]*oauth2.Token
	refreshGroup singleflight.Group
}

func newTokenStore(store AccountStore, httpClient func(useProxy bool) *http.Client, authURL, tokenURL string) *TokenStore {
	return &TokenStore{
		store:      store,
		httpClient: httpClient,
		authURL:    authURL,
		tokenURL:   tokenURL,
		tokens:     make(map[string]*oauth2.Token),
	}
}

// Invalidate drops any cached token for accountID so subsequent reads reload from SQLite.
func (ts *TokenStore) Invalidate(accountID string) {
	if ts == nil {
		return
	}
	ts.mu.Lock()
	delete(ts.tokens, strings.TrimSpace(accountID))
	ts.mu.Unlock()
}

// ValidToken returns a usable Bearer token for accountID, refreshing via singleflight if
// the cached/persisted token is expired or within tokenExpirySafetyMargin.
func (ts *TokenStore) ValidToken(ctx context.Context, accountID string) (*oauth2.Token, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, errors.New("gdrive: missing account id")
	}

	ts.mu.RLock()
	cached := cloneToken(ts.tokens[accountID])
	ts.mu.RUnlock()
	if isTokenUsable(cached, time.Now()) {
		return cached, nil
	}

	acct, err := ts.store.GDriveAccountSecret(ctx, accountID)
	if err != nil {
		return nil, err
	}
	stored, err := parseTokenJSON(acct.TokenJSON)
	if err != nil {
		return nil, err
	}
	if isTokenUsable(stored, time.Now()) {
		ts.setCached(accountID, stored)
		return cloneToken(stored), nil
	}
	return ts.ForceRefresh(ctx, accountID, stored.AccessToken)
}

// ForceRefresh refreshes the OAuth2 token for accountID via singleflight.
// If another concurrent caller already refreshed past failedAccessToken, the fresh token
// is returned immediately without issuing a duplicate refresh request.
func (ts *TokenStore) ForceRefresh(ctx context.Context, accountID, failedAccessToken string) (*oauth2.Token, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, errors.New("gdrive: missing account id")
	}

	v, err, _ := ts.refreshGroup.Do(accountID, func() (any, error) {
		ts.mu.RLock()
		current := cloneToken(ts.tokens[accountID])
		ts.mu.RUnlock()
		if failedAccessToken != "" && current != nil && current.AccessToken != "" &&
			current.AccessToken != failedAccessToken && isTokenUsable(current, time.Now()) {
			return current, nil
		}

		// Use a detached bounded context for refresh so one canceled reader does not abort
		// a shared token refresh needed by sibling readers.
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
		defer cancel()

		acct, err := ts.store.GDriveAccountSecret(refreshCtx, accountID)
		if err != nil {
			return nil, err
		}
		tok, err := parseTokenJSON(acct.TokenJSON)
		if err != nil {
			return nil, err
		}
		if failedAccessToken != "" && tok.AccessToken != "" &&
			tok.AccessToken != failedAccessToken && isTokenUsable(tok, time.Now()) {
			ts.setCached(accountID, tok)
			return cloneToken(tok), nil
		}
		if strings.TrimSpace(tok.RefreshToken) == "" {
			return nil, errors.New("gdrive: access token expired and no refresh_token is stored; please re-authorize")
		}
		if strings.TrimSpace(acct.ClientID) == "" {
			return nil, errors.New("gdrive: access token expired and client_id is not configured; provide client_id/client_secret or re-paste a fresh rclone token JSON")
		}

		cfg := &oauth2.Config{
			ClientID:     strings.TrimSpace(acct.ClientID),
			ClientSecret: strings.TrimSpace(acct.ClientSecret),
			Scopes:       []string{DefaultScope},
			Endpoint: oauth2.Endpoint{
				AuthURL:  ts.authURL,
				TokenURL: ts.tokenURL,
			},
		}
		// Force oauth2.TokenSource to execute a refresh even if Expiry wasn't past zero.
		seed := &oauth2.Token{
			RefreshToken: tok.RefreshToken,
			TokenType:    tok.TokenType,
			Expiry:       time.Now().Add(-time.Minute),
		}
		// Inject SSRF-hardened netguard *http.Client matching account.UseProxy (never http.DefaultClient).
		oauthCtx := context.WithValue(refreshCtx, oauth2.HTTPClient, ts.httpClient(acct.UseProxy))
		refreshed, err := cfg.TokenSource(oauthCtx, seed).Token()
		if err != nil {
			return nil, fmt.Errorf("gdrive: oauth2 token refresh failed: %w", err)
		}
		if strings.TrimSpace(refreshed.RefreshToken) == "" {
			refreshed.RefreshToken = tok.RefreshToken
		}
		rawJSON, err := marshalTokenJSON(refreshed)
		if err != nil {
			return nil, err
		}
		if err := ts.store.UpdateGDriveAccountToken(refreshCtx, accountID, rawJSON, ""); err != nil {
			return nil, err
		}
		ts.setCached(accountID, refreshed)
		return cloneToken(refreshed), nil
	})
	if err != nil {
		return nil, err
	}
	return cloneToken(v.(*oauth2.Token)), nil
}

// SaveExternalToken persists a token JSON written back by rclone/backend/drive via sqliteConfigMap.Set.
func (ts *TokenStore) SaveExternalToken(ctx context.Context, accountID, tokenJSON string) error {
	tok, canonical, err := ParseAndValidateTokenJSON(tokenJSON)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := ts.store.UpdateGDriveAccountToken(writeCtx, accountID, canonical, ""); err != nil {
		return err
	}
	ts.setCached(accountID, tok)
	return nil
}

// CurrentTokenJSON returns the latest serialized token JSON for sqliteConfigMap.Get("token").
func (ts *TokenStore) CurrentTokenJSON(ctx context.Context, accountID, fallback string) string {
	ts.mu.RLock()
	cached := cloneToken(ts.tokens[strings.TrimSpace(accountID)])
	ts.mu.RUnlock()
	if cached != nil {
		if encoded, err := marshalTokenJSON(cached); err == nil {
			return encoded
		}
	}
	if ts.store != nil {
		if acct, err := ts.store.GDriveAccountSecret(ctx, accountID); err == nil && strings.TrimSpace(acct.TokenJSON) != "" {
			if tok, err := parseTokenJSON(acct.TokenJSON); err == nil {
				ts.setCached(accountID, tok)
			}
			return acct.TokenJSON
		}
	}
	return fallback
}

func (ts *TokenStore) setCached(accountID string, tok *oauth2.Token) {
	if tok == nil {
		return
	}
	ts.mu.Lock()
	ts.tokens[strings.TrimSpace(accountID)] = cloneToken(tok)
	ts.mu.Unlock()
}

func isTokenUsable(tok *oauth2.Token, now time.Time) bool {
	if tok == nil || strings.TrimSpace(tok.AccessToken) == "" {
		return false
	}
	if tok.Expiry.IsZero() {
		return true
	}
	return tok.Expiry.After(now.Add(tokenExpirySafetyMargin))
}

func cloneToken(tok *oauth2.Token) *oauth2.Token {
	if tok == nil {
		return nil
	}
	cp := *tok
	return &cp
}

func parseTokenJSON(raw string) (*oauth2.Token, error) {
	tok, _, err := ParseAndValidateTokenJSON(raw)
	return tok, err
}

func marshalTokenJSON(tok *oauth2.Token) (string, error) {
	if tok == nil {
		return "", errors.New("gdrive: nil token")
	}
	tokenType := strings.TrimSpace(tok.TokenType)
	if tokenType == "" {
		tokenType = "Bearer"
	}
	payload := struct {
		AccessToken  string    `json:"access_token"`
		TokenType    string    `json:"token_type"`
		RefreshToken string    `json:"refresh_token,omitempty"`
		Expiry       time.Time `json:"expiry,omitempty"`
	}{
		AccessToken:  strings.TrimSpace(tok.AccessToken),
		TokenType:    tokenType,
		RefreshToken: strings.TrimSpace(tok.RefreshToken),
		Expiry:       tok.Expiry.UTC(),
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// sqliteConfigMap implements rclone's configmap.Mapper in memory without rclone.conf.
// Writes to "token" are intercepted and atomically persisted into TokenStore / SQLite.
type sqliteConfigMap struct {
	accountID string
	tokens    *TokenStore
	values    map[string]string
	mu        sync.RWMutex
}

var _ configmap.Mapper = (*sqliteConfigMap)(nil)

func newSQLiteConfigMap(
	account database.GDriveAccountSecret,
	rootFolderID string,
	tokens *TokenStore,
	authURL, tokenURL string,
) *sqliteConfigMap {
	vals := map[string]string{
		"scope":                   "drive.readonly",
		"skip_gdocs":              "true",
		"skip_dangling_shortcuts": "true",
		"token":                   strings.TrimSpace(account.TokenJSON),
	}
	if cid := strings.TrimSpace(account.ClientID); cid != "" {
		vals["client_id"] = cid
	}
	if sec := strings.TrimSpace(account.ClientSecret); sec != "" {
		vals["client_secret"] = sec
	}
	if td := strings.TrimSpace(account.TeamDriveID); td != "" {
		vals["team_drive"] = td
	}
	if rf := strings.TrimSpace(rootFolderID); rf != "" && rf != "root" {
		vals["root_folder_id"] = rf
	}
	if authURL != "" && authURL != defaultGoogleAuthURL {
		vals["auth_url"] = authURL
	}
	if tokenURL != "" && tokenURL != defaultGoogleTokenURL {
		vals["token_url"] = tokenURL
	}
	return &sqliteConfigMap{
		accountID: account.ID,
		tokens:    tokens,
		values:    vals,
	}
}

func (m *sqliteConfigMap) Get(key string) (string, bool) {
	if key == "token" && m.tokens != nil {
		m.mu.RLock()
		fallback := m.values["token"]
		m.mu.RUnlock()
		val := m.tokens.CurrentTokenJSON(context.Background(), m.accountID, fallback)
		if val != "" {
			return val, true
		}
		return "", false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.values[key]
	return v, ok
}

func (m *sqliteConfigMap) Set(key, value string) {
	m.mu.Lock()
	m.values[key] = value
	m.mu.Unlock()
	if key == "token" && m.tokens != nil && m.accountID != "" {
		_ = m.tokens.SaveExternalToken(context.Background(), m.accountID, value)
	}
}
