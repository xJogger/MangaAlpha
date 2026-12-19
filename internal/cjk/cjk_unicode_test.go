package cjk

import (
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestCanonicalizeUnicodeFiveFamilyMatrix(t *testing.T) {
	t.Parallel()

	// 1. CanonicalizeUnicode preserves Traditional/Simplified & Hiragana/Katakana
	//    while unifying all five non-canonical Unicode families.
	canonCases := []struct {
		name  string
		input string
		want  string
	}{
		// Family 1: Japanese NFD kana -> NFC
		{"jp_nfd_katakana_dakuten", "ス\u3099ターライト", "ズターライト"},
		{"jp_nfd_katakana_handakuten", "ホ\u309Aケット冒険記", "ポケット冒険記"},
		{"jp_nfd_hiragana_dakuten", "あおそ\u3099ら物語", "あおぞら物語"},
		{"jp_nfd_hiragana_handakuten", "森のは\u309Aん屋", "森のぱん屋"},
		{"jp_nfd_vu_and_iter", "ウ\u3099ァンカ\u3099ート\u3099 ゝ\u3099 ヽ\u3099", "ヴァンガード ゞ ヾ"},

		// Family 2: Halfwidth katakana & punctuation -> fullwidth + safe voicing
		{"halfwidth_katakana_voiced", "ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ", "スターライト・ガクエン"},
		{"halfwidth_katakana_handakuten", "ﾎﾟｹｯﾄﾓﾝｽﾀｰ", "ポケットモンスター"},
		{"halfwidth_punct_and_small", "｢星光｣､青空｡ｧｨｩｪｫｬｭｮｯｦﾝ", "「星光」、青空。ァィゥェォャュョッヲン"},
		{"halfwidth_vu_wa_voiced", "ｳﾞｧﾝｶﾞｰﾄﾞ ﾜﾞ", "ヴァンガード ヷ"},
		{"halfwidth_emoticon_uncombinable", "(･ω･ﾞ) ｱﾞ ｱﾟ", "(・ω・゛) ア゛ ア゜"},

		// Family 3: Standalone fullwidth dakuten/handakuten (U+309B/U+309C)
		{"standalone_dakuten_kana", "か゛き゛く゛け゛こ゛ カ゛ハ゜ ウ゛ ワ゛ ヰ゛ ヱ゛ ヲ゛ ゝ゛ ヽ゛", "がぎぐげご ガパ ヴ ヷ ヸ ヹ ヺ ゞ ヾ"},
		{"standalone_handakuten_kana", "は゜ひ゜ふ゜へ゜ほ゜ ハ゜ヒ゜フ゜ヘ゜ホ゜", "ぱぴぷぺぽ パピプペポ"},

		// Family 4: Latin NFD accents, Hangul NFD Jamo, Canonical CJK Compatibility Ideographs
		{"latin_nfd_accent", "Cafe\u0301 Lumie\u0300re", "Café Lumière"},
		{"hangul_nfd_jamo", "\u1107\u1167\u11AF\u1107\u1175\u11BE 여행", "별빛 여행"},
		{"compat_ideograph_nfc", "\uF900\uF929の星図", "豈朗の星図"},

		// Family 5: Kangxi Radicals & CJK Radicals Supplement (keeps Trad intact)
		{"kangxi_radicals_keep_trad", "⿁滅の旅 ⿓の冒険", "鬼滅の旅 龍の冒険"},
		{"radical_supplement_whitelist", "⻰と⻯と⻑い⻁の物語", "龙と竜と長い虎の物語"},
	}

	for _, tc := range canonCases {
		t.Run(tc.name, func(t *testing.T) {
			got := CanonicalizeUnicode(tc.input)
			if got != tc.want {
				t.Fatalf("CanonicalizeUnicode(%q) = %q, want %q", tc.input, got, tc.want)
			}
			// Must be strictly idempotent.
			if again := CanonicalizeUnicode(got); again != got {
				t.Fatalf("CanonicalizeUnicode not idempotent: %q -> %q", got, again)
			}
			// NeedsUnicodeRepair must be true on changed input and false on canonical output.
			if got != tc.input && !NeedsUnicodeRepair(tc.input) {
				t.Fatalf("NeedsUnicodeRepair(%q) = false, want true", tc.input)
			}
			if NeedsUnicodeRepair(got) {
				t.Fatalf("NeedsUnicodeRepair(%q) = true on already canonical string", got)
			}
		})
	}

	// 2. End-to-end equivalence across ToSimplified, SearchKey, NormalizeMatchKey, ExactTitleKey, FTSIndexText.
	equivPairs := [][2]string{
		{"⿁滅の旅", "鬼灭の旅"},
		{"⿁々", "鬼鬼"},
		{"⿓の冒険", "龙の冒险"},
		{"⻰の冒険", "龙の冒险"},
		{"⻯の冒険", "龙の冒险"},
		{"ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ", "スターライト・ガクエン"},
		{"ﾎﾟｹｯﾄ冒険記", "ホ\u309Aケット冒险记"},
		{"青空ホ゜ケット", "青空ポケット"},
		{"Cafe\u0301 Starlight", "Café Starlight"},
		{"\u1107\u1167\u11AF\u1107\u1175\u11BE 旅", "별빛 旅"},
		{"\uF929星物語", "朗星物语"},
		{"⻤の⻝堂と⻥の⻦", "鬼の食堂と鱼の鸟"},
	}
	for _, pair := range equivPairs {
		if a, b := SearchKey(pair[0]), SearchKey(pair[1]); a != b {
			t.Errorf("SearchKey(%q)=%q != SearchKey(%q)=%q", pair[0], a, pair[1], b)
		}
		if a, b := NormalizeMatchKey(pair[0]), NormalizeMatchKey(pair[1]); a != b {
			t.Errorf("NormalizeMatchKey(%q)=%q != NormalizeMatchKey(%q)=%q", pair[0], a, pair[1], b)
		}
		if a, b := ExactTitleKey(pair[0]), ExactTitleKey(pair[1]); a != b {
			t.Errorf("ExactTitleKey(%q)=%q != ExactTitleKey(%q)=%q", pair[0], a, pair[1], b)
		}
		if a, b := FTSIndexText(pair[0]), FTSIndexText(pair[1]); a != b {
			t.Errorf("FTSIndexText(%q)=%q != FTSIndexText(%q)=%q", pair[0], a, pair[1], b)
		}
	}

	if got := ToSimplified("⿁滅の旅"); got != "鬼灭の旅" {
		t.Fatalf("ToSimplified(⿁滅の旅) = %q, want 鬼灭の旅", got)
	}
	if got := ToSimplified("⿓"); got != "龙" {
		t.Fatalf("ToSimplified(⿓) = %q, want 龙", got)
	}
}

func TestAll214KangxiRadicalsMapToStandardHanLetters(t *testing.T) {
	t.Parallel()

	count := 0
	for r := rune(0x2F00); r <= 0x2FD5; r++ {
		count++
		src := string(r)
		if !NeedsUnicodeRepair(src) {
			t.Fatalf("Kangxi radical U+%04X (%s): NeedsUnicodeRepair = false, want true", r, src)
		}
		got := CanonicalizeUnicode(src)
		if utf8.RuneCountInString(got) != 1 {
			t.Fatalf("Kangxi radical U+%04X mapped to %q (rune count != 1)", r, got)
		}
		dst, _ := utf8.DecodeRuneInString(got)
		if dst == r {
			t.Fatalf("Kangxi radical U+%04X was not mapped", r)
		}
		if !unicode.Is(unicode.Han, dst) || !unicode.IsLetter(dst) {
			t.Fatalf("Kangxi radical U+%04X mapped to U+%04X (%s), must satisfy Han && IsLetter", r, dst, got)
		}
		if CanonicalizeUnicode(got) != got {
			t.Fatalf("Kangxi target U+%04X not idempotent", dst)
		}
		if NeedsUnicodeRepair(got) {
			t.Fatalf("Kangxi target U+%04X unexpectedly reports NeedsUnicodeRepair=true", dst)
		}
		if foldRadicalRune(r) != dst {
			t.Fatalf("foldRadicalRune(U+%04X) = U+%04X, want U+%04X", r, foldRadicalRune(r), dst)
		}
	}
	if count != 214 {
		t.Fatalf("checked %d Kangxi radicals, want 214", count)
	}
}

func TestRadicalSupplementWhitelistAndFragments(t *testing.T) {
	t.Parallel()

	whitelist := [][2]rune{
		{'⺎', '兀'}, {'⺐', '尢'}, {'⺒', '巳'}, {'⺓', '幺'}, {'⺛', '旡'},
		{'⺟', '母'}, {'⺠', '民'}, {'⺥', '爪'}, {'⺪', '疋'}, {'⺮', '竹'},
		{'⺳', '网'}, {'⺹', '老'}, {'⺺', '聿'}, {'⺻', '聿'}, {'⺾', '艸'},
		{'⻁', '虎'}, {'⻂', '衣'}, {'⻃', '覀'}, {'⻄', '西'}, {'⻅', '见'},
		{'⻆', '角'}, {'⻇', '角'}, {'⻈', '讠'}, {'⻉', '贝'}, {'⻊', '足'},
		{'⻋', '车'}, {'⻍', '辶'}, {'⻏', '邑'}, {'⻑', '長'}, {'⻕', '阜'},
		{'⻗', '雨'}, {'⻘', '青'}, {'⻙', '韦'}, {'⻚', '页'}, {'⻛', '风'},
		{'⻜', '飞'}, {'⻝', '食'}, {'⻞', '食'}, {'⻟', '食'}, {'⻢', '马'},
		{'⻣', '骨'}, {'⻤', '鬼'}, {'⻥', '鱼'}, {'⻦', '鸟'}, {'⻧', '卤'},
		{'⻨', '麦'}, {'⻩', '黄'}, {'⻪', '黾'}, {'⻫', '齐'}, {'⻬', '齐'},
		{'⻭', '齿'}, {'⻮', '齿'}, {'⻯', '竜'}, {'⻰', '龙'}, {'⻱', '龟'},
		{'⻲', '龟'}, {'⻳', '龟'},
	}
	for _, pair := range whitelist {
		src, want := string(pair[0]), string(pair[1])
		if got := CanonicalizeUnicode(src); got != want {
			t.Errorf("CanonicalizeUnicode(U+%04X %s) = %q, want %q", pair[0], src, got, want)
		}
		if !unicode.Is(unicode.Han, pair[1]) || !unicode.IsLetter(pair[1]) {
			t.Errorf("whitelist target U+%04X (%s) must satisfy Han && IsLetter", pair[1], want)
		}
		if !NeedsUnicodeRepair(src) || NeedsUnicodeRepair(want) {
			t.Errorf("NeedsUnicodeRepair mismatch for U+%04X -> U+%04X", pair[0], pair[1])
		}
	}

	// Non-standalone component fragments must NOT be rewritten and must report NeedsUnicodeRepair == false.
	for _, frag := range []string{"⺅", "⺡", "⺖", "⺘", "⺨", "⺼"} {
		if got := CanonicalizeUnicode(frag); got != frag {
			t.Errorf("component fragment %q was unexpectedly modified to %q", frag, got)
		}
		if NeedsUnicodeRepair(frag) {
			t.Errorf("NeedsUnicodeRepair(%q) = true, want false (must not trigger futile disk writes)", frag)
		}
	}
}

func TestAntiNFKCTypographyAndNonCombinableMarksPreserved(t *testing.T) {
	t.Parallel()

	preserved := []string{
		"星光旅途 ①",
		"星光旅途 ② ③",
		"白猫咖啡馆 ½",
		"苍穹冒险记 Ⅱ",
		"苍穹冒险记 Ⅲ",
		"面积 100m² 温度 25℃",
		"星光商社 ㈱ №1 ™ ﬁ",
		"あ゛",
		"(・ω・゛)",
		"カ゜",
		"か゜",
		"ガ゛",
		"゛",
		"゜",
		"⺅⺡⺖",
	}
	for _, s := range preserved {
		if got := CanonicalizeUnicode(s); got != s {
			t.Errorf("CanonicalizeUnicode(%q) = %q, must preserve untouched", s, got)
		}
		if NeedsUnicodeRepair(s) {
			t.Errorf("NeedsUnicodeRepair(%q) = true, want false", s)
		}
	}
}

func TestSimplifyRuneRadicalsAndHalfwidthKatakana(t *testing.T) {
	t.Parallel()

	cases := [][2]rune{
		{'⿓', '龙'},
		{'⿁', '鬼'},
		{'⻰', '龙'},
		{'⻯', '龙'},
		{'⻑', '长'},
		{'ｱ', 'あ'},
		{'ｶ', 'か'},
		{'ｦ', 'お'},
		{'ｧ', 'あ'},
		{'ｰ', 0},
	}
	for _, tc := range cases {
		if got := SimplifyRune(tc[0]); got != tc[1] {
			t.Errorf("SimplifyRune(U+%04X %q) = U+%04X (%q), want U+%04X (%q)",
				tc[0], string(tc[0]), got, string(got), tc[1], string(tc[1]))
		}
	}
}

func TestCanonicalizeUnicodeFastPathZeroAllocs(t *testing.T) {
	samples := []string{
		"",
		"Starlight Journey Vol 01 [Digital]",
		"星光旅途 葬送のフリーレン Café 별빛 ① ½ Ⅱ",
		"苍穹冒险记 第01卷",
	}
	for _, s := range samples {
		allocsCanon := testing.AllocsPerRun(200, func() {
			if out := CanonicalizeUnicode(s); out != s {
				t.Fatalf("unexpected change on fast path: %q -> %q", s, out)
			}
		})
		if allocsCanon != 0 {
			t.Errorf("CanonicalizeUnicode(%q) allocs = %v, want 0", s, allocsCanon)
		}

		allocsNeeds := testing.AllocsPerRun(200, func() {
			if NeedsUnicodeRepair(s) {
				t.Fatalf("unexpected NeedsUnicodeRepair=true on fast path: %q", s)
			}
		})
		if allocsNeeds != 0 {
			t.Errorf("NeedsUnicodeRepair(%q) allocs = %v, want 0", s, allocsNeeds)
		}
	}
}

func FuzzCanonicalizeUnicodeIdempotent(f *testing.F) {
	seeds := []string{
		"",
		"Starlight Journey Vol.01",
		"⿁滅の旅",
		"⿁々",
		"⿓の冒険",
		"ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ",
		"ﾎﾟｹｯﾄ",
		"ス\u3099ターライト",
		"か゛は゜あ゛(・ω・゛)",
		"カ\u0301\u3099",
		"カ\u3099\u309B",
		"は\u309B\u309C",
		"Cafe\u0301 Lumie\u0300re",
		"\u1107\u1167\u11AF\u1107\u1175\u11BE",
		"\uF900\uF929",
		"① ② ½ Ⅱ Ⅲ ² ℃",
		"⺅⺡⺖⻰⻯⻑",
		"CLOUD×COMPASS",
		"\u1104 \u1175",
		"か'゛",
		"ゔ゛",
		"ゔ゛゛゛",
		"ゔ\"゛゛",
		"ぅ゛",
		"っ゛",
		"ゕ゛",
		"かー゛",
		"\xff\xfe",
		"\xffｶﾞ",
		"\xff\u309B",
		"\xff\u2F00",
		"⿒\xf1;",
		"\xf1;",
		"\xf0\x9f;",
		"\xe2\x80;",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	const fuzzMaxCJKBytes = 4096
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > fuzzMaxCJKBytes {
			return
		}
		c1 := CanonicalizeUnicode(s)
		c2 := CanonicalizeUnicode(c1)
		if c1 != c2 {
			t.Fatalf("CanonicalizeUnicode not idempotent: in=%q c1=%q c2=%q", s, c1, c2)
		}
		if NeedsUnicodeRepair(c1) {
			t.Fatalf("NeedsUnicodeRepair(CanonicalizeUnicode(%q)) == true (c1=%q)", s, c1)
		}
		if got, want := NeedsUnicodeRepair(s), c1 != s; got != want {
			t.Fatalf("NeedsUnicodeRepair(%q) = %v, want %v (c1=%q)", s, got, want, c1)
		}
		k1 := ExactTitleKey(s)
		k2 := ExactTitleKey(k1)
		if k1 != k2 {
			t.Fatalf("ExactTitleKey not idempotent: in=%q k1=%q k2=%q", s, k1, k2)
		}
		if kc := ExactTitleKey(c1); kc != k1 {
			t.Fatalf("ExactTitleKey changed after CanonicalizeUnicode: in=%q k1=%q kc=%q", s, k1, kc)
		}
		sk1 := SearchKey(s)
		sk2 := SearchKey(sk1)
		if sk1 != sk2 {
			t.Fatalf("SearchKey not idempotent: in=%q sk1=%q sk2=%q", s, sk1, sk2)
		}
	})
}
