package database

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/providercap"
)

var duplicateAuditTempFileConnCount atomic.Int64 // observability counter for tests

// withReadOnlyTempFileConn opens an isolated ephemeral single-connection read-only SQLite
// handle configured with PRAGMA temp_store = FILE and bounded -16384 KiB cache_size so heavy
// sorts (such as 500k-book Category 2 duplicate grouping) spill to temp files instead of
// bloating the resident connection pool's MEMORY temp store, and physically releases memory
// on exit (PRAGMA shrink_memory + Close + debug.FreeOSMemory). INVARIANT(§2.5)
func (s *Store) withReadOnlyTempFileConn(ctx context.Context, fn func(conn *sql.Conn) error) error {
	if s == nil || s.db == nil {
		return errors.New("database store is not open")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if isInMemorySQLitePath(s.path) {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return fn(conn)
	}

	duplicateAuditTempFileConnCount.Add(1)
	dsn := SQLiteFileURI(s.path, fmt.Sprintf(
		"mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(%d)&_pragma=temp_store(FILE)&_pragma=cache_size(-16384)",
		heavySQLiteBusyTimeoutMS,
	))
	tempDB, err := openDatabaseSQLiteWithConfig(dsn, s.slowQueryCfg)
	if err != nil {
		return fmt.Errorf("open read-only temp-file sqlite: %w", err)
	}
	tempDB.SetMaxOpenConns(1)
	tempDB.SetMaxIdleConns(0)

	var conn *sql.Conn
	defer func() {
		if conn != nil {
			shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), heavySQLiteShrinkTimeout)
			_, _ = conn.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
			shrinkCancel()
			_ = conn.Close()
		}
		_ = tempDB.Close()
		debug.FreeOSMemory()
	}()

	conn, err = tempDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire read-only temp-file sqlite conn: %w", err)
	}
	for _, stmt := range []string{
		"PRAGMA query_only = ON",
		"PRAGMA temp_store = FILE",
		"PRAGMA cache_size = -16384",
		fmt.Sprintf("PRAGMA busy_timeout = %d", heavySQLiteBusyTimeoutMS),
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("configure read-only temp-file sqlite (%s): %w", stmt, err)
		}
	}
	return fn(conn)
}

// DuplicateExportOptions configures cross-physical-library duplicate detection.
// Virtual union libraries (provider_type = 'union') are always excluded.
type DuplicateExportOptions struct {
	LibraryIDs []string
}

// DuplicatePhysicalLibrary identifies a scanned physical library.
type DuplicatePhysicalLibrary struct {
	ID           string
	ShortID      string
	Name         string
	ProviderType string
}

// DuplicateSeriesEntry describes one physical series participating in a Category 1
// external-ID duplicate group.
type DuplicateSeriesEntry struct {
	SeriesID     string
	LibraryID    string
	LibraryName  string
	ProviderType string
	RelativePath string
	SeriesName   string
	Title        string
	BooksCount   int
	TotalBytes   int64
	BgmSubjectID int64
	ExtSourceID  string
	ExtEntryID   string
}

// DuplicateSeriesGroup groups multiple physical series sharing an external scraped ID
// (same bgm_subject_id or same (ext_source_id, ext_entry_id), merged transitively so
// overlapping matches are never emitted twice).
type DuplicateSeriesGroup struct {
	MatchKeys        []string
	TotalBytes       int64
	KeepBytes        int64
	ReclaimableBytes int64
	Series           []DuplicateSeriesEntry
}

// DuplicateBookCopy describes one physical volume copy in a Category 2 same-name+size group.
type DuplicateBookCopy struct {
	BookID       string
	SeriesID     string
	LibraryID    string
	LibraryName  string
	RelativePath string
	FileName     string
	Size         int64
	SHA1         string
}

// DuplicateBookGroup groups physical volumes with identical filename and positive byte size.
type DuplicateBookGroup struct {
	FileName         string
	Size             int64
	ReclaimableBytes int64
	Copies           []DuplicateBookCopy
}

// DuplicateAuditReport holds the two-tier cross-physical-library duplicate analysis.
type DuplicateAuditReport struct {
	GeneratedAt           time.Time
	ScannedLibraries      []DuplicatePhysicalLibrary
	SeriesGroups          []DuplicateSeriesGroup
	BookGroups            []DuplicateBookGroup
	TotalReclaimableBytes int64
}

// ListPhysicalLibraries resolves the target physical archive libraries (strictly limited to
// IsPhysicalArchiveProvider: 115, local, webdav, gdrive; excluding union and virtual remote mounts).
// When requestedIDs is empty, all physical libraries are returned. Unknown or non-physical IDs are silently ignored (fail-closed).
func (s *Store) ListPhysicalLibraries(ctx context.Context, requestedIDs []string) ([]DuplicatePhysicalLibrary, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, COALESCE(short_id, ''), name, COALESCE(provider_type, '')
FROM libraries
WHERE COALESCE(provider_type, '') IN ('', ?, ?, ?, ?)
ORDER BY name COLLATE NOCASE ASC, id ASC`, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var requested map[string]struct{}
	if len(requestedIDs) > 0 {
		requested = make(map[string]struct{}, len(requestedIDs))
		for _, raw := range requestedIDs {
			if id := strings.TrimSpace(raw); id != "" {
				requested[id] = struct{}{}
			}
		}
		if len(requested) == 0 {
			requested = nil
		}
	}

	var out []DuplicatePhysicalLibrary
	for rows.Next() {
		var lib DuplicatePhysicalLibrary
		if err := rows.Scan(&lib.ID, &lib.ShortID, &lib.Name, &lib.ProviderType); err != nil {
			return nil, err
		}
		if !providercap.Spec(lib.ProviderType).SupportsDuplicateAudit {
			continue
		}
		if requested != nil {
			if _, ok := requested[lib.ID]; !ok {
				continue
			}
		}
		out = append(out, lib)
	}
	return out, rows.Err()
}

// BuildDuplicateAuditReport computes a strictly read-only, zero-unpack duplicate manga
// audit across physical libraries (hard-filtering provider_type <> 'union').
// INVARIANT(§1.1, §5.1)
func (s *Store) BuildDuplicateAuditReport(ctx context.Context, opts DuplicateExportOptions) (DuplicateAuditReport, error) {
	report := DuplicateAuditReport{
		GeneratedAt: time.Now().UTC(),
	}

	libs, err := s.ListPhysicalLibraries(ctx, opts.LibraryIDs)
	if err != nil {
		return DuplicateAuditReport{}, err
	}
	report.ScannedLibraries = libs
	if len(libs) == 0 {
		return report, nil
	}

	filterByLibs := len(opts.LibraryIDs) > 0
	allowedLibs := make(map[string]DuplicatePhysicalLibrary, len(libs))
	allowedIDs := make([]string, 0, len(libs))
	for _, lib := range libs {
		allowedLibs[lib.ID] = lib
		allowedIDs = append(allowedIDs, lib.ID)
	}

	// Optional external source friendly name map (tiny metadata_sources table).
	extSourceNames := make(map[string]string)
	if srcRows, sErr := s.db.QueryContext(ctx, `SELECT id, name FROM metadata_sources`); sErr == nil {
		defer srcRows.Close()
		for srcRows.Next() {
			var sid, sname string
			if scanErr := srcRows.Scan(&sid, &sname); scanErr == nil && sid != "" && strings.TrimSpace(sname) != "" {
				extSourceNames[sid] = strings.TrimSpace(sname)
			}
		}
		_ = srcRows.Err()
		_ = srcRows.Close()
	}

	// --- Category 1: Same external scraped ID (bgm_subject_id or (ext_source_id, ext_entry_id)) ---
	// Merge overlapping BGM and external matches transitively via Disjoint Set Union so the same
	// set of duplicate series is never reported twice.
	type dsuNode struct {
		parent string
	}
	dsu := make(map[string]*dsuNode)
	var findRoot func(id string) string
	findRoot = func(id string) string {
		node, ok := dsu[id]
		if !ok {
			dsu[id] = &dsuNode{parent: id}
			return id
		}
		if node.parent != id {
			node.parent = findRoot(node.parent)
		}
		return node.parent
	}
	unionSeries := func(a, b string) {
		ra, rb := findRoot(a), findRoot(b)
		if ra != rb {
			if ra < rb {
				dsu[rb].parent = ra
			} else {
				dsu[ra].parent = rb
			}
		}
	}

	type rawKeyGroup struct {
		key       string
		sortOrder int // 0 = Bangumi, 1 = Ext
		bgmID     int64
		seriesIDs []string
	}
	var keyGroups []rawKeyGroup

	libClause := ""
	var libArgs []any
	if filterByLibs && len(allowedIDs) <= 400 {
		libClause = " AND s.library_id IN " + Placeholders(len(allowedIDs))
		for _, id := range allowedIDs {
			libArgs = append(libArgs, id)
		}
	}

	// 1a. Duplicate Bangumi subject IDs via idx_series_metadata_bgm_sub.
	{
		args := make([]any, 0, 8+2*len(libArgs))
		args = append(args, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
		args = append(args, libArgs...)
		args = append(args, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
		args = append(args, libArgs...)
		query := `
WITH dup_bgm AS MATERIALIZED (
  SELECT sm.bgm_subject_id
  FROM series_metadata sm
  JOIN series s ON s.id = sm.series_id
  JOIN libraries l ON l.id = s.library_id
  WHERE sm.bgm_subject_id > 0
    AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)` + libClause + `
  GROUP BY sm.bgm_subject_id
  HAVING COUNT(DISTINCT s.id) >= 2
)
SELECT sm.bgm_subject_id, s.id, s.library_id
FROM dup_bgm d
JOIN series_metadata sm ON sm.bgm_subject_id = d.bgm_subject_id
JOIN series s ON s.id = sm.series_id
JOIN libraries l ON l.id = s.library_id
WHERE sm.bgm_subject_id > 0
  AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)` + libClause + `
ORDER BY sm.bgm_subject_id ASC, s.id ASC`

		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			var curID int64
			var curSeries []string
			flushBGM := func() {
				if curID > 0 && len(curSeries) >= 2 {
					keyGroups = append(keyGroups, rawKeyGroup{
						key:       fmt.Sprintf("Bangumi #%d", curID),
						sortOrder: 0,
						bgmID:     curID,
						seriesIDs: curSeries,
					})
					for i := 1; i < len(curSeries); i++ {
						unionSeries(curSeries[0], curSeries[i])
					}
				}
			}
			for rows.Next() {
				var bgmID int64
				var sid, lid string
				if err := rows.Scan(&bgmID, &sid, &lid); err != nil {
					return err
				}
				if _, ok := allowedLibs[lid]; !ok {
					continue
				}
				if bgmID != curID {
					flushBGM()
					curID = bgmID
					curSeries = nil
				}
				curSeries = append(curSeries, sid)
			}
			flushBGM()
			return rows.Err()
		}(); err != nil {
			return DuplicateAuditReport{}, err
		}
	}

	// 1b. Duplicate external source (ext_source_id, ext_entry_id) pairs via idx_series_metadata_ext.
	{
		args := make([]any, 0, 8+2*len(libArgs))
		args = append(args, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
		args = append(args, libArgs...)
		args = append(args, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
		args = append(args, libArgs...)
		query := `
WITH dup_ext AS MATERIALIZED (
  SELECT sm.ext_source_id, sm.ext_entry_id
  FROM series_metadata sm
  JOIN series s ON s.id = sm.series_id
  JOIN libraries l ON l.id = s.library_id
  WHERE sm.ext_source_id <> ''
    AND sm.ext_entry_id <> ''
    AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)` + libClause + `
  GROUP BY sm.ext_source_id, sm.ext_entry_id
  HAVING COUNT(DISTINCT s.id) >= 2
)
SELECT sm.ext_source_id, sm.ext_entry_id, s.id, s.library_id
FROM dup_ext d
JOIN series_metadata sm ON sm.ext_source_id = d.ext_source_id AND sm.ext_entry_id = d.ext_entry_id
JOIN series s ON s.id = sm.series_id
JOIN libraries l ON l.id = s.library_id
WHERE sm.ext_source_id <> ''
  AND sm.ext_entry_id <> ''
  AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)` + libClause + `
ORDER BY sm.ext_source_id ASC, sm.ext_entry_id ASC, s.id ASC`

		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			var curSrc, curEntry string
			var curSeries []string
			flushExt := func() {
				if curEntry != "" && len(curSeries) >= 2 {
					label := formatExtMatchKey(curSrc, curEntry, extSourceNames)
					keyGroups = append(keyGroups, rawKeyGroup{
						key:       label,
						sortOrder: 1,
						seriesIDs: curSeries,
					})
					for i := 1; i < len(curSeries); i++ {
						unionSeries(curSeries[0], curSeries[i])
					}
				}
			}
			for rows.Next() {
				var srcID, entryID, sid, lid string
				if err := rows.Scan(&srcID, &entryID, &sid, &lid); err != nil {
					return err
				}
				if _, ok := allowedLibs[lid]; !ok {
					continue
				}
				if srcID != curSrc || entryID != curEntry {
					flushExt()
					curSrc, curEntry = srcID, entryID
					curSeries = nil
				}
				curSeries = append(curSeries, sid)
			}
			flushExt()
			return rows.Err()
		}(); err != nil {
			return DuplicateAuditReport{}, err
		}
	}

	// Collect connected components and fetch series metadata + exact byte totals in 400-ID chunks.
	type compAccum struct {
		seriesSet map[string]struct{}
		keySet    map[string]rawKeyGroup
	}
	comps := make(map[string]*compAccum)
	allCat1SeriesSet := make(map[string]struct{})
	for _, kg := range keyGroups {
		if len(kg.seriesIDs) < 2 {
			continue
		}
		root := findRoot(kg.seriesIDs[0])
		acc, ok := comps[root]
		if !ok {
			acc = &compAccum{
				seriesSet: make(map[string]struct{}),
				keySet:    make(map[string]rawKeyGroup),
			}
			comps[root] = acc
		}
		acc.keySet[kg.key] = kg
		for _, sid := range kg.seriesIDs {
			acc.seriesSet[sid] = struct{}{}
			allCat1SeriesSet[sid] = struct{}{}
		}
	}

	cat1GroupOfSeries := make(map[string]int, len(allCat1SeriesSet))
	cat1PrimarySeries := make(map[int]string, len(comps))

	if len(allCat1SeriesSet) > 0 {
		allSeriesIDs := make([]string, 0, len(allCat1SeriesSet))
		for sid := range allCat1SeriesSet {
			allSeriesIDs = append(allSeriesIDs, sid)
		}
		sort.Strings(allSeriesIDs)

		entryBySeries := make(map[string]DuplicateSeriesEntry, len(allSeriesIDs))
		for _, chunk := range chunkStrings(allSeriesIDs, 400) {
			args := make([]any, len(chunk))
			for i, id := range chunk {
				args[i] = id
			}

			// Load series info + metadata.
			if err := func() error {
				rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.library_id, l.name, COALESCE(l.provider_type, ''),
       COALESCE(s.relative_path, ''), s.name, COALESCE(sm.title, ''),
       COALESCE(sm.bgm_subject_id, 0), COALESCE(sm.ext_source_id, ''), COALESCE(sm.ext_entry_id, '')
FROM series s
JOIN libraries l ON l.id = s.library_id
LEFT JOIN series_metadata sm ON sm.series_id = s.id
WHERE s.id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var e DuplicateSeriesEntry
					var bgmNull sql.NullInt64
					if err := rows.Scan(
						&e.SeriesID, &e.LibraryID, &e.LibraryName, &e.ProviderType,
						&e.RelativePath, &e.SeriesName, &e.Title,
						&bgmNull, &e.ExtSourceID, &e.ExtEntryID,
					); err != nil {
						return err
					}
					if bgmNull.Valid && bgmNull.Int64 > 0 {
						e.BgmSubjectID = bgmNull.Int64
					}
					if strings.TrimSpace(e.Title) == "" {
						e.Title = e.SeriesName
					}
					if strings.TrimSpace(e.RelativePath) == "" {
						e.RelativePath = e.SeriesName
					}
					entryBySeries[e.SeriesID] = e
				}
				return rows.Err()
			}(); err != nil {
				return DuplicateAuditReport{}, err
			}

			// Load exact volume count and byte total via covering idx_books_series_size(series_id, size).
			if err := func() error {
				sizeRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT series_id, COUNT(*), COALESCE(SUM(size), 0)
FROM books
WHERE series_id IN (?...)
GROUP BY series_id`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer sizeRows.Close()
				for sizeRows.Next() {
					var sid string
					var cnt int
					var total int64
					if err := sizeRows.Scan(&sid, &cnt, &total); err != nil {
						return err
					}
					if e, ok := entryBySeries[sid]; ok {
						e.BooksCount = cnt
						e.TotalBytes = total
						entryBySeries[sid] = e
					}
				}
				return sizeRows.Err()
			}(); err != nil {
				return DuplicateAuditReport{}, err
			}
		}

		for _, acc := range comps {
			var entries []DuplicateSeriesEntry
			for sid := range acc.seriesSet {
				if e, ok := entryBySeries[sid]; ok {
					entries = append(entries, e)
				}
			}
			if len(entries) < 2 {
				continue
			}
			sort.Slice(entries, func(i, j int) bool {
				if entries[i].TotalBytes != entries[j].TotalBytes {
					return entries[i].TotalBytes > entries[j].TotalBytes
				}
				if entries[i].BooksCount != entries[j].BooksCount {
					return entries[i].BooksCount > entries[j].BooksCount
				}
				if entries[i].LibraryName != entries[j].LibraryName {
					return entries[i].LibraryName < entries[j].LibraryName
				}
				if entries[i].RelativePath != entries[j].RelativePath {
					return entries[i].RelativePath < entries[j].RelativePath
				}
				return entries[i].SeriesID < entries[j].SeriesID
			})

			var totalBytes int64
			for _, e := range entries {
				totalBytes += e.TotalBytes
			}
			keepBytes := entries[0].TotalBytes
			reclaimable := totalBytes - keepBytes
			if reclaimable < 0 {
				reclaimable = 0
			}

			keysList := make([]rawKeyGroup, 0, len(acc.keySet))
			for _, kg := range acc.keySet {
				keysList = append(keysList, kg)
			}
			sort.Slice(keysList, func(i, j int) bool {
				if keysList[i].sortOrder != keysList[j].sortOrder {
					return keysList[i].sortOrder < keysList[j].sortOrder
				}
				if keysList[i].bgmID != keysList[j].bgmID {
					return keysList[i].bgmID < keysList[j].bgmID
				}
				return keysList[i].key < keysList[j].key
			})
			matchKeys := make([]string, len(keysList))
			for i, kg := range keysList {
				matchKeys[i] = kg.key
			}

			report.SeriesGroups = append(report.SeriesGroups, DuplicateSeriesGroup{
				MatchKeys:        matchKeys,
				TotalBytes:       totalBytes,
				KeepBytes:        keepBytes,
				ReclaimableBytes: reclaimable,
				Series:           entries,
			})
		}

		sort.Slice(report.SeriesGroups, func(i, j int) bool {
			if report.SeriesGroups[i].ReclaimableBytes != report.SeriesGroups[j].ReclaimableBytes {
				return report.SeriesGroups[i].ReclaimableBytes > report.SeriesGroups[j].ReclaimableBytes
			}
			if report.SeriesGroups[i].TotalBytes != report.SeriesGroups[j].TotalBytes {
				return report.SeriesGroups[i].TotalBytes > report.SeriesGroups[j].TotalBytes
			}
			ki := strings.Join(report.SeriesGroups[i].MatchKeys, ",")
			kj := strings.Join(report.SeriesGroups[j].MatchKeys, ",")
			return ki < kj
		})

		for idx, g := range report.SeriesGroups {
			gid := idx + 1
			report.TotalReclaimableBytes += g.ReclaimableBytes
			if len(g.Series) > 0 {
				cat1PrimarySeries[gid] = g.Series[0].SeriesID
			}
			for _, e := range g.Series {
				cat1GroupOfSeries[e.SeriesID] = gid
			}
		}
	}

	// --- Category 2: Same filename + exact same positive byte size single-book duplicates ---
	// Excludes cross-series pairs already covered by Category 1, while preserving intra-series
	// duplicates (multiple identical copies accidentally placed in the same physical series).
	{
		bookLibClause := ""
		var bookLibArgs []any
		if filterByLibs && len(allowedIDs) <= 400 {
			bookLibClause = " AND b.library_id IN " + Placeholders(len(allowedIDs))
			for _, id := range allowedIDs {
				bookLibArgs = append(bookLibArgs, id)
			}
		}

		args := make([]any, 0, 8+2*len(bookLibArgs))
		args = append(args, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
		args = append(args, bookLibArgs...)
		args = append(args, Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive)
		args = append(args, bookLibArgs...)
		query := `
WITH dup_keys AS MATERIALIZED (
  SELECT b.name, b.size
  FROM books b
  JOIN libraries l ON l.id = b.library_id
  WHERE b.size > 0
    AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)` + bookLibClause + `
  GROUP BY b.name, b.size
  HAVING COUNT(*) >= 2
)
SELECT b.id, b.series_id, b.library_id, l.name, COALESCE(s.relative_path, ''), s.name, b.name, b.size, COALESCE(b.sha1, '')
FROM books b
JOIN dup_keys d ON d.name = b.name AND d.size = b.size
JOIN libraries l ON l.id = b.library_id
JOIN series s ON s.id = b.series_id
WHERE b.size > 0
  AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)` + bookLibClause + `
ORDER BY b.size DESC, b.name ASC, l.name COLLATE NOCASE ASC, s.relative_path ASC, b.id ASC`

		if err := s.withReadOnlyTempFileConn(ctx, func(conn *sql.Conn) error {
			rows, err := conn.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()

			var curName string
			var curSize int64
			var bucket []DuplicateBookCopy
			emitBucket := func() {
				if len(bucket) < 2 || curSize <= 0 {
					return
				}
				emitted := filterBookDuplicateBucket(curName, curSize, bucket, cat1GroupOfSeries, cat1PrimarySeries)
				report.BookGroups = append(report.BookGroups, emitted...)
			}

			for rows.Next() {
				var c DuplicateBookCopy
				var seriesName string
				if err := rows.Scan(&c.BookID, &c.SeriesID, &c.LibraryID, &c.LibraryName, &c.RelativePath, &seriesName, &c.FileName, &c.Size, &c.SHA1); err != nil {
					return err
				}
				if _, ok := allowedLibs[c.LibraryID]; !ok {
					continue
				}
				if strings.TrimSpace(c.RelativePath) == "" {
					c.RelativePath = seriesName
				}
				if c.Size != curSize || c.FileName != curName {
					emitBucket()
					curName = c.FileName
					curSize = c.Size
					bucket = nil
				}
				bucket = append(bucket, c)
			}
			emitBucket()
			return rows.Err()
		}); err != nil {
			return DuplicateAuditReport{}, err
		}

		sort.Slice(report.BookGroups, func(i, j int) bool {
			if report.BookGroups[i].ReclaimableBytes != report.BookGroups[j].ReclaimableBytes {
				return report.BookGroups[i].ReclaimableBytes > report.BookGroups[j].ReclaimableBytes
			}
			if report.BookGroups[i].Size != report.BookGroups[j].Size {
				return report.BookGroups[i].Size > report.BookGroups[j].Size
			}
			if report.BookGroups[i].FileName != report.BookGroups[j].FileName {
				return report.BookGroups[i].FileName < report.BookGroups[j].FileName
			}
			return report.BookGroups[i].Copies[0].BookID < report.BookGroups[j].Copies[0].BookID
		})
		for _, g := range report.BookGroups {
			report.TotalReclaimableBytes += g.ReclaimableBytes
		}
	}

	return report, nil
}

func filterBookDuplicateBucket(
	fileName string,
	size int64,
	bucket []DuplicateBookCopy,
	cat1GroupOfSeries map[string]int,
	cat1PrimarySeries map[int]string,
) []DuplicateBookGroup {
	var ungrouped []DuplicateBookCopy
	byCat1 := make(map[int]map[string][]DuplicateBookCopy)
	for _, c := range bucket {
		gid := cat1GroupOfSeries[c.SeriesID]
		if gid == 0 {
			ungrouped = append(ungrouped, c)
			continue
		}
		smap, ok := byCat1[gid]
		if !ok {
			smap = make(map[string][]DuplicateBookCopy)
			byCat1[gid] = smap
		}
		smap[c.SeriesID] = append(smap[c.SeriesID], c)
	}

	sortCopies := func(list []DuplicateBookCopy) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].LibraryName != list[j].LibraryName {
				return list[i].LibraryName < list[j].LibraryName
			}
			if list[i].RelativePath != list[j].RelativePath {
				return list[i].RelativePath < list[j].RelativePath
			}
			return list[i].BookID < list[j].BookID
		})
	}

	if len(byCat1) == 0 {
		sortCopies(ungrouped)
		return []DuplicateBookGroup{{
			FileName:         fileName,
			Size:             size,
			ReclaimableBytes: size * int64(len(ungrouped)-1),
			Copies:           ungrouped,
		}}
	}

	var out []DuplicateBookGroup

	// All copies belong to the exact same Category 1 group: cross-series duplicates are
	// already covered by Category 1, so only emit intra-series duplicates (>= 2 copies in one series).
	if len(ungrouped) == 0 && len(byCat1) == 1 {
		for _, smap := range byCat1 {
			sids := make([]string, 0, len(smap))
			for sid := range smap {
				sids = append(sids, sid)
			}
			sort.Strings(sids)
			for _, sid := range sids {
				list := smap[sid]
				if len(list) >= 2 {
					sortCopies(list)
					out = append(out, DuplicateBookGroup{
						FileName:         fileName,
						Size:             size,
						ReclaimableBytes: size * int64(len(list)-1),
						Copies:           list,
					})
				}
			}
		}
		return out
	}

	// Multiple independent units (ungrouped copies and/or distinct Category 1 groups):
	// pick one representative series per Category 1 group to compare across units without
	// double-counting cross-series pairs already accounted for in Category 1.
	gids := make([]int, 0, len(byCat1))
	for gid := range byCat1 {
		gids = append(gids, gid)
	}
	sort.Ints(gids)

	crossCopies := append([]DuplicateBookCopy(nil), ungrouped...)
	for _, gid := range gids {
		smap := byCat1[gid]
		repSID := pickRepresentativeSeries(smap, cat1PrimarySeries[gid])
		crossCopies = append(crossCopies, smap[repSID]...)

		// Also report any intra-series duplicates inside non-representative member series.
		otherSIDs := make([]string, 0, len(smap))
		for sid := range smap {
			if sid != repSID {
				otherSIDs = append(otherSIDs, sid)
			}
		}
		sort.Strings(otherSIDs)
		for _, sid := range otherSIDs {
			list := smap[sid]
			if len(list) >= 2 {
				sortCopies(list)
				out = append(out, DuplicateBookGroup{
					FileName:         fileName,
					Size:             size,
					ReclaimableBytes: size * int64(len(list)-1),
					Copies:           list,
				})
			}
		}
	}

	if len(crossCopies) >= 2 {
		sortCopies(crossCopies)
		out = append(out, DuplicateBookGroup{
			FileName:         fileName,
			Size:             size,
			ReclaimableBytes: size * int64(len(crossCopies)-1),
			Copies:           crossCopies,
		})
	}
	return out
}

func pickRepresentativeSeries(smap map[string][]DuplicateBookCopy, primarySID string) string {
	if primarySID != "" {
		if _, ok := smap[primarySID]; ok {
			return primarySID
		}
	}
	bestSID := ""
	bestCount := -1
	for sid, list := range smap {
		if len(list) > bestCount || (len(list) == bestCount && (bestSID == "" || sid < bestSID)) {
			bestSID = sid
			bestCount = len(list)
		}
	}
	return bestSID
}

func formatExtMatchKey(sourceID, entryID string, sourceNames map[string]string) string {
	if name := sourceNames[sourceID]; name != "" {
		return fmt.Sprintf("ext:%s(%s):%s", sanitizeLogToken(name), sanitizeLogToken(sourceID), sanitizeLogToken(entryID))
	}
	return fmt.Sprintf("ext:%s:%s", sanitizeLogToken(sourceID), sanitizeLogToken(entryID))
}

func sanitizeLogToken(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(strings.TrimSpace(s))
}

func formatHumanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kib = 1024.0
		mib = kib * 1024.0
		gib = mib * 1024.0
		tib = gib * 1024.0
	)
	f := float64(n)
	switch {
	case f >= tib:
		return fmt.Sprintf("%.2f TiB", f/tib)
	case f >= gib:
		return fmt.Sprintf("%.2f GiB", f/gib)
	case f >= mib:
		return fmt.Sprintf("%.2f MiB", f/mib)
	case f >= kib:
		return fmt.Sprintf("%.2f KiB", f/kib)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatExactBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	raw := fmt.Sprintf("%d", n)
	if len(raw) <= 3 {
		return raw + " B"
	}
	var b strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	b.WriteString(" B")
	return b.String()
}

// FormatDuplicateAuditReport streams a human-readable UTF-8 duplicate audit log to w.
func FormatDuplicateAuditReport(w io.Writer, report DuplicateAuditReport) error {
	bw := bufio.NewWriterSize(w, 32<<10)
	writef := func(format string, args ...any) error {
		_, err := fmt.Fprintf(bw, format, args...)
		return err
	}

	ts := report.GeneratedAt.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	libLabels := make([]string, len(report.ScannedLibraries))
	for i, lib := range report.ScannedLibraries {
		libLabels[i] = "[" + sanitizeLogToken(lib.Name) + "]"
	}

	headerLines := []string{
		"================================================================================",
		"MangaAlpha 跨物理书库重复漫画排查日志",
		"================================================================================",
		fmt.Sprintf("导出时间: %s", ts.Format(time.RFC3339)),
		fmt.Sprintf("扫描物理书库数: %d（已自动排除虚拟联合库）", len(report.ScannedLibraries)),
		fmt.Sprintf("扫描物理书库: %s", func() string {
			if len(libLabels) == 0 {
				return "（无）"
			}
			return strings.Join(libLabels, ", ")
		}()),
		fmt.Sprintf("第一类（同外部刮削 ID 跨库/跨版本整套重复）组数: %d", len(report.SeriesGroups)),
		fmt.Sprintf("第二类（同名同字节大小单卷重复）组数: %d", len(report.BookGroups)),
		fmt.Sprintf("合计预计可释放冗余空间: %s (%s)", formatHumanBytes(report.TotalReclaimableBytes), formatExactBytes(report.TotalReclaimableBytes)),
		"免责提示: 本日志仅基于数据库元数据与文件字节大小核算，未拆包校验归档内容；请人工核对画质、版本、缺页及扫组差异后再清理！",
		"",
	}
	for _, line := range headerLines {
		if err := writef("%s\n", line); err != nil {
			return err
		}
	}

	if err := writef("--------------------------------------------------------------------------------\n"); err != nil {
		return err
	}
	if err := writef("[第一类] 同外部刮削 ID 跨库/跨版本整套重复（按预计可释放冗余空间降序）\n"); err != nil {
		return err
	}
	if err := writef("--------------------------------------------------------------------------------\n"); err != nil {
		return err
	}
	if len(report.SeriesGroups) == 0 {
		if err := writef("（未检出同外部刮削 ID 整套重复）\n\n"); err != nil {
			return err
		}
	} else {
		for idx, g := range report.SeriesGroups {
			if err := writef("#%d 预计可释放冗余空间: %s (%s) | 总占用: %s (%s) | 保留最大一份: %s | 共 %d 套\n",
				idx+1,
				formatHumanBytes(g.ReclaimableBytes), formatExactBytes(g.ReclaimableBytes),
				formatHumanBytes(g.TotalBytes), formatExactBytes(g.TotalBytes),
				formatHumanBytes(g.KeepBytes),
				len(g.Series),
			); err != nil {
				return err
			}
			if err := writef("   匹配源 ID: %s\n", strings.Join(g.MatchKeys, ", ")); err != nil {
				return err
			}
			for _, e := range g.Series {
				var ownIDs []string
				if e.BgmSubjectID > 0 {
					ownIDs = append(ownIDs, fmt.Sprintf("Bangumi #%d", e.BgmSubjectID))
				}
				if e.ExtEntryID != "" {
					if e.ExtSourceID != "" {
						ownIDs = append(ownIDs, fmt.Sprintf("ext:%s:%s", sanitizeLogToken(e.ExtSourceID), sanitizeLogToken(e.ExtEntryID)))
					} else {
						ownIDs = append(ownIDs, fmt.Sprintf("ext:%s", sanitizeLogToken(e.ExtEntryID)))
					}
				}
				if err := writef("   - [%s] 相对目录: %s | 标题: %s | 卷数: %d 卷 | 精确占用: %s (%s) | 匹配源 ID: %s\n",
					sanitizeLogToken(e.LibraryName),
					sanitizeLogToken(e.RelativePath),
					sanitizeLogToken(e.Title),
					e.BooksCount,
					formatExactBytes(e.TotalBytes),
					formatHumanBytes(e.TotalBytes),
					strings.Join(ownIDs, ", "),
				); err != nil {
					return err
				}
			}
			if err := writef("\n"); err != nil {
				return err
			}
		}
	}

	if err := writef("--------------------------------------------------------------------------------\n"); err != nil {
		return err
	}
	if err := writef("[第二类] 无外部 ID 或未被整套覆盖的「同名 + 同字节大小」单卷重复（按预计可释放冗余空间降序）\n"); err != nil {
		return err
	}
	if err := writef("--------------------------------------------------------------------------------\n"); err != nil {
		return err
	}
	if len(report.BookGroups) == 0 {
		if err := writef("（未检出同名同字节大小单卷重复）\n"); err != nil {
			return err
		}
	} else {
		for idx, g := range report.BookGroups {
			if err := writef("#%d 预计可释放冗余空间: %s (%s) | 单卷大小: %s (%s) | 共 %d 份\n",
				idx+1,
				formatHumanBytes(g.ReclaimableBytes), formatExactBytes(g.ReclaimableBytes),
				formatHumanBytes(g.Size), formatExactBytes(g.Size),
				len(g.Copies),
			); err != nil {
				return err
			}
			if err := writef("   文件名: %s\n", sanitizeLogToken(g.FileName)); err != nil {
				return err
			}
			for _, c := range g.Copies {
				shaPart := ""
				if sha := sanitizeLogToken(c.SHA1); sha != "" {
					shaPart = " | sha1: " + sha
				}
				if err := writef("   - [%s] 相对目录: %s | 文件名: %s | 精确字节: %s%s\n",
					sanitizeLogToken(c.LibraryName),
					sanitizeLogToken(c.RelativePath),
					sanitizeLogToken(c.FileName),
					formatExactBytes(c.Size),
					shaPart,
				); err != nil {
					return err
				}
			}
			if err := writef("\n"); err != nil {
				return err
			}
		}
	}

	return bw.Flush()
}
