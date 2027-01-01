// MangaBaka v2 sidecar FTS5 indexing, upstream entry retrieval, and scoring row loaders.
// INVARIANT(§2.8, §2.9, §5.15)

package extmeta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func buildSidecarForSchema(
	ctx context.Context,
	upDB, sideDB *sql.DB,
	resolvedSchema string,
	onProgress func(int64),
) (int64, error) {
	switch resolvedSchema {
	case SchemaMangaAlphaMetaV1, SchemaMangaAlphaMetaV2:
		return buildSidecarFromMangaAlphaMetaV1(ctx, upDB, sideDB, onProgress)
	case SchemaGalleryV1:
		return buildSidecarFromGalleryV1(ctx, upDB, sideDB, onProgress)
	case SchemaKomgaSQLiteV1:
		return buildSidecarFromKomgaSQLiteV1(ctx, upDB, sideDB, onProgress)
	case SchemaMangaBakaV2:
		return buildSidecarFromMangaBakaV2(ctx, upDB, sideDB, onProgress)
	default:
		return 0, fmt.Errorf("%w: %q", ErrUnsupportedSchema, resolvedSchema)
	}
}

func sqlOptionalStrExpr(cols map[string]bool, name string) string {
	if cols[name] {
		return "COALESCE(CAST(" + name + " AS TEXT),'')"
	}
	return "''"
}

func sqlOptionalNumExpr(cols map[string]bool, name string) string {
	if cols[name] {
		return "COALESCE(" + name + ",0)"
	}
	return "0"
}

func buildMangaBakaSidecarQuery(cols map[string]bool) string {
	return fmt.Sprintf(`
SELECT rowid, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s
FROM series
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`,
		sqlOptionalStrExpr(cols, "id"),
		sqlOptionalStrExpr(cols, "state"),
		sqlOptionalStrExpr(cols, "title"),
		sqlOptionalStrExpr(cols, "romanized_title"),
		sqlOptionalStrExpr(cols, "native_title"),
		sqlOptionalStrExpr(cols, "content_rating"),
		sqlOptionalNumExpr(cols, "is_nsfw"),
		sqlOptionalStrExpr(cols, "secondary_titles_en"),
		sqlOptionalStrExpr(cols, "secondary_titles_ja"),
		sqlOptionalStrExpr(cols, "secondary_titles_ja_ro"),
		sqlOptionalStrExpr(cols, "secondary_titles"),
		sqlOptionalStrExpr(cols, "authors"),
		sqlOptionalStrExpr(cols, "artists"),
		sqlOptionalStrExpr(cols, "genres"),
		sqlOptionalStrExpr(cols, "type"),
		sqlOptionalStrExpr(cols, "publishers"),
		sqlOptionalStrExpr(cols, "cover_raw_url"),
		sqlOptionalStrExpr(cols, "cover_url"),
		sqlOptionalStrExpr(cols, "cover_x350_x2"),
		sqlOptionalStrExpr(cols, "cover_x250_x2"),
		sqlOptionalStrExpr(cols, "cover"),
	)
}

type mangaBakaSidecarScanRow struct {
	rid           int64
	idStr         string
	state         string
	title         string
	romaji        string
	native        string
	rating        string
	nsfwCol       int64
	secEn         string
	secJa         string
	secJaRo       string
	secAll        string
	authorsRaw    string
	artistsRaw    string
	genresRaw     string
	mbType        string
	publishersRaw string
	covRaw        string
	covURL        string
	cov350        string
	cov250        string
	covJSON       string
}

func mangaBakaScanRowToSidecar(r mangaBakaSidecarScanRow, preloadedTitles map[string][]string) (sidecarRow, bool) {
	idStr := strings.TrimSpace(r.idStr)
	if idStr == "" {
		return sidecarRow{}, false
	}
	stateLow := strings.ToLower(strings.TrimSpace(r.state))
	if stateLow == "merged" || stateLow == "deleted" {
		return sidecarRow{}, false
	}

	primary := strings.TrimSpace(firstNonEmpty(r.title, r.romaji, r.native))
	alt := firstDistinctTitle(primary, r.romaji, r.native, r.title)
	isNSFW, _ := mapMangaBakaContentRating(r.rating, r.nsfwCol)
	nsfwInt := 0
	if isNSFW {
		nsfwInt = 1
	}

	extraTitles := parseMangaBakaSecondaryTitles(r.romaji, r.native, r.secEn, r.secJa, r.secJaRo, r.secAll)
	if preloadedTitles != nil {
		extraTitles = append(extraTitles, preloadedTitles[idStr]...)
	}
	extraTitles = dedupeStrings(extraTitles)

	ftsExtra := make([]string, 0, len(extraTitles)+8)
	ftsExtra = append(ftsExtra, extraTitles...)
	ftsExtra = append(ftsExtra, parseFlexibleAuthorNames(r.authorsRaw)...)
	ftsExtra = append(ftsExtra, parseFlexibleAuthorNames(r.artistsRaw)...)
	if pub := parseMangaBakaPublisher(r.publishersRaw); pub != "" {
		ftsExtra = append(ftsExtra, pub)
	}
	cat := strings.TrimSpace(r.mbType)
	if genres := parseStringListField(r.genresRaw); len(genres) > 0 {
		cat = strings.Join(genres, ", ")
	}
	return sidecarRow{
		entryID:   idStr,
		title:     primary,
		titleAlt:  alt,
		coverURL:  parseMangaBakaCoverURL(r.covRaw, r.covURL, r.cov350, r.cov250, "", "", "", "", r.covJSON),
		category:  cat,
		isNSFW:    nsfwInt,
		extraKeys: extraTitles,
		ftsExtra:  dedupeStrings(ftsExtra),
	}, true
}

func firstDistinctTitle(primary string, candidates ...string) string {
	for _, cand := range candidates {
		cand = strings.TrimSpace(cand)
		if cand != "" && !strings.EqualFold(cand, primary) {
			return cand
		}
	}
	return ""
}

func scanMangaBakaSidecarBatch(
	ctx context.Context,
	upDB *sql.DB,
	query string,
	lastRowID int64,
	preloadedTitles map[string][]string,
) ([]sidecarRow, []string, int64, error) {
	rows, err := upDB.QueryContext(ctx, query, lastRowID, sidecarBatchSize)
	if err != nil {
		return nil, nil, lastRowID, err
	}
	defer rows.Close()

	batch := make([]sidecarRow, 0, sidecarBatchSize)
	ids := make([]string, 0, sidecarBatchSize)
	for rows.Next() {
		var r mangaBakaSidecarScanRow
		if err := rows.Scan(
			&r.rid, &r.idStr, &r.state, &r.title, &r.romaji, &r.native,
			&r.rating, &r.nsfwCol,
			&r.secEn, &r.secJa, &r.secJaRo, &r.secAll,
			&r.authorsRaw, &r.artistsRaw, &r.genresRaw, &r.mbType, &r.publishersRaw,
			&r.covRaw, &r.covURL, &r.cov350, &r.cov250, &r.covJSON,
		); err != nil {
			return nil, nil, lastRowID, err
		}
		lastRowID = r.rid
		if row, ok := mangaBakaScanRowToSidecar(r, preloadedTitles); ok {
			batch = append(batch, row)
			ids = append(ids, row.entryID)
		}
	}
	return batch, ids, lastRowID, rows.Err()
}

func enrichMangaBakaBatchTitles(ctx context.Context, upDB *sql.DB, batch []sidecarRow, batchIDs []string) error {
	byID, err := loadMangaBakaTitlesBatch(ctx, upDB, batchIDs)
	if err != nil {
		return err
	}
	for i := range batch {
		if extra := byID[batch[i].entryID]; len(extra) > 0 {
			batch[i].extraKeys = dedupeStrings(append(batch[i].extraKeys, extra...))
			batch[i].ftsExtra = dedupeStrings(append(batch[i].ftsExtra, extra...))
		}
	}
	return nil
}

func prepareMangaBakaSidecarSource(
	ctx context.Context,
	upDB, sideDB *sql.DB,
) (query string, titlesIndexed bool, preloadedTitles map[string][]string, err error) {
	if _, err = sideDB.ExecContext(ctx, `INSERT INTO ext_meta(key, value) VALUES('mangabaka_index_version', ?)`, mangaBakaIndexVersion); err != nil {
		return "", false, nil, err
	}
	cols, err := tableColumns(ctx, upDB, "series")
	if err != nil {
		return "", false, nil, err
	}
	if !cols["id"] {
		return "", false, nil, fmt.Errorf("%w: MangaBaka series table missing id column", ErrUnsupportedSchema)
	}
	tables, err := listSQLiteTables(ctx, upDB)
	if err != nil {
		return "", false, nil, err
	}

	hasTitlesTable := tables["series_titles"]
	titlesIndexed = hasTitlesTable && sqliteTableHasLeadingIndex(ctx, upDB, "series_titles", "series_id")
	if hasTitlesTable && !titlesIndexed {
		preloadedTitles, err = preloadAllMangaBakaSeriesTitles(ctx, upDB)
		if err != nil {
			return "", false, nil, err
		}
	}
	return buildMangaBakaSidecarQuery(cols), titlesIndexed, preloadedTitles, nil
}

func buildSidecarFromMangaBakaV2(
	ctx context.Context,
	upDB, sideDB *sql.DB,
	onProgress func(int64),
) (int64, error) {
	query, titlesIndexed, preloadedTitles, err := prepareMangaBakaSidecarSource(ctx, upDB, sideDB)
	if err != nil {
		return 0, err
	}

	var total int64
	var lastRowID int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch, batchIDs, nextRowID, err := scanMangaBakaSidecarBatch(ctx, upDB, query, lastRowID, preloadedTitles)
		if err != nil {
			return total, err
		}
		lastRowID = nextRowID
		if len(batch) == 0 {
			break
		}
		if titlesIndexed && len(batchIDs) > 0 {
			if err := enrichMangaBakaBatchTitles(ctx, upDB, batch, batchIDs); err != nil {
				return total, err
			}
		}
		if err := insertSidecarBatch(ctx, sideDB, batch); err != nil {
			return total, err
		}
		total += int64(len(batch))
		if onProgress != nil {
			onProgress(total)
		}
		if len(batch) < sidecarBatchSize {
			break
		}
	}
	return total, nil
}

func preloadAllMangaBakaSeriesTitles(ctx context.Context, upDB *sql.DB) (map[string][]string, error) {
	cols, err := tableColumns(ctx, upDB, "series_titles")
	if err != nil || !cols["series_id"] || !cols["title"] {
		return nil, err
	}
	out := make(map[string][]string)
	var lastRowID int64
	const batchLimit = 10000
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		count, err := func() (int, error) {
			rows, qErr := upDB.QueryContext(ctx, `
SELECT rowid, COALESCE(CAST(series_id AS TEXT),''), COALESCE(title,'')
FROM series_titles
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, lastRowID, batchLimit)
			if qErr != nil {
				return 0, qErr
			}
			defer rows.Close()
			batchCount := 0
			for rows.Next() {
				var rid int64
				var sid, title string
				if sErr := rows.Scan(&rid, &sid, &title); sErr != nil {
					return 0, sErr
				}
				lastRowID = rid
				batchCount++
				sid = strings.TrimSpace(sid)
				title = strings.TrimSpace(title)
				if sid != "" && title != "" {
					out[sid] = append(out[sid], title)
				}
			}
			return batchCount, rows.Err()
		}()
		if err != nil {
			return nil, err
		}
		if count < batchLimit {
			break
		}
	}
	return out, nil
}

func marshalSQLiteIDBatch(ids []string) (string, error) {
	intIDs := make([]int64, 0, len(ids))
	allInt := len(ids) > 0
	for _, raw := range ids {
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			allInt = false
			break
		}
		intIDs = append(intIDs, n)
	}
	if allInt {
		b, err := json.Marshal(intIDs)
		return string(b), err
	}
	b, err := json.Marshal(ids)
	return string(b), err
}

func loadMangaBakaTitlesBatch(ctx context.Context, upDB *sql.DB, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cols, err := tableColumns(ctx, upDB, "series_titles")
	if err != nil || !cols["series_id"] || !cols["title"] {
		return nil, err
	}
	batchJSON, err := marshalSQLiteIDBatch(ids)
	if err != nil {
		return nil, err
	}
	rows, err := upDB.QueryContext(ctx, `
SELECT COALESCE(CAST(series_id AS TEXT),''), COALESCE(title,'')
FROM series_titles
WHERE series_id IN (SELECT value FROM json_each(?))`, batchJSON)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]string, len(ids))
	for rows.Next() {
		var sid, title string
		if err := rows.Scan(&sid, &title); err != nil {
			return nil, err
		}
		sid = strings.TrimSpace(sid)
		title = strings.TrimSpace(title)
		if sid != "" && title != "" {
			out[sid] = append(out[sid], title)
		}
	}
	return out, rows.Err()
}

type mangaBakaEntryRow struct {
	idStr, title, romaji, native, rating, description, status, mbType                   sql.NullString
	authorsRaw, artistsRaw, genresRaw, tagsRaw, publishersRaw, releaseYear, releaseDate sql.NullString
	secEn, secJa, secJaRo, secAll, linksRaw, sourcesJSON                                sql.NullString
	covRaw, covURL, cov350x2, cov250x2, cov350x1, cov250x1, cov150x2, cov150x1, covJSON sql.NullString
	finalVol, totalVol, volumes, nsfwCol                                                sql.NullInt64
	score                                                                               sql.NullFloat64
	srcAniList, srcMAL, srcMU, srcKitsu, srcAP, srcShiki, srcMD, srcBGM                 sql.NullString
}

func queryMangaBakaSeriesRow(ctx context.Context, db sqliteQueryer, cols map[string]bool, entryID string) (mangaBakaEntryRow, error) {
	var r mangaBakaEntryRow
	selectExprs := make([]string, 0, 42)
	scanDests := make([]any, 0, 42)

	strSpecs := []struct {
		col      string
		fallback string
		dest     *sql.NullString
	}{
		{"id", "", &r.idStr},
		{"title", "", &r.title},
		{"romanized_title", "", &r.romaji},
		{"native_title", "", &r.native},
		{"content_rating", "", &r.rating},
		{"description", "summary", &r.description},
		{"status", "", &r.status},
		{"type", "", &r.mbType},
		{"authors", "", &r.authorsRaw},
		{"artists", "", &r.artistsRaw},
		{"genres", "", &r.genresRaw},
		{"tags", "tags_v2", &r.tagsRaw},
		{"publishers", "publisher", &r.publishersRaw},
		{"year", "", &r.releaseYear},
		{"release_date", "", &r.releaseDate},
		{"secondary_titles_en", "", &r.secEn},
		{"secondary_titles_ja", "", &r.secJa},
		{"secondary_titles_ja_ro", "", &r.secJaRo},
		{"secondary_titles", "", &r.secAll},
		{"links", "", &r.linksRaw},
		{"sources", "", &r.sourcesJSON},
		{"cover_raw_url", "", &r.covRaw},
		{"cover_url", "", &r.covURL},
		{"cover_x350_x2", "", &r.cov350x2},
		{"cover_x250_x2", "", &r.cov250x2},
		{"cover_x350_x1", "", &r.cov350x1},
		{"cover_x250_x1", "", &r.cov250x1},
		{"cover_x150_x2", "", &r.cov150x2},
		{"cover_x150_x1", "", &r.cov150x1},
		{"cover", "", &r.covJSON},
		{"source_anilist_id", "", &r.srcAniList},
		{"source_my_anime_list_id", "", &r.srcMAL},
		{"source_manga_updates_id", "", &r.srcMU},
		{"source_kitsu_id", "", &r.srcKitsu},
		{"source_anime_planet_id", "", &r.srcAP},
		{"source_shikimori_id", "", &r.srcShiki},
		{"source_mangadex_id", "", &r.srcMD},
		{"source_bangumi_id", "", &r.srcBGM},
	}
	for _, spec := range strSpecs {
		if cols[spec.col] {
			selectExprs = append(selectExprs, "CAST("+spec.col+" AS TEXT)")
			scanDests = append(scanDests, spec.dest)
		} else if spec.fallback != "" && cols[spec.fallback] {
			selectExprs = append(selectExprs, "CAST("+spec.fallback+" AS TEXT)")
			scanDests = append(scanDests, spec.dest)
		}
	}

	intSpecs := []struct {
		col  string
		dest *sql.NullInt64
	}{
		{"is_nsfw", &r.nsfwCol},
		{"final_volume", &r.finalVol},
		{"total_volumes", &r.totalVol},
		{"volumes", &r.volumes},
	}
	for _, spec := range intSpecs {
		if cols[spec.col] {
			selectExprs = append(selectExprs, spec.col)
			scanDests = append(scanDests, spec.dest)
		}
	}

	if cols["rating"] {
		selectExprs = append(selectExprs, "rating")
		scanDests = append(scanDests, &r.score)
	} else if cols["score"] {
		selectExprs = append(selectExprs, "score")
		scanDests = append(scanDests, &r.score)
	}

	query := "SELECT " + strings.Join(selectExprs, ", ") + " FROM series WHERE id = ?"
	if err := db.QueryRowContext(ctx, query, entryID).Scan(scanDests...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return mangaBakaEntryRow{}, ErrEntryNotFound
		}
		return mangaBakaEntryRow{}, err
	}
	return r, nil
}

func loadIndexedMangaBakaSeriesTitles(ctx context.Context, db sqliteQueryer, entryID string) []mangaBakaTitleRow {
	tables, tErr := listSQLiteTables(ctx, db)
	if tErr != nil || !tables["series_titles"] || !sqliteTableHasLeadingIndex(ctx, db, "series_titles", "series_id") {
		return nil
	}
	tCols, cErr := tableColumns(ctx, db, "series_titles")
	if cErr != nil || !tCols["series_id"] || !tCols["title"] {
		return nil
	}
	langExpr := firstPresentSQLColExpr(tCols, "language", "lang")
	typeExpr := firstPresentSQLColExpr(tCols, "type", "title_type")
	tRows, qErr := db.QueryContext(ctx,
		fmt.Sprintf(`SELECT COALESCE(title,''), %s, %s FROM series_titles WHERE series_id = ?`, langExpr, typeExpr),
		entryID,
	)
	if qErr != nil {
		return nil
	}
	defer tRows.Close()

	var tableTitles []mangaBakaTitleRow
	for tRows.Next() {
		var tr mangaBakaTitleRow
		if tRows.Scan(&tr.Title, &tr.Language, &tr.Type) == nil && strings.TrimSpace(tr.Title) != "" {
			tr.Title = strings.TrimSpace(tr.Title)
			tr.Language = strings.ToLower(strings.TrimSpace(tr.Language))
			tr.Type = strings.ToLower(strings.TrimSpace(tr.Type))
			tableTitles = append(tableTitles, tr)
		}
	}
	if tRows.Err() != nil {
		return nil
	}
	return tableTitles
}

func firstPresentSQLColExpr(cols map[string]bool, names ...string) string {
	for _, n := range names {
		if cols[n] {
			return "COALESCE(" + n + ",'')"
		}
	}
	return "''"
}

func mergeMangaBakaPrimaryTitles(r mangaBakaEntryRow, tableTitles []mangaBakaTitleRow) (enTitle, romajiTitle, nativeTitle string) {
	enTitle = strings.TrimSpace(r.title.String)
	romajiTitle = strings.TrimSpace(r.romaji.String)
	nativeTitle = strings.TrimSpace(r.native.String)
	for _, tr := range tableTitles {
		if romajiTitle == "" && (tr.Language == "ja-ro" || tr.Language == "romaji" || tr.Type == "romaji") {
			romajiTitle = tr.Title
		}
		if nativeTitle == "" && (tr.Language == "ja" || tr.Language == "ko" || tr.Language == "zh" || tr.Type == "native") {
			nativeTitle = tr.Title
		}
		if enTitle == "" && tr.Language == "en" {
			enTitle = tr.Title
		}
	}
	return enTitle, romajiTitle, nativeTitle
}

func collectMangaBakaAltTitles(
	enTitle, romajiTitle, nativeTitle string,
	tableTitles []mangaBakaTitleRow,
	r mangaBakaEntryRow,
) []KomgaAlternateTitle {
	var altTitles []KomgaAlternateTitle
	seenAlt := make(map[string]struct{})
	addAlt := func(label, val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		k := strings.ToLower(val)
		if _, dup := seenAlt[k]; dup {
			return
		}
		seenAlt[k] = struct{}{}
		altTitles = append(altTitles, KomgaAlternateTitle{Label: label, Title: val})
	}
	addAlt("en", enTitle)
	addAlt("ja-ro", romajiTitle)
	addAlt("native", nativeTitle)
	for _, tr := range tableTitles {
		addAlt(firstNonEmpty(tr.Language, tr.Type, "synonym"), tr.Title)
	}
	for _, st := range parseMangaBakaSecondaryTitles(r.secEn.String, r.secJa.String, r.secJaRo.String, r.secAll.String) {
		addAlt("synonym", st)
	}
	return altTitles
}

func buildMangaBakaAuthors(authorsRaw, artistsRaw string) ([]string, []KomgaAuthor) {
	writers := parseFlexibleAuthorNames(authorsRaw)
	artists := parseFlexibleAuthorNames(artistsRaw)
	detailed := make([]KomgaAuthor, 0, len(writers)+len(artists))
	names := make([]string, 0, len(writers)+len(artists))
	for _, w := range writers {
		detailed = append(detailed, KomgaAuthor{Name: w, Role: "writer"})
		names = append(names, w)
	}
	for _, a := range artists {
		detailed = append(detailed, KomgaAuthor{Name: a, Role: "penciller"})
		names = append(names, a)
	}
	return dedupeStrings(names), detailed
}

func getMangaBakaV2Entry(ctx context.Context, db sqliteQueryer, sourceID, entryID string) (*Entry, error) {
	cols, err := tableColumns(ctx, db, "series")
	if err != nil {
		return nil, err
	}
	if !cols["id"] {
		return nil, fmt.Errorf("%w: MangaBaka series table missing id column", ErrUnsupportedSchema)
	}
	r, err := queryMangaBakaSeriesRow(ctx, db, cols, entryID)
	if err != nil {
		return nil, err
	}
	tableTitles := loadIndexedMangaBakaSeriesTitles(ctx, db, entryID)
	return assembleMangaBakaEntry(sourceID, r, tableTitles), nil
}

func assembleMangaBakaEntry(sourceID string, r mangaBakaEntryRow, tableTitles []mangaBakaTitleRow) *Entry {
	enTitle, romajiTitle, nativeTitle := mergeMangaBakaPrimaryTitles(r, tableTitles)
	primaryTitle := firstNonEmpty(enTitle, romajiTitle, nativeTitle)
	altTitle := firstDistinctTitle(primaryTitle, romajiTitle, nativeTitle)
	altTitles := collectMangaBakaAltTitles(enTitle, romajiTitle, nativeTitle, tableTitles, r)
	authorNames, detailedAuthors := buildMangaBakaAuthors(r.authorsRaw.String, r.artistsRaw.String)

	isNSFW, ageRating := mapMangaBakaContentRating(r.rating.String, r.nsfwCol.Int64)
	genres := parseStringListField(r.genresRaw.String)
	tags := parseStringListField(r.tagsRaw.String)
	cat := strings.TrimSpace(r.mbType.String)
	if len(genres) > 0 {
		cat = strings.Join(genres, ", ")
	}

	var totalCount *int
	for _, candidate := range []sql.NullInt64{r.finalVol, r.totalVol, r.volumes} {
		if candidate.Valid && candidate.Int64 > 0 {
			v := int(candidate.Int64)
			totalCount = &v
			break
		}
	}

	idTrimmed := strings.TrimSpace(r.idStr.String)
	sourceIDs := map[string]string{
		"anilist":       r.srcAniList.String,
		"my_anime_list": r.srcMAL.String,
		"manga_updates": r.srcMU.String,
		"kitsu":         r.srcKitsu.String,
		"anime_planet":  r.srcAP.String,
		"shikimori":     r.srcShiki.String,
		"mangadex":      r.srcMD.String,
		"bangumi":       r.srcBGM.String,
	}
	rawFields := map[string]any{
		"mbTitleEn":       enTitle,
		"mbTitleRomaji":   romajiTitle,
		"mbTitleNative":   nativeTitle,
		"alternateTitles": altTitles,
	}
	if len(detailedAuthors) > 0 {
		rawFields["detailedAuthors"] = detailedAuthors
	}
	if len(genres) > 0 {
		rawFields["genres"] = genres
	}

	return &Entry{
		SourceID:         sourceID,
		EntryID:          idTrimmed,
		Title:            primaryTitle,
		TitleAlt:         altTitle,
		Authors:          authorNames,
		Category:         cat,
		Tags:             tags,
		Summary:          strings.TrimSpace(r.description.String),
		CoverURL:         parseMangaBakaCoverURL(r.covRaw.String, r.covURL.String, r.cov350x2.String, r.cov250x2.String, r.cov350x1.String, r.cov250x1.String, r.cov150x2.String, r.cov150x1.String, r.covJSON.String),
		Rating:           r.score.Float64,
		IsNSFW:           isNSFW,
		SourceURL:        "https://mangabaka.org/" + idTrimmed,
		Status:           mapMangaBakaStatus(r.status.String),
		Publisher:        parseMangaBakaPublisher(r.publishersRaw.String),
		Language:         "en",
		ReleaseDate:      strings.TrimSpace(firstNonEmpty(r.releaseDate.String, r.releaseYear.String)),
		TotalBookCount:   totalCount,
		AgeRating:        ageRating,
		ReadingDirection: mapMangaBakaReadingDirection(r.mbType.String),
		Links:            buildMangaBakaLinks(idTrimmed, r.linksRaw.String, r.sourcesJSON.String, sourceIDs),
		RawFields:        rawFields,
	}
}

func buildMangaBakaScoreQuery(cols map[string]bool) string {
	return fmt.Sprintf(`
SELECT %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s
FROM series WHERE id IN (SELECT value FROM json_each(?))`,
		sqlOptionalStrExpr(cols, "id"),
		sqlOptionalStrExpr(cols, "title"),
		sqlOptionalStrExpr(cols, "romanized_title"),
		sqlOptionalStrExpr(cols, "native_title"),
		sqlOptionalStrExpr(cols, "secondary_titles_en"),
		sqlOptionalStrExpr(cols, "secondary_titles_ja"),
		sqlOptionalStrExpr(cols, "secondary_titles_ja_ro"),
		sqlOptionalStrExpr(cols, "secondary_titles"),
		sqlOptionalStrExpr(cols, "authors"),
		sqlOptionalStrExpr(cols, "artists"),
		sqlOptionalNumExpr(cols, "rating"),
		sqlOptionalStrExpr(cols, "cover_raw_url"),
		sqlOptionalStrExpr(cols, "cover_url"),
		sqlOptionalStrExpr(cols, "cover"),
	)
}

func appendIndexedMangaBakaScoreTitles(ctx context.Context, upDB *sql.DB, ids []string, loaded map[string]openMetaScoreRow) {
	tables, tErr := listSQLiteTables(ctx, upDB)
	if tErr != nil || !tables["series_titles"] || !sqliteTableHasLeadingIndex(ctx, upDB, "series_titles", "series_id") {
		return
	}
	byID, bErr := loadMangaBakaTitlesBatch(ctx, upDB, ids)
	if bErr != nil {
		return
	}
	for sid, extra := range byID {
		if row, ok := loaded[sid]; ok {
			row.altTitles = dedupeStrings(append(row.altTitles, extra...))
			loaded[sid] = row
		}
	}
}

func (s *SidecarStore) loadMangaBakaScoreRows(ctx context.Context, hits map[string]SearchMatch) (map[string]openMetaScoreRow, error) {
	loaded := make(map[string]openMetaScoreRow, len(hits))
	if s.upstreamDB == nil || len(hits) == 0 {
		return loaded, nil
	}
	cols, err := tableColumns(ctx, s.upstreamDB, "series")
	if err != nil {
		return loaded, err
	}
	ids := make([]string, 0, len(hits))
	for id := range hits {
		ids = append(ids, id)
	}
	batchJSON, err := marshalSQLiteIDBatch(ids)
	if err != nil {
		return loaded, err
	}
	rows, err := s.upstreamDB.QueryContext(ctx, buildMangaBakaScoreQuery(cols), batchJSON)
	if err != nil {
		return loaded, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, title, romaji, native, secEn, secJa, secJaRo, secAll, authorsRaw, artistsRaw string
			covRaw, covURL, covJSON                                                          string
			rating                                                                           float64
		)
		if err := rows.Scan(&id, &title, &romaji, &native, &secEn, &secJa, &secJaRo, &secAll, &authorsRaw, &artistsRaw, &rating, &covRaw, &covURL, &covJSON); err != nil {
			return loaded, err
		}
		alts := parseMangaBakaSecondaryTitles(romaji, native, secEn, secJa, secJaRo, secAll)
		authors := dedupeStrings(append(parseFlexibleAuthorNames(authorsRaw), parseFlexibleAuthorNames(artistsRaw)...))
		hasCover := parseMangaBakaCoverURL(covRaw, covURL, "", "", "", "", "", "", covJSON) != ""
		loaded[strings.TrimSpace(id)] = openMetaScoreRow{
			title:     strings.TrimSpace(firstNonEmpty(title, romaji, native)),
			titleAlt:  strings.TrimSpace(firstNonEmpty(romaji, native)),
			altTitles: alts,
			authors:   authors,
			rating:    rating,
			hasCover:  hasCover,
		}
	}
	if err := rows.Err(); err != nil {
		return loaded, err
	}
	appendIndexedMangaBakaScoreTitles(ctx, s.upstreamDB, ids, loaded)
	return loaded, nil
}
