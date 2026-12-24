package main

// INVARIANT(§2.9)

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
)

type seriesThumbCandidate struct {
	seriesID      string
	seriesCID     string
	seriesName    string
	sourceBookID  string
	sourceVersion string
	thumbPath     string
	book          canaryBookRow
}

type bookThumbCandidate struct {
	bookID        string
	sourceVersion string
	thumbPath     string
	book          canaryBookRow
}

func queryEligibleSeriesThumbCandidates(ctx context.Context, db *sql.DB) ([]seriesThumbCandidate, string, error) {
	for _, tbl := range []string{"series_thumbnails", "series", "books", "libraries"} {
		if ok, _ := tableExists(ctx, db, tbl); !ok {
			return nil, "", nil
		}
	}
	libCols, err := tableColumnSet(ctx, db, "libraries")
	if err != nil {
		return nil, "", err
	}
	seriesCols, err := tableColumnSet(ctx, db, "series")
	if err != nil {
		return nil, "", err
	}
	bookCols, err := tableColumnSet(ctx, db, "books")
	if err != nil {
		return nil, "", err
	}

	hasUnionLayers, _ := tableExists(ctx, db, "union_layers")
	hasUnionSeriesSources, _ := tableExists(ctx, db, "union_series_sources")
	hasUnionBookSources, _ := tableExists(ctx, db, "union_book_sources")
	hasSeriesMeta, _ := tableExists(ctx, db, "series_metadata")
	hasSeriesCandidates, _ := tableExists(ctx, db, "series_cover_candidates")
	hasBookMeta, _ := tableExists(ctx, db, "book_metadata")

	var smCols, bmCols map[string]bool
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, db, "series_metadata")
	}
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, db, "book_metadata")
	}

	firstBookQuery := `SELECT id FROM books WHERE series_id = ? ORDER BY number_sort ASC, name COLLATE NOCASE ASC, id ASC LIMIT 1`
	if bookCols["number_sort_override"] {
		firstBookQuery = `SELECT id FROM books WHERE series_id = ? ORDER BY COALESCE(number_sort_override, number_sort) ASC, name COLLATE NOCASE ASC, id ASC LIMIT 1`
	}

	cidExpr := `''`
	if seriesCols["cid"] {
		cidExpr = `COALESCE(s.cid, '')`
	}
	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(b.sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `b.file_modified_at`
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT st.series_id, ` + cidExpr + `, COALESCE(s.name, ''), st.source_book_id, st.source_version, st.path,
       b.library_id, b.file_id, b.name, b.size, ` + sha1Expr + `, ` + mtimeExpr + `
FROM series_thumbnails st
JOIN series s ON s.id = st.series_id
JOIN libraries l ON l.id = s.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	sb.WriteString(`
JOIN books b ON b.id = st.source_book_id AND b.series_id = st.series_id`)
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = st.series_id`)
	}
	sb.WriteString(`
WHERE (s.id < ? OR s.id >= ?)`)
	appendSeriesDirectCoverPredicates(&sb, "st.series_id", "b.id", hasUnionLayers, hasSeriesMeta, smCols, hasSeriesCandidates, hasUnionSeriesSources, hasBookMeta, bmCols, hasUnionBookSources)
	sb.WriteString(`
ORDER BY st.rowid ASC
LIMIT 500`)

	rows, err := db.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var cands []seriesThumbCandidate
	for rows.Next() {
		var c seriesThumbCandidate
		if err := rows.Scan(
			&c.seriesID, &c.seriesCID, &c.seriesName, &c.sourceBookID, &c.sourceVersion, &c.thumbPath,
			&c.book.libraryID, &c.book.fileID, &c.book.name, &c.book.size, &c.book.sha1, &c.book.fileModifiedAt,
		); err != nil {
			return nil, "", err
		}
		cands = append(cands, c)
	}
	return cands, firstBookQuery, rows.Err()
}

func appendSeriesDirectCoverPredicates(
	sb *strings.Builder,
	seriesIDExpr, bookIDExpr string,
	hasUnionLayers, hasSeriesMeta bool,
	smCols map[string]bool,
	hasSeriesCandidates, hasUnionSeriesSources, hasBookMeta bool,
	bmCols map[string]bool,
	hasUnionBookSources bool,
) {
	if hasUnionLayers {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id = l.id)`)
	}
	if hasSeriesMeta {
		if smCols["custom_cover_path"] {
			sb.WriteString(`
  AND COALESCE(sm.custom_cover_path, '') = ''`)
		}
		if smCols["custom_cover_url"] {
			sb.WriteString(`
  AND COALESCE(sm.custom_cover_url, '') = ''`)
		}
		if smCols["imported_cover_path"] {
			sb.WriteString(`
  AND COALESCE(sm.imported_cover_path, '') = ''`)
		}
	}
	if hasSeriesCandidates {
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM series_cover_candidates scc
    WHERE scc.series_id = ` + seriesIDExpr + `
      AND (scc.source_id = 'manual' OR scc.cover_kind = 'imported_file')
  )`)
		if hasUnionSeriesSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
    WHERE uss.union_series_id = ` + seriesIDExpr + `
      AND (scc.source_id = 'manual' OR scc.cover_kind = 'imported_file')
  )`)
		}
	}
	if bookIDExpr != "" && hasBookMeta && (bmCols["custom_cover_path"] || bmCols["custom_cover_url"]) {
		var customPreds []string
		if bmCols["custom_cover_path"] {
			customPreds = append(customPreds, `COALESCE(bm.custom_cover_path, '') <> ''`)
		}
		if bmCols["custom_cover_url"] {
			customPreds = append(customPreds, `COALESCE(bm.custom_cover_url, '') <> ''`)
		}
		customClause := strings.Join(customPreds, " OR ")
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM book_metadata bm
    WHERE bm.book_id = ` + bookIDExpr + ` AND (` + customClause + `)
  )`)
		if hasUnionBookSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources ubs
    JOIN book_metadata bm ON bm.book_id = ubs.source_book_id
    WHERE ubs.union_book_id = ` + bookIDExpr + ` AND (` + customClause + `)
  )`)
		}
	}
	if hasSeriesMeta && smCols["cover_source"] {
		sb.WriteString(`
  AND (
    COALESCE(sm.cover_source, '') IN ('book', 'archive')
    OR (
      COALESCE(sm.cover_source, '') IN ('', 'auto')`)
		if smCols["bgm_subject_id"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if smCols["bgm_cover_url"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_cover_url, '') = ''`)
		}
		if smCols["bgm_cover_path"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_cover_path, '') = ''`)
		}
		if smCols["ext_cover_url"] {
			sb.WriteString(`
      AND COALESCE(sm.ext_cover_url, '') = ''`)
		}
		if smCols["ext_cover_path"] {
			sb.WriteString(`
      AND COALESCE(sm.ext_cover_path, '') = ''`)
		}
		if hasSeriesCandidates {
			sb.WriteString(`
      AND NOT EXISTS (SELECT 1 FROM series_cover_candidates scc WHERE scc.series_id = ` + seriesIDExpr + `)`)
			if hasUnionSeriesSources {
				sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
        WHERE uss.union_series_id = ` + seriesIDExpr + `
      )`)
			}
		}
		sb.WriteString(`
    )
  )`)
	} else {
		if hasSeriesMeta {
			if smCols["bgm_subject_id"] {
				sb.WriteString(`
  AND COALESCE(sm.bgm_subject_id, 0) = 0`)
			}
			if smCols["bgm_cover_url"] {
				sb.WriteString(`
  AND COALESCE(sm.bgm_cover_url, '') = ''`)
			}
			if smCols["bgm_cover_path"] {
				sb.WriteString(`
  AND COALESCE(sm.bgm_cover_path, '') = ''`)
			}
			if smCols["ext_cover_url"] {
				sb.WriteString(`
  AND COALESCE(sm.ext_cover_url, '') = ''`)
			}
			if smCols["ext_cover_path"] {
				sb.WriteString(`
  AND COALESCE(sm.ext_cover_path, '') = ''`)
			}
		}
		if hasSeriesCandidates {
			sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM series_cover_candidates scc WHERE scc.series_id = ` + seriesIDExpr + `)`)
			if hasUnionSeriesSources {
				sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
    WHERE uss.union_series_id = ` + seriesIDExpr + `
  )`)
			}
		}
	}
}

func queryEligibleBookThumbCandidates(ctx context.Context, db *sql.DB) ([]bookThumbCandidate, error) {
	for _, tbl := range []string{"book_thumbnails", "books", "libraries"} {
		if ok, _ := tableExists(ctx, db, tbl); !ok {
			return nil, nil
		}
	}
	libCols, err := tableColumnSet(ctx, db, "libraries")
	if err != nil {
		return nil, err
	}
	bookCols, err := tableColumnSet(ctx, db, "books")
	if err != nil {
		return nil, err
	}
	hasUnionLayers, _ := tableExists(ctx, db, "union_layers")
	hasUnionBookSources, _ := tableExists(ctx, db, "union_book_sources")
	hasUnionSeriesSources, _ := tableExists(ctx, db, "union_series_sources")
	hasBookMeta, _ := tableExists(ctx, db, "book_metadata")
	hasSeriesMeta, _ := tableExists(ctx, db, "series_metadata")
	hasBookCandidates, _ := tableExists(ctx, db, "book_cover_candidates")

	var bmCols, smCols map[string]bool
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, db, "book_metadata")
	}
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, db, "series_metadata")
	}

	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(b.sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `b.file_modified_at`
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT bt.book_id, bt.source_version, bt.path,
       b.library_id, b.file_id, b.name, b.size, ` + sha1Expr + `, ` + mtimeExpr + `
FROM book_thumbnails bt
JOIN books b ON b.id = bt.book_id
JOIN libraries l ON l.id = b.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	if hasBookMeta {
		sb.WriteString(`
LEFT JOIN book_metadata bm ON bm.book_id = bt.book_id`)
	}
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id`)
	}
	sb.WriteString(`
WHERE (bt.book_id < ? OR bt.book_id >= ?)`)
	appendBookDirectCoverPredicates(&sb, "bt.book_id", hasUnionLayers, hasBookMeta, bmCols, hasSeriesMeta, smCols, hasBookCandidates, hasUnionBookSources, hasUnionSeriesSources)
	sb.WriteString(`
ORDER BY bt.rowid ASC
LIMIT 500`)

	rows, err := db.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cands []bookThumbCandidate
	for rows.Next() {
		var c bookThumbCandidate
		if err := rows.Scan(
			&c.bookID, &c.sourceVersion, &c.thumbPath,
			&c.book.libraryID, &c.book.fileID, &c.book.name, &c.book.size, &c.book.sha1, &c.book.fileModifiedAt,
		); err != nil {
			return nil, err
		}
		cands = append(cands, c)
	}
	return cands, rows.Err()
}

func appendBookDirectCoverPredicates(
	sb *strings.Builder,
	bookIDExpr string,
	hasUnionLayers, hasBookMeta bool,
	bmCols map[string]bool,
	hasSeriesMeta bool,
	smCols map[string]bool,
	hasBookCandidates, hasUnionBookSources, hasUnionSeriesSources bool,
) {
	appendUnionBookTier2Exclusions := func() {
		if hasUnionBookSources && hasBookMeta {
			var srcMetaPreds []string
			if bmCols["bgm_subject_id"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_subject_id, 0) <> 0`)
			}
			if bmCols["bgm_cover_url"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_cover_url, '') <> ''`)
			}
			if bmCols["bgm_cover_path"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_cover_path, '') <> ''`)
			}
			if bmCols["ext_cover_url"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.ext_cover_url, '') <> ''`)
			}
			if bmCols["ext_cover_path"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.ext_cover_path, '') <> ''`)
			}
			if len(srcMetaPreds) > 0 {
				sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_book_sources ubs
        JOIN book_metadata sbm ON sbm.book_id = ubs.source_book_id
        WHERE ubs.union_book_id = ` + bookIDExpr + `
          AND (` + strings.Join(srcMetaPreds, " OR ") + `)
      )`)
			}
		}
		if hasUnionBookSources && hasBookCandidates {
			sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_book_sources ubs
        JOIN book_cover_candidates sbcc ON sbcc.book_id = ubs.source_book_id
        WHERE ubs.union_book_id = ` + bookIDExpr + `
      )`)
		}
		if hasUnionSeriesSources && hasSeriesMeta && smCols["bgm_subject_id"] {
			sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_metadata ssm ON ssm.series_id = uss.source_series_id
        WHERE uss.union_series_id = b.series_id
          AND COALESCE(ssm.bgm_subject_id, 0) <> 0
      )`)
		}
	}

	if hasUnionLayers {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id = l.id)`)
	}
	// Tier 1 custom covers are evaluated BEFORE cover_source in internal/thumbnail/book_cover.go
	// across both the target book and all union_book_sources member layers, so non-empty
	// custom_cover_path / custom_cover_url must be excluded unconditionally.
	if hasBookMeta {
		if bmCols["custom_cover_path"] {
			sb.WriteString(`
  AND COALESCE(bm.custom_cover_path, '') = ''`)
		}
		if bmCols["custom_cover_url"] {
			sb.WriteString(`
  AND COALESCE(bm.custom_cover_url, '') = ''`)
		}
	}
	if hasUnionBookSources && hasBookMeta && (bmCols["custom_cover_path"] || bmCols["custom_cover_url"]) {
		var customPreds []string
		if bmCols["custom_cover_path"] {
			customPreds = append(customPreds, `COALESCE(sbm.custom_cover_path, '') <> ''`)
		}
		if bmCols["custom_cover_url"] {
			customPreds = append(customPreds, `COALESCE(sbm.custom_cover_url, '') <> ''`)
		}
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources ubs
    JOIN book_metadata sbm ON sbm.book_id = ubs.source_book_id
    WHERE ubs.union_book_id = ` + bookIDExpr + `
      AND (` + strings.Join(customPreds, " OR ") + `)
  )`)
	}
	if hasBookMeta && bmCols["cover_source"] {
		sb.WriteString(`
  AND (
    COALESCE(bm.cover_source, '') IN ('book', 'archive')
    OR (
      COALESCE(bm.cover_source, '') IN ('', 'auto')`)
		if bmCols["bgm_subject_id"] {
			sb.WriteString(`
      AND COALESCE(bm.bgm_subject_id, 0) = 0`)
		}
		if bmCols["bgm_cover_url"] {
			sb.WriteString(`
      AND COALESCE(bm.bgm_cover_url, '') = ''`)
		}
		if bmCols["bgm_cover_path"] {
			sb.WriteString(`
      AND COALESCE(bm.bgm_cover_path, '') = ''`)
		}
		if bmCols["ext_cover_url"] {
			sb.WriteString(`
      AND COALESCE(bm.ext_cover_url, '') = ''`)
		}
		if bmCols["ext_cover_path"] {
			sb.WriteString(`
      AND COALESCE(bm.ext_cover_path, '') = ''`)
		}
		if hasSeriesMeta && smCols["bgm_subject_id"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if hasBookCandidates {
			sb.WriteString(`
      AND NOT EXISTS (SELECT 1 FROM book_cover_candidates bcc WHERE bcc.book_id = b.id)`)
		}
		appendUnionBookTier2Exclusions()
		sb.WriteString(`
    )
  )`)
	} else {
		if hasBookMeta {
			if bmCols["bgm_subject_id"] {
				sb.WriteString(`
  AND COALESCE(bm.bgm_subject_id, 0) = 0`)
			}
			if bmCols["bgm_cover_url"] {
				sb.WriteString(`
  AND COALESCE(bm.bgm_cover_url, '') = ''`)
			}
			if bmCols["bgm_cover_path"] {
				sb.WriteString(`
  AND COALESCE(bm.bgm_cover_path, '') = ''`)
			}
			if bmCols["ext_cover_url"] {
				sb.WriteString(`
  AND COALESCE(bm.ext_cover_url, '') = ''`)
			}
			if bmCols["ext_cover_path"] {
				sb.WriteString(`
  AND COALESCE(bm.ext_cover_path, '') = ''`)
			}
		}
		if hasSeriesMeta && smCols["bgm_subject_id"] {
			sb.WriteString(`
  AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if hasBookCandidates {
			sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM book_cover_candidates bcc WHERE bcc.book_id = b.id)`)
		}
		appendUnionBookTier2Exclusions()
	}
}

func sampleRealThumbnails(
	ctx context.Context,
	db *sql.DB,
	srcDataDir, dstDataDir string,
	now time.Time,
) ([]sampledThumbnailInfo, map[string]int, error) {
	skips := make(map[string]int)
	seriesSampled, seriesEligible, err := sampleRealSeriesThumbnails(ctx, db, srcDataDir, dstDataDir, now, skips)
	if err != nil {
		return nil, skips, err
	}
	bookSampled, bookEligible, err := sampleRealBookThumbnails(ctx, db, srcDataDir, dstDataDir, now, skips)
	if err != nil {
		return nil, skips, err
	}
	out := make([]sampledThumbnailInfo, 0, len(seriesSampled)+len(bookSampled))
	out = append(out, seriesSampled...)
	out = append(out, bookSampled...)
	totalEligible := seriesEligible + bookEligible
	if totalEligible > 0 && len(out) == 0 {
		return nil, skips, fmt.Errorf(
			"zero real thumbnails copied despite %d eligible direct-thumbnail candidate(s) (skips=%v)",
			totalEligible, skips,
		)
	}
	return out, skips, nil
}

func sampleRealSeriesThumbnails(
	ctx context.Context,
	db *sql.DB,
	srcDataDir, dstDataDir string,
	now time.Time,
	skips map[string]int,
) ([]sampledThumbnailInfo, int, error) {
	cands, firstBookQuery, err := queryEligibleSeriesThumbCandidates(ctx, db)
	if err != nil || len(cands) == 0 {
		return nil, 0, err
	}

	picked := make([]sampledThumbnailInfo, 0, maxSampledThumbCount)
	seenSeries := make(map[string]struct{}, maxSampledThumbCount)
	seenFiles := make(map[string]struct{}, maxSampledThumbCount)
	eligible := 0

	for _, c := range cands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenSeries[c.seriesID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, false) {
			skips["invalid_version"]++
			continue
		}
		var firstBookID string
		if err := db.QueryRowContext(ctx, firstBookQuery, c.seriesID).Scan(&firstBookID); err != nil || firstBookID != c.sourceBookID {
			skips["stale_first_book"]++
			continue
		}
		eligible++
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		srcPath := filepath.Join(srcDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
		copiedBytes, copiedHash, skipReason, err := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
		if err != nil {
			skips[skipReason]++
			continue
		}
		seenSeries[c.seriesID] = struct{}{}
		seenFiles[base] = struct{}{}
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "series",
			InternalID:     c.seriesID,
			CID:            c.seriesCID,
			Name:           c.seriesName,
			RelPath:        seriesThumbsRelDir + "/" + base,
			Bytes:          copiedBytes,
			ExpectedSHA256: copiedHash,
			IsSentinel:     false,
		})
	}
	return picked, eligible, nil
}

func sampleRealBookThumbnails(
	ctx context.Context,
	db *sql.DB,
	srcDataDir, dstDataDir string,
	now time.Time,
	skips map[string]int,
) ([]sampledThumbnailInfo, int, error) {
	cands, err := queryEligibleBookThumbCandidates(ctx, db)
	if err != nil || len(cands) == 0 {
		return nil, 0, err
	}

	picked := make([]sampledThumbnailInfo, 0, maxSampledThumbCount)
	seenBooks := make(map[string]struct{}, maxSampledThumbCount)
	seenFiles := make(map[string]struct{}, maxSampledThumbCount)
	eligible := 0

	for _, c := range cands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenBooks[c.bookID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, false) {
			skips["invalid_version"]++
			continue
		}
		eligible++
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		srcPath := filepath.Join(srcDataDir, filepath.FromSlash(bookThumbsRelDir), base)
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), base)
		copiedBytes, copiedHash, skipReason, err := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
		if err != nil {
			skips[skipReason]++
			continue
		}
		seenBooks[c.bookID] = struct{}{}
		seenFiles[base] = struct{}{}
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "book",
			InternalID:     c.bookID,
			FileID:         c.book.fileID,
			Name:           c.book.name,
			RelPath:        bookThumbsRelDir + "/" + base,
			Bytes:          copiedBytes,
			ExpectedSHA256: copiedHash,
			IsSentinel:     false,
		})
	}
	return picked, eligible, nil
}

func findThumbInSrcDir(thumbsSrcDir, kind, base, entityID string) (srcPath string, stemMatched bool) {
	var subdirs []string
	if kind == "series" {
		subdirs = []string{
			filepath.FromSlash(seriesThumbsRelDir),
			"series",
			"thumbnails",
			"",
		}
	} else {
		subdirs = []string{
			filepath.FromSlash(bookThumbsRelDir),
			filepath.FromSlash("thumbnails/book-thumbnails"),
			filepath.FromSlash("thumbnails/books"),
			"thumbnails",
			"",
		}
	}
	// First check exact filename from DB record.
	if isSafeSingleFilename(base) {
		for _, sub := range subdirs {
			p := filepath.Join(thumbsSrcDir, sub, base)
			if linfo, err := os.Lstat(p); err == nil && linfo.Mode()&os.ModeSymlink == 0 && linfo.Mode().IsRegular() && linfo.Size() > 0 && linfo.Size() <= maxSampledThumbFileSize {
				return p, false
			}
		}
	}
	// Next check <entityID>.{png,jpg,jpeg,webp} stem matches.
	if isSafeSingleFilename(entityID) {
		for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp"} {
			name := entityID + ext
			for _, sub := range subdirs {
				p := filepath.Join(thumbsSrcDir, sub, name)
				if linfo, err := os.Lstat(p); err == nil && linfo.Mode()&os.ModeSymlink == 0 && linfo.Mode().IsRegular() && linfo.Size() > 0 && linfo.Size() <= maxSampledThumbFileSize {
					return p, true
				}
			}
		}
	}
	return "", false
}

func mediaTypeForExt(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

// sampleOrMaterializeRealThumbnails supports --thumbs-src-dir on historical backups
// that contain SQLite snapshots without bundled thumbnails/ directories:
//  1. Copies matching regular files read-only from --thumbs-src-dir (and its thumbnails/ subdirs).
//  2. If fewer than 15 real thumbnails matched (e.g. legacy long-ID filename mismatch),
//     writes valid non-placeholder opaque PNGs (recording expected_sha256) for existing
//     eligible series_thumbnails/book_thumbnails rows first, and then for additional real
//     enabled non-sentinel series/books, guaranteeing >= 15 bare /thumbnail HTTP probes
//     whenever >= 15 eligible real entities exist.
func sampleOrMaterializeRealThumbnails(
	ctx context.Context,
	db *sql.DB,
	thumbsSrcDir, dstDataDir string,
	now time.Time,
) ([]sampledThumbnailInfo, map[string]int, error) {
	skips := make(map[string]int)
	picked := make([]sampledThumbnailInfo, 0, maxSampledThumbCount*2)
	seenSeries := make(map[string]struct{}, maxSampledThumbCount)
	seenBooks := make(map[string]struct{}, maxSampledThumbCount)
	seenSeriesFiles := make(map[string]struct{}, maxSampledThumbCount)
	seenBookFiles := make(map[string]struct{}, maxSampledThumbCount)

	unionLibs, err := loadUnionLibSet(ctx, db)
	if err != nil {
		return nil, skips, err
	}

	type mediaUpdate struct {
		table     string
		idCol     string
		idVal     string
		mediaType string
		size      int64
	}
	var copiedMediaUpdates []mediaUpdate

	seriesCands, firstBookQuery, err := queryEligibleSeriesThumbCandidates(ctx, db)
	if err != nil {
		return nil, skips, err
	}
	var missingSeriesCands []seriesThumbCandidate
	seriesCopied := 0
	for _, c := range seriesCands {
		if _, dup := seenSeries[c.seriesID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, unionLibs[c.book.libraryID], now, false) {
			skips["invalid_version"]++
			continue
		}
		var firstBookID string
		if err := db.QueryRowContext(ctx, firstBookQuery, c.seriesID).Scan(&firstBookID); err != nil || firstBookID != c.sourceBookID {
			skips["stale_first_book"]++
			continue
		}
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenSeriesFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		if seriesCopied < maxSampledThumbCount {
			if srcPath, stemMatched := findThumbInSrcDir(thumbsSrcDir, "series", base, c.seriesID); srcPath != "" {
				dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
				copiedBytes, copiedHash, skipReason, cErr := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
				if cErr == nil {
					seenSeries[c.seriesID] = struct{}{}
					seenSeriesFiles[base] = struct{}{}
					seriesCopied++
					if stemMatched {
						if mt := mediaTypeForExt(srcPath); mt != "" {
							copiedMediaUpdates = append(copiedMediaUpdates, mediaUpdate{
								table: "series_thumbnails", idCol: "series_id", idVal: c.seriesID, mediaType: mt, size: copiedBytes,
							})
						}
					}
					picked = append(picked, sampledThumbnailInfo{
						Kind:           "series",
						InternalID:     c.seriesID,
						CID:            c.seriesCID,
						Name:           c.seriesName,
						RelPath:        seriesThumbsRelDir + "/" + base,
						Bytes:          copiedBytes,
						ExpectedSHA256: copiedHash,
						IsSentinel:     false,
					})
					continue
				}
				skips[skipReason]++
			}
		}
		missingSeriesCands = append(missingSeriesCands, c)
	}

	bookCands, err := queryEligibleBookThumbCandidates(ctx, db)
	if err != nil {
		return nil, skips, err
	}
	var missingBookCands []bookThumbCandidate
	bookCopied := 0
	for _, c := range bookCands {
		if _, dup := seenBooks[c.bookID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, unionLibs[c.book.libraryID], now, false) {
			skips["invalid_version"]++
			continue
		}
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenBookFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		if bookCopied < maxSampledThumbCount {
			if srcPath, stemMatched := findThumbInSrcDir(thumbsSrcDir, "book", base, c.bookID); srcPath != "" {
				dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), base)
				copiedBytes, copiedHash, skipReason, cErr := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
				if cErr == nil {
					seenBooks[c.bookID] = struct{}{}
					seenBookFiles[base] = struct{}{}
					bookCopied++
					if stemMatched {
						if mt := mediaTypeForExt(srcPath); mt != "" {
							copiedMediaUpdates = append(copiedMediaUpdates, mediaUpdate{
								table: "book_thumbnails", idCol: "book_id", idVal: c.bookID, mediaType: mt, size: copiedBytes,
							})
						}
					}
					picked = append(picked, sampledThumbnailInfo{
						Kind:           "book",
						InternalID:     c.bookID,
						FileID:         c.book.fileID,
						Name:           c.book.name,
						RelPath:        bookThumbsRelDir + "/" + base,
						Bytes:          copiedBytes,
						ExpectedSHA256: copiedHash,
						IsSentinel:     false,
					})
					continue
				}
				skips[skipReason]++
			}
		}
		missingBookCands = append(missingBookCands, c)
	}

	if len(picked) >= maxSampledThumbCount && len(copiedMediaUpdates) == 0 {
		return picked, skips, nil
	}

	// Apply any stem-matched media_type updates and materialize non-placeholder 8x8
	// opaque PNGs to sandbox thumbnails/ until >= 15 real thumbnails are available.
	nowStr := now.UTC().Format(time.RFC3339Nano)
	writeProbePNG := func(dstPath, seed string) (int64, string, error) {
		rawPNG, err := makeDeterministicProbePNG(seed)
		if err != nil {
			return 0, "", err
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return 0, "", err
		}
		if err := os.WriteFile(dstPath, rawPNG, 0o600); err != nil {
			return 0, "", err
		}
		return int64(len(rawPNG)), sha256HexBytes(rawPNG), nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, skips, err
	}
	defer func() { _ = tx.Rollback() }()

	hasSeriesThumbs, _ := tableExists(ctx, tx, "series_thumbnails")
	hasBookThumbs, _ := tableExists(ctx, tx, "book_thumbnails")
	var stCols, btCols map[string]bool
	if hasSeriesThumbs {
		stCols, _ = tableColumnSet(ctx, tx, "series_thumbnails")
	}
	if hasBookThumbs {
		btCols, _ = tableColumnSet(ctx, tx, "book_thumbnails")
	}

	for _, upd := range copiedMediaUpdates {
		cols := stCols
		if upd.table == "book_thumbnails" {
			cols = btCols
		}
		if err := updateDynamicTx(ctx, tx, upd.table, cols, []colVal{
			{"media_type", upd.mediaType},
			{"size", upd.size},
			{"updated_at", nowStr},
		}, upd.idCol+" = ?", upd.idVal); err != nil {
			return nil, skips, err
		}
	}

	// Phase 1a: Materialize missing files for existing eligible series_thumbnails rows.
	for _, c := range missingSeriesCands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		base := strings.TrimSpace(c.thumbPath)
		if _, dup := seenSeries[c.seriesID]; dup {
			continue
		}
		if _, dup := seenSeriesFiles[base]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "series:"+c.seriesID)
		if wErr != nil {
			return nil, skips, wErr
		}
		if err := updateDynamicTx(ctx, tx, "series_thumbnails", stCols, []colVal{
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"updated_at", nowStr},
		}, "series_id = ?", c.seriesID); err != nil {
			return nil, skips, err
		}
		seenSeries[c.seriesID] = struct{}{}
		seenSeriesFiles[base] = struct{}{}
		skips["materialized_series_existing"]++
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "series",
			InternalID:     c.seriesID,
			CID:            c.seriesCID,
			Name:           c.seriesName,
			RelPath:        seriesThumbsRelDir + "/" + base,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}

	// Phase 1b: Materialize missing files for existing eligible book_thumbnails rows.
	for _, c := range missingBookCands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		base := strings.TrimSpace(c.thumbPath)
		if _, dup := seenBooks[c.bookID]; dup {
			continue
		}
		if _, dup := seenBookFiles[base]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), base)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "book:"+c.bookID)
		if wErr != nil {
			return nil, skips, wErr
		}
		if err := updateDynamicTx(ctx, tx, "book_thumbnails", btCols, []colVal{
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"updated_at", nowStr},
		}, "book_id = ?", c.bookID); err != nil {
			return nil, skips, err
		}
		seenBooks[c.bookID] = struct{}{}
		seenBookFiles[base] = struct{}{}
		skips["materialized_book_existing"]++
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "book",
			InternalID:     c.bookID,
			FileID:         c.book.fileID,
			Name:           c.book.name,
			RelPath:        bookThumbsRelDir + "/" + base,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}

	// Phase 2a: If still < 15, materialize series_thumbnails rows + PNGs for real
	// enabled non-sentinel series that do not yet have a series_thumbnails row.
	if len(picked) < maxSampledThumbCount && hasSeriesThumbs {
		if err := materializeMissingSeriesProbeRowsTx(ctx, tx, stCols, dstDataDir, nowStr, seenSeries, seenSeriesFiles, writeProbePNG, skips, &picked); err != nil {
			return nil, skips, err
		}
	}

	// Phase 2b: If still < 15 and book_thumbnails exists, materialize book_thumbnails
	// rows + PNGs for real enabled non-sentinel books without existing rows.
	if len(picked) < maxSampledThumbCount && hasBookThumbs {
		if err := materializeMissingBookProbeRowsTx(ctx, tx, btCols, dstDataDir, nowStr, seenBooks, seenBookFiles, writeProbePNG, skips, &picked); err != nil {
			return nil, skips, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, skips, err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	return picked, skips, nil
}

func materializeMissingSeriesProbeRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	stCols map[string]bool,
	dstDataDir, nowStr string,
	seenSeries, seenSeriesFiles map[string]struct{},
	writeProbePNG func(dstPath, seed string) (int64, string, error),
	skips map[string]int,
	picked *[]sampledThumbnailInfo,
) error {
	for _, tbl := range []string{"series", "books", "libraries"} {
		if ok, _ := tableExists(ctx, tx, tbl); !ok {
			return nil
		}
	}
	libCols, _ := tableColumnSet(ctx, tx, "libraries")
	seriesCols, _ := tableColumnSet(ctx, tx, "series")
	bookCols, _ := tableColumnSet(ctx, tx, "books")
	hasUnionLayers, _ := tableExists(ctx, tx, "union_layers")
	hasUnionSeriesSources, _ := tableExists(ctx, tx, "union_series_sources")
	hasSeriesMeta, _ := tableExists(ctx, tx, "series_metadata")
	hasSeriesCandidates, _ := tableExists(ctx, tx, "series_cover_candidates")
	hasBookMeta, _ := tableExists(ctx, tx, "book_metadata")
	hasUnionBookSources, _ := tableExists(ctx, tx, "union_book_sources")
	var smCols, bmCols map[string]bool
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, tx, "series_metadata")
	}
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, tx, "book_metadata")
	}

	cidExpr := `''`
	if seriesCols["cid"] {
		cidExpr = `COALESCE(s.cid, '')`
	}
	var sb strings.Builder
	sb.WriteString(`
SELECT s.id, ` + cidExpr + `, COALESCE(s.name, '')
FROM series s
JOIN libraries l ON l.id = s.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = s.id`)
	}
	sb.WriteString(`
WHERE (s.id < ? OR s.id >= ?)
  AND NOT EXISTS (SELECT 1 FROM series_thumbnails st WHERE st.series_id = s.id)`)
	appendSeriesDirectCoverPredicates(&sb, "s.id", "", hasUnionLayers, hasSeriesMeta, smCols, hasSeriesCandidates, hasUnionSeriesSources, hasBookMeta, bmCols, hasUnionBookSources)
	sb.WriteString(`
ORDER BY s.rowid ASC
LIMIT 200`)

	rows, err := tx.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return err
	}
	defer rows.Close()
	type seriesSeed struct {
		id, cid, name string
	}
	var candidates []seriesSeed
	for rows.Next() {
		var s seriesSeed
		if err := rows.Scan(&s.id, &s.cid, &s.name); err != nil {
			return err
		}
		candidates = append(candidates, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()

	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `file_modified_at`
	}
	orderExpr := `number_sort ASC, name COLLATE NOCASE ASC, id ASC`
	if bookCols["number_sort_override"] {
		orderExpr = `COALESCE(number_sort_override, number_sort) ASC, name COLLATE NOCASE ASC, id ASC`
	}
	firstBookSQL := `SELECT id, library_id, file_id, name, size, ` + sha1Expr + `, ` + mtimeExpr + ` FROM books WHERE series_id = ? ORDER BY ` + orderExpr + ` LIMIT 1`

	for _, s := range candidates {
		if len(*picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenSeries[s.id]; dup {
			continue
		}
		var b canaryBookRow
		if err := tx.QueryRowContext(ctx, firstBookSQL, s.id).Scan(
			&b.id, &b.libraryID, &b.fileID, &b.name, &b.size, &b.sha1, &b.fileModifiedAt,
		); err != nil {
			continue
		}
		// Skip if the first book itself has a custom cover override that would bypass series_thumbnails.
		if hasBookMeta && (bmCols["custom_cover_path"] || bmCols["custom_cover_url"]) {
			var customCnt int
			var preds []string
			if bmCols["custom_cover_path"] {
				preds = append(preds, `COALESCE(custom_cover_path, '') <> ''`)
			}
			if bmCols["custom_cover_url"] {
				preds = append(preds, `COALESCE(custom_cover_url, '') <> ''`)
			}
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM book_metadata WHERE book_id = ? AND (`+strings.Join(preds, " OR ")+`)`, b.id).Scan(&customCnt)
			if customCnt > 0 {
				continue
			}
		}
		fname := "canary_probe_s_" + sha256Hex(s.id)[:16] + ".png"
		if _, dup := seenSeriesFiles[fname]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), fname)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "series:"+s.id)
		if wErr != nil {
			return wErr
		}
		ver := canaryBookVersion(b)
		if err := insertDynamicTx(ctx, tx, "series_thumbnails", stCols, []colVal{
			{"series_id", s.id},
			{"source_book_id", b.id},
			{"source_version", ver},
			{"path", fname},
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"generation_duration_ns", 1},
			{"created_at", nowStr},
			{"updated_at", nowStr},
		}); err != nil {
			return err
		}
		seenSeries[s.id] = struct{}{}
		seenSeriesFiles[fname] = struct{}{}
		skips["materialized_series_new"]++
		*picked = append(*picked, sampledThumbnailInfo{
			Kind:           "series",
			InternalID:     s.id,
			CID:            s.cid,
			Name:           s.name,
			RelPath:        seriesThumbsRelDir + "/" + fname,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}
	return nil
}

func materializeMissingBookProbeRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	btCols map[string]bool,
	dstDataDir, nowStr string,
	seenBooks, seenBookFiles map[string]struct{},
	writeProbePNG func(dstPath, seed string) (int64, string, error),
	skips map[string]int,
	picked *[]sampledThumbnailInfo,
) error {
	for _, tbl := range []string{"books", "libraries"} {
		if ok, _ := tableExists(ctx, tx, tbl); !ok {
			return nil
		}
	}
	libCols, _ := tableColumnSet(ctx, tx, "libraries")
	bookCols, _ := tableColumnSet(ctx, tx, "books")
	hasUnionLayers, _ := tableExists(ctx, tx, "union_layers")
	hasUnionBookSources, _ := tableExists(ctx, tx, "union_book_sources")
	hasUnionSeriesSources, _ := tableExists(ctx, tx, "union_series_sources")
	hasBookMeta, _ := tableExists(ctx, tx, "book_metadata")
	hasSeriesMeta, _ := tableExists(ctx, tx, "series_metadata")
	hasBookCandidates, _ := tableExists(ctx, tx, "book_cover_candidates")
	var bmCols, smCols map[string]bool
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, tx, "book_metadata")
	}
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, tx, "series_metadata")
	}

	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(b.sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `b.file_modified_at`
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT b.id, b.library_id, b.file_id, b.name, b.size, ` + sha1Expr + `, ` + mtimeExpr + `
FROM books b
JOIN libraries l ON l.id = b.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	if hasBookMeta {
		sb.WriteString(`
LEFT JOIN book_metadata bm ON bm.book_id = b.id`)
	}
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id`)
	}
	sb.WriteString(`
WHERE (b.id < ? OR b.id >= ?)
  AND NOT EXISTS (SELECT 1 FROM book_thumbnails bt WHERE bt.book_id = b.id)`)
	appendBookDirectCoverPredicates(&sb, "b.id", hasUnionLayers, hasBookMeta, bmCols, hasSeriesMeta, smCols, hasBookCandidates, hasUnionBookSources, hasUnionSeriesSources)
	sb.WriteString(`
ORDER BY b.rowid ASC
LIMIT 200`)

	rows, err := tx.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return err
	}
	defer rows.Close()
	var candidates []canaryBookRow
	for rows.Next() {
		var b canaryBookRow
		if err := rows.Scan(&b.id, &b.libraryID, &b.fileID, &b.name, &b.size, &b.sha1, &b.fileModifiedAt); err != nil {
			return err
		}
		candidates = append(candidates, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()

	for _, b := range candidates {
		if len(*picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenBooks[b.id]; dup {
			continue
		}
		fname := "canary_probe_b_" + sha256Hex(b.id)[:16] + ".png"
		if _, dup := seenBookFiles[fname]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), fname)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "book:"+b.id)
		if wErr != nil {
			return wErr
		}
		ver := canaryBookVersion(b)
		if err := insertDynamicTx(ctx, tx, "book_thumbnails", btCols, []colVal{
			{"book_id", b.id},
			{"source_version", ver},
			{"path", fname},
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"generation_duration_ns", 1},
			{"created_at", nowStr},
			{"updated_at", nowStr},
		}); err != nil {
			return err
		}
		seenBooks[b.id] = struct{}{}
		seenBookFiles[fname] = struct{}{}
		skips["materialized_book_new"]++
		*picked = append(*picked, sampledThumbnailInfo{
			Kind:           "book",
			InternalID:     b.id,
			FileID:         b.fileID,
			Name:           b.name,
			RelPath:        bookThumbsRelDir + "/" + fname,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}
	return nil
}

// snapshotConservationBaseline is the adaptive entry point for snapshotting all
// 9 conservation dimensions over legacy and modern schemas via sqlite_master and
// PRAGMA table_info.
func snapshotConservationBaseline(
	ctx context.Context,
	db *sql.DB,
	now time.Time,
	strictExact bool,
) (conservationBaseline, error) {
	return computeConservationBaseline(ctx, db, now, strictExact)
}

// computeConservationBaseline snapshots all 9 conservation dimensions strictly
// over non-sentinel real rows (excluding canary_fossil_* so sentinel union
// rebuilds can never mask lost real rows), using idx_zip_indexes_summary for
// zip_indexes and idx_books_epub_state_nonempty when present.
func computeConservationBaseline(
	ctx context.Context,
	db *sql.DB,
	now time.Time,
	strictExact bool,
) (conservationBaseline, error) {
	var b conservationBaseline
	hasBooks, err := tableExists(ctx, db, "books")
	if err != nil {
		return b, err
	}
	if !hasBooks {
		return b, nil
	}
	bookCols, err := tableColumnSet(ctx, db, "books")
	if err != nil {
		return b, err
	}
	unionLibs, err := loadUnionLibSet(ctx, db)
	if err != nil {
		return b, err
	}

	bLibExpr := `b.library_id`
	if !bookCols["library_id"] {
		bLibExpr = `''`
	}
	bSha1Expr := `COALESCE(b.sha1, '')`
	if !bookCols["sha1"] {
		bSha1Expr = `''`
	}
	bMtimeExpr := `b.file_modified_at`
	if !bookCols["file_modified_at"] {
		bMtimeExpr = `NULL`
	}
	bookColsSQL := bLibExpr + `, b.file_id, b.name, b.size, ` + bSha1Expr + `, ` + bMtimeExpr

	// 1. booksTotal (non-sentinel real books only)
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM books WHERE (id < ? OR id >= ?)`,
		canaryFossilPrefix, canaryFossilPrefixUpper,
	).Scan(&b.BooksTotal); err != nil {
		return b, fmt.Errorf("count books: %w", err)
	}

	// 2. seriesTotal (non-sentinel real series only)
	if ok, _ := tableExists(ctx, db, "series"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM series WHERE (id < ? OR id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.SeriesTotal); err != nil {
			return b, fmt.Errorf("count series: %w", err)
		}
	}

	countValidDerived := func(query string, args ...any) (int64, error) {
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		var count int64
		for rows.Next() {
			var storedVer string
			var book canaryBookRow
			if err := rows.Scan(
				&storedVer,
				&book.libraryID, &book.fileID, &book.name, &book.size, &book.sha1, &book.fileModifiedAt,
			); err != nil {
				return 0, err
			}
			if isDerivedVersionValid(storedVer, book, unionLibs[book.libraryID], now, strictExact) {
				count++
			}
		}
		return count, rows.Err()
	}

	// 3. validSeriesThumbnails (non-sentinel real series only)
	if ok, _ := tableExists(ctx, db, "series_thumbnails"); ok {
		n, err := countValidDerived(`
SELECT st.source_version, `+bookColsSQL+`
FROM series_thumbnails st
JOIN books b ON b.id = st.source_book_id
WHERE (st.series_id < ? OR st.series_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid series_thumbnails: %w", err)
		}
		b.ValidSeriesThumbnails = n
	}

	// 4. validBookThumbnails (non-sentinel real books only)
	if ok, _ := tableExists(ctx, db, "book_thumbnails"); ok {
		n, err := countValidDerived(`
SELECT bt.source_version, `+bookColsSQL+`
FROM book_thumbnails bt
JOIN books b ON b.id = bt.book_id
WHERE (bt.book_id < ? OR bt.book_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid book_thumbnails: %w", err)
		}
		b.ValidBookThumbnails = n
	}

	// 5. validZipIndexes (non-sentinel real books only; uses idx_zip_indexes_summary).
	if ok, _ := tableExists(ctx, db, "zip_indexes"); ok {
		zipQuery := `
SELECT z.version, ` + bookColsSQL + `
FROM zip_indexes z
JOIN books b ON b.id = z.book_id
WHERE (z.book_id < ? OR z.book_id >= ?)`
		if hasIdx, _ := indexExists(ctx, db, "idx_zip_indexes_summary"); hasIdx {
			zipQuery = `
SELECT z.version, ` + bookColsSQL + `
FROM zip_indexes z INDEXED BY idx_zip_indexes_summary
JOIN books b ON b.id = z.book_id
WHERE (z.book_id < ? OR z.book_id >= ?)`
		}
		n, err := countValidDerived(zipQuery, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid zip_indexes: %w", err)
		}
		b.ValidZipIndexes = n
	}

	// 6. validComicInfoVersions (non-sentinel real books only)
	if ok, _ := tableExists(ctx, db, "book_metadata"); ok {
		if hasCI, _ := columnExists(ctx, db, "book_metadata", "comicinfo_version"); hasCI {
			n, err := countValidDerived(`
SELECT bm.comicinfo_version, `+bookColsSQL+`
FROM book_metadata bm
JOIN books b ON b.id = bm.book_id
WHERE bm.comicinfo_version <> ''
  AND (bm.book_id < ? OR bm.book_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper)
			if err != nil {
				return b, fmt.Errorf("count valid comicinfo_version: %w", err)
			}
			b.ValidComicInfoVersions = n
		}
	}

	// 7. validEPUBLayoutVersions (non-sentinel real books only)
	if bookCols["epub_layout_version"] {
		epubQuery := `
SELECT b.epub_layout_version, ` + bookColsSQL + `
FROM books b
WHERE b.epub_layout_version <> ''
  AND (b.id < ? OR b.id >= ?)`
		if hasIdx, _ := indexExists(ctx, db, "idx_books_epub_state_nonempty"); hasIdx {
			epubQuery = `
SELECT b.epub_layout_version, ` + bookColsSQL + `
FROM books b INDEXED BY idx_books_epub_state_nonempty
WHERE (b.epub_layout <> '' OR b.epub_layout_version <> '' OR b.reading_dir_hint <> '')
  AND b.epub_layout_version <> ''
  AND (b.id < ? OR b.id >= ?)`
		}
		n, err := countValidDerived(epubQuery, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid epub_layout_version: %w", err)
		}
		b.ValidEPUBLayoutVersions = n
	}

	// 8. readProgressTotal & readProgressCompleted (non-sentinel real rows only)
	if ok, _ := tableExists(ctx, db, "book_read_progress"); ok {
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(CASE WHEN completed <> 0 THEN 1 ELSE 0 END), 0)
FROM book_read_progress
WHERE (book_id < ? OR book_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper).Scan(&b.ReadProgressTotal, &b.ReadProgressCompleted); err != nil {
			return b, fmt.Errorf("count book_read_progress: %w", err)
		}
	}

	// 9. collections, readlists, Kobo entitlements & series_tags (non-sentinel real rows only)
	if ok, _ := tableExists(ctx, db, "collections"); ok {
		var n int64
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM collections WHERE (id < ? OR id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&n); err != nil {
			return b, fmt.Errorf("count collections: %w", err)
		}
		b.CollectionsTotal = &n
	}
	if ok, _ := tableExists(ctx, db, "collection_series"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM collection_series WHERE (collection_id < ? OR collection_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.CollectionSeriesTotal); err != nil {
			return b, fmt.Errorf("count collection_series: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, db, "readlists"); ok {
		var n int64
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM readlists WHERE (id < ? OR id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&n); err != nil {
			return b, fmt.Errorf("count readlists: %w", err)
		}
		b.ReadlistsTotal = &n
	}
	if ok, _ := tableExists(ctx, db, "readlist_books"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM readlist_books WHERE (readlist_id < ? OR readlist_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.ReadlistBooksTotal); err != nil {
			return b, fmt.Errorf("count readlist_books: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, db, "series_tags"); ok {
		var n int64
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM series_tags WHERE (series_id < ? OR series_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&n); err != nil {
			return b, fmt.Errorf("count series_tags: %w", err)
		}
		b.SeriesTagsTotal = &n
	}
	if ok, _ := tableExists(ctx, db, "kobo_device_entitlements"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM kobo_device_entitlements WHERE is_removed = 0 AND (device_id < ? OR device_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.KoboActiveEntitlementsTotal); err != nil {
			return b, fmt.Errorf("count kobo_device_entitlements: %w", err)
		}
	}

	return b, nil
}

func thumbnailEndpoint(kind, publicID string) string {
	switch kind {
	case "series":
		return "/api/v1/series/" + publicID + "/thumbnail"
	case "book":
		return "/api/v1/books/" + publicID + "/thumbnail"
	default:
		return ""
	}
}

// resolveEntityForAudit resolves a pre-upgrade internal ID to its post-upgrade
// (internalID, publicID) pair, supporting:
//  1. Direct PK match (id = ? -> publicID = COALESCE(NULLIF(short_id, ”), id))
//  2. short_id match (if caller passed an already-canonical TSID)
//  3. Optional id_aliases lookup (if a cross-generation migration rewrote PKs)
//  4. Natural-key lookup fallback (books.file_id, series.cid, libraries.root_cid, or name)
func resolveEntityForAudit(
	ctx context.Context,
	db *sql.DB,
	table, rawID, naturalCol, naturalVal string,
) (resolvedID, publicID string, ok bool) {
	hasShortID, _ := columnExists(ctx, db, table, "short_id")
	pubExpr := `id`
	if hasShortID {
		pubExpr = `COALESCE(NULLIF(short_id, ''), id)`
	}

	// 1. Direct primary key lookup.
	if err := db.QueryRowContext(ctx, `SELECT id, `+pubExpr+` FROM `+table+` WHERE id = ?`, rawID).Scan(&resolvedID, &publicID); err == nil {
		return resolvedID, publicID, true
	}

	// 2. short_id lookup (if rawID is already a TSID).
	if hasShortID {
		if norm, isTSID := id.NormalizeIncomingTSID(rawID); isTSID {
			if err := db.QueryRowContext(ctx, `SELECT id, `+pubExpr+` FROM `+table+` WHERE short_id = ? AND short_id <> ''`, norm).Scan(&resolvedID, &publicID); err == nil {
				return resolvedID, publicID, true
			}
		}
	}

	// 3. Optional id_aliases table lookup.
	if hasAliases, _ := tableExists(ctx, db, "id_aliases"); hasAliases {
		if aliasCols, cErr := tableColumnSet(ctx, db, "id_aliases"); cErr == nil {
			for _, pair := range [][2]string{
				{"old_id", "new_id"},
				{"legacy_id", "new_id"},
				{"legacy_id", "current_id"},
				{"source_id", "target_id"},
			} {
				if aliasCols[pair[0]] && aliasCols[pair[1]] {
					var mapped string
					if err := db.QueryRowContext(ctx,
						`SELECT `+pair[1]+` FROM id_aliases WHERE `+pair[0]+` = ? LIMIT 1`, rawID,
					).Scan(&mapped); err == nil && mapped != "" {
						if err := db.QueryRowContext(ctx, `SELECT id, `+pubExpr+` FROM `+table+` WHERE id = ?`, mapped).Scan(&resolvedID, &publicID); err == nil {
							return resolvedID, publicID, true
						}
					}
					break
				}
			}
		}
	}

	// 4. Natural-key lookup fallback.
	if naturalCol != "" && naturalVal != "" {
		if hasCol, _ := columnExists(ctx, db, table, naturalCol); hasCol {
			if err := db.QueryRowContext(ctx,
				`SELECT id, `+pubExpr+` FROM `+table+` WHERE `+naturalCol+` = ? LIMIT 1`, naturalVal,
			).Scan(&resolvedID, &publicID); err == nil {
				return resolvedID, publicID, true
			}
		}
	}

	return "", "", false
}

func resolveSampledThumbnailList(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	items []sampledThumbnailInfo,
	expectUpgraded bool,
) ([]resolvedSampledThumbnail, []string) {
	resolved := make([]resolvedSampledThumbnail, 0, len(items))
	failures := make([]string, 0)

	for _, item := range items {
		diskPath := filepath.Join(dataDir, filepath.FromSlash(item.RelPath))
		info, statErr := statRegularFile(diskPath)
		if statErr != nil || info.Size() <= 0 {
			failures = append(failures,
				fmt.Sprintf("sampled_thumbnail_missing_on_disk:%s:%s:%s", item.Kind, item.InternalID, item.RelPath))
			continue
		}
		diskHash, hashErr := sha256File(diskPath)
		if hashErr != nil {
			failures = append(failures,
				fmt.Sprintf("sampled_thumbnail_hash_error:%s:%s:%v", item.Kind, item.InternalID, hashErr))
			continue
		}
		if item.ExpectedSHA256 != "" && diskHash != item.ExpectedSHA256 {
			failures = append(failures,
				fmt.Sprintf("sampled_thumbnail_sha256_mismatch:%s:%s:got=%s,want=%s", item.Kind, item.InternalID, diskHash, item.ExpectedSHA256))
			continue
		}

		var table, natCol, natVal string
		switch item.Kind {
		case "series":
			table = "series"
			if item.CID != "" {
				natCol, natVal = "cid", item.CID
			} else if item.Name != "" {
				natCol, natVal = "name", item.Name
			}
		case "book":
			table = "books"
			if item.FileID != "" {
				natCol, natVal = "file_id", item.FileID
			} else if item.Name != "" {
				natCol, natVal = "name", item.Name
			}
		default:
			failures = append(failures, fmt.Sprintf("sampled_thumbnail_unknown_kind:%q:%s", item.Kind, item.InternalID))
			continue
		}

		resolvedID, publicID, ok := resolveEntityForAudit(ctx, mainDB, table, item.InternalID, natCol, natVal)
		if !ok {
			failures = append(failures, fmt.Sprintf("sampled_thumbnail_entity_missing:%s:%s", item.Kind, item.InternalID))
			continue
		}
		if expectUpgraded && !id.IsCanonicalTSID(publicID) {
			failures = append(failures, fmt.Sprintf("sampled_thumbnail_short_id_invalid:%s:%s:got=%q", item.Kind, resolvedID, publicID))
		}
		minBytes := item.Bytes
		if minBytes <= 0 {
			minBytes = info.Size()
		}
		resolved = append(resolved, resolvedSampledThumbnail{
			Kind:             item.Kind,
			InternalID:       resolvedID,
			PublicID:         publicID,
			Endpoint:         thumbnailEndpoint(item.Kind, publicID),
			RelPath:          item.RelPath,
			ExpectedMinBytes: minBytes,
			ExpectedSHA256:   diskHash,
			IsSentinel:       item.IsSentinel,
		})
	}
	return resolved, failures
}

func discoverUpgradedThumbnailProbes(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	expectUpgraded bool,
) ([]resolvedSampledThumbnail, []string) {
	now := time.Now().UTC()
	var items []sampledThumbnailInfo

	if seriesCands, firstBookQuery, err := queryEligibleSeriesThumbCandidates(ctx, mainDB); err == nil {
		count := 0
		for _, c := range seriesCands {
			if count >= maxSampledThumbCount {
				break
			}
			if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, expectUpgraded) {
				continue
			}
			var firstBookID string
			if qErr := mainDB.QueryRowContext(ctx, firstBookQuery, c.seriesID).Scan(&firstBookID); qErr != nil || firstBookID != c.sourceBookID {
				continue
			}
			base := strings.TrimSpace(c.thumbPath)
			if !isSafeSingleFilename(base) {
				continue
			}
			diskPath := filepath.Join(dataDir, filepath.FromSlash(seriesThumbsRelDir), base)
			info, sErr := statRegularFile(diskPath)
			if sErr != nil || info.Size() <= 0 {
				continue
			}
			items = append(items, sampledThumbnailInfo{
				Kind:       "series",
				InternalID: c.seriesID,
				CID:        c.seriesCID,
				Name:       c.seriesName,
				RelPath:    seriesThumbsRelDir + "/" + base,
				Bytes:      info.Size(),
				IsSentinel: false,
			})
			count++
		}
	}

	if bookCands, err := queryEligibleBookThumbCandidates(ctx, mainDB); err == nil {
		count := 0
		for _, c := range bookCands {
			if count >= maxSampledThumbCount {
				break
			}
			if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, expectUpgraded) {
				continue
			}
			base := strings.TrimSpace(c.thumbPath)
			if !isSafeSingleFilename(base) {
				continue
			}
			diskPath := filepath.Join(dataDir, filepath.FromSlash(bookThumbsRelDir), base)
			info, sErr := statRegularFile(diskPath)
			if sErr != nil || info.Size() <= 0 {
				continue
			}
			items = append(items, sampledThumbnailInfo{
				Kind:       "book",
				InternalID: c.bookID,
				FileID:     c.book.fileID,
				Name:       c.book.name,
				RelPath:    bookThumbsRelDir + "/" + base,
				Bytes:      info.Size(),
				IsSentinel: false,
			})
			count++
		}
	}

	return resolveSampledThumbnailList(ctx, dataDir, mainDB, items, expectUpgraded)
}

func runConservationAudit(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	prepareReportPath string,
	expectUpgraded bool,
) (*conservationAuditReport, error) {
	prepRep, err := loadPrepareReport(prepareReportPath)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	post, err := snapshotConservationBaseline(ctx, mainDB, now, expectUpgraded)
	if err != nil {
		return nil, err
	}

	audit := &conservationAuditReport{
		Pre:                       prepRep.ConservationBaseline,
		Post:                      post,
		ResolvedSampledThumbnails: make([]resolvedSampledThumbnail, 0, len(prepRep.SampledThumbnails)),
		Failures:                  make([]string, 0),
	}

	checkExact := func(metric string, preVal, postVal int64) {
		if postVal < preVal {
			audit.Failures = append(audit.Failures, fmt.Sprintf("%s: post=%d < pre=%d", metric, postVal, preVal))
		} else if postVal != preVal {
			audit.Failures = append(audit.Failures, fmt.Sprintf("%s: post=%d != pre=%d", metric, postVal, preVal))
		}
	}
	checkAtLeast := func(metric string, preVal, postVal int64) {
		if postVal < preVal {
			audit.Failures = append(audit.Failures, fmt.Sprintf("%s: post=%d < pre=%d", metric, postVal, preVal))
		}
	}

	checkExact("booksTotal", audit.Pre.BooksTotal, audit.Post.BooksTotal)
	checkExact("seriesTotal", audit.Pre.SeriesTotal, audit.Post.SeriesTotal)
	checkAtLeast("validSeriesThumbnails", audit.Pre.ValidSeriesThumbnails, audit.Post.ValidSeriesThumbnails)
	checkAtLeast("validBookThumbnails", audit.Pre.ValidBookThumbnails, audit.Post.ValidBookThumbnails)
	checkAtLeast("validZipIndexes", audit.Pre.ValidZipIndexes, audit.Post.ValidZipIndexes)
	checkAtLeast("validComicInfoVersions", audit.Pre.ValidComicInfoVersions, audit.Post.ValidComicInfoVersions)
	checkAtLeast("validEPUBLayoutVersions", audit.Pre.ValidEPUBLayoutVersions, audit.Post.ValidEPUBLayoutVersions)
	checkExact("readProgressTotal", audit.Pre.ReadProgressTotal, audit.Post.ReadProgressTotal)
	checkExact("readProgressCompleted", audit.Pre.ReadProgressCompleted, audit.Post.ReadProgressCompleted)
	checkExact("collectionSeriesTotal", audit.Pre.CollectionSeriesTotal, audit.Post.CollectionSeriesTotal)
	checkExact("readlistBooksTotal", audit.Pre.ReadlistBooksTotal, audit.Post.ReadlistBooksTotal)
	checkExact("koboActiveEntitlementsTotal", audit.Pre.KoboActiveEntitlementsTotal, audit.Post.KoboActiveEntitlementsTotal)
	if audit.Pre.CollectionsTotal != nil && audit.Post.CollectionsTotal != nil {
		checkExact("collectionsTotal", *audit.Pre.CollectionsTotal, *audit.Post.CollectionsTotal)
	}
	if audit.Pre.ReadlistsTotal != nil && audit.Post.ReadlistsTotal != nil {
		checkExact("readlistsTotal", *audit.Pre.ReadlistsTotal, *audit.Post.ReadlistsTotal)
	}
	if audit.Pre.SeriesTagsTotal != nil && audit.Post.SeriesTagsTotal != nil {
		checkExact("seriesTagsTotal", *audit.Pre.SeriesTagsTotal, *audit.Post.SeriesTagsTotal)
	}

	if prepRep.SentinelsInjected && expectUpgraded {
		adminID := prepRep.AdminUserID
		if adminID == "" {
			adminID = database.PrimaryAdminUserID
		}
		caps := fullSentinelCaps()
		if prepRep.SentinelCapabilities != nil {
			caps = *prepRep.SentinelCapabilities
		}
		sentinelFailures := verifyLivingFossilSentinels(ctx, mainDB, adminID, caps)
		if len(sentinelFailures) == 0 {
			audit.SentinelsVerified = true
		} else {
			audit.Failures = append(audit.Failures, sentinelFailures...)
		}
	}

	// Verify all sentinel & sampled thumbnail files still exist on disk and resolve publicId + endpoint.
	resolvedThumbs, thumbFailures := resolveSampledThumbnailList(ctx, dataDir, mainDB, prepRep.SampledThumbnails, expectUpgraded)
	audit.ResolvedSampledThumbnails = resolvedThumbs
	audit.Failures = append(audit.Failures, thumbFailures...)

	audit.Passed = len(audit.Failures) == 0
	return audit, nil
}
