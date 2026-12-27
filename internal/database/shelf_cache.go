package database

import (
	"container/list"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"
)

type shelfRevision struct {
	catalog, progress int64
	bulk              bool
}

type shelfCacheEntry struct {
	revision shelfRevision
	value    any
}

const (
	shelfCacheMaxItems   = 256
	maxPinnedItems       = 64
	groupedShelfMaxBytes = 32 << 20
	groupedShelfMaxItems = 32
)

func hasPinnedTaxonomyPrefix(key, base string) bool {
	if !strings.HasPrefix(key, base) {
		return false
	}
	if len(key) == len(base) {
		return true
	}
	next := key[len(base)]
	return next == '|' || next == ':'
}

// Pin catalog summary and taxonomy dropdown keys (both global and normalized library subsets,
// still partitioned by VisibilityCacheKey) so ordinary shelf page churn cannot evict them. INVARIANT(§1.3)
func isPinnedShelfCacheKey(key string) bool {
	return key == "library-counts" ||
		strings.HasPrefix(key, "counts|") ||
		strings.HasPrefix(key, "scrape-summary|") ||
		strings.HasPrefix(key, "nsfw-series-count|") ||
		hasPinnedTaxonomyPrefix(key, "taxonomy:tag") ||
		hasPinnedTaxonomyPrefix(key, "taxonomy:book_tag") ||
		hasPinnedTaxonomyPrefix(key, "taxonomy:genre") ||
		hasPinnedTaxonomyPrefix(key, "taxonomy:publisher") ||
		hasPinnedTaxonomyPrefix(key, "taxonomy:authors") ||
		strings.HasPrefix(key, "taxonomy:bookshelf_tags|") ||
		strings.HasPrefix(key, "taxonomy:bookshelf_genres|")
}

type groupedShelfEntry struct {
	key      string
	revision shelfRevision
	ids      []string
	bytes    int64
}

// groupedShelfCache is protected by storeShelfState.mu. Callers treat IDs as immutable.
type groupedShelfCache struct {
	items map[string]*list.Element
	order list.List
	bytes int64
}

func (c *groupedShelfCache) get(key string, revision shelfRevision) ([]string, bool) {
	if element := c.items[key]; element != nil {
		entry := element.Value.(groupedShelfEntry)
		if entry.revision == revision {
			c.order.MoveToFront(element)
			return entry.ids, true
		}
	}
	return nil, false
}

func (c *groupedShelfCache) remove(element *list.Element) {
	entry := c.order.Remove(element).(groupedShelfEntry)
	delete(c.items, entry.key)
	c.bytes -= entry.bytes
}

func (c *groupedShelfCache) put(key string, revision shelfRevision, ids []string) {
	entry := groupedShelfEntry{key: key, revision: revision, ids: ids}
	entry.bytes = int64(unsafe.Sizeof(entry)+unsafe.Sizeof(list.Element{})+unsafe.Sizeof(key)+unsafe.Sizeof((*list.Element)(nil))) +
		int64(len(key)) + int64(cap(ids))*int64(unsafe.Sizeof(""))
	for _, id := range ids {
		entry.bytes += int64(len(id))
	}
	if entry.bytes > groupedShelfMaxBytes {
		return
	}
	if old := c.items[key]; old != nil {
		if old.Value.(groupedShelfEntry).revision.catalog > revision.catalog {
			return
		}
		c.remove(old)
	}
	if c.order.Len() >= groupedShelfMaxItems || c.bytes+entry.bytes > groupedShelfMaxBytes {
		for elem := c.order.Back(); elem != nil; {
			prev := elem.Prev()
			if elem.Value.(groupedShelfEntry).revision.catalog != revision.catalog {
				c.remove(elem)
			}
			elem = prev
		}
	}
	for c.order.Len() >= groupedShelfMaxItems || c.bytes+entry.bytes > groupedShelfMaxBytes {
		c.remove(c.order.Back())
	}
	if c.items == nil {
		c.items = make(map[string]*list.Element)
	}
	c.items[key] = c.order.PushFront(entry)
	c.bytes += entry.bytes
}

type shelfFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	val     any
	err     error
}

type storeShelfState struct {
	mu        sync.Mutex
	items     map[string]shelfCacheEntry
	itemSeq   map[string]uint64
	pinned    map[string]shelfCacheEntry
	pinnedSeq map[string]uint64
	seq       uint64
	grouped   groupedShelfCache
	flights   map[string]*shelfFlight
}

func ensureShelfRevisionTable(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS shelf_revision (
  id INTEGER PRIMARY KEY CHECK(id=1),
  catalog INTEGER NOT NULL,
  progress INTEGER NOT NULL,
  bulk_mode INTEGER NOT NULL DEFAULT 0
);`); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "shelf_revision", "bulk_mode", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := db.Exec(`
INSERT OR IGNORE INTO shelf_revision(id,catalog,progress,bulk_mode) VALUES(1,0,0,0);
UPDATE shelf_revision SET bulk_mode=0 WHERE id=1;`); err != nil {
		return err
	}
	return nil
}

func normalizeTriggerSQL(s string) string {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), ";"))
	return strings.Join(strings.Fields(s), " ")
}

// createShelfRevisions compares full sqlite_master SQL to self-heal drifted triggers via DROP+CREATE. INVARIANT(§1.4)
func createShelfRevisions(db *sql.DB) error {
	if err := ensureShelfRevisionTable(db); err != nil {
		return err
	}
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	// Drop legacy per-user preference triggers now isolated via VisibilityCacheKey.
	for _, deprecated := range []string{
		"fk115_shelf_users_show_nsfw_update",
		"fk115_shelf_settings_insert",
		"fk115_shelf_settings_update",
		"fk115_shelf_settings_delete",
	} {
		if _, err := tx.Exec("DROP TRIGGER IF EXISTS " + deprecated); err != nil {
			return err
		}
	}

	// Narrowed UPDATE column whitelists exclude short_id and seen_scan_id (and internal
	// book layout/size/updated_at columns) so backfills never bump catalog revision. INVARIANT(§1.2)
	targets := []struct {
		table, revision, update, condition string
	}{
		{"libraries", "catalog", " OF " + shelfLibraryColumns, ""},
		{"union_layers", "catalog", "", ""},
		{"series", "catalog", " OF " + shelfSeriesColumns, ""},
		{"books", "catalog", " OF " + shelfBookUpdateTriggerColumns, ""},
		{"book_metadata", "catalog", "", ""},
		{"series_metadata", "catalog", "", ""},
		{"series_tags", "catalog", "", ""},
		{"series_genres", "catalog", "", ""},
		{"series_authors", "catalog", "", ""},
		{"book_read_progress", "progress", "", ""},
		{"book_read_progress_tombstones", "progress", "", ""},
		{"zip_indexes", "progress", " OF page_count", ""},
	}
	for _, t := range targets {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			trigName := fmt.Sprintf("fk115_shelf_%s_%s", t.table, strings.ToLower(op))
			suffix := ""
			if op == "UPDATE" {
				suffix = t.update
			}
			cond := " WHEN (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0"
			if t.condition != "" {
				record := "NEW"
				if op == "DELETE" {
					record = "OLD"
				}
				cond += fmt.Sprintf(" AND %s.key='%s'", record, t.condition)
			}
			projectionCondition := shelfProjectionCondition(t.table, op)
			//nolint:gosec // G201: trigger DDL constructed strictly from hardcoded schema table/column descriptors
			createSQL := fmt.Sprintf(
				"CREATE TRIGGER %s AFTER %s%s ON %s%s BEGIN UPDATE shelf_revision SET %s=%s+1 WHERE id=1; END",
				trigName, op, suffix, t.table, cond+projectionCondition, t.revision, t.revision,
			)
			var definition string
			err := tx.QueryRow("SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?", trigName).Scan(&definition)
			if err == nil {
				if normalizeTriggerSQL(definition) == normalizeTriggerSQL(createSQL) {
					continue
				}
				if _, err := tx.Exec("DROP TRIGGER IF EXISTS " + trigName); err != nil {
					return err
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if _, err := tx.Exec(createSQL); err != nil {
				return err
			}
		}
	}
	return mtx.Commit()
}

const shelfLibraryColumns = "enabled,name,provider_type,one_shot,cover_policy"
const shelfSeriesColumns = "library_id,cid,name,relative_path,one_shot,one_shot_override," +
	"file_modified_at,books_count,latest_book_modified_at,latest_book_created_at," +
	"ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,created_at,updated_at"

// SQLite forbids virtual generated columns (effective_number_sort) in AFTER UPDATE OF lists,
// so track its inputs (number_sort, number_sort_override) in OF while comparing effective_number_sort in WHEN.
const shelfBookUpdateTriggerColumns = "series_id,library_id,file_id,parent_cid,name,pick_code,sha1," +
	"file_created_at,file_modified_at,number_sort,number_sort_override,content_updated_at,sort_created_at,sort_modified_at,created_at"
const shelfBookProjectionColumns = "series_id,library_id,file_id,parent_cid,name,pick_code,sha1," +
	"file_created_at,file_modified_at,effective_number_sort,content_updated_at,sort_created_at,sort_modified_at,created_at"

const shelfSeriesMetadataColumns = "bgm_subject_id,ext_source_id,ext_entry_id,ext_cover_url," +
	"scrape_status,scrape_confidence,cover_source,bgm_cover_url,bgm_score,bgm_rank,status,status_lock," +
	"title,title_lock,title_sort,title_sort_lock,summary,summary_lock,reading_direction,reading_direction_lock," +
	"publisher,publisher_lock,age_rating,age_rating_lock,language,language_lock,total_book_count,total_book_count_lock," +
	"release_date,release_date_lock,genres_json,genres_lock,tags_json,tags_lock,authors_json,authors_lock," +
	"alternate_titles_json,alternate_titles_lock,links_json,links_lock,sharing_labels_json,sharing_labels_lock,is_nsfw,nsfw_lock"
const shelfBookMetadataColumns = "title,number,authors_json,tags_json,bgm_is_nsfw,explicit_empty"
const shelfBookMetadataDefaults = "('','','[]','[]',0,0)"

func shelfProjectionCondition(table, op string) string {
	switch table {
	case "libraries":
		if op == "UPDATE" {
			return " AND " + metadataTupleDiff("OLD", "NEW", shelfLibraryColumns)
		}
	case "series":
		if op == "UPDATE" {
			return " AND " + metadataTupleDiff("OLD", "NEW", shelfSeriesColumns)
		}
	case "books":
		if op == "UPDATE" {
			return " AND " + metadataTupleDiff("OLD", "NEW", shelfBookProjectionColumns)
		}
	case "series_metadata":
		if op == "UPDATE" {
			return " AND " + metadataTupleDiff("OLD", "NEW", shelfSeriesMetadataColumns)
		}
	case "book_metadata":
		if op == "UPDATE" {
			return " AND " + metadataTupleDiff("OLD", "NEW", shelfBookMetadataColumns)
		}
		row := "NEW"
		if op == "DELETE" {
			row = "OLD"
		}
		return " AND (" + row + "." + strings.ReplaceAll(shelfBookMetadataColumns, ",", ","+row+".") +
			") IS NOT " + shelfBookMetadataDefaults
	}
	return ""
}

func (s *Store) shelfRevision(ctx context.Context, includesProgress bool) (shelfRevision, error) {
	var r shelfRevision
	err := s.db.QueryRowContext(ctx, "SELECT catalog,progress,bulk_mode<>0 FROM shelf_revision WHERE id=1").
		Scan(&r.catalog, &r.progress, &r.bulk)
	if !includesProgress {
		r.progress = 0
	}
	return r, err
}

// Result storage is bounded and process-local. Revisions are written in the
// same transaction as data, including writes by scanner and Agent endpoints.
func shelfCached[T any](ctx context.Context, s *Store, key string, progress bool, fn func(context.Context) (T, error)) (T, error) {
	visKey := s.VisibilityCacheKey(ctx)
	if progress {
		key = key + "|u=" + UserIDFromContext(ctx) + "|v=" + visKey
	} else {
		key = key + "|v=" + visKey
	}
	return shelfCachedByKey(ctx, s, key, progress, fn)
}

func shelfCachedByKey[T any](ctx context.Context, s *Store, key string, progress bool, fn func(context.Context) (T, error)) (T, error) {
	return loadShelfCached(ctx, s, key, progress, fn, func(rev shelfRevision) (T, bool) {
		if val, ok := s.shelf.getItem(key, rev); ok {
			return val.(T), true
		}
		var zero T
		return zero, false
	}, func(rev shelfRevision, val T) {
		s.shelf.putItem(key, rev, val)
	})
}

// The caller holds the shelf cache lock.
func (c *storeShelfState) clear() {
	clear(c.items)
	clear(c.itemSeq)
	clear(c.pinned)
	clear(c.pinnedSeq)
	c.grouped = groupedShelfCache{}
}

// The caller holds the shelf cache lock.
func (c *storeShelfState) getItem(key string, rev shelfRevision) (any, bool) {
	if isPinnedShelfCacheKey(key) {
		if hit, ok := c.pinned[key]; ok && hit.revision == rev {
			if c.pinnedSeq == nil {
				c.pinnedSeq = make(map[string]uint64)
			}
			c.seq++
			c.pinnedSeq[key] = c.seq
			return hit.value, true
		}
		return nil, false
	}
	if hit, ok := c.items[key]; ok && hit.revision == rev {
		if c.itemSeq == nil {
			c.itemSeq = make(map[string]uint64)
		}
		c.seq++
		c.itemSeq[key] = c.seq
		return hit.value, true
	}
	return nil, false
}

// The caller holds the shelf cache lock.
func (c *storeShelfState) putItem(key string, rev shelfRevision, value any) {
	if isPinnedShelfCacheKey(key) {
		if c.pinned == nil {
			c.pinned = make(map[string]shelfCacheEntry)
		}
		if c.pinnedSeq == nil {
			c.pinnedSeq = make(map[string]uint64)
		}
		for k, entry := range c.pinned {
			if entry.revision.catalog != rev.catalog {
				delete(c.pinned, k)
				delete(c.pinnedSeq, k)
			}
		}
		if _, exists := c.pinned[key]; !exists && len(c.pinned) >= maxPinnedItems {
			var oldestKey string
			var oldestSeq uint64
			first := true
			for k := range c.pinned {
				seq := c.pinnedSeq[k]
				if first || seq < oldestSeq || (seq == oldestSeq && k < oldestKey) {
					oldestKey, oldestSeq, first = k, seq, false
				}
			}
			if !first {
				delete(c.pinned, oldestKey)
				delete(c.pinnedSeq, oldestKey)
			}
		}
		c.seq++
		c.pinned[key] = shelfCacheEntry{rev, value}
		c.pinnedSeq[key] = c.seq
		return
	}
	if c.items == nil {
		c.items = make(map[string]shelfCacheEntry)
	}
	if c.itemSeq == nil {
		c.itemSeq = make(map[string]uint64)
	}
	if _, exists := c.items[key]; !exists && len(c.items) >= shelfCacheMaxItems {
		// Evict stale revisions first so current-revision hot cache entries survive.
		for k, entry := range c.items {
			if entry.revision.catalog != rev.catalog ||
				(rev.progress != 0 && entry.revision.progress != 0 && entry.revision.progress != rev.progress) {
				delete(c.items, k)
				delete(c.itemSeq, k)
			}
		}
		// If still full, evict a small fraction of oldest entries instead of clearing all.
		if len(c.items) >= shelfCacheMaxItems {
			type keySeq struct {
				key string
				seq uint64
			}
			all := make([]keySeq, 0, len(c.items))
			for k := range c.items {
				all = append(all, keySeq{k, c.itemSeq[k]})
			}
			slices.SortFunc(all, func(a, b keySeq) int {
				if a.seq < b.seq {
					return -1
				}
				if a.seq > b.seq {
					return 1
				}
				return strings.Compare(a.key, b.key)
			})
			evictCount := max(1, shelfCacheMaxItems/8)
			for i := 0; i < min(evictCount, len(all)); i++ {
				delete(c.items, all[i].key)
				delete(c.itemSeq, all[i].key)
			}
		}
	}
	c.seq++
	c.items[key] = shelfCacheEntry{rev, value}
	c.itemSeq[key] = c.seq
}

func loadShelfCached[T any](ctx context.Context, s *Store, key string, progress bool, fn func(context.Context) (T, error),
	get func(shelfRevision) (T, bool), put func(shelfRevision, T)) (T, error) {
	var zero T
	rev, err := s.shelfRevision(ctx, progress)
	if err != nil {
		return zero, err
	}
	if rev.bulk {
		return fn(ctx)
	}
	flightKey := fmt.Sprintf("%s/%d/%d", key, rev.catalog, rev.progress)
	s.shelf.mu.Lock()
	if val, ok := get(rev); ok {
		s.shelf.mu.Unlock()
		return val, nil
	}
	f := s.shelf.flights[flightKey]
	if f != nil {
		f.waiters++
		s.shelf.mu.Unlock()
	} else {
		calcCtx, calcCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		f = &shelfFlight{
			done:    make(chan struct{}),
			cancel:  calcCancel,
			waiters: 1,
		}
		if s.shelf.flights == nil {
			s.shelf.flights = make(map[string]*shelfFlight)
		}
		s.shelf.flights[flightKey] = f
		s.shelf.mu.Unlock()
		go func() {
			defer calcCancel()
			val, loadErr := fn(calcCtx)
			if loadErr == nil {
				if end, revErr := s.shelfRevision(calcCtx, progress); revErr == nil && rev == end {
					s.shelf.mu.Lock()
					put(rev, val)
					s.shelf.mu.Unlock()
				}
			}
			s.shelf.mu.Lock()
			f.val, f.err = val, loadErr
			if s.shelf.flights[flightKey] == f {
				delete(s.shelf.flights, flightKey)
			}
			close(f.done)
			s.shelf.mu.Unlock()
		}()
	}

	select {
	case <-ctx.Done():
		s.shelf.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			if s.shelf.flights[flightKey] == f {
				delete(s.shelf.flights, flightKey)
			}
			f.cancel()
		}
		s.shelf.mu.Unlock()
		return zero, ctx.Err()
	case <-f.done:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if f.err != nil {
			return zero, f.err
		}
		return f.val.(T), nil
	}
}

func (s *Store) cachedBookCount(ctx context.Context, libraries []string, excludeNSFW bool, oneShot *bool, count func(context.Context) (int64, error)) (int64, error) {
	libraries = slices.Sorted(slices.Values(libraries))
	key, _ := json.Marshal([]any{libraries, excludeNSFW, oneShot})
	return shelfCachedByKey(ctx, s, "books-count:"+string(key), false, count)
}

type seriesPageResult struct {
	items []Series
	total int64
}

type bookPageResult struct {
	items []Book
	total int64
}

func (s *Store) cachedLibrarySeriesCount(ctx context.Context, library, nsfwMode string, count func(context.Context) (int64, error)) (int64, error) {
	key, _ := json.Marshal([]string{s.VisibilityCacheKey(ctx), library, nsfwMode})
	return shelfCachedByKey(ctx, s, "library-series-count:"+string(key), false, count)
}

func (s *Store) cachedVisibleSeriesCount(ctx context.Context) (int64, error) {
	visibility := "|v=" + s.VisibilityCacheKey(ctx)
	key := "visible-series-count" + visibility
	countsKey := "counts" + visibility
	return loadShelfCached(ctx, s, key, false, s.queryVisibleSeriesCount, func(rev shelfRevision) (int64, bool) {
		if val, ok := s.shelf.getItem(countsKey, rev); ok {
			return val.(countsResult).series, true
		}
		if val, ok := s.shelf.getItem(key, rev); ok {
			return val.(int64), true
		}
		return 0, false
	}, func(rev shelfRevision, count int64) {
		s.shelf.putItem(key, rev, count)
	})
}

func (s *Store) groupedShelfIDs(ctx context.Context, q SeriesQuery, library string) ([]string, error) {
	if _, scoped := UserScopeFromContext(ctx); !scoped {
		ctx = WithUserScope(ctx, UserScope{IsAdmin: true, AllowNSFW: true, ShowNSFW: s.ShowNSFW(ctx)})
	}
	visibility := s.VisibilityCacheKey(ctx)
	q.NSFWMode = "exclude"
	if s.ShowNSFW(ctx) {
		q.NSFWMode = "all"
	}
	encoded, _ := json.Marshal([]string{visibility, library, q.Sort})
	key := "grouped-series:" + string(encoded)
	return loadShelfCached(ctx, s, key, false, func(ctx context.Context) ([]string, error) {
		return s.queryGroupedShelfIDs(ctx, q)
	}, func(rev shelfRevision) ([]string, bool) {
		return s.shelf.grouped.get(key, rev)
	}, func(rev shelfRevision, ids []string) {
		s.shelf.grouped.put(key, rev, ids)
	})
}

func groupedShelfSort(sort string) (string, bool) {
	sort = normalizeCatalogSort(sort)
	if sort == "" {
		return "metadata.titlesort,asc", true
	}
	field, direction, _ := strings.Cut(sort, ",")
	switch field {
	case "lastmodifieddate", "createddate", "bgmrank", "bgmscore", "metadata.titlesort":
		if direction == "" || direction == "asc" {
			return field + ",asc", true
		}
		if direction == "desc" {
			return field + ",desc", true
		}
	}
	return "", false
}

func (s *Store) groupedShelfPage(ctx context.Context, q SeriesQuery, library string) ([]Series, int64, error) {
	q = q.normalizedPage()
	revision, err := s.shelfRevision(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	if revision.bulk {
		return s.querySeriesPage(ctx, q)
	}
	ids, err := s.groupedShelfIDs(ctx, q, library)
	if err != nil {
		return nil, 0, err
	}
	start := min(q.offset(), len(ids))
	pageIDs := ids[start:min(start+q.Size, len(ids))]
	byID, err := s.SeriesByIDs(ctx, pageIDs)
	if err != nil {
		return nil, 0, err
	}
	if len(byID) != len(pageIDs) {
		return s.querySeriesPage(ctx, q)
	}
	items := make([]Series, 0, len(pageIDs))
	for _, id := range pageIDs {
		items = append(items, byID[id])
	}
	return items, int64(len(ids)), nil
}

func (s *Store) SeriesPage(ctx context.Context, q SeriesQuery) ([]Series, int64, error) {
	if q.SearchFallback != nil {
		*q.SearchFallback = SearchFallbackInfo{}
	}
	sorts := normalizeCatalogSorts(q.Sort, q.Sorts)
	if !isLegacySingleSeriesSort(sorts) {
		return s.querySeriesPageWithFallback(ctx, q)
	}
	if len(sorts) > 0 {
		q.Sort = sorts[0]
	} else {
		q.Sort = ""
	}
	q.Sorts = nil
	common := !q.IncludeHidden && strings.TrimSpace(q.NSFWMode) == "" && !q.Empty && !q.Unpaged && !q.hasSeriesFilters() && len(q.LibraryIDs) <= 1
	library := ""
	if common && len(q.LibraryIDs) == 1 {
		library = q.LibraryIDs[0]
		common = s.IsLibraryAccessible(ctx, library)
	}
	if common && q.GroupBangumi {
		if sort, ok := groupedShelfSort(q.Sort); ok {
			q.Sort = sort
			return s.groupedShelfPage(ctx, q, library)
		}
	}
	sort := q.Sort
	commonSort := sort == "" || sort == "lastmodifieddate,desc" || sort == "createddate,desc" ||
		sort == "bgmrank,asc" || sort == "metadata.titlesort,asc" || sort == "metadata.titlesort,desc"
	commonSize := q.Size >= 6 && q.Size <= 80
	if !common || q.GroupBangumi || !commonSort || q.Page != 0 || !commonSize {
		return s.querySeriesPageWithFallback(ctx, q)
	}
	key, _ := json.Marshal([]any{sort, library, q.Size})
	r, err := shelfCached(ctx, s, "series:"+string(key), false, func(ctx context.Context) (seriesPageResult, error) {
		items, total, err := s.querySeriesPage(ctx, q)
		return seriesPageResult{items, total}, err
	})
	return r.items, r.total, err
}

func (s *Store) BooksPage(ctx context.Context, q BookQuery) ([]Book, int64, error) {
	if q.SearchFallback != nil {
		*q.SearchFallback = SearchFallbackInfo{}
	}
	sorts := normalizeCatalogSorts(q.Sort, q.Sorts)
	if !isLegacySingleBookSort(sorts) {
		return s.queryBooksPageWithFallback(ctx, q)
	}
	if len(sorts) > 0 {
		q.Sort = sorts[0]
	} else {
		q.Sort = ""
	}
	q.Sorts = nil
	if !isRecentProgressQuery(q) || q.Size != 8 || q.Page != 0 || q.Unpaged || q.Filter != nil ||
		q.Search != "" || q.SeriesID != "" || len(q.LibraryIDs)+len(q.ReadListIDs)+len(q.Tags)+len(q.Authors) != 0 || q.OneShot != nil || q.Empty {
		return s.queryBooksPageWithFallback(ctx, q)
	}
	r, err := shelfCached(ctx, s, "continue-reading", true, func(ctx context.Context) (bookPageResult, error) {
		items, total, err := s.queryBooksPage(ctx, q)
		return bookPageResult{items, total}, err
	})
	return r.items, r.total, err
}

func (s *Store) warmShelfAdminVisibilityKey(ctx context.Context) string {
	if _, scoped := UserScopeFromContext(ctx); !scoped {
		if admin, err := s.UserByID(ctx, PrimaryAdminUserID); err == nil {
			return admin.Scope().VisibilityKey()
		}
	}
	return s.VisibilityCacheKey(ctx)
}

// WarmShelf is a single low-concurrency worker. A small debounce avoids
// regenerating expensive lists for every row in a scan or scrape batch.
func (s *Store) WarmShelf(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	optimize := time.NewTimer(30 * time.Second)
	defer optimize.Stop()
	var previous, warmed shelfRevision
	var prevAdminVis, warmedAdminVis string
	dirtySince := time.Now()
	started := false
	for {
		rev, err := s.shelfRevision(ctx, true)
		if err == nil {
			adminVis := s.warmShelfAdminVisibilityKey(ctx)
			if previous != rev || prevAdminVis != adminVis {
				previous = rev
				prevAdminVis = adminVis
				dirtySince = time.Now()
			}
			if !rev.bulk && (!started || ((warmed != rev || warmedAdminVis != adminVis) && time.Since(dirtySince) >= time.Second)) {
				catalog := !started || warmed.catalog != rev.catalog || warmedAdminVis != adminVis
				started, warmed, warmedAdminVis = true, rev, adminVis
				s.warmShelfQueries(ctx, catalog)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-optimize.C:
			latest, revErr := s.shelfRevision(ctx, false)
			if revErr != nil || latest.bulk || s.optimizeQueryPlanner(ctx) != nil {
				optimize.Reset(5 * time.Minute)
			} else {
				optimize.Reset(24 * time.Hour)
			}
		}
	}
}

func (s *Store) warmShelfQueries(ctx context.Context, catalog bool) {
	startRev, err := s.shelfRevision(ctx, true)
	if err != nil || startRev.bulk {
		return
	}
	stillCurrent := func(checkProgress bool) bool {
		if ctx.Err() != nil {
			return false
		}
		now, revErr := s.shelfRevision(ctx, checkProgress)
		if revErr != nil || now.bulk || now.catalog != startRev.catalog {
			return false
		}
		if checkProgress && now.progress != startRev.progress {
			return false
		}
		return true
	}

	catalogCtx := ctx
	if _, scoped := UserScopeFromContext(ctx); !scoped {
		if admin, err := s.UserByID(ctx, PrimaryAdminUserID); err == nil {
			ctx = WithUserScope(ctx, admin.Scope())
		}
	}
	if catalog && stillCurrent(false) {
		var adminCtx context.Context
		scope, scoped := UserScopeFromContext(ctx)
		if scoped && scope.IsAdmin {
			scope.HiddenLibraries = nil
			adminCtx = WithUserScope(ctx, scope)
		} else {
			adminCtx = WithUserScope(ctx, UserScope{
				IsAdmin: true, AllowNSFW: true, ShowNSFW: s.ShowNSFW(ctx),
			})
		}
		if !s.warmCatalogSummaries(adminCtx, func() bool { return stillCurrent(false) }) {
			return
		}
		if !stillCurrent(false) {
			return
		}
		_, _ = s.Libraries(adminCtx, false)
		if !stillCurrent(false) {
			return
		}
		_, _ = s.GlobalPerformance(adminCtx)
		if personal, _ := UserScopeFromContext(ctx); len(personal.HiddenLibraries) > 0 {
			if !s.warmCatalogSummaries(ctx, func() bool { return stillCurrent(false) }) {
				return
			}
		}
	}
	if stillCurrent(true) {
		_, _, _ = s.BooksPage(ctx, BookQuery{ReadStatus: []string{"IN_PROGRESS"}, Size: 8, Sort: "readProgress.readDate,desc"})
	}
	if !catalog || !stillCurrent(false) {
		return
	}
	libraries, _ := s.LibrariesBasic(catalogCtx, true)
	// Warm per-library views first, then secondary global sorts, and warm the hottest
	// global home-page sort (lastModifiedDate,desc) last so it remains at the front
	// of groupedShelfCache LRU and is never self-evicted by the 32 MiB cache budget.
	for _, library := range libraries[:min(len(libraries), 16)] {
		if !stillCurrent(false) {
			return
		}
		q := SeriesQuery{LibraryIDs: []string{library.ID}, Size: 36, Sort: "lastModifiedDate,desc", GroupBangumi: true}
		_, _, _ = s.SeriesPage(ctx, q)
		if !stillCurrent(false) {
			return
		}
		q.GroupBangumi = false
		_, _, _ = s.SeriesPage(ctx, q)
		if !stillCurrent(false) {
			return
		}
		q.Size = 35
		_, _, _ = s.SeriesPage(ctx, q)
	}
	for _, q := range []SeriesQuery{
		{Size: 36, Sort: "bgmRank,asc"},
		{Size: 35, Sort: "bgmRank,asc"},
		{Size: 12, Sort: "createdDate,desc"},
		{Size: 20, Sort: "createdDate,desc"},
		{Size: 18, Sort: "lastModifiedDate,desc"},
		{Size: 26, Sort: "lastModifiedDate,desc"},
		{Size: 35, Sort: "lastModifiedDate,desc"},
		{Size: 36, Sort: "lastModifiedDate,desc"},
	} {
		if !stillCurrent(false) {
			return
		}
		_, _, _ = s.SeriesPage(ctx, q)
		if !stillCurrent(false) {
			return
		}
		q.GroupBangumi = true
		_, _, _ = s.SeriesPage(ctx, q)
	}
	for _, fn := range []func(){
		func() { _, _ = s.Genres(ctx, nil) },
		func() { _, _ = s.Tags(ctx, nil) },
		func() { _, _ = s.BookTags(ctx, nil, "", "") },
		func() { _, _ = s.Publishers(ctx, nil) },
		func() { _, _ = s.Authors(ctx, nil, "", "") },
	} {
		if !stillCurrent(false) {
			return
		}
		fn()
	}
}

func (s *Store) warmCatalogSummaries(ctx context.Context, stillCurrent func() bool) bool {
	if !stillCurrent() {
		return false
	}
	_, _, _, _, _ = s.Counts(ctx)
	if !stillCurrent() {
		return false
	}
	_, _, _, _ = s.ScrapeSummary(ctx)
	if !stillCurrent() {
		return false
	}
	_, _ = s.NSFWSeriesCount(ctx)
	return true
}
