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
	defer rows.Close()
	var indexNames []string
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		if rows.Scan(&seq, &name, &unique, &origin, &partial) == nil && name != "" {
			indexNames = append(indexNames, name)
		}
	}
	if rows.Err() != nil {
		return false
	}

	for _, idxName := range indexNames {
		if sqliteIndexLeadingColumnMatches(ctx, db, idxName, colName) {
			return true
		}
	}
	return false
}

func sqliteIndexLeadingColumnMatches(ctx context.Context, db sqliteQueryer, idxName, colName string) bool {
	iRows, iErr := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA index_info(%q)`, idxName))
	if iErr != nil {
		return false
	}
	defer iRows.Close()
	matched := false
	for iRows.Next() {
		var seqno, cid int
		var name sql.NullString
		if iRows.Scan(&seqno, &cid, &name) == nil && seqno == 0 && strings.EqualFold(strings.TrimSpace(name.String), colName) {
			matched = true
			break
		}
	}
	return matched && iRows.Err() == nil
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
		out = append(out, parseMangaBakaSecondaryTitleValue(trimmed)...)
	}
	return dedupeStrings(out)
}

func parseMangaBakaSecondaryTitleValue(trimmed string) []string {
	if strings.HasPrefix(trimmed, "[") {
		if items, ok := parseMangaBakaTitleArray(trimmed); ok {
			return items
		}
	}
	if strings.HasPrefix(trimmed, "{") {
		var langMap map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &langMap) == nil {
			var out []string
			for _, v := range langMap {
				out = append(out, parseMangaBakaSecondaryTitles(string(v))...)
			}
			return out
		}
	}
	return parseStringListField(trimmed)
}

func parseMangaBakaTitleArray(trimmed string) ([]string, bool) {
	var strList []string
	if json.Unmarshal([]byte(trimmed), &strList) == nil {
		out := make([]string, 0, len(strList))
		for _, s := range strList {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out, true
	}
	var objList []struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	}
	if json.Unmarshal([]byte(trimmed), &objList) == nil {
		out := make([]string, 0, len(objList))
		for _, o := range objList {
			if t := strings.TrimSpace(firstNonEmpty(o.Title, o.Text)); t != "" {
				out = append(out, t)
			}
		}
		return out, true
	}
	return nil, false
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

var mangaBakaLinkTemplates = []struct {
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

type openLinkCollector struct {
	out  []OpenLink
	seen map[string]struct{}
}

func (c *openLinkCollector) add(label, rawURL string) {
	safe := cleanSafeExternalURL(rawURL)
	if safe == "" {
		return
	}
	if _, dup := c.seen[safe]; dup {
		return
	}
	c.seen[safe] = struct{}{}
	label = strings.TrimSpace(label)
	if label == "" {
		label = inferLinkLabel(safe)
	}
	c.out = append(c.out, OpenLink{Label: label, URL: safe})
}

func collectMangaBakaSourceJSONLinks(sourcesJSON string, sourceIDs map[string]string, links *openLinkCollector) {
	if !strings.HasPrefix(strings.TrimSpace(sourcesJSON), "{") {
		return
	}
	var srcMap map[string]struct {
		ID  any    `json:"id"`
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(sourcesJSON), &srcMap) != nil {
		return
	}
	for _, spec := range mangaBakaLinkTemplates {
		item, ok := srcMap[spec.key]
		if !ok {
			continue
		}
		if item.URL != "" {
			links.add(spec.label, item.URL)
			continue
		}
		if idStr := formatAnySourceID(item.ID); idStr != "" && sourceIDs[spec.key] == "" {
			sourceIDs[spec.key] = idStr
		}
	}
}

func buildMangaBakaLinks(entryID, linksRaw, sourcesJSON string, sourceIDs map[string]string) []OpenLink {
	links := &openLinkCollector{seen: make(map[string]struct{})}
	if entryID != "" {
		links.add("MangaBaka", "https://mangabaka.org/"+entryID)
	}
	for _, lk := range parseOpenLinksJSON(linksRaw) {
		links.add(lk.Label, lk.URL)
	}
	collectMangaBakaSourceJSONLinks(sourcesJSON, sourceIDs, links)
	for _, spec := range mangaBakaLinkTemplates {
		if idVal := strings.TrimSpace(sourceIDs[spec.key]); idVal != "" && idVal != "0" {
			links.add(spec.label, fmt.Sprintf(spec.tmpl, idVal))
		}
	}
	return links.out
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
