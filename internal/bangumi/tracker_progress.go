package bangumi

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const trackerNumber = `\d+(?:\.\d+)?`

var (
	trackerCJKVolumeRe   = regexp.MustCompile(`第?\s*(` + trackerNumber + `)(?:\s*[-~～]\s*(` + trackerNumber + `))?\s*[卷册冊集巻]`)
	trackerLatinVolumeRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:volume|vol|v)\.?[\s_-]*(` + trackerNumber + `)(?:\s*[-~～]\s*(?:(?:volume|vol|v)\.?)?[\s_]*(` + trackerNumber + `))?`)
	trackerVolumePartRe  = regexp.MustCompile(`(上|中|下)[卷册冊巻](?:$|[\s_\-()（）\[\]【】])|(前篇|后篇)$`)

	trackerCJKChapterRe     = regexp.MustCompile(`第?\s*(` + trackerNumber + `)(?:\s*[-~～]\s*(` + trackerNumber + `))?\s*[话話回]`)
	trackerChineseChapterRe = regexp.MustCompile(`第?\s*([一二三四五六七八九十百零〇]+)\s*[话話回]`)
	trackerLatinChapterRe   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:chapter|chap|ch|episode|ep)\.?[\s_-]*(` + trackerNumber + `)(?:\s*[-~～]\s*(?:(?:chapter|chap|ch|episode|ep)\.?)?[\s_]*(` + trackerNumber + `))?`)

	trackerBareRangeRe    = regexp.MustCompile(`(?:^|[\s_#.(（\[【-])(` + trackerNumber + `)\s*[-~～]\s*#?\s*(` + trackerNumber + `)(?:$|[\s)）\]】]|完)`)
	trackerCircledRangeRe = regexp.MustCompile(`([①-⑳㉑-㉟㊱-㊿])\s*[-~～]\s*([①-⑳㉑-㉟㊱-㊿])`)
	trackerLeadingNumRe   = regexp.MustCompile(`^(#?` + trackerNumber + `)(?:\s+|[_-]|:\s+)`)

	trackerSeriesChaptersRe = regexp.MustCompile(`(?:\d+\s*[-~～]\s*\d+\s*[话話回]|全\s*\d+\s*[话話回]|第?\s*\d+\s*[话話回]|连载话|连载版|\[连载\]|【连载】)`)
	trackerSeriesVolumesRe  = regexp.MustCompile(`(?i)(?:第?\s*\d+(?:\s*[-~～]\s*\d+)?\s*[卷册冊集巻]|单行本|[卷册]版|(?:^|[^a-z0-9])vol(?:ume)?(?:\.|[\s_-]*\d|$))`)
	trackerSeriesEndRe      = regexp.MustCompile(`完结|最终[话回]|大结局|全\s*\d+\s*[话話回]`)
	trackerChapterEndRe     = regexp.MustCompile(`(?i)[0-9一二三四五六七八九十百零〇]\s*[话話回]?\s*(?:完|[\[【(（]\s*(?:完|end|fin)\s*[\]】)）]|(?:end|fin)\b)\s*(?:[\]】)）]|$|[\[【(（])`)
)

type trackerBookKind uint8

const (
	trackerVolume trackerBookKind = iota
	trackerChapter
	trackerExtra
	trackerBareNumber
)

type trackerBookProgress struct {
	kind      trackerBookKind
	number    float64
	part      string
	seriesEnd bool
}

func desiredTrackerProgress(snap database.BangumiTrackerSeriesSnapshot, explicitSeriesComplete bool) (collectionType, volume, episode int) {
	totalVolumes, totalEpisodes := trackerKnownCount(snap.TotalBookCount), trackerKnownCount(snap.TotalEpisodeCount)
	if snap.OneShot {
		if snap.AllCompleted {
			return CollectionTypeCollect, 1, 0
		}
		return CollectionTypeDoing, 1, 0
	}

	matchBooks := make([]VolumeMatchBook, len(snap.Books))
	for i, book := range snap.Books {
		matchBooks[i] = VolumeMatchBook{BookID: book.BookID, Name: book.Name}
	}
	ignoredExtras := detectIgnoredExtraKeywords(matchBooks, nil)
	for _, keyword := range collectExtraKeywords(normalizeVolumeText(snap.SeriesName)) {
		ignoredExtras[keyword] = true
	}

	seriesText := normalizeVolumeText(strings.TrimSpace(snap.SeriesName + " " + snap.SeriesRelativePath))
	suwayomiBareChapters := snap.TreatBareNumbersAsChapters ||
		providercap.Spec(snap.ProviderType).BareNumberChapterAsEpisode

	books := make([]trackerBookProgress, len(snap.Books))
	bareCount, maxBare, lowerPart := 0, 0, 2.0
	if len(books) >= 3 {
		lowerPart = 3
	}
	for i, book := range snap.Books {
		progress := classifyTrackerBook(book, ignoredExtras, book.IsSuwayomiChapter || suwayomiBareChapters)
		books[i] = progress
		if progress.kind == trackerBareNumber {
			bareCount++
			maxBare = max(maxBare, int(progress.number))
		}
		if progress.part == "中" {
			lowerPart = 3
		}
	}

	bareAreChapters := suwayomiBareChapters ||
		(trackerSeriesChaptersRe.MatchString(seriesText) && !trackerSeriesVolumesRe.MatchString(seriesText))
	if !bareAreChapters && totalVolumes > 0 {
		// Subtract or divide the local values to keep the comparisons within int range.
		bareAreChapters = bareCount > totalVolumes && (bareCount-totalVolumes >= 3 || maxBare/2 >= totalVolumes) ||
			bareCount <= totalVolumes && maxBare/2 >= totalVolumes && maxBare-totalVolumes >= 5
	}

	volumeOrdinal, highestChapter := 0, -1.0
	lastChapterEndsSeries := false
	for i, book := range books {
		if book.kind == trackerBareNumber {
			if bareAreChapters || snap.Books[i].IsSuwayomiChapter {
				book.kind = trackerChapter
			} else {
				book.kind = trackerVolume
			}
		}
		switch book.kind {
		case trackerVolume:
			volumeOrdinal++
			if !snap.Books[i].Completed {
				continue
			}
			if book.part == "后篇" {
				book.part = "下"
			}
			if book.part != "" {
				book.number, _ = partKindToNumber(book.part, lowerPart)
			}
			if book.number <= 0 {
				book.number = float64(volumeOrdinal)
			}
			volume = max(volume, int(book.number))
		case trackerChapter:
			if book.number > highestChapter {
				highestChapter, lastChapterEndsSeries = book.number, book.seriesEnd
			} else if book.number == highestChapter {
				lastChapterEndsSeries = lastChapterEndsSeries || book.seriesEnd
			}
			if snap.Books[i].Completed {
				episode = max(episode, int(math.Floor(book.number)))
			}
		}
	}
	if totalVolumes > 0 {
		volume = min(volume, totalVolumes)
	}
	if totalEpisodes > 0 {
		episode = min(episode, totalEpisodes)
	}

	collectionType = CollectionTypeDoing
	if snap.AllCompleted && strings.EqualFold(snap.SeriesStatus, "ENDED") {
		switch {
		case volumeOrdinal > 0 && (totalVolumes == 0 || volume >= totalVolumes):
			collectionType = CollectionTypeCollect
		case volumeOrdinal == 0 && highestChapter >= 0 &&
			(totalEpisodes > 0 && episode >= totalEpisodes ||
				hasTrackerSeriesEnd(seriesText) || lastChapterEndsSeries || totalVolumes == 0 || explicitSeriesComplete):
			collectionType = CollectionTypeCollect
		}
	}
	return collectionType, volume, episode
}

func classifyTrackerBook(book database.BangumiTrackerBookEntry, ignoredExtras map[string]bool, isSuwayomi bool) trackerBookProgress {
	stem := normalizeVolumeText(stripArchiveExt(book.Name))
	title := normalizeVolumeText(book.MetaTitle)
	surfaces := [2]string{stem, title}

	for _, name := range surfaces {
		if n, ok := trackerMarkerNumber(name, trackerCJKVolumeRe, trackerLatinVolumeRe); ok {
			return trackerBookProgress{kind: trackerVolume, number: n}
		}
		if n, ok := matchCJKChineseVol(name); ok {
			return trackerBookProgress{kind: trackerVolume, number: n}
		}
	}
	if !isSuwayomi {
		for _, name := range surfaces {
			part := extractPartKind(name)
			if part == "" {
				if m := trackerVolumePartRe.FindStringSubmatch(name); m != nil {
					part = firstNonEmpty(m[1], m[2])
				}
			}
			if part != "" {
				return trackerBookProgress{kind: trackerVolume, part: part}
			}
		}
	}
	metaNumber := trackerBareNumberValue(normalizeVolumeText(book.MetaNumber))
	if book.BgmSubjectID > 0 {
		return trackerBookProgress{kind: trackerVolume, number: metaNumber}
	}

	seriesEnd := hasTrackerSeriesEnd(stem) || hasTrackerSeriesEnd(title) ||
		trackerChapterEndRe.MatchString(stem) || trackerChapterEndRe.MatchString(title)
	for _, name := range surfaces {
		if n, ok := trackerMarkerNumber(name, trackerCJKChapterRe, trackerLatinChapterRe); ok {
			return trackerBookProgress{kind: trackerChapter, number: n, seriesEnd: seriesEnd}
		}
		if m := trackerChineseChapterRe.FindStringSubmatch(name); m != nil {
			if n, ok := trackerChineseChapterNumber(m[1]); ok {
				return trackerBookProgress{kind: trackerChapter, number: float64(n), seriesEnd: seriesEnd}
			}
		}
	}
	if hasVolumeExtraKeyword(stem, ignoredExtras) {
		return trackerBookProgress{kind: trackerExtra}
	}
	for _, name := range surfaces {
		if n := trackerBareNumberValue(name); n > 0 {
			return trackerBookProgress{kind: trackerBareNumber, number: n, seriesEnd: seriesEnd}
		}
	}
	if metaNumber > 0 {
		return trackerBookProgress{kind: trackerBareNumber, number: metaNumber, seriesEnd: seriesEnd}
	}
	if isSuwayomi {
		ep := 0.0
		if !math.IsNaN(book.EffectiveNumberSort) && !math.IsInf(book.EffectiveNumberSort, 0) && book.EffectiveNumberSort > 0 {
			ep = book.EffectiveNumberSort
		}
		return trackerBookProgress{kind: trackerChapter, number: ep, seriesEnd: seriesEnd}
	}
	return trackerBookProgress{kind: trackerVolume}
}

func trackerKnownCount(n *int) int {
	if n == nil {
		return 0
	}
	return max(0, *n)
}

func trackerMarkerNumber(text string, patterns ...*regexp.Regexp) (float64, bool) {
	for _, pattern := range patterns {
		if m := pattern.FindStringSubmatch(text); m != nil {
			return parseTrackerNumber(firstNonEmpty(m[2], m[1]))
		}
	}
	return 0, false
}

func parseTrackerNumber(text string) (float64, bool) {
	n, err := strconv.ParseFloat(text, 64)
	return n, err == nil && n >= 0 && n < float64(math.MaxInt)
}

func trackerBareNumberValue(text string) float64 {
	n, hasNumber, _ := extractVolumeAndPart(text, true)
	if !hasNumber {
		noBrackets := strings.TrimSpace(squareBracketRe.ReplaceAllString(text, " "))
		if m := vmLeadingPureNumRe.FindStringSubmatch(text); m != nil {
			n, hasNumber = parseTrackerNumber(m[1])
		} else if m := trackerLeadingNumRe.FindStringSubmatch(text); m != nil {
			n, hasNumber = parseVolumeCandidate(m[1])
		} else if noBrackets != "" && noBrackets != text {
			if m := vmLeadingPureNumRe.FindStringSubmatch(noBrackets); m != nil {
				n, hasNumber = parseTrackerNumber(m[1])
			} else if m := trackerLeadingNumRe.FindStringSubmatch(noBrackets); m != nil {
				n, hasNumber = parseVolumeCandidate(m[1])
			}
		}
		if !hasNumber {
			n, hasNumber = parseVolumeCandidate(text)
		}
	}
	if !hasNumber {
		return 0
	}
	if _, isRange, _ := extractCircledVolume(text); isRange {
		matches := trackerCircledRangeRe.FindAllStringSubmatch(text, -1)
		if len(matches) > 0 {
			r, _ := utf8.DecodeRuneInString(matches[len(matches)-1][2])
			upper, _ := parseCircledDigit(r)
			return float64(upper)
		}
	}
	cleaned := vmDateNoiseRe.ReplaceAllString(text, " ")
	cleaned = vmResNoiseRe.ReplaceAllString(cleaned, " ")
	for _, m := range trackerBareRangeRe.FindAllStringSubmatch(cleaned, -1) {
		if lower, ok := parseTrackerNumber(m[1]); ok && lower == n {
			if upper, ok := parseTrackerNumber(m[2]); ok {
				return upper
			}
		}
	}
	return n
}

func trackerChineseChapterNumber(text string) (int, bool) {
	if text == "零" || text == "〇" {
		return 0, true
	}
	before, after, hasHundred := strings.Cut(text, "百")
	if !hasHundred {
		return parseChineseNumeral(text)
	}
	hundreds := 1
	if before != "" {
		n, ok := parseChineseNumeral(before)
		if !ok || n >= 10 {
			return 0, false
		}
		hundreds = n
	}
	after = strings.TrimLeft(after, "零〇")
	if after == "" {
		return hundreds * 100, true
	}
	n, ok := parseChineseNumeral(after)
	return hundreds*100 + n, ok
}

func hasTrackerSeriesEnd(text string) bool {
	text = strings.ReplaceAll(text, "未完结", "")
	return trackerSeriesEndRe.MatchString(text)
}
