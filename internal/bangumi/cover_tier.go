package bangumi

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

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

// UpgradeCoverURLForTier upgrades an allowed Bangumi official cover URL to the requested tier,
// returning (primaryURL, fallbackURL). When tier != CoverTierLarge or rawURL cannot be upgraded,
// primaryURL == fallbackURL == rawURL.
func UpgradeCoverURLForTier(rawURL string, subjectID int64, tier CoverTier) (string, string) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || normalizeCoverTier(tier) != CoverTierLarge || !IsAllowedBangumiCoverURL(rawURL) {
		return rawURL, rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL, rawURL
	}
	// 1. Official API image redirect endpoint: /v0/subjects/{id}/image?type=common|medium|small|grid
	if strings.HasPrefix(u.Path, "/v0/subjects/") && strings.HasSuffix(u.Path, "/image") {
		q := u.Query()
		if !strings.EqualFold(strings.TrimSpace(q.Get("type")), "large") {
			upgraded := *u
			q.Set("type", "large")
			upgraded.RawQuery = q.Encode()
			primary := upgraded.String()
			if IsAllowedBangumiCoverURL(primary) {
				return primary, rawURL
			}
		}
		return rawURL, rawURL
	}
	// 2. Bangumi CDN resized cover: /r/400/pic/cover/l/... -> /pic/cover/l/...
	if strings.HasPrefix(u.Path, "/r/400/pic/cover/l/") {
		upgraded := *u
		upgraded.Path = "/pic/cover/l/" + strings.TrimPrefix(u.Path, "/r/400/pic/cover/l/")
		primary := upgraded.String()
		if IsAllowedBangumiCoverURL(primary) {
			return primary, rawURL
		}
	}
	// 3. Bangumi CDN legacy common/medium paths: /pic/cover/c/... or /pic/cover/m/... -> /pic/cover/l/...
	for _, oldPrefix := range []string{"/pic/cover/c/", "/pic/cover/m/"} {
		if strings.HasPrefix(u.Path, oldPrefix) {
			upgraded := *u
			upgraded.Path = "/pic/cover/l/" + strings.TrimPrefix(u.Path, oldPrefix)
			primary := upgraded.String()
			if IsAllowedBangumiCoverURL(primary) {
				return primary, rawURL
			}
		}
	}
	return rawURL, rawURL
}
