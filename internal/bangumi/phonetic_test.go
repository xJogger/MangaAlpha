package bangumi

import (
	"slices"
	"testing"
)

func TestPhoneticAndMicroEngineUnicodeCanonicalParity(t *testing.T) {
	t.Parallel()

	pairs := []struct {
		name string
		raw  string
		nfc  string
	}{
		{
			name: "nfd_voiced_katakana",
			raw:  "ホ\u3099シノカ\u3099クエン",
			nfc:  "ボシノガクエン",
		},
		{
			name: "nfd_semivoiced_hiragana",
			raw:  "は\u309Aらた\u3099いす",
			nfc:  "ぱらだいす",
		},
		{
			name: "halfwidth_katakana_dakuten",
			raw:  "ﾎｼﾉｶﾞｸｴﾝ",
			nfc:  "ホシノガクエン",
		},
		{
			name: "kangxi_radicals",
			raw:  "⼀番星物語",
			nfc:  "一番星物語",
		},
		{
			name: "fullwidth_latin_digits",
			raw:  "ＳＴＡＲ２０２５",
			nfc:  "STAR2025",
		},
	}

	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			gotTok := EncodePhoneticTokens(tc.raw, 64, false)
			wantTok := EncodePhoneticTokens(tc.nfc, 64, false)
			if !slices.Equal(gotTok, wantTok) {
				t.Fatalf("EncodePhoneticTokens(%q) = %v, want %v", tc.raw, gotTok, wantTok)
			}

			gotSk := PhoneticSkeletonTokens(tc.raw, false)
			wantSk := PhoneticSkeletonTokens(tc.nfc, false)
			if !slices.Equal(gotSk, wantSk) {
				t.Fatalf("PhoneticSkeletonTokens(%q) = %v, want %v", tc.raw, gotSk, wantSk)
			}

			if f1 := PhoneticSkeletonF1(tc.raw, tc.nfc); f1 < 0.999 {
				t.Fatalf("PhoneticSkeletonF1(%q, %q) = %.4f, want 1.0", tc.raw, tc.nfc, f1)
			}
		})
	}

	// Verify MicroEngine.ParseFilename produces identical field-by-field results
	// on NFD vs NFC folder names.
	eng := DefaultMicroEngine()
	if eng == nil {
		t.Fatal("DefaultMicroEngine() = nil")
	}
	nfdDir := "[虚构星野] ホ\u3099シノカ\u3099クエン [1-5完]"
	nfcDir := "[虚构星野] ボシノガクエン [1-5完]"
	resNFD := eng.ParseFilename(nfdDir)
	resNFC := eng.ParseFilename(nfcDir)
	if !slices.Equal(resNFD.WindowRunes, resNFC.WindowRunes) {
		t.Fatalf("WindowRunes mismatch: NFD=%q NFC=%q", string(resNFD.WindowRunes), string(resNFC.WindowRunes))
	}
	if !slices.Equal(resNFD.Tags, resNFC.Tags) {
		t.Fatalf("Tags mismatch: NFD=%v NFC=%v", resNFD.Tags, resNFC.Tags)
	}
	if !slices.Equal(resNFD.Titles, resNFC.Titles) {
		t.Fatalf("Titles mismatch: NFD=%v NFC=%v", resNFD.Titles, resNFC.Titles)
	}
	if !slices.Equal(resNFD.Authors, resNFC.Authors) {
		t.Fatalf("Authors mismatch: NFD=%v NFC=%v", resNFD.Authors, resNFC.Authors)
	}
	if !slices.Equal(resNFD.Editions, resNFC.Editions) {
		t.Fatalf("Editions mismatch: NFD=%v NFC=%v", resNFD.Editions, resNFC.Editions)
	}
}
