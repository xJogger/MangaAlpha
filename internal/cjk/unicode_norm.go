package cjk

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// halfwidthKatakanaTable maps U+FF61..U+FF9F (63 runes) to their fullwidth
// Japanese punctuation, katakana, prolonged sound mark, and standalone voiced/
// semi-voiced sound marks. U+FF9E/U+FF9F are upgraded to combining U+3099/U+309A
// during Step A only when preceded by a kana rune that composes with them.
var halfwidthKatakanaTable = [63]rune{
	// U+FF61..U+FF65: ｡｢｣､･ -> 。「」、・
	0x3002, 0x300C, 0x300D, 0x3001, 0x30FB,
	// U+FF66..U+FF6F: ｦｧｨｩｪｫｬｭｮｯ -> ヲァィゥェォャュョッ
	0x30F2, 0x30A1, 0x30A3, 0x30A5, 0x30A7, 0x30A9, 0x30E3, 0x30E5, 0x30E7, 0x30C3,
	// U+FF70: ｰ -> ー
	0x30FC,
	// U+FF71..U+FF75: ｱｲｳｴｵ -> アイウエオ
	0x30A2, 0x30A4, 0x30A6, 0x30A8, 0x30AA,
	// U+FF76..U+FF7A: ｶｷｸｹｺ -> カキクケコ
	0x30AB, 0x30AD, 0x30AF, 0x30B1, 0x30B3,
	// U+FF7B..U+FF7F: ｻｼｽｾｿ -> サシスセソ
	0x30B5, 0x30B7, 0x30B9, 0x30BB, 0x30BD,
	// U+FF80..U+FF84: ﾀﾁﾂﾃﾄ -> タチツテト
	0x30BF, 0x30C1, 0x30C4, 0x30C6, 0x30C8,
	// U+FF85..U+FF89: ﾅﾆﾇﾈﾉ -> ナニヌネノ
	0x30CA, 0x30CB, 0x30CC, 0x30CD, 0x30CE,
	// U+FF8A..U+FF8E: ﾊﾋﾌﾍﾎ -> ハヒフヘホ
	0x30CF, 0x30D2, 0x30D5, 0x30D8, 0x30DB,
	// U+FF8F..U+FF93: ﾏﾐﾑﾒﾓ -> マミムメモ
	0x30DE, 0x30DF, 0x30E0, 0x30E1, 0x30E2,
	// U+FF94..U+FF96: ﾔﾕﾖ -> ヤユヨ
	0x30E4, 0x30E6, 0x30E8,
	// U+FF97..U+FF9B: ﾗﾘﾙﾚﾛ -> ラリルレロ
	0x30E9, 0x30EA, 0x30EB, 0x30EC, 0x30ED,
	// U+FF9C..U+FF9D: ﾜﾝ -> ワン
	0x30EF, 0x30F3,
	// U+FF9E..U+FF9F: ﾞﾟ -> ゛゜ (standalone fallback when non-combinable)
	0x309B, 0x309C,
}

// kangxiToHan maps all 214 Kangxi Radicals (U+2F00..U+2FD5) to their official
// Unicode <compat> standard CJK Unified Ideograph (category Lo, script Han).
var kangxiToHan = [214]rune{
	0x4E00, 0x4E28, 0x4E36, 0x4E3F, 0x4E59, 0x4E85, 0x4E8C, 0x4EA0, // ⼀->一 ⼁->丨 ⼂->丶 ⼃->丿 ⼄->乙 ⼅->亅 ⼆->二 ⼇->亠
	0x4EBA, 0x513F, 0x5165, 0x516B, 0x5182, 0x5196, 0x51AB, 0x51E0, // ⼈->人 ⼉->儿 ⼊->入 ⼋->八 ⼌->冂 ⼍->冖 ⼎->冫 ⼏->几
	0x51F5, 0x5200, 0x529B, 0x52F9, 0x5315, 0x531A, 0x5338, 0x5341, // ⼐->凵 ⼑->刀 ⼒->力 ⼓->勹 ⼔->匕 ⼕->匚 ⼖->匸 ⼗->十
	0x535C, 0x5369, 0x5382, 0x53B6, 0x53C8, 0x53E3, 0x56D7, 0x571F, // ⼘->卜 ⼙->卩 ⼚->厂 ⼛->厶 ⼜->又 ⼝->口 ⼞->囗 ⼟->土
	0x58EB, 0x5902, 0x590A, 0x5915, 0x5927, 0x5973, 0x5B50, 0x5B80, // ⼠->士 ⼡->夂 ⼢->夊 ⼣->夕 ⼤->大 ⼥->女 ⼦->子 ⼧->宀
	0x5BF8, 0x5C0F, 0x5C22, 0x5C38, 0x5C6E, 0x5C71, 0x5DDB, 0x5DE5, // ⼨->寸 ⼩->小 ⼪->尢 ⼫->尸 ⼬->屮 ⼭->山 ⼮->巛 ⼯->工
	0x5DF1, 0x5DFE, 0x5E72, 0x5E7A, 0x5E7F, 0x5EF4, 0x5EFE, 0x5F0B, // ⼰->己 ⼱->巾 ⼲->干 ⼳->幺 ⼴->广 ⼵->廴 ⼶->廾 ⼷->弋
	0x5F13, 0x5F50, 0x5F61, 0x5F73, 0x5FC3, 0x6208, 0x6236, 0x624B, // ⼸->弓 ⼹->彐 ⼺->彡 ⼻->彳 ⼼->心 ⼽->戈 ⼾->戶 ⼿->手
	0x652F, 0x6534, 0x6587, 0x6597, 0x65A4, 0x65B9, 0x65E0, 0x65E5, // ⽀->支 ⽁->攴 ⽂->文 ⽃->斗 ⽄->斤 ⽅->方 ⽆->无 ⽇->日
	0x66F0, 0x6708, 0x6728, 0x6B20, 0x6B62, 0x6B79, 0x6BB3, 0x6BCB, // ⽈->曰 ⽉->月 ⽊->木 ⽋->欠 ⽌->止 ⽍->歹 ⽎->殳 ⽏->毋
	0x6BD4, 0x6BDB, 0x6C0F, 0x6C14, 0x6C34, 0x706B, 0x722A, 0x7236, // ⽐->比 ⽑->毛 ⽒->氏 ⽓->气 ⽔->水 ⽕->火 ⽖->爪 ⽗->父
	0x723B, 0x723F, 0x7247, 0x7259, 0x725B, 0x72AC, 0x7384, 0x7389, // ⽘->爻 ⽙->爿 ⽚->片 ⽛->牙 ⽜->牛 ⽝->犬 ⽞->玄 ⽟->玉
	0x74DC, 0x74E6, 0x7518, 0x751F, 0x7528, 0x7530, 0x758B, 0x7592, // ⽠->瓜 ⽡->瓦 ⽢->甘 ⽣->生 ⽤->用 ⽥->田 ⽦->疋 ⽧->疒
	0x7676, 0x767D, 0x76AE, 0x76BF, 0x76EE, 0x77DB, 0x77E2, 0x77F3, // ⽨->癶 ⽩->白 ⽪->皮 ⽫->皿 ⽬->目 ⽭->矛 ⽮->矢 ⽯->石
	0x793A, 0x79B8, 0x79BE, 0x7A74, 0x7ACB, 0x7AF9, 0x7C73, 0x7CF8, // ⽰->示 ⽱->禸 ⽲->禾 ⽳->穴 ⽴->立 ⽵->竹 ⽶->米 ⽷->糸
	0x7F36, 0x7F51, 0x7F8A, 0x7FBD, 0x8001, 0x800C, 0x8012, 0x8033, // ⽸->缶 ⽹->网 ⽺->羊 ⽻->羽 ⽼->老 ⽽->而 ⽾->耒 ⽿->耳
	0x807F, 0x8089, 0x81E3, 0x81EA, 0x81F3, 0x81FC, 0x820C, 0x821B, // ⾀->聿 ⾁->肉 ⾂->臣 ⾃->自 ⾄->至 ⾅->臼 ⾆->舌 ⾇->舛
	0x821F, 0x826E, 0x8272, 0x8278, 0x864D, 0x866B, 0x8840, 0x884C, // ⾈->舟 ⾉->艮 ⾊->色 ⾋->艸 ⾌->虍 ⾍->虫 ⾎->血 ⾏->行
	0x8863, 0x897E, 0x898B, 0x89D2, 0x8A00, 0x8C37, 0x8C46, 0x8C55, // ⾐->衣 ⾑->襾 ⾒->見 ⾓->角 ⾔->言 ⾕->谷 ⾖->豆 ⾗->豕
	0x8C78, 0x8C9D, 0x8D64, 0x8D70, 0x8DB3, 0x8EAB, 0x8ECA, 0x8F9B, // ⾘->豸 ⾙->貝 ⾚->赤 ⾛->走 ⾜->足 ⾝->身 ⾞->車 ⾟->辛
	0x8FB0, 0x8FB5, 0x9091, 0x9149, 0x91C6, 0x91CC, 0x91D1, 0x9577, // ⾠->辰 ⾡->辵 ⾢->邑 ⾣->酉 ⾤->釆 ⾥->里 ⾦->金 ⾧->長
	0x9580, 0x961C, 0x96B6, 0x96B9, 0x96E8, 0x9751, 0x975E, 0x9762, // ⾨->門 ⾩->阜 ⾪->隶 ⾫->隹 ⾬->雨 ⾭->靑 ⾮->非 ⾯->面
	0x9769, 0x97CB, 0x97ED, 0x97F3, 0x9801, 0x98A8, 0x98DB, 0x98DF, // ⾰->革 ⾱->韋 ⾲->韭 ⾳->音 ⾴->頁 ⾵->風 ⾶->飛 ⾷->食
	0x9996, 0x9999, 0x99AC, 0x9AA8, 0x9AD8, 0x9ADF, 0x9B25, 0x9B2F, // ⾸->首 ⾹->香 ⾺->馬 ⾻->骨 ⾼->高 ⾽->髟 ⾾->鬥 ⾿->鬯
	0x9B32, 0x9B3C, 0x9B5A, 0x9CE5, 0x9E75, 0x9E7F, 0x9EA5, 0x9EBB, // ⿀->鬲 ⿁->鬼 ⿂->魚 ⿃->鳥 ⿄->鹵 ⿅->鹿 ⿆->麥 ⿇->麻
	0x9EC3, 0x9ECD, 0x9ED1, 0x9EF9, 0x9EFD, 0x9F0E, 0x9F13, 0x9F20, // ⿈->黃 ⿉->黍 ⿊->黑 ⿋->黹 ⿌->黽 ⿍->鼎 ⿎->鼓 ⿏->鼠
	0x9F3B, 0x9F4A, 0x9F52, 0x9F8D, 0x9F9C, 0x9FA0, // ⿐->鼻 ⿑->齊 ⿒->齒 ⿓->龍 ⿔->龜 ⿕->龠
}

// radicalSupplementToHan maps standalone full-character homoglyphs from the CJK
// Radicals Supplement block (U+2E80..U+2EFF) to their standard Han ideographs.
// Non-standalone component fragments (such as ⺅, ⺡, ⺖) remain 0 (unmapped).
var radicalSupplementToHan = [128]rune{
	0x2E8E - 0x2E80: 0x5140, // ⺎ -> 兀
	0x2E90 - 0x2E80: 0x5C22, // ⺐ -> 尢
	0x2E92 - 0x2E80: 0x5DF3, // ⺒ -> 巳
	0x2E93 - 0x2E80: 0x5E7A, // ⺓ -> 幺
	0x2E9B - 0x2E80: 0x65E1, // ⺛ -> 旡
	0x2E9F - 0x2E80: 0x6BCD, // ⺟ -> 母
	0x2EA0 - 0x2E80: 0x6C11, // ⺠ -> 民
	0x2EA5 - 0x2E80: 0x722A, // ⺥ -> 爪
	0x2EAA - 0x2E80: 0x758B, // ⺪ -> 疋
	0x2EAE - 0x2E80: 0x7AF9, // ⺮ -> 竹
	0x2EB3 - 0x2E80: 0x7F51, // ⺳ -> 网
	0x2EB9 - 0x2E80: 0x8001, // ⺹ -> 老
	0x2EBA - 0x2E80: 0x807F, // ⺺ -> 聿
	0x2EBB - 0x2E80: 0x807F, // ⺻ -> 聿
	0x2EBE - 0x2E80: 0x8278, // ⺾ -> 艸
	0x2EC1 - 0x2E80: 0x864E, // ⻁ -> 虎
	0x2EC2 - 0x2E80: 0x8863, // ⻂ -> 衣
	0x2EC3 - 0x2E80: 0x8980, // ⻃ -> 覀
	0x2EC4 - 0x2E80: 0x897F, // ⻄ -> 西
	0x2EC5 - 0x2E80: 0x89C1, // ⻅ -> 见
	0x2EC6 - 0x2E80: 0x89D2, // ⻆ -> 角
	0x2EC7 - 0x2E80: 0x89D2, // ⻇ -> 角
	0x2EC8 - 0x2E80: 0x8BA0, // ⻈ -> 讠
	0x2EC9 - 0x2E80: 0x8D1D, // ⻉ -> 贝
	0x2ECA - 0x2E80: 0x8DB3, // ⻊ -> 足
	0x2ECB - 0x2E80: 0x8F66, // ⻋ -> 车
	0x2ECD - 0x2E80: 0x8FB6, // ⻍ -> 辶
	0x2ECF - 0x2E80: 0x9091, // ⻏ -> 邑
	0x2ED1 - 0x2E80: 0x9577, // ⻑ -> 長
	0x2ED5 - 0x2E80: 0x961C, // ⻕ -> 阜
	0x2ED7 - 0x2E80: 0x96E8, // ⻗ -> 雨
	0x2ED8 - 0x2E80: 0x9752, // ⻘ -> 青
	0x2ED9 - 0x2E80: 0x97E6, // ⻙ -> 韦
	0x2EDA - 0x2E80: 0x9875, // ⻚ -> 页
	0x2EDB - 0x2E80: 0x98CE, // ⻛ -> 风
	0x2EDC - 0x2E80: 0x98DE, // ⻜ -> 飞
	0x2EDD - 0x2E80: 0x98DF, // ⻝ -> 食
	0x2EDE - 0x2E80: 0x98DF, // ⻞ -> 食
	0x2EDF - 0x2E80: 0x98DF, // ⻟ -> 食
	0x2EE2 - 0x2E80: 0x9A6C, // ⻢ -> 马
	0x2EE3 - 0x2E80: 0x9AA8, // ⻣ -> 骨
	0x2EE4 - 0x2E80: 0x9B3C, // ⻤ -> 鬼
	0x2EE5 - 0x2E80: 0x9C7C, // ⻥ -> 鱼
	0x2EE6 - 0x2E80: 0x9E1F, // ⻦ -> 鸟
	0x2EE7 - 0x2E80: 0x5364, // ⻧ -> 卤
	0x2EE8 - 0x2E80: 0x9EA6, // ⻨ -> 麦
	0x2EE9 - 0x2E80: 0x9EC4, // ⻩ -> 黄
	0x2EEA - 0x2E80: 0x9EFE, // ⻪ -> 黾
	0x2EEB - 0x2E80: 0x9F50, // ⻫ -> 齐
	0x2EEC - 0x2E80: 0x9F50, // ⻬ -> 齐
	0x2EED - 0x2E80: 0x9F7F, // ⻭ -> 齿
	0x2EEE - 0x2E80: 0x9F7F, // ⻮ -> 齿
	0x2EEF - 0x2E80: 0x7ADC, // ⻯ -> 竜
	0x2EF0 - 0x2E80: 0x9F99, // ⻰ -> 龙
	0x2EF1 - 0x2E80: 0x9F9F, // ⻱ -> 龟
	0x2EF2 - 0x2E80: 0x9F9F, // ⻲ -> 龟
	0x2EF3 - 0x2E80: 0x9F9F, // ⻳ -> 龟
}

func canTakeDakuten(r rune) bool {
	switch r {
	case 'か', 'き', 'く', 'け', 'こ',
		'さ', 'し', 'す', 'せ', 'そ',
		'た', 'ち', 'つ', 'て', 'と',
		'は', 'ひ', 'ふ', 'へ', 'ほ',
		'う', 'ゝ',
		'カ', 'キ', 'ク', 'ケ', 'コ',
		'サ', 'シ', 'ス', 'セ', 'ソ',
		'タ', 'チ', 'ツ', 'テ', 'ト',
		'ハ', 'ヒ', 'フ', 'ヘ', 'ホ',
		'ウ', 'ワ', 'ヰ', 'ヱ', 'ヲ', 'ヽ':
		return true
	default:
		return false
	}
}

func canTakeHandakuten(r rune) bool {
	switch r {
	case 'は', 'ひ', 'ふ', 'へ', 'ほ',
		'ハ', 'ヒ', 'フ', 'ヘ', 'ホ':
		return true
	default:
		return false
	}
}

func foldHalfwidthKatakanaRune(r rune) rune {
	if r >= 0xFF61 && r <= 0xFF9F {
		return halfwidthKatakanaTable[r-0xFF61]
	}
	return r
}

func foldRadicalRune(r rune) rune {
	if r >= 0x2F00 && r <= 0x2FD5 {
		return kangxiToHan[r-0x2F00]
	}
	if r >= 0x2E80 && r <= 0x2EFF {
		if mapped := radicalSupplementToHan[r-0x2E80]; mapped != 0 {
			return mapped
		}
	}
	return r
}

// passesCanonicalFastPath returns true with zero heap allocations when s is
// guaranteed to be unchanged by CanonicalizeUnicode.
func passesCanonicalFastPath(s string) bool {
	pureASCII := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			pureASCII = false
			break
		}
	}
	if pureASCII {
		return true
	}
	for i, r := range s {
		if r == utf8.RuneError {
			if i+3 > len(s) || s[i] != 0xEF || s[i+1] != 0xBF || s[i+2] != 0xBD {
				return false
			}
		}
		if (r >= 0x2E80 && r <= 0x2FD5) ||
			(r >= 0x3099 && r <= 0x309C) ||
			(r >= 0xFF61 && r <= 0xFF9F) {
			return false
		}
	}
	// Use QuickSpanString rather than IsNormalString on the hot path because
	// norm.Form.IsNormalString's internal flusher closure escapes bp to the heap
	// even when quickSpan succeeds on the first pass.
	return norm.NFC.QuickSpanString(s) == len(s)
}

// CanonicalizeUnicode normalizes the five Unicode equivalence families across
// CJK, Japanese kana, Latin accents, Hangul Jamo, and Kangxi/supplement radicals
// without applying destructive global NFKC (preserving ①, ½, Ⅱ, ², ℃, etc.)
// and without converting Traditional to Simplified or folding Hiragana/Katakana.
// Never apply to NormalizeUnionSeriesPath keys. INVARIANT(§5.15)
//
// The transformation is deterministic, strictly idempotent, and zero-allocation
// for inputs already in canonical form.
func CanonicalizeUnicode(input string) string {
	if passesCanonicalFastPath(input) {
		return input
	}
	if !utf8.ValidString(input) {
		input = strings.ToValidUTF8(input, "\uFFFD")
	}
	// Step A: Halfwidth katakana/punctuation -> fullwidth and safe dakuten/handakuten upgrade.
	stepA := canonicalizeHalfwidthAndKanaMarks(input)
	// Step B: Standard Unicode NFC (NFD kana, Latin accents, Hangul Jamo, canonical compat ideographs).
	stepB := stepA
	if norm.NFC.QuickSpanString(stepB) != len(stepB) && !norm.NFC.IsNormalString(stepB) {
		stepB = norm.NFC.String(stepB)
	}
	// Step C: Kangxi Radicals (U+2F00..U+2FD5) and whitelisted CJK Radicals Supplement -> standard Han.
	return canonicalizeRadicals(stepB)
}

// NeedsUnicodeRepair reports whether CanonicalizeUnicode(input) != input.
// Inputs passing the canonical fast path return false with zero allocations.
// It is guaranteed that NeedsUnicodeRepair(CanonicalizeUnicode(s)) == false.
func NeedsUnicodeRepair(input string) bool {
	if passesCanonicalFastPath(input) {
		return false
	}
	return CanonicalizeUnicode(input) != input
}

func canonicalizeHalfwidthAndKanaMarks(s string) string {
	needsScan := false
	for _, r := range s {
		if (r >= 0xFF61 && r <= 0xFF9F) || r == '\u309B' || r == '\u309C' {
			needsScan = true
			break
		}
	}
	if !needsScan {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	var prevRune rune
	changed := false
	for _, r := range s {
		switch {
		case r == '\uFF9E' || r == '\u309B':
			if canTakeDakuten(prevRune) {
				b.WriteRune('\u3099')
				changed = true
			} else if r == '\uFF9E' {
				b.WriteRune('\u309B')
				changed = true
			} else {
				b.WriteRune(r)
			}
			prevRune = 0
		case r == '\uFF9F' || r == '\u309C':
			if canTakeHandakuten(prevRune) {
				b.WriteRune('\u309A')
				changed = true
			} else if r == '\uFF9F' {
				b.WriteRune('\u309C')
				changed = true
			} else {
				b.WriteRune(r)
			}
			prevRune = 0
		case r >= 0xFF61 && r <= 0xFF9D:
			mapped := halfwidthKatakanaTable[r-0xFF61]
			b.WriteRune(mapped)
			prevRune = mapped
			changed = true
		default:
			b.WriteRune(r)
			prevRune = r
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

func canonicalizeRadicals(s string) string {
	hasRadical := false
	for _, r := range s {
		if foldRadicalRune(r) != r {
			hasRadical = true
			break
		}
	}
	if !hasRadical {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(foldRadicalRune(r))
	}
	return b.String()
}
