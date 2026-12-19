package kobo

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	readercache "github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestCacheRenameKeyDedupAndEdgeCases(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cacheDir := filepath.Join(t.TempDir(), "kobo-cache")
	c, err := NewCache(cacheDir, 10<<20)
	if err != nil {
		t.Fatal(err)
	}

	oldKey := CacheKey{BookID: "b1", ProfileHash: "p1", Revision: "old-rev"}
	newKey := CacheKey{BookID: "b1", ProfileHash: "p1", Revision: "new-rev"}

	// 1. Missing oldKey -> (false, nil).
	if renamed, err := c.RenameKey(oldKey, newKey); err != nil || renamed {
		t.Fatalf("RenameKey(missing) = (%v, %v), want (false, nil)", renamed, err)
	}
	// Same key -> (false, nil).
	if renamed, err := c.RenameKey(oldKey, oldKey); err != nil || renamed {
		t.Fatalf("RenameKey(same) = (%v, %v), want (false, nil)", renamed, err)
	}

	// 2. Normal in-place rename.
	const payloadOld = "kepub-old-bytes-12345"
	if _, err := c.Write(ctx, oldKey, func(w io.Writer) error {
		_, err := io.WriteString(w, payloadOld)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	statsBefore := c.Stats()
	if statsBefore.FileCount != 1 || statsBefore.TotalBytes != int64(len(payloadOld)) {
		t.Fatalf("statsBefore = %+v", statsBefore)
	}

	renamed, err := c.RenameKey(oldKey, newKey)
	if err != nil || !renamed {
		t.Fatalf("RenameKey(normal) = (%v, %v), want (true, nil)", renamed, err)
	}
	if _, ok := c.Get(oldKey); ok {
		t.Fatal("oldKey should no longer exist after RenameKey")
	}
	loc, ok := c.Get(newKey)
	if !ok {
		t.Fatal("newKey should exist after RenameKey")
	}
	gotBytes, err := os.ReadFile(loc)
	if err != nil || string(gotBytes) != payloadOld {
		t.Fatalf("newKey content = (%q, %v), want %q", string(gotBytes), err, payloadOld)
	}
	statsAfter := c.Stats()
	if statsAfter.FileCount != 1 || statsAfter.TotalBytes != statsBefore.TotalBytes {
		t.Fatalf("statsAfter = %+v, want %+v", statsAfter, statsBefore)
	}

	// Idempotent second call -> (false, nil), newKey untouched.
	if renamed, err := c.RenameKey(oldKey, newKey); err != nil || renamed {
		t.Fatalf("RenameKey(idempotent) = (%v, %v), want (false, nil)", renamed, err)
	}

	// 3. Target-already-exists dedup (v4.7.1 already re-converted under newKey).
	oldKey2 := CacheKey{BookID: "b2", ProfileHash: "p1", Revision: "old-rev-2"}
	newKey2 := CacheKey{BookID: "b2", ProfileHash: "p1", Revision: "new-rev-2"}
	const payloadDupOld = "stale-old-kepub-bytes"
	const payloadDupNew = "fresh-v471-reconverted-kepub-bytes!!"
	oldPath2, err := c.Write(ctx, oldKey2, func(w io.Writer) error {
		_, err := io.WriteString(w, payloadDupOld)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(ctx, newKey2, func(w io.Writer) error {
		_, err := io.WriteString(w, payloadDupNew)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	renamed, err = c.RenameKey(oldKey2, newKey2)
	if err != nil || renamed {
		t.Fatalf("RenameKey(dedup) = (%v, %v), want (false, nil)", renamed, err)
	}
	if _, statErr := os.Stat(oldPath2); !os.IsNotExist(statErr) {
		t.Fatalf("stale old file should be removed on dedup, statErr=%v", statErr)
	}
	loc2, ok := c.Get(newKey2)
	if !ok {
		t.Fatal("existing newKey2 must be preserved on dedup")
	}
	gotBytes2, err := os.ReadFile(loc2)
	if err != nil || string(gotBytes2) != payloadDupNew {
		t.Fatalf("preserved newKey2 content = (%q, %v), want %q", string(gotBytes2), err, payloadDupNew)
	}
	statsFinal := c.Stats()
	wantBytes := int64(len(payloadOld) + len(payloadDupNew))
	if statsFinal.FileCount != 2 || statsFinal.TotalBytes != wantBytes {
		t.Fatalf("statsFinal = %+v, want FileCount=2 TotalBytes=%d", statsFinal, wantBytes)
	}
}

func TestMigrateLegacyBookVersionsV46AndV471DualPathsZeroSyncDiff(t *testing.T) {
	t.Parallel()

	// Path 2: Simulated v4.6.0 -> v4.7.2 upgrade with:
	//   - Windows drive-letter CBZ with nanosecond mtime + cached .kepub.epub + page map
	//   - PDF with nanosecond mtime and ZERO derived rows (proves preRecordedOldVers -> 2A hook)
	//   - Union virtual book with NULL file_modified_at inheriting physical source mtime & zip_indexes
	t.Run("v46_to_v472_full_fused_with_pdf_union_and_cbz", func(t *testing.T) {
		ctx := t.Context()
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "v46-kobo.db")

		// Seed a v4.6-like database first via Open, then seed books with nanosecond timestamps,
		// establish a real committed Kobo sync baseline, then roll back short_id_v1_ready &
		// series_sort_keys_v2 & book_version_v2_ready to simulate upgrading from v4.6.0.
		seedStore, err := database.OpenWithOptions(dbPath, database.OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		user, err := seedStore.CreateUser(ctx, database.CreateUserInput{
			Username: "kobo-v46", Password: "KoboPassword123!", AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		userCtx := database.WithUserScope(ctx, user.Scope())

		if err := seedStore.UpsertLibrary(userCtx, database.Library{
			ID: "l_solo", Name: "Solo", ProviderType: database.ProviderLocal, RootCID: `local:C:\Solo`, RootPath: dir, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := seedStore.UpsertLibrary(userCtx, database.Library{
			ID: "l_phys", Name: "Phys", ProviderType: database.ProviderLocal, RootCID: `local:C:\Phys`, RootPath: dir, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}

		const nanoTS = "2024-05-01T12:34:56.789123456Z"
		const creTS = "2025-01-01T00:00:00Z"
		if _, err := seedStore.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_solo', 'l_solo', 'c_solo', 'Solo Manga', 'solo', 2, ?, ?, 's1'),
  ('s_phys', 'l_phys', 'c_phys', 'Union Manga', 'union-manga', 1, ?, ?, 's1')`,
			creTS, creTS, creTS, creTS); err != nil {
			t.Fatal(err)
		}
		if _, err := seedStore.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_cbz',  's_solo', 'l_solo', 'local:C:\Solo\vol01.cbz', 'c_solo', 'vol01.cbz', 4096, '', 'shacbz', ?, 1, ?, ?, 's1'),
  ('b_pdf',  's_solo', 'l_solo', 'local:C:\Solo\guide.pdf', 'c_solo', 'guide.pdf', 8192, '', 'shapdf', ?, 2, ?, ?, 's1'),
  ('b_phys', 's_phys', 'l_phys', 'local:C:\Phys\u01.cbz',   'c_phys', 'u01.cbz',   2048, '', 'shau',   ?, 1, ?, ?, 's1')`,
			nanoTS, creTS, creTS, nanoTS, creTS, creTS, nanoTS, creTS, creTS); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := seedStore.CreateUnionLibrary(userCtx, "UnionKobo", true, []string{"l_phys"})
		if err != nil {
			t.Fatal(err)
		}
		var unionSeriesID, unionBookID string
		if err := seedStore.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, unionLib.ID).Scan(&unionSeriesID); err != nil {
			t.Fatal(err)
		}
		if err := seedStore.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBookID); err != nil {
			t.Fatal(err)
		}
		// Simulate v4.6.0 union virtual book having NULL file_modified_at and missing zip_indexes,
		// while physical b_phys has a nanosecond zip_indexes row and b_cbz has a nanosecond zip_indexes row,
		// and b_pdf intentionally has ZERO derived rows in any of the 5 tables!
		if _, err := seedStore.DB().ExecContext(ctx, `UPDATE books SET file_modified_at=NULL WHERE id=?`, unionBookID); err != nil {
			t.Fatal(err)
		}
		if _, err := seedStore.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES
  ('b_cbz',  'local:C:\Solo\vol01.cbz:zip:4096:shacbz:2024-05-01T12:34:56.789123456Z', 16, '[]', ?, ?),
  ('b_phys', 'local:C:\Phys\u01.cbz:zip:2048:shau:2024-05-01T12:34:56.789123456Z',    20, '[]', ?, ?)`,
			creTS, creTS, creTS, creTS); err != nil {
			t.Fatal(err)
		}

		// Create Kobo device, collection opting in both s_solo and unionSeriesID, and commit v4.6 baseline sync.
		device, err := seedStore.CreateKoboDevice(userCtx, "Clara", "v46-token-hash", "tok")
		if err != nil {
			t.Fatal(err)
		}
		col, err := seedStore.CreateCollection(userCtx, "V46 Sync", false, []string{"s_solo", unionSeriesID})
		if err != nil {
			t.Fatal(err)
		}
		on := true
		if _, err := seedStore.UpdateCollection(userCtx, col.ID, nil, nil, nil, &on); err != nil {
			t.Fatal(err)
		}

		pages, err := readercache.New(seedStore, filepath.Join(dir, "cache"))
		if err != nil {
			t.Fatal(err)
		}
		archives := archive.NewService(seedStore, nil, pages, slog.Default())
		seedKobo, err := NewService(ctx, dir, seedStore, archives)
		if err != nil {
			t.Fatal(err)
		}

		// Commit baseline sync under v4.6.0 timestamps (nanoseconds on b_cbz/b_pdf, NULL on unionBookID).
		planBefore, err := seedKobo.PlanSync(userCtx, device.ID)
		if err != nil || len(planBefore.Changes) != 3 {
			t.Fatalf("baseline v4.6 PlanSync = (%d changes, %v), want 3", len(planBefore.Changes), err)
		}
		if err := seedStore.CommitKoboSync(userCtx, device.ID, planBefore.PreviousPoint, `{"v46":1}`, 100, planBefore.Changes, false); err != nil {
			t.Fatal(err)
		}

		// Seed cached .kepub.epub files and kobo_comic_page_maps under the exact v4.6 CacheKeys.
		oldKeys := make(map[string]CacheKey, 3)
		for _, b := range planBefore.Books {
			k := ComicCacheKey(b, device)
			oldKeys[b.ID] = k
			if _, err := seedKobo.Cache.Write(ctx, k, func(w io.Writer) error {
				_, err := io.WriteString(w, "kepub-data-for-"+b.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := seedStore.SaveKoboComicPageMap(ctx, k.filename(), b.ID, []int{1, 2, 3}); err != nil {
				t.Fatal(err)
			}
		}

		seedKobo.Close()
		archives.Close()
		_ = pages.Close()

		// Roll back upgrade flags to simulate upgrading a v4.6.0 DB to v4.7.2.
		if _, err := seedStore.DB().ExecContext(ctx, `
DELETE FROM settings WHERE key IN ('short_id_v1_ready', 'series_sort_keys_v2', 'book_version_v2_ready');
UPDATE books SET short_id='', content_updated_at='', sort_created_at='', sort_modified_at='';
UPDATE series SET short_id='', ingest_batch_at='', latest_book_content_updated_at='';
`); err != nil {
			t.Fatal(err)
		}
		if err := seedStore.Close(); err != nil {
			t.Fatal(err)
		}

		// Reopen with DeferUpgradeToGate=true, wire Kobo hook, and run RunStartupUpgrade (Path 2).
		store, err := database.OpenWithOptions(dbPath, database.OpenOptions{
			FTSStartDelay:      time.Hour,
			DeferUpgradeToGate: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		pages2, err := readercache.New(store, filepath.Join(dir, "cache"))
		if err != nil {
			t.Fatal(err)
		}
		defer pages2.Close()
		archives2 := archive.NewService(store, nil, pages2, slog.Default())
		defer archives2.Close()
		koboSvc, err := NewService(ctx, dir, store, archives2)
		if err != nil {
			t.Fatal(err)
		}
		defer koboSvc.Close()

		store.SetBookVersionMigrationHook(koboSvc.MigrateLegacyBookVersions)

		if err := store.RunStartupUpgrade(ctx, nil); err != nil {
			t.Fatalf("v4.6 -> v4.7.2 RunStartupUpgrade: %v", err)
		}

		// Verify PlanSync yields 0 ChangedEntitlement and 0 IsRemoved!
		planAfter, err := koboSvc.PlanSync(userCtx, device.ID)
		if err != nil {
			t.Fatalf("post-upgrade PlanSync: %v", err)
		}
		if len(planAfter.Changes) != 0 {
			t.Fatalf("expected 0 PlanSync changes after v4.6->v4.7.2 alignment, got %d: %+v", len(planAfter.Changes), planAfter.Changes)
		}
		if len(planAfter.Books) != 3 {
			t.Fatalf("expected 3 active synced books, got %d", len(planAfter.Books))
		}

		// Verify all 3 .kepub.epub artifacts & kobo_comic_page_maps were renamed in place!
		for _, b := range planAfter.Books {
			newKey := ComicCacheKey(b, device)
			oldKey := oldKeys[b.ID]
			if newKey == oldKey {
				t.Fatalf("test fixture bug: book %s CacheKey did not change between v4.6 and v4.7.2", b.ID)
			}
			if _, ok := koboSvc.Cache.Get(oldKey); ok {
				t.Fatalf("old CacheKey still present for %s", b.ID)
			}
			loc, ok := koboSvc.Cache.Get(newKey)
			if !ok {
				t.Fatalf("new CacheKey missing for %s (PDF without derived rows or union book missed!)", b.ID)
			}
			raw, err := os.ReadFile(loc)
			if err != nil || string(raw) != "kepub-data-for-"+b.ID {
				t.Fatalf("renamed cache content for %s = (%q, %v)", b.ID, string(raw), err)
			}
			pm, err := store.KoboComicPageMaps(ctx, []string{oldKey.filename(), newKey.filename()})
			if err != nil {
				t.Fatal(err)
			}
			if len(pm[oldKey.filename()]) != 0 || len(pm[newKey.filename()]) != 3 {
				t.Fatalf("page map alignment for %s = %+v", b.ID, pm)
			}
		}

		// Verify union virtual book zip_indexes was resurrected via P1-3!
		var unionPages int
		if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, unionBookID).Scan(&unionPages); err != nil || unionPages != 20 {
			t.Fatalf("resurrected union zip_indexes page_count = (%d, %v), want (20, nil)", unionPages, err)
		}
	})

	// Path 3: Simulated v4.7.1 -> v4.7.2 fast upgrade with:
	//   - Normal CBZ renamed in place
	//   - Already-reconverted v4.7.1 CBZ deduped cleanly (new .kepub.epub + new page map kept, old deleted)
	//   - Genuine metadata-changed CBZ preserves its sync delta (revision NOT falsely rewritten)
	//   - Union virtual book zip_indexes resurrected & synced with 0 diff
	t.Run("v471_to_v472_fast_path_with_dedup_and_genuine_meta_change", func(t *testing.T) {
		ctx := t.Context()
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "v471-kobo.db")

		seedStore, err := database.OpenWithOptions(dbPath, database.OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		user, err := seedStore.CreateUser(ctx, database.CreateUserInput{
			Username: "kobo-v471", Password: "KoboPassword123!", AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		userCtx := database.WithUserScope(ctx, user.Scope())

		if err := seedStore.UpsertLibrary(userCtx, database.Library{
			ID: "l_v471", Name: "V471", ProviderType: database.ProviderLocal, RootCID: `local:C:\V471`, RootPath: dir, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := seedStore.UpsertLibrary(userCtx, database.Library{
			ID: "l_u_phys", Name: "UPhys471", ProviderType: database.ProviderLocal, RootCID: `local:C:\UPhys471`, RootPath: dir, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		const (
			oldNanoTS = "2024-05-01T12:34:56.789123456Z"
			newMS     = "2024-05-01T12:34:56.789Z"
			creTS     = "2025-01-01T00:00:00.000Z"
		)
		if _, err := seedStore.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_norm',   '0123456789S01', 'l_v471',   'c1', 'Normal Series',  'norm',       2, ?, ?, 's1'),
  ('s_meta',   '0123456789S02', 'l_v471',   'c2', 'Original Title', 'meta',       1, ?, ?, 's1'),
  ('s_u_phys', '0123456789S03', 'l_u_phys', 'cu', 'Union V471',     'union-v471', 1, ?, ?, 's1')`,
			creTS, creTS, creTS, creTS, creTS, creTS); err != nil {
			t.Fatal(err)
		}
		if _, err := seedStore.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_norm',   '0123456789B01', 's_norm',   'l_v471',   'local:C:\V471\norm.cbz',    'c1', 'norm.cbz',  4096, '', 'sh1', ?, 1, ?, ?, 's1'),
  ('b_dedup',  '0123456789B02', 's_norm',   'l_v471',   'local:C:\V471\dedup.cbz',   'c1', 'dedup.cbz', 4096, '', 'sh2', ?, 2, ?, ?, 's1'),
  ('b_meta',   '0123456789B03', 's_meta',   'l_v471',   'local:C:\V471\meta.cbz',    'c2', 'meta.cbz',  4096, '', 'sh3', ?, 1, ?, ?, 's1'),
  ('b_u_phys', '0123456789B04', 's_u_phys', 'l_u_phys', 'local:C:\UPhys471\u01.cbz', 'cu', 'u01.cbz',   2048, '', 'shu', ?, 1, ?, ?, 's1')`,
			oldNanoTS, creTS, creTS, oldNanoTS, creTS, creTS, oldNanoTS, creTS, creTS, oldNanoTS, creTS, creTS); err != nil {
			t.Fatal(err)
		}
		unionLib, _, err := seedStore.CreateUnionLibrary(userCtx, "UnionV471", true, []string{"l_u_phys"})
		if err != nil {
			t.Fatal(err)
		}
		var unionSeriesID, unionBookID string
		if err := seedStore.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, unionLib.ID).Scan(&unionSeriesID); err != nil {
			t.Fatal(err)
		}
		if err := seedStore.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBookID); err != nil {
			t.Fatal(err)
		}

		// Create Kobo devices:
		//  - device: synced pre-v4.7.1 baseline (Libra)
		//  - prewarmDevice: NEVER synced yet (0 entitlements), distinct profile (Clara BW) with pre-warmed cache + page map
		device, err := seedStore.CreateKoboDevice(userCtx, "Libra", "v471-token-hash", "tok")
		if err != nil {
			t.Fatal(err)
		}
		prewarmDevice, err := seedStore.CreateKoboDevice(userCtx, "ClaraPrewarm", "v471-prewarm-hash", "pwk")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := seedStore.DB().ExecContext(ctx, `UPDATE kobo_devices SET model_id='kobo_clara_bw' WHERE id=?`, prewarmDevice.ID); err != nil {
			t.Fatal(err)
		}
		prewarmDevice, err = seedStore.KoboDeviceByID(userCtx, prewarmDevice.ID)
		if err != nil {
			t.Fatal(err)
		}
		col, err := seedStore.CreateCollection(userCtx, "V471 Sync", false, []string{"s_norm", "s_meta", unionSeriesID})
		if err != nil {
			t.Fatal(err)
		}
		on := true
		if _, err := seedStore.UpdateCollection(userCtx, col.ID, nil, nil, nil, &on); err != nil {
			t.Fatal(err)
		}

		pages, err := readercache.New(seedStore, filepath.Join(dir, "cache"))
		if err != nil {
			t.Fatal(err)
		}
		archives := archive.NewService(seedStore, nil, pages, slog.Default())
		seedKobo, err := NewService(ctx, dir, seedStore, archives)
		if err != nil {
			t.Fatal(err)
		}

		planOld, err := seedKobo.PlanSync(userCtx, device.ID)
		if err != nil || len(planOld.Changes) != 4 {
			t.Fatalf("baseline PlanSync = (%d, %v), want 4", len(planOld.Changes), err)
		}
		if err := seedStore.CommitKoboSync(userCtx, device.ID, planOld.PreviousPoint, `{"v47":1}`, 100, planOld.Changes, false); err != nil {
			t.Fatal(err)
		}

		oldKeys := make(map[string]CacheKey, 4)
		var prewarmOldKey CacheKey
		for _, b := range planOld.Books {
			k := ComicCacheKey(b, device)
			oldKeys[b.ID] = k
			if _, err := seedKobo.Cache.Write(ctx, k, func(w io.Writer) error {
				_, err := io.WriteString(w, "old-kepub-"+b.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := seedStore.SaveKoboComicPageMap(ctx, k.filename(), b.ID, []int{1, 2}); err != nil {
				t.Fatal(err)
			}
			if b.ID == unionBookID {
				prewarmOldKey = ComicCacheKey(b, prewarmDevice)
				if _, err := seedKobo.Cache.Write(ctx, prewarmOldKey, func(w io.Writer) error {
					_, err := io.WriteString(w, "prewarm-unsynced-union-kepub")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if err := seedStore.SaveKoboComicPageMap(ctx, prewarmOldKey.filename(), b.ID, []int{1, 2, 3, 4, 5}); err != nil {
					t.Fatal(err)
				}
			}
		}

		// Now simulate what v4.7.1 did:
		//  - books.file_modified_at was truncated to millisecond precision (including b_u_phys and unionBookID)
		//  - zip_indexes still holds the old nanosecond versions ONLY for physical books (b_norm, b_dedup, b_meta, b_u_phys);
		//    unionBookID intentionally has ZERO rows in all 5 derived tables!
		//  - b_dedup was already re-converted in v4.7.1 under the new CacheKey (so BOTH old & new cache files & page maps exist!)
		//  - s_meta had its title genuinely edited after the last Kobo sync!
		if _, err := seedStore.DB().ExecContext(ctx, `UPDATE books SET file_modified_at=? WHERE id IN ('b_norm','b_dedup','b_meta','b_u_phys',?)`, newMS, unionBookID); err != nil {
			t.Fatal(err)
		}
		if _, err := seedStore.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES
  ('b_norm',   'local:C:\V471\norm.cbz:zip:4096:sh1:2024-05-01T12:34:56.789123456Z',    10, '[]', ?, ?),
  ('b_dedup',  'local:C:\V471\dedup.cbz:zip:4096:sh2:2024-05-01T12:34:56.789123456Z',   12, '[]', ?, ?),
  ('b_meta',   'local:C:\V471\meta.cbz:zip:4096:sh3:2024-05-01T12:34:56.789123456Z',    14, '[]', ?, ?),
  ('b_u_phys', 'local:C:\UPhys471\u01.cbz:zip:2048:shu:2024-05-01T12:34:56.789123456Z',  18, '[]', ?, ?)`,
			creTS, creTS, creTS, creTS, creTS, creTS, creTS, creTS); err != nil {
			t.Fatal(err)
		}
		// Explicitly verify unionBookID has zero rows in all 5 derived tables before upgrade.
		for _, q := range []string{
			`DELETE FROM series_thumbnails WHERE source_book_id=?`,
			`DELETE FROM book_thumbnails WHERE book_id=?`,
			`DELETE FROM zip_indexes WHERE book_id=?`,
			`DELETE FROM book_metadata WHERE book_id=?`,
			`UPDATE books SET epub_layout='', epub_layout_version='', reading_dir_hint='' WHERE id=?`,
		} {
			if _, err := seedStore.DB().ExecContext(ctx, q, unionBookID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := seedStore.DB().ExecContext(ctx, `INSERT INTO series_metadata(series_id,title,updated_at) VALUES('s_meta','Edited Series Title',?)`, creTS); err != nil {
			t.Fatal(err)
		}
		if _, err := seedStore.DB().ExecContext(ctx, `DELETE FROM settings WHERE key='book_version_v2_ready'`); err != nil {
			t.Fatal(err)
		}

		dedupBookNew, err := seedStore.BookByID(userCtx, "b_dedup")
		if err != nil {
			t.Fatal(err)
		}
		dedupNewKey := ComicCacheKey(dedupBookNew, device)
		if _, err := seedKobo.Cache.Write(ctx, dedupNewKey, func(w io.Writer) error {
			_, err := io.WriteString(w, "fresh-v471-dedup-kepub")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := seedStore.SaveKoboComicPageMap(ctx, dedupNewKey.filename(), "b_dedup", []int{1, 2, 3, 4}); err != nil {
			t.Fatal(err)
		}

		if err := seedStore.DrainSearchFTSDirty(ctx); err != nil {
			t.Fatal(err)
		}
		seedKobo.Close()
		archives.Close()
		_ = pages.Close()
		if err := seedStore.Close(); err != nil {
			t.Fatal(err)
		}

		// Reopen on v4.7.2 (Path 3), wire hook, and run RunStartupUpgrade.
		store, err := database.OpenWithOptions(dbPath, database.OpenOptions{
			FTSStartDelay:      time.Hour,
			DeferUpgradeToGate: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		pages2, err := readercache.New(store, filepath.Join(dir, "cache"))
		if err != nil {
			t.Fatal(err)
		}
		defer pages2.Close()
		archives2 := archive.NewService(store, nil, pages2, slog.Default())
		defer archives2.Close()
		koboSvc, err := NewService(ctx, dir, store, archives2)
		if err != nil {
			t.Fatal(err)
		}
		defer koboSvc.Close()

		store.SetBookVersionMigrationHook(koboSvc.MigrateLegacyBookVersions)

		if err := store.RunStartupUpgrade(ctx, nil); err != nil {
			t.Fatalf("v4.7.1 -> v4.7.2 RunStartupUpgrade: %v", err)
		}

		// Verify PlanSync: b_norm, b_dedup, AND unionBookID (zero derived rows of its own!)
		// MUST produce 0 ChangedEntitlement and 0 IsRemoved; ONLY b_meta (genuine title edit) appears!
		planAfter, err := koboSvc.PlanSync(userCtx, device.ID)
		if err != nil {
			t.Fatalf("post-v471 PlanSync: %v", err)
		}
		if len(planAfter.Changes) != 1 || planAfter.Changes[0].ItemID != "b_meta" || planAfter.Changes[0].IsRemoved {
			t.Fatalf("expected ONLY genuine metadata-edited b_meta in PlanSync changes, got %+v", planAfter.Changes)
		}
		if len(planAfter.Books) != 4 {
			t.Fatalf("expected 4 active synced books (including unionBookID), got %d", len(planAfter.Books))
		}

		// Verify unionBookID cache, page map, and zip_indexes were migrated & resurrected on Path 3!
		unionBookNew, err := store.BookByID(userCtx, unionBookID)
		if err != nil {
			t.Fatal(err)
		}
		unionNewKey := ComicCacheKey(unionBookNew, device)
		if unionNewKey == oldKeys[unionBookID] {
			t.Fatal("test fixture bug: unionBookID CacheKey did not change")
		}
		if _, ok := koboSvc.Cache.Get(oldKeys[unionBookID]); ok {
			t.Fatal("old unionBookID cache key should be renamed away")
		}
		unionLoc, ok := koboSvc.Cache.Get(unionNewKey)
		if !ok {
			t.Fatal("new unionBookID cache key missing after Path 3 union propagation")
		}
		unionBytes, err := os.ReadFile(unionLoc)
		if err != nil || string(unionBytes) != "old-kepub-"+unionBookID {
			t.Fatalf("union cache bytes = (%q, %v)", string(unionBytes), err)
		}
		unionPM, err := store.KoboComicPageMaps(ctx, []string{oldKeys[unionBookID].filename(), unionNewKey.filename()})
		if err != nil {
			t.Fatal(err)
		}
		if len(unionPM[oldKeys[unionBookID].filename()]) != 0 || len(unionPM[unionNewKey.filename()]) != 2 {
			t.Fatalf("union page map alignment = %+v", unionPM)
		}
		var unionZipPages int
		if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, unionBookID).Scan(&unionZipPages); err != nil || unionZipPages != 18 {
			t.Fatalf("resurrected union zip_indexes page_count = (%d, %v), want (18, nil)", unionZipPages, err)
		}

		// Verify unsynced pre-warmed device (0 entitlements) had its .kepub.epub & page map migrated!
		prewarmNewKey := ComicCacheKey(unionBookNew, prewarmDevice)
		if prewarmNewKey == prewarmOldKey {
			t.Fatal("test fixture bug: prewarmDevice CacheKey did not change")
		}
		if _, ok := koboSvc.Cache.Get(prewarmOldKey); ok {
			t.Fatal("stale unsynced prewarm cache key must be renamed away")
		}
		prewarmLoc, ok := koboSvc.Cache.Get(prewarmNewKey)
		if !ok {
			t.Fatal("unsynced prewarm cache key missing after MigrateLegacyBookVersions")
		}
		prewarmBytes, err := os.ReadFile(prewarmLoc)
		if err != nil || string(prewarmBytes) != "prewarm-unsynced-union-kepub" {
			t.Fatalf("prewarm cache bytes = (%q, %v)", string(prewarmBytes), err)
		}
		prewarmPM, err := store.KoboComicPageMaps(ctx, []string{prewarmOldKey.filename(), prewarmNewKey.filename()})
		if err != nil {
			t.Fatal(err)
		}
		if len(prewarmPM[prewarmOldKey.filename()]) != 0 || len(prewarmPM[prewarmNewKey.filename()]) != 5 {
			t.Fatalf("unsynced prewarm page map alignment = %+v", prewarmPM)
		}

		// Verify b_dedup kept its fresh v4.7.1 file and fresh [1,2,3,4] page map, while removing old file & old page map.
		if _, ok := koboSvc.Cache.Get(oldKeys["b_dedup"]); ok {
			t.Fatal("stale old b_dedup cache key must be deleted on dedup")
		}
		dedupLoc, ok := koboSvc.Cache.Get(dedupNewKey)
		if !ok {
			t.Fatal("fresh v4.7.1 b_dedup cache key must be preserved")
		}
		dedupBytes, err := os.ReadFile(dedupLoc)
		if err != nil || string(dedupBytes) != "fresh-v471-dedup-kepub" {
			t.Fatalf("dedup cache bytes = (%q, %v)", string(dedupBytes), err)
		}
		dedupPM, err := store.KoboComicPageMaps(ctx, []string{oldKeys["b_dedup"].filename(), dedupNewKey.filename()})
		if err != nil {
			t.Fatal(err)
		}
		if len(dedupPM[oldKeys["b_dedup"].filename()]) != 0 || len(dedupPM[dedupNewKey.filename()]) != 4 {
			t.Fatalf("dedup page maps = %+v, want only new key with 4 entries", dedupPM)
		}

		// Verify b_norm renamed in place and kept its [1,2] page map.
		normBookNew, err := store.BookByID(userCtx, "b_norm")
		if err != nil {
			t.Fatal(err)
		}
		normNewKey := ComicCacheKey(normBookNew, device)
		if _, ok := koboSvc.Cache.Get(oldKeys["b_norm"]); ok {
			t.Fatal("old b_norm cache key should be gone")
		}
		normLoc, ok := koboSvc.Cache.Get(normNewKey)
		if !ok {
			t.Fatal("new b_norm cache key should exist")
		}
		normBytes, err := os.ReadFile(normLoc)
		if err != nil || string(normBytes) != "old-kepub-b_norm" {
			t.Fatalf("norm cache bytes = (%q, %v)", string(normBytes), err)
		}

		// Verify idempotency: re-running MigrateLegacyBookVersions with same map is a safe no-op.
		if err := koboSvc.MigrateLegacyBookVersions(ctx, map[string]string{
			"b_norm":  `local:C:\V471\norm.cbz:zip:4096:sh1:2024-05-01T12:34:56.789123456Z`,
			"b_dedup": `local:C:\V471\dedup.cbz:zip:4096:sh2:2024-05-01T12:34:56.789123456Z`,
		}); err != nil {
			t.Fatalf("idempotent re-run MigrateLegacyBookVersions: %v", err)
		}
		// Verify no SQLite errors if zero Kobo devices exist (fast-path).
		if _, err := store.DB().ExecContext(ctx, `DELETE FROM kobo_devices`); err != nil {
			t.Fatal(err)
		}
		if err := koboSvc.MigrateLegacyBookVersions(ctx, map[string]string{"b_norm": "x"}); err != nil {
			t.Fatalf("zero-device fast path failed: %v", err)
		}
		// Also verify empty map fast-path returns nil immediately.
		if err := koboSvc.MigrateLegacyBookVersions(ctx, nil); err != nil {
			t.Fatalf("empty oldVersions fast path failed: %v", err)
		}
	})
}
