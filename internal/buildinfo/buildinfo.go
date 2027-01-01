package buildinfo

import (
	"strconv"
	"strings"
)

// Version is overridden by release builds with -ldflags -X.
var Version = "v4.13.0"

// Major-version codename metadata (displayed on 4.x footer & v4.0.0 release).
const (
	Codename      = "誓言"
	CodenameEN    = "Vow"
	CodenameQuote = "我要你在戴着这副眼镜时当一个听话的克拉耶丝，这不是能改写的命令，而是以血交换的誓言。—— 拉巴罗，《神枪少女》"

	legacyV3Codename      = "长夜"
	legacyV3CodenameQuote = "愿人类的夜晚，会是个平静祥和的时代。—— 初濑野阿尔法，《横滨购物纪行》"
)

func trimSingleVPrefix(s string) string {
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		return s[1:]
	}
	return s
}

// CodenameForVersion returns the major-version codename and quote for 4.x and historical 3.x builds.
func CodenameForVersion(ver string) (string, string) {
	v := trimSingleVPrefix(strings.TrimSpace(ver))
	switch {
	case strings.HasPrefix(v, "4."):
		return Codename, CodenameQuote
	case strings.HasPrefix(v, "3."):
		return legacyV3Codename, legacyV3CodenameQuote
	default:
		return "", ""
	}
}

// IsOfficialReleaseVersion reports whether ver is a clean stable release tag (vMAJOR.MINOR.PATCH)
// without prerelease/dev/preview or build metadata suffixes.
func IsOfficialReleaseVersion(ver string) bool {
	s := strings.TrimSpace(ver)
	if s == "" || strings.ContainsAny(s, "-+") {
		return false
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "dev") || strings.Contains(lower, "preview") || strings.Contains(lower, "local") {
		return false
	}
	s = trimSingleVPrefix(s)
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
		if len(p) > 1 && p[0] == '0' {
			return false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return false
		}
	}
	return true
}
