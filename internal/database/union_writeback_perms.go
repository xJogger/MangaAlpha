package database

// INVARIANT(§4.4, §5.11)

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

func migrateCollectionsAndReadListsTx(ctx context.Context, tx *sql.Tx, unionLibraryID string) (int, int, error) {
	var migCol, migRL int64
	var hasCol int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collection_series)`).Scan(&hasCol); err != nil {
		return 0, 0, err
	}
	if hasCol != 0 {
		affectedCols, err := queryAffectedCollectionIDsForUnionTx(ctx, tx, unionLibraryID)
		if err != nil {
			return 0, 0, err
		}
		if len(affectedCols) > 0 {
			resColIns, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id,series_id,position)
SELECT cs.collection_id, uss.union_series_id, MIN(cs.position)
FROM collection_series cs
CROSS JOIN union_series_sources uss ON uss.source_series_id=cs.series_id
CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
GROUP BY cs.collection_id, uss.union_series_id
ON CONFLICT(collection_id,series_id) DO UPDATE SET
  position=excluded.position
WHERE excluded.position < collection_series.position`, unionLibraryID)
			if err != nil {
				return 0, 0, err
			}
			migCol, _ = resColIns.RowsAffected()
			if _, err := tx.ExecContext(ctx, `
DELETE FROM collection_series
WHERE series_id IN (
  SELECT uss.source_series_id FROM union_series_sources uss
  JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
)`, unionLibraryID); err != nil {
				return 0, 0, err
			}
			if err := compactCollectionPositionsTx(ctx, tx, affectedCols); err != nil {
				return 0, 0, err
			}
		}
	}

	var hasRL int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM readlist_books)`).Scan(&hasRL); err != nil {
		return 0, 0, err
	}
	if hasRL != 0 {
		affectedRLs, err := queryAffectedReadListIDsForUnionTx(ctx, tx, unionLibraryID)
		if err != nil {
			return 0, 0, err
		}
		if len(affectedRLs) > 0 {
			resRLIns, err := tx.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id,book_id,position)
SELECT rb.readlist_id, ubs.union_book_id, MIN(rb.position)
FROM readlist_books rb
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=rb.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
GROUP BY rb.readlist_id, ubs.union_book_id
ON CONFLICT(readlist_id,book_id) DO UPDATE SET
  position=excluded.position
WHERE excluded.position < readlist_books.position`, unionLibraryID)
			if err != nil {
				return 0, 0, err
			}
			migRL, _ = resRLIns.RowsAffected()
			if _, err := tx.ExecContext(ctx, `
DELETE FROM readlist_books
WHERE book_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
)`, unionLibraryID); err != nil {
				return 0, 0, err
			}
			if err := compactReadListPositionsTx(ctx, tx, affectedRLs); err != nil {
				return 0, 0, err
			}
		}
	}

	var hasDismissed int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_device_dismissed_items WHERE item_type='comic')`).Scan(&hasDismissed); err != nil {
		return 0, 0, err
	}
	if hasDismissed != 0 {
		resIns, err := tx.ExecContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
SELECT dm.device_id,'comic',ubs.union_book_id,MAX(dm.dismissed_at)
FROM kobo_device_dismissed_items dm
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=dm.item_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
WHERE dm.item_type='comic'
GROUP BY dm.device_id, ubs.union_book_id
ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
  dismissed_at=CASE WHEN excluded.dismissed_at > kobo_device_dismissed_items.dismissed_at
                    THEN excluded.dismissed_at ELSE kobo_device_dismissed_items.dismissed_at END`, unionLibraryID)
		if err != nil {
			return 0, 0, err
		}
		insRows, _ := resIns.RowsAffected()
		needDismissedDelete := insRows > 0
		if !needDismissedDelete {
			var hasSourceDismissed int
			if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM kobo_device_dismissed_items dm
  CROSS JOIN union_book_sources ubs ON ubs.source_book_id=dm.item_id
  CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
  WHERE dm.item_type='comic'
)`, unionLibraryID).Scan(&hasSourceDismissed); err != nil {
				return 0, 0, err
			}
			needDismissedDelete = hasSourceDismissed != 0
		}
		if needDismissedDelete {
			if _, err := tx.ExecContext(ctx, `
DELETE FROM kobo_device_dismissed_items
WHERE item_type='comic' AND item_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
)`, unionLibraryID); err != nil {
				return 0, 0, err
			}
		}
	}

	return int(migCol), int(migRL), nil
}

func queryAffectedCollectionIDsForUnionTx(ctx context.Context, tx *sql.Tx, unionLibraryID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT DISTINCT cs.collection_id
FROM collection_series cs
CROSS JOIN union_series_sources uss ON uss.source_series_id=cs.series_id
CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
ORDER BY cs.collection_id ASC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func queryAffectedReadListIDsForUnionTx(ctx context.Context, tx *sql.Tx, unionLibraryID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT DISTINCT rb.readlist_id
FROM readlist_books rb
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=rb.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
ORDER BY rb.readlist_id ASC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func compactCollectionPositionsTx(ctx context.Context, tx *sql.Tx, collectionIDs []string) error {
	unique := cleanStringSliceCaseSensitive(collectionIDs)
	if len(unique) == 0 {
		return nil
	}
	slices.Sort(unique)
	type rowItem struct {
		seriesID string
		pos      int
	}
	byCol := make(map[string][]rowItem, len(unique))
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT collection_id, series_id, position
FROM collection_series
WHERE collection_id IN (?...)
ORDER BY collection_id ASC, position ASC, series_id ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var colID, sid string
				var pos int
				if err := rows.Scan(&colID, &sid, &pos); err != nil {
					return err
				}
				byCol[colID] = append(byCol[colID], rowItem{seriesID: sid, pos: pos})
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			stmt.Close()
		}
	}()
	for _, colID := range unique {
		for newPos, item := range byCol[colID] {
			if item.pos == newPos {
				continue
			}
			if stmt == nil {
				var err error
				stmt, err = tx.PrepareContext(ctx, `UPDATE collection_series SET position=? WHERE collection_id=? AND series_id=?`)
				if err != nil {
					return err
				}
			}
			if _, err := stmt.ExecContext(ctx, newPos, colID, item.seriesID); err != nil {
				return err
			}
		}
	}
	return nil
}

func compactReadListPositionsTx(ctx context.Context, tx *sql.Tx, readListIDs []string) error {
	unique := cleanStringSliceCaseSensitive(readListIDs)
	if len(unique) == 0 {
		return nil
	}
	slices.Sort(unique)
	type rowItem struct {
		bookID string
		pos    int
	}
	byRL := make(map[string][]rowItem, len(unique))
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT readlist_id, book_id, position
FROM readlist_books
WHERE readlist_id IN (?...)
ORDER BY readlist_id ASC, position ASC, book_id ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var rlID, bid string
				var pos int
				if err := rows.Scan(&rlID, &bid, &pos); err != nil {
					return err
				}
				byRL[rlID] = append(byRL[rlID], rowItem{bookID: bid, pos: pos})
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			stmt.Close()
		}
	}()
	for _, rlID := range unique {
		for newPos, item := range byRL[rlID] {
			if item.pos == newPos {
				continue
			}
			if stmt == nil {
				var err error
				stmt, err = tx.PrepareContext(ctx, `UPDATE readlist_books SET position=? WHERE readlist_id=? AND book_id=?`)
				if err != nil {
					return err
				}
			}
			if _, err := stmt.ExecContext(ctx, newPos, rlID, item.bookID); err != nil {
				return err
			}
		}
	}
	return nil
}

// writebackUnionCatalogStateTx writes user-curated union state (collections,
// readlists, one_shot_override, locked metadata, manual/agent source bindings,
// and manual/imported cover candidates) back to backing physical sources before
// union series/books or union source mappings are deleted.
func writebackUnionCatalogStateTx(ctx context.Context, tx *sql.Tx, bookIDs, seriesIDs []string) error {
	uniqueSeries := cleanStringSliceCaseSensitive(seriesIDs)
	bookSet := make(map[string]struct{}, len(bookIDs))
	effectiveBooks := make([]string, 0, len(bookIDs))
	for _, bid := range bookIDs {
		if bid == "" {
			continue
		}
		if _, dup := bookSet[bid]; !dup {
			bookSet[bid] = struct{}{}
			effectiveBooks = append(effectiveBooks, bid)
		}
	}
	// Also capture any remaining books belonging to deleted union series so
	// cascade-deleted books never lose user state.
	if len(uniqueSeries) > 0 {
		for _, chunk := range chunkStrings(uniqueSeries, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT id FROM books WHERE series_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var bid string
					if err := rows.Scan(&bid); err != nil {
						return err
					}
					if bid != "" {
						if _, dup := bookSet[bid]; !dup {
							bookSet[bid] = struct{}{}
							effectiveBooks = append(effectiveBooks, bid)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
	}

	if len(uniqueSeries) > 0 {
		deletingSeries := make(map[string]struct{}, len(uniqueSeries))
		for _, sid := range uniqueSeries {
			deletingSeries[sid] = struct{}{}
		}
		seriesMapping := make(map[string][]string)
		seriesSeen := make(map[string]map[string]struct{})
		for _, chunk := range chunkStrings(uniqueSeries, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT union_series_id, source_series_id FROM union_series_sources WHERE union_series_id IN (?...) ORDER BY union_series_id, priority, source_series_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var uid, srcID string
					if err := rows.Scan(&uid, &srcID); err != nil {
						return err
					}
					appendUniqueMapping(seriesMapping, seriesSeen, uid, srcID)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if err := writebackUnionSeriesMappingsTx(ctx, tx, seriesMapping, seriesMapping, deletingSeries); err != nil {
			return err
		}
	}

	if len(effectiveBooks) > 0 {
		bookMapping := make(map[string][]string)
		bookSeen := make(map[string]map[string]struct{})
		for _, chunk := range chunkStrings(effectiveBooks, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT union_book_id, source_book_id FROM union_book_sources WHERE union_book_id IN (?...) ORDER BY union_book_id, priority, source_book_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var uid, srcID string
					if err := rows.Scan(&uid, &srcID); err != nil {
						return err
					}
					appendUniqueMapping(bookMapping, bookSeen, uid, srcID)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if err := writebackUnionBookMappingsTx(ctx, tx, bookMapping, bookMapping, bookSet); err != nil {
			return err
		}
	}
	return nil
}

func writebackDepartingUnionSeriesTx(ctx context.Context, tx *sql.Tx, changes []unionSeriesChange, sourceDeletes []string) error {
	if len(sourceDeletes) == 0 {
		return nil
	}
	newSources := make(map[string]map[string]struct{}, len(sourceDeletes))
	for _, change := range changes {
		if !change.replaceSources || change.insert {
			continue
		}
		set := make(map[string]struct{}, len(change.series.Sources))
		for _, src := range change.series.Sources {
			set[src.SeriesID] = struct{}{}
		}
		newSources[change.series.ID] = set
	}
	departing := make(map[string][]string)
	seen := make(map[string]map[string]struct{})
	allMapped := make(map[string][]string)
	allSeen := make(map[string]map[string]struct{})
	for _, chunk := range chunkStrings(sourceDeletes, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT union_series_id, source_series_id FROM union_series_sources WHERE union_series_id IN (?...) ORDER BY union_series_id, priority, source_series_id`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid, srcID string
				if err := rows.Scan(&uid, &srcID); err != nil {
					return err
				}
				appendUniqueMapping(allMapped, allSeen, uid, srcID)
				if _, stillMapped := newSources[uid][srcID]; !stillMapped {
					appendUniqueMapping(departing, seen, uid, srcID)
				}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	for uid := range departing {
		for srcID := range newSources[uid] {
			appendUniqueMapping(allMapped, allSeen, uid, srcID)
		}
	}
	return writebackUnionSeriesMappingsTx(ctx, tx, departing, allMapped, nil)
}

func writebackDepartingUnionBooksTx(ctx context.Context, tx *sql.Tx, changes []unionBookChange, sourceDeletes []string) error {
	if len(sourceDeletes) == 0 {
		return nil
	}
	newSources := make(map[string]map[string]struct{}, len(sourceDeletes))
	for _, change := range changes {
		if !change.replaceSources || change.insert {
			continue
		}
		set := make(map[string]struct{}, len(change.Book.Sources))
		for _, src := range change.Book.Sources {
			set[src.BookID] = struct{}{}
		}
		newSources[change.Book.ID] = set
	}
	departing := make(map[string][]string)
	seen := make(map[string]map[string]struct{})
	allMapped := make(map[string][]string)
	allSeen := make(map[string]map[string]struct{})
	for _, chunk := range chunkStrings(sourceDeletes, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT union_book_id, source_book_id FROM union_book_sources WHERE union_book_id IN (?...) ORDER BY union_book_id, priority, source_book_id`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid, srcID string
				if err := rows.Scan(&uid, &srcID); err != nil {
					return err
				}
				appendUniqueMapping(allMapped, allSeen, uid, srcID)
				if _, stillMapped := newSources[uid][srcID]; !stillMapped {
					appendUniqueMapping(departing, seen, uid, srcID)
				}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	for uid := range departing {
		for srcID := range newSources[uid] {
			appendUniqueMapping(allMapped, allSeen, uid, srcID)
		}
	}
	return writebackUnionBookMappingsTx(ctx, tx, departing, allMapped, nil)
}

type ownerLibraryPermissions struct {
	allLibraries map[string]bool
	allowedLibs  map[string]map[string]bool
}

func (p ownerLibraryPermissions) allows(userID, libraryID string) bool {
	if libraryID == "" {
		return false
	}
	if userID == "" || userID == PrimaryAdminUserID || p.allLibraries[userID] {
		return true
	}
	return p.allowedLibs[userID][libraryID]
}

func loadOwnerLibraryPermissionsTx(ctx context.Context, tx *sql.Tx, ownerIDs []string) (ownerLibraryPermissions, error) {
	perms := ownerLibraryPermissions{
		allLibraries: make(map[string]bool, len(ownerIDs)),
		allowedLibs:  make(map[string]map[string]bool),
	}
	uniqueOwners := cleanStringSliceCaseSensitive(ownerIDs)
	if len(uniqueOwners) == 0 {
		return perms, nil
	}
	slices.Sort(uniqueOwners)
	var restrictedOwners []string
	for _, chunk := range chunkStrings(uniqueOwners, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id, role, all_libraries FROM users WHERE id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, role string
				var allLibs int
				if err := rows.Scan(&id, &role, &allLibs); err != nil {
					return err
				}
				if strings.EqualFold(role, RoleAdmin) || allLibs != 0 {
					perms.allLibraries[id] = true
				} else {
					restrictedOwners = append(restrictedOwners, id)
				}
			}
			return rows.Err()
		}(); err != nil {
			return perms, err
		}
	}
	slices.Sort(restrictedOwners)
	for _, chunk := range chunkStrings(restrictedOwners, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT user_id, library_id FROM user_library_access WHERE user_id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid, lid string
				if err := rows.Scan(&uid, &lid); err != nil {
					return err
				}
				m := perms.allowedLibs[uid]
				if m == nil {
					m = make(map[string]bool)
					perms.allowedLibs[uid] = m
				}
				m[lid] = true
			}
			return rows.Err()
		}(); err != nil {
			return perms, err
		}
	}
	return perms, nil
}

func writebackUnionSeriesMappingsTx(ctx context.Context, tx *sql.Tx, unionToDst map[string][]string, allMapped map[string][]string, deletingSeries map[string]struct{}) error {
	if len(unionToDst) == 0 {
		return nil
	}
	unionIDs := make([]string, 0, len(unionToDst))
	for uid := range unionToDst {
		unionIDs = append(unionIDs, uid)
	}
	slices.Sort(unionIDs)

	// 1. Collections (collection_series) with owner library permission filtering
	//    and deterministic contiguous position compaction.
	var hasCol int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collection_series)`).Scan(&hasCol); err != nil {
		return err
	}
	if hasCol != 0 {
		colOwner := make(map[string]string)
		var affectedCols []string
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT DISTINCT cs.collection_id, c.user_id
FROM collection_series cs
JOIN collections c ON c.id=cs.collection_id
WHERE cs.series_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var colID, ownerID string
					if err := rows.Scan(&colID, &ownerID); err != nil {
						return err
					}
					if _, seen := colOwner[colID]; !seen {
						colOwner[colID] = ownerID
						affectedCols = append(affectedCols, colID)
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(affectedCols) > 0 {
			slices.Sort(affectedCols)
			ownerIDs := make([]string, 0, len(affectedCols))
			for _, colID := range affectedCols {
				ownerIDs = append(ownerIDs, colOwner[colID])
			}
			perms, err := loadOwnerLibraryPermissionsTx(ctx, tx, ownerIDs)
			if err != nil {
				return err
			}

			seriesIDSet := make(map[string]struct{}, len(unionIDs)*2)
			allSeriesIDs := make([]string, 0, len(unionIDs)*2)
			for _, uid := range unionIDs {
				if _, dup := seriesIDSet[uid]; !dup {
					seriesIDSet[uid] = struct{}{}
					allSeriesIDs = append(allSeriesIDs, uid)
				}
				for _, dstID := range unionToDst[uid] {
					if _, dup := seriesIDSet[dstID]; !dup {
						seriesIDSet[dstID] = struct{}{}
						allSeriesIDs = append(allSeriesIDs, dstID)
					}
				}
				for _, srcID := range allMapped[uid] {
					if _, dup := seriesIDSet[srcID]; !dup {
						seriesIDSet[srcID] = struct{}{}
						allSeriesIDs = append(allSeriesIDs, srcID)
					}
				}
			}
			slices.Sort(allSeriesIDs)
			libBySeries := make(map[string]string, len(allSeriesIDs))
			for _, chunk := range chunkStrings(allSeriesIDs, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, sid := range chunk {
					args[i] = sid
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx,
						ExpandInPlaceholders(`SELECT id, library_id FROM series WHERE id IN (?...)`, len(chunk)),
						args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var sid, lid string
						if err := rows.Scan(&sid, &lid); err != nil {
							return err
						}
						libBySeries[sid] = lid
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			type colItemRow struct {
				seriesID string
				pos      int
			}
			itemsByCol := make(map[string][]colItemRow, len(affectedCols))
			for _, chunk := range chunkStrings(affectedCols, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, colID := range chunk {
					args[i] = colID
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT collection_id, series_id, position
FROM collection_series
WHERE collection_id IN (?...)
ORDER BY collection_id ASC, position ASC, series_id ASC`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var colID, sid string
						var pos int
						if err := rows.Scan(&colID, &sid, &pos); err != nil {
							return err
						}
						itemsByCol[colID] = append(itemsByCol[colID], colItemRow{seriesID: sid, pos: pos})
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO collection_series(collection_id,series_id,position)
VALUES(?,?,?)
ON CONFLICT(collection_id,series_id) DO UPDATE SET position=excluded.position`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, colID := range affectedCols {
				ownerID := colOwner[colID]
				existing := itemsByCol[colID]
				existingPos := make(map[string]int, len(existing))
				for _, item := range existing {
					existingPos[item.seriesID] = item.pos
				}
				seen := make(map[string]struct{}, len(existing)*2)
				finalIDs := make([]string, 0, len(existing)*2)
				expandedAny := false
				appendUnique := func(id string) {
					if _, dup := seen[id]; dup {
						return
					}
					seen[id] = struct{}{}
					finalIDs = append(finalIDs, id)
				}
				for _, item := range existing {
					_, isDeleting := deletingSeries[item.seriesID]
					if !isDeleting {
						appendUnique(item.seriesID)
					}
					if dsts, ok := unionToDst[item.seriesID]; ok {
						var authorizedTargets []string
						for _, dstID := range dsts {
							if perms.allows(ownerID, libBySeries[dstID]) {
								authorizedTargets = append(authorizedTargets, dstID)
							}
						}
						var targets []string
						if len(authorizedTargets) > 0 {
							targets = authorizedTargets
						} else if perms.allows(ownerID, libBySeries[item.seriesID]) {
							hasAnyDirectSourcePerm := false
							mapped := allMapped[item.seriesID]
							if len(mapped) == 0 {
								mapped = dsts
							}
							for _, srcID := range mapped {
								if perms.allows(ownerID, libBySeries[srcID]) {
									hasAnyDirectSourcePerm = true
									break
								}
							}
							if !hasAnyDirectSourcePerm {
								// Standard union-only grant (owner can see the union library but has no
								// direct grant on any mapped physical member library): write back
								// losslessly on both union deletion and departing layer removal so
								// entries survive staggered disassembly; read paths and Kobo sync keep
								// unauthorized physical members invisible until granted.
								for _, dstID := range dsts {
									if libBySeries[dstID] != "" {
										targets = append(targets, dstID)
									}
								}
							}
						}
						for _, dstID := range targets {
							expandedAny = true
							appendUnique(dstID)
						}
					}
				}
				if !expandedAny {
					continue
				}
				for newPos, sid := range finalIDs {
					if oldPos, wasExisting := existingPos[sid]; wasExisting && oldPos == newPos {
						continue
					}
					if _, err := stmt.ExecContext(ctx, colID, sid, newPos); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 2. series.one_shot_override.
	var oneShotDst []string
	oneShotSeen := make(map[string]struct{})
	for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id FROM series WHERE one_shot_override=1 AND id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					return err
				}
				for _, dstID := range unionToDst[uid] {
					if _, dup := oneShotSeen[dstID]; !dup {
						oneShotSeen[dstID] = struct{}{}
						oneShotDst = append(oneShotDst, dstID)
					}
				}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	slices.Sort(oneShotDst)
	for _, chunk := range chunkStrings(oneShotDst, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if _, err := tx.ExecContext(ctx,
			ExpandInPlaceholders(`UPDATE series SET one_shot_override=1 WHERE one_shot_override=0 AND id IN (?...)`, len(chunk)),
			args...); err != nil {
			return err
		}
	}

	// 3. series_cover_candidates (source_id='manual' OR cover_kind='imported_file').
	// Run BEFORE series_source_bindings writeback so physical sources' original
	// manual/agent bindings are respected.
	var hasCovers int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM series_cover_candidates WHERE source_id=? OR cover_kind=?)`,
		CoverCandidateSourceManual, CoverKindImportedFile).Scan(&hasCovers); err != nil {
		return err
	}
	if hasCovers != 0 {
		var covers []SeriesCoverCandidate
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, 0, 2+len(chunk))
			args = append(args, CoverCandidateSourceManual, CoverKindImportedFile)
			for _, uid := range chunk {
				args = append(args, uid)
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT `+seriesCoverCandidateColumns+` FROM series_cover_candidates WHERE (source_id=? OR cover_kind=?) AND series_id IN (?...) ORDER BY series_id, rank_order, source_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanSeriesCoverCandidate(rows)
					if err != nil {
						return err
					}
					covers = append(covers, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(covers) > 0 {
			manualStmt, err := tx.PrepareContext(ctx,
				`INSERT OR IGNORE INTO series_cover_candidates(`+seriesCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?)`)
			if err != nil {
				return err
			}
			defer manualStmt.Close()
			importedStmt, err := tx.PrepareContext(ctx, `
INSERT INTO series_cover_candidates(`+seriesCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(series_id,source_id) DO UPDATE SET
 entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,
 cover_ref=excluded.cover_ref,
 is_nsfw=excluded.is_nsfw,
 nsfw_known=excluded.nsfw_known,
 rank_order=excluded.rank_order,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE series_cover_candidates.cover_kind<>'imported_file'
  AND NOT EXISTS (
    SELECT 1 FROM series_source_bindings b
    WHERE b.series_id=series_cover_candidates.series_id
      AND b.source_id=series_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer importedStmt.Close()
			for _, c := range covers {
				stmt := importedStmt
				if c.SourceID == CoverCandidateSourceManual {
					stmt = manualStmt
				}
				for _, dstID := range unionToDst[c.SeriesID] {
					if _, err := stmt.ExecContext(ctx,
						dstID, c.SourceID, c.EntryID, c.CoverKind, c.CoverRef,
						c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt); err != nil {
						return err
					}
				}
			}
			_ = manualStmt.Close()
			_ = importedStmt.Close()
		}
	}

	// 4. series_source_bindings (manual/agent).
	var hasBindings int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM series_source_bindings WHERE match_origin IN ('manual','agent'))`).Scan(&hasBindings); err != nil {
		return err
	}
	if hasBindings != 0 {
		var bindings []SeriesSourceBinding
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT `+seriesSourceBindingColumns+` FROM series_source_bindings WHERE match_origin IN ('manual','agent') AND series_id IN (?...) ORDER BY series_id, source_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanSeriesSourceBinding(rows)
					if err != nil {
						return err
					}
					bindings = append(bindings, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(bindings) > 0 {
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO series_source_bindings(`+seriesSourceBindingColumns+`) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(series_id,source_id) DO UPDATE SET
 entry_id=excluded.entry_id,
 match_origin=excluded.match_origin,
 confidence=excluded.confidence,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE series_source_bindings.match_origin NOT IN ('manual','agent')`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, b := range bindings {
				for _, dstID := range unionToDst[b.SeriesID] {
					if _, err := stmt.ExecContext(ctx,
						dstID, b.SourceID, b.EntryID, b.MatchOrigin, b.Confidence, b.SourceGeneration, b.UpdatedAt); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 5. series_metadata (locked fields, manual/agent match, explicit cover_source) + taxonomy sync.
	var unionMetas []SeriesMetadata
	for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT `+seriesMetadataColumns+` FROM series_metadata
WHERE (
  status_lock=1 OR title_lock=1 OR title_sort_lock=1 OR summary_lock=1 OR
  reading_direction_lock=1 OR publisher_lock=1 OR age_rating_lock=1 OR
  language_lock=1 OR total_book_count_lock=1 OR release_date_lock=1 OR
  genres_lock=1 OR tags_lock=1 OR authors_lock=1 OR alternate_titles_lock=1 OR
  links_lock=1 OR sharing_labels_lock=1 OR nsfw_lock=1 OR is_nsfw=1 OR
  match_origin IN ('manual','agent','manual_unmatched') OR
  (cover_source<>'' AND cover_source<>'auto')
) AND series_id IN (?...) ORDER BY series_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				unionMetas = append(unionMetas, m)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	if len(unionMetas) == 0 {
		return nil
	}

	dstSet := make(map[string]struct{})
	var dstIDs []string
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.SeriesID] {
			if _, dup := dstSet[dstID]; !dup {
				dstSet[dstID] = struct{}{}
				dstIDs = append(dstIDs, dstID)
			}
		}
	}
	slices.Sort(dstIDs)

	physMeta := make(map[string]SeriesMetadata, len(dstIDs))
	for _, chunk := range chunkStrings(dstIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				physMeta[m.SeriesID] = m
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	var missingMetaIDs []string
	for _, dstID := range dstIDs {
		if _, ok := physMeta[dstID]; !ok {
			missingMetaIDs = append(missingMetaIDs, dstID)
		}
	}
	physSeries := make(map[string]Series, len(missingMetaIDs))
	for _, chunk := range chunkStrings(missingMetaIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id, name, updated_at FROM series WHERE id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var ps Series
				var updated string
				if err := rows.Scan(&ps.ID, &ps.Name, &updated); err != nil {
					return err
				}
				ps.UpdatedAt = parseTime(updated)
				physSeries[ps.ID] = ps
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	now := nowText()
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.SeriesID] {
			dst, ok := physMeta[dstID]
			if !ok {
				ps, exists := physSeries[dstID]
				if !exists {
					continue
				}
				dst = defaultSeriesMetadata(ps)
			}
			updated, err := writebackUnionSeriesMetadataRowTx(ctx, tx, &dst, um, now)
			if err != nil {
				return err
			}
			if updated {
				physMeta[dstID] = dst
			}
		}
	}
	return nil
}

func writebackUnionSeriesMetadataRowTx(ctx context.Context, tx *sql.Tx, dst *SeriesMetadata, um SeriesMetadata, now string) (bool, error) {
	if !mergeUnionSeriesMetadataWriteback(dst, um) {
		return false, nil
	}
	err := upsertSeriesMetadataAndTaxonomyTx(ctx, tx, dst, now)
	if errors.Is(err, ErrBookBangumiNSFWConflict) {
		dst.IsNSFW = true
		dst.NSFWLock = false
		err = upsertSeriesMetadataAndTaxonomyTx(ctx, tx, dst, now)
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// selectUnionWritebackTargets applies the three-branch owner library permission filter
// when writing union-level entries back to physical sources
//  1. If the owner has direct access to at least one departing/target physical library,
//     expand ONLY to those authorized physical targets.
//  2. Else if the owner has access to the union library and no direct access to any mapped
//     physical source library (standard union-only grant), preserve lossless writeback to
//     all existing target physical items.
//  3. Otherwise skip unauthorized physical sources.
func selectUnionWritebackTargets(
	ownerID, unionItemID string,
	dsts, mapped []string,
	libByItem map[string]string,
	perms ownerLibraryPermissions,
) []string {
	var authorizedTargets []string
	for _, dstID := range dsts {
		if dstID != "" && perms.allows(ownerID, libByItem[dstID]) {
			authorizedTargets = append(authorizedTargets, dstID)
		}
	}
	if len(authorizedTargets) > 0 {
		return authorizedTargets
	}
	if perms.allows(ownerID, libByItem[unionItemID]) {
		hasAnyDirectSourcePerm := false
		allSrcs := mapped
		if len(allSrcs) == 0 {
			allSrcs = dsts
		}
		for _, srcID := range allSrcs {
			if perms.allows(ownerID, libByItem[srcID]) {
				hasAnyDirectSourcePerm = true
				break
			}
		}
		if !hasAnyDirectSourcePerm {
			var fallback []string
			for _, dstID := range dsts {
				if dstID != "" && libByItem[dstID] != "" {
					fallback = append(fallback, dstID)
				}
			}
			return fallback
		}
	}
	return nil
}

func writebackUnionBookMappingsTx(ctx context.Context, tx *sql.Tx, unionToDst map[string][]string, allMapped map[string][]string, deletingBooks map[string]struct{}) error {
	if len(unionToDst) == 0 {
		return nil
	}
	unionIDs := make([]string, 0, len(unionToDst))
	for uid := range unionToDst {
		unionIDs = append(unionIDs, uid)
	}
	slices.Sort(unionIDs)

	var libByBook map[string]string
	ensureLibByBook := func() (map[string]string, error) {
		if libByBook != nil {
			return libByBook, nil
		}
		bookIDSet := make(map[string]struct{}, len(unionIDs)*2)
		allBookIDs := make([]string, 0, len(unionIDs)*2)
		for _, uid := range unionIDs {
			if _, dup := bookIDSet[uid]; !dup {
				bookIDSet[uid] = struct{}{}
				allBookIDs = append(allBookIDs, uid)
			}
			for _, dstID := range unionToDst[uid] {
				if _, dup := bookIDSet[dstID]; !dup {
					bookIDSet[dstID] = struct{}{}
					allBookIDs = append(allBookIDs, dstID)
				}
			}
			for _, srcID := range allMapped[uid] {
				if _, dup := bookIDSet[srcID]; !dup {
					bookIDSet[srcID] = struct{}{}
					allBookIDs = append(allBookIDs, srcID)
				}
			}
		}
		slices.Sort(allBookIDs)
		loaded := make(map[string]string, len(allBookIDs))
		for _, chunk := range chunkStrings(allBookIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT id, library_id FROM books WHERE id IN (?...)`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var bid, lid string
					if err := rows.Scan(&bid, &lid); err != nil {
						return err
					}
					loaded[bid] = lid
				}
				return rows.Err()
			}(); err != nil {
				return nil, err
			}
		}
		libByBook = loaded
		return libByBook, nil
	}

	// 1. ReadLists (readlist_books) with owner library permission filtering
	//    and deterministic contiguous position compaction.
	var hasRL int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM readlist_books)`).Scan(&hasRL); err != nil {
		return err
	}
	if hasRL != 0 {
		rlOwner := make(map[string]string)
		var affectedRLs []string
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT DISTINCT rb.readlist_id, r.user_id
FROM readlist_books rb
JOIN readlists r ON r.id=rb.readlist_id
WHERE rb.book_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var rlID, ownerID string
					if err := rows.Scan(&rlID, &ownerID); err != nil {
						return err
					}
					if _, seen := rlOwner[rlID]; !seen {
						rlOwner[rlID] = ownerID
						affectedRLs = append(affectedRLs, rlID)
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(affectedRLs) > 0 {
			slices.Sort(affectedRLs)
			ownerIDs := make([]string, 0, len(affectedRLs))
			for _, rlID := range affectedRLs {
				ownerIDs = append(ownerIDs, rlOwner[rlID])
			}
			perms, err := loadOwnerLibraryPermissionsTx(ctx, tx, ownerIDs)
			if err != nil {
				return err
			}
			bookLibs, err := ensureLibByBook()
			if err != nil {
				return err
			}

			type rlItemRow struct {
				bookID string
				pos    int
			}
			itemsByRL := make(map[string][]rlItemRow, len(affectedRLs))
			for _, chunk := range chunkStrings(affectedRLs, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, rlID := range chunk {
					args[i] = rlID
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT readlist_id, book_id, position
FROM readlist_books
WHERE readlist_id IN (?...)
ORDER BY readlist_id ASC, position ASC, book_id ASC`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var rlID, bid string
						var pos int
						if err := rows.Scan(&rlID, &bid, &pos); err != nil {
							return err
						}
						itemsByRL[rlID] = append(itemsByRL[rlID], rlItemRow{bookID: bid, pos: pos})
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO readlist_books(readlist_id,book_id,position)
VALUES(?,?,?)
ON CONFLICT(readlist_id,book_id) DO UPDATE SET position=excluded.position`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, rlID := range affectedRLs {
				ownerID := rlOwner[rlID]
				existing := itemsByRL[rlID]
				existingPos := make(map[string]int, len(existing))
				for _, item := range existing {
					existingPos[item.bookID] = item.pos
				}
				seen := make(map[string]struct{}, len(existing)*2)
				finalIDs := make([]string, 0, len(existing)*2)
				expandedAny := false
				appendUnique := func(id string) {
					if _, dup := seen[id]; dup {
						return
					}
					seen[id] = struct{}{}
					finalIDs = append(finalIDs, id)
				}
				for _, item := range existing {
					_, isDeleting := deletingBooks[item.bookID]
					if !isDeleting {
						appendUnique(item.bookID)
					}
					if dsts, ok := unionToDst[item.bookID]; ok {
						targets := selectUnionWritebackTargets(ownerID, item.bookID, dsts, allMapped[item.bookID], bookLibs, perms)
						for _, dstID := range targets {
							expandedAny = true
							appendUnique(dstID)
						}
					}
				}
				if !expandedAny {
					continue
				}
				for newPos, bid := range finalIDs {
					if oldPos, wasExisting := existingPos[bid]; wasExisting && oldPos == newPos {
						continue
					}
					if _, err := stmt.ExecContext(ctx, rlID, bid, newPos); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 1b. Kobo dismissed items (kobo_device_dismissed_items) writeback to departing/physical sources
	//     reusing the three-branch owner library permission filter via kobo_devices.user_id.
	var hasDismissed int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_device_dismissed_items WHERE item_type='comic')`).Scan(&hasDismissed); err != nil {
		return err
	}
	if hasDismissed != 0 {
		type dismissedRow struct {
			deviceID    string
			ownerID     string
			unionBookID string
			dismissedAt int64
		}
		var dismissedRows []dismissedRow
		deletingDismissedSet := make(map[string]struct{})
		var deletingDismissedIDs []string
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT dm.device_id, d.user_id, dm.item_id, dm.dismissed_at
FROM kobo_device_dismissed_items dm
JOIN kobo_devices d ON d.id=dm.device_id
WHERE dm.item_type='comic' AND dm.item_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var row dismissedRow
					if err := rows.Scan(&row.deviceID, &row.ownerID, &row.unionBookID, &row.dismissedAt); err != nil {
						return err
					}
					dismissedRows = append(dismissedRows, row)
					if _, isDeleting := deletingBooks[row.unionBookID]; isDeleting {
						if _, dup := deletingDismissedSet[row.unionBookID]; !dup {
							deletingDismissedSet[row.unionBookID] = struct{}{}
							deletingDismissedIDs = append(deletingDismissedIDs, row.unionBookID)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(dismissedRows) > 0 {
			ownerIDs := make([]string, 0, len(dismissedRows))
			for _, row := range dismissedRows {
				ownerIDs = append(ownerIDs, row.ownerID)
			}
			dismissedPerms, err := loadOwnerLibraryPermissionsTx(ctx, tx, ownerIDs)
			if err != nil {
				return err
			}
			bookLibs, err := ensureLibByBook()
			if err != nil {
				return err
			}
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
VALUES(?,'comic',?,?)
ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
  dismissed_at=CASE WHEN excluded.dismissed_at > kobo_device_dismissed_items.dismissed_at
                    THEN excluded.dismissed_at ELSE kobo_device_dismissed_items.dismissed_at END`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, row := range dismissedRows {
				targets := selectUnionWritebackTargets(row.ownerID, row.unionBookID, unionToDst[row.unionBookID], allMapped[row.unionBookID], bookLibs, dismissedPerms)
				for _, dstID := range targets {
					if dstID == "" {
						continue
					}
					if _, err := stmt.ExecContext(ctx, row.deviceID, dstID, row.dismissedAt); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
		for _, chunk := range chunkStrings(deletingDismissedIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if _, err := tx.ExecContext(ctx,
				ExpandInPlaceholders(`DELETE FROM kobo_device_dismissed_items WHERE item_type='comic' AND item_id IN (?...)`, len(chunk)),
				args...); err != nil {
				return err
			}
		}
	}

	// 2. book_cover_candidates (source_id='manual', cover_kind='imported_file', or
	//    candidates attached to manual/agent bound volumes such as cover_kind='bangumi').
	// Run BEFORE book_source_bindings and book_metadata writeback so physical sources'
	// original manual/agent bindings are respected.
	var hasCovers int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM book_cover_candidates)`).Scan(&hasCovers); err != nil {
		return err
	}
	if hasCovers != 0 {
		var covers []BookCoverCandidate
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, 0, len(chunk)+2)
			for _, uid := range chunk {
				args = append(args, uid)
			}
			args = append(args, CoverCandidateSourceManual, CoverKindImportedFile)
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT c.book_id,c.source_id,c.series_entry_id,c.entry_id,c.cover_kind,c.cover_ref,c.is_nsfw,c.nsfw_known,c.rank_order,c.source_generation,c.updated_at
FROM book_cover_candidates c
WHERE c.book_id IN (?...)
  AND (
    c.source_id=?
    OR c.cover_kind=?
    OR EXISTS (
      SELECT 1 FROM book_metadata bm
      WHERE bm.book_id=c.book_id AND bm.match_origin IN ('manual','agent')
    )
    OR EXISTS (
      SELECT 1 FROM book_source_bindings bb
      WHERE bb.book_id=c.book_id AND bb.source_id=c.source_id AND bb.match_origin IN ('manual','agent')
    )
  )
ORDER BY c.book_id, c.rank_order, c.source_id`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanBookCoverCandidate(rows)
					if err != nil {
						return err
					}
					covers = append(covers, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(covers) > 0 {
			manualStmt, err := tx.PrepareContext(ctx,
				`INSERT OR IGNORE INTO book_cover_candidates(`+bookCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
			if err != nil {
				return err
			}
			defer manualStmt.Close()
			importedStmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_cover_candidates(`+bookCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(book_id,source_id) DO UPDATE SET
 series_entry_id=excluded.series_entry_id,
 entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,
 cover_ref=excluded.cover_ref,
 is_nsfw=excluded.is_nsfw,
 nsfw_known=excluded.nsfw_known,
 rank_order=excluded.rank_order,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE book_cover_candidates.cover_kind<>'imported_file'
  AND NOT EXISTS (
    SELECT 1 FROM book_source_bindings b
    WHERE b.book_id=book_cover_candidates.book_id
      AND b.source_id=book_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer importedStmt.Close()
			matchedStmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_cover_candidates(`+bookCoverCandidateColumns+`)
SELECT ?,?,?,?,?,?,?,?,?,?,?
WHERE NOT EXISTS (
  SELECT 1 FROM book_metadata bm
  WHERE bm.book_id=? AND bm.match_origin IN ('manual','agent','manual_unmatched')
)
ON CONFLICT(book_id,source_id) DO UPDATE SET
 series_entry_id=excluded.series_entry_id,
 entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,
 cover_ref=excluded.cover_ref,
 is_nsfw=excluded.is_nsfw,
 nsfw_known=excluded.nsfw_known,
 rank_order=excluded.rank_order,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE book_cover_candidates.cover_kind<>'imported_file'
  AND NOT EXISTS (
    SELECT 1 FROM book_source_bindings b
    WHERE b.book_id=book_cover_candidates.book_id
      AND b.source_id=book_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer matchedStmt.Close()
			clearStaleBangumiStmt, err := tx.PrepareContext(ctx, `
DELETE FROM book_cover_candidates
WHERE book_id=? AND cover_kind=? AND source_id<>?
  AND NOT EXISTS (
    SELECT 1 FROM book_metadata bm
    WHERE bm.book_id=book_cover_candidates.book_id AND bm.match_origin IN ('manual','agent','manual_unmatched')
  )
  AND NOT EXISTS (
    SELECT 1 FROM book_source_bindings b
    WHERE b.book_id=book_cover_candidates.book_id
      AND b.source_id=book_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer clearStaleBangumiStmt.Close()
			for _, c := range covers {
				for _, dstID := range unionToDst[c.BookID] {
					var execErr error
					switch {
					case c.SourceID == CoverCandidateSourceManual:
						_, execErr = manualStmt.ExecContext(ctx,
							dstID, c.SourceID, c.SeriesEntryID, c.EntryID, c.CoverKind, c.CoverRef,
							c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt)
					case c.CoverKind == CoverKindImportedFile:
						_, execErr = importedStmt.ExecContext(ctx,
							dstID, c.SourceID, c.SeriesEntryID, c.EntryID, c.CoverKind, c.CoverRef,
							c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt)
					default:
						if c.CoverKind == CoverKindBangumi {
							if _, err := clearStaleBangumiStmt.ExecContext(ctx, dstID, CoverKindBangumi, c.SourceID); err != nil {
								return err
							}
						}
						_, execErr = matchedStmt.ExecContext(ctx,
							dstID, c.SourceID, c.SeriesEntryID, c.EntryID, c.CoverKind, c.CoverRef,
							c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt, dstID)
					}
					if execErr != nil {
						return execErr
					}
				}
			}
			_ = manualStmt.Close()
			_ = importedStmt.Close()
			_ = matchedStmt.Close()
			_ = clearStaleBangumiStmt.Close()
		}
	}

	// 3. book_source_bindings (manual/agent).
	var hasBindings int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM book_source_bindings WHERE match_origin IN ('manual','agent'))`).Scan(&hasBindings); err != nil {
		return err
	}
	if hasBindings != 0 {
		var bindings []BookSourceBinding
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT `+bookSourceBindingColumns+` FROM book_source_bindings WHERE match_origin IN ('manual','agent') AND book_id IN (?...) ORDER BY book_id, source_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanBookSourceBinding(rows)
					if err != nil {
						return err
					}
					bindings = append(bindings, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(bindings) > 0 {
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_source_bindings(`+bookSourceBindingColumns+`) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(book_id,source_id) DO UPDATE SET
 series_entry_id=excluded.series_entry_id,
 entry_id=excluded.entry_id,
 match_origin=excluded.match_origin,
 confidence=excluded.confidence,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE book_source_bindings.match_origin NOT IN ('manual','agent')`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, b := range bindings {
				for _, dstID := range unionToDst[b.BookID] {
					if _, err := stmt.ExecContext(ctx,
						dstID, b.SourceID, b.SeriesEntryID, b.EntryID, b.MatchOrigin, b.Confidence, b.SourceGeneration, b.UpdatedAt); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 4. book_metadata (locked fields, explicit_empty, manual/agent bindings, custom cover).
	var unionMetas []BookMetadata
	for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT `+bookMetadataColumns+` FROM book_metadata
WHERE (
  title_lock=1 OR summary_lock=1 OR number_lock=1 OR number_sort_lock=1 OR
  release_date_lock=1 OR isbn_lock=1 OR authors_lock=1 OR tags_lock=1 OR links_lock=1 OR
  explicit_empty<>0 OR
  match_origin IN ('manual','agent','manual_unmatched') OR
  custom_cover_path<>'' OR custom_cover_url<>'' OR
  (cover_source<>'' AND cover_source<>'auto')
) AND book_id IN (?...) ORDER BY book_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanBookMetadata(rows)
				if err != nil {
					return err
				}
				unionMetas = append(unionMetas, m)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	if len(unionMetas) == 0 {
		return nil
	}

	dstSet := make(map[string]struct{})
	var dstIDs []string
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.BookID] {
			if _, dup := dstSet[dstID]; !dup {
				dstSet[dstID] = struct{}{}
				dstIDs = append(dstIDs, dstID)
			}
		}
	}
	slices.Sort(dstIDs)

	physMeta := make(map[string]BookMetadata, len(dstIDs))
	for _, chunk := range chunkStrings(dstIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT `+bookMetadataColumns+` FROM book_metadata WHERE book_id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanBookMetadata(rows)
				if err != nil {
					return err
				}
				physMeta[m.BookID] = m
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	var missingMetaIDs []string
	for _, dstID := range dstIDs {
		if _, ok := physMeta[dstID]; !ok {
			missingMetaIDs = append(missingMetaIDs, dstID)
		}
	}
	physExists := make(map[string]bool, len(missingMetaIDs))
	for _, chunk := range chunkStrings(missingMetaIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id FROM books WHERE id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bid string
				if err := rows.Scan(&bid); err != nil {
					return err
				}
				physExists[bid] = true
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	stmt, err := tx.PrepareContext(ctx, upsertBookMetadataSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := nowText()
	var nsfwDstBookIDs []string
	nsfwDstBookSeen := make(map[string]struct{})
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.BookID] {
			dst, ok := physMeta[dstID]
			if !ok {
				if !physExists[dstID] {
					continue
				}
				dst = BookMetadata{BookID: dstID, CoverSource: CoverSourceAuto}
			}
			if mergeUnionBookMetadataWriteback(&dst, um) {
				if err := execBookMetadataUpsert(ctx, stmt, dst, now); err != nil {
					return err
				}
				physMeta[dstID] = dst
			}
			if dst.BgmIsNSFW {
				if _, dup := nsfwDstBookSeen[dstID]; !dup {
					nsfwDstBookSeen[dstID] = struct{}{}
					nsfwDstBookIDs = append(nsfwDstBookIDs, dstID)
				}
			}
		}
	}
	if len(nsfwDstBookIDs) > 0 {
		slices.Sort(nsfwDstBookIDs)
		physSeriesSeen := make(map[string]struct{})
		var physSeriesIDs []string
		for _, chunk := range chunkStrings(nsfwDstBookIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT DISTINCT series_id FROM books WHERE id IN (?...)`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var sid string
					if err := rows.Scan(&sid); err != nil {
						return err
					}
					if sid != "" {
						if _, dup := physSeriesSeen[sid]; !dup {
							physSeriesSeen[sid] = struct{}{}
							physSeriesIDs = append(physSeriesIDs, sid)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		slices.Sort(physSeriesIDs)
		for _, chunk := range chunkStrings(physSeriesIDs, sqlInChunkSize) {
			stubArgs := make([]any, 0, 1+len(chunk))
			stubArgs = append(stubArgs, now)
			for _, sid := range chunk {
				stubArgs = append(stubArgs, sid)
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT OR IGNORE INTO series_metadata(series_id, is_nsfw, updated_at)
SELECT id, 1, ? FROM series WHERE id IN (?...)`, len(chunk)), stubArgs...); err != nil {
				return err
			}
			updArgs := make([]any, 0, 1+len(chunk))
			updArgs = append(updArgs, now)
			for _, sid := range chunk {
				updArgs = append(updArgs, sid)
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE series_metadata SET is_nsfw=1, updated_at=?
WHERE nsfw_lock=0 AND is_nsfw=0 AND series_id IN (?...)`, len(chunk)), updArgs...); err != nil {
				return err
			}
		}
	}
	return nil
}
