package id

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCrockfordAlphabetAndDecodeTable(t *testing.T) {
	if len(CrockfordBase32) != 32 {
		t.Fatalf("CrockfordBase32 len = %d, want 32", len(CrockfordBase32))
	}
	for i := 1; i < len(CrockfordBase32); i++ {
		if CrockfordBase32[i-1] >= CrockfordBase32[i] {
			t.Fatalf("alphabet not strictly ASCII ordered at %d: %q >= %q", i, CrockfordBase32[i-1], CrockfordBase32[i])
		}
	}
	valid := make(map[byte]int8, 32)
	for i := range len(CrockfordBase32) {
		valid[CrockfordBase32[i]] = int8(i)
	}
	for b := range 256 {
		got := crockfordDecodePlus1[b] - 1
		want, ok := valid[byte(b)]
		if ok && got != want {
			t.Fatalf("decode[%q] = %d, want %d", byte(b), got, want)
		}
		if !ok && got != -1 {
			t.Fatalf("invalid byte %q (0x%02x) decoded as %d, want -1", byte(b), b, got)
		}
	}
	for _, excluded := range []byte{'I', 'L', 'O', 'U', 'i', 'l', 'o', 'u'} {
		if crockfordDecodePlus1[excluded] != 0 {
			t.Fatalf("excluded Crockford char %q must be rejected", excluded)
		}
	}
}

func TestTSIDEncodeDecodeRoundTripAndLexicographicalOrder(t *testing.T) {
	cases := []struct {
		ms      int64
		counter uint32
	}{
		{tsidEpochMs, 0},
		{tsidEpochMs, 1},
		{tsidEpochMs, tsidCounterMask},
		{tsidEpochMs + 1, 0},
		{time.Date(2026, 12, 18, 8, 30, 45, 123_000_000, time.UTC).UnixMilli(), 42},
		{time.Date(2026, 12, 18, 8, 30, 45, 123_000_000, time.UTC).UnixMilli(), 43},
		{time.Date(2026, 12, 18, 8, 30, 45, 124_000_000, time.UTC).UnixMilli(), 0},
		{tsidEpochMs + (1<<42 - 1), tsidCounterMask},
	}

	var prev string
	for i, tc := range cases {
		encoded := encodeTSIDRaw(packTSIDRaw(tc.ms, tc.counter))
		if !IsCanonicalTSID(encoded) {
			t.Fatalf("case %d: %q is not canonical TSID", i, encoded)
		}
		gotMs, gotCtr, ok := DecodeTSID(encoded)
		if !ok || gotMs != tc.ms || gotCtr != tc.counter {
			t.Fatalf("case %d (%q): decoded (%d, %d, %v), want (%d, %d, true)", i, encoded, gotMs, gotCtr, ok, tc.ms, tc.counter)
		}
		if i > 0 && !(prev < encoded) {
			t.Fatalf("case %d: lexicographical order violated: %q !< %q", i, prev, encoded)
		}
		prev = encoded
	}
}

func TestTSIDSameMillisecondOverflowCarry(t *testing.T) {
	baseMs := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	gen := NewTSIDGenerator(func() int64 { return baseMs })
	gen.SeedFloor(baseMs, tsidCounterMask-1)

	first := gen.Next()
	ms1, ctr1, ok := DecodeTSID(first)
	if !ok || ms1 != baseMs || ctr1 != tsidCounterMask {
		t.Fatalf("first = %q (%d, %d, %v), want (%d, %d)", first, ms1, ctr1, ok, baseMs, tsidCounterMask)
	}

	second := gen.Next()
	ms2, ctr2, ok := DecodeTSID(second)
	if !ok || ms2 != baseMs+1 || ctr2 > tsidRandStartMask {
		t.Fatalf("second = %q (%d, %d, %v), want ms=%d ctr<=%d", second, ms2, ctr2, ok, baseMs+1, tsidRandStartMask)
	}
	if !(first < second) {
		t.Fatalf("overflow carry broke monotonicity: %q !< %q", first, second)
	}
}

func TestTSIDClockRollbackPreservesStrictMonotonicity(t *testing.T) {
	var clockMs atomic.Int64
	startMs := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).UnixMilli()
	clockMs.Store(startMs)

	gen := NewTSIDGenerator(clockMs.Load)
	beforeRollback := gen.Next()

	// Simulate restart with clock rolled back by 1 hour, seeding from persisted max ID.
	clockMs.Store(startMs - int64(time.Hour/time.Millisecond))
	restarted := NewTSIDGenerator(clockMs.Load)
	restarted.SeedFloorFromStrings("", "l_abc", beforeRollback, "not-a-tsid")

	prev := beforeRollback
	for range 100 {
		next := restarted.Next()
		if !IsCanonicalTSID(next) {
			t.Fatalf("generated non-canonical TSID %q", next)
		}
		if !(prev < next) {
			t.Fatalf("after -1h clock rollback, %q is not strictly > %q", next, prev)
		}
		prev = next
	}
}

func TestTSIDMintBatchStrictMonotonicityAndConcurrency(t *testing.T) {
	baseMs := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	gen := NewTSIDGenerator(func() int64 { return baseMs })

	batch := gen.MintBatch(10000)
	if len(batch) != 10000 {
		t.Fatalf("MintBatch(10000) len = %d, want 10000", len(batch))
	}
	seen := make(map[string]struct{}, len(batch))
	for i, cur := range batch {
		if !IsCanonicalTSID(cur) {
			t.Fatalf("batch[%d] = %q is not canonical TSID", i, cur)
		}
		if _, dup := seen[cur]; dup {
			t.Fatalf("duplicate TSID at %d: %q", i, cur)
		}
		seen[cur] = struct{}{}
		if i > 0 && !(batch[i-1] < cur) {
			t.Fatalf("batch not strictly increasing at %d: %q >= %q", i, batch[i-1], cur)
		}
	}

	if empty := gen.MintBatch(0); empty != nil {
		t.Fatalf("MintBatch(0) = %v, want nil", empty)
	}

	// Concurrent Next + MintBatch under -race.
	var wg sync.WaitGroup
	results := make(chan string, 8*200)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				results <- gen.Next()
			}
			for _, id := range gen.MintBatch(100) {
				results <- id
			}
		}()
	}
	wg.Wait()
	close(results)

	concSeen := make(map[string]struct{}, 1600)
	for v := range results {
		if !IsCanonicalTSID(v) {
			t.Fatalf("concurrent TSID invalid: %q", v)
		}
		if _, dup := concSeen[v]; dup {
			t.Fatalf("concurrent duplicate TSID: %q", v)
		}
		concSeen[v] = struct{}{}
	}
}

func TestNormalizeIncomingTSIDAndValidation(t *testing.T) {
	valid := NewTSID()
	lower := make([]byte, len(valid))
	for i := range len(valid) {
		c := valid[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}

	if got, ok := NormalizeIncomingTSID(valid); !ok || got != valid {
		t.Fatalf("NormalizeIncomingTSID(canonical %q) = (%q, %v), want (%q, true)", valid, got, ok, valid)
	}
	if got, ok := NormalizeIncomingTSID(string(lower)); !ok || got != valid {
		t.Fatalf("NormalizeIncomingTSID(lower %q) = (%q, %v), want (%q, true)", string(lower), got, ok, valid)
	}

	// Must never touch legacy Base64URL IDs, test IDs, invalid Crockford chars, or out-of-range leading char >= 'G'.
	rejected := []string{
		"",
		"lib1",
		"s1",
		"b1",
		"l_MTIzNDU2Nzg", // 13 chars with underscore (legacy Base64URL)
		"s_AbCdEf12345", // 13 chars with underscore
		"b_AbCdEf12345", // 13 chars with underscore
		"0123456789AB",  // 12 chars
		"0123456789ABCD",
		"G000000000000", // leading nibble 16 (> 15)
		"Z000000000000", // leading nibble 31 (> 15)
		"000000000000I", // excluded I
		"000000000000L", // excluded L
		"000000000000O", // excluded O
		"000000000000U", // excluded U
		"000000000000i", // lowercase excluded i
		"00000000000-0", // hyphen
	}
	for _, raw := range rejected {
		if IsCanonicalTSID(raw) {
			t.Errorf("IsCanonicalTSID(%q) = true, want false", raw)
		}
		if got, ok := NormalizeIncomingTSID(raw); ok || got != "" {
			t.Errorf("NormalizeIncomingTSID(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
		}
	}
	if IsCanonicalTSID(string(lower)) && string(lower) != valid {
		t.Errorf("IsCanonicalTSID must reject lowercase %q", string(lower))
	}
}
