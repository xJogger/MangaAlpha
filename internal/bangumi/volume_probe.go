package bangumi

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	volumeProbeLimit = 250

	// Indexed seek on books(series_id, number_sort):
	// strictly zero archive file I/O, zero full-table scan, zero temp B-tree. INVARIANT(§5.9)
	volumeProbeBooksQuery = `SELECT name FROM books INDEXED BY idx_books_series_number WHERE series_id=? ORDER BY number_sort ASC LIMIT 250`
)

// SeriesVolumeProbe summarizes lightweight, SQLite-only filename signals for a
// series without ever opening any comic archive file.
type SeriesVolumeProbe struct {
	TotalFiles           int
	NetVolumeCount       int      // 有效净单行本册数（剔除番外/特典/公式书/设定集/画集/SP 后的净册数 与 合集包如 01-14完 最大卷号 取较大有效值）
	MaxExplicitVol       int      // 从合集包/卷号解析出的最大单行本卷号（如 01-14完 -> 14）
	HasIncompleteMarker  bool     // 系列名含明确未收齐/未完标记（如 [6卷未]、[12未]、[未完]），此时本地净卷数仅为严格下界
	HasCompleteMarker    bool     // 系列名含明确完结总册数声明（如 [7完]、[全13册]、[28卷全]、[01-14完]）
	ExplicitCompleteVols int      // 明确完结声明对应的总册数 N（如 [7完] -> 7、[21全+1] -> 21）
	IsChapterMode        bool     // 判定为按话存放的连载目录（严禁拿话数比对 total_volumes！）
	MaxChapter           int      // 按话存放时的最大话数（仅比 total_episodes）
	EpubRatio            float64  // .epub/.kepub.epub 文件占比 [0, 1]
	ExtraAuthors         []string // 从前 5 本子文件名中补充提取的括号作者名（去重）
	ExtraEditionHints    []string // 从前 5 本子文件名中补充提取的高规格版本标记（完全版/爱藏版等）
}

var (
	vpChapterRangeNumRe = regexp.MustCompile(`(?i)(?:第?\s*0*(\d{1,5})(?:\.\d+)?(?:\s*[-~～]\s*第?\s*0*(\d{1,5})(?:\.\d+)?)?\s*[话話回]|(?:^|[^a-z0-9])(?:ch|chap|chapter|ep|episode)\.?\s*[\s_-]*0*(\d{1,5})(?:\.\d+)?(?:\s*[-~～]\s*(?:(?:ch|chap|chapter|ep|episode)\.?\s*)?0*(\d{1,5})(?:\.\d+)?)?)`)
	vpBare3DigitNumRe   = regexp.MustCompile(`^\s*0*\d{3,4}(?:\.\d+)?\s*$`)

	vpRangeVolMarkerRe   = regexp.MustCompile(`(?i)(?:(?:vol\.?|volume|v\.?)\s*0*(\d{1,3})\s*[-~～]\s*(?:vol\.?|volume|v\.?)?\s*0*(\d{1,3})|第?\s*0*(\d{1,3})\s*[-~～]\s*第?\s*0*(\d{1,3})\s*[卷册冊集巻])`)
	vpRangeBracketRe     = regexp.MustCompile(`(?i)[\[【(（]\s*0*(\d{1,3})\s*[-~～]\s*0*(\d{1,3})\s*[卷册冊集巻]?\s*(?:完结|完結|完|全|未完|未|连载中?)?\s*[\]】)）]`)
	vpRangeCompleteRe    = regexp.MustCompile(`(?i)(?:^|[\s_\-])0*(\d{1,3})\s*[-~～]\s*0*(\d{1,3})\s*[卷册冊集巻]?\s*(?:完结|完結|完|全|未完)(?:$|[\s_\-\[\]【】()（）+])`)
	vpTotalAllCJKRe      = regexp.MustCompile(`全\s*0*(\d{1,3})\s*[卷册冊集巻]`)
	vpTotalAllCJKWordRe  = regexp.MustCompile(`全\s*([一二三四五六七八九十]{1,3})\s*[卷册冊集巻]`)
	vpTotalAllBracketRe  = regexp.MustCompile(`[\[【(（]\s*全\s*0*(\d{1,3})\s*[卷册冊集巻]?\s*[\]】)）]`)
	vpSingleCompleteBrRe = regexp.MustCompile(`[\[【(（]\s*0*(\d{1,3})\s*[卷册冊集巻]?\s*(?:完结|完結|完|全)(?:\s*\+\s*\d+[^\]】)）]*)?\s*[\]】)）]`)
	vpSingleCompleteCkRe = regexp.MustCompile(`(?i)(?:^|[\s_\-\[\]【】()（）])0*(\d{1,3})\s*[卷册冊集巻]\s*(?:完结|完結|完|全)(?:$|[\s_\-\[\]【】()（）+])`)
	vpTrailingBareCompRe = regexp.MustCompile(`(?i)(?:[\]】)）]|[\s_\-])0*(\d{1,3})\s*(?:完结|完結|完)(?:$|[\s_\-\[\]【】()（）+])`)
	vpRangeDoneBracketRe = regexp.MustCompile(`(?i)[\[【(（]\s*0*(\d{1,3})\s*[-~～]\s*0*(\d{1,3})\s*[卷册冊集巻]?\s*(?:完结|完結|完|全|end)(?:\s*\+\s*\d+[^\]】)）]*)?\s*[\]】)）]`)
	vpRangeDoneInlineRe  = regexp.MustCompile(`(?i)(?:^|[\s_\-])0*(\d{1,3})\s*[-~～]\s*0*(\d{1,3})\s*[卷册冊集巻]?\s*(?:完结|完結|完|全|end)(?:$|[\s_\-\[\]【】()（）+])`)
	vpRangeVolDoneRe     = regexp.MustCompile(`(?i)(?:vol\.?|volume|v\.?)\s*0*(\d{1,3})\s*[-~～]\s*(?:vol\.?|volume|v\.?)?\s*0*(\d{1,3})\s*(?:完结|完結|完|全|end)(?:$|[\s_\-\[\]【】()（）+])`)
	vpStandaloneDoneBrRe = regexp.MustCompile(`[\[【(（]\s*(?:已?完结|已?完結|完)\s*[\]】)）]`)
	vpSingleOneVolBrRe   = regexp.MustCompile(`[\[【(（]\s*(?:单|單|全)\s*[1一]\s*[卷册冊]\s*[\]】)）]`)
	vpIncompleteMarkerRe = regexp.MustCompile(`(?i)(?:(?:^|[\s_\-\[\]【】()（）~～])0*\d{1,3}\s*[卷册冊集巻]?\s*未(?:完|补齐|補齊)?(?:$|[\s_\-\[\]【】()（）+])|[\[【(（]\s*(?:未完|连载中?|連載中?)\s*[\]】)）]|(?:^|[\s_\-])(?:未完|连载中?|連載中?)(?:$|[\s_\-\[\]【】()（）]))`)
)

// probeSeriesVolumes queries at most 250 book filenames for series from SQLite
// using the index idx_books_series_number and computes SeriesVolumeProbe
// with zero archive I/O.
func probeSeriesVolumes(ctx context.Context, store *database.Store, series database.Series) SeriesVolumeProbe {
	return probeSeriesVolumesWithParsed(ctx, store, series, ParseSeriesHybrid(series.Name, series.RelativePath))
}

func probeSeriesVolumesWithParsed(ctx context.Context, store *database.Store, series database.Series, seriesParsed ParsedQuery) SeriesVolumeProbe {
	var names []string
	if store != nil && store.DB() != nil && strings.TrimSpace(series.ID) != "" {
		rows, err := store.DB().QueryContext(ctx, volumeProbeBooksQuery, series.ID)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var name string
				if rows.Scan(&name) == nil && strings.TrimSpace(name) != "" {
					names = append(names, name)
				}
			}
			rErr := rows.Err()
			_ = rows.Close()
			if rErr != nil {
				names = nil
			}
		}
	}
	return analyzeSeriesVolumeProbeWithParsed(series.Name, series.RelativePath, seriesParsed, names)
}

func analyzeSeriesVolumeProbe(seriesName, relativePath string, bookNames []string) SeriesVolumeProbe {
	return analyzeSeriesVolumeProbeWithParsed(seriesName, relativePath, ParseSeriesHybrid(seriesName, relativePath), bookNames)
}

func analyzeSeriesVolumeProbeWithParsed(seriesName, relativePath string, seriesParsed ParsedQuery, bookNames []string) SeriesVolumeProbe {
	probe := SeriesVolumeProbe{
		TotalFiles:          len(bookNames),
		HasIncompleteMarker: hasIncompleteVolumeMarker(seriesName),
	}
	if !probe.HasIncompleteMarker {
		if compVols, ok := extractExplicitCompleteVolumes(seriesName); ok {
			probe.HasCompleteMarker = true
			probe.ExplicitCompleteVols = compVols
		}
	}

	// Extract collection/range upper bound on the series folder name itself
	// (e.g. "[某漫画][作者][01-14完]" containing a single omnibus archive).
	seriesRangeMax := extractCollectionMaxVolume(seriesName)
	if probe.ExplicitCompleteVols > seriesRangeMax {
		seriesRangeMax = probe.ExplicitCompleteVols
	}
	probe.MaxExplicitVol = seriesRangeMax

	if len(bookNames) == 0 {
		if seriesRangeMax > 0 {
			probe.NetVolumeCount = seriesRangeMax
		}
		return probe
	}

	// Build series title keys so child-filename author rescue never copies the series title.
	seriesTitleKeys := make(map[string]bool, len(seriesParsed.Candidates)+2)
	if k := NormalizeMatchKey(StripArchiveExt(seriesName)); k != "" {
		seriesTitleKeys[k] = true
	}
	for _, c := range seriesParsed.Candidates {
		if k := NormalizeMatchKey(c); k != "" {
			seriesTitleKeys[k] = true
		}
	}
	seriesHasAuthor := hasDistinctParsedAuthor(seriesParsed)

	// Detect extra keywords that belong to the title itself (e.g. a series named "XX外传" or "XX短篇集").
	vmBooks := make([]VolumeMatchBook, len(bookNames))
	for i, name := range bookNames {
		vmBooks[i] = VolumeMatchBook{Name: name}
	}
	ignoredExtras := detectIgnoredExtraKeywords(vmBooks, nil)
	for _, kw := range collectExtraKeywords(StripArchiveExt(seriesName)) {
		ignoredExtras[kw] = true
	}

	var (
		epubCount            int
		chapterFiles         int
		bare3DigitFiles      int
		explicitVolFiles     int
		maxChapter           int
		maxRangeVol          = seriesRangeMax
		maxSingleExplicit    int
		distinctExplicitVols = make(map[int]bool)
		distinctNonExtraStem = make(map[string]bool)
	)

	// O(N) Common Prefix-Suffix Template Diff Throttle (<0.05ms):
	// When a series has >= 3 books sharing a common filename template (e.g. "[Author] Title Vol.01.cbz"..),
	// strip the common prefix/suffix once to detect whether child filenames actually contain any
	// new unparsed bracket/author slots before invoking the neural Head A model on child books.
	commonPref, _ := commonBookPrefixSuffix(bookNames)
	commonPrefHasAuthorSlot := !seriesHasAuthor && (strings.ContainsAny(commonPref, "[【(（") || len([]rune(strings.TrimSpace(commonPref))) >= 6)
	childAuthorScanLimit := 5
	if seriesHasAuthor && len(bookNames) >= 4 {
		// Series folder already carries a distinct author: only inspect 2 sample books for edition hints.
		childAuthorScanLimit = 2
	}

	neuralChildProbes := 0
	for i, rawName := range bookNames {
		lower := strings.ToLower(strings.TrimSpace(rawName))
		if strings.HasSuffix(lower, ".epub") {
			epubCount++
		}

		stem := normalizeVolumeText(StripArchiveExt(rawName))
		if stem == "" {
			continue
		}

		stemNoComplete := vmSeriesCompleteBracketRe.ReplaceAllString(stem, " ")
		stemNoComplete = vmUnbracketedTotalVolRe.ReplaceAllString(stemNoComplete, " ")

		// Files carrying a chapter marker (including Mihon-style "Vol.01 Ch.001.cbz")
		// are always single-chapter files, never tankobon volumes.
		isChapter := vmChapterRe.MatchString(stemNoComplete)
		isExtra := !isChapter && hasVolumeExtraKeyword(stem, ignoredExtras)

		// Rescue missing authors and high-spec edition hints from sample child filenames.
		// Use fast rule parsing first; only invoke neural Head A on at most 1-2 representative
		// child filenames when the series lacks an author AND the book template actually contains
		// unparsed text/brackets (eliminating ~40% of redundant Head A calls across the library).
		if i < childAuthorScanLimit {
			childParsed := ParseSeriesName(rawName)
			maxNeuralChild := 2
			if len(bookNames) >= 3 && !commonPrefHasAuthorSlot {
				maxNeuralChild = 1
			}
			if !seriesHasAuthor && len(probe.ExtraAuthors) == 0 && len(childParsed.Authors) == 0 && neuralChildProbes < maxNeuralChild &&
				(commonPrefHasAuthorSlot || strings.ContainsAny(rawName, "[【(（") || len([]rune(stem)) >= 8) {
				childParsed = ParseSeriesHybrid(rawName, "")
				neuralChildProbes++
			}
			for _, a := range childParsed.Authors {
				ak := NormalizeMatchKey(a)
				if len([]rune(ak)) < 2 || seriesTitleKeys[ak] {
					continue
				}
				if isNoiseBracket(a) || matchPublisher(a) != "" || editionRe.MatchString(a) || hasVolumeExtraKeyword(a, nil) {
					continue
				}
				probe.ExtraAuthors = appendUniqueText(probe.ExtraAuthors, a)
				if len(probe.ExtraAuthors) >= 6 {
					break
				}
			}
			if !isExtra {
				for _, ed := range childParsed.EditionHints {
					if fam := normalizeEditionFamily(ed); fam != "" && fam != editionFamilyDigital {
						probe.ExtraEditionHints = appendUniqueText(probe.ExtraEditionHints, ed)
					}
				}
			}
		}

		if isChapter {
			chapterFiles++
			if ch := extractMaxChapterNumber(stem); ch > maxChapter {
				maxChapter = ch
			}
			continue
		}

		hasExplicitVol := hasExplicitVolumeMarker(stemNoComplete)
		bookRangeVol := extractCollectionMaxVolume(rawName)
		if hasExplicitVol || bookRangeVol > 0 {
			explicitVolFiles++
		} else if vpBare3DigitNumRe.MatchString(stemNoComplete) {
			bare3DigitFiles++
		}

		if isExtra {
			continue
		}

		// Deduplicate across duplicate archive formats (e.g. "Vol.01.zip" + "Vol.01.epub").
		stemKey := strings.ToLower(strings.TrimSpace(stem))
		if stemKey != "" {
			distinctNonExtraStem[stemKey] = true
		}
		if bookRangeVol > maxRangeVol {
			maxRangeVol = bookRangeVol
		}
		if hasExplicitVol {
			if v := extractExplicitSingleVolume(stemNoComplete); v > 0 {
				distinctExplicitVols[v] = true
				if v > maxSingleExplicit {
					maxSingleExplicit = v
				}
			}
		}
	}

	probe.EpubRatio = float64(epubCount) / float64(len(bookNames))

	// Chapter-mode guard:
	// 1. >= 2 chapter-tagged files accounting for >= 50% of files (including "Vol.01 Ch.001"), OR
	// 2. >= 20 bare 3-4 digit numbered files (e.g. "001.zip".."060.zip") with zero explicit volume markers.
	if chapterFiles >= 2 && float64(chapterFiles)/float64(len(bookNames)) >= 0.5 {
		probe.IsChapterMode = true
		probe.MaxChapter = maxChapter
		probe.MaxExplicitVol = 0
		probe.NetVolumeCount = 0
		return probe
	}
	if explicitVolFiles == 0 && maxRangeVol == 0 && bare3DigitFiles >= 20 && float64(bare3DigitFiles)/float64(len(bookNames)) >= 0.7 {
		probe.IsChapterMode = true
		probe.MaxChapter = bare3DigitFiles
		probe.MaxExplicitVol = 0
		probe.NetVolumeCount = 0
		return probe
	}

	maxVol := maxRangeVol
	if len(bookNames) >= 2 && maxSingleExplicit > maxVol {
		maxVol = maxSingleExplicit
	}
	probe.MaxExplicitVol = maxVol

	if len(bookNames) == 1 && maxRangeVol == 0 {
		probe.NetVolumeCount = 1
		return probe
	}
	if explicitVolFiles > 0 || maxRangeVol > 0 {
		// When explicit volume markers or collection ranges exist, use the deduplicated
		// explicit volume count / upper bound instead of raw file count (ignores duplicate
		// formats and unmarked loose files).
		probe.NetVolumeCount = max(len(distinctExplicitVols), maxVol)
		return probe
	}
	probe.NetVolumeCount = len(distinctNonExtraStem)
	if probe.NetVolumeCount == 0 && probe.ExplicitCompleteVols > 0 {
		probe.NetVolumeCount = probe.ExplicitCompleteVols
	}
	return probe
}

// extractCollectionMaxVolume extracts the upper volume number from collection/range
// or total-volume tags such as "01-14完", "Vol.1-12", "第01-10卷", "全14卷", "[14完]".
// It avoids matching chapter ranges, dates, years, or resolution strings.
func extractCollectionMaxVolume(raw string) int {
	stem := normalizeVolumeText(StripArchiveExt(raw))
	if stem == "" {
		return 0
	}
	// Strip date/resolution/year noise before scanning volume ranges.
	cleaned := vmDateNoiseRe.ReplaceAllString(stem, " ")
	cleaned = vmResNoiseRe.ReplaceAllString(cleaned, " ")
	cleaned = vmYearWordRe.ReplaceAllString(cleaned, " ")

	best := 0
	consider := func(v int) {
		if v >= 1 && v <= 300 && v > best {
			best = v
		}
	}
	considerRange := func(loStr, hiStr string) {
		lo, err1 := strconv.Atoi(loStr)
		hi, err2 := strconv.Atoi(hiStr)
		if err1 == nil && err2 == nil && lo >= 1 && hi > lo && hi <= 300 {
			consider(hi)
		}
	}

	for _, m := range vpRangeVolMarkerRe.FindAllStringSubmatch(cleaned, -1) {
		if m[1] != "" && m[2] != "" {
			considerRange(m[1], m[2])
		}
		if m[3] != "" && m[4] != "" {
			considerRange(m[3], m[4])
		}
	}
	for _, m := range vpRangeBracketRe.FindAllStringSubmatch(cleaned, -1) {
		considerRange(m[1], m[2])
	}
	for _, m := range vpRangeCompleteRe.FindAllStringSubmatch(cleaned, -1) {
		considerRange(m[1], m[2])
	}
	for _, m := range vpTotalAllCJKRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpTotalAllCJKWordRe.FindAllStringSubmatch(cleaned, -1) {
		if v, ok := parseChineseNumeral(m[1]); ok {
			consider(v)
		}
	}
	for _, m := range vpTotalAllBracketRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpSingleCompleteBrRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpSingleCompleteCkRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpTrailingBareCompRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	return best
}

// extractExplicitCompleteVolumes extracts an explicit completed total volume count
// declared in seriesName (e.g. "[7完]", "[6完]", "[31完]", "[21全+1]", "[全13册]",
// "[28卷全]", "[01-14完]", "[Vol.01-Vol.18][完结]"). Returns (0, false) whenever an
// incomplete marker ("[6卷未]", "[未完]") is present or no explicit completion count exists.
func extractExplicitCompleteVolumes(seriesName string) (int, bool) {
	if hasIncompleteVolumeMarker(seriesName) {
		return 0, false
	}
	stem := normalizeVolumeText(StripArchiveExt(seriesName))
	if stem == "" {
		return 0, false
	}
	cleaned := editionRe.ReplaceAllString(stem, " ")
	cleaned = vmDateNoiseRe.ReplaceAllString(cleaned, " ")
	cleaned = vmResNoiseRe.ReplaceAllString(cleaned, " ")
	cleaned = vmYearWordRe.ReplaceAllString(cleaned, " ")
	cleaned = latinPartNumRe.ReplaceAllString(cleaned, " ")
	cleaned = cjkPartNumRe.ReplaceAllString(cleaned, " ")

	best := 0
	consider := func(v int) {
		if v >= 1 && v <= 300 && v > best {
			best = v
		}
	}
	considerRange := func(loStr, hiStr string) {
		lo, err1 := strconv.Atoi(loStr)
		hi, err2 := strconv.Atoi(hiStr)
		if err1 == nil && err2 == nil && lo >= 1 && hi > lo && hi <= 300 {
			consider(hi)
		}
	}

	for _, m := range vpRangeDoneBracketRe.FindAllStringSubmatch(cleaned, -1) {
		considerRange(m[1], m[2])
	}
	for _, m := range vpRangeDoneInlineRe.FindAllStringSubmatch(cleaned, -1) {
		considerRange(m[1], m[2])
	}
	for _, m := range vpRangeVolDoneRe.FindAllStringSubmatch(cleaned, -1) {
		considerRange(m[1], m[2])
	}
	for _, m := range vpTotalAllCJKRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpTotalAllCJKWordRe.FindAllStringSubmatch(cleaned, -1) {
		if v, ok := parseChineseNumeral(m[1]); ok {
			consider(v)
		}
	}
	for _, m := range vpTotalAllBracketRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpSingleCompleteBrRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpSingleCompleteCkRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	for _, m := range vpTrailingBareCompRe.FindAllStringSubmatch(cleaned, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			consider(v)
		}
	}
	if vpSingleOneVolBrRe.MatchString(cleaned) {
		consider(1)
	}
	if best == 0 && vpStandaloneDoneBrRe.MatchString(cleaned) {
		for _, m := range vpRangeVolMarkerRe.FindAllStringSubmatch(cleaned, -1) {
			if m[1] != "" && m[2] != "" {
				considerRange(m[1], m[2])
			}
			if m[3] != "" && m[4] != "" {
				considerRange(m[3], m[4])
			}
		}
	}
	if best > 0 {
		return best, true
	}
	return 0, false
}

// extractExplicitSingleVolume extracts an integer volume number ONLY when an explicit
// volume marker (第X卷 / Vol.X / vX) is present, avoiding false positives on numeric titles.
func extractExplicitSingleVolume(stemNoComplete string) int {
	cleaned := vmDateNoiseRe.ReplaceAllString(stemNoComplete, " ")
	cleaned = vmResNoiseRe.ReplaceAllString(cleaned, " ")
	for _, re := range []*regexp.Regexp{vmCJKVolRe, vmVolWordPrefixRe, vmVLetterPrefixRe} {
		if m := re.FindStringSubmatch(cleaned); len(m) >= 2 {
			if f, err := strconv.ParseFloat(m[1], 64); err == nil && f >= 1 && f <= 300 && f == math.Trunc(f) {
				return int(f)
			}
		}
	}
	if v, ok := matchCJKChineseVol(cleaned); ok && v >= 1 && v <= 300 && v == math.Trunc(v) {
		return int(v)
	}
	return 0
}

func hasIncompleteVolumeMarker(seriesName string) bool {
	stem := normalizeVolumeText(StripArchiveExt(seriesName))
	if stem == "" {
		return false
	}
	cleaned := vmDateNoiseRe.ReplaceAllString(stem, " ")
	cleaned = vmResNoiseRe.ReplaceAllString(cleaned, " ")
	cleaned = vmYearWordRe.ReplaceAllString(cleaned, " ")
	return vpIncompleteMarkerRe.MatchString(cleaned)
}

func extractMaxChapterNumber(stem string) int {
	cleaned := vmSeriesCompleteBracketRe.ReplaceAllString(stem, " ")
	cleaned = vmUnbracketedTotalVolRe.ReplaceAllString(cleaned, " ")
	best := 0
	for _, m := range vpChapterRangeNumRe.FindAllStringSubmatch(cleaned, -1) {
		for _, idx := range []int{1, 2, 3, 4} {
			if idx < len(m) && m[idx] != "" {
				if v, err := strconv.Atoi(m[idx]); err == nil && v >= 1 && v <= 50000 && v > best {
					best = v
				}
			}
		}
	}
	return best
}

// commonBookPrefixSuffix computes the longest common prefix and suffix (in runes)
// across archive-extension-stripped child book filenames in O(N) time (< 0.05 ms).
// Used by analyzeSeriesVolumeProbeWithParsed to throttle redundant neural Head A
// invocations on structurally identical volume lists.
func commonBookPrefixSuffix(bookNames []string) (string, string) {
	if len(bookNames) < 2 {
		return "", ""
	}
	sampleLimit := min(len(bookNames), 32)
	var pref, suff []rune
	initialized := false
	for i := 0; i < sampleLimit; i++ {
		stem := strings.TrimSpace(StripArchiveExt(bookNames[i]))
		if stem == "" {
			continue
		}
		r := []rune(stem)
		if !initialized {
			pref = r
			suff = r
			initialized = true
			continue
		}
		pLen := min(len(pref), len(r))
		j := 0
		for j < pLen && pref[j] == r[j] {
			j++
		}
		pref = pref[:j]

		sLen := min(len(suff), len(r))
		k := 0
		for k < sLen && suff[len(suff)-1-k] == r[len(r)-1-k] {
			k++
		}
		suff = suff[len(suff)-k:]
		if len(pref) == 0 && len(suff) == 0 {
			break
		}
	}
	return string(pref), string(suff)
}
