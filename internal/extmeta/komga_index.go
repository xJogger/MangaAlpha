package extmeta

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	komgaTitleKey   = 1
	komgaFileKey    = 2
	komgaMatchLimit = 20
)

var komgaCompletionSuffix = regexp.MustCompile(`[(（\[【]\s*(?:全(?:[一1]\s*[卷巻冊册])?|[一1]\s*[卷巻冊册]\s*全|完(?:結|结)?)\s*[)）\]】]\s*$`)

// Match normalized filenames made up of a volume label, an ordinal, or both.
var komgaGenericFilename = regexp.MustCompile(`^(?:(?:v|vol|volume|ch|chap|chapter|ep|episode|book|part|第)?[\p{Nd}〇零一二三四五六七八九十百千]+(?:卷|巻|冊|册|集|話|话|章|回|本)?|oneshot|单篇|單篇|短篇)$`)

func komgaFilenameKeys(names ...string) []string {
	return slices.DeleteFunc(bookFilenameKeys(false, names...), komgaGenericFilename.MatchString)
}

type komgaIndexHints struct {
	fileNames, titles, authors           []string
	singleVolume, defaultTitle, hasCover bool
}

func komgaCleanTitleVariants(raw string, authors []string) []string {
	stem := stripBookArchiveExt(raw)
	for {
		cleaned := strings.TrimSpace(komgaCompletionSuffix.ReplaceAllString(stem, ""))
		if cleaned == stem || cleaned == "" {
			break
		}
		stem = cleaned
	}
	parsed := bangumi.ParseSeriesName(stem)
	authorKeys := titleKeys(authors)
	inferredAuthors := titleKeys(parsed.Authors)
	var titles []string
	// A one-character stem may be a genuine title. Matching it requires an
	// author. Single-character tokens inferred by the parser are omitted.
	if cjk.ExactTitleKey(stem) != "" {
		titles = append(titles, stem)
	}
	for i, candidate := range parsed.Candidates {
		key := cjk.ExactTitleKey(candidate)
		if utf8.RuneCountInString(key) < 2 || slices.Contains(authorKeys, key) ||
			(i > 0 && slices.Contains(inferredAuthors, key)) {
			continue
		}
		titles = appendUniqueString(titles, candidate)
	}
	return titles
}

func komgaParsedAuthors(parsed bangumi.ParsedQuery) []string {
	// A single bracket may be the title itself. The folder parser offers it as
	// both a title and an author in that case.
	if len(parsed.Authors) == 1 && sharesKey(titleKeys(parsed.Authors), titleKeys(parsed.Candidates)) {
		return nil
	}
	return parsed.Authors
}

func loadKomgaIndexHints(ctx context.Context, db sqliteQueryer, info KomgaSchemaInfo, series []KomgaSeriesEntry) ([]komgaIndexHints, error) {
	hints := make([]komgaIndexHints, len(series))
	byID := make(map[string]*komgaIndexHints, len(series))
	for i, ks := range series {
		hints[i].singleVolume, hints[i].defaultTitle = ks.OneShot, ks.DefaultTitle
		byID[ks.KomgaSeriesID] = &hints[i]
	}
	bookCols, err := tableColumns(ctx, db, "BOOK")
	if err != nil {
		return nil, err
	}
	if bookCols["series_id"] && len(series) > 0 {
		if err := loadKomgaIndexBooks(ctx, db, info, bookCols, byID); err != nil {
			return nil, err
		}
	}
	coverQueries, err := komgaCoverQueries(ctx, db, info, bookCols)
	if err != nil {
		return nil, err
	}
	for _, query := range coverQueries {
		if err := func() error {
			rows, err := db.QueryContext(ctx, "SELECT DISTINCT "+query.seriesColumn+query.from)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				if hint := byID[strings.TrimSpace(id)]; hint != nil {
					hint.hasCover = true
				}
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return hints, nil
}

func loadKomgaIndexBooks(ctx context.Context, db sqliteQueryer, info KomgaSchemaInfo, bookCols map[string]bool, byID map[string]*komgaIndexHints) error {
	metaCols, err := tableColumns(ctx, db, "BOOK_METADATA")
	if err != nil {
		return err
	}
	seriesCols, err := tableColumns(ctx, db, "SERIES")
	if err != nil {
		return err
	}
	oneShot := "0"
	if seriesCols["oneshot"] {
		oneShot = "COALESCE(s.ONESHOT, 0)"
	}
	query := fmt.Sprintf(`
WITH book_counts AS (
  SELECT b.SERIES_ID, COUNT(*) AS n FROM BOOK b WHERE 1=1%s GROUP BY b.SERIES_ID
)
SELECT b.SERIES_ID, %s, %s, %s
FROM book_counts c
JOIN SERIES s ON s.ID=c.SERIES_ID
JOIN BOOK b ON b.SERIES_ID=c.SERIES_ID
LEFT JOIN BOOK_METADATA bm ON bm.BOOK_ID=b.ID
WHERE (c.n=1 OR %s<>0)%s%s`,
		komgaActive("b", bookCols), komgaTextColumn(bookCols, "b", "NAME"), komgaTextColumn(bookCols, "b", "URL"),
		komgaTextColumn(metaCols, "bm", "TITLE"), oneShot, komgaActive("s", seriesCols), komgaActive("b", bookCols))
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, rawURL, title string
		if err := rows.Scan(&id, &name, &rawURL, &title); err != nil {
			return err
		}
		if hint := byID[strings.TrimSpace(id)]; hint != nil {
			hint.singleVolume = true
			tail := komgaPathTail(rawURL)
			hint.fileNames = append(hint.fileNames, name, tail)
			if !strings.EqualFold(title, stripBookArchiveExt(name)) && !strings.EqualFold(title, stripBookArchiveExt(tail)) {
				hint.titles = appendUniqueString(hint.titles, title)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || !info.HasBookMetadataAuthor {
		return err
	}

	rows, err = db.QueryContext(ctx, `
SELECT DISTINCT b.SERIES_ID, TRIM(a.NAME)
FROM BOOK_METADATA_AUTHOR a JOIN BOOK b ON b.ID=a.BOOK_ID
WHERE TRIM(a.NAME) <> ''`+komgaActive("b", bookCols))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, author string
		if err := rows.Scan(&id, &author); err != nil {
			return err
		}
		if hint := byID[strings.TrimSpace(id)]; hint != nil {
			hint.authors = append(hint.authors, author)
		}
	}
	return rows.Err()
}

type komgaMatchHints struct {
	fileNames    []string
	singleVolume bool
}

type komgaMatch struct {
	id                                                    string
	authors                                               []string
	titleAuthor, file, author, sameVolume, curated, cover bool
}

func (s *SidecarStore) matchKomgaTitle(ctx context.Context, titles, authors []string, hints *komgaMatchHints) (*Entry, float64, error) {
	detail, err := s.matchKomgaTitleDetailed(ctx, titles, authors, hints)
	return detail.entry, detail.confidence, err
}

func (s *SidecarStore) matchKomgaTitleDetailed(ctx context.Context, titles, authors []string, hints *komgaMatchHints) (sidecarMatchDetail, error) {
	var variants []string
	for _, title := range titles {
		variants = append(variants, komgaCleanTitleVariants(title, authors)...)
	}
	titleKeysJSON, err := json.Marshal(titleKeys(append(slices.Clone(titles), variants...)))
	if err != nil {
		return sidecarMatchDetail{}, err
	}
	var fileKeys []string
	if hints != nil {
		fileKeys = komgaFilenameKeys(hints.fileNames...)
	}
	fileKeysJSON, err := json.Marshal(fileKeys)
	if err != nil {
		return sidecarMatchDetail{}, err
	}
	localAuthors := titleKeys(authors)
	authorKeysJSON, err := json.Marshal(localAuthors)
	if err != nil {
		return sidecarMatchDetail{}, err
	}
	rows, err := s.sidecarDB.QueryContext(ctx, `
WITH matches AS (
  SELECT entry_id, 1 AS exact_title, 0 AS exact_file, length(norm_key) AS key_length FROM ext_entry_keys
    WHERE match_kind = ? AND norm_key IN (SELECT value FROM json_each(?))
  UNION ALL
  SELECT entry_id, 0 AS exact_title, length(norm_key) >= 2 AS exact_file, length(norm_key) AS key_length FROM ext_entry_keys
    WHERE match_kind = ? AND norm_key IN (SELECT value FROM json_each(?))
)
SELECT e.entry_id, e.authors, e.single_volume, e.default_title, e.has_cover,
       max(m.exact_title) AND EXISTS (
           SELECT 1 FROM json_each(e.authors) WHERE value IN (SELECT value FROM json_each(?))
       ) AS title_author_match,
       max(m.exact_file) AS file_match, max(m.key_length)
FROM matches m JOIN ext_komga_entries e ON e.entry_id=m.entry_id
GROUP BY e.entry_id
ORDER BY title_author_match DESC, file_match DESC, e.entry_id
LIMIT ?`, komgaTitleKey, string(titleKeysJSON), komgaFileKey, string(fileKeysJSON), string(authorKeysJSON), komgaMatchLimit+1)
	if err != nil {
		return sidecarMatchDetail{}, err
	}
	defer rows.Close()
	var matches []komgaMatch
	var recalled int
	var overflow komgaMatch
	for rows.Next() {
		var candidate komgaMatch
		var authorJSON string
		var singleVolume, defaultTitle bool
		var keyLength int
		if err := rows.Scan(&candidate.id, &authorJSON, &singleVolume, &defaultTitle, &candidate.cover, &candidate.titleAuthor, &candidate.file, &keyLength); err != nil {
			return sidecarMatchDetail{}, err
		}
		recalled++
		if recalled > komgaMatchLimit {
			overflow = candidate
			break
		}
		if err := json.Unmarshal([]byte(authorJSON), &candidate.authors); err != nil {
			return sidecarMatchDetail{}, err
		}
		candidate.author = sharesKey(localAuthors, candidate.authors)
		if !candidate.author && (keyLength < 2 || len(localAuthors) > 0 && len(candidate.authors) > 0) {
			continue
		}
		candidate.sameVolume = hints != nil && hints.singleVolume == singleVolume
		candidate.curated = !defaultTitle
		matches = append(matches, candidate)
	}
	if err := rows.Err(); err != nil {
		return sidecarMatchDetail{}, err
	}
	rows.Close()
	if len(matches) == 0 {
		return sidecarMatchDetail{}, nil
	}
	slices.SortFunc(matches, compareKomgaMatches)
	best := matches[0]
	if recalled > komgaMatchLimit && best.titleAuthor == overflow.titleAuthor && best.file == overflow.file {
		return sidecarMatchDetail{}, nil
	}
	for i, other := range matches[1:] {
		if other.titleAuthor != best.titleAuthor || other.file != best.file || other.author != best.author {
			break
		}
		if compareKomgaMatches(best, other) == 0 {
			return sidecarMatchDetail{}, nil
		}
		// Edition and cover quality cannot resolve two distinct author credits.
		for _, previous := range matches[:i+1] {
			if len(previous.authors) > 0 && len(other.authors) > 0 && !sharesKey(previous.authors, other.authors) {
				return sidecarMatchDetail{}, nil
			}
		}
	}
	score := 0.96
	tier := matchTierCoreExact
	if best.file {
		score = 1
		tier = matchTierExactRaw
	} else if best.author {
		score = 0.98
	}
	entry, err := s.GetEntry(ctx, best.id)
	if errors.Is(err, ErrEntryNotFound) {
		return sidecarMatchDetail{}, nil
	}
	return sidecarMatchDetail{
		entry:         entry,
		confidence:    score,
		tier:          tier,
		authorMatched: best.author || best.titleAuthor,
	}, err
}

func compareKomgaMatches(a, b komgaMatch) int {
	rank := func(m komgaMatch) uint {
		var rank uint
		for _, present := range []bool{m.titleAuthor, m.file, m.author, m.sameVolume, m.curated, m.cover} {
			rank <<= 1
			if present {
				rank++
			}
		}
		return rank
	}
	return cmp.Compare(rank(b), rank(a))
}
