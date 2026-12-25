package extmeta

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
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

// TagDictReverseHit represents a canonical entity tag resolved from a localized display name
// or normalized raw tag key in TagDictionary.
type TagDictReverseHit struct {
	Namespace string
	Raw       string
	Display   string
}

// TagDictionary provides concurrency-safe read-only Chinese tag translation lookups
// for tag_translation_text_v1 dictionaries (db.text.json / db.text.json.gz).
type TagDictionary struct {
	byNS  map[string]map[string]string
	byRaw map[string]string
	count int

	revOnce  sync.Once
	revByKey map[string][]TagDictReverseHit
	rawByKey map[string][]TagDictReverseHit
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

var reverseIndexNamespaces = []string{"artist", "group", "parody", "character"}

func reverseNamespacePriority(ns string) int {
	switch ns {
	case "artist":
		return 0
	case "group":
		return 1
	case "parody":
		return 2
	case "character":
		return 3
	default:
		return 4
	}
}

// cleanTagDictDisplayName strips Markdown images ("![alt](url)"), Markdown link wrappers
// ("[label](url)" -> "label"), and simple HTML tags ("<...>") from an EhTagTranslation
// entry name and collapses consecutive whitespace.
func cleanTagDictDisplayName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	cleaned := stripTagDictMarkup(s)
	var b strings.Builder
	b.Grow(len(cleaned))
	pendingSpace := false
	for _, r := range cleaned {
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func stripTagDictMarkup(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		// Markdown image: ![alt](url) -> omit completely.
		if s[i] == '!' && i+1 < n && s[i+1] == '[' {
			if end, ok := scanMarkdownBracketParen(s, i+1); ok {
				i = end
				b.WriteByte(' ')
				continue
			}
		}
		// Markdown link: [label](url) -> keep cleaned label only.
		if s[i] == '[' {
			closeBracket := strings.IndexByte(s[i+1:], ']')
			if closeBracket >= 0 {
				labelEnd := i + 1 + closeBracket
				if labelEnd+1 < n && s[labelEnd+1] == '(' {
					if parenEnd, ok := scanBalancedParens(s, labelEnd+1); ok {
						inner := stripTagDictMarkup(s[i+1 : labelEnd])
						b.WriteString(inner)
						i = parenEnd
						continue
					}
				}
			}
		}
		// Simple HTML tag: <tag ...> or </tag> -> omit.
		if s[i] == '<' {
			if closeGT := strings.IndexByte(s[i+1:], '>'); closeGT > 0 {
				tagBody := strings.TrimSpace(s[i+1 : i+1+closeGT])
				if isSimpleHTMLTagBody(tagBody) {
					i = i + 1 + closeGT + 1
					b.WriteByte(' ')
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func scanMarkdownBracketParen(s string, openBracket int) (int, bool) {
	closeBracket := strings.IndexByte(s[openBracket+1:], ']')
	if closeBracket < 0 {
		return 0, false
	}
	parenStart := openBracket + 1 + closeBracket + 1
	if parenStart >= len(s) || s[parenStart] != '(' {
		return 0, false
	}
	return scanBalancedParens(s, parenStart)
}

func scanBalancedParens(s string, openParen int) (int, bool) {
	depth := 0
	for i := openParen; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func isSimpleHTMLTagBody(body string) bool {
	if body == "" {
		return false
	}
	if body[0] == '/' {
		body = strings.TrimSpace(body[1:])
		if body == "" {
			return false
		}
	}
	first := body[0]
	return (first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z')
}

// LookupClean returns the Markdown/HTML-cleaned translation for (ns, raw).
func (d *TagDictionary) LookupClean(ns, raw string) (string, bool) {
	if d == nil {
		return "", false
	}
	ns = strings.ToLower(strings.TrimSpace(ns))
	key := strings.ToLower(strings.TrimSpace(raw))
	if ns == "" || key == "" {
		return "", false
	}
	nsMap, ok := d.byNS[ns]
	if !ok {
		return "", false
	}
	zh, found := nsMap[key]
	if !found {
		return "", false
	}
	clean := cleanTagDictDisplayName(zh)
	if clean == "" {
		return "", false
	}
	return clean, true
}

func (d *TagDictionary) ensureReverseIndex() {
	if d == nil {
		return
	}
	d.revOnce.Do(func() {
		revByKey := make(map[string][]TagDictReverseHit)
		rawByKey := make(map[string][]TagDictReverseHit)
		appendHit := func(m map[string][]TagDictReverseHit, key string, hit TagDictReverseHit) {
			if key == "" || utf8.RuneCountInString(key) < 2 {
				return
			}
			list := m[key]
			for _, existing := range list {
				if existing.Namespace == hit.Namespace && existing.Raw == hit.Raw {
					return
				}
			}
			m[key] = append(list, hit)
		}
		indexDisplayVariants := func(display string, hit TagDictReverseHit) {
			if display == "" {
				return
			}
			variants := []string{display}
			// Split explicit alias delimiters ("A | B", "A / B") while keeping full display intact.
			if strings.ContainsAny(display, "|｜") {
				for _, part := range strings.FieldsFunc(display, func(r rune) bool { return r == '|' || r == '｜' }) {
					if part = strings.TrimSpace(part); part != "" {
						variants = append(variants, part)
					}
				}
			}
			if strings.Contains(display, " / ") {
				for _, part := range strings.Split(display, " / ") {
					if part = strings.TrimSpace(part); part != "" {
						variants = append(variants, part)
					}
				}
			}
			// Also index base before trailing parenthetical disambiguator (e.g. "角色名 (泳装)").
			if idx := strings.IndexAny(display, "(（"); idx > 0 {
				if base := strings.TrimSpace(display[:idx]); base != "" {
					variants = append(variants, base)
				}
			}
			for _, v := range variants {
				if k := cjk.ExactTitleKey(v); k != "" {
					appendHit(revByKey, k, hit)
				}
				if sk := cjk.ExactTitleKey(bangumi.ToSimplified(v)); sk != "" {
					appendHit(revByKey, sk, hit)
				}
			}
		}

		for _, ns := range reverseIndexNamespaces {
			nsMap := d.byNS[ns]
			if len(nsMap) == 0 {
				continue
			}
			for rawTag, zh := range nsMap {
				clean := cleanTagDictDisplayName(zh)
				hit := TagDictReverseHit{
					Namespace: ns,
					Raw:       rawTag,
					Display:   clean,
				}
				indexDisplayVariants(clean, hit)
				if rk := cjk.ExactTitleKey(rawTag); rk != "" {
					appendHit(rawByKey, rk, hit)
				}
			}
		}

		sortHits := func(m map[string][]TagDictReverseHit) {
			for k, list := range m {
				if len(list) <= 1 {
					continue
				}
				slices.SortFunc(list, func(a, b TagDictReverseHit) int {
					if pa, pb := reverseNamespacePriority(a.Namespace), reverseNamespacePriority(b.Namespace); pa != pb {
						return pa - pb
					}
					return strings.Compare(a.Raw, b.Raw)
				})
				m[k] = list
			}
		}
		sortHits(revByKey)
		sortHits(rawByKey)
		d.revByKey = revByKey
		d.rawByKey = rawByKey
	})
}

// ReverseLookup resolves a localized display token (e.g. Chinese parody/character/artist/group)
// to canonical English/Romaji entity tag hits in O(1) via the lazy sync.Once reverse index.
func (d *TagDictionary) ReverseLookup(token string) []TagDictReverseHit {
	if d == nil {
		return nil
	}
	key := cjk.ExactTitleKey(bangumi.ToSimplified(strings.TrimSpace(token)))
	if key == "" || utf8.RuneCountInString(key) < 2 {
		return nil
	}
	d.ensureReverseIndex()
	if hits := d.revByKey[key]; len(hits) > 0 {
		return hits
	}
	if altKey := cjk.ExactTitleKey(strings.TrimSpace(token)); altKey != "" && altKey != key {
		return d.revByKey[altKey]
	}
	return nil
}

// LookupRawEntity resolves a canonical English/Romaji token to matching known entity tags
// in the high-value entity namespaces (artist, group, parody, character).
func (d *TagDictionary) LookupRawEntity(token string) []TagDictReverseHit {
	if d == nil {
		return nil
	}
	key := cjk.ExactTitleKey(strings.TrimSpace(token))
	if key == "" || utf8.RuneCountInString(key) < 2 {
		return nil
	}
	d.ensureReverseIndex()
	return d.rawByKey[key]
}
