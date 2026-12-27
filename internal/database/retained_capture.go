package database

// INVARIANT(§2.8)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

func distinctProgressUserIDsTx(ctx context.Context, tx *sql.Tx) ([]string, error) {
	// Skip-scan PRIMARY KEY(user_id, book_id) in O(U log N) without scanning book_read_progress.
	rows, err := tx.QueryContext(ctx, `
WITH RECURSIVE uids(uid) AS (
  SELECT min(user_id) FROM book_read_progress
  UNION ALL
  SELECT (SELECT min(user_id) FROM book_read_progress WHERE user_id > uids.uid)
  FROM uids WHERE uid IS NOT NULL
)
SELECT uid FROM uids WHERE uid IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		if uid != "" {
			out = append(out, uid)
		}
	}
	return out, rows.Err()
}

// retainDeletedBooksTx atomically snapshots books about to be deleted when they carry
// reading progress, manual/locked metadata, custom/imported covers, or readlist memberships.
// Pure blank books produce zero rows. Returns imported_file cover_refs protected by retention.
func retainDeletedBooksTx(ctx context.Context, tx *sql.Tx, libraryID, libraryName string, bookIDs []string) (map[string]struct{}, error) {
	protected := make(map[string]struct{})
	if len(bookIDs) == 0 {
		return protected, nil
	}
	progressUsers, err := distinctProgressUserIDsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	now := nowText()

	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}

		// 1. Progress via PRIMARY KEY(user_id, book_id) seek.
		progByBook := make(map[string][]RetainedProgressEntry)
		if len(progressUsers) > 0 {
			for _, uChunk := range chunkStrings(progressUsers, 64) {
				pArgs := make([]any, 0, len(uChunk)+len(chunk))
				for _, u := range uChunk {
					pArgs = append(pArgs, u)
				}
				pArgs = append(pArgs, args...)
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT user_id, book_id, completed, page, COALESCE(read_date,''), COALESCE(completed_at,''), updated_at
FROM book_read_progress
WHERE user_id IN (?...)
  AND book_id IN (?...)
  AND (COALESCE(page,0) > 0 OR completed = 1)`, len(uChunk), len(chunk)), pArgs...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var uid, bid, readDate, completedAt, updatedAt string
						var completed int
						var page sql.NullInt64
						if err := rows.Scan(&uid, &bid, &completed, &page, &readDate, &completedAt, &updatedAt); err != nil {
							return err
						}
						var pagePtr *int
						if page.Valid && page.Int64 > 0 {
							v := int(page.Int64)
							pagePtr = &v
						}
						progByBook[bid] = append(progByBook[bid], RetainedProgressEntry{
							UserID:      uid,
							Page:        pagePtr,
							Completed:   completed != 0,
							ReadDate:    readDate,
							CompletedAt: completedAt,
							UpdatedAt:   updatedAt,
						})
					}
					return rows.Err()
				}(); err != nil {
					return nil, err
				}
			}
		}

		// 2. Book metadata via PK(book_id).
		metaByBook := make(map[string]BookMetadata)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+bookMetadataColumns+` FROM book_metadata WHERE book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				bm, err := scanBookMetadata(rows)
				if err != nil {
					return err
				}
				metaByBook[bm.BookID] = bm
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// 3. Book cover candidates via PK(book_id, source_id).
		coversByBook := make(map[string][]BookCoverCandidate)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+bookCoverCandidateColumns+` FROM book_cover_candidates WHERE book_id IN (?...) ORDER BY book_id, rank_order, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				c, err := scanBookCoverCandidate(rows)
				if err != nil {
					return err
				}
				coversByBook[c.BookID] = append(coversByBook[c.BookID], c)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// 4. Book source bindings via PK(book_id, source_id).
		bindingsByBook := make(map[string][]BookSourceBinding)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+bookSourceBindingColumns+` FROM book_source_bindings WHERE book_id IN (?...) ORDER BY book_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				b, err := scanBookSourceBinding(rows)
				if err != nil {
					return err
				}
				bindingsByBook[b.BookID] = append(bindingsByBook[b.BookID], b)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// 5. Readlist memberships via idx_readlist_books_book(book_id, readlist_id).
		readlistsByBook := make(map[string][]RetainedReadListRef)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT book_id, readlist_id, position FROM readlist_books WHERE book_id IN (?...) ORDER BY book_id, readlist_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bid, rlid string
				var pos int
				if err := rows.Scan(&bid, &rlid, &pos); err != nil {
					return err
				}
				readlistsByBook[bid] = append(readlistsByBook[bid], RetainedReadListRef{
					ReadListID: rlid,
					Position:   pos,
				})
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// Identify strictly qualifying books (blank books produce ZERO writes).
		var qualifyingIDs []string
		var maybeCustomTitleIDs []string
		qualManual := make(map[string]bool)
		for _, bid := range chunk {
			hasProg := len(progByBook[bid]) > 0
			hasRL := len(readlistsByBook[bid]) > 0
			hasMeta := false
			if bm, ok := metaByBook[bid]; ok && bookMetaHasManualEdits(bm) {
				hasMeta = true
			}
			if !hasMeta {
				for _, sb := range bindingsByBook[bid] {
					if isManualOrigin(sb.MatchOrigin) {
						hasMeta = true
						break
					}
				}
			}
			if !hasMeta {
				for _, c := range coversByBook[bid] {
					if isCustomCoverSourceID(c.SourceID) {
						hasMeta = true
						break
					}
				}
			}
			if hasProg || hasMeta || hasRL {
				qualifyingIDs = append(qualifyingIDs, bid)
				qualManual[bid] = hasMeta
			} else if bm, ok := metaByBook[bid]; ok && strings.TrimSpace(bm.Title) != "" {
				maybeCustomTitleIDs = append(maybeCustomTitleIDs, bid)
			}
		}
		// Books with an unlocked custom/scraped title (old_title != old_filename_stem)
		// also qualify for retention so CH-21 can preserve custom titles on restore.
		if len(maybeCustomTitleIDs) > 0 {
			cArgs := make([]any, len(maybeCustomTitleIDs))
			for i, bid := range maybeCustomTitleIDs {
				cArgs[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT id, name FROM books WHERE id IN (?...)`, len(maybeCustomTitleIDs)), cArgs...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var bid, bName string
					if err := rows.Scan(&bid, &bName); err != nil {
						return err
					}
					if bm, ok := metaByBook[bid]; ok && isCustomRetainedTitle(bm.Title, bName) {
						qualifyingIDs = append(qualifyingIDs, bid)
						qualManual[bid] = true
					}
				}
				return rows.Err()
			}(); err != nil {
				return nil, err
			}
		}
		if len(qualifyingIDs) == 0 {
			continue
		}

		qArgs := make([]any, len(qualifyingIDs))
		for i, bid := range qualifyingIDs {
			qArgs[i] = bid
		}
		type bookCore struct {
			id, seriesID, name, sha1, seriesName string
			size                                 int64
			numberSort                           float64
		}
		cores := make(map[string]bookCore, len(qualifyingIDs))
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.series_id, b.name, b.size, b.sha1, b.effective_number_sort, COALESCE(s.name,'')
FROM books b
LEFT JOIN series s ON s.id=b.series_id
WHERE b.id IN (?...)`, len(qualifyingIDs)), qArgs...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bc bookCore
				if err := rows.Scan(&bc.id, &bc.seriesID, &bc.name, &bc.size, &bc.sha1, &bc.numberSort, &bc.seriesName); err != nil {
					return err
				}
				cores[bc.id] = bc
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// Load parent series external identities (series_metadata + series_source_bindings)
		// so book records never collide across series on per-series ext_entry_id (e.g. "01.zip").
		type parentSeriesInfo struct {
			bgmID       int64
			extSourceID string
			extEntryID  string
			title       string
		}
		parentSeriesMeta := make(map[string]parentSeriesInfo)
		parentSeriesBindings := make(map[string]map[string]string)
		{
			parentSeen := make(map[string]struct{}, len(cores))
			parentIDs := make([]string, 0, len(cores))
			for _, bc := range cores {
				if bc.seriesID == "" {
					continue
				}
				if _, dup := parentSeen[bc.seriesID]; dup {
					continue
				}
				parentSeen[bc.seriesID] = struct{}{}
				parentIDs = append(parentIDs, bc.seriesID)
			}
			for _, sChunk := range chunkStrings(parentIDs, sqlInChunkSize) {
				sArgs := make([]any, len(sChunk))
				for i, sid := range sChunk {
					sArgs[i] = sid
				}
				if err := func() error {
					sRows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT series_id, COALESCE(bgm_subject_id, 0), COALESCE(ext_source_id, ''), COALESCE(ext_entry_id, ''), COALESCE(title, '')
FROM series_metadata
WHERE series_id IN (?...)`, len(sChunk)), sArgs...)
					if err != nil {
						return err
					}
					defer sRows.Close()
					for sRows.Next() {
						var sid string
						var info parentSeriesInfo
						if err := sRows.Scan(&sid, &info.bgmID, &info.extSourceID, &info.extEntryID, &info.title); err != nil {
							return err
						}
						parentSeriesMeta[sid] = info
					}
					return sRows.Err()
				}(); err != nil {
					return nil, err
				}

				if err := func() error {
					sbRows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT series_id, source_id, entry_id
FROM series_source_bindings
WHERE series_id IN (?...)`, len(sChunk)), sArgs...)
					if err != nil {
						return err
					}
					defer sbRows.Close()
					for sbRows.Next() {
						var sid, srcID, eID string
						if err := sbRows.Scan(&sid, &srcID, &eID); err != nil {
							return err
						}
						if srcID == "" || eID == "" {
							continue
						}
						if parentSeriesBindings[sid] == nil {
							parentSeriesBindings[sid] = make(map[string]string)
						}
						parentSeriesBindings[sid][srcID] = eID
					}
					return sbRows.Err()
				}(); err != nil {
					return nil, err
				}
			}
		}

		for _, bid := range qualifyingIDs {
			bc, ok := cores[bid]
			if !ok {
				continue
			}
			bm, hasBM := metaByBook[bid]
			pm := parentSeriesMeta[bc.seriesID]
			progs := progByBook[bid]
			for i := range progs {
				progs[i].OrigBookID = bc.id
				progs[i].OrigFileName = bc.name
				progs[i].FileSize = bc.size
				progs[i].NumberSort = bc.numberSort
			}

			var payload RetainedPayload
			payload.OrigSeriesName = bc.seriesName
			if strings.TrimSpace(payload.OrigSeriesName) == "" && strings.TrimSpace(pm.title) != "" {
				payload.OrigSeriesName = strings.TrimSpace(pm.title)
			}
			if pm.bgmID > 0 {
				payload.SeriesBgmSubjectID = pm.bgmID
			}
			payload.Progress = progs
			payload.ReadListRefs = readlistsByBook[bid]

			var bgmID int64
			var extSrc, extEntry, seriesExtEntry string
			if hasBM {
				bgmID = bm.BgmSubjectID
				extSrc = bm.ExtSourceID
				extEntry = bm.ExtEntryID
			}
			if extSrc != "" && extEntry != "" {
				for _, sb := range bindingsByBook[bid] {
					if sb.SourceID == extSrc && sb.EntryID == extEntry && sb.SeriesEntryID != "" {
						seriesExtEntry = sb.SeriesEntryID
						break
					}
				}
				if seriesExtEntry == "" && pm.extSourceID == extSrc && pm.extEntryID != "" {
					seriesExtEntry = pm.extEntryID
				}
				if seriesExtEntry == "" {
					seriesExtEntry = parentSeriesBindings[bc.seriesID][extSrc]
				}
			}
			if seriesExtEntry != "" {
				payload.SeriesExtSourceID = extSrc
				payload.SeriesExtEntryID = seriesExtEntry
			} else if pm.extSourceID != "" && pm.extEntryID != "" {
				payload.SeriesExtSourceID = pm.extSourceID
				payload.SeriesExtEntryID = pm.extEntryID
			}
			if !qualManual[bid] && hasBM && isCustomRetainedTitle(bm.Title, bc.name) {
				qualManual[bid] = true
			}
			if qualManual[bid] {
				if hasBM {
					payload.BookMeta = &RetainedBookMetaSnapshot{
						Title:           bm.Title,
						OrigFileName:    bc.name,
						Summary:         bm.Summary,
						Number:          bm.Number,
						NumberSort:      bm.NumberSort,
						ReleaseDate:     bm.ReleaseDate,
						ISBN:            bm.ISBN,
						Authors:         bm.Authors,
						Tags:            bm.Tags,
						Links:           bm.Links,
						TitleLock:       bm.TitleLock,
						SummaryLock:     bm.SummaryLock,
						NumberLock:      bm.NumberLock,
						NumberSortLock:  bm.NumberSortLock,
						ReleaseDateLock: bm.ReleaseDateLock,
						ISBNLock:        bm.ISBNLock,
						AuthorsLock:     bm.AuthorsLock,
						TagsLock:        bm.TagsLock,
						LinksLock:       bm.LinksLock,
						BgmSubjectID:    bm.BgmSubjectID,
						BgmCoverURL:     bm.BgmCoverURL,
						BgmCoverPath:    bm.BgmCoverPath,
						BgmIsNSFW:       bm.BgmIsNSFW,
						ExtSourceID:     bm.ExtSourceID,
						ExtEntryID:      bm.ExtEntryID,
						ExtCoverURL:     bm.ExtCoverURL,
						ExtCoverPath:    bm.ExtCoverPath,
						CustomCoverPath: bm.CustomCoverPath,
						CustomCoverURL:  bm.CustomCoverURL,
						CoverSource:     bm.CoverSource,
						SeriesGroup:     bm.SeriesGroup,
						StoryArc:        bm.StoryArc,
						StoryArcNumber:  bm.StoryArcNumber,
						MatchOrigin:     bm.MatchOrigin,
						ExplicitEmpty:   bm.explicitEmpty,
					}
				}
				for _, sb := range bindingsByBook[bid] {
					if isManualOrigin(sb.MatchOrigin) || (hasBM && isManualOrigin(bm.MatchOrigin)) {
						payload.SourceBindings = append(payload.SourceBindings, RetainedSourceBinding{
							SourceID:         sb.SourceID,
							SeriesEntryID:    sb.SeriesEntryID,
							EntryID:          sb.EntryID,
							MatchOrigin:      sb.MatchOrigin,
							Confidence:       sb.Confidence,
							SourceGeneration: sb.SourceGeneration,
						})
					}
				}
			}
			// Protect imported_file and manual covers whenever a book is retained.
			for _, c := range coversByBook[bid] {
				if c.CoverKind == CoverKindImportedFile || isCustomCoverSourceID(c.SourceID) {
					payload.CoverRefs = append(payload.CoverRefs, RetainedCoverRef{
						SourceID:         c.SourceID,
						EntryID:          c.EntryID,
						SeriesEntryID:    c.SeriesEntryID,
						CoverKind:        c.CoverKind,
						CoverRef:         c.CoverRef,
						IsNSFW:           c.IsNSFW,
						NSFWKnown:        c.NSFWKnown,
						RankOrder:        c.RankOrder,
						SourceGeneration: c.SourceGeneration,
					})
					if c.CoverKind == CoverKindImportedFile && c.CoverRef != "" {
						protected[c.CoverRef] = struct{}{}
					}
				}
			}

			origDisplayName := strings.TrimSpace(bc.name)
			if hasBM && strings.TrimSpace(bm.Title) != "" && qualManual[bid] {
				origDisplayName = strings.TrimSpace(bm.Title)
			}
			rec := RetainedUserRecord{
				RecordKind:       RetainedKindBook,
				OrigLibraryID:    libraryID,
				OrigLibraryName:  libraryName,
				OrigSeriesID:     bc.seriesID,
				OrigBookID:       bc.id,
				NormTitle:        RetainedBookNormTitle(bc.seriesName, bc.name),
				OrigName:         origDisplayName,
				OrigFileName:     bc.name,
				FileSize:         bc.size,
				FileSHA1:         bc.sha1,
				BgmSubjectID:     bgmID,
				ExtSourceID:      extSrc,
				SeriesExtEntryID: seriesExtEntry,
				ExtEntryID:       extEntry,
				HasProgress:      len(payload.Progress) > 0,
				HasManualMeta:    qualManual[bid],
				HasCollections:   len(payload.ReadListRefs) > 0,
				DeletedAt:        now,
				UpdatedAt:        now,
			}
			if _, err := upsertRetainedRecordTx(ctx, tx, rec, payload); err != nil {
				return nil, err
			}
		}
	}
	return protected, nil
}

// retainDeletedSeriesTx atomically snapshots series about to be deleted when they carry
// manual/locked metadata, manual/custom covers, one_shot_override, or collection memberships.
// Pure blank series produce zero rows. Returns imported_file cover_refs protected by retention.
func retainDeletedSeriesTx(ctx context.Context, tx *sql.Tx, libraryID, libraryName string, seriesIDs []string) (map[string]struct{}, error) {
	protected := make(map[string]struct{})
	if len(seriesIDs) == 0 {
		return protected, nil
	}
	now := nowText()

	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}

		type seriesCore struct {
			id, name        string
			oneShotOverride bool
		}
		cores := make(map[string]seriesCore, len(chunk))
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT id, name, one_shot_override FROM series WHERE id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sc seriesCore
				var ov int
				if err := rows.Scan(&sc.id, &sc.name, &ov); err != nil {
					return err
				}
				sc.oneShotOverride = ov != 0
				cores[sc.id] = sc
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		metaBySeries := make(map[string]SeriesMetadata)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				sm, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				metaBySeries[sm.SeriesID] = sm
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		coversBySeries := make(map[string][]SeriesCoverCandidate)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+seriesCoverCandidateColumns+` FROM series_cover_candidates WHERE series_id IN (?...) ORDER BY series_id, rank_order, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				c, err := scanSeriesCoverCandidate(rows)
				if err != nil {
					return err
				}
				coversBySeries[c.SeriesID] = append(coversBySeries[c.SeriesID], c)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		bindingsBySeries := make(map[string][]SeriesSourceBinding)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+seriesSourceBindingColumns+` FROM series_source_bindings WHERE series_id IN (?...) ORDER BY series_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				sb, err := scanSeriesSourceBinding(rows)
				if err != nil {
					return err
				}
				bindingsBySeries[sb.SeriesID] = append(bindingsBySeries[sb.SeriesID], sb)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		colsBySeries := make(map[string][]RetainedCollectionRef)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT series_id, collection_id, position FROM collection_series WHERE series_id IN (?...) ORDER BY series_id, collection_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sid, cid string
				var pos int
				if err := rows.Scan(&sid, &cid, &pos); err != nil {
					return err
				}
				colsBySeries[sid] = append(colsBySeries[sid], RetainedCollectionRef{
					CollectionID: cid,
					Position:     pos,
				})
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		for _, sid := range chunk {
			sc, ok := cores[sid]
			if !ok {
				continue
			}
			sm, hasSM := metaBySeries[sid]
			hasCol := len(colsBySeries[sid]) > 0
			hasMeta := sc.oneShotOverride
			if hasSM && (seriesMetaHasManualEdits(sm) || isCustomRetainedTitle(sm.Title, sc.name)) {
				hasMeta = true
			}
			if !hasMeta {
				for _, sb := range bindingsBySeries[sid] {
					if isManualOrigin(sb.MatchOrigin) {
						hasMeta = true
						break
					}
				}
			}
			if !hasMeta {
				for _, c := range coversBySeries[sid] {
					if isCustomCoverSourceID(c.SourceID) {
						hasMeta = true
						break
					}
				}
			}
			if !hasMeta && !hasCol {
				continue
			}

			var payload RetainedPayload
			payload.OrigSeriesName = strings.TrimSpace(sc.name)
			payload.CollectionRefs = colsBySeries[sid]
			var bgmID int64
			var extSrc, extEntry string
			if hasSM {
				if sm.BgmSubjectID != nil {
					bgmID = *sm.BgmSubjectID
				}
				extSrc = sm.ExtSourceID
				extEntry = sm.ExtEntryID
			}
			if hasMeta {
				snap := &RetainedSeriesMetaSnapshot{
					OneShotOverride: sc.oneShotOverride,
					OrigSeriesName:  strings.TrimSpace(sc.name),
				}
				if hasSM {
					snap.BgmSubjectID = sm.BgmSubjectID
					snap.ExtSourceID = sm.ExtSourceID
					snap.ExtEntryID = sm.ExtEntryID
					snap.ExtCoverURL = sm.ExtCoverURL
					snap.ExtCoverPath = sm.ExtCoverPath
					snap.MatchOrigin = sm.MatchOrigin
					snap.ScrapeStatus = sm.ScrapeStatus
					snap.ScrapeConfidence = sm.ScrapeConfidence
					snap.CoverSource = sm.CoverSource
					snap.BgmCoverURL = sm.BgmCoverURL
					snap.BgmCoverPath = sm.BgmCoverPath
					snap.BgmScore = sm.BgmScore
					snap.BgmRank = sm.BgmRank
					snap.Status = sm.Status
					snap.StatusLock = sm.StatusLock
					snap.Title = sm.Title
					snap.TitleLock = sm.TitleLock
					snap.TitleSort = sm.TitleSort
					snap.TitleSortLock = sm.TitleSortLock
					snap.Summary = sm.Summary
					snap.SummaryLock = sm.SummaryLock
					snap.ReadingDirection = sm.ReadingDirection
					snap.ReadingDirLock = sm.ReadingDirLock
					snap.Publisher = sm.Publisher
					snap.PublisherLock = sm.PublisherLock
					snap.AgeRating = sm.AgeRating
					snap.AgeRatingLock = sm.AgeRatingLock
					snap.Language = sm.Language
					snap.LanguageLock = sm.LanguageLock
					snap.TotalBookCount = sm.TotalBookCount
					snap.TotalEpisodeCount = sm.TotalEpisodeCount
					snap.TotalBookCountLock = sm.TotalBookCountLock
					snap.ReleaseDate = sm.ReleaseDate
					snap.ReleaseDateLock = sm.ReleaseDateLock
					snap.Genres = sm.Genres
					snap.GenresLock = sm.GenresLock
					snap.Tags = sm.Tags
					snap.TagsLock = sm.TagsLock
					snap.Authors = sm.Authors
					snap.AuthorsLock = sm.AuthorsLock
					snap.AlternateTitles = sm.AlternateTitles
					snap.AlternateTitlesLock = sm.AlternateTitlesLock
					snap.Links = sm.Links
					snap.LinksLock = sm.LinksLock
					snap.SharingLabels = sm.SharingLabels
					snap.SharingLabelsLock = sm.SharingLabelsLock
					snap.IsNSFW = sm.IsNSFW
					snap.NSFWLock = sm.NSFWLock
				}
				payload.SeriesMeta = snap
				for _, sb := range bindingsBySeries[sid] {
					if isManualOrigin(sb.MatchOrigin) || (hasSM && isManualOrigin(sm.MatchOrigin)) {
						payload.SourceBindings = append(payload.SourceBindings, RetainedSourceBinding{
							SourceID:         sb.SourceID,
							EntryID:          sb.EntryID,
							MatchOrigin:      sb.MatchOrigin,
							Confidence:       sb.Confidence,
							SourceGeneration: sb.SourceGeneration,
						})
					}
				}
			}
			for _, c := range coversBySeries[sid] {
				if c.CoverKind == CoverKindImportedFile || isCustomCoverSourceID(c.SourceID) {
					payload.CoverRefs = append(payload.CoverRefs, RetainedCoverRef{
						SourceID:         c.SourceID,
						EntryID:          c.EntryID,
						CoverKind:        c.CoverKind,
						CoverRef:         c.CoverRef,
						IsNSFW:           c.IsNSFW,
						NSFWKnown:        c.NSFWKnown,
						RankOrder:        c.RankOrder,
						SourceGeneration: c.SourceGeneration,
					})
					if c.CoverKind == CoverKindImportedFile && c.CoverRef != "" {
						protected[c.CoverRef] = struct{}{}
					}
				}
			}

			normTitle := RetainedSeriesNormTitle(sc.name)
			if normTitle == "" && hasSM {
				normTitle = RetainedSeriesNormTitle(sm.Title)
			}
			origDisplayName := strings.TrimSpace(sc.name)
			if origDisplayName == "" && hasSM {
				origDisplayName = strings.TrimSpace(sm.Title)
			}
			rec := RetainedUserRecord{
				RecordKind:      RetainedKindSeries,
				OrigLibraryID:   libraryID,
				OrigLibraryName: libraryName,
				OrigSeriesID:    sc.id,
				NormTitle:       normTitle,
				OrigName:        origDisplayName,
				BgmSubjectID:    bgmID,
				ExtSourceID:     extSrc,
				ExtEntryID:      extEntry,
				HasProgress:     false,
				HasManualMeta:   hasMeta,
				HasCollections:  hasCol,
				DeletedAt:       now,
				UpdatedAt:       now,
			}
			if _, err := upsertRetainedRecordTx(ctx, tx, rec, payload); err != nil {
				return nil, err
			}
		}
	}
	return protected, nil
}

// retainLibraryRecordsTx streams a physical library's series and books in bounded chunks
// during DeleteLibraryWithOptions(RetainUserRecords: true) so large libraries never load
// all rows at once or trigger full table scans.
func retainLibraryRecordsTx(ctx context.Context, tx *sql.Tx, libraryID, libraryName string) (map[string]struct{}, error) {
	protected := make(map[string]struct{})
	seriesIDs, err := queryStringColumnTx(ctx, tx, `SELECT id FROM series WHERE library_id=? ORDER BY id`, libraryID)
	if err != nil {
		return nil, err
	}
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		bookIDs, err := queryStringColumnTx(ctx, tx, `SELECT id FROM books WHERE series_id IN `+Placeholders(len(chunk))+` ORDER BY id`, args...)
		if err != nil {
			return nil, err
		}
		bookRefs, err := retainDeletedBooksTx(ctx, tx, libraryID, libraryName, bookIDs)
		if err != nil {
			return nil, err
		}
		for ref := range bookRefs {
			protected[ref] = struct{}{}
		}
		seriesRefs, err := retainDeletedSeriesTx(ctx, tx, libraryID, libraryName, chunk)
		if err != nil {
			return nil, err
		}
		for ref := range seriesRefs {
			protected[ref] = struct{}{}
		}
	}
	return protected, nil
}

func findExistingRetainedForMergeTx(ctx context.Context, tx *sql.Tx, cand RetainedUserRecord, candPayload RetainedPayload) (RetainedUserRecord, bool, error) {
	tryOne := func(query string, args ...any) (RetainedUserRecord, bool, error) {
		r, err := scanRetainedRecord(tx.QueryRowContext(ctx, query, args...))
		if errors.Is(err, sql.ErrNoRows) {
			return RetainedUserRecord{}, false, nil
		}
		return r, err == nil, err
	}
	if cand.RecordKind == RetainedKindSeries && cand.OrigLibraryID != "" && cand.OrigSeriesID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_orig_series WHERE orig_library_id=? AND orig_series_id=? AND record_kind='series' AND orig_series_id <> '' LIMIT 1`,
			cand.OrigLibraryID, cand.OrigSeriesID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	if cand.RecordKind == RetainedKindBook && cand.OrigLibraryID != "" && cand.OrigBookID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_orig_book WHERE orig_library_id=? AND orig_book_id=? AND record_kind='book' AND orig_book_id <> '' LIMIT 1`,
			cand.OrigLibraryID, cand.OrigBookID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	candParent := retainedBookParentIdentity(cand, candPayload)
	if cand.BgmSubjectID > 0 {
		recs, err := queryRetainedRowsTx(ctx, tx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_bgm WHERE bgm_subject_id=? AND bgm_subject_id > 0 AND record_kind=? LIMIT 20`,
			cand.BgmSubjectID, cand.RecordKind,
		)
		if err != nil {
			return RetainedUserRecord{}, false, err
		}
		for _, r := range recs {
			if cand.RecordKind == RetainedKindBook && !bookParentSeriesMatches(candParent, retainedBookParentIdentity(r, parseRetainedPayload(r.PayloadJSON))) {
				continue
			}
			return r, true, nil
		}
	}
	if cand.RecordKind == RetainedKindSeries && cand.ExtSourceID != "" && cand.ExtEntryID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_ext WHERE ext_source_id=? AND ext_entry_id=? AND ext_entry_id <> '' AND record_kind='series' LIMIT 1`,
			cand.ExtSourceID, cand.ExtEntryID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	// Single-volume external merge MUST include series_ext_entry_id so per-series book_keys
	// (such as "01.zip" in mangaalpha_meta) never collide across different series.
	if cand.RecordKind == RetainedKindBook && cand.ExtSourceID != "" && cand.SeriesExtEntryID != "" && cand.ExtEntryID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_book_ext WHERE ext_source_id=? AND series_ext_entry_id=? AND ext_entry_id=? AND record_kind='book' AND series_ext_entry_id <> '' AND ext_entry_id <> '' LIMIT 1`,
			cand.ExtSourceID, cand.SeriesExtEntryID, cand.ExtEntryID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	if cand.RecordKind == RetainedKindBook && cand.OrigFileName != "" && cand.FileSize > 0 {
		recs, err := queryRetainedRowsTx(ctx, tx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book' LIMIT 50`,
			cand.OrigFileName, cand.FileSize,
		)
		if err != nil {
			return RetainedUserRecord{}, false, err
		}
		for _, r := range recs {
			if cand.FileSHA1 != "" && r.FileSHA1 != "" && !strings.EqualFold(cand.FileSHA1, r.FileSHA1) {
				continue
			}
			if !bookParentSeriesMatches(candParent, retainedBookParentIdentity(r, parseRetainedPayload(r.PayloadJSON))) {
				continue
			}
			return r, true, nil
		}
	}
	if cand.NormTitle != "" {
		recs, err := queryRetainedRowsTx(ctx, tx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_norm_title WHERE norm_title=? AND norm_title <> '' AND record_kind=? LIMIT 50`,
			cand.NormTitle, cand.RecordKind,
		)
		if err != nil {
			return RetainedUserRecord{}, false, err
		}
		for _, r := range recs {
			if cand.RecordKind == RetainedKindSeries {
				if cand.BgmSubjectID > 0 && r.BgmSubjectID > 0 && cand.BgmSubjectID != r.BgmSubjectID {
					continue
				}
				if cand.ExtSourceID != "" && cand.ExtEntryID != "" && r.ExtSourceID == cand.ExtSourceID && r.ExtEntryID != "" && r.ExtEntryID != cand.ExtEntryID {
					continue
				}
				// Without a shared external ID, fallback title merge stays scoped to orig_library_id
				// so different-language/edition series with the same title across libraries never clobber each other.
				if r.OrigLibraryID != cand.OrigLibraryID {
					continue
				}
				return r, true, nil
			}
			rPayload := parseRetainedPayload(r.PayloadJSON)
			if !bookParentSeriesMatches(candParent, retainedBookParentIdentity(r, rPayload)) {
				continue
			}
			hasSharedParentExt := (candPayload.SeriesBgmSubjectID > 0 && candPayload.SeriesBgmSubjectID == rPayload.SeriesBgmSubjectID) ||
				(cand.ExtSourceID != "" && cand.SeriesExtEntryID != "" && r.ExtSourceID == cand.ExtSourceID && r.SeriesExtEntryID == cand.SeriesExtEntryID)
			if !hasSharedParentExt && r.OrigLibraryID != cand.OrigLibraryID {
				continue
			}
			return r, true, nil
		}
	}
	return RetainedUserRecord{}, false, nil
}

func mergeRetainedPayloads(existing, incoming RetainedPayload) RetainedPayload {
	merged := existing
	if incoming.OrigSeriesName != "" {
		merged.OrigSeriesName = incoming.OrigSeriesName
	}
	if incoming.SeriesBgmSubjectID > 0 {
		merged.SeriesBgmSubjectID = incoming.SeriesBgmSubjectID
	}
	if incoming.SeriesExtSourceID != "" && incoming.SeriesExtEntryID != "" {
		merged.SeriesExtSourceID = incoming.SeriesExtSourceID
		merged.SeriesExtEntryID = incoming.SeriesExtEntryID
	}
	// Merge reading progress per user_id, retaining the newer updated_at.
	progMap := make(map[string]RetainedProgressEntry, len(existing.Progress)+len(incoming.Progress))
	for _, p := range existing.Progress {
		progMap[p.UserID] = p
	}
	for _, p := range incoming.Progress {
		cur, ok := progMap[p.UserID]
		if !ok || !parseTime(cur.UpdatedAt).After(parseTime(p.UpdatedAt)) {
			progMap[p.UserID] = p
		}
	}
	if len(progMap) > 0 {
		merged.Progress = make([]RetainedProgressEntry, 0, len(progMap))
		for _, p := range progMap {
			merged.Progress = append(merged.Progress, p)
		}
		slices.SortFunc(merged.Progress, func(a, b RetainedProgressEntry) int {
			return strings.Compare(a.UserID, b.UserID)
		})
	} else {
		merged.Progress = nil
	}

	if incoming.SeriesMeta != nil {
		merged.SeriesMeta = incoming.SeriesMeta
	}
	if incoming.BookMeta != nil {
		if merged.BookMeta != nil && incoming.BookMeta.CustomCoverPath == "" && merged.BookMeta.CustomCoverPath != "" {
			cp := *incoming.BookMeta
			cp.CustomCoverPath = merged.BookMeta.CustomCoverPath
			merged.BookMeta = &cp
		} else {
			merged.BookMeta = incoming.BookMeta
		}
	}

	// Merge source bindings by source_id.
	sbMap := make(map[string]RetainedSourceBinding, len(existing.SourceBindings)+len(incoming.SourceBindings))
	for _, b := range existing.SourceBindings {
		sbMap[b.SourceID] = b
	}
	for _, b := range incoming.SourceBindings {
		sbMap[b.SourceID] = b
	}
	if len(sbMap) > 0 {
		merged.SourceBindings = make([]RetainedSourceBinding, 0, len(sbMap))
		for _, b := range sbMap {
			merged.SourceBindings = append(merged.SourceBindings, b)
		}
		slices.SortFunc(merged.SourceBindings, func(a, b RetainedSourceBinding) int {
			return strings.Compare(a.SourceID, b.SourceID)
		})
	}

	// Merge cover refs by source_id.
	covMap := make(map[string]RetainedCoverRef, len(existing.CoverRefs)+len(incoming.CoverRefs))
	for _, c := range existing.CoverRefs {
		covMap[c.SourceID] = c
	}
	for _, c := range incoming.CoverRefs {
		covMap[c.SourceID] = c
	}
	if len(covMap) > 0 {
		merged.CoverRefs = make([]RetainedCoverRef, 0, len(covMap))
		for _, c := range covMap {
			merged.CoverRefs = append(merged.CoverRefs, c)
		}
		slices.SortFunc(merged.CoverRefs, func(a, b RetainedCoverRef) int {
			if a.RankOrder != b.RankOrder {
				return a.RankOrder - b.RankOrder
			}
			return strings.Compare(a.SourceID, b.SourceID)
		})
	}

	// Merge collections by collection_id.
	colMap := make(map[string]RetainedCollectionRef, len(existing.CollectionRefs)+len(incoming.CollectionRefs))
	for _, c := range existing.CollectionRefs {
		colMap[c.CollectionID] = c
	}
	for _, c := range incoming.CollectionRefs {
		colMap[c.CollectionID] = c
	}
	if len(colMap) > 0 {
		merged.CollectionRefs = make([]RetainedCollectionRef, 0, len(colMap))
		for _, c := range colMap {
			merged.CollectionRefs = append(merged.CollectionRefs, c)
		}
		slices.SortFunc(merged.CollectionRefs, func(a, b RetainedCollectionRef) int {
			return strings.Compare(a.CollectionID, b.CollectionID)
		})
	}

	// Merge readlists by readlist_id.
	rlMap := make(map[string]RetainedReadListRef, len(existing.ReadListRefs)+len(incoming.ReadListRefs))
	for _, r := range existing.ReadListRefs {
		rlMap[r.ReadListID] = r
	}
	for _, r := range incoming.ReadListRefs {
		rlMap[r.ReadListID] = r
	}
	if len(rlMap) > 0 {
		merged.ReadListRefs = make([]RetainedReadListRef, 0, len(rlMap))
		for _, r := range rlMap {
			merged.ReadListRefs = append(merged.ReadListRefs, r)
		}
		slices.SortFunc(merged.ReadListRefs, func(a, b RetainedReadListRef) int {
			return strings.Compare(a.ReadListID, b.ReadListID)
		})
	}

	return merged
}

func syncRetainedCoverRefsTx(ctx context.Context, tx *sql.Tx, retainedID string, payload RetainedPayload) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM retained_cover_refs WHERE retained_id=?`, retainedID); err != nil {
		return err
	}
	for _, c := range payload.CoverRefs {
		if c.CoverKind == CoverKindImportedFile && strings.TrimSpace(c.CoverRef) != "" {
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO retained_cover_refs(cover_kind, cover_ref, retained_id) VALUES(?,?,?)`,
				retainedCoverKindImported, strings.TrimSpace(c.CoverRef), retainedID); err != nil {
				return err
			}
		}
	}
	if payload.BookMeta != nil && strings.TrimSpace(payload.BookMeta.CustomCoverPath) != "" {
		base := filepath.Base(strings.TrimSpace(payload.BookMeta.CustomCoverPath))
		if base != "" && base != "." && base != ".." {
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO retained_cover_refs(cover_kind, cover_ref, retained_id) VALUES(?,?,?)`,
				retainedCoverKindBookCustom, base, retainedID); err != nil {
				return err
			}
		}
	}
	return nil
}

func syncRetainedProgressUsersTx(ctx context.Context, tx *sql.Tx, retainedID string, payload RetainedPayload) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM retained_progress_users WHERE retained_id=?`, retainedID); err != nil {
		return err
	}
	for _, p := range payload.Progress {
		uid := strings.TrimSpace(p.UserID)
		if uid == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO retained_progress_users(user_id, retained_id) VALUES(?,?)`,
			uid, retainedID); err != nil {
			return err
		}
	}
	return nil
}

func upsertRetainedRecordTx(ctx context.Context, tx *sql.Tx, rec RetainedUserRecord, payload RetainedPayload) (string, error) {
	existing, found, err := findExistingRetainedForMergeTx(ctx, tx, rec, payload)
	if err != nil {
		return "", err
	}
	if found {
		rec.ID = existing.ID
		existingPayload := parseRetainedPayload(existing.PayloadJSON)
		if existingPayload.BookMeta != nil && strings.TrimSpace(existingPayload.BookMeta.OrigFileName) == "" && strings.TrimSpace(existing.OrigFileName) != "" {
			cp := *existingPayload.BookMeta
			cp.OrigFileName = strings.TrimSpace(existing.OrigFileName)
			existingPayload.BookMeta = &cp
		}
		if existingPayload.SeriesMeta != nil && strings.TrimSpace(existingPayload.SeriesMeta.OrigSeriesName) == "" {
			if origName := firstNonEmpty(strings.TrimSpace(existingPayload.OrigSeriesName), strings.TrimSpace(existing.OrigName)); origName != "" {
				cp := *existingPayload.SeriesMeta
				cp.OrigSeriesName = origName
				existingPayload.SeriesMeta = &cp
			}
		}
		payload = mergeRetainedPayloads(existingPayload, payload)
		if rec.OrigName == "" {
			rec.OrigName = existing.OrigName
		}
		if rec.OrigFileName == "" {
			rec.OrigFileName = existing.OrigFileName
		}
		if rec.FileSize == 0 {
			rec.FileSize = existing.FileSize
		}
		if rec.FileSHA1 == "" {
			rec.FileSHA1 = existing.FileSHA1
		}
		if rec.NormTitle == "" {
			rec.NormTitle = existing.NormTitle
		}
		if rec.BgmSubjectID == 0 {
			rec.BgmSubjectID = existing.BgmSubjectID
		}
		if rec.ExtEntryID == "" {
			rec.ExtSourceID = existing.ExtSourceID
			rec.SeriesExtEntryID = existing.SeriesExtEntryID
			rec.ExtEntryID = existing.ExtEntryID
		} else if rec.SeriesExtEntryID == "" && rec.ExtSourceID == existing.ExtSourceID {
			rec.SeriesExtEntryID = existing.SeriesExtEntryID
		}
		rec.HasProgress = len(payload.Progress) > 0
		rec.HasManualMeta = existing.HasManualMeta || rec.HasManualMeta
		rec.HasCollections = len(payload.CollectionRefs) > 0 || len(payload.ReadListRefs) > 0
	} else {
		rec.ID = newRetainedRecordID()
	}

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	rec.PayloadJSON = string(rawPayload)

	if found {
		if _, err := tx.ExecContext(ctx, `
UPDATE retained_user_records SET
  orig_library_id=?, orig_library_name=?, orig_series_id=?, orig_book_id=?,
  norm_title=?, orig_name=?, orig_file_name=?, file_size=?, file_sha1=?,
  bgm_subject_id=?, ext_source_id=?, series_ext_entry_id=?, ext_entry_id=?,
  has_progress=?, has_manual_meta=?, has_collections=?,
  payload_json=?, deleted_at=?, updated_at=?
WHERE id=?`,
			rec.OrigLibraryID, rec.OrigLibraryName, rec.OrigSeriesID, rec.OrigBookID,
			rec.NormTitle, rec.OrigName, rec.OrigFileName, rec.FileSize, rec.FileSHA1,
			rec.BgmSubjectID, rec.ExtSourceID, rec.SeriesExtEntryID, rec.ExtEntryID,
			boolInt(rec.HasProgress), boolInt(rec.HasManualMeta), boolInt(rec.HasCollections),
			rec.PayloadJSON, rec.DeletedAt, rec.UpdatedAt, rec.ID); err != nil {
			return "", err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO retained_user_records(`+retainedRecordColumns+`)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, rec.RecordKind, rec.OrigLibraryID, rec.OrigLibraryName, rec.OrigSeriesID, rec.OrigBookID,
			rec.NormTitle, rec.OrigName, rec.OrigFileName, rec.FileSize, rec.FileSHA1,
			rec.BgmSubjectID, rec.ExtSourceID, rec.SeriesExtEntryID, rec.ExtEntryID,
			boolInt(rec.HasProgress), boolInt(rec.HasManualMeta), boolInt(rec.HasCollections),
			rec.PayloadJSON, rec.DeletedAt, rec.UpdatedAt); err != nil {
			return "", err
		}
	}
	if err := syncRetainedCoverRefsTx(ctx, tx, rec.ID, payload); err != nil {
		return "", err
	}
	if err := syncRetainedProgressUsersTx(ctx, tx, rec.ID, payload); err != nil {
		return "", err
	}
	return rec.ID, nil
}
