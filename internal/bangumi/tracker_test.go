package bangumi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func trackerTestTransport(t *testing.T, upstream string) http.RoundTripper {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	return matchingTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.bgm.tv" {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, target.Host
		}
		return http.DefaultTransport.RoundTrip(r)
	})
}

type mockBgmCollection struct {
	Type      int    `json:"type"`
	VolStatus int    `json:"vol_status"`
	EpStatus  int    `json:"ep_status"`
	Private   bool   `json:"private"`
	Rate      int    `json:"rate"`
	Comment   string `json:"comment"`
}

func TestBangumiTrackerOneWaySyncRules(t *testing.T) {
	tempDir := t.TempDir()
	store, err := database.Open(filepath.Join(tempDir, "tracker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var (
		mu          sync.Mutex
		collections = map[int64]*mockBgmCollection{}
		requests    []string
		lastPatches = map[int64]map[string]any{}
		lastPosts   = map[int64]map[string]any{}
	)
	const validToken = "bgm-pat-secret-token-123"

	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+validToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()

		if r.Method == http.MethodGet && r.URL.Path == "/v0/me" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":9527,"username":"manga_fan","nickname":"漫迷"}`))
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/users/manga_fan/collections/") {
			sidStr := strings.TrimPrefix(r.URL.Path, "/v0/users/manga_fan/collections/")
			sid, _ := strconv.ParseInt(sidStr, 10, 64)
			mu.Lock()
			col, ok := collections[sid]
			var state mockBgmCollection
			if ok {
				state = *col
			}
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(state)
			return
		}
		if (r.Method == http.MethodPost || r.Method == http.MethodPatch) && strings.HasPrefix(r.URL.Path, "/v0/users/-/collections/") {
			sidStr := strings.TrimPrefix(r.URL.Path, "/v0/users/-/collections/")
			sid, _ := strconv.ParseInt(sidStr, 10, 64)
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			if r.Method == http.MethodPost {
				col := &mockBgmCollection{}
				if v, ok := payload["type"].(float64); ok {
					col.Type = int(v)
				}
				if v, ok := payload["vol_status"].(float64); ok {
					col.VolStatus = int(v)
				}
				if v, ok := payload["ep_status"].(float64); ok {
					col.EpStatus = int(v)
				}
				if v, ok := payload["private"].(bool); ok {
					col.Private = v
				}
				collections[sid] = col
				lastPosts[sid] = payload
			} else {
				col := collections[sid]
				if col == nil {
					col = &mockBgmCollection{}
					collections[sid] = col
				}
				if v, ok := payload["type"].(float64); ok {
					col.Type = int(v)
				}
				if v, ok := payload["vol_status"].(float64); ok {
					col.VolStatus = int(v)
				}
				if v, ok := payload["ep_status"].(float64); ok {
					col.EpStatus = int(v)
				}
				if v, ok := payload["private"].(bool); ok {
					col.Private = v
				}
				lastPatches[sid] = payload
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer mockAPI.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(store, filepath.Join(tempDir, "bgm"), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetAPITransportForTest(trackerTestTransport(t, mockAPI.URL))
	svc.SetTrackerDebounceForTest(25 * time.Millisecond)
	svc.tracker.limiter = rate.NewLimiter(rate.Inf, 1)

	ctx := context.Background()

	// 1. Invalid token must fail verification and NOT enable tracker
	badTok := "wrong-token"
	enableTrue := true
	if _, err := svc.UpdateTrackerConfig(ctx, TrackerConfigUpdate{
		AccessToken: &badTok,
		Enabled:     &enableTrue,
	}); err == nil {
		t.Fatal("expected invalid token to fail verification")
	}

	// 2. Valid token verifies & saves; Settings() must NEVER leak bangumi_tracker_token
	goodTok := validToken
	st, err := svc.UpdateTrackerConfig(ctx, TrackerConfigUpdate{
		AccessToken: &goodTok,
		Enabled:     &enableTrue,
	})
	if err != nil {
		t.Fatalf("UpdateTrackerConfig failed: %v", err)
	}
	if !st.Enabled || !st.HasToken || st.Username != "manga_fan" || st.Nickname != "漫迷" {
		t.Fatalf("unexpected tracker status: %+v", st)
	}
	settingsMap, err := store.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := settingsMap[SettingTrackerToken]; leaked {
		t.Fatal("store.Settings() leaked bangumi_tracker_token!")
	}

	// Seed a library + test series
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,enabled,one_shot,created_at,updated_at)
VALUES('lib1','主库','local','local:/tmp',1,0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}

	seedSeries := func(sid string, bgmID int64, status string, totalVols int, isNSFW bool, oneShot bool, bookCount int) {
		t.Helper()
		osInt := 0
		if oneShot {
			osInt = 1
		}
		nsfwInt := 0
		if isNSFW {
			nsfwInt = 1
		}
		_, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,'lib1',?,?,?, ?, ?,?,?,'scan1')`, sid, "cid-"+sid, sid, sid, osInt, bookCount, now, now)
		if err != nil {
			t.Fatal(err)
		}
		var tv any
		if totalVols > 0 {
			tv = totalVols
		}
		_, err = store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_status,status,title,total_book_count,is_nsfw,updated_at)
VALUES(?,?,'matched',?,?,?,?,?)`, sid, bgmID, status, "Title-"+sid, tv, nsfwInt, now)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= bookCount; i++ {
			bid := sid + "-b" + strconv.Itoa(i)
			_, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,'lib1',?,?,?,1000,'pc',?,?,?,'scan1')`,
				bid, sid, "fid-"+bid, "cid-"+sid, "Vol."+strconv.Itoa(i)+".cbz", float64(i), now, now)
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	// Case A: ENDED 3-volume series, uncollected on Bangumi
	seedSeries("s_ended", 1001, "ENDED", 3, false, false, 3)

	// A partially read volume must leave the remote collection alone.
	page5 := 5
	completedFalse := false
	if err := store.UpdateBookReadProgress(ctx, database.Book{ID: "s_ended-b1", SeriesID: "s_ended"}, &completedFalse, &page5); err != nil {
		t.Fatal(err)
	}
	readRequestCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(requests)
	}
	beforePartial := readRequestCount()
	svc.NotifyProgress("s_ended")
	rec, err := svc.SyncSeriesTrackerNow(ctx, "s_ended")
	if err != nil || rec != (database.BangumiTrackerRecord{}) {
		t.Fatalf("sync on partial progress = %+v, %v", rec, err)
	}
	time.Sleep(100 * time.Millisecond)
	if got := readRequestCount(); got != beforePartial {
		t.Fatalf("partial progress caused %d outbound requests", got-beforePartial)
	}

	completedTrue := true
	if err := store.UpdateBookReadProgress(ctx, database.Book{ID: "s_ended-b1", SeriesID: "s_ended"}, &completedTrue, nil); err != nil {
		t.Fatal(err)
	}
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_ended")
	mu.Lock()
	post := lastPosts[1001]
	mu.Unlock()
	if err != nil || rec.Status != "synced" || rec.RemoteType != CollectionTypeDoing || rec.RemoteVolStatus != 1 ||
		post["vol_status"] != float64(1) || post["type"] != float64(CollectionTypeDoing) || post["ep_status"] != nil {
		t.Fatalf("first completed volume = %+v, POST %#v, %v", rec, post, err)
	}

	// Simulate user adding a rating & comment on Bangumi directly; later PATCH must NOT overwrite them!
	mu.Lock()
	collections[1001].Rate = 9
	collections[1001].Comment = "神作"
	mu.Unlock()

	// Complete book 2 -> PATCH ONLY {"vol_status": 2}
	if err := store.UpdateBookReadProgress(ctx, database.Book{ID: "s_ended-b2", SeriesID: "s_ended"}, &completedTrue, nil); err != nil {
		t.Fatal(err)
	}
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_ended")
	if err != nil {
		t.Fatalf("sync s_ended vol 2: %v", err)
	}
	if rec.RemoteType != CollectionTypeDoing || rec.RemoteVolStatus != 2 {
		t.Fatalf("expected Doing vol=2, got %+v", rec)
	}
	mu.Lock()
	patch1001 := lastPatches[1001]
	col1001 := *collections[1001]
	mu.Unlock()
	if _, hasRate := patch1001["rate"]; hasRate {
		t.Fatalf("PATCH must never send rate, got %#v", patch1001)
	}
	if _, hasComment := patch1001["comment"]; hasComment {
		t.Fatalf("PATCH must never send comment, got %#v", patch1001)
	}
	if _, hasType := patch1001["type"]; hasType {
		t.Fatalf("unchanged type should not be included in PATCH, got %#v", patch1001)
	}
	if col1001.Rate != 9 || col1001.Comment != "神作" {
		t.Fatalf("remote rate/comment must remain untouched: %+v", col1001)
	}

	// Complete all 3 books -> ENDED + all completed + vol>=3 -> PATCH {"type": 2, "vol_status": 3}
	if err := store.MarkSeriesCompleted(ctx, "s_ended"); err != nil {
		t.Fatal(err)
	}
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_ended")
	if err != nil {
		t.Fatalf("sync s_ended complete: %v", err)
	}
	if rec.RemoteType != CollectionTypeCollect || rec.RemoteVolStatus != 3 {
		t.Fatalf("expected Collect vol=3, got %+v", rec)
	}

	// Case B: ONGOING series with 5 local books vs total_book_count=3 -> clamp vol_status to 3, stay Doing
	seedSeries("s_ongoing", 1002, "ONGOING", 3, false, false, 5)
	if err := store.MarkSeriesCompleted(ctx, "s_ongoing"); err != nil {
		t.Fatal(err)
	}
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_ongoing")
	if err != nil {
		t.Fatalf("sync s_ongoing: %v", err)
	}
	if rec.RemoteType != CollectionTypeDoing || rec.RemoteVolStatus != 3 {
		t.Fatalf("ONGOING must stay Doing and clamp vol=3, got %+v", rec)
	}

	// Case C: Remote already OnHold(4) with vol=8 ahead of local vol=2 -> NEVER downgrade or decrease
	seedSeries("s_remote_ahead", 1003, "ENDED", 10, false, false, 10)
	mu.Lock()
	collections[1003] = &mockBgmCollection{Type: CollectionTypeOnHold, VolStatus: 8, EpStatus: 42, Rate: 7}
	reqCountBefore := len(requests)
	mu.Unlock()
	if err := store.UpdateBookReadProgress(ctx, database.Book{ID: "s_remote_ahead-b2", SeriesID: "s_remote_ahead"}, &completedTrue, nil); err != nil {
		t.Fatal(err)
	}
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_remote_ahead")
	if err != nil {
		t.Fatalf("sync s_remote_ahead: %v", err)
	}
	if rec.RemoteType != CollectionTypeOnHold || rec.RemoteVolStatus != 8 || rec.RemoteEpStatus != 42 {
		t.Fatalf("must preserve OnHold vol=8, got %+v", rec)
	}
	mu.Lock()
	if len(requests) != reqCountBefore+1 { // ONLY GET, zero PATCH!
		t.Fatalf("expected only GET and zero PATCH when remote is ahead, requests=%v", requests[reqCountBefore:])
	}
	mu.Unlock()

	// Case D: NSFW series skipped by default, then synced as private when nsfwMode="private"
	seedSeries("s_nsfw", 1004, "ENDED", 1, true, true, 1)
	if err := store.MarkSeriesCompleted(ctx, "s_nsfw"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	reqCountBefore = len(requests)
	mu.Unlock()
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_nsfw")
	if err != nil {
		t.Fatalf("sync s_nsfw skip: %v", err)
	}
	if rec.Status != "skipped" {
		t.Fatalf("expected NSFW to be skipped by default, got %+v", rec)
	}
	mu.Lock()
	if len(requests) != reqCountBefore {
		t.Fatalf("skipped NSFW must not make any outbound Bangumi API calls")
	}
	mu.Unlock()

	privateMode := TrackerNSFWModePrivate
	if _, err := svc.UpdateTrackerConfig(ctx, TrackerConfigUpdate{NSFWMode: &privateMode}); err != nil {
		t.Fatal(err)
	}
	rec, err = svc.SyncSeriesTrackerNow(ctx, "s_nsfw")
	if err != nil {
		t.Fatalf("sync s_nsfw private: %v", err)
	}
	if rec.Status != "synced" || !rec.RemotePrivate || rec.RemoteType != CollectionTypeCollect {
		t.Fatalf("expected NSFW synced as private Collect, got %+v", rec)
	}
	mu.Lock()
	if collections[1004] == nil || !collections[1004].Private {
		t.Fatalf("remote collection 1004 must have private=true, got %+v", collections[1004])
	}
	mu.Unlock()

	t.Run("chapter POST and mixed PATCH", func(t *testing.T) {
		seedSeries("s_mix", 1006, "ONGOING", 5, false, false, 3)
		for id, name := range map[string]string{"s_mix-b1": "Vol.03.cbz", "s_mix-b2": "第28话.cbz", "s_mix-b3": "番外篇.cbz"} {
			if _, err := store.DB().ExecContext(ctx, `UPDATE books SET name=? WHERE id=?`, name, id); err != nil {
				t.Fatal(err)
			}
		}
		complete := func(id string) {
			t.Helper()
			if err := store.UpdateBookReadProgress(ctx, database.Book{ID: id, SeriesID: "s_mix"}, &completedTrue, nil); err != nil {
				t.Fatal(err)
			}
		}
		complete("s_mix-b2")
		rec, err := svc.SyncSeriesTrackerNow(ctx, "s_mix")
		mu.Lock()
		chapterPost := lastPosts[1006]
		if state := collections[1006]; state != nil {
			state.Rate, state.Comment = 8, "好看"
		}
		mu.Unlock()
		if err != nil || rec.RemoteType != CollectionTypeDoing || rec.RemoteEpStatus != 28 || rec.RemoteVolStatus != 0 ||
			chapterPost["ep_status"] != float64(28) || chapterPost["vol_status"] != nil {
			t.Fatalf("chapter sync = %+v, POST %#v, %v", rec, chapterPost, err)
		}
		complete("s_mix-b1")
		complete("s_mix-b3")
		rec, err = svc.SyncSeriesTrackerNow(ctx, "s_mix")
		mu.Lock()
		patch, state := lastPatches[1006], *collections[1006]
		mu.Unlock()
		if err != nil || rec.RemoteVolStatus != 3 || rec.LastLocalVol != 3 || rec.RemoteEpStatus != 28 || rec.LastLocalEp != 28 ||
			len(patch) != 2 || patch["vol_status"] != float64(3) || patch["ep_status"] != float64(28) ||
			state.Rate != 8 || state.Comment != "好看" {
			t.Fatalf("mixed progress = %+v, PATCH %#v, remote %+v, %v", rec, patch, state, err)
		}

		if _, err := store.DB().ExecContext(ctx, `UPDATE books SET name='第105话.cbz' WHERE id='s_mix-b2'`); err != nil {
			t.Fatal(err)
		}
		beforeAdvance := readRequestCount()
		rec, err = svc.tracker.SyncSeries(ctx, "s_mix", false)
		mu.Lock()
		patch = lastPatches[1006]
		mu.Unlock()
		if err != nil || rec.RemoteEpStatus != 105 || rec.RemoteVolStatus != 3 || readRequestCount() != beforeAdvance+2 ||
			len(patch) != 2 || patch["ep_status"] != float64(105) || patch["vol_status"] != float64(3) {
			t.Fatalf("chapter advancement = %+v, PATCH %#v, %v", rec, patch, err)
		}
		summary := svc.SeriesTrackerSummary(ctx, 1006)
		if summary == nil || summary.RemoteEpStatus != 105 {
			t.Fatalf("chapter summary = %+v", summary)
		}
		records, err := store.ListBangumiTrackerRecords(ctx, 30)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range records {
			if row.BgmSubjectID == 1006 {
				found = row.RemoteEpStatus == 105 && row.LastLocalEp == 105
			}
		}
		if !found {
			t.Fatal("episode fields missing from tracker record list")
		}

		if err := store.DeleteSeriesReadProgress(ctx, "s_mix"); err != nil {
			t.Fatal(err)
		}
		beforeReset := readRequestCount()
		rec, err = svc.SyncSeriesTrackerNow(ctx, "s_mix")
		if err != nil || rec.RemoteEpStatus != 105 || rec.RemoteVolStatus != 3 || readRequestCount() != beforeReset {
			t.Fatalf("sync after progress reset = %+v, %v", rec, err)
		}
	})

	t.Run("clear whole-series completion before debounce", func(t *testing.T) {
		seedSeries("s_mark", 1007, "ENDED", 6, false, false, 1)
		if _, err := store.DB().ExecContext(ctx, `UPDATE books SET name='Ch.05.cbz' WHERE series_id='s_mark'`); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkSeriesCompleted(ctx, "s_mark"); err != nil {
			t.Fatal(err)
		}
		svc.SetTrackerDebounceForTest(time.Minute)
		defer svc.SetTrackerDebounceForTest(25 * time.Millisecond)
		svc.NotifySeriesMarkedCompletedForUser(database.PrimaryAdminUserID, "s_mark")
		svc.ClearSeriesMarkedCompletedForUser(database.PrimaryAdminUserID, "s_mark")
		rec, err := svc.SyncSeriesTrackerNow(ctx, "s_mark")
		if err != nil || rec.RemoteType != CollectionTypeDoing || rec.RemoteEpStatus != 5 {
			t.Fatalf("sync after clearing the explicit mark = %+v, %v", rec, err)
		}
	})

	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "tracker-reader", Password: "reader-fixture-password",
		AllowedLibraryIDs: []string{"lib1"}, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerCtx := database.WithUserScope(ctx, reader.Scope())

	t.Run("manual retry without a token on an unread series", func(t *testing.T) {
		before := readRequestCount()
		rec, err := svc.SyncSeriesTrackerNow(readerCtx, "s_ended")
		if !errors.Is(err, ErrTrackerNotBound) || rec != (database.BangumiTrackerRecord{}) {
			t.Fatalf("unbound manual retry = %+v, %v", rec, err)
		}
		if got := readRequestCount(); got != before {
			t.Fatalf("unbound manual retry caused %d Bangumi requests", got-before)
		}
	})

	t.Run("private NSFW sync with the shelf toggle off", func(t *testing.T) {
		if !reader.AllowNSFW || reader.ShowNSFW {
			t.Fatalf("reader NSFW permissions = allow %v, show %v", reader.AllowNSFW, reader.ShowNSFW)
		}
		if _, err := svc.UpdateTrackerConfig(readerCtx, TrackerConfigUpdate{
			AccessToken: &goodTok, Enabled: &enableTrue, NSFWMode: &privateMode,
		}); err != nil {
			t.Fatal(err)
		}
		seedSeries("s_nsfw_toggle", 1008, "ONGOING", 2, true, false, 2)
		book := database.Book{ID: "s_nsfw_toggle-b1", SeriesID: "s_nsfw_toggle"}
		if err := store.UpdateBookReadProgress(readerCtx, book, &completedTrue, nil); err != nil {
			t.Fatal(err)
		}
		rec, err := svc.tracker.SyncSeries(readerCtx, book.SeriesID, false)
		mu.Lock()
		post := lastPosts[1008]
		mu.Unlock()
		if err != nil || rec.Status != "synced" || !rec.RemotePrivate || rec.RemoteVolStatus != 1 || post["private"] != true {
			t.Fatalf("private NSFW sync = %+v, POST %#v, %v", rec, post, err)
		}
	})

	// Case E: Async debounced NotifyProgress coalesces rapid events
	seedSeries("s_async", 1005, "ENDED", 2, false, false, 2)
	if err := store.UpdateBookReadProgress(ctx, database.Book{ID: "s_async-b1", SeriesID: "s_async"}, &completedTrue, nil); err != nil {
		t.Fatal(err)
	}
	svc.NotifyProgress("s_async")
	svc.NotifyProgress("s_async")
	svc.NotifyProgress("s_async")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok, _ := store.BangumiTrackerRecordBySubject(ctx, 1005); ok && got.Status == "synced" && got.RemoteVolStatus == 1 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for async debounced Bangumi tracker sync")
}

func TestDesiredTrackerProgress(t *testing.T) {
	books := func(names ...string) []database.BangumiTrackerBookEntry {
		entries := make([]database.BangumiTrackerBookEntry, len(names))
		for i, name := range names {
			entries[i] = database.BangumiTrackerBookEntry{Name: name, Completed: true}
		}
		return entries
	}
	numbered := func(count int) []database.BangumiTrackerBookEntry {
		entries := make([]database.BangumiTrackerBookEntry, count)
		for i := range entries {
			entries[i] = database.BangumiTrackerBookEntry{Name: strconv.Itoa(i+1) + ".cbz", Completed: true}
		}
		return entries
	}

	for _, tc := range []struct {
		name, seriesName, path   string
		books                    []database.BangumiTrackerBookEntry
		totalVolumes, totalEps   int
		ended, explicit, oneShot bool
		wantVolume, wantEpisode  int
		wantCollect              bool
	}{
		{name: "missing early volumes", books: books("Vol.03.cbz", "番外篇.cbz"), wantVolume: 3},
		{name: "CJK volume range", books: books("第01-03卷.cbz"), wantVolume: 3},
		{name: "CJK volume tilde range", books: books("01~05卷.cbz"), wantVolume: 5},
		{name: "Latin volume range", books: books("Vol.01-03.cbz", "v01-v04.cbz"), wantVolume: 4},
		{name: "Chinese volume", books: books("第九十九卷.cbz"), wantVolume: 99},
		{name: "two volume parts", books: books("故事上卷.cbz", "故事下卷.cbz"), wantVolume: 2},
		{name: "three volume parts", books: books("前篇.cbz", "中卷.cbz", "后篇.cbz"), wantVolume: 3},
		{name: "number from bound volume metadata", books: []database.BangumiTrackerBookEntry{
			{Name: "第105话.cbz", BgmSubjectID: 1, MetaNumber: "06", Completed: true},
		}, wantVolume: 6},
		{name: "chapter 105", books: books("第105话.cbz"), wantEpisode: 105},
		{name: "CJK chapter range", books: books("第01-10话.cbz"), wantEpisode: 10},
		{name: "Japanese chapter range", books: books("001~025話.zip"), wantEpisode: 25},
		{name: "Latin chapter range", books: books("Ch.05-12.cbz"), wantEpisode: 12},
		{name: "Latin repeated range marker", books: books("Episode_05-ep.12.cbz"), wantEpisode: 12},
		{name: "Chinese chapter numerals", books: books("第一百零五回.cbz"), wantEpisode: 105},
		{name: "decimal chapter", books: books("第12.5话.cbz"), wantEpisode: 12},
		{name: "chapter zero", books: books("第0话.cbz")},
		{name: "chapter from metadata title", books: []database.BangumiTrackerBookEntry{
			{Name: "Archive.cbz", MetaTitle: "Ch.28", Completed: true},
		}, wantEpisode: 28},
		{name: "pure extras", books: books("番外篇.cbz", "特典小册子.cbz", "公式设定集.cbz", "Artbook.zip"), ended: true},
		{name: "extra keyword in series title", seriesName: "外传故事", books: books("外传故事 03.cbz"), wantVolume: 3},
		{name: "regular fallback excludes extras and chapters", books: books("开场.cbz", "番外篇.cbz", "第03话.cbz", "后续故事.cbz"), wantVolume: 2, wantEpisode: 3},
		{name: "five bare volumes", books: numbered(5), totalVolumes: 5, wantVolume: 5},
		{name: "twenty bare chapters", books: numbered(20), totalVolumes: 5, wantEpisode: 20},
		{name: "single high bare chapter", books: books("105.cbz"), totalVolumes: 5, wantEpisode: 105},
		{name: "four digit bare chapter", books: books("1001.cbz"), totalVolumes: 5, wantEpisode: 1001},
		{name: "bare range", books: books("01-03.cbz"), wantVolume: 3},
		{name: "bare brackets and circled range", books: books("Story [01-03].cbz", "Story ②-④.zip"), wantVolume: 4},
		{name: "bare chapter range by path", path: "Story/[1-20话]", books: books("01-03.cbz"), wantEpisode: 3},
		{name: "volume substring in English series title", seriesName: "Revolver [1-20话]", books: books("01-03.cbz"), wantEpisode: 3},
		{name: "volume character in Chinese series title", seriesName: "龙卷风 [1-20话]", books: books("01-03.cbz"), wantEpisode: 3},
		{name: "explicit volume path", path: "Story/卷版 [1-20话]", books: books("01-03.cbz"), wantVolume: 3},
		{name: "explicit volume range in series title", seriesName: "Story [第01-03卷] [1-20话]", books: books("01-03.cbz"), wantVolume: 3},
		{name: "explicit Latin volume in series title", seriesName: "Story Vol. 3 [1-20话]", books: books("01-03.cbz"), wantVolume: 3},
		{name: "pure chapter promotion guarded", ended: true, totalVolumes: 6, books: books("第01话.cbz", "第05话.cbz"), wantEpisode: 5},
		{name: "highest chapter marked complete", ended: true, totalVolumes: 6, books: books("第01话.cbz", "第05话完.cbz"), wantEpisode: 5, wantCollect: true},
		{name: "chapter end with brackets", ended: true, totalVolumes: 6, books: books("52話[完].cbz"), wantEpisode: 52, wantCollect: true},
		{name: "chapter end in metadata", ended: true, totalVolumes: 6, books: []database.BangumiTrackerBookEntry{
			{Name: "第52话.cbz", MetaTitle: "Ep.52 FIN", Completed: true},
		}, wantEpisode: 52, wantCollect: true},
		{name: "earlier chapter end ignored", ended: true, totalVolumes: 6, books: books("Ch.5 END.cbz", "Ch.5.5.cbz"), wantEpisode: 5},
		{name: "ended series title", ended: true, totalVolumes: 6, seriesName: "故事 [完結]", books: books("第05话.cbz"), wantEpisode: 5, wantCollect: true},
		{name: "incomplete series title", ended: true, totalVolumes: 6, seriesName: "故事 [未完结]", books: books("第05话.cbz"), wantEpisode: 5},
		{name: "ended series path", ended: true, totalVolumes: 6, path: "故事/全 5 話", books: books("第05話.cbz"), wantEpisode: 5, wantCollect: true},
		{name: "known episode count clamps and promotes", ended: true, totalVolumes: 6, totalEps: 5, books: books("第01-10话.cbz"), wantEpisode: 5, wantCollect: true},
		{name: "unknown volume count allows promotion", ended: true, books: books("第05话.cbz"), wantEpisode: 5, wantCollect: true},
		{name: "explicit series completion", ended: true, explicit: true, totalVolumes: 6, books: books("第05话.cbz"), wantEpisode: 5, wantCollect: true},
		{name: "ongoing explicit series remains doing", explicit: true, totalVolumes: 6, books: books("第05话完.cbz"), wantEpisode: 5},
		{name: "unfinished books prevent promotion", ended: true, explicit: true, books: []database.BangumiTrackerBookEntry{
			{Name: "第02话.cbz", Completed: true}, {Name: "第08话完.cbz", Page: 2},
		}, wantEpisode: 2},
		{name: "mixed progress clamps volumes", ended: true, totalVolumes: 3, books: books("Vol.05.cbz", "第28话.cbz"), wantVolume: 3, wantEpisode: 28, wantCollect: true},
		{name: "one shot", oneShot: true, books: books("第05话.cbz"), wantVolume: 1, wantCollect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := database.BangumiTrackerSeriesSnapshot{
				SeriesName: tc.seriesName, SeriesRelativePath: tc.path, Books: tc.books, OneShot: tc.oneShot,
				TotalBookCount: &tc.totalVolumes, TotalEpisodeCount: &tc.totalEps, TotalBooks: len(tc.books),
			}
			if tc.ended {
				snap.SeriesStatus = "ENDED"
			}
			for _, book := range tc.books {
				if book.Completed {
					snap.CompletedCount++
				}
			}
			snap.AllCompleted = snap.CompletedCount == snap.TotalBooks
			kind, vol, ep := desiredTrackerProgress(snap, tc.explicit)
			wantType := CollectionTypeDoing
			if tc.wantCollect {
				wantType = CollectionTypeCollect
			}
			if kind != wantType || vol != tc.wantVolume || ep != tc.wantEpisode {
				t.Fatalf("desired type, vol, ep = %d, %d, %d, want %d, %d, %d", kind, vol, ep, wantType, tc.wantVolume, tc.wantEpisode)
			}
		})
	}
}

func TestBangumiEpisodeCountFromLiveMetadata(t *testing.T) {
	for _, key := range []string{"话数", "話数", "章节数", "总话数", "集数"} {
		t.Run(key, func(t *testing.T) {
			candidate := mapAPISubject(apiSubjectResponse{
				ID: 1, Eps: 100, Infobox: []apiInfoboxItem{{Key: key, Value: json.RawMessage(`"52 完"`)}},
			}, nil)
			got := ToScrapedMetadata("Work", candidate)
			if got.TotalEpisodeCount == nil || *got.TotalEpisodeCount != 52 || got.Status != "ENDED" {
				t.Fatalf("infobox subject projection = %+v", got)
			}
		})
	}
	got := mapAPISubject(apiSubjectResponse{Eps: 30}, nil)
	if got.TotalEpisodes == nil || *got.TotalEpisodes != 30 || got.Status != "ONGOING" {
		t.Fatalf("eps fallback = %+v", got)
	}
}

func TestTrackerTestTokenDoesNotClobberConcurrentOAuthRotation(t *testing.T) {
	ctx := database.WithUserID(context.Background(), database.PrimaryAdminUserID)
	store, err := database.Open(filepath.Join(t.TempDir(), "tracker-race.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	inVerify := make(chan struct{})
	releaseVerify := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v0/me" {
			close(inVerify)
			<-releaseVerify
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":42,"username":"alice","nickname":"Alice"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	svc, err := NewService(store, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.live.baseURL = srv.URL
	svc.tracker.SetOAuthBaseURL(srv.URL)

	// Seed initial OAuth token pair.
	if err := store.SaveUserBangumiTrackerConfig(ctx, database.UserBangumiTracker{
		UserID:       database.PrimaryAdminUserID,
		Enabled:      true,
		AuthMode:     TrackerAuthModeOAuth,
		AccessToken:  "old-access",
		RefreshToken: "old-refresh",
		ExpiresAt:    time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	resCh := make(chan TrackerTestResult, 1)
	go func() {
		resCh <- svc.tracker.TestToken(ctx, nil)
	}()

	<-inVerify
	// Simulate concurrent OAuth rotation completing while /v0/me is in flight.
	userLock := svc.tracker.userRefreshLock(database.PrimaryAdminUserID)
	userLock.Lock()
	if err := store.SaveUserBangumiTrackerConfig(ctx, database.UserBangumiTracker{
		UserID:       database.PrimaryAdminUserID,
		Enabled:      true,
		AuthMode:     TrackerAuthModeOAuth,
		AccessToken:  "rotated-access",
		RefreshToken: "rotated-refresh",
		ExpiresAt:    time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		userLock.Unlock()
		t.Fatal(err)
	}
	userLock.Unlock()
	close(releaseVerify)

	res := <-resCh
	if !res.OK || res.Username != "alice" {
		t.Fatalf("TestToken result = %+v", res)
	}

	stored := svc.tracker.loadConfig(ctx)
	if stored.Token != "rotated-access" || stored.RefreshToken != "rotated-refresh" {
		t.Fatalf("TestToken clobbered concurrent OAuth rotation: token=%q refresh=%q", stored.Token, stored.RefreshToken)
	}
	if stored.Username != "alice" || stored.UserID != "42" {
		t.Fatalf("TestToken did not persist profile fields: %+v", stored)
	}
}
