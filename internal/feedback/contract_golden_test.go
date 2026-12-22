package feedback

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

var (
	reLowerHex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reUUIDv4     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

const contractFeedbackDir = "../../tests/contracts/feedback"

type contractAuthHeader struct {
	Name              string   `json:"name"`
	Required          bool     `json:"required"`
	Endpoints         []string `json:"endpoints"`
	Prefix            string   `json:"prefix,omitempty"`
	CanonicalLength   int      `json:"canonicalLength,omitempty"`
	BodyLength        int      `json:"bodyLength,omitempty"`
	ChecksumLength    int      `json:"checksumLength,omitempty"`
	ChecksumAlgorithm string   `json:"checksumAlgorithm,omitempty"`
	ChecksumSalt      string   `json:"checksumSalt,omitempty"`
	Alphabet          string   `json:"alphabet,omitempty"`
	AllowInUrlQuery   *bool    `json:"allowInUrlQuery,omitempty"`
	Format            string   `json:"format,omitempty"`
}

type contractValidCodeVector struct {
	Name              string `json:"name"`
	Body20            string `json:"body20"`
	Input             string `json:"input"`
	ExpectedChecksum  string `json:"expectedChecksum"`
	ExpectedCanonical string `json:"expectedCanonical"`
	ExpectedFormatted string `json:"expectedFormatted"`
}

type contractInvalidCodeVector struct {
	Name   string `json:"name"`
	Input  string `json:"input"`
	Reason string `json:"reason"`
}

type contractCodeVectors struct {
	Valid   []contractValidCodeVector   `json:"valid"`
	Invalid []contractInvalidCodeVector `json:"invalid"`
}

type contractSchemaManifest struct {
	SchemaVersion               string               `json:"schemaVersion"`
	DefaultEndpoint             string               `json:"defaultEndpoint"`
	DefaultPortalURL            string               `json:"defaultPortalUrl"`
	AllowedCategories           []string             `json:"allowedCategories"`
	AllowedTelemetryReportKinds []string             `json:"allowedTelemetryReportKinds"`
	AllowedTelemetryBuckets     []string             `json:"allowedTelemetryBuckets"`
	AuthHeaders                 []contractAuthHeader `json:"authHeaders"`
	CodeNormalizationVectors    contractCodeVectors  `json:"codeNormalizationVectors"`
	RequiredFields              map[string][]string  `json:"requiredFields"`
	Files                       map[string]string    `json:"files"`
}

// submitRequestWireContract mirrors the exact multipart form fields emitted by Service.Submit.
type submitRequestWireContract struct {
	Category           string `json:"category"`
	Title              string `json:"title"`
	Description        string `json:"description"`
	IdempotencyKey     string `json:"idempotencyKey"`
	AppVersion         string `json:"appVersion"`
	OS                 string `json:"os"`
	Arch               string `json:"arch"`
	IncludeDiagnostics bool   `json:"includeDiagnostics"`
	DiagnosticsRawLen  int    `json:"diagnosticsRawLen"`
	DiagnosticsSha256  string `json:"diagnosticsSha256"`
}

// submitResponseWireContract mirrors workerEnvelope.OK + production SubmitResult JSON tags.
type submitResponseWireContract struct {
	OK *bool `json:"ok"`
	SubmitResult
}

// diagnosticsBundleMetaContract mirrors diagnostics.go attachment metadata/caps + production TelemetrySummary.
type diagnosticsBundleMetaContract struct {
	ReportKind                       string           `json:"reportKind"`
	PeriodDay                        string           `json:"periodDay"`
	DiagnosticsFilename              string           `json:"diagnosticsFilename"`
	DiagnosticsContentType           string           `json:"diagnosticsContentType"`
	DiagnosticsRawLen                int              `json:"diagnosticsRawLen"`
	DiagnosticsSha256                string           `json:"diagnosticsSha256"`
	MaxDiagnosticsRawBytes           int              `json:"maxDiagnosticsRawBytes"`
	MaxDiagnosticsGzipBytes          int              `json:"maxDiagnosticsGzipBytes"`
	MaxTelemetryDiagnosticsGzipBytes int              `json:"maxTelemetryDiagnosticsGzipBytes"`
	MaxTelemetrySummaryBytes         int              `json:"maxTelemetrySummaryBytes"`
	Summary                          TelemetrySummary `json:"summary"`
}

func readContractFile(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join(contractFeedbackDir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read contract fixture %s: %v", p, err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("contract fixture %s must end with trailing newline", name)
	}
	return raw
}

func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON token")
		}
		return err
	}
	return nil
}

func loadContractManifest(t *testing.T) contractSchemaManifest {
	t.Helper()
	raw := readContractFile(t, "schema_manifest.json")
	var manifest contractSchemaManifest
	if err := decodeStrictJSON(raw, &manifest); err != nil {
		t.Fatalf("strict decode schema_manifest.json: %v", err)
	}
	return manifest
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinJSONPath(base, seg string) string {
	if base == "" {
		return seg
	}
	return base + "." + seg
}

func compareJSONValueKeyTrees(path string, got, want any) error {
	displayPath := path
	if displayPath == "" {
		displayPath = "<root>"
	}
	switch wantTyped := want.(type) {
	case map[string]any:
		gotMap, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: got %T, want JSON object", displayPath, got)
		}
		gotKeys := sortedMapKeys(gotMap)
		wantKeys := sortedMapKeys(wantTyped)
		if !slices.Equal(gotKeys, wantKeys) {
			var extra, missing []string
			for _, k := range gotKeys {
				if _, exists := wantTyped[k]; !exists {
					extra = append(extra, k)
				}
			}
			for _, k := range wantKeys {
				if _, exists := gotMap[k]; !exists {
					missing = append(missing, k)
				}
			}
			return fmt.Errorf("%s: JSON key set mismatch (extra=%v missing=%v)", displayPath, extra, missing)
		}
		for _, k := range wantKeys {
			if err := compareJSONValueKeyTrees(joinJSONPath(path, k), gotMap[k], wantTyped[k]); err != nil {
				return err
			}
		}
		return nil
	case []any:
		gotSlice, ok := got.([]any)
		if !ok {
			return fmt.Errorf("%s: got %T, want JSON array", displayPath, got)
		}
		if len(gotSlice) != len(wantTyped) {
			return fmt.Errorf("%s: JSON array length mismatch (got=%d want=%d)", displayPath, len(gotSlice), len(wantTyped))
		}
		for i := range wantTyped {
			elemPath := fmt.Sprintf("%s[%d]", displayPath, i)
			if path != "" {
				elemPath = fmt.Sprintf("%s[%d]", path, i)
			}
			if err := compareJSONValueKeyTrees(elemPath, gotSlice[i], wantTyped[i]); err != nil {
				return err
			}
		}
		return nil
	default:
		if (got == nil) != (want == nil) {
			return fmt.Errorf("%s: nullability mismatch (got=%v want=%v)", displayPath, got, want)
		}
		if got != nil && reflect.TypeOf(got) != reflect.TypeOf(want) {
			return fmt.Errorf("%s: JSON scalar type mismatch (got=%T want=%T)", displayPath, got, want)
		}
		return nil
	}
}

func compareJSONKeyTrees(gotJSON, wantJSON []byte) error {
	var gotRoot, wantRoot map[string]any
	if err := json.Unmarshal(gotJSON, &gotRoot); err != nil {
		return fmt.Errorf("unmarshal got JSON object: %w", err)
	}
	if err := json.Unmarshal(wantJSON, &wantRoot); err != nil {
		return fmt.Errorf("unmarshal want JSON object: %w", err)
	}
	return compareJSONValueKeyTrees("", gotRoot, wantRoot)
}

func assertJSONKeyTreeEqual(t *testing.T, label string, gotJSON, wantJSON []byte) {
	t.Helper()
	if err := compareJSONKeyTrees(gotJSON, wantJSON); err != nil {
		t.Fatalf("%s: recursive JSON key tree drift: %v", label, err)
	}
}

func assertRequiredPathsPresent(t *testing.T, label string, rawJSON []byte, requiredPaths []string) {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(rawJSON, &root); err != nil {
		t.Fatalf("%s: unmarshal map: %v", label, err)
	}
	for _, dotPath := range requiredPaths {
		parts := strings.Split(dotPath, ".")
		var cur any = root
		for i, part := range parts {
			obj, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("%s: required field %q parent %q is not a JSON object", label, dotPath, strings.Join(parts[:i], "."))
			}
			val, exists := obj[part]
			if !exists {
				t.Fatalf("%s: missing required field %q after strict round-trip", label, dotPath)
			}
			if val == nil {
				t.Fatalf("%s: required field %q must not be null", label, dotPath)
			}
			cur = val
		}
	}
}

func injectUnknownField(t *testing.T, rawJSON []byte, nestedPath ...string) []byte {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(rawJSON, &root); err != nil {
		t.Fatalf("unmarshal for unknown-field injection: %v", err)
	}
	target := root
	for _, seg := range nestedPath {
		next, ok := target[seg].(map[string]any)
		if !ok {
			t.Fatalf("cannot traverse nested path %v at %q", nestedPath, seg)
		}
		target = next
	}
	target["__unexpectedContractDriftField__"] = "drift"
	mutated, err := json.Marshal(root)
	if err != nil {
		t.Fatalf("marshal mutated JSON: %v", err)
	}
	return mutated
}

func assertUnknownFieldRejected(t *testing.T, label string, rawJSON []byte, newTarget func() any, nestedPath ...string) {
	t.Helper()
	mutated := injectUnknownField(t, rawJSON, nestedPath...)
	err := decodeStrictJSON(mutated, newTarget())
	if err == nil {
		t.Fatalf("%s (path=%v): expected DisallowUnknownFields error for injected unknown field, got nil", label, nestedPath)
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("%s (path=%v): expected 'unknown field' error, got %v", label, nestedPath, err)
	}
}

func TestFeedbackContractManifestIntegrity(t *testing.T) {
	t.Parallel()

	manifestRaw := readContractFile(t, "schema_manifest.json")
	manifest := loadContractManifest(t)
	manifestRemarshaled, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("remarshal contractSchemaManifest: %v", err)
	}
	assertJSONKeyTreeEqual(t, "schema_manifest.json", manifestRemarshaled, manifestRaw)

	currentBuildVersion := strings.TrimSpace(buildinfo.Version)
	if currentBuildVersion != "" && strings.Contains(string(manifestRaw), currentBuildVersion) {
		t.Fatalf("schema_manifest.json must not hardcode current buildinfo.Version (%q); use fixed synthetic contract version", currentBuildVersion)
	}

	if manifest.SchemaVersion != "1.0" {
		t.Fatalf("schemaVersion = %q, want 1.0", manifest.SchemaVersion)
	}
	if manifest.DefaultEndpoint != DefaultEndpoint {
		t.Fatalf("defaultEndpoint = %q, want %q", manifest.DefaultEndpoint, DefaultEndpoint)
	}
	if manifest.DefaultPortalURL != DefaultPortalURL {
		t.Fatalf("defaultPortalUrl = %q, want %q", manifest.DefaultPortalURL, DefaultPortalURL)
	}

	// Verify exact 1:1 file coverage and lowercase 64-hex SHA-256 digests for every .golden.json fixture.
	entries, err := os.ReadDir(contractFeedbackDir)
	if err != nil {
		t.Fatalf("read %s: %v", contractFeedbackDir, err)
	}
	var diskGolden []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected subdirectory %q in %s", entry.Name(), contractFeedbackDir)
		}
		if strings.HasSuffix(entry.Name(), ".golden.json") {
			diskGolden = append(diskGolden, entry.Name())
		}
	}
	sort.Strings(diskGolden)

	var manifestGolden []string
	for name := range manifest.Files {
		manifestGolden = append(manifestGolden, name)
	}
	sort.Strings(manifestGolden)

	wantGolden := []string{
		"diagnostics_bundle_meta.golden.json",
		"error_response.golden.json",
		"ticket_submit_request.golden.json",
		"ticket_submit_response.golden.json",
	}
	if !slices.Equal(diskGolden, wantGolden) {
		t.Fatalf("disk golden files = %v, want %v", diskGolden, wantGolden)
	}
	if !slices.Equal(manifestGolden, wantGolden) {
		t.Fatalf("manifest.files keys = %v, want %v", manifestGolden, wantGolden)
	}

	for _, name := range wantGolden {
		raw := readContractFile(t, name)
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		wantSHA := manifest.Files[name]
		if !reLowerHex64.MatchString(wantSHA) {
			t.Fatalf("manifest.files[%q] digest %q must be 64 lowercase hex chars", name, wantSHA)
		}
		if gotSHA != wantSHA {
			t.Fatalf("SHA-256 mismatch for %s: actual=%s manifest=%s", name, gotSHA, wantSHA)
		}
		if len(manifest.RequiredFields[name]) == 0 {
			t.Fatalf("manifest.requiredFields[%q] must be non-empty", name)
		}
		if containsFeedbackCodeLeak(string(raw), "") {
			t.Fatalf("golden fixture %s must never embed MAFB feedback codes", name)
		}
		if currentBuildVersion != "" && strings.Contains(string(raw), currentBuildVersion) {
			t.Fatalf("golden fixture %s must not hardcode current buildinfo.Version (%q); use fixed synthetic contract version", name, currentBuildVersion)
		}
	}

	// Allowed categories must stay 100% aligned with internal/feedback.normalizeCategory.
	wantCategories := []string{
		string(CategoryBug),
		string(CategoryEink),
		string(CategoryMetadata),
		string(CategoryPerf),
		string(CategoryOther),
	}
	if !slices.Equal(manifest.AllowedCategories, wantCategories) {
		t.Fatalf("allowedCategories = %v, want %v", manifest.AllowedCategories, wantCategories)
	}
	for _, cat := range manifest.AllowedCategories {
		got, err := normalizeCategory(Category(cat))
		if err != nil || string(got) != cat {
			t.Fatalf("normalizeCategory(%q) = (%q, %v), want (%q, nil)", cat, got, err, cat)
		}
	}
	if _, err := normalizeCategory("feature"); !errors.Is(err, ErrValidation) {
		t.Fatalf("normalizeCategory(unlisted) err = %v, want ErrValidation", err)
	}

	// Allowed telemetry report kinds must match normalizeTelemetryReportKind.
	wantKinds := []string{
		TelemetryKindDaily,
		TelemetryKindUpgradeDone,
		TelemetryKindUpgradeSlow60s,
	}
	if !slices.Equal(manifest.AllowedTelemetryReportKinds, wantKinds) {
		t.Fatalf("allowedTelemetryReportKinds = %v, want %v", manifest.AllowedTelemetryReportKinds, wantKinds)
	}
	for _, kind := range manifest.AllowedTelemetryReportKinds {
		got, err := normalizeTelemetryReportKind(kind)
		if err != nil || got != kind {
			t.Fatalf("normalizeTelemetryReportKind(%q) = (%q, %v), want (%q, nil)", kind, got, err, kind)
		}
	}
	if _, err := normalizeTelemetryReportKind("weekly"); !errors.Is(err, ErrValidation) {
		t.Fatalf("normalizeTelemetryReportKind(unlisted) err = %v, want ErrValidation", err)
	}

	// Allowed telemetry latency buckets must match diagnostics.TelemetryMetrics.
	snap := diagnostics.NewTelemetryMetrics().Snapshot()
	var gotBuckets []string
	for k := range snap.RouteLatencyMs {
		gotBuckets = append(gotBuckets, k)
	}
	sort.Strings(gotBuckets)
	manifestBuckets := append([]string(nil), manifest.AllowedTelemetryBuckets...)
	sort.Strings(manifestBuckets)
	if !slices.Equal(manifestBuckets, gotBuckets) {
		t.Fatalf("allowedTelemetryBuckets = %v, want %v", manifestBuckets, gotBuckets)
	}

	// Verify authHeaders exactly match client.go / code.go / service.go wire headers.
	headersByName := make(map[string]contractAuthHeader, len(manifest.AuthHeaders))
	for _, h := range manifest.AuthHeaders {
		if _, dup := headersByName[h.Name]; dup {
			t.Fatalf("duplicate authHeader %q in schema_manifest.json", h.Name)
		}
		headersByName[h.Name] = h
	}
	wantHeaderNames := []string{HeaderFeedbackCode, HeaderClient, "Idempotency-Key"}
	if len(headersByName) != len(wantHeaderNames) {
		t.Fatalf("authHeaders count = %d, want %d (%v)", len(headersByName), len(wantHeaderNames), wantHeaderNames)
	}
	wantAllEndpoints := []string{"/verify", "/submit", "/telemetry"}
	codeHdr, ok := headersByName[HeaderFeedbackCode]
	if !ok || !codeHdr.Required {
		t.Fatalf("missing required %s header spec", HeaderFeedbackCode)
	}
	if codeHdr.Prefix != CodePrefix || codeHdr.CanonicalLength != CanonicalCodeLen ||
		codeHdr.BodyLength != CodeBodyLen || codeHdr.ChecksumLength != CodeChecksumLen ||
		codeHdr.ChecksumAlgorithm != "sha256-crockford-base32" ||
		codeHdr.ChecksumSalt != codeChecksumSalt || codeHdr.Alphabet != CrockfordAlphabet ||
		codeHdr.AllowInUrlQuery == nil || *codeHdr.AllowInUrlQuery ||
		!slices.Equal(codeHdr.Endpoints, wantAllEndpoints) {
		t.Fatalf("%s header spec drift: %+v", HeaderFeedbackCode, codeHdr)
	}
	clientHdr, ok := headersByName[HeaderClient]
	if !ok || !clientHdr.Required ||
		!slices.Equal(clientHdr.Endpoints, wantAllEndpoints) ||
		clientHdr.Format != "<appVersion> (<os>/<arch>)" {
		t.Fatalf("%s header spec drift: %+v", HeaderClient, clientHdr)
	}
	if idemHdr, ok := headersByName["Idempotency-Key"]; !ok || idemHdr.Required ||
		!slices.Equal(idemHdr.Endpoints, []string{"/submit"}) ||
		idemHdr.Format != "uuid-v4" {
		t.Fatalf("unexpected Idempotency-Key header spec: %+v", idemHdr)
	}
}

func TestFeedbackContractCodeNormalizationVectors(t *testing.T) {
	t.Parallel()

	manifest := loadContractManifest(t)
	if len(manifest.CodeNormalizationVectors.Valid) < 3 {
		t.Fatalf("expected >= 3 valid code vectors, got %d", len(manifest.CodeNormalizationVectors.Valid))
	}
	if len(manifest.CodeNormalizationVectors.Invalid) < 5 {
		t.Fatalf("expected >= 5 invalid code vectors, got %d", len(manifest.CodeNormalizationVectors.Invalid))
	}

	for _, vec := range manifest.CodeNormalizationVectors.Valid {
		t.Run("valid/"+vec.Name, func(t *testing.T) {
			chk := computeCodeChecksum(vec.Body20)
			if string(chk[:]) != vec.ExpectedChecksum {
				t.Fatalf("computeCodeChecksum(%q) = %q, want %q", vec.Body20, string(chk[:]), vec.ExpectedChecksum)
			}
			gotCanonical, err := NormalizeCode(vec.Input)
			if err != nil {
				t.Fatalf("NormalizeCode(%q) unexpected err: %v", vec.Input, err)
			}
			if gotCanonical != vec.ExpectedCanonical {
				t.Fatalf("NormalizeCode(%q) = %q, want %q", vec.Input, gotCanonical, vec.ExpectedCanonical)
			}
			if err := ValidateCode(vec.Input); err != nil {
				t.Fatalf("ValidateCode(%q) unexpected err: %v", vec.Input, err)
			}
			gotFormatted, err := FormatCode(vec.Input)
			if err != nil {
				t.Fatalf("FormatCode(%q) unexpected err: %v", vec.Input, err)
			}
			if gotFormatted != vec.ExpectedFormatted {
				t.Fatalf("FormatCode(%q) = %q, want %q", vec.Input, gotFormatted, vec.ExpectedFormatted)
			}
			if !containsFeedbackCodeLeak("oops "+vec.ExpectedFormatted, vec.ExpectedCanonical) {
				t.Fatalf("containsFeedbackCodeLeak failed to detect formatted vector %s", vec.Name)
			}
			if !containsFeedbackCodeLeak("oops "+vec.ExpectedCanonical, "") {
				t.Fatalf("containsFeedbackCodeLeak failed to detect compact vector %s", vec.Name)
			}
		})
	}

	for _, vec := range manifest.CodeNormalizationVectors.Invalid {
		t.Run("invalid/"+vec.Name, func(t *testing.T) {
			if got, err := NormalizeCode(vec.Input); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("NormalizeCode(%q) = (%q, %v), want ErrInvalidCode", vec.Input, got, err)
			}
			if err := ValidateCode(vec.Input); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("ValidateCode(%q) err = %v, want ErrInvalidCode", vec.Input, err)
			}
		})
	}
}

func TestFeedbackContractGoldenPayloadsStrictSchemaAndRoundTrip(t *testing.T) {
	t.Parallel()

	manifest := loadContractManifest(t)
	vectorCode := manifest.CodeNormalizationVectors.Valid[0]

	t.Run("ticket_submit_request_and_response", func(t *testing.T) {
		reqRaw := readContractFile(t, "ticket_submit_request.golden.json")
		respRaw := readContractFile(t, "ticket_submit_response.golden.json")

		var req submitRequestWireContract
		if err := decodeStrictJSON(reqRaw, &req); err != nil {
			t.Fatalf("strict decode ticket_submit_request.golden.json: %v", err)
		}
		reqRemarshaled, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("remarshal submitRequestWireContract: %v", err)
		}
		assertJSONKeyTreeEqual(t, "ticket_submit_request.golden.json", reqRemarshaled, reqRaw)
		assertRequiredPathsPresent(t, "ticket_submit_request.golden.json", reqRemarshaled, manifest.RequiredFields["ticket_submit_request.golden.json"])
		assertUnknownFieldRejected(t, "ticket_submit_request.golden.json", reqRaw, func() any { return &submitRequestWireContract{} })

		if _, err := normalizeCategory(Category(req.Category)); err != nil {
			t.Fatalf("golden request category invalid: %v", err)
		}
		if !reUUIDv4.MatchString(req.IdempotencyKey) {
			t.Fatalf("golden idempotencyKey %q is not RFC 4122 v4 UUID", req.IdempotencyKey)
		}
		if req.DiagnosticsRawLen <= 0 || req.DiagnosticsRawLen > MaxDiagnosticsRawBytes {
			t.Fatalf("golden diagnosticsRawLen %d out of bounds (0, %d]", req.DiagnosticsRawLen, MaxDiagnosticsRawBytes)
		}
		if !reLowerHex64.MatchString(req.DiagnosticsSha256) {
			t.Fatalf("golden diagnosticsSha256 %q is not 64 lowercase hex chars", req.DiagnosticsSha256)
		}

		var resp submitResponseWireContract
		if err := decodeStrictJSON(respRaw, &resp); err != nil {
			t.Fatalf("strict decode ticket_submit_response.golden.json: %v", err)
		}
		if resp.OK == nil || !*resp.OK {
			t.Fatalf("golden submit response ok must be true")
		}
		if resp.ID == "" || defaultSubmissionStatusLabel(resp.Status) == "" || !strings.HasPrefix(resp.WebDetailURL, DefaultPortalURL) {
			t.Fatalf("unexpected golden submit response values: %+v", resp)
		}
		respRemarshaled, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("remarshal submitResponseWireContract: %v", err)
		}
		assertJSONKeyTreeEqual(t, "ticket_submit_response.golden.json", respRemarshaled, respRaw)
		assertRequiredPathsPresent(t, "ticket_submit_response.golden.json", respRemarshaled, manifest.RequiredFields["ticket_submit_response.golden.json"])
		assertUnknownFieldRejected(t, "ticket_submit_response.golden.json", respRaw, func() any { return &submitResponseWireContract{} })

		// End-to-end wire check through real Service.Submit + httptest.Server returning the exact golden response.
		var capturedFields map[string]string
		var capturedHeaders http.Header
		var capturedQuery string
		var capturedDiagName, capturedDiagCT string
		var capturedDiagBytes []byte

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/feedback/v1/submit" || r.Method != http.MethodPost {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			capturedQuery = r.URL.RawQuery
			capturedHeaders = r.Header.Clone()
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			capturedFields = make(map[string]string, len(r.MultipartForm.Value))
			for k, vals := range r.MultipartForm.Value {
				if len(vals) > 0 {
					capturedFields[k] = vals[0]
				}
			}
			if fhs := r.MultipartForm.File["diagnostics"]; len(fhs) > 0 {
				capturedDiagName = fhs[0].Filename
				capturedDiagCT = fhs[0].Header.Get("Content-Type")
				f, _ := fhs[0].Open()
				capturedDiagBytes, _ = io.ReadAll(f)
				_ = f.Close()
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(respRaw)
		}))
		defer srv.Close()

		store := NewMemoryStore()
		if err := store.SaveFeedbackCode(t.Context(), vectorCode.ExpectedCanonical); err != nil {
			t.Fatal(err)
		}
		svc := NewService(Options{
			Endpoint:   srv.URL + "/api/feedback/v1",
			HTTPClient: srv.Client(),
			AppVersion: req.AppVersion,
			Store:      store,
			DiagnosticsExport: func(context.Context) string {
				return "# MangaAlpha Diagnostic Report\ncomponent=reader stage=page_read status=ok\n"
			},
		})
		defer svc.Close()

		gotRes, err := svc.Submit(t.Context(), SubmitInput{
			Category:           Category(req.Category),
			Title:              req.Title,
			Description:        req.Description,
			IncludeDiagnostics: req.IncludeDiagnostics,
			IdempotencyKey:     req.IdempotencyKey,
		})
		if err != nil {
			t.Fatalf("Service.Submit with golden fixtures failed: %v", err)
		}
		if gotRes != resp.SubmitResult {
			t.Fatalf("SubmitResult = %+v, want %+v", gotRes, resp.SubmitResult)
		}
		if capturedQuery != "" {
			t.Fatalf("POST /submit must never carry URL query parameters, got %q", capturedQuery)
		}
		if got := capturedHeaders.Get(HeaderFeedbackCode); got != vectorCode.ExpectedCanonical {
			t.Fatalf("%s = %q, want %q", HeaderFeedbackCode, got, vectorCode.ExpectedCanonical)
		}
		wantClient := fmt.Sprintf("%s (%s/%s)", req.AppVersion, runtime.GOOS, runtime.GOARCH)
		if got := capturedHeaders.Get(HeaderClient); got != wantClient {
			t.Fatalf("%s = %q, want %q", HeaderClient, got, wantClient)
		}
		if got := capturedHeaders.Get("Idempotency-Key"); got != req.IdempotencyKey {
			t.Fatalf("Idempotency-Key = %q, want %q", got, req.IdempotencyKey)
		}

		// Verify emitted multipart field names match ticket_submit_request.golden.json keys 1:1.
		gotKeys := make([]string, 0, len(capturedFields))
		for k := range capturedFields {
			gotKeys = append(gotKeys, k)
		}
		sort.Strings(gotKeys)
		wantKeys := append([]string(nil), manifest.RequiredFields["ticket_submit_request.golden.json"]...)
		sort.Strings(wantKeys)
		if !slices.Equal(gotKeys, wantKeys) {
			t.Fatalf("Service.Submit multipart field keys = %v, want %v", gotKeys, wantKeys)
		}
		if capturedFields["category"] != req.Category || capturedFields["title"] != req.Title ||
			capturedFields["description"] != req.Description || capturedFields["idempotencyKey"] != req.IdempotencyKey ||
			capturedFields["appVersion"] != req.AppVersion || capturedFields["includeDiagnostics"] != strconv.FormatBool(req.IncludeDiagnostics) {
			t.Fatalf("Service.Submit multipart values mismatch: %+v", capturedFields)
		}
		if capturedDiagName != "diagnostics.txt.gz" || capturedDiagCT != "application/gzip" || len(capturedDiagBytes) == 0 {
			t.Fatalf("unexpected diagnostics part: name=%q ct=%q len=%d", capturedDiagName, capturedDiagCT, len(capturedDiagBytes))
		}
		diagSum := sha256.Sum256(capturedDiagBytes)
		if capturedFields["diagnosticsSha256"] != hex.EncodeToString(diagSum[:]) {
			t.Fatalf("diagnosticsSha256 mismatch with uploaded gzip payload")
		}
	})

	t.Run("diagnostics_bundle_meta_and_telemetry_summary", func(t *testing.T) {
		raw := readContractFile(t, "diagnostics_bundle_meta.golden.json")

		var meta diagnosticsBundleMetaContract
		if err := decodeStrictJSON(raw, &meta); err != nil {
			t.Fatalf("strict decode diagnostics_bundle_meta.golden.json: %v", err)
		}
		remarshaled, err := json.Marshal(meta)
		if err != nil {
			t.Fatalf("remarshal diagnosticsBundleMetaContract: %v", err)
		}
		assertJSONKeyTreeEqual(t, "diagnostics_bundle_meta.golden.json", remarshaled, raw)
		assertRequiredPathsPresent(t, "diagnostics_bundle_meta.golden.json", remarshaled, manifest.RequiredFields["diagnostics_bundle_meta.golden.json"])

		// Negative drift checks at top level and every nested production struct.
		assertUnknownFieldRejected(t, "diagnostics_bundle_meta.golden.json", raw, func() any { return &diagnosticsBundleMetaContract{} })
		assertUnknownFieldRejected(t, "diagnostics_bundle_meta.golden.json", raw, func() any { return &diagnosticsBundleMetaContract{} }, "summary")
		assertUnknownFieldRejected(t, "diagnostics_bundle_meta.golden.json", raw, func() any { return &diagnosticsBundleMetaContract{} }, "summary", "runtime")
		assertUnknownFieldRejected(t, "diagnostics_bundle_meta.golden.json", raw, func() any { return &diagnosticsBundleMetaContract{} }, "summary", "libraryScale")
		assertUnknownFieldRejected(t, "diagnostics_bundle_meta.golden.json", raw, func() any { return &diagnosticsBundleMetaContract{} }, "summary", "routeLatencyMs", "shelf")
		assertUnknownFieldRejected(t, "diagnostics_bundle_meta.golden.json", raw, func() any { return &diagnosticsBundleMetaContract{} }, "summary", "upgradeWaterfall")

		// Verify wire caps match real production constants in diagnostics.go and telemetry_scheduler.go.
		if meta.MaxDiagnosticsRawBytes != MaxDiagnosticsRawBytes ||
			meta.MaxDiagnosticsGzipBytes != MaxDiagnosticsGzipBytes ||
			meta.MaxTelemetryDiagnosticsGzipBytes != MaxTelemetryDiagnosticsGzipBytes ||
			meta.MaxTelemetrySummaryBytes != MaxTelemetrySummaryBytes {
			t.Fatalf("diagnostics/telemetry byte limits drifted: golden=(%d,%d,%d,%d) prod=(%d,%d,%d,%d)",
				meta.MaxDiagnosticsRawBytes, meta.MaxDiagnosticsGzipBytes, meta.MaxTelemetryDiagnosticsGzipBytes, meta.MaxTelemetrySummaryBytes,
				MaxDiagnosticsRawBytes, MaxDiagnosticsGzipBytes, MaxTelemetryDiagnosticsGzipBytes, MaxTelemetrySummaryBytes)
		}
		if _, err := normalizeTelemetryReportKind(meta.ReportKind); err != nil {
			t.Fatalf("golden reportKind invalid: %v", err)
		}
		if _, err := time.Parse("2006-01-02", meta.PeriodDay); err != nil {
			t.Fatalf("golden periodDay %q invalid: %v", meta.PeriodDay, err)
		}
		if meta.DiagnosticsFilename != "diagnostics.txt.gz" || meta.DiagnosticsContentType != "application/gzip" {
			t.Fatalf("unexpected diagnostics attachment metadata: %q / %q", meta.DiagnosticsFilename, meta.DiagnosticsContentType)
		}
		if meta.DiagnosticsRawLen <= 0 || meta.DiagnosticsRawLen > MaxDiagnosticsRawBytes {
			t.Fatalf("diagnosticsRawLen %d out of bounds", meta.DiagnosticsRawLen)
		}
		if !reLowerHex64.MatchString(meta.DiagnosticsSha256) {
			t.Fatalf("diagnosticsSha256 %q must be 64 lowercase hex chars", meta.DiagnosticsSha256)
		}

		// Verify CompressDiagnosticsBundle & CompressTelemetryDiagnosticsBundle invariants and UploadTelemetry wire round-trip.
		syntheticDirtyDiag := "# MangaAlpha Diagnostic Report\nversion=v0.0.0-contract os=linux arch=amd64\nprobe code=" + vectorCode.ExpectedFormatted + "\n"
		submitBundle, err := CompressDiagnosticsBundle(syntheticDirtyDiag)
		if err != nil {
			t.Fatalf("CompressDiagnosticsBundle: %v", err)
		}
		telBundle, err := CompressTelemetryDiagnosticsBundle(syntheticDirtyDiag)
		if err != nil {
			t.Fatalf("CompressTelemetryDiagnosticsBundle: %v", err)
		}
		for label, b := range map[string]DiagnosticsBundle{"submit": submitBundle, "telemetry": telBundle} {
			if b.RawLen <= 0 || !reLowerHex64.MatchString(b.SHA256) {
				t.Fatalf("%s DiagnosticsBundle metadata invalid: rawLen=%d sha=%q", label, b.RawLen, b.SHA256)
			}
			sum := sha256.Sum256(b.Data)
			if b.SHA256 != hex.EncodeToString(sum[:]) {
				t.Fatalf("%s DiagnosticsBundle SHA256 mismatch", label)
			}
			zr, err := gzip.NewReader(bytes.NewReader(b.Data))
			if err != nil {
				t.Fatalf("%s gzip.NewReader: %v", label, err)
			}
			if zr.Header.Name != "diagnostics.txt" {
				_ = zr.Close()
				t.Fatalf("%s gzip header Name = %q, want diagnostics.txt", label, zr.Header.Name)
			}
			plainBytes, err := io.ReadAll(zr)
			_ = zr.Close()
			if err != nil {
				t.Fatalf("%s gunzip: %v", label, err)
			}
			if len(plainBytes) != b.RawLen {
				t.Fatalf("%s RawLen=%d, gunzipped len=%d", label, b.RawLen, len(plainBytes))
			}
			if containsFeedbackCodeLeak(string(plainBytes), vectorCode.ExpectedCanonical) {
				t.Fatalf("%s DiagnosticsBundle leaked feedback code in sanitized plaintext", label)
			}
		}

		summaryBytes, err := json.Marshal(meta.Summary)
		if err != nil {
			t.Fatalf("marshal golden TelemetrySummary: %v", err)
		}
		if len(summaryBytes) > MaxTelemetrySummaryBytes {
			t.Fatalf("golden TelemetrySummary exceeds %d bytes: %d", MaxTelemetrySummaryBytes, len(summaryBytes))
		}

		var gotTelFields map[string]string
		var gotTelDiagFilename, gotTelDiagCT string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/feedback/v1/telemetry" || r.Method != http.MethodPost {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotTelFields = make(map[string]string, len(r.MultipartForm.Value))
			for k, vals := range r.MultipartForm.Value {
				if len(vals) > 0 {
					gotTelFields[k] = vals[0]
				}
			}
			if fhs := r.MultipartForm.File["diagnostics"]; len(fhs) > 0 {
				gotTelDiagFilename = fhs[0].Filename
				gotTelDiagCT = fhs[0].Header.Get("Content-Type")
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(TelemetryUploadResult{
				OK:             true,
				ID:             "tel_contract_0001",
				ReportKind:     meta.ReportKind,
				PeriodDay:      meta.PeriodDay,
				LastUploadedAt: "2026-01-15T00:00:00Z",
			})
		}))
		defer srv.Close()

		store := NewMemoryStore()
		if err := store.SaveFeedbackCode(t.Context(), vectorCode.ExpectedCanonical); err != nil {
			t.Fatal(err)
		}
		svc := NewService(Options{
			Endpoint:   srv.URL + "/api/feedback/v1",
			HTTPClient: srv.Client(),
			AppVersion: meta.Summary.AppVersion,
			Store:      store,
		})
		defer svc.Close()

		telRes, err := svc.UploadTelemetry(t.Context(), TelemetryUploadInput{
			ReportKind:     meta.ReportKind,
			PeriodDay:      meta.PeriodDay,
			SummaryJSON:    summaryBytes,
			DiagnosticsRaw: syntheticDirtyDiag,
		})
		if err != nil {
			t.Fatalf("UploadTelemetry with golden summary failed: %v", err)
		}
		if !telRes.OK || telRes.ReportKind != meta.ReportKind || telRes.PeriodDay != meta.PeriodDay {
			t.Fatalf("unexpected TelemetryUploadResult: %+v", telRes)
		}
		if gotTelDiagFilename != meta.DiagnosticsFilename || gotTelDiagCT != meta.DiagnosticsContentType {
			t.Fatalf("telemetry diagnostics part mismatch: (%q, %q), want (%q, %q)",
				gotTelDiagFilename, gotTelDiagCT, meta.DiagnosticsFilename, meta.DiagnosticsContentType)
		}
		var roundTrippedSummary TelemetrySummary
		if err := decodeStrictJSON([]byte(gotTelFields["summaryJson"]), &roundTrippedSummary); err != nil {
			t.Fatalf("strict decode uploaded summaryJson: %v", err)
		}
		if !reflect.DeepEqual(roundTrippedSummary, meta.Summary) {
			t.Fatalf("round-tripped TelemetrySummary mismatch:\ngot:  %+v\nwant: %+v", roundTrippedSummary, meta.Summary)
		}

		// Live Service.BuildTelemetrySummary() reverse nested-field drift closure:
		// if any Go production struct adds/renames a nested JSON field without updating
		// diagnostics_bundle_meta.golden.json, this check fails immediately.
		var rawMetaMap map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rawMetaMap); err != nil {
			t.Fatalf("unmarshal golden meta raw map: %v", err)
		}
		goldenSummaryRaw := rawMetaMap["summary"]
		if len(goldenSummaryRaw) == 0 {
			t.Fatal("diagnostics_bundle_meta.golden.json missing summary object")
		}

		var summaryRequiredPaths []string
		for _, p := range manifest.RequiredFields["diagnostics_bundle_meta.golden.json"] {
			if trimmed, ok := strings.CutPrefix(p, "summary."); ok {
				summaryRequiredPaths = append(summaryRequiredPaths, trimmed)
			}
		}
		if len(summaryRequiredPaths) == 0 {
			t.Fatal("manifest.requiredFields missing summary.* entries")
		}

		liveMetrics := diagnostics.NewTelemetryMetrics()
		for _, bucket := range manifest.AllowedTelemetryBuckets {
			liveMetrics.RecordDurationMs(bucket, 12)
		}
		liveMetrics.RecordError()

		liveGate := upgrade.NewGate(nil)
		liveGate.BeginUpgrade()
		liveGate.RegisterTask("main_db_upgrade", "升级主库")
		liveGate.UpdateSubStageProgress("main_db_upgrade", "completed", 100, 100, "done")
		liveGate.FinishTask("main_db_upgrade", nil)
		liveGate.MarkReady()

		liveSvc := NewService(Options{
			Endpoint:         srv.URL + "/api/feedback/v1",
			HTTPClient:       srv.Client(),
			AppVersion:       meta.Summary.AppVersion,
			Store:            store,
			TelemetryMetrics: liveMetrics,
			UpgradeGate:      liveGate,
			LibraryScaleProvider: func(context.Context) TelemetryScaleRaw {
				return TelemetryScaleRaw{
					LibrariesCount: 2,
					SeriesCount:    1500,
					BooksCount:     15000,
					MainDBBytes:    200 << 20,
					AuxDBBytes:     2 << 30,
				}
			},
			RuntimeHintProvider: func() string { return "docker" },
		})
		defer liveSvc.Close()

		liveSummary, liveSummaryRaw, err := liveSvc.BuildTelemetrySummary(t.Context())
		if err != nil {
			t.Fatalf("live Service.BuildTelemetrySummary failed: %v", err)
		}
		if liveSummary.SchemaVersion != 1 {
			t.Fatalf("live TelemetrySummary.SchemaVersion = %d, want 1", liveSummary.SchemaVersion)
		}
		if len(liveSummaryRaw) > MaxTelemetrySummaryBytes {
			t.Fatalf("live TelemetrySummary exceeds %d bytes: %d", MaxTelemetrySummaryBytes, len(liveSummaryRaw))
		}
		if containsFeedbackCodeLeak(string(liveSummaryRaw), vectorCode.ExpectedCanonical) {
			t.Fatalf("live TelemetrySummary leaked feedback code")
		}
		assertJSONKeyTreeEqual(t, "Service.BuildTelemetrySummary vs diagnostics_bundle_meta.golden.json#summary", liveSummaryRaw, goldenSummaryRaw)
		assertRequiredPathsPresent(t, "Service.BuildTelemetrySummary", liveSummaryRaw, summaryRequiredPaths)
		var strictLiveSummary TelemetrySummary
		if err := decodeStrictJSON(liveSummaryRaw, &strictLiveSummary); err != nil {
			t.Fatalf("strict decode live Service.BuildTelemetrySummary JSON: %v", err)
		}

		// Also verify the no-upgrade path omits only upgradeWaterfall while preserving exact nested keys.
		noUpgradeSvc := NewService(Options{
			Endpoint:         srv.URL + "/api/feedback/v1",
			HTTPClient:       srv.Client(),
			AppVersion:       meta.Summary.AppVersion,
			Store:            store,
			TelemetryMetrics: liveMetrics,
			RuntimeHintProvider: func() string {
				return "docker"
			},
		})
		defer noUpgradeSvc.Close()
		_, liveNoUpgradeRaw, err := noUpgradeSvc.BuildTelemetrySummary(t.Context())
		if err != nil {
			t.Fatalf("no-upgrade Service.BuildTelemetrySummary failed: %v", err)
		}
		var goldenSummaryNoUpgrade map[string]any
		if err := json.Unmarshal(goldenSummaryRaw, &goldenSummaryNoUpgrade); err != nil {
			t.Fatalf("unmarshal golden summary map: %v", err)
		}
		delete(goldenSummaryNoUpgrade, "upgradeWaterfall")
		goldenSummaryNoUpgradeRaw, err := json.Marshal(goldenSummaryNoUpgrade)
		if err != nil {
			t.Fatalf("marshal golden summary without upgradeWaterfall: %v", err)
		}
		assertJSONKeyTreeEqual(t, "Service.BuildTelemetrySummary(no-upgrade) vs golden summary(no-upgrade)", liveNoUpgradeRaw, goldenSummaryNoUpgradeRaw)
	})

	t.Run("error_response", func(t *testing.T) {
		raw := readContractFile(t, "error_response.golden.json")

		// Decode directly into the real production workerEnvelope struct with DisallowUnknownFields.
		var env workerEnvelope
		if err := decodeStrictJSON(raw, &env); err != nil {
			t.Fatalf("strict decode error_response.golden.json into workerEnvelope: %v", err)
		}
		if env.OK == nil || *env.OK {
			t.Fatalf("golden error_response ok must be false")
		}
		if env.Code != "RATE_LIMITED" || env.Message == "" || env.RetryAfterSec <= 0 {
			t.Fatalf("unexpected golden error_response values: %+v", env)
		}
		remarshaled, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("remarshal workerEnvelope: %v", err)
		}
		assertJSONKeyTreeEqual(t, "error_response.golden.json", remarshaled, raw)
		assertRequiredPathsPresent(t, "error_response.golden.json", remarshaled, manifest.RequiredFields["error_response.golden.json"])
		assertUnknownFieldRejected(t, "error_response.golden.json", raw, func() any { return &workerEnvelope{} })

		// End-to-end wire check through real Service.doJSONRequest -> *APIError + HTTPStatusFromError.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/feedback/v1/submit":
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write(raw)
			case "/api/feedback/v1/verify":
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":      false,
					"code":    "INVALID_CODE",
					"message": "反馈码无效",
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		store := NewMemoryStore()
		if err := store.SaveFeedbackCode(t.Context(), vectorCode.ExpectedCanonical); err != nil {
			t.Fatal(err)
		}
		svc := NewService(Options{
			Endpoint:   srv.URL + "/api/feedback/v1",
			HTTPClient: srv.Client(),
			AppVersion: "v0.0.0-contract",
			Store:      store,
		})
		defer svc.Close()

		_, err = svc.Submit(t.Context(), SubmitInput{
			Category:    CategoryBug,
			Title:       "Synthetic rate limit check",
			Description: "Synthetic description with more than ten characters verifying error parsing.",
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("expected *APIError from golden 429 response, got %T (%v)", err, err)
		}
		if apiErr.StatusCode != http.StatusTooManyRequests || apiErr.Code != env.Code ||
			apiErr.RetryAfterSec != env.RetryAfterSec || apiErr.Message != env.Message {
			t.Fatalf("parsed APIError mismatch: got=%+v want=(429, %q, %d, %q)",
				apiErr, env.Code, env.RetryAfterSec, env.Message)
		}
		if gotStatus := HTTPStatusFromError(err); gotStatus != http.StatusTooManyRequests {
			t.Fatalf("HTTPStatusFromError(429) = %d, want 429", gotStatus)
		}
		if gotDiag := apiErr.DiagnosticCode(); gotDiag != "RATE_LIMITED" {
			t.Fatalf("DiagnosticCode() = %q, want RATE_LIMITED", gotDiag)
		}

		// Remote 401 MUST map to local HTTP 422 (never 401) to prevent kicking out admin sessions.
		_, bindErr := svc.Bind(t.Context(), vectorCode.ExpectedFormatted)
		if gotStatus := HTTPStatusFromError(bindErr); gotStatus != http.StatusUnprocessableEntity {
			t.Fatalf("HTTPStatusFromError(remote 401) = %d, want 422", gotStatus)
		}
	})

	t.Run("json_key_tree_drift_detector_negative_checks", func(t *testing.T) {
		raw := readContractFile(t, "diagnostics_bundle_meta.golden.json")

		// 1. Extra nested field inside summary.runtime must fail.
		extraRuntime := injectUnknownField(t, raw, "summary", "runtime")
		if err := compareJSONKeyTrees(extraRuntime, raw); err == nil {
			t.Fatal("expected compareJSONKeyTrees to reject extra nested field under summary.runtime")
		}

		// 2. Extra field inside array element summary.upgradeWaterfall.tasks[0] must fail.
		var mutatedTask map[string]any
		if err := json.Unmarshal(raw, &mutatedTask); err != nil {
			t.Fatal(err)
		}
		tasks := mutatedTask["summary"].(map[string]any)["upgradeWaterfall"].(map[string]any)["tasks"].([]any)
		tasks[0].(map[string]any)["__extraTaskField__"] = true
		extraTaskBytes, err := json.Marshal(mutatedTask)
		if err != nil {
			t.Fatal(err)
		}
		if err := compareJSONKeyTrees(extraTaskBytes, raw); err == nil {
			t.Fatal("expected compareJSONKeyTrees to reject extra field inside summary.upgradeWaterfall.tasks[0]")
		}

		// 3. Missing nested field under summary.libraryScale must fail.
		var missingScale map[string]any
		if err := json.Unmarshal(raw, &missingScale); err != nil {
			t.Fatal(err)
		}
		delete(missingScale["summary"].(map[string]any)["libraryScale"].(map[string]any), "seriesBucket")
		missingScaleBytes, err := json.Marshal(missingScale)
		if err != nil {
			t.Fatal(err)
		}
		if err := compareJSONKeyTrees(missingScaleBytes, raw); err == nil {
			t.Fatal("expected compareJSONKeyTrees to reject missing nested field summary.libraryScale.seriesBucket")
		}

		// 4. Scalar JSON type drift (number -> string) must fail.
		var wrongType map[string]any
		if err := json.Unmarshal(raw, &wrongType); err != nil {
			t.Fatal(err)
		}
		wrongType["summary"].(map[string]any)["runtime"].(map[string]any)["numCPU"] = "4"
		wrongTypeBytes, err := json.Marshal(wrongType)
		if err != nil {
			t.Fatal(err)
		}
		if err := compareJSONKeyTrees(wrongTypeBytes, raw); err == nil {
			t.Fatal("expected compareJSONKeyTrees to reject scalar JSON type drift on summary.runtime.numCPU")
		}
	})
}
