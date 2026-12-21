package feedback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

const (
	TelemetryKindDaily          = "daily"
	TelemetryKindUpgradeDone    = "upgrade_done"
	TelemetryKindUpgradeSlow60s = "upgrade_slow_60s"

	// MaxTelemetrySummaryBytes caps the serialized JSON telemetry summary at 16 KiB.
	MaxTelemetrySummaryBytes = 16 << 10

	telemetryDailyMinInterval        = 24 * time.Hour
	telemetryInactiveRecheckInterval = 24 * time.Hour
	telemetryInitialDelayCap         = 1 * time.Minute
)

// TelemetryScaleRaw carries raw numeric library scale metrics from the host app.
// BuildTelemetrySummary converts these into coarse buckets so zero library names,
// paths, or identifying exact totals ever leave the instance.
type TelemetryScaleRaw struct {
	LibrariesCount int
	SeriesCount    int64
	BooksCount     int64
	MainDBBytes    int64
	AuxDBBytes     int64
}

// TelemetryRuntimeInfo holds allow-listed runtime environment descriptors.
type TelemetryRuntimeInfo struct {
	GoVersion           string `json:"goVersion"`
	NumCPU              int    `json:"numCPU"`
	MemLimitBucketMB    string `json:"memLimitBucketMB"`
	DockerOrAndroidHint string `json:"dockerOrAndroidHint"`
}

// TelemetryLibraryScale holds coarse-bucketed library cardinality and database sizes.
type TelemetryLibraryScale struct {
	LibrariesCount    int    `json:"librariesCount"`
	SeriesBucket      string `json:"seriesBucket"`
	BooksBucket       string `json:"booksBucket"`
	DBSizeMBBucket    string `json:"dbSizeMBBucket"`
	AuxDBSizeMBBucket string `json:"auxDbSizeMBBucket"`
}

// TelemetryUpgradeTask records a single startup upgrade stage duration without paths or raw SQL.
type TelemetryUpgradeTask struct {
	Name       string `json:"name"`
	SubStage   string `json:"subStage,omitempty"`
	DurationMs int64  `json:"durationMs"`
	Failed     bool   `json:"failed,omitempty"`
}

// TelemetryUpgradeWaterfall summarizes the most recent one-time startup upgrade run.
type TelemetryUpgradeWaterfall struct {
	HasRun    bool                   `json:"hasRun"`
	Upgrading bool                   `json:"upgrading"`
	Failed    bool                   `json:"failed"`
	ErrorCode string                 `json:"errorCode,omitempty"`
	ElapsedMs int64                  `json:"elapsedMs"`
	Tasks     []TelemetryUpgradeTask `json:"tasks,omitempty"`
}

// TelemetrySummary is the strictly allow-listed JSON payload shared by both
// GET /admin/api/feedback/telemetry/preview and automated POST /telemetry uploads.
// Never add titles, filenames, paths, IPs, credentials, or MAFB codes. INVARIANT(§5.6)
type TelemetrySummary struct {
	SchemaVersion    int                                       `json:"schemaVersion"`
	AppVersion       string                                    `json:"appVersion"`
	OS               string                                    `json:"os"`
	Arch             string                                    `json:"arch"`
	Runtime          TelemetryRuntimeInfo                      `json:"runtime"`
	LibraryScale     TelemetryLibraryScale                     `json:"libraryScale"`
	RouteLatencyMs   map[string]diagnostics.RouteLatencyBucket `json:"routeLatencyMs"`
	SQLiteBusyCount  int64                                     `json:"sqliteBusyCount"`
	ErrorCount       int64                                     `json:"errorCount"`
	UpgradeWaterfall *TelemetryUpgradeWaterfall                `json:"upgradeWaterfall,omitempty"`
}

// TelemetryPreview is returned by GET /admin/api/feedback/telemetry/preview so admins
// can inspect the exact sanitized plaintext JSON and diagnostic log before upload.
type TelemetryPreview struct {
	Summary          TelemetrySummary `json:"summary"`
	SummaryBytes     int              `json:"summaryBytes"`
	DiagnosticsText  string           `json:"diagnosticsText"`
	DiagnosticsBytes int              `json:"diagnosticsBytes"`
	Policy           *TelemetryStatus `json:"policy,omitempty"`
}

// TelemetryUploadInput describes an automated telemetry submission to POST /telemetry.
type TelemetryUploadInput struct {
	ReportKind     string
	PeriodDay      string
	SummaryJSON    []byte
	DiagnosticsRaw string
}

// TelemetryUploadResult is the safe JSON response parsed from POST /telemetry.
type TelemetryUploadResult struct {
	OK             bool   `json:"ok"`
	ID             string `json:"id,omitempty"`
	ReportKind     string `json:"reportKind,omitempty"`
	PeriodDay      string `json:"periodDay,omitempty"`
	LastUploadedAt string `json:"lastUploadedAt,omitempty"`
	Deduplicated   bool   `json:"deduplicated,omitempty"`
}

// BuildTelemetrySummary constructs the strictly allow-listed, sanitized telemetry summary
// and its serialized JSON bytes (guaranteed <= 16 KiB with zero feedback code leakage).
func (s *Service) BuildTelemetrySummary(ctx context.Context) (TelemetrySummary, []byte, error) {
	canonical, _ := s.loadBoundCode(ctx)

	var scaleRaw TelemetryScaleRaw
	if s.libraryScaleProvider != nil {
		scaleRaw = s.libraryScaleProvider(ctx)
	}
	if scaleRaw.LibrariesCount < 0 {
		scaleRaw.LibrariesCount = 0
	}

	metricsSnap := s.telemetryMetrics.Snapshot()

	runtimeHint := s.detectRuntimeHint()
	summary := TelemetrySummary{
		SchemaVersion: 1,
		AppVersion:    diagnostics.SanitizeText(s.appVersion),
		OS:            diagnostics.SanitizeToken(runtime.GOOS),
		Arch:          diagnostics.SanitizeToken(runtime.GOARCH),
		Runtime: TelemetryRuntimeInfo{
			GoVersion:           diagnostics.SanitizeText(runtime.Version()),
			NumCPU:              runtime.NumCPU(),
			MemLimitBucketMB:    detectMemLimitBucketMB(),
			DockerOrAndroidHint: diagnostics.SanitizeToken(runtimeHint),
		},
		LibraryScale: TelemetryLibraryScale{
			LibrariesCount:    scaleRaw.LibrariesCount,
			SeriesBucket:      bucketCardinality(scaleRaw.SeriesCount),
			BooksBucket:       bucketCardinality(scaleRaw.BooksCount),
			DBSizeMBBucket:    bucketBytesMB(scaleRaw.MainDBBytes),
			AuxDBSizeMBBucket: bucketBytesMB(scaleRaw.AuxDBBytes),
		},
		RouteLatencyMs:  metricsSnap.RouteLatencyMs,
		SQLiteBusyCount: metricsSnap.SQLiteBusyCount,
		ErrorCount:      metricsSnap.ErrorCount,
	}

	if s.upgradeGate != nil {
		wf := s.upgradeGate.WaterfallSnapshot()
		if wf.HasRun {
			summary.UpgradeWaterfall = sanitizeUpgradeWaterfall(wf)
		}
	}

	raw, err := json.Marshal(summary)
	if err != nil {
		return TelemetrySummary{}, nil, err
	}
	if len(raw) > MaxTelemetrySummaryBytes && summary.UpgradeWaterfall != nil && len(summary.UpgradeWaterfall.Tasks) > 0 {
		summary.UpgradeWaterfall.Tasks = nil
		raw, err = json.Marshal(summary)
		if err != nil {
			return TelemetrySummary{}, nil, err
		}
	}
	if len(raw) > MaxTelemetrySummaryBytes {
		return TelemetrySummary{}, nil, fmt.Errorf("%w：遥测摘要超过 %d KiB 上限", ErrValidation, MaxTelemetrySummaryBytes>>10)
	}
	if containsFeedbackCodeLeak(string(raw), canonical) {
		return TelemetrySummary{}, nil, fmt.Errorf("%w：遥测摘要包含疑似反馈码，已拦截", ErrValidation)
	}
	return summary, raw, nil
}

// PreviewTelemetry returns the exact sanitized summary JSON, sanitized diagnostics plaintext,
// byte sizes, and current telemetry policy for administrator transparency preview.
func (s *Service) PreviewTelemetry(ctx context.Context) (TelemetryPreview, error) {
	summary, rawSummary, err := s.BuildTelemetrySummary(ctx)
	if err != nil {
		return TelemetryPreview{}, err
	}
	diagText := s.exportSanitizedDiagnostics(ctx)

	var policy *TelemetryStatus
	if st, stErr := s.StatusWithRefresh(ctx, false); stErr == nil && st.Bound {
		if st.Telemetry != nil {
			cp := *st.Telemetry
			policy = &cp
		} else {
			pref, _ := s.telemetryStore().LoadAutoTelemetryPreference(ctx)
			lastDaily, _ := s.telemetryStore().LoadLastDailyTelemetryAt(ctx)
			policy = &TelemetryStatus{
				LocalPreference:  normalizeTelemetryPref(pref),
				LocalLastDailyAt: strings.TrimSpace(lastDaily),
			}
		}
	}

	return TelemetryPreview{
		Summary:          summary,
		SummaryBytes:     len(rawSummary),
		DiagnosticsText:  diagText,
		DiagnosticsBytes: len(diagText),
		Policy:           policy,
	}, nil
}

// UploadTelemetry posts a sanitized telemetry summary (<= 16 KiB) and optional gzipped
// diagnostic log (<= 128 KiB) via multipart/form-data to POST ${endpoint}/telemetry.
// On successful "daily" upload, it persists feedback_last_daily_telemetry_at in UTC RFC3339
// only if bindGen has not changed since the upload began (preventing stale uploads after
// Unbind/re-Bind from polluting a newly bound code's 24h cooldown timestamp).
func (s *Service) UploadTelemetry(ctx context.Context, input TelemetryUploadInput) (TelemetryUploadResult, error) {
	s.bindMu.Lock()
	startGen := s.bindGen
	canonical, err := s.loadBoundCode(ctx)
	s.bindMu.Unlock()
	if err != nil {
		return TelemetryUploadResult{}, err
	}
	if canonical == "" {
		return TelemetryUploadResult{}, ErrNotBound
	}

	kind, err := normalizeTelemetryReportKind(input.ReportKind)
	if err != nil {
		return TelemetryUploadResult{}, err
	}

	periodDay := strings.TrimSpace(input.PeriodDay)
	if periodDay == "" {
		periodDay = s.now().UTC().Format("2006-01-02")
	} else if _, pErr := time.Parse("2006-01-02", periodDay); pErr != nil {
		return TelemetryUploadResult{}, fmt.Errorf("%w：periodDay 必须为 YYYY-MM-DD（UTC）", ErrValidation)
	}

	summaryBytes := bytes.TrimSpace(input.SummaryJSON)
	if len(summaryBytes) == 0 {
		return TelemetryUploadResult{}, fmt.Errorf("%w：遥测摘要不能为空", ErrValidation)
	}
	if len(summaryBytes) > MaxTelemetrySummaryBytes {
		return TelemetryUploadResult{}, fmt.Errorf("%w：遥测摘要不能超过 %d KiB", ErrValidation, MaxTelemetrySummaryBytes>>10)
	}
	if summaryBytes[0] != '{' || !json.Valid(summaryBytes) {
		return TelemetryUploadResult{}, fmt.Errorf("%w：遥测摘要必须为有效 JSON 对象", ErrValidation)
	}
	if containsFeedbackCodeLeak(string(summaryBytes), canonical) {
		return TelemetryUploadResult{}, fmt.Errorf("%w：遥测摘要不得包含反馈码（MAFB-）", ErrValidation)
	}

	var diagBundle *DiagnosticsBundle
	if strings.TrimSpace(input.DiagnosticsRaw) != "" {
		cleanedDiag := s.scrubBoundCode(PrepareTelemetryDiagnosticsText(input.DiagnosticsRaw), canonical)
		if strings.TrimSpace(cleanedDiag) != "" {
			b, dErr := CompressTelemetryDiagnosticsBundle(cleanedDiag)
			if dErr != nil {
				return TelemetryUploadResult{}, fmt.Errorf("遥测诊断日志处理失败：%w", dErr)
			}
			diagBundle = &b
		}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, kv := range [][2]string{
		{"reportKind", kind},
		{"periodDay", periodDay},
		{"summaryJson", string(summaryBytes)},
		{"appVersion", diagnostics.SanitizeText(s.appVersion)},
		{"os", runtime.GOOS},
		{"arch", runtime.GOARCH},
	} {
		if err := mw.WriteField(kv[0], kv[1]); err != nil {
			return TelemetryUploadResult{}, err
		}
	}
	if diagBundle != nil {
		if err := mw.WriteField("diagnosticsRawLen", strconv.Itoa(diagBundle.RawLen)); err != nil {
			return TelemetryUploadResult{}, err
		}
		if err := mw.WriteField("diagnosticsSha256", diagBundle.SHA256); err != nil {
			return TelemetryUploadResult{}, err
		}
		part, err := createMultipartPart(mw, "diagnostics", "diagnostics.txt.gz", "application/gzip")
		if err != nil {
			return TelemetryUploadResult{}, err
		}
		if _, err := part.Write(diagBundle.Data); err != nil {
			return TelemetryUploadResult{}, err
		}
	}
	if err := mw.Close(); err != nil {
		return TelemetryUploadResult{}, err
	}

	payload, err := s.doJSONRequest(
		ctx,
		http.MethodPost,
		"/telemetry",
		canonical,
		mw.FormDataContentType(),
		&body,
		nil,
	)
	if err != nil {
		return TelemetryUploadResult{}, err
	}

	var rawRes struct {
		OK             *bool  `json:"ok"`
		ID             string `json:"id"`
		ReportKind     string `json:"reportKind"`
		PeriodDay      string `json:"periodDay"`
		LastUploadedAt string `json:"lastUploadedAt"`
		Deduplicated   bool   `json:"deduplicated"`
	}
	if err := json.Unmarshal(payload, &rawRes); err != nil {
		return TelemetryUploadResult{}, &APIError{
			Code:    "INVALID_RESPONSE",
			Message: "解析遥测上传结果失败",
			Err:     err,
		}
	}

	nowISO := s.now().UTC().Format(time.RFC3339)
	if kind == TelemetryKindDaily {
		s.bindMu.Lock()
		if s.bindGen == startGen {
			_ = s.telemetryStore().SaveLastDailyTelemetryAt(ctx, nowISO)
		}
		s.bindMu.Unlock()
	}
	okVal := true
	if rawRes.OK != nil {
		okVal = *rawRes.OK
	}
	return TelemetryUploadResult{
		OK:             okVal,
		ID:             strings.TrimSpace(rawRes.ID),
		ReportKind:     firstNonEmpty(rawRes.ReportKind, kind),
		PeriodDay:      firstNonEmpty(rawRes.PeriodDay, periodDay),
		LastUploadedAt: firstNonEmpty(rawRes.LastUploadedAt, nowISO),
		Deduplicated:   rawRes.Deduplicated,
	}, nil
}

func isTelemetryExpired(expiresAt string, now time.Time) bool {
	if strings.TrimSpace(expiresAt) == "" || now.IsZero() {
		return false
	}
	exp, err := parseISO8601UTC(expiresAt)
	if err != nil {
		return false
	}
	return !now.UTC().Before(exp)
}

func (s *Service) wakeTelemetryLoop() {
	if s == nil || s.telemetryWakeCh == nil {
		return
	}
	select {
	case s.telemetryWakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) telemetryPolicyBlocksVerify(canonical, localPref string, now time.Time) (bool, time.Duration) {
	normPref := normalizeTelemetryPref(localPref)
	if normPref == "0" {
		return true, telemetryInactiveRecheckInterval
	}
	s.cacheMu.RLock()
	entry := s.telemetryPolicyCache
	s.cacheMu.RUnlock()
	if entry == nil || entry.code != canonical {
		return false, 0
	}
	expired := isTelemetryExpired(entry.expiresAt, now)
	inactive := !entry.serverAllowed || expired || (normPref == "" && !entry.autoUploadDefault)
	if !inactive {
		return false, 0
	}
	age := now.Sub(entry.checkedAt)
	if age < 0 {
		age = 0
	}
	if age >= telemetryInactiveRecheckInterval {
		return false, 0
	}
	return true, telemetryInactiveRecheckInterval - age
}

func (s *Service) nextDailyTelemetryDelay(ctx context.Context, baseInterval time.Duration) time.Duration {
	if baseInterval <= 0 {
		baseInterval = defaultDailyCheckInterval
	}
	canonical, err := s.loadBoundCode(ctx)
	if err != nil || canonical == "" {
		return max(baseInterval, telemetryInactiveRecheckInterval)
	}
	pref, _ := s.telemetryStore().LoadAutoTelemetryPreference(ctx)
	if blocked, remain := s.telemetryPolicyBlocksVerify(canonical, pref, s.now().UTC()); blocked {
		return max(baseInterval, remain)
	}
	return baseInterval
}

// MaybeUploadDailyTelemetry performs a single idempotent daily telemetry eligibility check
// and uploads once when bound, EffectiveEnabled == true, >= 24h elapsed since the last daily
// upload, and today's UTC periodDay has not yet been uploaded.
// When telemetry is locally disabled, disallowed by server, expired (past ExpiresAt), or
// inactive under default policy, cached policy state avoids re-probing /verify for 24h.
func (s *Service) MaybeUploadDailyTelemetry(ctx context.Context) (bool, error) {
	if s == nil {
		return false, nil
	}
	canonical, err := s.loadBoundCode(ctx)
	if err != nil || canonical == "" {
		return false, err
	}
	ts := s.telemetryStore()
	pref, _ := ts.LoadAutoTelemetryPreference(ctx)
	if normalizeTelemetryPref(pref) == "0" {
		return false, nil
	}

	nowUTC := s.now().UTC()
	today := nowUTC.Format("2006-01-02")
	if lastRaw, _ := ts.LoadLastDailyTelemetryAt(ctx); lastRaw != "" {
		if lastTime, pErr := parseISO8601UTC(lastRaw); pErr == nil {
			if nowUTC.Sub(lastTime) < telemetryDailyMinInterval || lastTime.UTC().Format("2006-01-02") == today {
				return false, nil
			}
		}
	}

	if blocked, _ := s.telemetryPolicyBlocksVerify(canonical, pref, nowUTC); blocked {
		return false, nil
	}

	checkCtx, cancel := context.WithTimeout(ctx, s.telemetryUploadTimeout)
	defer cancel()

	st, err := s.StatusWithRefresh(checkCtx, false)
	if err != nil || !st.Bound || !st.IsOnline() || st.Telemetry == nil || !st.Telemetry.EffectiveEnabled || isTelemetryExpired(st.Telemetry.ExpiresAt, nowUTC) {
		return false, err
	}

	_, summaryJSON, err := s.BuildTelemetrySummary(checkCtx)
	if err != nil {
		return false, err
	}
	diagRaw := s.exportSanitizedDiagnostics(checkCtx)
	if _, err := s.UploadTelemetry(checkCtx, TelemetryUploadInput{
		ReportKind:     TelemetryKindDaily,
		PeriodDay:      today,
		SummaryJSON:    summaryJSON,
		DiagnosticsRaw: diagRaw,
	}); err != nil {
		return false, err
	}
	return true, nil
}

type telemetryLoopHandle struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// StartTelemetryLoop launches background daily telemetry checks and (when UpgradeGate is wired)
// event-driven upgrade slow-heartbeat (>60s) and completion snapshots. Calling StartTelemetryLoop
// is non-blocking (< 1ms) and idempotent; canceling ctx or calling StopTelemetryLoop/Close exits cleanly.
func (s *Service) StartTelemetryLoop(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.telemetryLoopMu.Lock()
	if s.telemetryLoop != nil {
		s.telemetryLoopMu.Unlock()
		return
	}
	loopCtx, cancel := context.WithCancel(s.baseCtx)
	h := &telemetryLoopHandle{cancel: cancel}
	s.telemetryLoop = h

	// Propagate caller ctx cancellation into loopCtx.
	stopWatch := context.AfterFunc(ctx, cancel)

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer stopWatch()
		s.runDailyTelemetryLoop(loopCtx)
	}()

	if s.upgradeGate != nil {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			s.runUpgradeTelemetryWatcher(loopCtx, h)
		}()
	}
	s.telemetryLoopMu.Unlock()
}

// StopTelemetryLoop cancels active background telemetry goroutines and waits for them to exit.
func (s *Service) StopTelemetryLoop() {
	if s == nil {
		return
	}
	s.telemetryLoopMu.Lock()
	h := s.telemetryLoop
	s.telemetryLoop = nil
	s.telemetryLoopMu.Unlock()
	if h != nil {
		h.cancel()
		h.wg.Wait()
	}
}

func (s *Service) runDailyTelemetryLoop(ctx context.Context) {
	interval := s.dailyCheckInterval
	if interval <= 0 {
		interval = defaultDailyCheckInterval
	}
	initialDelay := min(interval, telemetryInitialDelayCap)
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.telemetryWakeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			_, _ = s.MaybeUploadDailyTelemetry(ctx)
			timer.Reset(s.nextDailyTelemetryDelay(ctx, interval))
		case <-timer.C:
			_, _ = s.MaybeUploadDailyTelemetry(ctx)
			timer.Reset(s.nextDailyTelemetryDelay(ctx, interval))
		}
	}
}

func (s *Service) runUpgradeTelemetryWatcher(ctx context.Context, h *telemetryLoopHandle) {
	gate := s.upgradeGate
	if gate == nil {
		return
	}
	threshold := s.slowUpgradeThreshold
	if threshold <= 0 {
		threshold = defaultSlowUpgradeThreshold
	}

	var (
		slowSentRun uint64
		doneSentRun uint64
	)

	triggerAsyncUpload := func(kind string) {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			s.uploadUpgradeTelemetryIfEnabled(ctx, kind)
		}()
	}

	for {
		if ctx.Err() != nil {
			return
		}
		ch := gate.StateChanged()
		snap := gate.WaterfallSnapshot()

		if snap.HasRun && snap.Upgrading {
			if slowSentRun != snap.RunID {
				elapsed := time.Duration(snap.ElapsedMs) * time.Millisecond
				remaining := threshold - elapsed
				if remaining <= 0 {
					slowSentRun = snap.RunID
					triggerAsyncUpload(TelemetryKindUpgradeSlow60s)
					continue
				}
				timer := time.NewTimer(remaining)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-ch:
					timer.Stop()
					continue
				case <-timer.C:
					cur := gate.WaterfallSnapshot()
					if cur.HasRun && cur.Upgrading && cur.RunID == snap.RunID && slowSentRun != cur.RunID {
						slowSentRun = cur.RunID
						triggerAsyncUpload(TelemetryKindUpgradeSlow60s)
					}
					continue
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ch:
				continue
			}
		}

		if snap.HasRun && !snap.Upgrading && doneSentRun != snap.RunID {
			doneSentRun = snap.RunID
			triggerAsyncUpload(TelemetryKindUpgradeDone)
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}

func (s *Service) uploadUpgradeTelemetryIfEnabled(ctx context.Context, kind string) {
	if ctx.Err() != nil {
		return
	}
	uploadCtx, cancel := context.WithTimeout(ctx, s.telemetryUploadTimeout)
	defer cancel()

	canonical, err := s.loadBoundCode(uploadCtx)
	if err != nil || canonical == "" {
		return
	}
	pref, _ := s.telemetryStore().LoadAutoTelemetryPreference(uploadCtx)
	if normalizeTelemetryPref(pref) == "0" {
		return
	}
	nowUTC := s.now().UTC()
	if blocked, _ := s.telemetryPolicyBlocksVerify(canonical, pref, nowUTC); blocked {
		return
	}
	st, err := s.StatusWithRefresh(uploadCtx, false)
	if err != nil || !st.Bound || !st.IsOnline() || st.Telemetry == nil || !st.Telemetry.EffectiveEnabled || isTelemetryExpired(st.Telemetry.ExpiresAt, nowUTC) {
		return
	}

	_, summaryJSON, err := s.BuildTelemetrySummary(uploadCtx)
	if err != nil {
		return
	}
	diagRaw := s.exportSanitizedDiagnostics(uploadCtx)
	_, _ = s.UploadTelemetry(uploadCtx, TelemetryUploadInput{
		ReportKind:     kind,
		PeriodDay:      s.now().UTC().Format("2006-01-02"),
		SummaryJSON:    summaryJSON,
		DiagnosticsRaw: diagRaw,
	})
}

func (s *Service) exportSanitizedDiagnostics(ctx context.Context) string {
	if s == nil || s.diagnosticsExport == nil {
		return ""
	}
	raw := s.diagnosticsExport(ctx)
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	prepared := PrepareTelemetryDiagnosticsText(raw)
	canonical, _ := s.loadBoundCode(ctx)
	return s.scrubBoundCode(prepared, canonical)
}

func (s *Service) scrubBoundCode(text, boundCanonical string) string {
	if text == "" {
		return ""
	}
	out := text
	if boundCanonical != "" {
		if formatted, err := FormatCode(boundCanonical); err == nil && formatted != "" {
			out = replaceCaseInsensitive(out, formatted, "[redacted-feedback-code]")
		}
		out = replaceCaseInsensitive(out, boundCanonical, "[redacted-feedback-code]")
	}
	if containsFeedbackCodeLeak(out, boundCanonical) {
		out = diagnostics.SanitizeMultilineText(out, max(len(out)*2, MaxDiagnosticsRawBytes))
	}
	return out
}

func replaceCaseInsensitive(s, needle, replacement string) string {
	if s == "" || needle == "" {
		return s
	}
	lowerS := strings.ToLower(s)
	lowerNeedle := strings.ToLower(needle)
	if !strings.Contains(lowerS, lowerNeedle) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	start := 0
	for {
		idx := strings.Index(lowerS[start:], lowerNeedle)
		if idx < 0 {
			b.WriteString(s[start:])
			break
		}
		b.WriteString(s[start : start+idx])
		b.WriteString(replacement)
		start += idx + len(needle)
	}
	return b.String()
}

func (s *Service) detectRuntimeHint() string {
	if s != nil && s.runtimeHintProvider != nil {
		if hint := strings.TrimSpace(s.runtimeHintProvider()); hint != "" {
			return hint
		}
	}
	if runtime.GOOS == "android" {
		return "android"
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "docker"
	}
	return "native"
}

func detectMemLimitBucketMB() string {
	limit := debug.SetMemoryLimit(-1)
	if limit > 0 && limit < math.MaxInt64 {
		return bucketMemLimitBytes(limit)
	}
	return "unlimited"
}

func bucketMemLimitBytes(b int64) string {
	mb := b / (1 << 20)
	switch {
	case mb < 256:
		return "<256MB"
	case mb < 512:
		return "256-512MB"
	case mb < 1024:
		return "512MB-1GB"
	case mb < 2048:
		return "1-2GB"
	case mb < 4096:
		return "2-4GB"
	case mb < 8192:
		return "4-8GB"
	default:
		return ">8GB"
	}
}

func bucketCardinality(n int64) string {
	switch {
	case n <= 0:
		return "0"
	case n <= 100:
		return "1-100"
	case n <= 1000:
		return "101-1k"
	case n <= 10000:
		return "1k-10k"
	case n <= 50000:
		return "10k-50k"
	case n <= 100000:
		return "50k-100k"
	case n <= 500000:
		return "100k-500k"
	default:
		return ">500k"
	}
}

func bucketBytesMB(b int64) string {
	if b <= 0 {
		return "0MB"
	}
	mb := b / (1 << 20)
	switch {
	case mb < 10:
		return "<10MB"
	case mb < 100:
		return "10-100MB"
	case mb < 512:
		return "100-512MB"
	case mb < 1024:
		return "512MB-1GB"
	case mb < 4096:
		return "1-4GB"
	default:
		return ">4GB"
	}
}

func sanitizeUpgradeWaterfall(wf upgrade.WaterfallSnapshot) *TelemetryUpgradeWaterfall {
	tasks := make([]TelemetryUpgradeTask, 0, len(wf.Tasks))
	for _, t := range wf.Tasks {
		tasks = append(tasks, TelemetryUpgradeTask{
			Name:       diagnostics.SanitizeToken(t.Name),
			SubStage:   diagnostics.SanitizeText(t.SubStage),
			DurationMs: max(0, t.DurationMs),
			Failed:     t.Failed,
		})
	}
	return &TelemetryUpgradeWaterfall{
		HasRun:    wf.HasRun,
		Upgrading: wf.Upgrading,
		Failed:    wf.Failed,
		ErrorCode: diagnostics.SanitizeToken(wf.ErrorCode),
		ElapsedMs: max(0, wf.ElapsedMs),
		Tasks:     tasks,
	}
}

func normalizeTelemetryReportKind(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TelemetryKindDaily:
		return TelemetryKindDaily, nil
	case TelemetryKindUpgradeDone:
		return TelemetryKindUpgradeDone, nil
	case TelemetryKindUpgradeSlow60s:
		return TelemetryKindUpgradeSlow60s, nil
	default:
		return "", fmt.Errorf("%w：不支持的遥测上报类型（仅允许 daily / upgrade_done / upgrade_slow_60s）", ErrValidation)
	}
}

func parseISO8601UTC(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}
