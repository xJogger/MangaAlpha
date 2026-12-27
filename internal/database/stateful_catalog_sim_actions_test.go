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
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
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

// syncRefLibraryDBIDs records the DB-assigned IDs of series & books for libID and asserts
// the live DB series/books match refCatalogModel's exact expected state for libID.
func (e *simEnv) syncRefLibraryFromCommit(libID string, desired map[string]*refUpstreamSeries) error {
	lib := e.ref.libs[libID]
	prevSeries := lib.series
	nextSeries := make(map[string]*refSeries, len(desired))
	for sKey, us := range desired {
		if len(us.books) == 0 {
			continue
		}
		ns := &refSeries{
			libID:   libID,
			key:     sKey,
			cid:     us.cid,
			name:    us.name,
			relPath: us.relPath,
			isNSFW:  us.isNSFW,
			books:   make(map[string]*refBook, len(us.books)),
		}
		if old, ok := prevSeries[sKey]; ok {
			ns.manualTitle = old.manualTitle
			ns.manualTitleLock = old.manualTitleLock
		}
		for fid, ub := range us.books {
			ns.books[fid] = &refBook{
				seriesKey:       sKey,
				libID:           libID,
				fileID:          fid,
				name:            ub.name,
				size:            ub.size,
				rawSize:         ub.rawSize,
				needCalibration: ub.needCalibration,
				numberSort:      ub.numberSort,
			}
		}
		nextSeries[sKey] = ns
	}

	// Read back committed series & book DB IDs and verify exact count & attributes.
	sRows, err := e.stmtRefSeriesLib.QueryContext(e.ctx, libID)
	if err != nil {
		return err
	}
	defer func() { _ = sRows.Close() }()
	seriesByCID := make(map[string]*refSeries, len(nextSeries))
	for _, s := range nextSeries {
		seriesByCID[s.cid] = s
	}
	matchedS := 0
	for sRows.Next() {
		var sid, cid, name string
		if err := sRows.Scan(&sid, &cid, &name); err != nil {
			return err
		}
		s, ok := seriesByCID[cid]
		if !ok {
			return fmt.Errorf("library %s DB has unexpected series cid=%q name=%q", libID, cid, name)
		}
		s.dbID = sid
		matchedS++
	}
	if err := sRows.Err(); err != nil {
		return err
	}
	if matchedS != len(nextSeries) {
		return fmt.Errorf("library %s DB series=%d, model wants %d", libID, matchedS, len(nextSeries))
	}

	// Ensure NSFW metadata is persisted on NightArchive series (for local/gdrive/suwayomi;
	// remote_ma sets is_nsfw natively via MASeriesMetadata.IsNSFW during SyncLibrary).
	// Lock nsfw_lock=1 so subsequent Suwayomi full snapshots preserve the admin NSFW rating.
	var newlyNSFWKeys []string
	for _, s := range nextSeries {
		if s.isNSFW && !e.nsfwPersisted[s.dbID] {
			if libID != simLibRMA {
				if _, err := e.store.DB().ExecContext(e.ctx, `
INSERT INTO series_metadata(series_id,is_nsfw,nsfw_lock,updated_at) VALUES(?,1,1,?)
ON CONFLICT(series_id) DO UPDATE SET is_nsfw=1, nsfw_lock=1, updated_at=excluded.updated_at`,
					s.dbID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
					return err
				}
				newlyNSFWKeys = append(newlyNSFWKeys, s.key)
			}
			e.nsfwPersisted[s.dbID] = true
		}
	}
	if len(newlyNSFWKeys) > 0 && e.ref.isUnionMember(libID) && libID == simLibSuw {
		if _, err := e.store.RefreshUnionSeriesKeys(e.ctx, e.ref.unionID, newlyNSFWKeys); err != nil {
			return fmt.Errorf("RefreshUnionSeriesKeys(NSFW %s): %w", libID, err)
		}
	}

	bRows, err := e.stmtRefBooksLib.QueryContext(e.ctx, libID)
	if err != nil {
		return err
	}
	defer func() { _ = bRows.Close() }()
	totalExpectedBooks := 0
	booksByFile := make(map[string]*refBook)
	for _, s := range nextSeries {
		totalExpectedBooks += len(s.books)
		for fid, b := range s.books {
			b.seriesDBID = s.dbID
			booksByFile[fid] = b
		}
	}
	matchedB := 0
	for bRows.Next() {
		var bid, sid, fid string
		var size, rawSize int64
		var needCal bool
		if err := bRows.Scan(&bid, &sid, &fid, &size, &rawSize, &needCal); err != nil {
			return err
		}
		b, ok := booksByFile[fid]
		if !ok {
			return fmt.Errorf("library %s DB has unexpected book file_id=%q", libID, fid)
		}
		b.dbID = bid
		// CommitLibraryScan/CommitScopedRefresh preserves already-calibrated sizes when mtime/sha1 unchanged.
		b.size = size
		b.rawSize = rawSize
		b.needCalibration = needCal
		if sid != b.seriesDBID {
			return fmt.Errorf("library %s book %q series_id=%s want %s", libID, fid, sid, b.seriesDBID)
		}
		matchedB++
	}
	if err := bRows.Err(); err != nil {
		return err
	}
	if matchedB != totalExpectedBooks {
		return fmt.Errorf("library %s DB books=%d, model wants %d", libID, matchedB, totalExpectedBooks)
	}
	lib.series = nextSeries
	return nil
}

// ---------------------------------------------------------------------------
// 12 Action Implementations
// ---------------------------------------------------------------------------

func (e *simEnv) executeAction(act simAction) (expectCatalogSilence bool, err error) {
	switch act.Kind {
	case ActCreateOrToggleLibrary:
		return false, e.actCreateOrToggleLibrary(act)
	case ActMutateSourceTree:
		return true, e.actMutateSourceTree(act)
	case ActRunFullScan:
		return e.actRunFullScan(act)
	case ActCommitScopedRefresh:
		return e.actCommitScopedRefresh(act)
	case ActMutateUnionLayers:
		return false, e.actMutateUnionLayers(act)
	case ActCalibrateColdBookSize:
		return true, e.actCalibrateColdBookSize(act)
	case ActSaveReadProgress:
		return true, e.actSaveReadProgress(act)
	case ActClearProgressTombstone:
		return true, e.actClearProgressTombstone(act)
	case ActDeleteAndRestoreUD03:
		return false, e.actDeleteAndRestoreUD03(act)
	case ActMutateUserACL:
		return true, e.actMutateUserACL(act)
	case ActQueryCatalogAndMountSnapshot:
		return true, e.actQueryCatalogAndMountSnapshot(act)
	case ActDrainSearchFTS:
		return true, e.actDrainSearchFTS(act)
	default:
		return false, fmt.Errorf("unsupported action kind: %v", act.Kind)
	}
}

func (e *simEnv) actCreateOrToggleLibrary(act simAction) error {
	libID := simBaseLibs[act.LibIdx%len(simBaseLibs)]
	lib := e.ref.libs[libID]
	if !lib.created {
		var item database.Library
		switch libID {
		case simLibLocal:
			item = database.Library{
				ID: libID, Name: "LocalSim", ProviderType: database.ProviderLocal,
				RootCID: "local:" + e.localRoot, RootPath: e.localRoot, Enabled: true,
			}
		case simLibLocal2:
			item = database.Library{
				ID: libID, Name: "LocalSim2", ProviderType: database.ProviderLocal,
				RootCID: "local:" + e.localRoot2, RootPath: e.localRoot2, Enabled: true,
			}
		case simLibGDCrypt:
			item = database.Library{
				ID: libID, Name: "GDriveCryptSim", ProviderType: database.ProviderGDrive,
				GDriveAccountID: e.gdAcctID, RootCID: "gdrive:" + e.gdAcctID + ":/", RootPath: "/", Enabled: true,
			}
		case simLibRMA:
			item = database.Library{
				ID: libID, Name: "RemoteMASim", ProviderType: database.ProviderRemoteMA,
				RemoteAccountID: e.rmaAcctID, RemoteTargetID: "UP-LIB-1",
				RootCID: "remotema:" + e.rmaAcctID + ":UP-LIB-1", Enabled: true,
			}
		case simLibSuw:
			item = database.Library{
				ID: libID, Name: "SuwayomiSim", ProviderType: database.ProviderSuwayomi,
				RemoteAccountID: e.suwAcctID, RemoteTargetID: "all",
				RootCID: "suwayomi:" + e.suwAcctID + ":all", Enabled: true,
			}
		}
		if err := e.store.UpsertLibrary(e.ctx, item); err != nil {
			return fmt.Errorf("UpsertLibrary(%s): %w", libID, err)
		}
		if libID == simLibGDCrypt {
			cfg := e.worker.gdCryptCfg
			if err := e.store.UpdateLibraryCryptSecret(e.ctx, libID, database.LibraryCryptSecret{
				Enabled:                 cfg.Enabled,
				Password:                cfg.Password,
				Password2:               cfg.Password2,
				FilenameEncryption:      cfg.FilenameEncryption,
				DirectoryNameEncryption: cfg.DirectoryNameEncryption,
				FilenameEncoding:        cfg.FilenameEncoding,
				EncryptedSuffix:         cfg.EncryptedSuffix,
			}, false); err != nil {
				return fmt.Errorf("UpdateLibraryCryptSecret(%s): %w", libID, err)
			}
		}
		lib.created = true
		lib.enabled = true
		e.invalidateReaderCtx()
		return nil
	}

	nextEnabled := !lib.enabled
	if _, _, err := e.store.UpdatePhysicalLibrary(e.ctx, libID, nil, &nextEnabled, nil, nil); err != nil {
		return fmt.Errorf("UpdatePhysicalLibrary(%s, enabled=%v): %w", libID, nextEnabled, err)
	}
	lib.enabled = nextEnabled
	e.invalidateReaderCtx()
	if e.ref.isUnionMember(libID) {
		return e.syncRefUnionFromMembers()
	}
	return nil
}

func (e *simEnv) actMutateSourceTree(act simAction) error {
	libID := simBaseLibs[act.LibIdx%len(simBaseLibs)]
	spec := simSeriesPool[act.SerIdx%len(simSeriesPool)]
	up := e.ref.upstream[libID]
	isLocal := libID == simLibLocal || libID == simLibLocal2
	rootName := libID
	if isLocal {
		rootName = filepath.Base(e.localRootFor(libID))
	}

	// Occasionally move a book across directories in local plaintext source.
	if isLocal && !act.FlagA && act.FlagB && act.ParamA%5 == 0 {
		if srcSer, ok := up[spec.key]; ok && len(srcSer.books) > 0 {
			dstSpec := simSeriesPool[(act.SerIdx+1)%len(simSeriesPool)]
			if dstSpec.key != spec.key {
				fids := make([]string, 0, len(srcSer.books))
				for fid := range srcSer.books {
					fids = append(fids, fid)
				}
				slices.Sort(fids)
				srcFid := fids[act.BookIdx%len(fids)]
				moved := srcSer.books[srcFid]
				delete(srcSer.books, srcFid)
				e.removeLocalTrapFileFor(libID, srcFid)
				if len(srcSer.books) == 0 {
					delete(up, spec.key)
				}
				dstSer, ok := up[dstSpec.key]
				if !ok {
					dstSer = &refUpstreamSeries{
						key: dstSpec.key, cid: dstSpec.key, name: dstSpec.name,
						relPath: rootName + "/" + dstSpec.key, isNSFW: dstSpec.isNSFW,
						books: map[string]*refUpstreamBook{},
					}
					up[dstSpec.key] = dstSer
				}
				dstFid := dstSpec.key + "/" + moved.name
				for oldFid, oldBook := range dstSer.books {
					if oldFid != dstFid && oldBook.name == moved.name {
						delete(dstSer.books, oldFid)
						e.removeLocalTrapFileFor(libID, oldFid)
					}
				}
				e.writeLocalTrapFileFor(libID, dstFid)
				dstSer.books[dstFid] = &refUpstreamBook{
					fileID: dstFid, name: moved.name, size: moved.size,
					sha1: moved.sha1, numberSort: moved.numberSort, modTime: e.nextModTime(),
				}
				return nil
			}
		}
	}

	markRemoteDirty := func(seriesKey string) {
		switch libID {
		case simLibRMA:
			e.rmaDirtyKeys[seriesKey] = true
		case simLibSuw:
			e.suwDirtyKeys[seriesKey] = true
		}
	}

	// Ensure series exists when adding/updating; allow deletion when FlagA is true.
	if act.FlagA && len(up) > 0 {
		if existing, ok := up[spec.key]; ok {
			if act.FlagB && len(existing.books) > 0 {
				// Remove one book from this series.
				fids := make([]string, 0, len(existing.books))
				for fid := range existing.books {
					fids = append(fids, fid)
				}
				slices.Sort(fids)
				victim := fids[act.BookIdx%len(fids)]
				delete(existing.books, victim)
				if isLocal {
					e.removeLocalTrapFileFor(libID, victim)
				}
				if len(existing.books) == 0 {
					delete(up, spec.key)
				}
				markRemoteDirty(spec.key)
				return nil
			}
			// Remove entire series.
			if isLocal {
				for fid := range existing.books {
					e.removeLocalTrapFileFor(libID, fid)
				}
			}
			delete(up, spec.key)
			markRemoteDirty(spec.key)
			return nil
		}
	}

	us, ok := up[spec.key]
	if !ok {
		cid := spec.key
		relPath := rootName + "/" + spec.key
		if libID == simLibSuw {
			cid = remotemount.PrefixSuwayomiSeries + strconv.Itoa(spec.suwID)
			relPath = "SuwayomiSim/" + spec.name
		} else if libID == simLibRMA {
			cid = remotemount.PrefixRMASeries + spec.maID
			relPath = "RemoteMASim/" + spec.name
		}
		us = &refUpstreamSeries{
			key:     spec.key,
			cid:     cid,
			name:    spec.name,
			relPath: relPath,
			isNSFW:  spec.isNSFW,
			books:   map[string]*refUpstreamBook{},
		}
		up[spec.key] = us
	}

	slot := (act.BookIdx % 3) + 1
	mod := e.nextModTime()
	var (
		fid, bName, sha1        string
		remoteBookID            string
		suwChID, suwSourceOrder int
		suwRawName, suwScan     string
		size, rawSize           int64
		needCal                 bool
	)

	switch libID {
	case simLibLocal, simLibLocal2:
		bName = fmt.Sprintf("Vol_%02d.cbz", slot)
		fid = spec.key + "/" + bName
		size = int64(4096 * slot)
		sha1 = fmt.Sprintf("%s-%s-%d-%d", libID, spec.key, slot, act.ParamA%4)
		e.writeLocalTrapFileFor(libID, fid)
	case simLibGDCrypt:
		bName = fmt.Sprintf("Vol_%02d.cbz", slot)
		fid = fmt.Sprintf("gd-%s-v%02d", spec.maID, slot)
		if slot == 1 || act.FlagB {
			// Cold encrypted archive with rawSize=0 awaiting first-read calibration.
			size = 0
			rawSize = 0
			needCal = true
		} else {
			size = int64(4096 * slot)
			rawSize = size + 48
		}
		sha1 = fmt.Sprintf("gd-etag-%d", act.ParamA%3)
	case simLibRMA:
		bName = fmt.Sprintf("Vol_%02d.cbz", slot)
		remoteBookID = fmt.Sprintf("%s_v%02d", spec.maID, slot)
		fid = remotemount.PrefixRMABook + remoteBookID
		size = int64(4096 * slot)
		sha1 = fmt.Sprintf("rma-%s-%d-%d", spec.maID, slot, act.ParamA%3)
	case simLibSuw:
		// Multiple distinct series share identical size=0 "Ch.001.cbz" plus multi-scanlator chapters.
		suwChID = spec.suwID*100 + slot
		suwSourceOrder = slot
		if slot == 1 {
			suwRawName = "Ch.001"
			bName = "Ch.001.cbz"
		} else if slot == 2 {
			suwRawName = "Ch.002"
			suwScan = "GroupA"
			bName = "[GroupA] Ch.002.cbz"
		} else {
			suwRawName = "Ch.002"
			suwScan = "GroupB"
			bName = "[GroupB] Ch.002.cbz"
		}
		fid = remotemount.PrefixSuwayomiBook + strconv.Itoa(suwChID)
		size = 0
	}

	// On a real directory/source, a series cannot contain two distinct fileIDs with the exact same filename.
	for oldFid, oldBook := range us.books {
		if oldFid != fid && oldBook.name == bName {
			delete(us.books, oldFid)
			if isLocal {
				e.removeLocalTrapFileFor(libID, oldFid)
			}
		}
	}
	us.books[fid] = &refUpstreamBook{
		fileID:          fid,
		remoteBookID:    remoteBookID,
		suwChapterID:    suwChID,
		suwRawName:      suwRawName,
		suwScanlator:    suwScan,
		suwSourceOrder:  suwSourceOrder,
		name:            bName,
		size:            size,
		rawSize:         rawSize,
		needCalibration: needCal,
		sha1:            sha1,
		numberSort:      float64(slot),
		modTime:         mod,
	}
	markRemoteDirty(spec.key)
	return nil
}

func (e *simEnv) actRunFullScan(act simAction) (bool, error) {
	libID := simBaseLibs[act.LibIdx%len(simBaseLibs)]
	lib := e.ref.libs[libID]
	if !lib.created || !lib.enabled {
		return true, nil
	}

	// Inject UD-01 empty-root 0-item fault when library already has books in DB.
	existingBooks := 0
	for _, s := range lib.series {
		existingBooks += len(s.books)
	}
	if act.FlagA && act.ParamA%8 == 0 && existingBooks > 0 {
		switch libID {
		case simLibLocal, simLibLocal2:
			if err := os.MkdirAll(e.emptyRoot, 0o755); err != nil {
				return false, err
			}
			origRoot := e.localRootFor(libID)
			if _, err := e.store.DB().ExecContext(e.ctx, `UPDATE libraries SET root_path=? WHERE id=?`, e.emptyRoot, libID); err != nil {
				return false, err
			}
			defer func() {
				_, _ = e.store.DB().ExecContext(e.ctx, `UPDATE libraries SET root_path=? WHERE id=?`, origRoot, libID)
			}()
			if err := e.runEmptyRootScannerFault(libID, nil, existingBooks); err != nil {
				return false, err
			}
			return true, nil

		case simLibGDCrypt:
			// Run REAL scanner.Manager + gdrive.Manager against worker's empty-root GDriveMock!
			gdMgr := gdrive.NewManager(e.store, e.worker.ensureGDEmptyMock(e.tb).ManagerOption())
			defer gdMgr.Close()
			if err := e.runEmptyRootScannerFault(libID, gdMgr, existingBooks); err != nil {
				return false, err
			}
			return true, nil

		case simLibRMA:
			rmMgr, err := e.ensureRemoteMgr(libID)
			if err != nil {
				return false, err
			}
			libRow, err := e.store.LibraryBasic(e.ctx, libID)
			if err != nil {
				return false, err
			}
			e.worker.mockMA.SetEmptySnapshotFault("UP-LIB-1", true)
			defer e.worker.mockMA.SetEmptySnapshotFault("UP-LIB-1", false)
			if _, syncErr := rmMgr.SyncLibrary(e.ctx, libRow); !errors.Is(syncErr, remotemount.ErrRemoteEmptyCatalog) {
				return false, fmt.Errorf("UD-01 empty-root remote_ma SyncLibrary err=%v, want ErrRemoteEmptyCatalog", syncErr)
			}
			var postBooks int
			if err := e.store.DB().QueryRowContext(e.ctx, `SELECT count(*) FROM books WHERE library_id=?`, libID).Scan(&postBooks); err != nil {
				return false, err
			}
			if postBooks != existingBooks {
				return false, fmt.Errorf("UD-01 empty-root remote_ma wiped books: %d -> %d", existingBooks, postBooks)
			}
			return true, nil

		case simLibSuw:
			rmMgr, err := e.ensureRemoteMgr(libID)
			if err != nil {
				return false, err
			}
			libRow, err := e.store.LibraryBasic(e.ctx, libID)
			if err != nil {
				return false, err
			}
			e.worker.mockSuw.SetEmptyCatalogFault(true)
			defer e.worker.mockSuw.SetEmptyCatalogFault(false)
			if _, syncErr := rmMgr.SyncLibrary(e.ctx, libRow); !errors.Is(syncErr, remotemount.ErrRemoteEmptyCatalog) {
				return false, fmt.Errorf("UD-01 empty-root suwayomi SyncLibrary err=%v, want ErrRemoteEmptyCatalog", syncErr)
			}
			var postBooks int
			if err := e.store.DB().QueryRowContext(e.ctx, `SELECT count(*) FROM books WHERE library_id=?`, libID).Scan(&postBooks); err != nil {
				return false, err
			}
			if postBooks != existingBooks {
				return false, fmt.Errorf("UD-01 empty-root suwayomi wiped books: %d -> %d", existingBooks, postBooks)
			}
			return true, nil
		}
	}

	up := e.ref.upstream[libID]
	if libID == simLibLocal || libID == simLibLocal2 || libID == simLibGDCrypt {
		if len(up) == 0 && len(lib.series) == 0 && !act.FlagB {
			return true, nil
		}
		e.scanSeq++
		runID := fmt.Sprintf("sim-run-%04d", e.scanSeq)
		now := database.FormatBatchMillis(time.Now().UTC())
		if err := e.store.WithTx(e.ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(e.ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at) VALUES(?,?,'running','manual',?)`,
				runID, libID, now); err != nil {
				return err
			}
			for _, us := range up {
				if len(us.books) == 0 {
					continue
				}
				sID := id.NewTSID()
				if _, err := tx.ExecContext(e.ctx, `
INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at)
VALUES(?,?,?,?,?,?,0,?,?,?)`,
					runID, sID, libID, us.cid, us.name, us.relPath, now, now, now); err != nil {
					return err
				}
				for _, ub := range us.books {
					bID := id.NewTSID()
					modStr := database.FormatBatchMillis(ub.modTime)
					if _, err := tx.ExecContext(e.ctx, `
INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,'','',?,?,?,?,?,?)`,
						runID, bID, sID, libID, ub.fileID, us.cid, ub.name, ub.size, ub.rawSize, ub.needCalibration,
						ub.sha1, modStr, modStr, ub.numberSort, now, now); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return false, fmt.Errorf("stage scan %s: %w", libID, err)
		}
		if err := e.store.CommitLibraryScan(e.ctx, libID, runID); err != nil {
			return false, fmt.Errorf("CommitLibraryScan(%s): %w", libID, err)
		}
		_, _ = e.store.DB().ExecContext(e.ctx, `UPDATE scan_runs SET status='success', completed_at=? WHERE id=?`, now, runID)
		if err := e.syncRefLibraryFromCommit(libID, up); err != nil {
			return false, err
		}
		if e.ref.isUnionMember(libID) {
			if _, err := e.store.RefreshUnionLibrary(e.ctx, e.ref.unionID); err != nil {
				return false, fmt.Errorf("RefreshUnionLibrary after scan(%s): %w", libID, err)
			}
			if err := e.syncRefUnionFromMembers(); err != nil {
				return false, err
			}
		}
		return false, nil
	}

	// Real remotemount.Manager.SyncLibrary over loopback mock server (exercises real HTTP/GraphQL,
	// cursor delta/full sync, UD-01 empty-catalog guard, UD-03 retention, and union refresh).
	silent, err := e.syncRemoteLibraryReal(libID, up)
	if err != nil {
		return false, err
	}
	return silent, nil
}

func (e *simEnv) runEmptyRootScannerFault(libID string, gdMgr *gdrive.Manager, existingBooks int) error {
	scanMgr := scanner.New(e.store, nil, e.discardLogger)
	if gdMgr != nil {
		scanMgr.WithGDrive(gdMgr)
	}
	defer scanMgr.Close()
	doneCh := make(chan string, 4)
	scanMgr.AddCompletionListener(func(lID, rID, trigger, status string) {
		if lID == libID && (status == "failed" || status == "success" || status == "canceled") {
			select {
			case doneCh <- status:
			default:
			}
		}
	})
	run, err := scanMgr.StartLibrary(e.ctx, libID, "manual")
	if err != nil {
		return fmt.Errorf("empty-root StartLibrary(%s): %w", libID, err)
	}
	select {
	case status := <-doneCh:
		if status != "failed" {
			return fmt.Errorf("UD-01 empty-root %s scan status=%q (run=%s), want failed", libID, status, run.ID)
		}
	case <-time.After(10 * time.Second):
		return fmt.Errorf("UD-01 empty-root %s scan timed out", libID)
	}
	var postBooks int
	if err := e.store.DB().QueryRowContext(e.ctx, `SELECT count(*) FROM books WHERE library_id=?`, libID).Scan(&postBooks); err != nil {
		return err
	}
	if postBooks != existingBooks {
		return fmt.Errorf("UD-01 empty-root %s scan wiped books: %d -> %d", libID, existingBooks, postBooks)
	}
	return nil
}

func (e *simEnv) pushUpstreamToRemoteMock(libID string, up map[string]*refUpstreamSeries) bool {
	switch libID {
	case simLibRMA:
		if len(e.rmaDirtyKeys) == 0 {
			return false
		}
		keys := make([]string, 0, len(e.rmaDirtyKeys))
		for k := range e.rmaDirtyKeys {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			spec, ok := simSeriesSpecByKey(k)
			if !ok {
				continue
			}
			us, exists := up[k]
			if !exists || len(us.books) == 0 {
				e.worker.mockMA.DeleteSeries("UP-LIB-1", spec.maID)
				continue
			}
			fids := make([]string, 0, len(us.books))
			for fid := range us.books {
				fids = append(fids, fid)
			}
			slices.Sort(fids)
			books := make([]remotemountmock.MABook, 0, len(fids))
			var latestMod time.Time
			for _, fid := range fids {
				ub := us.books[fid]
				if ub.modTime.After(latestMod) {
					latestMod = ub.modTime
				}
				modStr := ub.modTime.UTC().Format(time.RFC3339)
				books = append(books, remotemountmock.MABook{
					ID:             ub.remoteBookID,
					Name:           ub.name,
					Size:           ub.size,
					SHA1:           ub.sha1,
					NumberSort:     ub.numberSort,
					PageCount:      0,
					FileCreatedAt:  modStr,
					FileModifiedAt: modStr,
					UpdatedAt:      modStr,
				})
			}
			e.worker.mockMA.AddSeries("UP-LIB-1", remotemountmock.MASeries{
				ID:           spec.maID,
				Name:         spec.name,
				RelativePath: "RemoteMASim/" + spec.name,
				UpdatedAt:    latestMod.UTC().Format(time.RFC3339),
				Metadata: &remotemountmock.MASeriesMetadata{
					Title:  spec.name,
					IsNSFW: spec.isNSFW,
				},
				Books: books,
			})
		}
		clear(e.rmaDirtyKeys)
		return true

	case simLibSuw:
		if len(e.suwDirtyKeys) == 0 {
			return false
		}
		keys := make([]string, 0, len(e.suwDirtyKeys))
		for k := range e.suwDirtyKeys {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			spec, ok := simSeriesSpecByKey(k)
			if !ok {
				continue
			}
			us, exists := up[k]
			if !exists || len(us.books) == 0 {
				e.worker.mockSuw.SetMangaInLibrary(spec.suwID, false)
				continue
			}
			fids := make([]string, 0, len(us.books))
			for fid := range us.books {
				fids = append(fids, fid)
			}
			slices.Sort(fids)
			chapters := make([]remotemountmock.SuwayomiChapter, 0, len(fids))
			for _, fid := range fids {
				ub := us.books[fid]
				chapters = append(chapters, remotemountmock.SuwayomiChapter{
					ID:            ub.suwChapterID,
					Name:          ub.suwRawName,
					ChapterNumber: ub.numberSort,
					Scanlator:     ub.suwScanlator,
					UploadDate:    ub.modTime.UnixMilli(),
					PageCount:     0,
					SourceOrder:   ub.suwSourceOrder,
				})
			}
			e.worker.mockSuw.AddManga(remotemountmock.SuwayomiManga{
				ID:        spec.suwID,
				Title:     spec.name,
				InLibrary: true,
				Status:    "ONGOING",
				Chapters:  chapters,
			})
		}
		clear(e.suwDirtyKeys)
		return true
	}
	return false
}

// syncRemoteLibraryReal synchronizes lib_rma or lib_suw through production remotemount.Manager.SyncLibrary
// backed by the worker's loopback MockUpstreamMangaAlpha / MockSuwayomiServer (armed with RemotePageFetchTrapGuard).
func (e *simEnv) syncRemoteLibraryReal(libID string, up map[string]*refUpstreamSeries) (silent bool, err error) {
	rmMgr, err := e.ensureRemoteMgr(libID)
	if err != nil {
		return false, err
	}
	pushed := e.pushUpstreamToRemoteMock(libID, up)
	libRow, err := e.store.LibraryBasic(e.ctx, libID)
	if err != nil {
		return false, err
	}
	hadCursor := strings.TrimSpace(libRow.RemoteSyncCursor) != ""
	hadSeries := len(e.ref.libs[libID].series) > 0

	_, syncErr := rmMgr.SyncLibrary(e.ctx, libRow)
	if errors.Is(syncErr, remotemount.ErrRemoteEmptyCatalog) {
		// UD-01 empty-root protection genuinely refused to wipe a non-empty remote library
		// when full-snapshot upstream had 0 series (e.g. Suwayomi after all upstream series deleted).
		if !hadSeries || len(up) > 0 {
			return false, fmt.Errorf("unexpected ErrRemoteEmptyCatalog on %s (hadSeries=%v upLen=%d): %w", libID, hadSeries, len(up), syncErr)
		}
		return true, nil
	}
	if syncErr != nil {
		return false, fmt.Errorf("remotemount.SyncLibrary(%s): %w", libID, syncErr)
	}
	if err := e.syncRefLibraryFromCommit(libID, up); err != nil {
		return false, err
	}
	if e.ref.isUnionMember(libID) {
		// SyncLibrary already invoked refreshUnionParentIfNeeded; verify union state matches ref model.
		if err := e.syncRefUnionFromMembers(); err != nil {
			return false, err
		}
	}
	// When no upstream mutations occurred and the library was already synced at least once,
	// remote_ma returns unchanged=true and suwayomi commits 0 diffs, keeping catalog silent.
	if !pushed && hadCursor {
		return true, nil
	}
	return false, nil
}

func (e *simEnv) actCommitScopedRefresh(act simAction) (bool, error) {
	libID := simBaseLibs[act.LibIdx%len(simBaseLibs)]
	lib := e.ref.libs[libID]
	if !lib.created || !lib.enabled {
		return true, nil
	}

	// Verify 100% Fail-Closed rejection for CryptEnabled / remote_ma / suwayomi via ingest.Coordinator,
	// and for union via Store.CommitScopedRefresh.
	if libID == simLibGDCrypt || libID == simLibRMA || libID == simLibSuw {
		coord := e.ensureIngestCoord()
		delay0 := 0
		_, err := coord.Notify(e.ctx, ingest.NotifyRequest{
			Source:    "sim-scoped-guard",
			LibraryID: libID,
			Paths:     []string{"Alpha"},
			DelaySec:  &delay0,
		})
		if libID == simLibGDCrypt {
			if !errors.Is(err, ingest.ErrCryptNotDirectlyIngestible) {
				return true, fmt.Errorf("CryptEnabled incremental ingest err=%v, want ErrCryptNotDirectlyIngestible", err)
			}
		} else {
			if !errors.Is(err, ingest.ErrRemoteMountNotDirectlyIngestible) {
				return true, fmt.Errorf("%s incremental ingest err=%v, want ErrRemoteMountNotDirectlyIngestible", libID, err)
			}
		}
		if e.ref.unionCreated {
			wantUnionErr := database.ErrScopedRefreshUnionNotAllowed
			if !e.ref.unionEnabled {
				wantUnionErr = database.ErrScopedRefreshLibraryHidden
			}
			if _, uErr := e.store.CommitScopedRefresh(e.ctx, database.ScopedRefreshRequest{
				LibraryID: e.ref.unionID,
				Dirs:      []database.ScopedRefreshDir{{ParentCID: "Alpha", DirName: "Alpha", RelativePath: "SimUnion/Alpha"}},
			}); !errors.Is(uErr, wantUnionErr) {
				return true, fmt.Errorf("union CommitScopedRefresh err=%v, want %v", uErr, wantUnionErr)
			}
		}
		return true, nil
	}

	// Local plaintext library: execute real CommitScopedRefresh on one directory.
	spec := simSeriesPool[act.SerIdx%len(simSeriesPool)]
	up := e.ref.upstream[libID]
	rootName := filepath.Base(e.localRootFor(libID))
	var files []database.ScopedRefreshFile
	if us, ok := up[spec.key]; ok {
		for _, ub := range us.books {
			files = append(files, database.ScopedRefreshFile{
				FileID:         ub.fileID,
				Name:           ub.name,
				Size:           ub.size,
				SHA1:           ub.sha1,
				FileCreatedAt:  ub.modTime,
				FileModifiedAt: ub.modTime,
			})
		}
	}
	res, err := e.store.CommitScopedRefresh(e.ctx, database.ScopedRefreshRequest{
		LibraryID: libID,
		Dirs: []database.ScopedRefreshDir{{
			ParentCID:    spec.key,
			DirName:      spec.name,
			RelativePath: rootName + "/" + spec.key,
			ModifiedAt:   e.nextModTime(),
			Files:        files,
		}},
	})
	if err != nil {
		return false, fmt.Errorf("CommitScopedRefresh(%s, %s): %w", libID, spec.key, err)
	}
	if !res.Changed {
		return true, nil
	}
	// Update only spec.key in refCatalogModel for libID!
	desired := make(map[string]*refUpstreamSeries, len(lib.series)+1)
	for k, s := range lib.series {
		if k == spec.key {
			continue
		}
		cp := &refUpstreamSeries{
			key: s.key, cid: s.cid, name: s.name, relPath: s.relPath, isNSFW: s.isNSFW,
			books: make(map[string]*refUpstreamBook, len(s.books)),
		}
		for fid, b := range s.books {
			cp.books[fid] = &refUpstreamBook{
				fileID: b.fileID, name: b.name, size: b.size, rawSize: b.rawSize,
				needCalibration: b.needCalibration, numberSort: b.numberSort,
			}
		}
		desired[k] = cp
	}
	if us, ok := up[spec.key]; ok && len(us.books) > 0 {
		desired[spec.key] = us
	}
	if err := e.syncRefLibraryFromCommit(libID, desired); err != nil {
		return false, err
	}
	if e.ref.isUnionMember(libID) {
		refreshKeys := res.AffectedUnionKeys
		if len(refreshKeys) == 0 {
			refreshKeys = []string{spec.key}
		}
		if _, err := e.store.RefreshUnionSeriesKeys(e.ctx, e.ref.unionID, refreshKeys); err != nil {
			return false, fmt.Errorf("RefreshUnionSeriesKeys after scoped refresh: %w", err)
		}
		if err := e.syncRefUnionFromMembers(); err != nil {
			return false, err
		}
	}
	return false, nil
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

func (e *simEnv) actCalibrateColdBookSize(act simAction) error {
	// Prefer a cold book (needCalibration or size==0) in gdrive+crypt, else any physical book.
	var target *refBook
	for _, lid := range []string{simLibGDCrypt, simLibLocal, simLibLocal2} {
		for _, s := range e.ref.libs[lid].series {
			for _, b := range s.books {
				if b.needCalibration || b.size == 0 {
					target = b
					break
				}
				if target == nil {
					target = b
				}
			}
			if target != nil && (target.needCalibration || target.size == 0) {
				break
			}
		}
	}
	if target == nil {
		return nil
	}

	plainSize := int64(4096 + (act.ParamA%8+1)*512)
	rawSize := plainSize + 48
	calCtx := e.adminCtx()
	if act.FlagA {
		calCtx = database.WithOptionalCacheWrites(calCtx, e.discardLogger)
	}
	if err := e.store.CalibrateBookSize(calCtx, target.dbID, plainSize, rawSize, "rk-sim-1"); err != nil {
		return fmt.Errorf("CalibrateBookSize(%s, optional=%v): %w", target.dbID, act.FlagA, err)
	}

	// Verify physical book & union_book_sources & winning union book converged.
	got, err := e.store.DB().QueryContext(e.ctx, `SELECT size, raw_size, need_size_calibration FROM books WHERE id=?`, target.dbID)
	if err != nil {
		return err
	}
	defer func() { _ = got.Close() }()
	if !got.Next() {
		return fmt.Errorf("calibrated book %s missing from DB", target.dbID)
	}
	var dbSize, dbRaw int64
	var dbNeedCal bool
	if err := got.Scan(&dbSize, &dbRaw, &dbNeedCal); err != nil {
		return err
	}
	if err := got.Err(); err != nil {
		return err
	}
	if dbSize != plainSize || dbRaw != rawSize || dbNeedCal {
		return fmt.Errorf("CalibrateBookSize mismatch on %s: got (%d,%d,%v), want (%d,%d,false)",
			target.dbID, dbSize, dbRaw, dbNeedCal, plainSize, rawSize)
	}
	target.size = plainSize
	target.rawSize = rawSize
	target.needCalibration = false
	e.calibratedSinceCatalogBump = true

	if e.ref.unionCreated {
		for _, us := range e.ref.unionSeries {
			for _, ub := range us.books {
				if !slices.Contains(ub.sourceIDs, target.dbID) {
					continue
				}
				var srcSize int64
				if err := e.store.DB().QueryRowContext(e.ctx,
					`SELECT source_size FROM union_book_sources WHERE union_book_id=? AND source_book_id=?`,
					ub.dbID, target.dbID).Scan(&srcSize); err != nil {
					return fmt.Errorf("check union_book_sources.source_size: %w", err)
				}
				if srcSize != plainSize {
					return fmt.Errorf("union_book_sources.source_size=%d, want %d", srcSize, plainSize)
				}
				if ub.winBookID == target.dbID || ub.size == 0 {
					ub.size = plainSize
				}
				var unionDBSize int64
				if err := e.store.DB().QueryRowContext(e.ctx, `SELECT size FROM books WHERE id=?`, ub.dbID).Scan(&unionDBSize); err != nil {
					return err
				}
				if unionDBSize != ub.size {
					return fmt.Errorf("union book %s size=%d after calibration, model wants %d", ub.dbID, unionDBSize, ub.size)
				}
			}
		}
	}
	return nil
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

func (e *simEnv) actDrainSearchFTS(act simAction) error {
	if err := e.store.DrainSearchFTSDirty(e.ctx); err != nil {
		return fmt.Errorf("DrainSearchFTSDirty: %w", err)
	}
	if err := e.verifyOracle6FTSEquivalence(act.ParamA); err != nil {
		return err
	}
	e.ftsCheckedSinceCatalogBump = true
	return nil
}
