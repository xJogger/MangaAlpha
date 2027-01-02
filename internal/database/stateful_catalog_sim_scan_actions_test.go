package database_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
)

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
