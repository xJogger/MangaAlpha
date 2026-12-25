package bangumi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestDesiredTrackerProgressSuwayomiBareChapters(t *testing.T) {
	makeBooks := func(names ...string) []database.BangumiTrackerBookEntry {
		out := make([]database.BangumiTrackerBookEntry, len(names))
		for i, name := range names {
			out[i] = database.BangumiTrackerBookEntry{
				BookID:    "b-" + strconv.Itoa(i+1),
				Name:      name,
				Completed: true,
			}
		}
		return out
	}

	bare150 := make([]database.BangumiTrackerBookEntry, 150)
	for i := range bare150 {
		bare150[i] = database.BangumiTrackerBookEntry{
			BookID:    "ch-" + strconv.Itoa(i+1),
			Name:      strings.Repeat("0", max(0, 3-len(strconv.Itoa(i+1)))) + strconv.Itoa(i+1),
			Completed: true,
		}
	}

	totalVol15 := 15
	totalVol5 := 5
	totalEp0 := 0

	for _, tc := range []struct {
		name        string
		snap        database.BangumiTrackerSeriesSnapshot
		wantVol     int
		wantEp      int
		wantCollect bool
	}{
		{
			name: "suwayomi bare numbers 001..150 map to ep=150 never vol=150",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:        "连载长篇漫画",
				ProviderType:      database.ProviderSuwayomi,
				SeriesStatus:      "ONGOING",
				TotalBookCount:    &totalVol15,
				TotalEpisodeCount: &totalEp0,
				Books:             bare150,
				TotalBooks:        len(bare150),
				CompletedCount:    len(bare150),
				AllCompleted:      true,
			},
			wantVol: 0,
			wantEp:  150,
		},
		{
			name: "suwayomi single low bare number 003 with totalBookCount=15 still maps to ep=3 not vol=3",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:     "测试漫画",
				ProviderType:   database.ProviderSuwayomi,
				SeriesStatus:   "ONGOING",
				TotalBookCount: &totalVol15,
				Books:          makeBooks("001", "002", "003"),
				TotalBooks:     3,
				CompletedCount: 3,
				AllCompleted:   true,
			},
			wantVol: 0,
			wantEp:  3,
		},
		{
			name: "suwayomi multi-scanlator bare numbers [A组] 142 and [B组] 150 and titled chapter",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:                 "多汉化组连载",
				TreatBareNumbersAsChapters: true,
				SeriesStatus:               "ONGOING",
				TotalBookCount:             &totalVol15,
				Books:                      makeBooks("[A组] 142", "[B组] 142", "[A组] 145 恶魔的觉醒", "[汉化组] 150", "[A组] 150.5"),
				TotalBooks:                 5,
				CompletedCount:             5,
				AllCompleted:               true,
			},
			wantVol: 0,
			wantEp:  150,
		},
		{
			name: "suwayomi explicit Vol.02 and 第3卷 are preserved as volumes",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:                 "单行本混合",
				ProviderType:               database.ProviderSuwayomi,
				TreatBareNumbersAsChapters: true,
				SeriesStatus:               "ONGOING",
				TotalBookCount:             &totalVol5,
				Books:                      makeBooks("Vol.01", "Vol.02", "[A组] 142"),
				TotalBooks:                 3,
				CompletedCount:             3,
				AllCompleted:               true,
			},
			wantVol: 2,
			wantEp:  142,
		},
		{
			name: "suwayomi series title mentioning 单行本 still treats bare numbers as chapters",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:                 "某单行本物语",
				ProviderType:               database.ProviderSuwayomi,
				TreatBareNumbersAsChapters: true,
				SeriesStatus:               "ONGOING",
				TotalBookCount:             &totalVol15,
				Books:                      makeBooks("001", "002"),
				TotalBooks:                 2,
				CompletedCount:             2,
				AllCompleted:               true,
			},
			wantVol: 0,
			wantEp:  2,
		},
		{
			name: "mixed union series with physical bare volumes and suwayomi chapters keeps both accurate",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:                 "混合联合系列",
				ProviderType:               database.ProviderUnion,
				TreatBareNumbersAsChapters: false,
				SeriesStatus:               "ONGOING",
				TotalBookCount:             &totalVol5,
				Books: []database.BangumiTrackerBookEntry{
					{BookID: "phys-1", Name: "01.cbz", Completed: true, IsSuwayomiChapter: false},
					{BookID: "phys-2", Name: "Vol.02.cbz", Completed: true, IsSuwayomiChapter: false},
					{BookID: "suw-142", Name: "[A组] 142", Completed: true, IsSuwayomiChapter: true},
				},
				TotalBooks:     3,
				CompletedCount: 3,
				AllCompleted:   true,
			},
			wantVol: 2,
			wantEp:  142,
		},
		{
			name: "suwayomi numberless pure subtitle and 前篇/后篇 fall back to EffectiveNumberSort as ep never vol",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:                 "无数字副标题连载",
				ProviderType:               database.ProviderSuwayomi,
				TreatBareNumbersAsChapters: true,
				SeriesStatus:               "ONGOING",
				TotalBookCount:             &totalVol15,
				Books: []database.BangumiTrackerBookEntry{
					{BookID: "sub-1", Name: "[ScanA] 黎明.cbz", EffectiveNumberSort: 140, Completed: true, IsSuwayomiChapter: true},
					{BookID: "sub-2", Name: "[ScanA] 前篇.cbz", EffectiveNumberSort: 141, Completed: true, IsSuwayomiChapter: true},
					{BookID: "sub-3", Name: "[ScanA] 后篇.cbz", EffectiveNumberSort: 150, Completed: true, IsSuwayomiChapter: true},
				},
				TotalBooks:     3,
				CompletedCount: 3,
				AllCompleted:   true,
			},
			wantVol: 0,
			wantEp:  150,
		},
		{
			name: "mixed union suwayomi numberless chapter with 前篇 does not inflate volume count",
			snap: database.BangumiTrackerSeriesSnapshot{
				SeriesName:                 "混合纯副标题",
				ProviderType:               database.ProviderUnion,
				TreatBareNumbersAsChapters: false,
				SeriesStatus:               "ONGOING",
				TotalBookCount:             &totalVol5,
				Books: []database.BangumiTrackerBookEntry{
					{BookID: "phys-1", Name: "Vol.01.cbz", EffectiveNumberSort: 1, Completed: true, IsSuwayomiChapter: false},
					{BookID: "suw-sub-1", Name: "[ScanA] 黎明.cbz", EffectiveNumberSort: 142, Completed: true, IsSuwayomiChapter: true},
					{BookID: "suw-sub-2", Name: "[ScanA] 前篇.cbz", EffectiveNumberSort: 143, Completed: true, IsSuwayomiChapter: true},
				},
				TotalBooks:     3,
				CompletedCount: 3,
				AllCompleted:   true,
			},
			wantVol: 1,
			wantEp:  143,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotType, gotVol, gotEp := desiredTrackerProgress(tc.snap, false)
			wantType := CollectionTypeDoing
			if tc.wantCollect {
				wantType = CollectionTypeCollect
			}
			if gotType != wantType || gotVol != tc.wantVol || gotEp != tc.wantEp {
				t.Fatalf("desiredTrackerProgress() = (type=%d, vol=%d, ep=%d), want (type=%d, vol=%d, ep=%d)",
					gotType, gotVol, gotEp, wantType, tc.wantVol, tc.wantEp)
			}
		})
	}
}

func TestBangumiTrackerSuwayomiSnapshotAndMixedUnionSync(t *testing.T) {
	tempDir := t.TempDir()
	store, err := database.Open(filepath.Join(tempDir, "tracker-suwayomi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const validToken = "bgm-suwayomi-token"
	var (
		mu        sync.Mutex
		lastPosts = map[int64]map[string]any{}
	)
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+validToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v0/me" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":777,"username":"suw_reader","nickname":"追更人"}`))
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/users/suw_reader/collections/") {
			http.NotFound(w, r)
			return
		}
		if (r.Method == http.MethodPost || r.Method == http.MethodPatch) && strings.HasPrefix(r.URL.Path, "/v0/users/-/collections/") {
			sidStr := strings.TrimPrefix(r.URL.Path, "/v0/users/-/collections/")
			sid, _ := strconv.ParseInt(sidStr, 10, 64)
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			lastPosts[sid] = payload
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer mockAPI.Close()

	svc, err := NewService(store, filepath.Join(tempDir, "bgm"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetAPITransportForTest(trackerTestTransport(t, mockAPI.URL))
	svc.SetTrackerDebounceForTest(20 * time.Millisecond)
	svc.tracker.limiter = rate.NewLimiter(rate.Inf, 1)

	ctx := context.Background()
	tok := validToken
	enableTrue := true
	if _, err := svc.UpdateTrackerConfig(ctx, TrackerConfigUpdate{
		AccessToken: &tok,
		Enabled:     &enableTrue,
	}); err != nil {
		t.Fatalf("UpdateTrackerConfig: %v", err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:    "LocalSuwayomi",
		Kind:    database.RemoteAccountKindSuwayomi,
		BaseURL: "http://198.51.100.20:4567",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}

	// 1. Standalone Suwayomi library + 2. Union library over [local, suwayomi].
	for _, lib := range []database.Library{
		{ID: "lib-suw-direct", Name: "Suwayomi Direct", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib-phys-member", Name: "Local Tankobon", ProviderType: database.ProviderLocal, RootCID: "local:/tankobon", Enabled: true},
		{ID: "lib-suw-member", Name: "Suwayomi Member", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "category:1", RootCID: "suwayomi:" + suwAcct.ID + ":cat1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	// Seed direct Suwayomi series with bare chapter 150.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-suw-direct','lib-suw-direct','suwayomi:manga:10','Long Running','Suwayomi Direct/Long Running',2,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_status,status,title,total_book_count,updated_at)
VALUES('s-suw-direct',2001,'matched','ONGOING','长篇连载',15,?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-suw-1','s-suw-direct','lib-suw-direct','suwayomi:ch:1','suwayomi:manga:10','001',0,'',1,?,?,'scan'),
      ('b-suw-150','s-suw-direct','lib-suw-direct','suwayomi:ch:150','suwayomi:manga:10','[A组] 150',0,'',150,?,?,'scan')`,
		now, now, now, now); err != nil {
		t.Fatal(err)
	}

	completedTrue := true
	if err := store.UpdateBookReadProgress(ctx, database.Book{ID: "b-suw-150", SeriesID: "s-suw-direct"}, &completedTrue, nil); err != nil {
		t.Fatal(err)
	}

	snapDirect, ok, err := store.BangumiTrackerSeriesSnapshot(ctx, "s-suw-direct")
	if err != nil || !ok {
		t.Fatalf("BangumiTrackerSeriesSnapshot(s-suw-direct) ok=%v err=%v", ok, err)
	}
	if snapDirect.ProviderType != database.ProviderSuwayomi || !snapDirect.TreatBareNumbersAsChapters {
		t.Fatalf("direct suwayomi snapshot flags = provider:%q treatBare:%v", snapDirect.ProviderType, snapDirect.TreatBareNumbersAsChapters)
	}

	recDirect, err := svc.SyncSeriesTrackerNow(ctx, "s-suw-direct")
	if err != nil {
		t.Fatalf("SyncSeriesTrackerNow(s-suw-direct): %v", err)
	}
	mu.Lock()
	post2001 := lastPosts[2001]
	mu.Unlock()
	if recDirect.RemoteVolStatus != 0 || recDirect.RemoteEpStatus != 150 || post2001["ep_status"] != float64(150) || post2001["vol_status"] != nil {
		t.Fatalf("direct suwayomi sync = %+v POST=%#v, want ep=150 vol=nil", recDirect, post2001)
	}

	// Seed member libraries for Union:
	// - "OnlySuwayomi": present ONLY in lib-suw-member (bare chapter 142)
	// - "MixedSeries": present in BOTH lib-phys-member (Vol.02.cbz) AND lib-suw-member ([A组] 142)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-mem-suw-only','lib-suw-member','suwayomi:manga:20','OnlySuwayomi','Suwayomi Member/OnlySuwayomi',1,?,?,'scan'),
      ('s-mem-mix-phys','lib-phys-member','dir-mix','MixedSeries','Local Tankobon/MixedSeries',1,?,?,'scan'),
      ('s-mem-mix-suw','lib-suw-member','suwayomi:manga:30','MixedSeries','Suwayomi Member/MixedSeries',1,?,?,'scan')`,
		now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-mem-suw-142','s-mem-suw-only','lib-suw-member','suwayomi:ch:142','suwayomi:manga:20','[A组] 142',0,'',142,?,?,'scan'),
      ('b-mem-mix-vol2','s-mem-mix-phys','lib-phys-member','/MixedSeries/Vol.02.cbz','dir-mix','Vol.02.cbz',4096,'',2,?,?,'scan'),
      ('b-mem-mix-142','s-mem-mix-suw','lib-suw-member','suwayomi:ch:30142','suwayomi:manga:30','[A组] 142',0,'',142,?,?,'scan')`,
		now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Hybrid Union", true, []string{"lib-phys-member", "lib-suw-member"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	var unionSuwOnlyID, unionMixedID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND name='OnlySuwayomi'`, unionLib.ID).Scan(&unionSuwOnlyID); err != nil {
		t.Fatalf("locate OnlySuwayomi in union: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND name='MixedSeries'`, unionLib.ID).Scan(&unionMixedID); err != nil {
		t.Fatalf("locate MixedSeries in union: %v", err)
	}

	// Bind both union series to Bangumi subjects & mark all books completed.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_status,status,title,total_book_count,updated_at)
VALUES(?,2002,'matched','ONGOING','纯Suwayomi联合',15,?),
      (?,2003,'matched','ONGOING','物理+Suwayomi混合联合',15,?)
ON CONFLICT(series_id) DO UPDATE SET bgm_subject_id=excluded.bgm_subject_id,total_book_count=excluded.total_book_count`,
		unionSuwOnlyID, now, unionMixedID, now); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesCompleted(ctx, unionSuwOnlyID); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesCompleted(ctx, unionMixedID); err != nil {
		t.Fatal(err)
	}

	// Verify Suwayomi-only series inside Union has TreatBareNumbersAsChapters == true -> ep=142, vol=0.
	snapUnionSuwOnly, ok, err := store.BangumiTrackerSeriesSnapshot(ctx, unionSuwOnlyID)
	if err != nil || !ok {
		t.Fatalf("BangumiTrackerSeriesSnapshot(OnlySuwayomi) ok=%v err=%v", ok, err)
	}
	if snapUnionSuwOnly.ProviderType != database.ProviderUnion || !snapUnionSuwOnly.TreatBareNumbersAsChapters {
		t.Fatalf("union suwayomi-only snapshot = provider:%q treatBare:%v, want union/true", snapUnionSuwOnly.ProviderType, snapUnionSuwOnly.TreatBareNumbersAsChapters)
	}
	recUnionSuwOnly, err := svc.SyncSeriesTrackerNow(ctx, unionSuwOnlyID)
	if err != nil {
		t.Fatalf("SyncSeriesTrackerNow(OnlySuwayomi): %v", err)
	}
	if recUnionSuwOnly.RemoteVolStatus != 0 || recUnionSuwOnly.RemoteEpStatus != 142 {
		t.Fatalf("union suwayomi-only sync = vol:%d ep:%d, want vol:0 ep:142", recUnionSuwOnly.RemoteVolStatus, recUnionSuwOnly.RemoteEpStatus)
	}

	// Verify mixed physical + Suwayomi series inside Union -> Vol.02.cbz gives vol=2, [A组] 142 gives ep=142!
	snapUnionMixed, ok, err := store.BangumiTrackerSeriesSnapshot(ctx, unionMixedID)
	if err != nil || !ok {
		t.Fatalf("BangumiTrackerSeriesSnapshot(MixedSeries) ok=%v err=%v", ok, err)
	}
	if snapUnionMixed.ProviderType != database.ProviderUnion || snapUnionMixed.TreatBareNumbersAsChapters {
		t.Fatalf("mixed union snapshot = provider:%q treatBare:%v, want union/false (has physical archive volume)", snapUnionMixed.ProviderType, snapUnionMixed.TreatBareNumbersAsChapters)
	}
	recUnionMixed, err := svc.SyncSeriesTrackerNow(ctx, unionMixedID)
	if err != nil {
		t.Fatalf("SyncSeriesTrackerNow(MixedSeries): %v", err)
	}
	if recUnionMixed.RemoteVolStatus != 2 || recUnionMixed.RemoteEpStatus != 142 {
		t.Fatalf("mixed union sync = vol:%d ep:%d, want vol:2 ep:142", recUnionMixed.RemoteVolStatus, recUnionMixed.RemoteEpStatus)
	}

	// Synthetic union series with direct file_id="suwayomi:ch:*" (without union_book_sources) also triggers TreatBareNumbersAsChapters=true.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-union-direct-fid',?,'cid-direct-fid','DirectFID','Hybrid Union/DirectFID',1,?,?,'scan')`, unionLib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-union-direct-fid','s-union-direct-fid',?,'suwayomi:ch:999','cid-direct-fid','150',0,'',150,?,?,'scan')`, unionLib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	snapSynth, ok, err := store.BangumiTrackerSeriesSnapshot(ctx, "s-union-direct-fid")
	if err != nil || !ok {
		t.Fatalf("BangumiTrackerSeriesSnapshot(s-union-direct-fid) ok=%v err=%v", ok, err)
	}
	if !snapSynth.TreatBareNumbersAsChapters {
		t.Fatalf("synthetic union suwayomi:ch: series expected TreatBareNumbersAsChapters=true, got false")
	}
}
