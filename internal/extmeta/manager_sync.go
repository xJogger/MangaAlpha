// External metadata source sync enforces metadata_default_chain and source-version boundaries,
// netguard streaming downloads, and pooled outbound transport timeouts without holding m.mu across I/O.
// INVARIANT(§3.4, §5.5, §5.15)

package extmeta

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

type SyncRun struct {
	ID              string `json:"id"`
	SourceID        string `json:"sourceId"`
	Status          string `json:"status"`
	Phase           string `json:"phase,omitempty"`
	StartedAt       string `json:"startedAt"`
	CompletedAt     string `json:"completedAt,omitempty"`
	Error           string `json:"error,omitempty"`
	DownloadedBytes int64  `json:"downloadedBytes"`
	TotalBytes      int64  `json:"totalBytes"`
	Indexed         int64  `json:"indexed"`
	IndexedEntries  int64  `json:"indexedEntries"`
}

const runHistoryLimit = 100

type sourceSyncWork struct {
	run    SyncRun
	cancel context.CancelFunc
	done   chan struct{}
}

func (m *Manager) StartSourceSync(ctx context.Context, id string, force bool) (SyncRun, error) {
	return m.startSourceSync(ctx, id, force, false)
}

func (m *Manager) startSourceSync(ctx context.Context, id string, force, scheduled bool) (SyncRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return SyncRun{}, ErrUnavailable
	}
	src, err := m.store.GetMetadataSource(ctx, id)
	if err != nil {
		return SyncRun{}, err
	}
	return m.startSourceSyncLocked(ctx, src, force, scheduled)
}

func (m *Manager) initialSyncPhase(src database.MetadataSource) string {
	if src.Kind != KindOfflineSQLite {
		return "downloading"
	}
	if src.LocalPath != "" && filepath.Clean(src.LocalPath) != m.sqlitePath(src.ID) {
		return "indexing"
	}
	hasRemote := src.DownloadURL != "" || src.ReleaseAPIURL != "" || (src.SchemaType == SchemaMangaBakaV2 && src.ManifestURL != "")
	if src.LocalPath == "" && !hasRemote {
		return "indexing"
	}
	return "downloading"
}

func (m *Manager) startSourceSyncLocked(ctx context.Context, src database.MetadataSource, force, scheduled bool) (SyncRun, error) {
	id := src.ID
	if !isValidSourceID(id) {
		return SyncRun{}, ErrInvalidConfig
	}
	if scheduled && !sourceDue(src, time.Now()) {
		return SyncRun{}, ErrUnavailable
	}
	phase := m.initialSyncPhase(src)
	if phase == "downloading" {
		if err := netguard.CheckDownload(ctx); err != nil {
			if scheduled && m.logger != nil {
				m.logger.Info("scheduled offline metadata sync skipped on metered network", "source_id", id)
			}
			return SyncRun{}, err
		}
	}
	if m.activeSync[id] {
		return SyncRun{}, ErrBusy
	}
	allowCellular := netguard.CellularAllowed(ctx)
	run := SyncRun{ID: newRunID(), SourceID: id, Status: "running", Phase: phase, StartedAt: timestamp()}
	m.activeSync[id] = true
	m.syncs = append(m.syncs, run)
	timeout := 3 * time.Hour
	if src.Kind == KindTagDictionary {
		timeout = 45 * time.Second
	}
	workCtx, cancel := context.WithTimeout(m.ctx, timeout)
	work := sourceSyncWork{run: run, cancel: cancel, done: make(chan struct{})}
	m.sourceSyncWork[id] = work
	m.wg.Go(func() {
		m.runSourceSyncJob(workCtx, cancel, src, phase, force, scheduled, allowCellular, run.ID)
	})
	return run, nil
}

func (m *Manager) runSourceSyncJob(
	workCtx context.Context,
	cancel context.CancelFunc,
	src database.MetadataSource,
	phase string,
	force, scheduled, allowCellular bool,
	runID string,
) {
	defer cancel()
	ctx := workCtx
	if allowCellular {
		ctx = netguard.WithCellularPermission(ctx)
	}
	if phase == "downloading" {
		if err := netguard.CheckDownload(ctx); err != nil {
			m.finishSync(src, runID, true, err)
			return
		}
	}
	skipped, err := m.syncSource(ctx, src, force, scheduled, runID)
	if err == nil && src.Kind == KindOfflineSQLite {
		m.syncGalleryDictionaryAfterCatalog(ctx, src.ID, force, scheduled)
	}
	m.finishSync(src, runID, skipped, err)
}

func (m *Manager) syncGalleryDictionaryAfterCatalog(ctx context.Context, sourceID string, force, scheduled bool) {
	saved, getErr := m.store.GetMetadataSource(ctx, sourceID)
	if getErr != nil || saved.SchemaType != SchemaGalleryV1 {
		return
	}
	if scheduled {
		m.mu.Lock()
		m.configureGalleryDictionaryLocked(ctx, saved, true)
		m.mu.Unlock()
		return
	}
	_, done, dictErr := m.startGalleryDictionarySync(ctx, sourceID, force, true)
	if dictErr != nil && m.logger != nil {
		m.logger.Warn("gallery tag dictionary synchronization skipped", "sourceId", sourceID, "error", DescribeError(dictErr))
	}
	// The community bundle's main catalog has already been published.
	if done != nil && saved.RepoID != "" {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// ImportUploadedSQLite streams an uploaded SQLite (or compressed .gz/.zst/.zip) database file
// into staging, validates its SQLite magic header and offline catalog schema, builds the sidecar
// FTS5 index, and atomically promotes both artifacts for sourceID without buffering in memory.
func (m *Manager) ImportUploadedSQLite(
	ctx context.Context,
	sourceID string,
	filename string,
	reader io.Reader,
	onProgress func(written int64),
) (database.MetadataSource, error) {
	if strings.TrimSpace(sourceID) == "" {
		return database.MetadataSource{}, ErrInvalidConfig
	}
	return m.ImportConfiguredSQLite(ctx, sourceID, filename, reader, SourceConfig{}, onProgress)
}

// ImportConfiguredSQLite validates the upload and publishes the source and its
// index together. An empty sourceID creates a source only when publication succeeds.
func (m *Manager) ImportConfiguredSQLite(ctx context.Context, sourceID, filename string, reader io.Reader, cfg SourceConfig, onProgress func(int64)) (database.MetadataSource, error) {
	sourceID = strings.TrimSpace(sourceID)
	filename = strings.TrimSpace(filename)
	create := sourceID == ""
	if create {
		sourceID = "msrc_" + id.NewTSID()
	}
	if !isValidSourceID(sourceID) || filename == "" || reader == nil {
		return database.MetadataSource{}, ErrInvalidConfig
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return database.MetadataSource{}, ErrUnavailable
	}
	if m.activeSync[sourceID] {
		m.mu.Unlock()
		return database.MetadataSource{}, ErrBusy
	}
	m.activeSync[sourceID] = true
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.activeSync, sourceID)
		m.mu.Unlock()
	}()

	previous := database.MetadataSource{}
	src := database.MetadataSource{ID: sourceID, Kind: KindOfflineSQLite, Enabled: true}
	if !create {
		var err error
		previous, err = m.store.GetMetadataSource(ctx, sourceID)
		if err != nil {
			return database.MetadataSource{}, err
		}
		src = previous
	}
	if src.Kind != KindOfflineSQLite {
		return database.MetadataSource{}, ErrInvalidConfig
	}
	configured := src
	setOption(&configured.Name, cfg.Name)
	setOption(&configured.Description, cfg.Description)
	setOption(&configured.Enabled, cfg.Enabled)
	setOption(&configured.ImportCovers, cfg.ImportCovers)
	setOption(&configured.TagDictSourceID, cfg.TagDictSourceID)
	setOption(&configured.TagDisplayMode, cfg.TagDisplayMode)
	setOption(&configured.TitleMode, cfg.TitleMode)
	setOption(&configured.AutoUpdate, cfg.AutoUpdate)
	if err := validateSource(configured, false); err != nil {
		return database.MetadataSource{}, err
	}
	if src.RepoID == "" {
		src = configured
	}
	setOption(&src.ImportCovers, cfg.ImportCovers)
	setOption(&src.TitleMode, cfg.TitleMode)
	if cfg.Enabled == nil && !src.Ready && src.LastUpdatedAt == "" {
		src.Enabled = true
	}

	staging, err := os.MkdirTemp(m.root, ".upload-")
	if err != nil {
		return database.MetadataSource{}, err
	}
	defer os.RemoveAll(staging)

	upstream := filepath.Join(staging, "upstream.sqlite")
	dlRes, err := StreamDecompressSQLiteToFile(ctx, filename, reader, upstream, defaultMaxUploadStreamBytes, onProgress)
	if err != nil {
		return database.MetadataSource{}, err
	}

	_, resolvedSchema, err := probeOfflineCatalogSQLite(ctx, upstream, "")
	if err != nil {
		return database.MetadataSource{}, err
	}
	if isMirrorDisallowedSchema(resolvedSchema) && m.sourceUsesBlockedMirror(ctx, src) {
		return database.MetadataSource{}, ErrInvalidConfig
	}
	if cfg.ImportCovers == nil && (create || src.ImportCoversAuto) {
		src.ImportCovers = resolvedSchema == SchemaKomgaSQLiteV1 || resolvedSchema == SchemaMangaBakaV2
	}
	src.ImportCoversAuto = false

	var indexed int64
	index := filepath.Join(staging, "index.db")
	if err := BuildSidecarIndex(ctx, upstream, index, resolvedSchema, func(count int64) {
		indexed = count
	}); err != nil {
		return database.MetadataSource{}, err
	}

	prevSchema := src.SchemaType
	src.LocalPath = ""
	src.SchemaType = resolvedSchema
	src.TitleMode = normalizeResolvedSourceTitleMode(prevSchema, resolvedSchema, src.TitleMode)
	src.SidecarPath = m.indexPath(src.ID)
	src.Ready, src.EntryCount = true, indexed
	src.FileSize, src.LocalSHA256 = dlRes.DecompressedBytes, dlRes.SHA256
	src.LastUpdatedAt = timestamp()
	src.LastCheckedAt = src.LastUpdatedAt
	src.LastError, src.RemoteETag, src.RemoteLastMod, src.RemoteUpdatedAt = "", "", "", ""
	files := map[string]string{
		m.sqlitePath(src.ID): upstream,
		src.SidecarPath:      index,
	}
	var saved database.MetadataSource
	err = m.publishSource(ctx, src, previous, staging, files, func() error {
		var err error
		saved, err = m.store.UpsertMetadataSource(ctx, src)
		return err
	})
	if err == nil {
		m.mu.Lock()
		saved = m.configureGalleryDictionaryLocked(ctx, saved, true)
		m.mu.Unlock()
	}
	return saved, err
}

func (m *Manager) Syncs() []SyncRun {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := append([]SyncRun{}, m.syncs...)
	slices.Reverse(out)
	return out
}

func (m *Manager) updateSync(id string, update func(*SyncRun)) {
	for i := range m.syncs {
		if m.syncs[i].ID == id {
			update(&m.syncs[i])
			return
		}
	}
}

func (m *Manager) setSyncPhase(id, phase string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateSync(id, func(run *SyncRun) { run.Phase = phase })
}

func (m *Manager) finishSync(src database.MetadataSource, runID string, skipped bool, err error) {
	if errors.Is(err, netguard.ErrCellularConfirmRequired) {
		if m.logger != nil {
			m.logger.Info("offline metadata sync skipped on metered network", "source_id", src.ID)
		}
		skipped, err = true, nil
	}
	checked, message, status, level := timestamp(), DescribeError(err), "success", diagnostics.LevelInfo
	switch {
	case errors.Is(err, context.Canceled):
		status, level = "canceled", diagnostics.LevelWarn
	case err != nil:
		status, level = "failed", diagnostics.LevelError
	case skipped:
		status = "skipped"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var phase string
	m.mu.Lock()
	m.updateSync(runID, func(run *SyncRun) { phase = run.Phase })
	m.mu.Unlock()
	var phaseErr *SyncPhaseError
	if errors.As(err, &phaseErr) && phaseErr.Phase != "" {
		phase = phaseErr.Phase
	}

	if _, stateErr := m.store.UpdateMetadataSourceSyncState(ctx, src.ID, database.MetadataSourceSyncState{
		LastCheckedAt: &checked, LastError: &message,
	}); stateErr != nil && err == nil {
		status, level, message = "failed", diagnostics.LevelError, "无法保存元数据源的同步状态。"
		err = stateErr
	}

	var proxy string
	if err != nil {
		proxy = m.proxyURL(ctx)
	}
	event := metadataDiagnostic("extmeta_sync", "sync", level, err, proxy)
	event.Meta["kind"], event.Meta["phase"], event.Meta["skipped"] = src.Kind, phase, skipped
	if status == "failed" && m.logger != nil {
		m.logger.Warn("metadata source synchronization failed", "sourceId", src.ID, "code", event.Code, "error", event.Detail)
	}
	diagnostics.Default().Record(event)

	m.mu.Lock()
	delete(m.activeSync, src.ID)
	if work, ok := m.sourceSyncWork[src.ID]; ok {
		delete(m.sourceSyncWork, src.ID)
		close(work.done)
	}
	m.updateSync(runID, func(run *SyncRun) {
		run.Status, run.Error, run.CompletedAt = status, message, checked
	})
	for len(m.syncs) > runHistoryLimit {
		index := slices.IndexFunc(m.syncs, func(run SyncRun) bool { return run.CompletedAt != "" })
		if index < 0 {
			break
		}
		m.syncs = slices.Delete(m.syncs, index, index+1)
	}
	m.mu.Unlock()
}

func (m *Manager) StartScheduler() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.scheduler {
		return
	}
	m.scheduler = true
	m.wg.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			sources, err := m.store.ListMetadataSources(m.ctx, "")
			if err == nil {
				for _, src := range sources {
					if sourceDue(src, time.Now()) {
						_, _ = m.startSourceSync(m.ctx, src.ID, false, true)
					}
				}
			}
			select {
			case <-m.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func sourceDue(src database.MetadataSource, now time.Time) bool {
	if !src.Enabled || src.AutoUpdate != "weekly" && src.AutoUpdate != "monthly" {
		return false
	}
	last, err := time.Parse(time.RFC3339Nano, src.LastCheckedAt)
	if err != nil {
		return true
	}
	if src.AutoUpdate == "monthly" {
		return !now.Before(last.AddDate(0, 1, 0))
	}
	return !now.Before(last.AddDate(0, 0, 7))
}

func (m *Manager) sqlitePath(id string) string { return filepath.Join(m.root, id+".sqlite") }
func (m *Manager) indexPath(id string) string  { return filepath.Join(m.root, id+".index.db") }
func (m *Manager) dictionaryPath(id string) string {
	return filepath.Join(m.root, "tagdicts", id+".json")
}
func (m *Manager) mappingPath(id string) string { return filepath.Join(m.root, id, "mappings.ndjson") }

func (m *Manager) upstreamPath(src database.MetadataSource) string {
	if src.LocalPath != "" {
		return src.LocalPath
	}
	return m.sqlitePath(src.ID)
}

// OpenOfflineSidecar opens the source from its current managed index and upstream paths.
func (m *Manager) OpenOfflineSidecar(src database.MetadataSource) (*SidecarStore, error) {
	if src.Kind != KindOfflineSQLite || !isValidSourceID(src.ID) {
		return nil, ErrInvalidConfig
	}
	upstream := m.upstreamPath(src)
	if filepath.Clean(upstream) != m.sqlitePath(src.ID) {
		if _, err := checkedLocalFile(upstream); err != nil {
			return nil, err
		}
	}
	return OpenSidecarStore(src.ID, upstream, m.indexPath(src.ID), src.SchemaType)
}

func needsKomgaIndexUpgrade(sidecar *SidecarStore) bool {
	return sidecar != nil && sidecar.Schema() == SchemaKomgaSQLiteV1 && sidecar.KomgaIndexVersion() != komgaIndexVersion
}

func needsOpenMetaIndexUpgrade(sidecar *SidecarStore) bool {
	return sidecar != nil &&
		(sidecar.Schema() == SchemaMangaAlphaMetaV1 || sidecar.Schema() == SchemaMangaAlphaMetaV2) &&
		sidecar.OpenMetaIndexVersion() != openMetaIndexVersion
}

func needsSidecarIndexUpgrade(sidecar *SidecarStore) bool {
	return needsKomgaIndexUpgrade(sidecar) || needsOpenMetaIndexUpgrade(sidecar) || (sidecar != nil && sidecar.CJKIndexVersion() != sidecarCJKIndexVersion)
}

// Startup can rebuild an index from the last published upstream without network
// access. Older publishers could leave the upstream in a staging backup.
func (m *Manager) canRecoverMissingIndex(src database.MetadataSource) bool {
	if src.Kind != KindOfflineSQLite || !isValidSourceID(src.ID) {
		return false
	}
	upstream := m.upstreamPath(src)
	info, err := os.Lstat(upstream)
	if err == nil {
		_, indexErr := os.Lstat(m.indexPath(src.ID))
		return info.Mode().IsRegular() && errors.Is(indexErr, os.ErrNotExist)
	}
	if !errors.Is(err, os.ErrNotExist) || filepath.Clean(upstream) != m.sqlitePath(src.ID) {
		return false
	}
	backups, _ := filepath.Glob(filepath.Join(m.root, ".*-*", filepath.Base(upstream)+".backup"))
	for _, backup := range append([]string{upstream + ".bak"}, backups...) {
		if info, err := os.Lstat(backup); err == nil && info.Mode().IsRegular() && os.Rename(backup, upstream) == nil {
			return true
		}
	}
	return false
}

func (m *Manager) rebuildSourceIndexes(pending []string) {
	for len(pending) > 0 && m.ctx.Err() == nil {
		retry := pending[:0]
		for _, id := range pending {
			if m.ctx.Err() != nil {
				return
			}
			err := m.rebuildSourceIndex(m.ctx, id)
			if errors.Is(err, ErrBusy) {
				retry = append(retry, id)
			} else if err != nil && m.ctx.Err() == nil && m.logger != nil {
				m.logger.Warn("metadata sidecar rebuild failed", "sourceId", id, "error", DescribeError(err))
			}
		}
		pending = retry
		if len(pending) > 0 {
			timer := time.NewTimer(time.Second)
			select {
			case <-m.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (m *Manager) rebuildSourceIndex(ctx context.Context, id string) error {
	m.mu.Lock()
	currentSidecar := m.sidecars[id]
	if m.closed || (currentSidecar != nil && !needsSidecarIndexUpgrade(currentSidecar)) {
		m.mu.Unlock()
		return nil
	}
	if m.activeSync[id] {
		m.mu.Unlock()
		return ErrBusy
	}
	src, err := m.store.GetMetadataSource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!src.Ready || src.Kind != KindOfflineSQLite) {
		m.mu.Unlock()
		return nil
	}
	if err != nil {
		m.mu.Unlock()
		return err
	}
	trySurgicalPatch := currentSidecar != nil &&
		!needsKomgaIndexUpgrade(currentSidecar) &&
		(src.SchemaType == SchemaGalleryV1 || currentSidecar.Schema() == SchemaGalleryV1) &&
		currentSidecar.EntryCount() > surgicalPatchThreshold()
	m.activeSync[id] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.activeSync, id)
		m.mu.Unlock()
	}()

	rebuildStart := time.Now()
	if trySurgicalPatch {
		patchErr := m.patchGalleryV1SidecarUnicode(ctx, src)
		if patchErr == nil {
			return nil
		}
		if errors.Is(patchErr, context.Canceled) || errors.Is(patchErr, context.DeadlineExceeded) {
			return patchErr
		}
		if m.logger != nil {
			m.logger.Warn("gallery sidecar unicode surgical patch failed; falling back to full rebuild",
				"sourceId", id, "error", DescribeError(patchErr))
		}
	}

	upstream := m.upstreamPath(src)
	if filepath.Clean(upstream) != m.sqlitePath(id) {
		if _, err := checkedLocalFile(upstream); err != nil {
			return err
		}
	} else {
		file, err := os.Lstat(upstream)
		if err != nil {
			return err
		}
		if !file.Mode().IsRegular() {
			return ErrInvalidConfig
		}
	}
	staging, err := os.MkdirTemp(m.root, ".index-rebuild-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	var count int64
	index := filepath.Join(staging, "index.db")
	if err := BuildSidecarIndex(ctx, upstream, index, src.SchemaType, func(n int64) { count = n }); err != nil {
		return err
	}
	dest := m.indexPath(id)
	if err := m.publishSource(ctx, src, src, staging, map[string]string{dest: index}, func() error {
		_, err := m.store.UpdateMetadataSourceSyncState(ctx, id, database.MetadataSourceSyncState{
			SidecarPath: &dest, EntryCount: &count,
		})
		return err
	}); err != nil {
		return err
	}
	if m.logger != nil {
		m.logger.Info("metadata sidecar index rebuilt",
			"sourceId", id,
			"duration_ms", max(int64(1), time.Since(rebuildStart).Milliseconds()),
		)
	}
	return nil
}

func (m *Manager) loadSource(src database.MetadataSource) error {
	if !isValidSourceID(src.ID) {
		return ErrInvalidConfig
	}
	switch src.Kind {
	case KindOfflineSQLite:
		sidecar, err := m.OpenOfflineSidecar(src)
		if err != nil {
			return err
		}
		m.sidecars[src.ID] = sidecar
	case KindTagDictionary:
		dict, err := LoadTagDictionaryFile(m.dictionaryPath(src.ID))
		if err != nil {
			return err
		}
		m.dictionaries[src.ID] = dict
	case KindMappingPack:
		file, err := os.Open(m.mappingPath(src.ID))
		if err != nil {
			return err
		}
		defer file.Close()
		records, err := ParseMappingsNDJSON(file)
		if err != nil {
			return err
		}
		m.mappings[src.ID] = records
	}
	return nil
}

func (m *Manager) syncSource(ctx context.Context, src database.MetadataSource, force, scheduled bool, runID string) (bool, error) {
	client := m.client(ctx, 3*time.Hour)
	defer client.CloseIdleConnections()
	autoEnable := !scheduled && !src.Ready && !src.Enabled && src.LastUpdatedAt == ""
	if src.Kind == KindBangumiArchive {
		return m.syncBangumi(ctx, client, src, force, autoEnable, runID)
	}

	staging, err := os.MkdirTemp(m.root, ".sync-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(staging)
	now, ready := timestamp(), true
	state := database.MetadataSourceSyncState{Ready: &ready, LastUpdatedAt: &now}
	if autoEnable {
		state.Enabled = &ready
	}
	files := make(map[string]string)
	var dict *TagDictionary
	var mappings []MappingRecord
	switch src.Kind {
	case KindOfflineSQLite:
		skipped, err := m.syncOfflineSQLiteSource(ctx, client, &src, force, runID, staging, &state, files)
		if err != nil || skipped {
			return skipped, err
		}
	case KindTagDictionary:
		var skipped bool
		skipped, dict, err = m.syncTagDictionarySource(ctx, client, src, force, runID, staging, &state, files)
		if err != nil || skipped {
			return skipped, err
		}
	case KindMappingPack:
		mappings, err = m.syncMappingPackSource(ctx, client, src, runID, staging, &state, files)
		if err != nil {
			return false, err
		}
	default:
		return false, ErrInvalidConfig
	}
	m.setSyncPhase(runID, "syncing")
	return false, m.publishSync(ctx, src, staging, state, files, dict, mappings)
}

func (m *Manager) syncOfflineSQLiteSource(
	ctx context.Context,
	client *http.Client,
	src *database.MetadataSource,
	force bool,
	runID string,
	staging string,
	state *database.MetadataSourceSyncState,
	files map[string]string,
) (bool, error) {
	skipped, upstream, downloadedURL, err := m.prepareOfflineSQLiteUpstream(ctx, client, *src, force, runID, staging, state, files)
	if err != nil || skipped {
		return skipped, err
	}
	_, resolvedSchema, err := probeOfflineCatalogSQLite(ctx, upstream, src.SchemaType)
	if err != nil {
		return false, err
	}
	if isMirrorDisallowedSchema(resolvedSchema) && m.sourceUsesBlockedMirror(ctx, *src, downloadedURL) {
		return false, ErrInvalidConfig
	}
	if src.ImportCoversAuto {
		src.ImportCovers = resolvedSchema == SchemaKomgaSQLiteV1 || resolvedSchema == SchemaMangaBakaV2
		src.ImportCoversAuto = false
	}
	prevSchema := src.SchemaType
	if src.SchemaType == "" || strings.EqualFold(src.SchemaType, "auto") ||
		(src.SchemaType == SchemaMangaAlphaMetaV1 && resolvedSchema == SchemaMangaAlphaMetaV2) {
		src.SchemaType = resolvedSchema
	}
	src.TitleMode = normalizeResolvedSourceTitleMode(prevSchema, resolvedSchema, src.TitleMode)
	var indexed int64
	index := filepath.Join(staging, "index.db")
	m.setSyncPhase(runID, "indexing")
	err = BuildSidecarIndex(ctx, upstream, index, src.SchemaType, func(count int64) {
		indexed = count
		m.mu.Lock()
		m.updateSync(runID, func(run *SyncRun) { run.Indexed, run.IndexedEntries = count, count })
		m.mu.Unlock()
	})
	if err != nil {
		return false, err
	}
	sidecarPath := m.indexPath(src.ID)
	files[sidecarPath] = index
	state.SidecarPath, state.EntryCount = &sidecarPath, &indexed
	return false, nil
}

func (m *Manager) prepareOfflineSQLiteUpstream(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	force bool,
	runID string,
	staging string,
	state *database.MetadataSourceSyncState,
	files map[string]string,
) (bool, string, string, error) {
	if src.LocalPath != "" && filepath.Clean(src.LocalPath) != m.sqlitePath(src.ID) {
		upstream := m.upstreamPath(src)
		info, err := checkedLocalFile(upstream)
		if err != nil {
			return false, "", "", err
		}
		size := info.Size()
		state.FileSize = &size
		return false, upstream, "", nil
	}
	if src.SchemaType == SchemaMangaBakaV2 && src.ManifestURL != "" {
		return m.downloadMangaBakaUpstream(ctx, client, src, force, runID, staging, state, files)
	}
	if src.DownloadURL == "" && src.ReleaseAPIURL == "" {
		upstream := m.sqlitePath(src.ID)
		info, err := os.Stat(upstream)
		if err != nil || !info.Mode().IsRegular() {
			return false, "", "", ErrInvalidConfig
		}
		size := info.Size()
		state.FileSize = &size
		return false, upstream, "", nil
	}
	return m.downloadRemoteSQLiteUpstream(ctx, client, src, force, runID, staging, state, files)
}

func (m *Manager) downloadMangaBakaUpstream(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	force bool,
	runID string,
	staging string,
	state *database.MetadataSourceSyncState,
	files map[string]string,
) (bool, string, string, error) {
	snap, err := FetchMangaBakaSnapshot(ctx, client, src.ManifestURL)
	if err != nil {
		return false, "", "", err
	}
	if !force && src.Ready && snap.SHA256 != "" && strings.EqualFold(strings.TrimSpace(src.RemoteETag), "sha256:"+snap.SHA256) {
		return true, "", snap.DownloadURL, nil
	}
	if err := netguard.CheckDownload(ctx); err != nil {
		return true, "", snap.DownloadURL, err
	}
	upstream := filepath.Join(staging, "upstream.sqlite")
	out, err := DownloadAndExtractMangaBakaSQLite(ctx, client, snap, upstream, mangaBakaMaxDecompressedBytes, m.downloadProgressCallback(runID))
	if err != nil {
		return false, "", snap.DownloadURL, &SyncPhaseError{Phase: SyncPhaseDownload, Err: err}
	}
	etag := out.ETag
	if snap.SHA256 != "" {
		etag = "sha256:" + snap.SHA256
	}
	size := snap.Size
	if size <= 0 {
		size = out.DownloadedBytes
	}
	state.RemoteETag, state.RemoteLastMod, state.RemoteUpdatedAt = &etag, &out.LastModified, &snap.UpdatedAt
	state.LocalSHA256, state.FileSize = &out.SHA256, &size
	files[m.sqlitePath(src.ID)] = upstream
	return false, upstream, snap.DownloadURL, nil
}

func (m *Manager) downloadRemoteSQLiteUpstream(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	force bool,
	runID string,
	staging string,
	state *database.MetadataSourceSyncState,
	files map[string]string,
) (bool, string, string, error) {
	upstream := filepath.Join(staging, "upstream.sqlite")
	meta := m.repoSourceMetaFor(ctx, src)
	skipped, out, info, err := m.syncOfflineSQLiteWithMirror(ctx, client, src, meta, force, upstream, m.downloadProgressCallback(runID))
	if err != nil {
		return skipped, "", info.DownloadURL, err
	}
	if skipped {
		return true, "", info.DownloadURL, nil
	}
	etag, lastMod := firstNonEmpty(out.ETag, info.ETag), firstNonEmpty(out.LastModified, info.LastMod)
	size := info.Size
	if size <= 0 {
		size = out.DownloadedBytes
	}
	state.RemoteETag, state.RemoteLastMod, state.RemoteUpdatedAt = &etag, &lastMod, &info.UpdatedAt
	state.LocalSHA256, state.FileSize = &out.SHA256, &size
	files[m.sqlitePath(src.ID)] = upstream
	return false, upstream, info.DownloadURL, nil
}

func (m *Manager) downloadProgressCallback(runID string) DownloadProgressFunc {
	return func(downloaded, total, _ int64) {
		m.mu.Lock()
		m.updateSync(runID, func(run *SyncRun) { run.DownloadedBytes, run.TotalBytes = downloaded, total })
		m.mu.Unlock()
	}
}

func (m *Manager) syncTagDictionarySource(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	force bool,
	runID string,
	staging string,
	state *database.MetadataSourceSyncState,
	files map[string]string,
) (bool, *TagDictionary, error) {
	path := filepath.Join(staging, "dictionary.json")
	downloadURL := src.DownloadURL
	var info RemoteUpdateInfo
	if src.ReleaseAPIURL != "" {
		var err error
		info, err = CheckRemoteUpdate(ctx, client, src.DownloadURL, src.ReleaseAPIURL, src.AssetName,
			src.RemoteETag, src.RemoteLastMod, src.FileSize, src.RemoteUpdatedAt)
		if err != nil {
			return false, nil, err
		}
		if src.Ready && !force && !info.HasUpdate {
			return true, nil, nil
		}
		downloadURL = info.DownloadURL
	}
	out, err := downloadAndDecompressToFileWithLimit(ctx, client, downloadURL, src.Compression, path, maxTagDictBytes, nil)
	if err != nil {
		return false, nil, &SyncPhaseError{Phase: SyncPhaseDownload, Err: err, ReleaseAPIErr: info.fallbackAPIErr}
	}
	m.setSyncPhase(runID, "indexing")
	dict, err := LoadTagDictionaryFile(path)
	if err != nil {
		return false, nil, err
	}
	if dict.Len() == 0 {
		return false, nil, ErrInvalidConfig
	}
	count, size := int64(dict.Len()), out.DownloadedBytes
	if digest := strings.TrimPrefix(strings.ToLower(info.Digest), "sha256:"); len(digest) == 64 && digest != out.DownloadSHA256 {
		return false, nil, errors.New("metadata download checksum mismatch")
	}
	etag, lastMod := firstNonEmpty(out.ETag, info.ETag), firstNonEmpty(out.LastModified, info.LastMod)
	state.EntryCount, state.FileSize, state.LocalSHA256 = &count, &size, &out.SHA256
	state.RemoteETag, state.RemoteLastMod, state.RemoteUpdatedAt = &etag, &lastMod, &info.UpdatedAt
	files[m.dictionaryPath(src.ID)] = path
	return false, dict, nil
}

func (m *Manager) syncMappingPackSource(
	ctx context.Context,
	client *http.Client,
	src database.MetadataSource,
	runID string,
	staging string,
	state *database.MetadataSourceSyncState,
	files map[string]string,
) ([]MappingRecord, error) {
	mappings, err := m.downloadMappings(ctx, client, src, staging)
	if err != nil {
		return nil, err
	}
	m.setSyncPhase(runID, "indexing")
	ndjson, err := SanitizeAndExportMappings(mappings, ExportMappingsOptions{IncludeNSFW: true})
	if err != nil {
		return nil, err
	}
	if int64(len(ndjson)) > maxMappingsStreamBytes {
		return nil, errors.New("combined mapping packs exceed the size limit")
	}
	mappings, err = ParseMappingsNDJSON(bytes.NewReader(ndjson))
	if err != nil {
		return nil, err
	}
	count, size := int64(len(mappings)), int64(len(ndjson))
	state.EntryCount, state.FileSize = &count, &size
	path := filepath.Join(staging, "mappings.ndjson")
	if err := os.WriteFile(path, ndjson, 0o600); err != nil {
		return nil, err
	}
	files[m.mappingPath(src.ID)] = path
	return mappings, nil
}

func (m *Manager) publishSync(ctx context.Context, src database.MetadataSource, staging string, state database.MetadataSourceSyncState, files map[string]string, dict *TagDictionary, mappings []MappingRecord) error {
	previous, err := m.store.GetMetadataSource(ctx, src.ID)
	if err != nil {
		return err
	}
	setOption(&src.LastUpdatedAt, state.LastUpdatedAt)
	return m.publishSource(ctx, src, previous, staging, files, func() error {
		if src.Kind == KindOfflineSQLite {
			setOption(&src.Enabled, state.Enabled)
			setOption(&src.Ready, state.Ready)
			setOption(&src.EntryCount, state.EntryCount)
			setOption(&src.SidecarPath, state.SidecarPath)
			setOption(&src.FileSize, state.FileSize)
			setOption(&src.LocalSHA256, state.LocalSHA256)
			setOption(&src.RemoteETag, state.RemoteETag)
			setOption(&src.RemoteLastMod, state.RemoteLastMod)
			setOption(&src.RemoteUpdatedAt, state.RemoteUpdatedAt)
			_, err := m.store.UpsertMetadataSource(ctx, src)
			return err
		}
		var mappingSources []database.MetadataSource
		if src.Kind == KindMappingPack {
			mappingSources, err = m.store.ListMetadataSources(ctx, KindMappingPack)
			if err != nil {
				return err
			}
		}
		saved, err := m.store.UpdateMetadataSourceSyncState(ctx, src.ID, state)
		if err != nil {
			return err
		}
		switch src.Kind {
		case KindTagDictionary:
			m.dictionaries[src.ID] = dict
		case KindMappingPack:
			m.mappings[src.ID] = mappings
			for i := range mappingSources {
				if mappingSources[i].ID == src.ID {
					mappingSources[i] = saved
				}
			}
			m.rebuildMappings(mappingSources)
		}
		return nil
	})
}

func (m *Manager) publishSource(ctx context.Context, src, previous database.MetadataSource, staging string, files map[string]string, commit func() error) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.closed {
		return ErrUnavailable
	}
	if src.Kind == KindOfflineSQLite {
		m.unloadSource(src.ID)
	}
	var undo []func() error
	var publication string
	defer func() {
		if err == nil {
			return
		}
		if src.Kind == KindOfflineSQLite {
			m.unloadSource(src.ID)
		}
		var rollbackErr error
		for i := len(undo) - 1; i >= 0; i-- {
			rollbackErr = errors.Join(rollbackErr, undo[i]())
		}
		err = errors.Join(err, rollbackErr)
		if rollbackErr == nil && previous.Kind == KindOfflineSQLite && previous.Ready {
			err = errors.Join(err, m.loadSource(previous))
		}
	}()
	destinations := slices.Sorted(maps.Keys(files))
	if files[m.sqlitePath(src.ID)] != "" && files[m.indexPath(src.ID)] != "" {
		// Keep both backups until the main database has recorded the publication.
		var err error
		publication, err = m.prepareSourcePublication(src)
		if err != nil {
			return err
		}
		undo = append(undo, func() error { return m.rollbackSourcePublication(src.ID, publication) })
		destinations = m.sourceArtifacts(src.ID)
	}
	for _, dest := range destinations {
		file := files[dest]
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if publication != "" {
			if err := os.Rename(file, dest); err != nil {
				return err
			}
			continue
		}
		backup := filepath.Join(staging, filepath.Base(dest)+".backup")
		hasBackup, err := backUpArtifact(dest, backup)
		if err != nil {
			return err
		}
		if err := os.Rename(file, dest); err != nil {
			return err
		}
		undo = append(undo, func() error {
			if hasBackup {
				return os.Rename(backup, dest)
			}
			return os.Remove(dest)
		})
	}
	if src.Kind == KindOfflineSQLite {
		if err := m.loadSource(src); err != nil {
			return err
		}
	}
	if err := commit(); err != nil {
		return err
	}
	if publication != "" {
		if err := clearSourcePublication(publication); err != nil && m.logger != nil {
			m.logger.Warn("metadata publication cleanup failed", "sourceId", src.ID, "error", DescribeError(err))
		}
	}
	m.invalidateFallbackCoverCacheLocked()
	if src.Kind == KindOfflineSQLite && m.sidecars[src.ID].Schema() == SchemaGalleryV1 {
		if previous.ID != "" && previous.TitleMode != src.TitleMode {
			m.queueGalleryTitleRefreshLocked()
		}
		m.wakeGalleryWorker()
	}
	return nil
}

const sourcePublicationPrefix = ".publish-"
const sourcePublicationMarker = "updated-at"

func (m *Manager) sourceArtifacts(id string) []string {
	return []string{m.sqlitePath(id), m.indexPath(id)}
}

func (m *Manager) prepareSourcePublication(src database.MetadataSource) (string, error) {
	if src.LastUpdatedAt == "" {
		return "", ErrInvalidConfig
	}
	dir := filepath.Join(m.root, sourcePublicationPrefix+src.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	prepared := false
	defer func() {
		if !prepared {
			_ = os.RemoveAll(dir)
		}
	}()
	for _, dest := range m.sourceArtifacts(src.ID) {
		if _, err := backUpArtifact(dest, filepath.Join(dir, filepath.Base(dest))); err != nil {
			return "", err
		}
	}
	marker := filepath.Join(dir, sourcePublicationMarker)
	if err := os.WriteFile(marker+".tmp", []byte(src.LastUpdatedAt), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(marker+".tmp", marker); err != nil {
		return "", err
	}
	prepared = true
	return dir, nil
}

func (m *Manager) rollbackSourcePublication(id, dir string) error {
	for _, dest := range m.sourceArtifacts(id) {
		backup := filepath.Join(dir, filepath.Base(dest))
		replacement := backup + ".restore"
		if err := removeIfPresent(replacement); err != nil {
			return err
		}
		// Keep the backup intact if recovery itself is interrupted.
		var err error
		if present, backupErr := backUpArtifact(backup, replacement); backupErr != nil {
			err = backupErr
		} else if present {
			err = os.Rename(replacement, dest)
		} else {
			err = removeIfPresent(dest)
		}
		if err != nil {
			return err
		}
	}
	return clearSourcePublication(dir)
}

func (m *Manager) recoverSourcePublications(ctx context.Context) error {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), sourcePublicationPrefix)
		if !ok || !entry.IsDir() || !isValidSourceID(id) {
			continue
		}
		dir := filepath.Join(m.root, entry.Name())
		stamp, err := os.ReadFile(filepath.Join(dir, sourcePublicationMarker))
		if errors.Is(err, os.ErrNotExist) {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		src, err := m.store.GetMetadataSource(ctx, id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && src.LastUpdatedAt == string(stamp) {
			err = clearSourcePublication(dir)
		} else {
			err = m.rollbackSourcePublication(id, dir)
		}
		if err != nil {
			return fmt.Errorf("recover metadata publication %s: %w", id, err)
		}
	}
	return nil
}

func clearSourcePublication(dir string) error {
	// Remove the marker before deleting the backups so cleanup can be retried.
	if err := removeIfPresent(filepath.Join(dir, sourcePublicationMarker)); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Keep the currently published inode in place until the replacement is ready.
func backUpArtifact(src, dest string) (bool, error) {
	if err := os.Link(src, dest); err == nil {
		return true, nil
	}
	in, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	_, copyErr := io.Copy(out, in)
	return true, errors.Join(copyErr, out.Close())
}

func (m *Manager) syncBangumi(ctx context.Context, client *http.Client, src database.MetadataSource, force, autoEnable bool, runID string) (bool, error) {
	if m.bangumi == nil {
		return false, ErrUnavailable
	}
	source, custom := bangumi.ArchiveSourceCustom, src.ManifestURL
	switch src.ManifestURL {
	case "", bangumi.ArchiveSourceZH, bangumi.ChineseArchiveMetaURL:
		source, custom = bangumi.ArchiveSourceZH, ""
	case bangumi.ArchiveSourceOfficial, bangumi.OfficialArchiveMetaURL:
		source, custom = bangumi.ArchiveSourceOfficial, ""
	}
	// All subscriptions using Bangumi share a single archive.
	st, err := m.bangumi.UpdateArchiveFromSource(ctx, source, custom, force, client)
	if err != nil {
		return false, err
	}
	m.setSyncPhase(runID, "syncing")
	skipped := st.LastCheckResult == "up_to_date"
	state := database.MetadataSourceSyncState{
		Ready: &st.Ready, EntryCount: &st.SubjectCount, LastUpdatedAt: &st.ImportedAt,
	}
	if autoEnable && !skipped {
		enabled := true
		state.Enabled = &enabled
	}
	_, err = m.store.UpdateMetadataSourceSyncState(ctx, src.ID, state)
	if err == nil && !skipped {
		m.InvalidateFallbackCoverCache()
	}
	return skipped, err
}

func (m *Manager) downloadMappings(ctx context.Context, client *http.Client, src database.MetadataSource, staging string) ([]MappingRecord, error) {
	if err := netguard.CheckDownload(ctx); err != nil {
		return nil, err
	}
	urls := []string{src.DownloadURL}
	if src.ManifestURL != "" {
		var index struct {
			Packs []json.RawMessage `json:"packs"`
		}
		resp, err := fetchMetadataJSON(ctx, client, src.ManifestURL, MaxRepoManifestBytes, &index)
		if err != nil {
			return nil, err
		}
		if len(index.Packs) > 128 {
			return nil, ErrInvalidConfig
		}
		urls = nil
		for _, raw := range index.Packs {
			var path string
			if json.Unmarshal(raw, &path) != nil {
				var pack struct {
					URL         string `json:"url"`
					DownloadURL string `json:"downloadUrl"`
					Path        string `json:"path"`
				}
				if err := json.Unmarshal(raw, &pack); err != nil {
					return nil, err
				}
				path = firstNonEmpty(pack.DownloadURL, pack.URL, pack.Path)
			}
			ref, err := url.Parse(strings.TrimSpace(path))
			if err != nil || path == "" {
				return nil, ErrInvalidConfig
			}
			urls = append(urls, resp.ResolveReference(ref).String())
		}
	}
	var records []MappingRecord
	var size int64
	for _, packURL := range urls {
		if err := netguard.CheckDownload(ctx); err != nil {
			return nil, err
		}
		path := filepath.Join(staging, "pack")
		out, err := downloadAndDecompressToFileWithLimit(ctx, client, packURL, src.Compression, path, maxMappingsStreamBytes, nil)
		if err != nil {
			return nil, err
		}
		size += out.DecompressedBytes
		if size > maxMappingsStreamBytes {
			return nil, errors.New("combined mapping packs exceed the size limit")
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		part, err := ParseMappingsNDJSON(file)
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		records = append(records, part...)
	}
	return records, nil
}

func fetchMetadataJSON(ctx context.Context, client *http.Client, rawURL string, limit int64, dst any) (*url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", repoUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Op: "fetch metadata JSON"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("metadata JSON exceeds size limit")
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return nil, err
	}
	if resp.Request != nil {
		return resp.Request.URL, nil
	}
	return req.URL, nil
}
