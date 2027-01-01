// MangaBaka v2 manifest discovery and bounded streaming .tar.zst/.zip SQLite extraction
// with SHA-256 verification, path-traversal guards, and hard exclusion of dl.malpha.cc mirroring.
// INVARIANT(§3.4, §5.15)

package extmeta

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

const (
	// SchemaMangaBakaV2 identifies the official MangaBaka v2 offline SQLite database dump.
	SchemaMangaBakaV2 = "mangabaka_v2"
	// BuiltinMangaBakaSourceID is the stable metadata_sources ID for the built-in MangaBaka source.
	BuiltinMangaBakaSourceID = "mangabaka"
	// DefaultMangaBakaManifestURL is the official MangaBaka v2 daily database manifest endpoint.
	DefaultMangaBakaManifestURL = "https://api.mangabaka.org/v2/database/manifest.json"
	// SettingMangaBakaTitlePref persists the preferred title language for MangaBaka display projection.
	SettingMangaBakaTitlePref = "mangabaka_title_preference"

	MangaBakaTitlePrefEnOfficial = "en_official"
	MangaBakaTitlePrefRomaji     = "romaji"
	MangaBakaTitlePrefNative     = "native"

	mangaBakaIndexVersion         = "1"
	mangaBakaManifestMaxBytes     = 4 << 20
	mangaBakaMaxDownloadBytes     = 2 << 30
	mangaBakaMaxDecompressedBytes = 8 << 30
	mangaBakaManifestFetchTimeout = 30 * time.Second
	mangaBakaBlockedMirrorHost    = "dl.malpha.cc"
)

// MangaBakaSnapshot describes the selected downloadable SQLite snapshot from manifest days[0].
type MangaBakaSnapshot struct {
	Date        string `json:"date,omitempty"`
	UpdatedAt   string `json:"updatedAt,omitempty"`
	FileName    string `json:"fileName,omitempty"`
	Format      string `json:"format"`
	DownloadURL string `json:"downloadUrl"`
	SHA256      string `json:"sha256,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// NormalizeMangaBakaTitlePref normalizes raw to the MangaBaka title preference narrow enum,
// defaulting to "en_official".
func NormalizeMangaBakaTitlePref(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case MangaBakaTitlePrefRomaji:
		return MangaBakaTitlePrefRomaji
	case MangaBakaTitlePrefNative:
		return MangaBakaTitlePrefNative
	default:
		return MangaBakaTitlePrefEnOfficial
	}
}

// IsValidMangaBakaTitlePref reports whether raw is a valid MangaBaka title preference.
func IsValidMangaBakaTitlePref(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case MangaBakaTitlePrefEnOfficial, MangaBakaTitlePrefRomaji, MangaBakaTitlePrefNative:
		return true
	default:
		return false
	}
}

func isBlockedMangaBakaMirrorURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == mangaBakaBlockedMirrorHost || strings.HasSuffix(host, "."+mangaBakaBlockedMirrorHost)
}

func isOfficialMangaBakaHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "mangabaka.org" || strings.HasSuffix(host, ".mangabaka.org")
}

func normalizeHexSHA256(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", nil
	}
	trimmed = strings.TrimPrefix(trimmed, "sha256:")
	if len(trimmed) != 64 {
		return "", fmt.Errorf("%w: invalid sha256 digest length %d", ErrInvalidManifest, len(trimmed))
	}
	if _, err := hex.DecodeString(trimmed); err != nil {
		return "", fmt.Errorf("%w: invalid sha256 digest hex", ErrInvalidManifest)
	}
	return trimmed, nil
}

type mangaBakaFileCandidate struct {
	name   string
	format string
	rawURL string
	sha256 string
	size   int64
}

func parseMangaBakaFileObject(keyName string, raw json.RawMessage) (mangaBakaFileCandidate, bool) {
	var obj struct {
		Name        string `json:"name"`
		FileName    string `json:"filename"`
		Format      string `json:"format"`
		Compression string `json:"compression"`
		URL         string `json:"url"`
		DownloadURL string `json:"download_url"`
		DownloadAlt string `json:"downloadUrl"`
		Path        string `json:"path"`
		SHA256      string `json:"sha256"`
		Digest      string `json:"digest"`
		Size        int64  `json:"size"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return mangaBakaFileCandidate{}, false
	}
	rawURL := firstNonEmpty(obj.URL, obj.DownloadURL, obj.DownloadAlt, obj.Path)
	if rawURL == "" {
		return mangaBakaFileCandidate{}, false
	}
	name := firstNonEmpty(obj.Name, obj.FileName, keyName)
	return mangaBakaFileCandidate{
		name:   strings.TrimSpace(name),
		format: strings.ToLower(strings.TrimSpace(firstNonEmpty(obj.Format, obj.Compression))),
		rawURL: strings.TrimSpace(rawURL),
		sha256: strings.TrimSpace(firstNonEmpty(obj.SHA256, obj.Digest)),
		size:   obj.Size,
	}, true
}

func classifyMangaBakaAsset(c mangaBakaFileCandidate) (format string, priority int) {
	nameLower := strings.ToLower(c.name)
	urlPathLower := ""
	if u, err := url.Parse(c.rawURL); err == nil {
		urlPathLower = strings.ToLower(u.Path)
	} else {
		urlPathLower = strings.ToLower(c.rawURL)
	}
	combined := nameLower + " " + urlPathLower

	// Exclude non-SQLite dumps (JSONL/CSV/checksum/signature sidecars).
	for _, reject := range []string{".jsonl", ".ndjson", ".csv", ".tsv", ".sha256", ".sig", ".txt"} {
		if strings.Contains(combined, reject) {
			return "", 0
		}
	}
	if strings.HasSuffix(urlPathLower, ".json") && !strings.Contains(combined, "sqlite") {
		return "", 0
	}

	fmtHint := strings.ToLower(strings.TrimSpace(c.format))
	switch {
	case fmtHint == "tar.zst" || fmtHint == "tar_zst" || fmtHint == "tar.zstd" ||
		strings.HasSuffix(nameLower, ".tar.zst") || strings.HasSuffix(nameLower, ".tar.zstd") ||
		strings.HasSuffix(urlPathLower, ".tar.zst") || strings.HasSuffix(urlPathLower, ".tar.zstd"):
		format, priority = "tar.zst", 100
	case fmtHint == "zip" || strings.HasSuffix(nameLower, ".zip") || strings.HasSuffix(urlPathLower, ".zip"):
		format, priority = "zip", 80
	case fmtHint == "zst" || fmtHint == "zstd" ||
		strings.HasSuffix(nameLower, ".sqlite.zst") || strings.HasSuffix(nameLower, ".db.zst") ||
		strings.HasSuffix(urlPathLower, ".sqlite.zst") || strings.HasSuffix(urlPathLower, ".db.zst"):
		format, priority = "zstd", 70
	case fmtHint == "gz" || fmtHint == "gzip" ||
		strings.HasSuffix(nameLower, ".sqlite.gz") || strings.HasSuffix(nameLower, ".db.gz") ||
		strings.HasSuffix(urlPathLower, ".sqlite.gz") || strings.HasSuffix(urlPathLower, ".db.gz"):
		format, priority = "gzip", 60
	case fmtHint == "sqlite" || fmtHint == "none" ||
		strings.HasSuffix(nameLower, ".sqlite") || strings.HasSuffix(nameLower, ".sqlite3") || strings.HasSuffix(nameLower, ".db") ||
		strings.HasSuffix(urlPathLower, ".sqlite") || strings.HasSuffix(urlPathLower, ".sqlite3") || strings.HasSuffix(urlPathLower, ".db"):
		format, priority = "none", 50
	default:
		return "", 0
	}
	if strings.Contains(combined, "series.sqlite") || strings.Contains(combined, "sqlite") {
		priority += 10
	}
	return format, priority
}

type mangaBakaManifestDay struct {
	Date        string          `json:"date"`
	Day         string          `json:"day"`
	CreatedAt   string          `json:"created_at"`
	UpdatedAt   string          `json:"updated_at"`
	Files       json.RawMessage `json:"files"`
	Formats     json.RawMessage `json:"formats"`
	TarZst      json.RawMessage `json:"tar_zst"`
	TarZstDot   json.RawMessage `json:"tar.zst"`
	Zstd        json.RawMessage `json:"zstd"`
	Zip         json.RawMessage `json:"zip"`
	SQLite      json.RawMessage `json:"sqlite"`
	URL         string          `json:"url"`
	DownloadURL string          `json:"download_url"`
	SHA256      string          `json:"sha256"`
	Digest      string          `json:"digest"`
	Size        int64           `json:"size"`
	Format      string          `json:"format"`
}

func inferMangaBakaFormatFromKey(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "tar.zst", "tar_zst", "tar.zstd":
		return "tar.zst"
	case "zip":
		return "zip"
	case "zst", "zstd":
		return "zstd"
	default:
		return ""
	}
}

func appendMangaBakaRawCandidates(dst []mangaBakaFileCandidate, raw json.RawMessage) []mangaBakaFileCandidate {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return dst
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) == nil {
			for _, item := range arr {
				if c, ok := parseMangaBakaFileObject("", item); ok {
					dst = append(dst, c)
				}
			}
		}
		return dst
	}
	if strings.HasPrefix(trimmed, "{") {
		return appendMangaBakaMapCandidates(dst, raw)
	}
	return dst
}

func appendMangaBakaMapCandidates(dst []mangaBakaFileCandidate, raw json.RawMessage) []mangaBakaFileCandidate {
	var objMap map[string]json.RawMessage
	if json.Unmarshal(raw, &objMap) != nil {
		return dst
	}
	for k, v := range objMap {
		c, ok := parseMangaBakaFileObject(k, v)
		if !ok {
			continue
		}
		if c.format == "" {
			c.format = inferMangaBakaFormatFromKey(k)
		}
		dst = append(dst, c)
	}
	return dst
}

func collectMangaBakaDayCandidates(day mangaBakaManifestDay) []mangaBakaFileCandidate {
	var candidates []mangaBakaFileCandidate
	candidates = appendMangaBakaRawCandidates(candidates, day.Files)
	candidates = appendMangaBakaRawCandidates(candidates, day.Formats)

	namedFields := []struct {
		hint string
		raw  json.RawMessage
	}{
		{"tar.zst", day.TarZst},
		{"tar_zst", day.TarZstDot},
		{"zstd", day.Zstd},
		{"zip", day.Zip},
		{"sqlite", day.SQLite},
	}
	for _, nf := range namedFields {
		if len(nf.raw) == 0 || string(nf.raw) == "null" {
			continue
		}
		if c, ok := parseMangaBakaFileObject(nf.hint, nf.raw); ok {
			if c.format == "" {
				c.format = nf.hint
			}
			candidates = append(candidates, c)
		}
	}
	if directURL := firstNonEmpty(day.URL, day.DownloadURL); directURL != "" {
		candidates = append(candidates, mangaBakaFileCandidate{
			format: day.Format,
			rawURL: directURL,
			sha256: firstNonEmpty(day.SHA256, day.Digest),
			size:   day.Size,
		})
	}
	return candidates
}

func selectBestMangaBakaCandidate(candidates []mangaBakaFileCandidate) (mangaBakaFileCandidate, string, bool) {
	var (
		best         mangaBakaFileCandidate
		bestFormat   string
		bestPriority int
	)
	for _, c := range candidates {
		format, prio := classifyMangaBakaAsset(c)
		if prio > bestPriority {
			best, bestFormat, bestPriority = c, format, prio
		}
	}
	return best, bestFormat, bestPriority > 0
}

func resolveMangaBakaAssetURL(baseStr, rawURL string) (string, error) {
	resolvedURL := strings.TrimSpace(rawURL)
	if baseStr != "" {
		if baseU, err := url.Parse(baseStr); err == nil {
			if refU, err := url.Parse(resolvedURL); err == nil {
				resolvedURL = baseU.ResolveReference(refU).String()
			}
		}
	}
	parsedURL, err := validateHTTPURL(resolvedURL)
	if err != nil || parsedURL.User != nil {
		return "", fmt.Errorf("%w: invalid MangaBaka download URL", ErrInvalidManifest)
	}
	if isBlockedMangaBakaMirrorURL(resolvedURL) {
		return "", fmt.Errorf("%w: MangaBaka must not use dl.malpha.cc mirror", ErrInvalidConfig)
	}
	return resolvedURL, nil
}

// ParseMangaBakaManifest parses a MangaBaka v2 database manifest.json and selects the
// newest snapshot (days[0]), preferring .tar.zst over .zip to save bandwidth.
func ParseMangaBakaManifest(data []byte, baseManifestURL string) (MangaBakaSnapshot, error) {
	if len(data) == 0 {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: empty MangaBaka manifest", ErrInvalidManifest)
	}
	if len(data) > mangaBakaManifestMaxBytes {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: MangaBaka manifest exceeds %d bytes", ErrInvalidManifest, mangaBakaManifestMaxBytes)
	}

	var doc struct {
		BaseURL    string            `json:"base_url"`
		BaseURLAlt string            `json:"baseUrl"`
		Days       []json.RawMessage `json:"days"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: decode MangaBaka manifest: %v", ErrInvalidManifest, err)
	}
	if len(doc.Days) == 0 {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: MangaBaka manifest contains no days entries", ErrInvalidManifest)
	}

	var day mangaBakaManifestDay
	if err := json.Unmarshal(doc.Days[0], &day); err != nil {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: decode MangaBaka days[0]: %v", ErrInvalidManifest, err)
	}

	best, bestFormat, ok := selectBestMangaBakaCandidate(collectMangaBakaDayCandidates(day))
	if !ok {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: no downloadable SQLite asset found in MangaBaka manifest days[0]", ErrInvalidManifest)
	}
	if best.size < 0 {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: negative MangaBaka asset size", ErrInvalidManifest)
	}
	resolvedURL, err := resolveMangaBakaAssetURL(firstNonEmpty(doc.BaseURL, doc.BaseURLAlt, baseManifestURL), best.rawURL)
	if err != nil {
		return MangaBakaSnapshot{}, err
	}

	normSHA, err := normalizeHexSHA256(best.sha256)
	if err != nil {
		return MangaBakaSnapshot{}, err
	}
	if normSHA == "" && isOfficialMangaBakaHost(baseManifestURL) {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: official MangaBaka manifest missing required sha256", ErrInvalidManifest)
	}

	dateStr := strings.TrimSpace(firstNonEmpty(day.Date, day.Day))
	updatedStr := strings.TrimSpace(firstNonEmpty(day.UpdatedAt, day.CreatedAt, dateStr))
	return MangaBakaSnapshot{
		Date:        dateStr,
		UpdatedAt:   updatedStr,
		FileName:    best.name,
		Format:      bestFormat,
		DownloadURL: resolvedURL,
		SHA256:      normSHA,
		Size:        best.size,
	}, nil
}

// FetchMangaBakaSnapshot fetches and parses the MangaBaka v2 manifest.json with bounded
// size and timeout using the provided SSRF-safe client.
func FetchMangaBakaSnapshot(ctx context.Context, client *http.Client, manifestURL string) (MangaBakaSnapshot, error) {
	manifestURL = strings.TrimSpace(manifestURL)
	if manifestURL == "" {
		manifestURL = DefaultMangaBakaManifestURL
	}
	if u, err := validateHTTPURL(manifestURL); err != nil || u.User != nil {
		return MangaBakaSnapshot{}, fmt.Errorf("invalid MangaBaka manifest URL: %w", ErrInvalidURL)
	}
	if isBlockedMangaBakaMirrorURL(manifestURL) {
		return MangaBakaSnapshot{}, fmt.Errorf("%w: MangaBaka must not use dl.malpha.cc mirror", ErrInvalidConfig)
	}
	if client == nil {
		client = NewSafeHTTPClient("", mangaBakaManifestFetchTimeout)
		defer client.CloseIdleConnections()
	}

	reqCtx, cancel := context.WithTimeout(ctx, mangaBakaManifestFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return MangaBakaSnapshot{}, err
	}
	req.Header.Set("User-Agent", repoUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return MangaBakaSnapshot{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return MangaBakaSnapshot{}, &HTTPStatusError{StatusCode: resp.StatusCode, Op: "fetch MangaBaka manifest"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, mangaBakaManifestMaxBytes+1))
	if err != nil {
		return MangaBakaSnapshot{}, fmt.Errorf("read MangaBaka manifest: %w", err)
	}
	return ParseMangaBakaManifest(body, manifestURL)
}

func validateArchiveEntryPath(rawName string) (string, error) {
	if rawName == "" || strings.ContainsRune(rawName, '\x00') {
		return "", errors.New("invalid archive entry path")
	}
	normalized := strings.ReplaceAll(rawName, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("absolute archive entry path rejected: %q", rawName)
	}
	if len(normalized) >= 2 && normalized[1] == ':' && ((normalized[0] >= 'a' && normalized[0] <= 'z') || (normalized[0] >= 'A' && normalized[0] <= 'Z')) {
		return "", fmt.Errorf("drive-prefixed archive entry path rejected: %q", rawName)
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path traversal in archive entry rejected: %q", rawName)
		}
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("unsafe archive entry path rejected: %q", rawName)
	}
	return cleaned, nil
}

func validateMangaBakaDownloadParams(snap MangaBakaSnapshot, destPath string, maxOutputBytes int64) (string, int64, error) {
	if u, err := validateHTTPURL(snap.DownloadURL); err != nil || u.User != nil {
		return "", 0, fmt.Errorf("invalid MangaBaka download URL: %w", ErrInvalidURL)
	}
	if isBlockedMangaBakaMirrorURL(snap.DownloadURL) {
		return "", 0, fmt.Errorf("%w: MangaBaka must not use dl.malpha.cc mirror", ErrInvalidConfig)
	}
	if strings.TrimSpace(destPath) == "" {
		return "", 0, errors.New("destPath must not be empty")
	}
	if maxOutputBytes <= 0 {
		maxOutputBytes = mangaBakaMaxDecompressedBytes
	}
	if snap.Size > 0 && snap.Size > mangaBakaMaxDownloadBytes {
		return "", 0, fmt.Errorf("MangaBaka archive size %d exceeds limit %d", snap.Size, mangaBakaMaxDownloadBytes)
	}
	expectedSHA, err := normalizeHexSHA256(snap.SHA256)
	if err != nil {
		return "", 0, err
	}
	return expectedSHA, maxOutputBytes, nil
}

func extractMangaBakaArchiveStream(
	ctx context.Context,
	format, destDir string,
	outTmp io.Writer,
	outHasher io.Writer,
	tracker *progressStreamReader,
	maxOutputBytes int64,
	onProgress DownloadProgressFunc,
) (int64, error) {
	switch format {
	case "tar.zst":
		return extractSQLiteFromTarZstdStream(ctx, outTmp, outHasher, tracker, maxOutputBytes, onProgress)
	case "zip":
		return extractFirstSQLiteFromZipStream(ctx, destDir, outTmp, outHasher, tracker, maxOutputBytes, onProgress)
	case "zstd":
		dec, zErr := zstd.NewReader(tracker, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(128<<20))
		if zErr != nil {
			return 0, fmt.Errorf("open MangaBaka zstd stream: %w", zErr)
		}
		written, err := streamBoundedCopy(ctx, outTmp, outHasher, dec, maxOutputBytes, tracker, onProgress)
		dec.Close()
		if err == nil {
			err = drainBoundedReader(ctx, tracker, mangaBakaMaxDownloadBytes-tracker.downloaded+1)
		}
		return written, err
	case "none":
		return streamBoundedCopy(ctx, outTmp, outHasher, tracker, maxOutputBytes, tracker, onProgress)
	default:
		return 0, fmt.Errorf("unsupported MangaBaka format %q", format)
	}
}

func verifyAndCommitMangaBakaSQLite(outTmp *os.File, outTmpPath, destPath string, writtenBytes int64) error {
	if writtenBytes < int64(len(sqliteFileMagic)) {
		return fmt.Errorf("%w: extracted MangaBaka file is not a valid SQLite database", ErrUnsupportedSchema)
	}
	if _, err := outTmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	magic := make([]byte, len(sqliteFileMagic))
	if _, err := io.ReadFull(outTmp, magic); err != nil {
		return fmt.Errorf("%w: read MangaBaka SQLite header: %v", ErrUnsupportedSchema, err)
	}
	if string(magic) != sqliteFileMagic {
		return fmt.Errorf("%w: invalid MangaBaka SQLite header", ErrUnsupportedSchema)
	}
	if err := outTmp.Sync(); err != nil {
		return err
	}
	if err := outTmp.Close(); err != nil {
		return err
	}
	return os.Rename(outTmpPath, destPath)
}

// DownloadAndExtractMangaBakaSQLite streams a MangaBaka .tar.zst (or fallback .zip/.sqlite)
// snapshot to destPath, verifying the downloaded archive SHA-256 and SQLite3 header atomically.
func DownloadAndExtractMangaBakaSQLite(
	ctx context.Context,
	client *http.Client,
	snap MangaBakaSnapshot,
	destPath string,
	maxOutputBytes int64,
	onProgress DownloadProgressFunc,
) (DownloadResult, error) {
	expectedSHA, maxOutputBytes, err := validateMangaBakaDownloadParams(snap, destPath, maxOutputBytes)
	if err != nil {
		return DownloadResult{}, err
	}

	if client == nil {
		var dlErr error
		client, dlErr = newDefaultDownloadClient()
		if dlErr != nil {
			return DownloadResult{}, dlErr
		}
		defer client.CloseIdleConnections()
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, strings.TrimSpace(snap.DownloadURL), nil)
	if err != nil {
		return DownloadResult{}, err
	}
	req.Header.Set("User-Agent", repoUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return DownloadResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return DownloadResult{}, &HTTPStatusError{StatusCode: resp.StatusCode, Op: "download MangaBaka snapshot"}
	}
	if resp.ContentLength > mangaBakaMaxDownloadBytes {
		return DownloadResult{}, fmt.Errorf("MangaBaka download content-length %d exceeds limit %d", resp.ContentLength, mangaBakaMaxDownloadBytes)
	}

	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return DownloadResult{}, err
	}

	idleBody := netguard.NewIdleTimeoutReader(resp.Body, downloadIdleTimeout, cancelDL)
	defer idleBody.Close()

	dlHasher := sha256.New()
	limitedDL := io.LimitReader(idleBody, mangaBakaMaxDownloadBytes+1)
	tracker := &progressStreamReader{
		r:          io.TeeReader(limitedDL, dlHasher),
		totalBytes: resp.ContentLength,
		onProgress: onProgress,
	}

	outTmp, err := os.CreateTemp(destDir, ".mangabaka-sqlite-*")
	if err != nil {
		return DownloadResult{}, err
	}
	outTmpPath := outTmp.Name()
	cleanupOut := true
	defer func() {
		if cleanupOut {
			_ = outTmp.Close()
			_ = os.Remove(outTmpPath)
		}
	}()
	if err := outTmp.Chmod(0o600); err != nil {
		return DownloadResult{}, err
	}

	outHasher := sha256.New()
	writtenBytes, err := extractMangaBakaArchiveStream(ctx, snap.Format, destDir, outTmp, outHasher, tracker, maxOutputBytes, onProgress)
	if err != nil {
		return DownloadResult{}, err
	}
	if tracker.downloaded > mangaBakaMaxDownloadBytes {
		return DownloadResult{}, fmt.Errorf("MangaBaka download exceeded limit %d bytes", mangaBakaMaxDownloadBytes)
	}

	actualDownloadSHA := hex.EncodeToString(dlHasher.Sum(nil))
	if expectedSHA != "" && actualDownloadSHA != expectedSHA {
		return DownloadResult{}, fmt.Errorf("MangaBaka download checksum mismatch: got %s, expected %s", actualDownloadSHA, expectedSHA)
	}
	if err := verifyAndCommitMangaBakaSQLite(outTmp, outTmpPath, destPath, writtenBytes); err != nil {
		return DownloadResult{}, err
	}
	cleanupOut = false

	if onProgress != nil {
		onProgress(tracker.downloaded, tracker.totalBytes, writtenBytes)
	}

	return DownloadResult{
		DownloadedBytes:   tracker.downloaded,
		DecompressedBytes: writtenBytes,
		SHA256:            hex.EncodeToString(outHasher.Sum(nil)),
		DownloadSHA256:    actualDownloadSHA,
		ETag:              strings.TrimSpace(resp.Header.Get("ETag")),
		LastModified:      strings.TrimSpace(resp.Header.Get("Last-Modified")),
	}, nil
}

func isSQLiteArchiveEntryName(cleanPath string) (isMatch bool, isPreferred bool) {
	base := path.Base(cleanPath)
	if strings.HasPrefix(cleanPath, "__MACOSX/") || strings.HasPrefix(base, "._") {
		return false, false
	}
	lower := strings.ToLower(base)
	if lower == "series.sqlite" || lower == "series.sqlite3" || lower == "series.db" {
		return true, true
	}
	ext := strings.ToLower(path.Ext(lower))
	return ext == ".sqlite" || ext == ".sqlite3" || ext == ".db", false
}

func classifyTarSQLiteEntry(hdr *tar.Header, maxOutputBytes int64) (bool, error) {
	cleanPath, pathErr := validateArchiveEntryPath(hdr.Name)
	if pathErr != nil {
		return false, pathErr
	}
	isMatch, _ := isSQLiteArchiveEntryName(cleanPath)
	if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
		if isMatch {
			return false, fmt.Errorf("symlink SQLite entry rejected: %q", hdr.Name)
		}
		return false, nil
	}
	if (hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA) || !isMatch {
		return false, nil
	}
	if hdr.Size < 0 || hdr.Size > maxOutputBytes {
		return false, fmt.Errorf("tar entry %q size (%d) exceeds %d bytes limit", cleanPath, hdr.Size, maxOutputBytes)
	}
	return true, nil
}

func extractSQLiteFromTarZstdStream(
	ctx context.Context,
	outTmp io.Writer,
	outHasher io.Writer,
	tracker *progressStreamReader,
	maxOutputBytes int64,
	onProgress DownloadProgressFunc,
) (int64, error) {
	dec, err := zstd.NewReader(
		tracker,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(128<<20),
	)
	if err != nil {
		return 0, fmt.Errorf("open MangaBaka zstd stream: %w", err)
	}
	defer dec.Close()

	tr := tar.NewReader(dec)
	var writtenBytes int64
	foundSQLite := false
	const maxTarEntries = 4096

	for entryCount := 0; entryCount < maxTarEntries; entryCount++ {
		if err := ctx.Err(); err != nil {
			return writtenBytes, err
		}
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return writtenBytes, fmt.Errorf("read MangaBaka tar entry: %w", nextErr)
		}
		extract, clsErr := classifyTarSQLiteEntry(hdr, maxOutputBytes)
		if clsErr != nil {
			return writtenBytes, clsErr
		}
		if !extract {
			continue
		}
		n, copyErr := streamBoundedCopy(ctx, outTmp, outHasher, tr, maxOutputBytes, tracker, onProgress)
		if copyErr != nil {
			return n, copyErr
		}
		writtenBytes = n
		foundSQLite = true
		break
	}
	if !foundSQLite {
		return 0, errors.New("no series.sqlite entry found in MangaBaka tar.zst archive")
	}
	// Drain remaining compressed stream bytes (tar EOF padding + zstd trailer) so dlHasher
	// computes the exact SHA-256 of the complete downloaded archive.
	remainingBudget := mangaBakaMaxDownloadBytes - tracker.downloaded + 1
	if remainingBudget < 0 {
		remainingBudget = 0
	}
	if err := drainBoundedReader(ctx, tracker, remainingBudget); err != nil {
		return writtenBytes, err
	}
	return writtenBytes, nil
}

func drainBoundedReader(ctx context.Context, r io.Reader, limit int64) error {
	buf := make([]byte, 64<<10)
	var drained int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(buf)
		if n > 0 {
			drained += int64(n)
			if drained > limit {
				return errors.New("archive trailing stream exceeds download size limit")
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
