package extmeta

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	ComicInfoScopeEditedOnly = "edited_only"
	ComicInfoScopeAllScraped = "all_scraped"

	comicInfoXMLHeader       = "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n"
	comicInfoSeriesBatchSize = 100
	comicInfoMaxSegmentBytes = 180
)

// NormalizeComicInfoExportScope validates and normalizes the ComicInfo export scope.
func NormalizeComicInfoExportScope(raw string) (string, error) {
	scope := strings.ToLower(strings.TrimSpace(raw))
	if scope == "" {
		return ComicInfoScopeEditedOnly, nil
	}
	switch scope {
	case ComicInfoScopeEditedOnly, ComicInfoScopeAllScraped:
		return scope, nil
	default:
		return "", fmt.Errorf("%w: unsupported ComicInfo export scope %q", ErrInvalidConfig, raw)
	}
}

// ComicInfoBuildInput holds merged series + volume metadata for rendering ComicInfo.xml.
type ComicInfoBuildInput struct {
	Series           string
	SeriesSort       string
	LocalizedSeries  string
	Title            string
	Number           string
	Volume           string
	Count            *int
	Summary          string
	Publisher        string
	LanguageISO      string
	ReleaseDate      string
	Authors          []database.Author
	Genres           []string
	Tags             []string
	Links            []database.Link
	AgeRating        *int
	IsNSFW           bool
	ReadingDirection string
	ISBN             string
	SeriesGroup      string
	StoryArc         string
	StoryArcNumber   string
	PageCount        int
}

type comicInfoXMLExportDoc struct {
	XMLName          xml.Name `xml:"ComicInfo"`
	XmlnsXSD         string   `xml:"xmlns:xsd,attr"`
	XmlnsXSI         string   `xml:"xmlns:xsi,attr"`
	Title            string   `xml:"Title,omitempty"`
	Series           string   `xml:"Series,omitempty"`
	SeriesSort       string   `xml:"SeriesSort,omitempty"`
	LocalizedSeries  string   `xml:"LocalizedSeries,omitempty"`
	Number           string   `xml:"Number,omitempty"`
	Volume           string   `xml:"Volume,omitempty"`
	Count            int      `xml:"Count,omitempty"`
	Summary          string   `xml:"Summary,omitempty"`
	Year             int      `xml:"Year,omitempty"`
	Month            int      `xml:"Month,omitempty"`
	Day              int      `xml:"Day,omitempty"`
	Publisher        string   `xml:"Publisher,omitempty"`
	LanguageISO      string   `xml:"LanguageISO,omitempty"`
	Manga            string   `xml:"Manga,omitempty"`
	ReadingDirection string   `xml:"ReadingDirection,omitempty"`
	Writer           string   `xml:"Writer,omitempty"`
	Penciller        string   `xml:"Penciller,omitempty"`
	Inker            string   `xml:"Inker,omitempty"`
	Colorist         string   `xml:"Colorist,omitempty"`
	Letterer         string   `xml:"Letterer,omitempty"`
	CoverArtist      string   `xml:"CoverArtist,omitempty"`
	Editor           string   `xml:"Editor,omitempty"`
	Translator       string   `xml:"Translator,omitempty"`
	Genre            string   `xml:"Genre,omitempty"`
	Tags             string   `xml:"Tags,omitempty"`
	Web              string   `xml:"Web,omitempty"`
	AgeRating        string   `xml:"AgeRating,omitempty"`
	GTIN             string   `xml:"GTIN,omitempty"`
	SeriesGroup      string   `xml:"SeriesGroup,omitempty"`
	StoryArc         string   `xml:"StoryArc,omitempty"`
	StoryArcNumber   string   `xml:"StoryArcNumber,omitempty"`
	PageCount        int      `xml:"PageCount,omitempty"`
}

// BuildComicInfoXML renders a standard ComicInfo 2.1 XML document using encoding/xml
// so special characters (& < > " ') are safely escaped and ParseComicInfoXML round-trips
// every core metadata field losslessly.
func BuildComicInfoXML(in ComicInfoBuildInput) ([]byte, error) {
	year, month, day := splitComicInfoReleaseDate(in.ReleaseDate)
	manga, readDir := formatComicInfoReadingDirection(in.ReadingDirection)
	ageRating := formatComicInfoAgeRating(in.AgeRating, in.IsNSFW)

	var (
		writers      []string
		pencillers   []string
		inkers       []string
		colorists    []string
		letterers    []string
		coverArtists []string
		editors      []string
		translators  []string
	)
	for _, a := range in.Authors {
		name := sanitizeXMLText(a.Name)
		if name == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(a.Role)) {
		case "penciller", "artist", "illustrator":
			pencillers = append(pencillers, name)
		case "inker":
			inkers = append(inkers, name)
		case "colorist":
			colorists = append(colorists, name)
		case "letterer":
			letterers = append(letterers, name)
		case "cover", "cover_artist", "coverartist":
			coverArtists = append(coverArtists, name)
		case "editor":
			editors = append(editors, name)
		case "translator":
			translators = append(translators, name)
		default:
			writers = append(writers, name)
		}
	}

	var genres []string
	for _, g := range in.Genres {
		if cleaned := sanitizeXMLText(g); cleaned != "" {
			genres = append(genres, cleaned)
		}
	}
	var tags []string
	for _, t := range in.Tags {
		if cleaned := sanitizeXMLText(t); cleaned != "" {
			tags = append(tags, cleaned)
		}
	}

	var safeWebURLs []string
	seenURLs := make(map[string]struct{})
	for _, l := range in.Links {
		safe := cleanSafeExternalURL(sanitizeXMLText(l.URL))
		if safe == "" {
			continue
		}
		if _, dup := seenURLs[safe]; dup {
			continue
		}
		seenURLs[safe] = struct{}{}
		safeWebURLs = append(safeWebURLs, safe)
	}

	count := 0
	if in.Count != nil && *in.Count > 0 {
		count = *in.Count
	}
	pageCount := 0
	if in.PageCount > 0 {
		pageCount = in.PageCount
	}

	doc := comicInfoXMLExportDoc{
		XmlnsXSD:         "http://www.w3.org/2001/XMLSchema",
		XmlnsXSI:         "http://www.w3.org/2001/XMLSchema-instance",
		Title:            sanitizeXMLText(in.Title),
		Series:           sanitizeXMLText(in.Series),
		SeriesSort:       sanitizeXMLText(in.SeriesSort),
		LocalizedSeries:  sanitizeXMLText(in.LocalizedSeries),
		Number:           cleanSentinels(sanitizeXMLText(in.Number)),
		Volume:           cleanSentinels(sanitizeXMLText(in.Volume)),
		Count:            count,
		Summary:          sanitizeXMLText(in.Summary),
		Year:             year,
		Month:            month,
		Day:              day,
		Publisher:        sanitizeXMLText(in.Publisher),
		LanguageISO:      sanitizeXMLText(in.LanguageISO),
		Manga:            manga,
		ReadingDirection: readDir,
		Writer:           strings.Join(dedupeStrings(writers), ", "),
		Penciller:        strings.Join(dedupeStrings(pencillers), ", "),
		Inker:            strings.Join(dedupeStrings(inkers), ", "),
		Colorist:         strings.Join(dedupeStrings(colorists), ", "),
		Letterer:         strings.Join(dedupeStrings(letterers), ", "),
		CoverArtist:      strings.Join(dedupeStrings(coverArtists), ", "),
		Editor:           strings.Join(dedupeStrings(editors), ", "),
		Translator:       strings.Join(dedupeStrings(translators), ", "),
		Genre:            strings.Join(dedupeStrings(genres), ", "),
		Tags:             strings.Join(dedupeStrings(tags), ", "),
		Web:              strings.Join(safeWebURLs, " "),
		AgeRating:        ageRating,
		GTIN:             sanitizeXMLText(in.ISBN),
		SeriesGroup:      sanitizeXMLText(in.SeriesGroup),
		StoryArc:         sanitizeXMLText(in.StoryArc),
		StoryArcNumber:   sanitizeXMLText(in.StoryArcNumber),
		PageCount:        pageCount,
	}

	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal ComicInfo.xml: %w", err)
	}
	out := make([]byte, 0, len(comicInfoXMLHeader)+len(body)+1)
	out = append(out, comicInfoXMLHeader...)
	out = append(out, body...)
	out = append(out, '\n')
	return out, nil
}

func sanitizeXMLText(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if r == 0x09 || r == 0x0A || r == 0x0D ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF) {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func splitComicInfoReleaseDate(raw string) (year, month, day int) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, 0
	}
	if idx := strings.IndexAny(s, "T "); idx > 0 {
		s = s[:idx]
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '-' || r == '/' || r == '.'
	})
	if len(parts) == 0 {
		return 0, 0, 0
	}
	y, err := strconv.Atoi(parts[0])
	if err != nil || y < 1 || y > 9999 {
		return 0, 0, 0
	}
	year = y
	if len(parts) >= 2 {
		m, err := strconv.Atoi(parts[1])
		if err != nil || m < 1 || m > 12 {
			return year, 0, 0
		}
		month = m
	}
	if len(parts) >= 3 && month > 0 {
		d, err := strconv.Atoi(parts[2])
		if err != nil || d < 1 || d > 31 {
			return year, month, 0
		}
		day = d
	}
	return year, month, day
}

func formatComicInfoReadingDirection(raw string) (manga, dir string) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "RIGHT_TO_LEFT", "RTL", "YESANDRIGHTTOLEFT", "YES":
		return "YesAndRightToLeft", "RightToLeft"
	case "LEFT_TO_RIGHT", "LTR", "NO":
		return "No", "LeftToRight"
	case "VERTICAL":
		// Keep Manga empty so mapComicInfoReadingDirection falls through to ReadingDirection.
		return "", "Vertical"
	case "WEBTOON":
		// Keep Manga empty so mapComicInfoReadingDirection falls through to ReadingDirection.
		return "", "Webtoon"
	default:
		return "", ""
	}
}

func formatComicInfoAgeRating(ageRating *int, isNSFW bool) string {
	if isNSFW {
		return "Adults Only 18+"
	}
	if ageRating == nil || *ageRating < 0 {
		return ""
	}
	switch *ageRating {
	case 0:
		return "Everyone"
	case 3:
		return "Early Childhood"
	case 6:
		return "Kids to Adults"
	case 8:
		return "PG"
	case 10:
		return "Everyone 10+"
	case 13:
		return "Teen"
	case 15:
		return "MA15+"
	case 16:
		return "16+"
	case 17:
		return "Mature 17+"
	default:
		if *ageRating >= 18 {
			return "Adults Only 18+"
		}
		return fmt.Sprintf("%d+", *ageRating)
	}
}

// ComicInfoExportOptions configures streaming ComicInfo.xml ZIP export.
type ComicInfoExportOptions struct {
	Scope      string   // "edited_only" (default) or "all_scraped"
	LibraryIDs []string // Optional physical library internal IDs; union libraries are always excluded
	TempDir    string   // Optional temp dir for spilling manifest.json entries (keeps RAM < 16 MiB)
}

// ComicInfoManifest describes the root manifest.json included in the exported ZIP.
type ComicInfoManifest struct {
	ExportedAt    string                   `json:"exportedAt"`
	Scope         string                   `json:"scope"`
	TotalXMLFiles int                      `json:"totalXmlFiles"`
	Entries       []ComicInfoManifestEntry `json:"entries"`
}

// ComicInfoManifestEntry maps one exported ComicInfo.xml zip entry back to its library/series/book.
type ComicInfoManifestEntry struct {
	ZipPath          string `json:"zipPath"`
	LibraryID        string `json:"libraryId"`
	LibraryName      string `json:"libraryName"`
	SeriesID         string `json:"seriesId"`
	BookID           string `json:"bookId"`
	RelativeBookPath string `json:"relativeBookPath"`
}

// ComicInfoExportStats summarizes a completed streaming ComicInfo.xml ZIP export.
type ComicInfoExportStats struct {
	Scope         string
	TotalXMLFiles int
}

type comicInfoSeriesRow struct {
	ID           string
	ShortID      string
	RowID        int64
	Name         string
	RelativePath string
	BooksCount   int
}

func (s comicInfoSeriesRow) publicID() string {
	if s.ShortID != "" {
		return s.ShortID
	}
	return s.ID
}

type comicInfoSeriesMeta struct {
	Present             bool
	BgmSubjectID        int64
	ScrapeStatus        string
	MatchOrigin         string
	ExtSourceID         string
	ExtEntryID          string
	CoverSource         string
	Status              string
	Title               string
	TitleSort           string
	Summary             string
	ReadingDirection    string
	ReadingDirInferred  bool
	Publisher           string
	AgeRating           *int
	Language            string
	TotalBookCount      *int
	ReleaseDate         string
	Genres              []string
	Tags                []string
	Authors             []database.Author
	AlternateTitles     []database.AlternateTitle
	Links               []database.Link
	SharingLabels       []string
	IsNSFW              bool
	HasAnyLock          bool
	StatusLock          bool
	TitleLock           bool
	TitleSortLock       bool
	SummaryLock         bool
	ReadingDirLock      bool
	PublisherLock       bool
	AgeRatingLock       bool
	LanguageLock        bool
	TotalBookCountLock  bool
	ReleaseDateLock     bool
	GenresLock          bool
	TagsLock            bool
	AuthorsLock         bool
	AlternateTitlesLock bool
	LinksLock           bool
	SharingLabelsLock   bool
	NSFWLock            bool
}

func (sm comicInfoSeriesMeta) isManualOrLocked(origSeriesName string) bool {
	if !sm.Present {
		return false
	}
	if sm.MatchOrigin == "manual" || sm.MatchOrigin == "agent" || sm.HasAnyLock {
		return true
	}
	if sm.CoverSource != "" && sm.CoverSource != database.CoverSourceAuto {
		return true
	}
	// Custom/manual metadata edits on an unscraped series (no auto-scrape match) also count as edited.
	isAutoScraped := sm.BgmSubjectID > 0 || sm.ExtEntryID != "" || sm.ScrapeStatus == database.ScrapeStatusMatched || sm.MatchOrigin == "auto" || sm.MatchOrigin == "mapping"
	if !isAutoScraped {
		if (strings.TrimSpace(sm.Title) != "" && strings.TrimSpace(sm.Title) != strings.TrimSpace(origSeriesName)) ||
			strings.TrimSpace(sm.Summary) != "" ||
			strings.TrimSpace(sm.Publisher) != "" ||
			strings.TrimSpace(sm.Language) != "" ||
			strings.TrimSpace(sm.ReleaseDate) != "" ||
			(strings.TrimSpace(sm.ReadingDirection) != "" && !sm.ReadingDirInferred) ||
			sm.AgeRating != nil ||
			(sm.TotalBookCount != nil && *sm.TotalBookCount > 0) ||
			(strings.TrimSpace(sm.Status) != "" && !strings.EqualFold(strings.TrimSpace(sm.Status), "ONGOING")) ||
			len(sm.Authors) > 0 || len(sm.Tags) > 0 || len(sm.Genres) > 0 ||
			len(sm.AlternateTitles) > 0 || len(sm.Links) > 0 || len(sm.SharingLabels) > 0 {
			return true
		}
	}
	return false
}

func (sm comicInfoSeriesMeta) hasScrapedOrCustomMeta(origSeriesName string) bool {
	if !sm.Present {
		return false
	}
	if sm.isManualOrLocked(origSeriesName) {
		return true
	}
	if sm.BgmSubjectID > 0 || sm.ExtEntryID != "" || sm.MatchOrigin != "" || sm.ScrapeStatus == database.ScrapeStatusMatched {
		return true
	}
	if strings.TrimSpace(sm.Title) != "" && (sm.ScrapeStatus != database.ScrapeStatusUnmatched || strings.TrimSpace(sm.Title) != strings.TrimSpace(origSeriesName)) {
		return true
	}
	return strings.TrimSpace(sm.Summary) != "" ||
		strings.TrimSpace(sm.Publisher) != "" ||
		strings.TrimSpace(sm.Language) != "" ||
		strings.TrimSpace(sm.ReleaseDate) != "" ||
		strings.TrimSpace(sm.ReadingDirection) != "" ||
		sm.AgeRating != nil ||
		(sm.TotalBookCount != nil && *sm.TotalBookCount > 0) ||
		sm.IsNSFW ||
		len(sm.Authors) > 0 || len(sm.Tags) > 0 || len(sm.Genres) > 0 ||
		len(sm.AlternateTitles) > 0 || len(sm.Links) > 0 || len(sm.SharingLabels) > 0
}

type comicInfoBookRow struct {
	ID              string
	ShortID         string
	Name            string
	NumberSort      float64
	PageCount       int
	HasMetaRow      bool
	MetaTitle       string
	MetaSummary     string
	MetaNumber      string
	MetaNumberSort  *float64
	MetaReleaseDate string
	MetaISBN        string
	MetaAuthors     []database.Author
	MetaTags        []string
	MetaLinks       []database.Link
	BgmSubjectID    int64
	BgmIsNSFW       bool
	ExtSourceID     string
	ExtEntryID      string
	CustomCoverPath string
	CustomCoverURL  string
	CoverSource     string
	SeriesGroup     string
	StoryArc        string
	StoryArcNumber  string
	ComicInfoStatus string
	MatchOrigin     string
	ExplicitEmpty   int
	HasAnyLock      bool
}

func (b comicInfoBookRow) publicID() string {
	if b.ShortID != "" {
		return b.ShortID
	}
	return b.ID
}

func (b comicInfoBookRow) isManualOrLocked() bool {
	if !b.HasMetaRow {
		return false
	}
	if b.MatchOrigin == "manual" || b.MatchOrigin == "agent" || b.HasAnyLock || b.ExplicitEmpty != 0 {
		return true
	}
	if b.CustomCoverPath != "" || b.CustomCoverURL != "" || b.CoverSource == "custom" {
		return true
	}
	isAuto := b.BgmSubjectID > 0 || b.ExtEntryID != "" || b.ComicInfoStatus == "parsed" || b.MatchOrigin == "auto"
	if !isAuto {
		return strings.TrimSpace(b.MetaTitle) != "" ||
			strings.TrimSpace(b.MetaSummary) != "" ||
			strings.TrimSpace(b.MetaNumber) != "" ||
			b.MetaNumberSort != nil ||
			strings.TrimSpace(b.MetaReleaseDate) != "" ||
			strings.TrimSpace(b.MetaISBN) != "" ||
			strings.TrimSpace(b.SeriesGroup) != "" ||
			strings.TrimSpace(b.StoryArc) != "" ||
			len(b.MetaAuthors) > 0 || len(b.MetaTags) > 0 || len(b.MetaLinks) > 0
	}
	return false
}

func (b comicInfoBookRow) hasScrapedOrCustomMeta() bool {
	if !b.HasMetaRow {
		return false
	}
	if b.isManualOrLocked() {
		return true
	}
	return b.BgmSubjectID > 0 || b.ExtEntryID != "" ||
		strings.TrimSpace(b.MetaTitle) != "" ||
		strings.TrimSpace(b.MetaSummary) != "" ||
		strings.TrimSpace(b.MetaNumber) != "" ||
		strings.TrimSpace(b.MetaReleaseDate) != "" ||
		strings.TrimSpace(b.MetaISBN) != "" ||
		strings.TrimSpace(b.SeriesGroup) != "" ||
		strings.TrimSpace(b.StoryArc) != "" ||
		len(b.MetaAuthors) > 0 || len(b.MetaTags) > 0 || len(b.MetaLinks) > 0
}

// ExportComicInfoZip streams standard ComicInfo.xml files and a root manifest.json
// directly into w as a ZIP archive from main SQLite metadata tables only (zero archive
// unpacking, zero catalog writes, virtual union libraries hard-excluded, peak RAM < 16 MiB).
// INVARIANT(§1.1, §2.3, §2.8, §5.1)
func ExportComicInfoZip(
	ctx context.Context,
	store *database.Store,
	w io.Writer,
	opts ComicInfoExportOptions,
) (ComicInfoExportStats, error) {
	if store == nil || store.DB() == nil {
		return ComicInfoExportStats{}, ErrUnavailable
	}
	scope, err := NormalizeComicInfoExportScope(opts.Scope)
	if err != nil {
		return ComicInfoExportStats{}, err
	}

	libs, err := store.ListPhysicalLibraries(ctx, opts.LibraryIDs)
	if err != nil {
		return ComicInfoExportStats{}, err
	}

	// Spill manifest entries to a temporary file so peak memory stays < 16 MiB on 500k+ books.
	tempDir := strings.TrimSpace(opts.TempDir)
	if tempDir != "" {
		if err := os.MkdirAll(tempDir, 0o700); err != nil {
			return ComicInfoExportStats{}, err
		}
	}
	manifestSpill, err := os.CreateTemp(tempDir, ".fk115-upload-part-comicinfo-*.tmp")
	if err != nil {
		return ComicInfoExportStats{}, err
	}
	spillPath := manifestSpill.Name()
	defer func() {
		_ = manifestSpill.Close()
		_ = os.Remove(spillPath)
	}()
	spillBuf := bufio.NewWriterSize(manifestSpill, 32<<10)

	exportedAt := time.Now().UTC()
	zw := zip.NewWriter(w)
	closed := false
	defer func() {
		if !closed {
			_ = zw.Close()
		}
	}()

	// Disambiguate sanitized top-level library directories (case-insensitive for Windows/macOS).
	usedLibDirs := make(map[string]int, len(libs))
	libDirByID := make(map[string]string, len(libs))
	for _, lib := range libs {
		base := sanitizeZipPathSegment(lib.Name, "library")
		key := strings.ToLower(base)
		if cnt := usedLibDirs[key]; cnt > 0 {
			suffix := sanitizeZipPathSegment(lib.ShortID, "")
			if suffix == "" {
				suffix = sanitizeZipPathSegment(lib.ID, strconv.Itoa(cnt+1))
			}
			base = truncateUTF8Segment(base, comicInfoMaxSegmentBytes-len(suffix)-1) + "_" + suffix
			key = strings.ToLower(base)
			for usedLibDirs[key] > 0 {
				cnt++
				base = fmt.Sprintf("%s_%d", truncateUTF8Segment(base, comicInfoMaxSegmentBytes-8), cnt)
				key = strings.ToLower(base)
			}
		}
		usedLibDirs[key]++
		libDirByID[lib.ID] = base
	}

	stats := ComicInfoExportStats{Scope: scope}
	db := store.DB()

	for _, lib := range libs {
		libDir := libDirByID[lib.ID]
		libPubID := lib.ID
		if lib.ShortID != "" {
			libPubID = lib.ShortID
		}
		usedSeriesDirs := make(map[[16]byte]int)

		var cursorName string
		var cursorRowID int64
		hasCursor := false

		for {
			if err := ctx.Err(); err != nil {
				return stats, err
			}
			seriesBatch, err := fetchComicInfoSeriesBatch(ctx, db, lib.ID, cursorName, cursorRowID, hasCursor, comicInfoSeriesBatchSize)
			if err != nil {
				return stats, err
			}
			if len(seriesBatch) == 0 {
				break
			}

			seriesIDs := make([]string, len(seriesBatch))
			for i, s := range seriesBatch {
				seriesIDs[i] = s.ID
			}
			seriesMetaMap, err := loadComicInfoSeriesMetaBatch(ctx, db, seriesIDs)
			if err != nil {
				return stats, err
			}

			for _, s := range seriesBatch {
				cursorName = s.Name
				cursorRowID = s.RowID
				hasCursor = true

				if err := ctx.Err(); err != nil {
					return stats, err
				}

				sm := seriesMetaMap[s.ID]
				seriesEdited := sm.isManualOrLocked(s.Name)
				seriesScraped := sm.hasScrapedOrCustomMeta(s.Name)
				includeAllBooks := (scope == ComicInfoScopeEditedOnly && seriesEdited) ||
					(scope == ComicInfoScopeAllScraped && seriesScraped)

				books, err := loadComicInfoSeriesBooks(ctx, db, s.ID, !includeAllBooks)
				if err != nil {
					return stats, err
				}
				if len(books) == 0 {
					continue
				}

				selected := books
				if !includeAllBooks {
					selected = make([]comicInfoBookRow, 0, len(books))
					for _, b := range books {
						if scope == ComicInfoScopeEditedOnly {
							if b.isManualOrLocked() {
								selected = append(selected, b)
							}
						} else if b.hasScrapedOrCustomMeta() {
							selected = append(selected, b)
						}
					}
				}
				if len(selected) == 0 {
					continue
				}

				// Sanitize and disambiguate <safeRelPath> within this physical library.
				safeRelDir := sanitizeZipRelPath(s.RelativePath, s.Name, s.ID)
				relHash := hashLowerKey16(safeRelDir)
				if prev := usedSeriesDirs[relHash]; prev > 0 {
					for n := prev + 1; ; n++ {
						cand := fmt.Sprintf("%s (%d)", safeRelDir, n)
						h := hashLowerKey16(cand)
						if usedSeriesDirs[h] == 0 {
							usedSeriesDirs[relHash] = n
							usedSeriesDirs[h] = 1
							safeRelDir = cand
							break
						}
					}
				} else {
					usedSeriesDirs[relHash] = 1
				}

				// Count sanitized stems across books in this series so same-dir same-stem
				// different extensions (e.g. 01.cbz and 01.zip) disambiguate to "01 (cbz)" / "01 (zip)".
				stemCounts := make(map[string]int, len(selected))
				rawStems := make([]string, len(selected))
				for i, b := range selected {
					stem := sanitizeZipPathSegment(database.StripArchiveExt(b.Name), "book_"+sanitizeZipPathSegment(b.publicID(), "item"))
					rawStems[i] = stem
					stemCounts[strings.ToLower(stem)]++
				}

				usedBookDirs := make(map[string]int, len(selected))
				for i, b := range selected {
					if err := ctx.Err(); err != nil {
						return stats, err
					}
					bookDir := rawStems[i]
					if stemCounts[strings.ToLower(bookDir)] > 1 {
						if extTag := archiveExtTag(b.Name); extTag != "" {
							bookDir = truncateUTF8Segment(bookDir, comicInfoMaxSegmentBytes-len(extTag)-3) + " (" + extTag + ")"
						}
					}
					bookKey := strings.ToLower(bookDir)
					if prev := usedBookDirs[bookKey]; prev > 0 {
						for n := prev + 1; ; n++ {
							cand := fmt.Sprintf("%s (%d)", truncateUTF8Segment(bookDir, comicInfoMaxSegmentBytes-8), n)
							ck := strings.ToLower(cand)
							if usedBookDirs[ck] == 0 {
								usedBookDirs[bookKey] = n
								usedBookDirs[ck] = 1
								bookDir = cand
								break
							}
						}
					} else {
						usedBookDirs[bookKey] = 1
					}

					zipPath := libDir + "/" + safeRelDir + "/" + bookDir + "/ComicInfo.xml"
					xmlBytes, err := BuildComicInfoXML(mergeComicInfoInput(s, sm, b))
					if err != nil {
						return stats, err
					}

					hdr := &zip.FileHeader{
						Name:     zipPath,
						Method:   zip.Deflate,
						Modified: exportedAt,
					}
					entryWriter, err := zw.CreateHeader(hdr)
					if err != nil {
						return stats, err
					}
					if _, err := entryWriter.Write(xmlBytes); err != nil {
						return stats, err
					}

					relBookPath := b.Name
					if cleanedRel := strings.Trim(strings.ReplaceAll(strings.TrimSpace(s.RelativePath), "\\", "/"), "/"); cleanedRel != "" && cleanedRel != "." {
						relBookPath = cleanedRel + "/" + b.Name
					}
					entryJSON, err := json.Marshal(ComicInfoManifestEntry{
						ZipPath:          zipPath,
						LibraryID:        libPubID,
						LibraryName:      lib.Name,
						SeriesID:         s.publicID(),
						BookID:           b.publicID(),
						RelativeBookPath: relBookPath,
					})
					if err != nil {
						return stats, err
					}
					if stats.TotalXMLFiles > 0 {
						if _, err := spillBuf.WriteString(",\n"); err != nil {
							return stats, err
						}
					}
					if _, err := spillBuf.WriteString("    "); err != nil {
						return stats, err
					}
					if _, err := spillBuf.Write(entryJSON); err != nil {
						return stats, err
					}
					stats.TotalXMLFiles++
				}
			}
		}
	}

	if err := spillBuf.Flush(); err != nil {
		return stats, err
	}
	if _, err := manifestSpill.Seek(0, io.SeekStart); err != nil {
		return stats, err
	}

	manifestHdr := &zip.FileHeader{
		Name:     "manifest.json",
		Method:   zip.Deflate,
		Modified: exportedAt,
	}
	mw, err := zw.CreateHeader(manifestHdr)
	if err != nil {
		return stats, err
	}
	exportedAtJSON, _ := json.Marshal(exportedAt.Format(time.RFC3339))
	scopeJSON, _ := json.Marshal(scope)
	prefix := fmt.Sprintf("{\n  \"exportedAt\": %s,\n  \"scope\": %s,\n  \"totalXmlFiles\": %d,\n  \"entries\": [",
		exportedAtJSON, scopeJSON, stats.TotalXMLFiles)
	if stats.TotalXMLFiles > 0 {
		prefix += "\n"
	}
	if _, err := io.WriteString(mw, prefix); err != nil {
		return stats, err
	}
	if stats.TotalXMLFiles > 0 {
		if _, err := io.Copy(mw, manifestSpill); err != nil {
			return stats, err
		}
		if _, err := io.WriteString(mw, "\n  "); err != nil {
			return stats, err
		}
	}
	if _, err := io.WriteString(mw, "]\n}\n"); err != nil {
		return stats, err
	}

	closed = true
	if err := zw.Close(); err != nil {
		return stats, err
	}
	return stats, nil
}

func mergeComicInfoInput(s comicInfoSeriesRow, sm comicInfoSeriesMeta, b comicInfoBookRow) ComicInfoBuildInput {
	seriesTitle := firstNonEmpty(sm.Title, s.Name)
	bookTitle := firstNonEmpty(b.MetaTitle, database.StripArchiveExt(b.Name))

	localized := ""
	for _, alt := range sm.AlternateTitles {
		if t := strings.TrimSpace(alt.Title); t != "" && t != seriesTitle {
			localized = t
			break
		}
	}

	number := strings.TrimSpace(b.MetaNumber)
	if number == "" {
		if b.MetaNumberSort != nil && *b.MetaNumberSort > 0 {
			number = strconv.FormatFloat(*b.MetaNumberSort, 'f', -1, 64)
		} else if b.NumberSort > 0 {
			number = strconv.FormatFloat(b.NumberSort, 'f', -1, 64)
		}
	}

	// Match Komga book DTO rule: book authors override series authors when present or explicitly emptied.
	const bookAuthorsExplicitEmptyBit = 1 << 3
	authors := sm.Authors
	if len(b.MetaAuthors) > 0 || (b.ExplicitEmpty&bookAuthorsExplicitEmptyBit) != 0 {
		authors = b.MetaAuthors
	}

	mergedTags := make([]string, 0, len(sm.Tags)+len(b.MetaTags))
	mergedTags = append(mergedTags, sm.Tags...)
	mergedTags = append(mergedTags, b.MetaTags...)

	mergedLinks := make([]database.Link, 0, len(b.MetaLinks)+len(sm.Links)+2)
	mergedLinks = append(mergedLinks, b.MetaLinks...)
	mergedLinks = append(mergedLinks, sm.Links...)
	hasBgmLink := false
	for _, l := range mergedLinks {
		if bgmSubjectIDRe.MatchString(l.URL) {
			hasBgmLink = true
			break
		}
	}
	if !hasBgmLink {
		if b.BgmSubjectID > 0 {
			mergedLinks = append(mergedLinks, database.Link{
				Label: "Bangumi",
				URL:   fmt.Sprintf("https://bgm.tv/subject/%d", b.BgmSubjectID),
			})
		} else if sm.BgmSubjectID > 0 {
			mergedLinks = append(mergedLinks, database.Link{
				Label: "Bangumi",
				URL:   fmt.Sprintf("https://bgm.tv/subject/%d", sm.BgmSubjectID),
			})
		}
	}

	return ComicInfoBuildInput{
		Series:           seriesTitle,
		SeriesSort:       strings.TrimSpace(sm.TitleSort),
		LocalizedSeries:  localized,
		Title:            bookTitle,
		Number:           number,
		Count:            sm.TotalBookCount,
		Summary:          firstNonEmpty(b.MetaSummary, sm.Summary),
		Publisher:        strings.TrimSpace(sm.Publisher),
		LanguageISO:      strings.TrimSpace(sm.Language),
		ReleaseDate:      firstNonEmpty(b.MetaReleaseDate, sm.ReleaseDate),
		Authors:          authors,
		Genres:           sm.Genres,
		Tags:             mergedTags,
		Links:            mergedLinks,
		AgeRating:        sm.AgeRating,
		IsNSFW:           sm.IsNSFW || b.BgmIsNSFW,
		ReadingDirection: strings.TrimSpace(sm.ReadingDirection),
		ISBN:             strings.TrimSpace(b.MetaISBN),
		SeriesGroup:      strings.TrimSpace(b.SeriesGroup),
		StoryArc:         strings.TrimSpace(b.StoryArc),
		StoryArcNumber:   strings.TrimSpace(b.StoryArcNumber),
		PageCount:        b.PageCount,
	}
}

func fetchComicInfoSeriesBatch(
	ctx context.Context,
	db *sql.DB,
	libraryID, cursorName string,
	cursorRowID int64,
	hasCursor bool,
	limit int,
) ([]comicInfoSeriesRow, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if hasCursor {
		rows, err = db.QueryContext(ctx, `
SELECT s.id, COALESCE(s.short_id, ''), s.rowid, s.name, COALESCE(s.relative_path, ''), s.books_count
FROM series s
WHERE s.library_id = ? AND (s.name, s.rowid) > (?, ?)
ORDER BY s.name ASC, s.rowid ASC
LIMIT ?`, libraryID, cursorName, cursorRowID, limit)
	} else {
		rows, err = db.QueryContext(ctx, `
SELECT s.id, COALESCE(s.short_id, ''), s.rowid, s.name, COALESCE(s.relative_path, ''), s.books_count
FROM series s
WHERE s.library_id = ?
ORDER BY s.name ASC, s.rowid ASC
LIMIT ?`, libraryID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]comicInfoSeriesRow, 0, min(limit, 64))
	for rows.Next() {
		var r comicInfoSeriesRow
		if err := rows.Scan(&r.ID, &r.ShortID, &r.RowID, &r.Name, &r.RelativePath, &r.BooksCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func loadComicInfoSeriesMetaBatch(ctx context.Context, db *sql.DB, seriesIDs []string) (map[string]comicInfoSeriesMeta, error) {
	out := make(map[string]comicInfoSeriesMeta, len(seriesIDs))
	if len(seriesIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(seriesIDs))
	for i, id := range seriesIDs {
		args[i] = id
	}
	rows, err := db.QueryContext(ctx, `
SELECT series_id, bgm_subject_id, COALESCE(scrape_status,''), COALESCE(match_origin,''),
       COALESCE(ext_source_id,''), COALESCE(ext_entry_id,''), COALESCE(cover_source,'auto'),
       COALESCE(status,''), COALESCE(title,''), COALESCE(title_sort,''), COALESCE(summary,''),
       COALESCE(reading_direction,''), COALESCE(reading_direction_inferred,0),
       COALESCE(publisher,''), age_rating, COALESCE(language,''), total_book_count,
       COALESCE(release_date,''),
       COALESCE(genres_json,'[]'), COALESCE(tags_json,'[]'), COALESCE(authors_json,'[]'),
       COALESCE(alternate_titles_json,'[]'), COALESCE(links_json,'[]'), COALESCE(sharing_labels_json,'[]'),
       COALESCE(is_nsfw,0),
       COALESCE(status_lock,0), COALESCE(title_lock,0), COALESCE(title_sort_lock,0),
       COALESCE(summary_lock,0), COALESCE(reading_direction_lock,0), COALESCE(publisher_lock,0),
       COALESCE(age_rating_lock,0), COALESCE(language_lock,0), COALESCE(total_book_count_lock,0),
       COALESCE(release_date_lock,0), COALESCE(genres_lock,0), COALESCE(tags_lock,0),
       COALESCE(authors_lock,0), COALESCE(alternate_titles_lock,0), COALESCE(links_lock,0),
       COALESCE(sharing_labels_lock,0), COALESCE(nsfw_lock,0)
FROM series_metadata
WHERE series_id IN `+database.Placeholders(len(seriesIDs)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			sid                                                         string
			sm                                                          comicInfoSeriesMeta
			bgmID, ageRating, totalBooks                                sql.NullInt64
			readDirInferred, isNSFW                                     int
			genresJSON, tagsJSON, authorsJSON, altJSON, linksJSON, shJS string
			l1, l2, l3, l4, l5, l6, l7, l8, l9                          int
			l10, l11, l12, l13, l14, l15, l16, l17                      int
		)
		if err := rows.Scan(
			&sid, &bgmID, &sm.ScrapeStatus, &sm.MatchOrigin,
			&sm.ExtSourceID, &sm.ExtEntryID, &sm.CoverSource,
			&sm.Status, &sm.Title, &sm.TitleSort, &sm.Summary,
			&sm.ReadingDirection, &readDirInferred,
			&sm.Publisher, &ageRating, &sm.Language, &totalBooks,
			&sm.ReleaseDate,
			&genresJSON, &tagsJSON, &authorsJSON,
			&altJSON, &linksJSON, &shJS,
			&isNSFW,
			&l1, &l2, &l3, &l4, &l5, &l6, &l7, &l8, &l9,
			&l10, &l11, &l12, &l13, &l14, &l15, &l16, &l17,
		); err != nil {
			return nil, err
		}
		sm.Present = true
		if bgmID.Valid && bgmID.Int64 > 0 {
			sm.BgmSubjectID = bgmID.Int64
		}
		if ageRating.Valid {
			v := int(ageRating.Int64)
			sm.AgeRating = &v
		}
		if totalBooks.Valid && totalBooks.Int64 > 0 {
			v := int(totalBooks.Int64)
			sm.TotalBookCount = &v
		}
		sm.ReadingDirInferred = readDirInferred != 0
		sm.IsNSFW = isNSFW != 0
		sm.StatusLock = l1 != 0
		sm.TitleLock = l2 != 0
		sm.TitleSortLock = l3 != 0
		sm.SummaryLock = l4 != 0
		sm.ReadingDirLock = l5 != 0
		sm.PublisherLock = l6 != 0
		sm.AgeRatingLock = l7 != 0
		sm.LanguageLock = l8 != 0
		sm.TotalBookCountLock = l9 != 0
		sm.ReleaseDateLock = l10 != 0
		sm.GenresLock = l11 != 0
		sm.TagsLock = l12 != 0
		sm.AuthorsLock = l13 != 0
		sm.AlternateTitlesLock = l14 != 0
		sm.LinksLock = l15 != 0
		sm.SharingLabelsLock = l16 != 0
		sm.NSFWLock = l17 != 0
		sm.HasAnyLock = (l1 | l2 | l3 | l4 | l5 | l6 | l7 | l8 | l9 | l10 | l11 | l12 | l13 | l14 | l15 | l16 | l17) != 0

		_ = json.Unmarshal([]byte(genresJSON), &sm.Genres)
		_ = json.Unmarshal([]byte(tagsJSON), &sm.Tags)
		_ = json.Unmarshal([]byte(authorsJSON), &sm.Authors)
		_ = json.Unmarshal([]byte(altJSON), &sm.AlternateTitles)
		_ = json.Unmarshal([]byte(linksJSON), &sm.Links)
		_ = json.Unmarshal([]byte(shJS), &sm.SharingLabels)
		out[sid] = sm
	}
	return out, rows.Err()
}

func loadComicInfoSeriesBooks(ctx context.Context, db *sql.DB, seriesID string, onlyWithBookMeta bool) ([]comicInfoBookRow, error) {
	joinType := "LEFT JOIN"
	if onlyWithBookMeta {
		joinType = "JOIN"
	}
	// Always read zip_indexes via idx_zip_indexes_summary to avoid scanning large index_json overflow pages.
	// INVARIANT(§2.3, §2.8)
	rows, err := db.QueryContext(ctx, `
SELECT b.id, COALESCE(b.short_id, ''), b.name, COALESCE(b.effective_number_sort, 0), COALESCE(z.page_count, 0),
       CASE WHEN bm.book_id IS NOT NULL THEN 1 ELSE 0 END,
       COALESCE(bm.title, ''), COALESCE(bm.summary, ''), COALESCE(bm.number, ''),
       bm.number_sort, COALESCE(bm.release_date, ''), COALESCE(bm.isbn, ''),
       COALESCE(bm.authors_json, '[]'), COALESCE(bm.tags_json, '[]'), COALESCE(bm.links_json, '[]'),
       COALESCE(bm.bgm_subject_id, 0), COALESCE(bm.bgm_is_nsfw, 0),
       COALESCE(bm.ext_source_id, ''), COALESCE(bm.ext_entry_id, ''),
       COALESCE(bm.custom_cover_path, ''), COALESCE(bm.custom_cover_url, ''), COALESCE(bm.cover_source, 'auto'),
       COALESCE(bm.series_group, ''), COALESCE(bm.story_arc, ''), COALESCE(bm.story_arc_number, ''),
       COALESCE(bm.comicinfo_status, ''), COALESCE(bm.match_origin, ''), COALESCE(bm.explicit_empty, 0),
       COALESCE(bm.title_lock, 0) | COALESCE(bm.summary_lock, 0) | COALESCE(bm.number_lock, 0) |
       COALESCE(bm.number_sort_lock, 0) | COALESCE(bm.release_date_lock, 0) | COALESCE(bm.isbn_lock, 0) |
       COALESCE(bm.authors_lock, 0) | COALESCE(bm.tags_lock, 0) | COALESCE(bm.links_lock, 0)
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id = b.id
`+joinType+` book_metadata bm ON bm.book_id = b.id
WHERE b.series_id = ?
ORDER BY b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []comicInfoBookRow
	for rows.Next() {
		var (
			r                          comicInfoBookRow
			hasMetaInt, bgmNSFWInt     int
			anyLockInt                 int
			metaNumSort                sql.NullFloat64
			authorsJS, tagsJS, linksJS string
		)
		if err := rows.Scan(
			&r.ID, &r.ShortID, &r.Name, &r.NumberSort, &r.PageCount,
			&hasMetaInt,
			&r.MetaTitle, &r.MetaSummary, &r.MetaNumber,
			&metaNumSort, &r.MetaReleaseDate, &r.MetaISBN,
			&authorsJS, &tagsJS, &linksJS,
			&r.BgmSubjectID, &bgmNSFWInt,
			&r.ExtSourceID, &r.ExtEntryID,
			&r.CustomCoverPath, &r.CustomCoverURL, &r.CoverSource,
			&r.SeriesGroup, &r.StoryArc, &r.StoryArcNumber,
			&r.ComicInfoStatus, &r.MatchOrigin, &r.ExplicitEmpty,
			&anyLockInt,
		); err != nil {
			return nil, err
		}
		r.HasMetaRow = hasMetaInt != 0
		r.BgmIsNSFW = bgmNSFWInt != 0
		r.HasAnyLock = anyLockInt != 0
		if metaNumSort.Valid {
			v := metaNumSort.Float64
			r.MetaNumberSort = &v
		}
		_ = json.Unmarshal([]byte(authorsJS), &r.MetaAuthors)
		_ = json.Unmarshal([]byte(tagsJS), &r.MetaTags)
		_ = json.Unmarshal([]byte(linksJS), &r.MetaLinks)
		out = append(out, r)
	}
	return out, rows.Err()
}

// sanitizeZipRelPath cleans a multi-segment relative path into safe slash-separated
// ZIP path segments, dropping traversal segments ("..", "."), leading slashes,
// backslashes, control chars, and Windows-illegal characters.
func sanitizeZipRelPath(relPath, fallbackName, fallbackID string) string {
	normalized := strings.ReplaceAll(relPath, "\\", "/")
	parts := strings.Split(normalized, "/")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || trimmed == "." || trimmed == ".." {
			continue
		}
		seg := sanitizeZipPathSegment(trimmed, "")
		if seg != "" {
			cleaned = append(cleaned, seg)
		}
	}
	if len(cleaned) > 0 {
		return strings.Join(cleaned, "/")
	}
	fb := sanitizeZipPathSegment(fallbackName, "")
	if fb != "" {
		return fb
	}
	return sanitizeZipPathSegment(fallbackID, "series")
}

// sanitizeZipPathSegment cleans one ZIP path segment against path traversal,
// control characters, Windows illegal characters, and Windows reserved device names.
func sanitizeZipPathSegment(raw, fallback string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r < 0x20 || r == 0x7F {
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	s := b.String()
	// Eliminate any ".." sequence so the resulting zipPath never contains traversal markers.
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", "_")
	}
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	s = strings.Trim(s, " ._\t")
	if s == "" || s == "." || s == ".." {
		return fallback
	}
	s = truncateUTF8Segment(s, comicInfoMaxSegmentBytes)
	s = strings.Trim(s, " ._\t")
	if s == "" {
		return fallback
	}
	if isWindowsReservedDeviceName(s) {
		s += "_"
	}
	return s
}

func isWindowsReservedDeviceName(seg string) bool {
	base := seg
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func truncateUTF8Segment(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	if end == 0 {
		return s
	}
	return s[:end]
}

func archiveExtTag(bookName string) string {
	lower := strings.ToLower(strings.TrimSpace(bookName))
	if strings.HasSuffix(lower, ".kepub.epub") {
		return "kepub.epub"
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(strings.TrimSpace(bookName))), ".")
	return sanitizeZipPathSegment(ext, "")
}

func hashLowerKey16(s string) [16]byte {
	sum := sha256.Sum256([]byte(strings.ToLower(s)))
	var out [16]byte
	copy(out[:], sum[:16])
	return out
}
