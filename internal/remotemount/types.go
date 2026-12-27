package remotemount

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	HeaderMAInstanceID = "X-MA-Instance-ID"
	HeaderMAMountChain = "X-MA-Mount-Chain"
	MaxRemoteMountHops = 3

	PrefixRMASeries      = "rma:series:"
	PrefixRMABook        = "rma:book:"
	PrefixSuwayomiSeries = "suwayomi:manga:"
	PrefixSuwayomiBook   = "suwayomi:ch:"

	DefaultStartupDelay             = 5 * time.Second
	DefaultSuwayomiPollInterval     = 3 * time.Minute
	DefaultSSEBackoffMin            = 2 * time.Second
	DefaultSSEBackoffMax            = 60 * time.Second
	DefaultMaxPageConcurrency       = 4
	DefaultRangeCacheMaxBytes       = 512 << 20
	DefaultUnlockRateLimitPerMinute = 10

	controlHTTPTimeout     = 30 * time.Second
	mediaReadIdleTimeout   = 45 * time.Second
	sseReadIdleTimeout     = 90 * time.Second
	maxControlResponseSize = 32 << 20
	maxRemoteImageBytes    = 64 << 20
	maxVirtualPageEntries  = 2048
	maxSnapshotPages       = 10000
	defaultSnapshotLimit   = 500
	sseEventSyncDebounce   = 250 * time.Millisecond
)

var (
	// ErrSelfMountLoop is returned when an upstream MangaAlpha instance matches this server's instance identity.
	ErrSelfMountLoop = errors.New("remote self-mount loop detected")
	// ErrMountCycleDetected is returned when an upstream reports a mount chain cycle or hop limit breach.
	ErrMountCycleDetected = errors.New("remote mount cycle or max hop depth exceeded")
	// ErrRemoteEmptyCatalog is returned when a non-empty remote library receives an empty full snapshot.
	ErrRemoteEmptyCatalog = errors.New("refusing to wipe existing remote catalog on empty full snapshot")
	// ErrInvalidRemoteImage is returned when an upstream returns truncated, corrupted, or non-image bytes.
	ErrInvalidRemoteImage = errors.New("upstream returned invalid or truncated image data")
	// ErrTransientUpstream marks transient 424/429/5xx or network failures that must not poison local caches.
	ErrTransientUpstream = errors.New("transient upstream failure")
	// ErrUnsupportedProvider is returned when a library is neither remote_ma nor suwayomi.
	ErrUnsupportedProvider = errors.New("library is not a remote mount provider")
	// ErrInvalidPageNumber is returned when a requested 1-based page number is invalid.
	ErrInvalidPageNumber error = remoteNotFoundError("invalid virtual page number")
	// ErrRemoteNotFound is returned when an upstream explicitly responds with HTTP 404 Not Found.
	ErrRemoteNotFound error = remoteNotFoundError("remote resource not found")
	// ErrAccountNotConfigured is returned when a remote library lacks an account or target binding.
	ErrAccountNotConfigured = errors.New("remote mount library is missing account or target configuration")
	// ErrUpstreamUnlockUnsupported is returned when a provider does not support upstream password proxy unlock.
	ErrUpstreamUnlockUnsupported = errors.New("upstream password proxy unlock is not supported for this provider")
	// ErrUpstreamUnlockRateLimited is returned when per-account unlock proxy rate limit is exceeded.
	ErrUpstreamUnlockRateLimited = errors.New("upstream unlock rate limit exceeded")
	// ErrUpstreamPasswordRequired is returned when an upstream encrypted archive requires a password.
	ErrUpstreamPasswordRequired = errors.New("upstream encrypted archive requires a password")
	// ErrUpstreamPasswordInvalid is returned when an upstream MangaAlpha instance rejects the supplied archive password.
	ErrUpstreamPasswordInvalid = errors.New("upstream rejected archive password")
	// ErrUpstreamAuthFailed is returned when an upstream remote account fails authentication or authorization.
	ErrUpstreamAuthFailed = errors.New("upstream authentication failed")
	// ErrUpstreamEPUBUnsupported is returned when attempting password proxy unlock against an EPUB virtual book.
	ErrUpstreamEPUBUnsupported = errors.New("upstream EPUB does not support archive password unlock")
)

type remoteNotFoundError string

func (e remoteNotFoundError) Error() string  { return string(e) }
func (e remoteNotFoundError) NotFound() bool { return true }
func (e remoteNotFoundError) Unwrap() error  { return sql.ErrNoRows }

type incomingMountChainKey struct{}

// WithIncomingMountChain attaches a normalized incoming X-MA-Mount-Chain header
// value to ctx so outbound remote_ma proxy calls append this instance's ID
// instead of resetting the hop chain.
func WithIncomingMountChain(ctx context.Context, chain string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	chain = strings.TrimSpace(chain)
	if chain == "" {
		return ctx
	}
	return context.WithValue(ctx, incomingMountChainKey{}, chain)
}

// IncomingMountChainFromContext returns any incoming X-MA-Mount-Chain header attached to ctx.
func IncomingMountChainFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	val, _ := ctx.Value(incomingMountChainKey{}).(string)
	return strings.TrimSpace(val)
}

// VirtualPage describes a single page exposed by a remote virtual book.
type VirtualPage struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
}

// VirtualPageData carries validated image bytes fetched for a single virtual page.
type VirtualPageData struct {
	Data      []byte
	MediaType string
	FileName  string
}

// VirtualCoverData carries validated cover image bytes or a 304 NotModified response.
type VirtualCoverData struct {
	Data        []byte
	ContentType string
	ETag        string
	NotModified bool
}

// VirtualBookStream carries a streaming download payload for a remote virtual book.
type VirtualBookStream struct {
	Body        io.ReadCloser
	ContentType string
	FileName    string
	Size        int64
	ModTime     time.Time
}

// RemoteTarget describes a mountable upstream library or Suwayomi category.
type RemoteTarget struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	SeriesCount int    `json:"seriesCount"`
	BookCount   int    `json:"bookCount"`
}

// SyncCounts reports the synced series and book totals for a remote library.
type SyncCounts struct {
	Series int
	Books  int
}

// LocalServerHooks allows the host server to observe sync/index updates and supply cache caps.
type LocalServerHooks struct {
	OnLibrarySynced      func(libraryID string, counts SyncCounts)
	OnBookPagesIndexed   func(bookID string, pageCount int)
	OnSeriesCoverChanged func(libraryID, remoteSeriesID string)
	RangeCacheMaxBytes   func(ctx context.Context) int64
}

type managerConfig struct {
	allowLoopbackForTest     bool
	startupDelay             time.Duration
	suwayomiPollInterval     time.Duration
	sseBackoffMin            time.Duration
	sseBackoffMax            time.Duration
	sseEventDebounce         time.Duration
	sseReadIdleTimeout       time.Duration
	maxPageConcurrency       int
	unlockRateLimitPerMinute int
	hooks                    LocalServerHooks
}

// Option configures a Manager instance.
type Option func(*managerConfig)

func defaultManagerConfig() managerConfig {
	return managerConfig{
		startupDelay:             DefaultStartupDelay,
		suwayomiPollInterval:     DefaultSuwayomiPollInterval,
		sseBackoffMin:            DefaultSSEBackoffMin,
		sseBackoffMax:            DefaultSSEBackoffMax,
		sseEventDebounce:         sseEventSyncDebounce,
		sseReadIdleTimeout:       sseReadIdleTimeout,
		maxPageConcurrency:       DefaultMaxPageConcurrency,
		unlockRateLimitPerMinute: DefaultUnlockRateLimitPerMinute,
	}
}

// WithAllowLoopbackForTest permits canonical loopback origins for in-process httptest upstreams.
func WithAllowLoopbackForTest(allow bool) Option {
	return func(c *managerConfig) {
		c.allowLoopbackForTest = allow
	}
}

// WithSSEReadIdleTimeoutForTest overrides the SSE body idle timeout for deterministic unit tests.
func WithSSEReadIdleTimeoutForTest(d time.Duration) Option {
	return func(c *managerConfig) {
		if d > 0 {
			c.sseReadIdleTimeout = d
		}
	}
}

// WithStartupDelay configures the delay between Start(ctx) and launching background watchers.
func WithStartupDelay(d time.Duration) Option {
	return func(c *managerConfig) {
		if d >= 0 {
			c.startupDelay = d
		}
	}
}

// WithSuwayomiPollInterval configures the lightweight Suwayomi update-timestamp polling cadence.
func WithSuwayomiPollInterval(d time.Duration) Option {
	return func(c *managerConfig) {
		if d > 0 {
			c.suwayomiPollInterval = d
		}
	}
}

// WithUnlockRateLimit configures the per-account sliding-window unlock proxy limit per minute.
func WithUnlockRateLimit(maxPerMinute int) Option {
	return func(c *managerConfig) {
		if maxPerMinute > 0 {
			c.unlockRateLimitPerMinute = maxPerMinute
		}
	}
}

// WithSSEBackoff configures the exponential reconnect backoff bounds for remote_ma SSE streams.
func WithSSEBackoff(minDelay, maxDelay time.Duration) Option {
	return func(c *managerConfig) {
		if minDelay > 0 {
			c.sseBackoffMin = minDelay
		}
		if maxDelay > 0 {
			c.sseBackoffMax = maxDelay
		}
		if c.sseBackoffMax < c.sseBackoffMin {
			c.sseBackoffMax = c.sseBackoffMin
		}
	}
}

// WithMaxPageConcurrency configures the per-account concurrent remote page fetch limit.
func WithMaxPageConcurrency(n int) Option {
	return func(c *managerConfig) {
		if n > 0 {
			c.maxPageConcurrency = n
		}
	}
}

// WithLocalServerHooks registers optional host integration callbacks.
func WithLocalServerHooks(hooks LocalServerHooks) Option {
	return func(c *managerConfig) {
		c.hooks = hooks
	}
}

// ExtractRemoteSeriesID extracts the upstream series or manga identifier from a local series CID.
func ExtractRemoteSeriesID(cid string) (string, bool) {
	cid = strings.TrimSpace(cid)
	if strings.HasPrefix(cid, PrefixRMASeries) {
		id := strings.TrimSpace(strings.TrimPrefix(cid, PrefixRMASeries))
		return id, id != ""
	}
	if strings.HasPrefix(cid, PrefixSuwayomiSeries) {
		id := strings.TrimSpace(strings.TrimPrefix(cid, PrefixSuwayomiSeries))
		return id, id != ""
	}
	return "", false
}

// ExtractRemoteBookID extracts the upstream book or chapter identifier from a local book FileID.
func ExtractRemoteBookID(fileID string) (string, bool) {
	fileID = strings.TrimSpace(fileID)
	if strings.HasPrefix(fileID, PrefixRMABook) {
		id := strings.TrimSpace(strings.TrimPrefix(fileID, PrefixRMABook))
		return id, id != ""
	}
	if strings.HasPrefix(fileID, PrefixSuwayomiBook) {
		id := strings.TrimSpace(strings.TrimPrefix(fileID, PrefixSuwayomiBook))
		return id, id != ""
	}
	return "", false
}

func archiveFormatForName(name string) string {
	if database.IsEPUBFileName(name) {
		return "epub"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".zip", ".cbz":
		return "zip"
	case ".rar", ".cbr":
		return "rar"
	case ".pdf":
		return "pdf"
	default:
		return ""
	}
}

// virtualBookVersion computes the canonical version string matching archive.BookVersion.
func virtualBookVersion(book database.Book) string {
	modified := ""
	if book.FileModifiedAt != nil {
		modified = book.FileModifiedAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf(
		"%s:%s:%d:%s:%s",
		book.FileID, archiveFormatForName(book.Name), book.Size, book.SHA1, modified,
	)
}

func sanitizeSingleLineText(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := false
	for _, r := range raw {
		if r == '\r' || r == '\n' || r == '\t' {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func sanitizePathSegment(raw string) string {
	cleaned := sanitizeSingleLineText(raw)
	cleaned = strings.ReplaceAll(cleaned, "\\", "_")
	cleaned = strings.ReplaceAll(cleaned, "/", "_")
	cleaned = strings.Trim(cleaned, ". ")
	return cleaned
}

func normalizeRelativeSeriesPath(libName, rawRelPath, fallbackTitle, fallbackID string) string {
	root := sanitizePathSegment(libName)
	if root == "" {
		root = "remote"
	}

	var folder string
	if trimmed := strings.TrimSpace(rawRelPath); trimmed != "" {
		cleaned := strings.ReplaceAll(trimmed, "\\", "/")
		cleaned = path.Clean("/" + cleaned)
		cleaned = strings.TrimPrefix(cleaned, "/")
		if cleaned != "" && cleaned != "." {
			if slash := strings.IndexByte(cleaned, '/'); slash >= 0 {
				rest := strings.TrimPrefix(cleaned[slash+1:], "/")
				if rest != "" && rest != "." {
					folder = rest
				}
			} else {
				folder = cleaned
			}
		}
	}
	if folder == "" {
		folder = sanitizePathSegment(fallbackTitle)
	}
	if folder == "" {
		folder = sanitizePathSegment(fallbackID)
	}
	if folder == "" {
		folder = "series"
	}
	parts := strings.Split(folder, "/")
	safeParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		s := sanitizeSingleLineText(seg)
		if s == "" || s == "." || s == ".." {
			continue
		}
		safeParts = append(safeParts, s)
	}
	if len(safeParts) == 0 {
		safeParts = []string{"series"}
	}
	return root + "/" + norm.NFC.String(strings.Join(safeParts, "/"))
}

func hasArchiveSuffix(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range []string{".cbz", ".zip", ".cbr", ".rar", ".pdf", ".epub"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// formatSuwayomiChapterName builds a readable DIVINA-compatible chapter filename
// that keeps distinct scanlator releases side by side cleanly.
func formatSuwayomiChapterName(rawName, rawScanlator string, chapterNumber float64, sourceOrder int) string {
	name := sanitizeSingleLineText(rawName)
	if name == "" {
		if !math.IsNaN(chapterNumber) && !math.IsInf(chapterNumber, 0) && chapterNumber >= 0 {
			name = "Ch." + strconv.FormatFloat(chapterNumber, 'f', -1, 64)
		} else if sourceOrder > 0 {
			name = "Chapter " + strconv.Itoa(sourceOrder)
		} else {
			name = "Chapter"
		}
	}
	scanlator := sanitizeSingleLineText(rawScanlator)
	scanlator = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(scanlator, "["), "]"))
	scanlator = strings.ReplaceAll(scanlator, "[", "(")
	scanlator = strings.ReplaceAll(scanlator, "]", ")")

	stem := name
	hadCBZ := strings.HasSuffix(strings.ToLower(stem), ".cbz")
	if hadCBZ && len(stem) > 4 {
		stem = strings.TrimSpace(stem[:len(stem)-4])
	}
	if scanlator != "" {
		prefix := "[" + scanlator + "]"
		if !strings.HasPrefix(stem, prefix) {
			stem = prefix + " " + stem
		}
	}
	stem = strings.TrimSpace(stem)
	if stem == "" {
		stem = "Chapter"
	}
	if !hasArchiveSuffix(stem) {
		stem += ".cbz"
	}
	return norm.NFC.String(stem)
}

// parsedRemoteCursor holds structured metadata parsed from a remote sync cursor token.
type parsedRemoteCursor struct {
	Raw      string
	Kind     string
	Revision int64
	HasRev   bool
}

// parseRemoteCursor parses opaque or structured remote sync cursors safely without panicking.
func parseRemoteCursor(raw string) parsedRemoteCursor {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedRemoteCursor{}
	}
	out := parsedRemoteCursor{Raw: s, Kind: "opaque"}
	if strings.HasPrefix(s, "rev:") {
		rest := strings.TrimSpace(strings.TrimPrefix(s, "rev:"))
		if idx := strings.IndexAny(rest, ":;,| "); idx >= 0 {
			rest = rest[:idx]
		}
		if n, err := strconv.ParseInt(rest, 10, 64); err == nil && n >= 0 {
			out.Kind = "rev"
			out.Revision = n
			out.HasRev = true
		}
		return out
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(s), &obj); err == nil {
			out.Kind = "json"
			for _, key := range []string{"catalog", "catalogRevision", "rev", "timestamp"} {
				if v, ok := obj[key]; ok {
					switch x := v.(type) {
					case float64:
						if !math.IsNaN(x) && !math.IsInf(x, 0) && x >= 0 && x <= math.MaxInt64 {
							out.Revision = int64(x)
							out.HasRev = true
						}
					case string:
						if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil && n >= 0 {
							out.Revision = n
							out.HasRev = true
						}
					}
					if out.HasRev {
						break
					}
				}
			}
		}
	}
	return out
}

func parseFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		if n >= 1_000_000_000_000 {
			return time.UnixMilli(n).UTC()
		}
		return time.Unix(n, 0).UTC()
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func resolveRelativeOrPinnedURL(baseURL, rawPath string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", errors.New("empty remote path")
	}
	if strings.HasPrefix(strings.ToLower(p), "http://") || strings.HasPrefix(strings.ToLower(p), "https://") {
		parsed, err := url.Parse(p)
		if err != nil {
			return "", err
		}
		return parsed.String(), nil
	}
	if strings.HasPrefix(p, "//") {
		return "", errors.New("protocol-relative remote path is not allowed")
	}
	baseParsed, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	ref, err := url.Parse(p)
	if err != nil {
		return "", err
	}
	if ref.Scheme != "" || ref.Host != "" {
		return "", errors.New("relative remote path must not specify scheme or host")
	}
	basePrefix := strings.TrimRight(baseParsed.Path, "/")
	if basePrefix != "" && basePrefix != "/" &&
		ref.Path != basePrefix && !strings.HasPrefix(ref.Path, basePrefix+"/") {
		ref.Path = basePrefix + ref.Path
		if ref.RawPath != "" {
			rawBasePrefix := strings.TrimRight(baseParsed.EscapedPath(), "/")
			ref.RawPath = rawBasePrefix + ref.RawPath
		}
	}
	return baseParsed.ResolveReference(ref).String(), nil
}

func mimeTypeFromName(name string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(name))) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	case ".jxl":
		return "image/jxl"
	case ".heif":
		return "image/heif"
	case ".heic":
		return "image/heic"
	case ".bmp":
		return "image/bmp"
	default:
		return ""
	}
}

func extFromMimeType(mediaType string) string {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(mediaType)), ";")
	switch strings.TrimSpace(base) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/avif":
		return ".avif"
	case "image/jxl":
		return ".jxl"
	case "image/heic":
		return ".heic"
	case "image/heif":
		return ".heif"
	case "image/bmp":
		return ".bmp"
	default:
		return ".jpg"
	}
}

// validateRemoteImageData checks both image header validity and container EOF completeness
// so half-written .tmp streams or HTML error pages are rejected before caching.
func validateRemoteImageData(data []byte) (string, error) {
	if len(data) < 12 || len(data) > maxRemoteImageBytes {
		return "", fmt.Errorf("%w: invalid payload length %d", ErrInvalidRemoteImage, len(data))
	}
	// PNG: signature + valid IHDR + complete chunk walk ending in IEND.
	if bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return "", fmt.Errorf("%w: malformed png header", ErrInvalidRemoteImage)
		}
		if !hasCompletePNGChunks(data) {
			return "", fmt.Errorf("%w: truncated png stream (missing IEND)", ErrInvalidRemoteImage)
		}
		return "image/png", nil
	}
	// JPEG: SOI + valid SOF header + trailing EOI marker (0xFF 0xD9).
	if len(data) >= 4 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return "", fmt.Errorf("%w: malformed jpeg header", ErrInvalidRemoteImage)
		}
		if !hasJPEGEndOfImage(data) {
			return "", fmt.Errorf("%w: truncated jpeg stream (missing EOI)", ErrInvalidRemoteImage)
		}
		return "image/jpeg", nil
	}
	// GIF: GIF87a/GIF89a + valid header + trailer byte 0x3B.
	if bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")) {
		cfg, err := gif.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return "", fmt.Errorf("%w: malformed gif header", ErrInvalidRemoteImage)
		}
		if !hasGIFTrailer(data) {
			return "", fmt.Errorf("%w: truncated gif stream", ErrInvalidRemoteImage)
		}
		return "image/gif", nil
	}
	// WebP: RIFF container with declared length covered by payload and VP8/VP8L/VP8X chunk.
	if len(data) >= 20 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		riffSize := binary.LittleEndian.Uint32(data[4:8])
		if riffSize < 12 || uint64(len(data)) < uint64(riffSize)+8 {
			return "", fmt.Errorf("%w: truncated webp stream", ErrInvalidRemoteImage)
		}
		fourCC := string(data[12:16])
		if fourCC != "VP8 " && fourCC != "VP8L" && fourCC != "VP8X" {
			return "", fmt.Errorf("%w: unsupported webp chunk %q", ErrInvalidRemoteImage, fourCC)
		}
		return "image/webp", nil
	}
	// BMP: BM magic + declared file size covered by payload.
	if len(data) >= 26 && data[0] == 'B' && data[1] == 'M' {
		declared := binary.LittleEndian.Uint32(data[2:6])
		if declared < 26 || uint64(len(data)) < uint64(declared) {
			return "", fmt.Errorf("%w: truncated bmp stream", ErrInvalidRemoteImage)
		}
		return "image/bmp", nil
	}
	// ISOBMFF containers (AVIF / HEIF / HEIC / JXL).
	if len(data) >= 16 && bytes.Equal(data[4:8], []byte("ftyp")) {
		boxSize := binary.BigEndian.Uint32(data[0:4])
		if boxSize >= 12 && uint64(boxSize) <= uint64(len(data)) {
			brand := string(data[8:12])
			switch brand {
			case "avif", "avis":
				return "image/avif", nil
			case "heic", "heix", "hevc", "hevx":
				return "image/heic", nil
			case "mif1", "msf1", "heif":
				return "image/heif", nil
			case "jxl ":
				return "image/jxl", nil
			}
		}
	}
	// JPEG XL codestream or container signature.
	if bytes.HasPrefix(data, []byte{0xFF, 0x0A}) || bytes.HasPrefix(data, []byte{0x00, 0x00, 0x00, 0x0C, 'J', 'X', 'L', ' ', 0x0D, 0x0A, 0x87, 0x0A}) {
		return "image/jxl", nil
	}
	return "", fmt.Errorf("%w: unrecognized image signature", ErrInvalidRemoteImage)
}

func hasCompletePNGChunks(data []byte) bool {
	off := 8
	for off+12 <= len(data) {
		chunkLen := int(binary.BigEndian.Uint32(data[off : off+4]))
		if chunkLen < 0 {
			return false
		}
		chunkType := data[off+4 : off+8]
		next := off + 12 + chunkLen
		if next < off || next > len(data) {
			return false
		}
		if bytes.Equal(chunkType, []byte("IEND")) {
			return chunkLen == 0
		}
		off = next
	}
	return false
}

func hasJPEGEndOfImage(data []byte) bool {
	end := len(data)
	trimLimit := max(2, end-64)
	for end > trimLimit && (data[end-1] == 0x00 || data[end-1] == '\r' || data[end-1] == '\n' || data[end-1] == ' ') {
		end--
	}
	return end >= 4 && data[end-2] == 0xFF && data[end-1] == 0xD9
}

func hasGIFTrailer(data []byte) bool {
	end := len(data)
	trimLimit := max(6, end-64)
	for end > trimLimit && (data[end-1] == 0x00 || data[end-1] == '\r' || data[end-1] == '\n' || data[end-1] == ' ') {
		end--
	}
	return end >= 7 && data[end-1] == 0x3B
}

func isTransientHTTPStatus(statusCode int) bool {
	return statusCode == 424 || statusCode == 429 || (statusCode >= 500 && statusCode <= 599)
}
