package httpserver

import (
	"fmt"
	"testing"
	"time"
)

func TestAuthRateLimiterEvictionPreservesActiveBlockedEntries(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	limiter := newAuthRateLimiter()
	limiter.nowFunc = func() time.Time { return fixedNow }

	// 1. Trigger active lockout on a specific attacker key in entries.
	const attackerKey = "198.51.100.77|admin"
	for range authFailThreshold {
		limiter.RecordFailure(attackerKey)
	}
	if allowed, retry := limiter.Allow(attackerKey); allowed || retry <= 0 {
		t.Fatalf("attacker key not blocked before flood: allowed=%v retry=%v", allowed, retry)
	}

	// 2. Flood 4,500 distinct non-blocked keys (> authLimiterMaxHosts=4096) to trigger capacity eviction.
	const floodCount = 4500
	for i := range floodCount {
		limiter.RecordFailure(fmt.Sprintf("203.0.113.%d|flood-%d", i%250, i))
	}

	limiter.mu.Lock()
	entriesLen := len(limiter.entries)
	limiter.mu.Unlock()
	if entriesLen >= floodCount {
		t.Fatalf("expected eviction to run under 4096 cap, got entries len=%d", entriesLen)
	}

	// Active lockout must survive key-flooding eviction.
	if allowed, retry := limiter.Allow(attackerKey); allowed || retry <= 0 {
		t.Fatalf("active blocked entry was evicted by non-blocked flood: allowed=%v retry=%v", allowed, retry)
	}

	// 3. Also verify the per-IP backstop map (ipEntries) via RecordAccountFailure / AllowAccount.
	const attackerIP = "198.51.100.88"
	for i := range authFailThreshold * 4 {
		limiter.RecordAccountFailure(attackerIP, fmt.Sprintf("probe-%d", i))
	}
	if allowed, retry := limiter.AllowAccount(attackerIP, "fresh-user"); allowed || retry <= 0 {
		t.Fatalf("attacker IP not blocked before flood: allowed=%v retry=%v", allowed, retry)
	}

	for i := range floodCount {
		limiter.RecordAccountFailure(fmt.Sprintf("198.18.%d.%d", i/250, i%250), "user")
	}
	if allowed, retry := limiter.AllowAccount(attackerIP, "fresh-user"); allowed || retry <= 0 {
		t.Fatalf("active blocked IP entry was evicted by non-blocked IP flood: allowed=%v retry=%v", allowed, retry)
	}
}
