package database

// INVARIANT(§2.3, §4.2)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/natsort"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const (
	unionScopedMaxSeriesKeys     = 200
	unionScopedMaxMemberPrefixes = 16
)

type UnionScopedRefreshResult struct {
	Stats             UnionRefreshStats
	AffectedSeriesIDs []string
	FellBackToFull    bool
}

func normalizeUnionSeriesKeyInput(raw string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return "."
	}
	cleaned = strings.Trim(path.Clean("/"+cleaned), "/")
	if cleaned == "" || cleaned == "." {
		return "."
	}
	return cleaned
}

func expandUnionSeriesKeyPairs(keys []string) []string {
	seen := make(map[string]struct{}, len(keys)*2)
	add := func(k string) {
		k = normalizeUnionSeriesKeyInput(k)
		seen[k] = struct{}{}
	}
	for _, k := range keys {
		nk := normalizeUnionSeriesKeyInput(k)
		add(nk)
		if strings.HasPrefix(nk, "file:") {
			add(strings.TrimPrefix(nk, "file:"))
		} else {
			add("file:" + nk)
		}
	}
	return mapKeysSorted(seen)
}

func candidateUnionCIDsForKeys(expandedKeys []string) []string {
	seen := make(map[string]struct{}, len(expandedKeys)*4)
	for _, k := range expandedKeys {
		seen[k] = struct{}{}
		seen[id.OneShotCID(k)] = struct{}{}
		seen["\x00"+k] = struct{}{}
		seen["\x00file\x00"+k] = struct{}{}
	}
	return mapKeysSorted(seen)
}

// discoverMemberRootPrefixes discovers distinct first path segments in series.relative_path
// for libraryID via index skip-scan on idx_series_library_relpath(library_id, relative_path).
// Returns overflow=true if more than maxPrefixes distinct prefixes exist or non-canonical paths appear.
func discoverMemberRootPrefixes(ctx context.Context, q catalogQuerier, libraryID string, maxPrefixes int) ([]string, bool, error) {
	seen := make(map[string]struct{})
	var prefixes []string
	cursor := ""
	inclusive := false
	maxSteps := (maxPrefixes+1)*2 + 4
	for step := 0; step < maxSteps; step++ {
		var rp string
		var err error
		if step == 0 {
			err = q.QueryRowContext(ctx, `
SELECT relative_path FROM series
WHERE library_id=?
ORDER BY relative_path ASC LIMIT 1`, libraryID).Scan(&rp)
		} else if inclusive {
			err = q.QueryRowContext(ctx, `
SELECT relative_path FROM series
WHERE library_id=? AND relative_path>=?
ORDER BY relative_path ASC LIMIT 1`, libraryID, cursor).Scan(&rp)
		} else {
			err = q.QueryRowContext(ctx, `
SELECT relative_path FROM series
WHERE library_id=? AND relative_path>?
ORDER BY relative_path ASC LIMIT 1`, libraryID, cursor).Scan(&rp)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return prefixes, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if rp == "" || strings.HasPrefix(rp, "/") || strings.HasPrefix(rp, " ") || strings.Contains(rp, "\\") {
			return nil, true, nil
		}
		if slash := strings.IndexByte(rp, '/'); slash >= 0 {
			p := rp[:slash]
			if _, dup := seen[p]; !dup {
				seen[p] = struct{}{}
				prefixes = append(prefixes, p)
				if len(prefixes) > maxPrefixes {
					return nil, true, nil
				}
			}
			// ASCII '/' is 0x2F and '0' is 0x30, so all strings starting with p+"/" are < p+"0".
			cursor = p + "0"
			inclusive = true
		} else {
			if _, dup := seen[rp]; !dup {
				seen[rp] = struct{}{}
				prefixes = append(prefixes, rp)
				if len(prefixes) > maxPrefixes {
					return nil, true, nil
				}
			}
			cursor = rp
			inclusive = false
		}
	}
	return nil, true, nil
}

// RefreshUnionSeriesKeys incrementally refreshes only the specified normalized series keys
// in a union library using index- and PK-driven queries. Automatically falls back to full
// RefreshUnionLibrary when len(seriesKeys) > 200 or discovered member prefixes > 16.
func (s *Store) RefreshUnionSeriesKeys(
	ctx context.Context,
	unionLibraryID string,
	seriesKeys []string,
) (UnionScopedRefreshResult, error) {
	seenRaw := make(map[string]struct{}, len(seriesKeys))
	cleanedKeys := make([]string, 0, len(seriesKeys))
	for _, raw := range seriesKeys {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		nk := normalizeUnionSeriesKeyInput(raw)
		if _, dup := seenRaw[nk]; dup {
			continue
		}
		seenRaw[nk] = struct{}{}
		cleanedKeys = append(cleanedKeys, nk)
	}
	if len(cleanedKeys) == 0 {
		return UnionScopedRefreshResult{
			Stats: UnionRefreshStats{UnionLibraryID: unionLibraryID},
		}, nil
	}

	res, err := s.refreshUnionSeriesKeysLocked(ctx, unionLibraryID, cleanedKeys)
	if err != nil {
		return UnionScopedRefreshResult{}, err
	}
	// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8, §2.9)
	if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
		s.wakeSearchFTSWorker()
	}
	return res, nil
}

func (s *Store) refreshUnionSeriesKeysLocked(
	ctx context.Context,
	unionLibraryID string,
	cleanedKeys []string,
) (UnionScopedRefreshResult, error) {
	s.unionMu.Lock()
	defer s.unionMu.Unlock()

	fallbackFull := func(expanded []string) (UnionScopedRefreshResult, error) {
		stats, err := s.refreshUnionLibrary(ctx, unionLibraryID, nil)
		if err != nil {
			return UnionScopedRefreshResult{}, err
		}
		affected, err := s.lookupExistingUnionSeriesIDs(ctx, unionLibraryID, candidateUnionCIDsForKeys(expanded))
		if err != nil {
			return UnionScopedRefreshResult{}, err
		}
		return UnionScopedRefreshResult{
			Stats:             stats,
			AffectedSeriesIDs: affected,
			FellBackToFull:    true,
		}, nil
	}

	expandedKeys := expandUnionSeriesKeyPairs(cleanedKeys)
	if len(cleanedKeys) > unionScopedMaxSeriesKeys {
		return fallbackFull(expandedKeys)
	}

	unionLib, err := s.libraryBasic(ctx, s.db, unionLibraryID)
	if err != nil {
		return UnionScopedRefreshResult{}, err
	}
	if !unionLib.IsUnion() {
		return UnionScopedRefreshResult{}, errors.New("library is not a union library")
	}

	stats := UnionRefreshStats{
		UnionLibraryID: unionLibraryID,
		MemberCount:    len(unionLib.UnionLayers),
	}

	// Discover enabled physical member layers and their root path prefixes via idx_series_library_relpath.
	type enabledLayer struct {
		memberID string
		priority int
		prefixes []string
	}
	var layers []enabledLayer
	physicalPriorities := make(map[string]int, len(unionLib.UnionLayers))
	if len(unionLib.UnionLayers) > 0 {
		lRows, err := s.db.QueryContext(ctx, `
SELECT ul.member_library_id, ul.priority, l.provider_type
FROM union_layers ul
JOIN libraries l ON l.id=ul.member_library_id AND l.enabled=1
WHERE ul.union_library_id=?
ORDER BY ul.priority ASC, ul.member_library_id ASC`, unionLibraryID)
		if err != nil {
			return UnionScopedRefreshResult{}, err
		}
		defer lRows.Close()
		for lRows.Next() {
			var el enabledLayer
			var memberProvider string
			if err := lRows.Scan(&el.memberID, &el.priority, &memberProvider); err != nil {
				return UnionScopedRefreshResult{}, err
			}
			if !providercap.Spec(memberProvider).AllowedInUnionLayer {
				continue
			}
			layers = append(layers, el)
			physicalPriorities[el.memberID] = el.priority
		}
		if err := lRows.Err(); err != nil {
			return UnionScopedRefreshResult{}, err
		}
		_ = lRows.Close()
	}

	totalPrefixes := 0
	for i := range layers {
		prefixes, overflow, err := discoverMemberRootPrefixes(ctx, s.db, layers[i].memberID, unionScopedMaxMemberPrefixes)
		if err != nil {
			return UnionScopedRefreshResult{}, err
		}
		totalPrefixes += len(prefixes)
		if overflow || totalPrefixes > unionScopedMaxMemberPrefixes {
			return fallbackFull(expandedKeys)
		}
		layers[i].prefixes = prefixes
	}

	batchTime := time.Now().UTC()

	// 1. Load matching physical series strictly via idx_series_library_relpath(library_id, relative_path).
	expandedKeySet := make(map[string]struct{}, len(expandedKeys))
	for _, k := range expandedKeys {
		expandedKeySet[k] = struct{}{}
	}
	seriesMap := make(map[string]*unionMergedSeries)
	physSeriesKey := make(map[string]string)
	var physSeriesIDs []string

	for _, layer := range layers {
		if len(layer.prefixes) == 0 {
			continue
		}
		relPathsSet := make(map[string]struct{}, len(layer.prefixes)*len(expandedKeys))
		for _, p := range layer.prefixes {
			for _, k := range expandedKeys {
				if k == "." {
					relPathsSet[p] = struct{}{}
				} else {
					relPathsSet[p+"/"+k] = struct{}{}
				}
			}
		}
		relPaths := mapKeysSorted(relPathsSet)
		var layerSeries []unionPhysSeries
		for _, chunk := range chunkStrings(relPaths, sqlInChunkSize) {
			args := make([]any, 0, 1+len(chunk))
			args = append(args, layer.memberID)
			for _, rp := range chunk {
				args = append(args, rp)
			}
			if err := func() error {
				sRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id,s.library_id,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.books_count,
 s.file_modified_at,s.ingest_batch_at,s.latest_book_content_updated_at,s.created_at
FROM series s INDEXED BY idx_series_library_relpath
WHERE s.library_id=? AND s.relative_path IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer sRows.Close()
				for sRows.Next() {
					var ps unionPhysSeries
					ps.Priority = layer.priority
					if err := sRows.Scan(
						&ps.ID, &ps.LibraryID, &ps.Name, &ps.RelativePath,
						&ps.Shape.OneShot, &ps.Shape.OneShotOverride, &ps.Shape.BooksCount,
						&ps.FileModifiedAt, &ps.IngestBatchAt, &ps.LatestBookContentUpdatedAt, &ps.CreatedAt,
					); err != nil {
						return err
					}
					layerSeries = append(layerSeries, ps)
				}
				return sRows.Err()
			}(); err != nil {
				return UnionScopedRefreshResult{}, err
			}
		}
		// Match RefreshUnionLibrary ordering: ul.priority ASC, s.id ASC.
		slices.SortFunc(layerSeries, func(a, b unionPhysSeries) int { return strings.Compare(a.ID, b.ID) })
		for _, ps := range layerSeries {
			sKey := NormalizeUnionSeriesPath(ps.RelativePath)
			if _, wanted := expandedKeySet[sKey]; !wanted {
				continue
			}
			psIngest := NormalizeStoredBatchMillis(firstNonEmpty(ps.IngestBatchAt, ps.CreatedAt), batchTime)
			ms, exists := seriesMap[sKey]
			if !exists {
				unionCID := sKey
				if ps.Shape.OneShot {
					unionCID = id.OneShotCID(sKey)
				}
				displayPath := unionLib.Name
				if sKey != "." {
					displayPath = path.Join(unionLib.Name, sKey)
				}
				ms = &unionMergedSeries{
					CID:             unionCID,
					Name:            ps.Name,
					RelativePath:    displayPath,
					OneShot:         ps.Shape.OneShot,
					OneShotOverride: !ps.Shape.OneShot && ps.Shape.EffectiveOneShot(),
					FileModifiedAt:  ps.FileModifiedAt,
					IngestBatchAt:   psIngest,
					BooksByKey:      make(map[string]*unionMergedBook),
				}
				seriesMap[sKey] = ms
			}
			if ms.OneShot != ps.Shape.OneShot {
				continue
			}
			if psIngest != "" && (ms.IngestBatchAt == "" || psIngest < ms.IngestBatchAt) {
				ms.IngestBatchAt = psIngest
			}
			physSeriesKey[ps.ID] = sKey
			physSeriesIDs = append(physSeriesIDs, ps.ID)
			hasLayer := false
			for _, existingSrc := range ms.Sources {
				if existingSrc.Priority == ps.Priority {
					hasLayer = true
					break
				}
			}
			if !hasLayer {
				ms.Sources = append(ms.Sources, unionSeriesSrcRef{
					Priority:  ps.Priority,
					SeriesID:  ps.ID,
					LibraryID: ps.LibraryID,
				})
			}
		}
	}

	// 2. Load existing union series for candidate CIDs via UNIQUE(library_id, cid).
	candidateCIDs := candidateUnionCIDsForKeys(expandedKeys)
	existingSeries := make(map[string]existingUnionSeries)
	existingSeriesByCID := make(map[string]existingUnionSeries)
	var existingSeriesIDs []string
	for _, chunk := range chunkStrings(candidateCIDs, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, unionLibraryID)
		for _, cid := range chunk {
			args = append(args, cid)
		}
		if err := func() error {
			esRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id,short_id,cid,name,relative_path,one_shot,one_shot_override,file_modified_at,
 books_count,latest_book_modified_at,latest_book_created_at,
 ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,
 created_at,updated_at
FROM series WHERE library_id=? AND cid IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer esRows.Close()
			for esRows.Next() {
				var es existingUnionSeries
				if err := esRows.Scan(
					&es.ID, &es.ShortID, &es.CID, &es.Name, &es.RelativePath, &es.OneShot, &es.OneShotOverride, &es.FileModifiedAt,
					&es.BooksCount, &es.LatestBookModifiedAt, &es.LatestBookCreatedAt,
					&es.IngestBatchAt, &es.LatestBookContentUpdatedAt, &es.SortModifiedAt, &es.SortCreatedAt,
					&es.CreatedAt, &es.UpdatedAt,
				); err != nil {
					return err
				}
				if _, dup := existingSeries[es.ID]; !dup {
					existingSeries[es.ID] = es
					existingSeriesByCID[es.CID] = es
					existingSeriesIDs = append(existingSeriesIDs, es.ID)
				}
			}
			return esRows.Err()
		}(); err != nil {
			return UnionScopedRefreshResult{}, err
		}
	}

	disambiguateUnionSeriesIDs(seriesMap, existingSeriesByCID)

	// 3. Load physical member books (by series_id IN) and existing union books (by series_id IN).
	existingBooks := make(map[string]existingUnionBook)
	existingBooksByFileID := make(map[string]existingUnionBook)
	var existingBookIDs []string
	physForceImages := make(map[string]struct{})

	loadBooksForSeries := func(seriesIDs []string, isUnion bool) error {
		for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			if err := func() error {
				bRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,epub_mode_override,
 created_at,content_updated_at,sort_created_at,sort_modified_at
FROM books WHERE series_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer bRows.Close()
				for bRows.Next() {
					var (
						bid, bShortID, sid, lid, fid, pcid, name, pick, sha1, epubMode string
						bCreatedAt, bContentUpd, bSortCre, bSortMod                    string
						size                                                           int64
						fcre, fmod                                                     sql.NullString
						numSort                                                        float64
					)
					if err := bRows.Scan(
						&bid, &bShortID, &sid, &lid, &fid, &pcid, &name, &size, &pick, &sha1,
						&fcre, &fmod, &numSort, &epubMode,
						&bCreatedAt, &bContentUpd, &bSortCre, &bSortMod,
					); err != nil {
						return err
					}
					if epubMode != EPUBModeForceImages {
						epubMode = ""
					}
					if isUnion {
						eb := existingUnionBook{
							ID: bid, ShortID: bShortID, SeriesID: sid, FileID: fid, ParentCID: pcid, Name: name,
							Size: size, PickCode: pick, SHA1: sha1, FileCreatedAt: fcre, FileModifiedAt: fmod,
							NumberSort: numSort, EPUBModeOverride: epubMode,
							CreatedAt: bCreatedAt, ContentUpdatedAt: bContentUpd, SortCreatedAt: bSortCre, SortModifiedAt: bSortMod,
						}
						existingBooks[bid] = eb
						existingBooksByFileID[fid] = eb
						existingBookIDs = append(existingBookIDs, bid)
						continue
					}
					sKey, ok := physSeriesKey[sid]
					if !ok {
						continue
					}
					if epubMode == EPUBModeForceImages {
						physForceImages[bid] = struct{}{}
					}
					ms := seriesMap[sKey]
					prio := physicalPriorities[lid]
					bKey := sKey + "\x00" + name
					if ms.OneShot {
						bKey = sKey
					}
					srcCreated := NormalizeStoredBatchMillis(bCreatedAt, batchTime)
					srcContentUpd := NormalizeStoredBatchMillis(firstNonEmpty(bContentUpd, bCreatedAt), batchTime)
					srcSortCre := bSortCre
					if srcSortCre == "" {
						srcSortCre = BuildBookSortCreatedAt(srcCreated, nullStrVal(fcre), nullStrVal(fmod), batchTime)
					}
					srcSortMod := bSortMod
					if srcSortMod == "" {
						srcSortMod = BuildBookSortModifiedAt(srcContentUpd, nullStrVal(fmod), batchTime)
					}
					mb, exists := ms.BooksByKey[bKey]
					if !exists {
						mb = &unionMergedBook{
							FileID:           bKey,
							Name:             name,
							Size:             size,
							PickCode:         pick,
							SHA1:             sha1,
							FileCreatedAt:    fcre,
							FileModifiedAt:   fmod,
							EPUBModeOverride: epubMode,
							CreatedAt:        srcCreated,
							ContentUpdatedAt: srcContentUpd,
							SortCreatedAt:    srcSortCre,
							SortModifiedAt:   srcSortMod,
							WinPriority:      prio,
						}
						ms.BooksByKey[bKey] = mb
					} else {
						if epubMode == EPUBModeForceImages {
							mb.EPUBModeOverride = EPUBModeForceImages
						}
						if prio < mb.WinPriority {
							mb.Name = name
							mb.Size = size
							mb.PickCode = pick
							mb.SHA1 = sha1
							mb.FileCreatedAt = fcre
							mb.FileModifiedAt = fmod
							mb.CreatedAt = srcCreated
							mb.ContentUpdatedAt = srcContentUpd
							mb.SortCreatedAt = srcSortCre
							mb.SortModifiedAt = srcSortMod
							mb.WinPriority = prio
						}
					}
					hasLayer := false
					for _, existingSrc := range mb.Sources {
						if existingSrc.Priority == prio {
							hasLayer = true
							break
						}
					}
					if !hasLayer {
						mb.Sources = append(mb.Sources, unionBookSrcRef{
							Priority:  prio,
							BookID:    bid,
							LibraryID: lid,
							Size:      size,
						})
					}
				}
				return bRows.Err()
			}(); err != nil {
				return err
			}
		}
		return nil
	}

	if err := loadBooksForSeries(physSeriesIDs, false); err != nil {
		return UnionScopedRefreshResult{}, err
	}
	if err := loadBooksForSeries(existingSeriesIDs, true); err != nil {
		return UnionScopedRefreshResult{}, err
	}

	// Anchor union books by natural key FileID, sort naturally per series, and drop empty series.
	mergedList := make([]*unionMergedSeries, 0, len(seriesMap))
	totalMergedBooks := 0
	for _, ms := range seriesMap {
		if len(ms.BooksByKey) == 0 {
			continue
		}
		books := make([]*unionMergedBook, 0, len(ms.BooksByKey))
		for _, mb := range ms.BooksByKey {
			if len(mb.Sources) > 1 {
				slices.SortFunc(mb.Sources, func(a, b unionBookSrcRef) int { return a.Priority - b.Priority })
			}
			books = append(books, mb)
		}
		slices.SortFunc(books, func(a, b *unionMergedBook) int {
			if natsort.Less(a.Name, b.Name) {
				return -1
			}
			if natsort.Less(b.Name, a.Name) {
				return 1
			}
			return strings.Compare(a.FileID, b.FileID)
		})
		for idx, mb := range books {
			if oldB, ok := existingBooksByFileID[mb.FileID]; ok {
				mb.ID = oldB.ID
				mb.ShortID = oldB.ShortID
			} else {
				tsid := id.NewTSID()
				mb.ID = tsid
				mb.ShortID = tsid
			}
			mb.NumberSort = float64(idx + 1)
		}
		ms.Books = books
		ms.BooksByKey = nil
		totalMergedBooks += len(books)
		mergedList = append(mergedList, ms)
	}
	existingBooksByFileID = nil
	clear(existingSeriesByCID)
	slices.SortFunc(mergedList, func(a, b *unionMergedSeries) int { return strings.Compare(a.ID, b.ID) })
	stats.SeriesCount = len(mergedList)
	stats.BooksCount = totalMergedBooks

	// 4. Load existing union_series_sources & union_book_sources strictly by PK IN (...).
	existingSeriesSrc := make(map[string][]unionSeriesSrcRef, len(existingSeriesIDs))
	for _, chunk := range chunkStrings(existingSeriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			ssRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT union_series_id,priority,source_series_id,source_library_id
FROM union_series_sources WHERE union_series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer ssRows.Close()
			for ssRows.Next() {
				var uid string
				var ref unionSeriesSrcRef
				if err := ssRows.Scan(&uid, &ref.Priority, &ref.SeriesID, &ref.LibraryID); err != nil {
					return err
				}
				existingSeriesSrc[uid] = append(existingSeriesSrc[uid], ref)
			}
			return ssRows.Err()
		}(); err != nil {
			return UnionScopedRefreshResult{}, err
		}
	}

	existingBookSrc := make(map[string][]unionBookSrcRef, len(existingBookIDs))
	for _, chunk := range chunkStrings(existingBookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			bsRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT union_book_id,priority,source_book_id,source_library_id,source_size
FROM union_book_sources WHERE union_book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer bsRows.Close()
			for bsRows.Next() {
				var uid string
				var ref unionBookSrcRef
				if err := bsRows.Scan(&uid, &ref.Priority, &ref.BookID, &ref.LibraryID, &ref.Size); err != nil {
					return err
				}
				existingBookSrc[uid] = append(existingBookSrc[uid], ref)
			}
			return bsRows.Err()
		}(); err != nil {
			return UnionScopedRefreshResult{}, err
		}
	}
	for _, sources := range existingBookSrc {
		slices.SortFunc(sources, func(a, b unionBookSrcRef) int { return a.Priority - b.Priority })
	}

	// 5. Diff desired vs existing in memory (identical to union.go).
	now := FormatBatchMillis(batchTime)
	desiredSeriesIDs := make(map[string]struct{}, len(mergedList))
	desiredBookIDs := make(map[string]struct{}, totalMergedBooks)
	affectedSeriesIDs := make([]string, 0, len(mergedList))
	affectedBookIDs := make([]string, 0, totalMergedBooks)
	for _, ms := range mergedList {
		desiredSeriesIDs[ms.ID] = struct{}{}
		affectedSeriesIDs = append(affectedSeriesIDs, ms.ID)
		for _, mb := range ms.Books {
			desiredBookIDs[mb.ID] = struct{}{}
			affectedBookIDs = append(affectedBookIDs, mb.ID)
		}
	}
	slices.Sort(affectedSeriesIDs)
	slices.Sort(affectedBookIDs)

	var bookIDsToDelete []string
	var seriesIDsToDelete []string
	seriesWithBookChange := make(map[string]bool)
	for bid, eb := range existingBooks {
		if _, ok := desiredBookIDs[bid]; !ok {
			bookIDsToDelete = append(bookIDsToDelete, bid)
			if _, sKeep := desiredSeriesIDs[eb.SeriesID]; sKeep {
				seriesWithBookChange[eb.SeriesID] = true
			}
		}
	}
	for sid := range existingSeries {
		if _, ok := desiredSeriesIDs[sid]; !ok {
			seriesIDsToDelete = append(seriesIDsToDelete, sid)
		}
	}
	slices.Sort(bookIDsToDelete)
	slices.Sort(seriesIDsToDelete)
	stats.RemovedStaleBooks = len(bookIDsToDelete)
	stats.RemovedStaleSeries = len(seriesIDsToDelete)

	var (
		seriesChanges        []unionSeriesChange
		bookChanges          []unionBookChange
		newSeriesChanges     []unionSeriesChange
		winningSrcChangedIDs []string
	)
	newSeriesBooks := make(map[string][]unionBookChange)

	for _, ms := range mergedList {
		_, seriesExists := existingSeries[ms.ID]
		for _, mb := range ms.Books {
			oldB, bExists := existingBooks[mb.ID]
			if bExists && oldB.EPUBModeOverride == EPUBModeForceImages {
				mb.EPUBModeOverride = EPUBModeForceImages
			}
			if mb.EPUBModeOverride != EPUBModeForceImages {
				mb.EPUBModeOverride = ""
			}
			epubModeChanged := bExists && oldB.EPUBModeOverride != mb.EPUBModeOverride
			var syncForceSources []string
			if mb.EPUBModeOverride == EPUBModeForceImages {
				for _, src := range mb.Sources {
					if _, hasForce := physForceImages[src.BookID]; !hasForce {
						syncForceSources = append(syncForceSources, src.BookID)
					}
				}
			}
			change := unionBookChange{
				unionBookRow:       unionBookRow{SeriesID: ms.ID, ParentCID: ms.CID, Book: mb},
				insert:             !bExists,
				epubModeChanged:    epubModeChanged,
				syncForceSourceIDs: syncForceSources,
			}
			if bExists {
				change.update = oldB.SeriesID != ms.ID || oldB.FileID != mb.FileID || oldB.ParentCID != ms.CID ||
					oldB.Name != mb.Name || oldB.Size != mb.Size || oldB.PickCode != mb.PickCode ||
					oldB.SHA1 != mb.SHA1 || !nullStrEqual(oldB.FileCreatedAt, mb.FileCreatedAt) ||
					!nullStrEqual(oldB.FileModifiedAt, mb.FileModifiedAt) || oldB.NumberSort != mb.NumberSort ||
					oldB.CreatedAt != mb.CreatedAt || oldB.ContentUpdatedAt != mb.ContentUpdatedAt ||
					oldB.SortCreatedAt != mb.SortCreatedAt || oldB.SortModifiedAt != mb.SortModifiedAt ||
					epubModeChanged
			}
			oldBSrc := existingBookSrc[mb.ID]
			change.replaceSources = !unionBookSourcesEqual(oldBSrc, mb.Sources)
			change.archiveChanged = len(oldBSrc) > 0 && !sameUnionArchive(oldB, oldBSrc, mb)
			if change.insert || change.update {
				seriesWithBookChange[ms.ID] = true
				if bExists && oldB.SeriesID != ms.ID {
					seriesWithBookChange[oldB.SeriesID] = true
				}
			}
			if change.archiveChanged {
				winningSrcChangedIDs = append(winningSrcChangedIDs, mb.ID)
			}
			if change.insert || change.update || change.replaceSources || change.archiveChanged || len(change.syncForceSourceIDs) > 0 {
				if change.insert && !seriesExists {
					newSeriesBooks[ms.ID] = append(newSeriesBooks[ms.ID], change)
				} else {
					bookChanges = append(bookChanges, change)
				}
			}
		}
	}

	for _, ms := range mergedList {
		oldS, sExists := existingSeries[ms.ID]
		change := unionSeriesChange{series: ms, insert: !sExists}
		if !sExists {
			computeUnionSeriesRollup(ms, batchTime, now, now)
		} else {
			ms.OneShotOverride = ms.OneShotOverride || oldS.OneShotOverride
			computeUnionSeriesRollup(ms, batchTime, oldS.CreatedAt, oldS.UpdatedAt)
			change.update = oldS.CID != ms.CID || oldS.Name != ms.Name || oldS.RelativePath != ms.RelativePath ||
				oldS.OneShot != ms.OneShot || oldS.OneShotOverride != ms.OneShotOverride || !nullStrEqual(oldS.FileModifiedAt, ms.FileModifiedAt) ||
				oldS.BooksCount != ms.BooksCount || !nullStrEqual(oldS.LatestBookModifiedAt, ms.LatestBookModifiedAt) ||
				!nullStrEqual(oldS.LatestBookCreatedAt, ms.LatestBookCreatedAt) ||
				oldS.IngestBatchAt != ms.IngestBatchAt || oldS.LatestBookContentUpdatedAt != ms.LatestBookContentUpdatedAt ||
				oldS.SortModifiedAt != ms.SortModifiedAt || oldS.SortCreatedAt != ms.SortCreatedAt ||
				seriesWithBookChange[ms.ID]
			if change.update {
				computeUnionSeriesRollup(ms, batchTime, oldS.CreatedAt, now)
			}
		}
		oldSSrc := existingSeriesSrc[ms.ID]
		change.replaceSources = !unionSeriesSourcesEqual(oldSSrc, ms.Sources)
		if change.insert {
			newSeriesChanges = append(newSeriesChanges, change)
		} else if change.update || change.replaceSources {
			seriesChanges = append(seriesChanges, change)
		}
	}

	sortBookChanges := func(a, b unionBookChange) int { return strings.Compare(a.Book.ID, b.Book.ID) }
	slices.SortFunc(bookChanges, sortBookChanges)
	bundleBooks := func(changes []unionSeriesChange) []unionBookChange {
		var books []unionBookChange
		for _, change := range changes {
			books = append(books, newSeriesBooks[change.series.ID]...)
		}
		slices.SortFunc(books, sortBookChanges)
		return books
	}

	var bookMoves []unionBookMove
	var seriesMoves []unionSeriesMove
	var regroupLineage map[unionSeriesMove]struct{}
	if len(bookIDsToDelete) > 0 || len(seriesIDsToDelete) > 0 {
		bookMoves, seriesMoves, regroupLineage = findUnionRegroupMoves(mergedList, existingBooks, existingBookSrc, desiredBookIDs, desiredSeriesIDs)
	}

	hasPendingCatalogWrites := len(newSeriesChanges)+len(seriesChanges)+len(bookChanges)+len(bookIDsToDelete)+len(seriesIDsToDelete) > 0
	if !hasPendingCatalogWrites && len(affectedSeriesIDs) == 0 && len(affectedBookIDs) == 0 {
		return UnionScopedRefreshResult{Stats: stats}, nil
	}

	var (
		coverRefs         []string
		catalogMutated    bool
		zipCopiedTotal    int
		inheritedBookMeta int
	)

	err = RetryOnBusyDefault(ctx, func() error {
		coverRefs = nil
		catalogMutated = false
		zipCopiedTotal = 0
		inheritedBookMeta = 0
		stats.InheritedMetadata = 0
		stats.InheritedProgress = 0
		stats.MigratedCollections = 0
		stats.MigratedReadLists = 0

		return s.WithTx(ctx, func(tx *sql.Tx) error {
			bulkEnabled := false
			enableBulk := func() error {
				if bulkEnabled {
					return nil
				}
				if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
					return err
				}
				bulkEnabled = true
				return nil
			}
			progressMutated := false

			if hasPendingCatalogWrites {
				if err := enableBulk(); err != nil {
					return err
				}
				catalogMutated = true
				if err := writeUnionSeriesChanges(ctx, tx, unionLibraryID, newSeriesChanges); err != nil {
					return err
				}
				if _, err := writeUnionBookChanges(ctx, tx, unionLibraryID, now, bundleBooks(newSeriesChanges), false); err != nil {
					return err
				}
				if err := writeUnionSeriesChanges(ctx, tx, unionLibraryID, seriesChanges); err != nil {
					return err
				}
				progChanged, err := writeUnionBookChanges(ctx, tx, unionLibraryID, now, bookChanges, false)
				if err != nil {
					return err
				}
				progressMutated = progressMutated || progChanged
				if len(bookMoves) > 0 {
					if err := moveUnionRegroupState(ctx, tx, bookMoves, seriesMoves); err != nil {
						return err
					}
					progressMutated = true
				}
				if len(regroupLineage) > 0 {
					inherited, nsfwUpd, err := inheritUnionMetadataScopedTx(ctx, tx, unionLibraryID, now, affectedSeriesIDs, enableBulk)
					if err != nil {
						return err
					}
					stats.InheritedMetadata += inherited
					catalogMutated = catalogMutated || inherited > 0 || nsfwUpd > 0
					if err := propagateUnionRegroupNSFW(ctx, tx, regroupLineage); err != nil {
						return err
					}
				}
				refs, err := s.deleteUnionCatalogRows(ctx, tx, bookIDsToDelete, seriesIDsToDelete)
				if err != nil {
					return err
				}
				coverRefs = append(coverRefs, refs...)
			}

			// Phase 5: PK-driven series_metadata inheritance & NSFW propagation.
			if len(regroupLineage) == 0 && len(affectedSeriesIDs) > 0 {
				inherited, nsfwUpd, err := inheritUnionMetadataScopedTx(ctx, tx, unionLibraryID, now, affectedSeriesIDs, enableBulk)
				if err != nil {
					return err
				}
				stats.InheritedMetadata += inherited
				catalogMutated = catalogMutated || inherited > 0 || nsfwUpd > 0
			}

			// Phase 5b: PK-driven sparse source bindings & cover candidates inheritance.
			coversInherited, err := inheritUnionBindingsAndCoversScopedTx(ctx, tx, affectedSeriesIDs, affectedBookIDs, enableBulk)
			if err != nil {
				return err
			}
			if coversInherited > 0 {
				catalogMutated = true
			}

			// Phase 6: PK-driven reading progress & page progress inheritance (tombstone-safe).
			inheritedProg, pageProgUpdated, err := inheritUnionProgressScopedTx(ctx, tx, affectedBookIDs, enableBulk)
			if err != nil {
				return err
			}
			stats.InheritedProgress = inheritedProg
			if inheritedProg > 0 || pageProgUpdated > 0 {
				progressMutated = true
			}

			// Phase 7: PK-driven zip_indexes inheritance (ub.id IN + source INDEXED BY idx_zip_indexes_summary).
			zipCopied, err := syncUnionZipIndexesScopedTx(ctx, tx, affectedBookIDs, enableBulk)
			if err != nil {
				return err
			}
			zipCopiedTotal = zipCopied
			if zipCopied > 0 {
				progressMutated = true
			}

			// Phase 8: PK-driven book_metadata inheritance from dirty queue scoped to affectedBookIDs.
			if len(affectedBookIDs) > 0 {
				if err := seedScopedUnionBookMetadataDirtyTx(ctx, tx, unionLibraryID, affectedBookIDs); err != nil {
					return err
				}
				winningSet := make(map[string]bool, len(winningSrcChangedIDs))
				for _, bid := range winningSrcChangedIDs {
					winningSet[bid] = true
				}
				for chunk := range slices.Chunk(affectedBookIDs, unionPhase2ChunkSize) {
					var chunkWinning []string
					for _, bid := range chunk {
						if winningSet[bid] {
							chunkWinning = append(chunkWinning, bid)
						}
					}
					updated, visibleChanged, err := inheritUnionBookMetadataTx(ctx, tx, unionLibraryID, now, chunkWinning, chunk, enableBulk)
					if err != nil {
						return err
					}
					inheritedBookMeta += updated
					if visibleChanged {
						catalogMutated = true
					}
				}
			}

			// Phase 9: PK-driven collection & readlist migration for affected series/books.
			migCol, migRL, err := migrateCollectionsAndReadListsScopedTx(ctx, tx, affectedSeriesIDs, affectedBookIDs)
			if err != nil {
				return err
			}
			stats.MigratedCollections = migCol
			stats.MigratedReadLists = migRL

			modeChanged, err := syncUnionOneShotRule(ctx, tx, unionLib)
			if err != nil {
				return err
			}
			catalogMutated = catalogMutated || modeChanged

			if catalogMutated || progressMutated {
				if _, err := tx.ExecContext(ctx, `
UPDATE libraries
SET last_scan_status='success',last_scan_completed_at=?,last_scan_error='',updated_at=?
WHERE id=?`, now, now, unionLibraryID); err != nil {
					return err
				}
			}

			if bulkEnabled {
				if _, err := tx.ExecContext(ctx, `
UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+?,progress=progress+? WHERE id=1`,
					boolInt(catalogMutated), boolInt(progressMutated)); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if err != nil {
		return UnionScopedRefreshResult{}, err
	}

	if catalogMutated || zipCopiedTotal > 0 {
		s.invalidateArchiveIndexStats()
	}
	if cleanup := s.importedCoverCleanup(); cleanup != nil && len(coverRefs) > 0 {
		cleanup(ctx, coverRefs)
	}
	if inheritedBookMeta > 0 || catalogMutated {
		s.NotifyBookSearchDirty()
	}

	return UnionScopedRefreshResult{
		Stats:             stats,
		AffectedSeriesIDs: affectedSeriesIDs,
	}, nil
}

func (s *Store) lookupExistingUnionSeriesIDs(ctx context.Context, unionLibraryID string, cids []string) ([]string, error) {
	if len(cids) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{})
	for _, chunk := range chunkStrings(cids, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, unionLibraryID)
		for _, cid := range chunk {
			args = append(args, cid)
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id FROM series WHERE library_id=? AND cid IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sid string
				if err := rows.Scan(&sid); err != nil {
					return err
				}
				seen[sid] = struct{}{}
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return mapKeysSorted(seen), nil
}

// Phase 5 (PK-driven): inherit series_metadata & conservative NSFW propagation for affected union_series_ids.
func inheritUnionMetadataScopedTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID, now string,
	seriesIDs []string,
	enableBulk func() error,
) (int, int, error) {
	if len(seriesIDs) == 0 {
		return 0, 0, nil
	}
	var totalPicked, totalNSFW int64

	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		idArgs := make([]any, len(chunk))
		for i, sid := range chunk {
			idArgs[i] = sid
		}

		// 1. Propagate NSFW from any backing physical series or volume to unlocked union series_metadata.
		const nsfwWhereTail = `WHERE series_id IN (?...) AND nsfw_lock=0 AND is_nsfw=0 AND (
  EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_metadata ssm ON ssm.series_id=uss.source_series_id
    WHERE uss.union_series_id=series_metadata.series_id AND ssm.is_nsfw=1
  ) OR EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN books b ON b.series_id=uss.source_series_id
    JOIN book_metadata bm ON bm.book_id=b.id
    WHERE uss.union_series_id=series_metadata.series_id AND bm.bgm_is_nsfw=1
  )
)`
		var hasNSFWUpdate int
		if err := tx.QueryRowContext(ctx, ExpandInPlaceholders(`SELECT EXISTS(SELECT 1 FROM series_metadata `+nsfwWhereTail+`)`, len(chunk)), idArgs...).Scan(&hasNSFWUpdate); err != nil {
			return int(totalPicked), int(totalNSFW), err
		}
		if hasNSFWUpdate != 0 {
			if err := enableBulk(); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			nsfwArgs := make([]any, 0, 1+len(chunk))
			nsfwArgs = append(nsfwArgs, now)
			nsfwArgs = append(nsfwArgs, idArgs...)
			resNSFW, err := tx.ExecContext(ctx, ExpandInPlaceholders(`UPDATE series_metadata SET is_nsfw=1, updated_at=? `+nsfwWhereTail, len(chunk)), nsfwArgs...)
			if err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			if n, _ := resNSFW.RowsAffected(); n > 0 {
				totalNSFW += n
			}
		}

		// 2. Check if any union series in this chunk lacks series_metadata.
		var hasMissing int
		if err := tx.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT EXISTS(
  SELECT 1 FROM series us
  LEFT JOIN series_metadata um ON um.series_id=us.id
  WHERE us.id IN (?...) AND um.series_id IS NULL
)`, len(chunk)), idArgs...).Scan(&hasMissing); err != nil {
			return int(totalPicked), int(totalNSFW), err
		}
		if hasMissing == 0 {
			continue
		}

		if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE IF NOT EXISTS _fk115_union_meta_pick (
  union_series_id TEXT PRIMARY KEY,
  source_series_id TEXT NOT NULL
)`); err != nil {
			return int(totalPicked), int(totalNSFW), err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM temp._fk115_union_meta_pick`); err != nil {
			return int(totalPicked), int(totalNSFW), err
		}
		resPick, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT INTO temp._fk115_union_meta_pick(union_series_id, source_series_id)
SELECT union_series_id, source_series_id FROM (
  SELECT uss.union_series_id, uss.source_series_id,
         ROW_NUMBER() OVER (
           PARTITION BY uss.union_series_id
           ORDER BY CASE
             WHEN sm.scrape_status='matched' THEN 0
             WHEN sm.ext_source_id<>'' AND sm.ext_entry_id<>'' THEN 0
             WHEN sm.title_lock=1 OR sm.summary_lock=1 THEN 1
             WHEN sm.scrape_status='ambiguous' THEN 2
             WHEN sm.title<>'' OR sm.summary<>'' THEN 3
             ELSE 4
           END ASC,
           uss.priority ASC
         ) AS rn
  FROM series us
  JOIN union_series_sources uss ON uss.union_series_id=us.id
  JOIN series_metadata sm ON sm.series_id=uss.source_series_id
  LEFT JOIN series_metadata um ON um.series_id=us.id
  WHERE us.id IN (?...) AND um.series_id IS NULL
) WHERE rn=1`, len(chunk)), idArgs...)
		if err != nil {
			return int(totalPicked), int(totalNSFW), err
		}
		picked, _ := resPick.RowsAffected()
		if picked > 0 {
			if err := enableBulk(); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(
 series_id,bgm_subject_id,ext_source_id,ext_entry_id,ext_cover_url,ext_cover_path,match_origin,
 scrape_status,scrape_confidence,scrape_synced_at,scrape_candidates_json,
 cover_source,bgm_cover_url,bgm_cover_path,bgm_score,bgm_rank,
 status,status_lock,title,title_lock,title_sort,title_sort_lock,
 summary,summary_lock,reading_direction,reading_direction_lock,
 publisher,publisher_lock,age_rating,age_rating_lock,
 language,language_lock,total_book_count,total_book_count_lock,total_episode_count,
 release_date,release_date_lock,genres_json,genres_lock,
 tags_json,tags_lock,authors_json,authors_lock,
 alternate_titles_json,alternate_titles_lock,links_json,links_lock,
 sharing_labels_json,sharing_labels_lock,is_nsfw,nsfw_lock,updated_at,reading_direction_inferred,title_source_projection
)
SELECT
 p.union_series_id,sm.bgm_subject_id,sm.ext_source_id,sm.ext_entry_id,sm.ext_cover_url,sm.ext_cover_path,sm.match_origin,
 sm.scrape_status,sm.scrape_confidence,sm.scrape_synced_at,sm.scrape_candidates_json,
 sm.cover_source,sm.bgm_cover_url,sm.bgm_cover_path,sm.bgm_score,sm.bgm_rank,
 sm.status,sm.status_lock,sm.title,sm.title_lock,sm.title_sort,sm.title_sort_lock,
 sm.summary,sm.summary_lock,sm.reading_direction,sm.reading_direction_lock,
 sm.publisher,sm.publisher_lock,sm.age_rating,sm.age_rating_lock,
 sm.language,sm.language_lock,sm.total_book_count,sm.total_book_count_lock,sm.total_episode_count,
 sm.release_date,sm.release_date_lock,sm.genres_json,sm.genres_lock,
 sm.tags_json,sm.tags_lock,sm.authors_json,sm.authors_lock,
 sm.alternate_titles_json,sm.alternate_titles_lock,sm.links_json,sm.links_lock,
 sm.sharing_labels_json,sm.sharing_labels_lock,
 CASE WHEN EXISTS (
   SELECT 1 FROM union_series_sources uss
   JOIN series_metadata ssm ON ssm.series_id=uss.source_series_id
   WHERE uss.union_series_id=p.union_series_id AND ssm.is_nsfw=1
 ) OR EXISTS (
   SELECT 1 FROM union_series_sources uss
   JOIN books b ON b.series_id=uss.source_series_id
   JOIN book_metadata bm ON bm.book_id=b.id
   WHERE uss.union_series_id=p.union_series_id AND bm.bgm_is_nsfw=1
 ) THEN 1 ELSE sm.is_nsfw END,
 sm.nsfw_lock,?,sm.reading_direction_inferred,sm.title_source_projection
FROM temp._fk115_union_meta_pick p
JOIN series_metadata sm ON sm.series_id=p.source_series_id
ORDER BY p.union_series_id`, now); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_genres(series_id,genre)
SELECT p.union_series_id,g.genre
FROM temp._fk115_union_meta_pick p
JOIN series_genres g ON g.series_id=p.source_series_id
ORDER BY p.union_series_id`); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_tags(series_id,tag)
SELECT p.union_series_id,t.tag
FROM temp._fk115_union_meta_pick p
JOIN series_tags t ON t.series_id=p.source_series_id
ORDER BY p.union_series_id`); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_authors(series_id,name,role)
SELECT p.union_series_id,a.name,a.role
FROM temp._fk115_union_meta_pick p
JOIN series_authors a ON a.series_id=p.source_series_id
ORDER BY p.union_series_id`); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			_, _ = tx.ExecContext(ctx, `DELETE FROM temp._fk115_union_meta_pick`)
			totalPicked += picked
		}

		// 3. Fallback NSFW stub if a physical volume has bgm_is_nsfw=1 but no series_metadata exists yet.
		const stubFromTail = `FROM series us
JOIN union_series_sources uss ON uss.union_series_id=us.id
JOIN books b ON b.series_id=uss.source_series_id
JOIN book_metadata bm ON bm.book_id=b.id
LEFT JOIN series_metadata um ON um.series_id=us.id
WHERE us.id IN (?...) AND bm.bgm_is_nsfw=1 AND um.series_id IS NULL`
		var hasNSFWStub int
		if err := tx.QueryRowContext(ctx, ExpandInPlaceholders(`SELECT EXISTS(SELECT 1 `+stubFromTail+`)`, len(chunk)), idArgs...).Scan(&hasNSFWStub); err != nil {
			return int(totalPicked), int(totalNSFW), err
		}
		if hasNSFWStub != 0 {
			if err := enableBulk(); err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			stubArgs := make([]any, 0, 1+len(chunk))
			stubArgs = append(stubArgs, now)
			stubArgs = append(stubArgs, idArgs...)
			resStubs, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT OR IGNORE INTO series_metadata(series_id, is_nsfw, updated_at)
SELECT DISTINCT us.id, 1, ? `+stubFromTail, len(chunk)), stubArgs...)
			if err != nil {
				return int(totalPicked), int(totalNSFW), err
			}
			if n, _ := resStubs.RowsAffected(); n > 0 {
				totalNSFW += n
			}
		}
	}
	_ = unionLibraryID
	return int(totalPicked), int(totalNSFW), nil
}

// Phase 5b (PK-driven): inherit sparse source bindings & cover candidates for affected IDs.
func queryScopedUnionSeriesSourceBindings(ctx context.Context, q catalogQuerier, seriesIDs []string) ([]SeriesSourceBinding, error) {
	if len(seriesIDs) == 0 {
		return nil, nil
	}
	var out []SeriesSourceBinding
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT union_series_id, source_id, entry_id, match_origin, confidence, source_generation, updated_at
FROM (
  SELECT uss.union_series_id, b.source_id, b.entry_id, b.match_origin, b.confidence, b.source_generation, b.updated_at,
         ROW_NUMBER() OVER (PARTITION BY uss.union_series_id, b.source_id ORDER BY uss.priority ASC) AS rn
  FROM union_series_sources uss
  JOIN series_source_bindings b ON b.series_id=uss.source_series_id
  LEFT JOIN series_source_bindings existing ON existing.series_id=uss.union_series_id AND existing.source_id=b.source_id
  WHERE uss.union_series_id IN (?...) AND existing.series_id IS NULL
) WHERE rn=1
ORDER BY union_series_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				item, err := scanSeriesSourceBinding(rows)
				if err != nil {
					return err
				}
				out = append(out, item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func queryScopedUnionSeriesCoverCandidates(ctx context.Context, q catalogQuerier, seriesIDs []string) ([]SeriesCoverCandidate, error) {
	if len(seriesIDs) == 0 {
		return nil, nil
	}
	var out []SeriesCoverCandidate
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT union_series_id, source_id, entry_id, cover_kind, cover_ref, is_nsfw, nsfw_known, rank_order, source_generation, updated_at
FROM (
  SELECT uss.union_series_id, c.source_id, c.entry_id, c.cover_kind, c.cover_ref, c.is_nsfw, c.nsfw_known, c.rank_order, c.source_generation, c.updated_at,
         ROW_NUMBER() OVER (PARTITION BY uss.union_series_id, c.source_id ORDER BY uss.priority ASC) AS rn
  FROM union_series_sources uss
  JOIN series_cover_candidates c ON c.series_id=uss.source_series_id
  LEFT JOIN series_cover_candidates existing ON existing.series_id=uss.union_series_id AND existing.source_id=c.source_id
  WHERE uss.union_series_id IN (?...) AND existing.series_id IS NULL
) WHERE rn=1
ORDER BY union_series_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				item, err := scanSeriesCoverCandidate(rows)
				if err != nil {
					return err
				}
				out = append(out, item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func queryScopedUnionBookSourceBindings(ctx context.Context, q catalogQuerier, bookIDs []string) ([]BookSourceBinding, error) {
	if len(bookIDs) == 0 {
		return nil, nil
	}
	var out []BookSourceBinding
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT union_book_id, source_id, series_entry_id, entry_id, match_origin, confidence, source_generation, updated_at
FROM (
  SELECT ubs.union_book_id, b.source_id, b.series_entry_id, b.entry_id, b.match_origin, b.confidence, b.source_generation, b.updated_at,
         ROW_NUMBER() OVER (PARTITION BY ubs.union_book_id, b.source_id ORDER BY ubs.priority ASC) AS rn
  FROM union_book_sources ubs
  JOIN book_source_bindings b ON b.book_id=ubs.source_book_id
  LEFT JOIN book_source_bindings existing ON existing.book_id=ubs.union_book_id AND existing.source_id=b.source_id
  WHERE ubs.union_book_id IN (?...) AND existing.book_id IS NULL
) WHERE rn=1
ORDER BY union_book_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				item, err := scanBookSourceBinding(rows)
				if err != nil {
					return err
				}
				out = append(out, item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func queryScopedUnionBookCoverCandidates(ctx context.Context, q catalogQuerier, bookIDs []string) ([]BookCoverCandidate, error) {
	if len(bookIDs) == 0 {
		return nil, nil
	}
	var out []BookCoverCandidate
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT union_book_id, source_id, series_entry_id, entry_id, cover_kind, cover_ref, is_nsfw, nsfw_known, rank_order, source_generation, updated_at
FROM (
  SELECT ubs.union_book_id, c.source_id, c.series_entry_id, c.entry_id, c.cover_kind, c.cover_ref, c.is_nsfw, c.nsfw_known, c.rank_order, c.source_generation, c.updated_at,
         ROW_NUMBER() OVER (PARTITION BY ubs.union_book_id, c.source_id ORDER BY ubs.priority ASC) AS rn
  FROM union_book_sources ubs
  JOIN book_cover_candidates c ON c.book_id=ubs.source_book_id
  LEFT JOIN book_cover_candidates existing ON existing.book_id=ubs.union_book_id AND existing.source_id=c.source_id
  WHERE ubs.union_book_id IN (?...) AND existing.book_id IS NULL
) WHERE rn=1
ORDER BY union_book_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				item, err := scanBookCoverCandidate(rows)
				if err != nil {
					return err
				}
				out = append(out, item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func inheritUnionBindingsAndCoversScopedTx(
	ctx context.Context,
	tx *sql.Tx,
	seriesIDs, bookIDs []string,
	enableBulk func() error,
) (int, error) {
	sBindings, err := queryScopedUnionSeriesSourceBindings(ctx, tx, seriesIDs)
	if err != nil {
		return 0, err
	}
	sCovers, err := queryScopedUnionSeriesCoverCandidates(ctx, tx, seriesIDs)
	if err != nil {
		return 0, err
	}
	bBindings, err := queryScopedUnionBookSourceBindings(ctx, tx, bookIDs)
	if err != nil {
		return 0, err
	}
	bCovers, err := queryScopedUnionBookCoverCandidates(ctx, tx, bookIDs)
	if err != nil {
		return 0, err
	}
	if len(sBindings)+len(sCovers)+len(bBindings)+len(bCovers) == 0 {
		return 0, nil
	}
	if len(sCovers)+len(bCovers) > 0 {
		if err := enableBulk(); err != nil {
			return 0, err
		}
	}
	if err := insertUnionSeriesSourceBindingsTx(ctx, tx, sBindings); err != nil {
		return 0, err
	}
	if err := insertUnionSeriesCoverCandidatesTx(ctx, tx, sCovers); err != nil {
		return 0, err
	}
	if err := insertUnionBookSourceBindingsTx(ctx, tx, bBindings); err != nil {
		return 0, err
	}
	if err := insertUnionBookCoverCandidatesTx(ctx, tx, bCovers); err != nil {
		return 0, err
	}
	return len(sCovers) + len(bCovers), nil
}

// Phase 6 (PK-driven): inherit reading progress & page progress with atomic tombstone checks.
func distinctProgressUserIDs(ctx context.Context, q catalogQuerier, table string) ([]string, error) {
	var users []string
	cursor := ""
	for i := 0; i < 1000; i++ {
		var uid string
		var err error
		if i == 0 {
			err = q.QueryRowContext(ctx, "SELECT user_id FROM "+table+" ORDER BY user_id ASC LIMIT 1").Scan(&uid)
		} else {
			err = q.QueryRowContext(ctx, "SELECT user_id FROM "+table+" WHERE user_id>? ORDER BY user_id ASC LIMIT 1", cursor).Scan(&uid)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return users, nil
		}
		if err != nil {
			return nil, err
		}
		users = append(users, uid)
		cursor = uid
	}
	return users, nil
}

func queryScopedUnionReadProgress(ctx context.Context, q catalogQuerier, bookIDs []string) ([]unionReadProgressRow, error) {
	if len(bookIDs) == 0 {
		return nil, nil
	}
	users, err := distinctProgressUserIDs(ctx, q, "book_read_progress")
	if err != nil || len(users) == 0 {
		return nil, err
	}
	var chosen []unionReadProgressRow
	seen := make(map[string]bool)
	for _, uid := range users {
		for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
			args := make([]any, 0, 1+len(chunk))
			args = append(args, uid)
			for _, bid := range chunk {
				args = append(args, bid)
			}
			if err := func() error {
				rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT sp.user_id, ub.id, ub.series_id, sp.completed, sp.page, sp.read_date, sp.completed_at, sp.updated_at
FROM books ub
JOIN union_book_sources ubs ON ubs.union_book_id=ub.id
JOIN book_read_progress sp ON sp.user_id=? AND sp.book_id=ubs.source_book_id
LEFT JOIN book_read_progress up ON up.user_id=sp.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=sp.user_id AND ut.book_id=ub.id
LEFT JOIN book_read_progress_tombstones st ON st.user_id=sp.user_id AND st.book_id=sp.book_id
WHERE ub.id IN (?...)
  AND (up.book_id IS NULL OR rtrim(sp.updated_at,'Z') > rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(ut.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
  AND (st.book_id IS NULL OR rtrim(st.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
ORDER BY ub.id ASC, rtrim(sp.updated_at,'Z') DESC, sp.completed DESC, ubs.priority ASC`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var r unionReadProgressRow
					if err := rows.Scan(&r.userID, &r.bookID, &r.seriesID, &r.completed, &r.page, &r.readDate, &r.completedAt, &r.updatedAt); err != nil {
						return err
					}
					key := r.userID + "\x00" + r.bookID
					if !seen[key] {
						seen[key] = true
						chosen = append(chosen, r)
					}
				}
				return rows.Err()
			}(); err != nil {
				return nil, err
			}
		}
	}
	return chosen, nil
}

func queryScopedUnionPageProgress(ctx context.Context, q catalogQuerier, bookIDs []string) ([]unionPageProgressRow, error) {
	if len(bookIDs) == 0 {
		return nil, nil
	}
	users, err := distinctProgressUserIDs(ctx, q, "book_page_progress")
	if err != nil || len(users) == 0 {
		return nil, err
	}
	var chosen []unionPageProgressRow
	seen := make(map[string]bool)
	for _, uid := range users {
		for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
			args := make([]any, 0, 1+len(chunk))
			args = append(args, uid)
			for _, bid := range chunk {
				args = append(args, bid)
			}
			if err := func() error {
				rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT sp.user_id, ub.id, ub.series_id, sp.last_loaded_page, sp.max_loaded_page, sp.page_count, sp.updated_at
FROM books ub
JOIN union_book_sources ubs ON ubs.union_book_id=ub.id
JOIN book_page_progress sp ON sp.user_id=? AND sp.book_id=ubs.source_book_id
LEFT JOIN book_page_progress up ON up.user_id=sp.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=sp.user_id AND ut.book_id=ub.id
LEFT JOIN book_read_progress_tombstones st ON st.user_id=sp.user_id AND st.book_id=sp.book_id
WHERE ub.id IN (?...)
  AND (up.book_id IS NULL OR rtrim(sp.updated_at,'Z') > rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(ut.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
  AND (st.book_id IS NULL OR rtrim(st.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
ORDER BY ub.id ASC, rtrim(sp.updated_at,'Z') DESC, ubs.priority ASC`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var r unionPageProgressRow
					if err := rows.Scan(&r.userID, &r.bookID, &r.seriesID, &r.lastLoaded, &r.maxLoaded, &r.pageCount, &r.updatedAt); err != nil {
						return err
					}
					key := r.userID + "\x00" + r.bookID
					if !seen[key] {
						seen[key] = true
						chosen = append(chosen, r)
					}
				}
				return rows.Err()
			}(); err != nil {
				return nil, err
			}
		}
	}
	return chosen, nil
}

func queryScopedUnionReadProgressTombstones(ctx context.Context, q catalogQuerier, bookIDs []string) ([]unionProgressTombstoneRow, error) {
	if len(bookIDs) == 0 {
		return nil, nil
	}
	users, err := distinctProgressUserIDs(ctx, q, "book_read_progress_tombstones")
	if err != nil || len(users) == 0 {
		return nil, err
	}
	var chosen []unionProgressTombstoneRow
	seen := make(map[string]bool)
	for _, uid := range users {
		for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
			args := make([]any, 0, 1+len(chunk))
			args = append(args, uid)
			for _, bid := range chunk {
				args = append(args, bid)
			}
			if err := func() error {
				rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT st.user_id, ub.id, ub.series_id, st.deleted_at
FROM books ub
JOIN union_book_sources ubs ON ubs.union_book_id=ub.id
JOIN book_read_progress_tombstones st ON st.user_id=? AND st.book_id=ubs.source_book_id
LEFT JOIN book_read_progress up ON up.user_id=st.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=st.user_id AND ut.book_id=ub.id
WHERE ub.id IN (?...)
  AND (up.book_id IS NULL OR rtrim(st.deleted_at,'Z') >= rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(st.deleted_at,'Z') > rtrim(ut.deleted_at,'Z'))
ORDER BY ub.id ASC, rtrim(st.deleted_at,'Z') DESC`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var r unionProgressTombstoneRow
					if err := rows.Scan(&r.userID, &r.bookID, &r.seriesID, &r.deletedAt); err != nil {
						return err
					}
					key := r.userID + "\x00" + r.bookID
					if !seen[key] {
						seen[key] = true
						chosen = append(chosen, r)
					}
				}
				return rows.Err()
			}(); err != nil {
				return nil, err
			}
		}
	}
	return chosen, nil
}

func inheritUnionProgressScopedTx(
	ctx context.Context,
	tx *sql.Tx,
	bookIDs []string,
	enableBulk func() error,
) (int, int, error) {
	tombChosen, err := queryScopedUnionReadProgressTombstones(ctx, tx, bookIDs)
	if err != nil {
		return 0, 0, err
	}
	if len(tombChosen) > 0 {
		if err := enableBulk(); err != nil {
			return 0, 0, err
		}
		if err := writeUnionProgressTombstonesTx(ctx, tx, tombChosen); err != nil {
			return 0, 0, err
		}
	}
	chosen, err := queryScopedUnionReadProgress(ctx, tx, bookIDs)
	if err != nil {
		return 0, 0, err
	}
	pageChosen, err := queryScopedUnionPageProgress(ctx, tx, bookIDs)
	if err != nil {
		return 0, 0, err
	}
	if len(chosen) > 0 {
		if err := enableBulk(); err != nil {
			return 0, 0, err
		}
		if err := writeUnionReadProgressTx(ctx, tx, chosen); err != nil {
			return 0, 0, err
		}
	}
	if len(pageChosen) > 0 {
		if err := writeUnionPageProgressTx(ctx, tx, pageChosen); err != nil {
			return 0, 0, err
		}
	}
	return len(chosen) + len(tombChosen), len(pageChosen), nil
}

// Phase 7 (PK-driven): sync zip_indexes strictly via ub.id IN (...) on target and
// INDEXED BY idx_zip_indexes_summary on zip_indexes.
func queryScopedUnionZipIndexesSQL(placeholders string) string {
	return `
SELECT ub.id, ub.file_id, ub.name, ub.size, ub.sha1, ub.file_modified_at,
       ubs.source_book_id, z.page_count, z.index_duration_ns, z.created_at, z.updated_at
FROM books ub
LEFT JOIN zip_indexes uz INDEXED BY idx_zip_indexes_summary ON uz.book_id=ub.id
CROSS JOIN union_book_sources ubs ON ubs.union_book_id=ub.id AND ubs.source_size=ub.size
CROSS JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=ubs.source_book_id
WHERE ub.id IN ` + placeholders + ` AND uz.book_id IS NULL
ORDER BY ub.id ASC, ubs.priority ASC`
}

func queryScopedUnionZipIndexesToSync(ctx context.Context, q catalogQuerier, bookIDs []string) ([]unionZipSyncRow, error) {
	if len(bookIDs) == 0 {
		return nil, nil
	}
	var toCopy []unionZipSyncRow
	seen := make(map[string]struct{})
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, queryScopedUnionZipIndexesSQL(Placeholders(len(chunk))), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r unionZipSyncRow
				if err := rows.Scan(
					&r.bookID, &r.fileID, &r.name, &r.size, &r.sha1, &r.fileModifiedAt,
					&r.sourceBookID, &r.pageCount, &r.durationNS, &r.createdAt, &r.updatedAt,
				); err != nil {
					return err
				}
				if _, dup := seen[r.bookID]; dup {
					continue
				}
				seen[r.bookID] = struct{}{}
				// EPUB index/layout records are strictly bound to their physical replica;
				// never copy across EPUB replicas by size alone.
				if IsEPUBFileName(r.name) {
					continue
				}
				toCopy = append(toCopy, r)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return toCopy, nil
}

func syncUnionZipIndexesScopedTx(
	ctx context.Context,
	tx *sql.Tx,
	bookIDs []string,
	enableBulk func() error,
) (int, error) {
	toCopy, err := queryScopedUnionZipIndexesToSync(ctx, tx, bookIDs)
	if err != nil || len(toCopy) == 0 {
		return 0, err
	}
	if err := enableBulk(); err != nil {
		return 0, err
	}
	if err := insertUnionZipIndexesTx(ctx, tx, toCopy); err != nil {
		return 0, err
	}
	return len(toCopy), nil
}

func seedScopedUnionBookMetadataDirtyTx(ctx context.Context, tx *sql.Tx, unionLibraryID string, bookIDs []string) error {
	var initialized int
	if err := tx.QueryRowContext(ctx, `SELECT union_book_metadata_initialized FROM libraries WHERE id=?`, unionLibraryID).Scan(&initialized); err != nil {
		return err
	}
	if initialized != 0 || len(bookIDs) == 0 {
		return nil
	}
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		raw, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO union_book_metadata_dirty(library_id,book_id)
SELECT ?, ubs.union_book_id
FROM union_book_sources ubs
JOIN book_metadata sbm ON sbm.book_id=ubs.source_book_id
WHERE ubs.union_book_id IN (SELECT value FROM json_each(?))`, unionLibraryID, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

// Phase 9 (PK-driven): migrate collections & readlists referencing affected member series/books.
func migrateCollectionsAndReadListsScopedTx(ctx context.Context, tx *sql.Tx, seriesIDs, bookIDs []string) (int, int, error) {
	var migCol, migRL int64
	if len(seriesIDs) > 0 {
		affectedColSet := make(map[string]struct{})
		var affectedCols []string
		for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			chunkHasAffected, err := func() (bool, error) {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT DISTINCT cs.collection_id
FROM union_series_sources uss
JOIN collection_series cs ON cs.series_id=uss.source_series_id
WHERE uss.union_series_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return false, err
				}
				defer rows.Close()
				affected := false
				for rows.Next() {
					var colID string
					if err := rows.Scan(&colID); err != nil {
						return false, err
					}
					affected = true
					if _, seen := affectedColSet[colID]; !seen {
						affectedColSet[colID] = struct{}{}
						affectedCols = append(affectedCols, colID)
					}
				}
				return affected, rows.Err()
			}()
			if err != nil {
				return 0, 0, err
			}
			if !chunkHasAffected {
				continue
			}

			resIns, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT INTO collection_series(collection_id,series_id,position)
SELECT cs.collection_id, uss.union_series_id, MIN(cs.position)
FROM union_series_sources uss
JOIN collection_series cs ON cs.series_id=uss.source_series_id
WHERE uss.union_series_id IN (?...)
GROUP BY cs.collection_id, uss.union_series_id
ON CONFLICT(collection_id,series_id) DO UPDATE SET
  position=excluded.position
WHERE excluded.position < collection_series.position`, len(chunk)), args...)
			if err != nil {
				return 0, 0, err
			}
			n, _ := resIns.RowsAffected()
			migCol += n
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
DELETE FROM collection_series
WHERE series_id IN (
  SELECT source_series_id FROM union_series_sources WHERE union_series_id IN (?...)
)`, len(chunk)), args...); err != nil {
				return int(migCol), 0, err
			}
		}
		if err := compactCollectionPositionsTx(ctx, tx, affectedCols); err != nil {
			return int(migCol), 0, err
		}
	}

	if len(bookIDs) > 0 {
		affectedRLSet := make(map[string]struct{})
		var affectedRLs []string
		for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			chunkHasAffected, err := func() (bool, error) {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT DISTINCT rb.readlist_id
FROM union_book_sources ubs
JOIN readlist_books rb ON rb.book_id=ubs.source_book_id
WHERE ubs.union_book_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return false, err
				}
				defer rows.Close()
				affected := false
				for rows.Next() {
					var rlID string
					if err := rows.Scan(&rlID); err != nil {
						return false, err
					}
					affected = true
					if _, seen := affectedRLSet[rlID]; !seen {
						affectedRLSet[rlID] = struct{}{}
						affectedRLs = append(affectedRLs, rlID)
					}
				}
				return affected, rows.Err()
			}()
			if err != nil {
				return int(migCol), 0, err
			}
			if !chunkHasAffected {
				continue
			}

			resIns, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT INTO readlist_books(readlist_id,book_id,position)
SELECT rb.readlist_id, ubs.union_book_id, MIN(rb.position)
FROM union_book_sources ubs
JOIN readlist_books rb ON rb.book_id=ubs.source_book_id
WHERE ubs.union_book_id IN (?...)
GROUP BY rb.readlist_id, ubs.union_book_id
ON CONFLICT(readlist_id,book_id) DO UPDATE SET
  position=excluded.position
WHERE excluded.position < readlist_books.position`, len(chunk)), args...)
			if err != nil {
				return int(migCol), 0, err
			}
			n, _ := resIns.RowsAffected()
			migRL += n
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
DELETE FROM readlist_books
WHERE book_id IN (
  SELECT source_book_id FROM union_book_sources WHERE union_book_id IN (?...)
)`, len(chunk)), args...); err != nil {
				return int(migCol), int(migRL), err
			}
		}
		if err := compactReadListPositionsTx(ctx, tx, affectedRLs); err != nil {
			return int(migCol), int(migRL), err
		}

		var hasDismissed int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_device_dismissed_items WHERE item_type='comic')`).Scan(&hasDismissed); err != nil {
			return int(migCol), int(migRL), err
		}
		if hasDismissed != 0 {
			for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, bid := range chunk {
					args[i] = bid
				}
				resIns, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
SELECT dm.device_id,'comic',ubs.union_book_id,MAX(dm.dismissed_at)
FROM union_book_sources ubs
JOIN kobo_device_dismissed_items dm ON dm.item_type='comic' AND dm.item_id=ubs.source_book_id
WHERE ubs.union_book_id IN (?...)
GROUP BY dm.device_id, ubs.union_book_id
ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
  dismissed_at=CASE WHEN excluded.dismissed_at > kobo_device_dismissed_items.dismissed_at
                    THEN excluded.dismissed_at ELSE kobo_device_dismissed_items.dismissed_at END`, len(chunk)), args...)
				if err != nil {
					return int(migCol), int(migRL), err
				}
				n, _ := resIns.RowsAffected()
				needDismissedDelete := n > 0
				if !needDismissedDelete {
					var hasSource int
					if err := tx.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT EXISTS(
  SELECT 1 FROM union_book_sources ubs
  JOIN kobo_device_dismissed_items dm ON dm.item_type='comic' AND dm.item_id=ubs.source_book_id
  WHERE ubs.union_book_id IN (?...)
)`, len(chunk)), args...).Scan(&hasSource); err != nil {
						return int(migCol), int(migRL), err
					}
					needDismissedDelete = hasSource != 0
				}
				if needDismissedDelete {
					if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
DELETE FROM kobo_device_dismissed_items
WHERE item_type='comic' AND item_id IN (
  SELECT source_book_id FROM union_book_sources WHERE union_book_id IN (?...)
)`, len(chunk)), args...); err != nil {
						return int(migCol), int(migRL), err
					}
				}
			}
		}
	}

	return int(migCol), int(migRL), nil
}
