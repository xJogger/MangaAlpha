package database

import (
	"path"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const (
	Provider115      = string(providercap.Provider115)
	ProviderLocal    = string(providercap.ProviderLocal)
	ProviderWebDAV   = string(providercap.ProviderWebDAV)
	ProviderGDrive   = string(providercap.ProviderGDrive)
	ProviderRemoteMA = string(providercap.ProviderRemoteMA)
	ProviderSuwayomi = string(providercap.ProviderSuwayomi)
	ProviderUnion    = string(providercap.ProviderUnion)

	GDriveAuthModeOAuth     = "oauth"
	GDriveAuthModeTokenJSON = "token_json"

	RemoteAccountKindMangaAlpha = "mangaalpha"
	RemoteAccountKindSuwayomi   = "suwayomi"

	RemoteAuthModeNone        = "none"
	RemoteAuthModeAPIKey      = "api_key"
	RemoteAuthModeBasic       = "basic"
	RemoteAuthModeBearer      = "bearer"
	RemoteAuthModeSimpleLogin = "simple_login"

	CoverSourceAuto    = "auto"
	CoverSourceBangumi = "bangumi"
	CoverSourceBook    = "book"

	ScrapeStatusNone      = "none"
	ScrapeStatusMatched   = "matched"
	ScrapeStatusUnmatched = "unmatched"
	ScrapeStatusAmbiguous = "ambiguous"
	ScrapeStatusSkipped   = "skipped"

	EPUBModeAuto        = "auto"
	EPUBModeForceImages = "force_images"

	EPUBLayoutUnknown = "unknown"
	EPUBLayoutComic   = "comic"
	EPUBLayoutReflow  = "reflow"
	EPUBLayoutDRM     = "drm"
)

var archiveSuffixes = []string{
	".kepub.epub",
	".epub",
	".cbz",
	".zip",
	".cbr",
	".rar",
	".pdf",
}

// hasSuffixASCIIFold reports whether s ends with lowerASCII (which must contain
// only lowercase ASCII bytes), comparing ASCII A-Z case-insensitively without
// Unicode case-folding that can alter UTF-8 byte lengths.
func hasSuffixASCIIFold(s, lowerASCII string) bool {
	if len(s) < len(lowerASCII) {
		return false
	}
	tail := s[len(s)-len(lowerASCII):]
	for i := 0; i < len(lowerASCII); i++ {
		c := tail[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[i] {
			return false
		}
	}
	return true
}

// IsEPUBFileName reports whether name has an EPUB filename extension (including .kepub.epub).
func IsEPUBFileName(name string) bool {
	return hasSuffixASCIIFold(strings.TrimSpace(name), ".epub")
}

// IsKEPUBFileName reports whether name has a Kobo KEPUB filename extension (.kepub.epub or .kepub).
func IsKEPUBFileName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return hasSuffixASCIIFold(trimmed, ".kepub.epub") || hasSuffixASCIIFold(trimmed, ".kepub")
}

// StripArchiveExt removes the longest known archive extension (case-insensitive, prioritizing .kepub.epub).
// For unknown extensions it falls back to trimming path.Ext(name).
func StripArchiveExt(name string) string {
	for _, ext := range archiveSuffixes {
		if len(name) > len(ext) && hasSuffixASCIIFold(name, ext) {
			return name[:len(name)-len(ext)]
		}
	}
	ext := path.Ext(name)
	if len(name) > len(ext) {
		return strings.TrimSuffix(name, ext)
	}
	return name
}

// NormalizeEPUBModeOverride validates and normalizes an EPUB mode override for DB storage.
// "auto" and "" normalize to "" (default automatic mode).
func NormalizeEPUBModeOverride(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", EPUBModeAuto:
		return "", true
	case EPUBModeForceImages:
		return EPUBModeForceImages, true
	default:
		return "", false
	}
}

type Account struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	UpdatedAt    string `json:"updatedAt"`
}

type AdminUser struct {
	Username  string `json:"username"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

type AuthSession struct {
	ID         string `json:"id"`
	UserID     string `json:"userId,omitempty"`
	Username   string `json:"username"`
	Remember   bool   `json:"remember"`
	UserAgent  string `json:"userAgent"`
	DeviceID   string `json:"deviceId"`
	CreatedAt  string `json:"createdAt"`
	LastSeenAt string `json:"lastSeenAt"`
	ExpiresAt  string `json:"expiresAt"`
	Current    bool   `json:"current,omitempty"`
	Refreshed  bool   `json:"-"`
}

type APIKey struct {
	ID         string  `json:"id"`
	UserID     string  `json:"userId,omitempty"`
	Name       string  `json:"name"`
	KeyPrefix  string  `json:"keyPrefix"`
	CreatedAt  string  `json:"createdAt"`
	LastUsedAt *string `json:"lastUsedAt"`
}

type WebDAVAccount struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	BaseURL       string  `json:"baseUrl"`
	Username      string  `json:"username"`
	HasPassword   bool    `json:"hasPassword"`
	InsecureTLS   bool    `json:"insecureTls"`
	RatePerSecond float64 `json:"ratePerSecond"`
	CreatedAt     string  `json:"createdAt"`
	UpdatedAt     string  `json:"updatedAt"`
}

type WebDAVAccountSecret struct {
	WebDAVAccount
	Password string
}

type GDriveAccount struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	AuthMode        string  `json:"authMode"`
	Email           string  `json:"email,omitempty"`
	ClientID        string  `json:"clientId,omitempty"`
	HasClientSecret bool    `json:"hasClientSecret"`
	HasToken        bool    `json:"hasToken"`
	TokenExpiry     string  `json:"tokenExpiry,omitempty"`
	TeamDriveID     string  `json:"teamDriveId,omitempty"`
	RatePerSecond   float64 `json:"ratePerSecond"`
	UseProxy        bool    `json:"useProxy"`
	CreatedAt       string  `json:"createdAt"`
	UpdatedAt       string  `json:"updatedAt"`
}

type GDriveAccountSecret struct {
	GDriveAccount
	ClientSecret string `json:"-"`
	TokenJSON    string `json:"-"`
}

type RemoteAccount struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Kind             string  `json:"kind"`
	BaseURL          string  `json:"baseUrl"`
	AuthMode         string  `json:"authMode"`
	Username         string  `json:"username,omitempty"`
	Secret           string  `json:"-"`
	HasSecret        bool    `json:"hasSecret"`
	RemoteInstanceID string  `json:"remoteInstanceId,omitempty"`
	InsecureTLS      bool    `json:"insecureTls"`
	RatePerSecond    float64 `json:"ratePerSecond"`
	CreatedAt        string  `json:"createdAt"`
	UpdatedAt        string  `json:"updatedAt"`
}

type LibraryCryptSecret struct {
	Enabled                 bool
	Password                string
	Password2               string
	FilenameEncryption      string
	DirectoryNameEncryption bool
	FilenameEncoding        string
	EncryptedSuffix         string
}

type UnionLayer struct {
	UnionLibraryID       string `json:"unionLibraryId"`
	UnionLibraryShortID  string `json:"-"`
	MemberLibraryID      string `json:"memberLibraryId"`
	MemberLibraryShortID string `json:"-"`
	MemberLibraryName    string `json:"memberLibraryName"`
	ProviderType         string `json:"providerType"`
	WebDAVAccountName    string `json:"webdavAccountName,omitempty"`
	GDriveAccountName    string `json:"gdriveAccountName,omitempty"`
	RemoteAccountName    string `json:"remoteAccountName,omitempty"`
	Priority             int    `json:"priority"`
}

type UnionSeriesSource struct {
	UnionSeriesID        string `json:"unionSeriesId"`
	UnionSeriesShortID   string `json:"-"`
	Priority             int    `json:"priority"`
	SourceSeriesID       string `json:"sourceSeriesId"`
	SourceSeriesShortID  string `json:"-"`
	SourceLibraryID      string `json:"sourceLibraryId"`
	SourceLibraryShortID string `json:"-"`
	SourceLibraryName    string `json:"sourceLibraryName"`
	ProviderType         string `json:"providerType"`
	WebDAVAccountName    string `json:"webdavAccountName,omitempty"`
	GDriveAccountName    string `json:"gdriveAccountName,omitempty"`
	RemoteAccountName    string `json:"remoteAccountName,omitempty"`
}

type UnionBookSource struct {
	UnionBookID          string `json:"unionBookId"`
	UnionBookShortID     string `json:"-"`
	Priority             int    `json:"priority"`
	SourceBookID         string `json:"sourceBookId"`
	SourceBookShortID    string `json:"-"`
	SourceLibraryID      string `json:"sourceLibraryId"`
	SourceLibraryShortID string `json:"-"`
	SourceLibraryName    string `json:"sourceLibraryName"`
	ProviderType         string `json:"providerType"`
	WebDAVAccountName    string `json:"webdavAccountName,omitempty"`
	GDriveAccountName    string `json:"gdriveAccountName,omitempty"`
	RemoteAccountName    string `json:"remoteAccountName,omitempty"`
	SourceSize           int64  `json:"sourceSize"`
	Active               bool   `json:"active"`
}

type UnionRefreshStats struct {
	UnionLibraryID      string `json:"unionLibraryId"`
	MemberCount         int    `json:"memberCount"`
	SeriesCount         int    `json:"seriesCount"`
	BooksCount          int    `json:"booksCount"`
	InheritedMetadata   int    `json:"inheritedMetadata"`
	InheritedProgress   int    `json:"inheritedProgress"`
	MigratedCollections int    `json:"migratedCollections"`
	MigratedReadLists   int    `json:"migratedReadLists"`
	RemovedStaleSeries  int    `json:"removedStaleSeries"`
	RemovedStaleBooks   int    `json:"removedStaleBooks"`
}

// LibrarySummary is the library record returned by list queries.
type LibrarySummary = Library

type Library struct {
	ID                           string       `json:"id"`
	ShortID                      string       `json:"-"`
	Name                         string       `json:"name"`
	ProviderType                 string       `json:"providerType"`
	RootCID                      string       `json:"rootCid"`
	WebDAVAccountID              string       `json:"webdavAccountId,omitempty"`
	WebDAVAccountName            string       `json:"webdavAccountName,omitempty"`
	GDriveAccountID              string       `json:"gdriveAccountId,omitempty"`
	GDriveAccountName            string       `json:"gdriveAccountName,omitempty"`
	RemoteAccountID              string       `json:"remoteAccountId,omitempty"`
	RemoteAccountName            string       `json:"remoteAccountName,omitempty"`
	RemoteTargetID               string       `json:"remoteTargetId,omitempty"`
	RemoteSyncCursor             string       `json:"remoteSyncCursor,omitempty"`
	RootPath                     string       `json:"rootPath,omitempty"`
	CryptEnabled                 bool         `json:"cryptEnabled,omitempty"`
	HasCryptPassword             bool         `json:"hasCryptPassword,omitempty"`
	HasCryptPassword2            bool         `json:"hasCryptPassword2,omitempty"`
	CryptFilenameEncryption      string       `json:"cryptFilenameEncryption,omitempty"`
	CryptDirectoryNameEncryption bool         `json:"cryptDirectoryNameEncryption,omitempty"`
	CryptFilenameEncoding        string       `json:"cryptFilenameEncoding,omitempty"`
	CryptEncryptedSuffix         string       `json:"cryptEncryptedSuffix,omitempty"`
	Enabled                      bool         `json:"enabled"`
	WatchEnabled                 bool         `json:"watchEnabled"`
	OneShot                      bool         `json:"oneShot"`
	OneshotsDirectory            string       `json:"oneshotsDirectory"`
	CoverPolicy                  string       `json:"coverPolicy,omitempty"`
	UnionParentID                string       `json:"unionParentId,omitempty"`
	UnionParentName              string       `json:"unionParentName,omitempty"`
	UnionPriority                int          `json:"unionPriority,omitempty"`
	UnionLayers                  []UnionLayer `json:"unionLayers,omitempty"`
	CreatedAt                    string       `json:"createdAt"`
	UpdatedAt                    string       `json:"updatedAt"`
	LastScanStartedAt            *string      `json:"lastScanStartedAt"`
	LastScanCompletedAt          *string      `json:"lastScanCompletedAt"`
	LastScanStatus               string       `json:"lastScanStatus"`
	LastScanError                string       `json:"lastScanError"`
	SeriesCount                  int64        `json:"seriesCount"`
	BookCount                    int64        `json:"bookCount"`
	ComicBytes                   int64        `json:"comicBytes"`
	MetadataChainNeedsRematch    bool         `json:"metadataChainNeedsRematch"`
}

func (l Library) PublicID() string {
	if l.ShortID != "" {
		return l.ShortID
	}
	return l.ID
}

// NormalizeProviderString normalizes a raw provider string via providercap.NormalizeProvider.
// Legacy empty "" and "115" normalize to Provider115; unrecognized strings fail closed to "".
func NormalizeProviderString(raw string) string {
	kind, _ := providercap.NormalizeProvider(raw)
	return string(kind)
}

// normalizeScannedProvider canonicalizes known provider strings (including legacy "" -> "115")
// while preserving unrecognized raw strings intact so subsequent Caps()/EffectiveProvider()
// calls remain idempotently fail-closed instead of misinterpreting "" as legacy Provider115.
func normalizeScannedProvider(raw string) string {
	if kind, ok := providercap.NormalizeProvider(raw); ok {
		return string(kind)
	}
	return strings.TrimSpace(raw)
}

// IsPhysicalArchiveProvider reports whether a non-empty provider identifier backs
// byte-level physical archive files (115, local, webdav, gdrive).
func IsPhysicalArchiveProvider(provider string) bool {
	if strings.TrimSpace(provider) == "" {
		return false
	}
	return providercap.Spec(provider).HasPhysicalArchiveBytes
}

// IsRemoteMountProvider reports whether a non-empty provider identifier is a virtual
// remote mount source (remote_ma, suwayomi) without underlying physical archive files.
func IsRemoteMountProvider(provider string) bool {
	if strings.TrimSpace(provider) == "" {
		return false
	}
	return providercap.Spec(provider).IsVirtualRemoteMount
}

func (l Library) EffectiveProvider() string {
	return NormalizeProviderString(l.ProviderType)
}

// Caps returns the fail-closed capability matrix for this library (respecting CryptEnabled).
func (l Library) Caps() providercap.Capabilities {
	return providercap.EffectiveCaps(l.ProviderType, l.CryptEnabled)
}

func (l Library) IsPhysicalArchive() bool {
	return l.Caps().HasPhysicalArchiveBytes
}

func (l Library) IsRemoteMount() bool {
	return l.Caps().IsVirtualRemoteMount
}

func (l Library) IsUnion() bool {
	return l.Caps().IsUnion
}

type Series struct {
	ID              string
	ShortID         string
	LibraryID       string
	CID             string
	Name            string
	RelativePath    string
	OneShot         bool
	OneShotOverride bool
	FileModifiedAt  *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	BooksCount      int
}

func (s Series) PublicID() string {
	if s.ShortID != "" {
		return s.ShortID
	}
	return s.ID
}

func (s Series) EffectiveOneShot() bool {
	return s.OneShot || (s.OneShotOverride && s.BooksCount == 1)
}

type Author struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

type WebLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Link is the Komga metadata link representation.
type Link = WebLink

type AlternateTitle struct {
	Label string `json:"label"`
	Title string `json:"title"`
}

type ScrapeCandidateSummary struct {
	SubjectID     int64    `json:"subjectId"`
	Name          string   `json:"name"`
	NameCN        string   `json:"nameCn"`
	Authors       []string `json:"authors"`
	PlatformLabel string   `json:"platformLabel"`
	TotalVolumes  *int     `json:"totalVolumes,omitempty"`
	Rank          int      `json:"rank,omitempty"`
	Score         *float64 `json:"score,omitempty"`
	Confidence    float64  `json:"confidence"`
	CoverURL      string   `json:"coverUrl"`
	Reason        string   `json:"reason,omitempty"`
}

type SeriesMetadata struct {
	SeriesID            string                   `json:"seriesId"`
	BgmSubjectID        *int64                   `json:"bgmSubjectId,omitempty"`
	ExtSourceID         string                   `json:"extSourceId,omitempty"`
	ExtEntryID          string                   `json:"extEntryId,omitempty"`
	ExtCoverURL         string                   `json:"-"`
	ExtCoverPath        string                   `json:"-"`
	MatchOrigin         string                   `json:"matchOrigin,omitempty"`
	ScrapeStatus        string                   `json:"scrapeStatus"`
	ScrapeConfidence    float64                  `json:"scrapeConfidence"`
	ScrapeSyncedAt      *string                  `json:"scrapeSyncedAt,omitempty"`
	ScrapeCandidates    []ScrapeCandidateSummary `json:"scrapeCandidates"`
	CoverSource         string                   `json:"coverSource"`
	BgmCoverURL         string                   `json:"bgmCoverUrl,omitempty"`
	BgmCoverPath        string                   `json:"-"`
	BgmRank             *int                     `json:"bgmRank,omitempty"`
	BgmScore            *float64                 `json:"bgmScore,omitempty"`
	Status              string                   `json:"status"`
	StatusLock          bool                     `json:"statusLock"`
	Title               string                   `json:"title"`
	TitleLock           bool                     `json:"titleLock"`
	TitleSort           string                   `json:"titleSort"`
	TitleSortLock       bool                     `json:"titleSortLock"`
	Summary             string                   `json:"summary"`
	SummaryLock         bool                     `json:"summaryLock"`
	ReadingDirection    string                   `json:"readingDirection"`
	ReadingDirLock      bool                     `json:"readingDirectionLock"`
	Publisher           string                   `json:"publisher"`
	PublisherLock       bool                     `json:"publisherLock"`
	AgeRating           *int                     `json:"ageRating"`
	AgeRatingLock       bool                     `json:"ageRatingLock"`
	Language            string                   `json:"language"`
	LanguageLock        bool                     `json:"languageLock"`
	TotalBookCount      *int                     `json:"totalBookCount"`
	TotalEpisodeCount   *int                     `json:"totalEpisodeCount,omitempty"`
	TotalBookCountLock  bool                     `json:"totalBookCountLock"`
	ReleaseDate         string                   `json:"releaseDate"`
	ReleaseDateLock     bool                     `json:"releaseDateLock"`
	Genres              []string                 `json:"genres"`
	GenresLock          bool                     `json:"genresLock"`
	Tags                []string                 `json:"tags"`
	TagsLock            bool                     `json:"tagsLock"`
	Authors             []Author                 `json:"authors"`
	AuthorsLock         bool                     `json:"authorsLock"`
	AlternateTitles     []AlternateTitle         `json:"alternateTitles"`
	AlternateTitlesLock bool                     `json:"alternateTitlesLock"`
	Links               []WebLink                `json:"links"`
	LinksLock           bool                     `json:"linksLock"`
	SharingLabels       []string                 `json:"sharingLabels"`
	SharingLabelsLock   bool                     `json:"sharingLabelsLock"`
	IsNSFW              bool                     `json:"isNsfw"`
	NSFWLock            bool                     `json:"nsfwLock"`
	UpdatedAt           time.Time                `json:"updatedAt"`

	titleSourceProjection string
	// Explicit source values can replace a fallback inferred from Bangumi.
	readingDirectionInferred bool
}

type BangumiScrapeRun struct {
	ID              string   `json:"id"`
	LibraryID       *string  `json:"libraryId"`
	LibraryName     string   `json:"libraryName"`
	LibraryIDs      []string `json:"libraryIds,omitempty"`
	Mode            string   `json:"mode"`
	Force           bool     `json:"force"`
	Status          string   `json:"status"`
	TotalSeries     int      `json:"totalSeries"`
	ProcessedSeries int      `json:"processedSeries"`
	MatchedCount    int      `json:"matchedCount"`
	UnmatchedCount  int      `json:"unmatchedCount"`
	SkippedCount    int      `json:"skippedCount"`
	FailedCount     int      `json:"failedCount"`
	CurrentSeries   string   `json:"currentSeries"`
	Errors          []string `json:"errors"`
	CancelRequested bool     `json:"cancelRequested"`
	StartedAt       *string  `json:"startedAt"`
	CompletedAt     *string  `json:"completedAt"`
	CreatedAt       string   `json:"createdAt"`
}

type Book struct {
	ID                   string
	ShortID              string
	SeriesID             string
	LibraryID            string
	FileID               string
	ParentCID            string
	Name                 string
	Size                 int64
	PickCode             string
	SHA1                 string
	FileCreatedAt        *time.Time
	FileModifiedAt       *time.Time
	NumberSort           float64
	CreatedAt            time.Time
	UpdatedAt            time.Time
	PageCount            int
	EPUBModeOverride     string
	EPUBLayout           string
	EPUBLayoutVersion    string
	ReadingDirHint       string
	RawSize              int64
	NeedSizeCalibration  bool
	ResourceKey          string
	VirtualChaptersState string
	VirtualChaptersCount int
}

func (b Book) PublicID() string {
	if b.ShortID != "" {
		return b.ShortID
	}
	return b.ID
}

type SeriesReadProgress struct {
	BooksCount                   int     `json:"booksCount"`
	BooksReadCount               int     `json:"booksReadCount"`
	BooksUnreadCount             int     `json:"booksUnreadCount"`
	BooksInProgressCount         int     `json:"booksInProgressCount"`
	LastReadContinuousNumberSort float64 `json:"lastReadContinuousNumberSort"`
	MaxNumberSort                float64 `json:"maxNumberSort"`
}

type BookReadProgress struct {
	BookID      string
	SeriesID    string
	Completed   bool
	Page        *int
	ReadDate    *time.Time
	CompletedAt *time.Time
	UpdatedAt   time.Time
}

type Collection struct {
	KoboSync  bool      `json:"koboSync"`
	ID        string    `json:"id"`
	ShortID   string    `json:"-"`
	Name      string    `json:"name"`
	Ordered   bool      `json:"ordered"`
	SeriesIDs []string  `json:"seriesIds"`
	Filtered  bool      `json:"filtered"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (c Collection) PublicID() string {
	if c.ShortID != "" {
		return c.ShortID
	}
	return c.ID
}

type ReadList struct {
	KoboSync  bool      `json:"koboSync"`
	ID        string    `json:"id"`
	ShortID   string    `json:"-"`
	Name      string    `json:"name"`
	Summary   string    `json:"summary"`
	Ordered   bool      `json:"ordered"`
	BookIDs   []string  `json:"bookIds"`
	Filtered  bool      `json:"filtered"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (r ReadList) PublicID() string {
	if r.ShortID != "" {
		return r.ShortID
	}
	return r.ID
}

type BookPageProgress struct {
	BookID         string
	SeriesID       string
	LastLoadedPage int
	MaxLoadedPage  int
	PageCount      int
	UpdatedAt      time.Time
}

type BookPageProgressView struct {
	BookPageProgress
	BookName   string
	NumberSort float64
}

type ArchiveIndexStats struct {
	BookID        string
	Version       string
	PageCount     int
	Duration      time.Duration
	CompletedAt   time.Time
	HasDuration   bool
	Current       bool
	BookName      string
	BookNumber    float64
	BookSeriesID  string
	BookLibraryID string
}

type DownloadStats struct {
	BookID      string
	SeriesID    string
	Bytes       int64
	Duration    time.Duration
	Samples     int64
	UpdatedAt   time.Time
	HasDownload bool
}

type SeriesPerformanceStats struct {
	BooksCount         int
	IndexedBooksCount  int
	IndexAverage       time.Duration
	IndexLatestAt      time.Time
	IndexDurationCount int
	CoverDuration      time.Duration
	CoverCompletedAt   time.Time
	HasCoverDuration   bool
	DownloadBytes      int64
	DownloadDuration   time.Duration
	DownloadSamples    int64
	DownloadLatestAt   time.Time
	HasDownload        bool
}

type GlobalPerformanceStats struct {
	IndexCount             int64 `json:"indexCount"`
	IndexAverageDurationNs int64 `json:"indexAverageDurationNs"`
	CoverCount             int64 `json:"coverCount"`
	CoverAverageDurationNs int64 `json:"coverAverageDurationNs"`
	DownloadBytes          int64 `json:"downloadBytes"`
	DownloadDurationNs     int64 `json:"downloadDurationNs"`
	DownloadSamples        int64 `json:"downloadSamples"`
}

type ScanRun struct {
	ID                string  `json:"id"`
	LibraryID         *string `json:"libraryId"`
	LibraryName       string  `json:"libraryName"`
	ProviderType      string  `json:"providerType,omitempty"`
	WebDAVAccountName string  `json:"webdavAccountName,omitempty"`
	GDriveAccountName string  `json:"gdriveAccountName,omitempty"`
	RemoteAccountName string  `json:"remoteAccountName,omitempty"`
	Status            string  `json:"status"`
	TriggerType       string  `json:"triggerType"`
	StartedAt         *string `json:"startedAt"`
	CompletedAt       *string `json:"completedAt"`
	DirectoriesSeen   int64   `json:"directoriesSeen"`
	FilesSeen         int64   `json:"filesSeen"`
	SeriesSeen        int64   `json:"seriesSeen"`
	BooksSeen         int64   `json:"booksSeen"`
	CurrentPath       string  `json:"currentPath"`
	Error             string  `json:"error"`
	CancelRequested   bool    `json:"cancelRequested"`
	CreatedAt         string  `json:"createdAt"`
}

type CacheStats struct {
	Type  string `json:"type"`
	Files int64  `json:"files"`
	Bytes int64  `json:"bytes"`
}

type LibrarySchedule struct {
	LibraryID            string   `json:"libraryId"`
	Enabled              bool     `json:"enabled"`
	Frequency            string   `json:"frequency"` // "daily" | "weekly"
	Weekday              int      `json:"weekday"`   // 0=Sunday .. 6=Saturday
	TimeOfDay            string   `json:"timeOfDay"` // "HH:MM" in server local time
	ScanMemberLibraryIDs []string `json:"scanMemberLibraryIds"`
	AutoBangumi          bool     `json:"autoBangumi"`
	AutoCoverLimit       int      `json:"autoCoverLimit"` // 0 = disabled (default), -1 = unlimited (local/SMB), >0 = cap
	LastRunAt            *string  `json:"lastRunAt"`
	LastSlotKey          string   `json:"lastSlotKey,omitempty"`
	UpdatedAt            string   `json:"updatedAt"`
}

type LibrarySweepPref struct {
	LibraryID            string   `json:"libraryId"`
	Remembered           bool     `json:"remembered"`
	ExtractLocalCover    bool     `json:"extractLocalCover"`
	ExtractRemoteCover   bool     `json:"extractRemoteCover"`
	RemoteCoverLimit     int      `json:"remoteCoverLimit"` // -1 = unlimited, 1..10000 = per-run cap (default 5)
	ScanMemberLibraryIDs []string `json:"scanMemberLibraryIds"`
	UpdatedAt            string   `json:"updatedAt,omitempty"`
}

type PipelineRun struct {
	ID                string   `json:"id"`
	LibraryID         string   `json:"libraryId"`
	LibraryName       string   `json:"libraryName"`
	ProviderType      string   `json:"providerType,omitempty"`
	WebDAVAccountName string   `json:"webdavAccountName,omitempty"`
	GDriveAccountName string   `json:"gdriveAccountName,omitempty"`
	RemoteAccountName string   `json:"remoteAccountName,omitempty"`
	TriggerType       string   `json:"triggerType"`
	Status            string   `json:"status"` // queued | running | success | partial | failed | canceled
	Stage             string   `json:"stage"`  // queued | scan | union_refresh | bangumi | cover | done
	ScanRunIDs        []string `json:"scanRunIds"`
	BangumiRunID      string   `json:"bangumiRunId,omitempty"`
	CoverRunID        string   `json:"coverRunId,omitempty"`
	Summary           string   `json:"summary"`
	Error             string   `json:"error"`
	CancelRequested   bool     `json:"cancelRequested"`
	StartedAt         *string  `json:"startedAt"`
	CompletedAt       *string  `json:"completedAt"`
	CreatedAt         string   `json:"createdAt"`
}

type BangumiMatch struct {
	SeriesID          string `json:"seriesId"`
	Title             string `json:"title"`
	OriginalName      string `json:"originalName"`
	LibraryID         string `json:"libraryId"`
	LibraryName       string `json:"libraryName"`
	ProviderType      string `json:"providerType"`
	WebDAVAccountName string `json:"webdavAccountName,omitempty"`
	GDriveAccountName string `json:"gdriveAccountName,omitempty"`
	RemoteAccountName string `json:"remoteAccountName,omitempty"`
	BooksCount        int    `json:"booksCount"`
	BooksReadCount    int    `json:"booksReadCount"`
	OneShot           bool   `json:"oneshot"`
	URL               string `json:"url"`
}

type ExternalIngestLog struct {
	Seq             int64  `json:"seq"`
	IngestID        string `json:"ingestId"`
	Source          string `json:"source"`
	LibraryID       string `json:"libraryId"`
	LibraryName     string `json:"libraryName"`
	ProviderType    string `json:"providerType"`
	Action          string `json:"action"`
	PathsSummary    string `json:"pathsSummary"`
	Status          string `json:"status"`
	SeriesAdded     int    `json:"seriesAdded"`
	BooksAdded      int    `json:"booksAdded"`
	BooksRemoved    int    `json:"booksRemoved"`
	ScrapeTriggered bool   `json:"scrapeTriggered"`
	Error           string `json:"error"`
	CreatedAt       string `json:"createdAt"`
	CompletedAt     string `json:"completedAt"`
}
