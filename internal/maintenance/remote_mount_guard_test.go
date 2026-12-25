package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

type trapVirtualMediaProvider struct {
	listCalls atomic.Int32
	readCalls atomic.Int32
}

func (p *trapVirtualMediaProvider) ListVirtualPages(_ context.Context, _ database.Library, _ database.Book) ([]archive.VirtualPageMeta, error) {
	p.listCalls.Add(1)
	return nil, errors.New("virtual media provider must not be called by maintenance indexing")
}

func (p *trapVirtualMediaProvider) ReadVirtualPage(_ context.Context, _ database.Library, _ database.Book, _ int) (archive.VirtualPageContent, error) {
	p.readCalls.Add(1)
	return archive.VirtualPageContent{}, errors.New("virtual media provider must not be called by maintenance indexing")
}

func TestMaintenanceIndexSkipsVirtualBooksAndDisabledPhysicalUnionLayers(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "maint-virt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MaintSuw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://maint-suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_suw_direct", Name: "SuwDirect", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib_phys_mem", Name: "PhysMem", ProviderType: database.ProviderLocal, RootCID: "local:" + filepath.Join(dir, "phys"), RootPath: filepath.Join(dir, "phys"), Enabled: true},
		{ID: "lib_suw_mem", Name: "SuwMem", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "category:1", RootCID: "suwayomi:" + suwAcct.ID + ":cat1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('s_suw_d','SSUWD00000001','lib_suw_direct','suwayomi:manga:1','SuwSeries','SuwDirect/SuwSeries',0,1,'` + now + `','` + now + `','s1'),
		       ('s_suw_m','SSUWM00000001','lib_suw_mem','suwayomi:manga:2','UnionSuwOnly','SuwMem/UnionSuwOnly',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('b_suw_d','BSUWD00000001','s_suw_d','lib_suw_direct','suwayomi:ch:1','suwayomi:manga:1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		       ('b_suw_m','BSUWM00000001','s_suw_m','lib_suw_mem','suwayomi:ch:2','suwayomi:manga:2','Ch02.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
		 VALUES('b_suw_d','suwayomi:ch:1:zip:0::',24,'[]','` + now + `','` + now + `')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "MixedUnionMaint", true, []string{"lib_phys_mem", "lib_suw_mem"})
	if err != nil {
		t.Fatal(err)
	}
	var unionSeriesID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatal(err)
	}

	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	trap := &trapVirtualMediaProvider{}
	archives := archive.NewService(store, nil, cm, logger).WithVirtualMediaProvider(trap)
	defer archives.Close()
	thumbs, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	mgr := New(store, archives, thumbs, logger)
	defer mgr.Close()

	// 1. OperationBookIndex (force=true) on direct Suwayomi book: skipped cleanly, 0 virtual calls, zip_indexes preserved.
	runBook, err := mgr.StartBookIndex(ctx, "b_suw_d", true)
	if err != nil {
		t.Fatalf("StartBookIndex(virtual): %v", err)
	}
	finBook := waitRun(t, mgr, runBook.ID)
	if finBook.Status != "success" || finBook.SkippedCount != 1 || finBook.FailedCount != 0 || finBook.GeneratedCount != 0 {
		t.Fatalf("OperationBookIndex(virtual) = %+v, want success skipped=1 failed=0", finBook)
	}
	var keptPages int
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id='b_suw_d'`).Scan(&keptPages); err != nil || keptPages != 24 {
		t.Fatalf("force index on virtual book wiped zip_indexes summary: pages=%d err=%v", keptPages, err)
	}

	// 2. OperationSeriesIndex (force=true) on mixed union series containing virtual-only book: skipped cleanly, 0 virtual calls.
	runSeries, err := mgr.StartSeriesIndex(ctx, unionSeriesID, true)
	if err != nil {
		t.Fatalf("StartSeriesIndex(mixed union virtual): %v", err)
	}
	finSeries := waitRun(t, mgr, runSeries.ID)
	if finSeries.Status != "success" || finSeries.SkippedCount != 1 || finSeries.FailedCount != 0 || finSeries.GeneratedCount != 0 {
		t.Fatalf("OperationSeriesIndex(mixed union virtual) = %+v, want success skipped=1 failed=0", finSeries)
	}
	if trap.listCalls.Load() != 0 || trap.readCalls.Load() != 0 {
		t.Fatalf("maintenance indexing called VirtualMediaProvider: list=%d read=%d, want 0/0",
			trap.listCalls.Load(), trap.readCalls.Load())
	}

	// 3. Disabling the physical member layer makes MixedUnionMaint virtual-only, so batchLibrary must reject it!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_phys_mem'`); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.batchLibrary(ctx, unionLib.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("batchLibrary(union with disabled physical layer + enabled suwayomi layer) = %v, want sql.ErrNoRows", err)
	}
}
