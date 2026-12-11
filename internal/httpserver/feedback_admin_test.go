package httpserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/feedback"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

func makeDirtyFeedbackPNG(t *testing.T, marker string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var base bytes.Buffer
	if err := png.Encode(&base, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	raw := base.Bytes()
	ihdrEnd := 8 + 12 + int(binary.BigEndian.Uint32(raw[8:12]))

	chunkData := []byte("Comment\x00" + marker)
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(chunkData)))
	chunk.WriteString("tEXt")
	chunk.Write(chunkData)
	crc := crc32.ChecksumIEEE(append([]byte("tEXt"), chunkData...))
	_ = binary.Write(&chunk, binary.BigEndian, crc)

	var out bytes.Buffer
	out.Write(raw[:ihdrEnd])
	out.Write(chunk.Bytes())
	out.Write(raw[ihdrEnd:])
	return out.Bytes()
}

type feedbackMultipartFile struct {
	fieldName string
	fileName  string
	data      []byte
}

func buildFeedbackMultipartRequest(t *testing.T, fields map[string]string, files []feedbackMultipartFile) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	for _, f := range files {
		part, err := mw.CreateFormFile(f.fieldName, f.fileName)
		if err != nil {
			t.Fatalf("CreateFormFile(%s): %v", f.fieldName, err)
		}
		if len(f.data) > 0 {
			if _, err := part.Write(f.data); err != nil {
				t.Fatalf("part.Write: %v", err)
			}
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("mw.Close: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

func TestFeedbackAdminEndpointsLifecycleSecurityAndConcurrency(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "reader",
		Password: v33TestPassword,
	}); err != nil {
		t.Fatal(err)
	}

	validDisplayCode, err := feedback.GenerateCode()
	if err != nil {
		t.Fatalf("GenerateCode: %v", err)
	}
	validCanonical, err := feedback.NormalizeCode(validDisplayCode)
	if err != nil {
		t.Fatalf("NormalizeCode: %v", err)
	}

	var (
		workerMode   atomic.Int32 // 0=ok, 1=401, 2=503, 3=429, 4=403
		verifyHits   atomic.Int32
		submitGate   chan struct{}
		submitReady  chan struct{}
		submitGateMu sync.Mutex

		lastUpload struct {
			mu        sync.Mutex
			fields    map[string]string
			diagGzip  []byte
			imageData [][]byte
		}
	)

	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch workerMode.Load() {
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"code":    "INVALID_CODE",
				"message": "反馈码无效",
			})
			return
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"code":    "MAINTENANCE",
				"message": "服务维护中",
			})
			return
		case 3:
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            false,
				"code":          "RATE_LIMITED",
				"message":       "提交过于频繁",
				"retryAfterSec": 30,
			})
			return
		case 4:
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"code":    "CODE_REVOKED",
				"message": "反馈码已被禁用",
			})
			return
		}

		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			verifyHits.Add(1)
			if r.Header.Get(feedback.HeaderFeedbackCode) != validCanonical {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "INVALID_CODE", "message": "反馈码无效"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             true,
				"githubLogin":    "testuser",
				"codeTail":       validCanonical[len(validCanonical)-4:],
				"tier":           "regular",
				"submittedCount": 1,
				"adoptedCount":   1,
				"activePending":  0,
				"canSubmitNow":   true,
				"limits": map[string]any{
					"maxPending":    5,
					"maxPerDay":     5,
					"maxPerHour":    3,
					"maxImages":     3,
					"maxImageBytes": 3145728,
					"minDescChars":  10,
					"maxDescChars":  4000,
				},
			})

		case "/api/feedback/v1/submit":
			submitGateMu.Lock()
			ready := submitReady
			gate := submitGate
			submitGateMu.Unlock()
			if ready != nil {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
			if gate != nil {
				<-gate
			}

			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fields := map[string]string{}
			var diagBytes []byte
			var imgs [][]byte
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(part)
				_ = part.Close()
				switch part.FormName() {
				case "diagnostics":
					diagBytes = b
				case "images":
					imgs = append(imgs, b)
				default:
					fields[part.FormName()] = string(b)
				}
			}
			lastUpload.mu.Lock()
			lastUpload.fields = fields
			lastUpload.diagGzip = diagBytes
			lastUpload.imageData = imgs
			lastUpload.mu.Unlock()

			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":           true,
				"id":           "fb_submit_101",
				"status":       "pending",
				"webDetailUrl": "https://malpha.cc/feedback#fb_submit_101",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(worker.Close)

	rec, err := diagnostics.New(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	rec.Record(diagnostics.Event{
		Level:     diagnostics.LevelWarn,
		Component: "test",
		Stage:     "feedback",
		Action:    "sample",
		Detail:    "sample detail with secret https://u:p@example.internal/a.cbz code=" + validDisplayCode,
	})

	fbSvc := feedback.NewService(feedback.Options{
		Endpoint:       worker.URL + "/api/feedback/v1",
		HTTPClient:     worker.Client(),
		Store:          feedback.NewSettingStore(store),
		AppVersion:     "v4.2.0",
		StatusCacheTTL: 5 * time.Millisecond,
		DiagnosticsExport: func(context.Context) string {
			return rec.ExportText(100)
		},
	})
	t.Cleanup(fbSvc.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(store, oneonefive.New(store, logger), nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: dir}, logger).
		WithDiagnostics(rec)
	handler := srv.Handler()

	doReq := func(user, method, target string, body io.Reader, contentType string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://bookshelf.local"+target, body)
		if user != "" {
			req.SetBasicAuth(user, v33TestPassword)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://bookshelf.local")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	assertNoCodeLeaked := func(body string) {
		t.Helper()
		for _, needle := range []string{validDisplayCode, validCanonical, strings.ToLower(validDisplayCode), validCanonical[4:24], "MAFB-"} {
			if strings.Contains(body, needle) {
				t.Fatalf("response leaked feedback code fragment %q in %s", needle, body)
			}
		}
	}

	// 0. Before WithFeedback is wired, admin receives 503 FEEDBACK_UNAVAILABLE.
	unavailRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status", nil, "")
	if unavailRec.Code != http.StatusServiceUnavailable || !strings.Contains(unavailRec.Body.String(), "FEEDBACK_UNAVAILABLE") {
		t.Fatalf("expected 503 FEEDBACK_UNAVAILABLE, got %d %s", unavailRec.Code, unavailRec.Body.String())
	}
	if cc := unavailRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", cc)
	}

	// Wire feedback service.
	srv.WithFeedback(fbSvc)

	// 1. Access control: unauthenticated -> 401; non-admin -> 403 on all 4 endpoints; cross-origin -> 403.
	if w := doReq("", http.MethodGet, "/admin/api/feedback/status", nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d, want 401", w.Code)
	}
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/admin/api/feedback/status"},
		{http.MethodPost, "/admin/api/feedback/bind"},
		{http.MethodDelete, "/admin/api/feedback/bind"},
		{http.MethodPost, "/admin/api/feedback/submit"},
	} {
		if w := doReq("reader", ep.method, ep.path, strings.NewReader(`{"code":"x"}`), "application/json"); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s status=%d, want 403", ep.method, ep.path, w.Code)
		}
	}
	csrfReq := httptest.NewRequest(http.MethodPost, "http://bookshelf.local/admin/api/feedback/bind", strings.NewReader(`{"code":"x"}`))
	csrfReq.SetBasicAuth("owner", v33TestPassword)
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfRec := httptest.NewRecorder()
	handler.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin bind status=%d, want 403", csrfRec.Code)
	}

	// 2. Unbound status returns 200 {bound:false, portalUrl:...} without remote call.
	stRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status", nil, "")
	if stRec.Code != http.StatusOK {
		t.Fatalf("unbound status=%d body=%s", stRec.Code, stRec.Body.String())
	}
	if cc := stRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", cc)
	}
	var unboundDTO feedback.Status
	if err := json.Unmarshal(stRec.Body.Bytes(), &unboundDTO); err != nil {
		t.Fatal(err)
	}
	if unboundDTO.Bound || unboundDTO.PortalURL != feedback.DefaultPortalURL {
		t.Fatalf("unexpected unbound DTO: %+v", unboundDTO)
	}
	if verifyHits.Load() != 0 {
		t.Fatalf("unbound status should not hit remote verify")
	}

	// 2b. Submitting while unbound must return 409 FEEDBACK_NOT_BOUND (never 401!).
	unboundSubBuf, unboundSubCT := buildFeedbackMultipartRequest(t, map[string]string{
		"description":        "未绑定反馈码时尝试提交，应当返回 409 而非 401 避免踢出后台。",
		"includeDiagnostics": "false",
	}, nil)
	unboundSubRec := doReq("owner", http.MethodPost, "/admin/api/feedback/submit", unboundSubBuf, unboundSubCT)
	if unboundSubRec.Code != http.StatusConflict || !strings.Contains(unboundSubRec.Body.String(), "FEEDBACK_NOT_BOUND") {
		t.Fatalf("unbound submit status=%d body=%s, want 409 FEEDBACK_NOT_BOUND", unboundSubRec.Code, unboundSubRec.Body.String())
	}

	// 3. Invalid local code returns 400 and never echoes code.
	badCode := "MAFB-ZZZZZZ-ZZZZZZ-ZZZZZZ-ZZZZZZ"
	badBindRec := doReq("owner", http.MethodPost, "/admin/api/feedback/bind", strings.NewReader(`{"code":"`+badCode+`"}`), "application/json")
	if badBindRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid code bind status=%d body=%s", badBindRec.Code, badBindRec.Body.String())
	}
	if strings.Contains(badBindRec.Body.String(), badCode) {
		t.Fatalf("invalid bind response leaked submitted code: %s", badBindRec.Body.String())
	}

	// 4. Remote 401 and 403 both map to HTTP 422 (never 401 so admin session is not kicked out)
	// and never echo code or persist.
	workerMode.Store(1)
	unauthBindRec := doReq("owner", http.MethodPost, "/admin/api/feedback/bind", strings.NewReader(`{"code":"`+validDisplayCode+`"}`), "application/json")
	if unauthBindRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("remote 401 bind status=%d want 422 body=%s", unauthBindRec.Code, unauthBindRec.Body.String())
	}
	assertNoCodeLeaked(unauthBindRec.Body.String())

	workerMode.Store(4)
	forbidBindRec := doReq("owner", http.MethodPost, "/admin/api/feedback/bind", strings.NewReader(`{"code":"`+validDisplayCode+`"}`), "application/json")
	if forbidBindRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("remote 403 bind status=%d want 422 body=%s", forbidBindRec.Code, forbidBindRec.Body.String())
	}
	assertNoCodeLeaked(forbidBindRec.Body.String())

	// 5. Bind succeeds, returns 200 with Worker status, and never leaks MAFB- plaintext.
	workerMode.Store(0)
	bindRec := doReq("owner", http.MethodPost, "/admin/api/feedback/bind", strings.NewReader(`{"code":"`+validDisplayCode+`"}`), "application/json")
	if bindRec.Code != http.StatusOK {
		t.Fatalf("bind status=%d body=%s", bindRec.Code, bindRec.Body.String())
	}
	assertNoCodeLeaked(bindRec.Body.String())
	var boundDTO feedback.Status
	if err := json.Unmarshal(bindRec.Body.Bytes(), &boundDTO); err != nil {
		t.Fatal(err)
	}
	if !boundDTO.Bound || !boundDTO.IsOnline() || boundDTO.GitHubLogin != "testuser" || boundDTO.TierLabel != "正式用户" {
		t.Fatalf("unexpected bound status DTO: %+v", boundDTO)
	}

	// 6. Bound status after TTL expiry degrades cleanly to 200 {bound:true, online:false} on remote 503,
	// caches negative result, and ?refresh=1 / ?refresh=true forces bypassing the cache.
	time.Sleep(10 * time.Millisecond)
	workerMode.Store(2)
	degradedRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status", nil, "")
	if degradedRec.Code != http.StatusOK {
		t.Fatalf("degraded status=%d body=%s", degradedRec.Code, degradedRec.Body.String())
	}
	assertNoCodeLeaked(degradedRec.Body.String())
	var degradedDTO feedback.Status
	if err := json.Unmarshal(degradedRec.Body.Bytes(), &degradedDTO); err != nil {
		t.Fatal(err)
	}
	if !degradedDTO.Bound || degradedDTO.Online == nil || *degradedDTO.Online || degradedDTO.Error == "" || degradedDTO.Cached {
		t.Fatalf("unexpected degraded DTO: %+v", degradedDTO)
	}
	workerMode.Store(0)

	// Without refresh=1, subsequent call hits 60s negative cache.
	negCachedRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status", nil, "")
	if negCachedRec.Code != http.StatusOK {
		t.Fatalf("neg-cached status=%d body=%s", negCachedRec.Code, negCachedRec.Body.String())
	}
	var negCachedDTO feedback.Status
	if err := json.Unmarshal(negCachedRec.Body.Bytes(), &negCachedDTO); err != nil {
		t.Fatal(err)
	}
	if !negCachedDTO.Bound || negCachedDTO.IsOnline() || !negCachedDTO.Cached {
		t.Fatalf("expected cached offline DTO before ?refresh=1, got %+v", negCachedDTO)
	}

	// ?refresh=1 bypasses negative cache and returns fresh online status.
	refreshRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status?refresh=1", nil, "")
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("refresh=1 status=%d body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var refreshedDTO feedback.Status
	if err := json.Unmarshal(refreshRec.Body.Bytes(), &refreshedDTO); err != nil {
		t.Fatal(err)
	}
	if !refreshedDTO.Bound || !refreshedDTO.IsOnline() || refreshedDTO.Cached {
		t.Fatalf("expected fresh online DTO on ?refresh=1, got %+v", refreshedDTO)
	}

	// ?refresh=true also bypasses positive cache.
	hitsBeforeRefreshTrue := verifyHits.Load()
	refreshTrueRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status?refresh=true", nil, "")
	if refreshTrueRec.Code != http.StatusOK {
		t.Fatalf("refresh=true status=%d body=%s", refreshTrueRec.Code, refreshTrueRec.Body.String())
	}
	if verifyHits.Load() != hitsBeforeRefreshTrue+1 {
		t.Fatalf("?refresh=true did not bypass cache: verifyHits=%d want=%d", verifyHits.Load(), hitsBeforeRefreshTrue+1)
	}

	// 7. Streaming multipart submit with empty title, description, sanitized diagnostics, and PNG EXIF/tEXt stripping.
	dirtyPNG := makeDirtyFeedbackPNG(t, "PRIVATE_PNG_TEXT_SECRET")
	bodyBuf, ct := buildFeedbackMultipartRequest(t, map[string]string{
		"category":           "bug",
		"title":              "",
		"description":        "书架翻页偶发白屏，已附带脱敏日志与问题截图供排查。",
		"includeDiagnostics": "true",
	}, []feedbackMultipartFile{
		{fieldName: "images", fileName: "empty.png", data: nil}, // empty file should be skipped
		{fieldName: "images", fileName: "shot1.png", data: dirtyPNG},
	})
	subRec := doReq("owner", http.MethodPost, "/admin/api/feedback/submit", bodyBuf, ct)
	if subRec.Code != http.StatusCreated {
		t.Fatalf("submit status=%d body=%s", subRec.Code, subRec.Body.String())
	}
	assertNoCodeLeaked(subRec.Body.String())
	var subRes feedback.SubmitResult
	if err := json.Unmarshal(subRec.Body.Bytes(), &subRes); err != nil {
		t.Fatal(err)
	}
	if subRes.ID != "fb_submit_101" || subRes.Status != "pending" {
		t.Fatalf("unexpected submit result: %+v", subRes)
	}

	lastUpload.mu.Lock()
	if lastUpload.fields["title"] != "" || lastUpload.fields["category"] != "bug" || lastUpload.fields["includeDiagnostics"] != "true" {
		t.Fatalf("unexpected uploaded fields: %+v", lastUpload.fields)
	}
	if len(lastUpload.imageData) != 1 {
		t.Fatalf("expected 1 uploaded image (empty file skipped), got %d", len(lastUpload.imageData))
	}
	if bytes.Contains(lastUpload.imageData[0], []byte("PRIVATE_PNG_TEXT_SECRET")) {
		t.Fatalf("uploaded PNG still contained tEXt private metadata")
	}
	zr, err := gzip.NewReader(bytes.NewReader(lastUpload.diagGzip))
	if err != nil {
		t.Fatalf("gunzip uploaded diagnostics: %v", err)
	}
	diagTextBytes, _ := io.ReadAll(zr)
	_ = zr.Close()
	diagText := string(diagTextBytes)
	if !strings.Contains(diagText, "MangaAlpha") || strings.Contains(diagText, validDisplayCode) || strings.Contains(diagText, "u:p@") {
		t.Fatalf("uploaded diagnostics sanitization unexpected:\n%s", diagText)
	}
	lastUpload.mu.Unlock()

	// 8. More than 3 images rejected with 400 TOO_MANY_IMAGES.
	tooManyBuf, tooManyCT := buildFeedbackMultipartRequest(t, map[string]string{
		"description":        "上传四张截图用于校验数量上限拦截逻辑。",
		"includeDiagnostics": "false",
	}, []feedbackMultipartFile{
		{fieldName: "images", fileName: "1.png", data: dirtyPNG},
		{fieldName: "images", fileName: "2.png", data: dirtyPNG},
		{fieldName: "images", fileName: "3.png", data: dirtyPNG},
		{fieldName: "images", fileName: "4.png", data: dirtyPNG},
	})
	tooManyRec := doReq("owner", http.MethodPost, "/admin/api/feedback/submit", tooManyBuf, tooManyCT)
	if tooManyRec.Code != http.StatusBadRequest || !strings.Contains(tooManyRec.Body.String(), "TOO_MANY_IMAGES") {
		t.Fatalf("expected 400 TOO_MANY_IMAGES, got %d %s", tooManyRec.Code, tooManyRec.Body.String())
	}

	// 9. Single image exceeding 3 MiB rejected with 413 IMAGE_TOO_LARGE.
	oversizedImg := bytes.Repeat([]byte("A"), feedback.MaxImageBytes+1024)
	bigImgBuf, bigImgCT := buildFeedbackMultipartRequest(t, map[string]string{
		"description":        "上传超大单图用于校验 3 MiB 体积上限拦截逻辑。",
		"includeDiagnostics": "false",
	}, []feedbackMultipartFile{
		{fieldName: "image", fileName: "huge.png", data: oversizedImg},
	})
	bigImgRec := doReq("owner", http.MethodPost, "/admin/api/feedback/submit", bigImgBuf, bigImgCT)
	if bigImgRec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(bigImgRec.Body.String(), "IMAGE_TOO_LARGE") {
		t.Fatalf("expected 413 IMAGE_TOO_LARGE, got %d %s", bigImgRec.Code, bigImgRec.Body.String())
	}

	// 10. Remote 429 propagates Retry-After header and retryAfterSec field.
	workerMode.Store(3)
	rateBuf, rateCT := buildFeedbackMultipartRequest(t, map[string]string{
		"description":        "触发限流用于校验 Retry-After 与 retryAfterSec 透传。",
		"includeDiagnostics": "false",
	}, nil)
	rateRec := doReq("owner", http.MethodPost, "/admin/api/feedback/submit", rateBuf, rateCT)
	if rateRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d %s", rateRec.Code, rateRec.Body.String())
	}
	if rateRec.Header().Get("Retry-After") != "30" {
		t.Fatalf("Retry-After = %q, want 30", rateRec.Header().Get("Retry-After"))
	}
	var ratePayload map[string]any
	if err := json.Unmarshal(rateRec.Body.Bytes(), &ratePayload); err != nil {
		t.Fatal(err)
	}
	if ratePayload["retryAfterSec"] != float64(30) {
		t.Fatalf("retryAfterSec = %v, want 30", ratePayload["retryAfterSec"])
	}
	workerMode.Store(0)

	// 11. Singleflight concurrency gate rejects concurrent second submit with 429 FEEDBACK_IN_FLIGHT.
	readyCh := make(chan struct{}, 1)
	gateCh := make(chan struct{})
	submitGateMu.Lock()
	submitReady = readyCh
	submitGate = gateCh
	submitGateMu.Unlock()

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		b1, c1 := buildFeedbackMultipartRequest(t, map[string]string{
			"description":        "第一条在途反馈提交请求，用于占据单飞并发门禁。",
			"includeDiagnostics": "false",
		}, nil)
		firstDone <- doReq("owner", http.MethodPost, "/admin/api/feedback/submit", b1, c1)
	}()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		close(gateCh)
		t.Fatal("timed out waiting for first submit to reach worker")
	}

	b2, c2 := buildFeedbackMultipartRequest(t, map[string]string{
		"description":        "第二条并发反馈提交请求，应当被单飞门禁立即拒绝。",
		"includeDiagnostics": "false",
	}, nil)
	secondRec := doReq("owner", http.MethodPost, "/admin/api/feedback/submit", b2, c2)
	if secondRec.Code != http.StatusTooManyRequests || !strings.Contains(secondRec.Body.String(), "FEEDBACK_IN_FLIGHT") {
		close(gateCh)
		t.Fatalf("expected 429 FEEDBACK_IN_FLIGHT, got %d %s", secondRec.Code, secondRec.Body.String())
	}

	close(gateCh)
	submitGateMu.Lock()
	submitReady = nil
	submitGate = nil
	submitGateMu.Unlock()

	firstRec := <-firstDone
	if firstRec.Code != http.StatusCreated {
		t.Fatalf("first concurrent submit status=%d body=%s", firstRec.Code, firstRec.Body.String())
	}

	// 12. Unbind returns 200 {bound:false, portalUrl:...} and clears stored code.
	unbindRec := doReq("owner", http.MethodDelete, "/admin/api/feedback/bind", nil, "")
	if unbindRec.Code != http.StatusOK {
		t.Fatalf("unbind status=%d body=%s", unbindRec.Code, unbindRec.Body.String())
	}
	var unbindBody map[string]any
	if err := json.Unmarshal(unbindRec.Body.Bytes(), &unbindBody); err != nil {
		t.Fatal(err)
	}
	if unbindBody["bound"] != false || unbindBody["portalUrl"] != feedback.DefaultPortalURL {
		t.Fatalf("unexpected unbind response: %+v", unbindBody)
	}

	postUnbindRec := doReq("owner", http.MethodGet, "/admin/api/feedback/status", nil, "")
	if postUnbindRec.Code != http.StatusOK {
		t.Fatalf("post-unbind status=%d body=%s", postUnbindRec.Code, postUnbindRec.Body.String())
	}
	var postUnbindDTO feedback.Status
	if err := json.Unmarshal(postUnbindRec.Body.Bytes(), &postUnbindDTO); err != nil {
		t.Fatal(err)
	}
	if postUnbindDTO.Bound {
		t.Fatalf("expected unbound after DELETE /bind, got %+v", postUnbindDTO)
	}
}
