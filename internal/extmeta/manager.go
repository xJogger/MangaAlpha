package extmeta

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"golang.org/x/sync/singleflight"
)

var (
	ErrInvalidConfig  = errors.New("invalid metadata configuration")
	ErrBusy           = errors.New("metadata task already running")
	ErrUnavailable    = errors.New("metadata source is unavailable")
	ErrRemoteMetadata = errors.New("could not fetch metadata repository manifest")
)

type ManagerOptions struct {
	ProxyURLProvider     func(context.Context) string
	ImportedCoversDir    string
	SeriesThumbsDir      string
	OrigSeriesThumbsDir  string
	BookThumbsDir        string
	OrigBookThumbsDir    string
	BookCoversDir        string
	BangumiCoversDir     string
	BangumiOrigCoversDir string
	LegacyBgmCoversDir   string
	// HTTPClient, when supplied, replaces the default SSRF-protected client.
	HTTPClient *http.Client
}

type Manager struct {
	store          *database.Store
	bangumi        *bangumi.Service
	covers         *CoverService
	dataDir        string
	root           string
	importedCovers string
	importedMu     sync.Mutex
	logger         *slog.Logger
	opts           ManagerOptions

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	stop   sync.Once

	mu                        sync.RWMutex
	closed                    bool
	scheduler                 bool
	galleryWorker             bool
	galleryWake               chan struct{}
	galleryRefreshRequested   bool
	activeTitleRefresh        map[string]bool
	activeAuthorRefresh       map[string]bool
	activeSync                map[string]bool
	sourceSyncWork            map[string]sourceSyncWork
	syncs                     []SyncRun
	scrapes                   []ScrapeRun
	scrapeCancel              context.CancelFunc
	scrapeFlush               chan struct{}
	ingestWorker              bool
	ingestWake                chan struct{}
	ingestDebounce            time.Duration
	ingestImmediate           bool
	pendingIngestSeries       map[string]struct{}
	ingestCancel              context.CancelFunc
	ingestDone                chan struct{}
	ingestHookForTest         func(context.Context, string)
	online                    OnlineStatus
	nextOnline                time.Time
	sidecars                  map[string]*SidecarStore
	patching                  map[string]chan struct{}
	startupRebuildDone        chan struct{}
	patchPhase2HookForTest    func(context.Context, string)
	dictionaries              map[string]*TagDictionary
	mappings                  map[string][]MappingRecord
	mappingIndex              *MappingIndex
	fallbackCovers            map[string]fallbackCoverLookup
	fallbackEpoch             uint64
	fallbackFlight            singleflight.Group
	exportInProgress          atomic.Bool
	exportHookForTest         func(context.Context)
	mangaBakaManifestOverride string
}

func NewManager(store *database.Store, bgm *bangumi.Service, covers *CoverService, dataDir string, logger *slog.Logger, opts ManagerOptions) (*Manager, error) {
	root := filepath.Join(dataDir, "extmeta")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if opts.ImportedCoversDir == "" {
		opts.ImportedCoversDir = filepath.Join(dataDir, "imported-covers")
	}
	if opts.SeriesThumbsDir == "" {
		opts.SeriesThumbsDir = filepath.Join(dataDir, "thumbnails", "series")
	}
	thumbBase := filepath.Dir(opts.SeriesThumbsDir)
	if opts.OrigSeriesThumbsDir == "" {
		opts.OrigSeriesThumbsDir = filepath.Join(thumbBase, "originals", "series")
	}
	if opts.BookThumbsDir == "" {
		opts.BookThumbsDir = filepath.Join(dataDir, "book-thumbnails")
	}
	if opts.OrigBookThumbsDir == "" {
		opts.OrigBookThumbsDir = filepath.Join(thumbBase, "originals", "books")
	}
	if opts.BookCoversDir == "" {
		opts.BookCoversDir = filepath.Join(dataDir, "book-covers")
	}
	if opts.BangumiCoversDir == "" {
		opts.BangumiCoversDir = filepath.Join(thumbBase, "bangumi")
	}
	if opts.BangumiOrigCoversDir == "" {
		opts.BangumiOrigCoversDir = filepath.Join(opts.BangumiCoversDir, "originals")
	}
	if opts.LegacyBgmCoversDir == "" {
		opts.LegacyBgmCoversDir = filepath.Join(dataDir, "bangumi")
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		store: store, bangumi: bgm, covers: covers, dataDir: dataDir, root: root, importedCovers: opts.ImportedCoversDir, logger: logger, opts: opts,
		ctx: ctx, cancel: cancel, activeSync: make(map[string]bool), sourceSyncWork: make(map[string]sourceSyncWork),
		sidecars: make(map[string]*SidecarStore), patching: make(map[string]chan struct{}), dictionaries: make(map[string]*TagDictionary),
		mappings:            make(map[string][]MappingRecord),
		galleryWake:         make(chan struct{}, 1),
		activeTitleRefresh:  make(map[string]bool),
		activeAuthorRefresh: make(map[string]bool),
		ingestWake:          make(chan struct{}, 1),
		ingestDebounce:      defaultIngestScrapeDebounce,
		pendingIngestSeries: make(map[string]struct{}),
	}
	if err := m.recoverSourcePublications(ctx); err != nil {
		cancel()
		return nil, err
	}
	sources, err := store.ListMetadataSources(ctx, "")
	if err != nil {
		cancel()
		return nil, err
	}
	var indexesToRebuild []string
	for _, source := range sources {
		if source.Ready {
			if err := m.loadSource(source); err != nil {
				if m.canRecoverMissingIndex(source) {
					indexesToRebuild = append(indexesToRebuild, source.ID)
					continue
				}
				ready := false
				msg := "metadata artifacts need to be synchronized"
				_, _ = store.UpdateMetadataSourceSyncState(ctx, source.ID, database.MetadataSourceSyncState{Ready: &ready, LastError: &msg})
			} else if sidecar := m.sidecars[source.ID]; needsSidecarIndexUpgrade(sidecar) {
				indexesToRebuild = append(indexesToRebuild, source.ID)
			}
		}
	}
	m.rebuildMappings(sources)
	if bgm != nil {
		bgm.SetMetadataArchiveClient(func(ctx context.Context) *http.Client { return m.client(ctx, 3*time.Hour) })
	}
	if len(indexesToRebuild) > 0 {
		done := make(chan struct{})
		m.startupRebuildDone = done
		m.wg.Go(func() {
			defer close(done)
			m.rebuildSourceIndexes(indexesToRebuild)
		})
	}
	return m, nil
}

// HasPendingStartupUpgrade reports whether local sidecar index rebuilds or
// surgical CJK/Komga upgrades scheduled during NewManager are still in progress.
// Routine online metadata source syncs never trigger this.
func (m *Manager) HasPendingStartupUpgrade() bool {
	if m == nil || m.startupRebuildDone == nil {
		return false
	}
	select {
	case <-m.startupRebuildDone:
		return false
	default:
		return true
	}
}

// WaitStartupUpgrade waits until startup local sidecar upgrades complete
// (or ctx is canceled). Returns nil immediately if none were scheduled.
func (m *Manager) WaitStartupUpgrade(ctx context.Context) error {
	if m == nil || m.startupRebuildDone == nil {
		return nil
	}
	select {
	case <-m.startupRebuildDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) client(ctx context.Context, timeout time.Duration) *http.Client {
	if m.opts.HTTPClient != nil {
		return m.opts.HTTPClient
	}
	return NewSafeHTTPClient(m.proxyURL(ctx), timeout)
}

func (m *Manager) proxyURL(ctx context.Context) string {
	if m.opts.ProxyURLProvider != nil {
		return m.opts.ProxyURLProvider(ctx)
	}
	return ""
}

func (m *Manager) Close() {
	m.stop.Do(func() {
		m.mu.Lock()
		m.closed = true
		m.cancel()
		m.mu.Unlock()
		m.wg.Wait()
		m.mu.Lock()
		defer m.mu.Unlock()
		for id, sidecar := range m.sidecars {
			_ = sidecar.Close()
			delete(m.sidecars, id)
		}
		if m.covers != nil {
			m.covers.CloseIdleConnections()
		}
	})
}

func (m *Manager) SubscribeRepo(ctx context.Context, rawURL string) (database.MetadataRepo, error) {
	return m.fetchRepo(ctx, database.MetadataRepo{URL: strings.TrimSpace(rawURL), Enabled: true})
}

func (m *Manager) RefreshRepo(ctx context.Context, repoID string) (database.MetadataRepo, error) {
	repo, err := m.store.GetMetadataRepo(ctx, repoID)
	if err != nil {
		return repo, err
	}
	return m.fetchRepo(ctx, repo)
}

func (m *Manager) fetchRepo(ctx context.Context, repo database.MetadataRepo) (result database.MetadataRepo, err error) {
	started := time.Now()
	action := "subscribe"
	if repo.ID != "" {
		action = "refresh"
	}
	defer func() {
		level, proxy := diagnostics.LevelInfo, ""
		if err != nil {
			level, proxy = diagnostics.LevelWarn, m.proxyURL(ctx)
		}
		event := metadataDiagnostic("extmeta_repo", action, level, err, proxy)
		event.DurationMs = time.Since(started).Milliseconds()
		if err != nil && m.logger != nil {
			m.logger.Warn("metadata repository operation failed", "action", action, "code", event.Code, "error", event.Detail)
		}
		diagnostics.Default().Record(event)
	}()

	u, err := validateHTTPURL(repo.URL)
	if err != nil || u.User != nil {
		return repo, ErrInvalidConfig
	}
	client := m.client(ctx, 30*time.Second)
	defer client.CloseIdleConnections()
	manifest, err := FetchRepoManifest(ctx, client, repo.URL)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
			errors.Is(err, ErrSSRFBlocked), errors.Is(err, ErrInvalidProxyURL), errors.Is(err, ErrInvalidManifest):
			return repo, err
		default:
			return repo, fmt.Errorf("%w: %w", ErrRemoteMetadata, err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return repo, ErrUnavailable
	}
	if repo.ID != "" {
		repo, err = m.store.GetMetadataRepo(ctx, repo.ID)
		if err != nil {
			return repo, err
		}
	} else {
		repos, err := m.store.ListMetadataRepos(ctx)
		if err != nil {
			return repo, err
		}
		for _, existing := range repos {
			if existing.URL == repo.URL {
				repo = existing
				break
			}
		}
	}
	sources, err := m.store.ListMetadataSources(ctx, "")
	if err != nil {
		return repo, err
	}
	existing := make(map[string]database.MetadataSource)
	for _, src := range sources {
		if repo.ID != "" && src.RepoID == repo.ID {
			if m.activeSync[src.ID] {
				return repo, ErrBusy
			}
			existing[src.SourceKey] = src
		}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return repo, err
	}
	repo.Name, repo.Description, repo.Homepage = manifest.Name, manifest.Description, manifest.Homepage
	var oldManifest RepoManifest
	_ = json.Unmarshal([]byte(repo.RawJSON), &oldManifest)
	oldDownloads := make(map[string]string, len(oldManifest.Sources))
	for _, item := range oldManifest.Sources {
		oldDownloads[item.ID] = item.DownloadURL
	}
	repo.SchemaVersion, repo.RepoVersion, repo.RawJSON = manifest.Schema, firstNonEmpty(manifest.Version, manifest.UpdatedAt), string(raw)
	repo.LastSyncedAt, repo.LastError = timestamp(), ""
	updates := buildRepoSourceUpdates(repo.ID, manifest, existing, oldDownloads)
	saved, err := m.store.UpsertMetadataRepoWithSources(ctx, repo, updates)
	if err == nil {
		m.invalidateFallbackCoverCacheLocked()
	}
	return saved, err
}

func buildRepoSourceUpdates(
	repoID string,
	manifest *RepoManifest,
	existing map[string]database.MetadataSource,
	oldDownloads map[string]string,
) []database.MetadataRepoSourceUpdate {
	// Declare dictionaries first so manifest-local dictionary keys can be resolved to DB IDs.
	ordered := slices.Clone(manifest.Sources)
	slices.SortStableFunc(ordered, func(a, b RepoSource) int {
		if a.Kind == KindTagDictionary && b.Kind != KindTagDictionary {
			return -1
		}
		if b.Kind == KindTagDictionary && a.Kind != KindTagDictionary {
			return 1
		}
		return 0
	})
	bundled := manifest.bundledTagDictionaries()
	updates := make([]database.MetadataRepoSourceUpdate, 0, len(ordered))
	for _, item := range ordered {
		upd, ok := buildRepoSourceUpdateItem(repoID, item, existing, oldDownloads, bundled)
		if ok {
			updates = append(updates, upd)
		}
	}
	return updates
}

func buildRepoSourceUpdateItem(
	repoID string,
	item RepoSource,
	existing map[string]database.MetadataSource,
	oldDownloads map[string]string,
	bundled map[string]bool,
) (database.MetadataRepoSourceUpdate, bool) {
	src, found := existing[item.ID]
	var dictionaryKey string
	if !found {
		src = database.MetadataSource{RepoID: repoID, SourceKey: item.ID, Enabled: item.Default}
		src.AutoUpdate = firstNonEmpty(string(item.AutoUpdateDefault), "manual")
	}
	if src.TagDictSourceID == "" && (src.TagDisplayMode != string(ModeRaw) || item.Schema == SchemaGalleryV1) {
		dictionaryKey = item.DefaultTagDictID
	}
	if !found && bundled[item.ID] && item.AutoUpdateDefault == "" {
		src.AutoUpdate = "weekly"
	}
	// A changed kind would give the same ID incompatible on-disk artifacts and bindings.
	if found && src.Kind != item.Kind {
		return database.MetadataRepoSourceUpdate{}, false
	}
	src.Kind, src.Name, src.Description = item.Kind, item.Name, item.Description
	src.ManifestURL, src.ReleaseAPIURL, src.AssetName = item.ManifestURL, item.ReleaseAPIURL, item.AssetName
	if !found || src.DownloadURL == "" || oldDownloads[item.ID] == src.DownloadURL {
		src.DownloadURL = item.DownloadURL
	}
	if !found || !src.Ready {
		src.SchemaType = item.Schema
	}
	if item.ImportCovers != nil {
		if !found || !*item.ImportCovers {
			src.ImportCovers = *item.ImportCovers
			src.ImportCoversAuto = false
		}
	} else if !found && src.Kind == KindOfflineSQLite && item.Schema == SchemaMangaBakaV2 {
		src.ImportCovers = true
		src.ImportCoversAuto = false
	}
	if !found && item.Schema == SchemaMangaBakaV2 && src.TitleMode == "" {
		src.TitleMode = MangaBakaTitlePrefEnOfficial
	}
	src.Compression, src.NSFWRule = item.Compression, item.NSFWRule
	return database.MetadataRepoSourceUpdate{Source: src, TagDictionaryKey: dictionaryKey}, true
}

func validateSource(src database.MetadataSource, local bool) error {
	if !isValidSourceKind(src.Kind) || strings.TrimSpace(src.Name) == "" {
		return ErrInvalidConfig
	}
	switch strings.ToLower(strings.TrimSpace(src.AutoUpdate)) {
	case "", "manual", "weekly", "monthly":
	default:
		return ErrInvalidConfig
	}
	switch strings.ToLower(strings.TrimSpace(src.TagDisplayMode)) {
	case "", "zh", "bilingual", "raw":
	default:
		return ErrInvalidConfig
	}
	if err := validateSourceTitleMode(src.SchemaType, src.TitleMode); err != nil {
		return err
	}
	if err := validateSourceURLs(src); err != nil {
		return err
	}
	if local && src.LocalPath != "" {
		if src.Kind != KindOfflineSQLite {
			return ErrInvalidConfig
		}
		_, err := checkedLocalFile(src.LocalPath)
		return err
	}
	return nil
}

func validateSourceTitleMode(schemaType, titleMode string) error {
	mode := strings.ToLower(strings.TrimSpace(titleMode))
	schema := strings.ToLower(strings.TrimSpace(schemaType))
	if schema == "" || schema == "auto" {
		switch mode {
		case "", "zh_clean", "jpn_raw", "en_raw",
			MangaBakaTitlePrefEnOfficial, MangaBakaTitlePrefRomaji, MangaBakaTitlePrefNative:
			return nil
		default:
			return ErrInvalidConfig
		}
	}
	if schema == SchemaMangaBakaV2 {
		switch mode {
		case "", MangaBakaTitlePrefEnOfficial, MangaBakaTitlePrefRomaji, MangaBakaTitlePrefNative:
			return nil
		default:
			return ErrInvalidConfig
		}
	}
	switch mode {
	case "", "zh_clean", "jpn_raw", "en_raw":
		return nil
	default:
		return ErrInvalidConfig
	}
}

func normalizeResolvedSourceTitleMode(prevSchema, resolvedSchema, titleMode string) string {
	resolved := strings.ToLower(strings.TrimSpace(resolvedSchema))
	mode := strings.ToLower(strings.TrimSpace(titleMode))
	if resolved == SchemaMangaBakaV2 {
		switch mode {
		case MangaBakaTitlePrefEnOfficial, MangaBakaTitlePrefRomaji, MangaBakaTitlePrefNative:
			return mode
		}
		prev := strings.ToLower(strings.TrimSpace(prevSchema))
		if prev == "" || prev == "auto" || mode == "" || mode == "zh_clean" || mode == "jpn_raw" || mode == "en_raw" {
			return MangaBakaTitlePrefEnOfficial
		}
		return titleMode
	}
	switch mode {
	case MangaBakaTitlePrefEnOfficial, MangaBakaTitlePrefRomaji, MangaBakaTitlePrefNative:
		if resolved == SchemaGalleryV1 {
			return "zh_clean"
		}
		return ""
	default:
		return titleMode
	}
}

func validateSourceURLs(src database.MetadataSource) error {
	mirrorDisallowed := isMirrorDisallowedSchema(src.SchemaType)
	for _, raw := range []string{src.DownloadURL, src.ReleaseAPIURL, src.OnlineAPIURL, src.ManifestURL} {
		if raw == "" {
			continue
		}
		if raw == src.ManifestURL && src.Kind == KindBangumiArchive &&
			(raw == bangumi.ArchiveSourceZH || raw == bangumi.ArchiveSourceOfficial) {
			continue
		}
		if u, err := validateHTTPURL(raw); err != nil || u.User != nil {
			return ErrInvalidConfig
		}
		if mirrorDisallowed && isBlockedMetadataMirrorURL(raw) {
			return ErrInvalidConfig
		}
	}
	return nil
}

func checkedLocalFile(path string) (os.FileInfo, error) {
	if !filepath.IsAbs(path) || slices.Contains(strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }), "..") {
		return nil, ErrInvalidConfig
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(resolved) != filepath.Clean(path) {
		return nil, ErrInvalidConfig
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrInvalidConfig
	}
	return info, nil
}

const walWarningMessage = "检测到同目录存在非空 -wal 日志，可能缺少最新数据。请先停止 Komga 或在 Komga 端执行 WAL Checkpoint，再复制或同步。"

// SourceView enriches a MetadataSource record with resolved SQLite schema format,
// bilingual repository metadata, mirror endpoints, and un-checkpointed WAL status for API responses.
type SourceView struct {
	database.MetadataSource
	ImportCoversAuto  bool   `json:"importCoversAuto,omitempty"`
	SchemaFormat      string `json:"schemaFormat,omitempty"`
	NameEn            string `json:"nameEn,omitempty"`
	DescriptionEn     string `json:"descriptionEn,omitempty"`
	Language          string `json:"language,omitempty"`
	Region            string `json:"region,omitempty"`
	MirrorManifestURL string `json:"mirrorManifestUrl,omitempty"`
	MirrorDownloadURL string `json:"mirrorDownloadUrl,omitempty"`
	WALWarning        bool   `json:"walWarning"`
	WALWarningBytes   int64  `json:"walWarningBytes"`
	WALWarningMessage string `json:"walWarningMessage,omitempty"`
}

func (m *Manager) sourceViewWithRepoMeta(ctx context.Context, src database.MetadataSource, meta repoSourceMeta) SourceView {
	view := SourceView{
		MetadataSource:   src,
		ImportCoversAuto: src.ImportCoversAuto,
		SchemaFormat:     strings.TrimSpace(src.SchemaType),
	}
	applyRepoSourceMeta(&view, meta)
	if strings.EqualFold(view.SchemaFormat, "auto") {
		view.SchemaFormat = ""
	}
	if src.Kind != KindOfflineSQLite {
		return view
	}

	if view.SchemaFormat == "" {
		if sidecar, err := m.rlockSidecar(ctx, src.ID); err == nil {
			if sidecar != nil {
				view.SchemaFormat = sidecar.Schema()
			}
			m.mu.RUnlock()
		}
	}

	upstream := m.upstreamPath(src)
	if upstream != "" {
		if info, err := os.Stat(upstream); err == nil && info.Mode().IsRegular() {
			walWarn, walBytes := DetectSQLiteWALWarning(upstream)
			view.WALWarning = walWarn
			view.WALWarningBytes = walBytes
			if walWarn {
				view.WALWarningMessage = walWarningMessage
			}
			if view.SchemaFormat == "" {
				if probe, err := ProbeSQLiteFile(ctx, upstream); err == nil && probe.Format != "" {
					view.SchemaFormat = probe.Format
				}
			}
		}
	}
	return view
}

func (m *Manager) SourceView(ctx context.Context, src database.MetadataSource) SourceView {
	return m.sourceViewWithRepoMeta(ctx, src, m.repoSourceMetaFor(ctx, src))
}

func (m *Manager) SourceViews(ctx context.Context, sources []database.MetadataSource) []SourceView {
	metaMap := m.loadRepoSourceMetaMap(ctx)
	out := make([]SourceView, len(sources))
	for i, src := range sources {
		var meta repoSourceMeta
		if metaMap != nil && src.RepoID != "" && src.SourceKey != "" {
			meta = metaMap[repoSourceMetaKey(src.RepoID, src.SourceKey)]
		}
		out[i] = m.sourceViewWithRepoMeta(ctx, src, meta)
	}
	return out
}

func schemaCompatible(requested, detected string) bool {
	req := strings.ToLower(strings.TrimSpace(requested))
	det := strings.ToLower(strings.TrimSpace(detected))
	if req == "" || req == "auto" {
		return true
	}
	if req == det {
		return true
	}
	return (req == SchemaMangaAlphaMetaV1 || req == SchemaMangaAlphaMetaV2) &&
		(det == SchemaMangaAlphaMetaV1 || det == SchemaMangaAlphaMetaV2)
}

func probeOfflineCatalogSQLite(ctx context.Context, path, requestedSchema string) (SQLiteProbeResult, string, error) {
	probe, err := ProbeSQLiteFile(ctx, path)
	if err != nil {
		return SQLiteProbeResult{}, "", err
	}
	switch probe.Format {
	case SchemaKomgaSQLiteV1, SchemaMangaAlphaMetaV1, SchemaMangaAlphaMetaV2, SchemaGalleryV1, SchemaMangaBakaV2:
	default:
		return SQLiteProbeResult{}, "", fmt.Errorf("%w: %s", ErrUnsupportedSchema, probe.Format)
	}
	if !schemaCompatible(requestedSchema, probe.Format) {
		return SQLiteProbeResult{}, "", fmt.Errorf("%w: expected %s, got %s", ErrUnsupportedSchema, requestedSchema, probe.Format)
	}
	resolved := probe.Format
	return probe, resolved, nil
}

func (m *Manager) AddCustomSource(ctx context.Context, src database.MetadataSource) (database.MetadataSource, error) {
	return m.AddConfiguredSource(ctx, src, &src.ImportCovers)
}

func (m *Manager) AddConfiguredSource(ctx context.Context, src database.MetadataSource, importCovers *bool) (database.MetadataSource, error) {
	// Only configuration fields may come from the request.
	src = database.MetadataSource{
		Kind: strings.TrimSpace(src.Kind), SchemaType: strings.TrimSpace(src.SchemaType), Name: src.Name, Description: src.Description,
		DownloadURL: src.DownloadURL, ManifestURL: src.ManifestURL, ReleaseAPIURL: src.ReleaseAPIURL,
		AssetName: src.AssetName, Compression: src.Compression, LocalPath: strings.TrimSpace(src.LocalPath),
		TagDictSourceID: src.TagDictSourceID, TagDisplayMode: src.TagDisplayMode, TitleMode: src.TitleMode, NSFWRule: src.NSFWRule,
		AutoUpdate: src.AutoUpdate, OnlineAPIURL: src.OnlineAPIURL, OnlineEnabled: src.OnlineEnabled, Enabled: src.Enabled,
	}
	if err := validateSource(src, true); err != nil {
		return database.MetadataSource{}, err
	}
	if src.Kind == KindOfflineSQLite && src.LocalPath != "" {
		_, resolvedSchema, err := probeOfflineCatalogSQLite(ctx, src.LocalPath, src.SchemaType)
		if err != nil {
			return database.MetadataSource{}, err
		}
		if isMirrorDisallowedSchema(resolvedSchema) && hasBlockedMetadataMirrorURL(src.DownloadURL, src.ManifestURL, src.ReleaseAPIURL, src.OnlineAPIURL) {
			return database.MetadataSource{}, ErrInvalidConfig
		}
		prevSchema := src.SchemaType
		if src.SchemaType == "" || strings.EqualFold(src.SchemaType, "auto") ||
			(src.SchemaType == SchemaMangaAlphaMetaV1 && resolvedSchema == SchemaMangaAlphaMetaV2) {
			src.SchemaType = resolvedSchema
		}
		src.TitleMode = normalizeResolvedSourceTitleMode(prevSchema, resolvedSchema, src.TitleMode)
	}
	if src.Kind == KindOfflineSQLite {
		if importCovers != nil {
			src.ImportCovers = *importCovers
		} else {
			src.ImportCovers = src.SchemaType == SchemaKomgaSQLiteV1 || src.SchemaType == SchemaMangaBakaV2
			src.ImportCoversAuto = src.SchemaType == "" || strings.EqualFold(src.SchemaType, "auto")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return database.MetadataSource{}, ErrUnavailable
	}
	saved, err := m.store.UpsertMetadataSource(ctx, src)
	if err != nil {
		return saved, err
	}
	return m.configureGalleryDictionaryLocked(ctx, saved, true), nil
}

type SourceConfig struct {
	Name            *string `json:"name"`
	Description     *string `json:"description"`
	SchemaType      *string `json:"schemaType"`
	ManifestURL     *string `json:"manifestUrl"`
	ReleaseAPIURL   *string `json:"releaseApiUrl"`
	AssetName       *string `json:"assetName"`
	Compression     *string `json:"compression"`
	NSFWRule        *string `json:"nsfwRule"`
	Enabled         *bool   `json:"enabled"`
	TagDictSourceID *string `json:"tagDictSourceId"`
	TagDisplayMode  *string `json:"tagDisplayMode"`
	TitleMode       *string `json:"titleMode"`
	AutoUpdate      *string `json:"autoUpdate"`
	LocalPath       *string `json:"localPath"`
	DownloadURL     *string `json:"downloadUrl"`
	OnlineAPIURL    *string `json:"onlineApiUrl"`
	OnlineEnabled   *bool   `json:"onlineEnabled"`
	ImportCovers    *bool   `json:"importCovers"`
}

func setOption[T any](field *T, option *T) {
	if option != nil {
		*field = *option
	}
}

func (m *Manager) UpdateSourceConfig(ctx context.Context, id string, cfg SourceConfig) (database.MetadataSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return database.MetadataSource{}, ErrUnavailable
	}
	if m.activeSync[id] {
		return database.MetadataSource{}, ErrBusy
	}
	src, err := m.store.GetMetadataSource(ctx, id)
	if err != nil {
		return src, err
	}
	before := src
	if src.RepoID != "" && hasRepoManagedConfigPatch(cfg) {
		return src, ErrInvalidConfig
	}
	applySourceConfigPatch(&src, cfg)
	if cfg.TitleMode == nil {
		src.TitleMode = normalizeResolvedSourceTitleMode(before.SchemaType, src.SchemaType, src.TitleMode)
	}
	if err := validateSource(src, cfg.LocalPath != nil); err != nil {
		return src, err
	}
	if err := resolveUpdatedSourceSchema(ctx, &src, cfg); err != nil {
		return src, err
	}
	resetSourceSyncStateIfChanged(&src, before)

	dictionaryToDisable, err := m.prepareDisableGalleryDictionaryLocked(ctx, before, src, cfg)
	if err != nil {
		return src, err
	}
	src, err = m.store.UpsertMetadataSource(ctx, src)
	if err != nil {
		return src, err
	}
	m.invalidateFallbackCoverCacheLocked()
	if !src.Ready {
		m.unloadSource(id)
	}
	if dictionaryToDisable.ID != "" {
		disabled := false
		if _, err := m.store.UpdateMetadataSourceSyncState(ctx, dictionaryToDisable.ID, database.MetadataSourceSyncState{Enabled: &disabled}); err != nil {
			return src, err
		}
	}
	src = m.configureGalleryDictionaryLocked(ctx, src, true)
	if src.SchemaType == SchemaGalleryV1 && src.TitleMode != before.TitleMode {
		m.queueGalleryTitleRefreshLocked()
	}
	if src.Kind == KindMappingPack {
		err = m.reloadMappingIndex(ctx)
	}
	return src, err
}

func hasRepoManagedConfigPatch(cfg SourceConfig) bool {
	return cfg.Name != nil || cfg.Description != nil || cfg.SchemaType != nil ||
		cfg.ManifestURL != nil || cfg.ReleaseAPIURL != nil || cfg.AssetName != nil ||
		cfg.Compression != nil || cfg.NSFWRule != nil
}

func applySourceConfigPatch(src *database.MetadataSource, cfg SourceConfig) {
	setOption(&src.Name, cfg.Name)
	setOption(&src.Description, cfg.Description)
	setOption(&src.SchemaType, cfg.SchemaType)
	setOption(&src.ManifestURL, cfg.ManifestURL)
	setOption(&src.ReleaseAPIURL, cfg.ReleaseAPIURL)
	setOption(&src.AssetName, cfg.AssetName)
	setOption(&src.Compression, cfg.Compression)
	setOption(&src.NSFWRule, cfg.NSFWRule)
	setOption(&src.Enabled, cfg.Enabled)
	setOption(&src.TagDictSourceID, cfg.TagDictSourceID)
	setOption(&src.TagDisplayMode, cfg.TagDisplayMode)
	setOption(&src.TitleMode, cfg.TitleMode)
	setOption(&src.AutoUpdate, cfg.AutoUpdate)
	setOption(&src.LocalPath, cfg.LocalPath)
	setOption(&src.DownloadURL, cfg.DownloadURL)
	setOption(&src.OnlineAPIURL, cfg.OnlineAPIURL)
	setOption(&src.OnlineEnabled, cfg.OnlineEnabled)
	if src.Kind == KindOfflineSQLite && cfg.ImportCovers != nil {
		src.ImportCovers = *cfg.ImportCovers
		src.ImportCoversAuto = false
	}
	src.LocalPath = strings.TrimSpace(src.LocalPath)
	src.SchemaType = strings.TrimSpace(src.SchemaType)
}

func resolveUpdatedSourceSchema(ctx context.Context, src *database.MetadataSource, cfg SourceConfig) error {
	if src.Kind == KindOfflineSQLite && src.LocalPath != "" && (cfg.LocalPath != nil || cfg.SchemaType != nil) {
		_, resolvedSchema, err := probeOfflineCatalogSQLite(ctx, src.LocalPath, src.SchemaType)
		if err != nil {
			return err
		}
		if isMirrorDisallowedSchema(resolvedSchema) && hasBlockedMetadataMirrorURL(src.DownloadURL, src.ManifestURL, src.ReleaseAPIURL, src.OnlineAPIURL) {
			return ErrInvalidConfig
		}
		prevSchema := src.SchemaType
		if src.SchemaType == "" || strings.EqualFold(src.SchemaType, "auto") ||
			(src.SchemaType == SchemaMangaAlphaMetaV1 && resolvedSchema == SchemaMangaAlphaMetaV2) {
			src.SchemaType = resolvedSchema
		}
		if cfg.TitleMode == nil {
			src.TitleMode = normalizeResolvedSourceTitleMode(prevSchema, resolvedSchema, src.TitleMode)
		}
	}
	if src.ImportCoversAuto && src.SchemaType != "" && !strings.EqualFold(src.SchemaType, "auto") {
		src.ImportCovers = src.SchemaType == SchemaKomgaSQLiteV1 || src.SchemaType == SchemaMangaBakaV2
		src.ImportCoversAuto = false
	}
	return nil
}

func resetSourceSyncStateIfChanged(src *database.MetadataSource, before database.MetadataSource) {
	changed := src.LocalPath != before.LocalPath || src.DownloadURL != before.DownloadURL ||
		src.ManifestURL != before.ManifestURL || src.ReleaseAPIURL != before.ReleaseAPIURL ||
		src.AssetName != before.AssetName || src.Compression != before.Compression ||
		src.SchemaType != before.SchemaType
	if !changed {
		return
	}
	src.Ready, src.EntryCount, src.FileSize = false, 0, 0
	src.RemoteETag, src.RemoteLastMod, src.RemoteUpdatedAt, src.LocalSHA256 = "", "", "", ""
	src.LastCheckedAt, src.LastError, src.SidecarPath = "", "", ""
	if src.Enabled || (!before.Ready && before.LastUpdatedAt == "") {
		src.LastUpdatedAt = ""
	}
}

func (m *Manager) prepareDisableGalleryDictionaryLocked(
	ctx context.Context,
	before, after database.MetadataSource,
	cfg SourceConfig,
) (database.MetadataSource, error) {
	if cfg.Enabled == nil || after.Enabled || !before.Enabled {
		return database.MetadataSource{}, nil
	}
	dictionaryToDisable, err := m.exclusiveGalleryDictionary(ctx, before)
	if err != nil {
		return database.MetadataSource{}, err
	}
	if m.activeSync[dictionaryToDisable.ID] {
		if work, ok := m.sourceSyncWork[dictionaryToDisable.ID]; ok {
			work.cancel()
		} else {
			return database.MetadataSource{}, ErrBusy
		}
	}
	return dictionaryToDisable, nil
}

func (m *Manager) DeleteRepo(ctx context.Context, repoID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	repoID = strings.TrimSpace(repoID)
	sources, err := m.store.ListMetadataSources(ctx, "")
	if err != nil {
		return err
	}
	for _, src := range sources {
		if src.RepoID == repoID && m.activeSync[src.ID] {
			return ErrBusy
		}
	}
	dictionaries, err := m.store.ListRepoDefaultGalleryDictionaryIDs(ctx, repoID)
	if err != nil {
		return err
	}
	for _, id := range dictionaries {
		if m.activeSync[id] {
			return ErrBusy
		}
	}
	removed, err := m.store.DeleteMetadataRepoSources(ctx, repoID)
	if err != nil {
		return err
	}
	m.invalidateFallbackCoverCacheLocked()
	for _, id := range removed {
		err = errors.Join(err, m.removeArtifacts(id))
	}
	return errors.Join(err, m.reloadMappingIndex(ctx))
}

func (m *Manager) DeleteSource(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeSync[id] {
		return ErrBusy
	}
	src, err := m.store.GetMetadataSource(ctx, id)
	if err != nil {
		return err
	}
	dict, err := m.exclusiveGalleryDictionary(ctx, src)
	if err != nil {
		return err
	}
	if m.activeSync[dict.ID] {
		if work, ok := m.sourceSyncWork[dict.ID]; ok {
			work.cancel()
		} else {
			return ErrBusy
		}
	}
	removedDictionary, err := m.store.DeleteMetadataSourceWithDictionary(ctx, id, dict.ID)
	if err != nil {
		return err
	}
	m.invalidateFallbackCoverCacheLocked()
	if removedDictionary {
		err = m.removeArtifacts(dict.ID)
	}
	return errors.Join(err, m.removeArtifacts(id), m.reloadMappingIndex(ctx))
}

func (m *Manager) unloadSource(id string) {
	if sidecar := m.sidecars[id]; sidecar != nil {
		_ = sidecar.Close()
		delete(m.sidecars, id)
	}
	delete(m.dictionaries, id)
	delete(m.mappings, id)
}

func (m *Manager) removeArtifacts(id string) error {
	m.unloadSource(id)
	if !isValidSourceID(id) {
		return ErrInvalidConfig
	}
	return errors.Join(
		os.RemoveAll(filepath.Join(m.root, id)),
		removeIfPresent(m.sqlitePath(id)),
		removeIfPresent(m.indexPath(id)),
		removeIfPresent(m.dictionaryPath(id)),
		removeIfPresent(m.dictionaryPath(id)+".gz"),
	)
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *Manager) reloadMappingIndex(ctx context.Context) error {
	sources, err := m.store.ListMetadataSources(ctx, KindMappingPack)
	if err == nil {
		m.rebuildMappings(sources)
	}
	return err
}

func (m *Manager) rebuildMappings(sources []database.MetadataSource) {
	var records []MappingRecord
	for _, src := range sources {
		if src.Kind == KindMappingPack && src.Enabled && src.Ready {
			records = append(records, m.mappings[src.ID]...)
		}
	}
	m.mappingIndex = NewMappingIndex(records)
}

func (m *Manager) SetLibrarySources(ctx context.Context, libraryID string, ids []string) ([]database.LibraryMetadataSource, error) {
	if err := checkAdmin(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.store.LibraryBasic(ctx, libraryID); err != nil {
		return nil, err
	}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || id == TargetSourceBangumi {
			continue
		}
		src, err := m.store.GetMetadataSource(ctx, id)
		if err != nil {
			return nil, err
		}
		if src.Kind != KindOfflineSQLite && src.Kind != KindBangumiArchive {
			return nil, ErrInvalidConfig
		}
	}
	if err := m.store.SetLibraryMetadataSources(ctx, libraryID, ids); err != nil {
		return nil, err
	}
	m.invalidateFallbackCoverCacheLocked()
	return m.store.ListLibraryMetadataSources(ctx, libraryID)
}

func timestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func newRunID() string {
	var data [16]byte
	_, _ = rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

func checkAdmin(ctx context.Context) error {
	if scope, ok := database.UserScopeFromContext(ctx); ok && !scope.IsAdmin {
		return sql.ErrNoRows
	}
	return nil
}
