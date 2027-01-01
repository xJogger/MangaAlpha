// MangaBaka v2 SQLite schema probing, FTS5 sidecar indexing, 4-level content_rating mapping,
// cross-site links, dynamic title preference projection, and built-in one-click lifecycle.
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

	"github.com/xJogger/fake-komga-115/internal/database"
)

// MangaBakaStatus describes the built-in MangaBaka offline database state for admin UI.
type MangaBakaStatus struct {
	SourceID        string   `json:"sourceId"`
	Installed       bool     `json:"installed"`
	Enabled         bool     `json:"enabled"`
	Ready           bool     `json:"ready"`
	EntryCount      int64    `json:"entryCount"`
	FileSize        int64    `json:"fileSize"`
	ManifestURL     string   `json:"manifestUrl"`
	TitlePreference string   `json:"titlePreference"`
	AutoUpdate      string   `json:"autoUpdate"`
	ImportCovers    bool     `json:"importCovers"`
	RemoteUpdatedAt string   `json:"remoteUpdatedAt,omitempty"`
	LastCheckedAt   string   `json:"lastCheckedAt,omitempty"`
	LastUpdatedAt   string   `json:"lastUpdatedAt,omitempty"`
	LastError       string   `json:"lastError,omitempty"`
	Syncing         bool     `json:"syncing"`
	ActiveSync      *SyncRun `json:"activeSync,omitempty"`
}

// MangaBakaConfigUpdate patches built-in MangaBaka display and sync settings.
type MangaBakaConfigUpdate struct {
	TitlePreference *string `json:"titlePreference"`
	AutoUpdate      *string `json:"autoUpdate"`
	Enabled         *bool   `json:"enabled"`
	ImportCovers    *bool   `json:"importCovers"`
}

type mangaBakaTitleRow struct {
	Title    string
	Language string
	Type     string
}

func hasMangaBakaRequiredTables(ctx context.Context, db sqliteQueryer, tables map[string]bool) bool {
	if !tables["series"] || hasKomgaRequiredTables(tables) {
		return false
	}
	if tables["series_titles"] {
		return true
	}
	cols, err := tableColumns(ctx, db, "series")
	if err != nil {
		return false
	}
	for _, marker := range []string{
		"content_rating", "romanized_title", "native_title",
		"secondary_titles_en", "source_anilist_id", "source_my_anime_list_id",
	} {
		if cols[marker] {
			return true
		}
	}
	return false
}

// sqliteTableHasLeadingIndex checks via PRAGMA index_list/index_info whether table
// has an index whose first column is colName (preventing full scans or automatic indexes).
func sqliteTableHasLeadingIndex(ctx context.Context, db sqliteQueryer, table, colName string) bool {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA index_list(%q)`, table))
	if err != nil {
		return false
	}
	var indexNames []string
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		if rows.Scan(&seq, &name, &unique, &origin, &partial) == nil && name != "" {
			indexNames = append(indexNames, name)
		}
	}
	_ = rows.Close()

	for _, idxName := range indexNames {
		iRows, iErr := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA index_info(%q)`, idxName))
		if iErr != nil {
			continue
		}
		matched := false
		for iRows.Next() {
			var seqno, cid int
			var name sql.NullString
			if iRows.Scan(&seqno, &cid, &name) == nil && seqno == 0 && strings.EqualFold(strings.TrimSpace(name.String), colName) {
				matched = true
				break
			}
		}
		_ = iRows.Close()
		if matched {
			return true
		}
	}
	return false
}

func mapMangaBakaContentRating(contentRating string, fallbackNSFW int64) (isNSFW bool, ageRating *int) {
	switch strings.ToLower(strings.TrimSpace(contentRating)) {
	case "safe":
		return false, nil
	case "suggestive":
		v := 15
		return false, &v
	case "erotica", "pornographic", "hentai", "adult", "nsfw":
		v := 18
		return true, &v
	default:
		if fallbackNSFW != 0 {
			v := 18
			return true, &v
		}
		return false, nil
	}
}

func mapMangaBakaStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "releasing", "ongoing", "publishing", "upcoming":
		return "ONGOING"
	case "completed", "finished", "ended":
		return "ENDED"
	case "hiatus", "on_hiatus":
		return "HIATUS"
	case "cancelled", "canceled", "discontinued", "abandoned":
		return "ABANDONED"
	default:
		return ""
	}
}

func mapMangaBakaReadingDirection(seriesType string) string {
	switch strings.ToLower(strings.TrimSpace(seriesType)) {
	case "manga":
		return "RIGHT_TO_LEFT"
	case "manhwa", "webtoon":
		return "WEBTOON"
	default:
		return ""
	}
}

func parseMangaBakaSecondaryTitles(raws ...string) []string {
	var out []string
	for _, raw := range raws {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "null" || trimmed == "[]" || trimmed == "{}" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			var strList []string
			if json.Unmarshal([]byte(trimmed), &strList) == nil {
				for _, s := range strList {
					if s = strings.TrimSpace(s); s != "" {
						out = append(out, s)
					}
				}
				continue
			}
			var objList []struct {
				Title string `json:"title"`
				Text  string `json:"text"`
			}
			if json.Unmarshal([]byte(trimmed), &objList) == nil {
				for _, o := range objList {
					if t := strings.TrimSpace(firstNonEmpty(o.Title, o.Text)); t != "" {
						out = append(out, t)
					}
				}
				continue
			}
		}
		if strings.HasPrefix(trimmed, "{") {
			var langMap map[string]json.RawMessage
			if json.Unmarshal([]byte(trimmed), &langMap) == nil {
				for _, v := range langMap {
					out = append(out, parseMangaBakaSecondaryTitles(string(v))...)
				}
				continue
			}
		}
		out = append(out, parseStringListField(trimmed)...)
	}
	return dedupeStrings(out)
}

func parseMangaBakaCoverURL(coverRaw, coverURL, x350x2, x250x2, x350x1, x250x1, x150x2, x150x1, coverJSON string) string {
	for _, candidate := range []string{coverRaw, coverURL, x350x2, x250x2, x350x1, x250x1, x150x2, x150x1} {
		if safe := cleanSafeExternalURL(candidate); safe != "" {
			return safe
		}
	}
	trimmed := strings.TrimSpace(coverJSON)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var obj struct {
		Raw  struct{ URL string } `json:"raw"`
		X350 struct {
			X2 string `json:"x2"`
			X1 string `json:"x1"`
		} `json:"x350"`
		X250 struct {
			X2 string `json:"x2"`
			X1 string `json:"x1"`
		} `json:"x250"`
		X150 struct {
			X2 string `json:"x2"`
			X1 string `json:"x1"`
		} `json:"x150"`
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return ""
	}
	for _, candidate := range []string{obj.Raw.URL, obj.URL, obj.X350.X2, obj.X250.X2, obj.X350.X1, obj.X250.X1, obj.X150.X2, obj.X150.X1} {
		if safe := cleanSafeExternalURL(candidate); safe != "" {
			return safe
		}
	}
	return ""
}

func parseMangaBakaPublisher(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return ""
	}
	if strings.HasPrefix(trimmed, "[") {
		var strList []string
		if json.Unmarshal([]byte(trimmed), &strList) == nil {
			for _, s := range strList {
				if s = strings.TrimSpace(s); s != "" {
					return s
				}
			}
		}
		var objList []struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(trimmed), &objList) == nil {
			for _, o := range objList {
				if n := strings.TrimSpace(o.Name); n != "" {
					return n
				}
			}
		}
	}
	parts := parseStringListField(trimmed)
	if len(parts) > 0 {
		return parts[0]
	}
	return trimmed
}

func buildMangaBakaLinks(entryID, linksRaw, sourcesJSON string, sourceIDs map[string]string) []OpenLink {
	var out []OpenLink
	seen := make(map[string]struct{})
	add := func(label, rawURL string) {
		safe := cleanSafeExternalURL(rawURL)
		if safe == "" {
			return
		}
		if _, dup := seen[safe]; dup {
			return
		}
		seen[safe] = struct{}{}
		label = strings.TrimSpace(label)
		if label == "" {
			label = inferLinkLabel(safe)
		}
		out = append(out, OpenLink{Label: label, URL: safe})
	}

	if entryID != "" {
		add("MangaBaka", "https://mangabaka.org/"+entryID)
	}
	for _, lk := range parseOpenLinksJSON(linksRaw) {
		add(lk.Label, lk.URL)
	}

	sourceTemplates := []struct {
		key   string
		label string
		tmpl  string
	}{
		{"anilist", "AniList", "https://anilist.co/manga/%s"},
		{"my_anime_list", "MyAnimeList", "https://myanimelist.net/manga/%s"},
		{"manga_updates", "MangaUpdates", "https://www.mangaupdates.com/series/%s"},
		{"kitsu", "Kitsu", "https://kitsu.app/manga/%s"},
		{"anime_planet", "Anime-Planet", "https://www.anime-planet.com/manga/%s"},
		{"shikimori", "Shikimori", "https://shikimori.one/mangas/%s"},
		{"mangadex", "MangaDex", "https://mangadex.org/title/%s"},
		{"bangumi", "Bangumi", "https://bgm.tv/subject/%s"},
	}

	if strings.HasPrefix(strings.TrimSpace(sourcesJSON), "{") {
		var srcMap map[string]struct {
			ID  any    `json:"id"`
			URL string `json:"url"`
		}
		if json.Unmarshal([]byte(sourcesJSON), &srcMap) == nil {
			for _, spec := range sourceTemplates {
				item, ok := srcMap[spec.key]
				if !ok {
					continue
				}
				if item.URL != "" {
					add(spec.label, item.URL)
					continue
				}
				if idStr := formatAnySourceID(item.ID); idStr != "" && sourceIDs[spec.key] == "" {
					sourceIDs[spec.key] = idStr
				}
			}
		}
	}

	for _, spec := range sourceTemplates {
		if idVal := strings.TrimSpace(sourceIDs[spec.key]); idVal != "" && idVal != "0" {
			add(spec.label, fmt.Sprintf(spec.tmpl, idVal))
		}
	}
	return out
}

func formatAnySourceID(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x > 0 {
			return strconv.FormatInt(int64(x), 10)
		}
	case int64:
		if x > 0 {
			return strconv.FormatInt(x, 10)
		}
	}
	return ""
}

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

func buildSidecarFromMangaBakaV2(
	ctx context.Context,
	upDB, sideDB *sql.DB,
	onProgress func(int64),
) (int64, error) {
	if _, err := sideDB.ExecContext(ctx, `INSERT INTO ext_meta(key, value) VALUES('mangabaka_index_version', ?)`, mangaBakaIndexVersion); err != nil {
		return 0, err
	}
	cols, err := tableColumns(ctx, upDB, "series")
	if err != nil {
		return 0, err
	}
	if !cols["id"] {
		return 0, fmt.Errorf("%w: MangaBaka series table missing id column", ErrUnsupportedSchema)
	}
	tables, err := listSQLiteTables(ctx, upDB)
	if err != nil {
		return 0, err
	}

	hasTitlesTable := tables["series_titles"]
	titlesIndexed := hasTitlesTable && sqliteTableHasLeadingIndex(ctx, upDB, "series_titles", "series_id")
	var preloadedTitles map[string][]string
	if hasTitlesTable && !titlesIndexed {
		preloadedTitles, err = preloadAllMangaBakaSeriesTitles(ctx, upDB)
		if err != nil {
			return 0, err
		}
	}

	selStr := func(name string) string {
		if cols[name] {
			return "COALESCE(CAST(" + name + " AS TEXT),'')"
		}
		return "''"
	}
	selInt := func(name string) string {
		if cols[name] {
			return "COALESCE(" + name + ",0)"
		}
		return "0"
	}

	query := fmt.Sprintf(`
SELECT rowid, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s
FROM series
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`,
		selStr("id"), selStr("state"), selStr("title"), selStr("romanized_title"), selStr("native_title"),
		selStr("content_rating"), selInt("is_nsfw"),
		selStr("secondary_titles_en"), selStr("secondary_titles_ja"), selStr("secondary_titles_ja_ro"), selStr("secondary_titles"),
		selStr("authors"), selStr("artists"), selStr("genres"), selStr("type"), selStr("publishers"),
		selStr("cover_raw_url"), selStr("cover_url"), selStr("cover_x350_x2"), selStr("cover_x250_x2"), selStr("cover"),
	)

	var total int64
	var lastRowID int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch, batchIDs, err := func() ([]sidecarRow, []string, error) {
			rows, err := upDB.QueryContext(ctx, query, lastRowID, sidecarBatchSize)
			if err != nil {
				return nil, nil, err
			}
			defer rows.Close()
			batch := make([]sidecarRow, 0, sidecarBatchSize)
			ids := make([]string, 0, sidecarBatchSize)
			for rows.Next() {
				var (
					rid                                                                      int64
					idStr, state, title, romaji, native, rating                              string
					nsfwCol                                                                  int64
					secEn, secJa, secJaRo, secAll, authorsRaw, artistsRaw, genresRaw, mbType string
					publishersRaw, covRaw, covURL, cov350, cov250, covJSON                   string
				)
				if err := rows.Scan(
					&rid, &idStr, &state, &title, &romaji, &native,
					&rating, &nsfwCol,
					&secEn, &secJa, &secJaRo, &secAll,
					&authorsRaw, &artistsRaw, &genresRaw, &mbType, &publishersRaw,
					&covRaw, &covURL, &cov350, &cov250, &covJSON,
				); err != nil {
					return nil, nil, err
				}
				lastRowID = rid
				idStr = strings.TrimSpace(idStr)
				if idStr == "" {
					continue
				}
				stateLow := strings.ToLower(strings.TrimSpace(state))
				if stateLow == "merged" || stateLow == "deleted" {
					continue
				}

				primary := strings.TrimSpace(firstNonEmpty(title, romaji, native))
				alt := ""
				for _, cand := range []string{romaji, native, title} {
					cand = strings.TrimSpace(cand)
					if cand != "" && !strings.EqualFold(cand, primary) {
						alt = cand
						break
					}
				}
				isNSFW, _ := mapMangaBakaContentRating(rating, nsfwCol)
				nsfwInt := 0
				if isNSFW {
					nsfwInt = 1
				}
				extraTitles := parseMangaBakaSecondaryTitles(romaji, native, secEn, secJa, secJaRo, secAll)
				if preloadedTitles != nil {
					extraTitles = append(extraTitles, preloadedTitles[idStr]...)
				}
				extraTitles = dedupeStrings(extraTitles)

				ftsExtra := make([]string, 0, len(extraTitles)+8)
				ftsExtra = append(ftsExtra, extraTitles...)
				ftsExtra = append(ftsExtra, parseFlexibleAuthorNames(authorsRaw)...)
				ftsExtra = append(ftsExtra, parseFlexibleAuthorNames(artistsRaw)...)
				if pub := parseMangaBakaPublisher(publishersRaw); pub != "" {
					ftsExtra = append(ftsExtra, pub)
				}
				cat := strings.TrimSpace(mbType)
				if genres := parseStringListField(genresRaw); len(genres) > 0 {
					cat = strings.Join(genres, ", ")
				}
				batch = append(batch, sidecarRow{
					entryID:   idStr,
					title:     primary,
					titleAlt:  alt,
					coverURL:  parseMangaBakaCoverURL(covRaw, covURL, cov350, cov250, "", "", "", "", covJSON),
					category:  cat,
					isNSFW:    nsfwInt,
					extraKeys: extraTitles,
					ftsExtra:  dedupeStrings(ftsExtra),
				})
				ids = append(ids, idStr)
			}
			return batch, ids, rows.Err()
		}()
		if err != nil {
			return total, err
		}
		if len(batch) == 0 {
			break
		}
		if titlesIndexed && len(batchIDs) > 0 {
			byID, tErr := loadMangaBakaTitlesBatch(ctx, upDB, batchIDs)
			if tErr != nil {
				return total, tErr
			}
			for i := range batch {
				if extra := byID[batch[i].entryID]; len(extra) > 0 {
					batch[i].extraKeys = dedupeStrings(append(batch[i].extraKeys, extra...))
					batch[i].ftsExtra = dedupeStrings(append(batch[i].ftsExtra, extra...))
				}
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
		count := 0
		rows, err := upDB.QueryContext(ctx, `
SELECT rowid, COALESCE(CAST(series_id AS TEXT),''), COALESCE(title,'')
FROM series_titles
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, lastRowID, batchLimit)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rid int64
			var sid, title string
			if sErr := rows.Scan(&rid, &sid, &title); sErr != nil {
				_ = rows.Close()
				return nil, sErr
			}
			lastRowID = rid
			count++
			sid = strings.TrimSpace(sid)
			title = strings.TrimSpace(title)
			if sid != "" && title != "" {
				out[sid] = append(out[sid], title)
			}
		}
		rErr := rows.Err()
		_ = rows.Close()
		if rErr != nil {
			return nil, rErr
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

func getMangaBakaV2Entry(ctx context.Context, db sqliteQueryer, sourceID, entryID string) (*Entry, error) {
	cols, err := tableColumns(ctx, db, "series")
	if err != nil {
		return nil, err
	}
	if !cols["id"] {
		return nil, fmt.Errorf("%w: MangaBaka series table missing id column", ErrUnsupportedSchema)
	}

	var (
		idStr, title, romaji, native, rating, description, status, mbType                   sql.NullString
		authorsRaw, artistsRaw, genresRaw, tagsRaw, publishersRaw, releaseYear, releaseDate sql.NullString
		secEn, secJa, secJaRo, secAll, linksRaw, sourcesJSON                                sql.NullString
		covRaw, covURL, cov350x2, cov250x2, cov350x1, cov250x1, cov150x2, cov150x1, covJSON sql.NullString
		finalVol, totalVol, volumes, nsfwCol                                                sql.NullInt64
		score                                                                               sql.NullFloat64
		srcAniList, srcMAL, srcMU, srcKitsu, srcAP, srcShiki, srcMD, srcBGM                 sql.NullString
	)

	selectExprs := make([]string, 0, 42)
	scanDests := make([]any, 0, 42)
	addStr := func(col string, dest *sql.NullString) {
		if cols[col] {
			selectExprs = append(selectExprs, "CAST("+col+" AS TEXT)")
			scanDests = append(scanDests, dest)
		}
	}
	addInt := func(col string, dest *sql.NullInt64) {
		if cols[col] {
			selectExprs = append(selectExprs, col)
			scanDests = append(scanDests, dest)
		}
	}
	addFloat := func(col string, dest *sql.NullFloat64) {
		if cols[col] {
			selectExprs = append(selectExprs, col)
			scanDests = append(scanDests, dest)
		}
	}

	addStr("id", &idStr)
	addStr("title", &title)
	addStr("romanized_title", &romaji)
	addStr("native_title", &native)
	addStr("content_rating", &rating)
	addInt("is_nsfw", &nsfwCol)
	addStr("description", &description)
	if !cols["description"] {
		addStr("summary", &description)
	}
	addStr("status", &status)
	addStr("type", &mbType)
	addStr("authors", &authorsRaw)
	addStr("artists", &artistsRaw)
	addStr("genres", &genresRaw)
	addStr("tags", &tagsRaw)
	if !cols["tags"] {
		addStr("tags_v2", &tagsRaw)
	}
	addStr("publishers", &publishersRaw)
	if !cols["publishers"] {
		addStr("publisher", &publishersRaw)
	}
	addStr("year", &releaseYear)
	addStr("release_date", &releaseDate)
	addInt("final_volume", &finalVol)
	addInt("total_volumes", &totalVol)
	addInt("volumes", &volumes)
	addFloat("rating", &score)
	if !cols["rating"] {
		addFloat("score", &score)
	}
	addStr("secondary_titles_en", &secEn)
	addStr("secondary_titles_ja", &secJa)
	addStr("secondary_titles_ja_ro", &secJaRo)
	addStr("secondary_titles", &secAll)
	addStr("links", &linksRaw)
	addStr("sources", &sourcesJSON)
	addStr("cover_raw_url", &covRaw)
	addStr("cover_url", &covURL)
	addStr("cover_x350_x2", &cov350x2)
	addStr("cover_x250_x2", &cov250x2)
	addStr("cover_x350_x1", &cov350x1)
	addStr("cover_x250_x1", &cov250x1)
	addStr("cover_x150_x2", &cov150x2)
	addStr("cover_x150_x1", &cov150x1)
	addStr("cover", &covJSON)
	addStr("source_anilist_id", &srcAniList)
	addStr("source_my_anime_list_id", &srcMAL)
	addStr("source_manga_updates_id", &srcMU)
	addStr("source_kitsu_id", &srcKitsu)
	addStr("source_anime_planet_id", &srcAP)
	addStr("source_shikimori_id", &srcShiki)
	addStr("source_mangadex_id", &srcMD)
	addStr("source_bangumi_id", &srcBGM)

	query := "SELECT " + strings.Join(selectExprs, ", ") + " FROM series WHERE id = ?"
	if err := db.QueryRowContext(ctx, query, entryID).Scan(scanDests...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrEntryNotFound
		}
		return nil, err
	}

	var tableTitles []mangaBakaTitleRow
	if tables, tErr := listSQLiteTables(ctx, db); tErr == nil && tables["series_titles"] && sqliteTableHasLeadingIndex(ctx, db, "series_titles", "series_id") {
		if tCols, cErr := tableColumns(ctx, db, "series_titles"); cErr == nil && tCols["series_id"] && tCols["title"] {
			langExpr := "''"
			if tCols["language"] {
				langExpr = "COALESCE(language,'')"
			} else if tCols["lang"] {
				langExpr = "COALESCE(lang,'')"
			}
			typeExpr := "''"
			if tCols["type"] {
				typeExpr = "COALESCE(type,'')"
			} else if tCols["title_type"] {
				typeExpr = "COALESCE(title_type,'')"
			}
			tRows, qErr := db.QueryContext(ctx,
				fmt.Sprintf(`SELECT COALESCE(title,''), %s, %s FROM series_titles WHERE series_id = ?`, langExpr, typeExpr),
				entryID,
			)
			if qErr == nil {
				for tRows.Next() {
					var tr mangaBakaTitleRow
					if tRows.Scan(&tr.Title, &tr.Language, &tr.Type) == nil && strings.TrimSpace(tr.Title) != "" {
						tr.Title = strings.TrimSpace(tr.Title)
						tr.Language = strings.ToLower(strings.TrimSpace(tr.Language))
						tr.Type = strings.ToLower(strings.TrimSpace(tr.Type))
						tableTitles = append(tableTitles, tr)
					}
				}
				_ = tRows.Close()
			}
		}
	}

	enTitle := strings.TrimSpace(title.String)
	romajiTitle := strings.TrimSpace(romaji.String)
	nativeTitle := strings.TrimSpace(native.String)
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

	primaryTitle := firstNonEmpty(enTitle, romajiTitle, nativeTitle)
	altTitle := ""
	for _, cand := range []string{romajiTitle, nativeTitle} {
		if cand != "" && !strings.EqualFold(cand, primaryTitle) {
			altTitle = cand
			break
		}
	}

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
	if enTitle != "" {
		addAlt("en", enTitle)
	}
	if romajiTitle != "" {
		addAlt("ja-ro", romajiTitle)
	}
	if nativeTitle != "" {
		addAlt("native", nativeTitle)
	}
	for _, tr := range tableTitles {
		label := firstNonEmpty(tr.Language, tr.Type, "synonym")
		addAlt(label, tr.Title)
	}
	for _, st := range parseMangaBakaSecondaryTitles(secEn.String, secJa.String, secJaRo.String, secAll.String) {
		addAlt("synonym", st)
	}

	writers := parseFlexibleAuthorNames(authorsRaw.String)
	artists := parseFlexibleAuthorNames(artistsRaw.String)
	detailedAuthors := make([]KomgaAuthor, 0, len(writers)+len(artists))
	authorNames := make([]string, 0, len(writers)+len(artists))
	for _, w := range writers {
		detailedAuthors = append(detailedAuthors, KomgaAuthor{Name: w, Role: "writer"})
		authorNames = append(authorNames, w)
	}
	for _, a := range artists {
		detailedAuthors = append(detailedAuthors, KomgaAuthor{Name: a, Role: "penciller"})
		authorNames = append(authorNames, a)
	}
	authorNames = dedupeStrings(authorNames)

	isNSFW, ageRating := mapMangaBakaContentRating(rating.String, nsfwCol.Int64)
	genres := parseStringListField(genresRaw.String)
	tags := parseStringListField(tagsRaw.String)
	cat := strings.TrimSpace(mbType.String)
	if len(genres) > 0 {
		cat = strings.Join(genres, ", ")
	}

	var totalCount *int
	for _, candidate := range []sql.NullInt64{finalVol, totalVol, volumes} {
		if candidate.Valid && candidate.Int64 > 0 {
			v := int(candidate.Int64)
			totalCount = &v
			break
		}
	}

	relDate := strings.TrimSpace(firstNonEmpty(releaseDate.String, releaseYear.String))
	sourceIDs := map[string]string{
		"anilist":       srcAniList.String,
		"my_anime_list": srcMAL.String,
		"manga_updates": srcMU.String,
		"kitsu":         srcKitsu.String,
		"anime_planet":  srcAP.String,
		"shikimori":     srcShiki.String,
		"mangadex":      srcMD.String,
		"bangumi":       srcBGM.String,
	}
	links := buildMangaBakaLinks(strings.TrimSpace(idStr.String), linksRaw.String, sourcesJSON.String, sourceIDs)
	cover := parseMangaBakaCoverURL(
		covRaw.String, covURL.String, cov350x2.String, cov250x2.String,
		cov350x1.String, cov250x1.String, cov150x2.String, cov150x1.String, covJSON.String,
	)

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
		EntryID:          strings.TrimSpace(idStr.String),
		Title:            primaryTitle,
		TitleAlt:         altTitle,
		Authors:          authorNames,
		Category:         cat,
		Tags:             tags,
		Summary:          strings.TrimSpace(description.String),
		CoverURL:         cover,
		Rating:           score.Float64,
		IsNSFW:           isNSFW,
		SourceURL:        "https://mangabaka.org/" + strings.TrimSpace(idStr.String),
		Status:           mapMangaBakaStatus(status.String),
		Publisher:        parseMangaBakaPublisher(publishersRaw.String),
		Language:         "en",
		ReleaseDate:      relDate,
		TotalBookCount:   totalCount,
		AgeRating:        ageRating,
		ReadingDirection: mapMangaBakaReadingDirection(mbType.String),
		Links:            links,
		RawFields:        rawFields,
	}, nil
}

// resolveMangaBakaTitles applies the configured title preference ("en_official", "romaji", or "native")
// to a MangaBaka entry and returns the chosen display title plus remaining distinct alternate titles.
func resolveMangaBakaTitles(pref string, entry *Entry) (title string, alts []database.AlternateTitle) {
	if entry == nil {
		return "", nil
	}
	enTitle, _ := entry.RawFields["mbTitleEn"].(string)
	romajiTitle, _ := entry.RawFields["mbTitleRomaji"].(string)
	nativeTitle, _ := entry.RawFields["mbTitleNative"].(string)

	switch NormalizeMangaBakaTitlePref(pref) {
	case MangaBakaTitlePrefRomaji:
		title = firstNonEmpty(romajiTitle, enTitle, nativeTitle, entry.Title)
	case MangaBakaTitlePrefNative:
		title = firstNonEmpty(nativeTitle, romajiTitle, enTitle, entry.Title)
	default:
		title = firstNonEmpty(enTitle, romajiTitle, nativeTitle, entry.Title)
	}
	title = strings.TrimSpace(title)

	seen := make(map[string]struct{})
	if title != "" {
		seen[strings.ToLower(title)] = struct{}{}
	}
	addAlt := func(label, val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		k := strings.ToLower(val)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		alts = append(alts, database.AlternateTitle{Label: strings.TrimSpace(label), Title: val})
	}
	if rawAlts, ok := entry.RawFields["alternateTitles"].([]KomgaAlternateTitle); ok {
		for _, at := range rawAlts {
			addAlt(at.Label, at.Title)
		}
	}
	addAlt("en", enTitle)
	addAlt("ja-ro", romajiTitle)
	addAlt("native", nativeTitle)
	return title, alts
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
	selStr := func(name string) string {
		if cols[name] {
			return "COALESCE(CAST(" + name + " AS TEXT),'')"
		}
		return "''"
	}
	selFloat := func(name string) string {
		if cols[name] {
			return "COALESCE(" + name + ",0)"
		}
		return "0"
	}
	query := fmt.Sprintf(`
SELECT %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s
FROM series WHERE id IN (SELECT value FROM json_each(?))`,
		selStr("id"), selStr("title"), selStr("romanized_title"), selStr("native_title"),
		selStr("secondary_titles_en"), selStr("secondary_titles_ja"), selStr("secondary_titles_ja_ro"), selStr("secondary_titles"),
		selStr("authors"), selStr("artists"), selFloat("rating"),
		selStr("cover_raw_url"), selStr("cover_url"), selStr("cover"),
	)
	rows, err := s.upstreamDB.QueryContext(ctx, query, batchJSON)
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
	if tables, tErr := listSQLiteTables(ctx, s.upstreamDB); tErr == nil && tables["series_titles"] && sqliteTableHasLeadingIndex(ctx, s.upstreamDB, "series_titles", "series_id") {
		if byID, bErr := loadMangaBakaTitlesBatch(ctx, s.upstreamDB, ids); bErr == nil {
			for sid, extra := range byID {
				if row, ok := loaded[sid]; ok {
					row.altTitles = dedupeStrings(append(row.altTitles, extra...))
					loaded[sid] = row
				}
			}
		}
	}
	return loaded, nil
}

// --- Built-in MangaBaka Manager API (zero-subscription one-click setup) ---

func (m *Manager) mangaBakaManifestURL() string {
	m.mu.RLock()
	override := m.mangaBakaManifestOverride
	m.mu.RUnlock()
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	return DefaultMangaBakaManifestURL
}

// SetMangaBakaManifestURLForTest overrides the built-in MangaBaka manifest URL in tests.
func (m *Manager) SetMangaBakaManifestURLForTest(rawURL string) {
	m.mu.Lock()
	m.mangaBakaManifestOverride = strings.TrimSpace(rawURL)
	m.mu.Unlock()
}

func (m *Manager) mangaBakaTitlePreference(ctx context.Context) string {
	if raw, err := m.store.GetSetting(ctx, SettingMangaBakaTitlePref); err == nil && strings.TrimSpace(raw) != "" {
		return NormalizeMangaBakaTitlePref(raw)
	}
	return MangaBakaTitlePrefEnOfficial
}

// MangaBakaStatus returns the status of the built-in MangaBaka offline database.
func (m *Manager) MangaBakaStatus(ctx context.Context) (MangaBakaStatus, error) {
	if err := checkAdmin(ctx); err != nil {
		return MangaBakaStatus{}, err
	}
	status := MangaBakaStatus{
		SourceID:        BuiltinMangaBakaSourceID,
		ManifestURL:     m.mangaBakaManifestURL(),
		TitlePreference: m.mangaBakaTitlePreference(ctx),
		AutoUpdate:      "manual",
		ImportCovers:    true,
	}
	src, err := m.store.GetMetadataSource(ctx, BuiltinMangaBakaSourceID)
	if err == nil {
		status.Installed = true
		status.Enabled = src.Enabled
		status.Ready = src.Ready
		status.EntryCount = src.EntryCount
		status.FileSize = src.FileSize
		if src.ManifestURL != "" {
			status.ManifestURL = src.ManifestURL
		}
		if src.TitleMode != "" {
			status.TitlePreference = NormalizeMangaBakaTitlePref(src.TitleMode)
		}
		if src.AutoUpdate != "" {
			status.AutoUpdate = src.AutoUpdate
		}
		status.ImportCovers = src.ImportCovers
		status.RemoteUpdatedAt = src.RemoteUpdatedAt
		status.LastCheckedAt = src.LastCheckedAt
		status.LastUpdatedAt = src.LastUpdatedAt
		status.LastError = src.LastError
	} else if !errors.Is(err, sql.ErrNoRows) {
		return MangaBakaStatus{}, err
	}

	m.mu.RLock()
	status.Syncing = m.activeSync[BuiltinMangaBakaSourceID]
	if work, ok := m.sourceSyncWork[BuiltinMangaBakaSourceID]; ok {
		cp := work.run
		status.ActiveSync = &cp
	}
	m.mu.RUnlock()
	return status, nil
}

// StartMangaBakaSync ensures the built-in MangaBaka metadata source exists and triggers
// an asynchronous manifest fetch, download, SHA-256 verification, and sidecar index build.
func (m *Manager) StartMangaBakaSync(ctx context.Context, force bool) (SyncRun, error) {
	if err := checkAdmin(ctx); err != nil {
		return SyncRun{}, err
	}
	pref := m.mangaBakaTitlePreference(ctx)
	manifestURL := m.mangaBakaManifestURL()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return SyncRun{}, ErrUnavailable
	}
	src, err := m.store.GetMetadataSource(ctx, BuiltinMangaBakaSourceID)
	if errors.Is(err, sql.ErrNoRows) {
		src, err = m.store.UpsertMetadataSource(ctx, database.MetadataSource{
			ID:           BuiltinMangaBakaSourceID,
			Kind:         KindOfflineSQLite,
			SchemaType:   SchemaMangaBakaV2,
			Name:         "MangaBaka",
			Description:  "Global English/Romaji/Native offline manga metadata database (310,000+ series)",
			ManifestURL:  manifestURL,
			TitleMode:    pref,
			AutoUpdate:   "weekly",
			ImportCovers: true,
			Enabled:      true,
		})
	} else if err == nil && (src.ManifestURL == "" || (m.mangaBakaManifestOverride != "" && src.ManifestURL != manifestURL)) {
		src.ManifestURL = manifestURL
		src, err = m.store.UpsertMetadataSource(ctx, src)
	}
	if err != nil {
		m.mu.Unlock()
		return SyncRun{}, err
	}
	run, err := m.startSourceSyncLocked(ctx, src, force, false)
	m.mu.Unlock()
	return run, err
}

// UpdateMangaBakaConfig updates built-in MangaBaka title preference and sync options.
func (m *Manager) UpdateMangaBakaConfig(ctx context.Context, cfg MangaBakaConfigUpdate) (MangaBakaStatus, error) {
	if err := checkAdmin(ctx); err != nil {
		return MangaBakaStatus{}, err
	}
	if cfg.TitlePreference != nil {
		if !IsValidMangaBakaTitlePref(*cfg.TitlePreference) {
			return MangaBakaStatus{}, ErrInvalidConfig
		}
		norm := NormalizeMangaBakaTitlePref(*cfg.TitlePreference)
		if err := m.store.SetSetting(ctx, SettingMangaBakaTitlePref, norm); err != nil {
			return MangaBakaStatus{}, err
		}
		cfg.TitlePreference = &norm
	}
	if cfg.AutoUpdate != nil {
		switch strings.ToLower(strings.TrimSpace(*cfg.AutoUpdate)) {
		case "manual", "weekly", "monthly":
			norm := strings.ToLower(strings.TrimSpace(*cfg.AutoUpdate))
			cfg.AutoUpdate = &norm
		default:
			return MangaBakaStatus{}, ErrInvalidConfig
		}
	}

	if _, err := m.store.GetMetadataSource(ctx, BuiltinMangaBakaSourceID); err == nil {
		if _, err := m.UpdateSourceConfig(ctx, BuiltinMangaBakaSourceID, SourceConfig{
			TitleMode:    cfg.TitlePreference,
			AutoUpdate:   cfg.AutoUpdate,
			Enabled:      cfg.Enabled,
			ImportCovers: cfg.ImportCovers,
		}); err != nil {
			return MangaBakaStatus{}, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return MangaBakaStatus{}, err
	}
	return m.MangaBakaStatus(ctx)
}

// DeleteMangaBaka deletes the built-in MangaBaka offline database and its local artifacts.
func (m *Manager) DeleteMangaBaka(ctx context.Context) error {
	if err := checkAdmin(ctx); err != nil {
		return err
	}
	err := m.DeleteSource(ctx, BuiltinMangaBakaSourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// projectEntryForCandidate applies schema-specific display title projection for candidate search.
func projectEntryForCandidate(schema, titleMode string, hit, dst *Entry, dict *TagDictionary) {
	switch schema {
	case SchemaGalleryV1:
		dst.DisplayTitle, _ = galleryDisplayTitles(titleMode, "", hit.Title, hit.TitleAlt, galleryHasChineseTag(hit.Tags))
		dst.Authors = resolveGalleryAuthorsFromEntry(hit, dict)
	case SchemaMangaBakaV2:
		dst.DisplayTitle, _ = resolveMangaBakaTitles(titleMode, hit)
		if dst.DisplayTitle != "" {
			dst.Title = dst.DisplayTitle
		}
	}
}
