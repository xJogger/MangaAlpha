package bangumi

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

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
	phonMagic         = "PHON"
	phonVersion       = 2
	phonVersionV3     = 3
	phonBaseRune      = 0x4E00
	phonRuneCount     = 0x9FFF - 0x4E00 + 1
	phonMaxRawBytes   = 4 << 20
	phonMaxTrieCount  = 65536
	phonMaxTrieKeyLen = 24
	phonMaxTrieRunes  = 8
	phonMaxTrieTokLen = 32
	phonJPFinMaxCode  = 22 // maps 1..22 -> PhonA (16)..PhonONG (37)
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

type jpPhonTrieEntry struct {
	keyRunes []rune
	tokens   []uint8
}

type cjkPhoneticData struct {
	version     uint32
	crc32       uint32
	table       []uint32 // len == phonRuneCount; v2 uint16 zero-extended into low 14 bits
	jpTrie      map[rune][]jpPhonTrieEntry
	jpTrieMaxRL int
}

var (
	cjkPhonOnce       sync.Once
	cjkPhonLoaded     *cjkPhoneticData
	cjkPhonOverrideMu sync.RWMutex
	cjkPhonHasOver    bool
	cjkPhonOverride   *cjkPhoneticData
)

func loadCJKPhoneticFromBytes(rawGZ []byte) (*cjkPhoneticData, error) {
	if len(rawGZ) == 0 {
		return nil, errors.New("phonetic: empty payload")
	}
	gr, err := gzip.NewReader(bytes.NewReader(rawGZ))
	if err != nil {
		return nil, fmt.Errorf("phonetic: gzip open: %w", err)
	}
	defer gr.Close()

	raw, err := io.ReadAll(io.LimitReader(gr, phonMaxRawBytes+1))
	if err != nil {
		return nil, fmt.Errorf("phonetic: gzip read: %w", err)
	}
	if len(raw) > phonMaxRawBytes {
		return nil, fmt.Errorf("phonetic: decompressed payload exceeds %d bytes", phonMaxRawBytes)
	}
	if len(raw) < 20 || string(raw[:4]) != phonMagic {
		return nil, errors.New("phonetic: invalid header")
	}
	payloadLen := len(raw) - 4
	gotCRC := crc32.ChecksumIEEE(raw[:payloadLen])
	wantCRC := binary.LittleEndian.Uint32(raw[payloadLen:])
	if gotCRC != wantCRC {
		return nil, fmt.Errorf("phonetic: crc32 mismatch got=0x%08x want=0x%08x", gotCRC, wantCRC)
	}

	ver := binary.LittleEndian.Uint32(raw[4:8])
	base := binary.LittleEndian.Uint32(raw[8:12])
	cnt := binary.LittleEndian.Uint32(raw[12:16])
	if base != phonBaseRune || cnt != phonRuneCount {
		return nil, fmt.Errorf("phonetic: invalid rune range base=0x%x count=%d", base, cnt)
	}

	switch ver {
	case phonVersion:
		if payloadLen != 16+int(cnt)*2 {
			return nil, fmt.Errorf("phonetic v2: size mismatch got=%d want=%d", payloadLen, 16+int(cnt)*2)
		}
		tbl := make([]uint32, cnt)
		for i := range tbl {
			tbl[i] = uint32(binary.LittleEndian.Uint16(raw[16+i*2 : 18+i*2]))
		}
		return &cjkPhoneticData{
			version: phonVersion,
			crc32:   gotCRC,
			table:   tbl,
		}, nil

	case phonVersionV3:
		if payloadLen < 20+int(cnt)*4 {
			return nil, fmt.Errorf("phonetic v3: payload too short (%d bytes)", payloadLen)
		}
		trieCount := binary.LittleEndian.Uint32(raw[16:20])
		if trieCount > phonMaxTrieCount {
			return nil, fmt.Errorf("phonetic v3: trie_entry_count %d exceeds cap %d", trieCount, phonMaxTrieCount)
		}
		tbl := make([]uint32, cnt)
		off := 20
		for i := range tbl {
			v := binary.LittleEndian.Uint32(raw[off : off+4])
			off += 4
			if mandFin := v & 0x3F; mandFin >= PhonVocabSize {
				return nil, fmt.Errorf("phonetic v3: invalid mandFin %d at rune index %d", mandFin, i)
			}
			if onFin := (v >> 18) & 0x1F; onFin > phonJPFinMaxCode {
				return nil, fmt.Errorf("phonetic v3: invalid jpOnFinCode %d at rune index %d", onFin, i)
			}
			if kunFin := (v >> 27) & 0x1F; kunFin > phonJPFinMaxCode {
				return nil, fmt.Errorf("phonetic v3: invalid jpKunFinCode %d at rune index %d", kunFin, i)
			}
			tbl[i] = v
		}

		var jpTrie map[rune][]jpPhonTrieEntry
		if trieCount > 0 {
			jpTrie = make(map[rune][]jpPhonTrieEntry, min(int(trieCount), 4096))
		}
		maxRL := 0
		insertTrie := func(keyRunes []rune, toks []uint8) {
			if len(keyRunes) == 0 || len(keyRunes) > phonMaxTrieRunes {
				return
			}
			first := keyRunes[0]
			for _, existing := range jpTrie[first] {
				if slices.Equal(existing.keyRunes, keyRunes) {
					return
				}
			}
			jpTrie[first] = append(jpTrie[first], jpPhonTrieEntry{
				keyRunes: keyRunes,
				tokens:   toks,
			})
			if len(keyRunes) > maxRL {
				maxRL = len(keyRunes)
			}
		}

		// Two-pass Trie insertion: Pass 1 inserts all native origRunes keys so a
		// traditional->simplified alias (e.g. 葉->叶) can never hijack a distinct
		// native Japanese entry; Pass 2 fills non-colliding simplified aliases.
		var pendingSimp []jpPhonTrieEntry
		for i := uint32(0); i < trieCount; i++ {
			if off >= payloadLen {
				return nil, fmt.Errorf("phonetic v3: truncated trie entry %d", i)
			}
			keyLen := int(raw[off])
			off++
			if keyLen < 2 || keyLen > phonMaxTrieKeyLen || off+keyLen >= payloadLen {
				return nil, fmt.Errorf("phonetic v3: invalid trie key_len %d at entry %d", keyLen, i)
			}
			keyBytes := raw[off : off+keyLen]
			off += keyLen
			if !utf8.Valid(keyBytes) {
				return nil, fmt.Errorf("phonetic v3: invalid utf8 trie key at entry %d", i)
			}
			tokLen := int(raw[off])
			off++
			if tokLen < 1 || tokLen > phonMaxTrieTokLen || off+tokLen > payloadLen {
				return nil, fmt.Errorf("phonetic v3: invalid trie phon_tok_len %d at entry %d", tokLen, i)
			}
			toks := make([]uint8, tokLen)
			for j := 0; j < tokLen; j++ {
				tok := raw[off+j]
				if tok < 2 || tok >= PhonVocabSize {
					return nil, fmt.Errorf("phonetic v3: invalid trie token %d at entry %d[%d]", tok, i, j)
				}
				toks[j] = tok
			}
			off += tokLen

			kOrig := foldUnicodeConfusables(cjk.CanonicalizeUnicode(strings.TrimSpace(string(keyBytes))))
			origRunes := []rune(kOrig)
			if len(origRunes) == 0 || len(origRunes) > phonMaxTrieRunes {
				return nil, fmt.Errorf("phonetic v3: trie key rune len %d out of range at entry %d", len(origRunes), i)
			}
			insertTrie(origRunes, toks)
			kSimp := ToSimplified(kOrig)
			simpRunes := []rune(kSimp)
			if !slices.Equal(simpRunes, origRunes) {
				pendingSimp = append(pendingSimp, jpPhonTrieEntry{
					keyRunes: simpRunes,
					tokens:   toks,
				})
			}
		}
		if off != payloadLen {
			return nil, fmt.Errorf("phonetic v3: unexpected %d trailing payload bytes", payloadLen-off)
		}
		for _, simp := range pendingSimp {
			insertTrie(simp.keyRunes, simp.tokens)
		}
		for first, bucket := range jpTrie {
			if len(bucket) > 1 {
				sort.SliceStable(bucket, func(i, j int) bool {
					return len(bucket[i].keyRunes) > len(bucket[j].keyRunes)
				})
				jpTrie[first] = bucket
			}
		}
		return &cjkPhoneticData{
			version:     phonVersionV3,
			crc32:       gotCRC,
			table:       tbl,
			jpTrie:      jpTrie,
			jpTrieMaxRL: maxRL,
		}, nil

	default:
		return nil, fmt.Errorf("phonetic: unsupported version %d", ver)
	}
}

func loadCJKPhoneticTable() *cjkPhoneticData {
	cjkPhonOverrideMu.RLock()
	if cjkPhonHasOver {
		d := cjkPhonOverride
		cjkPhonOverrideMu.RUnlock()
		return d
	}
	cjkPhonOverrideMu.RUnlock()

	cjkPhonOnce.Do(func() {
		if len(embeddedCJKPhoneticGZ) == 0 {
			return
		}
		d, err := loadCJKPhoneticFromBytes(embeddedCJKPhoneticGZ)
		if err != nil {
			slog.Warn("phonetic table load failed", "err", err)
			return
		}
		cjkPhonLoaded = d
	})
	return cjkPhonLoaded
}

// SetDefaultCJKPhoneticForTest swaps the loaded CJK phonetic table for unit tests
// and returns a cleanup callback that restores the previous state.
func SetDefaultCJKPhoneticForTest(d *cjkPhoneticData) func() {
	cjkPhonOverrideMu.Lock()
	prevHas := cjkPhonHasOver
	prevVal := cjkPhonOverride
	cjkPhonHasOver = true
	cjkPhonOverride = d
	cjkPhonOverrideMu.Unlock()
	return func() {
		cjkPhonOverrideMu.Lock()
		cjkPhonHasOver = prevHas
		cjkPhonOverride = prevVal
		cjkPhonOverrideMu.Unlock()
	}
}

// SetDefaultCJKPhoneticBytesForTest parses a gzipped PHON v2/v3 payload and swaps
// the active CJK phonetic table for cross-package unit tests.
func SetDefaultCJKPhoneticBytesForTest(rawGZ []byte) (func(), error) {
	d, err := loadCJKPhoneticFromBytes(rawGZ)
	if err != nil {
		return nil, err
	}
	return SetDefaultCJKPhoneticForTest(d), nil
}

func hasCJKPhoneticV3() bool {
	d := loadCJKPhoneticTable()
	return d != nil && d.version >= phonVersionV3 && len(d.table) == phonRuneCount
}

func decodeJPFinCode(code uint32) uint8 {
	if code == 0 || code > phonJPFinMaxCode {
		return 0
	}
	return uint8(PhonA - 1 + code)
}

func lookupCJKPhoneticFromData(d *cjkPhoneticData, r rune) (mandInit, mandFin, cantInit uint8) {
	if d == nil || r < phonBaseRune || r >= phonBaseRune+phonRuneCount || len(d.table) != phonRuneCount {
		return 0, 0, 0
	}
	v := d.table[r-phonBaseRune]
	mandFin = uint8(v & 0x3F)
	mandInit = uint8((v >> 6) & 0x0F)
	cantInit = uint8((v >> 10) & 0x0F)
	return mandInit, mandFin, cantInit
}

func lookupCJKPhonetic(r rune) (mandInit, mandFin, cantInit uint8) {
	return lookupCJKPhoneticFromData(loadCJKPhoneticTable(), r)
}

func lookupCJKPhoneticJPFromData(d *cjkPhoneticData, r rune) (onInit, onFin, kunInit, kunFin uint8) {
	if d == nil || d.version < phonVersionV3 || r < phonBaseRune || r >= phonBaseRune+phonRuneCount || len(d.table) != phonRuneCount {
		return 0, 0, 0, 0
	}
	v := d.table[r-phonBaseRune]
	onInit = uint8((v >> 14) & 0x0F)
	onFin = decodeJPFinCode((v >> 18) & 0x1F)
	kunInit = uint8((v >> 23) & 0x0F)
	kunFin = decodeJPFinCode((v >> 27) & 0x1F)
	return onInit, onFin, kunInit, kunFin
}

func matchJPPhonTrie(d *cjkPhoneticData, runes []rune) ([]uint8, int) {
	if d == nil || len(d.jpTrie) == 0 || len(runes) == 0 {
		return nil, 0
	}
	entries := d.jpTrie[runes[0]]
	if len(entries) == 0 {
		return nil, 0
	}
	for _, ent := range entries {
		kLen := len(ent.keyRunes)
		if kLen > len(runes) {
			continue
		}
		matched := true
		for j := 1; j < kLen; j++ {
			if runes[j] != ent.keyRunes[j] {
				matched = false
				break
			}
		}
		if matched {
			return ent.tokens, kLen
		}
	}
	return nil, 0
}

func detectPhoneticScripts(s string) (hasHan, hasKana, hasLatin bool) {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			hasHan = true
		} else if isHiragana(r) || isKatakana(r) {
			hasKana = true
		} else if isLatinLetter(r) {
			hasLatin = true
		}
		if hasHan && hasKana && hasLatin {
			break
		}
	}
	return hasHan, hasKana, hasLatin
}

func hasHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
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

// EncodePhoneticTokensJP converts a title surface into a bounded 48-token coarse
// phonetic ID sequence (0..47) using PHON v3 Japanese readings: greedy longest-match
// multi-char Kun/Gikun dictionary entries first, then per-rune Japanese On'yomi or
// Kun'yomi for Kanji (falling back gracefully to the alternate JP reading or Mandarin),
// alongside the shared Kana, Latin, and digit encoders.
func EncodePhoneticTokensJP(raw string, maxLen int, preferKun bool) []uint8 {
	raw = cjk.CanonicalizeUnicode(raw)
	if maxLen <= 0 {
		maxLen = 64
	}
	orig := foldUnicodeConfusables(strings.TrimSpace(raw))
	if orig == "" {
		return nil
	}
	origRunes := []rune(orig)
	simpRunes := []rune(ToSimplified(orig))
	hasAlignedSimp := len(simpRunes) == len(origRunes)
	d := loadCJKPhoneticTable()

	out := make([]uint8, 0, min(maxLen, len(origRunes)*2))
	appendTok := func(tok uint8) {
		if tok > 0 && tok < PhonVocabSize && len(out) < maxLen {
			out = append(out, tok)
		}
	}

	for i := 0; i < len(origRunes) && len(out) < maxLen; {
		// 0. Greedy longest-match JP Kun/Gikun multi-char Trie (zero allocations on miss).
		if d != nil && len(d.jpTrie) > 0 {
			toks, consumed := matchJPPhonTrie(d, origRunes[i:])
			if hasAlignedSimp {
				if sToks, sConsumed := matchJPPhonTrie(d, simpRunes[i:]); sConsumed > consumed {
					toks, consumed = sToks, sConsumed
				}
			}
			if consumed > 0 {
				for _, tok := range toks {
					appendTok(tok)
				}
				i += consumed
				continue
			}
		}

		r := origRunes[i]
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
			if i+1 < len(origRunes) {
				nh := foldKatakanaToHiragana(origRunes[i+1])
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
		// 3. CJK Unified Ideographs -> JP On/Kun reading (original rune first, then simplified fallback)
		if unicode.Is(unicode.Han, r) {
			onI, onF, kunI, kunF := lookupCJKPhoneticJPFromData(d, r)
			if onI == 0 && onF == 0 && kunI == 0 && kunF == 0 && hasAlignedSimp && simpRunes[i] != r {
				onI, onF, kunI, kunF = lookupCJKPhoneticJPFromData(d, simpRunes[i])
			}
			var initTok, finTok uint8
			if preferKun {
				if kunI > 0 || kunF > 0 {
					initTok, finTok = kunI, kunF
				} else if onI > 0 || onF > 0 {
					initTok, finTok = onI, onF
				}
			} else {
				if onI > 0 || onF > 0 {
					initTok, finTok = onI, onF
				} else if kunI > 0 || kunF > 0 {
					initTok, finTok = kunI, kunF
				}
			}
			if initTok == 0 && finTok == 0 {
				sr := r
				if hasAlignedSimp {
					sr = simpRunes[i]
				}
				mi, mf, _ := lookupCJKPhoneticFromData(d, sr)
				if mi == 0 && mf == 0 && sr != r {
					mi, mf, _ = lookupCJKPhoneticFromData(d, r)
				}
				initTok, finTok = mi, mf
			}
			if initTok > 0 {
				appendTok(initTok)
			}
			if finTok > 0 {
				appendTok(finTok)
			}
			i++
			continue
		}
		// 4. English / Latin ASCII letter run
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			j := i
			for j < len(origRunes) && ((origRunes[j] >= 'A' && origRunes[j] <= 'Z') || (origRunes[j] >= 'a' && origRunes[j] <= 'z')) {
				j++
			}
			word := strings.ToLower(string(origRunes[i:j]))
			encodeLatinWordPhonetics(word, appendTok)
			i = j
			continue
		}
		i++
	}
	return out
}

func phoneticTokensToSkeleton(toks []uint8) []string {
	if len(toks) == 0 {
		return nil
	}
	out := make([]string, 0, len(toks))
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

// PhoneticSkeletonTokens converts a title into coarse syllable skeleton tokens
// (e.g. "キタキタ" -> ["ki", "ta", "ki", "ta"]; "吉他吉他" -> primary ["ji", "ta", "ji", "ta"]
// and Cantonese transliteration ["ki", "ta", "ki", "ta"]) for Tier 2E bgm_phonetic_fts.
// Trailing Japanese epenthetic u/o on consonant clusters (e.g. "ス"/"ト" in "パラダイス・ロスト")
// are normalized consistently so Katakana and Latin/Chinese skeletons align reliably.
func PhoneticSkeletonTokens(raw string, useCantoneseAlt bool) []string {
	raw = cjk.CanonicalizeUnicode(raw)
	return phoneticTokensToSkeleton(EncodePhoneticTokens(raw, 64, useCantoneseAlt))
}

// PhoneticSkeletonTokensJP converts a title into coarse syllable skeleton tokens
// using PHON v3 Japanese Kun/Gikun dictionary + On/Kun readings.
func PhoneticSkeletonTokensJP(raw string, preferKun bool) []string {
	raw = cjk.CanonicalizeUnicode(raw)
	return phoneticTokensToSkeleton(EncodePhoneticTokensJP(raw, 64, preferKun))
}

// PhoneticSyllableCount returns the coarse syllable count of raw.
// Tier 2E bgm_phonetic_fts ONLY triggers when PhoneticSyllableCount >= 4 (3A rule)
// to prevent short 1-3 syllable homophone collisions.
func PhoneticSyllableCount(raw string) int {
	if n := len(PhoneticSkeletonTokens(raw, false)); n > 0 {
		return n
	}
	if hasCJKPhoneticV3() && hasHanRune(raw) {
		return max(len(PhoneticSkeletonTokensJP(raw, false)), len(PhoneticSkeletonTokensJP(raw, true)))
	}
	return 0
}

func phoneticBigramsFromSkeleton(syls []string) []string {
	if len(syls) < 4 {
		return nil
	}
	out := make([]string, 0, len(syls)-1)
	for i := 0; i+1 < len(syls); i++ {
		out = append(out, syls[i]+"q"+syls[i+1])
	}
	return out
}

// PhoneticBigramTokens builds collision-free ordered adjacent syllable bigrams
// joined with 'q' (never emitted by phonTokenNames, single unicode61 FTS5 token)
// for >=4-syllable titles (3A rule). Example: ["ki","ta","ki","ta"] -> ["kiqta","taqki","kiqta"]. INVARIANT(§5.10)
func PhoneticBigramTokens(raw string, useCantoneseAlt bool) []string {
	return phoneticBigramsFromSkeleton(PhoneticSkeletonTokens(raw, useCantoneseAlt))
}

// PhoneticBigramTokensJP builds collision-free ordered adjacent syllable bigrams
// from PHON v3 Japanese On/Kun readings for >=4-syllable titles.
func PhoneticBigramTokensJP(raw string, preferKun bool) []string {
	return phoneticBigramsFromSkeleton(PhoneticSkeletonTokensJP(raw, preferKun))
}

// BuildPhoneticFTSIndexStrings builds deduplicated FTS5 syllable-bigram strings
// for a >=4-syllable title (Mandarin/primary, Cantonese alternate, and PHON v3
// Japanese On/Kun readings when distinct).
func BuildPhoneticFTSIndexStrings(raw string) []string {
	var out []string
	if pBi := PhoneticBigramTokens(raw, false); len(pBi) >= 3 {
		out = appendUniqueText(out, strings.Join(dedupeStringsPreserveOrder(pBi), " "))
	}
	if cBi := PhoneticBigramTokens(raw, true); len(cBi) >= 3 {
		out = appendUniqueText(out, strings.Join(dedupeStringsPreserveOrder(cBi), " "))
	}
	if hasCJKPhoneticV3() && hasHanRune(raw) {
		if jpOnBi := PhoneticBigramTokensJP(raw, false); len(jpOnBi) >= 3 {
			out = appendUniqueText(out, strings.Join(dedupeStringsPreserveOrder(jpOnBi), " "))
		}
		if jpKunBi := PhoneticBigramTokensJP(raw, true); len(jpKunBi) >= 3 {
			out = appendUniqueText(out, strings.Join(dedupeStringsPreserveOrder(jpKunBi), " "))
		}
	}
	return out
}

// PhoneticSkeletonF1 computes the maximum coarse syllable multiset F1 between
// two title strings across Mandarin, Cantonese, and (when PHON v3 is active on
// cross-script, kokuji/Mandarin-empty, or Kana-bearing Han surfaces) Japanese
// On'yomi & Kun'yomi readings.
func PhoneticSkeletonF1(a, b string) float64 {
	qa0 := PhoneticSkeletonTokens(a, false)
	qb0 := PhoneticSkeletonTokens(b, false)
	v3 := hasCJKPhoneticV3()
	if len(qa0) == 0 && (!v3 || !hasHanRune(a)) {
		return 0
	}
	if len(qb0) == 0 && (!v3 || !hasHanRune(b)) {
		return 0
	}

	best := 0.0
	computedBase := false
	if len(qa0) > 0 && len(qb0) > 0 {
		best = stringSliceMultisetF1(qa0, qb0)
		computedBase = true
		if best >= 0.999 {
			return best
		}
	}

	var qaList [4][]string
	nA := 0
	appendUniqueQA := func(s []string) {
		if len(s) == 0 || nA >= len(qaList) {
			return
		}
		for i := 0; i < nA; i++ {
			if equalStringSlices(qaList[i], s) {
				return
			}
		}
		qaList[nA] = s
		nA++
	}
	appendUniqueQA(qa0)

	var qbList [4][]string
	nB := 0
	appendUniqueQB := func(s []string) {
		if len(s) == 0 || nB >= len(qbList) {
			return
		}
		for i := 0; i < nB; i++ {
			if equalStringSlices(qbList[i], s) {
				return
			}
		}
		qbList[nB] = s
		nB++
	}
	appendUniqueQB(qb0)

	appendUniqueQA(PhoneticSkeletonTokens(a, true))
	appendUniqueQB(PhoneticSkeletonTokens(b, true))

	if v3 {
		aHan, aKana, aLatin := detectPhoneticScripts(a)
		bHan, bKana, bLatin := detectPhoneticScripts(b)
		if aHan && (len(qa0) == 0 || bKana || bLatin || aKana) {
			appendUniqueQA(PhoneticSkeletonTokensJP(a, false))
			appendUniqueQA(PhoneticSkeletonTokensJP(a, true))
		}
		if bHan && (len(qb0) == 0 || aKana || aLatin || bKana) {
			appendUniqueQB(PhoneticSkeletonTokensJP(b, false))
			appendUniqueQB(PhoneticSkeletonTokensJP(b, true))
		}
	}

	if nA == 0 || nB == 0 {
		return 0
	}
	for i := 0; i < nA; i++ {
		for j := 0; j < nB; j++ {
			if computedBase && i == 0 && j == 0 {
				continue
			}
			if f := stringSliceMultisetF1(qaList[i], qbList[j]); f > best {
				best = f
				if best >= 0.999 {
					return best
				}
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
