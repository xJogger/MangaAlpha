package extmeta

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	defaultIngestScrapeDebounce = 2 * time.Second
	maxPendingIngestSeries      = 2000
)

// ScrapeSeriesIDsOffline enqueues seriesIDs for purely offline (allowOnline=false),
// zero-unpack cooperative micro-scraping. Calls arriving within the 2-second coalescing
// window are deduplicated in a bounded set (cap 2000).
//
// Cooperation contract:
//   - If a full/manual StartMultiScrape is running, IDs are kept in pendingIngestSeries
//     and automatically executed as soon as executeScrape completes.
//   - If an administrator invokes StartMultiScrape while a micro-scrape is running, the
//     micro-scrape yields immediately and requeues all unprocessed IDs so StartMultiScrape
//     never encounters ErrBusy.
//   - Micro-scrapes never insert rows into bangumi_scrape_runs and strictly preserve
//     manual/agent bindings and locked fields. INVARIANT(§5.7)
func (m *Manager) ScrapeSeriesIDsOffline(ctx context.Context, seriesIDs []string) {
	if m == nil || len(seriesIDs) == 0 {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if m.pendingIngestSeries == nil {
		m.pendingIngestSeries = make(map[string]struct{})
	}
	added := 0
	for _, rawID := range seriesIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, exists := m.pendingIngestSeries[id]; exists {
			continue
		}
		if len(m.pendingIngestSeries) >= maxPendingIngestSeries {
			break
		}
		m.pendingIngestSeries[id] = struct{}{}
		added++
	}
	if added == 0 && len(m.pendingIngestSeries) == 0 {
		return
	}
	m.startIngestWorkerLocked()
	m.wakeIngestWorker()
}

func (m *Manager) setIngestDebounceForTest(d time.Duration) {
	m.mu.Lock()
	m.ingestDebounce = d
	m.mu.Unlock()
}

func (m *Manager) setIngestHookForTest(fn func(context.Context, string)) {
	m.mu.Lock()
	m.ingestHookForTest = fn
	m.mu.Unlock()
}

func (m *Manager) pendingIngestCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.pendingIngestSeries)
}

func (m *Manager) startIngestWorkerLocked() {
	if m.closed || m.ingestWorker {
		return
	}
	m.ingestWorker = true
	m.wg.Go(m.ingestWorkerLoop)
}

func (m *Manager) wakeIngestWorker() {
	select {
	case m.ingestWake <- struct{}{}:
	default:
	}
}

// preemptIngestScrapeLocked cancels an in-flight micro-scrape so StartMultiScrape can run
// without ErrBusy. Caller must hold m.mu.Lock().
func (m *Manager) preemptIngestScrapeLocked() <-chan struct{} {
	if m.ingestCancel != nil {
		m.ingestCancel()
	}
	return m.ingestDone
}

// resumeIngestScrapeLocked wakes queued micro-scrape work after executeScrape finishes.
// Caller must hold m.mu.Lock().
func (m *Manager) resumeIngestScrapeLocked() {
	if m.closed || len(m.pendingIngestSeries) == 0 {
		return
	}
	m.ingestImmediate = true
	m.startIngestWorkerLocked()
	m.wakeIngestWorker()
}

func (m *Manager) ingestWorkerLoop() {
	for {
		// Phase 1: wait for pending series IDs and an idle manual scrape slot.
		m.mu.Lock()
		for !m.closed && (len(m.pendingIngestSeries) == 0 || m.scrapeCancel != nil) {
			m.mu.Unlock()
			select {
			case <-m.ctx.Done():
				return
			case <-m.ingestWake:
			}
			m.mu.Lock()
		}
		if m.closed {
			m.mu.Unlock()
			return
		}
		immediate := m.ingestImmediate || len(m.pendingIngestSeries) >= maxPendingIngestSeries
		m.ingestImmediate = false
		debounce := m.ingestDebounce
		if debounce <= 0 {
			debounce = defaultIngestScrapeDebounce
		}
		m.mu.Unlock()

		// Phase 2: coalesce incoming series IDs over the debounce window unless flushing immediately.
		if !immediate {
			timer := time.NewTimer(debounce)
			waiting := true
			for waiting {
				select {
				case <-m.ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
					waiting = false
				case <-m.ingestWake:
					m.mu.RLock()
					flushNow := m.closed || m.ingestImmediate || m.scrapeCancel != nil || len(m.pendingIngestSeries) >= maxPendingIngestSeries
					m.mu.RUnlock()
					if flushNow {
						if !timer.Stop() {
							select {
							case <-timer.C:
							default:
							}
						}
						waiting = false
					}
				}
			}
		}

		// Phase 3: atomically verify manual scrape is idle and claim a batch.
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		if m.scrapeCancel != nil || len(m.pendingIngestSeries) == 0 {
			m.mu.Unlock()
			continue
		}
		batch := make([]string, 0, len(m.pendingIngestSeries))
		for id := range m.pendingIngestSeries {
			batch = append(batch, id)
		}
		clear(m.pendingIngestSeries)
		slices.Sort(batch)

		runCtx, runCancel := context.WithCancel(m.ctx)
		done := make(chan struct{})
		m.ingestCancel = runCancel
		m.ingestDone = done
		m.mu.Unlock()

		// Phase 4: run purely offline micro-scrape pass.
		unprocessed := m.runIngestScrapeBatch(runCtx, batch)

		// Phase 5: release active slot and requeue any preempted/unprocessed IDs.
		runCancel()
		m.mu.Lock()
		for _, id := range unprocessed {
			if _, exists := m.pendingIngestSeries[id]; exists {
				continue
			}
			if len(m.pendingIngestSeries) >= maxPendingIngestSeries {
				break
			}
			m.pendingIngestSeries[id] = struct{}{}
		}
		m.ingestCancel = nil
		m.ingestDone = nil
		close(done)
		hasMore := !m.closed && len(m.pendingIngestSeries) > 0 && m.scrapeCancel == nil
		m.mu.Unlock()

		if hasMore {
			m.wakeIngestWorker()
		}
	}
}

type ingestTarget struct {
	scrapeSeries
	bgmCoverURL    string
	extSourceID    string
	extEntryID     string
	seriesNSFW     bool
	seriesNSFWLock bool
}

func (m *Manager) loadIngestTargets(ctx context.Context, seriesIDs []string, plan scrapePlan) (map[string]ingestTarget, error) {
	if len(seriesIDs) == 0 {
		return nil, nil
	}
	var komgaLibraries []string
	for libID, chain := range plan.chains {
		for _, link := range chain {
			if link.Enabled && plan.readySidecars[link.SourceID] == SchemaKomgaSQLiteV1 {
				komgaLibraries = append(komgaLibraries, libID)
				break
			}
		}
	}
	if komgaLibraries == nil {
		komgaLibraries = []string{}
	}
	komgaJSON, err := json.Marshal(komgaLibraries)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ingestTarget, len(seriesIDs))
	for chunk := range slices.Chunk(seriesIDs, 400) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		idsJSON, err := json.Marshal(chunk)
		if err != nil {
			return nil, err
		}
		if err := func() error {
			rows, err := m.store.DB().QueryContext(ctx, `
SELECT s.id,s.library_id,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.books_count,
       CASE WHEN s.library_id IN (SELECT value FROM json_each(?))
              AND NOT EXISTS (SELECT 1 FROM books WHERE series_id=s.id LIMIT 1 OFFSET 1)
            THEN coalesce((SELECT name FROM books WHERE series_id=s.id LIMIT 1),'')
            ELSE '' END,
       coalesce(sm.ext_cover_url,''),
       (coalesce(sm.bgm_subject_id,0)>0 OR coalesce(sm.ext_entry_id,'')<>''),
       coalesce(sm.bgm_subject_id,0),
       coalesce(sm.match_origin,''),
       coalesce(sm.bgm_cover_url,''),
       coalesce(sm.ext_source_id,''),
       coalesce(sm.ext_entry_id,''),
       coalesce(sm.is_nsfw,0),
       coalesce(sm.nsfw_lock,0)
FROM series s
JOIN libraries l ON l.id=s.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.id IN (SELECT value FROM json_each(?)) AND coalesce(l.provider_type,'')<>'remote_ma' AND `+topLevelLibraryFilter, string(komgaJSON), string(idsJSON))
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var t ingestTarget
				var extCoverURL string
				if scanErr := rows.Scan(
					&t.series.ID, &t.series.LibraryID, &t.series.Name, &t.series.RelativePath,
					&t.series.OneShot, &t.series.OneShotOverride, &t.series.BooksCount,
					&t.singleBookName, &extCoverURL, &t.bound, &t.subjectID, &t.origin,
					&t.bgmCoverURL, &t.extSourceID, &t.extEntryID, &t.seriesNSFW, &t.seriesNSFWLock,
				); scanErr != nil {
					return scanErr
				}
				t.coverSHA1 = ExtractThumbSHA1(extCoverURL)
				out[t.series.ID] = t
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (m *Manager) runIngestScrapeBatch(ctx context.Context, seriesIDs []string) []string {
	if len(seriesIDs) == 0 {
		return nil
	}
	ctx = database.WithAutomaticMetadata(ctx)
	plan, err := m.scrapePlan(ctx)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return seriesIDs
		}
		return nil
	}
	bgmReady := m.bangumi != nil && m.bangumi.ArchiveStatus().Ready
	targets, err := m.loadIngestTargets(ctx, seriesIDs, plan)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return seriesIDs
		}
		return nil
	}

	for i, sid := range seriesIDs {
		if ctx.Err() != nil {
			return seriesIDs[i:]
		}
		m.mu.RLock()
		hook := m.ingestHookForTest
		m.mu.RUnlock()
		if hook != nil {
			hook(ctx, sid)
			if ctx.Err() != nil {
				return seriesIDs[i:]
			}
		}

		target, ok := targets[sid]
		if !ok {
			continue
		}
		if !plan.hasReadyChain(target.series.LibraryID, bgmReady) {
			continue
		}

		if !target.bound && target.origin != "manual" && target.origin != "agent" {
			hits, bangumiAmbiguous, err := m.matchOffline(ctx, target.scrapeSeries, plan, false)
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return seriesIDs[i:]
			}
			if err != nil {
				continue
			}
			if len(hits) > 0 {
				_, _, err = m.applyOfflineHits(ctx, target.series, hits, false, &target.subjectID)
			} else if bangumiAmbiguous != nil {
				inferred := bangumi.InferPathNSFW(target.series.Name, target.series.RelativePath)
				err = m.store.MarkSeriesAmbiguous(ctx, target.series, bangumiAmbiguous.BestConfidence, inferred, bangumiAmbiguous.AmbiguousList)
			} else {
				inferred := bangumi.InferPathNSFW(target.series.Name, target.series.RelativePath)
				err = m.store.MarkSeriesScrapeStatusWithNSFW(ctx, target.series, database.ScrapeStatusUnmatched, 0, inferred)
			}
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return seriesIDs[i:]
			}
			continue
		}

		if target.bound {
			err := m.alignBoundSeriesNewBooksOffline(ctx, target, plan, bgmReady)
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return seriesIDs[i:]
			}
		}
	}
	// Drain search_fts_dirty outside m.mu before releasing the ingest batch slot. INVARIANT(§2.8, §2.9)
	if ctx.Err() == nil {
		if drainErr := m.store.DrainSearchFTSDirty(ctx); drainErr != nil && ctx.Err() == nil {
			m.store.NotifyBookSearchDirty()
		}
	}
	return nil
}

// alignBoundSeriesNewBooksOffline performs lightweight offline single-volume alignment
// solely for newly added unbound books inside an already-bound series without touching
// series-level metadata or any existing/protected book bindings.
func (m *Manager) alignBoundSeriesNewBooksOffline(ctx context.Context, target ingestTarget, plan scrapePlan, bgmReady bool) error {
	locals, err := m.localSeriesBooks(ctx, target.series.ID)
	if err != nil || len(locals) == 0 {
		return err
	}
	bookIDs := make([]string, len(locals))
	for i, loc := range locals {
		bookIDs[i] = loc.ID
	}
	existingMeta, err := m.store.BookMetadataMap(ctx, bookIDs)
	if err != nil {
		return err
	}
	existingBindings, err := m.store.ListBookSourceBindingsBySeries(ctx, target.series.ID)
	if err != nil {
		return err
	}

	protectedBooks := make(map[string]bool)
	boundBookSources := make(map[string]map[string]bool, len(existingBindings))
	for bookID, rows := range existingBindings {
		bySrc := make(map[string]bool, len(rows))
		for _, row := range rows {
			bySrc[row.SourceID] = true
			if row.MatchOrigin == "manual" || row.MatchOrigin == "agent" {
				protectedBooks[bookID] = true
			}
		}
		boundBookSources[bookID] = bySrc
	}
	for bookID, bm := range existingMeta {
		if database.ProtectedBookMatch(bm.MatchOrigin) || (bm.MatchOrigin == "" && (bm.BgmSubjectID > 0 || bm.ExtEntryID != "")) {
			protectedBooks[bookID] = true
		}
	}

	chain := plan.chain(target.series.LibraryID)
	var bgmLink *database.LibraryMetadataSource
	var bgmRank int
	var bgmSrc database.MetadataSource
	if target.subjectID > 0 && bgmReady {
		for rank, link := range chain {
			if !link.Enabled {
				continue
			}
			src := plan.sources[link.SourceID]
			if (link.SourceID == TargetSourceBangumi && !plan.bangumiDisabled) ||
				(src.Kind == KindBangumiArchive && src.Ready) {
				l := link
				bgmLink, bgmRank, bgmSrc = &l, rank, src
				break
			}
		}
	}

	needsBgm := make(map[string]bool)
	if bgmLink != nil {
		for _, loc := range locals {
			if protectedBooks[loc.ID] {
				continue
			}
			bm := existingMeta[loc.ID]
			if bm.BgmSubjectID == 0 && !boundBookSources[loc.ID][bgmLink.SourceID] {
				needsBgm[loc.ID] = true
			}
		}
	}

	seriesBindings, err := m.store.ListSeriesSourceBindings(ctx, target.series.ID)
	if err != nil {
		return err
	}
	boundSeriesEntry := make(map[string]string, len(seriesBindings)+1)
	for _, sb := range seriesBindings {
		if sb.EntryID != "" {
			boundSeriesEntry[sb.SourceID] = sb.EntryID
		}
	}
	if target.extSourceID != "" && target.extEntryID != "" && boundSeriesEntry[target.extSourceID] == "" {
		boundSeriesEntry[target.extSourceID] = target.extEntryID
	}

	type extAlignJob struct {
		sourceID string
		entryID  string
		rank     int
		src      database.MetadataSource
		needs    map[string]bool
	}
	var extJobs []extAlignJob
	for rank, link := range chain {
		if !link.Enabled {
			continue
		}
		schema := plan.readySidecars[link.SourceID]
		if schema != SchemaKomgaSQLiteV1 && schema != SchemaMangaAlphaMetaV1 && schema != SchemaMangaAlphaMetaV2 {
			continue
		}
		entryID := boundSeriesEntry[link.SourceID]
		if entryID == "" {
			continue
		}
		needs := make(map[string]bool)
		for _, loc := range locals {
			if protectedBooks[loc.ID] {
				continue
			}
			if !boundBookSources[loc.ID][link.SourceID] {
				needs[loc.ID] = true
			}
		}
		if len(needs) > 0 {
			extJobs = append(extJobs, extAlignJob{
				sourceID: link.SourceID,
				entryID:  entryID,
				rank:     rank,
				src:      plan.sources[link.SourceID],
				needs:    needs,
			})
		}
	}

	if len(needsBgm) == 0 && len(extJobs) == 0 {
		return nil
	}

	booksToWrite := make(map[string]*database.ChainBookMatch)
	if len(needsBgm) > 0 {
		coverURL := target.bgmCoverURL
		if coverURL == "" {
			coverURL = bangumi.CoverEndpointURL(target.subjectID)
		}
		bgmAll := make(map[string]*database.ChainBookMatch, len(locals))
		hit := offlineHit{
			source:   bgmSrc,
			sourceID: bgmLink.SourceID,
			rank:     bgmRank,
			meta: database.ScrapedMetadata{
				SubjectID:   target.subjectID,
				CoverURL:    coverURL,
				IsNSFW:      target.seriesNSFW,
				MatchOrigin: "auto",
				Confidence:  1,
			},
		}
		if err := m.mergeBangumiBooks(ctx, target.series, locals, bgmAll, hit); err != nil {
			return err
		}
		for bookID, item := range bgmAll {
			if needsBgm[bookID] {
				mergeChainBook(booksToWrite, *item)
			}
		}
	}

	var createdRefs []string
	if len(extJobs) > 0 {
		m.importedMu.Lock()
		defer m.importedMu.Unlock()
		var extLoadErr error
		func() {
			jobIDs := make([]string, 0, len(extJobs))
			for _, job := range extJobs {
				if job.sourceID != "" {
					jobIDs = append(jobIDs, job.sourceID)
				}
			}
			if err := m.rlockWaitPatching(ctx, jobIDs...); err != nil {
				extLoadErr = err
				return
			}
			defer m.mu.RUnlock()
			for _, job := range extJobs {
				if err := ctx.Err(); err != nil {
					extLoadErr = err
					return
				}
				sidecar := m.sidecars[job.sourceID]
				if sidecar == nil {
					continue
				}
				entry, err := sidecar.GetEntry(ctx, job.entryID)
				if err != nil || entry == nil {
					if ctx.Err() != nil {
						extLoadErr = ctx.Err()
						return
					}
					continue
				}
				hit := offlineHit{
					source:   job.src,
					sourceID: job.sourceID,
					rank:     job.rank,
					entry:    entry,
					meta:     externalMetadata(job.src, entry, "auto", 1, target.series.Name, plan.dictionaries[job.src.TagDictSourceID]),
				}
				_, aligned, refs, err := m.loadOfflineSourceMatch(ctx, hit, locals)
				createdRefs = append(createdRefs, refs...)
				if err != nil {
					if ctx.Err() != nil {
						extLoadErr = ctx.Err()
						return
					}
					continue
				}
				for _, item := range aligned.books {
					if job.needs[item.BookID] {
						mergeChainBook(booksToWrite, item)
					}
				}
			}
		}()
		if extLoadErr != nil {
			m.cleanupUnusedIngestCoversLocked(createdRefs, nil)
			return extLoadErr
		}
	}

	keptRefs := make(map[string]bool)
	for _, loc := range locals {
		book := booksToWrite[loc.ID]
		if book == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			m.cleanupUnusedIngestCoversLocked(createdRefs, keptRefs)
			return err
		}
		if target.seriesNSFWLock && !target.seriesNSFW && book.Metadata.BgmIsNSFW {
			continue
		}
		if err := m.store.UpsertBookScrapedMetadata(ctx, book.BookID, book.Metadata); err != nil {
			if errors.Is(err, database.ErrMetadataChanged) {
				continue
			}
			m.cleanupUnusedIngestCoversLocked(createdRefs, keptRefs)
			return err
		}
		if len(book.Bindings) > 0 {
			if err := m.store.UpsertBookSourceBindings(ctx, book.Bindings); err != nil {
				m.cleanupUnusedIngestCoversLocked(createdRefs, keptRefs)
				return err
			}
		}
		if len(book.Covers) > 0 {
			if err := m.store.UpsertBookCoverCandidates(ctx, book.Covers); err != nil {
				m.cleanupUnusedIngestCoversLocked(createdRefs, keptRefs)
				return err
			}
			for _, c := range book.Covers {
				if c.CoverKind == database.CoverKindImportedFile && c.CoverRef != "" {
					keptRefs[c.CoverRef] = true
				}
			}
		}
	}
	m.cleanupUnusedIngestCoversLocked(createdRefs, keptRefs)
	return nil
}

// cleanupUnusedIngestCoversLocked removes unreferenced imported cover files created during
// external book alignment. Caller must hold m.importedMu whenever created is non-empty.
func (m *Manager) cleanupUnusedIngestCoversLocked(created []string, kept map[string]bool) {
	if len(created) == 0 {
		return
	}
	var unused []string
	for _, ref := range created {
		if ref != "" && !kept[ref] {
			unused = append(unused, ref)
		}
	}
	if len(unused) == 0 {
		return
	}
	m.removeUnusedImportedCovers(context.Background(), unused)
}
