package natsort

import (
	"slices"
	"strings"
	"testing"
)

const fuzzMaxNatsortBytes = 8 << 10

func compareNatsort(a, b string) int {
	if Less(a, b) {
		return -1
	}
	if Less(b, a) {
		return 1
	}
	return 0
}

func FuzzLessProperties(f *testing.F) {
	pairs := [][2]string{
		{"", ""},
		{"", "0"},
		{"1.jpg", "2.jpg"},
		{"2.jpg", "10.jpg"},
		{"1.jpg", "001a.jpg"},
		{"001.jpg", "01.jpg"},
		{"0", "00"},
		{"Chapter_01", "chapter_1"},
		{"18446744073709551615", "18446744073709551616"},
		{"99999999999999999999999999", "100000000000000000000000000"},
		{"第2巻", "第10巻"},
		{"１", "０１"},
		{"vol-01\x00a", "vol-1\x00b"},
		{"\xff\xfe12", "\xff\xfe2"},
		{"\u200b01", "\u200b1"},
	}
	for _, p := range pairs {
		f.Add(p[0], p[1])
	}

	f.Fuzz(func(t *testing.T, a, b string) {
		if len(a) > fuzzMaxNatsortBytes || len(b) > fuzzMaxNatsortBytes {
			return
		}

		// 1. Irreflexivity / Reflexivity: Compare(x, x) == 0.
		if Less(a, a) {
			t.Fatalf("irreflexivity violated: Less(%q, %q) == true", a, a)
		}
		if Less(b, b) {
			t.Fatalf("irreflexivity violated: Less(%q, %q) == true", b, b)
		}
		if got := compareNatsort(a, a); got != 0 {
			t.Fatalf("Compare(%q, %q) = %d, want 0", a, a, got)
		}

		// 2. Strict asymmetry / antisymmetry: Compare(a, b) == -Compare(b, a).
		ab := Less(a, b)
		ba := Less(b, a)
		if ab && ba {
			t.Fatalf("asymmetry violated: both Less(%q, %q) and Less(%q, %q) are true", a, b, b, a)
		}
		cmpAB := compareNatsort(a, b)
		cmpBA := compareNatsort(b, a)
		if cmpAB != -cmpBA {
			t.Fatalf("antisymmetry violated: Compare(%q, %q)=%d vs Compare(%q, %q)=%d", a, b, cmpAB, b, a, cmpBA)
		}

		// 3. Sorting a small composite slice must never panic.
		items := []string{a, b, a + "1", b + "02"}
		slices.SortFunc(items, compareNatsort)
	})
}

func normalizeASCIIDigitBounded(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	digitRun := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= 0x80 {
			c &= 0x7f
		}
		if c >= '0' && c <= '9' {
			digitRun++
			if digitRun > 18 {
				continue
			}
		} else {
			digitRun = 0
		}
		b.WriteByte(c)
	}
	return b.String()
}

func FuzzLessStrictWeakOrderASCII(f *testing.F) {
	f.Add("1.jpg", "2.jpg", "10.jpg")
	f.Add("01", "001", "1")
	f.Add("1a", "01b", "1c")
	f.Add("ch0", "ch00", "ch1")
	f.Add("A10", "a2", "a02")

	f.Fuzz(func(t *testing.T, rawA, rawB, rawC string) {
		if len(rawA) > 1024 || len(rawB) > 1024 || len(rawC) > 1024 {
			return
		}
		a := normalizeASCIIDigitBounded(rawA)
		b := normalizeASCIIDigitBounded(rawB)
		c := normalizeASCIIDigitBounded(rawC)

		// Verify strict weak ordering transitivity on ASCII inputs with uint64-bounded numbers.
		if Less(a, b) && Less(b, c) && !Less(a, c) {
			t.Fatalf("transitivity violated: Less(%q, %q) && Less(%q, %q) but !Less(%q, %q)", a, b, b, c, a, c)
		}
		if compareNatsort(a, b) == 0 && compareNatsort(b, c) == 0 && compareNatsort(a, c) != 0 {
			t.Fatalf("equivalence transitivity violated for %q, %q, %q", a, b, c)
		}

		items := []string{a, b, c, c + "1", a + "0"}
		slices.SortFunc(items, compareNatsort)
		for i := 1; i < len(items); i++ {
			if Less(items[i], items[i-1]) {
				t.Fatalf("sorted order violated at %d: %q < %q in %v", i, items[i], items[i-1], items)
			}
		}
	})
}
