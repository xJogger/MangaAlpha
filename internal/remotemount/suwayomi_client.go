package remotemount

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

// suwayomiFlexString accepts either a JSON string, number, or null without error.
type suwayomiFlexString string

func (s *suwayomiFlexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = ""
		return nil
	}
	if trimmed[0] == '"' {
		var str string
		if err := json.Unmarshal(trimmed, &str); err != nil {
			return err
		}
		*s = suwayomiFlexString(str)
		return nil
	}
	*s = suwayomiFlexString(string(trimmed))
	return nil
}

type suwayomiGraphQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type suwayomiGraphQLError struct {
	Message string `json:"message"`
}

type suwayomiGraphQLResponse struct {
	Data   json.RawMessage        `json:"data"`
	Errors []suwayomiGraphQLError `json:"errors"`
}

type suwayomiCategoryNode struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
	Mangas  struct {
		TotalCount int `json:"totalCount"`
	} `json:"mangas"`
}

type suwayomiChapterNode struct {
	ID            int                `json:"id"`
	Name          string             `json:"name"`
	ChapterNumber float64            `json:"chapterNumber"`
	Scanlator     string             `json:"scanlator"`
	UploadDate    suwayomiFlexString `json:"uploadDate"`
	PageCount     int                `json:"pageCount"`
	SourceOrder   int                `json:"sourceOrder"`
	IsRead        bool               `json:"isRead"`
	LastPageRead  int                `json:"lastPageRead"`
}

type suwayomiMangaNode struct {
	ID           int      `json:"id"`
	Title        string   `json:"title"`
	Artist       string   `json:"artist"`
	Author       string   `json:"author"`
	Description  string   `json:"description"`
	Genre        []string `json:"genre"`
	Status       string   `json:"status"`
	ThumbnailURL string   `json:"thumbnailUrl"`
	InLibrary    bool     `json:"inLibrary"`
	Chapters     struct {
		Nodes []suwayomiChapterNode `json:"nodes"`
	} `json:"chapters"`
}

func (m *Manager) suwayomiApplyAuth(ctx context.Context, req *http.Request, acct database.RemoteAccount, rt *accountRuntime) error {
	switch acct.AuthMode {
	case "", database.RemoteAuthModeNone:
		return nil
	case database.RemoteAuthModeBasic:
		if acct.Username != "" || acct.Secret != "" {
			req.SetBasicAuth(acct.Username, acct.Secret)
		}
		return nil
	case database.RemoteAuthModeAPIKey:
		if acct.Secret != "" {
			req.Header.Set("X-API-Key", acct.Secret)
		}
		return nil
	case database.RemoteAuthModeSimpleLogin:
		cookie, err := m.suwayomiEnsureSimpleLogin(ctx, acct, rt, false)
		if err != nil {
			return err
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		return nil
	case database.RemoteAuthModeBearer:
		token, err := m.suwayomiEnsureBearerToken(ctx, acct, rt, false)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return nil
	default:
		return fmt.Errorf("unsupported suwayomi auth mode %q", acct.AuthMode)
	}
}

func (m *Manager) suwayomiRefreshAuth(ctx context.Context, acct database.RemoteAccount, rt *accountRuntime) error {
	switch acct.AuthMode {
	case database.RemoteAuthModeSimpleLogin:
		_, err := m.suwayomiEnsureSimpleLogin(ctx, acct, rt, true)
		return err
	case database.RemoteAuthModeBearer:
		if strings.TrimSpace(acct.Username) == "" {
			return nil
		}
		_, err := m.suwayomiEnsureBearerToken(ctx, acct, rt, true)
		return err
	default:
		return nil
	}
}

func (m *Manager) suwayomiEnsureSimpleLogin(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	force bool,
) (string, error) {
	if !force {
		rt.authMu.Lock()
		cookie := rt.sessionCookie
		rt.authMu.Unlock()
		if cookie != "" {
			return cookie, nil
		}
	}

	ch := rt.sf.DoChan("suw_simple_login", func() (any, error) {
		if !force {
			rt.authMu.Lock()
			cookie := rt.sessionCookie
			rt.authMu.Unlock()
			if cookie != "" {
				return cookie, nil
			}
		}
		sfCtx, sfCancel := context.WithTimeout(m.baseContext(), controlHTTPTimeout)
		defer sfCancel()
		if err := rt.waitRate(sfCtx); err != nil {
			return "", err
		}
		form := url.Values{}
		form.Set("user", acct.Username)
		form.Set("pass", acct.Secret)
		endpoint := strings.TrimRight(acct.BaseURL, "/") + "/login.html"
		req, err := http.NewRequestWithContext(sfCtx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err := rt.controlClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("%w: %s", ErrTransientUpstream, diagnostics.SanitizeText(err.Error()))
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", fmt.Errorf("suwayomi simple_login failed with HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode >= 400 {
			if isTransientHTTPStatus(resp.StatusCode) {
				return "", fmt.Errorf("%w: suwayomi login HTTP %d", ErrTransientUpstream, resp.StatusCode)
			}
			return "", fmt.Errorf("suwayomi simple_login HTTP %d", resp.StatusCode)
		}

		cookies := resp.Cookies()
		if len(cookies) == 0 {
			return "", errors.New("suwayomi simple_login returned no session cookie")
		}
		parts := make([]string, 0, len(cookies))
		for _, c := range cookies {
			if c.Name != "" {
				parts = append(parts, c.Name+"="+c.Value)
			}
		}
		headerVal := strings.Join(parts, "; ")
		rt.authMu.Lock()
		rt.sessionCookie = headerVal
		rt.authMu.Unlock()
		return headerVal, nil
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		cookieStr, _ := res.Val.(string)
		return cookieStr, nil
	}
}

func (m *Manager) suwayomiEnsureBearerToken(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	force bool,
) (string, error) {
	if strings.TrimSpace(acct.Username) == "" {
		return acct.Secret, nil
	}
	if !force {
		rt.authMu.Lock()
		tok := rt.bearerToken
		exp := rt.bearerExpiry
		rt.authMu.Unlock()
		if tok != "" && (exp.IsZero() || time.Now().UTC().Before(exp)) {
			return tok, nil
		}
	}

	ch := rt.sf.DoChan("suw_bearer_login", func() (any, error) {
		if !force {
			rt.authMu.Lock()
			tok := rt.bearerToken
			exp := rt.bearerExpiry
			rt.authMu.Unlock()
			if tok != "" && (exp.IsZero() || time.Now().UTC().Before(exp)) {
				return tok, nil
			}
		}

		sfCtx, sfCancel := context.WithTimeout(m.baseContext(), controlHTTPTimeout)
		defer sfCancel()

		rt.authMu.Lock()
		refreshTok := rt.refreshToken
		rt.authMu.Unlock()

		if refreshTok != "" {
			if accessTok, ok := m.suwayomiTryRefreshToken(sfCtx, acct, rt, refreshTok); ok && accessTok != "" {
				rt.authMu.Lock()
				rt.bearerToken = accessTok
				rt.bearerExpiry = parseJWTExpiry(accessTok, time.Now().UTC().Add(15*time.Minute))
				rt.authMu.Unlock()
				return accessTok, nil
			}
		}

		if err := rt.waitRate(sfCtx); err != nil {
			return "", err
		}
		payload := suwayomiGraphQLRequest{
			Query: `mutation Login($input: LoginInput!) { login(input: $input) { accessToken refreshToken } }`,
			Variables: map[string]any{
				"input": map[string]any{
					"username": acct.Username,
					"password": acct.Secret,
				},
			},
		}
		rawBody, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/graphql"
		req, err := http.NewRequestWithContext(sfCtx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		resp, err := rt.controlClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("%w: %s", ErrTransientUpstream, diagnostics.SanitizeText(err.Error()))
		}
		defer resp.Body.Close()

		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr != nil {
			return "", fmt.Errorf("%w: %v", ErrTransientUpstream, readErr)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if isTransientHTTPStatus(resp.StatusCode) {
				return "", fmt.Errorf("%w: suwayomi login HTTP %d", ErrTransientUpstream, resp.StatusCode)
			}
			return "", fmt.Errorf("suwayomi bearer login HTTP %d", resp.StatusCode)
		}

		var gqlResp suwayomiGraphQLResponse
		if err := json.Unmarshal(respBody, &gqlResp); err != nil {
			return "", fmt.Errorf("decode suwayomi login response: %w", err)
		}
		if len(gqlResp.Errors) > 0 {
			return "", fmt.Errorf("suwayomi login error: %s", diagnostics.SanitizeText(gqlResp.Errors[0].Message))
		}
		var data struct {
			Login struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
			} `json:"login"`
		}
		if err := json.Unmarshal(gqlResp.Data, &data); err != nil {
			return "", fmt.Errorf("decode suwayomi login payload: %w", err)
		}
		accessTok := strings.TrimSpace(data.Login.AccessToken)
		if accessTok == "" {
			return "", errors.New("suwayomi login returned empty accessToken")
		}
		rt.authMu.Lock()
		rt.bearerToken = accessTok
		if trimmedRefresh := strings.TrimSpace(data.Login.RefreshToken); trimmedRefresh != "" {
			rt.refreshToken = trimmedRefresh
		}
		rt.bearerExpiry = parseJWTExpiry(accessTok, time.Now().UTC().Add(15*time.Minute))
		rt.authMu.Unlock()
		return accessTok, nil
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		tokenStr, _ := res.Val.(string)
		return tokenStr, nil
	}
}

func (m *Manager) suwayomiTryRefreshToken(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	refreshToken string,
) (string, bool) {
	if err := rt.waitRate(ctx); err != nil {
		return "", false
	}
	payload := suwayomiGraphQLRequest{
		Query: `mutation RefreshToken($input: RefreshTokenInput!) { refreshToken(input: $input) { accessToken } }`,
		Variables: map[string]any{
			"input": map[string]any{
				"refreshToken": refreshToken,
			},
		},
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", false
	}
	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/graphql"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := rt.controlClient.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false
	}
	var gqlResp suwayomiGraphQLResponse
	if json.Unmarshal(respBody, &gqlResp) != nil || len(gqlResp.Errors) > 0 || len(gqlResp.Data) == 0 {
		return "", false
	}
	var data struct {
		RefreshToken struct {
			AccessToken string `json:"accessToken"`
		} `json:"refreshToken"`
	}
	if json.Unmarshal(gqlResp.Data, &data) != nil {
		return "", false
	}
	tok := strings.TrimSpace(data.RefreshToken.AccessToken)
	return tok, tok != ""
}

func parseJWTExpiry(jwtToken string, fallback time.Time) time.Time {
	parts := strings.Split(jwtToken, ".")
	if len(parts) != 3 {
		return fallback
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fallback
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 {
		return fallback
	}
	exp := time.Unix(claims.Exp, 0).UTC().Add(-60 * time.Second)
	if exp.Before(time.Now().UTC()) {
		return time.Now().UTC().Add(30 * time.Second)
	}
	return exp
}

func (m *Manager) suwayomiDoGraphQL(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	query string,
	variables map[string]any,
) (json.RawMessage, error) {
	reqBody, err := json.Marshal(suwayomiGraphQLRequest{
		Query:     query,
		Variables: variables,
	})
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/graphql"
	canRelogin := acct.AuthMode == database.RemoteAuthModeSimpleLogin ||
		(acct.AuthMode == database.RemoteAuthModeBearer && strings.TrimSpace(acct.Username) != "")

	for attempt := range 2 {
		if err := rt.waitRate(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if err := m.suwayomiApplyAuth(ctx, req, acct, rt); err != nil {
			return nil, err
		}

		resp, err := rt.controlClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrTransientUpstream, diagnostics.SanitizeText(err.Error()))
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseSize))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrTransientUpstream, readErr)
		}

		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && attempt == 0 && canRelogin {
			if refreshErr := m.suwayomiRefreshAuth(ctx, acct, rt); refreshErr == nil {
				continue
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if isTransientHTTPStatus(resp.StatusCode) {
				return nil, fmt.Errorf("%w: suwayomi GraphQL HTTP %d", ErrTransientUpstream, resp.StatusCode)
			}
			return nil, fmt.Errorf("suwayomi GraphQL HTTP %d", resp.StatusCode)
		}

		gqlResp, err := decodeSuwayomiGraphQLResponse(body)
		if err != nil {
			return nil, err
		}
		if len(gqlResp.Errors) > 0 {
			if attempt == 0 && canRelogin && isSuwayomiAuthGraphQLError(gqlResp.Errors) {
				if refreshErr := m.suwayomiRefreshAuth(ctx, acct, rt); refreshErr == nil {
					continue
				}
			}
			msg := strings.TrimSpace(gqlResp.Errors[0].Message)
			if msg == "" {
				msg = "unknown GraphQL error"
			}
			return nil, fmt.Errorf("%w: suwayomi GraphQL error: %s", ErrTransientUpstream, diagnostics.SanitizeText(msg))
		}
		return gqlResp.Data, nil
	}
	return nil, errors.New("suwayomi GraphQL request failed after auth retry")
}

func decodeSuwayomiGraphQLResponse(raw []byte) (suwayomiGraphQLResponse, error) {
	var gqlResp suwayomiGraphQLResponse
	if err := json.Unmarshal(raw, &gqlResp); err != nil {
		return suwayomiGraphQLResponse{}, fmt.Errorf("decode suwayomi GraphQL response: %w", err)
	}
	return gqlResp, nil
}

func isSuwayomiAuthGraphQLError(errs []suwayomiGraphQLError) bool {
	for _, e := range errs {
		msg := strings.ToLower(e.Message)
		if strings.Contains(msg, "unauthorized") || strings.Contains(msg, "unauthenticated") || strings.Contains(msg, "expired") {
			return true
		}
	}
	return false
}

func (m *Manager) suwayomiListTargets(ctx context.Context, acct database.RemoteAccount, rt *accountRuntime) ([]RemoteTarget, error) {
	const query = `query { categories { nodes { id name default mangas { totalCount } } } }`
	data, err := m.suwayomiDoGraphQL(ctx, acct, rt, query, nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Categories struct {
			Nodes []suwayomiCategoryNode `json:"nodes"`
		} `json:"categories"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("decode suwayomi categories: %w", err)
	}

	totalAll := 0
	for _, cat := range parsed.Categories.Nodes {
		if cat.Mangas.TotalCount > 0 {
			totalAll += cat.Mangas.TotalCount
		}
	}
	targets := make([]RemoteTarget, 0, len(parsed.Categories.Nodes)+1)
	targets = append(targets, RemoteTarget{
		ID:          "all",
		Name:        "All Library",
		Kind:        database.RemoteAccountKindSuwayomi,
		SeriesCount: totalAll,
	})
	for _, cat := range parsed.Categories.Nodes {
		name := nonEmptyString(strings.TrimSpace(cat.Name), fmt.Sprintf("Category %d", cat.ID))
		targets = append(targets, RemoteTarget{
			ID:          "category:" + strconv.Itoa(cat.ID),
			Name:        name,
			Kind:        database.RemoteAccountKindSuwayomi,
			SeriesCount: max(0, cat.Mangas.TotalCount),
		})
	}
	return targets, nil
}

// suwayomiFetchCatalog executes a single pure-metadata GraphQL query without calling fetchChapterPages.
func (m *Manager) suwayomiFetchCatalog(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	targetID string,
) ([]suwayomiMangaNode, error) {
	target := strings.TrimSpace(targetID)
	if strings.HasPrefix(strings.ToLower(target), "category:") {
		rawCatID := strings.TrimSpace(target[len("category:"):])
		catID, err := strconv.Atoi(rawCatID)
		if err != nil {
			return nil, fmt.Errorf("invalid suwayomi category target %q", targetID)
		}
		const catQuery = `query($categoryId: Int!) {
  category(id: $categoryId) {
    id
    name
    mangas {
      nodes {
        id title artist author description genre status thumbnailUrl inLibrary
        chapters {
          nodes {
            id name chapterNumber scanlator uploadDate pageCount sourceOrder isRead lastPageRead
          }
        }
      }
    }
  }
}`
		data, err := m.suwayomiDoGraphQL(ctx, acct, rt, catQuery, map[string]any{"categoryId": catID})
		if err != nil {
			return nil, err
		}
		return parseSuwayomiCatalogData(data, true)
	}

	const allQuery = `query {
  mangas(condition: { inLibrary: true }) {
    nodes {
      id title artist author description genre status thumbnailUrl inLibrary
      chapters {
        nodes {
          id name chapterNumber scanlator uploadDate pageCount sourceOrder isRead lastPageRead
        }
      }
    }
  }
}`
	data, err := m.suwayomiDoGraphQL(ctx, acct, rt, allQuery, nil)
	if err != nil {
		return nil, err
	}
	return parseSuwayomiCatalogData(data, false)
}

func parseSuwayomiCatalogData(data json.RawMessage, isCategory bool) ([]suwayomiMangaNode, error) {
	if isCategory {
		var payload struct {
			Category *struct {
				Mangas struct {
					Nodes []suwayomiMangaNode `json:"nodes"`
				} `json:"mangas"`
			} `json:"category"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("decode suwayomi category catalog: %w", err)
		}
		if payload.Category == nil {
			return nil, nil
		}
		return payload.Category.Mangas.Nodes, nil
	}
	var payload struct {
		Mangas struct {
			Nodes []suwayomiMangaNode `json:"nodes"`
		} `json:"mangas"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("decode suwayomi library catalog: %w", err)
	}
	return payload.Mangas.Nodes, nil
}

func (m *Manager) suwayomiFetchLastUpdateTimestamp(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
) (int64, error) {
	const query = `query { lastUpdateTimestamp { timestamp } }`
	data, err := m.suwayomiDoGraphQL(ctx, acct, rt, query, nil)
	if err != nil {
		return 0, err
	}
	var payload struct {
		LastUpdateTimestamp struct {
			Timestamp suwayomiFlexString `json:"timestamp"`
		} `json:"lastUpdateTimestamp"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return 0, fmt.Errorf("decode suwayomi lastUpdateTimestamp: %w", err)
	}
	tsStr := strings.TrimSpace(string(payload.LastUpdateTimestamp.Timestamp))
	if tsStr == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return 0, nil
	}
	return n, nil
}

// suwayomiFetchChapterPages lazily resolves the page list for one chapter on demand when opened.
func (m *Manager) suwayomiFetchChapterPages(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	chapterID int,
) ([]string, error) {
	const mutation = `mutation($input: FetchChapterPagesInput!) {
  fetchChapterPages(input: $input) {
    pages
  }
}`
	data, err := m.suwayomiDoGraphQL(ctx, acct, rt, mutation, map[string]any{
		"input": map[string]any{
			"chapterId": chapterID,
		},
	})
	if err != nil {
		return nil, err
	}
	return parseSuwayomiChapterPagesData(data)
}

func parseSuwayomiChapterPagesData(data json.RawMessage) ([]string, error) {
	var payload struct {
		FetchChapterPages struct {
			Pages []string `json:"pages"`
		} `json:"fetchChapterPages"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("decode suwayomi fetchChapterPages: %w", err)
	}
	return payload.FetchChapterPages.Pages, nil
}

func (m *Manager) suwayomiFetchMediaBytes(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	mediaPath, ifNoneMatch string,
) (data []byte, mediaType string, etag string, notModified bool, statusCode int, err error) {
	targetURL, err := resolveRelativeOrPinnedURL(acct.BaseURL, mediaPath)
	if err != nil {
		return nil, "", "", false, 0, err
	}
	canRelogin := acct.AuthMode == database.RemoteAuthModeSimpleLogin ||
		(acct.AuthMode == database.RemoteAuthModeBearer && strings.TrimSpace(acct.Username) != "")

	for attempt := range 2 {
		if err := rt.waitRate(ctx); err != nil {
			return nil, "", "", false, 0, err
		}
		reqCtx, cancel := context.WithCancel(ctx)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			cancel()
			return nil, "", "", false, 0, err
		}
		if err := m.suwayomiApplyAuth(reqCtx, req, acct, rt); err != nil {
			cancel()
			return nil, "", "", false, 0, err
		}
		if inm := strings.TrimSpace(ifNoneMatch); inm != "" {
			req.Header.Set("If-None-Match", inm)
		}

		resp, err := rt.mediaClient.Do(req)
		if err != nil {
			cancel()
			return nil, "", "", false, 0, fmt.Errorf("%w: %s", ErrTransientUpstream, diagnostics.SanitizeText(err.Error()))
		}

		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && attempt == 0 && canRelogin {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
			_ = resp.Body.Close()
			cancel()
			if refreshErr := m.suwayomiRefreshAuth(ctx, acct, rt); refreshErr == nil {
				continue
			}
			return nil, "", "", false, resp.StatusCode, fmt.Errorf("suwayomi media HTTP %d", resp.StatusCode)
		}

		respETag := strings.TrimSpace(resp.Header.Get("ETag"))
		if resp.StatusCode == http.StatusNotModified {
			_ = resp.Body.Close()
			cancel()
			return nil, "", respETag, true, resp.StatusCode, nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
			_ = resp.Body.Close()
			cancel()
			if resp.StatusCode == http.StatusNotFound {
				return nil, "", "", false, resp.StatusCode, fmt.Errorf("%w: suwayomi media HTTP 404", ErrRemoteNotFound)
			}
			if isTransientHTTPStatus(resp.StatusCode) {
				return nil, "", "", false, resp.StatusCode, fmt.Errorf("%w: suwayomi media HTTP %d", ErrTransientUpstream, resp.StatusCode)
			}
			return nil, "", "", false, resp.StatusCode, fmt.Errorf("suwayomi media HTTP %d", resp.StatusCode)
		}

		idleReader := netguard.NewIdleTimeoutReader(resp.Body, mediaReadIdleTimeout, cancel)
		raw, readErr := io.ReadAll(io.LimitReader(idleReader, maxRemoteImageBytes+1))
		_ = idleReader.Close()
		_ = resp.Body.Close()
		cancel()
		if readErr != nil {
			return nil, "", "", false, resp.StatusCode, fmt.Errorf("%w: %v", ErrTransientUpstream, readErr)
		}
		if len(raw) > maxRemoteImageBytes {
			return nil, "", "", false, resp.StatusCode, fmt.Errorf("%w: media exceeds max bytes", ErrInvalidRemoteImage)
		}
		mime, vErr := validateRemoteImageData(raw)
		if vErr != nil {
			return nil, "", "", false, resp.StatusCode, vErr
		}
		return raw, mime, respETag, false, resp.StatusCode, nil
	}
	return nil, "", "", false, 0, errors.New("suwayomi media request failed")
}
