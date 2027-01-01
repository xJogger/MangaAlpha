package bangumi

// INVARIANT(§2.5, §2.8, §5.16)

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

var (
	allowLoopbackForTest atomic.Bool

	maxArchiveDownloadBytes     int64 = 2 << 30
	maxArchiveZipEntryBytes     int64 = 4 << 30
	maxArchiveZipLineBytes            = 32 << 20
	archiveDownloadIdleTimeout        = netguard.DefaultDownloadIdleTimeout
	chineseArchiveMetaURL             = ChineseArchiveMetaURL
	chineseArchiveMirrorMetaURL       = ChineseArchiveMirrorMetaURL
	bangumiMirrorMetaTimeout          = 15 * time.Second
)

func validateArchiveURL(raw string) error {
	if allowLoopbackForTest.Load() {
		return netguard.ValidateExternalURLAllowLoopback(raw)
	}
	return netguard.ValidateExternalURL(raw)
}

func newArchiveDownloadClient(proxyURL string) (*http.Client, error) {
	var opts []netguard.ClientOption
	if allowLoopbackForTest.Load() {
		opts = append(opts, netguard.WithAllowLoopbackForTest(true))
	}
	return netguard.NewSafeDownloadClientWithOptions(proxyURL, opts...)
}

func parseArchiveSHA256Digest(raw string) (hexDigest string, present bool, err error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", false, nil
	}
	if !strings.HasPrefix(trimmed, "sha256:") {
		return "", true, fmt.Errorf("invalid archive digest format %q (expected sha256:<64 hex chars>)", raw)
	}
	hexPart := strings.TrimPrefix(trimmed, "sha256:")
	if len(hexPart) != 64 {
		return "", true, fmt.Errorf("invalid archive digest length (%d hex chars, expected 64)", len(hexPart))
	}
	if _, decErr := hex.DecodeString(hexPart); decErr != nil {
		return "", true, fmt.Errorf("invalid archive digest hex: %w", decErr)
	}
	return hexPart, true, nil
}

func isBuiltInArchiveMetaURL(metaURL string) bool {
	u := strings.TrimSpace(metaURL)
	if u == OfficialArchiveMetaURL || u == ChineseArchiveMetaURL || u == chineseArchiveMetaURL {
		return true
	}
	return chineseArchiveMirrorMetaURL != "" && u == chineseArchiveMirrorMetaURL
}

type ArchiveSourceConfig struct {
	Source    string `json:"source"`
	CustomURL string `json:"customUrl,omitempty"`
	MetaURL   string `json:"metaUrl"`
}

func ResolveArchiveSource(source, customURL string) (ArchiveSourceConfig, error) {
	norm := strings.ToLower(strings.TrimSpace(source))
	custom := strings.TrimSpace(customURL)
	switch norm {
	case "", ArchiveSourceZH, "zh", "chinese":
		return ArchiveSourceConfig{
			Source:    ArchiveSourceZH,
			CustomURL: custom,
			MetaURL:   ChineseArchiveMetaURL,
		}, nil
	case ArchiveSourceOfficial, "upstream", "origin":
		return ArchiveSourceConfig{
			Source:    ArchiveSourceOfficial,
			CustomURL: custom,
			MetaURL:   OfficialArchiveMetaURL,
		}, nil
	case ArchiveSourceCustom:
		if custom == "" {
			return ArchiveSourceConfig{}, errors.New("custom archive source URL must start with https:// or http://")
		}
		if err := validateArchiveURL(custom); err != nil {
			return ArchiveSourceConfig{}, fmt.Errorf("invalid custom archive source URL: %w", err)
		}
		return ArchiveSourceConfig{
			Source:    ArchiveSourceCustom,
			CustomURL: custom,
			MetaURL:   custom,
		}, nil
	default:
		return ArchiveSourceConfig{}, fmt.Errorf("unsupported archive source %q (use zh_cn, official, or custom)", source)
	}
}

func (a *ArchiveIndex) StartOnlineUpdate() (ArchiveStatus, error) {
	return a.StartOnlineUpdateWithOptions(false)
}

func (a *ArchiveIndex) StartOnlineUpdateWithOptions(force bool) (ArchiveStatus, error) {
	ctx, st, err := a.beginOnlineUpdate(context.Background())
	if err == nil {
		go func() { _ = a.runOnlineUpdate(ctx, force, "", nil) }()
	}
	return st, err
}

func (a *ArchiveIndex) beginOnlineUpdate(parent context.Context) (context.Context, ArchiveStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, a.status, errors.New("Bangumi archive index is closed")
	}
	if err := parent.Err(); err != nil {
		return nil, a.status, err
	}
	if err := netguard.CheckDownload(parent); err != nil {
		return nil, a.status, err
	}
	if a.status.Updating {
		return nil, a.status, errors.New("Bangumi archive update is already running")
	}
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	a.status.Updating = true
	a.status.Phase = "fetching_metadata"
	a.status.Downloaded = 0
	a.status.TotalBytes = 0
	a.status.LastError = ""
	a.updateWg.Add(1)
	return ctx, a.status, nil
}

func (a *ArchiveIndex) CancelUpdate() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.status.Updating || a.cancel == nil {
		return false
	}
	a.cancel()
	return true
}

type latestDumpMeta struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	CreatedAt          string `json:"created_at"`
	Digest             string `json:"digest"`
	Size               int64  `json:"size"`
}

func (a *ArchiveIndex) runOnlineUpdate(ctx context.Context, force bool, metaURL string, override *http.Client) (finishErr error) {
	defer a.updateWg.Done()
	// Cancel and drain any background local schema upgrade before touching
	// metadata or archive files (called with no locks held to preserve lock order).
	a.cancelAndWaitLocalUpgrade()

	client, proxyRaw := a.clientAndProxy()
	if override != nil {
		client = override
	}
	if metaURL == "" {
		metaURL = a.MetaURL()
	}
	started := time.Now()
	var (
		resultCode = "updated"
		dumpName   string
	)
	defer func() {
		nowStr := time.Now().UTC().Format(time.RFC3339)
		a.mu.Lock()
		a.status.Updating = false
		if a.cancel != nil {
			a.cancel()
			a.cancel = nil
		}
		a.status.LastCheckAt = nowStr
		cb := a.onUpdateDone
		errText := ""
		if errors.Is(finishErr, netguard.ErrCellularConfirmRequired) {
			resultCode = "skipped_metered"
			a.status.Phase = "idle"
			a.status.LastError = ""
			errText = finishErr.Error()
		} else if finishErr != nil {
			if errors.Is(finishErr, context.Canceled) {
				a.status.Phase = "canceled"
				a.status.LastError = "更新已取消"
				resultCode = "canceled"
				errText = a.status.LastError
			} else {
				a.status.Phase = "failed"
				a.status.LastError = SanitizeProxyError(finishErr, proxyRaw)
				resultCode = "failed"
				errText = a.status.LastError
			}
		} else if resultCode == "up_to_date" {
			a.status.Phase = "up_to_date"
			a.status.LastError = ""
		} else {
			a.status.Phase = "idle"
			a.status.LastError = ""
		}
		a.status.LastCheckResult = resultCode
		a.mu.Unlock()

		level := diagnostics.LevelInfo
		if resultCode == "failed" {
			level = diagnostics.LevelError
		} else if resultCode == "canceled" {
			level = diagnostics.LevelWarn
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:      level,
			Component:  "bangumi",
			Stage:      "bangumi_archive",
			Action:     resultCode,
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     errText,
			Meta:       map[string]any{"dump": dumpName, "skipped": resultCode == "up_to_date" || resultCode == "skipped_metered"},
		})
		if cb != nil {
			cb(resultCode, dumpName, errText)
		}
	}()

	if finishErr = netguard.CheckDownload(ctx); finishErr != nil {
		return
	}

	zipTemp := filepath.Join(a.dir, ".bangumi-dump-download.zip")
	_ = os.Remove(zipTemp)
	defer os.Remove(zipTemp)

	var (
		meta         latestDumpMeta
		remoteDigest string
		upToDate     bool
		dlErr        error
	)
	useMirror := strings.TrimSpace(metaURL) == chineseArchiveMetaURL && strings.TrimSpace(chineseArchiveMirrorMetaURL) != ""
	if useMirror {
		meta, remoteDigest, upToDate, dlErr = a.fetchAndDownloadArchiveZip(ctx, client, chineseArchiveMirrorMetaURL, force, bangumiMirrorMetaTimeout, zipTemp)
		if dlErr != nil {
			if ctx.Err() != nil || errors.Is(dlErr, netguard.ErrCellularConfirmRequired) {
				finishErr = dlErr
				return
			}
			_ = os.Remove(zipTemp)
			a.mu.Lock()
			a.status.Phase = "fetching_metadata"
			a.status.Downloaded = 0
			a.status.TotalBytes = 0
			a.mu.Unlock()
			sanitizedErr := SanitizeProxyError(dlErr, proxyRaw)
			if a.logger != nil {
				a.logger.Warn("Bangumi mirror update failed; falling back to upstream", "error", sanitizedErr)
			}
			diagnostics.Default().Record(diagnostics.Event{
				Level:     diagnostics.LevelWarn,
				Component: "bangumi",
				Stage:     "bangumi_archive",
				Action:    "mirror_fallback",
				Detail:    sanitizedErr,
			})
			meta, remoteDigest, upToDate, dlErr = a.fetchAndDownloadArchiveZip(ctx, client, metaURL, force, 0, zipTemp)
		}
	} else {
		meta, remoteDigest, upToDate, dlErr = a.fetchAndDownloadArchiveZip(ctx, client, metaURL, force, 0, zipTemp)
	}
	dumpName = strings.TrimSpace(meta.Name)
	if dlErr != nil {
		finishErr = dlErr
		return
	}
	if upToDate {
		resultCode = "up_to_date"
		if a.logger != nil {
			a.logger.Info("Bangumi offline archive already up to date", "dump", dumpName)
		}
		return
	}

	a.mu.Lock()
	a.status.Phase = "indexing"
	a.mu.Unlock()

	if err := a.ImportFromZipFileWithDigest(ctx, zipTemp, meta.Name, meta.CreatedAt, remoteDigest); err != nil {
		finishErr = err
		return
	}
	if a.logger != nil {
		a.logger.Info("Bangumi offline archive updated", "dump", meta.Name)
	}
	return nil
}

func (a *ArchiveIndex) fetchAndDownloadArchiveZip(
	ctx context.Context,
	client *http.Client,
	metaURL string,
	force bool,
	metaTimeout time.Duration,
	zipTemp string,
) (meta latestDumpMeta, remoteDigest string, upToDate bool, err error) {
	meta, expectedSHA256, hasDigest, err := fetchArchiveLatestMeta(ctx, client, metaURL, metaTimeout)
	if err != nil {
		return meta, "", false, err
	}
	if hasDigest {
		remoteDigest = "sha256:" + expectedSHA256
	}
	dumpName := strings.TrimSpace(meta.Name)
	if !force && a.isArchiveUpToDate(dumpName, remoteDigest) {
		return meta, remoteDigest, true, nil
	}
	if !hasDigest {
		a.warnMissingCustomDigest(metaURL, dumpName)
	}
	maxBytes := maxArchiveDownloadBytes
	if maxBytes > 0 && meta.Size > maxBytes {
		return meta, remoteDigest, false, fmt.Errorf("archive size %d exceeds limit %d bytes", meta.Size, maxBytes)
	}
	if err := netguard.CheckDownload(ctx); err != nil {
		return meta, remoteDigest, false, err
	}
	a.mu.Lock()
	a.status.Phase = "downloading"
	a.status.TotalBytes = meta.Size
	a.status.Downloaded = 0
	a.mu.Unlock()

	if err := a.downloadArchiveZipToTemp(ctx, client, meta.BrowserDownloadURL, zipTemp, maxBytes, expectedSHA256, hasDigest); err != nil {
		return meta, remoteDigest, false, err
	}
	return meta, remoteDigest, false, nil
}

func fetchArchiveLatestMeta(
	ctx context.Context,
	client *http.Client,
	metaURL string,
	metaTimeout time.Duration,
) (meta latestDumpMeta, expectedSHA256 string, hasDigest bool, err error) {
	if err = validateArchiveURL(metaURL); err != nil {
		return meta, "", false, fmt.Errorf("invalid archive metadata URL: %w", err)
	}
	metaCtx := ctx
	var metaCancel context.CancelFunc
	if metaTimeout > 0 {
		metaCtx, metaCancel = context.WithTimeout(ctx, metaTimeout)
		defer metaCancel()
	}
	req, err := http.NewRequestWithContext(metaCtx, http.MethodGet, metaURL, nil)
	if err != nil {
		return meta, "", false, err
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return meta, "", false, fmt.Errorf("fetch latest.json: %w", err)
	}
	metaBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if readErr != nil {
		return meta, "", false, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return meta, "", false, fmt.Errorf("latest.json returned HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return meta, "", false, fmt.Errorf("parse latest.json: %w", err)
	}
	if strings.TrimSpace(meta.BrowserDownloadURL) == "" {
		return meta, "", false, errors.New("latest.json missing browser_download_url")
	}
	if err := validateArchiveURL(meta.BrowserDownloadURL); err != nil {
		return meta, "", false, fmt.Errorf("invalid archive download URL: %w", err)
	}
	expectedSHA256, hasDigest, digestErr := parseArchiveSHA256Digest(meta.Digest)
	if digestErr != nil {
		return meta, "", false, digestErr
	}
	if !hasDigest && isBuiltInArchiveMetaURL(metaURL) {
		return meta, "", false, errors.New("official/chinese archive latest.json missing required sha256 digest")
	}
	return meta, expectedSHA256, hasDigest, nil
}

func (a *ArchiveIndex) isArchiveUpToDate(dumpName, remoteDigest string) bool {
	a.mu.RLock()
	curReady := a.status.Ready && !legacyArchiveFormat(a.importFormatVersion)
	curName := strings.TrimSpace(a.status.DumpName)
	curDigest := strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
	a.mu.RUnlock()
	if !curReady {
		return false
	}
	if remoteDigest != "" && curDigest != "" && remoteDigest == curDigest {
		return true
	}
	return curDigest == "" && dumpName != "" && curName != "" && dumpName == curName
}

func (a *ArchiveIndex) warnMissingCustomDigest(metaURL, dumpName string) {
	if a.logger != nil {
		a.logger.Warn("custom Bangumi archive source omitted sha256 digest; proceeding without checksum verification",
			"meta_url", metaURL, "dump", dumpName)
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelWarn,
		Component: "bangumi",
		Stage:     "bangumi_archive",
		Action:    "digest_missing_custom",
		Detail:    "custom archive source did not provide sha256 digest",
		Meta:      map[string]any{"dump": dumpName},
	})
}

func (a *ArchiveIndex) downloadArchiveZipToTemp(
	ctx context.Context,
	client *http.Client,
	downloadURL string,
	zipTemp string,
	maxBytes int64,
	expectedSHA256 string,
	hasDigest bool,
) error {
	dlCtx, dlCancel := context.WithCancel(ctx)
	defer dlCancel()
	dlReq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return err
	}
	dlReq.Header.Set("User-Agent", archiveUserAgent)
	dlResp, err := client.Do(dlReq)
	if err != nil {
		return fmt.Errorf("download archive zip: %w", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		return fmt.Errorf("archive download returned HTTP %d", dlResp.StatusCode)
	}
	if maxBytes > 0 && dlResp.ContentLength > maxBytes {
		return fmt.Errorf("archive content-length %d exceeds limit %d bytes", dlResp.ContentLength, maxBytes)
	}
	actualHex, err := a.streamArchiveZipBody(dlResp.Body, dlCancel, zipTemp, maxBytes)
	if err != nil {
		return err
	}
	if hasDigest && actualHex != expectedSHA256 {
		return fmt.Errorf("archive SHA256 mismatch: got %s, expected %s", actualHex, expectedSHA256)
	}
	return nil
}

func (a *ArchiveIndex) streamArchiveZipBody(
	body io.ReadCloser,
	cancel context.CancelFunc,
	zipTemp string,
	maxBytes int64,
) (string, error) {
	outFile, err := os.OpenFile(zipTemp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	idleReader := netguard.NewIdleTimeoutReader(body, archiveDownloadIdleTimeout, cancel)
	defer func() {
		_ = idleReader.Close()
		if outFile != nil {
			_ = outFile.Close()
		}
	}()

	hasher := sha256.New()
	buf := make([]byte, 256<<10)
	var downloaded int64
	for {
		n, rErr := idleReader.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if maxBytes > 0 && downloaded > maxBytes {
				_ = outFile.Close()
				outFile = nil
				_ = os.Remove(zipTemp)
				return "", fmt.Errorf("archive download exceeded limit %d bytes", maxBytes)
			}
			if _, wErr := outFile.Write(buf[:n]); wErr != nil {
				return "", wErr
			}
			_, _ = hasher.Write(buf[:n])
			a.mu.Lock()
			a.status.Downloaded = downloaded
			a.mu.Unlock()
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return "", rErr
		}
	}
	err = outFile.Close()
	outFile = nil
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

type archiveSubjectLine struct {
	ID       int64      `json:"id"`
	Type     int        `json:"type"`
	Platform int        `json:"platform"`
	Name     string     `json:"name"`
	NameCN   string     `json:"name_cn"`
	Infobox  string     `json:"infobox"`
	Summary  string     `json:"summary"`
	NSFW     bool       `json:"nsfw"`
	Tags     []TagCount `json:"tags"`
	MetaTags []string   `json:"meta_tags"`
	Score    float64    `json:"score"`
	Rank     int        `json:"rank"`
	Date     string     `json:"date"`
	Series   bool       `json:"series"`
}

type archiveRelationLine struct {
	SubjectID        int64 `json:"subject_id"`
	RelationType     int   `json:"relation_type"`
	RelatedSubjectID int64 `json:"related_subject_id"`
	Order            int   `json:"order"`
}

type archiveSubjPersonLine struct {
	PersonID  int64 `json:"person_id"`
	SubjectID int64 `json:"subject_id"`
	Position  int   `json:"position"`
}

type archivePersonLine struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Infobox string `json:"infobox"`
}

func (a *ArchiveIndex) ImportFromZipFile(
	ctx context.Context,
	zipPath, dumpName, dumpCreatedAt string,
) error {
	return a.ImportFromZipFileWithDigest(ctx, zipPath, dumpName, dumpCreatedAt, "")
}

func (a *ArchiveIndex) ImportFromZipFileWithDigest(
	ctx context.Context,
	zipPath, dumpName, dumpCreatedAt, dumpDigest string,
) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open archive zip: %w", err)
	}
	defer zr.Close()

	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[filepath.Base(f.Name)] = f
	}
	subjFile, ok := files["subject.jsonlines"]
	if !ok {
		return errors.New("subject.jsonlines not found in archive zip")
	}

	// Pass 1: collect all book subject IDs (including nsfw=true) and lightweight
	// Type-2 anime metadata for safe Anime->Book regional alias backflow.
	type animeBackflowMeta struct {
		name    string
		nameCN  string
		aliases []string
	}
	type bookPrimaryRec struct {
		id   int64
		name string
		cn   string
	}
	bookIDs := make(map[int64]bool, 220000)
	bookPrimRecs := make([]bookPrimaryRec, 0, 220000)
	animeMeta := make(map[int64]animeBackflowMeta, 30000)
	if err := streamZipLines(ctx, subjFile, func(line []byte) error {
		var header struct {
			ID      int64  `json:"id"`
			Type    int    `json:"type"`
			Series  bool   `json:"series"`
			Name    string `json:"name"`
			NameCN  string `json:"name_cn"`
			Infobox string `json:"infobox"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			return nil
		}
		if header.Type == 1 && header.ID > 0 {
			bookIDs[header.ID] = header.Series
			nameCN := strings.TrimSpace(header.NameCN)
			if nameCN == "" && strings.Contains(header.Infobox, "中文名") {
				nameCN = strings.TrimSpace(ParseRawInfobox(header.Infobox).TitleCN)
			}
			bookPrimRecs = append(bookPrimRecs, bookPrimaryRec{
				id:   header.ID,
				name: strings.TrimSpace(header.Name),
				cn:   nameCN,
			})
		} else if header.Type == 2 && header.ID > 0 {
			meta := animeBackflowMeta{
				name:   strings.TrimSpace(header.Name),
				nameCN: strings.TrimSpace(header.NameCN),
			}
			if header.Infobox != "" {
				w := ParseRawInfobox(header.Infobox)
				if meta.nameCN == "" {
					meta.nameCN = strings.TrimSpace(w.TitleCN)
				}
				for _, alt := range w.Aliases {
					for _, part := range SplitSafeAliases(alt.Title) {
						if p := strings.TrimSpace(part); p != "" {
							meta.aliases = appendUniqueText(meta.aliases, p)
						}
					}
				}
			}
			animeMeta[header.ID] = meta
		}
		return nil
	}); err != nil {
		return err
	}

	// Only offprints of a series are excluded from series search. Store all
	// valid book-to-book edges independently of that search decision, and
	// collect safe Type-2 Anime -> Type-1 Book adaptation links for alias backflow.
	childTankobons := make(map[int64]struct{}, 150000)
	var bookRelations []archiveRelationLine
	bookToAnimeIDs := make(map[int64][]int64)
	if relFile, ok := files["subject-relations.jsonlines"]; ok {
		if err := streamZipLines(ctx, relFile, func(line []byte) error {
			var rel archiveRelationLine
			if json.Unmarshal(line, &rel) != nil || rel.RelationType <= 0 || rel.SubjectID == rel.RelatedSubjectID {
				return nil
			}
			isParentSeries, parentExists := bookIDs[rel.SubjectID]
			isChildSeries, childExists := bookIDs[rel.RelatedSubjectID]
			if parentExists && childExists {
				if rel.RelationType == relationTypeTankobon && isParentSeries && !isChildSeries {
					childTankobons[rel.RelatedSubjectID] = struct{}{}
				}
				bookRelations = append(bookRelations, rel)
				return nil
			}
			if isSafeAnimeAdaptationRel(rel.RelationType) {
				if parentExists {
					if _, isAnime := animeMeta[rel.RelatedSubjectID]; isAnime {
						bookToAnimeIDs[rel.SubjectID] = append(bookToAnimeIDs[rel.SubjectID], rel.RelatedSubjectID)
					}
				} else if childExists {
					if _, isAnime := animeMeta[rel.SubjectID]; isAnime {
						bookToAnimeIDs[rel.RelatedSubjectID] = append(bookToAnimeIDs[rel.RelatedSubjectID], rel.SubjectID)
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	// Build primary-title ownership table across all non-tankobon books so Type-2
	// Anime -> Type-1 Book alias backflow never injects another book's primary title
	// as a synthetic homonym.
	bookPrimaryTitleOwners := make(map[string]int64, len(bookPrimRecs))
	recordBookPrimaryKey := func(raw string, sid int64) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		addKey := func(k string) {
			if k == "" {
				return
			}
			if prev, exists := bookPrimaryTitleOwners[k]; !exists {
				bookPrimaryTitleOwners[k] = sid
			} else if prev != sid {
				bookPrimaryTitleOwners[k] = -1
			}
		}
		k := NormalizeMatchKey(raw)
		addKey(k)
		simp := ToSimplified(raw)
		if ck := crossTitleKey(simp); ck != "" && ck != k {
			addKey(ck)
		}
		if rk := romanFoldTitleKey(simp); rk != "" && rk != k {
			addKey(rk)
		}
	}
	for _, rec := range bookPrimRecs {
		if _, isChild := childTankobons[rec.id]; isChild {
			continue
		}
		recordBookPrimaryKey(rec.name, rec.id)
		recordBookPrimaryKey(rec.cn, rec.id)
	}
	bookPrimRecs = nil

	// Pass 3: collect staff links for target book subjects (including child tankobons).
	type staffRef struct {
		personID int64
		role     string
	}
	subjectStaff := make(map[int64][]staffRef)
	neededPersons := make(map[int64]string)
	if spFile, ok := files["subject-persons.jsonlines"]; ok {
		if err := streamZipLines(ctx, spFile, func(line []byte) error {
			var sp archiveSubjPersonLine
			if err := json.Unmarshal(line, &sp); err != nil {
				return nil
			}
			if _, ok := bookIDs[sp.SubjectID]; !ok {
				return nil
			}
			role := mapStaffPosition(sp.Position)
			if role == "" {
				return nil
			}
			subjectStaff[sp.SubjectID] = append(subjectStaff[sp.SubjectID], staffRef{personID: sp.PersonID, role: role})
			neededPersons[sp.PersonID] = ""
			return nil
		}); err != nil {
			return err
		}
	}
	if personFile, ok := files["person.jsonlines"]; ok && len(neededPersons) > 0 {
		if err := streamZipLines(ctx, personFile, func(line []byte) error {
			var p archivePersonLine
			if err := json.Unmarshal(line, &p); err != nil {
				return nil
			}
			if _, needed := neededPersons[p.ID]; !needed {
				return nil
			}
			info := ParseRawInfobox(p.Infobox)
			displayName := strings.TrimSpace(info.TitleCN)
			if displayName == "" {
				displayName = strings.TrimSpace(p.Name)
			}
			neededPersons[p.ID] = displayName
			return nil
		}); err != nil {
			return err
		}
	}

	// Pass 4: build SQLite index in staging file.
	stagingPath := filepath.Join(a.dir, ".bangumi-archive.staging.db")
	_ = os.Remove(stagingPath)
	defer os.Remove(stagingPath)

	const (
		archiveHeavyBuildMinBytes = 4 << 20 // 4 MiB
		archiveHeavyBuildMinRows  = 1000
	)
	useHeavyCache := len(bookIDs) >= archiveHeavyBuildMinRows
	if !useHeavyCache {
		if fi, statErr := os.Stat(zipPath); statErr == nil && fi.Size() >= archiveHeavyBuildMinBytes {
			useHeavyCache = true
		}
	}

	buildDB, err := openArchiveSQLite(database.SQLiteFileURI(stagingPath, ""))
	if err != nil {
		return err
	}
	buildDB.SetMaxOpenConns(1)
	buildDB.SetMaxIdleConns(1)
	buildClosed := false
	// Staging archive build uses an isolated ephemeral single connection; when source
	// volume reaches the heavy threshold (>=4 MiB or >=1000 rows), elevate cache_size
	// dynamically and physically release SQLite C-heap pages via FreeOSMemory on exit.
	defer func() {
		if !buildClosed {
			shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = buildDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
			shrinkCancel()
			_ = buildDB.Close()
		}
		if useHeavyCache {
			debug.FreeOSMemory()
		}
	}()

	if useHeavyCache {
		cacheKB, releaseBudget := database.AcquireHeavySQLiteCacheBudget()
		defer releaseBudget()
		if _, err := buildDB.ExecContext(ctx, fmt.Sprintf("PRAGMA cache_size = %d", cacheKB)); err != nil {
			return err
		}
	}
	if _, err := buildDB.ExecContext(ctx, `
PRAGMA journal_mode = MEMORY;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL,
  PRIMARY KEY(term_key, subject_id)
);
CREATE TABLE IF NOT EXISTS bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
`); err != nil {
		return err
	}

	tx, err := buildDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	subjStmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_subjects(
 id,platform,is_series,is_nsfw,name,name_cn,summary,publisher,status,release_date,
 total_volumes,total_episodes,score,rank,genres_json,tags_json,authors_json,aliases_json,isbn
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer subjStmt.Close()
	termStmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES(?,?,?)
ON CONFLICT(term_key,subject_id) DO UPDATE SET is_primary=MAX(bgm_terms.is_primary, excluded.is_primary)`)
	if err != nil {
		return err
	}
	defer termStmt.Close()

	var importedCount int64
	err = streamZipLines(ctx, subjFile, func(line []byte) error {
		var s archiveSubjectLine
		if err := json.Unmarshal(line, &s); err != nil {
			return nil
		}
		if s.Type != 1 || s.ID <= 0 {
			return nil
		}
		_, isChild := childTankobons[s.ID]
		wiki := ParseRawInfobox(s.Infobox)
		nameCN := strings.TrimSpace(s.NameCN)
		if nameCN == "" {
			nameCN = wiki.TitleCN
		}
		authors := wiki.Authors
		for _, ref := range subjectStaff[s.ID] {
			if pName := neededPersons[ref.personID]; pName != "" {
				authors = append(authors, database.Author{Name: pName, Role: ref.role})
			}
		}
		authors = dedupeAuthors(authors)
		// Safe Type-2 Anime -> Type-1 Book regional alias backflow under strict
		// normalized JP stem equality & anti-pollution filtering.
		if !isChild {
			if linkedAnimes := bookToAnimeIDs[s.ID]; len(linkedAnimes) > 0 {
				bookStem := normAnimeJPStem(s.Name)
				if len([]rune(bookStem)) >= 2 {
					authorPubKeys := buildSubjectAuthorPubKeys(authors, wiki.Publisher)
					seenAliasKey := make(map[string]bool, 8+len(wiki.Aliases))
					if k := NormalizeMatchKey(s.Name); k != "" {
						seenAliasKey[k] = true
					}
					if k := NormalizeMatchKey(nameCN); k != "" {
						seenAliasKey[k] = true
					}
					for _, alt := range wiki.Aliases {
						if k := NormalizeMatchKey(alt.Title); k != "" {
							seenAliasKey[k] = true
						}
					}
					for _, aid := range linkedAnimes {
						am, ok := animeMeta[aid]
						if !ok || normAnimeJPStem(am.name) != bookStem {
							continue
						}
						candTitles := make([]string, 0, 1+len(am.aliases))
						if am.nameCN != "" {
							candTitles = append(candTitles, am.nameCN)
						}
						candTitles = append(candTitles, am.aliases...)
						for _, ct := range candTitles {
							ct = strings.TrimSpace(ct)
							if !isCleanBackflowAlias(ct, authorPubKeys) {
								continue
							}
							ck := NormalizeMatchKey(ct)
							if ck == "" || seenAliasKey[ck] {
								continue
							}
							if owner, exists := bookPrimaryTitleOwners[ck]; exists && owner != s.ID {
								continue
							}
							seenAliasKey[ck] = true
							wiki.Aliases = append(wiki.Aliases, database.AlternateTitle{
								Label: "动画回流译名",
								Title: ct,
							})
						}
					}
				}
			}
		}
		genres, tags := ClassifyTagsAndGenres(s.MetaTags, s.Tags)
		relDate := strings.TrimSpace(s.Date)
		if relDate == "" {
			relDate = wiki.ReleaseDate
		}
		var scorePtr any
		if s.Score > 0 {
			scorePtr = s.Score
		}
		var volsPtr any
		if wiki.TotalVolumes != nil && *wiki.TotalVolumes > 0 {
			volsPtr = *wiki.TotalVolumes
		}
		genresJSON, _ := json.Marshal(genres)
		tagsJSON, _ := json.Marshal(tags)
		authorsJSON, _ := json.Marshal(authors)
		aliasesJSON, _ := json.Marshal(wiki.Aliases)
		isSeriesInt := 0
		if s.Series && !isChild {
			isSeriesInt = 1
		}
		isNSFWInt := 0
		if s.NSFW {
			isNSFWInt = 1
		}
		if _, err := subjStmt.ExecContext(ctx,
			s.ID, s.Platform, isSeriesInt, isNSFWInt, strings.TrimSpace(s.Name), nameCN,
			strings.TrimSpace(s.Summary), wiki.Publisher, wiki.Status, relDate,
			volsPtr, wiki.TotalEpisodes, scorePtr, s.Rank,
			string(genresJSON), string(tagsJSON), string(authorsJSON), string(aliasesJSON), wiki.ISBN,
		); err != nil {
			return err
		}

		// Child tankobon volumes must NEVER pollute series search dictionary bgm_terms.
		if !isChild {
			if err := insertSubjectTerms(ctx, termStmt, s.ID, nameCN, s.Name, wiki.Aliases); err != nil {
				return err
			}
		}
		importedCount++
		return nil
	})
	_ = subjStmt.Close()
	_ = termStmt.Close()
	if err != nil {
		return err
	}
	if len(bookRelations) > 0 {
		relStmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_subject_relations(subject_id,relation_type,related_subject_id,sort_order)
VALUES(?,?,?,?)
ON CONFLICT(subject_id,relation_type,related_subject_id) DO UPDATE SET sort_order=excluded.sort_order`)
		if err != nil {
			return err
		}
		defer relStmt.Close()
		for _, rel := range bookRelations {
			if _, err := relStmt.ExecContext(ctx, rel.SubjectID, rel.RelationType, rel.RelatedSubjectID, rel.Order); err != nil {
				return err
			}
		}
		_ = relStmt.Close()
	}
	// Count persisted relations so duplicate dump lines count only once.
	var tankobonCount int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM bgm_subject_relations WHERE relation_type=?`,
		relationTypeTankobon).Scan(&tankobonCount); err != nil {
		return err
	}
	importedAt := time.Now().UTC().Format(time.RFC3339)
	for k, v := range map[string]string{
		"dump_name":             dumpName,
		"import_format_version": currentImportFormatVersion,
		"dump_created_at":       dumpCreatedAt,
		"dump_digest":           strings.ToLower(strings.TrimSpace(dumpDigest)),
		"imported_at":           importedAt,
		archiveSubjectCountKey:  strconv.FormatInt(importedCount, 10),
		archiveTankobonCountKey: strconv.FormatInt(tankobonCount, 10),
		"terms_schema_version":  currentTermsSchemaVersion,
		"includes_nsfw":         "1",
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?)`, k, v); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, err := buildDB.ExecContext(ctx, `
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_src ON bgm_subject_relations(subject_id, relation_type, sort_order);
CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_rel ON bgm_subject_relations(relation_type, related_subject_id, subject_id);
PRAGMA journal_mode = DELETE;
`); err != nil {
		return err
	}
	shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = buildDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
	shrinkCancel()
	buildClosed = true
	if err := buildDB.Close(); err != nil {
		return err
	}
	if err := os.Chmod(stagingPath, 0o600); err != nil {
		return err
	}

	// Build companion FTS DB from the staging archive before atomic swap so
	// fresh imports immediately mount an up-to-date companion index without
	// holding a post-import read lock on bangumi-archive.db.
	normDigest := strings.ToLower(strings.TrimSpace(dumpDigest))
	newSig := archiveFTSSignature(ArchiveStatus{
		DumpName:     dumpName,
		DumpDigest:   normDigest,
		ImportedAt:   importedAt,
		SubjectCount: importedCount,
	})
	ftsStagingPath := filepath.Join(a.dir, ".bangumi-archive.fts.staging.db")
	_ = os.Remove(ftsStagingPath)
	ftsBuildErr := buildFTSCompanionFile(ctx, stagingPath, ftsStagingPath, newSig, normDigest)
	ftsBuilt := ftsBuildErr == nil
	if ftsBuildErr != nil && ctx.Err() == nil && a.logger != nil {
		a.logger.Warn("build staging Bangumi companion FTS index failed", "error", ftsBuildErr)
	}
	if err := ctx.Err(); err != nil {
		_ = os.Remove(ftsStagingPath)
		return err
	}

	a.cancelAndWaitLocalUpgrade()

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = os.Remove(ftsStagingPath)
		return errors.New("Bangumi archive index is closed")
	}
	a.ftsBuildGen++
	if a.ftsCancel != nil {
		a.ftsCancel()
		a.ftsCancel = nil
	}
	a.mu.Unlock()
	a.ftsWg.Wait()

	// Acquire ftsReadMu.Lock() -> mu.Lock() (strict global lock order) to drain
	// all in-flight db/ftsDB readers and close old handles before os.Rename. INVARIANT(§5.16)
	a.ftsReadMu.Lock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		a.ftsReadMu.Unlock()
		_ = os.Remove(ftsStagingPath)
		return errors.New("Bangumi archive index is closed")
	}
	a.archiveEpoch++
	a.biEncGen++
	oldDB := a.db
	a.db = nil
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	oldFTS := a.ftsDB
	a.ftsDB = nil
	a.ftsSig = ""
	a.biEncSig = ""
	a.mu.Unlock()
	a.clearBiEncoder()
	if oldFTS != nil {
		_ = oldFTS.Close()
	}
	if oldDB != nil {
		_ = oldDB.Close()
	}

	renameErr := os.Rename(stagingPath, a.dbPath)
	if renameErr == nil && ftsBuilt {
		if err := os.Rename(ftsStagingPath, a.ftsPath); err != nil {
			_ = os.Remove(ftsStagingPath)
			if a.logger != nil {
				a.logger.Warn("rename staging Bangumi companion FTS index failed", "error", err)
			}
		}
	} else if renameErr != nil {
		_ = os.Remove(ftsStagingPath)
	}
	a.ftsReadMu.Unlock()

	a.mountAndScheduleUpgradeIfNeeded()
	if renameErr != nil {
		return renameErr
	}
	if a.onImport != nil {
		a.onImport()
	}
	return nil
}

func streamZipLines(ctx context.Context, zf *zip.File, fn func([]byte) error) error {
	maxEntryBytes := maxArchiveZipEntryBytes
	if maxEntryBytes > 0 && zf.UncompressedSize64 > uint64(maxEntryBytes) {
		return fmt.Errorf("archive zip entry %q declared uncompressed size %d exceeds limit %d bytes",
			zf.Name, zf.UncompressedSize64, maxEntryBytes)
	}
	rc, err := zf.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	return streamBoundedLines(ctx, zf.Name, rc, maxEntryBytes, maxArchiveZipLineBytes, fn)
}

func streamBoundedLines(ctx context.Context, name string, src io.Reader, maxEntryBytes int64, maxLineBytes int, fn func([]byte) error) error {
	r := src
	var lr *io.LimitedReader
	if maxEntryBytes > 0 {
		lr = &io.LimitedReader{R: src, N: maxEntryBytes + 1}
		r = lr
	}

	bufSize := 512 << 10
	if maxLineBytes > 0 && bufSize > maxLineBytes {
		bufSize = max(maxLineBytes, 64)
	}
	reader := bufio.NewReaderSize(r, bufSize)
	var lineBuf []byte
	lineCount := 0
	for {
		lineCount++
		if lineCount%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		lineBuf = lineBuf[:0]
		var readErr error
		for {
			frag, err := reader.ReadSlice('\n')
			if lr != nil && lr.N <= 0 {
				return fmt.Errorf("archive zip entry %q decompressed size exceeds limit %d bytes", name, maxEntryBytes)
			}
			if len(frag) > 0 {
				if maxLineBytes > 0 && len(lineBuf)+len(frag) > maxLineBytes {
					return fmt.Errorf("archive zip entry %q line %d exceeds limit %d bytes", name, lineCount, maxLineBytes)
				}
				lineBuf = append(lineBuf, frag...)
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			readErr = err
			break
		}
		if lr != nil && lr.N <= 0 {
			return fmt.Errorf("archive zip entry %q decompressed size exceeds limit %d bytes", name, maxEntryBytes)
		}
		line := bytes.TrimSpace(lineBuf)
		if len(line) > 0 {
			if callErr := fn(line); callErr != nil {
				return callErr
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func mapStaffPosition(pos int) string {
	switch pos {
	case 2001, 2003, 2007: // 作者 / 原作 / 脚本
		return "writer"
	case 2002, 2004, 2005, 2008: // 作画 / 插图 / 人物原案
		return "penciller"
	default:
		return ""
	}
}

func dedupeAuthors(items []database.Author) []database.Author {
	out := make([]database.Author, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, a := range items {
		name := strings.TrimSpace(a.Name)
		role := strings.TrimSpace(a.Role)
		if name == "" {
			continue
		}
		if role == "" {
			role = "writer"
		}
		key := strings.ToLower(name) + "\x00" + role
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, database.Author{Name: name, Role: role})
	}
	return out
}

func isSafeAnimeAdaptationRel(relType int) bool {
	switch relType {
	case 1, 1002, 1004, 1005, 1006, 1007:
		return true
	default:
		return false
	}
}

var (
	backflowAnimeTailRe = regexp.MustCompile(`(?i)(?:\s*(?:the\s+animation|animation|tv|ova|oad|ona|movie|film|第[0-9一二三四五六七八九十]+[期季]|season\s*\d+))+$`)
	backflowDirtyRe     = regexp.MustCompile(`(?i)(?:剧场版|电影版|动画版|电视动画|\btv\s*动画|\bova\b|\boad\b|\bona\b|第\s*[0-9一二三四五六七八九十]+\s*[季期]|season\s*\d+|外传|前传|番外篇|特别篇|总集篇|广播剧|真人版|舞台剧|游戏版|轻小说|角色列表|章节列表|单行本列表|设定集|画集|公式书)`)
)

func normAnimeJPStem(raw string) string {
	s := strings.TrimSpace(ToSimplified(foldUnicodeConfusables(raw)))
	s = backflowAnimeTailRe.ReplaceAllString(s, "")
	return NormalizeMatchKey(s)
}

func isCleanBackflowAlias(raw string, authorPubKeys map[string]bool) bool {
	s := strings.TrimSpace(ToSimplified(raw))
	if s == "" {
		return false
	}
	rLen := len([]rune(s))
	if rLen < 2 || rLen > 48 {
		return false
	}
	if backflowDirtyRe.MatchString(s) {
		return false
	}
	k := NormalizeMatchKey(s)
	if len([]rune(k)) < 2 || authorPubKeys[k] {
		return false
	}
	if isNoiseBracket(s) || matchPublisher(s) != "" {
		return false
	}
	return true
}
