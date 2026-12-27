package natsort

import "strings"

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

// compareASCIIDigitRuns compares two non-empty ASCII digit runs by arbitrary-precision
// numeric value first, then by raw run length to preserve strict weak ordering.
func compareASCIIDigitRuns(a, b []rune) int {
	aStart := 0
	for aStart < len(a) && a[aStart] == '0' {
		aStart++
	}
	bStart := 0
	for bStart < len(b) && b[bStart] == '0' {
		bStart++
	}
	aTrim, bTrim := a[aStart:], b[bStart:]
	if len(aTrim) != len(bTrim) {
		if len(aTrim) < len(bTrim) {
			return -1
		}
		return 1
	}
	for k := range aTrim {
		if aTrim[k] != bTrim[k] {
			if aTrim[k] < bTrim[k] {
				return -1
			}
			return 1
		}
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return 0
}

func Less(a, b string) bool {
	ar, br := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	for i, j := 0, 0; i < len(ar) && j < len(br); {
		if isASCIIDigit(ar[i]) && isASCIIDigit(br[j]) {
			ai, aj := i, j
			for ai < len(ar) && isASCIIDigit(ar[ai]) {
				ai++
			}
			for aj < len(br) && isASCIIDigit(br[aj]) {
				aj++
			}
			if cmp := compareASCIIDigitRuns(ar[i:ai], br[j:aj]); cmp != 0 {
				return cmp < 0
			}
			i, j = ai, aj
			continue
		}
		if ar[i] != br[j] {
			return ar[i] < br[j]
		}
		i++
		j++
	}
	return len(ar) < len(br)
}
