package bangumi

// INVARIANT(§2.5, §2.8, §5.10, §5.16)

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

const (
	OfficialArchiveMetaURL      = "https://raw.githubusercontent.com/bangumi/Archive/master/aux/latest.json"
	ChineseArchiveMetaURL       = "https://raw.githubusercontent.com/xJogger/bangumi-archive-zh/main/aux/latest.json"
	DefaultArchiveMetaURL       = ChineseArchiveMetaURL
	ArchiveSourceZH             = "zh_cn"
	ArchiveSourceOfficial       = "official"
	ArchiveSourceCustom         = "custom"
	SettingArchiveSource        = "bangumi_archive_source"
	SettingArchiveCustomMetaURL = "bangumi_archive_custom_url"
	archiveUserAgent            = "xJogger/fake-komga-115/2.5 (https://github.com/xJogger/MangaAlpha)"
	currentTermsSchemaVersion   = "6"
	currentImportFormatVersion  = "6"
	archiveSubjectCountKey      = "subject_count"
	archiveTankobonCountKey     = "tankobon_relation_count"
)

var (
	allowLoopbackForTest atomic.Bool

	archiveSQLiteDriverMu   sync.RWMutex
	archiveSQLiteDriverName = "sqlite"

	maxArchiveDownloadBytes    int64 = 2 << 30
	maxArchiveZipEntryBytes    int64 = 4 << 30
	maxArchiveZipLineBytes           = 32 << 20
	archiveDownloadIdleTimeout       = netguard.DefaultDownloadIdleTimeout
)

func openArchiveSQLite(dsn string) (*sql.DB, error) {
	archiveSQLiteDriverMu.RLock()
	driverName := archiveSQLiteDriverName
	archiveSQLiteDriverMu.RUnlock()
	return sql.Open(driverName, dsn)
}

// SetTestSQLiteDriver overrides the SQLite driver name used by bangumi archive
// connections (production default is "sqlite") and returns a restore callback.
func SetTestSQLiteDriver(name string) func() {
	if strings.TrimSpace(name) == "" {
		name = "sqlite"
	}
	archiveSQLiteDriverMu.Lock()
	prev := archiveSQLiteDriverName
	archiveSQLiteDriverName = name
	archiveSQLiteDriverMu.Unlock()
	return func() {
		archiveSQLiteDriverMu.Lock()
		archiveSQLiteDriverName = prev
		archiveSQLiteDriverMu.Unlock()
	}
}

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
	return u == OfficialArchiveMetaURL || u == ChineseArchiveMetaURL
}

// TankobonSubject describes a single-volume (tankobon) entry linked from a series subject.
type TankobonSubject struct {
	RelationType  int               `json:"relationType"`
	RelationLabel string            `json:"relationLabel"`
	IsSeries      bool              `json:"isSeries"`
	SubTankobons  []TankobonSubject `json:"-"`
	SubjectID     int64             `json:"subjectId"`
	Name          string            `json:"name"`
	NameCN        string            `json:"nameCn"`
	Date          string            `json:"date"`
	Summary       string            `json:"summary"`
	ISBN          string            `json:"isbn"`
	Order         int               `json:"order"`
	NSFW          bool              `json:"nsfw"`
	NSFWKnown     bool              `json:"nsfwKnown"`
	CoverURL      string            `json:"coverUrl"`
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

type ArchiveStatus struct {
	NeedsTankobonReimport bool   `json:"needsTankobonReimport"`
	TankobonRelationCount int    `json:"tankobonRelationCount"`
	Ready                 bool   `json:"ready"`
	DumpName              string `json:"dumpName"`
	DumpCreatedAt         string `json:"dumpCreatedAt"`
	DumpDigest            string `json:"dumpDigest"`
	ImportedAt            string `json:"importedAt"`
	SubjectCount          int64  `json:"subjectCount"`
	Updating              bool   `json:"updating"`
	Phase                 string `json:"phase"`
	Downloaded            int64  `json:"downloadedBytes"`
	TotalBytes            int64  `json:"totalBytes"`
	LastError             string `json:"lastError"`
	LastCheckAt           string `json:"lastCheckAt"`
	LastCheckResult       string `json:"lastCheckResult"`
	LastSyncAt            string `json:"lastSyncAt"`
	LastSyncDump          string `json:"lastSyncDump"`
	LastSyncUpdatedSeries int    `json:"lastSyncUpdatedSeries"`
	LastSyncError         string `json:"lastSyncError"`
}

type ArchiveIndex struct {
	dir     string
	dbPath  string
	ftsPath string
	metaURL string
	logger  *slog.Logger

	clientMu   sync.RWMutex
	httpClient *http.Client
	proxyRaw   string

	mu                       sync.RWMutex
	ftsReadMu                sync.RWMutex // guards in-flight db/ftsDB reads against premature Close() during hot-swap/upgrade/close (ALWAYS outer to mu)
	db                       *sql.DB
	archiveEpoch             uint64 // incremented only on new archive import or Close(); preserved across local upgrade remounts
	ftsDB                    *sql.DB
	ftsSig                   string
	ftsBuildGen              uint64
	ftsCancel                context.CancelFunc
	ftsDoneCh                chan struct{}
	ftsWg                    sync.WaitGroup
	upgradeCancel            context.CancelFunc
	upgradeDoneCh            chan struct{}
	upgradeWg                sync.WaitGroup
	upgradingSwap            bool
	updateWg                 sync.WaitGroup
	closed                   bool
	hasRelationsTable        bool
	importFormatVersion      string
	hasISBNCol               bool
	hasTotalEpisodesCol      bool
	primaryTitleOwners       map[string]int64
	primaryTitleOwnersLoaded bool
	status                   ArchiveStatus
	cancel                   context.CancelFunc
	onImport                 func()
	onUpdateDone             func(result, dumpName, errMsg string)
}

func NewArchiveIndex(dir string, logger *slog.Logger) (*ArchiveIndex, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	client, err := newArchiveDownloadClient("")
	if err != nil {
		return nil, err
	}
	idx := &ArchiveIndex{
		dir:        dir,
		dbPath:     filepath.Join(dir, "bangumi-archive.db"),
		ftsPath:    filepath.Join(dir, ftsCompanionFilename),
		metaURL:    DefaultArchiveMetaURL,
		httpClient: client,
		logger:     logger,
	}
	cleanupStaleFTSTempFiles(dir)
	idx.mountAndScheduleUpgradeIfNeeded()
	return idx, nil
}

func (a *ArchiveIndex) SetMetaURL(metaURL string) {
	metaURL = strings.TrimSpace(metaURL)
	if metaURL == "" {
		metaURL = DefaultArchiveMetaURL
	}
	a.mu.Lock()
	a.metaURL = metaURL
	a.mu.Unlock()
}

func (a *ArchiveIndex) MetaURL() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if strings.TrimSpace(a.metaURL) == "" {
		return DefaultArchiveMetaURL
	}
	return a.metaURL
}

func (a *ArchiveIndex) SetProxyURL(proxyURL string) error {
	_, normalized, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return err
	}
	a.clientMu.RLock()
	same := a.httpClient != nil && a.proxyRaw == normalized
	a.clientMu.RUnlock()
	if same {
		return nil
	}
	nextClient, err := newArchiveDownloadClient(normalized)
	if err != nil {
		return err
	}
	a.clientMu.Lock()
	if a.httpClient != nil && a.proxyRaw == normalized {
		a.clientMu.Unlock()
		nextClient.CloseIdleConnections()
		return nil
	}
	prev := a.httpClient
	a.httpClient = nextClient
	a.proxyRaw = normalized
	a.clientMu.Unlock()
	if prev != nil {
		prev.CloseIdleConnections()
	}
	return nil
}

func (a *ArchiveIndex) clientAndProxy() (*http.Client, string) {
	a.clientMu.RLock()
	defer a.clientMu.RUnlock()
	return a.httpClient, a.proxyRaw
}

func (a *ArchiveIndex) Close() error {
	a.mu.Lock()
	a.closed = true
	a.archiveEpoch++
	a.ftsBuildGen++
	cancelUpdate := a.cancel
	cancelUpgrade := a.upgradeCancel
	a.upgradeCancel = nil
	cancelFTS := a.ftsCancel
	a.ftsCancel = nil
	a.mu.Unlock()

	if cancelUpdate != nil {
		cancelUpdate()
	}
	if cancelUpgrade != nil {
		cancelUpgrade()
	}
	if cancelFTS != nil {
		cancelFTS()
	}

	a.upgradeWg.Wait()
	a.updateWg.Wait()
	a.ftsWg.Wait()

	a.ftsReadMu.Lock()
	a.mu.Lock()
	db := a.db
	a.db = nil
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	ftsDB := a.ftsDB
	a.ftsDB = nil
	a.ftsSig = ""
	a.mu.Unlock()
	a.ftsReadMu.Unlock()

	a.clientMu.RLock()
	client := a.httpClient
	a.clientMu.RUnlock()
	if client != nil {
		client.CloseIdleConnections()
	}
	if ftsDB != nil {
		_ = ftsDB.Close()
	}
	if db != nil {
		return db.Close()
	}
	return nil
}

// WaitForBackgroundTasks waits until any active background local schema upgrade
// and companion FTS build have completed (or ctx is canceled). Returns nil
// immediately when no background tasks are active.
func (a *ArchiveIndex) WaitForBackgroundTasks(ctx context.Context) error {
	if a == nil {
		return nil
	}
	for {
		a.mu.RLock()
		upCh := a.upgradeDoneCh
		ftsCh := a.ftsDoneCh
		a.mu.RUnlock()

		if upCh != nil {
			select {
			case <-upCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if ftsCh != nil {
			select {
			case <-ftsCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		// Re-check in case a completed local upgrade scheduled a companion FTS build.
		a.mu.RLock()
		nextUp := a.upgradeDoneCh
		nextFTS := a.ftsDoneCh
		a.mu.RUnlock()
		if nextUp == upCh && nextFTS == ftsCh {
			return nil
		}
	}
}

// HasPendingStartupUpgrade reports whether a local archive schema/terms/index
// upgrade or companion FTS build scheduled by mountAndScheduleUpgradeIfNeeded
// is still running. Routine warm restarts mount an up-to-date companion FTS DB
// synchronously without creating ftsDoneCh; routine online archive updates
// (CheckAndUpdate / ImportArchiveZip) never trigger this during startup.
func (a *ArchiveIndex) HasPendingStartupUpgrade() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.upgradeDoneCh != nil {
		select {
		case <-a.upgradeDoneCh:
		default:
			return true
		}
	}
	if a.ftsDoneCh != nil {
		select {
		case <-a.ftsDoneCh:
		default:
			return true
		}
	}
	return false
}

// WaitStartupUpgrade waits until any startup-mounted local archive upgrade
// and companion FTS build complete (or ctx is canceled). Returns nil
// immediately if none is pending.
func (a *ArchiveIndex) WaitStartupUpgrade(ctx context.Context) error {
	return a.WaitForBackgroundTasks(ctx)
}

func (a *ArchiveIndex) cancelAndWaitLocalUpgrade() {
	a.mu.Lock()
	cancel := a.upgradeCancel
	a.upgradeCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.upgradeWg.Wait()
}

func (a *ArchiveIndex) Status() ArchiveStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.status
}

// NeedsLegacyFormatUpgrade reports whether a ready index predates the current relation import.
func (a *ArchiveIndex) NeedsLegacyFormatUpgrade() (bool, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.status.Ready || !legacyArchiveFormat(a.importFormatVersion) {
		return false, ""
	}
	signature := archiveDumpSignature(a.status)
	if signature == "" {
		signature = "legacy:" + strconv.FormatInt(a.status.SubjectCount, 10)
	}
	return true, signature
}

func (a *ArchiveIndex) Ready() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.status.Ready && !a.closed && (a.db != nil || a.upgradingSwap)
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
	if err := validateArchiveURL(metaURL); err != nil {
		finishErr = fmt.Errorf("invalid archive metadata URL: %w", err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		finishErr = err
		return
	}
	req.Header.Set("User-Agent", archiveUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		finishErr = fmt.Errorf("fetch latest.json: %w", err)
		return
	}
	metaBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if readErr != nil {
		finishErr = readErr
		return
	}
	if resp.StatusCode != http.StatusOK {
		finishErr = fmt.Errorf("latest.json returned HTTP %d", resp.StatusCode)
		return
	}
	var meta latestDumpMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		finishErr = fmt.Errorf("parse latest.json: %w", err)
		return
	}
	if strings.TrimSpace(meta.BrowserDownloadURL) == "" {
		finishErr = errors.New("latest.json missing browser_download_url")
		return
	}
	if err := validateArchiveURL(meta.BrowserDownloadURL); err != nil {
		finishErr = fmt.Errorf("invalid archive download URL: %w", err)
		return
	}
	dumpName = strings.TrimSpace(meta.Name)
	expectedSHA256, hasDigest, digestErr := parseArchiveSHA256Digest(meta.Digest)
	if digestErr != nil {
		finishErr = digestErr
		return
	}
	if !hasDigest && isBuiltInArchiveMetaURL(metaURL) {
		finishErr = errors.New("official/chinese archive latest.json missing required sha256 digest")
		return
	}
	remoteDigest := ""
	if hasDigest {
		remoteDigest = "sha256:" + expectedSHA256
	}

	if !force {
		a.mu.RLock()
		curReady := a.status.Ready && !legacyArchiveFormat(a.importFormatVersion)
		curName := strings.TrimSpace(a.status.DumpName)
		curDigest := strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
		a.mu.RUnlock()
		sameDigest := remoteDigest != "" && curDigest != "" && remoteDigest == curDigest
		sameName := dumpName != "" && curName != "" && dumpName == curName
		if curReady && (sameDigest || (curDigest == "" && sameName)) {
			resultCode = "up_to_date"
			if a.logger != nil {
				a.logger.Info("Bangumi offline archive already up to date", "dump", dumpName)
			}
			return
		}
	}

	if !hasDigest {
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

	maxBytes := maxArchiveDownloadBytes
	if maxBytes > 0 && meta.Size > maxBytes {
		finishErr = fmt.Errorf("archive size %d exceeds limit %d bytes", meta.Size, maxBytes)
		return
	}

	if finishErr = netguard.CheckDownload(ctx); finishErr != nil {
		return
	}
	a.mu.Lock()
	a.status.Phase = "downloading"
	a.status.TotalBytes = meta.Size
	a.mu.Unlock()

	zipTemp := filepath.Join(a.dir, ".bangumi-dump-download.zip")
	_ = os.Remove(zipTemp)
	defer os.Remove(zipTemp)

	dlCtx, dlCancel := context.WithCancel(ctx)
	defer dlCancel()
	dlReq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, meta.BrowserDownloadURL, nil)
	if err != nil {
		finishErr = err
		return
	}
	dlReq.Header.Set("User-Agent", archiveUserAgent)
	dlResp, err := client.Do(dlReq)
	if err != nil {
		finishErr = fmt.Errorf("download archive zip: %w", err)
		return
	}
	if dlResp.StatusCode != http.StatusOK {
		dlResp.Body.Close()
		finishErr = fmt.Errorf("archive download returned HTTP %d", dlResp.StatusCode)
		return
	}
	if maxBytes > 0 && dlResp.ContentLength > maxBytes {
		dlResp.Body.Close()
		finishErr = fmt.Errorf("archive content-length %d exceeds limit %d bytes", dlResp.ContentLength, maxBytes)
		return
	}
	outFile, err := os.OpenFile(zipTemp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		dlResp.Body.Close()
		finishErr = err
		return
	}
	idleReader := netguard.NewIdleTimeoutReader(dlResp.Body, archiveDownloadIdleTimeout, dlCancel)
	hasher := sha256.New()
	buf := make([]byte, 256<<10)
	var downloaded int64
	for {
		n, rErr := idleReader.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if maxBytes > 0 && downloaded > maxBytes {
				_ = idleReader.Close()
				_ = dlResp.Body.Close()
				_ = outFile.Close()
				_ = os.Remove(zipTemp)
				finishErr = fmt.Errorf("archive download exceeded limit %d bytes", maxBytes)
				return
			}
			if _, wErr := outFile.Write(buf[:n]); wErr != nil {
				_ = idleReader.Close()
				_ = dlResp.Body.Close()
				_ = outFile.Close()
				finishErr = wErr
				return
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
			_ = idleReader.Close()
			_ = dlResp.Body.Close()
			_ = outFile.Close()
			finishErr = rErr
			return
		}
	}
	_ = idleReader.Close()
	_ = dlResp.Body.Close()
	if err := outFile.Close(); err != nil {
		finishErr = err
		return
	}

	if hasDigest {
		actualHex := hex.EncodeToString(hasher.Sum(nil))
		if actualHex != expectedSHA256 {
			finishErr = fmt.Errorf("archive SHA256 mismatch: got %s, expected %s", actualHex, expectedSHA256)
			return
		}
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
	// all in-flight db/ftsDB readers and close old handles before os.Rename. INVARIANT(§2.8, §5.16)
	a.ftsReadMu.Lock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		a.ftsReadMu.Unlock()
		_ = os.Remove(ftsStagingPath)
		return errors.New("Bangumi archive index is closed")
	}
	a.archiveEpoch++
	oldDB := a.db
	a.db = nil
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	oldFTS := a.ftsDB
	a.ftsDB = nil
	a.ftsSig = ""
	a.mu.Unlock()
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

func insertSubjectTerms(
	ctx context.Context,
	termStmt *sql.Stmt,
	subjectID int64,
	nameCN string,
	name string,
	aliases []database.AlternateTitle,
) error {
	insertRaw := func(raw string, primary int) error {
		k := NormalizeMatchKey(raw)
		if k == "" {
			return nil
		}
		if _, err := termStmt.ExecContext(ctx, k, subjectID, primary); err != nil {
			return err
		}
		simp := ToSimplified(raw)
		for _, derived := range []string{
			editionRe.ReplaceAllString(simp, " "),
			stripTrailingParens(simp),
			editionRe.ReplaceAllString(stripTrailingParens(simp), " "),
		} {
			dk := NormalizeMatchKey(derived)
			if dk != "" && dk != k && len([]rune(dk)) >= 2 {
				if _, err := termStmt.ExecContext(ctx, dk, subjectID, 0); err != nil {
					return err
				}
			}
		}
		if key := crossTitleKey(simp); key != "" && key != k {
			if _, err := termStmt.ExecContext(ctx, key, subjectID, primary); err != nil {
				return err
			}
		}
		if rk := romanFoldTitleKey(simp); rk != "" && rk != k {
			if _, err := termStmt.ExecContext(ctx, rk, subjectID, primary); err != nil {
				return err
			}
		}
		return nil
	}
	if err := insertRaw(nameCN, 1); err != nil {
		return err
	}
	if err := insertRaw(name, 1); err != nil {
		return err
	}
	for _, alt := range aliases {
		rawTitle := strings.TrimSpace(alt.Title)
		parts := SplitSafeAliases(rawTitle)
		if len(parts) == 0 {
			parts = []string{rawTitle}
		}
		if len(parts) > 1 && strings.Contains(rawTitle, "、") {
			if err := insertRaw(rawTitle, 0); err != nil {
				return err
			}
		}
		for _, part := range parts {
			if err := insertRaw(part, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

type sqlQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const createRelReverseIndexSQL = `CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_rel
  ON bgm_subject_relations(relation_type, related_subject_id, subject_id)`

type archiveCapabilities struct {
	hasNSFWCol          bool
	hasISBNCol          bool
	hasRelTable         bool
	hasRelRevIdx        bool
	hasTotalEpisodesCol bool
}

type archiveTermSource struct {
	id          int64
	name        string
	nameCN      string
	aliasesJSON string
}

// preloadChildTankobonIDs loads all child tankobon subject IDs (relation_type=1003
// whose parent subject has is_series=1) in a single O(R) linear pass without any
// correlated EXISTS subquery. INVARIANT(§2.8, §5.16)
func preloadChildTankobonIDs(ctx context.Context, q sqlQueryer) (map[int64]struct{}, bool, error) {
	var relExists int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name='bgm_subject_relations'`).Scan(&relExists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if relExists != 1 {
		return nil, false, nil
	}
	rows, err := q.QueryContext(ctx, `
SELECT r.related_subject_id
FROM bgm_subject_relations r
JOIN bgm_subjects p ON p.id = r.subject_id
WHERE r.relation_type = 1003 AND coalesce(p.is_series, 0) = 1`)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()

	childTankobons := make(map[int64]struct{})
	rowCount := 0
	for rows.Next() {
		rowCount++
		if rowCount%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, true, err
			}
		}
		var cid int64
		if err := rows.Scan(&cid); err != nil {
			return nil, true, err
		}
		if cid > 0 {
			childTankobons[cid] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	return childTankobons, true, nil
}

func subjectNeedsUnicodeRepair(name, nameCN, aliasesJSON string) bool {
	if cjk.NeedsUnicodeRepair(name) ||
		cjk.NeedsUnicodeRepair(nameCN) ||
		cjk.NeedsUnicodeRepair(aliasesJSON) {
		return true
	}
	if strings.Contains(aliasesJSON, `\u`) {
		var aliases []database.AlternateTitle
		if json.Unmarshal([]byte(aliasesJSON), &aliases) == nil {
			for _, alt := range aliases {
				if cjk.NeedsUnicodeRepair(alt.Title) {
					return true
				}
			}
		}
	}
	return false
}

// scanTermSources scans non-child-tankobon subjects using the shared O(R)
// preloadChildTankobonIDs helper and in-memory filtering (zero correlated subqueries). INVARIANT(§2.8, §5.16)
func scanTermSources(ctx context.Context, q sqlQueryer, dirtyOnly bool) ([]archiveTermSource, bool, error) {
	childTankobons, hasRel, err := preloadChildTankobonIDs(ctx, q)
	if err != nil {
		return nil, false, err
	}
	query := `SELECT id, 0, name, name_cn, aliases_json FROM bgm_subjects`
	if hasRel {
		query = `SELECT id, coalesce(is_series, 0), name, name_cn, aliases_json FROM bgm_subjects`
	}
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, hasRel, err
	}
	defer rows.Close()

	var out []archiveTermSource
	rowCount := 0
	for rows.Next() {
		rowCount++
		if rowCount%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, hasRel, err
			}
		}
		var (
			item     archiveTermSource
			isSeries int
		)
		if err := rows.Scan(&item.id, &isSeries, &item.name, &item.nameCN, &item.aliasesJSON); err != nil {
			return nil, hasRel, err
		}
		if isSeries == 0 {
			if _, isChild := childTankobons[item.id]; isChild {
				continue
			}
		}
		if dirtyOnly && !subjectNeedsUnicodeRepair(item.name, item.nameCN, item.aliasesJSON) {
			continue
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, hasRel, err
	}
	return out, hasRel, nil
}

func archiveNeedsLocalUpgrade(schemaVer string, caps archiveCapabilities, backfill map[string]int64) bool {
	return schemaVer != currentTermsSchemaVersion ||
		!caps.hasNSFWCol ||
		!caps.hasISBNCol ||
		!caps.hasRelTable ||
		(caps.hasRelTable && !caps.hasRelRevIdx) ||
		len(backfill) > 0
}

func (a *ArchiveIndex) upgradeExistingIndexIfNeeded() {
	a.mu.RLock()
	if a.closed {
		a.mu.RUnlock()
		return
	}
	a.mu.RUnlock()
	if _, err := os.Stat(a.dbPath); err != nil {
		return
	}
	a.cancelAndWaitLocalUpgrade()

	checkDB, meta, caps, _, _, backfill, ok := openArchiveReadOnlySnapshot(a.dbPath, a.logger)
	if !ok {
		return
	}
	_ = checkDB.Close()

	schemaVer := meta["terms_schema_version"]
	if !archiveNeedsLocalUpgrade(schemaVer, caps, backfill) {
		return
	}
	sig, dumpDigest, isReady := a.executeLocalUpgradeTwoPhase(context.Background(), schemaVer, caps, backfill)
	if isReady {
		a.syncCompanionFTSAsync(sig, dumpDigest)
	}
}

func inspectArchiveCapabilities(db sqlQueryer) archiveCapabilities {
	var caps archiveCapabilities
	if cRows, err := db.QueryContext(context.Background(), `PRAGMA table_info(bgm_subjects)`); err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var cid, notNull, pk int
			var cName, cType string
			var dflt sql.NullString
			if cRows.Scan(&cid, &cName, &cType, &notNull, &dflt, &pk) == nil {
				switch strings.ToLower(strings.TrimSpace(cName)) {
				case "is_nsfw":
					caps.hasNSFWCol = true
				case "isbn":
					caps.hasISBNCol = true
				case "total_episodes":
					caps.hasTotalEpisodesCol = true
				}
			}
		}
		_ = cRows.Err()
		_ = cRows.Close()
	}
	if sRows, err := db.QueryContext(context.Background(), `
SELECT type, name FROM sqlite_master
WHERE (type='table' AND name='bgm_subject_relations')
   OR (type='index' AND name='idx_bgm_subject_relations_rel')`); err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var objType, objName string
			if sRows.Scan(&objType, &objName) == nil {
				if objType == "table" && objName == "bgm_subject_relations" {
					caps.hasRelTable = true
				} else if objType == "index" && objName == "idx_bgm_subject_relations_rel" {
					caps.hasRelRevIdx = true
				}
			}
		}
		_ = sRows.Err()
		_ = sRows.Close()
	}
	return caps
}

func upgradeArchiveRelationsSchema(ctx context.Context, db *sql.DB, addISBN, addRelTable bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := upgradeArchiveRelationsSchemaTx(ctx, tx, addISBN, addRelTable); err != nil {
		return err
	}
	return tx.Commit()
}

func upgradeArchiveRelationsSchemaTx(ctx context.Context, tx *sql.Tx, addISBN, addRelTable bool) error {
	if addISBN {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE bgm_subjects ADD COLUMN isbn TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if addRelTable {
		if _, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_src
  ON bgm_subject_relations(subject_id, relation_type, sort_order);
`+createRelReverseIndexSQL+`;`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value)
SELECT ?, count(*) FROM bgm_subject_relations WHERE relation_type=?
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, archiveTankobonCountKey, relationTypeTankobon); err != nil {
			return err
		}
	}
	return nil
}

func upgradeArchiveTerms(ctx context.Context, db *sql.DB, addNSFW, rebuild bool, prevSchemaVer string) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	count, err := upgradeArchiveTermsTx(ctx, tx, addNSFW, rebuild, prevSchemaVer, nil, false)
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

func upgradeArchiveTermsTx(
	ctx context.Context,
	tx *sql.Tx,
	addNSFW, rebuild bool,
	prevSchemaVer string,
	precomputedDirty []archiveTermSource,
	hasPrecomputed bool,
) (int, error) {
	if addNSFW {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE bgm_subjects ADD COLUMN is_nsfw INTEGER NOT NULL DEFAULT 0`); err != nil {
			return 0, err
		}
	}
	if !rebuild {
		return 0, nil
	}

	// Incremental v5 -> v6 Unicode repair path: reuse Phase 1 precomputed dirty rows
	// (or scan via shared O(R) preloadChildTankobonIDs), delete their old terms in a
	// single pass via a temporary ID table, and re-insert only those affected rows.
	if prevSchemaVer == "5" && !addNSFW {
		var (
			dirty  []archiveTermSource
			hasRel bool
			err    error
		)
		if hasPrecomputed {
			dirty = precomputedDirty
			hasRel = true
		} else {
			dirty, hasRel, err = scanTermSources(ctx, tx, true)
			if err != nil {
				return 0, err
			}
		}
		if len(dirty) > 0 {
			if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE _repair_ids(id INTEGER PRIMARY KEY)`); err != nil {
				return 0, err
			}
			insID, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO _repair_ids(id) VALUES(?)`)
			if err != nil {
				return 0, err
			}
			defer insID.Close()
			for _, src := range dirty {
				if _, err := insID.ExecContext(ctx, src.id); err != nil {
					return 0, err
				}
			}
			if err := insID.Close(); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM bgm_terms WHERE subject_id IN (SELECT id FROM _repair_ids)`); err != nil {
				return 0, err
			}
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES(?,?,?)
ON CONFLICT(term_key,subject_id) DO UPDATE SET is_primary=MAX(bgm_terms.is_primary, excluded.is_primary)`)
			if err != nil {
				return 0, err
			}
			defer stmt.Close()
			for _, src := range dirty {
				var aliases []database.AlternateTitle
				if err := json.Unmarshal([]byte(src.aliasesJSON), &aliases); err != nil {
					return 0, fmt.Errorf("decode aliases for subject %d: %w", src.id, err)
				}
				if err := insertSubjectTerms(ctx, stmt, src.id, src.nameCN, src.name, aliases); err != nil {
					return 0, err
				}
			}
			if err := stmt.Close(); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS _repair_ids`); err != nil {
				return 0, err
			}
		}
		if hasRel {
			if _, err := tx.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
				return 0, err
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES('terms_schema_version',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, currentTermsSchemaVersion); err != nil {
			return 0, err
		}
		return len(dirty), nil
	}

	sources, hasRel, err := scanTermSources(ctx, tx, false)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_bgm_terms_key; DELETE FROM bgm_terms;`); err != nil {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES(?,?,?)
ON CONFLICT(term_key,subject_id) DO UPDATE SET is_primary=MAX(bgm_terms.is_primary, excluded.is_primary)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, src := range sources {
		var aliases []database.AlternateTitle
		if err := json.Unmarshal([]byte(src.aliasesJSON), &aliases); err != nil {
			return 0, fmt.Errorf("decode aliases for subject %d: %w", src.id, err)
		}
		if err := insertSubjectTerms(ctx, stmt, src.id, src.nameCN, src.name, aliases); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_bgm_terms_key ON bgm_terms(term_key)`); err != nil {
		return 0, err
	}
	if hasRel {
		if _, err := tx.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES('terms_schema_version',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, currentTermsSchemaVersion); err != nil {
		return 0, err
	}
	return len(sources), nil
}

func openArchiveReadOnlySnapshot(dbPath string, logger *slog.Logger) (
	db *sql.DB,
	meta map[string]string,
	caps archiveCapabilities,
	count int64,
	tankobons int64,
	backfill map[string]int64,
	ok bool,
) {
	opened, err := openArchiveSQLite(database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		if logger != nil {
			logger.Warn("open Bangumi archive index", "error", err)
		}
		return nil, nil, archiveCapabilities{}, 0, 0, nil, false
	}
	opened.SetMaxOpenConns(4)
	meta = map[string]string{}
	rows, err := opened.Query(`SELECT key,value FROM meta`)
	if err != nil {
		_ = opened.Close()
		return nil, nil, archiveCapabilities{}, 0, 0, nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			meta[k] = v
		}
	}
	_ = rows.Err()
	_ = rows.Close()

	caps = inspectArchiveCapabilities(opened)
	backfill = make(map[string]int64)
	readCount := func(key, query string, args ...any) int64 {
		if c, err := strconv.ParseInt(meta[key], 10, 64); err == nil && c >= 0 {
			return c
		}
		var c int64
		if err := opened.QueryRow(query, args...).Scan(&c); err == nil {
			backfill[key] = c
		}
		return c
	}
	count = readCount(archiveSubjectCountKey, `SELECT count(*) FROM bgm_subjects`)
	if caps.hasRelTable {
		tankobons = readCount(archiveTankobonCountKey,
			`SELECT count(*) FROM bgm_subject_relations WHERE relation_type=?`, relationTypeTankobon)
	}
	return opened, meta, caps, count, tankobons, backfill, true
}

func (a *ArchiveIndex) applyArchiveSnapshotLocked(meta map[string]string, caps archiveCapabilities, count, tankobons int64) {
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	a.hasRelationsTable = caps.hasRelTable
	a.importFormatVersion = meta["import_format_version"]
	a.hasISBNCol = caps.hasISBNCol
	a.hasTotalEpisodesCol = caps.hasTotalEpisodesCol
	a.status.Ready = count > 0
	a.status.TankobonRelationCount = int(tankobons)
	a.status.NeedsTankobonReimport = a.status.Ready && legacyArchiveFormat(a.importFormatVersion)
	a.status.DumpName = meta["dump_name"]
	a.status.DumpCreatedAt = meta["dump_created_at"]
	a.status.DumpDigest = meta["dump_digest"]
	a.status.ImportedAt = meta["imported_at"]
	a.status.SubjectCount = count
	if !a.status.Updating {
		a.status.Phase = "idle"
	}
}

func (a *ArchiveIndex) openExistingIfPresent() {
	a.mountAndScheduleUpgradeIfNeeded()
}

// mountAndScheduleUpgradeIfNeeded mounts an existing bangumi-archive.db strictly
// read-only (<5ms, zero write transactions, zero full-table scans on cached counts)
// and defers any required schema/terms/index upgrade to a two-phase background worker.
func (a *ArchiveIndex) mountAndScheduleUpgradeIfNeeded() {
	a.mu.RLock()
	if a.closed {
		a.mu.RUnlock()
		return
	}
	a.mu.RUnlock()
	if _, err := os.Stat(a.dbPath); err != nil {
		return
	}

	a.cancelAndWaitLocalUpgrade()

	db, meta, caps, count, tankobons, backfill, ok := openArchiveReadOnlySnapshot(a.dbPath, a.logger)
	if !ok {
		return
	}

	schemaVer := meta["terms_schema_version"]
	needsUpgrade := archiveNeedsLocalUpgrade(schemaVer, caps, backfill)

	var (
		sig           string
		dumpDigest    string
		isReady       bool
		startUpgrade  bool
		upgradeCtx    context.Context
		upgradeCancel context.CancelFunc
		upgradeDoneCh chan struct{}
	)

	a.ftsReadMu.Lock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		a.ftsReadMu.Unlock()
		_ = db.Close()
		return
	}
	oldDB := a.db
	a.db = db
	a.applyArchiveSnapshotLocked(meta, caps, count, tankobons)
	sig = archiveFTSSignature(a.status)
	dumpDigest = strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
	isReady = a.status.Ready
	if needsUpgrade && !a.status.Updating {
		upgradeCtx, upgradeCancel = context.WithCancel(context.Background())
		a.upgradeCancel = upgradeCancel
		upgradeDoneCh = make(chan struct{})
		a.upgradeDoneCh = upgradeDoneCh
		a.upgradeWg.Add(1)
		startUpgrade = true
	}
	a.mu.Unlock()
	if oldDB != nil {
		_ = oldDB.Close()
	}
	a.ftsReadMu.Unlock()

	if startUpgrade {
		go a.runBackgroundLocalUpgrade(upgradeCtx, upgradeCancel, upgradeDoneCh, schemaVer, caps, backfill)
		return
	}
	if isReady {
		a.syncCompanionFTSAsync(sig, dumpDigest)
	}
}

func (a *ArchiveIndex) runBackgroundLocalUpgrade(
	ctx context.Context,
	cancel context.CancelFunc,
	doneCh chan struct{},
	initialSchemaVer string,
	initialCaps archiveCapabilities,
	initialBackfill map[string]int64,
) {
	defer close(doneCh)
	defer a.upgradeWg.Done()
	defer cancel()

	sig, dumpDigest, isReady := a.executeLocalUpgradeTwoPhase(ctx, initialSchemaVer, initialCaps, initialBackfill)
	if ctx.Err() != nil {
		return
	}
	if isReady {
		a.syncCompanionFTSAsync(sig, dumpDigest)
	}
}

func (a *ArchiveIndex) executeLocalUpgradeTwoPhase(
	ctx context.Context,
	initialSchemaVer string,
	initialCaps archiveCapabilities,
	initialBackfill map[string]int64,
) (sig string, dumpDigest string, isReady bool) {
	currentStatus := func() (string, string, bool) {
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.closed {
			return "", "", false
		}
		return archiveFTSSignature(a.status), strings.ToLower(strings.TrimSpace(a.status.DumpDigest)), a.status.Ready
	}

	// Phase 1: Non-blocking read-only precomputation for incremental v5 -> v6 upgrade.
	// a.db stays mounted and serves concurrent queries throughout Phase 1.
	var (
		precomputedDirty []archiveTermSource
		hasPrecomputed   bool
		scanDuration     time.Duration
	)
	if initialSchemaVer == "5" && initialCaps.hasNSFWCol && initialCaps.hasISBNCol && initialCaps.hasRelTable {
		if ctx.Err() != nil {
			return "", "", false
		}
		scanStart := time.Now()
		roDB, err := openArchiveSQLite(database.SQLiteFileURI(a.dbPath, "mode=ro&_pragma=query_only(1)"))
		if err != nil {
			if a.logger != nil {
				a.logger.Warn("open readonly Bangumi archive for phase-1 upgrade precompute", "error", err)
			}
			return currentStatus()
		}
		roDB.SetMaxOpenConns(1)
		dirty, _, scanErr := scanTermSources(ctx, roDB, true)
		_ = roDB.Close()
		if scanErr != nil {
			if ctx.Err() != nil {
				return "", "", false
			}
			if a.logger != nil {
				a.logger.Warn("phase-1 Bangumi archive unicode scan failed", "error", scanErr)
			}
			return currentStatus()
		}
		scanDuration = time.Since(scanStart)
		precomputedDirty = dirty
		hasPrecomputed = true
	}

	if ctx.Err() != nil {
		return "", "", false
	}

	// Phase 2: Stop any in-flight companion FTS build (no locks held during ftsWg.Wait).
	a.mu.Lock()
	if a.closed || ctx.Err() != nil || a.status.Updating {
		a.mu.Unlock()
		return "", "", false
	}
	a.ftsBuildGen++
	if a.ftsCancel != nil {
		a.ftsCancel()
		a.ftsCancel = nil
	}
	a.mu.Unlock()
	a.ftsWg.Wait()

	// Acquire ftsReadMu.Lock() -> mu.Lock() (strict global lock order).
	// Drain all in-flight db/ftsDB readers and hold ftsReadMu.Lock() across close,
	// short write tx, and read-only remount so concurrent readers never observe db == nil. INVARIANT(§2.8, §5.16)
	a.ftsReadMu.Lock()
	defer a.ftsReadMu.Unlock()

	a.mu.Lock()
	if a.closed || ctx.Err() != nil || a.status.Updating {
		a.mu.Unlock()
		return "", "", false
	}
	oldDB := a.db
	oldFTS := a.ftsDB
	a.db = nil
	a.ftsDB = nil
	a.ftsSig = ""
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	a.upgradingSwap = true
	a.mu.Unlock()

	if oldFTS != nil {
		_ = oldFTS.Close()
	}
	if oldDB != nil {
		_ = oldDB.Close()
	}

	// Guarantee read-only remount on every exit path (success, read-only FS failure,
	// or cancellation by runOnlineUpdate), unless the index has been closed.
	defer func() {
		a.mu.Lock()
		closed := a.closed
		if closed {
			a.upgradingSwap = false
		}
		a.mu.Unlock()
		if closed {
			sig, dumpDigest, isReady = "", "", false
			return
		}
		reopenedDB, meta, caps, count, tankobons, _, ok := openArchiveReadOnlySnapshot(a.dbPath, a.logger)
		a.mu.Lock()
		a.upgradingSwap = false
		if a.closed {
			a.mu.Unlock()
			if reopenedDB != nil {
				_ = reopenedDB.Close()
			}
			sig, dumpDigest, isReady = "", "", false
			return
		}
		if ok {
			a.db = reopenedDB
			a.applyArchiveSnapshotLocked(meta, caps, count, tankobons)
			sig = archiveFTSSignature(a.status)
			dumpDigest = strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
			isReady = a.status.Ready
		}
		a.mu.Unlock()
	}()

	if ctx.Err() != nil {
		return "", "", false
	}
	a.runLocalArchiveUpgradeWrite(ctx, precomputedDirty, hasPrecomputed, initialBackfill, scanDuration)
	return "", "", false
}

func (a *ArchiveIndex) runLocalArchiveUpgradeWrite(
	ctx context.Context,
	precomputedDirty []archiveTermSource,
	hasPrecomputed bool,
	backfill map[string]int64,
	scanDuration time.Duration,
) {
	rwDB, err := openArchiveSQLite(database.SQLiteFileURI(a.dbPath, "_pragma=busy_timeout(5000)"))
	if err != nil {
		if a.logger != nil {
			a.logger.Warn("open Bangumi archive index for local upgrade", "error", err)
		}
		return
	}
	rwDB.SetMaxOpenConns(1)
	defer rwDB.Close()

	var schemaVer string
	_ = rwDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='terms_schema_version'`).Scan(&schemaVer)
	caps := inspectArchiveCapabilities(rwDB)

	needRelSchema := !caps.hasISBNCol || !caps.hasRelTable
	needTerms := !caps.hasNSFWCol || schemaVer != currentTermsSchemaVersion
	needRevIdx := (caps.hasRelTable || needRelSchema) && !caps.hasRelRevIdx
	needBackfill := len(backfill) > 0
	if !needRelSchema && !needTerms && !needRevIdx && !needBackfill {
		return
	}

	writeStart := time.Now()
	tx, err := rwDB.BeginTx(ctx, nil)
	if err != nil {
		if ctx.Err() == nil && a.logger != nil {
			a.logger.Warn("begin Bangumi archive local upgrade transaction", "error", err)
		}
		return
	}
	defer func() { _ = tx.Rollback() }()

	if needRelSchema {
		if err := upgradeArchiveRelationsSchemaTx(ctx, tx, !caps.hasISBNCol, !caps.hasRelTable); err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("upgrade Bangumi archive relations schema", "error", err)
			}
			return
		}
	}

	var upgradedCount int
	if needTerms {
		usePrecomputed := hasPrecomputed && schemaVer == "5" && caps.hasNSFWCol && caps.hasISBNCol && caps.hasRelTable
		upgradedCount, err = upgradeArchiveTermsTx(ctx, tx, !caps.hasNSFWCol, schemaVer != currentTermsSchemaVersion, schemaVer, precomputedDirty, usePrecomputed)
		if err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("upgrade Bangumi offline index terms", "error", err)
			}
			return
		}
	}

	if needRevIdx {
		if _, err := tx.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("create Bangumi archive reverse relations index", "error", err)
			}
			return
		}
	}

	if needBackfill {
		for key, value := range backfill {
			if key == archiveTankobonCountKey && !caps.hasRelTable && needRelSchema {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES(?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, strconv.FormatInt(value, 10)); err != nil {
				if ctx.Err() == nil && a.logger != nil {
					a.logger.Warn("backfill Bangumi archive count metadata", "error", err)
				}
				return
			}
		}
	}

	if err := tx.Commit(); err != nil {
		if ctx.Err() == nil && a.logger != nil {
			a.logger.Warn("commit Bangumi offline index local upgrade", "error", err)
		}
		return
	}
	if a.logger != nil && (needRelSchema || needTerms || needRevIdx) {
		a.logger.Info("Bangumi offline index upgraded locally",
			"subjects", upgradedCount, "schema", currentTermsSchemaVersion,
			"rel_schema", needRelSchema, "terms", needTerms, "rev_idx", needRevIdx,
			"scan_ms", scanDuration.Milliseconds(),
			"duration_ms", max(int64(1), (scanDuration+time.Since(writeStart)).Milliseconds()))
	}
}

func (a *ArchiveIndex) Search(
	ctx context.Context,
	parsed ParsedQuery,
	targetIsOneShot bool,
	limit int,
) ([]SubjectCandidate, error) {
	hits, err := a.SearchDetailed(ctx, parsed, targetIsOneShot, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SubjectCandidate, len(hits))
	for i, h := range hits {
		out[i] = h.Candidate
	}
	return out, nil
}

// SearchDetailed executes four-tier progressive offline recall across
// bangumi-archive.db and the lock-free companion bangumi-archive.fts.db:
//
//	Tier 2A: bgm_terms + bgm_extra_terms (resurrected split aliases) exact lookup
//	Tier 2B: B-Tree prefix lookup (when < 8 candidates)
//	Tier 2C: bgm_fts single-character FTS5 BM25 recall (when < 5 or no exact hit)
//	Tier 2D: bgm_author_works author-anchored fallback (when author hint exists and
//	         tiers 2A-2C yielded no high-confidence candidate)
func (a *ArchiveIndex) SearchDetailed(
	ctx context.Context,
	parsed ParsedQuery,
	targetIsOneShot bool,
	limit int,
) ([]SearchHit, error) {
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db, ftsDB, hasTotalEpisodes := a.db, a.ftsDB, a.hasTotalEpisodesCol
	a.mu.RUnlock()
	if db == nil {
		return nil, errors.New("Bangumi offline index is not initialized")
	}
	if limit <= 0 || limit > 50 {
		limit = 15
	}

	var keys []string
	for _, cand := range parsed.lookupTitles() {
		if k := NormalizeMatchKey(cand); k != "" {
			keys = appendUniqueText(keys, k)
		}
		if k := crossTitleKey(cand); k != "" {
			keys = appendUniqueText(keys, k)
		}
		if k := romanFoldTitleKey(cand); k != "" {
			keys = appendUniqueText(keys, k)
		}
	}
	if len(keys) == 0 && len(parsed.Authors) == 0 {
		return nil, nil
	}

	subjectTiers := make(map[int64]int)
	strongExactIDs := make(map[int64]bool)
	weakOnlyExtraIDs := make(map[int64]bool)
	recordTier := func(id int64, tier int) {
		if id <= 0 {
			return
		}
		if prev, ok := subjectTiers[id]; !ok || tier < prev {
			subjectTiers[id] = tier
		}
	}

	// Tier 2A: Exact dictionary lookup (bgm_terms + companion bgm_extra_terms).
	if len(keys) > 0 {
		args := make([]any, len(keys))
		for i, k := range keys {
			args[i] = k
		}
		rows, err := db.QueryContext(ctx,
			database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key IN (?...) LIMIT 120`, len(args)), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				strongExactIDs[id] = true
				delete(weakOnlyExtraIDs, id)
				recordTier(id, RecallTierExact)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		_ = rows.Close()

		if ftsDB != nil {
			if eRows, eErr := ftsDB.QueryContext(ctx,
				database.ExpandInPlaceholders(`SELECT subject_id, MIN(is_weak) FROM bgm_extra_terms WHERE term_key IN (?...) GROUP BY subject_id LIMIT 80`, len(args)), args...); eErr == nil {
				defer eRows.Close()
				for eRows.Next() {
					var id int64
					var isWeak int
					if eRows.Scan(&id, &isWeak) == nil {
						if isWeak == 0 {
							strongExactIDs[id] = true
							delete(weakOnlyExtraIDs, id)
							recordTier(id, RecallTierExact)
						} else if !strongExactIDs[id] {
							weakOnlyExtraIDs[id] = true
							recordTier(id, RecallTierExact)
						}
					}
				}
				_ = eRows.Err()
				_ = eRows.Close()
			} else if eRows, eErr := ftsDB.QueryContext(ctx,
				database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key IN (?...) LIMIT 80`, len(args)), args...); eErr == nil {
				defer eRows.Close()
				for eRows.Next() {
					var id int64
					if eRows.Scan(&id) == nil {
						recordTier(id, RecallTierExact)
					}
				}
				_ = eRows.Err()
				_ = eRows.Close()
			}
		}
	}

	// Tier 2B: B-Tree prefix fallback on top candidate keys.
	probePrefix := func(prefix string) {
		pRows, err := db.QueryContext(ctx,
			`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key>=? AND term_key<? LIMIT 60`,
			prefix, prefix+"\uffff")
		if err == nil {
			defer pRows.Close()
			for pRows.Next() {
				var id int64
				if pRows.Scan(&id) == nil {
					recordTier(id, RecallTierPrefix)
				}
			}
			_ = pRows.Err()
			_ = pRows.Close()
		}
		if ftsDB != nil {
			if epRows, eErr := ftsDB.QueryContext(ctx,
				`SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key>=? AND term_key<? LIMIT 40`,
				prefix, prefix+"\uffff"); eErr == nil {
				defer epRows.Close()
				for epRows.Next() {
					var id int64
					if epRows.Scan(&id) == nil {
						recordTier(id, RecallTierPrefix)
					}
				}
				_ = epRows.Err()
				_ = epRows.Close()
			}
		}
	}
	prefixKeys := keys[:min(2, len(keys))]
	if len(subjectTiers) < 8 {
		for _, key := range prefixKeys {
			if len([]rune(key)) >= 3 {
				probePrefix(key)
			}
		}
	}
	if len(subjectTiers) == 0 {
		for _, key := range prefixKeys {
			runes := []rune(key)
			if len(runes) < 8 {
				continue
			}
			probePrefix(string(runes[:max(6, len(runes)*2/3)]))
			if len(subjectTiers) == 0 && len(runes) >= 12 {
				probePrefix(string(runes[:max(6, len(runes)/2)]))
			}
		}
	}

	scoredHitIDs := make(map[int64]bool, 64)
	subCtx := analyzeSubtitleQuery(parsed)
	primaryOwners := a.getPrimaryTitleOwners(ctx, db)
	loadAndScore := func(ids []int64, allowAuthorFallback bool) ([]SearchHit, float64, error) {
		if len(ids) == 0 {
			return nil, 0, nil
		}
		idArgs := make([]any, len(ids))
		for i, id := range ids {
			idArgs[i] = id
		}
		sRows, err := db.QueryContext(ctx, archiveSubjectSelectInSQL(hasTotalEpisodes, len(idArgs)), idArgs...)
		if err != nil {
			return nil, 0, err
		}
		defer sRows.Close()

		var (
			hits    []SearchHit
			maxConf float64
		)
		primaryKey := ""
		if len(keys) > 0 {
			primaryKey = keys[0]
		}
		for sRows.Next() {
			cand, err := scanSubjectCandidateRowWithOwners(sRows, primaryOwners)
			if err != nil {
				return nil, 0, err
			}
			tier := subjectTiers[cand.ID]
			score, breakdown := scoreCandidateDetailedWithSubCtx(parsed, subCtx, cand, targetIsOneShot)
			if score == 0 && (tier == RecallTierFTS || tier == RecallTierPhonetic || (allowAuthorFallback && tier == RecallTierAuthor)) {
				bestF1 := 0.0
				bestPhonF1 := 0.0
				for _, qk := range keys[:min(2, len(keys))] {
					qkFold := NormalizeMatchKey(normalizeNoToZhi(qk))
					for _, rawTitle := range []string{cand.NameCN, cand.Name} {
						if ck := NormalizeMatchKey(normalizeNoToZhi(rawTitle)); ck != "" {
							bestF1 = max(bestF1, charMultisetF1(qkFold, ck))
						}
					}
					for _, alt := range cand.AlternateTitles {
						for _, part := range SplitSafeAliases(alt.Title) {
							if ck := NormalizeMatchKey(normalizeNoToZhi(part)); ck != "" {
								bestF1 = max(bestF1, charMultisetF1(qkFold, ck))
							}
						}
					}
				}
				if tier == RecallTierPhonetic {
					qLookup := parsed.lookupTitles()
					for _, qt := range qLookup[:min(2, len(qLookup))] {
						for _, rawTitle := range []string{cand.NameCN, cand.Name} {
							if pf := PhoneticSkeletonF1(qt, rawTitle); pf > bestPhonF1 {
								bestPhonF1 = pf
							}
						}
						for _, alt := range cand.AlternateTitles {
							if pf := PhoneticSkeletonF1(qt, alt.Title); pf > bestPhonF1 {
								bestPhonF1 = pf
							}
						}
					}
				}
				authorHit := false
				if len(parsed.Authors) > 0 && len(cand.Authors) > 0 {
					for _, qa := range parsed.Authors {
						qak := NormalizeMatchKey(qa)
						if len([]rune(qak)) < 2 || qak == primaryKey {
							continue
						}
						for _, ca := range cand.Authors {
							if authorsMatch(qa, ca.Name) {
								authorHit = true
								break
							}
						}
						if authorHit {
							break
						}
					}
				}
				if tier == RecallTierFTS && bestF1 >= 0.65 {
					// Fuzzy FTS5 character match (e.g. 1-2 char HK/TW variant).
					// Keep strictly below AutoMatchMinConfidence (0.72) unless Module C's
					// Head B + author/volume evidence confirms it.
					base := 0.36 + 0.28*bestF1
					if authorHit {
						base += 0.06
						breakdown.AuthorDelta = 0.14
					}
					score = round3(min(0.70, base))
					breakdown.TitleScore = round3(bestF1 * 0.72)
					breakdown.Final = score
				} else if tier == RecallTierPhonetic && bestPhonF1 >= 0.65 {
					// Tier 2E coarse phonetic recall (3A, >=4 syllables): keep strictly below
					// AutoMatchMinConfidence (0.72) so legacy callers never blind-bind purely
					// by phonetic overlap while letting MASM-CE v2 + author/volume verify.
					base := 0.34 + 0.24*bestPhonF1
					if authorHit {
						base += 0.08
						breakdown.AuthorDelta = 0.14
					}
					score = round3(min(0.66, base))
					breakdown.TitleScore = round3(max(bestF1*0.65, bestPhonF1*0.58))
					breakdown.Final = score
				} else if allowAuthorFallback && tier == RecallTierAuthor && authorHit {
					// Keep strictly below AutoMatchMinConfidence (0.72) so legacy callers
					// never blind-bind purely by author while letting Head B + volume
					// disambiguation inspect and decide.
					score = round3(min(0.62, 0.36+0.25*bestF1))
					breakdown.AuthorDelta = 0.14
					breakdown.TitleScore = round3(bestF1 * 0.5)
					breakdown.Final = score
				}
			}
			if weakOnlyExtraIDs[cand.ID] && breakdown.AuthorDelta <= 0 && score > 0.58 {
				// Weak split alias fragment (<=2 rune, zero overlap with primary title)
				// must never trigger high-confidence direct binding without author support.
				score = 0.58
				breakdown.Final = score
			}
			cand.Confidence = score
			cand.Breakdown = &breakdown
			if cand.Confidence > 0 {
				if cand.Confidence > maxConf {
					maxConf = cand.Confidence
				}
				scoredHitIDs[cand.ID] = true
				hits = append(hits, SearchHit{Candidate: cand, RecallTier: tier})
			}
		}
		if err := sRows.Err(); err != nil {
			return nil, 0, err
		}
		return hits, maxConf, nil
	}

	initialIDs := make([]int64, 0, len(subjectTiers))
	for id := range subjectTiers {
		initialIDs = append(initialIDs, id)
	}
	hits, maxConf, err := loadAndScore(initialIDs, false)
	if err != nil {
		return nil, err
	}

	hasCompatibleHighConfHit := func(list []SearchHit) bool {
		for _, h := range list {
			if h.Candidate.Confidence >= AutoMatchMinConfidence &&
				h.Candidate.Breakdown != nil &&
				h.Candidate.Breakdown.PlatformDelta >= 0 &&
				h.Candidate.Breakdown.EditionDelta >= 0 &&
				!weakOnlyExtraIDs[h.Candidate.ID] {
				return true
			}
		}
		return false
	}
	hasCompatibleHighConf := hasCompatibleHighConfHit(hits)

	// When Tiers 2A-2B yielded no edition/platform-compatible high-confidence hit
	// (e.g. a 5-rune HK/TW title like "异界笔记本" matching only a stripped alias on
	// "文库版" / "完全收录版"), probe the 1-rune trimmed exact stem (coverage >= 80%)
	// so the standard main edition enters the candidate pool immediately.
	if !hasCompatibleHighConf && len(prefixKeys) > 0 {
		var trimKeys []string
		for _, key := range prefixKeys {
			runes := []rune(key)
			if len(runes) >= 5 {
				trimKeys = appendUniqueText(trimKeys, string(runes[:len(runes)-1]))
			}
		}
		if len(trimKeys) > 0 {
			var trimIDs []int64
			trimArgs := make([]any, len(trimKeys))
			for i, k := range trimKeys {
				trimArgs[i] = k
			}
			if tRows, tErr := db.QueryContext(ctx,
				database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key IN (?...) LIMIT 60`, len(trimKeys)), trimArgs...); tErr == nil {
				defer tRows.Close()
				for tRows.Next() {
					var id int64
					if tRows.Scan(&id) == nil && id > 0 {
						if _, exists := subjectTiers[id]; !exists {
							subjectTiers[id] = RecallTierPrefix
							trimIDs = append(trimIDs, id)
						}
					}
				}
				_ = tRows.Err()
				_ = tRows.Close()
			}
			if ftsDB != nil {
				if etRows, eErr := ftsDB.QueryContext(ctx,
					database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key IN (?...) AND is_weak=0 LIMIT 40`, len(trimKeys)), trimArgs...); eErr == nil {
					defer etRows.Close()
					for etRows.Next() {
						var id int64
						if etRows.Scan(&id) == nil && id > 0 {
							if _, exists := subjectTiers[id]; !exists {
								subjectTiers[id] = RecallTierPrefix
								trimIDs = append(trimIDs, id)
							}
						}
					}
					_ = etRows.Err()
					_ = etRows.Close()
				}
			}
			if len(trimIDs) > 0 {
				trimHits, trimMax, tErr := loadAndScore(trimIDs, false)
				if tErr == nil {
					hits = append(hits, trimHits...)
					if trimMax > maxConf {
						maxConf = trimMax
					}
					if !hasCompatibleHighConf {
						hasCompatibleHighConf = hasCompatibleHighConfHit(trimHits)
					}
				}
			}
		}

		// When a long compound/spin-off title (>= 10 runes) already had initial Tier 2A/2B
		// hits (so the len(subjectTiers)==0 shortened probe above was skipped) yet none was a
		// compatible high-confidence hit (e.g. blocked parent work), probe a bounded 2/3 prefix
		// on the primary title key so spin-offs with trailing transliteration differences enter hits.
		if !hasCompatibleHighConf && len(initialIDs) > 0 {
			var shortPrefixIDs []int64
			for _, key := range prefixKeys[:min(1, len(prefixKeys))] {
				runes := []rune(key)
				if len(runes) < 10 {
					continue
				}
				pref := string(runes[:max(6, len(runes)*2/3)])
				func() {
					pRows, pErr := db.QueryContext(ctx,
						`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key>=? AND term_key<? LIMIT 30`,
						pref, pref+"\uffff")
					if pErr != nil {
						return
					}
					defer pRows.Close()
					for pRows.Next() {
						var id int64
						if pRows.Scan(&id) == nil && id > 0 {
							if _, exists := subjectTiers[id]; !exists {
								subjectTiers[id] = RecallTierPrefix
								shortPrefixIDs = append(shortPrefixIDs, id)
							}
						}
					}
					_ = pRows.Err()
				}()
			}
			if len(shortPrefixIDs) > 0 {
				spHits, spMax, spErr := loadAndScore(shortPrefixIDs, false)
				if spErr == nil {
					hits = append(hits, spHits...)
					if spMax > maxConf {
						maxConf = spMax
					}
					if !hasCompatibleHighConf {
						hasCompatibleHighConf = hasCompatibleHighConfHit(spHits)
					}
				}
			}
		}
	}

	// Tier 2C: Companion FTS5 single-character BM25 recall when Tiers 2A-2B produced
	// no edition/platform-compatible high-confidence match yet.
	if ftsDB != nil && len(keys) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) {
		var newFTSIDs []int64
		for _, id := range queryCompanionFTS(ctx, ftsDB, parsed, 20) {
			if _, exists := subjectTiers[id]; !exists {
				subjectTiers[id] = RecallTierFTS
				newFTSIDs = append(newFTSIDs, id)
			}
		}
		if len(newFTSIDs) > 0 {
			ftsHits, ftsMax, fErr := loadAndScore(newFTSIDs, false)
			if fErr == nil {
				hits = append(hits, ftsHits...)
				if ftsMax > maxConf {
					maxConf = ftsMax
				}
				if !hasCompatibleHighConf {
					hasCompatibleHighConf = hasCompatibleHighConfHit(ftsHits)
				}
			}
		}
	}

	// Tier 2D: Author-anchored fallback via bgm_author_works when clear author hints exist
	// and Tiers 2A-2C produced no edition/platform-compatible high-confidence match.
	if ftsDB != nil && len(parsed.Authors) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) {
		primaryKey := ""
		if len(keys) > 0 {
			primaryKey = keys[0]
		}
		var newAuthorIDs []int64
		for _, id := range queryCompanionAuthors(ctx, ftsDB, parsed, primaryKey, 120) {
			if _, exists := subjectTiers[id]; !exists || (subCtx.subHanKey != "" && !scoredHitIDs[id]) {
				subjectTiers[id] = RecallTierAuthor
				newAuthorIDs = append(newAuthorIDs, id)
			}
		}
		if len(newAuthorIDs) > 0 {
			extraHits, aMax, aErr := loadAndScore(newAuthorIDs, true)
			if aErr == nil {
				hits = append(hits, extraHits...)
				if aMax > maxConf {
					maxConf = aMax
				}
				if !hasCompatibleHighConf {
					hasCompatibleHighConf = hasCompatibleHighConfHit(extraHits)
				}
			}
		}
	}

	// Tier 2E: Coarse phonetic syllable-bigram recall via bgm_phonetic_fts (3A boundary:
	// strictly >=4 syllables; triggered only when Tiers 2A-2D found no compatible high-conf hit).
	if ftsDB != nil && len(keys) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) {
		var newPhonIDs []int64
		for _, id := range queryCompanionPhonetic(ctx, ftsDB, parsed, 16) {
			if _, exists := subjectTiers[id]; !exists {
				subjectTiers[id] = RecallTierPhonetic
				newPhonIDs = append(newPhonIDs, id)
			}
		}
		if len(newPhonIDs) > 0 {
			phonHits, _, pErr := loadAndScore(newPhonIDs, false)
			if pErr == nil {
				hits = append(hits, phonHits...)
			}
		}
	}

	if len(hits) == 0 {
		return nil, nil
	}
	exactQuery := parsed.Raw
	if len(parsed.Candidates) > 0 {
		exactQuery = parsed.Candidates[0]
	}
	sortSearchHits(hits, exactQuery, targetIsOneShot)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (a *ArchiveIndex) SubjectByID(ctx context.Context, subjectID int64) (SubjectCandidate, bool, error) {
	if a == nil {
		return SubjectCandidate{}, false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db, hasTotalEpisodes := a.db, a.hasTotalEpisodesCol
	a.mu.RUnlock()
	if db == nil {
		return SubjectCandidate{}, false, nil
	}
	primaryOwners := a.getPrimaryTitleOwners(ctx, db)
	row := db.QueryRowContext(ctx, archiveSubjectSelectByIDSQL(hasTotalEpisodes), subjectID)
	cand, err := scanSubjectCandidateRowWithOwners(row, primaryOwners)
	if errors.Is(err, sql.ErrNoRows) {
		return SubjectCandidate{}, false, nil
	}
	if err != nil {
		return SubjectCandidate{}, false, err
	}
	cand.Confidence = 1.0
	return cand, true, nil
}

// SummaryByID performs a fast primary-key lookup of a subject's summary from the local archive index.
func (a *ArchiveIndex) SummaryByID(ctx context.Context, subjectID int64) (string, bool, error) {
	if a == nil || subjectID <= 0 {
		return "", false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return "", false, nil
	}
	var summary string
	err := db.QueryRowContext(ctx, `SELECT summary FROM bgm_subjects WHERE id=?`, subjectID).Scan(&summary)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return "", false, nil
	}
	return summary, true, nil
}

// Tankobons returns linked tankobon single-volume subjects for parentSubjectID from the local archive DB.
// On older archive databases lacking bgm_subject_relations, it gracefully returns (nil, false, nil).
func (a *ArchiveIndex) Tankobons(ctx context.Context, parentSubjectID int64) ([]TankobonSubject, bool, error) {
	if a == nil || parentSubjectID <= 0 {
		return nil, false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	hasRel := a.hasRelationsTable
	hasISBN := a.hasISBNCol
	a.mu.RUnlock()
	if db == nil || !hasRel {
		return nil, false, nil
	}

	items, err := loadArchiveTankobonsBatch(ctx, db, hasISBN, []int64{parentSubjectID})
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column") {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := items[parentSubjectID]
	return out, len(out) > 0, nil
}

func (a *ArchiveIndex) loadSubjectsBatchForSync(ctx context.Context, expectedDumpSig string, ids []int64) (map[int64]SubjectCandidate, error) {
	if a == nil || len(ids) == 0 {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db, hasTotalEpisodes, closed := a.db, a.hasTotalEpisodesCol, a.closed
	curSig := seriesBackfillSignature(a.status)
	a.mu.RUnlock()
	if closed || db == nil || (expectedDumpSig != "" && curSig != expectedDumpSig) {
		return nil, errors.New("Bangumi archive changed during offline metadata sync")
	}
	primaryOwners := a.getPrimaryTitleOwners(ctx, db)
	return loadArchiveSubjectsBatch(ctx, db, hasTotalEpisodes, ids, primaryOwners)
}

func (a *ArchiveIndex) matchesTankobonSyncLocked(expectedEpoch uint64, expectedSig string) bool {
	if a.closed || a.db == nil || a.archiveEpoch != expectedEpoch {
		return false
	}
	if expectedSig != "" && tankobonBackfillSignature(a.status) != expectedSig {
		return false
	}
	return true
}

func (a *ArchiveIndex) matchesTankobonSync(expectedEpoch uint64, expectedSig string) bool {
	if a == nil {
		return false
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.matchesTankobonSyncLocked(expectedEpoch, expectedSig)
}

func (a *ArchiveIndex) loadBookRelationsBatchForSync(ctx context.Context, expectedEpoch uint64, expectedSig string, parents []int64, automatic bool) (map[int64]SeriesBookRelations, error) {
	if a == nil || len(parents) == 0 {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	if !a.matchesTankobonSyncLocked(expectedEpoch, expectedSig) {
		a.mu.RUnlock()
		return nil, errors.New("Bangumi archive changed during tankobon backfill")
	}
	db, hasISBN := a.db, a.hasISBNCol
	a.mu.RUnlock()
	return loadArchiveBookRelations(ctx, db, hasISBN, parents, automatic)
}

func (a *ArchiveIndex) loadBookSubjectsBatchForSync(ctx context.Context, expectedEpoch uint64, expectedSig string, ids []int64) (map[int64]TankobonSubject, error) {
	if a == nil || len(ids) == 0 {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	if !a.matchesTankobonSyncLocked(expectedEpoch, expectedSig) {
		a.mu.RUnlock()
		return nil, errors.New("Bangumi archive changed during tankobon backfill")
	}
	db, hasISBN := a.db, a.hasISBNCol
	a.mu.RUnlock()
	return loadArchiveBookSubjects(ctx, db, hasISBN, ids)
}

func loadArchiveTankobonsBatch(ctx context.Context, db *sql.DB, hasISBN bool, parents []int64) (map[int64][]TankobonSubject, error) {
	return loadArchiveRelatedRows(ctx, db, hasISBN, parents, []int{relationTypeTankobon})
}

const archiveSubjectBaseColumns = `id,platform,is_series,coalesce(is_nsfw,0),name,name_cn,summary,publisher,status,release_date,
 total_volumes,score,rank,genres_json,tags_json,authors_json,aliases_json`

func archiveSubjectSelectByIDSQL(hasTotalEpisodes bool) string {
	if hasTotalEpisodes {
		return "SELECT " + archiveSubjectBaseColumns + ",total_episodes FROM bgm_subjects WHERE id=?"
	}
	return "SELECT " + archiveSubjectBaseColumns + ",NULL FROM bgm_subjects WHERE id=?"
}

func archiveSubjectSelectInSQL(hasTotalEpisodes bool, count int) string {
	if hasTotalEpisodes {
		return database.ExpandInPlaceholders("SELECT "+archiveSubjectBaseColumns+",total_episodes FROM bgm_subjects WHERE id IN (?...)", count)
	}
	return database.ExpandInPlaceholders("SELECT "+archiveSubjectBaseColumns+",NULL FROM bgm_subjects WHERE id IN (?...)", count)
}

// loadPrimaryTitleOwners scans bgm_terms WHERE is_primary = 1 into an immutable map of
// normalized primary title key -> sole owner subject_id (or -1 when >= 2 subjects share
// the exact same primary key). Used by both companion FTS building and query-time
// candidate scanning so 1B cross-lingual aliases never collide with another book's
// primary title.
func loadPrimaryTitleOwners(ctx context.Context, db *sql.DB) (map[string]int64, error) {
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT term_key, subject_id FROM bgm_terms WHERE is_primary = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owners := make(map[string]int64, 200000)
	for rows.Next() {
		var tk string
		var sid int64
		if rows.Scan(&tk, &sid) == nil && tk != "" {
			if prev, exists := owners[tk]; !exists {
				owners[tk] = sid
			} else if prev != sid {
				owners[tk] = -1
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return owners, nil
}

func (a *ArchiveIndex) getPrimaryTitleOwners(ctx context.Context, db *sql.DB) map[string]int64 {
	if a == nil || db == nil {
		return nil
	}
	crossDict := DefaultCrossLingualDict()
	if crossDict == nil || crossDict.Len() == 0 {
		return nil
	}
	a.mu.RLock()
	if a.db == db && a.primaryTitleOwnersLoaded {
		owners := a.primaryTitleOwners
		a.mu.RUnlock()
		return owners
	}
	a.mu.RUnlock()

	owners, err := loadPrimaryTitleOwners(ctx, db)
	if err != nil {
		return nil
	}
	a.mu.Lock()
	if a.db == db {
		if a.primaryTitleOwnersLoaded {
			owners = a.primaryTitleOwners
		} else {
			a.primaryTitleOwners = owners
			a.primaryTitleOwnersLoaded = true
		}
	}
	a.mu.Unlock()
	return owners
}

func scanSubjectCandidateRow(scanner interface{ Scan(...any) error }) (SubjectCandidate, error) {
	return scanSubjectCandidateRowWithOwners(scanner, nil)
}

func scanSubjectCandidateRowWithOwners(scanner interface{ Scan(...any) error }, primaryTitleOwners map[string]int64) (SubjectCandidate, error) {
	var (
		c                          SubjectCandidate
		isSeries                   int
		isNSFW                     int
		totalVols, totalEpisodes   sql.NullInt64
		score                      sql.NullFloat64
		genresJSON, tagsJSON       string
		authorsJSON, altTitlesJSON string
	)
	if err := scanner.Scan(
		&c.ID, &c.Platform, &isSeries, &isNSFW, &c.Name, &c.NameCN, &c.Summary,
		&c.Publisher, &c.Status, &c.ReleaseDate, &totalVols, &score, &c.Rank,
		&genresJSON, &tagsJSON, &authorsJSON, &altTitlesJSON, &totalEpisodes,
	); err != nil {
		return SubjectCandidate{}, err
	}
	c.PlatformLabel = PlatformName(c.Platform)
	c.IsSeries = isSeries != 0
	c.NSFW = isNSFW != 0
	c.CoverURL = CoverEndpointURL(c.ID)
	if totalVols.Valid && totalVols.Int64 > 0 {
		v := int(totalVols.Int64)
		c.TotalVolumes = &v
	}
	if totalEpisodes.Valid && totalEpisodes.Int64 > 0 {
		v := int(totalEpisodes.Int64)
		c.TotalEpisodes = &v
	}
	if score.Valid && score.Float64 > 0 {
		v := score.Float64
		c.Score = &v
	}
	_ = json.Unmarshal([]byte(genresJSON), &c.Genres)
	_ = json.Unmarshal([]byte(tagsJSON), &c.Tags)
	_ = json.Unmarshal([]byte(authorsJSON), &c.Authors)
	extraDictAliases, extraDictPubs := DefaultCrossLingualDict().Lookup(c.ID)
	if len(extraDictPubs) > 0 {
		c.Publisher = mergePublisherStrings(c.Publisher, extraDictPubs)
	}
	var rawAlts []database.AlternateTitle
	_ = json.Unmarshal([]byte(altTitlesJSON), &rawAlts)
	if len(rawAlts) > 0 || len(extraDictAliases) > 0 {
		authorPubKeys := buildSubjectAuthorPubKeys(c.Authors, c.Publisher)
		expanded := make([]database.AlternateTitle, 0, len(rawAlts)+len(extraDictAliases))
		seenAlt := make(map[string]bool, len(rawAlts)+len(extraDictAliases))
		seenAltKey := make(map[string]bool, len(rawAlts)+len(extraDictAliases))
		splitKeys := make(map[string]bool)
		intactKeys := make(map[string]bool)
		weakKeys := make(map[string]bool)
		strongKeys := make(map[string]bool)
		for _, alt := range rawAlts {
			rawTitle := strings.TrimSpace(alt.Title)
			parts := SplitSafeAliases(rawTitle)
			if len(parts) == 0 {
				parts = []string{rawTitle}
			}
			isSplit := len(parts) > 1
			// Preserve intact sentence-style aliases containing Japanese/Chinese enumeration
			// comma "、" (e.g. "勇者大人、洗澡水温合适吗？") alongside split parts so exact
			// lookup and Head B never lose the original unsplit alias.
			if isSplit && strings.Contains(rawTitle, "、") && !seenAlt[rawTitle] {
				if rk := NormalizeMatchKey(rawTitle); rk != "" && !authorPubKeys[rk] {
					intactKeys[rk] = true
					strongKeys[rk] = true
					seenAltKey[rk] = true
					seenAlt[rawTitle] = true
					expanded = append(expanded, database.AlternateTitle{Label: alt.Label, Title: rawTitle})
				}
			}
			for _, part := range parts {
				if part == "" {
					continue
				}
				k := NormalizeMatchKey(part)
				if isSplit && k != "" && authorPubKeys[k] {
					// Discard glued-alias fragment colliding with this subject's own author/publisher
					// (e.g. "StudioAlpha/奇迹.轨迹" -> drop fake title "StudioAlpha", keep "奇迹.轨迹").
					continue
				}
				if k != "" {
					if isSplit {
						splitKeys[k] = true
						if isWeakSplitAliasFragment(part, c.NameCN, c.Name) {
							weakKeys[k] = true
						} else {
							strongKeys[k] = true
						}
					} else {
						intactKeys[k] = true
						strongKeys[k] = true
					}
					seenAltKey[k] = true
				}
				if seenAlt[part] {
					continue
				}
				seenAlt[part] = true
				expanded = append(expanded, database.AlternateTitle{Label: alt.Label, Title: part})
			}
		}
		for _, da := range extraDictAliases {
			da = strings.TrimSpace(da)
			if da == "" {
				continue
			}
			k := NormalizeMatchKey(da)
			if len([]rune(k)) < 2 || authorPubKeys[k] {
				continue
			}
			if owner, exists := primaryTitleOwners[k]; exists && owner != c.ID {
				continue
			}
			intactKeys[k] = true
			strongKeys[k] = true
			if seenAlt[da] || seenAltKey[k] {
				continue
			}
			seenAlt[da] = true
			seenAltKey[k] = true
			expanded = append(expanded, database.AlternateTitle{Label: "权威异译", Title: da})
		}
		c.AlternateTitles = expanded
		for k := range splitKeys {
			if !intactKeys[k] {
				c.splitAliasKeys = append(c.splitAliasKeys, k)
			}
		}
		for k := range weakKeys {
			if !strongKeys[k] {
				c.weakSplitAliasKeys = append(c.weakSplitAliasKeys, k)
			}
		}
	}
	return c, nil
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
