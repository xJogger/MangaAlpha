package bangumi

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// DefaultOptimisticR800Timeout caps the optimistic /r/800/ CDN resize fetch so
// a slow resize worker can never exhaust the outer 20s cover download budget
// and starve fallback to the authoritative /pic/cover/l/ or common cover.
const DefaultOptimisticR800Timeout = 6 * time.Second

// CoverTier selects which Bangumi upstream cover resolution tier to fetch.
type CoverTier string

const (
	CoverTierCommon CoverTier = database.BangumiCoverTierCommon
	CoverTierLarge  CoverTier = database.BangumiCoverTierLarge
)

// WithCoverTier attaches a Bangumi cover resolution tier hint to ctx without
// altering existing CoverFetcher signatures.
func WithCoverTier(ctx context.Context, tier CoverTier) context.Context {
	return database.WithBangumiCoverTier(ctx, string(normalizeCoverTier(tier)))
}

// CoverTierFromContext returns the requested Bangumi cover tier, defaulting to CoverTierCommon.
func CoverTierFromContext(ctx context.Context) CoverTier {
	return normalizeCoverTier(CoverTier(database.BangumiCoverTierFromContext(ctx)))
}

func normalizeCoverTier(tier CoverTier) CoverTier {
	if tier == CoverTierLarge {
		return CoverTierLarge
	}
	return CoverTierCommon
}

// CoverEndpointURLForTier returns the official Bangumi subject image endpoint URL for tier.
func CoverEndpointURLForTier(subjectID int64, tier CoverTier) string {
	return CoverEndpointURLForBase(subjectID, "https://api.bgm.tv", tier)
}

// CoverEndpointURLForBase returns <baseURL>/v0/subjects/<id>/image?type=<tier>.
func CoverEndpointURLForBase(subjectID int64, baseURL string, tier CoverTier) string {
	t := normalizeCoverTier(tier)
	return fmt.Sprintf("%s/v0/subjects/%d/image?type=%s", strings.TrimRight(baseURL, "/"), subjectID, string(t))
}

// UpgradeLainLargeToR800 rewrites a trusted Bangumi full-size /pic/cover/l/<rest>
// URL to the official CDN 800px-wide variant /r/800/pic/cover/l/<rest>.
func UpgradeLainLargeToR800(rawURL string) (string, bool) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || !IsAllowedBangumiCoverURL(rawURL) {
		return "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil || !strings.HasPrefix(u.Path, "/pic/cover/l/") {
		return "", false
	}
	rest := strings.TrimPrefix(u.Path, "/pic/cover/l/")
	if rest == "" {
		return "", false
	}
	upgraded := *u
	upgraded.Path = "/r/800/pic/cover/l/" + rest
	upgraded.RawPath = ""
	r800 := upgraded.String()
	if !IsAllowedBangumiCoverURL(r800) {
		return "", false
	}
	return r800, true
}

// IsOptimisticR800CoverURL reports whether rawURL targets the Bangumi CDN
// /r/800/pic/cover/l/ dynamic resize endpoint.
func IsOptimisticR800CoverURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || !IsAllowedBangumiCoverURL(rawURL) {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	rest, ok := strings.CutPrefix(u.Path, "/r/800/pic/cover/l/")
	return ok && rest != ""
}

// IsBangumiLargeImageRedirectEndpoint reports whether rawURL targets the official
// Bangumi /v0/subjects/{id}/image?type=large redirect endpoint.
func IsBangumiLargeImageRedirectEndpoint(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || !IsAllowedBangumiCoverURL(rawURL) {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if !strings.HasPrefix(u.Path, "/v0/subjects/") || !strings.HasSuffix(u.Path, "/image") {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(u.Query().Get("type")), "large")
}

func appendUniqueAllowedCoverURL(dst []string, raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !IsAllowedBangumiCoverURL(raw) {
		return dst
	}
	for _, existing := range dst {
		if existing == raw {
			return dst
		}
	}
	return append(dst, raw)
}

func buildLainCoverURL(base *url.URL, newPath string) string {
	upgraded := *base
	upgraded.Path = newPath
	upgraded.RawPath = ""
	return upgraded.String()
}

// ExpandCoverCandidatesForTier expands an allowed Bangumi official cover URL into an
// ordered deduplicated fallback chain for tier. For CoverTierLarge on CDN paths,
// /r/800/pic/cover/l/<rest> is tried first, then /pic/cover/l/<rest>, then rawURL.
func ExpandCoverCandidatesForTier(rawURL string, subjectID int64, tier CoverTier) []string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil
	}
	if normalizeCoverTier(tier) != CoverTierLarge || !IsAllowedBangumiCoverURL(rawURL) {
		return []string{rawURL}
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return []string{rawURL}
	}
	out := make([]string, 0, 3)
	// 1. Official API image redirect endpoint: /v0/subjects/{id}/image?type=...
	if strings.HasPrefix(u.Path, "/v0/subjects/") && strings.HasSuffix(u.Path, "/image") {
		q := u.Query()
		if !strings.EqualFold(strings.TrimSpace(q.Get("type")), "large") {
			upgraded := *u
			q.Set("type", "large")
			upgraded.RawQuery = q.Encode()
			out = appendUniqueAllowedCoverURL(out, upgraded.String())
		}
		out = appendUniqueAllowedCoverURL(out, rawURL)
		return out
	}
	// 2. Already /r/800/pic/cover/l/<rest>: try as-is, fall back to /pic/cover/l/<rest>.
	if rest, ok := strings.CutPrefix(u.Path, "/r/800/pic/cover/l/"); ok && rest != "" {
		out = appendUniqueAllowedCoverURL(out, rawURL)
		out = appendUniqueAllowedCoverURL(out, buildLainCoverURL(u, "/pic/cover/l/"+rest))
		return out
	}
	// 3. Full /pic/cover/l/<rest>: prefer /r/800/pic/cover/l/<rest>, fall back to full /pic/cover/l/<rest>.
	if r800, ok := UpgradeLainLargeToR800(rawURL); ok {
		out = appendUniqueAllowedCoverURL(out, r800)
		out = appendUniqueAllowedCoverURL(out, rawURL)
		return out
	}
	// 4. Resized /r/400/pic/cover/l/<rest> or legacy /pic/cover/{c,m}/<rest>.
	for _, oldPrefix := range []string{"/r/400/pic/cover/l/", "/pic/cover/c/", "/pic/cover/m/"} {
		if rest, ok := strings.CutPrefix(u.Path, oldPrefix); ok && rest != "" {
			out = appendUniqueAllowedCoverURL(out, buildLainCoverURL(u, "/r/800/pic/cover/l/"+rest))
			out = appendUniqueAllowedCoverURL(out, buildLainCoverURL(u, "/pic/cover/l/"+rest))
			out = appendUniqueAllowedCoverURL(out, rawURL)
			return out
		}
	}
	return []string{rawURL}
}

// UpgradeCoverURLForTier upgrades an allowed Bangumi official cover URL to the requested tier,
// returning (primaryURL, fallbackURL). When tier != CoverTierLarge or rawURL cannot be upgraded,
// primaryURL == fallbackURL == rawURL.
func UpgradeCoverURLForTier(rawURL string, subjectID int64, tier CoverTier) (string, string) {
	rawURL = strings.TrimSpace(rawURL)
	cands := ExpandCoverCandidatesForTier(rawURL, subjectID, tier)
	if len(cands) == 0 {
		return rawURL, rawURL
	}
	if len(cands) == 1 {
		return cands[0], cands[0]
	}
	return cands[0], cands[len(cands)-1]
}
