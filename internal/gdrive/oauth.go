// OAuth2 authorization helpers, rclone authorize Token JSON validation, and user email
// probe routed strictly through internal/netguard SSRF-safe HTTP clients.
// INVARIANT(§3.4, §5.1)

package gdrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	// DefaultScope enforces least-privilege read-only Google Drive access.
	DefaultScope = "https://www.googleapis.com/auth/drive.readonly"

	defaultGoogleAuthURL  = "https://accounts.google.com/o/oauth2/auth"
	defaultGoogleTokenURL = "https://oauth2.googleapis.com/token" //nolint:gosec // Public OAuth2 token endpoint URL, not a credential.
	defaultDriveAPIBase   = "https://www.googleapis.com/drive/v3"
)

// ParseAndValidateTokenJSON validates a pasted `rclone authorize "drive"` or OAuth2 Token JSON
// payload and returns both the parsed *oauth2.Token and canonical serialized JSON.
// Error messages never echo token secrets.
func ParseAndValidateTokenJSON(raw string) (*oauth2.Token, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", errors.New("gdrive: token JSON is empty")
	}
	// Users sometimes paste the full `rclone authorize` output containing surrounding lines;
	// extract the first balanced top-level JSON object when present.
	if idx := strings.IndexByte(trimmed, '{'); idx >= 0 {
		if last := strings.LastIndexByte(trimmed, '}'); last > idx {
			trimmed = strings.TrimSpace(trimmed[idx : last+1])
		}
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		Expiry       string `json:"expiry"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, "", errors.New("gdrive: invalid token JSON format")
	}
	access := strings.TrimSpace(payload.AccessToken)
	refresh := strings.TrimSpace(payload.RefreshToken)
	if access == "" && refresh == "" {
		return nil, "", errors.New("gdrive: token JSON must contain access_token or refresh_token")
	}
	tokType := strings.TrimSpace(payload.TokenType)
	if tokType == "" {
		tokType = "Bearer"
	}
	var expiry time.Time
	if expRaw := strings.TrimSpace(payload.Expiry); expRaw != "" {
		parsed, err := time.Parse(time.RFC3339Nano, expRaw)
		if err != nil {
			parsed, err = time.Parse(time.RFC3339, expRaw)
		}
		if err != nil {
			return nil, "", errors.New("gdrive: invalid token expiry timestamp")
		}
		expiry = parsed.UTC()
	}
	tok := &oauth2.Token{
		AccessToken:  access,
		TokenType:    tokType,
		RefreshToken: refresh,
		Expiry:       expiry,
	}
	canonical, err := marshalTokenJSON(tok)
	if err != nil {
		return nil, "", err
	}
	return tok, canonical, nil
}

// BuildAuthURL constructs a Google OAuth2 authorization URL using least-privilege drive.readonly scope.
func (m *Manager) BuildAuthURL(clientID, clientSecret, redirectURL, state string) (string, error) {
	clientID = strings.TrimSpace(clientID)
	redirectURL = strings.TrimSpace(redirectURL)
	state = strings.TrimSpace(state)
	if clientID == "" {
		return "", errors.New("gdrive: client_id is required for OAuth")
	}
	if redirectURL == "" {
		return "", errors.New("gdrive: redirect_url is required")
	}
	if state == "" {
		return "", errors.New("gdrive: oauth state is required")
	}
	cfg := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: strings.TrimSpace(clientSecret),
		RedirectURL:  redirectURL,
		Scopes:       []string{DefaultScope},
		Endpoint: oauth2.Endpoint{
			AuthURL:  m.authURL,
			TokenURL: m.tokenURL,
		},
	}
	return cfg.AuthCodeURL(
		state,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
	), nil
}

// ExchangeAuthCode trades an OAuth2 authorization code for tokens via the SSRF-hardened netguard client.
func (m *Manager) ExchangeAuthCode(
	ctx context.Context,
	clientID, clientSecret, redirectURL, code string,
	useProxy bool,
) (*oauth2.Token, string, error) {
	clientID = strings.TrimSpace(clientID)
	code = strings.TrimSpace(code)
	if clientID == "" || code == "" {
		return nil, "", errors.New("gdrive: client_id and code are required")
	}
	cfg := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: strings.TrimSpace(clientSecret),
		RedirectURL:  strings.TrimSpace(redirectURL),
		Scopes:       []string{DefaultScope},
		Endpoint: oauth2.Endpoint{
			AuthURL:  m.authURL,
			TokenURL: m.tokenURL,
		},
	}
	oauthCtx := context.WithValue(ctx, oauth2.HTTPClient, m.apiHTTPClient(useProxy))
	tok, err := cfg.Exchange(oauthCtx, code)
	if err != nil {
		return nil, "", fmt.Errorf("gdrive: oauth code exchange failed: %w", err)
	}
	canonical, err := marshalTokenJSON(tok)
	if err != nil {
		return nil, "", err
	}
	return tok, canonical, nil
}

// ProbeUserEmail fetches the authenticated Google Drive account email via metadata-only /about.
func (m *Manager) ProbeUserEmail(ctx context.Context, accessToken string, useProxy bool) (string, error) {
	email, _, err := m.probeUserEmailStatus(ctx, accessToken, useProxy)
	return email, err
}

func (m *Manager) probeUserEmailStatus(ctx context.Context, accessToken string, useProxy bool) (string, int, error) {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return "", 0, errors.New("gdrive: empty access token")
	}
	endpoint := strings.TrimRight(m.apiBaseURL, "/") + "/about?fields=user(emailAddress,displayName)"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := m.apiHTTPClient(useProxy).Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, fmt.Errorf("gdrive: /about returned HTTP %d", resp.StatusCode)
	}
	var about struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
			DisplayName  string `json:"displayName"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &about); err != nil {
		return "", resp.StatusCode, fmt.Errorf("gdrive: parse /about response: %w", err)
	}
	if email := strings.TrimSpace(about.User.EmailAddress); email != "" {
		return email, resp.StatusCode, nil
	}
	return strings.TrimSpace(about.User.DisplayName), resp.StatusCode, nil
}
