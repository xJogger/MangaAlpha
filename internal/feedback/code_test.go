package feedback

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func makeValidCodeFromBody(t *testing.T, body20 string) (canonical, formatted string) {
	t.Helper()
	if len(body20) != CodeBodyLen {
		t.Fatalf("body20 len=%d, want %d", len(body20), CodeBodyLen)
	}
	sum := sha256.Sum256([]byte("ma-fb-chk:" + body20))
	chk := string([]byte{
		CrockfordAlphabet[sum[0]&31],
		CrockfordAlphabet[sum[1]&31],
		CrockfordAlphabet[sum[2]&31],
		CrockfordAlphabet[sum[3]&31],
	})
	canonical = CodePrefix + body20 + chk
	formatted = canonical[0:4] + "-" + canonical[4:10] + "-" + canonical[10:16] + "-" + canonical[16:22] + "-" + canonical[22:28]
	return canonical, formatted
}

func TestCrockfordFeedbackCodeNormalizeValidateAndFormat(t *testing.T) {
	canonical, formatted := makeValidCodeFromBody(t, "0123456789ABCDEFGHJK")

	if len(canonical) != 28 {
		t.Fatalf("canonical length = %d, want 28", len(canonical))
	}
	if len(formatted) != 32 || !strings.HasPrefix(formatted, "MAFB-") {
		t.Fatalf("unexpected formatted code %q", formatted)
	}

	// Accept canonical, formatted, lowercase, and whitespace-padded forms.
	for _, input := range []string{
		canonical,
		formatted,
		strings.ToLower(formatted),
		"  " + formatted[:11] + " \n\t " + formatted[11:] + "  ",
	} {
		got, err := NormalizeCode(input)
		if err != nil {
			t.Fatalf("NormalizeCode(%q) unexpected error: %v", input, err)
		}
		if got != canonical {
			t.Fatalf("NormalizeCode(%q) = %q, want %q", input, got, canonical)
		}
		if err := ValidateCode(input); err != nil {
			t.Fatalf("ValidateCode(%q) unexpected error: %v", input, err)
		}
		gotFmt, err := FormatCode(input)
		if err != nil || gotFmt != formatted {
			t.Fatalf("FormatCode(%q) = (%q, %v), want %q", input, gotFmt, err, formatted)
		}
	}

	// Verify GenerateCode always creates valid round-tripping display codes.
	for range 20 {
		gen, err := GenerateCode()
		if err != nil {
			t.Fatalf("GenerateCode: %v", err)
		}
		parts := strings.Split(gen, "-")
		if len(parts) != 5 || parts[0] != "MAFB" {
			t.Fatalf("GenerateCode format invalid: %q", gen)
		}
		for _, p := range parts[1:] {
			if len(p) != 6 {
				t.Fatalf("GenerateCode segment length invalid: %q", gen)
			}
		}
		if err := ValidateCode(gen); err != nil {
			t.Fatalf("GenerateCode produced invalid code %q: %v", gen, err)
		}
	}
}

func TestCrockfordFeedbackCodeRejectsInvalidInputs(t *testing.T) {
	canonical, _ := makeValidCodeFromBody(t, "MNPQRSTVWXYZ01234567")

	// Flip last checksum char to a different valid Crockford character.
	badChecksum := canonical[:27] + string(CrockfordAlphabet[(strings.IndexByte(CrockfordAlphabet, canonical[27])+1)%32])
	// Flip a body char while keeping old checksum.
	badBody := canonical[:10] + string(CrockfordAlphabet[(strings.IndexByte(CrockfordAlphabet, canonical[10])+1)%32]) + canonical[11:]

	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"spaces only", "   \t\n "},
		{"too short", canonical[:27]},
		{"too long", canonical + "0"},
		{"wrong prefix", "MXYZ" + canonical[4:]},
		{"contains I", "MAFB-I12345-6789AB-CDEFGH-JKMNPQ"},
		{"contains L", "MAFB-L12345-6789AB-CDEFGH-JKMNPQ"},
		{"contains O", "MAFB-O12345-6789AB-CDEFGH-JKMNPQ"},
		{"contains U", "MAFB-U12345-6789AB-CDEFGH-JKMNPQ"},
		{"contains symbol", "MAFB-012345-6789AB-CDEFGH-JKMN!Q"},
		{"contains non-ascii", "MAFB-012345-6789AB-CDEFGH-测试MN"},
		{"bad checksum", badChecksum},
		{"tampered body", badBody},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeCode(tc.raw)
			if err == nil {
				t.Fatalf("expected error for %q, got %q", tc.raw, got)
			}
			if !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("expected ErrInvalidCode, got %v", err)
			}
		})
	}
}
