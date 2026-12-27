package feedback

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
)

func assertNoCodeInJSON(t *testing.T, v any, canonical, formatted string) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	s := string(raw)
	for _, secret := range []string{canonical, formatted, strings.ToLower(canonical), strings.ToLower(formatted), canonical[4:24]} {
		if strings.Contains(s, secret) {
			t.Fatalf("JSON DTO leaked feedback code %q in %s", secret, s)
		}
	}
}

func TestDefaultEndpointLockedAgainstEnvVars(t *testing.T) {
	t.Setenv("FEEDBACK_ENDPOINT", "https://evil.example/api")
	t.Setenv("FK115_FEEDBACK_ENDPOINT", "https://evil.example/api")
	t.Setenv("MANGAALPHA_FEEDBACK_ENDPOINT", "https://evil.example/api")

	svc := NewService(Options{})
	defer svc.Close()
	if DefaultEndpoint != "https://malpha.cc/api/feedback/v1" {
		t.Fatalf("DefaultEndpoint = %q, want https://malpha.cc/api/feedback/v1", DefaultEndpoint)
	}
	if got := svc.Endpoint(); got != DefaultEndpoint {
		t.Fatalf("Endpoint() = %q, want %q", got, DefaultEndpoint)
	}
}

func TestSafeHTTPClientCachingByProxyAndCloseOnChange(t *testing.T) {
	var proxyMu sync.Mutex
	currentProxy := ""
	svc := NewService(Options{
		ProxyURLProvider: func(context.Context) string {
			proxyMu.Lock()
			defer proxyMu.Unlock()
			return currentProxy
		},
	})
	defer svc.Close()

	ctx := t.Context()
	c1 := svc.httpClient(ctx)
	c2 := svc.httpClient(ctx)
	if c1 == nil || c1 != c2 {
		t.Fatalf("expected cached *http.Client to be reused for identical proxy")
	}

	proxyMu.Lock()
	currentProxy = "http://127.0.0.1:8888"
	proxyMu.Unlock()

	c3 := svc.httpClient(ctx)
	if c3 == nil || c3 == c1 {
		t.Fatalf("expected new *http.Client when proxy changes")
	}
	c4 := svc.httpClient(ctx)
	if c4 != c3 {
		t.Fatalf("expected new proxy *http.Client to be cached")
	}
}

func TestSettingStoreAdapterUsesSecretKeyAndHandlesNoRows(t *testing.T) {
	if !strings.HasSuffix(SettingKeyFeedbackCode, "_secret") {
		t.Fatalf("SettingKeyFeedbackCode %q must end with _secret to stay excluded from generic Settings()", SettingKeyFeedbackCode)
	}
	kv := &fakeSettingKV{data: map[string]string{}}
	store := NewSettingStore(kv)

	ctx := t.Context()
	if code, err := store.LoadFeedbackCode(ctx); err != nil || code != "" {
		t.Fatalf("initial LoadFeedbackCode = (%q, %v), want empty", code, err)
	}
	canonical, _ := makeValidCodeFromBody(t, "0123456789ABCDEFGHJK")
	if err := store.SaveFeedbackCode(ctx, canonical); err != nil {
		t.Fatalf("SaveFeedbackCode: %v", err)
	}
	if code, err := store.LoadFeedbackCode(ctx); err != nil || code != canonical {
		t.Fatalf("LoadFeedbackCode = (%q, %v), want %q", code, err, canonical)
	}
	if err := store.DeleteFeedbackCode(ctx); err != nil {
		t.Fatalf("DeleteFeedbackCode: %v", err)
	}
	if code, err := store.LoadFeedbackCode(ctx); err != nil || code != "" {
		t.Fatalf("after Delete LoadFeedbackCode = (%q, %v), want empty", code, err)
	}
}

type fakeSettingKV struct {
	mu   sync.Mutex
	data map[string]string
}

func (f *fakeSettingKV) GetSetting(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.data[key]
	if !ok {
		return "", sql.ErrNoRows
	}
	return v, nil
}

func (f *fakeSettingKV) SetSetting(_ context.Context, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[key] = value
	return nil
}

func TestServiceBindStatusCacheSubmitUnbindAndOfflineDegradation(t *testing.T) {
	canonical, formatted := makeValidCodeFromBody(t, "23456789ABCDEFGHJKMN")

	var (
		verifyCalls atomic.Int32
		submitCalls atomic.Int32
		serverMode  atomic.Int32 // 0=ok, 1=503, 2=429, 3=401
		lastSubmit  struct {
			mu           sync.Mutex
			codeHeader   string
			clientHeader string
			query        string
			fields       map[string]string
			diagBytes    []byte
			diagCT       string
			imageBytes   [][]byte
			imageNames   []string
			imageCTs     []string
		}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// Code must NEVER be passed in URL query.
		if r.URL.RawQuery != "" {
			t.Errorf("unexpected URL query on %s: %q", r.URL.Path, r.URL.RawQuery)
		}
		gotCode := r.Header.Get(HeaderFeedbackCode)
		gotClient := r.Header.Get(HeaderClient)

		switch mode := serverMode.Load(); mode {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"code":    "MAINTENANCE",
				"message": "系统维护中，请稍后重试",
			})
			return
		case 2:
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            false,
				"code":          "RATE_LIMITED",
				"message":       "请求过于频繁，请稍后重试",
				"retryAfterSec": 45,
			})
			return
		case 3:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"code":    "INVALID_CODE",
				"message": "反馈码无效",
			})
			return
		}

		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			verifyCalls.Add(1)
			if gotCode != canonical {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "INVALID_CODE", "message": "反馈码无效"})
				return
			}
			if !strings.HasPrefix(gotClient, "v4.2.0 (") {
				t.Errorf("unexpected %s header: %q", HeaderClient, gotClient)
			}
			// Return 6 recent items (including one containing a code string) to test cap=5 & sanitization.
			recent := make([]map[string]any, 0, 6)
			for i := 1; i <= 6; i++ {
				recent = append(recent, map[string]any{
					"id":           fmt.Sprintf("fb_%d", i),
					"category":     "bug",
					"title":        fmt.Sprintf("Issue %d %s", i, formatted),
					"status":       "open",
					"createdAt":    "2026-12-10T10:00:00Z",
					"webDetailUrl": fmt.Sprintf("https://malpha.cc/feedback/fb_%d", i),
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"tier":      "supporter",
				"tierLabel": "赞助支持者",
				"level":     2,
				"quota": map[string]any{
					"dailyLimit":     5,
					"dailyUsed":      1,
					"dailyRemaining": 4,
					"maxImages":      3,
				},
				"stats": map[string]any{
					"totalSubmitted": 6,
					"resolvedCount":  2,
				},
				"badges": []map[string]any{
					{"id": "bug_hunter", "name": "Bug 猎手", "icon": "bug"},
				},
				"recent": recent,
			})

		case "/api/feedback/v1/submit":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			submitCalls.Add(1)
			if err := r.ParseMultipartForm(16 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "BAD_MULTIPART", "message": err.Error()})
				return
			}
			lastSubmit.mu.Lock()
			lastSubmit.codeHeader = gotCode
			lastSubmit.clientHeader = gotClient
			lastSubmit.query = r.URL.RawQuery
			lastSubmit.fields = map[string]string{}
			for k, vals := range r.MultipartForm.Value {
				if len(vals) > 0 {
					lastSubmit.fields[k] = vals[0]
				}
			}
			lastSubmit.diagBytes = nil
			lastSubmit.diagCT = ""
			if fhs := r.MultipartForm.File["diagnostics"]; len(fhs) > 0 {
				f, _ := fhs[0].Open()
				lastSubmit.diagBytes, _ = io.ReadAll(f)
				_ = f.Close()
				lastSubmit.diagCT = fhs[0].Header.Get("Content-Type")
			}
			lastSubmit.imageBytes = nil
			lastSubmit.imageNames = nil
			lastSubmit.imageCTs = nil
			for _, fh := range r.MultipartForm.File["images"] {
				f, _ := fh.Open()
				b, _ := io.ReadAll(f)
				_ = f.Close()
				lastSubmit.imageBytes = append(lastSubmit.imageBytes, b)
				lastSubmit.imageNames = append(lastSubmit.imageNames, fh.Filename)
				lastSubmit.imageCTs = append(lastSubmit.imageCTs, fh.Header.Get("Content-Type"))
			}
			lastSubmit.mu.Unlock()

			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":           true,
				"id":           "fb_new_999",
				"status":       "open",
				"webDetailUrl": "https://malpha.cc/feedback/fb_new_999",
			})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	store := NewMemoryStore()
	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		AppVersion: "v4.2.0",
		Store:      store,
		DiagnosticsExport: func(context.Context) string {
			return "# MangaAlpha Diagnostic Report\nerror url=https://user:pass@nas.local/a.cbz code=" + formatted + "\n"
		},
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})
	defer svc.Close()

	ctx := t.Context()

	// 1. Unbound Status returns {"bound":false,"portalUrl":"https://malpha.cc/feedback"} without calling remote.
	st, err := svc.Status(ctx)
	if err != nil {
		t.Fatalf("unbound Status: %v", err)
	}
	rawJSON, _ := json.Marshal(st)
	if string(rawJSON) != `{"bound":false,"portalUrl":"https://malpha.cc/feedback"}` {
		t.Fatalf("unbound Status JSON = %s, want {\"bound\":false,\"portalUrl\":\"https://malpha.cc/feedback\"}", rawJSON)
	}
	if verifyCalls.Load() != 0 {
		t.Fatalf("unbound Status unexpectedly called remote verify")
	}

	// 2. Bind rejects malformed code locally without network call.
	if _, err := svc.Bind(ctx, "MAFB-INVALID-CODE"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("expected ErrInvalidCode, got %v", err)
	}
	if verifyCalls.Load() != 0 {
		t.Fatalf("invalid local code unexpectedly called remote verify")
	}

	// 3. Bind fails when remote returns 401 (mapped to HTTP 422, never 401) and must NOT persist code.
	serverMode.Store(3)
	if _, err := svc.Bind(ctx, formatted); err == nil {
		t.Fatal("expected Bind error on remote 401")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || HTTPStatusFromError(err) != http.StatusUnprocessableEntity {
			t.Fatalf("expected 401 APIError mapped to HTTP 422, got %#v (http=%d)", err, HTTPStatusFromError(err))
		}
	}
	if saved, _ := store.LoadFeedbackCode(ctx); saved != "" {
		t.Fatalf("failed Bind unexpectedly persisted code")
	}

	// 4. Bind succeeds with lowercase/padded display code, stores canonical code, and leaks zero code in JSON.
	serverMode.Store(0)
	boundStatus, err := svc.Bind(ctx, "  "+strings.ToLower(formatted)+"  ")
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if !boundStatus.Bound || !boundStatus.IsOnline() || boundStatus.Tier != "supporter" || boundStatus.Quota == nil || boundStatus.Quota.DailyRemaining != 4 {
		t.Fatalf("unexpected bound status: %+v", boundStatus)
	}
	if len(boundStatus.Recent) != 5 {
		t.Fatalf("expected recent truncated to 5 items, got %d", len(boundStatus.Recent))
	}
	assertNoCodeInJSON(t, boundStatus, canonical, formatted)
	if saved, _ := store.LoadFeedbackCode(ctx); saved != canonical {
		t.Fatalf("persisted code = %q, want canonical %q", saved, canonical)
	}
	if verifyCalls.Load() != 1 {
		t.Fatalf("verifyCalls = %d, want 1", verifyCalls.Load())
	}

	// 5. Status within 15s returns cached result without remote hit.
	advance(10 * time.Second)
	cachedStatus, err := svc.Status(ctx)
	if err != nil || !cachedStatus.Cached || !cachedStatus.Bound || !cachedStatus.IsOnline() {
		t.Fatalf("expected cached status: %+v err=%v", cachedStatus, err)
	}
	assertNoCodeInJSON(t, cachedStatus, canonical, formatted)
	if verifyCalls.Load() != 1 {
		t.Fatalf("Status within 15s cache unexpectedly hit remote (calls=%d)", verifyCalls.Load())
	}

	// 6. After 15s TTL expires, offline/503 degrades cleanly to {bound:true, online:false, error:...} without error,
	// and negatively caches the degraded status for 60s.
	advance(6 * time.Second)
	serverMode.Store(1)
	degraded, err := svc.Status(ctx)
	if err != nil {
		t.Fatalf("degraded Status should not return error, got %v", err)
	}
	if !degraded.Bound || degraded.Online == nil || *degraded.Online || degraded.Error == "" || degraded.Cached {
		t.Fatalf("unexpected degraded status: %+v", degraded)
	}
	degradedJSON, _ := json.Marshal(degraded)
	if !strings.Contains(string(degradedJSON), `"online":false`) {
		t.Fatalf("degraded Status JSON missing explicit online:false: %s", degradedJSON)
	}
	assertNoCodeInJSON(t, degraded, canonical, formatted)

	// Immediate second Status hits 60s negative cache (Cached=true) even if server recovers.
	serverMode.Store(0)
	callsDuringNegCache := verifyCalls.Load()
	negCached, err := svc.Status(ctx)
	if err != nil || !negCached.Cached || !negCached.Bound || negCached.IsOnline() {
		t.Fatalf("expected cached negative status: %+v err=%v", negCached, err)
	}
	if verifyCalls.Load() != callsDuringNegCache {
		t.Fatalf("negative cache hit unexpectedly called remote (calls=%d want=%d)", verifyCalls.Load(), callsDuringNegCache)
	}

	// 7. Submit with EXIF-laden JPEG + tEXt-laden PNG + diagnostics succeeds, strips metadata, and invalidates status cache.
	// First force-refresh cache so we can prove Submit clears positive cache too.
	if st2, err := svc.StatusWithRefresh(ctx, true); err != nil || !st2.IsOnline() || st2.Cached {
		t.Fatalf("force-refresh Status: %+v %v", st2, err)
	}
	callsBeforeSubmit := verifyCalls.Load()

	var jpegBase bytes.Buffer
	if err := jpeg.Encode(&jpegBase, makeTestRGBA(16, 16), &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	dirtyJPEG := append(append([]byte(nil), jpegBase.Bytes()[:2]...), makeJPEGSegment(0xE1, []byte("Exif\x00\x00PHONE_GPS_PRIVATE"))...)
	dirtyJPEG = append(dirtyJPEG, jpegBase.Bytes()[2:]...)

	var pngBase bytes.Buffer
	if err := png.Encode(&pngBase, makeTestRGBA(12, 12)); err != nil {
		t.Fatal(err)
	}
	pngRaw := pngBase.Bytes()
	ihdrEnd := 8 + 12 + int(binary.BigEndian.Uint32(pngRaw[8:12]))
	var dirtyPNG bytes.Buffer
	dirtyPNG.Write(pngRaw[:ihdrEnd])
	dirtyPNG.Write(makePNGChunk("tEXt", []byte("Private\x00PNG_PRIVATE_TEXT")))
	dirtyPNG.Write(pngRaw[ihdrEnd:])

	submitRes, err := svc.Submit(ctx, SubmitInput{
		Category:           CategoryEink,
		Title:              "电纸书翻页闪烁异常",
		Description:        "在墨水屏设备上连续快速翻页十次后，画面出现轻微残影并伴随局部刷新延迟。",
		IncludeDiagnostics: true,
		Images: []RawImage{
			{Filename: "MyPrivateMangaScreenshot.jpg", Data: dirtyJPEG},
			{Filename: "/home/alice/secret.png", Data: dirtyPNG.Bytes()},
		},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if submitRes.ID != "fb_new_999" || submitRes.Status != "open" || submitRes.WebDetailURL != "https://malpha.cc/feedback/fb_new_999" {
		t.Fatalf("unexpected SubmitResult: %+v", submitRes)
	}
	assertNoCodeInJSON(t, submitRes, canonical, formatted)

	lastSubmit.mu.Lock()
	if lastSubmit.codeHeader != canonical {
		t.Fatalf("submit header code = %q, want canonical", lastSubmit.codeHeader)
	}
	wantClient := fmt.Sprintf("v4.2.0 (%s/%s)", runtime.GOOS, runtime.GOARCH)
	if lastSubmit.clientHeader != wantClient {
		t.Fatalf("submit client header = %q, want %q", lastSubmit.clientHeader, wantClient)
	}
	if lastSubmit.fields["category"] != "eink" || lastSubmit.fields["appVersion"] != "v4.2.0" ||
		lastSubmit.fields["os"] != runtime.GOOS || lastSubmit.fields["arch"] != runtime.GOARCH ||
		lastSubmit.fields["idempotencyKey"] == "" || lastSubmit.fields["includeDiagnostics"] != "true" {
		t.Fatalf("unexpected submit form fields: %+v", lastSubmit.fields)
	}
	if lastSubmit.diagCT != "application/gzip" || len(lastSubmit.diagBytes) == 0 {
		t.Fatalf("missing gzip diagnostics part: ct=%q len=%d", lastSubmit.diagCT, len(lastSubmit.diagBytes))
	}
	diagSum := sha256.Sum256(lastSubmit.diagBytes)
	if lastSubmit.fields["diagnosticsSha256"] != hex.EncodeToString(diagSum[:]) {
		t.Fatalf("diagnosticsSha256 mismatch")
	}
	zr, err := gzip.NewReader(bytes.NewReader(lastSubmit.diagBytes))
	if err != nil {
		t.Fatalf("gunzip uploaded diagnostics: %v", err)
	}
	diagPlainBytes, _ := io.ReadAll(zr)
	_ = zr.Close()
	diagPlain := string(diagPlainBytes)
	if strings.Contains(diagPlain, formatted) || strings.Contains(diagPlain, "user:pass") {
		t.Fatalf("uploaded diagnostics leaked secret:\n%s", diagPlain)
	}
	if len(lastSubmit.imageBytes) != 2 {
		t.Fatalf("expected 2 uploaded images, got %d", len(lastSubmit.imageBytes))
	}
	if lastSubmit.imageCTs[0] != "image/jpeg" || lastSubmit.imageCTs[1] != "image/png" {
		t.Fatalf("unexpected image Content-Types: %v", lastSubmit.imageCTs)
	}
	if lastSubmit.imageNames[0] != "image-1.jpg" || lastSubmit.imageNames[1] != "image-2.png" {
		t.Fatalf("expected sanitized synthetic filenames, got %v", lastSubmit.imageNames)
	}
	if bytes.Contains(lastSubmit.imageBytes[0], []byte("PHONE_GPS_PRIVATE")) ||
		bytes.Contains(lastSubmit.imageBytes[1], []byte("PNG_PRIVATE_TEXT")) {
		t.Fatalf("uploaded images still contained EXIF/tEXt metadata")
	}
	lastSubmit.mu.Unlock()

	// Submit cleared the 15s cache, so immediate Status MUST call GET /verify again!
	if _, err := svc.Status(ctx); err != nil {
		t.Fatalf("post-submit Status: %v", err)
	}
	if verifyCalls.Load() != callsBeforeSubmit+1 {
		t.Fatalf("expected Submit to invalidate status cache: verifyCalls=%d want=%d", verifyCalls.Load(), callsBeforeSubmit+1)
	}

	// 8. 429 rate-limit error preserves StatusCode and RetryAfterSec.
	serverMode.Store(2)
	_, err = svc.Submit(ctx, SubmitInput{
		Category:    CategoryPerf,
		Title:       "大书库加载耗时测试反馈",
		Description: "五十万册合集打开书架首页时存在短暂卡顿现象，希望排查索引命中情况。",
	})
	var rateErr *APIError
	if !errors.As(err, &rateErr) || rateErr.StatusCode != http.StatusTooManyRequests || rateErr.RetryAfterSec != 45 {
		t.Fatalf("expected 429 APIError with retryAfterSec=45, got %#v", err)
	}

	// 9. Unbind deletes local code and returns {bound:false} without remote call.
	callsBeforeUnbind := verifyCalls.Load()
	if err := svc.Unbind(ctx); err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	stAfterUnbind, err := svc.Status(ctx)
	if err != nil || stAfterUnbind.Bound {
		t.Fatalf("Status after Unbind = (%+v, %v), want unbound", stAfterUnbind, err)
	}
	if verifyCalls.Load() != callsBeforeUnbind {
		t.Fatalf("Unbind + Status unexpectedly called remote")
	}
	if submitCalls.Load() != 1 {
		t.Fatalf("unexpected submitCalls = %d, want 1", submitCalls.Load())
	}
}

func TestSubmitValidationRejectsBadInputBeforeNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	canonical, formatted := makeValidCodeFromBody(t, "ABCDEFGHJKMNPQRSTVWX")
	store := NewMemoryStore()
	_ = store.SaveFeedbackCode(t.Context(), canonical)

	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		Store:      store,
	})
	defer svc.Close()

	var validPNG bytes.Buffer
	_ = png.Encode(&validPNG, makeTestRGBA(4, 4))

	cases := []struct {
		name    string
		input   SubmitInput
		wantErr error
	}{
		{
			name:    "invalid category",
			input:   SubmitInput{Category: "feature", Title: "标题", Description: "这是一段超过十个字的正常反馈内容描述测试"},
			wantErr: ErrValidation,
		},
		{
			name:    "title too long",
			input:   SubmitInput{Category: CategoryBug, Title: strings.Repeat("标", 201), Description: "这是一段超过十个字的正常反馈内容描述测试"},
			wantErr: ErrValidation,
		},
		{
			name:    "empty description",
			input:   SubmitInput{Category: CategoryBug, Title: "", Description: "   "},
			wantErr: ErrValidation,
		},
		{
			name:    "description too short",
			input:   SubmitInput{Category: CategoryBug, Title: "标题", Description: "   不够十个字   "},
			wantErr: ErrValidation,
		},
		{
			name:    "description too long",
			input:   SubmitInput{Category: CategoryBug, Title: "标题", Description: strings.Repeat("测", 4001)},
			wantErr: ErrValidation,
		},
		{
			name:    "description leaks MAFB-",
			input:   SubmitInput{Category: CategoryBug, Title: "标题", Description: "我的反馈码是 " + formatted + " 请帮忙看看怎么回事"},
			wantErr: ErrValidation,
		},
		{
			name:    "description leaks lowercase mafb-",
			input:   SubmitInput{Category: CategoryBug, Title: "标题", Description: "贴一个码 mafb-123456-abcdef-123456 看看拦截吗"},
			wantErr: ErrValidation,
		},
		{
			name:    "description leaks canonical bound code",
			input:   SubmitInput{Category: CategoryBug, Title: "标题", Description: "贴一个无连字符规范码 " + canonical + " 看看拦截吗"},
			wantErr: ErrValidation,
		},
		{
			name:    "title leaks MAFB-",
			input:   SubmitInput{Category: CategoryBug, Title: "问题 " + formatted, Description: "这是一段超过十五个字的正常反馈内容描述测试"},
			wantErr: ErrValidation,
		},
		{
			name: "more than 3 images",
			input: SubmitInput{
				Category:    CategoryOther,
				Title:       "四张图片测试",
				Description: "这是一段超过十五个字的正常反馈内容描述测试",
				Images: []RawImage{
					{Data: validPNG.Bytes()},
					{Data: validPNG.Bytes()},
					{Data: validPNG.Bytes()},
					{Data: validPNG.Bytes()},
				},
			},
			wantErr: ErrImageInvalid,
		},
		{
			name: "svg image rejected",
			input: SubmitInput{
				Category:    CategoryMetadata,
				Title:       "SVG 拦截测试",
				Description: "这是一段超过十五个字的正常反馈内容描述测试",
				Images:      []RawImage{{Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)}},
			},
			wantErr: ErrImageInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Submit(t.Context(), tc.input); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Submit(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("validation failures should never hit remote server, hits=%d", hits.Load())
	}

	// Unbound Submit returns ErrNotBound (mapped to HTTP 409) before hitting network.
	_ = svc.Unbind(t.Context())
	if _, err := svc.Submit(t.Context(), SubmitInput{
		Category:    CategoryBug,
		Title:       "未绑定测试",
		Description: "这是一段超过十五个字的正常反馈内容描述测试",
	}); !errors.Is(err, ErrNotBound) {
		t.Fatalf("unbound Submit err = %v, want ErrNotBound", err)
	} else if HTTPStatusFromError(err) != http.StatusConflict {
		t.Fatalf("HTTPStatusFromError(ErrNotBound) = %d, want 409", HTTPStatusFromError(err))
	}
	if hits.Load() != 0 {
		t.Fatalf("unbound Submit unexpectedly hit remote server")
	}
}

func TestServiceOfflineNetworkErrorAndNestedEnvelope(t *testing.T) {
	canonical, _ := makeValidCodeFromBody(t, "0123456789MNPQRSTVWX")
	store := NewMemoryStore()
	_ = store.SaveFeedbackCode(t.Context(), canonical)

	// Start and immediately close a test server to trigger a deterministic connection-refused transport error.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedClient := closedSrv.Client()
	closedSrv.Close()

	offlineSvc := NewService(Options{
		Endpoint:   closedURL + "/api/feedback/v1",
		HTTPClient: closedClient,
		Store:      store,
	})
	defer offlineSvc.Close()

	degraded, err := offlineSvc.Status(t.Context())
	if err != nil {
		t.Fatalf("offline Status must degrade without error, got %v", err)
	}
	if !degraded.Bound || degraded.Online == nil || *degraded.Online || degraded.Error == "" {
		t.Fatalf("unexpected offline degraded status: %+v", degraded)
	}

	// Verify nested {ok:true, data:{...}} envelope and 403 error mapping.
	var returnForbidden atomic.Bool
	nestedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if returnForbidden.Load() {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"code":    "CODE_REVOKED",
				"message": "code revoked",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]any{
				"tier": map[string]any{"code": "gold", "label": "黄金贡献者", "level": 3},
				"recentSubmissions": []map[string]any{
					{"id": "fb_nested_1", "title": "Nested test", "status": "resolved"},
				},
			},
		})
	}))
	defer nestedSrv.Close()

	nestedSvc := NewService(Options{
		Endpoint:   nestedSrv.URL + "/api/feedback/v1",
		HTTPClient: nestedSrv.Client(),
		Store:      store,
	})
	defer nestedSvc.Close()

	st, err := nestedSvc.Status(t.Context())
	if err != nil || !st.IsOnline() || st.Tier != "gold" || st.TierLabel != "黄金贡献者" || st.Level != 3 || len(st.Recent) != 1 {
		t.Fatalf("nested envelope Status failed: %+v err=%v", st, err)
	}

	returnForbidden.Store(true)
	_, err = nestedSvc.Submit(t.Context(), SubmitInput{
		Category:    CategoryBug,
		Title:       "权限测试",
		Description: "这是一段超过十五个字的正常反馈内容描述测试",
	})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden || HTTPStatusFromError(err) != http.StatusUnprocessableEntity {
		t.Fatalf("expected 403 APIError mapped to HTTP 422, got %#v (http=%d)", err, HTTPStatusFromError(err))
	}
	if !containsNonASCII(apiErr.Message) {
		t.Fatalf("expected Chinese user-facing error message for English Worker message, got %q", apiErr.Message)
	}
}

func TestSubmitAllowsOptionalEmptyTitleWithTenRuneDescription(t *testing.T) {
	canonical, _ := makeValidCodeFromBody(t, "0123456789ABCDEFGHJK")
	store := NewMemoryStore()
	_ = store.SaveFeedbackCode(t.Context(), canonical)

	var (
		mu       sync.Mutex
		gotTitle string
		gotDesc  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		gotTitle = r.FormValue("title")
		gotDesc = r.FormValue("description")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":           true,
			"id":           "fb_notitle_1",
			"status":       "pending",
			"webDetailUrl": "https://malpha.cc/feedback#fb_notitle_1",
		})
	}))
	defer srv.Close()

	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		Store:      store,
	})
	defer svc.Close()

	res, err := svc.Submit(t.Context(), SubmitInput{
		Category:    CategoryBug,
		Title:       "   ",
		Description: "刚好十个字的描述内容",
	})
	if err != nil {
		t.Fatalf("Submit with empty title and 10-rune description failed: %v", err)
	}
	if res.ID != "fb_notitle_1" || res.Status != "pending" {
		t.Fatalf("unexpected SubmitResult: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotTitle != "" || gotDesc != "刚好十个字的描述内容" {
		t.Fatalf("unexpected form fields: title=%q desc=%q", gotTitle, gotDesc)
	}
}

func TestParseVerifyStatusRealWorkerContract(t *testing.T) {
	canonical, formatted := makeValidCodeFromBody(t, "56789ABCDEFGHJKMNPQR")
	store := NewMemoryStore()
	_ = store.SaveFeedbackCode(t.Context(), canonical)

	var probationMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if probationMode.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             true,
				"githubLogin":    "newcomer",
				"codeTail":       "WXYZ",
				"tier":           "probation",
				"submittedCount": 0,
				"adoptedCount":   0,
				"activePending":  0,
				"canSubmitNow":   false,
				"blockReason":    "请等待冷却结束",
				"imagesDisabled": true,
				"recentSubmissions": []map[string]any{
					{"id": "fb_1", "category": "bug", "shortExcerpt": "一条待处理", "status": "pending"},
					{"id": "fb_2", "category": "eink", "shortExcerpt": "一条排查中", "status": "triaging"},
					{"id": "fb_3", "category": "metadata", "shortExcerpt": "一条已采纳", "status": "adopted"},
					{"id": "fb_4", "category": "perf", "shortExcerpt": "一条已解决", "status": "resolved"},
					{"id": "fb_5", "category": "other", "shortExcerpt": "一条未采纳", "status": "rejected"},
				},
			})
			return
		}
		// Exact production Cloudflare Worker GET /verify contract.
		_, _ = io.WriteString(w, `{
			"ok": true,
			"githubLogin": "xJogger",
			"githubAvatarUrl": "https://avatars.githubusercontent.com/u/1",
			"codeTail": "ABCD",
			"tier": "regular",
			"submittedCount": 2,
			"adoptedCount": 1,
			"activePending": 0,
			"canSubmitNow": true,
			"blockReason": "",
			"imagesDisabled": false,
			"limits": {
				"maxPending": 5,
				"maxPerDay": 5,
				"maxPerHour": 3,
				"maxImages": 3,
				"maxImageBytes": 3145728,
				"minDescChars": 10,
				"maxDescChars": 4000
			},
			"featuredBadges": [
				{
					"slug": "maintainer",
					"nameZh": "Maintainer",
					"nameEn": "Maintainer",
					"descriptionZh": "MangaAlpha 核心维护者",
					"tier": 4,
					"iconKey": "maintainer",
					"awardedAt": "2026-12-10T10:18:00Z",
					"isFeatured": true
				}
			],
			"recentSubmissions": [
				{
					"id": "fb_xxx",
					"category": "bug",
					"shortExcerpt": "问题描述摘要…",
					"status": "spam",
					"maintainerReply": "维护者回复内容",
					"githubIssueUrl": "https://github.com/xJogger/MangaAlpha/issues/42",
					"webDetailUrl": "https://malpha.cc/feedback#fb_xxx",
					"createdAt": "2026-12-10T10:20:00Z"
				}
			]
		}`)
	}))
	defer srv.Close()

	svc := NewService(Options{
		Endpoint:       srv.URL + "/api/feedback/v1",
		HTTPClient:     srv.Client(),
		Store:          store,
		StatusCacheTTL: time.Minute,
	})
	defer svc.Close()

	st, err := svc.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	assertNoCodeInJSON(t, st, canonical, formatted)
	if !st.Bound || !st.IsOnline() {
		t.Fatalf("expected bound & online status: %+v", st)
	}
	if st.GitHubLogin != "xJogger" || st.Nickname != "xJogger" || st.CodeTail != "ABCD" {
		t.Fatalf("identity fields mismatch: %+v", st)
	}
	if st.Tier != "regular" || st.TierLabel != "正式用户" {
		t.Fatalf("tier mapping mismatch: tier=%q label=%q", st.Tier, st.TierLabel)
	}
	if st.PortalURL != DefaultPortalURL {
		t.Fatalf("PortalURL = %q, want %q", st.PortalURL, DefaultPortalURL)
	}
	if st.CanSubmitNow == nil || !*st.CanSubmitNow || st.ImagesDisabled {
		t.Fatalf("canSubmitNow/imagesDisabled mismatch: %+v", st)
	}
	if st.Stats == nil || st.Stats.TotalSubmitted != 2 || st.Stats.AcceptedCount != 1 || st.Stats.OpenCount != 0 {
		t.Fatalf("stats mismatch: %+v", st.Stats)
	}
	if st.Limits == nil || st.Limits.MaxPending != 5 || st.Limits.MaxPerDay != 5 || st.Limits.MaxPerHour != 3 ||
		st.Limits.MaxImages != 3 || st.Limits.MaxImageBytes != 3145728 || st.Limits.MinDescChars != 10 || st.Limits.MaxDescChars != 4000 {
		t.Fatalf("limits mismatch: %+v", st.Limits)
	}
	if st.Quota == nil || st.Quota.DailyLimit != 5 || st.Quota.MaxImages != 3 {
		t.Fatalf("compat quota mismatch: %+v", st.Quota)
	}
	if len(st.Badges) != 1 {
		t.Fatalf("expected 1 badge, got %+v", st.Badges)
	}
	b := st.Badges[0]
	if b.Code != "maintainer" || b.Name != "Maintainer" || b.Label != "Maintainer" ||
		b.Description != "MangaAlpha 核心维护者" || b.Icon != "maintainer" ||
		b.EarnedAt != "2026-12-10T10:18:00Z" || b.Tier != 4 || !b.IsFeatured {
		t.Fatalf("badge mapping mismatch: %+v", b)
	}
	if len(st.Recent) != 1 {
		t.Fatalf("expected 1 recent item, got %+v", st.Recent)
	}
	r0 := st.Recent[0]
	if r0.ID != "fb_xxx" || r0.Title != "问题描述摘要…" || r0.Status != "spam" || r0.StatusLabel != "已拦截" ||
		r0.MaintainerReply != "维护者回复内容" || r0.GitHubIssueURL != "https://github.com/xJogger/MangaAlpha/issues/42" ||
		r0.WebDetailURL != "https://malpha.cc/feedback#fb_xxx" {
		t.Fatalf("recent item mapping mismatch: %+v", r0)
	}

	// Verify probation tier + false canSubmitNow + remaining 5 default Chinese status labels.
	svc.invalidateStatusCache()
	probationMode.Store(true)
	st2, err := svc.Status(t.Context())
	if err != nil {
		t.Fatalf("probation Status: %v", err)
	}
	if st2.Tier != "probation" || st2.TierLabel != "新手观察期" {
		t.Fatalf("probation tier mismatch: %q / %q", st2.Tier, st2.TierLabel)
	}
	if st2.CanSubmitNow == nil || *st2.CanSubmitNow || st2.BlockReason != "请等待冷却结束" || !st2.ImagesDisabled {
		t.Fatalf("probation flags mismatch: %+v", st2)
	}
	wantLabels := []string{"待处理", "排查中", "已采纳", "已解决", "未采纳"}
	if len(st2.Recent) != len(wantLabels) {
		t.Fatalf("recent len=%d, want %d", len(st2.Recent), len(wantLabels))
	}
	for i, want := range wantLabels {
		if st2.Recent[i].StatusLabel != want {
			t.Fatalf("recent[%d] (%s) StatusLabel=%q, want %q", i, st2.Recent[i].Status, st2.Recent[i].StatusLabel, want)
		}
	}
}

func TestStatusShortTimeoutNegativeCacheForceRefreshSingleflightAndInvalidation(t *testing.T) {
	canonical, formatted := makeValidCodeFromBody(t, "3456789ABCDEFGHJKMNP")
	store := NewMemoryStore()
	_ = store.SaveFeedbackCode(t.Context(), canonical)

	var (
		verifyHits atomic.Int32
		delayMs    atomic.Int64
		gateMu     sync.Mutex
		inFlightCh chan struct{}
		releaseCh  chan struct{}
	)
	delayMs.Store(350) // exceeds short StatusTimeout=60ms

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			verifyHits.Add(1)
			gateMu.Lock()
			inCh := inFlightCh
			relCh := releaseCh
			gateMu.Unlock()
			if inCh != nil {
				select {
				case inCh <- struct{}{}:
				default:
				}
			}
			if relCh != nil {
				select {
				case <-relCh:
				case <-r.Context().Done():
					return
				}
			}
			if d := time.Duration(delayMs.Load()) * time.Millisecond; d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"githubLogin": "fastuser",
				"tier":        "regular",
			})
		case "/api/feedback/v1/submit":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"id":     "fb_clear_neg",
				"status": "pending",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	svc := NewService(Options{
		Endpoint:      srv.URL + "/api/feedback/v1",
		HTTPClient:    srv.Client(),
		Store:         store,
		StatusTimeout: 60 * time.Millisecond,
		Timeout:       10 * time.Second,
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})
	defer svc.Close()

	ctx := t.Context()

	// 1. Slow network degrades via short StatusTimeout (60ms), never waiting for 10s/30s Timeout.
	start := time.Now()
	st, err := svc.Status(ctx)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("slow Status returned err: %v", err)
	}
	if !st.Bound || st.IsOnline() || st.Cached || st.ErrorCode != "TIMEOUT" {
		t.Fatalf("expected TIMEOUT degraded status, got %+v", st)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("Status took %v, expected short StatusTimeout degradation", elapsed)
	}
	if verifyHits.Load() != 1 {
		t.Fatalf("verifyHits = %d, want 1", verifyHits.Load())
	}

	// 2. Negative cache holds for 60s and returns Cached=true without hitting remote.
	delayMs.Store(0)
	advance(59 * time.Second)
	cachedNeg, err := svc.Status(ctx)
	if err != nil || !cachedNeg.Cached || cachedNeg.IsOnline() || cachedNeg.ErrorCode != "TIMEOUT" {
		t.Fatalf("expected 60s negative cache hit at +59s, got %+v err=%v", cachedNeg, err)
	}
	if verifyHits.Load() != 1 {
		t.Fatalf("negative cache unexpectedly hit remote: verifyHits=%d", verifyHits.Load())
	}

	// 3. forceRefresh=true bypasses negative cache immediately and recovers to online.
	refreshed, err := svc.StatusWithRefresh(ctx, true)
	if err != nil || !refreshed.IsOnline() || refreshed.Cached || refreshed.GitHubLogin != "fastuser" {
		t.Fatalf("StatusWithRefresh(true) failed to bypass negative cache: %+v err=%v", refreshed, err)
	}
	if verifyHits.Load() != 2 {
		t.Fatalf("verifyHits after forceRefresh = %d, want 2", verifyHits.Load())
	}

	// 4. Negative cache expires naturally after 60s.
	delayMs.Store(350)
	if _, err := svc.StatusWithRefresh(ctx, true); err != nil {
		t.Fatal(err)
	}
	delayMs.Store(0)
	advance(61 * time.Second)
	recovered, err := svc.Status(ctx)
	if err != nil || !recovered.IsOnline() || recovered.Cached {
		t.Fatalf("expected recovery after 60s negative cache expiry, got %+v err=%v", recovered, err)
	}

	// 5. Submit invalidates negative cache immediately.
	delayMs.Store(350)
	if neg2, err := svc.StatusWithRefresh(ctx, true); err != nil || neg2.IsOnline() {
		t.Fatalf("seed negative cache failed: %+v %v", neg2, err)
	}
	delayMs.Store(0)
	if _, err := svc.Submit(ctx, SubmitInput{
		Category:    CategoryBug,
		Description: "提交反馈后应当立即清除状态负缓存并允许下次状态查询重验。",
	}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	afterSubmit, err := svc.Status(ctx)
	if err != nil || !afterSubmit.IsOnline() || afterSubmit.Cached {
		t.Fatalf("expected Submit to invalidate negative cache, got %+v err=%v", afterSubmit, err)
	}

	// 6. Bind invalidates negative cache immediately.
	delayMs.Store(350)
	if neg3, err := svc.StatusWithRefresh(ctx, true); err != nil || neg3.IsOnline() {
		t.Fatalf("seed negative cache before Bind failed: %+v %v", neg3, err)
	}
	delayMs.Store(0)
	if boundSt, err := svc.Bind(ctx, formatted); err != nil || !boundSt.IsOnline() {
		t.Fatalf("Bind: %+v %v", boundSt, err)
	}
	afterBind, err := svc.Status(ctx)
	if err != nil || !afterBind.IsOnline() || !afterBind.Cached {
		t.Fatalf("expected fresh cached online status after Bind, got %+v err=%v", afterBind, err)
	}

	// 7. Concurrent Status calls deduplicate via singleflight (only 1 remote /verify hit).
	svc.invalidateStatusCache()
	hitsBeforeSF := verifyHits.Load()
	inCh := make(chan struct{}, 1)
	relCh := make(chan struct{})
	gateMu.Lock()
	inFlightCh = inCh
	releaseCh = relCh
	gateMu.Unlock()

	const workers = 8
	var wg sync.WaitGroup
	results := make([]Status, workers)
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = svc.Status(ctx)
		}(i)
	}

	select {
	case <-inCh:
	case <-time.After(2 * time.Second):
		close(relCh)
		t.Fatal("timed out waiting for singleflight verify to reach server")
	}
	// Give sibling goroutines time to join the singleflight group.
	time.Sleep(20 * time.Millisecond)
	close(relCh)
	wg.Wait()

	gateMu.Lock()
	inFlightCh = nil
	releaseCh = nil
	gateMu.Unlock()

	if got := verifyHits.Load() - hitsBeforeSF; got != 1 {
		t.Fatalf("concurrent Status calls triggered %d remote /verify hits, want 1", got)
	}
	for i := range workers {
		if errs[i] != nil || !results[i].IsOnline() || results[i].GitHubLogin != "fastuser" {
			t.Fatalf("worker %d unexpected result: %+v err=%v", i, results[i], errs[i])
		}
	}

	// 8. Unbind invalidates cache immediately.
	if err := svc.Unbind(ctx); err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	if stUnbound, err := svc.Status(ctx); err != nil || stUnbound.Bound {
		t.Fatalf("expected unbound after Unbind, got %+v err=%v", stUnbound, err)
	}
}

func TestSubmitBlocksAllMAFBFormats(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"id":     "fb_ok_1",
			"status": "pending",
		})
	}))
	defer srv.Close()

	boundCanonical, _ := makeValidCodeFromBody(t, "ABCDEFGHJKMNPQRSTVWX")
	otherCanonical, otherFormatted := makeValidCodeFromBody(t, "0123456789ABCDEFGHJK")
	otherSpaced := strings.ReplaceAll(otherFormatted, "-", " ")
	otherUnderscored := strings.ReplaceAll(otherFormatted, "-", "_")
	otherDotted := strings.ReplaceAll(otherFormatted, "-", ".")
	otherTabNewline := otherCanonical[0:4] + " " + otherCanonical[4:10] + "\t" + otherCanonical[10:16] + "\n" + otherCanonical[16:22] + " " + otherCanonical[22:28]

	store := NewMemoryStore()
	if err := store.SaveFeedbackCode(t.Context(), boundCanonical); err != nil {
		t.Fatal(err)
	}

	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		Store:      store,
	})
	defer svc.Close()

	blockedCases := []struct {
		name  string
		title string
		desc  string
	}{
		{
			name:  "unbound compact 28-char code in description",
			title: "问题反馈",
			desc:  "之前绑定的旧码是 " + otherCanonical + " 换新码后依然报异常",
		},
		{
			name:  "unbound lowercase compact 28-char code in description",
			title: "问题反馈",
			desc:  "朋友分享的旧码 " + strings.ToLower(otherCanonical) + " 帮看下状态",
		},
		{
			name:  "unbound space-separated code in description",
			title: "问题反馈",
			desc:  "用空格粘贴旧码 " + otherSpaced + " 看能否触发拦截",
		},
		{
			name:  "unbound underscore-separated code in description",
			title: "问题反馈",
			desc:  "用下划线粘贴旧码 " + otherUnderscored + " 看能否触发拦截",
		},
		{
			name:  "unbound lowercase underscore-separated code in description",
			title: "问题反馈",
			desc:  "小写下划线旧码 mafb_abcdef_abcdef_abcdef_abcdef 看能否触发拦截",
		},
		{
			name:  "unbound dot-separated code in description",
			title: "问题反馈",
			desc:  "用点号粘贴旧码 " + otherDotted + " 看能否触发拦截",
		},
		{
			name:  "unbound lowercase dot-separated code in description",
			title: "问题反馈",
			desc:  "小写点号旧码 mafb.abcdef.abcdef.abcdef.abcdef 看能否触发拦截",
		},
		{
			name:  "unbound mixed compact hyphenated code in description",
			title: "问题反馈",
			desc:  "混合格式旧码 MAFBABCDEF-ABCDEF-ABCDEF-ABCDEF 看能否触发拦截",
		},
		{
			name:  "unbound lowercase tab/newline-separated code in description",
			title: "问题反馈",
			desc:  "带换行的旧码 " + strings.ToLower(otherTabNewline) + " 请排查一下",
		},
		{
			name:  "unbound underscore-wrapped compact code in description",
			title: "问题反馈",
			desc:  "日志片段 err_" + otherCanonical + "_log 需要脱敏拦截",
		},
		{
			name:  "unbound compact code in title",
			title: "旧码 " + otherCanonical + " 异常",
			desc:  "这是一段超过十个字的正常反馈描述正文内容测试",
		},
		{
			name:  "unbound space-separated code in title",
			title: "旧码 " + otherSpaced + " 异常",
			desc:  "这是一段超过十个字的正常反馈描述正文内容测试",
		},
		{
			name:  "unbound underscore-separated code in title",
			title: "旧码 MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF 异常",
			desc:  "这是一段超过十个字的正常反馈描述正文内容测试",
		},
		{
			name:  "unbound dot-separated code in title",
			title: "旧码 MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF 异常",
			desc:  "这是一段超过十个字的正常反馈描述正文内容测试",
		},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Submit(t.Context(), SubmitInput{
				Category:    CategoryBug,
				Title:       tc.title,
				Description: tc.desc,
			}); !errors.Is(err, ErrValidation) {
				t.Fatalf("Submit(%s) err = %v, want ErrValidation", tc.name, err)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked MAFB leaks unexpectedly hit remote server: hits=%d", hits.Load())
	}

	// Normal feedback mentioning the word MAFB or ordinary identifiers without a code must still be allowed.
	res, err := svc.Submit(t.Context(), SubmitInput{
		Category:    CategoryOther,
		Title:       "关于 MAFB_HANDLER_123 与 pkg.mafb.service.v1 的建议",
		Description: "希望在设置页说明 MAFB 码的获取步骤，日志里提到 MAFB_HANDLER_123 与 pkg.mafb.service.v1 属于正常文本。",
	})
	if err != nil || res.ID != "fb_ok_1" || hits.Load() != 1 {
		t.Fatalf("normal feedback mentioning MAFB failed: res=%+v err=%v hits=%d", res, err, hits.Load())
	}
}

func TestFeedbackCheckRedirectMultiHopNoHeaderReattachment(t *testing.T) {
	t.Parallel()

	canonical, _ := makeValidCodeFromBody(t, "23456789ABCDEFGHJKMN")
	sensitiveHeaders := []string{
		HeaderFeedbackCode,
		"Authorization",
		"Cookie",
		"X-API-Key",
		"Proxy-Authorization",
		"X-MA-Mount-Chain",
	}

	var mu sync.Mutex
	seen := make(map[string]http.Header)

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["B:"+r.URL.Path] = r.Header.Clone()
		mu.Unlock()
		switch r.URL.Path {
		case "/1":
			http.Redirect(w, r, "/2", http.StatusFound)
		case "/2":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"tier":"free","quota":{"dailyLimit":3,"dailyUsed":0,"dailyRemaining":3,"maxImages":2}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvB.Close()

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["A:"+r.URL.Path] = r.Header.Clone()
		mu.Unlock()
		http.Redirect(w, r, srvB.URL+"/1", http.StatusFound)
	}))
	defer srvA.Close()

	client := netguard.NewSafeHTTPClientWithOptions("", 5*time.Second, netguard.WithAllowLoopbackForTest(true))
	defer client.CloseIdleConnections()
	client.CheckRedirect = feedbackCheckRedirect(client.CheckRedirect)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srvA.URL+"/api/feedback/v1/verify", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(HeaderFeedbackCode, canonical)
	req.Header.Set("Authorization", "Bearer fb-secret")
	req.Header.Set("Cookie", "session=fb-cookie")
	req.Header.Set("X-API-Key", "fb-api-key")
	req.Header.Set("Proxy-Authorization", "Basic ZmI6c2VjcmV0")
	req.Header.Set("X-MA-Mount-Chain", "hop-a")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("multi-hop redirect failed: %v", err)
	}
	_ = resp.Body.Close()

	for _, hop := range []string{"B:/1", "B:/2"} {
		mu.Lock()
		hdr := seen[hop]
		mu.Unlock()
		if hdr == nil {
			t.Fatalf("missing recorded hop %s", hop)
		}
		for _, name := range sensitiveHeaders {
			if got := hdr.Get(name); got != "" {
				t.Errorf("hop %s leaked header %s=%q", hop, name, got)
			}
		}
	}
}
