package diagnostics

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
)

const (
	// MaxFileBytes bounds each rotating diagnostics file (~1 MiB x 2 files = ~2 MiB total).
	MaxFileBytes = 1 << 20
	// MaxAlertsFileBytes bounds each rotating high-priority alerts file (256 KiB x 2 files = 512 KiB total).
	MaxAlertsFileBytes = 256 << 10
	// MaxAndroidEventsBytes mirrors Android DiagnosticsLog.MAX_ANDROID_BYTES (512 KiB for android-events.jsonl).
	MaxAndroidEventsBytes = 512 << 10

	LevelDebug = "debug"
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"

	eventsFileName        = "events.jsonl"
	backupEventsFileName  = "events.jsonl.1"
	alertsFileName        = "alerts.jsonl"
	backupAlertsFileName  = "alerts.jsonl.1"
	androidEventsFileName = "android-events.jsonl"

	maxExportPreservedAlerts = 100

	defaultArchiveErrThrottleWindow   = 5 * time.Minute
	maxArchiveErrThrottleEntries      = 1024
	defaultHTTPStatusThrottleWindow   = 60 * time.Second
	maxHTTPStatusThrottleEntries      = 1024
	defaultCoverTimeoutThrottleWindow = 60 * time.Second
	maxCoverTimeoutThrottleEntries    = 256
)

type archiveErrThrottleKey struct {
	bookID string
	code   string
}

type httpStatusThrottleKey struct {
	method string
	route  string
	status int
}

type coverTimeoutThrottleKey struct {
	action string
	code   string
}

// Event is a strictly allow-listed, sanitized diagnostic record.
// Never store tokens, passwords, cookies, API keys, full URLs, or private file paths. INVARIANT(§5.6, §5.12)
type Event struct {
	Timestamp     string         `json:"ts"`
	Level         string         `json:"level"`
	Component     string         `json:"component"`
	Stage         string         `json:"stage"`
	Action        string         `json:"action,omitempty"`
	Status        int            `json:"status,omitempty"`
	Code          string         `json:"code,omitempty"`
	DurationMs    int64          `json:"durationMs,omitempty"`
	CorrelationID string         `json:"correlationId,omitempty"`
	Detail        string         `json:"detail,omitempty"`
	Meta          map[string]any `json:"meta,omitempty"`
}

// Recorder persists sanitized diagnostic events to bounded rotating JSONL files.
type Recorder struct {
	dir              string
	eventsPath       string
	backupPath       string
	alertsPath       string
	backupAlertsPath string
	androidPath      string
	einkProbePath    string
	maxFileBytes     int64
	maxAlertsBytes   int64

	verbose atomic.Bool
	mu      sync.Mutex
	metrics *TelemetryMetrics

	nowFn                      func() time.Time
	archiveThrottleWindow      time.Duration
	archiveMaxKeys             int
	archiveErrThrottle         map[archiveErrThrottleKey]time.Time
	httpStatusThrottleWindow   time.Duration
	httpStatusMaxKeys          int
	httpStatusThrottle         map[httpStatusThrottleKey]time.Time
	coverTimeoutThrottleWindow time.Duration
	coverTimeoutMaxKeys        int
	coverTimeoutThrottle       map[coverTimeoutThrottleKey]time.Time
}

var (
	defaultMu       sync.RWMutex
	defaultRecorder *Recorder
)

// SetDefault registers the process-wide diagnostics recorder (nil clears it).
func SetDefault(r *Recorder) {
	defaultMu.Lock()
	defaultRecorder = r
	defaultMu.Unlock()
}

// Default returns the active process-wide recorder, or nil if unset.
func Default() *Recorder {
	defaultMu.RLock()
	r := defaultRecorder
	defaultMu.RUnlock()
	return r
}

// New creates a diagnostics recorder rooted at <dataDir>/diagnostics.
func New(dataDir string, verbose bool) (*Recorder, error) {
	dir := filepath.Join(filepath.Clean(dataDir), "diagnostics")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	r := &Recorder{
		dir:                        dir,
		eventsPath:                 filepath.Join(dir, eventsFileName),
		backupPath:                 filepath.Join(dir, backupEventsFileName),
		alertsPath:                 filepath.Join(dir, alertsFileName),
		backupAlertsPath:           filepath.Join(dir, backupAlertsFileName),
		androidPath:                filepath.Join(dir, androidEventsFileName),
		einkProbePath:              filepath.Join(dir, einkProbeFileName),
		maxFileBytes:               MaxFileBytes,
		maxAlertsBytes:             MaxAlertsFileBytes,
		nowFn:                      time.Now,
		archiveThrottleWindow:      defaultArchiveErrThrottleWindow,
		archiveMaxKeys:             maxArchiveErrThrottleEntries,
		httpStatusThrottleWindow:   defaultHTTPStatusThrottleWindow,
		httpStatusMaxKeys:          maxHTTPStatusThrottleEntries,
		coverTimeoutThrottleWindow: defaultCoverTimeoutThrottleWindow,
		coverTimeoutMaxKeys:        maxCoverTimeoutThrottleEntries,
		metrics:                    NewTelemetryMetrics(),
	}
	r.verbose.Store(verbose)
	return r, nil
}

// WriteStartupFailure writes a sanitized startup failure event directly to
// <dataDir>/diagnostics/events.jsonl even when the full App failed to initialize.
func WriteStartupFailure(dataDir, component, stage string, err error) {
	if strings.TrimSpace(dataDir) == "" || err == nil {
		return
	}
	rec, rErr := New(dataDir, false)
	if rErr != nil {
		return
	}
	rec.Record(Event{
		Level:     LevelError,
		Component: component,
		Stage:     stage,
		Code:      ClassifyError(err),
		Detail:    SanitizeText(err.Error()),
	})
}

func (r *Recorder) Dir() string        { return r.dir }
func (r *Recorder) EventsPath() string { return r.eventsPath }
func (r *Recorder) Verbose() bool      { return r != nil && r.verbose.Load() }

// Metrics returns the process-local lightweight telemetry metrics collector attached to this recorder.
func (r *Recorder) Metrics() *TelemetryMetrics {
	if r == nil {
		return nil
	}
	return r.metrics
}

// ExportSanitized exports the diagnostic report and runs a defensive secondary
// multi-line sanitization pass so callers can safely preview or attach the output.
func (r *Recorder) ExportSanitized(limit int) string {
	raw := r.ExportText(limit)
	if raw == "" {
		return ""
	}
	return SanitizeMultilineText(raw, MaxFileBytes*2)
}

func (r *Recorder) SetVerbose(v bool) {
	if r == nil {
		return
	}
	prev := r.verbose.Swap(v)
	if prev != v {
		r.Record(Event{
			Level:     LevelInfo,
			Component: "diagnostics",
			Stage:     "mode",
			Action:    "toggle",
			Code:      map[bool]string{true: "VERBOSE_ON", false: "VERBOSE_OFF"}[v],
			Detail:    map[bool]string{true: "detailed diagnostic logging enabled", false: "concise diagnostic logging enabled"}[v],
		})
	}
}

// Record stores an event if it is allowed by the current mode.
// Concise mode keeps warn/error and key lifecycle stages; verbose mode keeps everything.
func (r *Recorder) Record(ev Event) {
	if r == nil {
		return
	}
	ev = normalizeEvent(ev)
	if r.metrics != nil {
		r.metrics.ObserveEvent(ev)
	}
	if !r.shouldKeep(ev) {
		return
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	line = append(line, '\n')

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shouldThrottleArchiveErrorLocked(ev) ||
		r.shouldThrottleHTTPStatusLocked(ev) ||
		r.shouldThrottleCoverTimeoutLocked(ev) {
		return
	}
	r.appendLocked(line)
	if ev.Level == LevelWarn || ev.Level == LevelError {
		r.appendAlertLocked(line)
	}
}

func (r *Recorder) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *Recorder) shouldThrottleArchiveErrorLocked(ev Event) bool {
	if ev.Component != "archive" || (ev.Stage != "page_read" && ev.Stage != "archive_index") {
		return false
	}
	if ev.Level != LevelError && ev.Level != LevelWarn {
		return false
	}
	if ev.CorrelationID == "" || ev.Code == "" {
		return false
	}
	window := r.archiveThrottleWindow
	if window <= 0 {
		window = defaultArchiveErrThrottleWindow
	}
	maxKeys := r.archiveMaxKeys
	if maxKeys <= 0 {
		maxKeys = maxArchiveErrThrottleEntries
	}
	now := r.now()
	key := archiveErrThrottleKey{bookID: ev.CorrelationID, code: ev.Code}
	if r.archiveErrThrottle == nil {
		r.archiveErrThrottle = make(map[archiveErrThrottleKey]time.Time)
	}
	if last, ok := r.archiveErrThrottle[key]; ok && now.Sub(last) < window {
		return true
	}
	if len(r.archiveErrThrottle) >= maxKeys {
		for k, ts := range r.archiveErrThrottle {
			if now.Sub(ts) >= window {
				delete(r.archiveErrThrottle, k)
			}
		}
		for len(r.archiveErrThrottle) >= maxKeys {
			var oldestKey archiveErrThrottleKey
			var oldestTime time.Time
			first := true
			for k, ts := range r.archiveErrThrottle {
				if first || ts.Before(oldestTime) {
					oldestKey, oldestTime, first = k, ts, false
				}
			}
			delete(r.archiveErrThrottle, oldestKey)
		}
	}
	r.archiveErrThrottle[key] = now
	return false
}

func (r *Recorder) shouldThrottleHTTPStatusLocked(ev Event) bool {
	if ev.Component != "http" || ev.Stage != "http_status" {
		return false
	}
	if ev.Level != LevelError && ev.Level != LevelWarn {
		return false
	}
	method, _ := ev.Meta["method"].(string)
	route, _ := ev.Meta["route"].(string)
	status := ev.Status
	if status == 0 {
		if v, ok := ev.Meta["httpStatus"].(int); ok {
			status = v
		}
	}
	if method == "" && route == "" && status == 0 {
		return false
	}
	window := r.httpStatusThrottleWindow
	if window <= 0 {
		window = defaultHTTPStatusThrottleWindow
	}
	maxKeys := r.httpStatusMaxKeys
	if maxKeys <= 0 {
		maxKeys = maxHTTPStatusThrottleEntries
	}
	now := r.now()
	key := httpStatusThrottleKey{method: method, route: route, status: status}
	if r.httpStatusThrottle == nil {
		r.httpStatusThrottle = make(map[httpStatusThrottleKey]time.Time)
	}
	if last, ok := r.httpStatusThrottle[key]; ok && now.Sub(last) < window {
		return true
	}
	if len(r.httpStatusThrottle) >= maxKeys {
		for k, ts := range r.httpStatusThrottle {
			if now.Sub(ts) >= window {
				delete(r.httpStatusThrottle, k)
			}
		}
		for len(r.httpStatusThrottle) >= maxKeys {
			var oldestKey httpStatusThrottleKey
			var oldestTime time.Time
			first := true
			for k, ts := range r.httpStatusThrottle {
				if first || ts.Before(oldestTime) {
					oldestKey, oldestTime, first = k, ts, false
				}
			}
			delete(r.httpStatusThrottle, oldestKey)
		}
	}
	r.httpStatusThrottle[key] = now
	return false
}

func (r *Recorder) shouldThrottleCoverTimeoutLocked(ev Event) bool {
	if ev.Component != "thumbnail" || ev.Stage != "cover_timeout" {
		return false
	}
	if ev.Level != LevelError && ev.Level != LevelWarn {
		return false
	}
	window := r.coverTimeoutThrottleWindow
	if window <= 0 {
		window = defaultCoverTimeoutThrottleWindow
	}
	maxKeys := r.coverTimeoutMaxKeys
	if maxKeys <= 0 {
		maxKeys = maxCoverTimeoutThrottleEntries
	}
	now := r.now()
	key := coverTimeoutThrottleKey{action: ev.Action, code: ev.Code}
	if r.coverTimeoutThrottle == nil {
		r.coverTimeoutThrottle = make(map[coverTimeoutThrottleKey]time.Time)
	}
	if last, ok := r.coverTimeoutThrottle[key]; ok && now.Sub(last) < window {
		return true
	}
	if len(r.coverTimeoutThrottle) >= maxKeys {
		for k, ts := range r.coverTimeoutThrottle {
			if now.Sub(ts) >= window {
				delete(r.coverTimeoutThrottle, k)
			}
		}
		for len(r.coverTimeoutThrottle) >= maxKeys {
			var oldestKey coverTimeoutThrottleKey
			var oldestTime time.Time
			first := true
			for k, ts := range r.coverTimeoutThrottle {
				if first || ts.Before(oldestTime) {
					oldestKey, oldestTime, first = k, ts, false
				}
			}
			delete(r.coverTimeoutThrottle, oldestKey)
		}
	}
	r.coverTimeoutThrottle[key] = now
	return false
}

// RecordVerbose records an event only when verbose mode is active.
func (r *Recorder) RecordVerbose(ev Event) {
	if r == nil || !r.verbose.Load() {
		return
	}
	if ev.Level == "" {
		ev.Level = LevelDebug
	}
	r.Record(ev)
}

func (r *Recorder) shouldKeep(ev Event) bool {
	if r.verbose.Load() {
		return true
	}
	switch ev.Level {
	case LevelError, LevelWarn:
		return true
	}
	switch ev.Stage {
	case "startup", "shutdown", "mode", "lan_server", "scan_start", "scan_done",
		"archive_fallback", "bangumi_archive", "android_service", "android_lan",
		"extmeta_repo", "extmeta_sync", "extmeta_scrape",
		"update_check", "self_update", "update_download":
		return true
	default:
		return false
	}
}

func (r *Recorder) appendLocked(line []byte) {
	if info, err := os.Stat(r.eventsPath); err == nil && info.Size()+int64(len(line)) > r.maxFileBytes {
		_ = os.Remove(r.backupPath)
		_ = os.Rename(r.eventsPath, r.backupPath)
	}
	f, err := os.OpenFile(r.eventsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}

func (r *Recorder) appendAlertLocked(line []byte) {
	limit := r.maxAlertsBytes
	if limit <= 0 {
		limit = MaxAlertsFileBytes
	}
	if info, err := os.Stat(r.alertsPath); err == nil && info.Size()+int64(len(line)) > limit {
		_ = os.Remove(r.backupAlertsPath)
		_ = os.Rename(r.alertsPath, r.backupAlertsPath)
	}
	f, err := os.OpenFile(r.alertsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}

// Status summarizes the diagnostic recorder state.
type Status struct {
	Verbose       bool   `json:"verbose"`
	Dir           string `json:"dir"`
	EventsCount   int    `json:"eventsCount"`
	TotalBytes    int64  `json:"totalBytes"`
	MaxTotalBytes int64  `json:"maxTotalBytes"`
	HasAndroidLog bool   `json:"hasAndroidLog"`
	HasEinkProbe  bool   `json:"hasEinkProbe"`
}

func (r *Recorder) Status() Status {
	if r == nil {
		return Status{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	events := r.readAllLocked()
	return r.statusWithCountLocked(len(events))
}

func (r *Recorder) statusWithCountLocked(eventsCount int) Status {
	var total int64
	hasAndroid := false
	hasEinkProbe := false
	for _, p := range []string{r.backupPath, r.eventsPath, r.backupAlertsPath, r.alertsPath, r.androidPath, r.einkProbePath} {
		if info, err := os.Stat(p); err == nil {
			total += info.Size()
			if p == r.androidPath && info.Size() > 0 {
				hasAndroid = true
			}
			if p == r.einkProbePath && info.Size() > 0 {
				hasEinkProbe = true
			}
		}
	}
	alertsLimit := r.maxAlertsBytes
	if alertsLimit <= 0 {
		alertsLimit = MaxAlertsFileBytes
	}
	return Status{
		Verbose:       r.verbose.Load(),
		Dir:           r.dir,
		EventsCount:   eventsCount,
		TotalBytes:    total,
		MaxTotalBytes: r.maxFileBytes*2 + alertsLimit*2 + MaxAndroidEventsBytes + MaxEinkProbeBytes,
		HasAndroidLog: hasAndroid,
		HasEinkProbe:  hasEinkProbe,
	}
}

// Snapshot returns both Status and up to limit newest events in a single locked
// pass over the rotating event files.
func (r *Recorder) Snapshot(limit int) (Status, []Event) {
	if r == nil {
		return Status{}, []Event{}
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	all := r.readAllLocked()
	status := r.statusWithCountLocked(len(all))
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	if all == nil {
		all = []Event{}
	}
	return status, all
}

// Recent returns up to limit newest events (in chronological order).
func (r *Recorder) Recent(limit int) []Event {
	if r == nil {
		return []Event{}
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	all := r.readAllLocked()
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all
}

// Clear removes stored diagnostic event files.
func (r *Recorder) Clear() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.archiveErrThrottle)
	clear(r.httpStatusThrottle)
	clear(r.coverTimeoutThrottle)
	var firstErr error
	for _, p := range []string{r.eventsPath, r.backupPath, r.alertsPath, r.backupAlertsPath, r.androidPath, r.einkProbePath} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ExportText builds a human-readable, strictly sanitized diagnostic bundle.
func (r *Recorder) ExportText(limit int) string {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# MangaAlpha Diagnostic Report\n")
	fmt.Fprintf(&buf, "version=%s os=%s arch=%s go=%s\n",
		buildinfo.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	fmt.Fprintf(&buf, "exportedAt=%s verbose=%v\n", time.Now().UTC().Format(time.RFC3339), r.Verbose())
	fmt.Fprintf(&buf, "note=Sanitized allow-listed events only; no credentials, tokens, URLs, or private paths.\n\n")

	if r == nil {
		buf.WriteString("(diagnostics recorder unavailable)\n")
		return buf.String()
	}

	r.mu.Lock()
	events := r.readAllLocked()
	alerts := r.readAllAlertsLocked()
	androidRaw := readAndroidTailLocked(r.androidPath, 300)
	einkProbes := r.readEinkProbesLocked()
	r.mu.Unlock()

	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	coreSeen := make(map[string]struct{}, len(events))
	fmt.Fprintf(&buf, "## Core Events (%d)\n", len(events))
	for _, ev := range events {
		ev = normalizeEvent(ev)
		line, err := json.Marshal(ev)
		if err == nil {
			coreSeen[string(line)] = struct{}{}
			buf.Write(line)
			buf.WriteByte('\n')
		}
	}
	if len(alerts) > 0 {
		preserved := make([]string, 0, min(len(alerts), maxExportPreservedAlerts))
		alertSeen := make(map[string]struct{}, len(alerts))
		for _, ev := range alerts {
			ev = normalizeEvent(ev)
			if ev.Level != LevelWarn && ev.Level != LevelError {
				continue
			}
			line, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			s := string(line)
			if _, inCore := coreSeen[s]; inCore {
				continue
			}
			if _, dup := alertSeen[s]; dup {
				continue
			}
			alertSeen[s] = struct{}{}
			preserved = append(preserved, s)
		}
		if len(preserved) > maxExportPreservedAlerts {
			preserved = preserved[len(preserved)-maxExportPreservedAlerts:]
		}
		if len(preserved) > 0 {
			fmt.Fprintf(&buf, "\n## Preserved Warnings & Errors (%d)\n", len(preserved))
			for _, line := range preserved {
				buf.WriteString(line)
				buf.WriteByte('\n')
			}
		}
	}
	if len(androidRaw) > 0 {
		fmt.Fprintf(&buf, "\n## Android Native Events (%d)\n", len(androidRaw))
		for _, line := range androidRaw {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	if len(einkProbes) > 0 {
		fmt.Fprintf(&buf, "\n## E-Ink Hardware Probe (%d)\n", len(einkProbes))
		for i, rec := range einkProbes {
			fmt.Fprintf(&buf, "\n### Device %d: %s", i+1, SanitizeToken(rec.DeviceID))
			if label := SanitizeText(rec.Label); label != "" {
				fmt.Fprintf(&buf, " (%s)", label)
			}
			if ts := SanitizeText(rec.UpdatedAt); ts != "" {
				fmt.Fprintf(&buf, " [%s]", ts)
			}
			buf.WriteByte('\n')
			if report := SanitizeMultilineText(rec.Report, maxEinkProbePerEntry); report != "" {
				buf.WriteString(report)
				buf.WriteByte('\n')
			}
		}
	}
	return buf.String()
}

func (r *Recorder) readAllLocked() []Event {
	var out []Event
	for _, p := range []string{r.backupPath, r.eventsPath} {
		out = append(out, parseEventsFile(p)...)
	}
	return out
}

func (r *Recorder) readAllAlertsLocked() []Event {
	var out []Event
	for _, p := range []string{r.backupAlertsPath, r.alertsPath} {
		out = append(out, parseEventsFile(p)...)
	}
	return out
}

func parseEventsFile(path string) []Event {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 128*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev Event
		if json.Unmarshal([]byte(line), &ev) == nil {
			out = append(out, ev)
		}
	}
	return out
}

func readAndroidTailLocked(path string, maxLines int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 128*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			lines = append(lines, SanitizeText(line))
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
}

var allowedMetaKeys = map[string]bool{
	"provider":       true,
	"format":         true,
	"fallbackFormat": true,
	"attempt":        true,
	"maxAttempts":    true,
	"status":         true,
	"sizeBytes":      true,
	"actualBytes":    true,
	"pages":          true,
	"pageNumber":     true,
	"directories":    true,
	"files":          true,
	"series":         true,
	"books":          true,
	"updatedSeries":  true,
	"updatedBooks":   true,
	"matchedSeries":  true,
	"trigger":        true,
	"port":           true,
	"lanEnabled":     true,
	"skipped":        true,
	"reason":         true,
	"dump":           true,
	"seekable":       true,
	"retryAfterMs":   true,
	"httpStatus":     true,
	"kind":           true,
	"phase":          true,
	"mode":           true,
	"allowOnline":    true,
	"total":          true,
	"matched":        true,
	"mapped":         true,
	"unmatched":      true,
	"failed":         true,
	"method":         true,
	"route":          true,
	"sqliteCode":     true,
	"version":        true,
	"proxied":        true,
	"watchCount":     true,
	"watchLimit":     true,
	"targetVersion":  true,
	"layout":         true,
	"backupDb":       true,
}

var allowedMetaEnums = map[string][]string{
	"kind": {"bangumi_archive", "offline_sqlite", "tag_dictionary", "mapping_pack"},
	"phase": {
		"downloading", "indexing", "syncing",
		"release_api", "release_api_fallback", "download",
		"api", "web_redirect", "mirror_json", "checksums",
		"main_db_upgrade", "bangumi_db_upgrade", "extmeta_db_upgrade",
	},
	"mode": {"incremental", "retry_unmatched", "force"},
}

func normalizeEvent(ev Event) Event {
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	switch strings.ToLower(strings.TrimSpace(ev.Level)) {
	case LevelDebug:
		ev.Level = LevelDebug
	case LevelWarn:
		ev.Level = LevelWarn
	case LevelError:
		ev.Level = LevelError
	default:
		ev.Level = LevelInfo
	}
	ev.Component = truncate(SanitizeToken(ev.Component), 40)
	if ev.Component == "" {
		ev.Component = "core"
	}
	ev.Stage = truncate(SanitizeToken(ev.Stage), 48)
	ev.Action = truncate(SanitizeToken(ev.Action), 48)
	ev.Code = truncate(SanitizeToken(ev.Code), 64)
	ev.CorrelationID = truncate(SanitizeToken(ev.CorrelationID), 64)
	ev.Detail = truncate(SanitizeText(ev.Detail), 300)

	if len(ev.Meta) > 0 {
		clean := make(map[string]any, len(ev.Meta))
		for k, v := range ev.Meta {
			if !allowedMetaKeys[k] {
				continue
			}
			if values, ok := allowedMetaEnums[k]; ok {
				if token, ok := v.(string); ok && slices.Contains(values, token) {
					clean[k] = token
				}
				continue
			}
			switch val := v.(type) {
			case string:
				clean[k] = truncate(SanitizeText(val), 120)
			case int, int32, int64, uint, uint32, uint64, float32, float64, bool:
				clean[k] = val
			default:
				clean[k] = truncate(SanitizeText(fmt.Sprint(val)), 120)
			}
		}
		if len(clean) > 0 {
			ev.Meta = clean
		} else {
			ev.Meta = nil
		}
	}
	return ev
}

var (
	reURL                 = regexp.MustCompile(`(?i)\b(?:https?|socks5h?|content|file)://[^\s"'<>]+`)
	reBearer              = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9+/=._~-]{6,}`)
	reSecretParam         = regexp.MustCompile(`(?i)\b(token|password|passwd|secret|apikey|api_key|cookie|authorization|session|uid|cid|seid|kid|feedback_code|feedbackcode)\s*[:=]\s*[^\s,;'"&]+`)
	reFeedbackCode        = regexp.MustCompile(`(?i)MAFB(?:-[A-Z0-9-]{12,48}|[ \t._-]*[0-9A-HJKMNP-TV-Z]{24}|(?:[ \t._-]+[0-9A-HJKMNP-TV-Z]{6}){4})`)
	reFeedbackCodeCompact = regexp.MustCompile(`(?i)MAFB(?:[ \t._-]*[0-9A-HJKMNP-TV-Z]{6}){4}`)
	reUnixPath            = regexp.MustCompile(`/(?:home|Users|storage|sdcard|mnt|Volumes|data/user|data/data|var|etc|root|srv|opt|tmp)/[^\s"'<>:,;)]+`)
	reWinPath             = regexp.MustCompile(`(?i)\b[a-z]:\\[^\s"'<>:,;)]+`)
	reIPv6                = regexp.MustCompile(`\[[0-9a-fA-F:.]+(?:%[A-Za-z0-9_.-]+)?\](?::\d{1,5})?|(?:[0-9a-fA-F]{0,4}:){2,7}[0-9a-fA-F:.]*(?:%[A-Za-z0-9_.-]+)?`)
	reIPv4                = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b`)
)

func isASCIIWordByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func redactIPv6(s string) string {
	locs := reIPv6.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		token := s[start:end]
		replacement := token
		if strings.HasPrefix(token, "[") {
			if closeIdx := strings.IndexByte(token, ']'); closeIdx > 1 {
				inner := token[1:closeIdx]
				if addr, err := netip.ParseAddr(inner); err == nil && addr.Is6() && !addr.IsLoopback() && !addr.IsUnspecified() {
					replacement = "[redacted-ip]"
				}
			}
		} else {
			prefix := ""
			suffix := ""
			core := token
			if strings.HasPrefix(core, ":") && !strings.HasPrefix(core, "::") {
				prefix = ":"
				core = core[1:]
			}
			// Reject bare matches embedded inside alphanumeric words unless separated by a peeled single ':'.
			wordBefore := start > 0 && isASCIIWordByte(s[start-1]) && prefix == ""
			if wordBefore {
				if idx := strings.IndexByte(core, ':'); idx > 0 && idx+1 < len(core) && core[idx+1] != ':' {
					prefix = core[:idx+1]
					core = core[idx+1:]
					wordBefore = false
				}
			}
			wordAfter := end < len(s) && isASCIIWordByte(s[end])
			if wordAfter {
				if lastColon := strings.LastIndexByte(core, ':'); lastColon > 0 && core[lastColon-1] != ':' {
					suffix = core[lastColon:]
					core = core[:lastColon]
					wordAfter = false
				}
			}
			if !wordBefore && !wordAfter {
				addr, err := netip.ParseAddr(core)
				if err != nil && strings.HasSuffix(core, ":") && !strings.HasSuffix(core, "::") {
					suffix = ":" + suffix
					addr, err = netip.ParseAddr(core[:len(core)-1])
				}
				if err == nil && addr.Is6() && !addr.IsLoopback() && !addr.IsUnspecified() {
					replacement = prefix + "[redacted-ip]" + suffix
				}
			}
		}
		out.WriteString(s[last:start])
		out.WriteString(replacement)
		last = end
	}
	out.WriteString(s[last:])
	return out.String()
}

// SanitizeText scrubs URLs, credentials, tokens, feedback codes, private paths, and raw IPs from free-form error text.
func SanitizeText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = reURL.ReplaceAllString(s, "[redacted-url]")
	s = reBearer.ReplaceAllString(s, "$1 [redacted]")
	s = reSecretParam.ReplaceAllString(s, "$1=[redacted]")
	s = reFeedbackCode.ReplaceAllString(s, "[redacted-feedback-code]")
	s = reFeedbackCodeCompact.ReplaceAllString(s, "[redacted-feedback-code]")
	s = reUnixPath.ReplaceAllString(s, "[redacted-path]")
	s = reWinPath.ReplaceAllString(s, "[redacted-path]")
	s = redactIPv6(s)
	s = reIPv4.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, "127.0.0.1") || strings.HasPrefix(m, "0.0.0.0") {
			return m
		}
		return "[redacted-ip]"
	})
	return strings.TrimSpace(s)
}

func SanitizeToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	const redactedFeedbackCode = "[redacted-feedback-code]"
	scrub := func(part string) string {
		var b strings.Builder
		b.Grow(len(part))
		for _, r := range part {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
				r == '_' || r == '-' || r == '.' || r == ':' {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	var out strings.Builder
	out.Grow(len(s))
	last := 0
	for _, loc := range reFeedbackCode.FindAllStringIndex(s, -1) {
		out.WriteString(scrub(s[last:loc[0]]))
		out.WriteString(redactedFeedbackCode)
		last = loc[1]
	}
	out.WriteString(scrub(s[last:]))
	res := reFeedbackCode.ReplaceAllString(out.String(), redactedFeedbackCode)
	return reFeedbackCodeCompact.ReplaceAllString(res, redactedFeedbackCode)
}

// ClassifyError maps arbitrary Go errors to safe, stable error category codes.
func ClassifyError(err error) string {
	if err == nil {
		return ""
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
		return "TIMEOUT"
	}
	if errors.Is(err, context.Canceled) {
		return "CANCELED"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "DNS_ERROR"
	}
	var classified interface{ DiagnosticCode() string }
	if errors.As(err, &classified) {
		return classified.DiagnosticCode()
	}
	msg := strings.ToLower(SanitizeText(err.Error()))
	switch {
	case strings.Contains(msg, "ssrf"), strings.Contains(msg, "non-public ip"), strings.Contains(msg, "disallowed ip"),
		strings.Contains(msg, "disallowed host"), strings.Contains(msg, "unspecified addresses"):
		return "SSRF_BLOCKED"
	case strings.Contains(msg, "invalid proxy url"):
		return "INVALID_PROXY_URL"
	case strings.Contains(msg, "invalid metadata repository manifest"):
		return "INVALID_METADATA_MANIFEST"
	case strings.Contains(msg, "invalid metadata configuration"):
		return "INVALID_METADATA_CONFIG"
	case strings.Contains(msg, "context canceled"):
		return "CANCELED"
	case strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return "TIMEOUT"
	case strings.Contains(msg, "connection refused"):
		return "CONN_REFUSED"
	case strings.Contains(msg, "connection reset"), strings.Contains(msg, "broken pipe"),
		strings.Contains(msg, "unexpected eof"), msg == "eof",
		strings.Contains(msg, "forcibly closed"), strings.Contains(msg, "wsarecv"), strings.Contains(msg, "wsasend"):
		return "CONN_RESET"
	case strings.Contains(msg, "no such host"):
		return "DNS_ERROR"
	case strings.Contains(msg, "x509"), strings.Contains(msg, "tls"):
		return "TLS_ERROR"
	case strings.Contains(msg, "checksum mismatch"), strings.Contains(msg, "sha256 mismatch"):
		return "CHECKSUM_MISMATCH"
	case strings.Contains(msg, "401"), strings.Contains(msg, "403"), strings.Contains(msg, "auth"):
		return "AUTH_FAILED"
	case strings.Contains(msg, "404"), strings.Contains(msg, "not found"), strings.Contains(msg, "no such file"):
		return "NOT_FOUND"
	case strings.Contains(msg, "429"):
		return "RATE_LIMITED"
	case strings.Contains(msg, "range"):
		return "RANGE_ERROR"
	case strings.Contains(msg, "solid rar"):
		return "SOLID_RAR"
	case strings.Contains(msg, "encrypted"):
		return "ENCRYPTED_ARCHIVE"
	case strings.Contains(msg, "random access"):
		return "SAF_NON_SEEKABLE"
	case strings.Contains(msg, "zip"):
		return "ZIP_ERROR"
	case strings.Contains(msg, "rar"):
		return "RAR_ERROR"
	case strings.Contains(msg, "database is locked"), strings.Contains(msg, "sqlite"):
		return "DB_ERROR"
	default:
		return "ERROR"
	}
}

func truncate(s string, maxLen int) string {
	return truncateUTF8Bytes(s, maxLen)
}
