package remotemount

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func makeValidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8((x * 17) % 256), G: uint8((y * 31) % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeValidJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 200, G: uint8((x + y) % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func openTestEnv(t *testing.T) (*database.Store, *cache.Manager) {
	t.Helper()
	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "remotemount.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	return store, cacheMgr
}

func TestRemoteMASyncLifecycleAndProtections(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)
	localID, err := store.InstanceIdentityID(ctx)
	if err != nil {
		t.Fatalf("InstanceIdentityID: %v", err)
	}

	var (
		mu              sync.Mutex
		mode            = "full_paged"
		upstreamInstID  = "upstream-ma-instance-001"
		pageOrManifHits atomic.Int32
		lastMountChain  string
		lastAPIKey      string
	)
	nfdTitle := "カ\u3099ンタ\u3099ム" // NFD combining dakuten -> NFC "ガンダム"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		curMode := mode
		instID := upstreamInstID
		lastMountChain = r.Header.Get(HeaderMAMountChain)
		lastAPIKey = r.Header.Get("X-API-Key")
		mu.Unlock()

		w.Header().Set(HeaderMAInstanceID, instID)
		w.Header().Set("Content-Type", "application/json")

		if strings.Contains(r.URL.Path, "/pages") || strings.Contains(r.URL.Path, "/manifest") {
			pageOrManifHits.Add(1)
			http.Error(w, "unexpected page fetch during sync", http.StatusInternalServerError)
			return
		}

		switch r.URL.Path {
		case "/api/v1/mount/libraries":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId": instID,
				"libraries": []map[string]any{
					{
						"id":              "UP_LIB_1",
						"name":            "Upstream Manga",
						"providerType":    "local",
						"seriesCount":     2,
						"bookCount":       3,
						"catalogRevision": 10,
					},
				},
			})
		case "/api/v1/mount/libraries/UP_LIB_1/snapshot":
			cursor := r.URL.Query().Get("cursor")
			switch curMode {
			case "cycle":
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":  "REMOTE_MOUNT_CYCLE_DETECTED",
					"error": "cycle detected",
				})
				return
			case "empty_full":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"instanceId":   instID,
					"libraryId":    "UP_LIB_1",
					"cursor":       "rev:99",
					"fullSnapshot": true,
					"unchanged":    false,
					"hasMore":      false,
					"series":       []any{},
				})
				return
			case "unchanged":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"instanceId":      instID,
					"libraryId":       "UP_LIB_1",
					"cursor":          "rev:10",
					"catalogRevision": 10,
					"fullSnapshot":    false,
					"unchanged":       true,
					"hasMore":         false,
				})
				return
			case "delta":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"instanceId":       instID,
					"libraryId":        "UP_LIB_1",
					"cursor":           "rev:11",
					"catalogRevision":  11,
					"fullSnapshot":     false,
					"unchanged":        false,
					"hasMore":          false,
					"deletedSeriesIds": []string{"S2"},
					"series": []map[string]any{
						{
							"id":           "S1",
							"name":         nfdTitle,
							"relativePath": "UpstreamLib/" + nfdTitle,
							"updatedAt":    "2026-12-20T00:00:00Z",
							"metadata": map[string]any{
								"title":        "Upstream Overwrite Attempt",
								"summary":      "New upstream summary",
								"status":       "ENDED",
								"publisher":    "Kadokawa",
								"language":     "ja",
								"ageRating":    16,
								"isNsfw":       false,
								"bgmSubjectId": 12345,
								"genres":       []string{"Mecha", "Sci-Fi"},
								"tags":         []string{"Classic"},
								"authors":      []map[string]any{{"name": "Tomino", "role": "writer"}},
							},
							"books": []map[string]any{
								{
									"id":             "B1",
									"name":           "Vol.01.cbz",
									"size":           10240,
									"sha1":           "sha1-b1",
									"numberSort":     1.0,
									"pageCount":      24,
									"fileModifiedAt": "2026-12-10T00:00:00Z",
								},
								{
									"id":             "B3",
									"name":           "Vol.02.cbz",
									"size":           20480,
									"sha1":           "",
									"numberSort":     2.0,
									"pageCount":      0,
									"fileModifiedAt": "2026-12-20T00:00:00Z",
								},
							},
						},
					},
				})
				return
			case "full_paged":
				if cursor == "" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"instanceId":      instID,
						"libraryId":       "UP_LIB_1",
						"cursor":          "rev:10",
						"nextCursor":      "page:2",
						"catalogRevision": 10,
						"fullSnapshot":    true,
						"unchanged":       false,
						"hasMore":         true,
						"series": []map[string]any{
							{
								"id":           "S1",
								"name":         nfdTitle,
								"relativePath": "UpstreamLib/" + nfdTitle,
								"updatedAt":    "2026-12-10T00:00:00Z",
								"metadata": map[string]any{
									"title":        "Gundam Origin",
									"summary":      "Initial summary",
									"status":       "ONGOING",
									"publisher":    "Kadokawa",
									"language":     "ja",
									"ageRating":    15,
									"isNsfw":       false,
									"bgmSubjectId": 12345,
									"genres":       []string{"Mecha"},
									"tags":         []string{"Space", "Classic"},
									"authors":      []map[string]any{{"name": "Tomino", "role": "writer"}},
								},
								"books": []map[string]any{
									{
										"id":             "B1",
										"name":           "Vol.01.cbz",
										"size":           10240,
										"sha1":           "sha1-b1",
										"numberSort":     1.0,
										"pageCount":      24,
										"fileModifiedAt": "2026-12-10T00:00:00Z",
									},
								},
							},
						},
					})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"instanceId":      instID,
						"libraryId":       "UP_LIB_1",
						"cursor":          "rev:10",
						"catalogRevision": 10,
						"fullSnapshot":    true,
						"unchanged":       false,
						"hasMore":         false,
						"series": []map[string]any{
							{
								"id":           "S2",
								"name":         "Second Series",
								"relativePath": "UpstreamLib/Second Series",
								"updatedAt":    "2026-12-11T00:00:00Z",
								"books": []map[string]any{
									{
										"id":             "B2",
										"name":           "Ch.01.cbz",
										"size":           4096,
										"sha1":           "",
										"numberSort":     1.0,
										"pageCount":      0,
										"fileModifiedAt": "2026-12-11T00:00:00Z",
									},
								},
							},
						},
					})
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := New(store, cacheMgr, slog.Default(), WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Upstream NAS",
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       srv.URL,
		AuthMode:      database.RemoteAuthModeAPIKey,
		Secret:        "test-api-key-123",
		RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_rma_1",
		Name:            "RemoteShelf",
		ProviderType:    database.ProviderRemoteMA,
		RemoteAccountID: acct.ID,
		RemoteTargetID:  "UP_LIB_1",
		RootCID:         "remotema:" + acct.ID + ":UP_LIB_1",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	lib, err := store.LibraryBasic(ctx, "lib_rma_1")
	if err != nil {
		t.Fatalf("LibraryBasic: %v", err)
	}

	// 1. ListTargets
	targets, err := mgr.ListTargets(ctx, acct)
	if err != nil {
		t.Fatalf("ListTargets: %v", err)
	}
	if len(targets) != 1 || targets[0].ID != "UP_LIB_1" || targets[0].SeriesCount != 2 {
		t.Fatalf("unexpected targets: %+v", targets)
	}
	mu.Lock()
	if lastAPIKey != "test-api-key-123" || lastMountChain != localID {
		t.Fatalf("unexpected headers: apiKey=%q chain=%q want=%q", lastAPIKey, lastMountChain, localID)
	}
	mu.Unlock()

	// 2. Full paginated sync (implements both SyncLibrary and SyncRemoteLibrary)
	seriesCnt, bookCnt, err := mgr.SyncRemoteLibrary(ctx, lib)
	if err != nil {
		t.Fatalf("SyncRemoteLibrary: %v", err)
	}
	if seriesCnt != 2 || bookCnt != 2 {
		t.Fatalf("counts = (%d,%d), want (2,2)", seriesCnt, bookCnt)
	}
	if pageOrManifHits.Load() != 0 {
		t.Fatalf("zero page/manifest fetches expected during sync, got %d", pageOrManifHits.Load())
	}

	// Verify NFC relative_path, zip_indexes summary only for pageCount > 0, metadata & taxonomy.
	var s1ID, s1Rel string
	if err := store.DB().QueryRowContext(ctx, `SELECT id,relative_path FROM series WHERE library_id=? AND cid=?`,
		lib.ID, PrefixRMASeries+"S1").Scan(&s1ID, &s1Rel); err != nil {
		t.Fatalf("query S1: %v", err)
	}
	wantRel := "RemoteShelf/" + norm.NFC.String(nfdTitle)
	if s1Rel != wantRel {
		t.Fatalf("S1 relative_path = %q, want NFC %q", s1Rel, wantRel)
	}

	var b1ID, b2ID, b2SHA1 string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`,
		lib.ID, PrefixRMABook+"B1").Scan(&b1ID); err != nil {
		t.Fatalf("query B1: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id,sha1 FROM books WHERE library_id=? AND file_id=?`,
		lib.ID, PrefixRMABook+"B2").Scan(&b2ID, &b2SHA1); err != nil {
		t.Fatalf("query B2: %v", err)
	}
	if b2SHA1 == "" {
		t.Fatal("expected fallback version token in books.sha1 when upstream sha1 is empty")
	}

	var b1Pages int
	var b1IdxJSON string
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count,index_json FROM zip_indexes WHERE book_id=?`, b1ID).Scan(&b1Pages, &b1IdxJSON); err != nil {
		t.Fatalf("query B1 zip_indexes: %v", err)
	}
	if b1Pages != 24 || b1IdxJSON != "[]" {
		t.Fatalf("B1 zip_indexes = (%d, %q), want (24, '[]')", b1Pages, b1IdxJSON)
	}
	var b2ZipCnt int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, b2ID).Scan(&b2ZipCnt); err != nil || b2ZipCnt != 0 {
		t.Fatalf("B2 with pageCount=0 must stay unindexed, got count=%d err=%v", b2ZipCnt, err)
	}

	s1Series, err := store.SeriesByIDAny(ctx, s1ID, true)
	if err != nil {
		t.Fatalf("SeriesByIDAny: %v", err)
	}
	meta1, err := store.SeriesMetadataByID(ctx, s1Series)
	if err != nil {
		t.Fatalf("SeriesMetadataByID: %v", err)
	}
	if meta1.Title != "Gundam Origin" || meta1.Publisher != "Kadokawa" || len(meta1.Tags) != 2 || len(meta1.Genres) != 1 || len(meta1.Authors) != 1 {
		t.Fatalf("unexpected S1 metadata: %+v", meta1)
	}

	// Verify cursor persisted.
	refreshedLib, err := store.LibraryBasic(ctx, lib.ID)
	if err != nil || refreshedLib.RemoteSyncCursor != "rev:10" {
		t.Fatalf("cursor = %q err=%v, want rev:10", refreshedLib.RemoteSyncCursor, err)
	}

	// 3. Unchanged short-circuit must NOT bump shelf_revision.catalog.
	mu.Lock()
	mode = "unchanged"
	mu.Unlock()
	revBefore, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision: %v", err)
	}
	countsUnchanged, err := mgr.SyncLibrary(ctx, refreshedLib)
	if err != nil {
		t.Fatalf("unchanged SyncLibrary: %v", err)
	}
	if countsUnchanged.Series != 2 || countsUnchanged.Books != 2 {
		t.Fatalf("unchanged counts = %+v, want {2,2}", countsUnchanged)
	}
	revAfter, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision after: %v", err)
	}
	if revAfter != revBefore {
		t.Fatalf("unchanged sync bumped catalog revision: %d -> %d", revBefore, revAfter)
	}

	// 4. Local manual binding must NOT be overwritten by incremental delta sync; S2 deleted; B3 added.
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET match_origin='manual',title='Manual Custom Title' WHERE series_id=?`, s1ID); err != nil {
		t.Fatalf("mark manual metadata: %v", err)
	}
	mu.Lock()
	mode = "delta"
	mu.Unlock()
	countsDelta, err := mgr.SyncLibrary(ctx, refreshedLib)
	if err != nil {
		t.Fatalf("delta SyncLibrary: %v", err)
	}
	if countsDelta.Series != 1 || countsDelta.Books != 2 {
		t.Fatalf("delta counts = %+v, want {1,2}", countsDelta)
	}
	meta1After, err := store.SeriesMetadataByID(ctx, s1Series)
	if err != nil {
		t.Fatalf("SeriesMetadataByID after delta: %v", err)
	}
	if meta1After.Title != "Manual Custom Title" || meta1After.MatchOrigin != "manual" {
		t.Fatalf("manual series metadata overwritten: %+v", meta1After)
	}

	// 5. UD-01 empty-root protection: refuse to wipe populated mirror on empty full snapshot.
	mu.Lock()
	mode = "empty_full"
	mu.Unlock()
	if _, err := mgr.SyncLibrary(ctx, refreshedLib); !errors.Is(err, ErrRemoteEmptyCatalog) {
		t.Fatalf("empty full snapshot err = %v, want ErrRemoteEmptyCatalog", err)
	}
	countsSafe, err := mgr.currentLibraryCounts(ctx, lib.ID)
	if err != nil || countsSafe.Series != 1 || countsSafe.Books != 2 {
		t.Fatalf("existing mirror wiped on empty snapshot: %+v err=%v", countsSafe, err)
	}

	// 6. Mount cycle 400 error detection.
	mu.Lock()
	mode = "cycle"
	mu.Unlock()
	if _, err := mgr.SyncLibrary(ctx, refreshedLib); !errors.Is(err, ErrMountCycleDetected) {
		t.Fatalf("cycle err = %v, want ErrMountCycleDetected", err)
	}

	// 7. Self-mount X-MA-Instance-ID hard rejection.
	mu.Lock()
	mode = "unchanged"
	upstreamInstID = localID
	mu.Unlock()
	if _, err := mgr.ListTargets(ctx, acct); !errors.Is(err, ErrSelfMountLoop) {
		t.Fatalf("self-mount ListTargets err = %v, want ErrSelfMountLoop", err)
	}
	if _, err := mgr.SyncLibrary(ctx, refreshedLib); !errors.Is(err, ErrSelfMountLoop) {
		t.Fatalf("self-mount SyncLibrary err = %v, want ErrSelfMountLoop", err)
	}
}

func TestRemoteMASSEAndDebouncedProgressPush(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	sseConnected := make(chan struct{}, 1)
	sseTrigger := make(chan string, 4)
	var (
		mu             sync.Mutex
		bookCountState = 1
		progressCalls  int
		lastPage       int
		lastCompleted  bool
		lastClientTS   string
	)
	progressDone := make(chan struct{}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-sse-inst")
		switch r.URL.Path {
		case "/api/v1/mount/libraries/LIB_SSE/events":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, ": connected\n\n")
			flusher.Flush()
			select {
			case sseConnected <- struct{}{}:
			default:
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case ev := <-sseTrigger:
					_, _ = fmt.Fprintf(w, "event: %s\ndata: {\"libraryId\":\"LIB_SSE\"}\n\n", ev)
					flusher.Flush()
				}
			}
		case "/api/v1/mount/libraries/LIB_SSE/snapshot":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			cnt := bookCountState
			mu.Unlock()
			books := make([]map[string]any, 0, cnt)
			for i := 1; i <= cnt; i++ {
				books = append(books, map[string]any{
					"id":         fmt.Sprintf("BK%d", i),
					"name":       fmt.Sprintf("Vol.%02d.cbz", i),
					"size":       1000 * i,
					"sha1":       fmt.Sprintf("sha-%d", i),
					"numberSort": float64(i),
					"pageCount":  15,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId":   "upstream-sse-inst",
				"libraryId":    "LIB_SSE",
				"cursor":       fmt.Sprintf("rev:%d", cnt),
				"fullSnapshot": true,
				"unchanged":    false,
				"hasMore":      false,
				"series": []map[string]any{
					{
						"id":           "SER1",
						"name":         "SSE Series",
						"relativePath": "Root/SSE Series",
						"books":        books,
					},
				},
			})
		case "/api/v1/books/BK1/read-progress":
			if r.Method != http.MethodPatch {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Page      int  `json:"page"`
				Completed bool `json:"completed"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			progressCalls++
			lastPage = body.Page
			lastCompleted = body.Completed
			lastClientTS = r.Header.Get("X-FK115-Progress-Client-Updated-At")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			select {
			case progressDone <- struct{}{}:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	syncedCh := make(chan SyncCounts, 4)
	mgr := New(store, cacheMgr, slog.Default(),
		WithAllowLoopbackForTest(true),
		WithStartupDelay(10*time.Millisecond),
		WithProgressDebounce(60*time.Millisecond),
		WithSSEBackoff(20*time.Millisecond, 100*time.Millisecond),
		WithLocalServerHooks(LocalServerHooks{
			OnLibrarySynced: func(_ string, counts SyncCounts) {
				select {
				case syncedCh <- counts:
				default:
				}
			},
		}),
	)
	defer func() { _ = mgr.Close() }()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "SSE MA",
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       srv.URL,
		AuthMode:      database.RemoteAuthModeAPIKey,
		Secret:        "sse-key",
		RatePerSecond: 30,
		PushProgress:  false,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_sse",
		Name:            "SSEShelf",
		ProviderType:    database.ProviderRemoteMA,
		RemoteAccountID: acct.ID,
		RemoteTargetID:  "LIB_SSE",
		RootCID:         "remotema:" + acct.ID + ":LIB_SSE",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	lib, err := store.LibraryBasic(ctx, "lib_sse")
	if err != nil {
		t.Fatalf("LibraryBasic: %v", err)
	}
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("initial SyncLibrary: %v", err)
	}
	// Drain initial sync hook notification.
	select {
	case <-syncedCh:
	default:
	}

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	mgr.Start(runCtx)

	select {
	case <-sseConnected:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE watcher to connect")
	}

	// Emit SSE BookAdded event -> triggers debounced incremental sync.
	mu.Lock()
	bookCountState = 2
	mu.Unlock()
	sseTrigger <- "BookAdded"

	select {
	case counts := <-syncedCh:
		if counts.Books != 2 {
			t.Fatalf("SSE synced book count = %d, want 2", counts.Books)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE-triggered sync")
	}

	// Progress push disabled by default -> 0 upstream calls.
	book := database.Book{ID: "bk1", LibraryID: lib.ID, FileID: PrefixRMABook + "BK1"}
	mgr.EnqueueProgressPush("admin", lib, book, 5, false, time.Now().UTC())
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	if progressCalls != 0 {
		t.Fatalf("expected 0 progress pushes when push_progress=false, got %d", progressCalls)
	}
	mu.Unlock()

	// Enable PushProgress -> burst of 4 updates coalesces into 1 PATCH carrying latest page & RFC3339Nano timestamp.
	acct.PushProgress = true
	if _, err := store.UpsertRemoteAccount(ctx, acct, true); err != nil {
		t.Fatalf("enable PushProgress: %v", err)
	}
	t0 := time.Now().UTC()
	mgr.EnqueueProgressPush("admin", lib, book, 3, false, t0)
	mgr.EnqueueProgressPush("admin", lib, book, 7, false, t0.Add(10*time.Millisecond))
	mgr.EnqueueProgressPush("admin", lib, book, 12, true, t0.Add(20*time.Millisecond))
	// Out-of-order older timestamp must not clobber newer pending state.
	mgr.EnqueueProgressPush("admin", lib, book, 2, false, t0.Add(-5*time.Second))

	select {
	case <-progressDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for debounced progress push")
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if progressCalls != 1 || lastPage != 12 || !lastCompleted {
		t.Fatalf("coalesced progress push = calls:%d page:%d completed:%v, want (1, 12, true)", progressCalls, lastPage, lastCompleted)
	}
	if _, parseErr := time.Parse(time.RFC3339Nano, lastClientTS); parseErr != nil {
		t.Fatalf("invalid X-FK115-Progress-Client-Updated-At %q: %v", lastClientTS, parseErr)
	}
	mu.Unlock()
}

func TestSuwayomiSyncMultiScanlatorLazyFetchAndCorruptImageGuard(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	validPNG := makeValidPNG(t, 16, 24)
	validJPEG := makeValidJPEG(t, 16, 24)
	truncatedPNG := validPNG[:len(validPNG)-12]   // Missing IEND chunk
	truncatedJPEG := validJPEG[:len(validJPEG)-4] // Missing EOI 0xFF 0xD9

	var (
		mu                    sync.Mutex
		fetchChapterPagesHits atomic.Int32
		pageImageHits         atomic.Int32
		pageFailureMode       = "none"
		bearerTokenVersion    = 1
		requireCookie         = false
		validCookie           = "JSESSIONID=suw-sess-1"
		lastUpdateTS          = int64(1700001000)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login.html" {
			http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "suw-sess-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		needCookie := requireCookie
		cookieExpect := validCookie
		tokVer := bearerTokenVersion
		failMode := pageFailureMode
		curTS := lastUpdateTS
		mu.Unlock()

		if needCookie && r.Header.Get("Cookie") != cookieExpect {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		if r.URL.Path == "/api/graphql" {
			var gqlReq suwayomiGraphQLRequest
			if err := json.NewDecoder(r.Body).Decode(&gqlReq); err != nil {
				http.Error(w, "bad gql", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.Contains(gqlReq.Query, "mutation Login"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"login": map[string]any{
							"accessToken":  fmt.Sprintf("tok-v%d", tokVer),
							"refreshToken": "ref-1",
						},
					},
				})
			case strings.Contains(gqlReq.Query, "mutation RefreshToken"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"refreshToken": map[string]any{
							"accessToken": fmt.Sprintf("tok-v%d", tokVer),
						},
					},
				})
			case strings.Contains(gqlReq.Query, "categories"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"categories": map[string]any{
							"nodes": []map[string]any{
								{"id": 3, "name": "Ongoing", "default": false, "mangas": map[string]any{"totalCount": 1}},
							},
						},
					},
				})
			case strings.Contains(gqlReq.Query, "lastUpdateTimestamp"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"lastUpdateTimestamp": map[string]any{"timestamp": curTS},
					},
				})
			case strings.Contains(gqlReq.Query, "fetchChapterPages"):
				fetchChapterPagesHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"fetchChapterPages": map[string]any{
							"pages": []string{
								"/api/v1/manga/42/chapter/2/page/0",
								"/api/v1/manga/42/chapter/2/page/1",
							},
						},
					},
				})
			case strings.Contains(gqlReq.Query, "category(id:"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"category": map[string]any{
							"id":   3,
							"name": "Ongoing",
							"mangas": map[string]any{
								"nodes": []map[string]any{
									{
										"id":           42,
										"title":        "Weekly Serialization",
										"author":       "Author A",
										"artist":       "Artist B",
										"description":  "Serialized manga",
										"genre":        []string{"Action", "Drama"},
										"status":       "ONGOING",
										"thumbnailUrl": "/api/v1/manga/42/thumbnail",
										"inLibrary":    true,
										"chapters": map[string]any{
											"nodes": []map[string]any{
												{
													"id":            101,
													"name":          "第 12 话",
													"chapterNumber": 12.0,
													"scanlator":     "A组",
													"uploadDate":    1700000000000,
													"pageCount":     10,
													"sourceOrder":   1,
												},
												{
													"id":            102,
													"name":          "第 12 话",
													"chapterNumber": 12.0,
													"scanlator":     "B组",
													"uploadDate":    "1700000500000",
													"pageCount":     0, // Cold chapter: must NOT trigger fetchChapterPages during sync!
													"sourceOrder":   2,
												},
											},
										},
									},
								},
							},
						},
					},
				})
			default:
				http.Error(w, "unknown gql query: "+gqlReq.Query, http.StatusBadRequest)
			}
			return
		}

		if r.URL.Path == "/api/v1/manga/42/thumbnail" {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"suw-cover-42"`)
			_, _ = w.Write(validPNG)
			return
		}

		if strings.HasPrefix(r.URL.Path, "/api/v1/manga/42/chapter/") {
			pageImageHits.Add(1)
			switch failMode {
			case "truncated_png":
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(truncatedPNG)
				return
			case "truncated_jpeg":
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write(truncatedJPEG)
				return
			case "html_error":
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html><body>bad gateway</body></html>"))
				return
			case "http_424":
				w.WriteHeader(http.StatusFailedDependency)
				return
			default:
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(validPNG)
				return
			}
		}

		http.NotFound(w, r)
	}))
	defer srv.Close()

	mgr := New(store, cacheMgr, slog.Default(), WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	// Test simple_login cookie session flow.
	mu.Lock()
	requireCookie = true
	mu.Unlock()
	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Local Suwayomi",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       srv.URL,
		AuthMode:      database.RemoteAuthModeSimpleLogin,
		Username:      "reader",
		Secret:        "pass123",
		RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_suw_1",
		Name:            "SuwayomiShelf",
		ProviderType:    database.ProviderSuwayomi,
		RemoteAccountID: acct.ID,
		RemoteTargetID:  "category:3",
		RootCID:         "suwayomi:" + acct.ID + ":category:3",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	lib, err := store.LibraryBasic(ctx, "lib_suw_1")
	if err != nil {
		t.Fatalf("LibraryBasic: %v", err)
	}

	targets, err := mgr.ListTargets(ctx, acct)
	if err != nil {
		t.Fatalf("ListTargets(suwayomi): %v", err)
	}
	if len(targets) != 2 || targets[0].ID != "all" || targets[1].ID != "category:3" {
		t.Fatalf("unexpected suwayomi targets: %+v", targets)
	}

	counts, err := mgr.SyncLibrary(ctx, lib)
	if err != nil {
		t.Fatalf("SyncLibrary(suwayomi): %v", err)
	}
	if counts.Series != 1 || counts.Books != 2 {
		t.Fatalf("suwayomi counts = %+v, want {1,2}", counts)
	}
	if fetchChapterPagesHits.Load() != 0 || pageImageHits.Load() != 0 {
		t.Fatalf("zero fetchChapterPages/pageImage hits allowed during sync, got (%d, %d)",
			fetchChapterPagesHits.Load(), pageImageHits.Load())
	}

	// Verify multi-scanlator coexistence & zero-size virtual book rows.
	var b101, b102 database.Book
	for _, tc := range []struct {
		fileID   string
		wantName string
		dst      *database.Book
	}{
		{PrefixSuwayomiBook + "101", "[A组] 第 12 话.cbz", &b101},
		{PrefixSuwayomiBook + "102", "[B组] 第 12 话.cbz", &b102},
	} {
		var bookID string
		if err := store.DB().QueryRowContext(ctx,
			`SELECT id FROM books WHERE library_id=? AND file_id=?`, lib.ID, tc.fileID).Scan(&bookID); err != nil {
			t.Fatalf("lookup %s: %v", tc.fileID, err)
		}
		loaded, err := store.BookByIDAny(ctx, bookID)
		if err != nil {
			t.Fatalf("BookByIDAny(%s): %v", bookID, err)
		}
		if loaded.Name != tc.wantName || loaded.Size != 0 || loaded.RawSize != 0 || loaded.NeedSizeCalibration {
			t.Fatalf("book %s = %+v, want name=%q size=0 raw_size=0 need_cal=false", tc.fileID, loaded, tc.wantName)
		}
		*tc.dst = loaded
	}

	// b101 (pageCount=10) has zip_indexes summary; b102 (pageCount=0) has none.
	var z101, z102 int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, b101.ID).Scan(&z101)
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, b102.ID).Scan(&z102)
	if z101 != 1 || z102 != 0 {
		t.Fatalf("zip_indexes summary counts = (b101:%d, b102:%d), want (1, 0)", z101, z102)
	}

	// Corrupt / truncated images & transient 424 must fail and NOT poison cache.TypeRange.
	for _, badMode := range []struct {
		mode    string
		wantErr error
	}{
		{"truncated_png", ErrInvalidRemoteImage},
		{"truncated_jpeg", ErrInvalidRemoteImage},
		{"html_error", ErrInvalidRemoteImage},
		{"http_424", ErrTransientUpstream},
	} {
		mu.Lock()
		pageFailureMode = badMode.mode
		mu.Unlock()
		if _, err := mgr.ReadVirtualPage(ctx, lib, b102, 1); !errors.Is(err, badMode.wantErr) {
			t.Fatalf("ReadVirtualPage(%s) err = %v, want %v", badMode.mode, err, badMode.wantErr)
		}
	}
	// fetchChapterPages should have been called exactly once lazily and cached in memory!
	if fetchChapterPagesHits.Load() != 1 {
		t.Fatalf("lazy fetchChapterPagesHits = %d, want 1", fetchChapterPagesHits.Load())
	}

	// Recover upstream with valid PNG -> fetches once, caches in cache.TypeRange, 2nd read hits cache with 0 upstream hits.
	mu.Lock()
	pageFailureMode = "none"
	mu.Unlock()
	hitsBeforeGood := pageImageHits.Load()
	p1, err := mgr.ReadVirtualPage(ctx, lib, b102, 1)
	if err != nil {
		t.Fatalf("ReadVirtualPage(good): %v", err)
	}
	if p1.MediaType != "image/png" || !bytes.Equal(p1.Data, validPNG) {
		t.Fatalf("unexpected page data: mime=%q len=%d", p1.MediaType, len(p1.Data))
	}
	if pageImageHits.Load() != hitsBeforeGood+1 {
		t.Fatalf("expected 1 upstream page fetch, got %d", pageImageHits.Load()-hitsBeforeGood)
	}

	// Second read MUST hit cache.TypeRange with zero upstream HTTP requests.
	p1Cached, err := mgr.ReadVirtualPage(ctx, lib, b102, 1)
	if err != nil {
		t.Fatalf("ReadVirtualPage(cached): %v", err)
	}
	if !bytes.Equal(p1Cached.Data, validPNG) || pageImageHits.Load() != hitsBeforeGood+1 {
		t.Fatalf("expected cache.TypeRange hit with zero upstream requests, hits delta=%d", pageImageHits.Load()-hitsBeforeGood)
	}

	// Verify b102 zip_indexes backfilled with 2 pages after lazy fetchChapterPages.
	var backfilledPages int
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, b102.ID).Scan(&backfilledPages); err != nil || backfilledPages != 2 {
		t.Fatalf("b102 backfilled page_count = %d err=%v, want 2", backfilledPages, err)
	}

	// Verify Suwayomi cover fetch via cached relative thumbnailUrl.
	cover, err := mgr.FetchVirtualCover(ctx, lib, "series", PrefixSuwayomiSeries+"42", "")
	if err != nil || cover.ContentType != "image/png" || !bytes.Equal(cover.Data, validPNG) {
		t.Fatalf("FetchVirtualCover(suwayomi) = %+v err=%v", cover, err)
	}
}

func TestVirtualMediaManifestFallbackCacheAndCoverETag304(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)
	validPNG := makeValidPNG(t, 20, 20)

	var (
		pageHits     atomic.Int32
		manifestHits atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-media-inst")
		switch r.URL.Path {
		case "/api/v1/books/BK_M/pages":
			http.NotFound(w, r) // Force /manifest fallback
		case "/api/v1/books/BK_M/manifest":
			manifestHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"readingOrder": []map[string]any{
					{"href": "/api/v1/books/BK_M/pages/1", "type": "image/png", "width": 20, "height": 20},
					{"href": "/api/v1/books/BK_M/pages/2", "type": "image/png", "width": 20, "height": 20},
				},
			})
		case "/api/v1/books/BK_M/pages/1":
			pageHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		case "/api/v1/series/SER_M/thumbnail":
			const etag = `"rma-cover-v1"`
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := New(store, cacheMgr, slog.Default(), WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Media MA",
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       srv.URL,
		AuthMode:      database.RemoteAuthModeBearer,
		Secret:        "bearer-secret",
		RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_media",
		Name:            "MediaShelf",
		ProviderType:    database.ProviderRemoteMA,
		RemoteAccountID: acct.ID,
		RemoteTargetID:  "UP_MEDIA",
		RootCID:         "remotema:" + acct.ID + ":UP_MEDIA",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	lib, err := store.LibraryBasic(ctx, "lib_media")
	if err != nil {
		t.Fatalf("LibraryBasic: %v", err)
	}

	// Seed series + book row directly so zip_indexes backfill has FK target.
	now := database.FormatBatchMillis(time.Now().UTC())
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('ser_m_id','ser_m_id',?,?, 'Media Series','MediaShelf/Media Series',?,?,'test')`,
			lib.ID, PrefixRMASeries+"SER_M", now, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bk_m_id','bk_m_id','ser_m_id',?,?,?, '01.cbz',100,'BK_M','sha-m',1,?,?,'test')`,
			lib.ID, PrefixRMABook+"BK_M", PrefixRMASeries+"SER_M", now, now)
		return err
	}); err != nil {
		t.Fatalf("seed book: %v", err)
	}
	book, err := store.BookByIDAny(ctx, "bk_m_id")
	if err != nil {
		t.Fatalf("BookByIDAny: %v", err)
	}

	pages, err := mgr.ListVirtualPages(ctx, lib, book)
	if err != nil {
		t.Fatalf("ListVirtualPages(/manifest fallback): %v", err)
	}
	if len(pages) != 2 || manifestHits.Load() != 1 {
		t.Fatalf("pages=%+v manifestHits=%d, want len=2 hits=1", pages, manifestHits.Load())
	}

	p1, err := mgr.ReadVirtualPage(ctx, lib, book, 1)
	if err != nil || !bytes.Equal(p1.Data, validPNG) {
		t.Fatalf("ReadVirtualPage(1): err=%v len=%d", err, len(p1.Data))
	}
	p1Again, err := mgr.ReadVirtualPage(ctx, lib, book, 1)
	if err != nil || !bytes.Equal(p1Again.Data, validPNG) || pageHits.Load() != 1 {
		t.Fatalf("expected cache hit with pageHits=1, got pageHits=%d err=%v", pageHits.Load(), err)
	}

	cov1, err := mgr.FetchVirtualCover(ctx, lib, "series", PrefixRMASeries+"SER_M", "")
	if err != nil || cov1.NotModified || cov1.ETag != `"rma-cover-v1"` || !bytes.Equal(cov1.Data, validPNG) {
		t.Fatalf("FetchVirtualCover(initial) = %+v err=%v", cov1, err)
	}
	cov304, err := mgr.FetchVirtualCover(ctx, lib, "series", PrefixRMASeries+"SER_M", cov1.ETag)
	if err != nil || !cov304.NotModified || cov304.ETag != `"rma-cover-v1"` {
		t.Fatalf("FetchVirtualCover(304) = %+v err=%v", cov304, err)
	}
}

func TestManagerCloseFastWithZeroGoroutineLeaks(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	sseStarted := make(chan struct{}, 1)
	sseServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-hang-inst")
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				_, _ = io.WriteString(w, ": keepalive\n\n")
				fl.Flush()
			}
			select {
			case sseStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"instanceId":"upstream-hang-inst","unchanged":true}`)
	}))
	defer sseServer.Close()

	suwServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"lastUpdateTimestamp":{"timestamp":100}}}`)
	}))
	defer suwServer.Close()

	acctMA, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:         "Hang MA",
		Kind:         database.RemoteAccountKindMangaAlpha,
		BaseURL:      sseServer.URL,
		AuthMode:     database.RemoteAuthModeNone,
		PushProgress: true,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(MA): %v", err)
	}
	acctSuw, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:     "Poll Suw",
		Kind:     database.RemoteAccountKindSuwayomi,
		BaseURL:  suwServer.URL,
		AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(Suw): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_hang_ma", Name: "HangMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acctMA.ID, RemoteTargetID: "T1", RootCID: "remotema:" + acctMA.ID + ":T1", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(MA): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_poll_suw", Name: "PollSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: acctSuw.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + acctSuw.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(Suw): %v", err)
	}

	baseGoroutines := runtime.NumGoroutine()
	mgr := New(store, cacheMgr, slog.Default(),
		WithAllowLoopbackForTest(true),
		WithStartupDelay(5*time.Millisecond),
		WithSuwayomiPollInterval(30*time.Millisecond),
		WithProgressDebounce(5*time.Second),
	)
	// New must not spawn any background goroutines.
	if got := runtime.NumGoroutine(); got > baseGoroutines+1 {
		t.Fatalf("New() spawned unexpected goroutines: before=%d after=%d", baseGoroutines, got)
	}

	mgr.Start(ctx)
	select {
	case <-sseStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE watcher to connect")
	}

	// Queue a pending progress push with a long 5s debounce to verify Close aborts it immediately.
	libMA, _ := store.LibraryBasic(ctx, "lib_hang_ma")
	mgr.EnqueueProgressPush("admin", libMA, database.Book{ID: "b1", LibraryID: libMA.ID, FileID: PrefixRMABook + "BK1"}, 1, false, time.Now().UTC())

	closeStart := time.Now()
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= time.Second {
		t.Fatalf("Manager.Close took %v, want < 1s", elapsed)
	}
	// Second Close must be idempotent.
	if err := mgr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// Allow HTTP transport readLoop goroutines to unwind cleanly and verify no goroutine leak.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("goroutine count did not return near baseline: before=%d after=%d", baseGoroutines, runtime.NumGoroutine())
}

func TestSuwayomiBearerAuthRefreshAndWatcherAutoSleep(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	var (
		mu             sync.Mutex
		loginHits      int
		refreshHits    int
		pollHits       atomic.Int32
		requiredBearer = "tok-v1"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var gqlReq suwayomiGraphQLRequest
		if err := json.NewDecoder(r.Body).Decode(&gqlReq); err != nil {
			http.Error(w, "bad gql", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(gqlReq.Query, "mutation Login") {
			mu.Lock()
			loginHits++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"login": map[string]any{
						"accessToken":  "tok-v1",
						"refreshToken": "ref-v1",
					},
				},
			})
			return
		}
		if strings.Contains(gqlReq.Query, "mutation RefreshToken") {
			mu.Lock()
			refreshHits++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"refreshToken": map[string]any{
						"accessToken": "tok-v2",
					},
				},
			})
			return
		}

		mu.Lock()
		expect := "Bearer " + requiredBearer
		mu.Unlock()
		if r.Header.Get("Authorization") != expect {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		if strings.Contains(gqlReq.Query, "lastUpdateTimestamp") {
			pollHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"lastUpdateTimestamp": map[string]any{"timestamp": 555},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"categories": map[string]any{
					"nodes": []map[string]any{
						{"id": 1, "name": "Default", "default": true, "mangas": map[string]any{"totalCount": 0}},
					},
				},
			},
		})
	}))
	defer srv.Close()

	mgr := New(store, cacheMgr, slog.Default(),
		WithAllowLoopbackForTest(true),
		WithStartupDelay(5*time.Millisecond),
		WithSuwayomiPollInterval(25*time.Millisecond),
	)
	defer func() { _ = mgr.Close() }()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "JWT Suwayomi",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       srv.URL,
		AuthMode:      database.RemoteAuthModeBearer,
		Username:      "jwtuser",
		Secret:        "jwtpass",
		RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}

	// First call triggers Login -> tok-v1.
	if _, err := mgr.ListTargets(ctx, acct); err != nil {
		t.Fatalf("ListTargets(initial): %v", err)
	}
	// Expire tok-v1 on server -> next call hits 401, refreshes via RefreshToken -> tok-v2, and succeeds.
	mu.Lock()
	requiredBearer = "tok-v2"
	mu.Unlock()
	if _, err := mgr.ListTargets(ctx, acct); err != nil {
		t.Fatalf("ListTargets(after 401 refresh): %v", err)
	}
	mu.Lock()
	if loginHits != 1 || refreshHits != 1 {
		t.Fatalf("expected loginHits=1 refreshHits=1, got (%d,%d)", loginHits, refreshHits)
	}
	mu.Unlock()

	// Verify watcher starts when enabled library exists and auto-sleeps when disabled.
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_sleep", Name: "SleepSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: acct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + acct.ID + ":all",
		RemoteSyncCursor: "ts:555", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	mgr.Start(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for pollHits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if pollHits.Load() == 0 {
		t.Fatal("expected suwayomi poll watcher to tick while library enabled")
	}

	// Disable library and reconcile -> watcher must stop polling (auto-sleep).
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_sleep'`); err != nil {
		t.Fatalf("disable library: %v", err)
	}
	mgr.RefreshWatchers()
	time.Sleep(80 * time.Millisecond)
	hitsAfterDisable := pollHits.Load()
	time.Sleep(100 * time.Millisecond)
	if pollHits.Load() != hitsAfterDisable {
		t.Fatalf("expected watcher to auto-sleep after library disabled, polls grew %d -> %d", hitsAfterDisable, pollHits.Load())
	}
}

func TestRemoteMountUnionMergeCompatibility(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-union-inst")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instanceId":   "upstream-union-inst",
			"libraryId":    "UP_U",
			"cursor":       "rev:1",
			"fullSnapshot": true,
			"series": []map[string]any{
				{
					"id":           "SU1",
					"name":         "Shared Series",
					"relativePath": "RemoteRoot/Shared Series",
					"books": []map[string]any{
						{"id": "BU1", "name": "Vol.01.cbz", "size": 500, "sha1": "u-sha1", "numberSort": 1.0, "pageCount": 12},
						{"id": "BU2", "name": "Vol.02.cbz", "size": 600, "sha1": "u-sha2", "numberSort": 2.0, "pageCount": 14},
					},
				},
			},
		})
	}))
	defer srv.Close()

	mgr := New(store, cacheMgr, slog.Default(), WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Union MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: srv.URL, AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_local_u", Name: "LocalRoot", ProviderType: database.ProviderLocal, RootCID: "local:/tmp/u", RootPath: "/tmp/u", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(local): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_rma_u", Name: "RemoteAlias", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "UP_U", RootCID: "remotema:" + acct.ID + ":UP_U", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(rma): %v", err)
	}

	// Seed 1 overlapping volume in local library.
	now := database.FormatBatchMillis(time.Now().UTC())
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser_loc_1','ser_loc_1','lib_local_u','local:Shared Series','Shared Series','LocalRoot/Shared Series',1,?,?,'s')`, now, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bk_loc_1','bk_loc_1','ser_loc_1','lib_local_u','Shared Series/Vol.01.cbz','local:Shared Series','Vol.01.cbz',500,'','l-sha1',1,?,?,'s')`, now, now)
		return err
	}); err != nil {
		t.Fatalf("seed local book: %v", err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Merged Union", true, []string{"lib_local_u", "lib_rma_u"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	libRMA, err := store.LibraryBasic(ctx, "lib_rma_u")
	if err != nil {
		t.Fatalf("LibraryBasic: %v", err)
	}
	if _, err := mgr.SyncLibrary(ctx, libRMA); err != nil {
		t.Fatalf("SyncLibrary(rma): %v", err)
	}

	// Verify union library automatically refreshed and merged Local Vol.01 + Remote Vol.01/Vol.02 into 1 series with 2 books!
	var unionSeriesCnt, unionBookCnt int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, unionLib.ID).Scan(&unionSeriesCnt); err != nil {
		t.Fatalf("query union series: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBookCnt); err != nil {
		t.Fatalf("query union books: %v", err)
	}
	if unionSeriesCnt != 1 || unionBookCnt != 2 {
		t.Fatalf("merged union counts = (series:%d, books:%d), want (1, 2)", unionSeriesCnt, unionBookCnt)
	}
}
