package extmeta

// INVARIANT(§5.14)

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
)

const maxTagDictBytes int64 = 64 << 20 // 64 MiB uncompressed limit

// TagDisplayMode controls how translated tags are formatted.
type TagDisplayMode string

const (
	// ModeZH outputs only the Chinese translation, falling back to the raw tag when missing.
	ModeZH TagDisplayMode = "zh"
	// ModeBilingual outputs "中文 (raw)" when a translation exists, or the raw tag otherwise.
	ModeBilingual TagDisplayMode = "bilingual"
	// ModeRaw always outputs the trimmed raw tag unmodified.
	ModeRaw TagDisplayMode = "raw"
)

type rawTagDictionaryFile struct {
	Data []struct {
		Namespace string `json:"namespace"`
		Data      map[string]struct {
			Name string `json:"name"`
		} `json:"data"`
	} `json:"data"`
}

// TagDictionary provides concurrency-safe read-only Chinese tag translation lookups
// for tag_translation_text_v1 dictionaries (db.text.json / db.text.json.gz).
type TagDictionary struct {
	byNS  map[string]map[string]string
	byRaw map[string]string
	count int
}

// ParseTagDictionary reads a tag_translation_text_v1 JSON or gzip-compressed JSON stream
// and constructs an immutable, thread-safe TagDictionary.
func ParseTagDictionary(r io.Reader) (*TagDictionary, error) {
	if r == nil {
		return nil, errors.New("tag dictionary reader must not be nil")
	}
	br := bufio.NewReaderSize(r, 64<<10)
	magic, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("peek tag dictionary stream: %w", err)
	}

	var src io.Reader = br
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gErr := gzip.NewReader(br)
		if gErr != nil {
			return nil, fmt.Errorf("open gzip tag dictionary: %w", gErr)
		}
		defer gz.Close()
		src = gz
	}

	payload, err := io.ReadAll(io.LimitReader(src, maxTagDictBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read tag dictionary: %w", err)
	}
	if int64(len(payload)) > maxTagDictBytes {
		return nil, fmt.Errorf("tag dictionary exceeds %d bytes limit", maxTagDictBytes)
	}
	if len(payload) == 0 {
		return nil, errors.New("empty tag dictionary payload")
	}

	var raw rawTagDictionaryFile
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("decode tag dictionary JSON: %w", err)
	}

	byNS := make(map[string]map[string]string, len(raw.Data))
	byRaw := make(map[string]string)
	count := 0

	for _, nsBlock := range raw.Data {
		ns := strings.ToLower(strings.TrimSpace(nsBlock.Namespace))
		if len(nsBlock.Data) == 0 {
			continue
		}
		nsMap, ok := byNS[ns]
		if !ok {
			nsMap = make(map[string]string, len(nsBlock.Data))
			byNS[ns] = nsMap
		}
		for rawTag, entry := range nsBlock.Data {
			key := strings.ToLower(strings.TrimSpace(rawTag))
			zh := strings.TrimSpace(entry.Name)
			if key == "" || zh == "" {
				continue
			}
			if _, exists := nsMap[key]; !exists {
				count++
			}
			nsMap[key] = zh
			if ns != "rows" {
				if _, exists := byRaw[key]; !exists {
					byRaw[key] = zh
				}
			}
		}
	}

	return &TagDictionary{
		byNS:  byNS,
		byRaw: byRaw,
		count: count,
	}, nil
}

// LoadTagDictionaryFile opens and parses a local db.text.json or db.text.json.gz file.
func LoadTagDictionaryFile(path string) (*TagDictionary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseTagDictionary(f)
}

// Len returns the number of translated tag entries loaded in the dictionary.
func (d *TagDictionary) Len() int {
	if d == nil {
		return 0
	}
	return d.count
}

// Lookup looks up the Chinese translation of a tag (supports both "namespace:tag" and "tag").
func (d *TagDictionary) Lookup(rawTag string) (string, bool) {
	if d == nil {
		return "", false
	}
	trimmed := strings.TrimSpace(rawTag)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	if idx := strings.IndexByte(lower, ':'); idx > 0 {
		ns := strings.TrimSpace(lower[:idx])
		name := strings.TrimSpace(lower[idx+1:])
		if nsMap, ok := d.byNS[ns]; ok {
			if zh, found := nsMap[name]; found {
				return zh, true
			}
		}
		return "", false
	}
	if zh, ok := d.byRaw[lower]; ok {
		return zh, true
	}
	return "", false
}

// Translate formats a single tag according to mode (ModeZH, ModeBilingual, ModeRaw).
func (d *TagDictionary) Translate(rawTag string, mode TagDisplayMode) string {
	trimmed := strings.TrimSpace(rawTag)
	if trimmed == "" {
		return ""
	}
	switch mode {
	case ModeRaw:
		return trimmed
	case ModeZH:
		if zh, ok := d.Lookup(trimmed); ok && zh != "" {
			return zh
		}
		return trimmed
	case ModeBilingual:
		if zh, ok := d.Lookup(trimmed); ok && zh != "" && zh != trimmed {
			return fmt.Sprintf("%s (%s)", zh, trimmed)
		}
		return trimmed
	default:
		return trimmed
	}
}

// TranslateList translates a list of tags using mode and returns a deduplicated slice in order.
func (d *TagDictionary) TranslateList(tags []string, mode TagDisplayMode) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		translated := d.Translate(raw, mode)
		if translated == "" {
			continue
		}
		key := strings.ToLower(translated)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, translated)
	}
	return out
}

var (
	reTagDictHTMLComment  = regexp.MustCompile(`<!--[\s\S]*?-->`)
	reTagDictHTMLTag      = regexp.MustCompile(`<[^>]*>`)
	reTagDictTrailingNote = regexp.MustCompile(`(?i)(?:\s*(?:[（(\[【]\s*(?:暂译|暫譯|未核实|未核實|待核实|待核實|待补充|待補充|机翻|機翻|画师|畫師|社团|社團|同人社团|同人社團|作者|漫画家|漫畫家|旧名[^)）\]】]*|舊名[^)）\]】]*|曾用名[^)）\]】]*|原名[^)）\]】]*|别名[^)）\]】]*|別名[^)）\]】]*|马甲[^)）\]】]*|馬甲[^)）\]】]*|注[:：][^)）\]】]*|註[:：][^)）\]】]*)\s*[)）\]】]|※[^\r\n]*))+$`)
)

// LookupArtistOrGroup resolves a cleaned display name strictly within the "artist"
// or "group" namespace (never cross-falling back to byRaw across namespaces).
func (d *TagDictionary) LookupArtistOrGroup(namespace, rawName string) (string, bool) {
	if d == nil {
		return "", false
	}
	ns := strings.ToLower(strings.TrimSpace(namespace))
	if ns != "artist" && ns != "group" {
		return "", false
	}
	nsMap, ok := d.byNS[ns]
	if !ok || len(nsMap) == 0 {
		return "", false
	}
	key := strings.ToLower(strings.TrimSpace(rawName))
	if key == "" {
		return "", false
	}
	val, found := nsMap[key]
	if !found && strings.Contains(key, "_") {
		val, found = nsMap[strings.ReplaceAll(key, "_", " ")]
	}
	if !found {
		return "", false
	}
	cleaned := cleanTagDictCreatorName(val)
	if cleaned == "" {
		return "", false
	}
	return cleaned, true
}

// cleanTagDictCreatorName strips Markdown images/links, HTML tags/entities,
// Markdown emphasis wrappers, and trailing editorial notes from EhTagTranslation values.
func cleanTagDictCreatorName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = stripMarkdownLinksAndImages(s)
	s = reTagDictHTMLComment.ReplaceAllString(s, " ")
	s = reTagDictHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = stripMarkdownLinksAndImages(s)
	s = strings.NewReplacer("**", "", "~~", "", "`", "").Replace(s)
	s = reTagDictTrailingNote.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	hasContent := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasContent = true
			break
		}
	}
	if !hasContent {
		return ""
	}
	return s
}

func stripMarkdownLinksAndImages(s string) string {
	if !strings.Contains(s, "[") || !strings.Contains(s, "](") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		isImage := s[i] == '!' && i+1 < len(s) && s[i+1] == '['
		if !isImage && s[i] != '[' {
			b.WriteByte(s[i])
			i++
			continue
		}
		bracketStart := i
		if isImage {
			bracketStart = i + 1
		}
		// Find matching closing ']' allowing nested brackets.
		depth := 0
		bracketEnd := -1
		for j := bracketStart; j < len(s); j++ {
			switch s[j] {
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					bracketEnd = j
				}
			}
			if bracketEnd >= 0 {
				break
			}
		}
		if bracketEnd < 0 || bracketEnd+1 >= len(s) || s[bracketEnd+1] != '(' {
			b.WriteByte(s[i])
			i++
			continue
		}
		// Find matching closing ')' allowing balanced parentheses in URLs.
		pDepth := 0
		parenEnd := -1
		for j := bracketEnd + 1; j < len(s); j++ {
			switch s[j] {
			case '(':
				pDepth++
			case ')':
				pDepth--
				if pDepth == 0 {
					parenEnd = j
				}
			}
			if parenEnd >= 0 {
				break
			}
		}
		if parenEnd < 0 {
			b.WriteByte(s[i])
			i++
			continue
		}
		if !isImage {
			label := s[bracketStart+1 : bracketEnd]
			b.WriteString(label)
		}
		i = parenEnd + 1
	}
	return b.String()
}

type galleryCreatorTag struct {
	ns  string
	raw string
}

// ResolveGalleryAuthors splits raw gallery_v1 tags into resolved creator display names
// (from artist:/group:) and remaining non-creator tags, applying strict 3-tier priority:
//  1. TagDictionary exact namespace lookup (artist / group) with Markdown/HTML cleaning;
//  2. Leading bracket extraction from titleJpn (skipping event/edition/translation tags,
//     requiring CJK/kana and rejecting path separators);
//  3. Original trimmed romaji fallback, deduplicated in order.
func ResolveGalleryAuthors(rawTags []string, titleJpn string, dict *TagDictionary) (authors []string, remainingTags []string) {
	seenCreators := make(map[string]struct{})
	seenTags := make(map[string]struct{})
	var creators []galleryCreatorTag
	artistCount, groupCount := 0, 0

	for _, raw := range rawTags {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		lower := strings.ToLower(t)
		if strings.HasPrefix(lower, "artist:") {
			name := strings.TrimSpace(t[len("artist:"):])
			if name != "" {
				key := "artist\x00" + strings.ToLower(name)
				if _, dup := seenCreators[key]; !dup {
					seenCreators[key] = struct{}{}
					creators = append(creators, galleryCreatorTag{ns: "artist", raw: name})
					artistCount++
				}
			}
			continue
		}
		if strings.HasPrefix(lower, "group:") {
			name := strings.TrimSpace(t[len("group:"):])
			if name != "" {
				key := "group\x00" + strings.ToLower(name)
				if _, dup := seenCreators[key]; !dup {
					seenCreators[key] = struct{}{}
					creators = append(creators, galleryCreatorTag{ns: "group", raw: name})
					groupCount++
				}
			}
			continue
		}
		if _, dup := seenTags[lower]; !dup {
			seenTags[lower] = struct{}{}
			remainingTags = append(remainingTags, t)
		}
	}

	if len(creators) == 0 {
		return nil, remainingTags
	}

	resolved := make([]string, len(creators))
	missedAny := false
	missedArtists := 0
	missedGroups := 0
	for i, c := range creators {
		if dict != nil {
			if translated, ok := dict.LookupArtistOrGroup(c.ns, c.raw); ok {
				resolved[i] = translated
				continue
			}
		}
		missedAny = true
		if c.ns == "artist" {
			missedArtists++
		} else {
			missedGroups++
		}
	}

	if missedAny && strings.TrimSpace(titleJpn) != "" {
		jpnGroup, jpnArtist, jpnSingle := extractGalleryTitleJpnCreators(titleJpn)
		var multiArtists []string
		if artistCount > 1 && missedArtists == artistCount {
			src := jpnArtist
			if src == "" && groupCount == 0 {
				src = jpnSingle
			}
			if parts := splitMultiJpnCreators(src); len(parts) == artistCount {
				multiArtists = parts
			}
		}
		var multiGroups []string
		if groupCount > 1 && missedGroups == groupCount {
			src := jpnGroup
			if src == "" && artistCount == 0 {
				src = jpnSingle
			}
			if parts := splitMultiJpnCreators(src); len(parts) == groupCount {
				multiGroups = parts
			}
		}
		artistIdx, groupIdx := 0, 0
		for i, c := range creators {
			if resolved[i] != "" {
				continue
			}
			switch c.ns {
			case "artist":
				if artistCount == 1 {
					if jpnArtist != "" {
						resolved[i] = jpnArtist
					} else if groupCount == 0 && jpnSingle != "" {
						resolved[i] = jpnSingle
					}
				} else if artistIdx < len(multiArtists) {
					resolved[i] = multiArtists[artistIdx]
				}
				artistIdx++
			case "group":
				if groupCount == 1 {
					if jpnGroup != "" {
						resolved[i] = jpnGroup
					} else if artistCount == 0 && jpnSingle != "" {
						resolved[i] = jpnSingle
					}
				} else if groupIdx < len(multiGroups) {
					resolved[i] = multiGroups[groupIdx]
				}
				groupIdx++
			}
		}
	}

	seenOut := make(map[string]struct{}, len(creators))
	authors = make([]string, 0, len(creators))
	for i, c := range creators {
		name := strings.TrimSpace(resolved[i])
		if name == "" {
			name = c.raw
		}
		key := strings.ToLower(name)
		if _, dup := seenOut[key]; dup {
			continue
		}
		seenOut[key] = struct{}{}
		authors = append(authors, name)
	}
	return authors, remainingTags
}

func resolveGalleryAuthorsFromEntry(entry *Entry, dict *TagDictionary) []string {
	if entry == nil {
		return nil
	}
	if len(entry.rawGalleryTags) > 0 {
		authors, _ := ResolveGalleryAuthors(entry.rawGalleryTags, entry.TitleAlt, dict)
		return authors
	}
	if len(entry.Authors) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(entry.Authors))
	out := make([]string, 0, len(entry.Authors))
	_, jpnArtist, jpnSingle := "", "", ""
	jpnParsed := false
	for _, raw := range entry.Authors {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		resolved := ""
		if dict != nil {
			if v, ok := dict.LookupArtistOrGroup("artist", trimmed); ok {
				resolved = v
			} else if v, ok := dict.LookupArtistOrGroup("group", trimmed); ok {
				resolved = v
			}
		}
		if resolved == "" && len(entry.Authors) == 1 && strings.TrimSpace(entry.TitleAlt) != "" {
			if !jpnParsed {
				_, jpnArtist, jpnSingle = extractGalleryTitleJpnCreators(entry.TitleAlt)
				jpnParsed = true
			}
			resolved = firstNonEmpty(jpnArtist, jpnSingle)
		}
		if resolved == "" {
			resolved = trimmed
		}
		key := strings.ToLower(resolved)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, resolved)
	}
	return out
}

func extractGalleryTitleJpnCreators(titleJpn string) (group, artist, single string) {
	s := strings.TrimSpace(titleJpn)
	for s != "" {
		r, _ := utf8.DecodeRuneInString(s)
		switch r {
		case '(', '（':
			_, rest, ok := consumeLeadingDelimited(s, '(', '（', ')', '）')
			if !ok {
				return "", "", ""
			}
			s = strings.TrimSpace(rest)
		case '[', '【', '［':
			inner, rest, ok := consumeLeadingSquareBracket(s)
			if !ok {
				return "", "", ""
			}
			s = strings.TrimSpace(rest)
			inner = strings.TrimSpace(inner)
			if inner == "" || isGalleryCreatorBracketNoise(inner) {
				continue
			}
			if outer, parenInner, hasPair := splitTrailingParenPair(inner); hasPair {
				if isValidJpnCreatorCandidate(outer) {
					group = outer
				}
				if isValidJpnCreatorCandidate(parenInner) {
					artist = parenInner
				}
				return group, artist, ""
			}
			if isValidJpnCreatorCandidate(inner) {
				return "", "", inner
			}
			return "", "", ""
		default:
			return "", "", ""
		}
	}
	return "", "", ""
}

func consumeLeadingDelimited(s string, open1, open2, close1, close2 rune) (inner, rest string, ok bool) {
	first, firstSize := utf8.DecodeRuneInString(s)
	if first != open1 && first != open2 {
		return "", s, false
	}
	depth := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == open1 || r == open2 {
			depth++
		} else if r == close1 || r == close2 {
			depth--
			if depth == 0 {
				return s[firstSize:i], s[i+size:], true
			}
		}
		i += size
	}
	return "", s, false
}

func consumeLeadingSquareBracket(s string) (inner, rest string, ok bool) {
	first, firstSize := utf8.DecodeRuneInString(s)
	var closeR rune
	switch first {
	case '[':
		closeR = ']'
	case '【':
		closeR = '】'
	case '［':
		closeR = '］'
	default:
		return "", s, false
	}
	depth := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == first {
			depth++
		} else if r == closeR {
			depth--
			if depth == 0 {
				return s[firstSize:i], s[i+size:], true
			}
		}
		i += size
	}
	return "", s, false
}

func splitTrailingParenPair(inner string) (outer, parenInner string, ok bool) {
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return "", "", false
	}
	lastR, lastSize := utf8.DecodeLastRuneInString(inner)
	if lastR != ')' && lastR != '）' {
		return "", "", false
	}
	depth := 0
	openIdx := -1
	openSize := 0
	for i := len(inner); i > 0; {
		r, size := utf8.DecodeLastRuneInString(inner[:i])
		i -= size
		if r == ')' || r == '）' {
			depth++
		} else if r == '(' || r == '（' {
			depth--
			if depth == 0 {
				openIdx = i
				openSize = size
				break
			}
		}
	}
	if openIdx <= 0 {
		return "", "", false
	}
	outer = strings.TrimSpace(inner[:openIdx])
	parenInner = strings.TrimSpace(inner[openIdx+openSize : len(inner)-lastSize])
	if outer == "" || parenInner == "" {
		return "", "", false
	}
	return outer, parenInner, true
}

func splitMultiJpnCreators(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.ContainsAny(raw, ",、，") {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '、' || r == '，'
	})
	if len(parts) < 2 {
		return nil
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if !isValidJpnCreatorCandidate(p) {
			return nil
		}
		out = append(out, p)
	}
	return out
}

func hasCJKOrKana(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return true
		}
	}
	return false
}

func isGalleryCreatorBracketNoise(inner string) bool {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return true
	}
	if isGalleryTwoDigitDate(trimmed) || bangumi.IsNoiseBracket(trimmed) ||
		galleryTitleEdition.MatchString(trimmed) || isGalleryLanguageLabel(trimmed) ||
		galleryChineseMarker.MatchString("["+trimmed+"]") {
		return true
	}
	if _, pure := classifyReleaseModifier(trimmed); pure {
		return true
	}
	lower := strings.ToLower(trimmed)
	for _, marker := range []string{
		"翻訳", "翻译", "翻譯", "汉化", "漢化", "無修正", "无修正", "修正済",
		"デジタル", "dl版", "dl 版", "電子版", "电子版", "嵌字", "扫图", "掃圖",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	switch lower {
	case "同人誌", "同人志", "成年コミック", "一般コミック", "アンソロジー", "アンソロ",
		"合同誌", "合同志", "よろず", "画集", "cg集", "全彩", "カラー",
		"完整版", "完全版", "高画质", "高畫質", "单行本", "單行本", "雑誌", "杂志",
		"various", "anthology", "magazine", "compilation", "n/a", "none", "unknown",
		"raw", "chinese", "english", "japanese", "korean", "translated", "digital":
		return true
	}
	return false
}

func isValidJpnCreatorCandidate(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "/\\") {
		return false
	}
	if isGalleryCreatorBracketNoise(s) {
		return false
	}
	return hasCJKOrKana(s)
}
