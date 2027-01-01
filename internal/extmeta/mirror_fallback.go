// Bilingual metadata repository manifest enrichment and dl.malpha.cc mirror-first
// download fallback with strict SHA-256 verification and sub-timeout isolation.
// INVARIANT(§3.4, §5.15)

package extmeta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

var mirrorManifestProbeTimeout = 15 * time.Second

type repoSourceMeta struct {
	NameEn            string
	DescriptionEn     string
	Language          string
	Region            string
	MirrorManifestURL string
	MirrorDownloadURL string
}

func repoSourceMetaKey(repoID, sourceKey string) string {
	return strings.TrimSpace(repoID) + "\x00" + strings.TrimSpace(sourceKey)
}

func (m *Manager) loadRepoSourceMetaMap(ctx context.Context) map[string]repoSourceMeta {
	repos, err := m.store.ListMetadataRepos(ctx)
	if err != nil || len(repos) == 0 {
		return nil
	}
	out := make(map[string]repoSourceMeta)
	for _, repo := range repos {
		if strings.TrimSpace(repo.RawJSON) == "" {
			continue
		}
		var manifest RepoManifest
		if json.Unmarshal([]byte(repo.RawJSON), &manifest) != nil {
			continue
		}
		for _, item := range manifest.Sources {
			key := repoSourceMetaKey(repo.ID, item.ID)
			out[key] = repoSourceMeta{
				NameEn:            strings.TrimSpace(item.NameEn),
				DescriptionEn:     strings.TrimSpace(item.DescriptionEn),
				Language:          strings.TrimSpace(item.Language),
				Region:            strings.TrimSpace(item.Region),
				MirrorManifestURL: strings.TrimSpace(item.MirrorManifestURL),
				MirrorDownloadURL: strings.TrimSpace(item.MirrorDownloadURL),
			}
		}
	}
	return out
}

func (m *Manager) repoSourceMetaFor(ctx context.Context, src database.MetadataSource) repoSourceMeta {
	if strings.TrimSpace(src.RepoID) == "" || strings.TrimSpace(src.SourceKey) == "" {
		return repoSourceMeta{}
	}
	repo, err := m.store.GetMetadataRepo(ctx, src.RepoID)
	if err != nil || strings.TrimSpace(repo.RawJSON) == "" {
		return repoSourceMeta{}
	}
	var manifest RepoManifest
	if json.Unmarshal([]byte(repo.RawJSON), &manifest) != nil {
		return repoSourceMeta{}
	}
	for _, item := range manifest.Sources {
		if item.ID == src.SourceKey {
			return repoSourceMeta{
				NameEn:            strings.TrimSpace(item.NameEn),
				DescriptionEn:     strings.TrimSpace(item.DescriptionEn),
				Language:          strings.TrimSpace(item.Language),
				Region:            strings.TrimSpace(item.Region),
				MirrorManifestURL: strings.TrimSpace(item.MirrorManifestURL),
				MirrorDownloadURL: strings.TrimSpace(item.MirrorDownloadURL),
			}
		}
	}
	return repoSourceMeta{}
}

func applyRepoSourceMeta(view *SourceView, meta repoSourceMeta) {
	if view == nil {
		return
	}
	view.NameEn = meta.NameEn
	view.DescriptionEn = meta.DescriptionEn
	view.Language = meta.Language
	view.Region = meta.Region
	view.MirrorManifestURL = meta.MirrorManifestURL
	view.MirrorDownloadURL = meta.MirrorDownloadURL
}

type mirrorLatestManifest struct {
	Name               string `json:"name"`
	DownloadURL        string `json:"downloadUrl"`
	DownloadURLSnake   string `json:"download_url"`
	BrowserDownloadURL string `json:"browser_download_url"`
	URL                string `json:"url"`
	SHA256             string `json:"sha256"`
	Digest             string `json:"digest"`
	Size               int64  `json:"size"`
	Compression        string `json:"compression"`
	UpdatedAt          string `json:"updatedAt"`
	UpdatedAtSnake     string `json:"updated_at"`
	CreatedAt          string `json:"created_at"`
	ETag               string `json:"etag"`
	LastModified       string `json:"lastModified"`
}

func fetchMirrorManifestInfo(ctx context.Context, client *http.Client, mirrorManifestURL, defaultCompression string) (RemoteUpdateInfo, string, error) {
	u, err := validateHTTPURL(mirrorManifestURL)
	if err != nil || u.User != nil {
		return RemoteUpdateInfo{}, "", fmt.Errorf("invalid mirror manifest URL: %w", ErrInvalidURL)
	}
	reqCtx, cancel := context.WithTimeout(ctx, mirrorManifestProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimSpace(mirrorManifestURL), nil)
	if err != nil {
		return RemoteUpdateInfo{}, "", err
	}
	req.Header.Set("User-Agent", repoUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return RemoteUpdateInfo{}, "", err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if readErr != nil {
		return RemoteUpdateInfo{}, "", readErr
	}
	if resp.StatusCode != http.StatusOK {
		return RemoteUpdateInfo{}, "", &HTTPStatusError{StatusCode: resp.StatusCode, Op: "fetch mirror manifest"}
	}

	var doc mirrorLatestManifest
	if err := json.Unmarshal(body, &doc); err != nil {
		return RemoteUpdateInfo{}, "", fmt.Errorf("parse mirror manifest: %w", err)
	}
	dlURL := strings.TrimSpace(firstNonEmpty(doc.DownloadURL, doc.DownloadURLSnake, doc.BrowserDownloadURL, doc.URL))
	if dlURL == "" {
		return RemoteUpdateInfo{}, "", errors.New("mirror manifest missing download URL")
	}
	if refU, pErr := url.Parse(dlURL); pErr == nil && !refU.IsAbs() {
		dlURL = u.ResolveReference(refU).String()
	}
	if du, vErr := validateHTTPURL(dlURL); vErr != nil || du.User != nil {
		return RemoteUpdateInfo{}, "", fmt.Errorf("invalid mirror download URL: %w", ErrInvalidURL)
	}
	expectedSHA, err := normalizeHexSHA256(firstNonEmpty(doc.SHA256, doc.Digest))
	if err != nil {
		return RemoteUpdateInfo{}, "", err
	}
	if expectedSHA == "" {
		return RemoteUpdateInfo{}, "", errors.New("mirror manifest missing required sha256 digest")
	}

	comp := strings.ToLower(strings.TrimSpace(firstNonEmpty(doc.Compression, defaultCompression)))
	info := RemoteUpdateInfo{
		DownloadURL: dlURL,
		ETag:        firstNonEmpty(strings.TrimSpace(doc.ETag), "sha256:"+expectedSHA),
		LastMod:     strings.TrimSpace(doc.LastModified),
		Size:        doc.Size,
		UpdatedAt:   strings.TrimSpace(firstNonEmpty(doc.UpdatedAt, doc.UpdatedAtSnake, doc.CreatedAt)),
		Digest:      "sha256:" + expectedSHA,
		HasUpdate:   true,
	}
	return info, comp, nil
}

func isBlockedMetadataMirrorURL(rawURL string) bool {
	return isBlockedMangaBakaMirrorURL(rawURL)
}

func isMirrorDisallowedSchema(schemaType string) bool {
	switch strings.ToLower(strings.TrimSpace(schemaType)) {
	case SchemaMangaBakaV2, SchemaGalleryV1:
		return true
	default:
		return false
	}
}

func hasBlockedMetadataMirrorURL(urls ...string) bool {
	for _, raw := range urls {
		if strings.TrimSpace(raw) != "" && isBlockedMetadataMirrorURL(raw) {
			return true
		}
	}
	return false
}

func (m *Manager) sourceUsesBlockedMirror(ctx context.Context, src database.MetadataSource, extraURLs ...string) bool {
	if hasBlockedMetadataMirrorURL(src.DownloadURL, src.ManifestURL, src.ReleaseAPIURL, src.OnlineAPIURL) {
		return true
	}
	if hasBlockedMetadataMirrorURL(extraURLs...) {
		return true
	}
	meta := m.repoSourceMetaFor(ctx, src)
	return hasBlockedMetadataMirrorURL(meta.MirrorManifestURL, meta.MirrorDownloadURL)
}

func shouldAbortMirrorFallback(parentCtx context.Context, err error) bool {
	return parentCtx.Err() != nil ||
		errors.Is(err, ErrInvalidConfig) ||
		errors.Is(err, netguard.ErrCellularConfirmRequired) ||
		errors.Is(err, ErrSSRFBlocked)
}

func (m *Manager) recordMirrorFallback(sourceID string, err error) {
	if m.logger != nil {
		m.logger.Warn("metadata mirror sync failed; falling back to upstream",
			"sourceId", sourceID,
			"error", DescribeError(err),
		)
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelWarn,
		Component: "extmeta",
		Stage:     "extmeta_sync",
		Action:    "mirror_fallback",
		Detail:    DescribeError(err),
		Meta:      map[string]any{"sourceId": sourceID},
	})
}

func validateMirrorPolicyForSync(src database.MetadataSource, mirrorManifestURL, mirrorDownloadURL string) error {
	if !isMirrorDisallowedSchema(src.SchemaType) {
		return nil
	}
	if hasBlockedMetadataMirrorURL(
		src.DownloadURL, src.ManifestURL, src.ReleaseAPIURL, src.OnlineAPIURL,
		mirrorManifestURL, mirrorDownloadURL,
	) {
		return ErrInvalidConfig
	}
	// MangaBaka (CC BY-NC-SA) must not use any third-party mirror configuration,
	// while explicit direct official DownloadURL (non-dl.malpha.cc, no mirror) is allowed.
	if strings.EqualFold(strings.TrimSpace(src.SchemaType), SchemaMangaBakaV2) &&
		(mirrorManifestURL != "" || mirrorDownloadURL != "") {
		return ErrInvalidConfig
	}
	return nil
}

func (m *Manager) syncOfflineSQLiteWithMirror(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	meta repoSourceMeta,
	force bool,
	stagingPath string,
	onProgress DownloadProgressFunc,
) (skipped bool, out DownloadResult, info RemoteUpdateInfo, err error) {
	mirrorManifestURL := strings.TrimSpace(meta.MirrorManifestURL)
	mirrorDownloadURL := strings.TrimSpace(meta.MirrorDownloadURL)
	if err := validateMirrorPolicyForSync(src, mirrorManifestURL, mirrorDownloadURL); err != nil {
		return false, DownloadResult{}, RemoteUpdateInfo{}, err
	}

	// Path 1: Mirror manifest (latest.json with required SHA-256) -> seamless upstream fallback.
	if mirrorManifestURL != "" {
		handled, mSkipped, mOut, mInfo, mErr := m.tryMirrorManifestSync(
			ctx, client, src, mirrorManifestURL, force, stagingPath, onProgress,
		)
		if handled {
			return mSkipped, mOut, mInfo, mErr
		}
	}

	// Path 2: Upstream GitHub check (plus optional mirrorDownloadUrl acceleration).
	info, err = CheckRemoteUpdate(ctx, client, src.DownloadURL, src.ReleaseAPIURL, src.AssetName,
		src.RemoteETag, src.RemoteLastMod, src.FileSize, src.RemoteUpdatedAt)
	if err != nil {
		return false, DownloadResult{}, RemoteUpdateInfo{}, err
	}
	if isMirrorDisallowedSchema(src.SchemaType) && isBlockedMetadataMirrorURL(info.DownloadURL) {
		return false, DownloadResult{}, info, ErrInvalidConfig
	}
	if !force && src.Ready && !info.HasUpdate {
		return true, DownloadResult{}, info, nil
	}
	if err := netguard.CheckDownload(ctx); err != nil {
		return true, DownloadResult{}, info, err
	}

	expectedDigest := strings.TrimPrefix(strings.ToLower(info.Digest), "sha256:")
	if mirrorDownloadURL != "" && mirrorManifestURL == "" {
		handled, mOut, mErr := m.tryMirrorDirectDownload(
			ctx, client, src, mirrorDownloadURL, expectedDigest, stagingPath, onProgress,
		)
		if handled {
			return false, mOut, info, mErr
		}
	}

	out, err = DownloadAndDecompressToFile(ctx, client, info.DownloadURL, src.Compression, stagingPath, onProgress)
	if err != nil {
		return false, DownloadResult{}, info, &SyncPhaseError{Phase: SyncPhaseDownload, Err: err, ReleaseAPIErr: info.fallbackAPIErr}
	}
	if len(expectedDigest) == 64 && expectedDigest != out.DownloadSHA256 {
		return false, DownloadResult{}, info, errors.New("metadata download checksum mismatch")
	}
	return false, out, info, nil
}

func isMirrorManifestUpToDate(src database.MetadataSource, mirrorInfo RemoteUpdateInfo, expectedSHA string) bool {
	if !src.Ready || expectedSHA == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(src.RemoteETag), "sha256:"+expectedSHA) {
		return true
	}
	return mirrorInfo.ETag != "" && strings.TrimSpace(src.RemoteETag) == mirrorInfo.ETag
}

func (m *Manager) tryMirrorManifestSync(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	mirrorManifestURL string,
	force bool,
	stagingPath string,
	onProgress DownloadProgressFunc,
) (handled bool, skipped bool, out DownloadResult, info RemoteUpdateInfo, err error) {
	mirrorInfo, mirrorComp, mErr := fetchMirrorManifestInfo(ctx, client, mirrorManifestURL, src.Compression)
	if mErr == nil {
		if isMirrorDisallowedSchema(src.SchemaType) && isBlockedMetadataMirrorURL(mirrorInfo.DownloadURL) {
			return true, false, DownloadResult{}, RemoteUpdateInfo{}, ErrInvalidConfig
		}
		expectedSHA := strings.TrimPrefix(strings.ToLower(mirrorInfo.Digest), "sha256:")
		if !force && isMirrorManifestUpToDate(src, mirrorInfo, expectedSHA) {
			return true, true, DownloadResult{}, mirrorInfo, nil
		}
		if dlErr := netguard.CheckDownload(ctx); dlErr != nil {
			return true, true, DownloadResult{}, RemoteUpdateInfo{}, dlErr
		}
		mirrorOut, dlErr := DownloadAndDecompressToFile(ctx, client, mirrorInfo.DownloadURL, mirrorComp, stagingPath, onProgress)
		if dlErr == nil && (expectedSHA == "" || mirrorOut.DownloadSHA256 == expectedSHA) {
			return true, false, mirrorOut, mirrorInfo, nil
		}
		if dlErr == nil {
			dlErr = errors.New("mirror metadata download checksum mismatch")
		}
		mErr = dlErr
	}
	if shouldAbortMirrorFallback(ctx, mErr) {
		return true, false, DownloadResult{}, RemoteUpdateInfo{}, mErr
	}
	_ = os.Remove(stagingPath)
	m.recordMirrorFallback(src.ID, mErr)
	return false, false, DownloadResult{}, RemoteUpdateInfo{}, nil
}

func (m *Manager) tryMirrorDirectDownload(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	mirrorDownloadURL string,
	expectedDigest string,
	stagingPath string,
	onProgress DownloadProgressFunc,
) (handled bool, out DownloadResult, err error) {
	if u, uErr := validateHTTPURL(mirrorDownloadURL); uErr != nil || u.User != nil {
		return false, DownloadResult{}, nil
	}
	mirrorOut, mErr := DownloadAndDecompressToFile(ctx, client, mirrorDownloadURL, src.Compression, stagingPath, onProgress)
	if mErr == nil && (len(expectedDigest) != 64 || mirrorOut.DownloadSHA256 == expectedDigest) {
		return true, mirrorOut, nil
	}
	if mErr == nil {
		mErr = errors.New("mirror metadata download checksum mismatch")
	}
	if shouldAbortMirrorFallback(ctx, mErr) {
		return true, DownloadResult{}, mErr
	}
	_ = os.Remove(stagingPath)
	m.recordMirrorFallback(src.ID, mErr)
	return false, DownloadResult{}, nil
}
