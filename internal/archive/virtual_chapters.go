// Zero-decompression Layout A multi-subfolder virtual chapter analyzer for ZIP/CBZ and non-solid RAR/CBR.
// Strictly ignores nested archives (.zip/.cbz/.rar/.cbr/.7z/.cb7), solid RAR, PDF, and EPUB.
// INVARIANT(§5.17)

package archive

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	minVirtualChaptersPerPack  = 2
	minImagesPerVirtualChapter = 2
)

// VirtualChapterCandidate describes one contiguous subfolder chapter discovered in an archive directory header.
type VirtualChapterCandidate struct {
	ChapterIndex int
	FolderPrefix string
	Title        string
	NumberLabel  string
	NumberSort   float64
	StartPage    int
	PageCount    int
}

// VirtualChaptersAnalysis is the result of Layout A directory inspection.
type VirtualChaptersAnalysis struct {
	State      string
	Chapters   []VirtualChapterCandidate
	TotalPages int
}

// ToDatabaseInputs converts analysis chapters into database persistence records.
func (a VirtualChaptersAnalysis) ToDatabaseInputs() []database.VirtualChapterInput {
	if a.State != database.VirtualChaptersStateParsed || len(a.Chapters) < minVirtualChaptersPerPack {
		return nil
	}
	out := make([]database.VirtualChapterInput, len(a.Chapters))
	for i, ch := range a.Chapters {
		out[i] = database.VirtualChapterInput{
			ChapterIndex: ch.ChapterIndex,
			FolderPrefix: ch.FolderPrefix,
			Title:        ch.Title,
			NumberLabel:  ch.NumberLabel,
			NumberSort:   ch.NumberSort,
			StartPage:    ch.StartPage,
			PageCount:    ch.PageCount,
		}
	}
	return out
}

// CanHaveVirtualChapters reports whether book's archive extension is eligible for Layout A
// multi-subfolder virtual chapter parsing (strictly ZIP/CBZ and RAR/CBR; excludes PDF/EPUB/7z).
func CanHaveVirtualChapters(book database.Book) bool {
	if IsPDF(book.Name) || IsEPUB(book.Name) {
		return false
	}
	switch archiveFormat(book.Name) {
	case formatZIP, formatRAR:
		return true
	default:
		return false
	}
}

// InspectVirtualChapters reads only the archive's central directory / file header metadata
// (zero image decompression) and classifies the archive as either 'parsed' (>= 2 valid image
// subfolders) or 'single'. Solid RAR, PDF, EPUB, and virtual remote mounts return 'single'.
func (s *Service) InspectVirtualChapters(ctx context.Context, book database.Book) (VirtualChaptersAnalysis, error) {
	if s == nil {
		return VirtualChaptersAnalysis{State: database.VirtualChaptersStateSingle}, nil
	}
	if _, isVirtual, vErr := s.resolveVirtualLibrary(ctx, book); vErr != nil {
		return VirtualChaptersAnalysis{}, vErr
	} else if isVirtual {
		return VirtualChaptersAnalysis{State: database.VirtualChaptersStateSingle}, nil
	}
	if !CanHaveVirtualChapters(book) {
		return VirtualChaptersAnalysis{State: database.VirtualChaptersStateSingle}, nil
	}
	pages, err := s.ListPages(WithoutComicInfoCaching(WithPhysicalArchiveOnly(ctx)), book)
	if err != nil {
		if isNonSplittableArchiveError(err) {
			return VirtualChaptersAnalysis{State: database.VirtualChaptersStateSingle}, nil
		}
		return VirtualChaptersAnalysis{}, err
	}
	return AnalyzeVirtualChaptersFromPages(pages), nil
}

func isNonSplittableArchiveError(err error) bool {
	return errors.Is(err, ErrSolidRAR) ||
		errors.Is(err, ErrUnsupportedArchive) ||
		errors.Is(err, ErrEPUBReflowUnsupported) ||
		errors.Is(err, ErrEPUBDRMUnsupported) ||
		errors.Is(err, ErrEncryptedPDF) ||
		errors.Is(err, ErrVirtualRemoteBook)
}

type validArchiveImageItem struct {
	pageNum int
	segs    []string
}

type chapterFolderBucket struct {
	folder       string
	folderPrefix string
	pages        []int
}

// AnalyzeVirtualChaptersFromPages classifies an already-listed natural-order page list using Layout A:
// strips the unique common ancestor directory prefix across directory-backed images, groups by
// first-level subfolder, filters noise/hidden/<2-image folders, and validates strict page contiguity.
func AnalyzeVirtualChaptersFromPages(pages []PageEntry) VirtualChaptersAnalysis {
	single := VirtualChaptersAnalysis{
		State:      database.VirtualChaptersStateSingle,
		TotalPages: len(pages),
	}
	if len(pages) < minVirtualChaptersPerPack*minImagesPerVirtualChapter {
		return single
	}
	if !isSplittablePageFormat(pages[0].Format) {
		return single
	}
	items := collectValidArchiveImageItems(pages)
	if len(items) < minVirtualChaptersPerPack*minImagesPerVirtualChapter {
		return single
	}
	common := longestCommonSubdirPrefix(items)
	buckets := groupImageItemsByFirstSubfolder(items, common)
	valid := selectContiguousChapterBuckets(buckets)
	if len(valid) < minVirtualChaptersPerPack {
		return single
	}
	slices.SortFunc(valid, func(a, b *chapterFolderBucket) int {
		return a.pages[0] - b.pages[0]
	})
	chapters := buildVirtualChapterCandidates(valid)
	return VirtualChaptersAnalysis{
		State:      database.VirtualChaptersStateParsed,
		Chapters:   chapters,
		TotalPages: len(pages),
	}
}

func isSplittablePageFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", formatZIP, formatRAR:
		return true
	default:
		return false
	}
}

func collectValidArchiveImageItems(pages []PageEntry) []validArchiveImageItem {
	items := make([]validArchiveImageItem, 0, len(pages))
	for i, p := range pages {
		pageNum := p.Number
		if pageNum < 1 {
			pageNum = i + 1
		}
		segs, ok := parseValidArchiveImagePath(p.Name)
		if !ok {
			continue
		}
		items = append(items, validArchiveImageItem{pageNum: pageNum, segs: segs})
	}
	return items
}

func parseValidArchiveImagePath(raw string) ([]string, bool) {
	clean := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	parts := strings.Split(clean, "/")
	segs := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return nil, false
		}
		segs = append(segs, part)
	}
	if len(segs) == 0 {
		return nil, false
	}
	for _, dir := range segs[:len(segs)-1] {
		if strings.EqualFold(dir, "__MACOSX") || strings.HasPrefix(dir, ".") {
			return nil, false
		}
	}
	base := segs[len(segs)-1]
	lowerBase := strings.ToLower(base)
	if strings.HasPrefix(base, "._") || strings.HasPrefix(base, ".") ||
		lowerBase == ".ds_store" || lowerBase == "thumbs.db" {
		return nil, false
	}
	// Strictly require a valid image extension; nested archives (.zip/.cbz/.rar/.cbr/.7z/.cb7) are ignored.
	if MimeType(base) == "" {
		return nil, false
	}
	return segs, true
}

// longestCommonSubdirPrefix computes the longest directory prefix shared by all items
// residing in at least one directory (ignoring root-level loose files such as cover.jpg).
func longestCommonSubdirPrefix(items []validArchiveImageItem) []string {
	var common []string
	initialized := false
	for _, item := range items {
		if len(item.segs) < 2 {
			continue
		}
		dirs := item.segs[:len(item.segs)-1]
		if !initialized {
			common = append([]string(nil), dirs...)
			initialized = true
			continue
		}
		limit := min(len(common), len(dirs))
		matched := 0
		for matched < limit && strings.EqualFold(common[matched], dirs[matched]) {
			matched++
		}
		common = common[:matched]
		if len(common) == 0 {
			break
		}
	}
	return common
}

func groupImageItemsByFirstSubfolder(items []validArchiveImageItem, common []string) []*chapterFolderBucket {
	byKey := make(map[string]*chapterFolderBucket)
	order := make([]*chapterFolderBucket, 0)
	minDepth := len(common) + 2 // common prefix + subfolder + filename
	for _, item := range items {
		if len(item.segs) < minDepth {
			continue
		}
		folder := item.segs[len(common)]
		key := strings.ToLower(folder)
		bucket := byKey[key]
		if bucket == nil {
			prefixSegs := make([]string, 0, len(common)+1)
			prefixSegs = append(prefixSegs, common...)
			prefixSegs = append(prefixSegs, folder)
			bucket = &chapterFolderBucket{
				folder:       folder,
				folderPrefix: strings.Join(prefixSegs, "/"),
			}
			byKey[key] = bucket
			order = append(order, bucket)
		}
		bucket.pages = append(bucket.pages, item.pageNum)
	}
	return order
}

func selectContiguousChapterBuckets(buckets []*chapterFolderBucket) []*chapterFolderBucket {
	valid := make([]*chapterFolderBucket, 0, len(buckets))
	for _, b := range buckets {
		if len(b.pages) < minImagesPerVirtualChapter {
			continue
		}
		slices.Sort(b.pages)
		for i := 1; i < len(b.pages); i++ {
			if b.pages[i] != b.pages[i-1]+1 {
				// Any >=2-image folder with a page gap or cross-folder interleaving
				// must fall back the entire pack to 'single' instead of silently dropping chapters.
				return nil
			}
		}
		valid = append(valid, b)
	}
	if len(valid) < minVirtualChaptersPerPack {
		return nil
	}
	slices.SortFunc(valid, func(a, b *chapterFolderBucket) int {
		if a.pages[0] != b.pages[0] {
			return a.pages[0] - b.pages[0]
		}
		return a.pages[len(a.pages)-1] - b.pages[len(b.pages)-1]
	})
	for i := 1; i < len(valid); i++ {
		prevEnd := valid[i-1].pages[len(valid[i-1].pages)-1]
		if valid[i].pages[0] <= prevEnd {
			return nil
		}
	}
	return valid
}

var (
	reExplicitChapterNum = regexp.MustCompile(`(?i)(?:第\s*(\d+(?:\.\d+)?)\s*[话話回章卷集册冊部篇]|(?:ch(?:apter)?|ep(?:isode)?|c)\s*[._#\-\s]*(\d+(?:\.\d+)?))`)
	reGenericNumber      = regexp.MustCompile(`(\d+(?:\.\d+)?)`)
)

func extractChapterNumber(folder string) (label string, sortVal float64, ok bool) {
	if m := reExplicitChapterNum.FindStringSubmatch(folder); len(m) >= 3 {
		raw := m[1]
		if raw == "" {
			raw = m[2]
		}
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			return strconv.FormatFloat(v, 'f', -1, 64), v, true
		}
	}
	matches := reGenericNumber.FindAllStringSubmatch(folder, -1)
	if len(matches) == 0 {
		return "", 0, false
	}
	raw := matches[len(matches)-1][1]
	if v, err := strconv.ParseFloat(raw, 64); err == nil {
		return strconv.FormatFloat(v, 'f', -1, 64), v, true
	}
	return "", 0, false
}

func buildVirtualChapterCandidates(buckets []*chapterFolderBucket) []VirtualChapterCandidate {
	out := make([]VirtualChapterCandidate, len(buckets))
	allExtracted := true
	monotonic := true
	var prevSort float64
	for i, b := range buckets {
		chapIdx := i + 1
		title := strings.TrimSpace(b.folder)
		label, numSort, ok := extractChapterNumber(title)
		if !ok {
			allExtracted = false
			label = strconv.Itoa(chapIdx)
			numSort = float64(chapIdx)
		} else if i > 0 && numSort <= prevSort {
			monotonic = false
		}
		prevSort = numSort
		out[i] = VirtualChapterCandidate{
			ChapterIndex: chapIdx,
			FolderPrefix: b.folderPrefix,
			Title:        title,
			NumberLabel:  label,
			NumberSort:   numSort,
			StartPage:    b.pages[0],
			PageCount:    len(b.pages),
		}
	}
	if !allExtracted || !monotonic {
		for i := range out {
			out[i].NumberSort = float64(out[i].ChapterIndex)
		}
	}
	return out
}
