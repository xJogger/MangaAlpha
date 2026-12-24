package perfbench

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

const timeLayout = "2006-01-02T15:04:05.000Z"

type plannedSeries struct {
	owner, title, modified, created string
	volumes, layers, subject        int
	nsfw, replica                   bool
}

func planCatalog(spec scaleSpec, seed int64) []plannedSeries {
	rng := rand.New(rand.NewPCG(uint64(seed), 13))
	prefixes := []string{"星砂", "纸舟", "冬岛", "银树", "青岚", "月台", "玻璃", "长夜"}
	suffixes := []string{"记录", "远航", "来信", "曲谱", "画册", "旅人", "手札", "地图"}
	var plan []plannedSeries
	// Three of the visible slots are the separately generated local archives.
	for visible := 0; visible < spec.visible-3; {
		i := len(plan) + 1
		p := plannedSeries{
			title: fmt.Sprintf("%s%s %05d", prefixes[rng.IntN(len(prefixes))], suffixes[rng.IntN(len(suffixes))], i),
			owner: mainLibrary, layers: 1, volumes: 5 + rng.IntN(26),
			created:  fixtureTime.AddDate(0, 0, -rng.IntN(1500)).Format(timeLayout),
			modified: fixtureTime.AddDate(0, 0, -rng.IntN(700)).Format(timeLayout),
			subject:  1_000_000 + i,
		}
		if p.created > p.modified {
			p.created, p.modified = p.modified, p.created
		}
		p.nsfw = i > 8+2*spec.groups && i%9 == 0
		if i > 8 {
			switch n := rng.IntN(100); {
			case n < 70:
			case n < 92:
				p.owner, p.layers = secondLibrary, 2
			default:
				p.owner, p.layers = vaultLibrary, 2
			}
			p.replica = p.layers == 2 && i%17 == 0
			if i <= 8+2*spec.groups {
				p.subject = 2_000_000 + (i-9)/2
			} else if i%5 == 0 {
				p.subject = 0
			}
			// The shelf deliberately never merges one-shots. Leave both
			// versions of every duplicate group eligible for grouping.
			if i > 8+2*spec.groups && i%8 == 0 {
				p.volumes = 1
			}
		}
		switch i {
		case 1:
			p.volumes = spec.big
			p.title = ftsChinese + " " + ftsLatin
		case 2:
			p.volumes = spec.monster
		case 3:
			p.volumes = 17
		case 4:
			p.volumes = 1
		case 5:
			p.owner, p.layers, p.replica, p.volumes = secondLibrary, 2, true, 14
		case 8:
			p.owner, p.layers, p.replica, p.nsfw = secondLibrary, 2, true, true
		}
		if !p.nsfw {
			visible++
		}
		plan = append(plan, p)
	}

	total := 3
	for _, p := range plan {
		total += p.layers*p.volumes + min(p.volumes, 3)*boolNumber(p.replica)
	}
	// Adjust ordinary series by a volume at a time, preserving the fixed slots
	// and the one-shot tail. A main-library row can absorb an odd remainder.
	order := rng.Perm(len(plan))
	for total != spec.books {
		before := total
		for _, i := range order {
			p := &plan[i]
			if total < spec.books && i >= 8 && p.volumes >= 5 && p.volumes < 30 && total+p.layers <= spec.books {
				p.volumes++
				total += p.layers
			}
			if total > spec.books && i >= 8 && p.volumes > 5 && total-p.layers >= spec.books {
				p.volumes--
				total -= p.layers
			}
		}
		if before == total {
			break
		}
	}
	return plan
}

func medianSeries(plan []plannedSeries) string {
	var visible []int
	for i, series := range plan {
		if !series.nsfw {
			visible = append(visible, i)
		}
	}
	sort.SliceStable(visible, func(i, j int) bool {
		return plan[visible[i]].volumes < plan[visible[j]].volumes
	})
	i := visible[len(visible)/2]
	library := mainLibrary
	if plan[i].layers == 2 {
		library = unionLibrary
	}
	return catalogSeriesID(i+1, library)
}

func boolNumber(b bool) int {
	if b {
		return 1
	}
	return 0
}

// perfBookIDPad pads synthetic book IDs to ~170 bytes, matching realistic URL-safe
// Base64 path IDs so SQLite B-tree leaf fanout mirrors production large libraries.
const perfBookIDPad = "L3N5bnRoZXRpYy9tYW5nYS9hcmNoaXZlL2NvbGxlY3Rpb24vZGlnaXRhbC1tYXN0ZXIvaGlnaC1yZXNvbHV0aW9uL3ZvbHVtZS1wYXRoLWV4YW1wbGUvc2VyaWVzLWZvbGRlci92b2x1bWU"

func catalogSeriesID(ordinal int, library string) string {
	return fmt.Sprintf("perf-s%05d-%s", ordinal, library)
}

func catalogBookIDForSeries(seriesID string, volume int) string {
	return fmt.Sprintf("%s-%s-%04d", seriesID, perfBookIDPad, volume)
}

func catalogBookID(ordinal int, library string, volume int) string {
	return catalogBookIDForSeries(catalogSeriesID(ordinal, library), volume)
}

func buildBase(ctx context.Context, dir string, options Options, spec scaleSpec) (m Manifest, err error) {
	if err := writeArchives(filepath.Join(dir, "archives"), options.Seed); err != nil {
		return m, err
	}
	store, err := database.Open(dbPath(dir))
	if err != nil {
		return m, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	m = Manifest{
		SchemaVersion: fixtureVersion, Scale: options.Scale, Seed: options.Seed, Analyze: options.Analyze,
		DataDir: "data", ArchivesDir: "archives", ArchivePassword: archivePassword,
		Credentials: Credentials{Admin: Credential{"perfadmin", "PerfPassword123!"}, Reader: Credential{"perfreader", "PerfPassword123!"}},
		Slots: Slots{
			MainLibraryID: mainLibrary, UnionLibraryID: unionLibrary, SyntheticLocalLibraryID: localLibrary,
			BigSeriesID: catalogSeriesID(1, mainLibrary), MonsterSeriesID: catalogSeriesID(2, mainLibrary),
			OneshotSeriesID: catalogSeriesID(4, mainLibrary),
			UnionSeriesID:   catalogSeriesID(5, unionLibrary),
			FirstBookID:     catalogBookID(1, mainLibrary, 1), MidBookID: catalogBookID(1, mainLibrary, (spec.big+1)/2),
			LastBookID: catalogBookID(1, mainLibrary, spec.big), UnionBookID: catalogBookID(5, unionLibrary, 1),
			CommonTag: commonTag, RareTag: rareTag, FTSQuery: ftsChinese,
		},
	}
	if err := seedCatalog(ctx, store, dir, spec, &m); err != nil {
		return m, err
	}
	if err := seedBangumi(ctx, dir, spec.bangumiSubjects, options.Seed); err != nil {
		return m, fmt.Errorf("seed Bangumi archive: %w", err)
	}
	if err := seedAccounts(ctx, store, m); err != nil {
		return m, err
	}
	if err := seedCovers(ctx, store, dir, m); err != nil {
		return m, err
	}
	if err := store.WaitSearchIndexReady(ctx); err != nil {
		return m, fmt.Errorf("build synthetic FTS indexes: %w", err)
	}
	if options.Analyze {
		if _, err := store.DB().ExecContext(ctx, "ANALYZE"); err != nil {
			return m, err
		}
	}
	if err := readCounts(ctx, store.DB(), &m); err != nil {
		return m, err
	}
	if m.Counts.VisibleSeries != spec.visible || m.Counts.Books != spec.books || m.Counts.DupBgmGroups != spec.groups {
		return m, fmt.Errorf("synthetic catalog does not match the %s scale: %+v", options.Scale, m.Counts)
	}
	if err := checkpoint(ctx, store.DB()); err != nil {
		return m, err
	}
	return m, writeManifest(dir, m)
}

func checkpoint(ctx context.Context, db *sql.DB) error {
	var busy, walFrames, checkpointed int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &walFrames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("could not truncate synthetic fixture WAL")
	}
	return nil
}

func insertLibrary(ctx context.Context, tx *sql.Tx, id, name, provider, root, account string) error {
	stamp := fixtureTime.Format(timeLayout)
	_, err := tx.ExecContext(ctx, `INSERT INTO libraries
(id,name,provider_type,root_cid,root_path,webdav_account_id,oneshots_directory,created_at,updated_at,last_scan_status,last_scan_completed_at)
VALUES(?,?,?,?,?,?,'_oneshots',?,?,'completed',?)`, id, name, provider, id, root, account, stamp, stamp, stamp)
	return err
}

func insertArchiveBook(ctx context.Context, tx *sql.Tx, dir, library, key, title, filename string) (string, string, error) {
	info, err := os.Stat(filepath.Join(dir, "archives", filename))
	if err != nil {
		return "", "", err
	}
	stamp := fixtureTime.Format(timeLayout)
	sortKey := stamp + "|" + stamp
	sid, bid := "perf-s-"+key, "perf-b-"+key
	if _, err := tx.ExecContext(ctx, `INSERT INTO series
(id,library_id,cid,name,relative_path,file_modified_at,ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'perfseed')`, sid, library, key, title, "", stamp, stamp, stamp, sortKey, sortKey, stamp, stamp); err != nil {
		return "", "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO books
(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,number_sort,content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',?,?,1,?,?,?,?,?,'perfseed')`, bid, sid, library, filename, key, filename, info.Size(), stamp, stamp, stamp, sortKey, sortKey, stamp, stamp)
	return sid, bid, err
}

func seedCatalog(ctx context.Context, store *database.Store, dir string, spec scaleSpec, m *Manifest) (err error) {
	conn, err := store.DB().Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// The stage is disposable until committed and checkpointed. This setting
	// is connection-local. Restore the production value before returning it.
	if _, err := conn.ExecContext(ctx, "PRAGMA synchronous=OFF"); err != nil {
		return err
	}
	defer func() {
		_, restoreErr := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA synchronous=NORMAL")
		err = errors.Join(err, restoreErr)
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, lib := range []struct{ id, name, provider, root string }{
		{mainLibrary, "Perf main shelf", "local", "catalog/main"},
		{secondLibrary, "Perf secondary shelf", "local", "catalog/secondary"},
		{vaultLibrary, "Perf archive shelf", "local", "catalog/vault"},
		{unionLibrary, "Perf layered shelf", "union", ""},
		{localLibrary, "Perf local archives", "local", "archives"},
	} {
		if err := insertLibrary(ctx, tx, lib.id, lib.name, lib.provider, lib.root, ""); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at)
VALUES(?,?,0,?),(?,?,1,?)`, unionLibrary, secondLibrary, fixtureTime.Format(timeLayout), unionLibrary, vaultLibrary, fixtureTime.Format(timeLayout)); err != nil {
		return err
	}
	for _, asset := range []struct {
		key, title, filename string
		seriesID, bookID     *string
	}{
		{"cbz", "Perf Synthetic CBZ", cbzName, &m.Slots.SyntheticCBZSeriesID, &m.Slots.SyntheticCBZBookID},
		{"pdf", "Perf Synthetic PDF", pdfName, &m.Slots.SyntheticPDFSeriesID, &m.Slots.SyntheticPDFBookID},
		{"enc", "Perf Synthetic ZipCrypto", encName, &m.Slots.SyntheticEncSeriesID, &m.Slots.SyntheticEncBookID},
	} {
		*asset.seriesID, *asset.bookID, err = insertArchiveBook(ctx, tx, dir, localLibrary, asset.key, asset.title, asset.filename)
		if err != nil {
			return err
		}
	}
	if err := populateCatalog(ctx, tx, planCatalog(spec, m.Seed), m); err != nil {
		return err
	}
	if err := seedPerformanceRows(ctx, tx, spec); err != nil {
		return err
	}
	return tx.Commit()
}

func seedAccounts(ctx context.Context, store *database.Store, m Manifest) error {
	if _, err := store.ClaimAdmin(ctx, m.Credentials.Admin.Username, m.Credentials.Admin.Password); err != nil {
		return err
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: m.Credentials.Reader.Username, Password: m.Credentials.Reader.Password,
		AllowedLibraryIDs: []string{mainLibrary, unionLibrary},
	})
	if err != nil {
		return err
	}
	book, err := store.BookByID(ctx, m.Slots.SyntheticEncBookID)
	if err != nil {
		return err
	}
	if err := store.SaveArchivePasswordBinding(ctx, book, archivePassword); err != nil {
		return err
	}
	if err := store.SetSetting(ctx, "page_prefetch_count", "0"); err != nil {
		return err
	}
	return store.WithTx(ctx, func(tx *sql.Tx) error {
		// Leave enough distinct timestamps and series for several history pages.
		count := min(800, scales[m.Scale].visible/3)
		for role, user := range []string{database.PrimaryAdminUserID, reader.ID} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO book_read_progress
(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
SELECT ?, b.id, b.series_id, b.number_sort=1, CASE WHEN b.number_sort=1 THEN 49 ELSE 3+b.rowid%38 END,
 strftime('%Y-%m-%dT%H:%M:%SZ', ?, printf('-%d minutes',b.rowid/10)),
 CASE WHEN b.number_sort=1 THEN strftime('%Y-%m-%dT%H:%M:%SZ', ?, printf('-%d minutes',b.rowid/10)) END,
 strftime('%Y-%m-%dT%H:%M:%SZ', ?, printf('-%d minutes',b.rowid/10))
FROM books b JOIN series_metadata sm ON sm.series_id=b.series_id
WHERE b.library_id=? AND b.number_sort<=2 AND sm.is_nsfw=0 AND b.rowid%2=?
ORDER BY b.rowid LIMIT ?`, user, fixtureTime.Format(timeLayout), fixtureTime.Format(timeLayout), fixtureTime.Format(timeLayout), mainLibrary, role, count); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO book_page_progress
(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
SELECT user_id,book_id,series_id,page,page,50,updated_at FROM book_read_progress WHERE user_id=?`, user); err != nil {
				return err
			}
		}
		return nil
	})
}

func seedCovers(ctx context.Context, store *database.Store, dir string, m Manifest) error {
	thumbs, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "data", "thumbnails", "series"), filepath.Join(dir, "data"), nil)
	if err != nil {
		return err
	}
	ids := []string{m.Slots.FirstBookID, catalogBookID(2, mainLibrary, 1), catalogBookIDForSeries(m.Slots.MedianSeriesID, 1),
		catalogBookID(4, mainLibrary, 1), m.Slots.UnionBookID, m.Slots.SyntheticCBZBookID,
		m.Slots.SyntheticPDFBookID, m.Slots.SyntheticEncBookID}
	for i, id := range ids {
		book, err := store.BookByID(ctx, id)
		if err != nil {
			return err
		}
		page, err := drawPage(m.Seed, i, 360, 480)
		if err != nil {
			return err
		}
		if err := thumbs.Generate(ctx, book, page); err != nil {
			return err
		}
	}
	return nil
}
