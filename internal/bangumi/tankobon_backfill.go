package bangumi

// INVARIANT(§2.8, §2.9)

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	tankobonSeriesBatchSize     = 50
	tankobonBackfillAlgoVersion = "v5"
)

func tankobonBackfillSignature(status ArchiveStatus) string {
	base := archiveDumpSignature(status)
	if base == "" {
		base = "imported:" + status.ImportedAt + ":" + strconv.FormatInt(status.SubjectCount, 10)
	}
	return base + "|algo:" + tankobonBackfillAlgoVersion
}

type tankobonChain struct {
	sourceID      string
	rank          int
	higherSources map[string]bool
}

type tankobonBackfillPlan struct {
	chains       map[string]tankobonChain
	versions     map[string]database.LibraryMetadataChainState
	defaultChain tankobonChain
}

func (s *Service) tankobonBackfillPlan(ctx context.Context) (tankobonBackfillPlan, error) {
	// Read versions first so a concurrent configuration change can be detected
	// before applying a batch with an outdated chain.
	versions, err := s.store.ListAllLibraryMetadataChainStates(ctx)
	if err != nil {
		return tankobonBackfillPlan{}, err
	}
	chains, err := s.store.ListAllLibraryMetadataChains(ctx)
	if err != nil {
		return tankobonBackfillPlan{}, err
	}
	sources, err := s.store.ListMetadataSources(ctx, "")
	if err != nil {
		return tankobonBackfillPlan{}, err
	}
	byID := make(map[string]database.MetadataSource, len(sources))
	for _, src := range sources {
		byID[src.ID] = src
	}
	plan := tankobonBackfillPlan{
		chains: make(map[string]tankobonChain, len(chains)), versions: versions,
		defaultChain: tankobonChain{sourceID: "bangumi"},
	}
	builtin, configured := byID["bangumi"]
	builtinEnabled := !configured || builtin.Enabled
	if !builtinEnabled {
		plan.defaultChain.rank = -1
	}
	if defIDs, dErr := s.store.GetDefaultMetadataChain(ctx); dErr == nil && len(defIDs) > 0 {
		def := tankobonChain{rank: -1, higherSources: make(map[string]bool)}
		for rank, sourceID := range defIDs {
			src := byID[sourceID]
			if (sourceID == "bangumi" && builtinEnabled) ||
				(src.Kind == "bangumi_archive" && src.Enabled && src.Ready) {
				def.sourceID = sourceID
				def.rank = rank
				break
			}
			if src.Enabled && src.Kind != "bangumi_archive" {
				def.higherSources[sourceID] = true
			}
		}
		plan.defaultChain = def
	}
	for libID, links := range chains {
		chain := tankobonChain{rank: -1, higherSources: make(map[string]bool)}
		for rank, link := range links {
			if !link.Enabled {
				continue
			}
			src := byID[link.SourceID]
			if (link.SourceID == "bangumi" && builtinEnabled) ||
				(src.Kind == "bangumi_archive" && src.Enabled && src.Ready) {
				chain.sourceID = link.SourceID
				chain.rank = rank
				break
			}
			if src.Enabled && src.Kind != "bangumi_archive" {
				chain.higherSources[link.SourceID] = true
			}
		}
		plan.chains[libID] = chain
	}
	return plan, nil
}

type tankobonSeriesRow struct {
	database.Series
	rowID, subjectID int64
	chain            tankobonChain
	chainVersion     string
}

const visibleTankobonLibrary = `l.enabled=1 AND NOT EXISTS (
 SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)`

func (s *Service) tankobonSeriesBatch(ctx context.Context, after int64, plan tankobonBackfillPlan) ([]tankobonSeriesRow, error) {
	rows, err := s.store.DB().QueryContext(ctx, `
SELECT sm.rowid, s.id, s.library_id, s.name, s.relative_path, s.one_shot, s.one_shot_override, s.books_count, sm.bgm_subject_id
FROM series_metadata sm CROSS JOIN series s ON s.id=sm.series_id
JOIN libraries l ON l.id=s.library_id
WHERE sm.rowid>? AND sm.bgm_subject_id>0 AND `+visibleTankobonLibrary+`
ORDER BY sm.rowid LIMIT ?`, after, tankobonSeriesBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := make([]tankobonSeriesRow, 0, tankobonSeriesBatchSize)
	for rows.Next() {
		var row tankobonSeriesRow
		if err := rows.Scan(&row.rowID, &row.ID, &row.LibraryID, &row.Name, &row.RelativePath, &row.OneShot, &row.OneShotOverride, &row.BooksCount, &row.subjectID); err != nil {
			return nil, err
		}
		chain, ok := plan.chains[row.LibraryID]
		if !ok {
			chain = plan.defaultChain
		}
		row.chain, row.chainVersion = chain, plan.versions[row.LibraryID].ChainVersion
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

type tankobonBookMetadata struct {
	summary, releaseDate, isbn string
	subjectID                  int64
	coverURL, coverPath        string
	nsfw                       bool
}

type tankobonBookBinding struct{ parent, entry, origin string }

type tankobonBookCover struct {
	parent, entry, kind, ref string
	rank                     int
	nsfw, nsfwKnown          bool
}

type tankobonBookRow struct {
	VolumeMatchBook
	seriesID, chainVersion, origin string
	parentID                       int64
	metadata                       tankobonBookMetadata
	binding                        tankobonBookBinding
	manualBinding                  tankobonBookBinding
	cover                          tankobonBookCover
	summaryLock, releaseDateLock   bool
	isbnLock                       bool
	exists, higherPriority         bool
	seriesNSFW, seriesNSFWLock     bool
}

type tankobonBatchQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadTankobonBookBatch(ctx context.Context, db tankobonBatchQueryer, targets map[string]tankobonSeriesRow) ([]tankobonBookRow, error) {
	args := make([]any, 0, 2*len(targets))
	for id, target := range targets {
		args = append(args, id, target.chain.sourceID)
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?),", len(targets)), ",")
	rows, err := db.QueryContext(ctx, `
WITH targets(series_id,source_id) AS (VALUES `+values+`)
SELECT b.id,b.series_id,b.name,sm.bgm_subject_id,coalesce(cs.chain_version,''),
 coalesce(sm.is_nsfw,0),coalesce(sm.nsfw_lock,0),coalesce(m.number,''),m.book_id IS NOT NULL,coalesce(m.match_origin,''),coalesce(m.ext_source_id,''),
 coalesce(m.summary,''),coalesce(m.release_date,''),coalesce(m.isbn,''),
 coalesce(m.summary_lock,0),coalesce(m.release_date_lock,0),coalesce(m.isbn_lock,0),
 coalesce(m.bgm_subject_id,0),coalesce(m.bgm_cover_url,''),coalesce(m.bgm_cover_path,''),coalesce(m.bgm_is_nsfw,0),
 coalesce(sb.source_id,''),coalesce(sb.series_entry_id,''),coalesce(sb.entry_id,''),coalesce(sb.match_origin,''),
 coalesce(c.series_entry_id,''),coalesce(c.entry_id,''),coalesce(c.cover_kind,''),coalesce(c.cover_ref,''),
 coalesce(c.rank_order,0),coalesce(c.is_nsfw,0),coalesce(c.nsfw_known,0)
FROM targets CROSS JOIN books b ON b.series_id=targets.series_id
JOIN series_metadata sm ON sm.series_id=b.series_id
JOIN libraries l ON l.id=b.library_id
LEFT JOIN library_metadata_chain_state cs ON cs.library_id=l.id
LEFT JOIN book_metadata m ON m.book_id=b.id
LEFT JOIN book_source_bindings sb ON sb.book_id=b.id
LEFT JOIN book_cover_candidates c ON c.book_id=b.id AND c.source_id=targets.source_id
WHERE sm.bgm_subject_id>0 AND `+visibleTankobonLibrary+`
ORDER BY b.series_id,b.effective_number_sort,b.name COLLATE NOCASE,b.id,sb.source_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var books []tankobonBookRow
	for rows.Next() {
		var row tankobonBookRow
		var extSource, source string
		var binding tankobonBookBinding
		m, c := &row.metadata, &row.cover
		if err := rows.Scan(&row.BookID, &row.seriesID, &row.Name, &row.parentID, &row.chainVersion,
			&row.seriesNSFW, &row.seriesNSFWLock, &row.Number, &row.exists, &row.origin, &extSource,
			&m.summary, &m.releaseDate, &m.isbn, &row.summaryLock, &row.releaseDateLock, &row.isbnLock,
			&m.subjectID, &m.coverURL, &m.coverPath, &m.nsfw,
			&source, &binding.parent, &binding.entry, &binding.origin,
			&c.parent, &c.entry, &c.kind, &c.ref, &c.rank, &c.nsfw, &c.nsfwKnown); err != nil {
			return nil, err
		}
		chain := targets[row.seriesID].chain
		higher := chain.higherSources
		if len(books) == 0 || books[len(books)-1].BookID != row.BookID {
			row.higherPriority = higher[extSource]
			books = append(books, row)
		}
		book := &books[len(books)-1]
		book.higherPriority = book.higherPriority || higher[source]
		if (source == "bangumi" || source == chain.sourceID) && isManualTankobonOrigin(binding.origin) &&
			(source == chain.sourceID || book.manualBinding.origin == "") {
			book.manualBinding = binding
		}
		if source == chain.sourceID {
			book.binding = binding
		}
	}
	return books, rows.Err()
}

type tankobonBookUpdate struct {
	id, sourceID, origin string
	metadata             tankobonBookMetadata
	binding              tankobonBookBinding
	cover                tankobonBookCover
	writeMetadata        bool
	writeFieldsOnly      bool
	writeBinding         bool
	writeCover           bool
	searchDirty          bool
	clearTitle           bool
}

func isManualTankobonOrigin(origin string) bool {
	return origin == "manual" || origin == "agent"
}

func (book tankobonBookRow) protectsBinding() bool {
	return book.origin == database.BookMatchManualUnmatched ||
		isManualTankobonOrigin(book.origin) || book.manualBinding.origin != ""
}

func (book tankobonBookRow) fixedSubjectID() int64 {
	if !book.exists || book.origin == database.BookMatchManualUnmatched || !book.protectsBinding() {
		return 0
	}
	if book.metadata.subjectID > 0 || isManualTankobonOrigin(book.origin) {
		return book.metadata.subjectID
	}
	// A source binding can exist without a Bangumi projection on the metadata row.
	id, _ := strconv.ParseInt(book.manualBinding.entry, 10, 64)
	return id
}

func (book tankobonBookRow) refreshedFields(summary, date, isbn string, onlyEmpty bool) tankobonBookMetadata {
	m := book.metadata
	for _, field := range []struct {
		dst    *string
		value  string
		locked bool
	}{
		{&m.summary, summary, book.summaryLock},
		{&m.releaseDate, date, book.releaseDateLock},
		{&m.isbn, isbn, book.isbnLock},
	} {
		if !field.locked && strings.TrimSpace(field.value) != "" && (!onlyEmpty || strings.TrimSpace(*field.dst) == "") {
			*field.dst = field.value
		}
	}
	return m
}

func diffFixedTankobonBook(book tankobonBookRow, subject TankobonSubject) (tankobonBookUpdate, bool) {
	// This update leaves visibility as-is, so adult metadata needs an existing NSFW flag.
	if subject.NSFW && !book.metadata.nsfw && !book.seriesNSFW {
		return tankobonBookUpdate{}, false
	}
	m := book.refreshedFields(subject.Summary, subject.Date, subject.ISBN, book.higherPriority)
	return tankobonBookUpdate{
		id: book.BookID, metadata: m, writeMetadata: true, writeFieldsOnly: true,
		searchDirty: m.summary != book.metadata.summary,
	}, m != book.metadata
}

func diffTankobonBook(book tankobonBookRow, match VolumeMatchResult, chain tankobonChain) (tankobonBookUpdate, bool) {
	if !match.NSFWKnown || book.protectsBinding() {
		return tankobonBookUpdate{}, false
	}
	legacy := book.exists && book.origin == ""
	if legacy && book.metadata.subjectID > 0 && book.metadata.subjectID != match.SubjectID {
		return tankobonBookUpdate{}, false
	}
	m := book.refreshedFields(match.Summary, match.Date, match.ISBN, legacy || book.higherPriority)
	if m.subjectID != match.SubjectID || m.coverURL != match.CoverURL {
		m.coverPath = ""
	}
	m.subjectID, m.coverURL, m.nsfw = match.SubjectID, match.CoverURL, match.NSFW

	parent, entry := strconv.FormatInt(book.parentID, 10), strconv.FormatInt(match.SubjectID, 10)
	binding := tankobonBookBinding{parent: parent, entry: entry, origin: "auto"}
	cover := tankobonBookCover{
		parent: parent, entry: entry, kind: database.CoverKindBangumi, ref: match.CoverURL,
		rank: chain.rank, nsfw: match.NSFW, nsfwKnown: true,
	}
	update := tankobonBookUpdate{
		id: book.BookID, sourceID: chain.sourceID, origin: book.origin, metadata: m, binding: binding, cover: cover,
		writeMetadata: m != book.metadata, writeBinding: binding != book.binding, writeCover: cover != book.cover,
		searchDirty: m.summary != book.metadata.summary,
		clearTitle:  book.metadata.nsfw && (m.subjectID != book.metadata.subjectID || !m.nsfw),
	}
	if !book.exists {
		update.origin = "auto"
	}
	return update, update.writeMetadata || update.writeBinding || update.writeCover
}

func diffTankobonBatch(ctx context.Context, books []tankobonBookRow, targets map[string]tankobonSeriesRow, items map[int64]SeriesBookRelations, fixedSubjects map[int64]TankobonSubject) ([]tankobonBookUpdate, int, error) {
	var updates []tankobonBookUpdate
	matchedSeries := 0
	for start := 0; start < len(books); {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		seriesID := books[start].seriesID
		end := start + 1
		for end < len(books) && books[end].seriesID == seriesID {
			end++
		}
		target := targets[seriesID]
		batch := books[start:end]
		start = end
		if batch[0].chainVersion != target.chainVersion {
			return nil, 0, database.ErrMetadataChanged
		}
		if batch[0].parentID != target.subjectID {
			continue // The series was rebound after we selected its offline subject.
		}
		for _, book := range batch {
			subject, ok := fixedSubjects[book.fixedSubjectID()]
			if !ok {
				continue
			}
			if update, changed := diffFixedTankobonBook(book, subject); changed {
				updates = append(updates, update)
			}
		}
		relations := items[target.subjectID]
		if len(relations.Tankobons) == 0 && len(relations.Related) == 0 && len(relations.Versions) == 0 && target.BooksCount != 1 {
			continue
		}
		volumes := make([]VolumeMatchBook, 0, len(batch))
		byID := make(map[string]tankobonBookRow, len(batch))
		for _, book := range batch {
			volumes = append(volumes, book.VolumeMatchBook)
			byID[book.BookID] = book
		}
		matches := MatchBooksToSeriesRelationsWithContext(target.subjectID, target.EffectiveOneShot(), target.Name, target.RelativePath, volumes, relations)
		if len(matches) != 0 {
			matchedSeries++
		}
		for i := range matches {
			match := &matches[i]
			if match.MatchedBy == "oneshot_fallback" {
				match.NSFWKnown = relations.Parent.NSFWKnown
				match.NSFW = batch[0].seriesNSFW || relations.Parent.NSFW
			}
			if match.NSFW && !batch[0].seriesNSFW && (batch[0].seriesNSFWLock || strings.HasPrefix(match.MatchedBy, "related_")) {
				continue
			}
			if update, changed := diffTankobonBook(byID[match.BookID], *match, target.chain); changed {
				updates = append(updates, update)
			}
		}
	}
	return updates, matchedSeries, nil
}

func (s *Service) syncOfflineTankobonBooks(ctx context.Context, force bool) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	a := s.archive
	if a == nil {
		return 0, nil
	}
	// Acquire ftsReadMu.RLock() -> mu.RLock() (strict global lock order) so an
	// in-flight Phase 2 local-upgrade remount completes before we snapshot
	// readiness, status, and archiveEpoch rather than seeing db == nil. INVARIANT(§2.8, §5.16)
	a.ftsReadMu.RLock()
	a.mu.RLock()
	hasDB := !a.closed && a.db != nil
	status := a.status
	epoch := a.archiveEpoch
	a.mu.RUnlock()
	a.ftsReadMu.RUnlock()
	if !hasDB || !status.Ready || status.NeedsTankobonReimport {
		return 0, nil
	}
	signature := tankobonBackfillSignature(status)
	prev, err := s.store.GetSetting(ctx, settingArchiveSyncedBooksDump)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	completed := prev == signature
	if completed && !force {
		return 0, nil
	}

	started := time.Now()
	plan, err := s.tankobonBackfillPlan(ctx)
	if err != nil {
		return 0, err
	}
	var cursor int64
	var updatedBooks, matchedSeries int
	planRetries := 0
	for {
		if err := ctx.Err(); err != nil {
			return updatedBooks, err
		}
		batch, err := s.tankobonSeriesBatch(ctx, cursor, plan)
		if err != nil {
			return updatedBooks, err
		}
		if len(batch) == 0 {
			break
		}
		previousCursor := cursor
		cursor = batch[len(batch)-1].rowID
		targets := make(map[string]tankobonSeriesRow, len(batch))
		var parents []int64
		seen := make(map[int64]bool, len(batch))
		for _, target := range batch {
			if target.chain.rank < 0 {
				continue
			}
			targets[target.ID] = target
			if !seen[target.subjectID] {
				seen[target.subjectID] = true
				parents = append(parents, target.subjectID)
			}
		}
		if len(targets) == 0 {
			continue
		}
		items, err := a.loadBookRelationsBatchForSync(ctx, epoch, signature, parents, true)
		if err != nil {
			return updatedBooks, err
		}
		n, matched, err := s.applyTankobonBookBatch(ctx, epoch, signature, targets, items, completed)
		if errors.Is(err, database.ErrMetadataChanged) && planRetries < 3 {
			// A metadata-source sync can change a chain's version just after
			// the archive import queued us. Retry this batch with a fresh plan.
			plan, err = s.tankobonBackfillPlan(ctx)
			if err == nil {
				planRetries++
				cursor = previousCursor
				continue
			}
		}
		if err != nil {
			return updatedBooks, err
		}
		planRetries = 0
		matchedSeries += matched
		if n > 0 {
			completed = false
			updatedBooks += n
		}
	}

	if err := ctx.Err(); err != nil {
		return updatedBooks, err
	}
	if updatedBooks > 0 {
		// Drain search_fts_dirty synchronously with zero locks held before marking tankobon backfill complete.
		if drainErr := s.store.DrainSearchFTSDirty(ctx); drainErr != nil && ctx.Err() == nil {
			if s.logger != nil {
				s.logger.Warn("drain search FTS after tankobon backfill failed", "error", drainErr)
			}
			s.store.NotifyBookSearchDirty()
		}
	}
	if !completed {
		if err := s.markTankobonBackfillComplete(ctx, epoch, signature); err != nil {
			return updatedBooks, err
		}
	}
	duration := time.Since(started).Milliseconds()
	if s.logger != nil {
		s.logger.Info("backfilled offline Bangumi tankobon metadata", "updated_books", updatedBooks, "matched_series", matchedSeries, "duration_ms", duration)
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level: diagnostics.LevelInfo, Component: "bangumi", Stage: "bangumi_archive", Action: "tankobon_backfill",
		DurationMs: duration, Meta: map[string]any{"updatedBooks": updatedBooks, "matchedSeries": matchedSeries},
	})
	return updatedBooks, nil
}

func (s *Service) markTankobonBackfillComplete(ctx context.Context, expectedEpoch uint64, signature string) error {
	return s.withArchiveTx(ctx, expectedEpoch, signature, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO settings(key,value,updated_at) VALUES(?,?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at
WHERE settings.value<>excluded.value`, settingArchiveSyncedBooksDump, signature, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	})
}

func (s *Service) applyTankobonBookBatch(ctx context.Context, expectedEpoch uint64, expectedSig string, targets map[string]tankobonSeriesRow, items map[int64]SeriesBookRelations, clearCompletion bool) (int, int, error) {
	for attempt := 0; attempt < 3; attempt++ {
		books, err := loadTankobonBookBatch(ctx, s.store.DB(), targets)
		if err != nil {
			return 0, 0, err
		}
		var ids []int64
		seen := make(map[int64]bool)
		for _, book := range books {
			if id := book.fixedSubjectID(); id > 0 && !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
		fixedSubjects, err := s.archive.loadBookSubjectsBatchForSync(ctx, expectedEpoch, expectedSig, ids)
		if err != nil {
			return 0, 0, err
		}
		updates, matched, err := diffTankobonBatch(ctx, books, targets, items, fixedSubjects)
		if err != nil || len(updates) == 0 {
			return 0, matched, err
		}
		err = s.commitTankobonBookBatch(ctx, expectedEpoch, expectedSig, targets, books, updates, clearCompletion)
		if err == nil {
			return len(updates), matched, nil
		}
		if !errors.Is(err, database.ErrMetadataChanged) {
			return 0, 0, err
		}
	}
	return 0, 0, database.ErrMetadataChanged
}

func (s *Service) commitTankobonBookBatch(ctx context.Context, expectedEpoch uint64, expectedSig string, targets map[string]tankobonSeriesRow, before []tankobonBookRow, updates []tankobonBookUpdate, clearCompletion bool) error {
	var searchDirty bool
	err := s.withArchiveTx(ctx, expectedEpoch, expectedSig, func(tx *sql.Tx) error {
		// Revalidate all inputs that can change the match or its allowed fields
		// after the outside-transaction read, including concurrent manual edits.
		current, err := loadTankobonBookBatch(ctx, tx, targets)
		if err != nil {
			return err
		}
		if !slices.Equal(before, current) {
			return database.ErrMetadataChanged
		}
		visible, dirty, err := writeTankobonBookUpdates(ctx, tx, updates)
		if err != nil {
			return err
		}
		searchDirty = dirty
		if visible {
			if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1 WHERE id=1`); err != nil {
				return err
			}
		}
		if clearCompletion {
			// A forced pass for the same dump must also resume after a partial write.
			if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, settingArchiveSyncedBooksDump); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && searchDirty {
		s.store.NotifyBookSearchDirty()
	}
	return err
}

func (s *Service) withArchiveTx(ctx context.Context, expectedEpoch uint64, expectedSig string, fn func(*sql.Tx) error) error {
	if !s.archive.matchesTankobonSync(expectedEpoch, expectedSig) {
		return errors.New("Bangumi archive changed during tankobon backfill")
	}
	return s.store.WithTx(ctx, fn)
}

func writeTankobonBookUpdates(ctx context.Context, tx *sql.Tx, updates []tankobonBookUpdate) (visible, searchDirty bool, err error) {
	metadata, err := tx.PrepareContext(ctx, `
INSERT INTO book_metadata(book_id,summary,release_date,isbn,bgm_subject_id,bgm_cover_url,bgm_cover_path,bgm_is_nsfw,match_origin,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(book_id) DO UPDATE SET summary=excluded.summary,release_date=excluded.release_date,isbn=excluded.isbn,
 bgm_subject_id=excluded.bgm_subject_id,bgm_cover_url=excluded.bgm_cover_url,bgm_cover_path=excluded.bgm_cover_path,
 bgm_is_nsfw=excluded.bgm_is_nsfw,updated_at=excluded.updated_at`)
	if err != nil {
		return false, false, err
	}
	defer metadata.Close()
	bindings, err := tx.PrepareContext(ctx, `
INSERT INTO book_source_bindings(book_id,source_id,series_entry_id,entry_id,match_origin,updated_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(book_id,source_id) DO UPDATE SET series_entry_id=excluded.series_entry_id,entry_id=excluded.entry_id,
 match_origin=excluded.match_origin,updated_at=excluded.updated_at`)
	if err != nil {
		return false, false, err
	}
	defer bindings.Close()
	covers, err := tx.PrepareContext(ctx, `
INSERT INTO book_cover_candidates(book_id,source_id,series_entry_id,entry_id,cover_kind,cover_ref,rank_order,is_nsfw,nsfw_known,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(book_id,source_id) DO UPDATE SET series_entry_id=excluded.series_entry_id,entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,cover_ref=excluded.cover_ref,rank_order=excluded.rank_order,
 is_nsfw=excluded.is_nsfw,nsfw_known=excluded.nsfw_known,updated_at=excluded.updated_at`)
	if err != nil {
		return false, false, err
	}
	defer covers.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bulk := slices.ContainsFunc(updates, func(update tankobonBookUpdate) bool { return update.writeMetadata })
	if bulk {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
			return false, false, err
		}
	}
	visible = bulk
	for _, update := range updates {
		m := update.metadata
		if update.writeFieldsOnly {
			if _, err := tx.ExecContext(ctx, `
UPDATE book_metadata SET summary=?,release_date=?,isbn=?,updated_at=? WHERE book_id=?`,
				m.summary, m.releaseDate, m.isbn, now, update.id); err != nil {
				return false, false, err
			}
		} else if update.writeMetadata {
			if update.clearTitle {
				cleared, err := database.ClearStaleBangumiBookTitle(ctx, tx, update.id)
				if err != nil {
					return false, false, err
				}
				searchDirty = searchDirty || cleared
			}
			if _, err := metadata.ExecContext(ctx, update.id, m.summary, m.releaseDate, m.isbn, m.subjectID, m.coverURL, m.coverPath, m.nsfw, update.origin, now); err != nil {
				return false, false, err
			}
		}
		searchDirty = searchDirty || update.searchDirty
		if update.writeBinding {
			b := update.binding
			if _, err := bindings.ExecContext(ctx, update.id, update.sourceID, b.parent, b.entry, b.origin, now); err != nil {
				return false, false, err
			}
		}
		if update.writeCover {
			visible = true
			c := update.cover
			if _, err := covers.ExecContext(ctx, update.id, update.sourceID, c.parent, c.entry, c.kind, c.ref, c.rank, c.nsfw, c.nsfwKnown, now); err != nil {
				return false, false, err
			}
		}
	}
	return visible, searchDirty, nil
}
