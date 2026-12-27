package oneonefive

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/OpenListTeam/115-sdk-go"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func makeFilesResp(count int64, items ...sdk.GetFilesResp_File) *sdk.GetFilesResp {
	return &sdk.GetFilesResp{
		Resp:  sdk.Resp[[]sdk.GetFilesResp_File]{Data: items},
		Count: count,
	}
}

func TestCollectDirectoryPagesShortPageAdvancesByActualCount(t *testing.T) {
	var offsets []int64
	fetch := func(_ context.Context, cid string, _ int64, offset int64) (*sdk.GetFilesResp, error) {
		offsets = append(offsets, offset)
		switch offset {
		case 0:
			return makeFilesResp(3,
				sdk.GetFilesResp_File{Fid: "101", Pid: cid, Fn: "DirA", Fc: "0"},
				sdk.GetFilesResp_File{Fid: "102", Pid: cid, Fn: "DirB", Fc: "0"},
			), nil
		case 2:
			return makeFilesResp(3,
				sdk.GetFilesResp_File{Fid: "103", Pid: cid, Fn: "Vol01.cbz", Fc: "1", FS: 1024},
			), nil
		default:
			t.Fatalf("unexpected offset %d", offset)
			return nil, nil
		}
	}

	files, err := collectDirectoryPages(context.Background(), "0", fetch)
	if err != nil {
		t.Fatalf("collectDirectoryPages failed: %v", err)
	}
	if len(offsets) != 2 || offsets[0] != 0 || offsets[1] != 2 {
		t.Fatalf("offsets = %v, want [0 2]", offsets)
	}
	if len(files) != 3 || files[0].ID != "101" || !files[0].IsDir || files[2].ID != "103" || files[2].IsDir {
		t.Fatalf("unexpected files: %+v", files)
	}
}

func TestCollectDirectoryPagesEarlyEmptyErrorsWhenCountRemaining(t *testing.T) {
	fetch := func(_ context.Context, cid string, _ int64, offset int64) (*sdk.GetFilesResp, error) {
		if offset == 0 {
			return makeFilesResp(5,
				sdk.GetFilesResp_File{Fid: "201", Pid: cid, Fn: "OnlyOne", Fc: "0"},
			), nil
		}
		return makeFilesResp(5), nil
	}

	_, err := collectDirectoryPages(context.Background(), "999", fetch)
	if err == nil || !strings.Contains(err.Error(), "stopped early") {
		t.Fatalf("expected early-stop error, got %v", err)
	}
}

func TestCollectDirectoryPagesEarlyEmptyZeroCountRemembersEarlierTotal(t *testing.T) {
	fetch := func(_ context.Context, cid string, _ int64, offset int64) (*sdk.GetFilesResp, error) {
		if offset == 0 {
			return makeFilesResp(5,
				sdk.GetFilesResp_File{Fid: "301", Pid: cid, Fn: "First", Fc: "0"},
				sdk.GetFilesResp_File{Fid: "302", Pid: cid, Fn: "Second", Fc: "0"},
			), nil
		}
		return makeFilesResp(0), nil
	}

	_, err := collectDirectoryPages(context.Background(), "888", fetch)
	if err == nil || !strings.Contains(err.Error(), "stopped early (2/5 entries)") {
		t.Fatalf("expected early-stop error preserving earlier total, got %v", err)
	}
}

func TestCollectDirectoryPagesEmptyDirectoryOK(t *testing.T) {
	fetch := func(_ context.Context, _ string, _ int64, _ int64) (*sdk.GetFilesResp, error) {
		return makeFilesResp(0), nil
	}
	files, err := collectDirectoryPages(context.Background(), "0", fetch)
	if err != nil {
		t.Fatalf("empty directory should not error, got %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("expected 0 files, got %d", len(files))
	}
}

func TestOneOneFiveTransportPoolDefaults(t *testing.T) {
	tr := newOneOneFiveTransport()
	defer tr.CloseIdleConnections()
	if tr.MaxIdleConns < 64 || tr.MaxIdleConnsPerHost != 16 || tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("unexpected 115 transport pool: MaxIdleConns=%d MaxIdleConnsPerHost=%d IdleConnTimeout=%v",
			tr.MaxIdleConns, tr.MaxIdleConnsPerHost, tr.IdleConnTimeout)
	}
}

func TestFolderDetailFromRespAppendsSelfAndValidatesLibraryRoot(t *testing.T) {
	// 115 GetFolderInfoResp.Paths only contains parent ancestors (not self).
	rootResp := &sdk.GetFolderInfoResp{
		FileID:       "100",
		FileName:     "MangaRoot",
		FileCategory: "0",
		UTime:        "1700000000",
		Paths: []struct {
			FileID   string `json:"file_id"`
			FileName string `json:"file_name"`
		}{
			{FileID: "0", FileName: "根目录"},
		},
	}
	rootDetail := FolderDetailFromResp(rootResp)
	if !rootDetail.IsDir || rootDetail.ID != "100" || len(rootDetail.Paths) != 2 || rootDetail.Paths[1].ID != "100" {
		t.Fatalf("rootDetail did not append self: %+v", rootDetail)
	}
	if got := rootDetail.FullAbsPath(); got != "/MangaRoot" {
		t.Fatalf("FullAbsPath = %q, want /MangaRoot", got)
	}
	// Refreshing library root directly must succeed (within=true) and match scan115 rootName!
	rel, ok := rootDetail.RelativePathInLibrary("100", "My Lib")
	if !ok || rel != "MangaRoot" {
		t.Fatalf("direct root refresh: rel=%q ok=%v, want MangaRoot/true", rel, ok)
	}

	childResp := &sdk.GetFolderInfoResp{
		FileID:       "300",
		FileName:     "SeriesA",
		FileCategory: "0",
		Paths: []struct {
			FileID   string `json:"file_id"`
			FileName string `json:"file_name"`
		}{
			{FileID: "0", FileName: "根目录"},
			{FileID: "100", FileName: "MangaRoot"},
			{FileID: "200", FileName: "AuthorX"},
		},
	}
	childDetail := FolderDetailFromResp(childResp)
	if got := childDetail.FullAbsPath(); got != "/MangaRoot/AuthorX/SeriesA" {
		t.Fatalf("child FullAbsPath = %q", got)
	}
	if pid := childDetail.ParentID(); pid != "200" {
		t.Fatalf("child ParentID = %q, want 200", pid)
	}
	// Relative path under rootCID="100" starts with root folder name "MangaRoot" (matching scanner.scan115).
	rel, ok = childDetail.RelativePathInLibrary("100", "My Lib")
	if !ok || rel != "MangaRoot/AuthorX/SeriesA" {
		t.Fatalf("child under root 100: rel=%q ok=%v", rel, ok)
	}
	// Under rootCID="0", first segment MUST be library.Name (matching scanner.scan115).
	rel, ok = childDetail.RelativePathInLibrary("0", "My Lib")
	if !ok || rel != "My Lib/MangaRoot/AuthorX/SeriesA" {
		t.Fatalf("child under root 0: rel=%q ok=%v", rel, ok)
	}
	// Unrelated library root must be rejected (within=false).
	if rel, ok := childDetail.RelativePathInLibrary("999", "Other Lib"); ok || rel != "" {
		t.Fatalf("unrelated root should be rejected: rel=%q ok=%v", rel, ok)
	}

	// Deduplication when Paths already contains self.
	dupResp := &sdk.GetFolderInfoResp{
		FileID:       "100",
		FileName:     "MangaRoot",
		FileCategory: "0",
		Paths: []struct {
			FileID   string `json:"file_id"`
			FileName string `json:"file_name"`
		}{
			{FileID: "0", FileName: "根目录"},
			{FileID: "100", FileName: "MangaRoot"},
		},
	}
	dupDetail := FolderDetailFromResp(dupResp)
	if len(dupDetail.Paths) != 2 {
		t.Fatalf("duplicate self was not deduplicated: %+v", dupDetail.Paths)
	}
}

func TestFolderInfoRootShortcutsAndNotFound(t *testing.T) {
	c := &Client{}
	d1, err := c.FolderInfoWithPaths(context.Background(), "0")
	if err != nil || d1.ID != "0" || !d1.IsDir || d1.FullAbsPath() != "/" {
		t.Fatalf("FolderInfoWithPaths(0) = %+v err=%v", d1, err)
	}
	d2, err := c.FolderInfoByPath(context.Background(), "/")
	if err != nil || d2.ID != "0" || !d2.IsDir || d2.FullAbsPath() != "/" {
		t.Fatalf("FolderInfoByPath(/) = %+v err=%v", d2, err)
	}
	if !IsNotFoundError(ErrNotFound) || !IsNotFoundError(&sdk.Error{Code: 990002, Message: "文件不存在"}) {
		t.Fatal("expected IsNotFoundError to match ErrNotFound and 115 missing codes")
	}
	if IsNotFoundError(context.Canceled) {
		t.Fatal("context.Canceled must not be classified as not found")
	}
}

func TestClampRateBurstAndClientReload(t *testing.T) {
	cases := []struct {
		in, want int
	}{
		{-10, 1},
		{0, 1},
		{1, 1},
		{3, 3},
		{20, 20},
		{21, 20},
		{500, 20},
	}
	for _, tc := range cases {
		if got := ClampRateBurst(tc.in); got != tc.want {
			t.Fatalf("ClampRateBurst(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}

	store, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := New(store, logger)
	if got := client.LimiterBurst(); got != DefaultRateBurst {
		t.Fatalf("initial LimiterBurst() = %d, want %d", got, DefaultRateBurst)
	}

	if err := store.SetSetting(ctx, "api_rate_burst", "5"); err != nil {
		t.Fatalf("SetSetting(5): %v", err)
	}
	client.Reload(ctx)
	if got := client.LimiterBurst(); got != 5 {
		t.Fatalf("after Reload(5) LimiterBurst() = %d, want 5", got)
	}

	if err := store.SetSetting(ctx, "api_rate_burst", "99"); err != nil {
		t.Fatalf("SetSetting(99): %v", err)
	}
	client.Reload(ctx)
	if got := client.LimiterBurst(); got != MaxRateBurst {
		t.Fatalf("after Reload(99) LimiterBurst() = %d, want clamped %d", got, MaxRateBurst)
	}

	if err := store.SetSetting(ctx, "api_rate_burst", "0"); err != nil {
		t.Fatalf("SetSetting(0): %v", err)
	}
	client.Reload(ctx)
	if got := client.LimiterBurst(); got != MinRateBurst {
		t.Fatalf("after Reload(0) LimiterBurst() = %d, want clamped %d", got, MinRateBurst)
	}

	// Extreme rate values (1e-15, NaN, Inf) must clamp safely without panicking or spinning.
	for _, raw := range []string{"1e-15", "NaN", "Inf", "1e30"} {
		if err := store.SetSetting(ctx, "api_rate_per_second", raw); err != nil {
			t.Fatalf("SetSetting(%s): %v", raw, err)
		}
		client.Reload(ctx)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func TestClientConcurrent401AutoRefreshSingleflightAndRaceFree(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "115-race.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.SetSetting(ctx, "api_rate_per_second", "100"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, "api_rate_burst", "20"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveAccount(ctx, "old-access", "one-time-refresh-1"); err != nil {
		t.Fatal(err)
	}

	var refreshCalls atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == sdk.ApiRefreshToken {
			n := refreshCalls.Add(1)
			// Simulate network latency so concurrent callers coalesce in singleflight.
			time.Sleep(30 * time.Millisecond)
			if n > 1 {
				return jsonHTTPResponse(http.StatusOK, `{"code":40140119,"message":"refresh token already used"}`), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{"code":0,"data":{"access_token":"new-access","refresh_token":"one-time-refresh-2","expires_in":7200}}`), nil
		}
		auth := req.Header.Get("Authorization")
		if auth != "Bearer new-access" {
			return jsonHTTPResponse(http.StatusOK, `{"state":false,"code":40140125,"message":"access_token expired"}`), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"state":true,"data":{"file_id":"100","file_name":"Manga","pick_code":"pc100"}}`), nil
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := New(store, logger)
	client.http = &http.Client{Timeout: 5 * time.Second, Transport: transport}
	client.Reload(ctx)

	const workers = 12
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := client.FolderInfo(ctx, "100")
			if err != nil {
				errCh <- err
				return
			}
			if f.ID != "100" || f.Name != "Manga" {
				errCh <- io.ErrUnexpectedEOF
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent FolderInfo failed: %v", err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls = %d, want 1 (singleflight must prevent refresh_token double-spend)", got)
	}
	acct, err := store.Account(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if acct.AccessToken != "new-access" || acct.RefreshToken != "one-time-refresh-2" {
		t.Fatalf("persisted tokens = (%q, %q), want (new-access, one-time-refresh-2)", acct.AccessToken, acct.RefreshToken)
	}
}

// [B-P1-1] Concurrent Reload(ctx) (e.g. rate-limit change) during an in-flight 401 refresh
// MUST NOT bump tokenGen or cause the new one-time refresh_token to be discarded.
func TestClientConcurrentReloadDuring401RefreshPreservesNewRefreshToken(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "115-reload-race.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.SetSetting(ctx, "api_rate_per_second", "100"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, "api_rate_burst", "2"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveAccount(ctx, "expired-access", "one-time-rt-1"); err != nil {
		t.Fatal(err)
	}

	refreshEntered := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var refreshEnteredOnce sync.Once
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == sdk.ApiRefreshToken {
			refreshEnteredOnce.Do(func() { close(refreshEntered) })
			<-releaseRefresh
			return jsonHTTPResponse(http.StatusOK, `{"code":0,"data":{"access_token":"fresh-access-2","refresh_token":"one-time-rt-2","expires_in":7200}}`), nil
		}
		if req.Header.Get("Authorization") != "Bearer fresh-access-2" {
			return jsonHTTPResponse(http.StatusOK, `{"state":false,"code":40140125,"message":"access_token expired"}`), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"state":true,"data":{"file_id":"200","file_name":"Comics","pick_code":"pc200"}}`), nil
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := New(store, logger)
	client.http = &http.Client{Timeout: 5 * time.Second, Transport: transport}
	client.Reload(ctx)

	folderErrCh := make(chan error, 1)
	go func() {
		f, err := client.FolderInfo(ctx, "200")
		if err != nil {
			folderErrCh <- err
			return
		}
		if f.ID != "200" {
			folderErrCh <- io.ErrUnexpectedEOF
			return
		}
		folderErrCh <- nil
	}()

	select {
	case <-refreshEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for 401 refresh to start")
	}

	// Hot-reload rate-limit settings while the 401 refresh HTTP round-trip is in flight.
	if err := store.SetSetting(ctx, "api_rate_burst", "7"); err != nil {
		t.Fatal(err)
	}
	var reloadWG sync.WaitGroup
	for range 3 {
		reloadWG.Add(1)
		go func() {
			defer reloadWG.Done()
			client.Reload(ctx)
		}()
	}
	reloadWG.Wait()
	if got := client.LimiterBurst(); got != 7 {
		t.Fatalf("LimiterBurst after concurrent Reload = %d, want 7", got)
	}

	close(releaseRefresh)
	select {
	case err := <-folderErrCh:
		if err != nil {
			t.Fatalf("FolderInfo failed after concurrent Reload: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for FolderInfo")
	}

	// Verify BOTH persisted DB and in-memory client retained the new one-time refresh_token.
	acct, err := store.Account(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if acct.AccessToken != "fresh-access-2" || acct.RefreshToken != "one-time-rt-2" {
		t.Fatalf("persisted tokens = (%q, %q), want (fresh-access-2, one-time-rt-2)", acct.AccessToken, acct.RefreshToken)
	}
	client.mu.RLock()
	memAccess, memRefresh := client.accessToken, client.refreshToken
	client.mu.RUnlock()
	if memAccess != "fresh-access-2" || memRefresh != "one-time-rt-2" {
		t.Fatalf("in-memory tokens = (%q, %q), want (fresh-access-2, one-time-rt-2)", memAccess, memRefresh)
	}
}
