package extmeta

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type offlineHit struct {
	source   database.MetadataSource
	sourceID string
	rank     int
	entry    *Entry
	meta     database.ScrapedMetadata
}

func (m *Manager) matchOffline(ctx context.Context, target scrapeSeries, plan scrapePlan, force bool) ([]offlineHit, *bangumi.OfflineMatchOutcome, error) {
	series := target.series
	chain := plan.chain(series.LibraryID)
	cleanSeriesName := firstNonEmpty(StripArchiveExt(series.Name), strings.TrimSpace(series.Name))
	parsed := bangumi.ParseSeriesHybrid(cleanSeriesName, series.RelativePath)
	titles := append([]string{cleanSeriesName}, parsed.Candidates...)
	var hits []offlineHit
	var bangumiAmbiguous *bangumi.OfflineMatchOutcome
	var embedded *EmbeddedMeta
	readCached := false
	var openMetaFileKeys []string
	loadedOpenMetaFiles := false
	anchorInChain := false
	for rank, link := range chain {
		if !link.Enabled {
			continue
		}
		src := plan.sources[link.SourceID]
		if link.SourceID == TargetSourceBangumi || src.Kind == KindBangumiArchive {
			if m.bangumi == nil || !m.bangumi.ArchiveStatus().Ready || (link.SourceID == TargetSourceBangumi && plan.bangumiDisabled) || (link.SourceID != TargetSourceBangumi && !src.Ready) {
				continue
			}
			anchorInChain = true
			meta, amb, err := m.matchOfflineBangumi(ctx, target, parsed, plan, force)
			if err != nil {
				return nil, nil, err
			}
			if meta.SubjectID > 0 {
				hits = append(hits, offlineHit{source: src, sourceID: link.SourceID, rank: rank, meta: meta})
			} else if amb != nil && bangumiAmbiguous == nil {
				bangumiAmbiguous = amb
			}
			continue
		}
		schema := plan.readySidecars[link.SourceID]
		if schema == "" {
			continue
		}
		if !readCached {
			embedded = m.cachedEmbeddedMetaFromDB(ctx, series.ID)
			readCached = true
		}
		matchTitles, authors := titles, parsed.Authors
		var rawInputs []string
		if cleanSeriesName != "" {
			rawInputs = []string{cleanSeriesName}
		}
		var komga *komgaMatchHints
		if schema == SchemaGalleryV1 {
			if parsed.SubfolderSuffix == "" {
				_, authors = parseGalleryTitle(cleanSeriesName)
			} else if len(parsed.Candidates) > 0 {
				rawInputs = []string{parsed.Candidates[0]}
				matchTitles = slices.Clone(parsed.Candidates)
			}
		} else if schema == SchemaKomgaSQLiteV1 {
			komga = &komgaMatchHints{
				fileNames:    []string{cleanSeriesName},
				singleVolume: series.OneShot || target.singleBookName != "",
			}
			authors = komgaParsedAuthors(parsed)
			if name := stripBookArchiveExt(target.singleBookName); name != "" {
				komga.fileNames = append(komga.fileNames, name)
				bookParsed := bangumi.ParseSeriesName(name)
				matchTitles = append(slices.Clone(titles), name)
				authors = append(slices.Clone(authors), komgaParsedAuthors(bookParsed)...)
			}
		} else if schema == SchemaMangaAlphaMetaV1 || schema == SchemaMangaAlphaMetaV2 {
			if !loadedOpenMetaFiles {
				loadedOpenMetaFiles = true
				if bookNames, bErr := m.localSeriesBookNames(ctx, series.ID, 64); bErr == nil && len(bookNames) > 0 {
					openMetaFileKeys = komgaFilenameKeys(bookNames...)
				}
			}
		}
		var fileKeysForSource []string
		if schema == SchemaMangaAlphaMetaV1 || schema == SchemaMangaAlphaMetaV2 {
			fileKeysForSource = openMetaFileKeys
		}
		var searchDict *TagDictionary
		if schema == SchemaGalleryV1 {
			searchDict = plan.dictionaries[src.TagDictSourceID]
		}
		detail, err := m.matchSidecarWithHintsAndDictDetailed(ctx, src.ID, matchTitles, authors, rawInputs, fileKeysForSource, target.coverSHA1, embedded, komga, searchDict)
		if err != nil {
			return nil, nil, err
		}
		entry, confidence, matchTier, authorMatched := detail.entry, detail.confidence, detail.tier, detail.authorMatched
		origin := "auto"
		// Anti-hijack guard: when upstream Bangumi braked on exact homonym ambiguity,
		// block low-tier/unverified downstream sidecar hits from hijacking the series
		// before consulting explicit mapping fallback.
		if entry != nil && bangumiAmbiguous != nil {
			highConfidenceTakeover := matchTier >= matchTierCoreIssueExact ||
				(matchTier == matchTierCoreExact && authorMatched)
			if !highConfidenceTakeover {
				entry = nil
			}
		}
		if entry == nil {
			entry, err = m.mappedOfflineEntry(ctx, series, parsed, src, plan)
			if err != nil {
				return nil, nil, err
			}
			if entry != nil {
				origin, confidence = "mapping", 1
			}
		}
		if entry != nil {
			if schema == SchemaGalleryV1 {
				src.SchemaType = schema
			}
			hits = append(hits, offlineHit{source: src, sourceID: src.ID, rank: rank, entry: entry, meta: externalMetadata(src, entry, origin, confidence, series.Name, plan.dictionaries[src.TagDictSourceID])})
		}
	}
	// An existing subject is an identity anchor even when Bangumi is absent
	// from the new chain. Its projection survives without taking chain priority.
	if force && target.subjectID > 0 && !anchorInChain && m.bangumi != nil {
		meta, found, err := m.bangumi.OfflineSubject(ctx, series, target.subjectID)
		if err != nil {
			return nil, nil, err
		}
		if found {
			meta.MatchOrigin = "auto"
			hits = append(hits, offlineHit{sourceID: TargetSourceBangumi, rank: -1, meta: meta})
		}
	}
	return hits, bangumiAmbiguous, nil
}

func (m *Manager) matchOfflineBangumi(ctx context.Context, target scrapeSeries, parsed bangumi.ParsedQuery, plan scrapePlan, force bool) (database.ScrapedMetadata, *bangumi.OfflineMatchOutcome, error) {
	if force && target.subjectID > 0 {
		meta, _, err := m.bangumi.OfflineSubject(ctx, target.series, target.subjectID)
		meta.MatchOrigin = "auto"
		return meta, nil, err
	}
	outcome, err := m.bangumi.OfflineMatchDetailed(ctx, target.series)
	if err != nil {
		return database.ScrapedMetadata{}, nil, err
	}
	if outcome.Decision == bangumi.MatchDecisionMatched {
		meta := outcome.Metadata
		meta.MatchOrigin = "auto"
		return meta, nil, nil
	}
	cleanRaw := firstNonEmpty(StripArchiveExt(target.series.Name), strings.TrimSpace(target.series.Name))
	for _, author := range mappingAuthors(parsed) {
		rec, ok := plan.mappings.Lookup(mappingTitle(target.series, parsed), cleanRaw, author, TargetSourceBangumi)
		if !ok && cleanRaw != target.series.Name {
			rec, ok = plan.mappings.Lookup(mappingTitle(target.series, parsed), target.series.Name, author, TargetSourceBangumi)
		}
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(rec.TargetID, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		meta, found, err := m.bangumi.OfflineSubject(ctx, target.series, id)
		if found || err != nil {
			meta.MatchOrigin = "mapping"
			return meta, nil, err
		}
	}
	if outcome.Decision == bangumi.MatchDecisionAmbiguous {
		amb := outcome
		return database.ScrapedMetadata{}, &amb, nil
	}
	return database.ScrapedMetadata{}, nil, nil
}

func mappingTitle(series database.Series, parsed bangumi.ParsedQuery) string {
	clean := firstNonEmpty(StripArchiveExt(series.Name), strings.TrimSpace(series.Name))
	return firstNonEmpty(append(slices.Clone(parsed.Candidates), clean)...)
}

func mappingAuthors(parsed bangumi.ParsedQuery) []string {
	if len(parsed.Authors) == 0 {
		return []string{""}
	}
	return parsed.Authors
}

func (m *Manager) mappedOfflineEntry(ctx context.Context, series database.Series, parsed bangumi.ParsedQuery, src database.MetadataSource, plan scrapePlan) (*Entry, error) {
	schema := src.SchemaType
	for candidate, ids := range plan.bySchema {
		if slices.Contains(ids, src.ID) {
			schema = candidate
			break
		}
	}
	schemas := []string{schema}
	switch schema {
	case SchemaMangaAlphaMetaV1:
		schemas = append(schemas, SchemaMangaAlphaMetaV2)
	case SchemaMangaAlphaMetaV2:
		schemas = append(schemas, SchemaMangaAlphaMetaV1)
	}
	cleanRaw := firstNonEmpty(StripArchiveExt(series.Name), strings.TrimSpace(series.Name))
	for _, author := range mappingAuthors(parsed) {
		for _, target := range schemas {
			rec, ok := plan.mappings.Lookup(mappingTitle(series, parsed), cleanRaw, author, target)
			if !ok && cleanRaw != series.Name {
				rec, ok = plan.mappings.Lookup(mappingTitle(series, parsed), series.Name, author, target)
			}
			if !ok {
				continue
			}
			entry, err := m.entry(ctx, src.ID, rec.TargetID)
			if errors.Is(err, ErrEntryNotFound) {
				continue
			}
			return entry, err
		}
	}
	return nil, nil
}

func (m *Manager) localSeriesBookNames(ctx context.Context, seriesID string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 64
	}
	rows, err := m.store.DB().QueryContext(ctx, `
SELECT name FROM books
WHERE series_id=?
ORDER BY effective_number_sort ASC, name COLLATE NOCASE ASC, id ASC
LIMIT ?`, seriesID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0, min(limit, 16))
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if strings.TrimSpace(name) != "" {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

type matchedBookProgress struct {
	BookID    string
	Page      int
	Completed bool
	UpdatedAt string
	Owner     OpenBookProgressOwner
}

func userMatchesProgressOwner(userID, username string, owner OpenBookProgressOwner) bool {
	ownerID := strings.TrimSpace(owner.UserID)
	ownerName := strings.TrimSpace(owner.Username)
	userID = strings.TrimSpace(userID)
	username = strings.TrimSpace(username)
	if ownerID == "" && ownerName == "" {
		// Fail-closed: refuse unattributed book_progress exports.
		return false
	}
	if userID == "" {
		return false
	}
	// When both sides carry a username, require case-insensitive equality so separate
	// installations whose primary admin both use user_id="admin" never cross-write.
	if ownerName != "" && username != "" {
		return strings.EqualFold(ownerName, username)
	}
	if ownerName != "" {
		return false
	}
	if userID != ownerID {
		return false
	}
	if username != "" && ownerID == database.PrimaryAdminUserID {
		return false
	}
	return true
}

// resolveProgressBackfillUserID validates whether offline book_progress exported by owner
// may be backfilled under ctx: requires an explicit matching caller context, or a
// single-admin self-use instance whose sole enabled admin matches owner. INVARIANT(§5.5)
func (m *Manager) resolveProgressBackfillUserID(ctx context.Context, owner OpenBookProgressOwner) (string, bool) {
	if strings.TrimSpace(owner.UserID) == "" && strings.TrimSpace(owner.Username) == "" {
		return "", false
	}
	if sc, ok := database.UserScopeFromContext(ctx); ok && strings.TrimSpace(sc.UserID) != "" {
		uid := strings.TrimSpace(sc.UserID)
		var username string
		if u, err := m.store.UserByID(ctx, uid); err == nil {
			if !u.Enabled {
				return "", false
			}
			username = strings.TrimSpace(u.Username)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", false
		}
		if userMatchesProgressOwner(uid, username, owner) {
			return uid, true
		}
		return "", false
	}

	// Background scrape with no explicit caller context: only allow single-admin self-use
	// when that sole admin matches the exported progress owner.
	users, err := m.store.ListUsers(ctx)
	if err != nil {
		return "", false
	}
	if len(users) == 0 {
		if userMatchesProgressOwner(database.PrimaryAdminUserID, "", owner) {
			return database.PrimaryAdminUserID, true
		}
		return "", false
	}
	if len(users) == 1 && users[0].Enabled && users[0].IsAdmin() {
		if userMatchesProgressOwner(users[0].ID, users[0].Username, owner) {
			return users[0].ID, true
		}
	}
	return "", false
}

func (m *Manager) applyOfflineHits(ctx context.Context, series database.Series, hits []offlineHit, replace bool, expectedSubjectID *int64) (database.ScrapedMetadata, database.SeriesMetadata, error) {
	locals, err := m.localSeriesBooks(ctx, series.ID)
	if err != nil {
		return database.ScrapedMetadata{}, database.SeriesMetadata{}, err
	}
	var (
		matchMeta database.ScrapedMetadata
		saved     database.SeriesMetadata
		progress  []matchedBookProgress
	)
	err = func() error {
		m.importedMu.Lock()
		defer m.importedMu.Unlock()
		offlineIDs := make([]string, 0, len(hits))
		for _, hit := range hits {
			if hit.entry != nil && hit.sourceID != "" {
				offlineIDs = append(offlineIDs, hit.sourceID)
			}
		}
		if err := m.rlockWaitPatching(ctx, offlineIDs...); err != nil {
			return err
		}
		defer m.mu.RUnlock()
		match, created, prog, err := m.buildChainMatch(ctx, series, locals, hits, replace)
		matchMeta = match.Metadata
		progress = prog
		if err != nil {
			m.removeUnusedImportedCovers(ctx, created)
			return err
		}
		match.ExpectedSubjectID = expectedSubjectID
		var old []string
		saved, old, err = m.store.ApplyMetadataChain(ctx, series, match)
		if err == nil {
			m.removeUnusedImportedCovers(ctx, old)
		} else {
			m.removeUnusedImportedCovers(ctx, created)
		}
		if err == nil {
			saved, err = m.store.SeriesMetadataByID(ctx, series)
		}
		return err
	}()
	if err != nil {
		return matchMeta, saved, err
	}
	if len(progress) > 0 {
		type resolvedOwner struct {
			userID  string
			allowed bool
		}
		ownerCache := make(map[OpenBookProgressOwner]resolvedOwner, 1)
		for _, item := range progress {
			res, ok := ownerCache[item.Owner]
			if !ok {
				uid, allowed := m.resolveProgressBackfillUserID(ctx, item.Owner)
				res = resolvedOwner{userID: uid, allowed: allowed}
				ownerCache[item.Owner] = res
			}
			if !res.allowed || res.userID == "" {
				continue
			}
			if _, pErr := m.store.BackfillBookReadProgressIfNewer(ctx, res.userID, item.BookID, item.Page, item.Completed, item.UpdatedAt); pErr != nil && m.logger != nil {
				m.logger.Warn("backfill offline book reading progress failed", "bookId", item.BookID, "error", pErr)
			}
		}
	}
	return matchMeta, saved, nil
}

func (m *Manager) buildChainMatch(ctx context.Context, series database.Series, locals []localBookCandidate, hits []offlineHit, replace bool) (database.ChainSeriesMatch, []string, []matchedBookProgress, error) {
	match := database.ChainSeriesMatch{Replace: replace}
	books := make(map[string]*database.ChainBookMatch, len(locals))
	progressByBook := make(map[string]matchedBookProgress)
	var created []string
	var defaultTitle, defaultSort, defaultStatus, defaultTitleSource string
	for _, hit := range hits {
		meta := hit.meta
		meta.TitleSourceID = hit.sourceID
		if hit.entry == nil {
			if match.Metadata.SubjectID == 0 {
				match.Metadata.SubjectID, match.Metadata.CoverURL = meta.SubjectID, meta.CoverURL
				match.Metadata.Score, match.Metadata.Rank = meta.Score, meta.Rank
			}
			match.Metadata.IsNSFW = match.Metadata.IsNSFW || meta.IsNSFW
			if hit.rank < 0 {
				continue
			}
			entryID := strconv.FormatInt(meta.SubjectID, 10)
			match.Bindings = append(match.Bindings, database.SeriesSourceBinding{SeriesID: series.ID, SourceID: hit.sourceID, EntryID: entryID, MatchOrigin: meta.MatchOrigin, Confidence: meta.Confidence, SourceGeneration: sourceGeneration(hit.source)})
			if meta.CoverURL != "" {
				match.Covers = append(match.Covers, seriesCandidate(series.ID, hit, entryID, database.CoverKindBangumi, meta.CoverURL))
			}
			if err := m.mergeBangumiBooks(ctx, series, locals, books, hit); err != nil {
				return match, created, nil, err
			}
		} else {
			cover, aligned, refs, err := m.loadOfflineSourceMatch(ctx, hit, locals)
			created = append(created, refs...)
			if err != nil {
				return match, created, nil, err
			}
			if aligned.komga != nil {
				ks := aligned.komga
				meta.Authors = append(meta.Authors, komgaAuthors(ks.Authors)...)
				meta.ReleaseDate = firstNonEmpty(meta.ReleaseDate, ks.ReleaseDate)
				if ks.DefaultTitle {
					if defaultTitle == "" && meta.Title != "" {
						defaultTitle, defaultTitleSource = meta.Title, hit.sourceID
					}
					if strings.EqualFold(strings.TrimSpace(meta.TitleSort), strings.TrimSpace(meta.Title)) {
						defaultSort = firstNonEmpty(defaultSort, meta.TitleSort)
						meta.TitleSort = ""
					}
					meta.Title = ""
				}
				if ks.DefaultStatus {
					defaultStatus = firstNonEmpty(defaultStatus, meta.Status)
					meta.Status = ""
				}
			}
			if cover.CoverRef != "" {
				candidate := seriesCandidate(series.ID, hit, meta.ExtEntryID, cover.CoverKind, cover.CoverRef)
				candidate.NSFWKnown = cover.NSFWKnown
				match.Covers = append(match.Covers, candidate)
				if cover.CoverKind == database.CoverKindHTTPURL {
					meta.ExtCoverURL = cover.CoverRef
				}
			}
			match.Bindings = append(match.Bindings, database.SeriesSourceBinding{SeriesID: series.ID, SourceID: hit.sourceID, EntryID: meta.ExtEntryID, MatchOrigin: meta.MatchOrigin, Confidence: meta.Confidence, SourceGeneration: sourceGeneration(hit.source)})
			for _, item := range aligned.books {
				mergeChainBook(books, item)
			}
			for _, item := range aligned.progress {
				if _, exists := progressByBook[item.BookID]; !exists {
					progressByBook[item.BookID] = item
				}
			}
		}
		if meta.TitleFromGallery && match.Metadata.Title != "" && meta.Title != "" && meta.Title != match.Metadata.Title {
			meta.AlternateTitles = mergeGalleryAliases(meta.AlternateTitles, []database.AlternateTitle{{Title: meta.Title}})
		}
		mergeSeriesFields(&match.Metadata, meta)
	}
	if match.Metadata.Title == "" {
		match.Metadata.Title, match.Metadata.TitleSourceID = defaultTitle, defaultTitleSource
	}
	if match.Metadata.TitleFromGallery {
		match.Metadata.TitleSort = match.Metadata.Title
	}
	if match.Metadata.TitleSort == "" && match.Metadata.Title == defaultTitle {
		match.Metadata.TitleSort = defaultSort
	}
	match.Metadata.Status = firstNonEmpty(match.Metadata.Status, defaultStatus)
	var progress []matchedBookProgress
	for _, local := range locals {
		if book := books[local.ID]; book != nil {
			match.Books = append(match.Books, *book)
		}
		if prog, ok := progressByBook[local.ID]; ok {
			progress = append(progress, prog)
		}
	}
	return match, created, progress, nil
}

func sourceGeneration(src database.MetadataSource) string {
	return firstNonEmpty(src.LocalSHA256, src.RemoteETag, src.LastUpdatedAt)
}

func seriesCandidate(seriesID string, hit offlineHit, entryID, kind, ref string) database.SeriesCoverCandidate {
	return database.SeriesCoverCandidate{SeriesID: seriesID, SourceID: hit.sourceID, EntryID: entryID,
		CoverKind: kind, CoverRef: ref, IsNSFW: hit.meta.IsNSFW, NSFWKnown: true, RankOrder: hit.rank, SourceGeneration: sourceGeneration(hit.source)}
}

func mergeSeriesFields(dst *database.ScrapedMetadata, src database.ScrapedMetadata) {
	if dst.Title == "" && src.Title != "" {
		dst.Title, dst.TitleSourceID, dst.TitleFromGallery = src.Title, src.TitleSourceID, src.TitleFromGallery
	}
	dst.TitleSort = firstNonEmpty(dst.TitleSort, src.TitleSort)
	dst.Summary = firstNonEmpty(dst.Summary, src.Summary)
	dst.Publisher = firstNonEmpty(dst.Publisher, src.Publisher)
	dst.Language = firstNonEmpty(dst.Language, src.Language)
	dst.ReleaseDate = firstNonEmpty(dst.ReleaseDate, src.ReleaseDate)
	switch strings.ToUpper(strings.TrimSpace(src.Status)) {
	case "ONGOING", "ENDED", "ABANDONED", "HIATUS":
		dst.Status = firstNonEmpty(dst.Status, src.Status)
	}
	switch direction := strings.ToUpper(strings.TrimSpace(src.ReadingDirection)); direction {
	case "LEFT_TO_RIGHT", "RIGHT_TO_LEFT", "VERTICAL", "WEBTOON":
		if dst.ReadingDirection == "" || (dst.ReadingDirectionInferred && !src.ReadingDirectionInferred) {
			dst.ReadingDirection = direction
			dst.ReadingDirectionInferred = src.ReadingDirectionInferred
		}
	}
	if dst.TotalBookCount == nil && src.TotalBookCount != nil && *src.TotalBookCount > 0 {
		dst.TotalBookCount = src.TotalBookCount
	}
	if dst.AgeRating == nil && src.AgeRating != nil && *src.AgeRating > 0 {
		dst.AgeRating = src.AgeRating
	}
	dst.Genres = append(dst.Genres, src.Genres...)
	dst.Tags = append(dst.Tags, src.Tags...)
	dst.Authors = append(dst.Authors, src.Authors...)
	dst.Links = append(dst.Links, src.Links...)
	dst.AlternateTitles = append(dst.AlternateTitles, src.AlternateTitles...)
	dst.SharingLabels = append(dst.SharingLabels, src.SharingLabels...)
	if dst.ExtSourceID == "" && src.ExtSourceID != "" {
		dst.ExtSourceID, dst.ExtEntryID, dst.ExtCoverURL = src.ExtSourceID, src.ExtEntryID, src.ExtCoverURL
	}
	if dst.MatchOrigin == "" {
		dst.MatchOrigin, dst.Confidence = src.MatchOrigin, src.Confidence
	}
	dst.IsNSFW = dst.IsNSFW || src.IsNSFW
}

type alignedOfflineSource struct {
	komga    *KomgaSeriesEntry
	books    []database.ChainBookMatch
	progress []matchedBookProgress
}

type offlineCoverImporter struct {
	dir      string
	tx       *sql.Tx
	seriesID string
	created  []string
}

func (ci *offlineCoverImporter) save(raw []byte) (string, error) {
	ref, err := writeImportedCover(ci.dir, raw)
	if err == nil {
		ci.created = append(ci.created, ref)
	}
	return ref, err
}

func (ci *offlineCoverImporter) capture(raw []byte, err error) (string, error) {
	var ref string
	if err == nil {
		ref, err = ci.save(raw)
	}
	if errors.Is(err, ErrEntryNotFound) || errors.Is(err, ErrInvalidImage) {
		return "", nil
	}
	return ref, err
}

func (ci *offlineCoverImporter) importKomga(ctx context.Context, kind, id string) (string, error) {
	raw, _, err := readKomgaThumbnailBLOB(ctx, ci.tx, kind, id)
	if err != nil {
		return "", err
	}
	return ci.save(raw)
}

func (ci *offlineCoverImporter) importOpen(ctx context.Context, kind, bookKey string) (string, error) {
	raw, _, err := readOpenCoverBLOB(ctx, ci.tx, kind, ci.seriesID, bookKey)
	return ci.capture(raw, err)
}

func (m *Manager) loadOfflineSourceMatch(ctx context.Context, hit offlineHit, locals []localBookCandidate) (database.SeriesCoverCandidate, alignedOfflineSource, []string, error) {
	var aligned alignedOfflineSource
	var cover database.SeriesCoverCandidate
	src, err := m.store.GetMetadataSource(ctx, hit.sourceID)
	if err != nil {
		return cover, aligned, nil, err
	}
	sidecar := m.sidecars[hit.sourceID]
	if !src.Enabled || !src.Ready || sidecar == nil || sidecar.upstreamDB == nil ||
		sourceGeneration(src) != sourceGeneration(hit.source) || src.ImportCovers != hit.source.ImportCovers {
		return cover, aligned, nil, ErrUnavailable
	}
	tx, err := sidecar.upstreamDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return cover, aligned, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	entry := hit.entry
	seriesID := entry.EntryID
	importer := &offlineCoverImporter{dir: m.importedCovers, tx: tx, seriesID: seriesID}
	var remotes []remoteBookEntry
	var openProgress []OpenBookProgress
	var openProgressOwner OpenBookProgressOwner

	switch sidecar.Schema() {
	case SchemaKomgaSQLiteV1:
		ks, coverRef, komgaRemotes, err := loadKomgaOfflineSeriesSnapshot(ctx, tx, seriesID, entry.IsNSFW, src.ImportCovers, importer)
		if err != nil {
			return cover, aligned, importer.created, err
		}
		aligned.komga = ks
		cover.CoverRef = coverRef
		remotes = komgaRemotes
	case SchemaMangaAlphaMetaV1, SchemaMangaAlphaMetaV2:
		coverRef, openRemotes, progRows, owner, err := loadOpenOfflineSeriesSnapshot(ctx, tx, src, seriesID, entry.IsNSFW, importer)
		if err != nil {
			return cover, aligned, importer.created, err
		}
		cover.CoverRef = coverRef
		remotes = openRemotes
		openProgress = progRows
		openProgressOwner = owner
	case SchemaMangaBakaV2:
		snapshot, err := getMangaBakaV2Entry(ctx, tx, src.ID, seriesID)
		if err != nil {
			return cover, aligned, importer.created, err
		}
		if snapshot.IsNSFW != entry.IsNSFW {
			return cover, aligned, importer.created, ErrUnavailable
		}
	}

	seriesCoverURL := entry.CoverURL
	if sidecar.Schema() == SchemaMangaBakaV2 && !src.ImportCovers {
		seriesCoverURL = ""
	}
	cover.CoverKind, cover.CoverRef = offlineCoverRef(cover.CoverRef, seriesCoverURL)
	cover.NSFWKnown = !sidecar.checkpointedOnly

	dict := m.dictionaries[src.TagDictSourceID]
	aligned.books, err = alignOfflineSeriesBooks(ctx, src, seriesID, hit, sidecar.checkpointedOnly, dict, locals, remotes, importer)
	if err != nil {
		return cover, aligned, importer.created, err
	}
	aligned.progress = alignOfflineBookProgress(locals, openProgress, openProgressOwner)
	return cover, aligned, importer.created, nil
}

func loadKomgaOfflineSeriesSnapshot(
	ctx context.Context,
	tx *sql.Tx,
	seriesID string,
	expectedNSFW bool,
	importCovers bool,
	importer *offlineCoverImporter,
) (*KomgaSeriesEntry, string, []remoteBookEntry, error) {
	info, err := DetectKomgaSchema(ctx, tx)
	if err != nil {
		return nil, "", nil, err
	}
	ks, err := readKomgaSeries(ctx, tx, info, seriesID, true, importCovers)
	if err != nil {
		return nil, "", nil, err
	}
	if ks.NSFW != expectedNSFW {
		return nil, "", nil, ErrUnavailable
	}
	var coverRef string
	if importCovers {
		err := tryKomgaSeriesThumbnails(ks, func(kind, id string) error {
			var impErr error
			coverRef, impErr = importer.importKomga(ctx, kind, id)
			return impErr
		})
		if err != nil && !errors.Is(err, ErrEntryNotFound) && !errors.Is(err, ErrInvalidImage) {
			return nil, "", nil, err
		}
	}
	remotes := make([]remoteBookEntry, 0, len(ks.Books))
	for _, b := range ks.Books {
		remotes = append(remotes, remoteBookEntry{
			EntryID: b.KomgaBookID, FileNames: []string{b.Name, komgaPathTail(b.URL)},
			Title: b.Title, DefaultTitle: b.DefaultTitle, Summary: b.Summary, Number: b.Number, NumberSort: b.NumberSort,
			ReleaseDate: b.ReleaseDate, ISBN: b.ISBN, Authors: komgaAuthors(b.Authors), Tags: b.Tags,
			Links:        copyLinks(b.Links, func(l KomgaLink) database.Link { return database.Link{Label: l.Label, URL: l.URL} }),
			ThumbnailIDs: b.ThumbnailIDs,
		})
	}
	return ks, coverRef, remotes, nil
}

func loadOpenOfflineSeriesSnapshot(
	ctx context.Context,
	tx *sql.Tx,
	src database.MetadataSource,
	seriesID string,
	expectedNSFW bool,
	importer *offlineCoverImporter,
) (string, []remoteBookEntry, []OpenBookProgress, OpenBookProgressOwner, error) {
	snapshot, err := getMangaAlphaMetaV1Entry(ctx, tx, src.ID, seriesID)
	if err != nil {
		return "", nil, nil, OpenBookProgressOwner{}, err
	}
	if snapshot.IsNSFW != expectedNSFW {
		return "", nil, nil, OpenBookProgressOwner{}, ErrUnavailable
	}
	var coverRef string
	if src.ImportCovers && snapshot.HasCoverBlob {
		coverRef, err = importer.importOpen(ctx, SQLiteBlobKindOpenEntry, "")
		if err != nil {
			return "", nil, nil, OpenBookProgressOwner{}, err
		}
	}
	rows, err := ReadOpenOfflineBooks(ctx, tx, seriesID)
	if err != nil {
		return "", nil, nil, OpenBookProgressOwner{}, err
	}
	remotes := make([]remoteBookEntry, 0, len(rows))
	for _, b := range rows {
		authors := make([]database.Author, 0, len(b.Authors))
		for _, a := range b.Authors {
			authors = append(authors, database.Author(a))
		}
		remotes = append(remotes, remoteBookEntry{
			EntryID: b.BookKey, FileNames: []string{b.FileName, b.BookKey},
			Title: b.Title, Summary: b.Summary, Number: b.Number, NumberSort: b.NumberSort, ReleaseDate: b.ReleaseDate, ISBN: b.ISBN,
			Authors: authors, Tags: b.Tags, Links: copyLinks(b.Links, func(l OpenLink) database.Link { return database.Link(l) }),
			CoverURL: b.CoverURL, HasCoverBlob: b.HasCoverBlob,
		})
	}
	openProgress, err := ReadOpenBookProgress(ctx, tx, seriesID)
	if err != nil {
		return "", nil, nil, OpenBookProgressOwner{}, err
	}
	var openProgressOwner OpenBookProgressOwner
	if len(openProgress) > 0 {
		openProgressOwner, err = ReadOpenBookProgressOwner(ctx, tx)
		if err != nil {
			return "", nil, nil, OpenBookProgressOwner{}, err
		}
	}
	return coverRef, remotes, openProgress, openProgressOwner, nil
}

func alignOfflineSeriesBooks(
	ctx context.Context,
	src database.MetadataSource,
	seriesID string,
	hit offlineHit,
	checkpointedOnly bool,
	dict *TagDictionary,
	locals []localBookCandidate,
	remotes []remoteBookEntry,
	importer *offlineCoverImporter,
) ([]database.ChainBookMatch, error) {
	entry := hit.entry
	gen := sourceGeneration(src)
	var books []database.ChainBookMatch
	for _, pair := range alignSeriesBooks(locals, remotes) {
		local, remote := locals[pair.localIdx], remotes[pair.remoteIdx]
		ref, err := importOfflineBookCover(ctx, src.ImportCovers, remote, importer)
		if err != nil {
			return nil, err
		}
		kind, ref := offlineCoverRef(ref, remote.CoverURL)
		book := database.ChainBookMatch{BookID: local.ID, Metadata: database.BookScrapedMetadata{
			Title: remote.Title, Summary: remote.Summary, Number: remote.Number, NumberSort: remote.NumberSort,
			ReleaseDate: remote.ReleaseDate, ISBN: remote.ISBN, Authors: remote.Authors, Tags: remote.Tags, Links: remote.Links,
			ExtSourceID: src.ID, ExtEntryID: remote.EntryID, MatchOrigin: hit.meta.MatchOrigin,
		}}
		if remote.DefaultTitle {
			book.Metadata.Title = ""
		}
		if dict != nil {
			book.Metadata.Tags = dict.TranslateList(book.Metadata.Tags, TagDisplayMode(src.TagDisplayMode))
		}
		if kind == database.CoverKindHTTPURL {
			book.Metadata.ExtCoverURL = ref
		}
		book.Bindings = []database.BookSourceBinding{{BookID: local.ID, SourceID: src.ID, SeriesEntryID: seriesID, EntryID: remote.EntryID, MatchOrigin: hit.meta.MatchOrigin, Confidence: hit.meta.Confidence, SourceGeneration: gen}}
		if ref != "" {
			book.Covers = []database.BookCoverCandidate{{BookID: local.ID, SourceID: src.ID, SeriesEntryID: seriesID, EntryID: remote.EntryID, CoverKind: kind, CoverRef: ref, IsNSFW: entry.IsNSFW, NSFWKnown: !checkpointedOnly, RankOrder: hit.rank, SourceGeneration: gen}}
		}
		books = append(books, book)
	}
	return books, nil
}

func importOfflineBookCover(
	ctx context.Context,
	importCovers bool,
	remote remoteBookEntry,
	importer *offlineCoverImporter,
) (string, error) {
	if !importCovers {
		return "", nil
	}
	var ref string
	var err error
	switch {
	case len(remote.ThumbnailIDs) > 0:
		err = tryKomgaThumbnails(remote.ThumbnailIDs, func(id string) error {
			var impErr error
			ref, impErr = importer.importKomga(ctx, SQLiteBlobKindKomgaBook, id)
			return impErr
		})
		if errors.Is(err, ErrEntryNotFound) || errors.Is(err, ErrInvalidImage) {
			err = nil
		}
	case remote.HasCoverBlob:
		ref, err = importer.importOpen(ctx, SQLiteBlobKindOpenBook, remote.EntryID)
	}
	return ref, err
}

func alignOfflineBookProgress(
	locals []localBookCandidate,
	openProgress []OpenBookProgress,
	openProgressOwner OpenBookProgressOwner,
) []matchedBookProgress {
	if len(openProgress) == 0 || len(locals) == 0 {
		return nil
	}
	progRemotes := make([]remoteBookEntry, 0, len(openProgress))
	for i, p := range openProgress {
		key := firstNonEmpty(p.BookKey, p.BookName, strconv.Itoa(i))
		progRemotes = append(progRemotes, remoteBookEntry{
			EntryID:   key,
			FileNames: []string{p.BookName, p.BookKey},
			Number:    p.BookNumber,
		})
	}
	var out []matchedBookProgress
	for _, pair := range alignSeriesBooks(locals, progRemotes) {
		local := locals[pair.localIdx]
		p := openProgress[pair.remoteIdx]
		out = append(out, matchedBookProgress{
			BookID:    local.ID,
			Page:      p.Page,
			Completed: p.Completed,
			UpdatedAt: p.UpdatedAt,
			Owner:     openProgressOwner,
		})
	}
	return out
}

func offlineCoverRef(imported, rawURL string) (string, string) {
	if imported != "" {
		return database.CoverKindImportedFile, imported
	}
	rawURL = strings.TrimSpace(rawURL)
	u, err := url.Parse(rawURL)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil {
		return database.CoverKindHTTPURL, rawURL
	}
	return "", ""
}

func komgaAuthors(items []KomgaAuthor) []database.Author {
	authors := make([]database.Author, 0, len(items))
	for _, a := range items {
		authors = append(authors, database.Author(a))
	}
	return authors
}

func copyLinks[T any](items []T, convert func(T) database.Link) []database.Link {
	links := make([]database.Link, 0, len(items))
	for _, item := range items {
		links = append(links, convert(item))
	}
	return links
}

func (m *Manager) mergeBangumiBooks(ctx context.Context, series database.Series, locals []localBookCandidate, books map[string]*database.ChainBookMatch, hit offlineHit) error {
	if len(locals) == 0 {
		return nil
	}
	relations, err := m.bangumi.OfflineBookRelations(ctx, hit.meta.SubjectID)
	if err != nil {
		return err
	}
	volumes := make([]bangumi.VolumeMatchBook, 0, len(locals))
	for _, local := range locals {
		volumes = append(volumes, bangumi.VolumeMatchBook{BookID: local.ID, Name: local.Name, Number: local.MetadataNumber})
	}
	parent := strconv.FormatInt(hit.meta.SubjectID, 10)
	for _, aligned := range bangumi.MatchBooksToSeriesRelationsWithContext(hit.meta.SubjectID, series.OneShot || len(locals) == 1, series.Name, series.RelativePath, volumes, relations) {
		if aligned.MatchedBy == "oneshot_fallback" {
			aligned.NSFWKnown, aligned.NSFW = true, hit.meta.IsNSFW
			aligned.CoverURL = hit.meta.CoverURL
		}
		if aligned.NSFW && !hit.meta.IsNSFW && strings.HasPrefix(aligned.MatchedBy, "related_") {
			continue
		}
		id := strconv.FormatInt(aligned.SubjectID, 10)
		gen := sourceGeneration(hit.source)
		book := database.ChainBookMatch{BookID: aligned.BookID, Metadata: database.BookScrapedMetadata{
			Title: aligned.Title, Summary: aligned.Summary, ISBN: aligned.ISBN, ReleaseDate: aligned.Date, MatchOrigin: hit.meta.MatchOrigin,
		}, Bindings: []database.BookSourceBinding{{BookID: aligned.BookID, SourceID: hit.sourceID, SeriesEntryID: parent, EntryID: id, MatchOrigin: hit.meta.MatchOrigin, Confidence: hit.meta.Confidence, SourceGeneration: gen}}}
		if aligned.NSFWKnown {
			book.Metadata.BgmSubjectID, book.Metadata.BgmCoverURL, book.Metadata.BgmIsNSFW = aligned.SubjectID, aligned.CoverURL, aligned.NSFW
		}
		if aligned.CoverURL != "" {
			book.Covers = []database.BookCoverCandidate{{BookID: aligned.BookID, SourceID: hit.sourceID, SeriesEntryID: parent, EntryID: id, CoverKind: database.CoverKindBangumi, CoverRef: aligned.CoverURL, IsNSFW: aligned.NSFW, NSFWKnown: aligned.NSFWKnown, RankOrder: hit.rank, SourceGeneration: gen}}
		}
		mergeChainBook(books, book)
	}
	return nil
}

func mergeChainBook(books map[string]*database.ChainBookMatch, item database.ChainBookMatch) {
	current := books[item.BookID]
	if current == nil {
		current = &database.ChainBookMatch{BookID: item.BookID}
		books[item.BookID] = current
	}
	dst, src := &current.Metadata, item.Metadata
	dst.Title = firstNonEmpty(dst.Title, src.Title)
	dst.Summary = firstNonEmpty(dst.Summary, src.Summary)
	dst.Number = firstNonEmpty(dst.Number, src.Number)
	dst.ReleaseDate = firstNonEmpty(dst.ReleaseDate, src.ReleaseDate)
	dst.ISBN = firstNonEmpty(dst.ISBN, src.ISBN)
	if dst.NumberSort == nil && src.NumberSort != nil && *src.NumberSort > 0 && !math.IsInf(*src.NumberSort, 0) {
		dst.NumberSort = src.NumberSort
	}
	dst.Authors = append(dst.Authors, src.Authors...)
	dst.Tags = append(dst.Tags, src.Tags...)
	dst.Links = append(dst.Links, src.Links...)
	if dst.BgmSubjectID == 0 && src.BgmSubjectID > 0 {
		dst.BgmSubjectID, dst.BgmCoverURL, dst.BgmIsNSFW = src.BgmSubjectID, src.BgmCoverURL, src.BgmIsNSFW
	}
	if dst.ExtSourceID == "" && src.ExtSourceID != "" {
		dst.ExtSourceID, dst.ExtEntryID, dst.ExtCoverURL = src.ExtSourceID, src.ExtEntryID, src.ExtCoverURL
	}
	dst.MatchOrigin = firstNonEmpty(dst.MatchOrigin, src.MatchOrigin)
	current.Bindings = append(current.Bindings, item.Bindings...)
	current.Covers = append(current.Covers, item.Covers...)
}
