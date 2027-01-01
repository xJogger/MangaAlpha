package bangumi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/xJogger/fake-komga-115/internal/database"
)

var (
	ErrNSFWBlocked            = errors.New("NSFW Bangumi subjects are disabled")
	ErrSubjectNotFound        = errors.New("Bangumi subject not found")
	ErrCoverUnavailable error = coverUnavailableError{}
)

type coverUnavailableError struct{}

func (coverUnavailableError) Error() string          { return "Bangumi cover unavailable" }
func (coverUnavailableError) CoverUnavailable() bool { return true }

type LiveClient struct {
	baseURL             string
	clientMu            sync.RWMutex
	http                *http.Client
	transport           *http.Transport
	customTestTransport bool
	proxyRaw            string
	limiter             *rate.Limiter
	coverLimiter        *rate.Limiter
	coverCheckLimiter   *rate.Limiter
	readToken           func(context.Context) string
	coverRetryWaits     []time.Duration
	coverRetryWait      func(context.Context, time.Duration) error
	r800Timeout         time.Duration
}

func NewLiveClient() *LiveClient {
	tr, _ := NewBangumiTransport("", 20*time.Second)
	return &LiveClient{
		baseURL:           "https://api.bgm.tv",
		http:              newLiveHTTPClient(tr),
		transport:         tr,
		limiter:           rate.NewLimiter(rate.Limit(2.0), 2),
		coverLimiter:      rate.NewLimiter(rate.Limit(12.0), 8),
		coverCheckLimiter: rate.NewLimiter(rate.Limit(8.0), 6),
		coverRetryWaits:   []time.Duration{250 * time.Millisecond, 600 * time.Millisecond},
		coverRetryWait:    waitCoverRetry,
	}
}

func waitCoverRetry(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// IsPermanentCoverHTTPStatus reports whether an upstream cover HTTP status
// indicates a permanently absent/denied cover that should not be retried.
func IsPermanentCoverHTTPStatus(code int) bool {
	switch code {
	case http.StatusNoContent, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return true
	default:
		return false
	}
}

// IsTransientCoverHTTPStatus reports whether an upstream cover HTTP status is
// transient and eligible for bounded retry.
func IsTransientCoverHTTPStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return code >= 520 && code <= 524
	}
}

func (c *LiveClient) SetProxyURL(proxyURL string) error {
	_, normalized, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return err
	}
	c.clientMu.RLock()
	same := !c.customTestTransport && c.transport != nil && c.proxyRaw == normalized
	c.clientMu.RUnlock()
	if same {
		return nil
	}
	tr, err := NewBangumiTransport(normalized, 20*time.Second)
	if err != nil {
		return err
	}
	c.clientMu.Lock()
	if !c.customTestTransport && c.transport != nil && c.proxyRaw == normalized {
		c.clientMu.Unlock()
		tr.CloseIdleConnections()
		return nil
	}
	prev := c.transport
	c.transport = tr
	c.http = newLiveHTTPClient(tr)
	c.customTestTransport = false
	c.proxyRaw = normalized
	c.clientMu.Unlock()
	if prev != nil {
		prev.CloseIdleConnections()
	}
	return nil
}

// SharedTransport returns the underlying pooled *http.Transport matching proxyURL,
// allowing public Bangumi cover downloads and LiveClient API requests to share
// warm keep-alive connections for the same proxy configuration.
func (c *LiveClient) SharedTransport(proxyURL string) (*http.Transport, error) {
	_, normalized, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return nil, err
	}
	c.clientMu.RLock()
	if c.transport != nil && c.proxyRaw == normalized {
		tr := c.transport
		c.clientMu.RUnlock()
		return tr, nil
	}
	c.clientMu.RUnlock()

	tr, err := NewBangumiTransport(normalized, 20*time.Second)
	if err != nil {
		return nil, err
	}
	c.clientMu.Lock()
	if c.transport != nil && c.proxyRaw == normalized {
		existing := c.transport
		c.clientMu.Unlock()
		tr.CloseIdleConnections()
		return existing, nil
	}
	prev := c.transport
	c.transport = tr
	if !c.customTestTransport {
		c.http = newLiveHTTPClient(tr)
	}
	c.proxyRaw = normalized
	c.clientMu.Unlock()
	if prev != nil {
		prev.CloseIdleConnections()
	}
	return tr, nil
}

func (c *LiveClient) CloseIdleConnections() {
	if c == nil {
		return
	}
	c.clientMu.RLock()
	tr := c.transport
	client := c.http
	c.clientMu.RUnlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
	if client != nil {
		client.CloseIdleConnections()
	}
}

func trustedBangumiAPI(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() == "api.bgm.tv" && u.User == nil &&
		(u.Port() == "" || u.Port() == "443")
}

func newLiveHTTPClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout: 25 * time.Second, Transport: transport, CheckRedirect: checkBangumiRedirect,
	}
}

func checkBangumiRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return http.ErrUseLastResponse
	}
	for _, previous := range via {
		if req.URL.Host != previous.URL.Host || req.URL.Scheme != previous.URL.Scheme {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			// OAuth POST bodies can carry refresh tokens and client secrets.
			if strings.HasPrefix(via[0].URL.Path, "/oauth/") {
				return http.ErrUseLastResponse
			}
			break
		}
	}
	if !trustedBangumiAPI(req.URL) {
		req.Header.Del("Authorization")
	}
	return nil
}

func setBangumiBearer(req *http.Request, token string) {
	if token != "" && trustedBangumiAPI(req.URL) {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

func showLiveNSFW(ctx context.Context) bool {
	scope, ok := database.UserScopeFromContext(ctx)
	return ok && scope.EffectiveShowNSFW()
}

func (c *LiveClient) bearer(ctx context.Context, target *url.URL) string {
	if c.readToken != nil && trustedBangumiAPI(target) && showLiveNSFW(ctx) {
		return c.readToken(ctx)
	}
	return ""
}

func (c *LiveClient) doRead(req *http.Request, token string, cover bool) (*http.Response, error) {
	setBangumiBearer(req, token)
	client, _ := c.httpClient()
	if cover {
		coverClient := *client
		coverClient.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if !IsAllowedBangumiCoverURL(next.URL.String()) {
				return http.ErrUseLastResponse
			}
			return checkBangumiRedirect(next, via)
		}
		client = &coverClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		// Redirect and transport errors can include arbitrary upstream strings.
		return nil, errors.New("Bangumi request failed")
	}
	return resp, nil
}

func (c *LiveClient) httpClient() (*http.Client, string) {
	c.clientMu.RLock()
	defer c.clientMu.RUnlock()
	return c.http, c.proxyRaw
}

type apiSubjectResponse struct {
	ID       int64      `json:"id"`
	Type     int        `json:"type"`
	Platform string     `json:"platform"`
	Name     string     `json:"name"`
	NameCN   string     `json:"name_cn"`
	Summary  string     `json:"summary"`
	NSFW     *bool      `json:"nsfw"`
	Series   bool       `json:"series"`
	Date     string     `json:"date"`
	Volumes  int        `json:"volumes"`
	Eps      int        `json:"eps"`
	MetaTags []string   `json:"meta_tags"`
	Tags     []TagCount `json:"tags"`
	Images   struct {
		Common string `json:"common"`
		Medium string `json:"medium"`
		Large  string `json:"large"`
	} `json:"images"`
	Rating struct {
		Score float64 `json:"score"`
		Rank  int     `json:"rank"`
	} `json:"rating"`
	Score   float64          `json:"score"`
	Rank    int              `json:"rank"`
	Infobox []apiInfoboxItem `json:"infobox"`
}

type apiInfoboxItem struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type apiPersonRelation struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Relation string `json:"relation"`
}

type apiSubjectRelationItem struct {
	ID       int64  `json:"id"`
	Type     int    `json:"type"`
	Name     string `json:"name"`
	NameCN   string `json:"name_cn"`
	Relation string `json:"relation"`
	NSFW     *bool  `json:"nsfw"`
	Date     string `json:"date"`
	Summary  string `json:"summary"`
	Images   struct {
		Common string `json:"common"`
		Medium string `json:"medium"`
		Large  string `json:"large"`
	} `json:"images"`
}

func (c *LiveClient) Search(
	ctx context.Context,
	keyword string,
	parsed ParsedQuery,
	targetIsOneShot bool,
	limit int,
) ([]SubjectCandidate, error) {
	keyword = firstNonEmptyString(StripArchiveExt(keyword), strings.TrimSpace(keyword))
	if keyword == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 25 {
		limit = 15
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	allowNSFW := showLiveNSFW(ctx)
	var nsfwFilter any // null includes both classifications for authorized Bangumi accounts.
	if !allowNSFW {
		nsfwFilter = false
	}
	reqBody, _ := json.Marshal(map[string]any{
		"keyword": keyword,
		"filter": map[string]any{
			"type": []int{1},
			"nsfw": nsfwFilter,
		},
	})
	url := fmt.Sprintf("%s/v0/search/subjects?limit=%d", strings.TrimRight(c.baseURL, "/"), limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.doRead(req, c.bearer(ctx, req.URL), false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Bangumi search API returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Data []apiSubjectResponse `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, errors.New("invalid Bangumi search response")
	}
	if len(parsed.Candidates) == 0 {
		parsed = ParseSeriesName(keyword)
	}
	out := make([]SubjectCandidate, 0, len(payload.Data))
	for _, item := range payload.Data {
		if item.Type != 1 || !allowNSFW && (item.NSFW == nil || *item.NSFW) {
			continue
		}
		cand := mapAPISubject(item, nil)
		score, breakdown := ScoreCandidateDetailed(parsed, cand, targetIsOneShot)
		cand.Confidence = score
		cand.Breakdown = &breakdown
		if len(parsed.compoundTitles) > 0 && cand.Confidence == 0 {
			continue
		}
		out = append(out, cand)
	}
	sortSubjectCandidates(out, keyword, targetIsOneShot)
	return out, nil
}

func (c *LiveClient) SubjectByID(ctx context.Context, subjectID int64) (SubjectCandidate, error) {
	item, token, err := c.subject(ctx, subjectID)
	if err != nil {
		return SubjectCandidate{}, err
	}
	persons, _ := c.fetchSubjectPersons(ctx, subjectID, token)
	cand := mapAPISubject(item, persons)
	cand.Confidence = 1.0
	return cand, nil
}

func (c *LiveClient) subject(ctx context.Context, subjectID int64) (apiSubjectResponse, string, error) {
	return c.subjectWithLimiter(ctx, subjectID, c.limiter)
}

func (c *LiveClient) subjectWithLimiter(ctx context.Context, subjectID int64, limiter *rate.Limiter) (apiSubjectResponse, string, error) {
	if subjectID <= 0 {
		return apiSubjectResponse{}, "", ErrSubjectNotFound
	}
	if err := limiter.Wait(ctx); err != nil {
		return apiSubjectResponse{}, "", err
	}
	url := fmt.Sprintf("%s/v0/subjects/%d", strings.TrimRight(c.baseURL, "/"), subjectID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return apiSubjectResponse{}, "", err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Accept", "application/json")

	token := c.bearer(ctx, req.URL)
	resp, err := c.doRead(req, token, false)
	if err != nil {
		return apiSubjectResponse{}, "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return apiSubjectResponse{}, "", ErrSubjectNotFound
	case http.StatusOK:
	default:
		return apiSubjectResponse{}, "", fmt.Errorf("Bangumi subject API returned HTTP %d", resp.StatusCode)
	}
	var item apiSubjectResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&item); err != nil {
		return apiSubjectResponse{}, "", errors.New("invalid Bangumi subject response")
	}
	if item.ID != subjectID {
		return apiSubjectResponse{}, "", ErrSubjectNotFound
	}
	if !showLiveNSFW(ctx) && (item.NSFW == nil || *item.NSFW) {
		return apiSubjectResponse{}, "", ErrNSFWBlocked
	}
	return item, token, nil
}

// VerifyTankobonRatings fills unknown ratings for aligned subjects using the
// lightweight detail endpoint. Each subject is checked at most once per match.
func (c *LiveClient) VerifyTankobonRatings(ctx context.Context, matches []VolumeMatchResult) {
	type rating struct {
		nsfw, known bool
		coverURL    string
	}
	checked := make(map[int64]rating)
	for i := range matches {
		match := &matches[i]
		if match.NSFWKnown || match.SubjectID <= 0 {
			continue
		}
		result, ok := checked[match.SubjectID]
		if !ok {
			item, _, err := c.subject(ctx, match.SubjectID)
			if err == nil && item.NSFW != nil {
				result = rating{*item.NSFW, true, strings.TrimSpace(item.Images.Common)}
			}
			checked[match.SubjectID] = result
		}
		if result.known {
			match.NSFW, match.NSFWKnown = match.NSFW || result.nsfw, true
			if result.coverURL != "" {
				match.CoverURL = result.coverURL
			}
		}
	}
}

func (c *LiveClient) fetchSubjectPersons(ctx context.Context, subjectID int64, token string) ([]apiPersonRelation, error) {
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/v0/subjects/%d/persons", strings.TrimRight(c.baseURL, "/"), subjectID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.doRead(req, token, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil
	}
	var list []apiPersonRelation
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&list); err != nil {
		return nil, nil
	}
	return list, nil
}

// SubjectRelations fetches linked tankobon ("单行本") subjects for subjectID via Bangumi API v0.
func (c *LiveClient) SubjectRelations(ctx context.Context, subjectID int64) ([]TankobonSubject, error) {
	return c.subjectRelations(ctx, subjectID, false)
}

func (c *LiveClient) subjectRelations(ctx context.Context, subjectID int64, allBooks bool) ([]TankobonSubject, error) {
	if subjectID <= 0 {
		return nil, ErrSubjectNotFound
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v0/subjects/%d/subjects", strings.TrimRight(c.baseURL, "/"), subjectID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Accept", "application/json")

	token := c.bearer(ctx, req.URL)
	resp, err := c.doRead(req, token, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return nil, ErrSubjectNotFound
	case http.StatusOK:
	default:
		return nil, fmt.Errorf("Bangumi subject relations API returned HTTP %d", resp.StatusCode)
	}
	var rawItems []apiSubjectRelationItem
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rawItems); err != nil {
		return nil, errors.New("invalid Bangumi subject relations response")
	}
	allowNSFW := showLiveNSFW(ctx)
	out := make([]TankobonSubject, 0, len(rawItems))
	order := 0
	for _, item := range rawItems {
		label := strings.TrimSpace(item.Relation)
		kind := RelationTypeFromLabel(label)
		if item.ID <= 0 || item.ID == subjectID ||
			(allBooks && item.Type != 1) ||
			(!allBooks && (kind != relationTypeTankobon || (item.Type != 0 && item.Type != 1))) {
			continue
		}
		order++
		isNSFW := item.NSFW != nil && *item.NSFW
		if isNSFW && !allowNSFW {
			continue
		}
		coverURL := strings.TrimSpace(item.Images.Common)
		if coverURL == "" {
			coverURL = strings.TrimSpace(item.Images.Large)
		}
		if coverURL == "" {
			coverURL = CoverEndpointURL(item.ID)
		}
		out = append(out, TankobonSubject{
			RelationType:  kind,
			RelationLabel: label,
			SubjectID:     item.ID,
			Name:          strings.TrimSpace(item.Name),
			NameCN:        strings.TrimSpace(item.NameCN),
			Date:          strings.TrimSpace(item.Date),
			Summary:       strings.TrimSpace(item.Summary),
			Order:         order,
			NSFW:          isNSFW,
			NSFWKnown:     item.NSFW != nil,
			CoverURL:      coverURL,
		})
	}
	return out, nil
}

func (c *LiveClient) resolveCoverCandidates(
	ctx context.Context,
	coverURL string,
	subjectID int64,
	tier CoverTier,
	imageCommon, imageLarge string,
) ([]string, error) {
	candidates := make([]string, 0, 4)
	appendCandidate := func(u string) {
		candidates = appendUniqueAllowedCoverURL(candidates, u)
	}
	appendExpanded := func(u string) {
		for _, expanded := range ExpandCoverCandidatesForTier(u, subjectID, tier) {
			appendCandidate(expanded)
		}
	}
	if !showLiveNSFW(ctx) {
		// A local NSFW lock can override the upstream flag. Verify public
		// visibility anonymously before downloading an image for this scope.
		item, _, err := c.subjectWithLimiter(ctx, subjectID, c.coverCheckLimiter)
		switch {
		case errors.Is(err, ErrSubjectNotFound), errors.Is(err, ErrNSFWBlocked):
			return nil, ErrCoverUnavailable
		case err != nil:
			return nil, err
		}
		if tier == CoverTierLarge {
			appendExpanded(item.Images.Large)
		}
		appendCandidate(item.Images.Common)
		appendCandidate(item.Images.Medium)
	} else if IsAllowedBangumiCoverURL(coverURL) {
		appendExpanded(coverURL)
	}
	if len(candidates) == 0 && subjectID > 0 {
		if tier == CoverTierLarge {
			appendCandidate(imageLarge)
		}
		appendCandidate(imageCommon)
	}
	if len(candidates) == 0 {
		return nil, ErrCoverUnavailable
	}
	return candidates, nil
}

func (c *LiveClient) optimisticR800Timeout() time.Duration {
	if c != nil && c.r800Timeout > 0 {
		return c.r800Timeout
	}
	return DefaultOptimisticR800Timeout
}

func shouldFallbackFromOptimisticR800(parentCtx context.Context, err error) bool {
	if err == nil || parentCtx.Err() != nil {
		return false
	}
	return !errors.Is(err, ErrInvalidProxyURL)
}

func (c *LiveClient) FetchCoverBytes(ctx context.Context, coverURL string, subjectID int64) ([]byte, error) {
	tier := CoverTierFromContext(ctx)
	imageCommon := CoverEndpointURLForBase(subjectID, c.baseURL, CoverTierCommon)
	imageLarge := CoverEndpointURLForBase(subjectID, c.baseURL, CoverTierLarge)
	candidates, err := c.resolveCoverCandidates(ctx, strings.TrimSpace(coverURL), subjectID, tier, imageCommon, imageLarge)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for idx, candidate := range candidates {
		sendBearer := candidate == imageCommon || candidate == imageLarge
		isOptimisticR800 := idx+1 < len(candidates) && IsOptimisticR800CoverURL(candidate)
		data, fErr := c.fetchResolvedCoverCandidate(ctx, candidate, tier, sendBearer, isOptimisticR800)
		if fErr == nil {
			return data, nil
		}
		lastErr = fErr
		if idx+1 < len(candidates) && (errors.Is(fErr, ErrCoverUnavailable) || (isOptimisticR800 && shouldFallbackFromOptimisticR800(ctx, fErr))) {
			continue
		}
		return nil, fErr
	}
	return nil, lastErr
}

func (c *LiveClient) fetchResolvedCoverCandidate(ctx context.Context, candidate string, tier CoverTier, sendBearer, isOptimisticR800 bool) ([]byte, error) {
	if tier == CoverTierLarge && IsBangumiLargeImageRedirectEndpoint(candidate) {
		return c.fetchLargeRedirectCover(ctx, candidate, sendBearer)
	}
	if isOptimisticR800 {
		r800Ctx, cancel := context.WithTimeout(ctx, c.optimisticR800Timeout())
		defer cancel()
		return c.fetchSingleCoverCandidate(r800Ctx, candidate, sendBearer)
	}
	return c.fetchSingleCoverCandidate(ctx, candidate, sendBearer)
}

func isCoverRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func (c *LiveClient) doCoverSingleHop(req *http.Request, token string) (*http.Response, error) {
	setBangumiBearer(req, token)
	client, _ := c.httpClient()
	hopClient := *client
	hopClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := hopClient.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, errors.New("Bangumi request failed")
	}
	return resp, nil
}

func (c *LiveClient) fetchLargeRedirectCover(ctx context.Context, target string, sendBearer bool) ([]byte, error) {
	const maxRedirectHops = 5
	current := target
	allowBearer := sendBearer
	for hop := 0; hop < maxRedirectHops; hop++ {
		raw, nextURL, err := c.probeLargeRedirectHop(ctx, current, allowBearer)
		if err != nil {
			return nil, err
		}
		if nextURL == "" {
			return raw, nil
		}
		if r800URL, ok := UpgradeLainLargeToR800(nextURL); ok {
			r800Ctx, cancel := context.WithTimeout(ctx, c.optimisticR800Timeout())
			data, rErr := c.fetchSingleCoverCandidate(r800Ctx, r800URL, false)
			cancel()
			if rErr == nil {
				return data, nil
			}
			if !shouldFallbackFromOptimisticR800(ctx, rErr) {
				return nil, rErr
			}
			return c.fetchSingleCoverCandidate(ctx, nextURL, false)
		}
		curParsed, _ := url.Parse(current)
		nextParsed, _ := url.Parse(nextURL)
		if curParsed == nil || nextParsed == nil || curParsed.Host != nextParsed.Host || curParsed.Scheme != nextParsed.Scheme || !trustedBangumiAPI(nextParsed) {
			allowBearer = false
		}
		current = nextURL
	}
	return nil, ErrCoverUnavailable
}

func (c *LiveClient) probeLargeRedirectHop(ctx context.Context, target string, sendBearer bool) ([]byte, string, error) {
	waits := c.coverRetryWaits
	if waits == nil {
		waits = []time.Duration{250 * time.Millisecond, 600 * time.Millisecond}
	}
	waitFn := c.coverRetryWait
	if waitFn == nil {
		waitFn = waitCoverRetry
	}
	for attempt := 0; ; attempt++ {
		raw, nextURL, retry, err := c.probeLargeRedirectHopAttempt(ctx, target, sendBearer)
		if err == nil {
			return raw, nextURL, nil
		}
		if !retry || attempt >= len(waits) {
			return nil, "", err
		}
		if wErr := waitFn(ctx, waits[attempt]); wErr != nil {
			return nil, "", wErr
		}
	}
}

func (c *LiveClient) probeLargeRedirectHopAttempt(ctx context.Context, target string, sendBearer bool) ([]byte, string, bool, error) {
	if c.coverLimiter != nil {
		if err := c.coverLimiter.Wait(ctx); err != nil {
			return nil, "", false, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	token := ""
	if sendBearer {
		token = c.bearer(ctx, req.URL)
	}
	resp, err := c.doCoverSingleHop(req, token)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, "", false, err
		}
		return nil, "", true, err
	}
	if isCoverRedirectStatus(resp.StatusCode) {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
		_ = resp.Body.Close()
		if loc == "" {
			return nil, "", false, ErrCoverUnavailable
		}
		resolved, pErr := req.URL.Parse(loc)
		if pErr != nil || !IsAllowedBangumiCoverURL(resolved.String()) {
			return nil, "", false, ErrCoverUnavailable
		}
		if strings.HasPrefix(path.Base(resolved.Path), "no_icon_subject") {
			return nil, "", false, ErrCoverUnavailable
		}
		return nil, resolved.String(), false, nil
	}
	data, retry, rErr := readLiveCoverResponse(ctx, resp)
	return data, "", retry, rErr
}

func (c *LiveClient) fetchSingleCoverCandidate(ctx context.Context, target string, sendBearer bool) ([]byte, error) {
	waits := c.coverRetryWaits
	if waits == nil {
		waits = []time.Duration{250 * time.Millisecond, 600 * time.Millisecond}
	}
	waitFn := c.coverRetryWait
	if waitFn == nil {
		waitFn = waitCoverRetry
	}
	for attempt := 0; ; attempt++ {
		data, retry, err := c.fetchSingleCoverAttempt(ctx, target, sendBearer)
		if err == nil {
			return data, nil
		}
		if !retry || attempt >= len(waits) {
			return nil, err
		}
		if wErr := waitFn(ctx, waits[attempt]); wErr != nil {
			return nil, wErr
		}
	}
}

func (c *LiveClient) fetchSingleCoverAttempt(ctx context.Context, target string, sendBearer bool) ([]byte, bool, error) {
	if c.coverLimiter != nil {
		if err := c.coverLimiter.Wait(ctx); err != nil {
			return nil, false, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	token := ""
	if sendBearer {
		token = c.bearer(ctx, req.URL)
	}
	resp, err := c.doRead(req, token, true)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, false, err
		}
		return nil, true, err
	}
	return readLiveCoverResponse(ctx, resp)
}

func readLiveCoverResponse(ctx context.Context, resp *http.Response) ([]byte, bool, error) {
	const maxCoverBytes = 16 << 20
	defer resp.Body.Close()

	status := resp.StatusCode
	switch {
	case IsPermanentCoverHTTPStatus(status), isCoverRedirectStatus(status):
		return nil, false, ErrCoverUnavailable
	case status == http.StatusOK:
		if resp.Request != nil && strings.HasPrefix(path.Base(resp.Request.URL.Path), "no_icon_subject") {
			return nil, false, ErrCoverUnavailable
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			return nil, true, readErr
		}
		if len(data) == 0 || len(data) > maxCoverBytes {
			return nil, false, ErrCoverUnavailable
		}
		return data, false, nil
	case IsTransientCoverHTTPStatus(status):
		return nil, true, fmt.Errorf("Bangumi cover download returned HTTP %d", status)
	default:
		return nil, false, fmt.Errorf("Bangumi cover download returned HTTP %d", status)
	}
}

func mapAPISubject(item apiSubjectResponse, persons []apiPersonRelation) SubjectCandidate {
	var info WikiInfo
	info.Status = "ONGOING"
	for _, entry := range item.Infobox {
		var strVal string
		if err := json.Unmarshal(entry.Value, &strVal); err == nil {
			applyInfoboxSingle(&info, entry.Key, strVal)
			continue
		}
		var arrVal []struct {
			K string `json:"k"`
			V string `json:"v"`
		}
		if err := json.Unmarshal(entry.Value, &arrVal); err == nil {
			var block []string
			for _, pair := range arrVal {
				if pair.K != "" {
					block = append(block, pair.K+"|"+pair.V)
				} else if pair.V != "" {
					block = append(block, pair.V)
				}
			}
			applyInfoboxBlock(&info, entry.Key, block)
		}
	}
	for _, p := range persons {
		rel := strings.TrimSpace(p.Relation)
		switch {
		case rel == "作者":
			info.Authors = append(info.Authors, database.Author{Name: p.Name, Role: "writer"})
			info.Authors = append(info.Authors, database.Author{Name: p.Name, Role: "penciller"})
		case strings.Contains(rel, "原作") || strings.Contains(rel, "脚本"):
			info.Authors = append(info.Authors, database.Author{Name: p.Name, Role: "writer"})
		case strings.Contains(rel, "作画") || strings.Contains(rel, "插图") || strings.Contains(rel, "人物原案"):
			info.Authors = append(info.Authors, database.Author{Name: p.Name, Role: "penciller"})
		}
	}
	info.Authors = dedupeAuthors(info.Authors)

	nameCN := strings.TrimSpace(item.NameCN)
	if nameCN == "" {
		nameCN = info.TitleCN
	}
	platformCode := PlatformCodeFromString(item.Platform)
	if platformCode == 0 && item.Type == 1 {
		platformCode = PlatformComic
	}
	genres, tags := ClassifyTagsAndGenres(item.MetaTags, item.Tags)
	scoreVal := item.Rating.Score
	if scoreVal <= 0 {
		scoreVal = item.Score
	}
	var scorePtr *float64
	if scoreVal > 0 {
		v := scoreVal
		scorePtr = &v
	}
	rank := item.Rating.Rank
	if rank <= 0 {
		rank = item.Rank
	}
	totalVols := info.TotalVolumes
	if totalVols == nil && item.Volumes > 0 {
		v := item.Volumes
		totalVols = &v
	}
	if info.TotalEpisodes == nil && item.Eps > 0 {
		info.TotalEpisodes = &item.Eps
	}
	relDate := strings.TrimSpace(item.Date)
	if relDate == "" {
		relDate = info.ReleaseDate
	} else {
		relDate = normalizeDateString(relDate)
	}
	coverURL := item.Images.Common
	if coverURL == "" {
		coverURL = item.Images.Medium
	}
	if coverURL == "" && item.ID > 0 {
		coverURL = CoverEndpointURL(item.ID)
	}
	return SubjectCandidate{
		ID:              item.ID,
		Platform:        platformCode,
		PlatformLabel:   PlatformName(platformCode),
		IsSeries:        item.Series,
		NSFW:            item.NSFW != nil && *item.NSFW,
		Name:            strings.TrimSpace(item.Name),
		NameCN:          nameCN,
		Summary:         strings.TrimSpace(item.Summary),
		Publisher:       info.Publisher,
		Status:          info.Status,
		ReleaseDate:     relDate,
		TotalVolumes:    totalVols,
		TotalEpisodes:   info.TotalEpisodes,
		Score:           scorePtr,
		Rank:            rank,
		CoverURL:        coverURL,
		Genres:          genres,
		Tags:            tags,
		Authors:         info.Authors,
		AlternateTitles: info.Aliases,
	}
}

func ParseSubjectIDInput(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if idx := strings.Index(raw, "/subject/"); idx >= 0 {
		rest := raw[idx+len("/subject/"):]
		if cut := strings.IndexAny(rest, "/?#"); cut >= 0 {
			rest = rest[:cut]
		}
		raw = rest
	}
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}
