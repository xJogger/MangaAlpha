package extmeta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const galleryTitleRefreshKey = "extmeta.gallery_title_refresh_v1"

type GalleryTitleRefreshOptions struct {
	SourceID string
}

type galleryTitleEntry struct {
	title, jpn string
	chinese    bool
}

// RefreshGalleryTitles recalculates only the three title fields from offline metadata.
func (m *Manager) RefreshGalleryTitles(ctx context.Context, opts GalleryTitleRefreshOptions) (int, error) {
	if err := checkAdmin(ctx); err != nil {
		return 0, err
	}
	if opts.SourceID != "" {
		return m.refreshGallerySource(ctx, opts.SourceID)
	}
	sources, err := m.store.ListMetadataSources(ctx, KindOfflineSQLite)
	if err != nil {
		return 0, err
	}
	var total int
	var refreshErr error
	for _, src := range sources {
		if src.SchemaType != SchemaGalleryV1 || !src.Ready {
			continue
		}
		count, err := m.refreshGallerySource(ctx, src.ID)
		total += count
		if err != nil && !errors.Is(err, ErrUnavailable) {
			refreshErr = errors.Join(refreshErr, err)
		}
	}
	return total, refreshErr
}

func (m *Manager) refreshGallerySource(ctx context.Context, id string) (int, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0, ErrUnavailable
	}
	if m.activeTitleRefresh[id] {
		m.mu.Unlock()
		return 0, ErrBusy
	}
	m.activeTitleRefresh[id] = true
	m.wg.Add(1)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.activeTitleRefresh, id)
		m.mu.Unlock()
		m.wg.Done()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()

	total, after := 0, ""
	var original *SidecarStore
	var mode string
	conflicts := 0
	for {
		next, count, err := func() (string, int, error) {
			// Keep the SQLite handles and source policy stable for this batch.
			sidecar, err := m.rlockSidecar(ctx, id)
			if err != nil {
				return "", 0, err
			}
			defer m.mu.RUnlock()
			src, err := m.store.GetMetadataSource(ctx, id)
			if err != nil {
				return "", 0, err
			}
			if sidecar == nil || !src.Ready {
				return "", 0, ErrUnavailable
			}
			if sidecar.Schema() != SchemaGalleryV1 {
				return "", 0, ErrInvalidConfig
			}
			if original == nil {
				original, mode = sidecar, src.TitleMode
			} else if original != sidecar || mode != src.TitleMode {
				return "", 0, ErrBusy
			}
			return m.refreshGalleryTitleBatch(ctx, sidecar, mode, after)
		}()
		total += count
		if errors.Is(err, database.ErrMetadataChanged) && conflicts < 3 {
			conflicts++
			continue
		}
		conflicts = 0
		if err != nil || next == "" {
			return total, err
		}
		after = next
	}
}

func (m *Manager) refreshGalleryTitleBatch(ctx context.Context, sidecar *SidecarStore, mode, after string) (string, int, error) {
	rows, err := m.store.ListGalleryTitleRows(ctx, sidecar.sourceID, after)
	if err != nil || len(rows) == 0 {
		return "", 0, err
	}
	entries, err := sidecar.galleryTitleEntries(ctx, rows)
	if err != nil {
		return "", 0, err
	}
	var updates, inheritedUpdates []database.GalleryTitleUpdate
	members := make(map[string][]string)
	projected := make(map[string]database.GalleryTitleUpdate)
	for _, row := range rows {
		entry, ok := entries[row.EntryID]
		if !ok {
			continue
		}
		update, err := projectGalleryTitle(row, entry, mode, sidecar.sourceID)
		if err != nil {
			return "", 0, err
		}
		if galleryTitleChanged(update) {
			updates = append(updates, update)
		}
		if update.Title != "" && update.TitleSourceProjection == sidecar.sourceID+"\n"+update.Title && !row.TitleLocked {
			titles := []string{row.Title, update.Title, strings.TrimSpace(entry.title), strings.TrimSpace(entry.jpn)}
			if mode != "" && mode != "zh_clean" {
				zhTitle, _ := galleryDisplayTitles("zh_clean", row.Name, entry.title, entry.jpn, entry.chinese)
				titles = append(titles, zhTitle)
			}
			members[row.SeriesID] = titles
			projected[row.SeriesID] = update
		}
	}
	if len(members) > 0 {
		inherited, err := m.store.ListInheritedGalleryTitleRows(ctx, sidecar.sourceID, members)
		if err != nil {
			return "", 0, err
		}
		for _, row := range inherited {
			if !galleryOwnsTitle(row, sidecar.sourceID) {
				continue
			}
			member := projected[row.EntryID]
			entry := entries[member.Before.EntryID]
			_, aliases := galleryDisplayTitles(mode, member.Before.Name, entry.title, entry.jpn, entry.chinese)
			update, err := updateGalleryTitleFields(row, member.Title, aliases, true)
			if err != nil {
				return "", 0, err
			}
			if !row.TitleLocked {
				update.TitleSourceProjection = sidecar.sourceID + "\n" + update.Title
			}
			if galleryTitleChanged(update) {
				update.Member = &member.Before
				inheritedUpdates = append(inheritedUpdates, update)
			}
		}
	}
	// Validate inherited changes against the member's previous title before
	// updating the member. A retried batch can still find an unmodified child.
	updates = append(inheritedUpdates, updates...)
	count, err := m.store.ApplyGalleryTitleUpdates(ctx, updates)
	if err == nil && count != len(updates) {
		err = database.ErrMetadataChanged
	}
	return rows[len(rows)-1].SeriesID, count, err
}

func galleryTitleChanged(update database.GalleryTitleUpdate) bool {
	row := update.Before
	return update.Title != row.Title || update.TitleSort != row.TitleSort || update.Aliases != row.Aliases ||
		update.TitleSourceProjection != row.TitleSourceProjection
}

func galleryOwnsTitle(row database.GalleryTitleRow, sourceID string) bool {
	owner, projection, recorded := strings.Cut(row.TitleSourceProjection, "\n")
	if recorded && projection == row.Title {
		return owner == sourceID
	}
	return !row.HigherMatch || strings.TrimSpace(row.Title) == ""
}

func projectGalleryTitle(row database.GalleryTitleRow, entry galleryTitleEntry, mode, sourceID string) (database.GalleryTitleUpdate, error) {
	title, aliases := galleryDisplayTitles(mode, row.Name, entry.title, entry.jpn, entry.chinese)
	ownsTitle := galleryOwnsTitle(row, sourceID)
	if !ownsTitle || row.TitleLocked {
		if title != "" && title != row.Title {
			aliases = mergeGalleryAliases(aliases, []database.AlternateTitle{{Title: title}})
		}
	}
	update, err := updateGalleryTitleFields(row, title, aliases, ownsTitle)
	if ownsTitle && !row.TitleLocked && update.Title != "" {
		update.TitleSourceProjection = sourceID + "\n" + update.Title
	}
	return update, err
}

func updateGalleryTitleFields(row database.GalleryTitleRow, title string, aliases []database.AlternateTitle, ownsTitle bool) (database.GalleryTitleUpdate, error) {
	update := database.GalleryTitleUpdate{Before: row, Title: row.Title, TitleSort: row.TitleSort, Aliases: row.Aliases, TitleSourceProjection: row.TitleSourceProjection}
	if ownsTitle && title != "" {
		if !row.TitleLocked {
			update.Title = title
		}
		if !row.SortLocked {
			update.TitleSort = update.Title
		}
	}
	if !row.AliasesLocked && (len(aliases) > 0 || update.Title != row.Title) {
		var existing []database.AlternateTitle
		if err := json.Unmarshal([]byte(row.Aliases), &existing); err != nil {
			return update, err
		}
		merged := make([]database.AlternateTitle, 0, len(existing)+len(aliases))
		for _, alias := range existing {
			if alias.Title != update.Title || alias.Label != "" {
				merged = append(merged, alias)
			}
		}
		for _, alias := range aliases {
			if alias.Title != update.Title {
				merged = mergeGalleryAliases(merged, []database.AlternateTitle{alias})
			}
		}
		if !slices.Equal(existing, merged) {
			data, err := json.Marshal(merged)
			if err != nil {
				return update, err
			}
			update.Aliases = string(data)
		}
	}
	return update, nil
}

func (s *SidecarStore) galleryTitleEntries(ctx context.Context, series []database.GalleryTitleRow) (map[string]galleryTitleEntry, error) {
	var ids []int64
	for _, row := range series {
		if id, err := strconv.ParseInt(row.EntryID, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	batch, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	tables, err := listSQLiteTables(ctx, s.upstreamDB)
	if err != nil {
		return nil, err
	}
	chinese := "0"
	if tables["gid_tid"] && tables["tag"] {
		chinese = `EXISTS (SELECT 1 FROM gid_tid gt JOIN tag t ON t.id=gt.tid
		                   WHERE gt.gid=g.gid AND trim(t.name)='language:chinese' COLLATE NOCASE)`
	}
	rows, err := s.upstreamDB.QueryContext(ctx, `
SELECT gid,COALESCE(title,''),COALESCE(title_jpn,''),`+chinese+`
FROM gallery g WHERE gid IN (SELECT value FROM json_each(?))`, string(batch))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make(map[string]galleryTitleEntry, len(ids))
	for rows.Next() {
		var gid int64
		var entry galleryTitleEntry
		if err := rows.Scan(&gid, &entry.title, &entry.jpn, &entry.chinese); err != nil {
			return nil, err
		}
		entries[strconv.FormatInt(gid, 10)] = entry
	}
	return entries, rows.Err()
}

// StartGalleryMaintenance runs the upgrade after the HTTP listener is bound.
func (m *Manager) StartGalleryMaintenance() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startGalleryWorkerLocked()
}

// RefreshGalleryTitlesAsync catches up after a library is re-enabled.
func (m *Manager) RefreshGalleryTitlesAsync() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.closed {
		m.galleryRefreshRequested = true
		m.queueGalleryTitleRefreshLocked()
	}
}

func (m *Manager) startGalleryWorkerLocked() {
	if m.closed || m.galleryWorker {
		return
	}
	m.galleryWorker = true
	m.wg.Go(func() {
		for {
			err := m.runGalleryMaintenance(m.ctx)
			var retry <-chan time.Time
			var timer *time.Timer
			if err != nil && m.ctx.Err() == nil {
				timer = time.NewTimer(5 * time.Second)
				retry = timer.C
				if !errors.Is(err, ErrBusy) && m.logger != nil {
					m.logger.Warn("gallery title maintenance will retry", "error", DescribeError(err))
				}
			}
			select {
			case <-m.ctx.Done():
			case <-m.galleryWake:
			case <-retry:
			}
			if timer != nil {
				timer.Stop()
			}
			if m.ctx.Err() != nil {
				return
			}
		}
	})
}

func (m *Manager) queueGalleryTitleRefreshLocked() {
	m.startGalleryWorkerLocked()
	m.wakeGalleryWorker()
}

func (m *Manager) wakeGalleryWorker() {
	select {
	case m.galleryWake <- struct{}{}:
	default:
	}
}

func (m *Manager) runGalleryMaintenance(ctx context.Context) (err error) {
	value, err := m.store.GetSetting(ctx, galleryTitleRefreshKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	pending := []string{}
	if errors.Is(err, sql.ErrNoRows) {
		sources, err := m.store.ListMetadataSources(ctx, KindOfflineSQLite)
		if err != nil {
			return err
		}
		for _, src := range sources {
			if src.SchemaType == SchemaGalleryV1 {
				pending = append(pending, src.ID)
				m.prepareGalleryDictionary(ctx, src.ID, true)
			}
		}
		if err := m.saveGalleryRefreshPending(ctx, pending); err != nil {
			return err
		}
	} else if err := json.Unmarshal([]byte(value), &pending); err != nil {
		return err
	}
	configured, err := m.store.GalleryTitlePolicies(ctx)
	if err != nil {
		return err
	}
	for _, id := range pending {
		if _, ok := configured[id]; !ok {
			configured[id] = ""
		}
	}
	m.mu.Lock()
	refreshReady := m.galleryRefreshRequested
	m.galleryRefreshRequested = false
	m.mu.Unlock()
	var retryErr error
	if refreshReady {
		defer func() {
			if err != nil {
				m.mu.Lock()
				m.galleryRefreshRequested = true
				m.mu.Unlock()
			}
		}()
		sources, err := m.store.ListMetadataSources(ctx, KindOfflineSQLite)
		if err != nil {
			return err
		}
		for _, src := range sources {
			if _, queued := configured[src.ID]; !queued && src.SchemaType == SchemaGalleryV1 && src.Ready {
				configured[src.ID] = ""
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(configured)) {
		_, err := m.refreshGallerySource(ctx, id)
		switch {
		case errors.Is(err, ErrUnavailable):
			continue
		case err == nil, errors.Is(err, sql.ErrNoRows), errors.Is(err, ErrInvalidConfig):
			if index := slices.Index(pending, id); index >= 0 {
				pending = slices.Delete(pending, index, index+1)
				if err := m.saveGalleryRefreshPending(ctx, pending); err != nil {
					return err
				}
			}
			if token := configured[id]; token != "" {
				if err := m.store.CompleteGalleryTitlePolicy(ctx, id, token); err != nil {
					return err
				}
			}
		default:
			retryErr = errors.Join(retryErr, err)
		}
	}
	return retryErr
}

func (m *Manager) saveGalleryRefreshPending(ctx context.Context, pending []string) error {
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	return m.store.SetSetting(ctx, galleryTitleRefreshKey, string(data))
}
