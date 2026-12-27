package natsort

import (
	"slices"
	"testing"
)

func TestLess(t *testing.T) {
	values := []string{"10.jpg", "2.jpg", "1.jpg", "001a.jpg"}
	slices.SortFunc(values, func(a, b string) int {
		if Less(a, b) {
			return -1
		}
		if Less(b, a) {
			return 1
		}
		return 0
	})
	want := []string{"1.jpg", "001a.jpg", "2.jpg", "10.jpg"}
	if !slices.Equal(values, want) {
		t.Fatalf("got %v want %v", values, want)
	}
}

func TestLessStrictWeakOrderFullwidthAndHugeNumbers(t *testing.T) {
	items := []string{
		"1.jpg",
		"cover.jpg",
		"２.jpg",
		"１.jpg",
		"999999999999999999991.jpg",
		"999999999999999999992.jpg",
		"9999999999999999999910.jpg",
		"01.jpg",
		"1.jpg",
	}
	// Verify irreflexivity, asymmetry, and transitivity across all triples.
	for _, a := range items {
		if Less(a, a) {
			t.Fatalf("irreflexivity violated for %q", a)
		}
		for _, b := range items {
			if Less(a, b) && Less(b, a) {
				t.Fatalf("asymmetry violated for (%q, %q)", a, b)
			}
			for _, c := range items {
				if Less(a, b) && Less(b, c) && !Less(a, c) {
					t.Fatalf("transitivity violated for %q < %q < %q", a, b, c)
				}
			}
		}
	}
	if !Less("999999999999999999991.jpg", "999999999999999999992.jpg") {
		t.Fatal("huge numbers beyond uint64 must remain strictly ordered")
	}
	if !Less("999999999999999999992.jpg", "9999999999999999999910.jpg") {
		t.Fatal("longer huge number must sort after shorter huge number")
	}
}
