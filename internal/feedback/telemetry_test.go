package feedback

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

type capturedTelemetryUpload struct {
	CodeHeader string
	Fields     map[string]string
	DiagGzip   []byte
	DiagText   string
}

func TestVerifyMaintainerAndOrdinaryCodesAndTriStateTelemetryPreference(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	maintainerCode, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	maintainerCanonical, _ := NormalizeCode(maintainerCode)

	ordinaryCode, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	ordinaryCanonical, _ := NormalizeCode(ordinaryCode)

	disallowedCode, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	disallowedCanonical, _ := NormalizeCode(disallowedCode)

	var submitCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		code := r.Header.Get(HeaderFeedbackCode)
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			switch code {
			case maintainerCanonical:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":          true,
					"displayName": "核心测试官",
					"githubLogin": "",
					"codeTail":    maintainerCanonical[len(maintainerCanonical)-4:],
					"tier":        "regular",
					"featuredBadges": []map[string]any{
						{
							"code":  "core_user",
							"label": "核心用户",
							"icon":  "star",
							"tier":  3,
						},
					},
					"telemetry": map[string]any{
						"autoUploadDefault": true,
						"serverAllowed":     true,
						"expiresAt":         time.Now().UTC().Add(365 * 24 * time.Hour).Format(time.RFC3339),
						"lastUploadedAt":    "2026-12-20T00:00:00Z",
					},
				})
			case ordinaryCanonical:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":          true,
					"githubLogin": "plain_reader",
					"codeTail":    ordinaryCanonical[len(ordinaryCanonical)-4:],
					"tier":        "regular",
					"telemetry": map[string]any{
						"autoUploadDefault": false,
						"serverAllowed":     true,
					},
				})
			case disallowedCanonical:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":          true,
					"displayName": "受限用户",
					"githubLogin": "",
					"tier":        "probation",
					"telemetry": map[string]any{
						"autoUploadDefault": true,
						"serverAllowed":     false,
					},
				})
			default:
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "INVALID_CODE"})
			}
		case "/api/feedback/v1/submit":
			submitCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":           true,
				"id":           "fb_manual_1",
				"status":       "pending",
				"webDetailUrl": "https://malpha.cc/feedback#fb_manual_1",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	kv := &fakeSettingKV{data: map[string]string{}}
	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		Store:      NewSettingStore(kv),
		AppVersion: "v4.8.0-test",
	})
	defer svc.Close()

	// Unbound SetAutoTelemetryPreference returns ErrNotBound.
	if _, err := svc.SetAutoTelemetryPreference(ctx, true); !errors.Is(err, ErrNotBound) {
		t.Fatalf("unbound SetAutoTelemetryPreference err = %v, want ErrNotBound", err)
	}

	// 1. Bind maintainer code: empty githubLogin, displayName prioritized, core_user badge, autoUploadDefault=true -> EffectiveEnabled=true.
	st, err := svc.Bind(ctx, maintainerCode)
	if err != nil {
		t.Fatalf("Bind(maintainer): %v", err)
	}
	assertNoCodeInJSON(t, st, maintainerCanonical, maintainerCode)
	if st.DisplayName != "核心测试官" || st.Nickname != "核心测试官" || st.GitHubLogin != "" {
		t.Fatalf("unexpected identity: displayName=%q nickname=%q githubLogin=%q", st.DisplayName, st.Nickname, st.GitHubLogin)
	}
	if len(st.Badges) != 1 || st.Badges[0].Code != "core_user" || st.Badges[0].Label != "核心用户" || st.Badges[0].Icon != "star" || st.Badges[0].Tier != 3 || !st.Badges[0].IsFeatured {
		t.Fatalf("unexpected badges: %+v", st.Badges)
	}
	if st.Telemetry == nil || !st.Telemetry.AutoUploadDefault || !st.Telemetry.ServerAllowed || st.Telemetry.LocalPreference != "" || !st.Telemetry.EffectiveEnabled {
		t.Fatalf("maintainer default telemetry unexpected: %+v", st.Telemetry)
	}

	// 2. Uncheck -> saves "0", disables EffectiveEnabled immediately, preserves displayName, core_user badge, and manual submit.
	stOff, err := svc.SetAutoTelemetryPreference(ctx, false)
	if err != nil {
		t.Fatalf("SetAutoTelemetryPreference(false): %v", err)
	}
	if kv.data[SettingKeyAutoTelemetry] != "0" {
		t.Fatalf("stored pref = %q, want 0", kv.data[SettingKeyAutoTelemetry])
	}
	if stOff.Telemetry == nil || stOff.Telemetry.LocalPreference != "0" || stOff.Telemetry.EffectiveEnabled {
		t.Fatalf("expected EffectiveEnabled=false after opt-out, got %+v", stOff.Telemetry)
	}
	if stOff.DisplayName != "核心测试官" || len(stOff.Badges) != 1 || stOff.Badges[0].Code != "core_user" {
		t.Fatalf("opting out must preserve displayName and core_user badge: %+v", stOff)
	}
	res, err := svc.Submit(ctx, SubmitInput{
		Category:           CategoryBug,
		Description:        "关闭自动遥测后手动提交一条完整的问题反馈用于验证不受影响。",
		IncludeDiagnostics: false,
	})
	if err != nil || res.ID != "fb_manual_1" || submitCount.Load() != 1 {
		t.Fatalf("manual submit after telemetry opt-out failed: res=%+v err=%v", res, err)
	}

	// 3. Re-check -> saves "1", restores EffectiveEnabled=true.
	stOn, err := svc.SetAutoTelemetryPreference(ctx, true)
	if err != nil {
		t.Fatalf("SetAutoTelemetryPreference(true): %v", err)
	}
	if kv.data[SettingKeyAutoTelemetry] != "1" {
		t.Fatalf("stored pref = %q, want 1", kv.data[SettingKeyAutoTelemetry])
	}
	if stOn.Telemetry == nil || stOn.Telemetry.LocalPreference != "1" || !stOn.Telemetry.EffectiveEnabled {
		t.Fatalf("expected EffectiveEnabled=true after re-enabling, got %+v", stOn.Telemetry)
	}

	// 4. Unbind clears local telemetry preference and lastDaily cursor so binding an ordinary code starts clean.
	kv.data[SettingKeyLastDailyTelemetryAt] = "2026-12-21T00:00:00Z"
	if err := svc.Unbind(ctx); err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	if kv.data[SettingKeyAutoTelemetry] != "" || kv.data[SettingKeyLastDailyTelemetryAt] != "" {
		t.Fatalf("Unbind must clear telemetry settings, got pref=%q last=%q",
			kv.data[SettingKeyAutoTelemetry], kv.data[SettingKeyLastDailyTelemetryAt])
	}

	// 5. Ordinary code defaults to EffectiveEnabled=false; explicit opt-in enables it.
	stOrd, err := svc.Bind(ctx, ordinaryCode)
	if err != nil {
		t.Fatalf("Bind(ordinary): %v", err)
	}
	if stOrd.DisplayName != "" || stOrd.GitHubLogin != "plain_reader" || stOrd.Telemetry == nil || stOrd.Telemetry.AutoUploadDefault || stOrd.Telemetry.EffectiveEnabled {
		t.Fatalf("ordinary code initial status unexpected: %+v", stOrd)
	}
	stOrdOn, err := svc.SetAutoTelemetryPreference(ctx, true)
	if err != nil {
		t.Fatalf("ordinary SetAutoTelemetryPreference(true): %v", err)
	}
	if stOrdOn.Telemetry == nil || !stOrdOn.Telemetry.EffectiveEnabled || stOrdOn.Telemetry.LocalPreference != "1" {
		t.Fatalf("ordinary code after opt-in unexpected: %+v", stOrdOn.Telemetry)
	}

	// 6. ServerAllowed=false forces EffectiveEnabled=false even when AutoUploadDefault=true and LocalPreference="1".
	stDis, err := svc.Bind(ctx, disallowedCode)
	if err != nil {
		t.Fatalf("Bind(disallowed): %v", err)
	}
	if stDis.Telemetry == nil || stDis.Telemetry.ServerAllowed || stDis.Telemetry.EffectiveEnabled {
		t.Fatalf("serverAllowed=false must force EffectiveEnabled=false: %+v", stDis.Telemetry)
	}
	stDisTry, err := svc.SetAutoTelemetryPreference(ctx, true)
	if err != nil {
		t.Fatalf("disallowed SetAutoTelemetryPreference(true): %v", err)
	}
	if stDisTry.Telemetry == nil || stDisTry.Telemetry.EffectiveEnabled {
		t.Fatalf("serverAllowed=false must stay EffectiveEnabled=false even with LocalPreference=1: %+v", stDisTry.Telemetry)
	}
}

func TestTelemetryDailyIdempotencyUpgradeSlowHeartbeatAndPrivacyRedaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	codeDisplay, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	codeCanonical, _ := NormalizeCode(codeDisplay)

	var (
		uploadsMu sync.Mutex
		uploads   []capturedTelemetryUpload
		uploadCh  = make(chan capturedTelemetryUpload, 16)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"displayName": "核心测试官",
				"githubLogin": "",
				"tier":        "regular",
				"featuredBadges": []map[string]any{
					{"code": "core_user", "label": "核心用户", "icon": "star", "tier": 3},
				},
				"telemetry": map[string]any{
					"autoUploadDefault": true,
					"serverAllowed":     true,
				},
			})
		case "/api/feedback/v1/telemetry":
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rec := capturedTelemetryUpload{
				CodeHeader: r.Header.Get(HeaderFeedbackCode),
				Fields:     map[string]string{},
			}
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				raw, _ := io.ReadAll(part)
				_ = part.Close()
				if part.FormName() == "diagnostics" {
					rec.DiagGzip = raw
					if zr, gErr := gzip.NewReader(bytes.NewReader(raw)); gErr == nil {
						unpacked, _ := io.ReadAll(zr)
						_ = zr.Close()
						rec.DiagText = string(unpacked)
					}
				} else {
					rec.Fields[part.FormName()] = string(raw)
				}
			}
			uploadsMu.Lock()
			uploads = append(uploads, rec)
			uploadsMu.Unlock()
			select {
			case uploadCh <- rec:
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             true,
				"id":             "tel_" + rec.Fields["reportKind"],
				"reportKind":     rec.Fields["reportKind"],
				"periodDay":      rec.Fields["periodDay"],
				"lastUploadedAt": time.Now().UTC().Format(time.RFC3339),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Seed dirty diagnostic events with private paths, IPs, tokens, and MAFB code.
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	rec.Record(diagnostics.Event{
		Level:     diagnostics.LevelError,
		Component: "archive",
		Stage:     "page_read",
		Code:      "IO_ERROR",
		Detail:    "failed reading /home/alice/manga/vol1.cbz from 192.168.1.99 token=secret_token_9876 code=" + codeDisplay,
	})
	rec.Metrics().RecordDurationMs(diagnostics.TelemetryBucketShelf, 25)
	rec.Metrics().RecordDurationMs(diagnostics.TelemetryBucketPageRead, 12)

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	kv := &fakeSettingKV{data: map[string]string{}}
	gate := upgrade.NewGate(nil)

	makeSvc := func() *Service {
		return NewService(Options{
			Endpoint:             srv.URL + "/api/feedback/v1",
			HTTPClient:           srv.Client(),
			Store:                NewSettingStore(kv),
			AppVersion:           "v4.8.0-test",
			TelemetryMetrics:     rec.Metrics(),
			UpgradeGate:          gate,
			SlowUpgradeThreshold: 50 * time.Millisecond,
			DailyCheckInterval:   24 * time.Hour,
			Now:                  nowFn,
			LibraryScaleProvider: func(context.Context) TelemetryScaleRaw {
				return TelemetryScaleRaw{
					LibrariesCount: 3,
					SeriesCount:    2400,
					BooksCount:     31000,
					MainDBBytes:    256 << 20,
					AuxDBBytes:     1200 << 20,
				}
			},
			DiagnosticsExport: func(context.Context) string {
				return rec.ExportSanitized(100) + "\nraw leak probe: /home/alice/manga/vol1.cbz 192.168.1.99 token=secret_token_9876 " + codeDisplay + "\n"
			},
		})
	}

	svc := makeSvc()
	defer svc.Close()

	if _, err := svc.Bind(ctx, codeDisplay); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	// 1. PreviewTelemetry must match summary schema and contain zero leaks.
	preview, err := svc.PreviewTelemetry(ctx)
	if err != nil {
		t.Fatalf("PreviewTelemetry: %v", err)
	}
	previewBytes, _ := json.Marshal(preview)
	previewStr := string(previewBytes)
	for _, forbidden := range []string{"/home/alice/manga/vol1.cbz", "192.168.1.99", "secret_token_9876", codeDisplay, codeCanonical, "MAFB-"} {
		if strings.Contains(previewStr, forbidden) {
			t.Fatalf("PreviewTelemetry leaked %q in:\n%s", forbidden, previewStr)
		}
	}
	if preview.Summary.SchemaVersion != 1 || preview.Summary.LibraryScale.SeriesBucket != "1k-10k" || preview.Summary.LibraryScale.BooksBucket != "10k-50k" {
		t.Fatalf("unexpected summary buckets: %+v", preview.Summary)
	}
	if preview.SummaryBytes <= 0 || preview.SummaryBytes > MaxTelemetrySummaryBytes || preview.DiagnosticsBytes <= 0 {
		t.Fatalf("unexpected preview byte counts: summary=%d diag=%d", preview.SummaryBytes, preview.DiagnosticsBytes)
	}

	// 2. Daily upload runs once, persists feedback_last_daily_telemetry_at, and does NOT repeat across restart within 24h.
	uploaded, err := svc.MaybeUploadDailyTelemetry(ctx)
	if err != nil || !uploaded {
		t.Fatalf("first MaybeUploadDailyTelemetry = (%v, %v), want (true, nil)", uploaded, err)
	}
	if kv.data[SettingKeyLastDailyTelemetryAt] == "" {
		t.Fatal("expected feedback_last_daily_telemetry_at to be persisted after daily upload")
	}

	// Drain channel for daily upload and check zero privacy leaks.
	dailyRec := <-uploadCh
	if dailyRec.Fields["reportKind"] != TelemetryKindDaily || dailyRec.Fields["periodDay"] != "2026-12-21" {
		t.Fatalf("unexpected daily fields: %+v", dailyRec.Fields)
	}
	if len(dailyRec.DiagGzip) == 0 || len(dailyRec.DiagGzip) > MaxTelemetryDiagnosticsGzipBytes {
		t.Fatalf("unexpected gzip size: %d", len(dailyRec.DiagGzip))
	}
	combinedUploaded := dailyRec.Fields["summaryJson"] + "\n" + dailyRec.DiagText
	for _, forbidden := range []string{"/home/alice/manga/vol1.cbz", "192.168.1.99", "secret_token_9876", codeDisplay, codeCanonical, "MAFB-"} {
		if strings.Contains(combinedUploaded, forbidden) {
			t.Fatalf("POST /telemetry leaked %q in:\n%s", forbidden, combinedUploaded)
		}
	}

	// Simulate process restart 2 hours later -> must NOT re-upload daily!
	advanceClock(2 * time.Hour)
	svcRestarted := makeSvc()
	defer svcRestarted.Close()
	uploadedAgain, err := svcRestarted.MaybeUploadDailyTelemetry(ctx)
	if err != nil || uploadedAgain {
		t.Fatalf("restarted MaybeUploadDailyTelemetry within 24h = (%v, %v), want (false, nil)", uploadedAgain, err)
	}

	// Advance 23 hours (total +25h, next UTC day) -> uploads 2nd daily!
	advanceClock(23 * time.Hour)
	uploadedDay2, err := svcRestarted.MaybeUploadDailyTelemetry(ctx)
	if err != nil || !uploadedDay2 {
		t.Fatalf("next-day MaybeUploadDailyTelemetry = (%v, %v), want (true, nil)", uploadedDay2, err)
	}
	day2Rec := <-uploadCh
	if day2Rec.Fields["periodDay"] != "2026-12-22" {
		t.Fatalf("day 2 periodDay = %q, want 2026-12-22", day2Rec.Fields["periodDay"])
	}

	// 3. StartTelemetryLoop with short SlowUpgradeThreshold=50ms verifies upgrade_slow_60s AND upgrade_done.
	loopCtx, cancelLoop := context.WithCancel(ctx)
	svcRestarted.StartTelemetryLoop(loopCtx)

	gate.BeginUpgrade()
	gate.RegisterTask("main_db_upgrade", "升级主数据库")
	gate.UpdateSubStageProgress("main_db_upgrade", "对齐书目版本", 10, 100, "working")

	// Wait for upgrade_slow_60s (50ms threshold).
	var slowRec capturedTelemetryUpload
	select {
	case slowRec = <-uploadCh:
	case <-time.After(3 * time.Second):
		cancelLoop()
		t.Fatal("timed out waiting for upgrade_slow_60s telemetry snapshot")
	}
	if slowRec.Fields["reportKind"] != TelemetryKindUpgradeSlow60s {
		cancelLoop()
		t.Fatalf("expected reportKind=%q, got %q", TelemetryKindUpgradeSlow60s, slowRec.Fields["reportKind"])
	}
	var slowSummary TelemetrySummary
	if err := json.Unmarshal([]byte(slowRec.Fields["summaryJson"]), &slowSummary); err != nil {
		cancelLoop()
		t.Fatalf("unmarshal slowSummary: %v", err)
	}
	if slowSummary.UpgradeWaterfall == nil || !slowSummary.UpgradeWaterfall.Upgrading || len(slowSummary.UpgradeWaterfall.Tasks) != 1 || slowSummary.UpgradeWaterfall.Tasks[0].Name != "main_db_upgrade" {
		cancelLoop()
		t.Fatalf("unexpected slow upgrade waterfall: %+v", slowSummary.UpgradeWaterfall)
	}

	// Finish upgrade (simulate failure with raw private path to assert zero leak!).
	gate.FinishTask("main_db_upgrade", errors.New("open /home/alice/manga/vol1.cbz: permission denied"))
	gate.MarkFailed(errors.New("open /home/alice/manga/vol1.cbz: permission denied"))

	var doneRec capturedTelemetryUpload
	select {
	case doneRec = <-uploadCh:
	case <-time.After(3 * time.Second):
		cancelLoop()
		t.Fatal("timed out waiting for upgrade_done telemetry snapshot")
	}
	if doneRec.Fields["reportKind"] != TelemetryKindUpgradeDone {
		cancelLoop()
		t.Fatalf("expected reportKind=%q, got %q", TelemetryKindUpgradeDone, doneRec.Fields["reportKind"])
	}
	if strings.Contains(doneRec.Fields["summaryJson"], "/home/alice/") || strings.Contains(doneRec.Fields["summaryJson"], "vol1.cbz") {
		cancelLoop()
		t.Fatalf("upgrade_done summary leaked path: %s", doneRec.Fields["summaryJson"])
	}
	var doneSummary TelemetrySummary
	if err := json.Unmarshal([]byte(doneRec.Fields["summaryJson"]), &doneSummary); err != nil {
		cancelLoop()
		t.Fatalf("unmarshal doneSummary: %v", err)
	}
	if doneSummary.UpgradeWaterfall == nil || doneSummary.UpgradeWaterfall.Upgrading || !doneSummary.UpgradeWaterfall.Failed || doneSummary.UpgradeWaterfall.ErrorCode != upgrade.ErrorCodeUpgradeFailed {
		cancelLoop()
		t.Fatalf("unexpected done upgrade waterfall: %+v", doneSummary.UpgradeWaterfall)
	}

	cancelLoop()
	svcRestarted.StopTelemetryLoop()
}

func TestTelemetryPolicyCacheExpiresAtAnd24hBackoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	code, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}

	var (
		policyMu          sync.Mutex
		serverAllowed     = false
		autoUploadDefault = false
		expiresAt         = ""
		verifyCalls       atomic.Int32
		uploadCalls       atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			verifyCalls.Add(1)
			policyMu.Lock()
			sa, ad, exp := serverAllowed, autoUploadDefault, expiresAt
			policyMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"tier": "regular",
				"telemetry": map[string]any{
					"serverAllowed":     sa,
					"autoUploadDefault": ad,
					"expiresAt":         exp,
				},
			})
		case "/api/feedback/v1/telemetry":
			uploadCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": "tel_1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	kv := &fakeSettingKV{data: map[string]string{}}
	svc := NewService(Options{
		Endpoint:           srv.URL + "/api/feedback/v1",
		HTTPClient:         srv.Client(),
		Store:              NewSettingStore(kv),
		AppVersion:         "v4.8.0-test",
		StatusCacheTTL:     1 * time.Second,
		DailyCheckInterval: 1 * time.Hour,
		Now:                nowFn,
	})
	defer svc.Close()

	// 1. serverAllowed=false: Bind populates policy cache (1 verify); subsequent hourly checks over 23h make ZERO /verify calls.
	if _, err := svc.Bind(ctx, code); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if verifyCalls.Load() != 1 {
		t.Fatalf("verifyCalls after Bind = %d, want 1", verifyCalls.Load())
	}
	for i := 0; i < 23; i++ {
		advanceClock(1 * time.Hour)
		uploaded, err := svc.MaybeUploadDailyTelemetry(ctx)
		if err != nil || uploaded {
			t.Fatalf("hour %d: MaybeUploadDailyTelemetry = (%v, %v), want (false, nil)", i+1, uploaded, err)
		}
	}
	if verifyCalls.Load() != 1 {
		t.Fatalf("serverAllowed=false must not hit /verify hourly within 24h: got %d calls, want 1", verifyCalls.Load())
	}
	if d := svc.nextDailyTelemetryDelay(ctx, 1*time.Hour); d < 30*time.Minute {
		t.Fatalf("expected backoff delay remaining ~1h at hour 23, got %v", d)
	}

	// Advancing past 24h allows 1 fresh re-probe.
	advanceClock(2 * time.Hour)
	if uploaded, err := svc.MaybeUploadDailyTelemetry(ctx); err != nil || uploaded {
		t.Fatalf("after 24h probe = (%v, %v), want (false, nil)", uploaded, err)
	}
	if verifyCalls.Load() != 2 {
		t.Fatalf("expected 1 re-probe after 24h, got %d calls", verifyCalls.Load())
	}
	if d := svc.nextDailyTelemetryDelay(ctx, 1*time.Hour); d < 23*time.Hour {
		t.Fatalf("expected fresh 24h sleep after inactive re-probe, got %v", d)
	}

	// 2. Expired grant (expiresAt < now): EffectiveEnabled=false, 0 uploads, 0 hourly re-probes; manual forceRefresh invalidates cache.
	policyMu.Lock()
	serverAllowed = true
	autoUploadDefault = true
	expiresAt = nowFn().Add(-1 * time.Hour).Format(time.RFC3339)
	policyMu.Unlock()

	stRefreshed, err := svc.StatusWithRefresh(ctx, true)
	if err != nil {
		t.Fatalf("StatusWithRefresh(true): %v", err)
	}
	if verifyCalls.Load() != 3 {
		t.Fatalf("manual refresh should immediately re-probe /verify: got %d want 3", verifyCalls.Load())
	}
	if stRefreshed.Telemetry == nil || stRefreshed.Telemetry.EffectiveEnabled {
		t.Fatalf("expired telemetry grant must set EffectiveEnabled=false: %+v", stRefreshed.Telemetry)
	}
	for i := 0; i < 10; i++ {
		advanceClock(1 * time.Hour)
		if uploaded, err := svc.MaybeUploadDailyTelemetry(ctx); err != nil || uploaded {
			t.Fatalf("expired hour %d: (%v, %v), want (false, nil)", i+1, uploaded, err)
		}
	}
	if verifyCalls.Load() != 3 || uploadCalls.Load() != 0 {
		t.Fatalf("expired grant must not re-probe or upload within 24h: verify=%d upload=%d", verifyCalls.Load(), uploadCalls.Load())
	}

	// 3. Ordinary code (pref == "" && autoUploadDefault == false): cached 24h backoff, then manual toggle ON invalidates & uploads immediately!
	policyMu.Lock()
	serverAllowed = true
	autoUploadDefault = false
	expiresAt = nowFn().Add(48 * time.Hour).Format(time.RFC3339)
	policyMu.Unlock()

	if _, err := svc.StatusWithRefresh(ctx, true); err != nil {
		t.Fatal(err)
	}
	callsBeforeOrd := verifyCalls.Load()
	for i := 0; i < 12; i++ {
		advanceClock(1 * time.Hour)
		if uploaded, err := svc.MaybeUploadDailyTelemetry(ctx); err != nil || uploaded {
			t.Fatalf("ordinary default-off hour %d: (%v, %v), want (false, nil)", i+1, uploaded, err)
		}
	}
	if verifyCalls.Load() != callsBeforeOrd {
		t.Fatalf("pref='' && autoUploadDefault=false must not re-probe hourly: got %d want %d", verifyCalls.Load(), callsBeforeOrd)
	}

	// Toggling switch ON immediately invalidates cache, re-verifies, and enables upload.
	stOn, err := svc.SetAutoTelemetryPreference(ctx, true)
	if err != nil {
		t.Fatalf("SetAutoTelemetryPreference(true): %v", err)
	}
	if verifyCalls.Load() != callsBeforeOrd+1 {
		t.Fatalf("toggling switch must immediately invalidate cache and re-probe /verify: got %d want %d", verifyCalls.Load(), callsBeforeOrd+1)
	}
	if stOn.Telemetry == nil || !stOn.Telemetry.EffectiveEnabled {
		t.Fatalf("expected EffectiveEnabled=true after opt-in: %+v", stOn.Telemetry)
	}
	uploaded, err := svc.MaybeUploadDailyTelemetry(ctx)
	if err != nil || !uploaded || uploadCalls.Load() != 1 {
		t.Fatalf("expected upload after opt-in: uploaded=%v err=%v calls=%d", uploaded, err, uploadCalls.Load())
	}

	// 4. Local preference "0": zero /verify hits and >= 24h sleep delay.
	if _, err := svc.SetAutoTelemetryPreference(ctx, false); err != nil {
		t.Fatal(err)
	}
	callsAfterOff := verifyCalls.Load()
	advanceClock(30 * time.Hour)
	if uploaded, err := svc.MaybeUploadDailyTelemetry(ctx); err != nil || uploaded {
		t.Fatalf("pref=0 check = (%v, %v), want (false, nil)", uploaded, err)
	}
	if verifyCalls.Load() != callsAfterOff {
		t.Fatalf("pref=0 must make 0 /verify calls: got %d want %d", verifyCalls.Load(), callsAfterOff)
	}
	if d := svc.nextDailyTelemetryDelay(ctx, 1*time.Hour); d < 24*time.Hour {
		t.Fatalf("pref=0 nextDailyTelemetryDelay = %v, want >= 24h", d)
	}
}

func TestTelemetryWorkerCrossRepoContractGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	code, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}

	type partRecord struct {
		name        string
		filename    string
		contentType string
		data        []byte
	}
	var (
		mu    sync.Mutex
		parts []partRecord
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"telemetry": map[string]any{
					"autoUploadDefault": true,
					"serverAllowed":     true,
				},
			})
		case "/api/feedback/v1/telemetry":
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var captured []partRecord
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(p)
				captured = append(captured, partRecord{
					name:        p.FormName(),
					filename:    p.FileName(),
					contentType: p.Header.Get("Content-Type"),
					data:        b,
				})
				_ = p.Close()
			}
			mu.Lock()
			parts = captured
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": "tel_contract"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Use UTC+8 local clock at 01:30 on Dec 22 so UTC periodDay MUST be "2026-12-21" (not local date!).
	utcPlus8 := time.FixedZone("UTC+8", 8*3600)
	localTime := time.Date(2026, 12, 22, 1, 30, 0, 0, utcPlus8)

	gate := upgrade.NewGate(nil)
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	rec.Metrics().RecordDurationMs(diagnostics.TelemetryBucketShelf, 15)

	svc := NewService(Options{
		Endpoint:         srv.URL + "/api/feedback/v1",
		HTTPClient:       srv.Client(),
		Store:            NewMemoryStore(),
		AppVersion:       "v4.8.0-contract",
		TelemetryMetrics: rec.Metrics(),
		UpgradeGate:      gate,
		Now:              func() time.Time { return localTime },
		DiagnosticsExport: func(context.Context) string {
			return rec.ExportSanitized(50)
		},
	})
	defer svc.Close()

	if _, err := svc.Bind(ctx, code); err != nil {
		t.Fatal(err)
	}

	workerSummaryAllowlist := map[string]bool{
		"schemaVersion":    true,
		"appVersion":       true,
		"os":               true,
		"arch":             true,
		"runtime":          true,
		"libraryScale":     true,
		"routeLatencyMs":   true,
		"sqliteBusyCount":  true,
		"errorCount":       true,
		"upgradeWaterfall": true,
	}
	assertSummaryKeysValid := func(raw []byte, wantUpgrade bool) {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal summaryJson: %v", err)
		}
		for k := range obj {
			if !workerSummaryAllowlist[k] {
				t.Fatalf("summaryJson contains illegal key %q outside Worker 10-key allowlist", k)
			}
		}
		for k := range workerSummaryAllowlist {
			if k == "upgradeWaterfall" {
				_, exists := obj[k]
				if exists != wantUpgrade {
					t.Fatalf("upgradeWaterfall presence=%v, want %v", exists, wantUpgrade)
				}
				continue
			}
			if _, exists := obj[k]; !exists {
				t.Fatalf("summaryJson missing required Worker key %q", k)
			}
		}
	}

	// Case A: Without upgrade waterfall (9 keys) + with diagnostics attachment.
	_, rawWithoutUpgrade, err := svc.BuildTelemetrySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSummaryKeysValid(rawWithoutUpgrade, false)

	// Case B: With upgrade waterfall (all 10 keys) via actual UploadTelemetry.
	gate.BeginUpgrade()
	gate.RegisterTask("main_db_upgrade", "升级主库")
	gate.FinishTask("main_db_upgrade", nil)
	gate.MarkReady()

	_, rawWithUpgrade, err := svc.BuildTelemetrySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSummaryKeysValid(rawWithUpgrade, true)

	if _, err := svc.UploadTelemetry(ctx, TelemetryUploadInput{
		ReportKind:     TelemetryKindDaily,
		SummaryJSON:    rawWithUpgrade,
		DiagnosticsRaw: "# MangaAlpha Diagnostic Report\nstatus=ok\n",
	}); err != nil {
		t.Fatalf("UploadTelemetry: %v", err)
	}

	mu.Lock()
	gotParts := append([]partRecord(nil), parts...)
	mu.Unlock()

	byName := make(map[string]partRecord, len(gotParts))
	for _, p := range gotParts {
		if _, dup := byName[p.name]; dup {
			t.Fatalf("duplicate multipart field %q", p.name)
		}
		byName[p.name] = p
	}

	requiredCanonicalFields := []string{
		"reportKind", "periodDay", "appVersion", "os", "arch", "summaryJson", "diagnostics",
	}
	allowedMultipartFields := map[string]bool{
		"reportKind":        true,
		"periodDay":         true,
		"appVersion":        true,
		"os":                true,
		"arch":              true,
		"summaryJson":       true,
		"diagnostics":       true,
		"diagnosticsRawLen": true,
		"diagnosticsSha256": true,
	}
	for _, req := range requiredCanonicalFields {
		if _, ok := byName[req]; !ok {
			t.Fatalf("multipart payload missing canonical Worker field %q", req)
		}
	}
	for name := range byName {
		if !allowedMultipartFields[name] {
			t.Fatalf("multipart payload contains unexpected field %q", name)
		}
	}

	periodDay := string(byName["periodDay"].data)
	if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`).MatchString(periodDay) || periodDay != "2026-12-21" {
		t.Fatalf("periodDay = %q, want UTC YYYY-MM-DD 2026-12-21", periodDay)
	}
	assertSummaryKeysValid(byName["summaryJson"].data, true)

	diagPart := byName["diagnostics"]
	if diagPart.filename != "diagnostics.txt.gz" {
		t.Fatalf("diagnostics filename = %q, want diagnostics.txt.gz", diagPart.filename)
	}
	if diagPart.contentType != "application/gzip" {
		t.Fatalf("diagnostics content-type = %q, want application/gzip", diagPart.contentType)
	}
}

func TestTelemetryUploadedDiagnosticsRedactsNASAndUNCPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	code, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}

	var uploadedDiagText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"telemetry": map[string]any{
					"autoUploadDefault": true,
					"serverAllowed":     true,
				},
			})
		case "/api/feedback/v1/telemetry":
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(p)
				if p.FormName() == "diagnostics" {
					if zr, gErr := gzip.NewReader(bytes.NewReader(b)); gErr == nil {
						raw, _ := io.ReadAll(zr)
						_ = zr.Close()
						uploadedDiagText = string(raw)
					}
				}
				_ = p.Close()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": "tel_paths"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	injectedPaths := []string{
		`/volume1/漫画/海贼王/Vol.01.cbz`,
		`/media/usb/绝密书名/01.zip`,
		`/manga/私密作品/02.rar`,
		`/data/library/中文漫画/第1卷.cbz`,
		`\\NAS\share\秘密书库\1.cbz`,
	}
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range injectedPaths {
		rec.Record(diagnostics.Event{
			Level:     diagnostics.LevelError,
			Component: "archive",
			Stage:     "page_read",
			Code:      "IO_ERROR",
			Detail:    "open " + p + ": permission denied",
			Meta:      map[string]any{"attempt": i + 1},
		})
	}

	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		Store:      NewMemoryStore(),
		AppVersion: "v4.8.0-test",
		DiagnosticsExport: func(context.Context) string {
			// Also inject raw un-sanitized lines to verify telemetry's secondary sanitization pass.
			return rec.ExportSanitized(100) + "\n" + strings.Join(injectedPaths, "\n") + "\n"
		},
	})
	defer svc.Close()

	if _, err := svc.Bind(ctx, code); err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.MaybeUploadDailyTelemetry(ctx)
	if err != nil || !uploaded {
		t.Fatalf("MaybeUploadDailyTelemetry = (%v, %v), want (true, nil)", uploaded, err)
	}
	if uploadedDiagText == "" {
		t.Fatal("expected uploaded diagnostics.txt.gz payload")
	}
	for _, forbidden := range []string{
		"/volume1", "海贼王", "Vol.01.cbz",
		"/media/usb", "绝密书名", "01.zip",
		"/manga/", "私密作品", "02.rar",
		"/data/library", "中文漫画", "第1卷.cbz",
		`\\NAS`, "秘密书库", "1.cbz",
	} {
		if strings.Contains(uploadedDiagText, forbidden) {
			t.Fatalf("uploaded diagnostics.txt.gz leaked %q:\n%s", forbidden, uploadedDiagText)
		}
	}
}

func TestUploadTelemetryBindGenPreventsStaleTimestampPollutionAfterRebind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	codeA, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	codeACanon, _ := NormalizeCode(codeA)

	codeB, err := GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	codeBCanon, _ := NormalizeCode(codeB)

	codeAEntered := make(chan struct{})
	releaseCodeA := make(chan struct{})
	var codeBUploads atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		code := r.Header.Get(HeaderFeedbackCode)
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"telemetry": map[string]any{
					"autoUploadDefault": true,
					"serverAllowed":     true,
				},
			})
		case "/api/feedback/v1/telemetry":
			if code == codeACanon {
				close(codeAEntered)
				<-releaseCodeA
			} else if code == codeBCanon {
				codeBUploads.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": "tel_rebind"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	kv := &fakeSettingKV{data: map[string]string{}}
	svc := NewService(Options{
		Endpoint:   srv.URL + "/api/feedback/v1",
		HTTPClient: srv.Client(),
		Store:      NewSettingStore(kv),
		AppVersion: "v4.8.0-test",
	})
	defer svc.Close()

	if _, err := svc.Bind(ctx, codeA); err != nil {
		t.Fatalf("Bind(codeA): %v", err)
	}
	_, summaryA, err := svc.BuildTelemetrySummary(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Start an in-flight daily telemetry upload for codeA that pauses at the mock server.
	uploadDone := make(chan error, 1)
	go func() {
		_, err := svc.UploadTelemetry(ctx, TelemetryUploadInput{
			ReportKind:  TelemetryKindDaily,
			SummaryJSON: summaryA,
		})
		uploadDone <- err
	}()

	select {
	case <-codeAEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for codeA upload to reach server")
	}

	// While codeA's upload is in flight, unbind codeA and bind codeB!
	if err := svc.Unbind(ctx); err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	if _, err := svc.Bind(ctx, codeB); err != nil {
		t.Fatalf("Bind(codeB): %v", err)
	}

	// Let codeA's stale upload finish.
	close(releaseCodeA)
	if err := <-uploadDone; err != nil {
		t.Fatalf("codeA UploadTelemetry returned error: %v", err)
	}

	// bindGen changed -> codeA's late completion MUST NOT pollute codeB's 24h cooldown timestamp!
	if got := kv.data[SettingKeyLastDailyTelemetryAt]; got != "" {
		t.Fatalf("stale codeA upload polluted SettingKeyLastDailyTelemetryAt = %q, want empty", got)
	}

	// codeB must immediately be eligible for its own daily upload.
	uploadedB, err := svc.MaybeUploadDailyTelemetry(ctx)
	if err != nil || !uploadedB || codeBUploads.Load() != 1 {
		t.Fatalf("codeB MaybeUploadDailyTelemetry = (%v, %v) uploads=%d, want (true, nil, 1)", uploadedB, err, codeBUploads.Load())
	}
}
