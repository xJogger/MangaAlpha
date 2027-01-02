package database_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
)

// syncRefUnionFromMembers recomputes expected union series/books purely in memory from
// refCatalogModel's enabled member libraries, then resolves DB IDs and asserts structural parity.
func (e *simEnv) syncRefUnionFromMembers() error {
	if !e.ref.unionCreated {
		return nil
	}
	expectedSeries := make(map[string]*refUnionSeries)
	for _, memberID := range e.ref.unionMembers {
		lib := e.ref.libs[memberID]
		if !lib.created || !lib.enabled {
			continue
		}
		for sKey, s := range lib.series {
			us, ok := expectedSeries[sKey]
			if !ok {
				us = &refUnionSeries{
					key:    sKey,
					name:   s.name,
					isNSFW: s.isNSFW,
					books:  map[string]*refUnionBook{},
				}
				expectedSeries[sKey] = us
			} else if s.isNSFW {
				us.isNSFW = true
			}
			for _, b := range s.books {
				fKey := sKey + "\x00" + b.name
				ub, bExists := us.books[fKey]
				if !bExists {
					ub = &refUnionBook{
						seriesKey: sKey,
						fileKey:   fKey,
						name:      b.name,
						size:      b.size,
						winLibID:  memberID,
						winBookID: b.dbID,
						sourceIDs: []string{b.dbID},
					}
					us.books[fKey] = ub
				} else {
					ub.sourceIDs = append(ub.sourceIDs, b.dbID)
				}
			}
		}
	}

	// Query union series & books from DB and verify exact 1:1 structural match against ref.
	if err := e.ensureUnionSyncStmts(); err != nil {
		return err
	}
	sRows, err := e.stmtUnionSeries.QueryContext(e.ctx, e.ref.unionID)
	if err != nil {
		return err
	}
	defer func() { _ = sRows.Close() }()
	seenSeries := 0
	for sRows.Next() {
		var sid, cid string
		var nsfwInt int
		if err := sRows.Scan(&sid, &cid, &nsfwInt); err != nil {
			return err
		}
		us, ok := expectedSeries[cid]
		if !ok {
			return fmt.Errorf("union DB has unexpected series cid=%q (id=%s)", cid, sid)
		}
		if (nsfwInt != 0) != us.isNSFW {
			return fmt.Errorf("union series %q is_nsfw=%v, model wants %v", cid, nsfwInt != 0, us.isNSFW)
		}
		us.dbID = sid
		seenSeries++
	}
	if err := sRows.Err(); err != nil {
		return err
	}
	if seenSeries != len(expectedSeries) {
		return fmt.Errorf("union series count=%d, model wants %d", seenSeries, len(expectedSeries))
	}

	bRows, err := e.stmtUnionBooks.QueryContext(e.ctx, e.ref.unionID)
	if err != nil {
		return err
	}
	defer func() { _ = bRows.Close() }()
	expectedBookCount := 0
	for _, us := range expectedSeries {
		expectedBookCount += len(us.books)
	}
	seenBooks := 0
	for bRows.Next() {
		var bid, sid, fid string
		var size int64
		if err := bRows.Scan(&bid, &sid, &fid, &size); err != nil {
			return err
		}
		sKey, _, _ := strings.Cut(fid, "\x00")
		us, ok := expectedSeries[sKey]
		if !ok {
			return fmt.Errorf("union DB has book %s with unknown seriesKey %q", bid, sKey)
		}
		ub, ok := us.books[fid]
		if !ok {
			return fmt.Errorf("union DB has unexpected book file_id=%q", fid)
		}
		if size != ub.size {
			return fmt.Errorf("union book %q size=%d, model winner(%s) wants %d", fid, size, ub.winLibID, ub.size)
		}
		ub.dbID = bid
		ub.seriesDBID = sid
		seenBooks++
	}
	if err := bRows.Err(); err != nil {
		return err
	}
	if seenBooks != expectedBookCount {
		return fmt.Errorf("union book count=%d, model wants %d", seenBooks, expectedBookCount)
	}

	// Merge member reading progress into union book progress in refCatalogModel
	// using the exact newest-updatedAt + tombstone rule (INVARIANT §4.3).
	for _, us := range expectedSeries {
		for _, ub := range us.books {
			for _, userID := range []string{database.PrimaryAdminUserID, simReaderID} {
				var best *refProgress
				var maxTomb int64
				if prev, ok := e.ref.progress[refUserBookKey{userID: userID, bookID: ub.dbID}]; ok {
					if prev.tombstoneNano > maxTomb {
						maxTomb = prev.tombstoneNano
					}
					if prev.exists {
						cp := *prev
						best = &cp
					}
				}
				for _, srcID := range ub.sourceIDs {
					if sp, ok := e.ref.progress[refUserBookKey{userID: userID, bookID: srcID}]; ok {
						if sp.tombstoneNano > maxTomb {
							maxTomb = sp.tombstoneNano
						}
						if sp.exists && (best == nil || sp.updatedAtNano > best.updatedAtNano) {
							cp := *sp
							best = &cp
						}
					}
				}
				dst := e.ref.progressOf(userID, ub.dbID)
				dst.tombstoneNano = maxTomb
				if best != nil && best.updatedAtNano > maxTomb {
					dst.exists = true
					dst.page = best.page
					dst.completed = best.completed
					dst.updatedAtNano = best.updatedAtNano
				} else {
					dst.exists = false
				}
			}
		}
	}

	e.ref.unionSeries = expectedSeries
	return nil
}

func (e *simEnv) actMutateUnionLayers(act simAction) error {
	var physCreated []string
	for _, lid := range simPhysicalBaseLibs {
		if e.ref.libs[lid].created {
			physCreated = append(physCreated, lid)
		}
	}
	var virtCreated []string
	for _, lid := range simVirtualBaseLibs {
		if e.ref.libs[lid].created {
			virtCreated = append(virtCreated, lid)
		}
	}

	// Verify 100% rejection whenever a virtual library (remote_ma / suwayomi) attempts to enter a Union.
	if len(virtCreated) > 0 {
		virtID := virtCreated[act.ParamA%len(virtCreated)]
		badMembers := []string{virtID}
		if len(physCreated) > 0 {
			badMembers = append([]string{physCreated[0]}, virtID)
		}
		if !e.ref.unionCreated {
			if _, _, err := e.store.CreateUnionLibrary(e.ctx, "RejectedVirtUnion", true, badMembers); !errors.Is(err, database.ErrUnionVirtualMember) {
				return fmt.Errorf("CreateUnionLibrary(%v) = %v, want ErrUnionVirtualMember", badMembers, err)
			}
		} else {
			if _, _, err := e.store.UpdateUnionLibrary(e.ctx, e.ref.unionID, nil, nil, badMembers); !errors.Is(err, database.ErrUnionVirtualMember) {
				return fmt.Errorf("UpdateUnionLibrary(%v) = %v, want ErrUnionVirtualMember", badMembers, err)
			}
		}
	}

	if len(physCreated) == 0 {
		return nil
	}

	// Deterministic physical subset & priority permutation from act.Mask and act.ParamA (up to 3 physical layers).
	members := make([]string, 0, len(physCreated))
	for i, lid := range physCreated {
		if (act.Mask>>uint(i))&1 == 1 {
			members = append(members, lid)
		}
	}
	if len(members) == 0 {
		members = append(members, physCreated[act.ParamA%len(physCreated)])
	}
	shift := act.ParamB % len(members)
	members = append(members[shift:], members[:shift]...)

	if !e.ref.unionCreated {
		uLib, _, err := e.store.CreateUnionLibrary(e.ctx, "SimUnion", true, members)
		if err != nil {
			return fmt.Errorf("CreateUnionLibrary(%v): %w", members, err)
		}
		e.ref.unionCreated = true
		e.ref.unionID = uLib.ID
		e.ref.unionEnabled = true
		e.ref.unionMembers = slices.Clone(members)
		e.invalidateReaderCtx()
		return e.syncRefUnionFromMembers()
	}

	switch act.ParamA % 3 {
	case 0:
		if _, _, err := e.store.UpdateUnionLibrary(e.ctx, e.ref.unionID, nil, nil, members); err != nil {
			return fmt.Errorf("UpdateUnionLibrary(members=%v): %w", members, err)
		}
		e.ref.unionMembers = slices.Clone(members)
		e.invalidateReaderCtx()
	case 1:
		nextEn := !e.ref.unionEnabled
		if _, _, err := e.store.UpdateUnionLibrary(e.ctx, e.ref.unionID, nil, &nextEn, nil); err != nil {
			return fmt.Errorf("UpdateUnionLibrary(enabled=%v): %w", nextEn, err)
		}
		e.ref.unionEnabled = nextEn
		e.invalidateReaderCtx()
	default:
		if _, err := e.store.RefreshUnionLibrary(e.ctx, e.ref.unionID); err != nil {
			return fmt.Errorf("RefreshUnionLibrary: %w", err)
		}
	}
	return e.syncRefUnionFromMembers()
}

func (e *simEnv) pickLiveBook(idx int) (bookID, seriesID string, ok bool) {
	type cand struct{ bookID, seriesID string }
	var all []cand
	if e.ref.unionCreated && e.ref.unionEnabled {
		for _, us := range e.ref.unionSeries {
			for _, ub := range us.books {
				all = append(all, cand{ub.dbID, ub.seriesDBID})
			}
		}
	}
	for _, lid := range simBaseLibs {
		lib := e.ref.libs[lid]
		if !lib.created || !lib.enabled || e.ref.isUnionMember(lid) {
			continue
		}
		for _, s := range lib.series {
			for _, b := range s.books {
				all = append(all, cand{b.dbID, b.seriesDBID})
			}
		}
	}
	if len(all) == 0 {
		return "", "", false
	}
	slices.SortFunc(all, func(a, b cand) int { return strings.Compare(a.bookID, b.bookID) })
	picked := all[idx%len(all)]
	return picked.bookID, picked.seriesID, true
}

func (e *simEnv) actSaveReadProgress(act simAction) error {
	bookID, seriesID, ok := e.pickLiveBook(act.ParamA)
	if !ok {
		return nil
	}
	book := database.Book{ID: bookID, SeriesID: seriesID}
	rCtx, err := e.readerCtx()
	if err != nil {
		return err
	}

	// Sub-mode A: out-of-order stale RFC3339Nano replay must be rejected with ErrStaleBookProgressWrite.
	if act.FlagA {
		userID := database.PrimaryAdminUserID
		uCtx := e.adminCtx()
		if act.UserIdx == 1 {
			userID = simReaderID
			uCtx = rCtx
		}
		cur := e.ref.progressOf(userID, bookID)
		refNano := max(cur.updatedAtNano, cur.tombstoneNano)
		if refNano > 0 {
			staleTime := time.Unix(0, refNano).UTC().Add(-10 * time.Second)
			stalePage := 1
			done := false
			staleCtx := database.WithBookProgressClientUpdatedAt(uCtx, staleTime)
			if err := e.store.UpdateBookReadProgress(staleCtx, book, &done, &stalePage); !errors.Is(err, database.ErrStaleBookProgressWrite) {
				return fmt.Errorf("stale RFC3339Nano write (%s/%s) err=%v, want ErrStaleBookProgressWrite", userID, bookID, err)
			}
			return nil
		}
	}

	// Sub-mode B: concurrent admin + reader_sub writes on the exact same book.
	if act.FlagB {
		pageAdmin := (act.ParamA % 15) + 1
		pageReader := (act.ParamB % 15) + 1
		doneAdmin := act.ParamA%5 == 0
		doneReader := act.ParamB%5 == 0
		var resAdmin, resReader database.BookReadProgressWriteResult
		var errAdmin, errReader error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			resAdmin, errAdmin = e.store.UpdateBookReadProgressWithResult(e.adminCtx(), book, &doneAdmin, &pageAdmin)
		}()
		go func() {
			defer wg.Done()
			resReader, errReader = e.store.UpdateBookReadProgressWithResult(rCtx, book, &doneReader, &pageReader)
		}()
		wg.Wait()
		if errAdmin != nil {
			return fmt.Errorf("concurrent admin progress write: %w", errAdmin)
		}
		if errReader != nil {
			return fmt.Errorf("concurrent reader_sub progress write: %w", errReader)
		}
		e.recordProgressWriteInRef(database.PrimaryAdminUserID, bookID, pageAdmin, resAdmin.Completed, resAdmin.UpdatedAt.UnixNano())
		e.recordProgressWriteInRef(simReaderID, bookID, pageReader, resReader.Completed, resReader.UpdatedAt.UnixNano())
		return nil
	}

	// Sub-mode C: single user fresh progress write.
	userID := database.PrimaryAdminUserID
	uCtx := e.adminCtx()
	if act.UserIdx == 1 {
		userID = simReaderID
		uCtx = rCtx
	}
	page := (act.ParamB % 15) + 1
	done := act.ParamB%6 == 0
	res, err := e.store.UpdateBookReadProgressWithResult(uCtx, book, &done, &page)
	if err != nil {
		return fmt.Errorf("UpdateBookReadProgress(%s/%s): %w", userID, bookID, err)
	}
	e.recordProgressWriteInRef(userID, bookID, page, res.Completed, res.UpdatedAt.UnixNano())
	return nil
}

func (e *simEnv) recordProgressWriteInRef(userID, bookID string, page int, completed bool, updatedNano int64) {
	apply := func(bid string) {
		p := e.ref.progressOf(userID, bid)
		p.exists = true
		p.page = page
		p.completed = completed
		p.updatedAtNano = updatedNano
		p.tombstoneNano = 0
	}
	apply(bookID)
	for _, srcID := range e.ref.unionBookSourcesFor(bookID) {
		apply(srcID)
	}
}

func (e *simEnv) actClearProgressTombstone(act simAction) error {
	bookID, seriesID, ok := e.pickLiveBook(act.ParamA)
	if !ok {
		return nil
	}
	userID := database.PrimaryAdminUserID
	uCtx := e.adminCtx()
	if act.UserIdx == 1 {
		var err error
		uCtx, err = e.readerCtx()
		if err != nil {
			return err
		}
		userID = simReaderID
	}

	if err := e.store.DeleteBookReadProgress(uCtx, bookID); err != nil {
		return fmt.Errorf("DeleteBookReadProgress(%s/%s): %w", userID, bookID, err)
	}

	// Read committed tombstone timestamp from DB (only exists if progress existed prior to delete).
	var rawTomb string
	var tombNano int64
	if err := e.store.DB().QueryRowContext(e.ctx,
		`SELECT deleted_at FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`,
		userID, bookID).Scan(&rawTomb); err == nil {
		if ts, parseErr := time.Parse(time.RFC3339Nano, rawTomb); parseErr == nil {
			tombNano = ts.UnixNano()
		}
	}

	clearInRef := func(bid string) {
		p := e.ref.progressOf(userID, bid)
		if p.exists && tombNano > 0 {
			p.tombstoneNano = tombNano
		}
		p.exists = false
		p.page = 0
		p.completed = false
	}
	clearInRef(bookID)
	for _, srcID := range e.ref.unionBookSourcesFor(bookID) {
		clearInRef(srcID)
	}

	// Verify late stale replay older than tombstone NEVER resurrects deleted progress!
	if tombNano > 0 {
		staleCtx := database.WithBookProgressClientUpdatedAt(uCtx, time.Unix(0, tombNano).UTC().Add(-5*time.Second))
		stalePage := 9
		done := false
		if err := e.store.UpdateBookReadProgress(staleCtx, database.Book{ID: bookID, SeriesID: seriesID}, &done, &stalePage); !errors.Is(err, database.ErrStaleBookProgressWrite) {
			return fmt.Errorf("late stale write after tombstone (%s/%s) err=%v, want ErrStaleBookProgressWrite", userID, bookID, err)
		}
		if _, found, err := e.store.BookReadProgress(uCtx, bookID); err != nil || found {
			return fmt.Errorf("stale replay resurrected tombstoned progress: found=%v err=%v", found, err)
		}
	}
	return nil
}

func (e *simEnv) actDeleteAndRestoreUD03(act simAction) error {
	if act.FlagA {
		return e.actDeleteAndRestoreSuwayomiZeroSize()
	}
	return e.actDeleteAndRestorePhysicalUD03(act.FlagB)
}

// actDeleteAndRestorePhysicalUD03 deletes a local book carrying both admin/reader_sub progress
// and manual locked metadata, verifies UD-03 retention, re-adds the book, and exercises either
// sub-account progress-only restore or admin full restore.
func (e *simEnv) actDeleteAndRestorePhysicalUD03(subAccountOnly bool) error {
	lib := e.ref.libs[simLibLocal]
	if !lib.created || !lib.enabled || len(lib.series) == 0 {
		return nil
	}
	// Pick deterministic first local series & book.
	sKeys := make([]string, 0, len(lib.series))
	for k := range lib.series {
		sKeys = append(sKeys, k)
	}
	slices.Sort(sKeys)
	ser := lib.series[sKeys[0]]
	if len(ser.books) == 0 {
		return nil
	}
	fids := make([]string, 0, len(ser.books))
	for fid := range ser.books {
		fids = append(fids, fid)
	}
	slices.Sort(fids)
	bk := ser.books[fids[0]]

	rCtx, err := e.readerCtx()
	if err != nil {
		return err
	}
	// Seed distinct admin (page=5) & reader_sub (page=11) progress + manual locked book title
	// on the physical book so UD-03 capture is guaranteed non-blank.
	pAdmin, pReader := 5, 11
	notDone := false
	resA, err := e.store.UpdateBookReadProgressWithResult(e.adminCtx(), database.Book{ID: bk.dbID, SeriesID: ser.dbID}, &notDone, &pAdmin)
	if err != nil {
		return fmt.Errorf("UD-03 seed admin progress: %w", err)
	}
	resR, err := e.store.UpdateBookReadProgressWithResult(rCtx, database.Book{ID: bk.dbID, SeriesID: ser.dbID}, &notDone, &pReader)
	if err != nil {
		return fmt.Errorf("UD-03 seed reader progress: %w", err)
	}
	e.recordProgressWriteInRef(database.PrimaryAdminUserID, bk.dbID, pAdmin, resA.Completed, resA.UpdatedAt.UnixNano())
	e.recordProgressWriteInRef(simReaderID, bk.dbID, pReader, resR.Completed, resR.UpdatedAt.UnixNano())

	manualTitle := "CuratedUD03Title"
	titleLock := true
	if err := e.store.PatchBookMetadata(e.adminCtx(), bk.dbID, database.BookMetadataPatch{
		Title:     &manualTitle,
		TitleLock: &titleLock,
	}); err != nil {
		return fmt.Errorf("UD-03 PatchBookMetadata: %w", err)
	}

	// Build remaining files for ser (excluding bk) and delete bk via CommitScopedRefresh.
	rootName := filepath.Base(e.localRoot)
	var remaining []database.ScopedRefreshFile
	for _, ob := range ser.books {
		if ob.fileID == bk.fileID {
			continue
		}
		remaining = append(remaining, database.ScopedRefreshFile{
			FileID: ob.fileID, Name: ob.name, Size: ob.size,
			FileCreatedAt: e.nextModTime(), FileModifiedAt: e.nextModTime(),
		})
	}
	if _, err := e.store.CommitScopedRefresh(e.ctx, database.ScopedRefreshRequest{
		LibraryID: simLibLocal,
		Dirs: []database.ScopedRefreshDir{{
			ParentCID: ser.cid, DirName: ser.name, RelativePath: rootName + "/" + ser.key,
			ModifiedAt: e.nextModTime(), Files: remaining,
		}},
	}); err != nil {
		return fmt.Errorf("UD-03 delete CommitScopedRefresh: %w", err)
	}

	// Verify book was captured into retained_user_records!
	var retainedCount int
	if err := e.store.DB().QueryRowContext(e.ctx,
		`SELECT count(*) FROM retained_user_records WHERE record_kind='book' AND orig_book_id=?`, bk.dbID).Scan(&retainedCount); err != nil {
		return err
	}
	if retainedCount != 1 {
		return fmt.Errorf("UD-03 failed to retain deleted book %s (count=%d)", bk.dbID, retainedCount)
	}

	// Re-add the exact same book (new file_id so it gets a brand-new book ID!) in lib_local.
	readdedFileID := ser.key + "/re_" + strconv.Itoa(e.clockSeq+1) + "_" + bk.name
	readdedMod := e.nextModTime()
	e.writeLocalTrapFile(readdedFileID)
	readdedFiles := append(slices.Clone(remaining), database.ScopedRefreshFile{
		FileID: readdedFileID, Name: bk.name, Size: bk.size,
		FileCreatedAt: readdedMod, FileModifiedAt: readdedMod,
	})
	if _, err := e.store.CommitScopedRefresh(e.ctx, database.ScopedRefreshRequest{
		LibraryID: simLibLocal,
		Dirs: []database.ScopedRefreshDir{{
			ParentCID: ser.cid, DirName: ser.name, RelativePath: rootName + "/" + ser.key,
			ModifiedAt: readdedMod, Files: readdedFiles,
		}},
	}); err != nil {
		return fmt.Errorf("UD-03 re-add CommitScopedRefresh: %w", err)
	}

	// Sync upstream & ref model for lib_local (and union if member).
	if upSer, ok := e.ref.upstream[simLibLocal][ser.key]; ok {
		for oldFid, oldBook := range upSer.books {
			if oldFid == bk.fileID || oldBook.name == bk.name {
				delete(upSer.books, oldFid)
				if oldFid != readdedFileID {
					e.removeLocalTrapFile(oldFid)
				}
			}
		}
		upSer.books[readdedFileID] = &refUpstreamBook{
			fileID: readdedFileID, name: bk.name, size: bk.size, numberSort: bk.numberSort, modTime: readdedMod,
		}
	}
	delete(ser.books, bk.fileID)
	ser.books[readdedFileID] = &refBook{
		seriesKey: ser.key, libID: simLibLocal, fileID: readdedFileID, name: bk.name,
		size: bk.size, numberSort: bk.numberSort,
	}
	desired := make(map[string]*refUpstreamSeries, len(lib.series))
	for k, s := range lib.series {
		us := &refUpstreamSeries{
			key: s.key, cid: s.cid, name: s.name, relPath: s.relPath, isNSFW: s.isNSFW,
			books: make(map[string]*refUpstreamBook, len(s.books)),
		}
		for fid, b := range s.books {
			us.books[fid] = &refUpstreamBook{fileID: b.fileID, name: b.name, size: b.size, numberSort: b.numberSort}
		}
		desired[k] = us
	}
	if err := e.syncRefLibraryFromCommit(simLibLocal, desired); err != nil {
		return err
	}
	newPhysBook := lib.series[ser.key].books[readdedFileID]

	targetBookID := newPhysBook.dbID
	if e.ref.isUnionMember(simLibLocal) {
		if _, err := e.store.RefreshUnionLibrary(e.ctx, e.ref.unionID); err != nil {
			return fmt.Errorf("UD-03 RefreshUnionLibrary: %w", err)
		}
		if err := e.syncRefUnionFromMembers(); err != nil {
			return err
		}
		if !e.ref.unionEnabled {
			return nil
		}
		if us, ok := e.ref.unionSeries[ser.key]; ok {
			if ub, ok := us.books[ser.key+"\x00"+bk.name]; ok {
				targetBookID = ub.dbID
			}
		}
	}

	targetBook, err := e.store.BookByID(e.adminCtx(), targetBookID)
	if err != nil {
		return fmt.Errorf("UD-03 BookByID(%s): %w", targetBookID, err)
	}
	matches, err := e.store.MatchRetainedForBook(e.adminCtx(), targetBook)
	if err != nil {
		return fmt.Errorf("UD-03 MatchRetainedForBook(%s): %w", targetBookID, err)
	}
	var targetMatch []database.RetainedEntityMatch
	for _, m := range matches {
		if m.Record.OrigBookID == bk.dbID {
			targetMatch = append(targetMatch, m)
		}
	}
	if len(targetMatch) == 0 {
		return fmt.Errorf("UD-03 MatchRetainedForBook did not match retained record for %s (matches=%d)", bk.dbID, len(matches))
	}

	if subAccountOnly {
		// Sub-account restores ONLY own progress; admin progress & manual metadata must remain untouched!
		adminBefore, hasAdminBefore, err := e.store.BookReadProgress(e.adminCtx(), targetBookID)
		if err != nil {
			return err
		}
		metaBefore, _, err := e.store.BookMetadataByID(e.adminCtx(), targetBookID)
		if err != nil {
			return err
		}
		if _, err := e.store.RestoreRetainedRecordsForUser(rCtx, simReaderID, false, targetMatch, nil); err != nil {
			return fmt.Errorf("UD-03 sub-account restore: %w", err)
		}
		gotR, okR, err := e.store.BookReadProgress(rCtx, targetBookID)
		if err != nil || !okR || gotR.Page == nil || *gotR.Page != pReader {
			return fmt.Errorf("UD-03 sub-account progress not restored: got=%+v ok=%v err=%v want page=%d", gotR, okR, err, pReader)
		}
		adminAfter, hasAdminAfter, err := e.store.BookReadProgress(e.adminCtx(), targetBookID)
		if err != nil {
			return err
		}
		if hasAdminAfter != hasAdminBefore || (hasAdminAfter && adminAfter.Page != nil && adminBefore.Page != nil && *adminAfter.Page != *adminBefore.Page) {
			return fmt.Errorf("UD-03 sub-account restore tampered with admin progress: before=%+v after=%+v", adminBefore, adminAfter)
		}
		metaAfter, _, err := e.store.BookMetadataByID(e.adminCtx(), targetBookID)
		if err != nil {
			return err
		}
		if metaAfter.Title != metaBefore.Title {
			return fmt.Errorf("UD-03 sub-account restore tampered with book manual metadata: %q -> %q", metaBefore.Title, metaAfter.Title)
		}
		e.recordProgressWriteInRef(simReaderID, targetBookID, pReader, gotR.Completed, gotR.UpdatedAt.UnixNano())
		return nil
	}

	// Admin full restore: restores manual metadata + all retained users' progress (including
	// any prior progress merged into the same retained record by UD-03 dedup).
	if _, err := e.store.RestoreRetainedRecordsForUser(e.adminCtx(), database.PrimaryAdminUserID, true, targetMatch, nil); err != nil {
		return fmt.Errorf("UD-03 admin restore: %w", err)
	}
	gotA, okA, err := e.store.BookReadProgress(e.adminCtx(), targetBookID)
	if err != nil || !okA || gotA.Page == nil || *gotA.Page != pAdmin {
		return fmt.Errorf("UD-03 admin progress not restored: got=%+v ok=%v err=%v want page=%d", gotA, okA, err, pAdmin)
	}
	gotR, okR, err := e.store.BookReadProgress(rCtx, targetBookID)
	if err != nil || !okR || gotR.Page == nil || *gotR.Page != pReader {
		return fmt.Errorf("UD-03 reader progress not restored by admin: got=%+v ok=%v err=%v want page=%d", gotR, okR, err, pReader)
	}
	metaAfter, okM, err := e.store.BookMetadataByID(e.adminCtx(), targetBookID)
	if err != nil || !okM || metaAfter.Title != manualTitle {
		return fmt.Errorf("UD-03 admin restore lost manual title: got=%q ok=%v err=%v want %q", metaAfter.Title, okM, err, manualTitle)
	}
	e.recordProgressWriteInRef(database.PrimaryAdminUserID, targetBookID, pAdmin, gotA.Completed, gotA.UpdatedAt.UnixNano())
	e.recordProgressWriteInRef(simReaderID, targetBookID, pReader, gotR.Completed, gotR.UpdatedAt.UnixNano())
	return nil
}

// actDeleteAndRestoreSuwayomiZeroSize exercises UD-03 zero-size collision safety across two
// distinct Suwayomi series ("Alpha" & "Beta") both holding size==0 "Ch.001.cbz", driven
// end-to-end through real remotemount.Manager.SyncLibrary.
func (e *simEnv) actDeleteAndRestoreSuwayomiZeroSize() error {
	lib := e.ref.libs[simLibSuw]
	if !lib.created || !lib.enabled {
		return nil
	}
	// Skip when enrolled in a disabled union (top-level visible target required for MatchRetainedForBook).
	if e.ref.isUnionMember(simLibSuw) && !e.ref.unionEnabled {
		return nil
	}

	alphaSpec := simSeriesPool[0] // Alpha (suwID=1)
	betaSpec := simSeriesPool[1]  // Beta  (suwID=2)
	alphaCanonChID := alphaSpec.suwID*100 + 1
	betaCanonChID := betaSpec.suwID*100 + 1
	alphaCanonFID := remotemount.PrefixSuwayomiBook + strconv.Itoa(alphaCanonChID)
	betaCanonFID := remotemount.PrefixSuwayomiBook + strconv.Itoa(betaCanonChID)

	up := e.ref.upstream[simLibSuw]
	ensureCh1 := func(spec simSeriesSpec, chID int, fid string) (mutated bool) {
		us, ok := up[spec.key]
		if !ok {
			us = &refUpstreamSeries{
				key: spec.key, cid: remotemount.PrefixSuwayomiSeries + strconv.Itoa(spec.suwID),
				name: spec.name, relPath: "SuwayomiSim/" + spec.name, isNSFW: spec.isNSFW,
				books: map[string]*refUpstreamBook{},
			}
			up[spec.key] = us
		}
		hasCanonical := false
		for oldFid, oldBook := range us.books {
			if oldBook.name == "Ch.001.cbz" {
				if oldFid == fid {
					hasCanonical = true
				} else {
					delete(us.books, oldFid)
					mutated = true
				}
			}
		}
		if !hasCanonical {
			us.books[fid] = &refUpstreamBook{
				fileID:         fid,
				suwChapterID:   chID,
				suwRawName:     "Ch.001",
				suwSourceOrder: 1,
				name:           "Ch.001.cbz",
				size:           0,
				numberSort:     1,
				modTime:        e.nextModTime(),
			}
			mutated = true
		}
		if mutated {
			e.suwDirtyKeys[spec.key] = true
		}
		return mutated
	}
	mA := ensureCh1(alphaSpec, alphaCanonChID, alphaCanonFID)
	mB := ensureCh1(betaSpec, betaCanonChID, betaCanonFID)
	_, alphaInDB := lib.series[alphaSpec.key]
	if alphaInDB {
		_, alphaInDB = lib.series[alphaSpec.key].books[alphaCanonFID]
	}
	_, betaInDB := lib.series[betaSpec.key]
	if betaInDB {
		_, betaInDB = lib.series[betaSpec.key].books[betaCanonFID]
	}
	if mA || mB || !alphaInDB || !betaInDB {
		if _, err := e.syncRemoteLibraryReal(simLibSuw, up); err != nil {
			return err
		}
	}
	alphaBook := lib.series[alphaSpec.key].books[alphaCanonFID]
	betaBook := lib.series[betaSpec.key].books[betaCanonFID]

	alphaWriteID, alphaWriteSeriesID := alphaBook.dbID, alphaBook.seriesDBID
	betaWriteID, betaWriteSeriesID := betaBook.dbID, betaBook.seriesDBID
	if e.ref.isUnionMember(simLibSuw) {
		if us, ok := e.ref.unionSeries[alphaSpec.key]; ok {
			if ub, ok := us.books[alphaSpec.key+"\x00Ch.001.cbz"]; ok {
				alphaWriteID, alphaWriteSeriesID = ub.dbID, ub.seriesDBID
			}
		}
		if us, ok := e.ref.unionSeries[betaSpec.key]; ok {
			if ub, ok := us.books[betaSpec.key+"\x00Ch.001.cbz"]; ok {
				betaWriteID, betaWriteSeriesID = ub.dbID, ub.seriesDBID
			}
		}
	}

	pAlpha, pBeta := 4, 13
	notDone := false
	resA, err := e.store.UpdateBookReadProgressWithResult(e.adminCtx(), database.Book{ID: alphaWriteID, SeriesID: alphaWriteSeriesID}, &notDone, &pAlpha)
	if err != nil {
		return err
	}
	resB, err := e.store.UpdateBookReadProgressWithResult(e.adminCtx(), database.Book{ID: betaWriteID, SeriesID: betaWriteSeriesID}, &notDone, &pBeta)
	if err != nil {
		return err
	}
	e.recordProgressWriteInRef(database.PrimaryAdminUserID, alphaWriteID, pAlpha, resA.Completed, resA.UpdatedAt.UnixNano())
	e.recordProgressWriteInRef(database.PrimaryAdminUserID, betaWriteID, pBeta, resB.Completed, resB.UpdatedAt.UnixNano())

	// Delete Alpha's Ch.001.cbz via real remotemount.Manager.SyncLibrary (Beta stays present so
	// catalog is non-empty; SyncLibrary captures UD-03 retained record with size=0, OrigSeriesName="Alpha").
	delete(up[alphaSpec.key].books, alphaCanonFID)
	if len(up[alphaSpec.key].books) == 0 {
		delete(up, alphaSpec.key)
	}
	e.suwDirtyKeys[alphaSpec.key] = true
	if _, err := e.syncRemoteLibraryReal(simLibSuw, up); err != nil {
		return fmt.Errorf("UD-03 Suwayomi delete SyncLibrary: %w", err)
	}

	// Query MatchRetainedForBook against Beta's live size==0 Ch.001.cbz: MUST NEVER match Alpha!
	betaTargetID := betaBook.dbID
	if e.ref.isUnionMember(simLibSuw) {
		if us, ok := e.ref.unionSeries[betaSpec.key]; ok {
			if ub, ok := us.books[betaSpec.key+"\x00Ch.001.cbz"]; ok {
				betaTargetID = ub.dbID
			}
		}
	}
	liveBeta, err := e.store.BookByID(e.adminCtx(), betaTargetID)
	if err != nil {
		return err
	}
	betaMatches, err := e.store.MatchRetainedForBook(e.adminCtx(), liveBeta)
	if err != nil {
		return err
	}
	for _, m := range betaMatches {
		if m.Payload.OrigSeriesName == "Alpha" || m.MatchReason == "file_name_size" {
			e.ref.crossSeriesZeroSizeMismatches++
			return fmt.Errorf("UD-03 size==0 cross-series collision: Beta Ch.001.cbz matched %+v", m)
		}
	}

	// Re-add Alpha Ch.001.cbz with a fresh integer chapter ID via real SyncLibrary and assert exact restoration!
	freshChID := 10000 + e.clockSeq + 1
	freshFid := remotemount.PrefixSuwayomiBook + strconv.Itoa(freshChID)
	reMod := e.nextModTime()
	if _, ok := up[alphaSpec.key]; !ok {
		up[alphaSpec.key] = &refUpstreamSeries{
			key: alphaSpec.key, cid: remotemount.PrefixSuwayomiSeries + strconv.Itoa(alphaSpec.suwID),
			name: alphaSpec.name, relPath: "SuwayomiSim/" + alphaSpec.name,
			books: map[string]*refUpstreamBook{},
		}
	}
	up[alphaSpec.key].books[freshFid] = &refUpstreamBook{
		fileID:         freshFid,
		suwChapterID:   freshChID,
		suwRawName:     "Ch.001",
		suwSourceOrder: 1,
		name:           "Ch.001.cbz",
		size:           0,
		numberSort:     1,
		modTime:        reMod,
	}
	e.suwDirtyKeys[alphaSpec.key] = true
	if _, err := e.syncRemoteLibraryReal(simLibSuw, up); err != nil {
		return fmt.Errorf("UD-03 Suwayomi re-add SyncLibrary: %w", err)
	}

	newAlphaBook := lib.series[alphaSpec.key].books[freshFid]
	alphaTargetID := newAlphaBook.dbID
	if e.ref.isUnionMember(simLibSuw) {
		if us, ok := e.ref.unionSeries[alphaSpec.key]; ok {
			if ub, ok := us.books[alphaSpec.key+"\x00Ch.001.cbz"]; ok {
				alphaTargetID = ub.dbID
			}
		}
	}
	liveAlpha, err := e.store.BookByID(e.adminCtx(), alphaTargetID)
	if err != nil {
		return err
	}
	alphaMatches, err := e.store.MatchRetainedForBook(e.adminCtx(), liveAlpha)
	if err != nil {
		return err
	}
	var alphaRet []database.RetainedEntityMatch
	for _, m := range alphaMatches {
		if m.MatchReason == "file_name_size" {
			e.ref.crossSeriesZeroSizeMismatches++
			return fmt.Errorf("size==0 Suwayomi chapter matched via file_name_size: %+v", m)
		}
		if m.Record.OrigBookID == alphaBook.dbID {
			alphaRet = append(alphaRet, m)
		}
	}
	if len(alphaRet) != 1 {
		return fmt.Errorf("expected exactly 1 retained match for Alpha Ch.001.cbz, got %d", len(alphaRet))
	}
	if _, err := e.store.RestoreRetainedRecordsForUser(e.adminCtx(), database.PrimaryAdminUserID, true, alphaRet, nil); err != nil {
		return err
	}
	gotAlpha, okA, err := e.store.BookReadProgress(e.adminCtx(), alphaTargetID)
	if err != nil || !okA || gotAlpha.Page == nil || *gotAlpha.Page != pAlpha {
		return fmt.Errorf("Alpha Ch.001.cbz restored progress=%+v ok=%v err=%v want page=%d", gotAlpha, okA, err, pAlpha)
	}
	gotBeta, okB, err := e.store.BookReadProgress(e.adminCtx(), betaTargetID)
	if err != nil || !okB || gotBeta.Page == nil || *gotBeta.Page != pBeta {
		return fmt.Errorf("Beta Ch.001.cbz progress drifted=%+v ok=%v err=%v want page=%d", gotBeta, okB, err, pBeta)
	}
	e.recordProgressWriteInRef(database.PrimaryAdminUserID, alphaTargetID, pAlpha, gotAlpha.Completed, gotAlpha.UpdatedAt.UnixNano())
	// If UD-03 dedup merged prior reader_sub progress into the same retained record,
	// verify admin restore faithfully restored reader_sub's entry too and sync ref model.
	for _, entry := range alphaRet[0].Payload.Progress {
		if entry.UserID != simReaderID {
			continue
		}
		rCtx, rErr := e.readerCtx()
		if rErr != nil {
			return rErr
		}
		gotR, okR, pErr := e.store.BookReadProgress(rCtx, alphaTargetID)
		if pErr != nil {
			return pErr
		}
		if okR {
			rp := 0
			if gotR.Page != nil {
				rp = *gotR.Page
			}
			e.recordProgressWriteInRef(simReaderID, alphaTargetID, rp, gotR.Completed, gotR.UpdatedAt.UnixNano())
		}
	}
	return nil
}

func (e *simEnv) actMutateUserACL(act simAction) error {
	// AdminOnlyVisibility guardrail: remote_ma must ALWAYS be rejected for non-admin users.
	if e.ref.libs[simLibRMA].created {
		badAllowed := []string{simLibRMA}
		falseVal := false
		if _, err := e.store.UpdateUser(e.ctx, simReaderID, database.UpdateUserInput{
			AllLibraries:      &falseVal,
			AllowedLibraryIDs: &badAllowed,
		}); !errors.Is(err, database.ErrAdminOnlyLibraryForbidden) {
			return fmt.Errorf("UpdateUser(assign remote_ma) = %v, want ErrAdminOnlyLibraryForbidden", err)
		}
		if err := e.store.SetUserLibraryCanMount(e.ctx, simReaderID, simLibRMA, true); !errors.Is(err, database.ErrAdminOnlyLibraryForbidden) {
			return fmt.Errorf("SetUserLibraryCanMount(remote_ma) = %v, want ErrAdminOnlyLibraryForbidden", err)
		}
	}
	// Non-physical libraries (suwayomi / union) must be rejected from can_mount=1.
	if e.ref.libs[simLibSuw].created {
		if err := e.store.SetUserLibraryCanMount(e.ctx, simReaderID, simLibSuw, true); !errors.Is(err, database.ErrLibraryNotMountable) {
			return fmt.Errorf("SetUserLibraryCanMount(suwayomi) = %v, want ErrLibraryNotMountable", err)
		}
	}
	if e.ref.unionCreated {
		if err := e.store.SetUserLibraryCanMount(e.ctx, simReaderID, e.ref.unionID, true); !errors.Is(err, database.ErrLibraryNotMountable) {
			return fmt.Errorf("SetUserLibraryCanMount(union) = %v, want ErrLibraryNotMountable", err)
		}
	}

	var allLibIDs []string
	for _, lid := range simBaseLibs {
		if lid == simLibRMA {
			continue
		}
		if e.ref.libs[lid].created {
			allLibIDs = append(allLibIDs, lid)
		}
	}
	if e.ref.unionCreated {
		allLibIDs = append(allLibIDs, e.ref.unionID)
	}

	allLibs := act.FlagA
	allowNSFW := act.FlagB
	showNSFW := act.ParamA%2 == 1 && allowNSFW

	var allowed []string
	var unallowedPhys string
	if !allLibs {
		for i, lid := range allLibIDs {
			if (act.Mask>>uint(i%4))&1 == 1 {
				allowed = append(allowed, lid)
			} else if unallowedPhys == "" {
				if lib, ok := e.ref.libs[lid]; ok && database.IsPhysicalArchiveProvider(lib.provider) {
					unallowedPhys = lid
				}
			}
		}
	}
	var mountable []string
	candidates := allowed
	if allLibs {
		candidates = allLibIDs
	}
	for i, lid := range candidates {
		lib, ok := e.ref.libs[lid]
		if !ok || !database.IsPhysicalArchiveProvider(lib.provider) {
			continue
		}
		if ((act.ParamB >> uint(i%4)) & 1) == 1 {
			mountable = append(mountable, lid)
		}
	}

	input := database.UpdateUserInput{
		AllLibraries: &allLibs,
		AllowNSFW:    &allowNSFW,
	}
	if !allLibs {
		input.AllowedLibraryIDs = &allowed
	}
	input.MountableLibraryIDs = &mountable
	updated, err := e.store.UpdateUser(e.ctx, simReaderID, input)
	if err != nil {
		return fmt.Errorf("UpdateUser(reader_sub): %w", err)
	}
	// Apply ShowNSFW preference (and verify ErrNSFWNotAllowed when !AllowNSFW).
	wantShow := act.ParamA%2 == 1
	if wantShow && !allowNSFW {
		if _, pErr := e.store.SetUserPreferences(e.ctx, simReaderID, &wantShow, nil); !errors.Is(pErr, database.ErrNSFWNotAllowed) {
			return fmt.Errorf("SetUserPreferences(showNSFW=true when allowNSFW=false) err=%v, want ErrNSFWNotAllowed", pErr)
		}
	} else {
		prefs, pErr := e.store.SetUserPreferences(e.ctx, simReaderID, &showNSFW, nil)
		if pErr != nil {
			return fmt.Errorf("SetUserPreferences(showNSFW=%v): %w", showNSFW, pErr)
		}
		updated.ShowNSFW = prefs.ShowNSFW
	}
	// Verify SetUserLibraryCanMount fails closed on an unauthorized physical library when !AllLibraries.
	if !allLibs && unallowedPhys != "" {
		if mErr := e.store.SetUserLibraryCanMount(e.ctx, simReaderID, unallowedPhys, true); !errors.Is(mErr, sql.ErrNoRows) {
			return fmt.Errorf("SetUserLibraryCanMount on unauthorized %s = %v, want sql.ErrNoRows", unallowedPhys, mErr)
		}
	}

	// Update reference ACL model.
	e.ref.acl.allLibraries = updated.AllLibraries
	e.ref.acl.allowNSFW = updated.AllowNSFW
	e.ref.acl.showNSFW = updated.ShowNSFW
	e.ref.acl.allowedLibs = map[string]bool{}
	for _, lid := range allowed {
		e.ref.acl.allowedLibs[lid] = true
	}
	e.ref.acl.mountableLibs = map[string]bool{}
	for _, lid := range updated.MountableLibraryIDs {
		e.ref.acl.mountableLibs[lid] = true
	}
	e.invalidateReaderCtx()
	return nil
}

func (e *simEnv) actQueryCatalogAndMountSnapshot(act simAction) error {
	rCtx, err := e.readerCtx()
	if err != nil {
		return err
	}
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		isAdmin bool
		userID  string
	}{
		{"admin", e.adminCtx(), true, database.PrimaryAdminUserID},
		{"reader_sub", rCtx, false, simReaderID},
	} {
		series, totalS, err := e.store.SeriesPage(tc.ctx, database.SeriesQuery{Unpaged: true})
		if err != nil {
			return fmt.Errorf("SeriesPage(%s): %w", tc.name, err)
		}
		wantS := e.ref.expectedVisibleSeriesIDs(tc.isAdmin)
		if int(totalS) != len(wantS) || len(series) != len(wantS) {
			return fmt.Errorf("SeriesPage(%s) count=%d/total=%d, model wants %d", tc.name, len(series), totalS, len(wantS))
		}
		for _, s := range series {
			if !wantS[s.ID] {
				return fmt.Errorf("SeriesPage(%s) leaked unauthorized/hidden/NSFW series %s (lib=%s)", tc.name, s.ID, s.LibraryID)
			}
		}

		books, totalB, err := e.store.BooksPage(tc.ctx, database.BookQuery{Unpaged: true})
		if err != nil {
			return fmt.Errorf("BooksPage(%s): %w", tc.name, err)
		}
		wantB := e.ref.expectedVisibleBookIDs(tc.isAdmin)
		if int(totalB) != len(wantB) || len(books) != len(wantB) {
			return fmt.Errorf("BooksPage(%s) count=%d/total=%d, model wants %d", tc.name, len(books), totalB, len(wantB))
		}
		for _, b := range books {
			if !wantB[b.ID] {
				return fmt.Errorf("BooksPage(%s) leaked unauthorized/hidden/NSFW book %s (lib=%s)", tc.name, b.ID, b.LibraryID)
			}
		}

		activity, err := e.store.ReadingActivity(tc.ctx, database.ReadingActivityQuery{
			InProgressOnly: true, MergeBangumi: true, Size: 50,
		})
		if err != nil {
			return fmt.Errorf("ReadingActivity(%s): %w", tc.name, err)
		}
		for _, grp := range activity.Groups {
			for _, item := range grp.Books {
				if !wantB[item.Book.ID] {
					return fmt.Errorf("ReadingActivity(%s) leaked invisible book %s", tc.name, item.Book.ID)
				}
			}
		}

		// Upstream mount export library visibility matrix check (1-Hop + can_mount).
		scope, _ := database.UserScopeFromContext(tc.ctx)
		libs, err := e.store.Libraries(tc.ctx, true)
		if err != nil {
			return fmt.Errorf("Libraries(%s): %w", tc.name, err)
		}
		gotMount := map[string]bool{}
		for _, l := range libs {
			if !l.Enabled || l.UnionParentID != "" || !l.Caps().AllowedInDownstreamMountExport {
				continue
			}
			if !scope.AllowsLibrary(l.ID) || !scope.CanMountLibrary(l.ID) {
				continue
			}
			gotMount[l.ID] = true
		}
		wantMount := e.ref.expectedMountableLibIDs(tc.isAdmin)
		if len(gotMount) != len(wantMount) {
			return fmt.Errorf("mountExport libraries(%s) got=%v want=%v", tc.name, gotMount, wantMount)
		}
		for lid := range gotMount {
			if !wantMount[lid] {
				return fmt.Errorf("mountExport(%s) leaked unauthorized/can_mount=0 lib %s", tc.name, lid)
			}
		}
	}

	// Duplicate audit & physical export must strictly contain 0% remote_ma / suwayomi / union!
	if act.FlagB && act.ParamB%4 == 0 {
		dupRep, err := e.store.BuildDuplicateAuditReport(e.adminCtx(), database.DuplicateExportOptions{})
		if err != nil {
			return fmt.Errorf("BuildDuplicateAuditReport: %w", err)
		}
		for _, l := range dupRep.ScannedLibraries {
			if !database.IsPhysicalArchiveProvider(l.ProviderType) {
				return fmt.Errorf("BuildDuplicateAuditReport included non-physical library %+v", l)
			}
		}
	}

	// Periodically run real extmeta.ExportLibraryToSQLite to assert 0% remote_ma/suwayomi/union export.
	if act.FlagA && act.ParamA%16 == 0 {
		exportPath := filepath.Join(e.seedDir, fmt.Sprintf("export-%d.db", e.clockSeq))
		defer func() { _ = os.Remove(exportPath) }()
		mgr, err := e.ensureExtMgr()
		if err != nil {
			return fmt.Errorf("ensureExtMgr: %w", err)
		}
		if _, err := mgr.ExportLibraryToSQLite(e.adminCtx(), exportPath, extmeta.LibraryExportOptions{
			CoverMode: extmeta.ExportCoverModeNone,
		}); err != nil {
			return fmt.Errorf("ExportLibraryToSQLite: %w", err)
		}
		if err := e.verifyExportedSQLiteZeroVirtual(exportPath); err != nil {
			return err
		}
	}
	return nil
}

func (e *simEnv) verifyExportedSQLiteZeroVirtual(exportPath string) error {
	db, err := sql.Open("sqlite", database.SQLiteFileURI(exportPath, "mode=ro"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	// Collect all series IDs belonging to remote_ma / suwayomi / union in main store; none may appear in export.
	forbidden := map[string]bool{}
	for _, lid := range []string{simLibRMA, simLibSuw} {
		for _, s := range e.ref.libs[lid].series {
			forbidden[s.dbID] = true
		}
	}
	if e.ref.unionCreated {
		for _, us := range e.ref.unionSeries {
			forbidden[us.dbID] = true
		}
	}
	rows, err := db.QueryContext(e.ctx, `SELECT id FROM entries`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var eid string
		if err := rows.Scan(&eid); err != nil {
			return err
		}
		if forbidden[eid] {
			return fmt.Errorf("ExportLibraryToSQLite exported forbidden virtual/union series %s", eid)
		}
	}
	return rows.Err()
}
