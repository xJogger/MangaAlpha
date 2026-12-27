package webdav

// INVARIANT(§3.4, §5.1, §5.3)

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	UserAgent          = "fake-komga-115/2.0"
	defaultMaxAttempts = 3
)

var (
	ErrRangeNotSupported = errors.New("WebDAV server did not return 206 Partial Content")
	ErrAuthFailed        = errors.New("WebDAV authentication failed")
	ErrNotFound          = errors.New("WebDAV resource not found")
)

type Entry struct {
	RelPath    string    `json:"relPath"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ETag       string    `json:"etag"`
	IsDir      bool      `json:"isDir"`
	ModifiedAt time.Time `json:"modifiedAt"`
}

type Manager struct {
	mu                   sync.Mutex
	clients              map[string]*accountRuntime
	allowLoopbackForTest bool
}

type accountRuntime struct {
	signature string
	http      *http.Client
	limiter   *netlimit.DualChannelLimiter
}

func NewManager() *Manager {
	return &Manager{
		clients: make(map[string]*accountRuntime),
	}
}

func ValidateBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("WebDAV base URL is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return "", errors.New("invalid WebDAV URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("WebDAV URL must start with http:// or https://")
	}
	if parsed.Host == "" {
		return "", errors.New("WebDAV URL must include a host")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("WebDAV base URL must not contain query parameters or fragments")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.User = nil
	cleaned := parsed.String()
	if _, err := netguard.ValidatePinnedOriginURL(
		cleaned,
		netguard.WithAllowPrivateLAN(true),
		netguard.WithAllowLoopback(true),
	); err != nil {
		return "", err
	}
	return cleaned, nil
}

func CleanRemotePath(raw string) string {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if raw == "" || raw == "/" || raw == "." {
		return "/"
	}
	cleaned := path.Clean("/" + raw)
	if cleaned == "" {
		return "/"
	}
	return cleaned
}

func JoinRemotePath(basePath, subPath string) string {
	base := CleanRemotePath(basePath)
	sub := strings.Trim(strings.ReplaceAll(subPath, "\\", "/"), "/")
	if sub == "" || sub == "." {
		return base
	}
	return CleanRemotePath(path.Join(base, sub))
}

func (m *Manager) TestConnection(ctx context.Context, account database.WebDAVAccountSecret) error {
	_, err := m.propfind(ctx, account, "/", "0")
	return err
}

func (m *Manager) ListFolders(
	ctx context.Context,
	account database.WebDAVAccountSecret,
	remoteDir string,
) (current string, parent string, folders []Entry, err error) {
	current = CleanRemotePath(remoteDir)
	if current != "/" {
		parent = path.Dir(current)
		if parent == "." || parent == "" {
			parent = "/"
		}
	}
	entries, err := m.ListDirectory(ctx, account, current, "")
	if err != nil {
		return "", "", nil, err
	}
	folders = make([]Entry, 0)
	for _, entry := range entries {
		if entry.IsDir {
			entry.RelPath = JoinRemotePath(current, entry.Name)
			folders = append(folders, entry)
		}
	}
	slices.SortFunc(folders, func(a, b Entry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return current, parent, folders, nil
}

// ListDirectory lists immediate children of targetRemoteDir.
// Returned Entry.RelPath is relative to libraryRootPath (using forward slashes).
func (m *Manager) ListDirectory(
	ctx context.Context,
	account database.WebDAVAccountSecret,
	targetRemoteDir string,
	libraryRootPath string,
) ([]Entry, error) {
	items, err := m.propfind(ctx, account, targetRemoteDir, "1")
	if err != nil {
		return nil, err
	}
	rootClean := CleanRemotePath(libraryRootPath)
	out := make([]Entry, 0, len(items))
	for _, item := range items {
		if isIgnoredName(item.Name) {
			continue
		}
		relToRoot := strings.TrimPrefix(item.RelPath, rootClean)
		relToRoot = strings.TrimPrefix(relToRoot, "/")
		if relToRoot == "" {
			continue
		}
		item.RelPath = relToRoot
		out = append(out, item)
	}
	return out, nil
}

func (m *Manager) StatFileSize(
	ctx context.Context,
	account database.WebDAVAccountSecret,
	libraryRootPath string,
	fileRelPath string,
) (int64, error) {
	rt, cleanup, err := m.runtimeFor(account)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	fullRemotePath := JoinRemotePath(libraryRootPath, fileRelPath)
	targetURL, _, err := buildTargetURL(account.BaseURL, fullRemotePath, false)
	if err != nil {
		return 0, err
	}
	resp, err := m.doWithRetry(ctx, rt, "stat", func() (*http.Request, error) {
		req, rErr := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
		if rErr != nil {
			return nil, rErr
		}
		req.Header.Set("User-Agent", UserAgent)
		if account.Username != "" || account.Password != "" {
			req.SetBasicAuth(account.Username, account.Password)
		}
		return req, nil
	})
	if err == nil {
		cl := resp.ContentLength
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && cl > 0 {
			return cl, nil
		}
	}
	// Fallback to PROPFIND Depth: 0 (some WebDAV servers omit Content-Length on HEAD).
	entries, pErr := m.propfind(ctx, account, fullRemotePath, "0")
	if pErr != nil {
		if err != nil {
			return 0, err
		}
		return 0, pErr
	}
	for _, entry := range entries {
		if !entry.IsDir && entry.Size > 0 {
			return entry.Size, nil
		}
	}
	return 0, errors.New("WebDAV server did not report file size")
}

// FetchRange performs rate-limited HTTP Range reads and rejects HTTP 200 full-body
// fallbacks with ErrRangeNotSupported while suppressing ERROR logs on context.Canceled.
func (m *Manager) FetchRange(
	ctx context.Context,
	account database.WebDAVAccountSecret,
	libraryRootPath string,
	fileRelPath string,
	start, end int64,
) ([]byte, error) {
	if end < start || start < 0 || end-start >= math.MaxInt64-1 {
		return nil, errors.New("invalid range bounds")
	}
	expected := end - start + 1
	rt, cleanup, err := m.runtimeFor(account)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	fullRemotePath := JoinRemotePath(libraryRootPath, fileRelPath)
	targetURL, _, err := buildTargetURL(account.BaseURL, fullRemotePath, false)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	resp, err := m.doWithRetry(ctx, rt, "range", func() (*http.Request, error) {
		req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if rErr != nil {
			return nil, rErr
		}
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("Accept-Encoding", "identity")
		if account.Username != "" || account.Password != "" {
			req.SetBasicAuth(account.Username, account.Password)
		}
		return req, nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		code := diagnostics.ClassifyError(err)
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "fetch",
			Code:       code,
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     err.Error(),
			Meta:       map[string]any{"provider": database.ProviderWebDAV, "sizeBytes": expected},
		})
		return nil, fmt.Errorf("WebDAV range request failed (%s): %w", code, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "fetch",
			Status:     resp.StatusCode,
			Code:       "RANGE_NOT_SUPPORTED",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     "WebDAV server returned HTTP 200 instead of 206 Partial Content",
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, ErrRangeNotSupported
	case http.StatusUnauthorized, http.StatusForbidden:
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "fetch",
			Status:     resp.StatusCode,
			Code:       "AUTH_FAILED",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     fmt.Sprintf("WebDAV range returned HTTP %d", resp.StatusCode),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, ErrAuthFailed
	case http.StatusNotFound:
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "fetch",
			Status:     resp.StatusCode,
			Code:       "NOT_FOUND",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     "WebDAV range target not found",
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, ErrNotFound
	case http.StatusPartialContent:
		return handlePartialRangeResponse(resp, start, end, expected, started)
	default:
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "fetch",
			Status:     resp.StatusCode,
			Code:       fmt.Sprintf("HTTP_%d", resp.StatusCode),
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     fmt.Sprintf("WebDAV range returned HTTP %d", resp.StatusCode),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, fmt.Errorf("WebDAV range returned HTTP %d", resp.StatusCode)
	}
}

type parsedContentRange struct {
	start    int64
	end      int64
	total    int64
	hasTotal bool
}

func parseContentRange(header string) (parsedContentRange, bool) {
	header = strings.TrimSpace(header)
	if len(header) < 7 || !strings.EqualFold(header[:6], "bytes ") {
		return parsedContentRange{}, false
	}
	rest := strings.TrimSpace(header[6:])
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || slash+1 >= len(rest) || strings.IndexByte(rest[slash+1:], '/') >= 0 {
		return parsedContentRange{}, false
	}
	rangePart := strings.TrimSpace(rest[:slash])
	totalPart := strings.TrimSpace(rest[slash+1:])
	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 || dash+1 >= len(rangePart) {
		return parsedContentRange{}, false
	}
	s, err1 := strconv.ParseInt(strings.TrimSpace(rangePart[:dash]), 10, 64)
	e, err2 := strconv.ParseInt(strings.TrimSpace(rangePart[dash+1:]), 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s || e-s == math.MaxInt64 {
		return parsedContentRange{}, false
	}
	cr := parsedContentRange{start: s, end: e}
	if totalPart != "*" {
		total, err := strconv.ParseInt(totalPart, 10, 64)
		if err != nil || total <= 0 || e >= total {
			return parsedContentRange{}, false
		}
		cr.total = total
		cr.hasTotal = true
	}
	return cr, true
}

func validatePartialContentRange(header string, reqStart, reqEnd, expected int64) (int64, error) {
	cr, ok := parseContentRange(header)
	if !ok {
		return 0, fmt.Errorf("WebDAV 206 response has invalid Content-Range %q", header)
	}
	if cr.start != reqStart || cr.end > reqEnd {
		return 0, fmt.Errorf("WebDAV 206 Content-Range %d-%d does not match requested %d-%d", cr.start, cr.end, reqStart, reqEnd)
	}
	rangeLen := cr.end - cr.start + 1
	if rangeLen < expected {
		if !cr.hasTotal || cr.total <= reqStart || cr.end+1 != cr.total {
			return 0, fmt.Errorf("WebDAV 206 Content-Range %d-%d ended before requested end %d", cr.start, cr.end, reqEnd)
		}
	}
	return rangeLen, nil
}

func handlePartialRangeResponse(resp *http.Response, start, end, expected int64, started time.Time) ([]byte, error) {
	wantLen, crErr := validatePartialContentRange(resp.Header.Get("Content-Range"), start, end, expected)
	if crErr != nil {
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "short_read",
			Status:     resp.StatusCode,
			Code:       "RANGE_SHORT_READ",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     crErr.Error(),
			Meta:       map[string]any{"provider": database.ProviderWebDAV, "sizeBytes": expected},
		})
		return nil, crErr
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, expected+1))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		code := diagnostics.ClassifyError(err)
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "read_body",
			Status:     resp.StatusCode,
			Code:       code,
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     err.Error(),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, fmt.Errorf("WebDAV range body read failed (%s): %w", code, err)
	}
	if int64(len(data)) != wantLen {
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "range",
			Action:     "short_read",
			Status:     resp.StatusCode,
			Code:       "RANGE_SHORT_READ",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     fmt.Sprintf("WebDAV range returned %d bytes, expected %d", len(data), wantLen),
			Meta:       map[string]any{"provider": database.ProviderWebDAV, "sizeBytes": wantLen, "actualBytes": len(data)},
		})
		return nil, fmt.Errorf("WebDAV range returned %d bytes, expected %d", len(data), wantLen)
	}
	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:      diagnostics.LevelDebug,
		Component:  "webdav",
		Stage:      "range",
		Action:     "fetch",
		Status:     resp.StatusCode,
		DurationMs: time.Since(started).Milliseconds(),
		Meta:       map[string]any{"provider": database.ProviderWebDAV, "sizeBytes": len(data)},
	})
	return data, nil
}

var propfindBody = []byte(`<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:">
  <d:prop>
    <d:resourcetype/>
    <d:getcontentlength/>
    <d:getlastmodified/>
    <d:getetag/>
    <d:displayname/>
  </d:prop>
</d:propfind>`)

func (m *Manager) propfind(
	ctx context.Context,
	account database.WebDAVAccountSecret,
	remoteDir string,
	depth string,
) ([]Entry, error) {
	rt, cleanup, err := m.runtimeFor(account)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	cleanDir := CleanRemotePath(remoteDir)
	targetURL, expectedSelfPath, err := buildTargetURL(account.BaseURL, cleanDir, true)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	resp, err := m.doWithRetry(ctx, rt, "propfind", func() (*http.Request, error) {
		req, rErr := http.NewRequestWithContext(ctx, "PROPFIND", targetURL, bytes.NewReader(propfindBody))
		if rErr != nil {
			return nil, rErr
		}
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Depth", depth)
		req.Header.Set("Content-Type", "application/xml; charset=utf-8")
		if account.Username != "" || account.Password != "" {
			req.SetBasicAuth(account.Username, account.Password)
		}
		return req, nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		code := diagnostics.ClassifyError(err)
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "propfind",
			Action:     "list",
			Code:       code,
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     err.Error(),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, fmt.Errorf("failed to connect to WebDAV server (%s): %w", code, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "propfind",
			Action:     "list",
			Status:     resp.StatusCode,
			Code:       "AUTH_FAILED",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     fmt.Sprintf("WebDAV PROPFIND returned HTTP %d", resp.StatusCode),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, ErrAuthFailed
	case http.StatusNotFound:
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "propfind",
			Action:     "list",
			Status:     resp.StatusCode,
			Code:       "NOT_FOUND",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     "WebDAV directory not found",
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusMultiStatus && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "propfind",
			Action:     "list",
			Status:     resp.StatusCode,
			Code:       fmt.Sprintf("HTTP_%d", resp.StatusCode),
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     fmt.Sprintf("WebDAV PROPFIND returned HTTP %d", resp.StatusCode),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, fmt.Errorf("WebDAV PROPFIND returned HTTP %d", resp.StatusCode)
	}
	rawXML, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	baseParsed, err := url.Parse(account.BaseURL)
	if err != nil {
		return nil, err
	}
	basePrefix := strings.TrimRight(decodeURLPath(baseParsed.EscapedPath()), "/")
	entries, parseErr := parseMultiStatus(rawXML, basePrefix, expectedSelfPath, cleanDir, depth == "0")
	if parseErr != nil {
		diagnostics.Default().Record(diagnostics.Event{
			Level:      diagnostics.LevelError,
			Component:  "webdav",
			Stage:      "propfind",
			Action:     "parse_xml",
			Status:     resp.StatusCode,
			Code:       "XML_PARSE_ERROR",
			DurationMs: time.Since(started).Milliseconds(),
			Detail:     parseErr.Error(),
			Meta:       map[string]any{"provider": database.ProviderWebDAV},
		})
		return nil, parseErr
	}
	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:      diagnostics.LevelDebug,
		Component:  "webdav",
		Stage:      "propfind",
		Action:     "list",
		Status:     resp.StatusCode,
		DurationMs: time.Since(started).Milliseconds(),
		Meta:       map[string]any{"provider": database.ProviderWebDAV, "files": len(entries)},
	})
	return entries, nil
}

// doWithRetry applies unified per-account rate limiting across PROPFIND, STAT, and Range
// requests using pooled transports and bounded retry backoffs.
func (m *Manager) doWithRetry(
	ctx context.Context,
	rt *accountRuntime,
	stage string,
	buildReq func() (*http.Request, error),
) (*http.Response, error) {
	var lastErr error
	for attempt := 1; attempt <= defaultMaxAttempts; attempt++ {
		if err := rt.limiter.Wait(ctx); err != nil {
			return nil, err
		}
		req, err := buildReq()
		if err != nil {
			return nil, err
		}
		resp, err := rt.http.Do(req)
		if err == nil {
			if !isRetryableHTTPStatus(resp.StatusCode) || attempt == defaultMaxAttempts {
				return resp, nil
			}
			delay := retryDelay(attempt, resp.Header.Get("Retry-After"))
			status := resp.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			diagnostics.Default().Record(diagnostics.Event{
				Level:     diagnostics.LevelWarn,
				Component: "webdav",
				Stage:     stage,
				Action:    "retry_http",
				Status:    status,
				Code:      fmt.Sprintf("HTTP_%d", status),
				Detail:    fmt.Sprintf("retrying WebDAV %s after HTTP %d", stage, status),
				Meta: map[string]any{
					"provider":     database.ProviderWebDAV,
					"attempt":      attempt,
					"maxAttempts":  defaultMaxAttempts,
					"retryAfterMs": delay.Milliseconds(),
				},
			})
			if !sleepWithContext(ctx, delay) {
				return nil, ctx.Err()
			}
			continue
		}
		lastErr = err
		if ctx.Err() != nil || !isRetryableNetError(err) || attempt == defaultMaxAttempts {
			return nil, err
		}
		delay := retryDelay(attempt, "")
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelWarn,
			Component: "webdav",
			Stage:     stage,
			Action:    "retry_net",
			Code:      diagnostics.ClassifyError(err),
			Detail:    err.Error(),
			Meta: map[string]any{
				"provider":     database.ProviderWebDAV,
				"attempt":      attempt,
				"maxAttempts":  defaultMaxAttempts,
				"retryAfterMs": delay.Milliseconds(),
			},
		})
		if !sleepWithContext(ctx, delay) {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func isRetryableHTTPStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isRetryableNetError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, netguard.ErrSSRFBlocked) ||
		errors.Is(err, netguard.ErrCrossOriginRedirectBlocked) ||
		errors.Is(err, netguard.ErrInvalidURL) ||
		errors.Is(err, netguard.ErrTooManyRedirects) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "x509:") || strings.Contains(msg, "tls:") || strings.Contains(msg, "unsupported protocol") {
		return false
	}
	return true
}

func retryDelay(attempt int, retryAfter string) time.Duration {
	if s := strings.TrimSpace(retryAfter); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
			d := time.Duration(secs) * time.Second
			if d > 3*time.Second {
				d = 3 * time.Second
			}
			return d
		}
	}
	switch attempt {
	case 1:
		return 250 * time.Millisecond
	case 2:
		return 750 * time.Millisecond
	default:
		return 1500 * time.Millisecond
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type xmlMultiStatus struct {
	Responses []xmlResponse `xml:"response"`
}

type xmlResponse struct {
	Href      string        `xml:"href"`
	PropStats []xmlPropStat `xml:"propstat"`
}

type xmlPropStat struct {
	Status string  `xml:"status"`
	Prop   xmlProp `xml:"prop"`
}

type xmlProp struct {
	ResourceType xmlResourceType `xml:"resourcetype"`
	Length       string          `xml:"getcontentlength"`
	LastModified string          `xml:"getlastmodified"`
	ETag         string          `xml:"getetag"`
	DisplayName  string          `xml:"displayname"`
}

type xmlResourceType struct {
	Collection *struct{} `xml:"collection"`
}

func parseMultiStatus(
	rawXML []byte,
	basePrefix string,
	expectedSelfPath string,
	cleanDir string,
	includeSelf bool,
) ([]Entry, error) {
	var doc xmlMultiStatus
	if err := xml.Unmarshal(rawXML, &doc); err != nil {
		return nil, fmt.Errorf("parse WebDAV XML: %w", err)
	}
	selfTrimmed := strings.TrimRight(expectedSelfPath, "/")
	if selfTrimmed == "" {
		selfTrimmed = "/"
	}
	out := make([]Entry, 0, len(doc.Responses))
	for _, resp := range doc.Responses {
		prop, ok := pickOKProp(resp.PropStats)
		if !ok {
			continue
		}
		decodedPath := extractDecodedPath(resp.Href)
		if decodedPath == "" {
			continue
		}
		trimmed := strings.TrimRight(decodedPath, "/")
		if trimmed == "" {
			trimmed = "/"
		}
		if trimmed == selfTrimmed {
			if !includeSelf {
				continue
			}
		}
		isDir := prop.ResourceType.Collection != nil || strings.HasSuffix(resp.Href, "/")
		relToBase := trimmed
		if basePrefix != "" && basePrefix != "/" {
			if !strings.HasPrefix(relToBase, basePrefix+"/") && relToBase != basePrefix {
				continue
			}
			relToBase = strings.TrimPrefix(relToBase, basePrefix)
		}
		relToBase = CleanRemotePath(relToBase)
		if !includeSelf {
			parentOfEntry := path.Dir(relToBase)
			if parentOfEntry == "." || parentOfEntry == "" {
				parentOfEntry = "/"
			}
			if parentOfEntry != cleanDir {
				continue
			}
		}
		name := path.Base(relToBase)
		if name == "/" || name == "." || name == "" {
			name = strings.TrimSpace(prop.DisplayName)
		}
		var size int64
		if s := strings.TrimSpace(prop.Length); s != "" {
			size, _ = strconv.ParseInt(s, 10, 64)
		}
		modTime := parseWebDAVTime(prop.LastModified)
		etag := strings.Trim(strings.TrimSpace(prop.ETag), `"`)
		out = append(out, Entry{
			RelPath:    relToBase,
			Name:       name,
			Size:       size,
			ETag:       etag,
			IsDir:      isDir,
			ModifiedAt: modTime,
		})
	}
	return out, nil
}

func pickOKProp(stats []xmlPropStat) (xmlProp, bool) {
	if len(stats) == 0 {
		return xmlProp{}, false
	}
	for _, st := range stats {
		s := strings.TrimSpace(st.Status)
		if s == "" || strings.Contains(s, " 200 ") || strings.HasSuffix(s, " 200") {
			return st.Prop, true
		}
	}
	return xmlProp{}, false
}

func extractDecodedPath(href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
		parsed, err := url.Parse(href)
		if err != nil {
			return ""
		}
		return decodeURLPath(parsed.EscapedPath())
	}
	if idx := strings.IndexAny(href, "?#"); idx >= 0 {
		href = href[:idx]
	}
	return decodeURLPath(href)
}

func decodeURLPath(escaped string) string {
	if escaped == "" {
		return "/"
	}
	parts := strings.Split(escaped, "/")
	for i, part := range parts {
		if unescaped, err := url.PathUnescape(part); err == nil {
			parts[i] = unescaped
		}
	}
	joined := strings.Join(parts, "/")
	if !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	return joined
}

func buildTargetURL(baseURL, remotePath string, trailingSlash bool) (fullURL string, decodedFullPath string, err error) {
	baseParsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil {
		return "", "", err
	}
	baseDecoded := strings.TrimRight(decodeURLPath(baseParsed.EscapedPath()), "/")
	cleanRel := CleanRemotePath(remotePath)

	var segments []string
	for _, seg := range strings.Split(strings.TrimPrefix(baseDecoded, "/"), "/") {
		if seg != "" {
			segments = append(segments, seg)
		}
	}
	for _, seg := range strings.Split(strings.TrimPrefix(cleanRel, "/"), "/") {
		if seg != "" {
			segments = append(segments, seg)
		}
	}

	escapedSegs := make([]string, len(segments))
	for i, seg := range segments {
		escapedSegs[i] = url.PathEscape(seg)
	}
	rawPath := "/" + strings.Join(escapedSegs, "/")
	decodedPath := "/" + strings.Join(segments, "/")
	if trailingSlash && rawPath != "/" {
		rawPath += "/"
		decodedPath += "/"
	}
	target := *baseParsed
	target.Path = decodedPath
	target.RawPath = rawPath
	return target.String(), decodedPath, nil
}

func parseWebDAVTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	layouts := []string{
		http.TimeFormat,
		time.RFC1123,
		time.RFC1123Z,
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, _2 Jan 2006 15:04:05 MST",
		"Mon, _2 Jan 2006 15:04:05 -0700",
		time.RFC3339,
		time.RFC3339Nano,
		time.RFC850,
		time.ANSIC,
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func (m *Manager) RemoveAccount(accountID string) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	m.mu.Lock()
	existing := m.clients[accountID]
	delete(m.clients, accountID)
	m.mu.Unlock()
	if existing != nil && existing.http != nil {
		existing.http.CloseIdleConnections()
	}
}

func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clients := make([]*accountRuntime, 0, len(m.clients))
	for id, rt := range m.clients {
		clients = append(clients, rt)
		delete(m.clients, id)
	}
	m.mu.Unlock()
	for _, rt := range clients {
		if rt != nil && rt.http != nil {
			rt.http.CloseIdleConnections()
		}
	}
}

func newAccountRuntime(
	sig string,
	baseURL string,
	account database.WebDAVAccountSecret,
	rps float64,
	allowLoopbackForTest bool,
) (*accountRuntime, error) {
	opts := []netguard.ClientOption{
		netguard.WithAllowPrivateLAN(true),
		netguard.WithAllowLoopback(true),
		netguard.WithInsecureSkipVerify(account.InsecureTLS),
		netguard.WithAllowCrossOriginMediaRedirect(true),
	}
	if allowLoopbackForTest {
		opts = append(opts, netguard.WithAllowLoopbackForTest(true))
	}
	httpClient, err := netguard.NewPinnedOriginClient(baseURL, 90*time.Second, opts...)
	if err != nil {
		return nil, err
	}
	return &accountRuntime{
		signature: sig,
		http:      httpClient,
		limiter:   netlimit.NewDualChannelLimiter(rps, max(1, int(rps))),
	}, nil
}

func (m *Manager) runtimeFor(account database.WebDAVAccountSecret) (*accountRuntime, func(), error) {
	baseURL, err := ValidateBaseURL(account.BaseURL)
	if err != nil {
		return nil, func() {}, err
	}
	rps := account.RatePerSecond
	if rps <= 0 {
		rps = 8
	}
	sig := fmt.Sprintf("%s|%s|%v|%f|%s", baseURL, account.Username, account.InsecureTLS, rps, account.UpdatedAt)
	key := strings.TrimSpace(account.ID)
	if key == "" {
		// Ephemeral account (e.g. TestConnection before saving): never store in m.clients
		// and close idle connections immediately after the request completes.
		rt, err := newAccountRuntime(sig, baseURL, account, rps, m.allowLoopbackForTest)
		if err != nil {
			return nil, func() {}, err
		}
		return rt, func() { rt.http.CloseIdleConnections() }, nil
	}

	m.mu.Lock()
	if existing, ok := m.clients[key]; ok && existing.signature == sig {
		m.mu.Unlock()
		return existing, func() {}, nil
	}
	allowLoopbackForTest := m.allowLoopbackForTest
	m.mu.Unlock()

	rt, err := newAccountRuntime(sig, baseURL, account, rps, allowLoopbackForTest)
	if err != nil {
		return nil, func() {}, err
	}

	m.mu.Lock()
	if existing, ok := m.clients[key]; ok && existing.signature == sig {
		m.mu.Unlock()
		rt.http.CloseIdleConnections()
		return existing, func() {}, nil
	}
	prev := m.clients[key]
	m.clients[key] = rt
	m.mu.Unlock()
	if prev != nil && prev.http != nil {
		prev.http.CloseIdleConnections()
	}
	return rt, func() {}, nil
}

func isIgnoredName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "@eadir", "#recycle", "$recycle.bin", "system volume information", "__macosx", "thumbs.db", "ehthumbs.db", "desktop.ini":
		return true
	default:
		return false
	}
}
