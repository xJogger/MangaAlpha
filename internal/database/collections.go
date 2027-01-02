package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/id"
)

var (
	ErrDuplicateName           = errors.New("name already exists")
	ErrEmptyName               = errors.New("name cannot be empty")
	ErrInvalidReadListAppend   = errors.New("provide 1–100 readlist IDs and 1–500 book IDs")
	ErrReadListBookUnavailable = errors.New("a requested book is missing or unavailable")
)

func (s *Store) ListCollections(
	ctx context.Context,
	search string,
	libraryIDs []string,
	page, size int,
	unpaged bool,
	sort string,
) ([]Collection, int64, error) {
	if page < 0 {
		page = 0
	}
	size = ClampCollectionPageSize(size)
	userID := UserIDFromContext(ctx)
	clauses := []string{`c.user_id=?`}
	args := []any{userID}
	if q := strings.TrimSpace(search); q != "" {
		folded := cjk.SearchKey(q)
		if folded == "" {
			return []Collection{}, 0, nil
		}
		clauses = append(clauses, `cjk_contains(c.name, ?)`)
		args = append(args, folded)
	}
	if len(libraryIDs) > 0 {
		enabledLibs, err := s.enabledLibraryIDs(ctx)
		if err != nil {
			return nil, 0, err
		}
		libs, empty := intersectLibraryIDs(libraryIDs, enabledLibs)
		if empty {
			return []Collection{}, 0, nil
		}
		sub := `EXISTS (SELECT 1 FROM collection_series cs JOIN series s ON s.id=cs.series_id JOIN libraries l ON l.id=s.library_id LEFT JOIN series_metadata sm ON sm.series_id=s.id WHERE cs.collection_id=c.id AND l.enabled=1 AND s.library_id IN ` + Placeholders(len(libs))
		if !s.ShowNSFW(ctx) {
			sub += ` AND COALESCE(sm.is_nsfw, 0)=0`
		}
		sub += `)`
		clauses = append(clauses, sub)
		for _, id := range libs {
			args = append(args, id)
		}
	}
	where := " WHERE " + strings.Join(clauses, " AND ")
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM collections c`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := "c.name COLLATE NOCASE ASC, c.id ASC"
	sortVal := strings.ToLower(strings.TrimSpace(sort))
	switch {
	case strings.HasPrefix(sortVal, "lastmodifieddate"):
		order = "c.updated_at " + sortDirection(sortVal) + ", c.name COLLATE NOCASE ASC, c.id ASC"
	case strings.HasPrefix(sortVal, "createddate"):
		order = "c.created_at " + sortDirection(sortVal) + ", c.name COLLATE NOCASE ASC, c.id ASC"
	case strings.HasPrefix(sortVal, "name"):
		order = "c.name COLLATE NOCASE " + sortDirection(sortVal) + ", c.id ASC"
	}
	//nolint:gosec // G202: where/order built from static allowlist clauses and bound placeholders
	query := `SELECT c.id,c.short_id,c.name,c.ordered,c.kobo_sync,c.created_at,c.updated_at FROM collections c` + where + ` ORDER BY ` + order
	qArgs := append([]any(nil), args...)
	if !unpaged {
		query += ` LIMIT ? OFFSET ?`
		qArgs = append(qArgs, size, clampedPageOffset(page, size))
	}
	rows, err := s.db.QueryContext(ctx, query, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := make([]Collection, 0)
	for rows.Next() {
		var c Collection
		var ordered int
		var created, updated string
		if err := rows.Scan(&c.ID, &c.ShortID, &c.Name, &ordered, &c.KoboSync, &created, &updated); err != nil {
			return nil, 0, err
		}
		c.Ordered = ordered != 0
		c.CreatedAt = parseTime(created)
		c.UpdatedAt = parseTime(updated)
		c.SeriesIDs = []string{}
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := s.populateCollectionMembers(ctx, items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *Store) CollectionByID(ctx context.Context, id string) (Collection, error) {
	item, err := s.collectionByIDDirect(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "collections", "idx_collections_short_id", id); rErr == nil && resolved != id {
			return s.collectionByIDDirect(ctx, resolved)
		}
	}
	return item, err
}

func (s *Store) collectionByIDDirect(ctx context.Context, id string) (Collection, error) {
	userID := UserIDFromContext(ctx)
	var c Collection
	var ordered int
	var created, updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT id,short_id,name,ordered,kobo_sync,created_at,updated_at FROM collections WHERE user_id=? AND id=?`, userID, id,
	).Scan(&c.ID, &c.ShortID, &c.Name, &ordered, &c.KoboSync, &created, &updated)
	if err != nil {
		return Collection{}, err
	}
	c.Ordered = ordered != 0
	c.CreatedAt = parseTime(created)
	c.UpdatedAt = parseTime(updated)
	c.SeriesIDs = []string{}
	items := []Collection{c}
	if err := s.populateCollectionMembers(ctx, items); err != nil {
		return Collection{}, err
	}
	return items[0], nil
}

func (s *Store) CollectionsForSeries(ctx context.Context, seriesID string) ([]Collection, error) {
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT c.id,c.short_id,c.name,c.ordered,c.kobo_sync,c.created_at,c.updated_at
FROM collections c
JOIN collection_series cs ON cs.collection_id=c.id
WHERE c.user_id=? AND cs.series_id=?
ORDER BY c.name COLLATE NOCASE ASC, c.id ASC`, userID, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Collection, 0)
	for rows.Next() {
		var c Collection
		var ordered int
		var created, updated string
		if err := rows.Scan(&c.ID, &c.ShortID, &c.Name, &ordered, &c.KoboSync, &created, &updated); err != nil {
			return nil, err
		}
		c.Ordered = ordered != 0
		c.CreatedAt = parseTime(created)
		c.UpdatedAt = parseTime(updated)
		c.SeriesIDs = []string{}
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.populateCollectionMembers(ctx, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) populateCollectionMembers(ctx context.Context, items []Collection) error {
	if len(items) == 0 {
		return nil
	}
	excludeNSFW := !s.ShowNSFW(ctx)
	scope, hasScope := UserScopeFromContext(ctx)
	idxByID := make(map[string]int, len(items))
	ids := make([]string, len(items))
	for i, item := range items {
		idxByID[item.ID] = i
		ids[i] = item.ID
	}
	for _, chunk := range chunkStrings(ids, 400) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := ExpandInPlaceholders(`
SELECT cs.collection_id, cs.series_id, s.library_id, l.provider_type, l.enabled AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id), COALESCE(sm.is_nsfw, 0)
FROM collection_series cs
JOIN series s ON s.id=cs.series_id
JOIN libraries l ON l.id=s.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE cs.collection_id IN (?...)
ORDER BY cs.collection_id ASC, cs.position ASC, cs.series_id ASC`, len(chunk))
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var cid, sid, lid, providerType string
				var enabled, isNSFW int
				if err := rows.Scan(&cid, &sid, &lid, &providerType, &enabled, &isNSFW); err != nil {
					return err
				}
				idx := idxByID[cid]
				if enabled == 0 || (hasScope && !scope.DisplaysLibraryWithProvider(lid, providerType)) || (excludeNSFW && isNSFW != 0) {
					items[idx].Filtered = true
					continue
				}
				items[idx].SeriesIDs = append(items[idx].SeriesIDs, sid)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateCollection(ctx context.Context, name string, ordered bool, seriesIDs []string, koboSync ...*bool) (Collection, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Collection{}, ErrEmptyName
	}
	userID := UserIDFromContext(ctx)
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM collections WHERE user_id=? AND name=? COLLATE NOCASE`, userID, name).Scan(&exists); err != nil {
		return Collection{}, err
	}
	if exists > 0 {
		return Collection{}, ErrDuplicateName
	}
	syncEnabled := false
	if opt := koboSyncOption(koboSync); opt != nil {
		syncEnabled = *opt
	}
	tsid := id.NewTSID()
	now := nowText()
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return Collection{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO collections(id,short_id,user_id,name,ordered,kobo_sync,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		tsid, tsid, userID, name, boolInt(ordered), boolInt(syncEnabled), now, now); err != nil {
		return Collection{}, err
	}
	addedSeriesIDs, err := s.replaceCollectionSeriesTx(ctx, tx, tsid, seriesIDs)
	if err != nil {
		return Collection{}, err
	}
	if syncEnabled && len(addedSeriesIDs) > 0 {
		if err := unblockKoboDismissedSeriesTx(ctx, tx, userID, addedSeriesIDs); err != nil {
			return Collection{}, err
		}
	}
	if err := mtx.Commit(); err != nil {
		return Collection{}, err
	}
	return s.CollectionByID(ctx, tsid)
}

func (s *Store) UpdateCollection(
	ctx context.Context,
	id string,
	name *string,
	ordered *bool,
	seriesIDs *[]string,
	koboSync ...*bool,
) (Collection, error) {
	current, err := s.CollectionByID(ctx, id)
	if err != nil {
		return Collection{}, err
	}
	id = current.ID
	userID := UserIDFromContext(ctx)
	nextName := current.Name
	if name != nil {
		nextName = strings.TrimSpace(*name)
		if nextName == "" {
			return Collection{}, ErrEmptyName
		}
		if !strings.EqualFold(nextName, current.Name) {
			var exists int
			if err := s.db.QueryRowContext(ctx,
				`SELECT count(*) FROM collections WHERE user_id=? AND name=? COLLATE NOCASE AND id<>?`, userID, nextName, id).Scan(&exists); err != nil {
				return Collection{}, err
			}
			if exists > 0 {
				return Collection{}, ErrDuplicateName
			}
		}
	}
	nextOrdered := current.Ordered
	if ordered != nil {
		nextOrdered = *ordered
	}
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return Collection{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	var prevKoboSync bool
	if err := tx.QueryRowContext(ctx, `SELECT kobo_sync FROM collections WHERE user_id=? AND id=?`, userID, id).Scan(&prevKoboSync); err != nil {
		return Collection{}, err
	}
	optKoboSync := koboSyncOption(koboSync)
	nextKoboSync := prevKoboSync
	if optKoboSync != nil {
		nextKoboSync = *optKoboSync
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE collections SET name=?,ordered=?,kobo_sync=COALESCE(?,kobo_sync),updated_at=? WHERE user_id=? AND id=?`,
		nextName, boolInt(nextOrdered), optKoboSync, nowText(), userID, id); err != nil {
		return Collection{}, err
	}
	var addedSeriesIDs []string
	if seriesIDs != nil {
		addedSeriesIDs, err = s.replaceCollectionSeriesTx(ctx, tx, id, *seriesIDs)
		if err != nil {
			return Collection{}, err
		}
	}
	if nextKoboSync {
		if !prevKoboSync {
			allSeriesIDs, err := queryStringColumnTx(ctx, tx, `SELECT series_id FROM collection_series WHERE collection_id=?`, id)
			if err != nil {
				return Collection{}, err
			}
			if err := unblockKoboDismissedSeriesTx(ctx, tx, userID, allSeriesIDs); err != nil {
				return Collection{}, err
			}
		} else if len(addedSeriesIDs) > 0 {
			if err := unblockKoboDismissedSeriesTx(ctx, tx, userID, addedSeriesIDs); err != nil {
				return Collection{}, err
			}
		}
	}
	if err := mtx.Commit(); err != nil {
		return Collection{}, err
	}
	return s.CollectionByID(ctx, id)
}

func (s *Store) DeleteCollection(ctx context.Context, id string) error {
	userID := UserIDFromContext(ctx)
	res, err := s.db.ExecContext(ctx, `DELETE FROM collections WHERE user_id=? AND id=?`, userID, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) replaceCollectionSeriesTx(ctx context.Context, tx *sql.Tx, collectionID string, seriesIDs []string) ([]string, error) {
	scope, hasScope := UserScopeFromContext(ctx)
	excludeNSFW := !s.ShowNSFW(ctx)

	var existingVisible, preservedInvisible []string
	rows, err := tx.QueryContext(ctx, `
SELECT cs.series_id, s.library_id, l.provider_type,
       l.enabled AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id),
       COALESCE(sm.is_nsfw, 0)
FROM collection_series cs
JOIN series s ON s.id=cs.series_id
JOIN libraries l ON l.id=s.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE cs.collection_id=?
ORDER BY cs.position ASC, cs.series_id ASC`, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, lid, providerType string
		var enabled, isNSFW int
		if err := rows.Scan(&sid, &lid, &providerType, &enabled, &isNSFW); err != nil {
			return nil, err
		}
		if enabled == 0 || (hasScope && !scope.DisplaysLibraryWithProvider(lid, providerType)) || (excludeNSFW && isNSFW != 0) {
			preservedInvisible = append(preservedInvisible, sid)
		} else {
			existingVisible = append(existingVisible, sid)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	existingSet := make(map[string]struct{}, len(existingVisible)+len(preservedInvisible))
	for _, sid := range existingVisible {
		existingSet[sid] = struct{}{}
	}
	for _, sid := range preservedInvisible {
		existingSet[sid] = struct{}{}
	}

	unique := cleanStringSliceCaseSensitive(seriesIDs)
	kept := make(map[string]struct{}, len(unique)+len(preservedInvisible))
	var addedSeriesIDs []string
	pos := 0
	for _, sid := range unique {
		var libID, providerType string
		var enabled, isNSFW int
		err := tx.QueryRowContext(ctx, `
SELECT s.library_id, l.provider_type,
       l.enabled AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id),
       COALESCE(sm.is_nsfw, 0)
FROM series s
JOIN libraries l ON l.id=s.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.id=?`, sid).Scan(&libID, &providerType, &enabled, &isNSFW)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if hasScope && !scope.IsAdmin && (enabled == 0 || !scope.AllowsLibraryWithProvider(libID, providerType) || (excludeNSFW && isNSFW != 0)) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id,series_id,position) VALUES(?,?,?)
ON CONFLICT(collection_id,series_id) DO UPDATE SET position=excluded.position`,
			collectionID, sid, pos); err != nil {
			return nil, err
		}
		if _, existed := existingSet[sid]; !existed {
			addedSeriesIDs = append(addedSeriesIDs, sid)
		}
		kept[sid] = struct{}{}
		pos++
	}
	for _, sid := range preservedInvisible {
		if _, dup := kept[sid]; dup {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE collection_series SET position=? WHERE collection_id=? AND series_id=?`,
			pos, collectionID, sid); err != nil {
			return nil, err
		}
		kept[sid] = struct{}{}
		pos++
	}
	var toDelete []string
	for _, sid := range existingVisible {
		if _, ok := kept[sid]; !ok {
			toDelete = append(toDelete, sid)
		}
	}
	for _, chunk := range chunkStrings(toDelete, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, collectionID)
		for _, sid := range chunk {
			args = append(args, sid)
		}
		if _, err := tx.ExecContext(ctx,
			ExpandInPlaceholders(`DELETE FROM collection_series WHERE collection_id=? AND series_id IN (?...)`, len(chunk)),
			args...); err != nil {
			return nil, err
		}
	}
	return addedSeriesIDs, nil
}

func (s *Store) CollectionSeriesPage(
	ctx context.Context,
	collectionID string,
	q SeriesQuery,
	unpaged bool,
) ([]Series, int64, error) {
	sink := q.SearchFallback
	q.SearchFallback = nil
	return runSearchWithCJKFallback(q.Search, sink, func(search string) ([]Series, int64, error) {
		attempt := q
		attempt.Search = search
		return s.collectionSeriesPageExact(ctx, collectionID, attempt, unpaged)
	})
}

func (s *Store) collectionSeriesPageExact(
	ctx context.Context,
	collectionID string,
	q SeriesQuery,
	unpaged bool,
) ([]Series, int64, error) {
	c, err := s.CollectionByID(ctx, collectionID)
	if err != nil {
		return nil, 0, err
	}
	if q.Page < 0 {
		q.Page = 0
	}
	q.Size = ClampSeriesPageSize(q.Size)
	if q.Empty {
		return nil, 0, nil
	}
	nsfwPolicy := s.resolveSeriesNSFWPolicy(ctx, q.NSFWMode, q.IncludeHidden, q.ExcludeTags, q.ExcludeGenres)
	if nsfwPolicy.emptyResult {
		return []Series{}, 0, nil
	}
	q.NSFWMode = nsfwPolicy.mode
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return nil, 0, err
	}
	needSeriesFTS := seriesQueryNeedsFTS(q)
	if needSeriesFTS {
		if err := s.requireSearchFTSFresh(ctx, "s"); err != nil {
			return nil, 0, err
		}
	}
	where, args, empty := buildSeriesFilters(q, enabledLibs, UserIDFromContext(ctx))
	if empty {
		return []Series{}, 0, nil
	}
	from := ` FROM collection_series cs JOIN series s ON s.id=cs.series_id`
	colFilter := `cs.collection_id=?`
	colArgs := append([]any{c.ID}, args...)
	if where == "" {
		where = " WHERE " + colFilter
	} else {
		where = " WHERE " + colFilter + " AND " + strings.TrimPrefix(where, " WHERE ")
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+from+where, colArgs...).Scan(&total); err != nil {
		if needSeriesFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return nil, 0, err
	}
	order := `COALESCE(NULLIF((SELECT sm.title_sort FROM series_metadata sm WHERE sm.series_id=s.id),''), s.name) COLLATE NOCASE ASC, s.id ASC`
	if c.Ordered && strings.TrimSpace(q.Sort) == "" {
		order = `cs.position ASC, s.id ASC`
	} else if strings.TrimSpace(q.Sort) != "" {
		sortVal := strings.ToLower(strings.TrimSpace(q.Sort))
		dir := sortDirection(sortVal)
		switch {
		case strings.HasPrefix(sortVal, "lastmodifieddate"):
			order = `s.sort_modified_at ` + dir + `, s.name COLLATE NOCASE ASC, s.id ASC`
		case strings.HasPrefix(sortVal, "filelastmodified"):
			order = `COALESCE(NULLIF(s.latest_book_modified_at,''), NULLIF(s.file_modified_at,''), NULLIF(s.latest_book_content_updated_at,''), s.updated_at) ` + dir + `, s.name COLLATE NOCASE ASC, s.id ASC`
		case strings.HasPrefix(sortVal, "createddate"):
			order = `s.sort_created_at ` + dir + `, s.name COLLATE NOCASE ASC, s.id ASC`
		case strings.HasPrefix(sortVal, "bgmrank"):
			order = `(SELECT sm.bgm_rank FROM series_metadata sm WHERE sm.series_id=s.id AND sm.bgm_rank>0) ` + dir + ` NULLS LAST, s.name COLLATE NOCASE ASC, s.id ASC`
		case strings.Contains(sortVal, "random"):
			order = `RANDOM()`
		default:
			order = `COALESCE(NULLIF((SELECT sm.title_sort FROM series_metadata sm WHERE sm.series_id=s.id),''), s.name) COLLATE NOCASE ` + dir + `, s.id ` + dir
		}
	}
	//nolint:gosec // G202: from/where/order built from static allowlist clauses and bound placeholders
	query := `
SELECT s.id,s.short_id,s.library_id,s.cid,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.file_modified_at,s.created_at,s.updated_at,s.books_count` +
		from + where + ` ORDER BY ` + order
	qArgs := append([]any(nil), colArgs...)
	if !unpaged {
		query += ` LIMIT ? OFFSET ?`
		qArgs = append(qArgs, q.Size, clampedPageOffset(q.Page, q.Size))
	}
	rows, err := s.db.QueryContext(ctx, query, qArgs...)
	if err != nil {
		if needSeriesFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return nil, 0, err
	}
	defer rows.Close()
	items, err := scanSeriesRows(rows)
	if err != nil && needSeriesFTS {
		return nil, 0, s.handleSearchFTSQueryError(true, false, err)
	}
	return items, total, err
}

func (s *Store) CollectionFirstVisibleSeriesID(ctx context.Context, collectionID string) (string, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return "", err
	}
	if len(enabledLibs) == 0 {
		return "", sql.ErrNoRows
	}
	userID := UserIDFromContext(ctx)
	args := make([]any, 0, 2+len(enabledLibs))
	args = append(args, userID, collectionID)
	for _, lid := range enabledLibs {
		args = append(args, lid)
	}
	query := `
SELECT cs.series_id
FROM collection_series cs
JOIN collections c ON c.id=cs.collection_id AND c.user_id=?
JOIN series s ON s.id=cs.series_id
WHERE cs.collection_id=? AND s.library_id IN ` + Placeholders(len(enabledLibs))
	if !s.ShowNSFW(ctx) {
		query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`
	}
	query += ` ORDER BY cs.position ASC, cs.series_id ASC LIMIT 1`
	var sid string
	err = s.db.QueryRowContext(ctx, query, args...).Scan(&sid)
	return sid, err
}

// --- ReadLists ---

func (s *Store) ListReadLists(
	ctx context.Context,
	search string,
	libraryIDs []string,
	page, size int,
	unpaged bool,
	sort string,
) ([]ReadList, int64, error) {
	if page < 0 {
		page = 0
	}
	size = ClampCollectionPageSize(size)
	userID := UserIDFromContext(ctx)
	clauses := []string{`r.user_id=?`}
	args := []any{userID}
	if q := strings.TrimSpace(search); q != "" {
		folded := cjk.SearchKey(q)
		if folded == "" {
			return []ReadList{}, 0, nil
		}
		clauses = append(clauses, `cjk_contains(r.name, ?)`)
		args = append(args, folded)
	}
	if len(libraryIDs) > 0 {
		enabledLibs, err := s.enabledLibraryIDs(ctx)
		if err != nil {
			return nil, 0, err
		}
		libs, empty := intersectLibraryIDs(libraryIDs, enabledLibs)
		if empty {
			return []ReadList{}, 0, nil
		}
		sub := `EXISTS (SELECT 1 FROM readlist_books rb JOIN books b ON b.id=rb.book_id JOIN libraries l ON l.id=b.library_id LEFT JOIN series_metadata sm ON sm.series_id=b.series_id WHERE rb.readlist_id=r.id AND l.enabled=1 AND b.library_id IN ` + Placeholders(len(libs))
		if !s.ShowNSFW(ctx) {
			sub += ` AND COALESCE(sm.is_nsfw, 0)=0`
		}
		sub += `)`
		clauses = append(clauses, sub)
		for _, id := range libs {
			args = append(args, id)
		}
	}
	where := " WHERE " + strings.Join(clauses, " AND ")
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM readlists r`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := "r.name COLLATE NOCASE ASC, r.id ASC"
	sortVal := strings.ToLower(strings.TrimSpace(sort))
	switch {
	case strings.HasPrefix(sortVal, "lastmodifieddate"):
		order = "r.updated_at " + sortDirection(sortVal) + ", r.name COLLATE NOCASE ASC, r.id ASC"
	case strings.HasPrefix(sortVal, "createddate"):
		order = "r.created_at " + sortDirection(sortVal) + ", r.name COLLATE NOCASE ASC, r.id ASC"
	case strings.HasPrefix(sortVal, "name"):
		order = "r.name COLLATE NOCASE " + sortDirection(sortVal) + ", r.id ASC"
	}
	//nolint:gosec // G202: where/order built from static allowlist clauses and bound placeholders
	query := `SELECT r.id,r.short_id,r.name,r.summary,r.ordered,r.kobo_sync,r.created_at,r.updated_at FROM readlists r` + where + ` ORDER BY ` + order
	qArgs := append([]any(nil), args...)
	if !unpaged {
		query += ` LIMIT ? OFFSET ?`
		qArgs = append(qArgs, size, clampedPageOffset(page, size))
	}
	rows, err := s.db.QueryContext(ctx, query, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := make([]ReadList, 0)
	for rows.Next() {
		var rl ReadList
		var ordered int
		var created, updated string
		if err := rows.Scan(&rl.ID, &rl.ShortID, &rl.Name, &rl.Summary, &ordered, &rl.KoboSync, &created, &updated); err != nil {
			return nil, 0, err
		}
		rl.Ordered = ordered != 0
		rl.CreatedAt = parseTime(created)
		rl.UpdatedAt = parseTime(updated)
		rl.BookIDs = []string{}
		items = append(items, rl)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := s.populateReadListMembers(ctx, items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *Store) ReadListByID(ctx context.Context, id string) (ReadList, error) {
	item, err := s.readListByIDDirect(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "readlists", "idx_readlists_short_id", id); rErr == nil && resolved != id {
			return s.readListByIDDirect(ctx, resolved)
		}
	}
	return item, err
}

func (s *Store) readListByIDDirect(ctx context.Context, id string) (ReadList, error) {
	userID := UserIDFromContext(ctx)
	var rl ReadList
	var ordered int
	var created, updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT id,short_id,name,summary,ordered,kobo_sync,created_at,updated_at FROM readlists WHERE user_id=? AND id=?`, userID, id,
	).Scan(&rl.ID, &rl.ShortID, &rl.Name, &rl.Summary, &ordered, &rl.KoboSync, &created, &updated)
	if err != nil {
		return ReadList{}, err
	}
	rl.Ordered = ordered != 0
	rl.CreatedAt = parseTime(created)
	rl.UpdatedAt = parseTime(updated)
	rl.BookIDs = []string{}
	items := []ReadList{rl}
	if err := s.populateReadListMembers(ctx, items); err != nil {
		return ReadList{}, err
	}
	return items[0], nil
}

func (s *Store) ReadListsForBook(ctx context.Context, bookID string) ([]ReadList, error) {
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT r.id,r.short_id,r.name,r.summary,r.ordered,r.kobo_sync,r.created_at,r.updated_at
FROM readlists r
JOIN readlist_books rb ON rb.readlist_id=r.id
WHERE r.user_id=? AND rb.book_id=?
ORDER BY r.name COLLATE NOCASE ASC, r.id ASC`, userID, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ReadList, 0)
	for rows.Next() {
		var rl ReadList
		var ordered int
		var created, updated string
		if err := rows.Scan(&rl.ID, &rl.ShortID, &rl.Name, &rl.Summary, &ordered, &rl.KoboSync, &created, &updated); err != nil {
			return nil, err
		}
		rl.Ordered = ordered != 0
		rl.CreatedAt = parseTime(created)
		rl.UpdatedAt = parseTime(updated)
		rl.BookIDs = []string{}
		items = append(items, rl)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.populateReadListMembers(ctx, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) populateReadListMembers(ctx context.Context, items []ReadList) error {
	if len(items) == 0 {
		return nil
	}
	excludeNSFW := !s.ShowNSFW(ctx)
	scope, hasScope := UserScopeFromContext(ctx)
	idxByID := make(map[string]int, len(items))
	ids := make([]string, len(items))
	for i, item := range items {
		idxByID[item.ID] = i
		ids[i] = item.ID
	}
	for _, chunk := range chunkStrings(ids, 400) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := ExpandInPlaceholders(`
SELECT rb.readlist_id, rb.book_id, b.library_id, l.provider_type, l.enabled AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id), COALESCE(sm.is_nsfw, 0)
FROM readlist_books rb
JOIN books b ON b.id=rb.book_id
JOIN libraries l ON l.id=b.library_id
LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
WHERE rb.readlist_id IN (?...)
ORDER BY rb.readlist_id ASC, rb.position ASC, rb.book_id ASC`, len(chunk))
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var rid, bid, lid, providerType string
				var enabled, isNSFW int
				if err := rows.Scan(&rid, &bid, &lid, &providerType, &enabled, &isNSFW); err != nil {
					return err
				}
				idx := idxByID[rid]
				if enabled == 0 || (hasScope && !scope.DisplaysLibraryWithProvider(lid, providerType)) || (excludeNSFW && isNSFW != 0) {
					items[idx].Filtered = true
					continue
				}
				items[idx].BookIDs = append(items[idx].BookIDs, bid)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateReadList(ctx context.Context, name, summary string, ordered bool, bookIDs []string, koboSync ...*bool) (ReadList, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ReadList{}, ErrEmptyName
	}
	userID := UserIDFromContext(ctx)
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM readlists WHERE user_id=? AND name=? COLLATE NOCASE`, userID, name).Scan(&exists); err != nil {
		return ReadList{}, err
	}
	if exists > 0 {
		return ReadList{}, ErrDuplicateName
	}
	syncEnabled := false
	if opt := koboSyncOption(koboSync); opt != nil {
		syncEnabled = *opt
	}
	tsid := id.NewTSID()
	now := nowText()
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return ReadList{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO readlists(id,short_id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		tsid, tsid, userID, name, strings.TrimSpace(summary), boolInt(ordered), boolInt(syncEnabled), now, now); err != nil {
		return ReadList{}, err
	}
	addedBookIDs, err := s.replaceReadListBooksTx(ctx, tx, tsid, bookIDs)
	if err != nil {
		return ReadList{}, err
	}
	if syncEnabled && len(addedBookIDs) > 0 {
		if err := unblockKoboDismissedBooksTx(ctx, tx, userID, addedBookIDs); err != nil {
			return ReadList{}, err
		}
	}
	if err := mtx.Commit(); err != nil {
		return ReadList{}, err
	}
	return s.ReadListByID(ctx, tsid)
}

func (s *Store) UpdateReadList(
	ctx context.Context,
	id string,
	name *string,
	summary *string,
	ordered *bool,
	bookIDs *[]string,
	koboSync ...*bool,
) (ReadList, error) {
	current, err := s.ReadListByID(ctx, id)
	if err != nil {
		return ReadList{}, err
	}
	id = current.ID
	userID := UserIDFromContext(ctx)
	nextName := current.Name
	if name != nil {
		nextName = strings.TrimSpace(*name)
		if nextName == "" {
			return ReadList{}, ErrEmptyName
		}
		if !strings.EqualFold(nextName, current.Name) {
			var exists int
			if err := s.db.QueryRowContext(ctx,
				`SELECT count(*) FROM readlists WHERE user_id=? AND name=? COLLATE NOCASE AND id<>?`, userID, nextName, id).Scan(&exists); err != nil {
				return ReadList{}, err
			}
			if exists > 0 {
				return ReadList{}, ErrDuplicateName
			}
		}
	}
	nextSummary := current.Summary
	if summary != nil {
		nextSummary = strings.TrimSpace(*summary)
	}
	nextOrdered := current.Ordered
	if ordered != nil {
		nextOrdered = *ordered
	}
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return ReadList{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	var prevKoboSync bool
	if err := tx.QueryRowContext(ctx, `SELECT kobo_sync FROM readlists WHERE user_id=? AND id=?`, userID, id).Scan(&prevKoboSync); err != nil {
		return ReadList{}, err
	}
	optKoboSync := koboSyncOption(koboSync)
	nextKoboSync := prevKoboSync
	if optKoboSync != nil {
		nextKoboSync = *optKoboSync
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE readlists SET name=?,summary=?,ordered=?,kobo_sync=COALESCE(?,kobo_sync),updated_at=? WHERE user_id=? AND id=?`,
		nextName, nextSummary, boolInt(nextOrdered), optKoboSync, nowText(), userID, id); err != nil {
		return ReadList{}, err
	}
	var addedBookIDs []string
	if bookIDs != nil {
		addedBookIDs, err = s.replaceReadListBooksTx(ctx, tx, id, *bookIDs)
		if err != nil {
			return ReadList{}, err
		}
	}
	if nextKoboSync {
		if !prevKoboSync {
			allBookIDs, err := queryStringColumnTx(ctx, tx, `SELECT book_id FROM readlist_books WHERE readlist_id=?`, id)
			if err != nil {
				return ReadList{}, err
			}
			if err := unblockKoboDismissedBooksTx(ctx, tx, userID, allBookIDs); err != nil {
				return ReadList{}, err
			}
		} else if len(addedBookIDs) > 0 {
			if err := unblockKoboDismissedBooksTx(ctx, tx, userID, addedBookIDs); err != nil {
				return ReadList{}, err
			}
		}
	}
	if err := mtx.Commit(); err != nil {
		return ReadList{}, err
	}
	return s.ReadListByID(ctx, id)
}

func (s *Store) DeleteReadList(ctx context.Context, id string) error {
	userID := UserIDFromContext(ctx)
	res, err := s.db.ExecContext(ctx, `DELETE FROM readlists WHERE user_id=? AND id=?`, userID, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

type ReadListAppendResult struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AddedCount   int    `json:"addedCount"`
	SkippedCount int    `json:"skippedCount"`
	TotalBooks   int    `json:"totalBooks"`
}

// AppendBooksToReadLists adds visible books to lists owned by the current user.
func (s *Store) AppendBooksToReadLists(ctx context.Context, readlistIDs, bookIDs []string) ([]ReadListAppendResult, error) {
	if len(readlistIDs) == 0 || len(readlistIDs) > 100 || len(bookIDs) == 0 || len(bookIDs) > 500 {
		return nil, ErrInvalidReadListAppend
	}
	for _, ids := range [][]string{readlistIDs, bookIDs} {
		for _, id := range ids {
			if strings.TrimSpace(id) == "" {
				return nil, ErrInvalidReadListAppend
			}
		}
	}
	readlistIDs = cleanStringSliceCaseSensitive(readlistIDs)
	bookIDs = cleanStringSliceCaseSensitive(bookIDs)
	readlistJSON, err := json.Marshal(readlistIDs)
	if err != nil {
		return nil, err
	}
	bookJSON, err := json.Marshal(bookIDs)
	if err != nil {
		return nil, err
	}
	userID := UserIDFromContext(ctx)
	scope, scoped := UserScopeFromContext(ctx)
	showNSFW := s.ShowNSFW(ctx)
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	updated := make([]ReadListAppendResult, len(readlistIDs))
	koboSynced := make([]bool, len(readlistIDs))
	for i, id := range readlistIDs {
		updated[i].ID = id
		if err := tx.QueryRowContext(ctx, `SELECT name, kobo_sync FROM readlists WHERE id=? AND user_id=?`,
			id, userID).Scan(&updated[i].Name, &koboSynced[i]); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, `
SELECT b.library_id, l.provider_type
FROM json_each(?) requested
JOIN books b ON b.id=requested.value
JOIN libraries l ON l.id=b.library_id AND l.enabled=1
WHERE NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
  AND (? OR NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1))`,
		string(bookJSON), showNSFW)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	visible := 0
	for rows.Next() {
		var libraryID, providerType string
		if err := rows.Scan(&libraryID, &providerType); err != nil {
			return nil, err
		}
		if !scoped || scope.DisplaysLibraryWithProvider(libraryID, providerType) {
			visible++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	if visible != len(bookIDs) {
		return nil, ErrReadListBookUnavailable
	}

	now := nowText()
	var unblockBooks []string
	for i := range updated {
		item := &updated[i]
		var position int64
		if err := tx.QueryRowContext(ctx, `
SELECT coalesce(max(position),-1) FROM readlist_books WHERE readlist_id=?`,
			item.ID).Scan(&position); err != nil {
			return nil, err
		}
		added, err := func() (int, error) {
			insRows, err := tx.QueryContext(ctx, `
INSERT INTO readlist_books(readlist_id,book_id,position)
SELECT ?,requested.value,?+row_number() OVER (ORDER BY requested.key)
FROM json_each(?) requested
WHERE NOT EXISTS (SELECT 1 FROM readlist_books rb WHERE rb.readlist_id=? AND rb.book_id=requested.value)
RETURNING book_id`,
				item.ID, position, string(bookJSON), item.ID)
			if err != nil {
				return 0, err
			}
			defer insRows.Close()
			added := 0
			for insRows.Next() {
				var bid string
				if err := insRows.Scan(&bid); err != nil {
					return 0, err
				}
				added++
				if koboSynced[i] {
					unblockBooks = append(unblockBooks, bid)
				}
			}
			return added, insRows.Err()
		}()
		if err != nil {
			return nil, err
		}
		item.AddedCount = added
		item.SkippedCount = len(bookIDs) - item.AddedCount
		if _, err := tx.ExecContext(ctx, `UPDATE readlists SET updated_at=? WHERE id=? AND user_id=?`,
			now, item.ID, userID); err != nil {
			return nil, err
		}
	}
	if len(unblockBooks) > 0 {
		if err := unblockKoboDismissedBooksTx(ctx, tx, userID, unblockBooks); err != nil {
			return nil, err
		}
	}
	totals, err := tx.QueryContext(ctx, `
SELECT requested.key,b.library_id,l.provider_type,count(*)
FROM json_each(?) requested
JOIN readlist_books rb ON rb.readlist_id=requested.value
JOIN books b ON b.id=rb.book_id
JOIN libraries l ON l.id=b.library_id AND l.enabled=1
WHERE NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
  AND (? OR NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1))
GROUP BY requested.key,b.library_id,l.provider_type`, string(readlistJSON), showNSFW)
	if err != nil {
		return nil, err
	}
	defer totals.Close()
	for totals.Next() {
		var index, count int
		var libraryID, providerType string
		if err := totals.Scan(&index, &libraryID, &providerType, &count); err != nil {
			return nil, err
		}
		if !scoped || scope.DisplaysLibraryWithProvider(libraryID, providerType) {
			updated[index].TotalBooks += count
		}
	}
	if err := totals.Err(); err != nil {
		return nil, err
	}
	if err := mtx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *Store) replaceReadListBooksTx(ctx context.Context, tx *sql.Tx, readListID string, bookIDs []string) ([]string, error) {
	scope, hasScope := UserScopeFromContext(ctx)
	excludeNSFW := !s.ShowNSFW(ctx)

	var existingVisible, preservedInvisible []string
	rows, err := tx.QueryContext(ctx, `
SELECT rb.book_id, b.library_id, l.provider_type,
       l.enabled AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id),
       COALESCE(sm.is_nsfw, 0)
FROM readlist_books rb
JOIN books b ON b.id=rb.book_id
JOIN libraries l ON l.id=b.library_id
LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
WHERE rb.readlist_id=?
ORDER BY rb.position ASC, rb.book_id ASC`, readListID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bid, lid, providerType string
		var enabled, isNSFW int
		if err := rows.Scan(&bid, &lid, &providerType, &enabled, &isNSFW); err != nil {
			return nil, err
		}
		if enabled == 0 || (hasScope && !scope.DisplaysLibraryWithProvider(lid, providerType)) || (excludeNSFW && isNSFW != 0) {
			preservedInvisible = append(preservedInvisible, bid)
		} else {
			existingVisible = append(existingVisible, bid)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	existingSet := make(map[string]struct{}, len(existingVisible)+len(preservedInvisible))
	for _, bid := range existingVisible {
		existingSet[bid] = struct{}{}
	}
	for _, bid := range preservedInvisible {
		existingSet[bid] = struct{}{}
	}

	unique := cleanStringSliceCaseSensitive(bookIDs)
	kept := make(map[string]struct{}, len(unique)+len(preservedInvisible))
	var addedBookIDs []string
	pos := 0
	for _, bid := range unique {
		var libID, providerType string
		var enabled, isNSFW int
		err := tx.QueryRowContext(ctx, `
SELECT b.library_id, l.provider_type,
       l.enabled AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id),
       COALESCE(sm.is_nsfw, 0)
FROM books b
JOIN libraries l ON l.id=b.library_id
LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
WHERE b.id=?`, bid).Scan(&libID, &providerType, &enabled, &isNSFW)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if hasScope && !scope.IsAdmin && (enabled == 0 || !scope.AllowsLibraryWithProvider(libID, providerType) || (excludeNSFW && isNSFW != 0)) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id,book_id,position) VALUES(?,?,?)
ON CONFLICT(readlist_id,book_id) DO UPDATE SET position=excluded.position`,
			readListID, bid, pos); err != nil {
			return nil, err
		}
		if _, existed := existingSet[bid]; !existed {
			addedBookIDs = append(addedBookIDs, bid)
		}
		kept[bid] = struct{}{}
		pos++
	}
	for _, bid := range preservedInvisible {
		if _, dup := kept[bid]; dup {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE readlist_books SET position=? WHERE readlist_id=? AND book_id=?`,
			pos, readListID, bid); err != nil {
			return nil, err
		}
		kept[bid] = struct{}{}
		pos++
	}
	var toDelete []string
	for _, bid := range existingVisible {
		if _, ok := kept[bid]; !ok {
			toDelete = append(toDelete, bid)
		}
	}
	for _, chunk := range chunkStrings(toDelete, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, readListID)
		for _, bid := range chunk {
			args = append(args, bid)
		}
		if _, err := tx.ExecContext(ctx,
			ExpandInPlaceholders(`DELETE FROM readlist_books WHERE readlist_id=? AND book_id IN (?...)`, len(chunk)),
			args...); err != nil {
			return nil, err
		}
	}
	return addedBookIDs, nil
}

func (s *Store) ReadListBooksPage(
	ctx context.Context,
	readListID string,
	q BookQuery,
) ([]Book, int64, error) {
	sink := q.SearchFallback
	q.SearchFallback = nil
	return runSearchWithCJKFallback(q.Search, sink, func(search string) ([]Book, int64, error) {
		attempt := q
		attempt.Search = search
		return s.readListBooksPageExact(ctx, readListID, attempt)
	})
}

func (s *Store) readListBooksPageExact(
	ctx context.Context,
	readListID string,
	q BookQuery,
) ([]Book, int64, error) {
	rl, err := s.ReadListByID(ctx, readListID)
	if err != nil {
		return nil, 0, err
	}
	if q.Page < 0 {
		q.Page = 0
	}
	q.Size = ClampBookPageSize(q.Size)
	if q.Empty {
		return nil, 0, nil
	}
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return nil, 0, err
	}
	needSeriesFTS, needBooksFTS := bookQueryNeedsFTS(q)
	if err := s.requireSearchFTSFreshPair(ctx, needSeriesFTS, needBooksFTS); err != nil {
		return nil, 0, err
	}
	where, args, empty := buildBookFilters(q, enabledLibs, !s.ShowNSFW(ctx), UserIDFromContext(ctx))
	if empty {
		return []Book{}, 0, nil
	}
	from := ` FROM readlist_books rb JOIN books b ON b.id=rb.book_id`
	rlArgs := append([]any{rl.ID}, args...)
	if where == "" {
		where = ` WHERE rb.readlist_id=?`
	} else {
		where = ` WHERE rb.readlist_id=? AND ` + strings.TrimPrefix(where, " WHERE ")
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+from+where, rlArgs...).Scan(&total); err != nil {
		if needSeriesFTS || needBooksFTS {
			return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
		}
		return nil, 0, err
	}
	order := `rb.position ASC, b.id ASC`
	sortRaw := strings.TrimSpace(q.Sort)
	if sortRaw == "" && len(q.Sorts) > 0 {
		sortRaw = strings.TrimSpace(q.Sorts[0])
	}
	if !rl.Ordered && sortRaw == "" {
		order = `b.name COLLATE NOCASE ASC, b.id ASC`
	} else if sortRaw != "" {
		sortVal := strings.ToLower(sortRaw)
		switch {
		case strings.HasPrefix(sortVal, "lastmodifieddate"):
			order = `b.sort_modified_at ` + sortDirection(sortVal) + `, rb.position ASC, rb.book_id ASC`
		case strings.HasPrefix(sortVal, "filelastmodified"):
			order = `COALESCE(NULLIF(b.file_modified_at,''), NULLIF(b.content_updated_at,''), b.updated_at) ` + sortDirection(sortVal) + `, rb.position ASC, rb.book_id ASC`
		case strings.HasPrefix(sortVal, "createddate"):
			order = `b.sort_created_at ` + sortDirection(sortVal) + `, rb.position ASC, rb.book_id ASC`
		case strings.HasPrefix(sortVal, "metadata.title"):
			order = `b.name COLLATE NOCASE ` + sortDirection(sortVal) + `, b.id ASC`
		}
	}
	//nolint:gosec // G202: from/where/order built from static allowlist clauses and bound placeholders
	query := `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count` + from + ` LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id` + where + ` ORDER BY ` + order
	qArgs := append([]any(nil), rlArgs...)
	if !q.Unpaged {
		query += ` LIMIT ? OFFSET ?`
		qArgs = append(qArgs, q.Size, clampedPageOffset(q.Page, q.Size))
	}
	rows, err := s.db.QueryContext(ctx, query, qArgs...)
	if err != nil {
		if needSeriesFTS || needBooksFTS {
			return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
		}
		return nil, 0, err
	}
	defer rows.Close()
	items, err := scanBookRows(rows)
	if err != nil && (needSeriesFTS || needBooksFTS) {
		return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
	}
	return items, total, err
}

func (s *Store) ReadListSiblingBook(ctx context.Context, readListID, bookID string, next bool) (Book, error) {
	rl, err := s.ReadListByID(ctx, readListID)
	if err != nil {
		return Book{}, err
	}
	resolvedBookID, err := s.ResolveBookID(ctx, bookID)
	if err != nil {
		return Book{}, err
	}
	idx := -1
	for i, bid := range rl.BookIDs {
		if bid == resolvedBookID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return Book{}, sql.ErrNoRows
	}
	target := idx - 1
	if next {
		target = idx + 1
	}
	if target < 0 || target >= len(rl.BookIDs) {
		return Book{}, sql.ErrNoRows
	}
	return s.BookByID(ctx, rl.BookIDs[target])
}

func (s *Store) ReadListFirstVisibleSeriesID(ctx context.Context, readListID string) (string, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return "", err
	}
	if len(enabledLibs) == 0 {
		return "", sql.ErrNoRows
	}
	userID := UserIDFromContext(ctx)
	args := make([]any, 0, 2+len(enabledLibs))
	args = append(args, userID, readListID)
	for _, lid := range enabledLibs {
		args = append(args, lid)
	}
	query := `
SELECT b.series_id
FROM readlist_books rb
JOIN readlists r ON r.id=rb.readlist_id AND r.user_id=?
JOIN books b ON b.id=rb.book_id
WHERE rb.readlist_id=? AND b.library_id IN ` + Placeholders(len(enabledLibs))
	if !s.ShowNSFW(ctx) {
		query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1)`
	}
	query += ` ORDER BY rb.position ASC, rb.book_id ASC LIMIT 1`
	var sid string
	err = s.db.QueryRowContext(ctx, query, args...).Scan(&sid)
	return sid, err
}
