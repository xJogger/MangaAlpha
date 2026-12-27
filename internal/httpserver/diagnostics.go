package httpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/updater"
)

const settingDiagnosticsVerbose = "diagnostics_verbose"

func (s *Server) diagnosticsRecorder() *diagnostics.Recorder {
	if s.diag != nil {
		return s.diag
	}
	return diagnostics.Default()
}

func (s *Server) getDiagnostics(w http.ResponseWriter, r *http.Request) {
	rec := s.diagnosticsRecorder()
	if rec == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": diagnostics.Status{},
			"events": []diagnostics.Event{},
		})
		return
	}
	limit := intQuery(r, "limit", 120)
	if limit <= 0 || limit > 500 {
		limit = 120
	}
	status, events := rec.Snapshot(limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": status,
		"events": events,
	})
}

func (s *Server) putDiagnosticsConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Verbose *bool `json:"verbose"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Verbose == nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "verbose boolean is required.")
		return
	}
	if err := s.store.SetSetting(r.Context(), settingDiagnosticsVerbose, strconv.FormatBool(*req.Verbose)); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	rec := s.diagnosticsRecorder()
	if rec != nil {
		rec.SetVerbose(*req.Verbose)
		writeJSON(w, http.StatusOK, rec.Status())
		return
	}
	writeJSON(w, http.StatusOK, diagnostics.Status{Verbose: *req.Verbose})
}

// buildDiagnosticsExportText builds a strictly sanitized diagnostic bundle
// without touching the main SQLite write pool so exports succeed even while a
// startup upgrade holds an exclusive write lock. INVARIANT(§2.9)
func (s *Server) buildDiagnosticsExportText(limit int) string {
	rec := s.diagnosticsRecorder()
	base := rec.ExportText(limit)
	if s.upgradeGate == nil {
		return base
	}
	snap := s.upgradeGate.Snapshot()
	if !snap.Upgrading && !snap.Failed && snap.StepTotal == 0 && snap.Err == "" {
		return base
	}
	var b strings.Builder
	b.WriteString(base)
	b.WriteString("\n## Startup Upgrade Gate\n")
	fmt.Fprintf(&b, "upgrading=%v failed=%v phase=%s step=%d/%d percent=%d rows=%d/%d elapsedMs=%d\n",
		snap.Upgrading, snap.Failed, diagnostics.SanitizeToken(snap.Phase),
		snap.StepIndex, snap.StepTotal, snap.UpgradePercent,
		snap.RowsDone, snap.RowsTotal, snap.ElapsedMs)
	if snap.UpgradeTask != "" {
		fmt.Fprintf(&b, "task=%s\n", diagnostics.SanitizeText(snap.UpgradeTask))
	}
	if snap.SubStage != "" {
		fmt.Fprintf(&b, "subStage=%s\n", diagnostics.SanitizeText(snap.SubStage))
	}
	if snap.ErrorCode != "" {
		fmt.Fprintf(&b, "errorCode=%s\n", diagnostics.SanitizeToken(snap.ErrorCode))
	}
	if detail := s.upgradeGate.FailureDetail(); detail != "" {
		fmt.Fprintf(&b, "failureDetail=%s\n", diagnostics.SanitizeText(detail))
	}
	return b.String()
}

func (s *Server) writeDiagnosticsExportResponse(w http.ResponseWriter, r *http.Request) {
	text := s.buildDiagnosticsExportText(intQuery(r, "limit", 500))
	filename := fmt.Sprintf("mangaalpha-diagnostics-%s.txt", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(text))
}

func (s *Server) exportDiagnostics(w http.ResponseWriter, r *http.Request) {
	s.writeDiagnosticsExportResponse(w, r)
}

type pprofProfileKind uint8

const (
	pprofProfileHeap pprofProfileKind = iota
	pprofProfileGoroutine
)

func parsePprofProfileKind(raw string) (pprofProfileKind, string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "heap":
		return pprofProfileHeap, "heap", true
	case "goroutine":
		return pprofProfileGoroutine, "goroutine", true
	default:
		return pprofProfileHeap, "", false
	}
}

func (s *Server) pprofCaptureSemaphore() chan struct{} {
	s.pprofCaptureSemOnce.Do(func() {
		if s.pprofCaptureSem == nil {
			s.pprofCaptureSem = make(chan struct{}, 1)
		}
	})
	return s.pprofCaptureSem
}

func (s *Server) acquirePprofCaptureSlot(w http.ResponseWriter) (func(), bool) {
	sem := s.pprofCaptureSemaphore()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "PPROF_CAPTURE_IN_PROGRESS", "Another pprof snapshot capture is already in progress.")
		return nil, false
	}
}

// exportDiagnosticsPprof captures an on-demand heap or goroutine snapshot for
// authenticated administrators only, serialized to a single concurrent capture.
func (s *Server) exportDiagnosticsPprof(w http.ResponseWriter, r *http.Request) {
	kind, name, ok := parsePprofProfileKind(r.URL.Query().Get("profile"))
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_PPROF_PROFILE", "profile must be heap or goroutine.")
		return
	}
	debugText := false
	switch strings.TrimSpace(r.URL.Query().Get("debug")) {
	case "", "0":
		debugText = false
	case "1":
		if kind != pprofProfileGoroutine {
			writeError(w, http.StatusBadRequest, "INVALID_PPROF_DEBUG", "debug=1 is only supported for goroutine profiles.")
			return
		}
		debugText = true
	default:
		writeError(w, http.StatusBadRequest, "INVALID_PPROF_DEBUG", "debug must be 0 or 1.")
		return
	}

	release, acquired := s.acquirePprofCaptureSlot(w)
	if !acquired {
		return
	}
	defer release()

	var buf bytes.Buffer
	switch kind {
	case pprofProfileHeap:
		if err := pprof.WriteHeapProfile(&buf); err != nil {
			writeError(w, http.StatusInternalServerError, "PPROF_CAPTURE_FAILED", "Failed to capture heap profile.")
			return
		}
	case pprofProfileGoroutine:
		prof := pprof.Lookup("goroutine")
		if prof == nil {
			writeError(w, http.StatusInternalServerError, "PPROF_UNAVAILABLE", "Goroutine profile is unavailable.")
			return
		}
		debugLevel := 0
		if debugText {
			debugLevel = 1
		}
		if err := prof.WriteTo(&buf, debugLevel); err != nil {
			writeError(w, http.StatusInternalServerError, "PPROF_CAPTURE_FAILED", "Failed to capture goroutine profile.")
			return
		}
	}

	stamp := time.Now().UTC().Format("20060102-150405")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if debugText {
		filename := fmt.Sprintf("mangaalpha-%s-%s.txt", name, stamp)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	} else {
		filename := fmt.Sprintf("mangaalpha-%s-%s.pprof", name, stamp)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) clearDiagnostics(w http.ResponseWriter, r *http.Request) {
	rec := s.diagnosticsRecorder()
	if rec != nil {
		if err := rec.Clear(); err != nil {
			writeError(w, http.StatusInternalServerError, "DIAGNOSTICS_CLEAR_FAILED", err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getBangumiArchiveSchedule(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	writeJSON(w, http.StatusOK, s.bangumi.ArchiveSchedule(r.Context()))
}

func (s *Server) putBangumiArchiveSchedule(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req bangumi.ArchiveScheduleUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	saved, err := s.bangumi.UpdateArchiveSchedule(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARCHIVE_SCHEDULE", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) getBangumiArchiveSource(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		cfg, _ := bangumi.ResolveArchiveSource(bangumi.ArchiveSourceZH, "")
		writeJSON(w, http.StatusOK, cfg)
		return
	}
	writeJSON(w, http.StatusOK, s.bangumi.ArchiveSource(r.Context()))
}

func (s *Server) putBangumiArchiveSource(w http.ResponseWriter, r *http.Request) {
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi service is not initialized.")
		return
	}
	var req struct {
		Source    string `json:"source"`
		CustomURL string `json:"customUrl"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	cfg, err := s.bangumi.SetArchiveSource(r.Context(), req.Source, req.CustomURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARCHIVE_SOURCE", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) getUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if s.updater == nil {
		var dbSize, freeBytes int64
		var spaceKnown bool
		if s.store != nil {
			dbSize = s.store.DatabaseSizeBytes()
		}
		if s.runtime.DataDir != "" {
			if free, err := updater.FreeSpaceBytes(filepath.Join(s.runtime.DataDir, "backups")); err == nil && free >= 0 {
				freeBytes = free
				spaceKnown = true
			}
		}
		writeJSON(w, http.StatusOK, updater.Status{
			CurrentVersion:   buildinfo.Version,
			AutoCheckEnabled: true,
			SelfUpdateLayout: updater.LayoutUnsupported,
			SelfUpdateState:  updater.SelfUpdateStateIdle,
			SelfUpdateReason: "更新服务未初始化",
			DBSizeBytes:      dbSize,
			BackupFreeBytes:  freeBytes,
			BackupSpaceKnown: spaceKnown,
		})
		return
	}
	writeJSON(w, http.StatusOK, s.updater.Status(r.Context()))
}

func (s *Server) postUpdateApply(w http.ResponseWriter, r *http.Request) {
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "UPDATER_UNAVAILABLE", "Update checker is not initialized.")
		return
	}
	var req updater.ApplyRequest
	if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			if writeMaxBytesError(w, err) {
				return
			}
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "升级请求格式无效。")
			return
		}
	}
	st, err := s.updater.StartSelfUpdate(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, updater.ErrSelfUpdateInProgress):
			writeError(w, http.StatusConflict, "SELF_UPDATE_IN_PROGRESS", err.Error())
		case errors.Is(err, updater.ErrSelfUpdateUnsupported):
			writeError(w, http.StatusBadRequest, "SELF_UPDATE_UNSUPPORTED", err.Error())
		case errors.Is(err, updater.ErrNoUpdateAvailable):
			writeError(w, http.StatusBadRequest, "NO_UPDATE_AVAILABLE", err.Error())
		case errors.Is(err, updater.ErrVersionRequired):
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", updater.ErrVersionRequired.Error())
		case errors.Is(err, updater.ErrVersionMismatch):
			writeError(w, http.StatusBadRequest, "VERSION_MISMATCH", err.Error())
		case errors.Is(err, updater.ErrInsufficientDiskSpace):
			writeError(w, http.StatusBadRequest, "INSUFFICIENT_DISK_SPACE", err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "SELF_UPDATE_FAILED", updater.UpdateError("启动自升级失败", err).Error())
		}
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) postUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "UPDATER_UNAVAILABLE", "Update checker is not initialized.")
		return
	}
	st, err := s.updater.CheckNow(r.Context())
	if err != nil {
		// Return 200 with structured status + lastError so UI can display clear feedback.
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) putUpdateConfig(w http.ResponseWriter, r *http.Request) {
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "UPDATER_UNAVAILABLE", "Update checker is not initialized.")
		return
	}
	var req struct {
		AutoCheckEnabled *bool   `json:"autoCheckEnabled"`
		DismissVersion   *string `json:"dismissVersion"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	st, err := s.updater.UpdateConfig(r.Context(), req.AutoCheckEnabled, req.DismissVersion)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
