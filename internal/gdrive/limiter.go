// Dual-channel per-account priority rate limiter shared between background Google Drive
// scanning/covers/Kobo (low priority) and interactive page reading (high priority).
// INVARIANT(§3.4, §5.1)

package gdrive

import (
	"math"

	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	defaultRatePerSecond = 8.0
	minRatePerSecond     = 0.5
	maxRatePerSecond     = 100.0
)

// DualChannelLimiter aliases internal/netlimit.DualChannelLimiter so interactive high-priority
// readers preempt background ListR scans, cover extraction, and Kobo preconversion on the same account.
type DualChannelLimiter = netlimit.DualChannelLimiter

// NewDualChannelLimiter creates a DualChannelLimiter configured at rps requests/second.
func NewDualChannelLimiter(rps float64) *DualChannelLimiter {
	return netlimit.NewDualChannelLimiter(clampRatePerSecond(rps), 0)
}

func clampRatePerSecond(rps float64) float64 {
	if math.IsNaN(rps) || math.IsInf(rps, 0) || rps <= 0 {
		return defaultRatePerSecond
	}
	if rps < minRatePerSecond {
		return minRatePerSecond
	}
	if rps > maxRatePerSecond {
		return maxRatePerSecond
	}
	return rps
}
