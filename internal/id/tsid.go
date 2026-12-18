package id

import (
	"crypto/rand"
	"strings"
	"sync"
	"time"
)

// CrockfordBase32 is the canonical 32-character uppercase alphabet used by
// Komga-compatible 13-character TSIDs (omits I, L, O, U).
const CrockfordBase32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

const (
	tsidEpochMs       int64  = 1577836800000 // 2020-01-01T00:00:00Z
	tsidCounterBits   uint   = 22
	tsidCounterCap    uint32 = 1 << tsidCounterBits
	tsidCounterMask   uint32 = tsidCounterCap - 1
	tsidRandStartMask uint32 = (1 << 21) - 1
	tsidLength               = 13
)

// crockfordDecodePlus1 maps ASCII byte -> (5-bit Crockford digit + 1).
// A zero entry indicates an invalid character; compile-time table avoids func init().
var crockfordDecodePlus1 = [256]int8{
	'0': 1, '1': 2, '2': 3, '3': 4, '4': 5, '5': 6, '6': 7, '7': 8, '8': 9, '9': 10,
	'A': 11, 'B': 12, 'C': 13, 'D': 14, 'E': 15, 'F': 16, 'G': 17, 'H': 18,
	'J': 19, 'K': 20, 'M': 21, 'N': 22, 'P': 23, 'Q': 24, 'R': 25, 'S': 26, 'T': 27,
	'V': 28, 'W': 29, 'X': 30, 'Y': 31, 'Z': 32,
}

// TSIDGenerator mints strictly monotonic, Komga-compatible 13-character
// uppercase Crockford Base32 TSIDs (42-bit ms since 2020-01-01 UTC + 22-bit counter).
// Callers must seed its floor from persisted database maxima on startup so clock
// rollbacks never collide with existing short_id values. INVARIANT(§2.9)
type TSIDGenerator struct {
	mu          sync.Mutex
	nowFn       func() int64
	lastMs      int64
	counter     uint32
	initialized bool
}

// NewTSIDGenerator constructs a TSIDGenerator using nowFn (Unix milliseconds).
// If nowFn is nil, time.Now().UnixMilli() is used.
func NewTSIDGenerator(nowFn func() int64) *TSIDGenerator {
	if nowFn == nil {
		nowFn = defaultNowMillis
	}
	return &TSIDGenerator{nowFn: nowFn}
}

func defaultNowMillis() int64 {
	return time.Now().UnixMilli()
}

var defaultTSIDGen = NewTSIDGenerator(defaultNowMillis)

// NewTSID mints a single 13-character uppercase Crockford Base32 TSID using the
// process-wide generator.
func NewTSID() string {
	return defaultTSIDGen.Next()
}

// MintTSIDBatch mints n strictly monotonically increasing TSIDs under a single
// lock acquisition.
func MintTSIDBatch(n int) []string {
	return defaultTSIDGen.MintBatch(n)
}

// SeedTSIDFloor advances the process-wide generator's monotonic floor to at
// least (maxMs, maxCounter) to guard against backward clock jumps across restarts.
func SeedTSIDFloor(maxMs int64, maxCounter uint32) {
	defaultTSIDGen.SeedFloor(maxMs, maxCounter)
}

// SeedTSIDFloorFromStrings decodes every valid canonical TSID in ids and
// advances the process-wide generator's monotonic floor to their maximum.
func SeedTSIDFloorFromStrings(ids ...string) {
	defaultTSIDGen.SeedFloorFromStrings(ids...)
}

// Next mints one 13-character uppercase TSID strictly greater than all previous
// IDs minted by or seeded into this generator.
func (g *TSIDGenerator) Next() string {
	g.mu.Lock()
	u := g.nextRawLocked(true)
	g.mu.Unlock()
	return encodeTSIDRaw(u)
}

// MintBatch mints n strictly increasing 13-character uppercase TSIDs.
func (g *TSIDGenerator) MintBatch(n int) []string {
	if n <= 0 {
		return nil
	}
	out := make([]string, n)
	g.mu.Lock()
	for i := range n {
		u := g.nextRawLocked(i == 0)
		out[i] = encodeTSIDRaw(u)
	}
	g.mu.Unlock()
	return out
}

// SeedFloor advances the generator's floor to at least (maxMs, maxCounter).
// Subsequent IDs are guaranteed to be strictly greater even if the system clock
// moves backward. INVARIANT(§2.9)
func (g *TSIDGenerator) SeedFloor(maxMs int64, maxCounter uint32) {
	if maxMs < tsidEpochMs {
		return
	}
	maxCounter &= tsidCounterMask
	g.mu.Lock()
	if !g.initialized || maxMs > g.lastMs || (maxMs == g.lastMs && maxCounter > g.counter) {
		g.lastMs = maxMs
		g.counter = maxCounter
		g.initialized = true
	}
	g.mu.Unlock()
}

// SeedFloorFromStrings decodes canonical TSIDs from ids and advances the floor
// to the highest observed timestamp/counter pair.
func (g *TSIDGenerator) SeedFloorFromStrings(ids ...string) {
	var (
		found      bool
		maxMs      int64
		maxCounter uint32
	)
	for _, raw := range ids {
		ms, ctr, ok := DecodeTSID(raw)
		if !ok {
			continue
		}
		if !found || ms > maxMs || (ms == maxMs && ctr > maxCounter) {
			found = true
			maxMs = ms
			maxCounter = ctr
		}
	}
	if found {
		g.SeedFloor(maxMs, maxCounter)
	}
}

func (g *TSIDGenerator) nextRawLocked(checkClock bool) uint64 {
	if checkClock {
		nowMs := g.nowFn()
		if nowMs < tsidEpochMs {
			nowMs = tsidEpochMs
		}
		if !g.initialized || nowMs > g.lastMs {
			g.lastMs = nowMs
			g.counter = randTSIDCounterStart()
			g.initialized = true
			return packTSIDRaw(g.lastMs, g.counter)
		}
	}
	g.counter++
	if g.counter >= tsidCounterCap {
		g.lastMs++
		g.counter = randTSIDCounterStart()
	}
	return packTSIDRaw(g.lastMs, g.counter)
}

func packTSIDRaw(ms int64, counter uint32) uint64 {
	offset := uint64(0)
	if ms > tsidEpochMs {
		offset = uint64(ms - tsidEpochMs)
	}
	return (offset << tsidCounterBits) | uint64(counter&tsidCounterMask)
}

func encodeTSIDRaw(u uint64) string {
	var buf [tsidLength]byte
	buf[0] = CrockfordBase32[(u>>60)&0x0F]
	buf[1] = CrockfordBase32[(u>>55)&0x1F]
	buf[2] = CrockfordBase32[(u>>50)&0x1F]
	buf[3] = CrockfordBase32[(u>>45)&0x1F]
	buf[4] = CrockfordBase32[(u>>40)&0x1F]
	buf[5] = CrockfordBase32[(u>>35)&0x1F]
	buf[6] = CrockfordBase32[(u>>30)&0x1F]
	buf[7] = CrockfordBase32[(u>>25)&0x1F]
	buf[8] = CrockfordBase32[(u>>20)&0x1F]
	buf[9] = CrockfordBase32[(u>>15)&0x1F]
	buf[10] = CrockfordBase32[(u>>10)&0x1F]
	buf[11] = CrockfordBase32[(u>>5)&0x1F]
	buf[12] = CrockfordBase32[u&0x1F]
	return string(buf[:])
}

func randTSIDCounterStart() uint32 {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0
	}
	return (uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])) & tsidRandStartMask
}

// IsCanonicalTSID reports whether v is a valid 13-character uppercase Crockford
// Base32 TSID whose leading 4-bit nibble is in 0..15 ('0'..'F').
func IsCanonicalTSID(v string) bool {
	if len(v) != tsidLength {
		return false
	}
	first := crockfordDecodePlus1[v[0]] - 1
	if first < 0 || first >= 16 {
		return false
	}
	for i := 1; i < tsidLength; i++ {
		if crockfordDecodePlus1[v[i]] == 0 {
			return false
		}
	}
	return true
}

// NormalizeIncomingTSID normalizes a 13-character incoming TSID to canonical
// uppercase if and only if len(raw) == 13 and it contains no '_'. Legacy
// case-sensitive Base64URL IDs (l_/s_/b_) and short test IDs are never altered.
func NormalizeIncomingTSID(raw string) (string, bool) {
	if len(raw) != tsidLength || strings.ContainsRune(raw, '_') {
		return "", false
	}
	var buf [tsidLength]byte
	changed := false
	for i := range tsidLength {
		c := raw[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
			changed = true
		}
		buf[i] = c
	}
	cand := raw
	if changed {
		cand = string(buf[:])
	}
	if !IsCanonicalTSID(cand) {
		return "", false
	}
	return cand, true
}

// DecodeTSID decodes a canonical 13-character uppercase TSID into its Unix
// millisecond timestamp and 22-bit intra-millisecond counter.
func DecodeTSID(v string) (ms int64, counter uint32, ok bool) {
	if len(v) != tsidLength {
		return 0, 0, false
	}
	first := crockfordDecodePlus1[v[0]] - 1
	if first < 0 || first >= 16 {
		return 0, 0, false
	}
	u := uint64(first)
	for i := 1; i < tsidLength; i++ {
		d := crockfordDecodePlus1[v[i]] - 1
		if d < 0 {
			return 0, 0, false
		}
		u = (u << 5) | uint64(d)
	}
	ms = tsidEpochMs + int64(u>>tsidCounterBits)
	counter = uint32(u & uint64(tsidCounterMask))
	return ms, counter, true
}
