// Pooled public Bangumi cover downloader with SSRF redirect checks and CoverTier large->common fallback.
// INVARIANT(§3.4)

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

type publicBangumiCoverFetcher struct {
	mu              sync.Mutex
	proxy           string
	client          *http.Client
	newClient       func(proxy string) *http.Client
	sharedTransport func(proxy string) (*http.Transport, error)
	retryWaits      []time.Duration
	wait            func(context.Context, time.Duration) error
	r800Timeout     time.Duration
}

type errorRoundTripper struct{ err error }

func (e errorRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, e.err }

func newPublicBangumiCoverFetcher() *publicBangumiCoverFetcher {
	return newPublicBangumiCoverFetcherWithTransport(nil)
}

func newPublicBangumiCoverFetcherWithTransport(sharedTransport func(proxy string) (*http.Transport, error)) *publicBangumiCoverFetcher {
	return &publicBangumiCoverFetcher{
		sharedTransport: sharedTransport,
		newClient: func(proxy string) *http.Client {
			if sharedTransport != nil {
				tr, err := sharedTransport(proxy)
				if err != nil {
					return &http.Client{Timeout: 20 * time.Second, Transport: errorRoundTripper{err: err}}
				}
				return &http.Client{Timeout: 20 * time.Second, Transport: tr}
			}
			return extmeta.NewSafeHTTPClient(proxy, 20*time.Second)
		},
		retryWaits: []time.Duration{250 * time.Millisecond, 600 * time.Millisecond},
		wait:       waitPublicCoverRetry,
	}
}

func waitPublicCoverRetry(ctx context.Context, d time.Duration) error {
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

func (f *publicBangumiCoverFetcher) httpClient(proxy string) *http.Client {
	proxy = strings.TrimSpace(proxy)
	f.mu.Lock()
	if f.client != nil && f.proxy == proxy {
		client := f.client
		f.mu.Unlock()
		return client
	}
	newClient := f.newClient
	if newClient == nil {
		newClient = func(p string) *http.Client {
			return extmeta.NewSafeHTTPClient(p, 20*time.Second)
		}
	}
	client := newClient(proxy)
	checkRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !bangumi.IsAllowedBangumiCoverURL(req.URL.String()) {
			return bangumi.ErrCoverUnavailable
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		return nil
	}
	prev := f.client
	f.proxy = proxy
	f.client = client
	f.mu.Unlock()
	if prev != nil && prev.Transport != client.Transport {
		prev.CloseIdleConnections()
	}
	return client
}

func (f *publicBangumiCoverFetcher) closeIdleConnections() {
	f.mu.Lock()
	client := f.client
	f.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
}

func resolvePublicCoverCandidates(coverURL string, subjectID int64, tier bangumi.CoverTier) []string {
	candidates := make([]string, 0, 3)
	appendCandidate := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" || !bangumi.IsAllowedBangumiCoverURL(u) {
			return
		}
		for _, existing := range candidates {
			if existing == u {
				return
			}
		}
		candidates = append(candidates, u)
	}
	if !bangumi.IsAllowedBangumiCoverURL(coverURL) {
		if subjectID <= 0 {
			return nil
		}
		if tier == bangumi.CoverTierLarge {
			appendCandidate(bangumi.CoverEndpointURLForTier(subjectID, bangumi.CoverTierLarge))
		}
		appendCandidate(bangumi.CoverEndpointURL(subjectID))
		return candidates
	}
	for _, expanded := range bangumi.ExpandCoverCandidatesForTier(coverURL, subjectID, tier) {
		appendCandidate(expanded)
	}
	return candidates
}

func (f *publicBangumiCoverFetcher) optimisticR800Timeout() time.Duration {
	if f != nil && f.r800Timeout > 0 {
		return f.r800Timeout
	}
	return bangumi.DefaultOptimisticR800Timeout
}

func shouldFallbackPublicR800(parentCtx context.Context, err error) bool {
	if err == nil || parentCtx.Err() != nil {
		return false
	}
	return !errors.Is(err, extmeta.ErrInvalidProxyURL) &&
		!errors.Is(err, extmeta.ErrInvalidURL) &&
		!errors.Is(err, bangumi.ErrInvalidProxyURL)
}

func (f *publicBangumiCoverFetcher) fetch(ctx context.Context, proxy, coverURL string, subjectID int64) ([]byte, error) {
	tier := bangumi.CoverTierFromContext(ctx)
	candidates := resolvePublicCoverCandidates(coverURL, subjectID, tier)
	if len(candidates) == 0 {
		return nil, bangumi.ErrCoverUnavailable
	}
	client := f.httpClient(proxy)
	var lastErr error
	for idx, target := range candidates {
		isOptimisticR800 := idx+1 < len(candidates) && bangumi.IsOptimisticR800CoverURL(target)
		raw, err := f.fetchResolvedTarget(ctx, client, target, tier, isOptimisticR800)
		if err == nil {
			return raw, nil
		}
		lastErr = err
		if idx+1 < len(candidates) && (errors.Is(err, bangumi.ErrCoverUnavailable) || (isOptimisticR800 && shouldFallbackPublicR800(ctx, err))) {
			continue
		}
		return nil, err
	}
	return nil, lastErr
}

func (f *publicBangumiCoverFetcher) fetchResolvedTarget(ctx context.Context, client *http.Client, target string, tier bangumi.CoverTier, isOptimisticR800 bool) ([]byte, error) {
	if tier == bangumi.CoverTierLarge && bangumi.IsBangumiLargeImageRedirectEndpoint(target) {
		return f.fetchLargeRedirectCover(ctx, client, target)
	}
	if isOptimisticR800 {
		r800Ctx, cancel := context.WithTimeout(ctx, f.optimisticR800Timeout())
		defer cancel()
		return f.fetchCandidate(r800Ctx, client, target)
	}
	return f.fetchCandidate(ctx, client, target)
}

func isPublicCoverRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func (f *publicBangumiCoverFetcher) fetchLargeRedirectCover(ctx context.Context, client *http.Client, target string) ([]byte, error) {
	const maxRedirectHops = 5
	noFollow := *client
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	current := target
	for hop := 0; hop < maxRedirectHops; hop++ {
		raw, nextURL, err := f.probeLargeRedirectHop(ctx, &noFollow, current)
		if err != nil {
			return nil, err
		}
		if nextURL == "" {
			return raw, nil
		}
		if r800URL, ok := bangumi.UpgradeLainLargeToR800(nextURL); ok {
			r800Ctx, cancel := context.WithTimeout(ctx, f.optimisticR800Timeout())
			data, rErr := f.fetchCandidate(r800Ctx, client, r800URL)
			cancel()
			if rErr == nil {
				return data, nil
			}
			if !shouldFallbackPublicR800(ctx, rErr) {
				return nil, rErr
			}
			return f.fetchCandidate(ctx, client, nextURL)
		}
		current = nextURL
	}
	return nil, bangumi.ErrCoverUnavailable
}

func (f *publicBangumiCoverFetcher) probeLargeRedirectHop(ctx context.Context, noFollow *http.Client, target string) ([]byte, string, error) {
	waits := f.retryWaits
	if waits == nil {
		waits = []time.Duration{250 * time.Millisecond, 600 * time.Millisecond}
	}
	waitFn := f.wait
	if waitFn == nil {
		waitFn = waitPublicCoverRetry
	}
	for attempt := 0; ; attempt++ {
		raw, nextURL, retry, err := f.probeLargeRedirectHopAttempt(ctx, noFollow, target)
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

func (f *publicBangumiCoverFetcher) probeLargeRedirectHopAttempt(ctx context.Context, noFollow *http.Client, target string) ([]byte, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("User-Agent", "MangaAlpha")
	resp, err := noFollow.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		retry, mappedErr := classifyPublicCoverTransportError(ctx, err)
		return nil, "", retry, mappedErr
	}
	if isPublicCoverRedirectStatus(resp.StatusCode) {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
		_ = resp.Body.Close()
		if loc == "" {
			return nil, "", false, bangumi.ErrCoverUnavailable
		}
		resolved, pErr := req.URL.Parse(loc)
		if pErr != nil || !bangumi.IsAllowedBangumiCoverURL(resolved.String()) {
			return nil, "", false, bangumi.ErrCoverUnavailable
		}
		if strings.HasPrefix(path.Base(resolved.Path), "no_icon_subject") {
			return nil, "", false, bangumi.ErrCoverUnavailable
		}
		return nil, resolved.String(), false, nil
	}
	raw, retry, rErr := readPublicCoverResponse(ctx, resp)
	return raw, "", retry, rErr
}

func (f *publicBangumiCoverFetcher) fetchCandidate(ctx context.Context, client *http.Client, coverURL string) ([]byte, error) {
	waits := f.retryWaits
	if waits == nil {
		waits = []time.Duration{250 * time.Millisecond, 600 * time.Millisecond}
	}
	waitFn := f.wait
	if waitFn == nil {
		waitFn = waitPublicCoverRetry
	}
	for attempt := 0; ; attempt++ {
		raw, retry, err := f.fetchCandidateAttempt(ctx, client, coverURL)
		if err == nil {
			return raw, nil
		}
		if !retry || attempt >= len(waits) {
			return nil, err
		}
		if wErr := waitFn(ctx, waits[attempt]); wErr != nil {
			return nil, wErr
		}
	}
}

func (f *publicBangumiCoverFetcher) fetchCandidateAttempt(ctx context.Context, client *http.Client, coverURL string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", "MangaAlpha")
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		retry, mappedErr := classifyPublicCoverTransportError(ctx, err)
		return nil, retry, mappedErr
	}
	return readPublicCoverResponse(ctx, resp)
}

func classifyPublicCoverTransportError(ctx context.Context, err error) (bool, error) {
	if errors.Is(err, bangumi.ErrCoverUnavailable) {
		return false, bangumi.ErrCoverUnavailable
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if errors.Is(err, extmeta.ErrInvalidProxyURL) || errors.Is(err, extmeta.ErrInvalidURL) || errors.Is(err, bangumi.ErrInvalidProxyURL) {
		return false, err
	}
	return true, err
}

func readPublicCoverResponse(ctx context.Context, resp *http.Response) ([]byte, bool, error) {
	const maxCoverBytes = 16 << 20
	defer resp.Body.Close()

	status := resp.StatusCode
	switch {
	case bangumi.IsPermanentCoverHTTPStatus(status):
		return nil, false, bangumi.ErrCoverUnavailable
	case status == http.StatusOK:
		if resp.Request != nil && strings.HasPrefix(path.Base(resp.Request.URL.Path), "no_icon_subject") {
			return nil, false, bangumi.ErrCoverUnavailable
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			return nil, true, readErr
		}
		if len(raw) == 0 || len(raw) > maxCoverBytes {
			return nil, false, bangumi.ErrCoverUnavailable
		}
		return raw, false, nil
	case bangumi.IsTransientCoverHTTPStatus(status):
		return nil, true, fmt.Errorf("Bangumi cover download returned HTTP %d", status)
	default:
		return nil, false, fmt.Errorf("Bangumi cover download returned HTTP %d", status)
	}
}
