package bangumi

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"hash/crc32"
	"io"
	"log/slog"
	"strings"
	"sync"
	"unicode"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

//go:embed assets/cjk_phonetic_v2.bin.gz
var embeddedCJKPhoneticGZ []byte

// 48-token Unified Coarse Phonetic Alphabet shared identically across Go
// (Tier 2E bgm_phonetic_fts + MASM-CE v2 Stream 2) and Python training.
const (
	PhonVocabSize = 48

	PhonPAD = 0
	PhonUNK = 1

	// Coarse consonants / initials (2..15)
	PhonK  = 2  // k, g (and Cantonese velar initials)
	PhonT  = 3  // t, d
	PhonP  = 4  // p, b
	PhonS  = 5  // s, sh, zh, ch, c, x
	PhonJ  = 6  // j, q, palatal ch/dj
	PhonH  = 7  // h
	PhonM  = 8  // m
	PhonN  = 9  // n, Japanese ん
	PhonR  = 10 // r, l (merged for cross-lingual Japanese/English/Chinese alignment)
	PhonW  = 11 // w
	PhonY  = 12 // y
	PhonF  = 13 // f, v
	PhonZ  = 14 // z, dz, ts
	PhonNG = 15 // ng coda

	// Coarse vowels & diphthongs / finals (16..37)
	PhonA   = 16
	PhonI   = 17
	PhonU   = 18
	PhonE   = 19
	PhonO   = 20
	PhonAI  = 21
	PhonEI  = 22
	PhonAO  = 23
	PhonOU  = 24
	PhonAN  = 25
	PhonEN  = 26
	PhonANG = 27
	PhonENG = 28
	PhonIA  = 29
	PhonIE  = 30
	PhonIU  = 31
	PhonUA  = 32
	PhonUO  = 33
	PhonUI  = 34
	PhonIAN = 35
	PhonUAN = 36
	PhonONG = 37

	// Digits '0'..'9' occupy 38..47
	PhonDigit0 = 38
)

const (
	phonMagic     = "PHON"
	phonVersion   = 2
	phonBaseRune  = 0x4E00
	phonRuneCount = 0x9FFF - 0x4E00 + 1
)

var phonTokenNames = [PhonVocabSize]string{
	"", "",
	"k", "t", "p", "s", "j", "h", "m", "n", "r", "w", "y", "f", "z", "ng",
	"a", "i", "u", "e", "o", "ai", "ei", "ao", "ou", "an", "en", "ang", "eng",
	"ia", "ie", "iu", "ua", "uo", "ui", "ian", "uan", "ong",
	"0", "1", "2", "3", "4", "5", "6", "7", "8", "9",
}

// phonVowelCoarse maps fine Chinese/diphthong finals to coarse 5-vowel buckets
// for cross-lingual FTS5 skeleton indexing so Katakana ("キタ") and Mandarin/Cantonese
// ("吉他") or ("パラダイス" vs "Paradise") share high-precision syllable tokens.
var phonFineToSkeletonVowel = [PhonVocabSize]string{
	PhonA: "a", PhonI: "i", PhonU: "u", PhonE: "e", PhonO: "o",
	PhonAI: "a", PhonEI: "e", PhonAO: "a", PhonOU: "o",
	PhonAN: "a", PhonEN: "e", PhonANG: "a", PhonENG: "e",
	PhonIA: "a", PhonIE: "e", PhonIU: "u",
	PhonUA: "a", PhonUO: "o", PhonUI: "i",
	PhonIAN: "a", PhonUAN: "a", PhonONG: "o",
}

var (
	cjkPhonOnce  sync.Once
	cjkPhonTable []uint16 // len == phonRuneCount when loaded
)

func loadCJKPhoneticTable() []uint16 {
	cjkPhonOnce.Do(func() {
		if len(embeddedCJKPhoneticGZ) == 0 {
			return
		}
		gr, err := gzip.NewReader(bytes.NewReader(embeddedCJKPhoneticGZ))
		if err != nil {
			slog.Warn("phonetic table gzip open failed", "err", err)
			return
		}
		defer gr.Close()
		raw, err := io.ReadAll(io.LimitReader(gr, 2<<20))
		if err != nil || len(raw) < 20 || string(raw[:4]) != phonMagic {
			slog.Warn("phonetic table invalid header")
			return
		}
		payloadLen := len(raw) - 4
		if crc32.ChecksumIEEE(raw[:payloadLen]) != binary.LittleEndian.Uint32(raw[payloadLen:]) {
			slog.Warn("phonetic table crc32 mismatch")
			return
		}
		ver := binary.LittleEndian.Uint32(raw[4:8])
		base := binary.LittleEndian.Uint32(raw[8:12])
		cnt := binary.LittleEndian.Uint32(raw[12:16])
		if ver != phonVersion || base != phonBaseRune || cnt != phonRuneCount || payloadLen != 16+int(cnt)*2 {
			slog.Warn("phonetic table metadata mismatch")
			return
		}
		tbl := make([]uint16, cnt)
		for i := range tbl {
			tbl[i] = binary.LittleEndian.Uint16(raw[16+i*2 : 18+i*2])
		}
		cjkPhonTable = tbl
	})
	return cjkPhonTable
}

func lookupCJKPhonetic(r rune) (mandInit, mandFin, cantInit uint8) {
	if r < phonBaseRune || r >= phonBaseRune+phonRuneCount {
		return 0, 0, 0
	}
	tbl := loadCJKPhoneticTable()
	if len(tbl) == 0 {
		return 0, 0, 0
	}
	v := tbl[r-phonBaseRune]
	mandFin = uint8(v & 0x3F)
	mandInit = uint8((v >> 6) & 0x0F)
	cantInit = uint8((v >> 10) & 0x0F)
	return mandInit, mandFin, cantInit
}

type kanaPhon struct {
	init uint8
	fin  uint8
}

// Hiragana table (Katakana U+30A1..U+30F6 is shifted by -0x60 before lookup).
// Voiced/unvoiced pairs (k/g->K, t/d->T, p/b->P, s/z->S, r->R) fold identically
// into the 48-token alphabet for cross-lingual transliteration alignment.
var hiraganaPhonMap = map[rune]kanaPhon{
	'あ': {0, PhonA}, 'い': {0, PhonI}, 'う': {0, PhonU}, 'え': {0, PhonE}, 'お': {0, PhonO},
	'ぁ': {0, PhonA}, 'ぃ': {0, PhonI}, 'ぅ': {0, PhonU}, 'ぇ': {0, PhonE}, 'ぉ': {0, PhonO},
	'か': {PhonK, PhonA}, 'き': {PhonK, PhonI}, 'く': {PhonK, PhonU}, 'け': {PhonK, PhonE}, 'こ': {PhonK, PhonO},
	'が': {PhonK, PhonA}, 'ぎ': {PhonK, PhonI}, 'ぐ': {PhonK, PhonU}, 'げ': {PhonK, PhonE}, 'ご': {PhonK, PhonO},
	'さ': {PhonS, PhonA}, 'し': {PhonS, PhonI}, 'す': {PhonS, PhonU}, 'せ': {PhonS, PhonE}, 'そ': {PhonS, PhonO},
	'ざ': {PhonZ, PhonA}, 'じ': {PhonJ, PhonI}, 'ず': {PhonZ, PhonU}, 'ぜ': {PhonZ, PhonE}, 'ぞ': {PhonZ, PhonO},
	'た': {PhonT, PhonA}, 'ち': {PhonJ, PhonI}, 'つ': {PhonZ, PhonU}, 'て': {PhonT, PhonE}, 'と': {PhonT, PhonO},
	'だ': {PhonT, PhonA}, 'ぢ': {PhonJ, PhonI}, 'づ': {PhonZ, PhonU}, 'で': {PhonT, PhonE}, 'ど': {PhonT, PhonO},
	'な': {PhonN, PhonA}, 'に': {PhonN, PhonI}, 'ぬ': {PhonN, PhonU}, 'ね': {PhonN, PhonE}, 'の': {PhonN, PhonO},
	'は': {PhonH, PhonA}, 'ひ': {PhonH, PhonI}, 'ふ': {PhonF, PhonU}, 'へ': {PhonH, PhonE}, 'ほ': {PhonH, PhonO},
	'ば': {PhonP, PhonA}, 'び': {PhonP, PhonI}, 'ぶ': {PhonP, PhonU}, 'べ': {PhonP, PhonE}, 'ぼ': {PhonP, PhonO},
	'ぱ': {PhonP, PhonA}, 'ぴ': {PhonP, PhonI}, 'ぷ': {PhonP, PhonU}, 'ぺ': {PhonP, PhonE}, 'ぽ': {PhonP, PhonO},
	'ま': {PhonM, PhonA}, 'み': {PhonM, PhonI}, 'む': {PhonM, PhonU}, 'め': {PhonM, PhonE}, 'も': {PhonM, PhonO},
	'や': {PhonY, PhonA}, 'ゆ': {PhonY, PhonU}, 'よ': {PhonY, PhonO},
	'ゃ': {PhonY, PhonA}, 'ゅ': {PhonY, PhonU}, 'ょ': {PhonY, PhonO},
	'ら': {PhonR, PhonA}, 'り': {PhonR, PhonI}, 'る': {PhonR, PhonU}, 'れ': {PhonR, PhonE}, 'ろ': {PhonR, PhonO},
	'わ': {PhonW, PhonA}, 'ゐ': {PhonW, PhonI}, 'ゑ': {PhonW, PhonE}, 'を': {PhonW, PhonO},
	'ん': {PhonN, 0},
	'ゔ': {PhonF, PhonU},
}

func foldKatakanaToHiragana(r rune) rune {
	if r >= 0x30A1 && r <= 0x30F6 {
		return r - 0x60
	}
	return r
}

// EncodePhoneticTokens converts a title surface (Chinese, Japanese Hiragana/Katakana,
// or English/Latin) into a bounded 48-token coarse phonetic ID sequence (0..47)
// for MASM-CE v2 Stream 2. Set useCantoneseAlt=true to emit Cantonese velar/labial
// initials where available for HK/TW transliteration alignment.
func EncodePhoneticTokens(raw string, maxLen int, useCantoneseAlt bool) []uint8 {
	raw = cjk.CanonicalizeUnicode(raw)
	if maxLen <= 0 {
		maxLen = 64
	}
	s := foldUnicodeConfusables(ToSimplified(strings.TrimSpace(raw)))
	if s == "" {
		return nil
	}
	runes := []rune(s)
	out := make([]uint8, 0, min(maxLen, len(runes)*2))
	appendTok := func(tok uint8) {
		if tok > 0 && tok < PhonVocabSize && len(out) < maxLen {
			out = append(out, tok)
		}
	}

	for i := 0; i < len(runes) && len(out) < maxLen; {
		r := runes[i]
		// 1. Digits
		if r >= '0' && r <= '9' {
			appendTok(uint8(PhonDigit0 + int(r-'0')))
			i++
			continue
		}
		// 2. Japanese Kana (Hiragana / Katakana)
		hr := foldKatakanaToHiragana(r)
		if r == 'っ' || r == 'ッ' || r == 'ー' {
			i++
			continue
		}
		if kp, ok := hiraganaPhonMap[hr]; ok {
			// Check palatalized yoon digram (e.g. キャ/シュ/チョ -> keep consonant + yoon vowel)
			if i+1 < len(runes) {
				nh := foldKatakanaToHiragana(runes[i+1])
				if nh == 'ゃ' || nh == 'ゅ' || nh == 'ょ' {
					if kp.init > 0 {
						appendTok(kp.init)
					}
					switch nh {
					case 'ゃ':
						appendTok(PhonIA)
					case 'ゅ':
						appendTok(PhonIU)
					case 'ょ':
						appendTok(PhonO)
					}
					i += 2
					continue
				}
			}
			if kp.init > 0 {
				appendTok(kp.init)
			}
			if kp.fin > 0 {
				appendTok(kp.fin)
			}
			i++
			continue
		}
		// 3. CJK Unified Ideographs
		if unicode.Is(unicode.Han, r) {
			mi, mf, ci := lookupCJKPhonetic(r)
			initTok := mi
			if useCantoneseAlt && ci > 0 {
				initTok = ci
			}
			if initTok > 0 {
				appendTok(initTok)
			}
			if mf > 0 {
				appendTok(mf)
			}
			i++
			continue
		}
		// 4. English / Latin ASCII letter run -> coarse consonant/vowel skeleton
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			j := i
			for j < len(runes) && ((runes[j] >= 'A' && runes[j] <= 'Z') || (runes[j] >= 'a' && runes[j] <= 'z')) {
				j++
			}
			word := strings.ToLower(string(runes[i:j]))
			encodeLatinWordPhonetics(word, appendTok)
			i = j
			continue
		}
		i++
	}
	return out
}

func encodeLatinWordPhonetics(word string, emit func(uint8)) {
	n := len(word)
	for i := 0; i < n; {
		// Digraph consonants
		if i+1 < n {
			bi := word[i : i+2]
			switch bi {
			case "sh", "ch", "zh":
				emit(PhonS)
				i += 2
				continue
			case "th":
				emit(PhonT)
				i += 2
				continue
			case "ph":
				emit(PhonF)
				i += 2
				continue
			case "ng":
				emit(PhonNG)
				i += 2
				continue
			case "ts", "dz":
				emit(PhonZ)
				i += 2
				continue
			case "qu":
				emit(PhonK)
				emit(PhonW)
				i += 2
				continue
			case "ai", "ae":
				emit(PhonAI)
				i += 2
				continue
			case "ei", "ey":
				emit(PhonEI)
				i += 2
				continue
			case "ao", "au", "aw":
				emit(PhonAO)
				i += 2
				continue
			case "ou", "ow":
				emit(PhonOU)
				i += 2
				continue
			case "oo":
				emit(PhonU)
				i += 2
				continue
			case "ee", "ea":
				emit(PhonI)
				i += 2
				continue
			}
		}
		// Skip duplicate consecutive consonants (e.g. "tt", "ll", "ss")
		ch := word[i]
		if i+1 < n && word[i+1] == ch && ch != 'a' && ch != 'e' && ch != 'i' && ch != 'o' && ch != 'u' {
			i++
			continue
		}
		switch ch {
		case 'k', 'g', 'c', 'q':
			emit(PhonK)
		case 't', 'd':
			emit(PhonT)
		case 'p', 'b':
			emit(PhonP)
		case 's', 'x':
			emit(PhonS)
		case 'z':
			emit(PhonZ)
		case 'j':
			emit(PhonJ)
		case 'h':
			emit(PhonH)
		case 'f', 'v':
			emit(PhonF)
		case 'm':
			emit(PhonM)
		case 'n':
			emit(PhonN)
		case 'r', 'l':
			emit(PhonR)
		case 'w':
			emit(PhonW)
		case 'y':
			if i == 0 {
				emit(PhonY)
			} else {
				emit(PhonI)
			}
		case 'a':
			emit(PhonA)
		case 'i':
			emit(PhonI)
		case 'u':
			emit(PhonU)
		case 'e':
			// Drop silent trailing 'e' on >=4-letter English words (e.g. "paradise")
			if i == n-1 && n >= 4 {
				i++
				continue
			}
			emit(PhonE)
		case 'o':
			emit(PhonO)
		}
		i++
	}
}

// PhoneticSkeletonTokens converts a title into coarse syllable skeleton tokens
// (e.g. "キタキタ" -> ["ki", "ta", "ki", "ta"]; "吉他吉他" -> primary ["ji", "ta", "ji", "ta"]
// and Cantonese transliteration ["ki", "ta", "ki", "ta"]) for Tier 2E bgm_phonetic_fts.
// Trailing Japanese epenthetic u/o on consonant clusters (e.g. "ス"/"ト" in "パラダイス・ロスト")
// are normalized consistently so Katakana and Latin/Chinese skeletons align reliably.
func PhoneticSkeletonTokens(raw string, useCantoneseAlt bool) []string {
	raw = cjk.CanonicalizeUnicode(raw)
	toks := EncodePhoneticTokens(raw, 64, useCantoneseAlt)
	if len(toks) == 0 {
		return nil
	}
	var out []string
	for i := 0; i < len(toks); {
		t := toks[i]
		if t >= PhonDigit0 {
			out = append(out, phonTokenNames[t])
			i++
			continue
		}
		if t >= PhonK && t <= PhonNG {
			cName := phonTokenNames[t]
			if i+1 < len(toks) && toks[i+1] >= PhonA && toks[i+1] <= PhonONG {
				vName := phonFineToSkeletonVowel[toks[i+1]]
				out = append(out, cName+vName)
				i += 2
				continue
			}
			out = append(out, cName)
			i++
			continue
		}
		if t >= PhonA && t <= PhonONG {
			if vName := phonFineToSkeletonVowel[t]; vName != "" {
				out = append(out, vName)
			}
		}
		i++
	}
	return out
}

// PhoneticSyllableCount returns the coarse syllable count of raw.
// Tier 2E bgm_phonetic_fts ONLY triggers when PhoneticSyllableCount >= 4 (3A rule)
// to prevent short 1-3 syllable homophone collisions.
func PhoneticSyllableCount(raw string) int {
	return len(PhoneticSkeletonTokens(raw, false))
}

// PhoneticBigramTokens builds collision-free ordered adjacent syllable bigrams
// joined with 'q' (never emitted by phonTokenNames, single unicode61 FTS5 token)
// for >=4-syllable titles (3A rule). Example: ["ki","ta","ki","ta"] -> ["kiqta","taqki","kiqta"]. INVARIANT(§5.10)
func PhoneticBigramTokens(raw string, useCantoneseAlt bool) []string {
	syls := PhoneticSkeletonTokens(raw, useCantoneseAlt)
	if len(syls) < 4 {
		return nil
	}
	out := make([]string, 0, len(syls)-1)
	for i := 0; i+1 < len(syls); i++ {
		out = append(out, syls[i]+"q"+syls[i+1])
	}
	return out
}

// BuildPhoneticFTSIndexStrings builds deduplicated FTS5 syllable-bigram strings
// for a >=4-syllable title (Mandarin/primary + Cantonese alternate when distinct).
func BuildPhoneticFTSIndexStrings(raw string) []string {
	pBi := PhoneticBigramTokens(raw, false)
	if len(pBi) < 3 {
		return nil
	}
	var out []string
	out = appendUniqueText(out, strings.Join(dedupeStringsPreserveOrder(pBi), " "))

	cBi := PhoneticBigramTokens(raw, true)
	if len(cBi) >= 3 {
		out = appendUniqueText(out, strings.Join(dedupeStringsPreserveOrder(cBi), " "))
	}
	return out
}

// PhoneticSkeletonF1 computes the maximum coarse syllable multiset F1 between
// two title strings across Mandarin/primary and Cantonese alternate readings.
func PhoneticSkeletonF1(a, b string) float64 {
	qa0 := PhoneticSkeletonTokens(a, false)
	if len(qa0) == 0 {
		return 0
	}
	qb0 := PhoneticSkeletonTokens(b, false)
	if len(qb0) == 0 {
		return 0
	}
	best := stringSliceMultisetF1(qa0, qb0)
	if best >= 0.999 {
		return best
	}
	qa1 := PhoneticSkeletonTokens(a, true)
	if !equalStringSlices(qa0, qa1) {
		if f := stringSliceMultisetF1(qa1, qb0); f > best {
			best = f
		}
	}
	qb1 := PhoneticSkeletonTokens(b, true)
	if !equalStringSlices(qb0, qb1) {
		if f := stringSliceMultisetF1(qa0, qb1); f > best {
			best = f
		}
		if !equalStringSlices(qa0, qa1) {
			if f := stringSliceMultisetF1(qa1, qb1); f > best {
				best = f
			}
		}
	}
	return best
}

func stringSliceMultisetF1(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	ca := make(map[string]int, len(a))
	for _, s := range a {
		ca[s]++
	}
	cb := make(map[string]int, len(b))
	for _, s := range b {
		cb[s]++
	}
	inter := 0
	for k, va := range ca {
		if vb := cb[k]; vb > 0 {
			inter += min(va, vb)
		}
	}
	if inter == 0 {
		return 0
	}
	return float64(2*inter) / float64(len(a)+len(b))
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
