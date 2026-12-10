package diagnostics

import (
	"bytes"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

	// Default budget accounts for events.jsonl + events.jsonl.1 + android-events.jsonl + eink-probe.txt.
	wantDefaultMax := int64(MaxFileBytes*2 + MaxAndroidEventsBytes + MaxEinkProbeBytes)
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
	wantMax := rec.maxFileBytes*2 + MaxAndroidEventsBytes + MaxEinkProbeBytes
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
