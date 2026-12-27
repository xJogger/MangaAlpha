package updater

// INVARIANT(§5.12)

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/releasesig"
)

// DefaultSignedDownloadMirrorBaseURL is Domain 3: the official accelerated release mirror.
// Physically isolated from Domain 1 (malpha.cc read-only latest.json) and Domain 2 (GitHub).
// Every artifact downloaded via Domain 3 MUST pass releasesig.Verify (Ed25519 + repo + tag)
// and DL-1 asset policy (<= 160 MiB) before trusting any hash or payload byte.
const DefaultSignedDownloadMirrorBaseURL = "https://dl.malpha.cc"

var (
	// signedMirrorProbeTimeout bounds Domain 3 SHA256SUMS + SHA256SUMS.sig discovery fallback.
	signedMirrorProbeTimeout = 6 * time.Second

	// autoCheckTimeout (55s) exceeds worst-case serial probe chain:
	// Tier 1 (5s) + Tier 2 (10s) + Tier 3 (10s) + GitHub SHA256SUMS (10s) + Signed Mirror (6s) = 41s < 55s.
	autoCheckTimeout = 55 * time.Second

	// maxResponseHeaderTimeout clamps http.Transport.ResponseHeaderTimeout so a single
	// stalled response header never hangs for 10m and starves Domain 3 fallback.
	maxResponseHeaderTimeout = 30 * time.Second

	// manifestFetchTimeout bounds small SHA256SUMS / SHA256SUMS.sig requests on both
	// Domain 2 (GitHub) and Domain 3 (dl.malpha.cc) during download resolution.
	manifestFetchTimeout = 15 * time.Second

	// primaryDownloadStageTimeout bounds Stage 1 (GitHub manifest + archive download)
	// so a stalled primary host always leaves budget for Stage 2 (dl.malpha.cc) fallback.
	primaryDownloadStageTimeout = 4 * time.Minute

	// mirrorDownloadStageTimeout bounds Stage 2 (dl.malpha.cc manifest + archive download).
	mirrorDownloadStageTimeout = 10 * time.Minute

	// selfUpdateTotalTimeout (25m) strictly exceeds Stage 1 (4m) + Stage 2 (10m) plus
	// verification, archive extraction, binary probe, and optional DB backup.
	selfUpdateTotalTimeout = 25 * time.Minute
)

// clampResponseHeaderTimeout bounds Transport.ResponseHeaderTimeout to min(timeout, 30s).
func clampResponseHeaderTimeout(timeout time.Duration) time.Duration {
	limit := maxResponseHeaderTimeout
	if limit <= 0 {
		limit = 30 * time.Second
	}
	if timeout <= 0 || timeout > limit {
		return limit
	}
	return timeout
}

// primaryDownloadStageContext derives a bounded Stage 1 child context so a slow or hung
// GitHub primary download never consumes the full parent budget when Domain 3 fallback is available.
func primaryDownloadStageContext(parent context.Context, hasFallback bool) (context.Context, context.CancelFunc, time.Duration) {
	budget := mirrorDownloadStageTimeout
	if hasFallback {
		budget = primaryDownloadStageTimeout
		if budget <= 0 {
			budget = 4 * time.Minute
		}
	} else if budget <= 0 {
		budget = 10 * time.Minute
	}
	if deadline, ok := parent.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			ctx, cancel := context.WithTimeout(parent, 0)
			return ctx, cancel, 0
		}
		if hasFallback {
			half := remaining / 2
			if half <= 0 {
				half = remaining
			}
			if half < budget {
				budget = half
			}
		} else if remaining < budget {
			budget = remaining
		}
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	return ctx, cancel, budget
}

type sanitizedContextError struct {
	msg string
	ctx error
}

func (e *sanitizedContextError) Error() string { return e.msg }
func (e *sanitizedContextError) Unwrap() error { return e.ctx }

func wrapSanitizedDownloadError(prefix string, err error, proxyRaw string) error {
	msg := fmt.Sprintf("%s: %s", prefix, bangumi.SanitizeProxyError(err, proxyRaw))
	switch {
	case errors.Is(err, context.Canceled):
		return &sanitizedContextError{msg: msg, ctx: context.Canceled}
	case errors.Is(err, context.DeadlineExceeded):
		return &sanitizedContextError{msg: msg, ctx: context.DeadlineExceeded}
	default:
		return errors.New(msg)
	}
}

var (
	errUntrustedSignedMirrorURL = errors.New("untrusted signed download mirror URL")
	errReleaseSignatureMissing  = errors.New("release SHA256SUMS.sig is missing")
	errReleaseSignatureInvalid  = errors.New("release Ed25519 signature verification failed")
	errMirrorAssetRejected      = errors.New("asset rejected by DL-1 signed mirror policy")
)

// SetSignedDownloadMirrorBaseURL overrides or disables (when empty) the Domain 3 accelerated
// Ed25519-verified download mirror base URL.
func (s *Service) SetSignedDownloadMirrorBaseURL(rawURL string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(rawURL)
	s.mu.Lock()
	s.signedDownloadMirrorBaseURL = trimmed
	s.signedDownloadMirrorDisabled = trimmed == ""
	s.mu.Unlock()
}

func (s *Service) signedDownloadMirrorBaseLocked(apiURL string) (string, bool) {
	if s.signedDownloadMirrorDisabled {
		return "", false
	}
	if m := strings.TrimSpace(s.signedDownloadMirrorBaseURL); m != "" {
		return strings.TrimRight(m, "/"), true
	}
	if apiURL == DefaultLatestReleaseURL {
		return DefaultSignedDownloadMirrorBaseURL, true
	}
	return "", false
}

func signedMirrorReleaseBase(rawBase string) string {
	base := strings.TrimRight(strings.TrimSpace(rawBase), "/")
	if base == "" {
		return ""
	}
	if !strings.HasSuffix(base, "/releases") {
		base += "/releases"
	}
	return base
}

// isAllowedSignedDownloadMirrorURL enforces the Domain 3 signed accelerated mirror boundary.
// Strictly accepts only https://dl.malpha.cc (never bare malpha.cc or arbitrary subdomains)
// unless allowLoopbackTest is enabled in unit tests.
func isAllowedSignedDownloadMirrorURL(rawURL string, allowLoopbackTest bool) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("%w: empty signed mirror URL", errUntrustedSignedMirrorURL)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("%w: invalid signed mirror URL", errUntrustedSignedMirrorURL)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w: signed mirror URL missing host", errUntrustedSignedMirrorURL)
	}
	if allowLoopbackTest && (host == "127.0.0.1" || host == "localhost" || host == "::1") && (scheme == "http" || scheme == "https") {
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("%w: signed mirror URL must use https: %s", errUntrustedSignedMirrorURL, scheme)
	}
	if !strings.EqualFold(host, "dl.malpha.cc") {
		return fmt.Errorf("%w: untrusted signed mirror host: %s", errUntrustedSignedMirrorURL, host)
	}
	if port := u.Port(); port != "" && port != "443" {
		return fmt.Errorf("%w: unexpected signed mirror port: %s", errUntrustedSignedMirrorURL, port)
	}
	return nil
}

// signedMirrorHTTPClient constructs an isolated HTTP client for Domain 3 (dl.malpha.cc)
// that enforces isAllowedSignedDownloadMirrorURL on every redirect hop and uses only the
// explicit in-app proxy setting (never OS/env proxy).
func (s *Service) signedMirrorHTTPClient(ctx context.Context, timeout time.Duration) (*http.Client, string) {
	proxyRaw := ""
	if s.store != nil {
		if raw, err := s.store.GetSetting(ctx, bangumi.SettingProxyURL); err == nil {
			proxyRaw = strings.TrimSpace(raw)
		}
	}
	hdrTimeout := clampResponseHeaderTimeout(timeout)
	tr, err := bangumi.NewBangumiTransport(proxyRaw, hdrTimeout)
	if err != nil {
		tr, _ = bangumi.NewBangumiTransport("", hdrTimeout)
		proxyRaw = ""
	}
	s.mu.RLock()
	allowLoopback := s.allowLoopbackTest
	s.mu.RUnlock()
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if err := isAllowedSignedDownloadMirrorURL(req.URL.String(), allowLoopback); err != nil {
				return fmt.Errorf("redirect blocked: %w", err)
			}
			if len(via) > 0 {
				orig := via[0].URL
				if !strings.EqualFold(orig.Scheme, req.URL.Scheme) || !strings.EqualFold(orig.Host, req.URL.Host) {
					req.Header.Del("Authorization")
					req.Header.Del("Proxy-Authorization")
					req.Header.Del("Cookie")
				}
			}
			return nil
		},
	}
	return client, proxyRaw
}

func (s *Service) verifyReleaseManifest(rawSums, rawSig []byte, expectedTag string) (*releasesig.VerifiedManifest, error) {
	s.mu.RLock()
	override := s.releaseSigTrustedKeys
	s.mu.RUnlock()
	if override != nil {
		return releasesig.VerifyWithKeys(rawSums, rawSig, releasesig.DefaultRepo, expectedTag, override)
	}
	return releasesig.Verify(rawSums, rawSig, releasesig.DefaultRepo, expectedTag)
}

func (s *Service) hasReleaseSigKeys() bool {
	s.mu.RLock()
	override := s.releaseSigTrustedKeys
	s.mu.RUnlock()
	if override != nil {
		return len(override) > 0
	}
	return releasesig.HasTrustedProductionKeys()
}

func shouldFallbackToSignedMirror(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, errUntrustedUpdateURL) {
		return false
	}
	if shouldFallbackCheckError(err) ||
		errors.Is(err, errUpdateChecksumMismatch) ||
		errors.Is(err, errReleaseSignatureInvalid) {
		return true
	}
	status := httpStatusFromErr(err)
	return status == http.StatusNotFound || status == http.StatusForbidden || status == http.StatusTooManyRequests || (status >= 500 && status <= 599)
}

func (s *Service) fetchGitHubExpectedSHA256(
	ctx context.Context,
	client *http.Client,
	checksumsURL, expectedTag, assetName string,
	allowLoopback bool,
) (string, error) {
	if err := isAllowedUpdateURL(checksumsURL, allowLoopback); err != nil {
		return "", err
	}
	manifestCtx, cancel := probeContext(ctx, manifestFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(manifestCtx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", s.userAgent())
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	rawSums, readErr := io.ReadAll(io.LimitReader(resp.Body, releasesig.MaxManifestBytes+1))
	resp.Body.Close()
	if readErr != nil {
		return "", readErr
	}
	if resp.StatusCode != http.StatusOK {
		return "", newGitHubHTTPStatusError("SHA256SUMS", resp, rawSums)
	}
	if len(rawSums) > releasesig.MaxManifestBytes {
		return "", fmt.Errorf("%w: SHA256SUMS exceeds %d bytes", releasesig.ErrMalformedManifest, releasesig.MaxManifestBytes)
	}

	// Opportunistic fail-closed verification when GitHub release also ships SHA256SUMS.sig.
	// Missing (HTTP 404) .sig on official GitHub host falls back cleanly to HTTPS SHA256SUMS
	// for legacy pre-signing releases; a present but invalid .sig is hard-rejected.
	if s.hasReleaseSigKeys() && strings.HasSuffix(checksumsURL, "/SHA256SUMS") && expectedTag != "" {
		sigURL := checksumsURL + ".sig"
		if isAllowedUpdateURL(sigURL, allowLoopback) == nil {
			sigReq, sErr := http.NewRequestWithContext(manifestCtx, http.MethodGet, sigURL, nil)
			if sErr == nil {
				sigReq.Header.Set("User-Agent", s.userAgent())
				sigResp, doErr := client.Do(sigReq)
				if doErr != nil {
					return "", doErr
				}
				sigBody, sigReadErr := io.ReadAll(io.LimitReader(sigResp.Body, releasesig.MaxEnvelopeBytes+1))
				sigResp.Body.Close()
				if sigReadErr != nil {
					return "", sigReadErr
				}
				switch sigResp.StatusCode {
				case http.StatusOK:
					verified, vErr := s.verifyReleaseManifest(rawSums, sigBody, expectedTag)
					if vErr != nil {
						return "", fmt.Errorf("%w: %v", errReleaseSignatureInvalid, vErr)
					}
					return verified.AssetSHA256(assetName)
				case http.StatusNotFound:
					// Legacy unsigned GitHub release: continue with HTTPS SHA256SUMS.
				default:
					return "", newGitHubHTTPStatusError("GitHub SHA256SUMS.sig", sigResp, sigBody)
				}
			}
		}
	}

	return parseSHA256SUMS(rawSums, assetName)
}

func (s *Service) fetchSignedMirrorVerifiedAsset(
	ctx context.Context,
	mirrorClient *http.Client,
	mirrorBase, tag, assetName string,
	allowLoopback bool,
) (expectedHex, assetURL string, err error) {
	if !s.hasReleaseSigKeys() {
		return "", "", fmt.Errorf("%w: no trusted production public keys", errReleaseSignatureInvalid)
	}
	if assetName != "" {
		if err := releasesig.ValidateMirrorAssetName(releasesig.DefaultRepo, assetName); err != nil {
			return "", "", fmt.Errorf("%w: %v", errMirrorAssetRejected, err)
		}
	}

	relBase := signedMirrorReleaseBase(mirrorBase)
	if err := isAllowedSignedDownloadMirrorURL(relBase, allowLoopback); err != nil {
		return "", "", err
	}
	tagEsc := url.PathEscape(tag)
	sumsURL := relBase + "/" + tagEsc + "/SHA256SUMS"
	sigURL := relBase + "/" + tagEsc + "/SHA256SUMS.sig"
	if err := isAllowedSignedDownloadMirrorURL(sumsURL, allowLoopback); err != nil {
		return "", "", err
	}
	if err := isAllowedSignedDownloadMirrorURL(sigURL, allowLoopback); err != nil {
		return "", "", err
	}

	manifestCtx, cancel := probeContext(ctx, manifestFetchTimeout)
	defer cancel()

	// 1. Download SHA256SUMS from Domain 3.
	sumsReq, err := http.NewRequestWithContext(manifestCtx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return "", "", err
	}
	sumsReq.Header.Set("User-Agent", s.userAgent())
	sumsResp, err := mirrorClient.Do(sumsReq)
	if err != nil {
		return "", "", err
	}
	sumsBody, sumsReadErr := io.ReadAll(io.LimitReader(sumsResp.Body, releasesig.MaxManifestBytes+1))
	sumsResp.Body.Close()
	if sumsReadErr != nil {
		return "", "", sumsReadErr
	}
	if sumsResp.StatusCode != http.StatusOK {
		return "", "", newGitHubHTTPStatusError("signed mirror SHA256SUMS", sumsResp, sumsBody)
	}
	if len(sumsBody) > releasesig.MaxManifestBytes {
		return "", "", fmt.Errorf("%w: signed mirror SHA256SUMS exceeds %d bytes", errReleaseSignatureInvalid, releasesig.MaxManifestBytes)
	}

	// 2. Download mandatory SHA256SUMS.sig from Domain 3 (never skip or degrade on 404).
	sigReq, err := http.NewRequestWithContext(manifestCtx, http.MethodGet, sigURL, nil)
	if err != nil {
		return "", "", err
	}
	sigReq.Header.Set("User-Agent", s.userAgent())
	sigResp, err := mirrorClient.Do(sigReq)
	if err != nil {
		return "", "", err
	}
	sigBody, sigReadErr := io.ReadAll(io.LimitReader(sigResp.Body, releasesig.MaxEnvelopeBytes+1))
	sigResp.Body.Close()
	if sigReadErr != nil {
		return "", "", sigReadErr
	}
	if sigResp.StatusCode == http.StatusNotFound {
		return "", "", fmt.Errorf("%w: HTTP 404 on signed mirror", errReleaseSignatureMissing)
	}
	if sigResp.StatusCode != http.StatusOK {
		return "", "", newGitHubHTTPStatusError("signed mirror SHA256SUMS.sig", sigResp, sigBody)
	}

	// 3. Mandatory offline Ed25519 signature verification bound to exact repo + tag.
	verified, err := s.verifyReleaseManifest(sumsBody, sigBody, tag)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", errReleaseSignatureInvalid, err)
	}

	if assetName == "" {
		return "", "", nil
	}
	expectedHex, err = verified.AssetSHA256(assetName)
	if err != nil {
		return "", "", err
	}
	assetURL = relBase + "/" + tagEsc + "/" + url.PathEscape(assetName)
	if err := isAllowedSignedDownloadMirrorURL(assetURL, allowLoopback); err != nil {
		return "", "", err
	}
	return expectedHex, assetURL, nil
}

// trySignedMirrorDiscoveryFallback attempts Domain 3 Ed25519-verified SHA256SUMS hydration
// when GitHub SHA256SUMS failed during CheckNow. Stored AssetURL/ChecksumsURL remain
// canonical Domain 2 GitHub URLs so GitHub stays the primary download source.
func (s *Service) trySignedMirrorDiscoveryFallback(
	ctx context.Context,
	tag, releaseURL, publishedAt, notes, goos, goarch, fallbackDLBase string,
	allowLoopback bool,
) (cachedRelease, bool, error) {
	s.mu.RLock()
	apiURL := s.releaseAPIURL
	mirrorBase, hasSignedMirror := s.signedDownloadMirrorBaseLocked(apiURL)
	s.mu.RUnlock()
	if !hasSignedMirror || !s.hasReleaseSigKeys() {
		return cachedRelease{}, false, nil
	}
	if err := isAllowedUpdateURL(fallbackDLBase, allowLoopback); err != nil {
		return cachedRelease{}, false, err
	}

	probeCtx, cancel := probeContext(ctx, signedMirrorProbeTimeout)
	defer cancel()

	mirrorClient, _ := s.signedMirrorHTTPClient(probeCtx, signedMirrorProbeTimeout)
	defer mirrorClient.CloseIdleConnections()

	wantAsset := expectedAssetFilename(tag, goos, goarch)
	if _, _, err := s.fetchSignedMirrorVerifiedAsset(probeCtx, mirrorClient, mirrorBase, tag, wantAsset, allowLoopback); err != nil {
		return cachedRelease{}, false, err
	}

	dlBase := strings.TrimRight(fallbackDLBase, "/")
	checksumsURL := dlBase + "/" + url.PathEscape(tag) + "/SHA256SUMS"
	assetName := ""
	assetURL := ""
	if wantAsset != "" {
		assetName = wantAsset
		assetURL = dlBase + "/" + url.PathEscape(tag) + "/" + url.PathEscape(wantAsset)
		if err := isAllowedUpdateURL(assetURL, allowLoopback); err != nil {
			return cachedRelease{}, false, err
		}
	}
	if err := isAllowedUpdateURL(checksumsURL, allowLoopback); err != nil {
		return cachedRelease{}, false, err
	}

	return cachedRelease{
		LatestVersion:        tag,
		ReleaseURL:           releaseURL,
		ReleaseNotes:         notes,
		PublishedAt:          publishedAt,
		AssetName:            assetName,
		AssetURL:             assetURL,
		AssetSize:            0,
		ChecksumsURL:         checksumsURL,
		ChecksumsUnavailable: false,
		CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
	}, true, nil
}

// resolveAndDownloadSelfUpdateArchive downloads and verifies the target release archive:
// Domain 2 (GitHub) is attempted first; on download/verification failure it falls back to
// Domain 3 (dl.malpha.cc) with mandatory Ed25519 signature verification and DL-1 <=160 MiB cap.
func (s *Service) resolveAndDownloadSelfUpdateArchive(
	ctx context.Context,
	rel cachedRelease,
	archivePath string,
) (string, error) {
	s.mu.RLock()
	allowLoopback := s.allowLoopbackTest
	mirrorBase, hasSignedMirror := s.signedDownloadMirrorBaseLocked(s.releaseAPIURL)
	s.mu.RUnlock()

	hasFallback := hasSignedMirror && s.hasReleaseSigKeys()
	stage1Ctx, stage1Cancel, stage1Budget := primaryDownloadStageContext(ctx, hasFallback)
	client, _ := s.httpClient(ctx, stage1Budget)
	defer client.CloseIdleConnections()

	var primaryErr error
	var primaryStage string

	expectedHex, sumErr := s.fetchGitHubExpectedSHA256(stage1Ctx, client, rel.ChecksumsURL, rel.LatestVersion, rel.AssetName, allowLoopback)
	if sumErr == nil {
		dlErr := s.downloadReleaseArchive(stage1Ctx, client, rel.AssetURL, archivePath, rel.AssetSize, expectedHex, maxSelfUpdateArchiveBytes)
		if dlErr == nil {
			stage1Cancel()
			return expectedHex, nil
		}
		primaryErr = dlErr
		primaryStage = "download"
	} else {
		primaryErr = sumErr
		primaryStage = "checksums"
	}
	stage1Cancel()

	if ctx.Err() == nil && hasSignedMirror && shouldFallbackToSignedMirror(primaryErr) {
		_ = os.Remove(archivePath)
		_ = os.Remove(archivePath + ".part")

		if rel.AssetSize > releasesig.MaxMirrorAssetBytes {
			return "", UpdateError("加速镜像安全校验失败", releasesig.ErrMirrorAssetTooLarge)
		}

		stage2Ctx, stage2Cancel := probeContext(ctx, mirrorDownloadStageTimeout)
		defer stage2Cancel()

		mirrorClient, _ := s.signedMirrorHTTPClient(ctx, mirrorDownloadStageTimeout)
		defer mirrorClient.CloseIdleConnections()

		mirrorHex, mirrorAssetURL, mErr := s.fetchSignedMirrorVerifiedAsset(
			stage2Ctx, mirrorClient, mirrorBase, rel.LatestVersion, rel.AssetName, allowLoopback,
		)
		if mErr != nil {
			return "", UpdateError("加速镜像签名校验失败", mErr)
		}
		if dlErr := s.downloadReleaseArchive(
			stage2Ctx, mirrorClient, mirrorAssetURL, archivePath, rel.AssetSize, mirrorHex, releasesig.MaxMirrorAssetBytes,
		); dlErr != nil {
			return "", UpdateError("从加速镜像下载更新包失败", dlErr)
		}

		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "self_update",
			Action:    "signed_mirror_fallback_ok",
			Detail:    fmt.Sprintf("verified %s via dl.malpha.cc Ed25519 fallback after github %s %s", rel.LatestVersion, primaryStage, diagnostics.ClassifyError(primaryErr)),
			Meta: map[string]any{
				"version":      rel.LatestVersion,
				"primaryStage": primaryStage,
			},
		})
		return mirrorHex, nil
	}

	if primaryStage == "checksums" {
		return "", UpdateError("获取或解析 SHA256SUMS 失败", primaryErr)
	}
	return "", UpdateError("下载更新包失败", primaryErr)
}

func archiveSizeLimitError(got, maxBytes int64) error {
	if maxBytes == releasesig.MaxMirrorAssetBytes {
		return fmt.Errorf("%w: %d > %d", releasesig.ErrMirrorAssetTooLarge, got, maxBytes)
	}
	return fmt.Errorf("安装包体积 (%d 字节) 超过安全上限 (%d 字节)", got, maxBytes)
}

func assetTooLargeErr(maxBytes int64) error {
	if maxBytes == releasesig.MaxMirrorAssetBytes {
		return releasesig.ErrMirrorAssetTooLarge
	}
	return fmt.Errorf("update package exceeds max size limit (%d bytes)", maxBytes)
}

type throttledProgressEmitter struct {
	fn                func(downloaded, total int64)
	interval          time.Duration
	emittedFirst      bool
	lastEmitAt        time.Time
	lastReportedBytes int64
	lastReportedTotal int64
}

func (e *throttledProgressEmitter) report(curBytes, curTotal int64, force bool) {
	if e.fn == nil {
		return
	}
	if force {
		if !e.emittedFirst || e.lastReportedBytes != curBytes || e.lastReportedTotal != curTotal {
			e.fn(curBytes, curTotal)
		}
		return
	}
	now := time.Now()
	if !e.emittedFirst || now.Sub(e.lastEmitAt) >= e.interval {
		e.fn(curBytes, curTotal)
		e.emittedFirst = true
		e.lastEmitAt = now
		e.lastReportedBytes = curBytes
		e.lastReportedTotal = curTotal
	}
}

func streamVerifiedAsset(
	src io.Reader,
	out io.Writer,
	hasher io.Writer,
	maxBytes int64,
	total int64,
	proxyRaw string,
	onProgress func(downloaded, total int64),
) error {
	emitter := throttledProgressEmitter{fn: onProgress, interval: 100 * time.Millisecond}
	limited := io.LimitReader(src, maxBytes+1)
	buf := make([]byte, 128<<10)
	var downloaded int64
	for {
		n, rErr := limited.Read(buf)
		if n > 0 {
			if downloaded+int64(n) > maxBytes {
				return assetTooLargeErr(maxBytes)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
			_, _ = hasher.Write(buf[:n])
			downloaded += int64(n)
			emitter.report(downloaded, total, false)
		}
		if rErr == io.EOF {
			finalTotal := total
			if finalTotal <= 0 {
				finalTotal = downloaded
			}
			emitter.report(downloaded, finalTotal, true)
			return nil
		}
		if rErr != nil {
			return wrapSanitizedDownloadError("download interrupted", rErr, proxyRaw)
		}
	}
}

func (s *Service) downloadVerifiedAssetToFile(
	ctx context.Context,
	client *http.Client,
	assetURL string,
	assetName string,
	hintSize int64,
	expectedHex string,
	maxBytes int64,
	finalPath string,
	proxyRaw string,
	onProgress func(downloaded, total int64),
) error {
	if hintSize > maxBytes {
		return assetTooLargeErr(maxBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", s.userAgent())
	resp, err := client.Do(req)
	if err != nil {
		return wrapSanitizedDownloadError("download update package", err, proxyRaw)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return newGitHubHTTPStatusError("download update package", resp, nil)
	}
	if resp.ContentLength > maxBytes {
		return assetTooLargeErr(maxBytes)
	}

	tmpPath := finalPath + ".part"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	total := resp.ContentLength
	if total <= 0 {
		total = hintSize
	}
	hasher := sha256.New()
	if err := streamVerifiedAsset(resp.Body, out, hasher, maxBytes, total, proxyRaw, onProgress); err != nil {
		out.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	actualHex := hex.EncodeToString(hasher.Sum(nil))
	if actualHex != expectedHex {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("%w for %s", errUpdateChecksumMismatch, assetName)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (s *Service) downloadVerifiedAssetWithFallback(
	ctx context.Context,
	st Status,
	destDir string,
	onProgress func(downloaded, total int64),
) (string, error) {
	s.mu.RLock()
	allowLoopback := s.allowLoopbackTest
	mirrorBase, hasSignedMirror := s.signedDownloadMirrorBaseLocked(s.releaseAPIURL)
	s.mu.RUnlock()

	if err := isAllowedUpdateURL(st.ChecksumsURL, allowLoopback); err != nil {
		return "", err
	}
	if err := isAllowedUpdateURL(st.AssetURL, allowLoopback); err != nil {
		return "", err
	}

	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}
	safeVer := sanitizePathToken(st.LatestVersion)
	finalPath := filepath.Join(destDir, safeVer+"-"+filepath.Base(st.AssetName))

	hasFallback := hasSignedMirror && s.hasReleaseSigKeys()
	stage1Ctx, stage1Cancel, stage1Budget := primaryDownloadStageContext(ctx, hasFallback)
	client, proxyRaw := s.httpClient(ctx, stage1Budget)
	defer client.CloseIdleConnections()

	var primaryErr error
	expectedHex, sumErr := s.fetchGitHubExpectedSHA256(stage1Ctx, client, st.ChecksumsURL, st.LatestVersion, st.AssetName, allowLoopback)
	if sumErr == nil {
		if existingHex, hErr := sha256File(finalPath); hErr == nil && existingHex == expectedHex {
			stage1Cancel()
			if onProgress != nil {
				if info, sErr := os.Stat(finalPath); sErr == nil {
					onProgress(info.Size(), info.Size())
				}
			}
			return finalPath, nil
		}
		if dlErr := s.downloadVerifiedAssetToFile(
			stage1Ctx, client, st.AssetURL, st.AssetName, st.AssetSize, expectedHex, maxSelfUpdateArchiveBytes, finalPath, proxyRaw, onProgress,
		); dlErr == nil {
			stage1Cancel()
			diagnostics.Default().Record(diagnostics.Event{
				Level:     diagnostics.LevelInfo,
				Component: "updater",
				Stage:     "update_download",
				Action:    "verified",
				Detail:    fmt.Sprintf("downloaded and verified %s (%s)", st.AssetName, st.LatestVersion),
			})
			return finalPath, nil
		} else {
			primaryErr = dlErr
		}
	} else {
		primaryErr = fmt.Errorf("fetch SHA256SUMS: %w", sumErr)
	}
	stage1Cancel()

	if ctx.Err() == nil && hasSignedMirror && shouldFallbackToSignedMirror(primaryErr) {
		stage2Ctx, stage2Cancel := probeContext(ctx, mirrorDownloadStageTimeout)
		defer stage2Cancel()

		mirrorClient, mirrorProxyRaw := s.signedMirrorHTTPClient(ctx, mirrorDownloadStageTimeout)
		defer mirrorClient.CloseIdleConnections()

		mirrorHex, mirrorAssetURL, mErr := s.fetchSignedMirrorVerifiedAsset(
			stage2Ctx, mirrorClient, mirrorBase, st.LatestVersion, st.AssetName, allowLoopback,
		)
		if mErr != nil {
			return "", wrapSanitizedDownloadError("fetch signed mirror manifest", mErr, mirrorProxyRaw)
		}
		if existingHex, hErr := sha256File(finalPath); hErr == nil && existingHex == mirrorHex {
			if onProgress != nil {
				if info, sErr := os.Stat(finalPath); sErr == nil {
					onProgress(info.Size(), info.Size())
				}
			}
			return finalPath, nil
		}
		if dlErr := s.downloadVerifiedAssetToFile(
			stage2Ctx, mirrorClient, mirrorAssetURL, st.AssetName, st.AssetSize, mirrorHex, releasesig.MaxMirrorAssetBytes, finalPath, mirrorProxyRaw, onProgress,
		); dlErr != nil {
			return "", dlErr
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "update_download",
			Action:    "signed_mirror_verified",
			Detail:    fmt.Sprintf("downloaded and Ed25519-verified %s (%s) via dl.malpha.cc", st.AssetName, st.LatestVersion),
		})
		return finalPath, nil
	}

	if sumErr != nil {
		return "", fmt.Errorf("fetch SHA256SUMS: %s", bangumi.SanitizeProxyError(sumErr, proxyRaw))
	}
	return "", primaryErr
}
