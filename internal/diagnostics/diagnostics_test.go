package diagnostics

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSanitizeTextRedactsSensitiveValues(t *testing.T) {
	input := `GET http://user:pass@192.168.1.50:19798/dav/secret/book.cbz failed: Bearer abcdef1234567890 cookie=fk115_session=xyz123 path=/home/alice/private/manga.zip win=C:\Users\alice\comic.cbz`
	got := SanitizeText(input)
	for _, leaked := range []string{"user:pass", "192.168.1.50", "/dav/secret", "abcdef1234567890", "xyz123", "/home/alice", `C:\Users\alice`} {
		if strings.Contains(got, leaked) {
			t.Fatalf("sanitized text leaked %q: %s", leaked, got)
		}
	}
	if !strings.Contains(got, "[redacted-url]") || !strings.Contains(got, "[redacted-path]") {
		t.Fatalf("expected redaction markers in %q", got)
	}
	// Loopback stays readable for local diagnostics.
	if out := SanitizeText("listening on 127.0.0.1:25600"); !strings.Contains(out, "127.0.0.1:25600") {
		t.Fatalf("expected loopback address preserved, got %q", out)
	}
}

func TestRecorderConciseVerboseRotationAndExport(t *testing.T) {
	dir := t.TempDir()
	rec, err := New(dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.maxFileBytes = 512

	// Concise mode drops verbose/debug and non-lifecycle info events.
	rec.Record(Event{Level: LevelInfo, Component: "archive", Stage: "page_read", Detail: "dropped in concise"})
	rec.RecordVerbose(Event{Level: LevelDebug, Component: "webdav", Stage: "range", Detail: "dropped verbose"})
	rec.Record(Event{
		Level:     LevelError,
		Component: "webdav",
		Stage:     "range",
		Code:      "TIMEOUT",
		Detail:    "request to https://user:secret@nas.local/dav/file.cbz timed out",
		Meta: map[string]any{
			"provider":   "webdav",
			"secretKey":  "MUST_NOT_APPEAR",
			"httpStatus": 504,
		},
	})

	events := rec.Recent(50)
	if len(events) != 1 {
		t.Fatalf("expected 1 concise event, got %d: %+v", len(events), events)
	}
	if _, leaked := events[0].Meta["secretKey"]; leaked {
		t.Fatalf("unlisted meta key should be stripped: %+v", events[0].Meta)
	}
	if strings.Contains(events[0].Detail, "secret") || strings.Contains(events[0].Detail, "nas.local") {
		t.Fatalf("detail leaked url/secret: %s", events[0].Detail)
	}

	// Enable verbose mode and force rotation.
	rec.SetVerbose(true)
	for i := 0; i < 25; i++ {
		rec.RecordVerbose(Event{
			Level:      LevelDebug,
			Component:  "archive",
			Stage:      "page_read",
			DurationMs: int64(i + 1),
			Meta:       map[string]any{"pageNumber": i + 1, "format": "zip"},
		})
	}
	if _, err := os.Stat(rec.backupPath); err != nil {
		t.Fatalf("expected backup rotation file to exist: %v", err)
	}

	// Write a simulated Android native log file and verify ExportText merges & sanitizes it.
	androidLog := filepath.Join(rec.Dir(), androidEventsFileName)
	if err := os.WriteFile(androidLog, []byte(`{"stage":"android_saf","detail":"failed content://com.android.externalstorage/tree/123"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write android log: %v", err)
	}
	exported := rec.ExportText(100)
	if !strings.Contains(exported, "## Core Events") || !strings.Contains(exported, "## Android Native Events") {
		t.Fatalf("export missing sections:\n%s", exported)
	}
	if strings.Contains(exported, "com.android.externalstorage") {
		t.Fatalf("android URI leaked in export:\n%s", exported)
	}

	if err := rec.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if got := rec.Recent(50); len(got) != 0 {
		t.Fatalf("expected 0 events after Clear, got %d", len(got))
	}
}

func TestWriteStartupFailure(t *testing.T) {
	dir := t.TempDir()
	WriteStartupFailure(dir, "server", "startup", errors.New("listen tcp 0.0.0.0:25600: bind: address already in use"))
	rec, err := New(dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events := rec.Recent(10)
	if len(events) != 1 || events[0].Stage != "startup" || events[0].Level != LevelError {
		t.Fatalf("unexpected startup failure event: %+v", events)
	}
}

func TestClassifySSRFError(t *testing.T) {
	for _, message := range []string{
		"SSRF_BLOCKED", "target resolved to a non-public IP", "disallowed IP",
		"disallowed host", "DNS returned only unspecified addresses",
	} {
		if code := ClassifyError(errors.New(message)); code != "SSRF_BLOCKED" {
			t.Errorf("ClassifyError(%q) = %q, want SSRF_BLOCKED", message, code)
		}
	}
}

func TestClassifyErrorIgnoresURLKeywords(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "sqlite filename in URL does not trigger DB_ERROR",
			err:  &url.Error{Op: "Get", URL: "https://example.test/source.sqlite", Err: errors.New("http: server gave HTTP response to HTTPS client")},
			want: "ERROR",
		},
		{
			name: "zip and 404 in URL do not misclassify connection reset",
			err:  &url.Error{Op: "Get", URL: "https://example.test/404/archive.zip", Err: errors.New("connection reset by peer")},
			want: "CONN_RESET",
		},
		{
			name: "auth in URL does not hide SSRF_BLOCKED",
			err:  &url.Error{Op: "Get", URL: "https://example.test/auth/repo.json", Err: errors.New("request blocked by SSRF policy")},
			want: "SSRF_BLOCKED",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyError(tc.err); got != tc.want {
				t.Errorf("ClassifyError(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestRecorderKeepsExtmetaLifecycleWithSafeEnums(t *testing.T) {
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	rec.Record(Event{Level: LevelInfo, Component: "extmeta", Stage: "extmeta_repo", Action: "subscribe"})
	rec.Record(Event{
		Level: LevelInfo, Component: "extmeta", Stage: "extmeta_sync", Action: "sync",
		Meta: map[string]any{"kind": "offline_sqlite", "phase": "indexing", "skipped": false},
	})
	rec.Record(Event{
		Level: LevelInfo, Component: "extmeta", Stage: "extmeta_sync", Action: "sync",
		Meta: map[string]any{"kind": "fixture-secret", "phase": "fc00::1", "skipped": true},
	})
	events := rec.Recent(10)
	if len(events) != 3 || events[0].Stage != "extmeta_repo" || events[1].Stage != "extmeta_sync" ||
		events[1].Meta["kind"] != "offline_sqlite" || events[1].Meta["phase"] != "indexing" ||
		len(events[2].Meta) != 1 || events[2].Meta["skipped"] != true {
		t.Fatalf("unexpected concise metadata diagnostics: %+v", events)
	}
}

func TestSanitizeFeedbackCodeAllChannels(t *testing.T) {
	const (
		upperCode      = "MAFB-234567-89ABCD-EFGHJK-MNPQRS"
		lowerCode      = "mafb-234567-89abcd-efghjk-mnpqrs"
		shortCode      = "MAFB-234567-89ABCD"
		canonicalUpper = "MAFB23456789ABCDEFGHJKMNPQRS"
		canonicalLower = "mafb23456789abcdefghjkmnpqrs"
		spacedGroups   = "MAFB 234567 89ABCD EFGHJK MNPQRS"
		spacedPrefix   = "MAFB 23456789ABCDEFGHJKMNPQRS"
	)

	t.Run("SanitizeText", func(t *testing.T) {
		input := "header=" + upperCode +
			" lower=" + lowerCode +
			" compact=" + canonicalUpper +
			" compactLower=" + canonicalLower +
			" spaced=" + spacedGroups +
			" spacedPrefix=" + spacedPrefix +
			" feedback_code=rawsecret123 feedbackcode:anotherSecret99"
		got := SanitizeText(input)
		for _, leaked := range []string{
			upperCode, lowerCode, canonicalUpper, canonicalLower, spacedGroups, spacedPrefix,
			"234567-89ABCD", "234567-89abcd", "23456789ABCD", "23456789abcd", "rawsecret123", "anotherSecret99",
		} {
			if strings.Contains(got, leaked) {
				t.Fatalf("SanitizeText leaked %q in %q", leaked, got)
			}
		}
		if strings.Count(got, "[redacted-feedback-code]") != 6 {
			t.Fatalf("expected 6 feedback code redaction markers, got %q", got)
		}
		if !strings.Contains(got, "feedback_code=[redacted]") || !strings.Contains(got, "feedbackcode=[redacted]") {
			t.Fatalf("expected secret param redaction markers, got %q", got)
		}
	})

	t.Run("SanitizeToken", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{upperCode, "[redacted-feedback-code]"},
			{lowerCode, "[redacted-feedback-code]"},
			{canonicalUpper, "[redacted-feedback-code]"},
			{canonicalLower, "[redacted-feedback-code]"},
			{spacedGroups, "[redacted-feedback-code]"},
			{"err:" + upperCode, "err:[redacted-feedback-code]"},
			{"err:" + canonicalUpper, "err:[redacted-feedback-code]"},
			{"prefix " + shortCode, "prefix[redacted-feedback-code]"},
			{"MAFB-2345!67-89ABCD-EFGHJK-MNPQRS", "[redacted-feedback-code]"},
			{"MAFB2345!6789ABCDEFGHJKMNPQRS", "[redacted-feedback-code]"},
			{"normal_code-200:ok.v1", "normal_code-200:ok.v1"},
		}
		for _, tc := range cases {
			got := SanitizeToken(tc.in)
			if got != tc.want {
				t.Errorf("SanitizeToken(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("SanitizeMultilineText", func(t *testing.T) {
		multi := "line1 ok\nline2 " + upperCode + "\nline3 feedback_code=secret_abc&x=1\nline4 " + lowerCode + "\nline5 " + canonicalUpper + "\nline6 " + spacedGroups
		got := SanitizeMultilineText(multi, 4096)
		for _, leaked := range []string{upperCode, lowerCode, canonicalUpper, spacedGroups, "secret_abc", "234567"} {
			if strings.Contains(got, leaked) {
				t.Fatalf("SanitizeMultilineText leaked %q in %q", leaked, got)
			}
		}
		if strings.Count(got, "[redacted-feedback-code]") != 4 {
			t.Fatalf("expected 4 redacted feedback codes in multiline output: %q", got)
		}
		if !strings.Contains(got, "feedback_code=[redacted]") {
			t.Fatalf("expected feedback_code param redaction in multiline output: %q", got)
		}
		if strings.Count(got, "\n") != 5 {
			t.Fatalf("expected newline boundaries preserved, got %q", got)
		}
	})

	t.Run("ExportText", func(t *testing.T) {
		rec, err := New(t.TempDir(), true)
		if err != nil {
			t.Fatal(err)
		}
		rec.Record(Event{
			Level:         LevelError,
			Component:     "feedback",
			Stage:         "verify",
			Code:          canonicalUpper,
			CorrelationID: lowerCode,
			Detail:        "verify failed for " + upperCode + " canonical=" + canonicalLower + " query feedback_code=mycode999",
			Meta:          map[string]any{"reason": spacedGroups},
		})
		androidLog := filepath.Join(rec.Dir(), androidEventsFileName)
		if err := os.WriteFile(androidLog, []byte("android event "+upperCode+" compact="+canonicalUpper+" feedbackcode=xyz123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := rec.SaveEinkProbe(upperCode, "Device "+canonicalLower, "prop=ok\ncode="+upperCode+"\ncompact="+canonicalUpper+"\nfeedback_code=probeSecret"); err != nil {
			t.Fatal(err)
		}

		exported := rec.ExportText(200)
		for _, leaked := range []string{upperCode, lowerCode, canonicalUpper, canonicalLower, spacedGroups, "234567", "mycode999", "xyz123", "probeSecret"} {
			if strings.Contains(exported, leaked) {
				t.Fatalf("ExportText leaked %q:\n%s", leaked, exported)
			}
		}
		if !strings.Contains(exported, "[redacted-feedback-code]") {
			t.Fatalf("ExportText missing [redacted-feedback-code]:\n%s", exported)
		}
	})
}

func TestStatusMaxTotalBytesIncludesSidecarFiles(t *testing.T) {
	rec, err := New(t.TempDir(), true)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Default budget accounts for events.jsonl + events.jsonl.1 + alerts.jsonl + alerts.jsonl.1 + android-events.jsonl + eink-probe.txt.
	wantDefaultMax := int64(MaxFileBytes*2 + MaxAlertsFileBytes*2 + MaxAndroidEventsBytes + MaxEinkProbeBytes)
	if st := rec.Status(); st.MaxTotalBytes != wantDefaultMax {
		t.Fatalf("default MaxTotalBytes = %d, want %d", st.MaxTotalBytes, wantDefaultMax)
	}

	// Use a small maxFileBytes so filling primary + backup + Android + E-Ink easily exceeds maxFileBytes*2
	// while remaining strictly within Status().MaxTotalBytes.
	rec.maxFileBytes = 4096
	for i := range 60 {
		rec.RecordVerbose(Event{
			Level:     LevelInfo,
			Component: "diagnostics",
			Stage:     "budget_test",
			Detail:    strings.Repeat("x", 180),
			Meta:      map[string]any{"attempt": i},
		})
	}
	if _, err := os.Stat(rec.backupPath); err != nil {
		t.Fatalf("expected rotated backup file to exist: %v", err)
	}

	androidLog := filepath.Join(rec.Dir(), androidEventsFileName)
	if err := os.WriteFile(androidLog, bytes.Repeat([]byte("a"), MaxAndroidEventsBytes), 0o600); err != nil {
		t.Fatalf("write android log: %v", err)
	}
	for _, dev := range []string{"eink-dev-1", "eink-dev-2", "eink-dev-3"} {
		if err := rec.SaveEinkProbe(dev, "Label "+dev, strings.Repeat("prop=val\n", 6000)); err != nil {
			t.Fatalf("SaveEinkProbe(%s): %v", dev, err)
		}
	}

	st := rec.Status()
	wantMax := rec.maxFileBytes*2 + MaxAlertsFileBytes*2 + MaxAndroidEventsBytes + MaxEinkProbeBytes
	if st.MaxTotalBytes != wantMax {
		t.Fatalf("MaxTotalBytes = %d, want %d", st.MaxTotalBytes, wantMax)
	}
	if !st.HasAndroidLog || !st.HasEinkProbe {
		t.Fatalf("expected HasAndroidLog=true and HasEinkProbe=true, got %+v", st)
	}
	if st.TotalBytes <= rec.maxFileBytes*2 {
		t.Fatalf("expected TotalBytes (%d) to exceed main-only budget (%d) when sidecars exist", st.TotalBytes, rec.maxFileBytes*2)
	}
	if st.TotalBytes > st.MaxTotalBytes {
		t.Fatalf("TotalBytes (%d) exceeded MaxTotalBytes (%d)", st.TotalBytes, st.MaxTotalBytes)
	}
}

func TestSanitizeFeedbackCodeUnderscoreAndSymbolConcatenation(t *testing.T) {
	const (
		dashedUpper  = "MAFB-234567-89ABCD-EFGHJK-MNPQRS"
		dashedLower  = "mafb-234567-89abcd-efghjk-mnpqrs"
		compactUpper = "MAFB23456789ABCDEFGHJKMNPQRS"
		compactLower = "mafb23456789abcdefghjkmnpqrs"
		spacedUpper  = "MAFB 234567 89ABCD EFGHJK MNPQRS"
	)

	textCases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "underscore wrapped dashed upper",
			in:   "err_" + dashedUpper + "_v1",
			want: "err_[redacted-feedback-code]_v1",
		},
		{
			name: "underscore wrapped dashed lower",
			in:   "err_" + dashedLower + "_v1",
			want: "err_[redacted-feedback-code]_v1",
		},
		{
			name: "underscore wrapped compact upper",
			in:   "backup_" + compactUpper + "_log",
			want: "backup_[redacted-feedback-code]_log",
		},
		{
			name: "underscore wrapped compact lower",
			in:   "backup_" + compactLower + "_log",
			want: "backup_[redacted-feedback-code]_log",
		},
		{
			name: "underscore wrapped spaced",
			in:   "ctx_" + spacedUpper + "_tail",
			want: "ctx_[redacted-feedback-code]_tail",
		},
		{
			name: "mixed compact hyphenated upper",
			in:   "code=MAFBABCDEF-ABCDEF-ABCDEF-ABCDEF done",
			want: "code=[redacted-feedback-code] done",
		},
		{
			name: "mixed compact hyphenated lower",
			in:   "code=mafbabcdef-abcdef-abcdef-abcdef done",
			want: "code=[redacted-feedback-code] done",
		},
		{
			name: "underscore separated upper",
			in:   "code=MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF done",
			want: "code=[redacted-feedback-code] done",
		},
		{
			name: "underscore separated lower",
			in:   "code=mafb_abcdef_abcdef_abcdef_abcdef done",
			want: "code=[redacted-feedback-code] done",
		},
		{
			name: "dot separated upper",
			in:   "code=MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF done",
			want: "code=[redacted-feedback-code] done",
		},
		{
			name: "dot separated lower",
			in:   "code=mafb.abcdef.abcdef.abcdef.abcdef done",
			want: "code=[redacted-feedback-code] done",
		},
		{
			name: "ordinary text with MAFB prefix untouched",
			in:   "module MAFB_HANDLER_123 returned MAFB-12345 and pkg.mafb.service.v1 ok",
			want: "module MAFB_HANDLER_123 returned MAFB-12345 and pkg.mafb.service.v1 ok",
		},
	}
	for _, tc := range textCases {
		t.Run("SanitizeText/"+tc.name, func(t *testing.T) {
			if got := SanitizeText(tc.in); got != tc.want {
				t.Fatalf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	tokenCases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "symbol concat compact with prefix",
			in:   "err MAFB2345!6789ABCDEFGHJKMNPQRS",
			want: "err[redacted-feedback-code]",
		},
		{
			name: "symbol concat dashed with prefix",
			in:   "err MAFB-2345!67-89ABCD-EFGHJK-MNPQRS",
			want: "err[redacted-feedback-code]",
		},
		{
			name: "symbol concat mixed space and hyphen",
			in:   "err MAFB 2345!67-89ABCD EFGHJK-MNPQRS",
			want: "err[redacted-feedback-code]",
		},
		{
			name: "underscore wrapped dashed token",
			in:   "err_" + dashedUpper + "_v1",
			want: "err_[redacted-feedback-code]_v1",
		},
		{
			name: "underscore wrapped compact token",
			in:   "backup_" + compactUpper + "_log",
			want: "backup_[redacted-feedback-code]_log",
		},
		{
			name: "mixed compact hyphenated token",
			in:   "err:MAFBABCDEF-ABCDEF-ABCDEF-ABCDEF",
			want: "err:[redacted-feedback-code]",
		},
		{
			name: "underscore separated token",
			in:   "err:MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF",
			want: "err:[redacted-feedback-code]",
		},
		{
			name: "dot separated token",
			in:   "err:MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF",
			want: "err:[redacted-feedback-code]",
		},
		{
			name: "ordinary token untouched",
			in:   "normal_MAFB_token-200:ok.v1",
			want: "normal_MAFB_token-200:ok.v1",
		},
	}
	for _, tc := range tokenCases {
		t.Run("SanitizeToken/"+tc.name, func(t *testing.T) {
			if got := SanitizeToken(tc.in); got != tc.want {
				t.Fatalf("SanitizeToken(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRecorderAlertsVaultSurvivesFloodRotationDedupSanitizeAndClear(t *testing.T) {
	dir := t.TempDir()
	rec, err := New(dir, true)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.maxFileBytes = 512
	rec.maxAlertsBytes = 768

	// Record early high-priority warn/error alerts that will be flushed out of events.jsonl by verbose debug flood.
	rec.Record(Event{
		Level:     LevelWarn,
		Component: "http",
		Stage:     "db_query",
		Action:    "timeout",
		Code:      "REQUEST_TIMEOUT",
		Status:    504,
		Detail:    "database query exceeded deadline",
		Meta:      map[string]any{"method": "GET", "route": "/admin/api/status"},
	})
	rec.Record(Event{
		Level:     LevelError,
		Component: "http",
		Stage:     "db_query",
		Action:    "error",
		Code:      "DATABASE_ERROR",
		Status:    500,
		Detail:    "internal database error",
		Meta:      map[string]any{"method": "GET", "route": "/admin/api/cache", "sqliteCode": 5},
	})
	// When alerts are still inside Core Events, ExportText must NOT duplicate them into Preserved Warnings & Errors.
	earlyExport := rec.ExportText(100)
	if strings.Contains(earlyExport, "## Preserved Warnings & Errors") {
		t.Fatalf("expected no duplicate preserved alerts while events are still in Core Events:\n%s", earlyExport)
	}
	if !strings.Contains(earlyExport, `"route":"/admin/api/status"`) || !strings.Contains(earlyExport, `"sqliteCode":5`) {
		t.Fatalf("expected allowedMetaKeys method/route/sqliteCode preserved:\n%s", earlyExport)
	}

	// Flood events.jsonl with info/debug entries so events.jsonl rotates multiple times and evicts the early alerts.
	for i := range 60 {
		rec.RecordVerbose(Event{
			Level:     LevelDebug,
			Component: "archive",
			Stage:     "page_read",
			Detail:    strings.Repeat("v", 120),
			Meta:      map[string]any{"pageNumber": i + 1},
		})
	}
	// Record one recent alert that stays in Core Events to verify deduplication.
	rec.Record(Event{
		Level:     LevelWarn,
		Component: "http",
		Stage:     "db_query",
		Action:    "timeout",
		Code:      "RECENT_IN_CORE",
		Status:    504,
		Detail:    "recent timeout still in core window",
		Meta:      map[string]any{"method": "GET", "route": "/admin/api/libraries"},
	})

	exported := rec.ExportText(50)
	if !strings.Contains(exported, "## Preserved Warnings & Errors (2)") {
		t.Fatalf("expected 2 preserved alerts after verbose flood, got:\n%s", exported)
	}
	coreIdx := strings.Index(exported, "## Core Events")
	preservedIdx := strings.Index(exported, "## Preserved Warnings & Errors")
	if coreIdx < 0 || preservedIdx <= coreIdx {
		t.Fatalf("expected Preserved Warnings & Errors section after Core Events:\n%s", exported)
	}
	preservedSection := exported[preservedIdx:]
	if !strings.Contains(preservedSection, `"code":"REQUEST_TIMEOUT"`) || !strings.Contains(preservedSection, `"code":"DATABASE_ERROR"`) {
		t.Fatalf("preserved section missing evicted alerts:\n%s", preservedSection)
	}
	if strings.Contains(preservedSection, `"code":"RECENT_IN_CORE"`) {
		t.Fatalf("recent alert already in Core Events must be deduplicated from Preserved section:\n%s", preservedSection)
	}

	// Verify alerts.jsonl rotation (alerts.jsonl.1) + 100-entry export cap + sanitization on read.
	for i := range 120 {
		rec.Record(Event{
			Level:     LevelError,
			Component: "http",
			Stage:     "db_query",
			Code:      "ALERT_ROTATE",
			Detail:    "failed with MAFB-234567-89ABCD-EFGHJK-MNPQRS and /home/alice/secret.db",
			Meta:      map[string]any{"attempt": i},
		})
	}
	if _, err := os.Stat(rec.backupAlertsPath); err != nil {
		t.Fatalf("expected alerts.jsonl.1 rotation file to exist: %v", err)
	}
	// Inject an unsanitized line directly into alerts.jsonl to verify ExportText re-sanitizes on export.
	f, err := os.OpenFile(rec.alertsPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open alerts.jsonl: %v", err)
	}
	_, _ = f.WriteString(`{"ts":"2026-01-01T00:00:00Z","level":"error","component":"http","stage":"db_query","code":"RAW_LEAK","detail":"Bearer supersecret999 http://u:p@10.0.0.8/secret","meta":{"secret":"nope","route":"/admin/api/status"}}` + "\n")
	_ = f.Close()

	// Flood events.jsonl again so all alerts are outside Core Events.
	for i := range 40 {
		rec.RecordVerbose(Event{Level: LevelDebug, Component: "archive", Stage: "page_read", Detail: strings.Repeat("z", 120), Meta: map[string]any{"pageNumber": i}})
	}
	rec.maxAlertsBytes = MaxAlertsFileBytes
	capExport := rec.ExportText(10)
	for _, leaked := range []string{"MAFB-234567-89ABCD-EFGHJK-MNPQRS", "/home/alice/secret.db", "supersecret999", "10.0.0.8", `"secret":"nope"`} {
		if strings.Contains(capExport, leaked) {
			t.Fatalf("ExportText leaked %q from alerts vault:\n%s", leaked, capExport)
		}
	}
	if pIdx := strings.Index(capExport, "## Preserved Warnings & Errors ("); pIdx >= 0 {
		lines := strings.Split(strings.TrimSpace(capExport[pIdx:]), "\n")
		// Header + at most 100 event lines.
		if len(lines)-1 > maxExportPreservedAlerts {
			t.Fatalf("preserved alerts exceeded cap %d: got %d", maxExportPreservedAlerts, len(lines)-1)
		}
	} else {
		t.Fatalf("expected Preserved Warnings & Errors section:\n%s", capExport)
	}

	st := rec.Status()
	if st.TotalBytes == 0 {
		t.Fatalf("expected non-zero TotalBytes before Clear")
	}
	if err := rec.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	for _, p := range []string{rec.eventsPath, rec.backupPath, rec.alertsPath, rec.backupAlertsPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after Clear, stat err=%v", p, err)
		}
	}
}

func TestSanitizeTextIPv6AndExemptions(t *testing.T) {
	redactedCases := []struct {
		in     string
		leaked string
	}{
		{"dial tcp [240e:390:1234:5678::1]:25600: i/o timeout", "240e:390:1234:5678::1"},
		{"peer 240e:390:1234:5678::42 closed", "240e:390:1234:5678::42"},
		{"read tcp 2001:db8:85a3:0:0:8a2e:370:7334: connection reset", "2001:db8"},
		{"dial tcp [::ffff:203.0.113.9]:443: refused", "203.0.113.9"},
		{"host:240e:390::9 failed", "240e:390::9"},
		{"remote:240e:390:1234::9", "240e:390:1234::9"},
		{"ipv6:240e:390:1234::9", "240e:390:1234::9"},
		{"tcp6:240e:390:1234::9", "240e:390:1234::9"},
		{"source:240e:390:1234::9", "240e:390:1234::9"},
		{"240e:390::9:failed", "240e:390::9"},
		{"ipv6:240e:390::9:failed", "240e:390::9"},
		{"link-local [fe80::1%eth0]:8080 refused", "fe80::1"},
		{"ula fd12:3456:789a::1 unreachable", "fd12:3456:789a::1"},
	}
	for _, tc := range redactedCases {
		got := SanitizeText(tc.in)
		if strings.Contains(got, tc.leaked) {
			t.Errorf("SanitizeText(%q) leaked %q: %q", tc.in, tc.leaked, got)
		}
		if !strings.Contains(got, "[redacted-ip]") {
			t.Errorf("SanitizeText(%q) = %q, want [redacted-ip]", tc.in, got)
		}
	}

	exactCases := []struct {
		in   string
		want string
	}{
		{"remote:240e:390:1234::9", "remote:[redacted-ip]"},
		{"ipv6:240e:390:1234::9", "ipv6:[redacted-ip]"},
		{"tcp6:240e:390:1234::9", "tcp6:[redacted-ip]"},
		{"source:240e:390:1234::9", "source:[redacted-ip]"},
		{"240e:390::9:failed", "[redacted-ip]:failed"},
		{"ipv6:240e:390::9:failed", "ipv6:[redacted-ip]:failed"},
	}
	for _, tc := range exactCases {
		if got := SanitizeText(tc.in); got != tc.want {
			t.Errorf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	preservedCases := []struct {
		in   string
		want string
	}{
		{"listening on [::1]:25600", "[::1]:25600"},
		{"loopback ::1 ok", "::1"},
		{"bind [::]:25600", "[::]:25600"},
		{"unspecified :: ok", "::"},
		{"at 2026-12-12T12:34:56Z done", "12:34:56"},
		{"duration 12:34:56 elapsed", "12:34:56"},
		{"colon token abc:def:123 ok", "abc:def:123"},
		{"ident g240e::1 stays", "g240e::1"},
	}
	for _, tc := range preservedCases {
		got := SanitizeText(tc.in)
		if !strings.Contains(got, tc.want) {
			t.Errorf("SanitizeText(%q) = %q, want %q preserved", tc.in, got, tc.want)
		}
	}
}

func TestTruncateUTF8RuneSafe(t *testing.T) {
	zh := strings.Repeat("中文日志测试", 60) // 18 bytes * 60 = 1080 bytes
	for _, limit := range []int{0, 1, 2, 3, 4, 5, 10, 120, 300} {
		got := truncate(zh, limit)
		if len(got) > limit {
			t.Fatalf("truncate(limit=%d) len=%d > limit", limit, len(got))
		}
		if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
			t.Fatalf("truncate(limit=%d) produced invalid UTF-8 / replacement rune: %q", limit, got)
		}
	}
	// Verify normalizeEvent Detail (300-byte limit) never splits Chinese runes.
	ev := normalizeEvent(Event{
		Level:     LevelWarn,
		Component: "http",
		Stage:     "db_query",
		Detail:    strings.Repeat("汉", 150), // 450 bytes -> must cut cleanly at 300 bytes (100 runes)
	})
	if !utf8.ValidString(ev.Detail) || strings.ContainsRune(ev.Detail, utf8.RuneError) || len(ev.Detail) != 300 {
		t.Fatalf("normalized Detail invalid UTF-8 or wrong byte len=%d: %q", len(ev.Detail), ev.Detail)
	}
}

func TestExportTextNormalizesCoreEventsAndDedupsWithAlerts(t *testing.T) {
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Write an identical historical unsanitized line to both events.jsonl and alerts.jsonl
	// containing a public IPv6 and unlisted meta key to simulate logs persisted before rule upgrades.
	rawLine := `{"ts":"2026-01-01T00:00:00Z","level":"error","component":"http","stage":"db_query","code":"DB_ERR","detail":"dial tcp [240e:390:1234::9]:25600 failed","meta":{"secret":"drop-me","route":"/admin/api/status"}}` + "\n"
	if err := os.WriteFile(rec.eventsPath, []byte(rawLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rec.alertsPath, []byte(rawLine), 0o600); err != nil {
		t.Fatal(err)
	}

	exported := rec.ExportText(50)
	for _, leaked := range []string{"240e:390:1234::9", "drop-me"} {
		if strings.Contains(exported, leaked) {
			t.Fatalf("ExportText leaked %q from historical Core Events:\n%s", leaked, exported)
		}
	}
	if !strings.Contains(exported, "[redacted-ip]") {
		t.Fatalf("ExportText did not re-sanitize IPv6 in Core Events:\n%s", exported)
	}
	if strings.Contains(exported, "## Preserved Warnings & Errors") {
		t.Fatalf("duplicate alert matching normalized Core Event must be deduped:\n%s", exported)
	}

	// Verify Snapshot returns consistent Status + Recent in one pass.
	st, recent := rec.Snapshot(10)
	wantSt := rec.Status()
	wantRecent := rec.Recent(10)
	if st != wantSt || len(recent) != len(wantRecent) || len(recent) != 1 {
		t.Fatalf("Snapshot mismatch: st=%+v wantSt=%+v len=%d wantLen=%d", st, wantSt, len(recent), len(wantRecent))
	}
}

func TestConciseUpdateCheckMetaAllowlistAndWinSockClassify(t *testing.T) {
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.Record(Event{
		Level:     LevelInfo,
		Component: "updater",
		Stage:     "update_check",
		Action:    "fallback_ok",
		Detail:    "resolved v4.5.0 via mirror_json",
		Meta: map[string]any{
			"version":    "v4.5.0",
			"phase":      "mirror_json",
			"proxied":    false,
			"httpStatus": 403,
			"secret":     "must-drop",
		},
	})
	rec.Record(Event{
		Level:     LevelInfo,
		Component: "app",
		Stage:     "startup",
		Action:    "listening",
		Detail:    "HTTP server started",
		Meta: map[string]any{
			"port":    25600,
			"version": "v4.5.0",
		},
	})
	rec.Record(Event{
		Level:     LevelInfo,
		Component: "extmeta",
		Stage:     "extmeta_sync",
		Action:    "release_api_fallback",
		Meta: map[string]any{
			"phase": "release_api_fallback",
		},
	})
	events := rec.Recent(10)
	if len(events) != 3 {
		t.Fatalf("expected 3 concise events (update_check + startup + extmeta_sync), got %d: %+v", len(events), events)
	}
	if events[0].Stage != "update_check" || events[0].Meta["version"] != "v4.5.0" ||
		events[0].Meta["phase"] != "mirror_json" || events[0].Meta["proxied"] != false ||
		events[0].Meta["httpStatus"] != float64(403) {
		t.Fatalf("unexpected update_check concise event: %+v", events[0])
	}
	if _, leaked := events[0].Meta["secret"]; leaked {
		t.Fatalf("unlisted meta key leaked: %+v", events[0].Meta)
	}
	if events[1].Meta["version"] != "v4.5.0" || events[2].Meta["phase"] != "release_api_fallback" {
		t.Fatalf("unexpected startup/extmeta events: %+v %+v", events[1], events[2])
	}

	// Windows WinSock errors -> CONN_RESET; timeout remains TIMEOUT.
	for _, msg := range []string{
		"read tcp 127.0.0.1:50000->1.2.3.4:443: wsarecv: An existing connection was forcibly closed by the remote host.",
		"write tcp: WSASEND: connection aborted",
		"Forcibly Closed by peer",
	} {
		if got := ClassifyError(errors.New(msg)); got != "CONN_RESET" {
			t.Errorf("ClassifyError(%q) = %q, want CONN_RESET", msg, got)
		}
	}
	if got := ClassifyError(errors.New("read tcp: wsarecv: i/o timeout")); got != "TIMEOUT" {
		t.Errorf("wsarecv timeout classified as %q, want TIMEOUT", got)
	}
}

func TestArchiveErrorShortWindowThrottleAndEviction(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.nowFn = func() time.Time { return now }
	rec.archiveThrottleWindow = 5 * time.Minute
	rec.archiveMaxKeys = 3

	// Same (bookId, code) across page_read and archive_index collapses to 1 event within 5m.
	for i := 1; i <= 5; i++ {
		rec.Record(Event{
			Level:         LevelError,
			Component:     "archive",
			Stage:         "page_read",
			Action:        "read",
			Code:          "ZIP_ERROR",
			CorrelationID: "book-corrupt-1",
			Detail:        "invalid zip",
			Meta:          map[string]any{"pageNumber": i},
		})
	}
	rec.Record(Event{
		Level:         LevelError,
		Component:     "archive",
		Stage:         "archive_index",
		Action:        "parse_zip",
		Code:          "ZIP_ERROR",
		CorrelationID: "book-corrupt-1",
		Detail:        "invalid zip header",
	})
	if got := len(rec.Recent(50)); got != 1 {
		t.Fatalf("expected 1 throttled event for same (bookId, code), got %d", got)
	}

	// Different error code on same book and different book with same code are NOT suppressed.
	rec.Record(Event{
		Level:         LevelError,
		Component:     "archive",
		Stage:         "page_read",
		Code:          "SOLID_RAR",
		CorrelationID: "book-corrupt-1",
		Detail:        "solid rar",
	})
	rec.Record(Event{
		Level:         LevelError,
		Component:     "archive",
		Stage:         "page_read",
		Code:          "ZIP_ERROR",
		CorrelationID: "book-corrupt-2",
		Detail:        "invalid zip",
	})
	if got := len(rec.Recent(50)); got != 3 {
		t.Fatalf("expected 3 events across distinct (bookId, code) keys, got %d", got)
	}

	// Capacity cap evicts oldest entry so map size stays bounded <= archiveMaxKeys.
	now = now.Add(1 * time.Minute)
	rec.Record(Event{
		Level:         LevelError,
		Component:     "archive",
		Stage:         "page_read",
		Code:          "ZIP_ERROR",
		CorrelationID: "book-corrupt-3",
		Detail:        "invalid zip",
	})
	if len(rec.archiveErrThrottle) > 3 {
		t.Fatalf("throttle map exceeded maxKeys=3: len=%d", len(rec.archiveErrThrottle))
	}

	// After 5 minutes expire, book-corrupt-2 records again.
	now = now.Add(5 * time.Minute)
	rec.Record(Event{
		Level:         LevelError,
		Component:     "archive",
		Stage:         "page_read",
		Code:          "ZIP_ERROR",
		CorrelationID: "book-corrupt-2",
		Detail:        "invalid zip again",
	})
	if got := len(rec.Recent(50)); got != 5 {
		t.Fatalf("expected event recorded after 5m window expiry, got %d total", got)
	}

	// Clear resets throttle state too.
	if err := rec.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	rec.Record(Event{
		Level:         LevelError,
		Component:     "archive",
		Stage:         "page_read",
		Code:          "ZIP_ERROR",
		CorrelationID: "book-corrupt-2",
		Detail:        "invalid zip after clear",
	})
	if got := len(rec.Recent(50)); got != 1 {
		t.Fatalf("expected Clear to reset throttle and allow fresh event, got %d", got)
	}
}

func TestV451HTTPStatusAndCoverTimeoutThrottling(t *testing.T) {
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	rec.nowFn = func() time.Time { return now }

	// 1. HTTP status throttled per (method, route, status) within 60s window.
	for range 5 {
		rec.Record(Event{
			Level:     LevelWarn,
			Component: "http",
			Stage:     "http_status",
			Action:    "GET",
			Status:    404,
			Code:      "HTTP_404",
			Detail:    "Not Found",
			Meta:      map[string]any{"method": "GET", "route": "/api/v1/series/{seriesID}", "httpStatus": 404},
		})
	}
	// Different status or route is NOT suppressed.
	rec.Record(Event{
		Level:     LevelError,
		Component: "http",
		Stage:     "http_status",
		Action:    "GET",
		Status:    500,
		Code:      "HTTP_500",
		Detail:    "Internal Server Error",
		Meta:      map[string]any{"method": "GET", "route": "/api/v1/series/{seriesID}", "httpStatus": 500},
	})
	if got := len(rec.Recent(50)); got != 2 {
		t.Fatalf("expected 2 throttled http_status events, got %d", got)
	}

	// After 60s expires, same (method, route, status) records again.
	now = now.Add(61 * time.Second)
	rec.Record(Event{
		Level:     LevelWarn,
		Component: "http",
		Stage:     "http_status",
		Action:    "GET",
		Status:    404,
		Code:      "HTTP_404",
		Detail:    "Not Found",
		Meta:      map[string]any{"method": "GET", "route": "/api/v1/series/{seriesID}", "httpStatus": 404},
	})
	if got := len(rec.Recent(50)); got != 3 {
		t.Fatalf("expected http_status after 60s expiry, got %d", got)
	}

	// 2. Cover timeout throttled per (action, code) within 60s window.
	for range 4 {
		rec.Record(Event{
			Level:     LevelWarn,
			Component: "thumbnail",
			Stage:     "cover_timeout",
			Action:    "cover",
			Code:      "COVER_WAIT_TIMEOUT",
			Detail:    "cover wait exceeded foreground budget",
		})
	}
	if got := len(rec.Recent(50)); got != 4 {
		t.Fatalf("expected 1 throttled cover_timeout event (total 4), got %d", got)
	}

	// Clear resets both throttle maps.
	if err := rec.Clear(); err != nil {
		t.Fatal(err)
	}
	rec.Record(Event{
		Level:     LevelWarn,
		Component: "thumbnail",
		Stage:     "cover_timeout",
		Action:    "cover",
		Code:      "COVER_WAIT_TIMEOUT",
		Detail:    "cover wait exceeded foreground budget",
	})
	if got := len(rec.Recent(50)); got != 1 {
		t.Fatalf("expected Clear to reset cover_timeout throttle, got %d", got)
	}
}

func TestNormalizeEventPreservesInotifyEnospcCorrelationAndWatchMeta(t *testing.T) {
	ev := normalizeEvent(Event{
		Level:         LevelWarn,
		Component:     "fswatch",
		Stage:         "watch_register",
		Action:        "enospc",
		Code:          "INOTIFY_ENOSPC",
		CorrelationID: "lib_local_01",
		Detail:        "inotify limit reached",
		Meta: map[string]any{
			"libraryId":  "should-be-stripped",
			"watchCount": 8192,
			"watchLimit": 8192,
		},
	})
	if ev.Code != "INOTIFY_ENOSPC" || ev.CorrelationID != "lib_local_01" {
		t.Fatalf("expected INOTIFY_ENOSPC with CorrelationID preserved, got %+v", ev)
	}
	if ev.Meta["watchCount"] != 8192 || ev.Meta["watchLimit"] != 8192 {
		t.Fatalf("expected watchCount and watchLimit preserved in Meta, got %+v", ev.Meta)
	}
	if _, leaked := ev.Meta["libraryId"]; leaked {
		t.Fatalf("expected unlisted libraryId stripped from Meta, got %+v", ev.Meta)
	}
}

func TestConciseSelfUpdateAndUpdateDownloadMetaAndKeep(t *testing.T) {
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}

	rec.Record(Event{
		Level:     LevelInfo,
		Component: "updater",
		Stage:     "self_update",
		Action:    "ready_to_restart",
		Detail:    "verified v4.5.2 ready",
		Meta: map[string]any{
			"targetVersion": "v4.5.2",
			"layout":        "symlink_current",
			"backupDb":      true,
			"unlistedKey":   "drop-me",
		},
	})
	rec.Record(Event{
		Level:     LevelInfo,
		Component: "updater",
		Stage:     "update_download",
		Action:    "verified",
		Detail:    "downloaded and verified asset",
	})

	events := rec.Recent(10)
	if len(events) != 2 {
		t.Fatalf("expected concise mode to keep both self_update and update_download Info events, got %d: %+v", len(events), events)
	}
	if events[0].Stage != "self_update" ||
		events[0].Meta["targetVersion"] != "v4.5.2" ||
		events[0].Meta["layout"] != "symlink_current" ||
		events[0].Meta["backupDb"] != true {
		t.Fatalf("self_update event meta not preserved: %+v", events[0])
	}
	if _, leaked := events[0].Meta["unlistedKey"]; leaked {
		t.Fatalf("unlistedKey must be stripped from Meta: %+v", events[0].Meta)
	}
	if events[1].Stage != "update_download" {
		t.Fatalf("expected second event stage=update_download, got %+v", events[1])
	}
}

func TestSanitizeTextRedactsAbsoluteUnixWindowsAndUNCPathsWhilePreservingSafeRoutes(t *testing.T) {
	sensitiveCases := []struct {
		name      string
		in        string
		forbidden []string
	}{
		{
			name:      "synology volume1 CJK path",
			in:        `open /volume1/漫画/海贼王/Vol.01.cbz: no such file or directory`,
			forbidden: []string{"/volume1", "漫画", "海贼王", "Vol.01.cbz"},
		},
		{
			name:      "media usb CJK path",
			in:        `stat /media/usb/绝密书名/01.zip: permission denied`,
			forbidden: []string{"/media", "usb", "绝密书名", "01.zip"},
		},
		{
			name:      "manga custom root path",
			in:        `read /manga/私密作品/02.rar failed`,
			forbidden: []string{"/manga", "私密作品", "02.rar"},
		},
		{
			name:      "docker data library path",
			in:        `path=/data/library/中文漫画/第1卷.cbz size=12345`,
			forbidden: []string{"/data/library", "中文漫画", "第1卷.cbz"},
		},
		{
			name:      "UNC backslash share path",
			in:        `open \\NAS\share\秘密书库\1.cbz: network name cannot be found`,
			forbidden: []string{"NAS", "share", "秘密书库", "1.cbz"},
		},
		{
			name:      "JSON escaped UNC share path",
			in:        `{"detail":"open \\\\NAS\\share\\秘密书库\\1.cbz: i/o error"}`,
			forbidden: []string{"NAS", "share", "秘密书库", "1.cbz"},
		},
		{
			name:      "UNC forward slash share path",
			in:        `open //NAS/share/秘密书库/1.cbz failed`,
			forbidden: []string{"NAS", "share", "秘密书库", "1.cbz"},
		},
		{
			name:      "Windows forward slash drive path with spaces",
			in:        `open D:/My Manga/秘密作品/Vol 01.cbz: access denied`,
			forbidden: []string{"D:/", "My Manga", "秘密作品", "Vol 01.cbz"},
		},
		{
			name:      "Unix path with spaces and brackets",
			in:        `open /volume2/My Comics/[汉化组] 海贼王 (完全版)/Vol 01.cbz: unexpected EOF`,
			forbidden: []string{"/volume2", "My Comics", "汉化组", "海贼王", "完全版", "Vol 01.cbz"},
		},
		{
			name:      "QNAP share and arbitrary custom mount",
			in:        `a=/share/CACHEDEV1_DATA/秘藏/01.cbz b=/comics/secret_title/ch1.pdf c=/srv/vault/book.epub`,
			forbidden: []string{"/share", "CACHEDEV1_DATA", "秘藏", "/comics", "secret_title", "/srv", "book.epub"},
		},
		{
			name:      "traversal disguised under safe route prefix",
			in:        `GET /api/v1/../../etc/passwd failed`,
			forbidden: []string{"/etc/passwd", "passwd"},
		},
	}

	for _, tc := range sensitiveCases {
		t.Run("redact/"+tc.name, func(t *testing.T) {
			got := SanitizeText(tc.in)
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) {
					t.Fatalf("SanitizeText(%q) leaked %q -> %q", tc.in, bad, got)
				}
			}
			if !strings.Contains(got, "[redacted-path]") {
				t.Fatalf("SanitizeText(%q) missing [redacted-path] -> %q", tc.in, got)
			}
		})
	}

	// Verify ExportSanitized scrubs raw injected paths across core events and Android logs.
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	rawInjected := []string{
		`/volume1/漫画/海贼王/Vol.01.cbz`,
		`/media/usb/绝密书名/01.zip`,
		`/manga/私密作品/02.rar`,
		`/data/library/中文漫画/第1卷.cbz`,
		`\\NAS\share\秘密书库\1.cbz`,
	}
	for i, p := range rawInjected {
		rec.Record(Event{
			Level:     LevelError,
			Component: "archive",
			Stage:     "page_read",
			Code:      "IO_ERROR",
			Detail:    "failed open " + p + ": permission denied",
			Meta:      map[string]any{"attempt": i + 1},
		})
	}
	exported := rec.ExportSanitized(200)
	for _, forbidden := range []string{
		"/volume1", "海贼王", "Vol.01.cbz",
		"/media/usb", "绝密书名", "01.zip",
		"/manga/", "私密作品", "02.rar",
		"/data/library", "中文漫画", "第1卷.cbz",
		`\\NAS`, "秘密书库", "1.cbz",
	} {
		if strings.Contains(exported, forbidden) {
			t.Fatalf("ExportSanitized leaked %q:\n%s", forbidden, exported)
		}
	}

	// Verify allowlisted routes, MIME types, os/arch, dates, and versions remain intact.
	preserved := []string{
		"GET /api/v1/series/{seriesID} 200",
		"GET /admin/api/status 200",
		"GET /opds/v1.2/catalog 200",
		"GET /kobo/[redacted]/v1/library/sync 200",
		"GET /reader/series/01ABC/book/02DEF 200",
		"GET /ui/app.js 200",
		"GET /eink/shelf 200",
		"GET /health 200",
		"GET /bgm/userscript/latest.user.js 200",
		"mime=image/jpeg gzip=application/gzip platform=linux/amd64 date=2026/12/21 ver=v4.8.0/rc1",
	}
	for _, line := range preserved {
		if got := SanitizeText(line); got != line {
			t.Errorf("SanitizeText altered safe diagnostic text:\n got: %q\nwant: %q", got, line)
		}
	}
}

func TestNormalizeEventPreservesUpdaterRollbackAndSignedMirrorMeta(t *testing.T) {
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}

	rec.Record(Event{
		Level:     LevelError,
		Component: "updater",
		Stage:     "self_update",
		Action:    "failed",
		Code:      "IO_ERROR",
		Detail:    "rollback failed",
		Meta: map[string]any{
			"targetVersion":  "v4.11.0",
			"rollbackFailed": true,
		},
	})
	rec.Record(Event{
		Level:     LevelInfo,
		Component: "updater",
		Stage:     "self_update",
		Action:    "signed_mirror_fallback_ok",
		Detail:    "verified via signed mirror",
		Meta: map[string]any{
			"version":      "v4.11.0",
			"primaryStage": "checksums",
		},
	})
	rec.Record(Event{
		Level:     LevelInfo,
		Component: "updater",
		Stage:     "update_check",
		Action:    "fallback_ok",
		Detail:    "resolved via signed_mirror",
		Meta: map[string]any{
			"phase":        "signed_mirror",
			"primaryStage": "download",
			"proxied":      false,
			"version":      "v4.11.0",
		},
	})
	rec.Record(Event{
		Level:     LevelWarn,
		Component: "updater",
		Stage:     "update_check",
		Action:    "bad_enum_test",
		Detail:    "invalid enum should be stripped",
		Meta: map[string]any{
			"phase":        "/home/alice/secret",
			"primaryStage": "/home/alice/secret",
		},
	})

	events := rec.Recent(10)
	if len(events) != 4 {
		t.Fatalf("got %d events, want 4: %+v", len(events), events)
	}
	if events[0].Meta["rollbackFailed"] != true || events[0].Meta["targetVersion"] != "v4.11.0" {
		t.Fatalf("rollbackFailed meta dropped: %+v", events[0].Meta)
	}
	if events[1].Meta["primaryStage"] != "checksums" || events[1].Meta["version"] != "v4.11.0" {
		t.Fatalf("primaryStage=checksums meta dropped: %+v", events[1].Meta)
	}
	if events[2].Meta["phase"] != "signed_mirror" || events[2].Meta["primaryStage"] != "download" {
		t.Fatalf("phase=signed_mirror / primaryStage=download meta dropped: %+v", events[2].Meta)
	}
	if len(events[3].Meta) != 0 {
		t.Fatalf("invalid enum values must be stripped, got: %+v", events[3].Meta)
	}
}

func TestClassifyWindowsConnRefused(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "windows english connectex actively refused",
			err:  errors.New(`Get "http://127.0.0.1:1/SHA256SUMS": proxyconnect tcp: dial tcp 127.0.0.1:60816: connectex: No connection could be made because the target machine actively refused it.`),
		},
		{
			name: "windows WSAECONNREFUSED errno wrapped in net.OpError (locale-independent)",
			err: &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: fmt.Errorf("connectex: 由于目标计算机积极拒绝，无法连接。: %w", syscall.Errno(10061)),
			},
		},
		{
			name: "posix ECONNREFUSED",
			err:  syscall.ECONNREFUSED,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyError(tc.err); got != "CONN_REFUSED" {
				t.Fatalf("ClassifyError(%v) = %q, want CONN_REFUSED", tc.err, got)
			}
		})
	}
}

func TestSanitizeTextRedactsKoboTokensAnd468CharMAFBGroups(t *testing.T) {
	t.Parallel()

	// 1. isSafeDiagnosticRoute rejects raw /kobo/<token> paths and keeps only /kobo, /kobo/{token}, /kobo/[redacted].
	for _, unsafe := range []string{
		"/kobo/real-secret-token-123/v1/library/sync",
		"/kobo/real-secret-token-123",
		"/kobo/[redacted]leak/v1/library/sync",
		"/kobo/{token}leak/v1/library/sync",
	} {
		if isSafeDiagnosticRoute(unsafe) {
			t.Errorf("isSafeDiagnosticRoute(%q) = true, want false", unsafe)
		}
	}
	for _, safe := range []string{
		"/kobo",
		"/kobo/{token}",
		"/kobo/{token}/v1/library/sync",
		"/kobo/[redacted]",
		"/kobo/[redacted]/v1/library/sync",
	} {
		if !isSafeDiagnosticRoute(safe) {
			t.Errorf("isSafeDiagnosticRoute(%q) = false, want true", safe)
		}
	}

	// 2. SanitizeText redacts raw Kobo tokens in routes and stack traces into /kobo/{token}.
	koboCases := []struct {
		name      string
		in        string
		want      string
		forbidden string
	}{
		{
			name:      "kobo library sync route",
			in:        "GET /kobo/real-secret-token-99/v1/library/sync 200",
			want:      "GET /kobo/{token}/v1/library/sync 200",
			forbidden: "real-secret-token-99",
		},
		{
			name:      "kobo double slash and stack trace",
			in:        "panic handling //kobo/topSecretKoboTok/v1/books/1/download at /srv/app/kobo.go:42",
			want:      "panic handling /kobo/{token}/v1/books/1/download at [redacted-path]:42",
			forbidden: "topSecretKoboTok",
		},
		{
			name:      "kobo bare token route in parens",
			in:        "route=(/kobo/secretTokXYZ) failed",
			want:      "route=(/kobo/{token}) failed",
			forbidden: "secretTokXYZ",
		},
		{
			name:      "kobo token with bracket prefix forgery",
			in:        "GET /kobo/[redacted]secretTok/v1/library/sync 500",
			want:      "GET /kobo/{token}/v1/library/sync 500",
			forbidden: "secretTok",
		},
		{
			name:      "kobo already redacted placeholders preserved",
			in:        "GET /kobo/{token}/v1/library/sync and /kobo/[redacted]/v1/init 200",
			want:      "GET /kobo/{token}/v1/library/sync and /kobo/[redacted]/v1/init 200",
			forbidden: "never-matches",
		},
		{
			name:      "kobo traversal still redacted completely",
			in:        "GET /kobo/secretTok/../../etc/passwd 404",
			want:      "GET [redacted-path] 404",
			forbidden: "secretTok",
		},
	}
	for _, tc := range koboCases {
		t.Run("kobo/"+tc.name, func(t *testing.T) {
			got := SanitizeText(tc.in)
			if tc.forbidden != "never-matches" && strings.Contains(got, tc.forbidden) {
				t.Fatalf("SanitizeText(%q) leaked %q in %q", tc.in, tc.forbidden, got)
			}
			if got != tc.want {
				t.Fatalf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// 3. 4/6/8-char grouped MAFB feedback codes (hyphen, space, underscore, dot, compact prefix) are redacted.
	mafbCodes := []string{
		"MAFB-2345-6789-ABCD-EFGH",
		"MAFB-2345-6789-ABCD-EFGH-JKMN-PQRS",
		"MAFB 2345 6789 ABCD EFGH",
		"MAFB 2345 6789 ABCD EFGH JKMN PQRS",
		"MAFB_2345_6789_ABCD_EFGH_JKMN_PQRS",
		"MAFB.2345.6789.ABCD.EFGH.JKMN.PQRS",
		"MAFB2345-6789-ABCD-EFGH-JKMN-PQRS",
		"MAFB-234567-89ABCD-EFGHJK-MNPQRS",
		"MAFB 234567 89ABCD EFGHJK MNPQRS",
		"MAFB-23456789-ABCDEFGH-JKMNPQRS",
		"MAFB 23456789 ABCDEFGH JKMNPQRS",
		"MAFB_23456789_ABCDEFGH_JKMNPQRS",
		"MAFB.23456789.ABCDEFGH.JKMNPQRS",
		"MAFB23456789-ABCDEFGH-JKMNPQRS",
		"mafb 23456789 abcdefgh jkmnpqrs",
	}
	for _, code := range mafbCodes {
		in := "err=" + code + " done"
		got := SanitizeText(in)
		if got != "err=[redacted-feedback-code] done" {
			t.Errorf("SanitizeText(%q) = %q, want %q", in, got, "err=[redacted-feedback-code] done")
		}
		if tok := SanitizeToken(code); tok != "[redacted-feedback-code]" {
			t.Errorf("SanitizeToken(%q) = %q, want [redacted-feedback-code]", code, tok)
		}
	}

	// Multiline stack trace preserves line boundaries while scrubbing Kobo token + MAFB code.
	stack := "goroutine 1:\nGET /kobo/stackSecretToken/v1/library/sync\nheader MAFB 23456789 ABCDEFGH JKMNPQRS"
	gotStack := SanitizeMultilineText(stack, 4096)
	for _, leaked := range []string{"stackSecretToken", "23456789", "ABCDEFGH"} {
		if strings.Contains(gotStack, leaked) {
			t.Fatalf("SanitizeMultilineText leaked %q in:\n%s", leaked, gotStack)
		}
	}
	if !strings.Contains(gotStack, "/kobo/{token}/v1/library/sync") || !strings.Contains(gotStack, "[redacted-feedback-code]") {
		t.Fatalf("SanitizeMultilineText missing expected placeholders:\n%s", gotStack)
	}
}
