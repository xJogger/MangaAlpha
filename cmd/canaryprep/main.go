package main

// INVARIANT(§2.8, §2.9)

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
	_ "modernc.org/sqlite"
)

const (
	mainDBFilename     = "fake-komga-115.db"
	bangumiDirName     = "bangumi"
	bangumiDBFilename  = "bangumi-archive.db"
	bangumiFTSFilename = "bangumi-archive.fts.db"
	extmetaDirName     = "extmeta"
	canaryAPIKeyFile   = ".canary_api_key" //nolint:gosec // G101: temporary canary key filename, not a credential
	synthSourceID      = "canary_synth_gallery"
	synthSourceName    = "Canary Synthetic Gallery"

	targetTermsSchemaVersion     = "6"
	legacyTermsSchemaVersion     = "5"
	targetImportFormatVersionInt = 6
	targetFTSSchemaVersion       = "4"
	legacyFTSSchemaVersion       = "3"
	targetCJKIndexVersion        = "2"
	legacyCJKIndexVersion        = "1"
	targetMainFTSVersion         = "v4"
	legacyMainFTSVersion         = "v3"
	shortIDReadySettingKey       = "short_id_v1_ready"
	seriesSortKeysV2SettingKey   = "series_sort_keys_v2"
	bookVersionV2SettingKey      = "book_version_v2_ready"
	bangumiRelReverseIndex       = "idx_bgm_subject_relations_rel"
	// Strictly exceeds extmeta surgicalPatchThreshold() = 100_000 so default
	// sandboxes exercise in-place surgical patching instead of full rebuild.
	defaultSynthExtmetaRows = 100001
	// Must match internal/bangumi/service.go settingArchiveLegacyUpgradeAttempt.
	settingArchiveLegacyUpgradeAttempt = "bangumi_archive_auto_upgrade_attempted_v6"

	// Valid Argon2id placeholder hash (matches internal/database/auth.go dummyArgonHash).
	placeholderAdminHash = "$argon2id$v=19$m=32768,t=2,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

	// Living-fossil sentinel IDs and realistic pre-v4.7.2 fixture constants.
	canaryFossilPrefix        = "canary_fossil_"
	canaryFossilPrefixUpper   = "canary_fossil`" // ASCII '_' (0x5F) + 1 == '`' (0x60) for exact range scans
	canaryFossilLocalLibID    = "canary_fossil_lib_local"
	canaryFossilUnionLibID    = "canary_fossil_lib_union"
	canaryFossilSeriesS1ID    = "canary_fossil_series_s1"
	canaryFossilSeriesUnionID = "canary_fossil_series_union"
	canaryFossilBookS1ID      = "canary_fossil_book_s1"
	canaryFossilBookS2ID      = "canary_fossil_book_s2"
	canaryFossilBookS3ID      = "canary_fossil_book_s3"
	canaryFossilBookS4ID      = "canary_fossil_book_s4"
	canaryFossilBookS4S2ID    = "canary_fossil_book_s4_s2"
	canaryFossilBookS4S3ID    = "canary_fossil_book_s4_s3"
	canaryFossilColS5ID       = "canary_fossil_col_s5"
	canaryFossilRLS5ID        = "canary_fossil_rl_s5"
	canaryFossilKoboDevID     = "canary_fossil_kobo_dev"

	canaryFossilS1FileID       = "local:canary_fossil/FossilSeries/Vol01.cbz"
	canaryFossilS1LegacyMtime  = "2025-08-12T14:03:22.184920311Z"
	canaryFossilS1AlignedMtime = "2025-08-12T14:03:22.184Z"
	canaryFossilS1SHA1         = "f055110000000000000000000000000000000001"
	canaryFossilS1Size         = int64(1048576)

	canaryFossilS2FileID       = `local:C:\MangaVault\FossilSeries\Vol02.cbz`
	canaryFossilS2LegacyMtime  = "2025-09-01T08:15:09.907654321Z"
	canaryFossilS2AlignedMtime = "2025-09-01T08:15:09.907Z"
	canaryFossilS2SHA1         = "f055110000000000000000000000000000000002"
	canaryFossilS2Size         = int64(2097152)

	canaryFossilS3FileID      = "local:canary_fossil/FossilSeries/Vol03.cbz"
	canaryFossilS3LegacyMtime = "1970-01-01T00:00:00Z"
	canaryFossilS3SHA1        = "f055110000000000000000000000000000000003"
	canaryFossilS3Size        = int64(3145728)

	canaryFossilS4FileID   = "union:canary_fossil/FossilSeries/Vol01.cbz"
	canaryFossilS4S2FileID = "union:canary_fossil/FossilSeries/Vol02.cbz"
	canaryFossilS4S3FileID = "union:canary_fossil/FossilSeries/Vol03.cbz"

	seriesThumbsRelDir      = "thumbnails/series"
	bookThumbsRelDir        = "book-thumbnails"
	maxSampledThumbCount    = 15
	maxSampledThumbFileSize = int64(2 * 1024 * 1024) // 2 MiB
)

var (
	validSourceIDRe     = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	maxCloneExtmetaSize = int64(1536 * 1024 * 1024) // 1.5 GiB
)

type dirtyGallerySeed struct {
	title           string
	titleJPN        string
	legacyNormTitle string
	legacyNormAlt   string
	legacyFTSText   string
	omitLegacyFTS   bool
}

// All-ages synthetic dirty Unicode entries covering Kangxi radicals, halfwidth
// katakana, hiragana/katakana NFD dakuten/handakuten, Latin NFD, and a lone
// Kangxi radical omitted from legacy v1 ext_fts to exercise v1 -> v2 surgical patching.
var synthDirtyGalleryEntries = []dirtyGallerySeed{
	{
		title:           "[白鸟] ⿁火のランタン ⿓の冒険",
		titleJPN:        "[白鸟] ⿓と⿂の青空図鑑",
		legacyNormTitle: "白鸟火のランタンの冒険",
		legacyNormAlt:   "白鸟との青空図鑑",
		legacyFTSText:   "白 鸟 火 の ラ ン タ ン の 冒 険",
	},
	{
		title:           "[星川] ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ",
		titleJPN:        "[星川] ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ",
		legacyNormTitle: "星川ｽﾀｰﾗｲﾄｶﾞｸｴﾝ",
		legacyNormAlt:   "星川ｽﾀｰﾗｲﾄｶﾞｸｴﾝ",
		legacyFTSText:   "星 川 ｽﾀｰﾗｲﾄ ｶﾞｸｴﾝ",
	},
	{
		title:           "[青空堂] あおそ\u3099ら星図",
		titleJPN:        "[青空堂] ホ\u309Aケット星図",
		legacyNormTitle: "青空堂あおそら星図",
		legacyNormAlt:   "青空堂ホケット星図",
		legacyFTSText:   "青 空 堂 あ お そ ら 星 図",
	},
	{
		title:           "[Atelier] Cafe\u0301 Lumie\u0300re",
		titleJPN:        "[Atelier] Cafe\u0301 Lumie\u0300re",
		legacyNormTitle: "ateliercafe\u0301lumie\u0300re",
		legacyNormAlt:   "ateliercafe\u0301lumie\u0300re",
		legacyFTSText:   "atelier cafe lumie re",
	},
	{
		title:           "⿓⿂",
		titleJPN:        "",
		legacyNormTitle: "",
		legacyNormAlt:   "",
		legacyFTSText:   "",
		omitLegacyFTS:   true,
	},
}

type clonedDBInfo struct {
	SrcPath  string `json:"srcPath,omitempty"`
	DstPath  string `json:"dstPath"`
	SrcBytes int64  `json:"srcBytes,omitempty"`
	DstBytes int64  `json:"dstBytes"`
}

type extmetaPrepInfo struct {
	ID           string `json:"id"`
	Action       string `json:"action"` // "cloned" | "disabled_oversize" | "disabled_missing" | "synthesized"
	SchemaType   string `json:"schemaType,omitempty"`
	UpstreamPath string `json:"upstreamPath,omitempty"`
	SidecarPath  string `json:"sidecarPath,omitempty"`
	RowCount     int64  `json:"rowCount,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type rollbackSummary struct {
	MainFTSSeriesVersion  string `json:"mainFtsSeriesVersion"`
	MainFTSBooksVersion   string `json:"mainFtsBooksVersion"`
	ShortIDReadyReset     bool   `json:"shortIdV1ReadyReset"`
	SeriesSortKeysV2Reset bool   `json:"seriesSortKeysV2Reset"`
	BookVersionV2Reset    bool   `json:"bookVersionV2ReadyReset"`
	BangumiTermsVersion   string `json:"bangumiTermsVersion,omitempty"`
	BangumiRelIdxDropped  bool   `json:"bangumiRelIdxDropped"`
	BangumiFTSVersion     string `json:"bangumiFtsVersion,omitempty"`
	ExtmetaCJKVersionsSet int    `json:"extmetaCjkVersionsSet"`
}

type sampledThumbnailInfo struct {
	Kind           string `json:"kind"` // "series" | "book"
	InternalID     string `json:"internalId"`
	FileID         string `json:"fileId,omitempty"`
	CID            string `json:"cid,omitempty"`
	Name           string `json:"name,omitempty"`
	RelPath        string `json:"relPath"`
	Bytes          int64  `json:"bytes"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	IsSentinel     bool   `json:"isSentinel"`
}

type sentinelInjectedCaps struct {
	SeriesThumbnails      bool `json:"seriesThumbnails"`
	BookThumbnails        bool `json:"bookThumbnails"`
	ZipIndexes            bool `json:"zipIndexes"`
	BookMetadataComicInfo bool `json:"bookMetadataComicInfo"`
	EPUBLayoutVersion     bool `json:"epubLayoutVersion"`
	Union                 bool `json:"union"`
	ReadProgress          bool `json:"readProgress"`
	Collections           bool `json:"collections"`
	Readlists             bool `json:"readlists"`
	Kobo                  bool `json:"kobo"`
}

func fullSentinelCaps() sentinelInjectedCaps {
	return sentinelInjectedCaps{
		SeriesThumbnails:      true,
		BookThumbnails:        true,
		ZipIndexes:            true,
		BookMetadataComicInfo: true,
		EPUBLayoutVersion:     true,
		Union:                 true,
		ReadProgress:          true,
		Collections:           true,
		Readlists:             true,
		Kobo:                  true,
	}
}

type conservationBaseline struct {
	BooksTotal                  int64  `json:"booksTotal"`
	SeriesTotal                 int64  `json:"seriesTotal"`
	ValidSeriesThumbnails       int64  `json:"validSeriesThumbnails"`
	ValidBookThumbnails         int64  `json:"validBookThumbnails"`
	ValidZipIndexes             int64  `json:"validZipIndexes"`
	ValidComicInfoVersions      int64  `json:"validComicInfoVersions"`
	ValidEPUBLayoutVersions     int64  `json:"validEPUBLayoutVersions"`
	ReadProgressTotal           int64  `json:"readProgressTotal"`
	ReadProgressCompleted       int64  `json:"readProgressCompleted"`
	CollectionSeriesTotal       int64  `json:"collectionSeriesTotal"`
	ReadlistBooksTotal          int64  `json:"readlistBooksTotal"`
	KoboActiveEntitlementsTotal int64  `json:"koboActiveEntitlementsTotal"`
	CollectionsTotal            *int64 `json:"collectionsTotal,omitempty"`
	ReadlistsTotal              *int64 `json:"readlistsTotal,omitempty"`
	SeriesTagsTotal             *int64 `json:"seriesTagsTotal,omitempty"`
}

type resolvedSampledThumbnail struct {
	Kind             string `json:"kind"` // "series" | "book"
	InternalID       string `json:"internalId"`
	PublicID         string `json:"publicId"`
	Endpoint         string `json:"endpoint,omitempty"`
	RelPath          string `json:"relPath"`
	ExpectedMinBytes int64  `json:"expectedMinBytes"`
	ExpectedSHA256   string `json:"expected_sha256,omitempty"`
	IsSentinel       bool   `json:"isSentinel"`
}

type conservationAuditReport struct {
	Passed                    bool                       `json:"passed"`
	Pre                       conservationBaseline       `json:"pre"`
	Post                      conservationBaseline       `json:"post"`
	SentinelsVerified         bool                       `json:"sentinelsVerified"`
	ResolvedSampledThumbnails []resolvedSampledThumbnail `json:"resolvedSampledThumbnails"`
	Failures                  []string                   `json:"failures"`
}

type prepareReport struct {
	SrcDataDir                string                 `json:"srcDataDir,omitempty"`
	SrcMainDB                 string                 `json:"srcMainDb,omitempty"`
	LiveAuxFallbackDir        string                 `json:"liveAuxFallbackDir,omitempty"`
	ThumbsSrcDir              string                 `json:"thumbsSrcDir,omitempty"`
	DstDataDir                string                 `json:"dstDataDir"`
	PreserveVersions          bool                   `json:"preserveVersions,omitempty"`
	EnsureAuxSurgicalExercise bool                   `json:"ensureAuxSurgicalExercise,omitempty"`
	APIKeyPath                string                 `json:"apiKeyPath"`
	AdminUserID               string                 `json:"adminUserId"`
	MainDB                    clonedDBInfo           `json:"mainDb"`
	BangumiArchiveDB          *clonedDBInfo          `json:"bangumiArchiveDb,omitempty"`
	BangumiFTSDB              *clonedDBInfo          `json:"bangumiFtsDb,omitempty"`
	SynthExtmeta              bool                   `json:"synthExtmeta"`
	SynthExtmetaRows          int                    `json:"synthExtmetaRows,omitempty"`
	ExtmetaSources            []extmetaPrepInfo      `json:"extmetaSources"`
	SanitizedTables           []string               `json:"sanitizedTables"`
	SentinelsInjected         bool                   `json:"sentinelsInjected"`
	SentinelCapabilities      *sentinelInjectedCaps  `json:"sentinelCapabilities,omitempty"`
	SampledThumbnails         []sampledThumbnailInfo `json:"sampledThumbnails"`
	SampledThumbnailSkips     map[string]int         `json:"sampledThumbnailSkips"`
	ConservationBaseline      conservationBaseline   `json:"conservationBaseline"`
	Rollbacks                 rollbackSummary        `json:"rollbacks"`
	DurationMs                int64                  `json:"durationMs"`
}

type resolveThumbnailProbesReport struct {
	DataDir    string                     `json:"dataDir"`
	Passed     bool                       `json:"passed"`
	Probes     []resolvedSampledThumbnail `json:"probes"`
	Failures   []string                   `json:"failures"`
	DurationMs int64                      `json:"durationMs"`
}

type dbCheckResult struct {
	Path       string   `json:"path"`
	Present    bool     `json:"present"`
	QuickCheck []string `json:"quickCheck,omitempty"`
}

type sidecarVerifyResult struct {
	ID              string   `json:"id"`
	Path            string   `json:"path"`
	Ready           bool     `json:"ready"`
	Present         bool     `json:"present"`
	QuickCheck      []string `json:"quickCheck,omitempty"`
	CJKIndexVersion string   `json:"cjkIndexVersion,omitempty"`
}

type verifyReport struct {
	DataDir             string                   `json:"dataDir"`
	ExpectUpgraded      bool                     `json:"expectUpgraded"`
	Passed              bool                     `json:"passed"`
	MainDB              dbCheckResult            `json:"mainDb"`
	MainFTSSeriesVer    string                   `json:"mainFtsSeriesVersion,omitempty"`
	MainFTSBooksVer     string                   `json:"mainFtsBooksVersion,omitempty"`
	ShortIDReady        string                   `json:"shortIdV1Ready,omitempty"`
	SeriesSortKeysV2    string                   `json:"seriesSortKeysV2,omitempty"`
	BookVersionV2Ready  string                   `json:"bookVersionV2Ready,omitempty"`
	EmptyShortIDCounts  map[string]int64         `json:"emptyShortIdCounts,omitempty"`
	BangumiArchiveDB    dbCheckResult            `json:"bangumiArchiveDb"`
	BangumiTermsVersion string                   `json:"bangumiTermsVersion,omitempty"`
	BangumiRelRevIndex  bool                     `json:"bangumiRelReverseIndexPresent"`
	BangumiFTSDB        dbCheckResult            `json:"bangumiFtsDb"`
	BangumiFTSVersion   string                   `json:"bangumiFtsVersion,omitempty"`
	BangumiFTSSourceSig string                   `json:"bangumiFtsSourceSig,omitempty"`
	Sidecars            []sidecarVerifyResult    `json:"sidecars"`
	ConservationAudit   *conservationAuditReport `json:"conservationAudit,omitempty"`
	Failures            []string                 `json:"failures"`
	DurationMs          int64                    `json:"durationMs"`
}

type backupReport struct {
	SrcDB      string   `json:"srcDb"`
	DstDB      string   `json:"dstDb"`
	SrcBytes   int64    `json:"srcBytes"`
	DstBytes   int64    `json:"dstBytes"`
	QuickCheck []string `json:"quickCheck"`
	Passed     bool     `json:"passed"`
	DurationMs int64    `json:"durationMs"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "canaryprep:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("subcommand required: prepare, verify, audit-upgraded, resolve-thumbnail-probes, or backup")
	}
	switch args[0] {
	case "prepare":
		return runPrepare(ctx, args[1:], stdout, stderr)
	case "verify":
		return runVerify(ctx, args[1:], stdout, stderr)
	case "audit-upgraded":
		return runAuditUpgraded(ctx, args[1:], stdout, stderr)
	case "resolve-thumbnail-probes":
		return runResolveThumbnailProbes(ctx, args[1:], stdout, stderr)
	case "backup":
		return runBackup(ctx, args[1:], stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q (want prepare, verify, audit-upgraded, resolve-thumbnail-probes, or backup)", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintf(w, "  canaryprep prepare (--src-data-dir <dir> | --src-main-db <file.db>) --dst-data-dir <sandbox_dir> [--preserve-versions] [--ensure-aux-surgical-exercise] [--live-aux-fallback-dir <dir>] [--thumbs-src-dir <dir>] [--synth-extmeta-rows %d]\n", defaultSynthExtmetaRows)
	fmt.Fprintln(w, "  canaryprep verify  --data-dir <sandbox_dir> [--expect-upgraded] [--prepare-report <prepare-report.json>]")
	fmt.Fprintln(w, "  canaryprep audit-upgraded --data-dir <sandbox_dir> [--prepare-report <prepare-report.json>]")
	fmt.Fprintln(w, "  canaryprep resolve-thumbnail-probes --data-dir <sandbox_dir> [--prepare-report <prepare-report.json>]")
	fmt.Fprintln(w, "  canaryprep backup  --src-db <db_path> --dst-db <backup_path>")
}

func runPrepare(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
	fs := flag.NewFlagSet("canaryprep prepare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var srcDir, srcMainDBFlag, liveAuxFallbackDir, thumbsSrcDir, dstDir string
	var synthRows int
	var preserveVersions, ensureAuxSurgical bool
	fs.StringVar(&srcDir, "src-data-dir", "", "source data directory (opened strictly read-only)")
	fs.StringVar(&srcMainDBFlag, "src-main-db", "", "single-file source main SQLite database (mutually exclusive with --src-data-dir; opened strictly read-only)")
	fs.StringVar(&liveAuxFallbackDir, "live-aux-fallback-dir", "", "optional read-only fallback directory supplying Bangumi/extmeta auxiliary DBs")
	fs.StringVar(&thumbsSrcDir, "thumbs-src-dir", "", "optional read-only thumbnail source directory (guarantees >= 15 real probes via copy or PNG materialization)")
	fs.StringVar(&dstDir, "dst-data-dir", "", "destination sandbox data directory")
	fs.IntVar(&synthRows, "synth-extmeta-rows", defaultSynthExtmetaRows, "synthetic gallery_v1 row count when no eligible local extmeta sidecar exists")
	fs.BoolVar(&preserveVersions, "preserve-versions", false, "preserve authentic source schema & version markers without rolling back main or aux DBs")
	fs.BoolVar(&ensureAuxSurgical, "ensure-aux-surgical-exercise", false, "when set with --preserve-versions and aux DBs are already at latest v6/v2, exercise surgical aux rollback/synth")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	srcDir = strings.TrimSpace(srcDir)
	srcMainDBFlag = strings.TrimSpace(srcMainDBFlag)
	liveAuxFallbackDir = strings.TrimSpace(liveAuxFallbackDir)
	thumbsSrcDir = strings.TrimSpace(thumbsSrcDir)
	dstDir = strings.TrimSpace(dstDir)
	if dstDir == "" {
		return errors.New("--dst-data-dir is required")
	}
	if (srcDir == "" && srcMainDBFlag == "") || (srcDir != "" && srcMainDBFlag != "") {
		return errors.New("exactly one of --src-data-dir or --src-main-db is required")
	}
	if synthRows < 1 {
		return errors.New("--synth-extmeta-rows must be positive")
	}

	var srcResolved, srcMain string
	if srcDir != "" {
		var err error
		srcResolved, err = resolveExistingDir(srcDir)
		if err != nil {
			return fmt.Errorf("resolve --src-data-dir: %w", err)
		}
		srcMain = filepath.Join(srcResolved, mainDBFilename)
	} else {
		var err error
		srcMain, err = resolveExistingFile(srcMainDBFlag)
		if err != nil {
			return fmt.Errorf("resolve --src-main-db: %w", err)
		}
	}

	var auxFallbackResolved string
	if liveAuxFallbackDir != "" {
		var err error
		auxFallbackResolved, err = resolveExistingDir(liveAuxFallbackDir)
		if err != nil {
			return fmt.Errorf("resolve --live-aux-fallback-dir: %w", err)
		}
	}

	var thumbsResolved string
	if thumbsSrcDir != "" {
		var err error
		thumbsResolved, err = resolveExistingDir(thumbsSrcDir)
		if err != nil {
			return fmt.Errorf("resolve --thumbs-src-dir: %w", err)
		}
	}

	// Canonicalize dst via its deepest existing ancestor BEFORE os.MkdirAll so
	// invalid/nested paths touch 0 bytes in any source directory (bidirectional guard).
	dstPreResolved, err := resolvePathAllowMissing(dstDir)
	if err != nil {
		return fmt.Errorf("resolve --dst-data-dir: %w", err)
	}
	if err := validateDstAgainstSources(dstPreResolved, srcResolved, srcMain, auxFallbackResolved, thumbsResolved); err != nil {
		return err
	}
	dstAbs, err := filepath.Abs(dstDir)
	if err != nil {
		return fmt.Errorf("resolve --dst-data-dir: %w", err)
	}
	if err := os.MkdirAll(dstAbs, 0o700); err != nil {
		return fmt.Errorf("create --dst-data-dir: %w", err)
	}
	dstResolved, err := resolveExistingDir(dstAbs)
	if err != nil {
		return fmt.Errorf("canonicalize --dst-data-dir: %w", err)
	}
	if err := validateDstAgainstSources(dstResolved, srcResolved, srcMain, auxFallbackResolved, thumbsResolved); err != nil {
		return err
	}

	srcMainInfo, err := statRegularFile(srcMain)
	if err != nil {
		return fmt.Errorf("source main database %s: %w", srcMain, err)
	}
	dstMain := filepath.Join(dstResolved, mainDBFilename)
	dstMainBytes, err := vacuumIntoReadOnly(ctx, srcMain, dstMain)
	if err != nil {
		return fmt.Errorf("clone main database: %w", err)
	}

	report := prepareReport{
		SrcDataDir:                srcResolved,
		LiveAuxFallbackDir:        auxFallbackResolved,
		ThumbsSrcDir:              thumbsResolved,
		DstDataDir:                dstResolved,
		PreserveVersions:          preserveVersions,
		EnsureAuxSurgicalExercise: ensureAuxSurgical,
		MainDB: clonedDBInfo{
			SrcPath:  srcMain,
			DstPath:  dstMain,
			SrcBytes: srcMainInfo.Size(),
			DstBytes: dstMainBytes,
		},
		ExtmetaSources:  make([]extmetaPrepInfo, 0),
		SanitizedTables: make([]string, 0),
	}
	if srcMainDBFlag != "" {
		report.SrcMainDB = srcMain
	}

	// Clone optional Bangumi archive and companion FTS databases read-only via VACUUM INTO.
	// Supports both <dir>/bangumi/bangumi-archive.db and flat <dir>/bangumi-archive.db,
	// falling back to --live-aux-fallback-dir when absent from the primary source.
	var legacyBgmUpgradeSig string
	srcBgm, srcBgmFTS := discoverSourceBangumiDBs(srcResolved, auxFallbackResolved)
	shouldRollbackBgmFTS := false
	if srcBgm != "" {
		info, err := statRegularFile(srcBgm)
		if err != nil {
			return fmt.Errorf("stat bangumi archive %s: %w", srcBgm, err)
		}
		dstBgm := filepath.Join(dstResolved, bangumiDirName, bangumiDBFilename)
		dstBytes, vErr := vacuumIntoReadOnly(ctx, srcBgm, dstBgm)
		if vErr != nil {
			return fmt.Errorf("clone bangumi archive: %w", vErr)
		}
		report.BangumiArchiveDB = &clonedDBInfo{
			SrcPath:  srcBgm,
			DstPath:  dstBgm,
			SrcBytes: info.Size(),
			DstBytes: dstBytes,
		}
		doRollbackBgm := false
		if !preserveVersions {
			doRollbackBgm = true
		} else if ensureAuxSurgical {
			isLatest, stErr := isBangumiArchiveAtLatestV6(ctx, dstBgm)
			if stErr != nil {
				return fmt.Errorf("inspect bangumi archive version: %w", stErr)
			}
			doRollbackBgm = isLatest
		}
		if doRollbackBgm {
			if err := rollbackBangumiArchive(ctx, dstBgm); err != nil {
				return fmt.Errorf("rollback bangumi archive: %w", err)
			}
			report.Rollbacks.BangumiTermsVersion = legacyTermsSchemaVersion
			report.Rollbacks.BangumiRelIdxDropped = true
			shouldRollbackBgmFTS = true
		}
		sig, sigErr := inspectBangumiLegacyUpgradeSignature(ctx, dstBgm)
		if sigErr != nil {
			return fmt.Errorf("inspect bangumi legacy format signature: %w", sigErr)
		}
		legacyBgmUpgradeSig = sig
	}

	if srcBgmFTS != "" {
		if info, err := statRegularFile(srcBgmFTS); err == nil {
			dstBgmFTS := filepath.Join(dstResolved, bangumiDirName, bangumiFTSFilename)
			dstBytes, vErr := vacuumIntoReadOnly(ctx, srcBgmFTS, dstBgmFTS)
			if vErr != nil {
				return fmt.Errorf("clone bangumi companion FTS: %w", vErr)
			}
			report.BangumiFTSDB = &clonedDBInfo{
				SrcPath:  srcBgmFTS,
				DstPath:  dstBgmFTS,
				SrcBytes: info.Size(),
				DstBytes: dstBytes,
			}
			doRollbackFTS := false
			if !preserveVersions {
				doRollbackFTS = true
			} else if ensureAuxSurgical {
				isLatestFTS, fErr := isBangumiFTSAtLatestV4(ctx, dstBgmFTS)
				if fErr != nil {
					return fmt.Errorf("inspect bangumi FTS version: %w", fErr)
				}
				doRollbackFTS = isLatestFTS || shouldRollbackBgmFTS
			}
			if doRollbackFTS {
				if err := rollbackBangumiFTS(ctx, dstBgmFTS); err != nil {
					return fmt.Errorf("rollback bangumi companion FTS: %w", err)
				}
				report.Rollbacks.BangumiFTSVersion = legacyFTSSchemaVersion
			}
		}
	}

	// Sanitize sandbox main database, clone or synthesize extmeta sidecars,
	// inject living-fossil sentinels, clone/materialize sampled covers, snapshot
	// baseline, optionally dial back main FTS/upgrade flags, and mint admin API key.
	prepResult, err := sanitizeAndPrepareSandboxMain(ctx, sandboxMainPrepOpts{
		srcDataDir:          srcResolved,
		auxFallbackDir:      auxFallbackResolved,
		thumbsSrcDir:        thumbsResolved,
		dstDataDir:          dstResolved,
		dstMainDB:           dstMain,
		synthRows:           synthRows,
		legacyBgmUpgradeSig: legacyBgmUpgradeSig,
		preserveVersions:    preserveVersions,
		ensureAuxSurgical:   ensureAuxSurgical,
	})
	if err != nil {
		return err
	}

	keyPath := filepath.Join(dstResolved, canaryAPIKeyFile)
	if err := os.WriteFile(keyPath, []byte(prepResult.rawAPIKey), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", keyPath, err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", keyPath, err)
	}

	report.APIKeyPath = keyPath
	report.AdminUserID = prepResult.adminUserID
	report.SanitizedTables = prepResult.sanitizedTables
	report.ExtmetaSources = prepResult.extInfos
	report.SynthExtmeta = prepResult.synthUsed
	if prepResult.synthUsed {
		report.SynthExtmetaRows = synthRows
	}
	report.SentinelsInjected = prepResult.sentinelsInjected
	if prepResult.sentinelsInjected {
		capsCopy := prepResult.sentinelCaps
		report.SentinelCapabilities = &capsCopy
	}
	report.SampledThumbnails = prepResult.sampledThumbnails
	report.SampledThumbnailSkips = prepResult.sampledThumbnailSkips
	report.ConservationBaseline = prepResult.baseline
	if !preserveVersions {
		report.Rollbacks.MainFTSSeriesVersion = legacyMainFTSVersion
		report.Rollbacks.MainFTSBooksVersion = legacyMainFTSVersion
		report.Rollbacks.ShortIDReadyReset = true
		report.Rollbacks.SeriesSortKeysV2Reset = true
		report.Rollbacks.BookVersionV2Reset = true
	}
	report.Rollbacks.ExtmetaCJKVersionsSet = prepResult.cjkRollbacks
	report.DurationMs = time.Since(started).Milliseconds()

	return writeJSON(stdout, report)
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("canaryprep verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dataDir string
	var expectUpgraded bool
	var prepareReportPath string
	fs.StringVar(&dataDir, "data-dir", "", "sandbox data directory to verify")
	fs.BoolVar(&expectUpgraded, "expect-upgraded", false, "require all databases to have completed version/index upgrades")
	fs.StringVar(&prepareReportPath, "prepare-report", "", "optional path to prepare report JSON for conservation & living-fossil verification")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("--data-dir is required")
	}
	return runVerifyCore(ctx, dataDir, expectUpgraded, prepareReportPath, false, stdout)
}

func runAuditUpgraded(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("canaryprep audit-upgraded", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dataDir string
	var prepareReportPath string
	var expectUpgraded bool
	fs.StringVar(&dataDir, "data-dir", "", "upgraded sandbox data directory to audit (opened strictly read-only)")
	fs.StringVar(&prepareReportPath, "prepare-report", "", "path to prepare report JSON for 9-dim conservation, sentinel, and thumbnail probe audit")
	fs.BoolVar(&expectUpgraded, "expect-upgraded", true, "require upgraded main DB schema markers, TSIDs, and exact post-upgrade derived versions")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("--data-dir is required")
	}
	return runVerifyCore(ctx, dataDir, expectUpgraded, prepareReportPath, true, stdout)
}

func runResolveThumbnailProbes(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
	fs := flag.NewFlagSet("canaryprep resolve-thumbnail-probes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dataDir string
	var prepareReportPath string
	var expectUpgraded bool
	fs.StringVar(&dataDir, "data-dir", "", "sandbox data directory to inspect read-only")
	fs.StringVar(&prepareReportPath, "prepare-report", "", "optional prepare report JSON whose sampled thumbnails should be refreshed with post-upgrade public IDs")
	fs.BoolVar(&expectUpgraded, "expect-upgraded", false, "require resolved public IDs to be canonical 13-char TSIDs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("--data-dir is required")
	}

	dirResolved, err := resolveExistingDir(dataDir)
	if err != nil {
		return fmt.Errorf("resolve --data-dir: %w", err)
	}
	mainPath := filepath.Join(dirResolved, mainDBFilename)
	if _, err := statRegularFile(mainPath); err != nil {
		return fmt.Errorf("main database %s: %w", mainPath, err)
	}
	mainDB, err := openReadOnlySQLite(mainPath)
	if err != nil {
		return fmt.Errorf("open main DB read-only: %w", err)
	}
	defer mainDB.Close()

	report := resolveThumbnailProbesReport{
		DataDir:  dirResolved,
		Probes:   make([]resolvedSampledThumbnail, 0),
		Failures: make([]string, 0),
	}

	if strings.TrimSpace(prepareReportPath) != "" {
		prepRep, err := loadPrepareReport(prepareReportPath)
		if err != nil {
			return err
		}
		probes, failures := resolveSampledThumbnailList(ctx, dirResolved, mainDB, prepRep.SampledThumbnails, expectUpgraded)
		report.Probes = probes
		report.Failures = append(report.Failures, failures...)
	} else {
		probes, failures := discoverUpgradedThumbnailProbes(ctx, dirResolved, mainDB, expectUpgraded)
		report.Probes = probes
		report.Failures = append(report.Failures, failures...)
	}

	report.Passed = len(report.Failures) == 0 && len(report.Probes) > 0
	if len(report.Probes) == 0 && len(report.Failures) == 0 {
		report.Failures = append(report.Failures, "no_thumbnail_probes_resolved")
	}
	report.DurationMs = time.Since(started).Milliseconds()

	if err := writeJSON(stdout, report); err != nil {
		return err
	}
	if !report.Passed {
		return fmt.Errorf("resolve-thumbnail-probes failed (%d issue(s)): %s", len(report.Failures), strings.Join(report.Failures, "; "))
	}
	return nil
}

func loadPrepareReport(path string) (*prepareReport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read --prepare-report %s: %w", path, err)
	}
	var prepRep prepareReport
	if err := json.Unmarshal(raw, &prepRep); err != nil {
		return nil, fmt.Errorf("parse --prepare-report %s: %w", path, err)
	}
	return &prepRep, nil
}

func hasPreparedExtmeta(prepRep *prepareReport) bool {
	if prepRep == nil {
		return false
	}
	if prepRep.SynthExtmeta {
		return true
	}
	for _, src := range prepRep.ExtmetaSources {
		if src.Action == "cloned" || src.Action == "synthesized" {
			return true
		}
	}
	return false
}

func runVerifyCore(ctx context.Context, dataDir string, expectUpgraded bool, prepareReportPath string, auditMode bool, stdout io.Writer) error {
	started := time.Now()
	dirResolved, err := resolveExistingDir(dataDir)
	if err != nil {
		return fmt.Errorf("resolve --data-dir: %w", err)
	}

	var prepRep *prepareReport
	if strings.TrimSpace(prepareReportPath) != "" {
		loaded, loadErr := loadPrepareReport(prepareReportPath)
		if loadErr != nil {
			prepRep = nil
		} else {
			prepRep = loaded
		}
	}

	requireSidecars := expectUpgraded
	requireBangumi := expectUpgraded
	if auditMode {
		requireSidecars = expectUpgraded && hasPreparedExtmeta(prepRep)
		requireBangumi = expectUpgraded && prepRep != nil && prepRep.BangumiArchiveDB != nil
	} else if prepRep != nil && prepRep.PreserveVersions {
		requireSidecars = expectUpgraded && hasPreparedExtmeta(prepRep)
		requireBangumi = expectUpgraded && prepRep.BangumiArchiveDB != nil
	}

	report := verifyReport{
		DataDir:        dirResolved,
		ExpectUpgraded: expectUpgraded,
		Sidecars:       make([]sidecarVerifyResult, 0),
		Failures:       make([]string, 0),
	}

	// 1. Main database check.
	mainPath := filepath.Join(dirResolved, mainDBFilename)
	report.MainDB = dbCheckResult{Path: mainPath}
	if _, err := statRegularFile(mainPath); err != nil {
		report.Failures = append(report.Failures, fmt.Sprintf("main_db_missing:%s", mainPath))
	} else {
		report.MainDB.Present = true
		mainDB, err := openReadOnlySQLite(mainPath)
		if err != nil {
			report.Failures = append(report.Failures, fmt.Sprintf("main_db_open_failed:%v", err))
		} else {
			defer mainDB.Close()
			qc, err := runQuickCheck(ctx, mainDB)
			report.MainDB.QuickCheck = qc
			if err != nil || !isQuickCheckOK(qc) {
				report.Failures = append(report.Failures, fmt.Sprintf("main_db_quick_check_failed:%v:%v", qc, err))
			}

			if ok, _ := tableExists(ctx, mainDB, "settings"); ok {
				report.MainFTSSeriesVer, _ = queryKV(ctx, mainDB, "settings", "key", "value", "search_fts_series_version")
				report.MainFTSBooksVer, _ = queryKV(ctx, mainDB, "settings", "key", "value", "search_fts_books_version")
				report.ShortIDReady, _ = queryKV(ctx, mainDB, "settings", "key", "value", shortIDReadySettingKey)
				report.SeriesSortKeysV2, _ = queryKV(ctx, mainDB, "settings", "key", "value", seriesSortKeysV2SettingKey)
				report.BookVersionV2Ready, _ = queryKV(ctx, mainDB, "settings", "key", "value", bookVersionV2SettingKey)
			}
			shortIDTables := []string{"libraries", "series", "books", "collections", "readlists"}
			emptyShortIDCounts := make(map[string]int64, len(shortIDTables))
			for _, tbl := range shortIDTables {
				tblOK, tErr := tableExists(ctx, mainDB, tbl)
				if tErr != nil {
					report.Failures = append(report.Failures, fmt.Sprintf("main_table_check_failed:%s:%v", tbl, tErr))
					continue
				}
				if !tblOK {
					if expectUpgraded {
						report.Failures = append(report.Failures, fmt.Sprintf("main_table_missing:%s", tbl))
					}
					continue
				}
				colOK, cErr := columnExists(ctx, mainDB, tbl, "short_id")
				if cErr != nil {
					report.Failures = append(report.Failures, fmt.Sprintf("main_short_id_column_check_failed:%s:%v", tbl, cErr))
					continue
				}
				if !colOK {
					if expectUpgraded {
						report.Failures = append(report.Failures, fmt.Sprintf("main_short_id_column_missing:%s", tbl))
					}
					continue
				}
				var emptyCount int64
				if qErr := mainDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl+` WHERE short_id = ''`).Scan(&emptyCount); qErr != nil {
					report.Failures = append(report.Failures, fmt.Sprintf("main_empty_short_id_query_failed:%s:%v", tbl, qErr))
					continue
				}
				emptyShortIDCounts[tbl] = emptyCount
				if expectUpgraded && emptyCount != 0 {
					report.Failures = append(report.Failures, fmt.Sprintf("main_empty_short_id:%s:count=%d", tbl, emptyCount))
				}
			}
			if len(emptyShortIDCounts) > 0 {
				report.EmptyShortIDCounts = emptyShortIDCounts
			}
			if expectUpgraded {
				if report.MainFTSSeriesVer != targetMainFTSVersion {
					report.Failures = append(report.Failures,
						fmt.Sprintf("main_fts_series_version_mismatch:got=%q,want=%q", report.MainFTSSeriesVer, targetMainFTSVersion))
				}
				if report.MainFTSBooksVer != targetMainFTSVersion {
					report.Failures = append(report.Failures,
						fmt.Sprintf("main_fts_books_version_mismatch:got=%q,want=%q", report.MainFTSBooksVer, targetMainFTSVersion))
				}
				if report.ShortIDReady != "1" {
					report.Failures = append(report.Failures,
						fmt.Sprintf("main_short_id_v1_ready_mismatch:got=%q,want=%q", report.ShortIDReady, "1"))
				}
				if report.SeriesSortKeysV2 != "1" {
					report.Failures = append(report.Failures,
						fmt.Sprintf("main_series_sort_keys_v2_mismatch:got=%q,want=%q", report.SeriesSortKeysV2, "1"))
				}
				if report.BookVersionV2Ready != "1" {
					report.Failures = append(report.Failures,
						fmt.Sprintf("main_book_version_v2_ready_mismatch:got=%q,want=%q", report.BookVersionV2Ready, "1"))
				}
			}

			// Inspect enabled offline_sqlite sidecars registered in metadata_sources.
			if ok, _ := tableExists(ctx, mainDB, "metadata_sources"); ok {
				rows, qErr := mainDB.QueryContext(ctx, `
SELECT id, COALESCE(sidecar_path, ''), COALESCE(ready, 0)
FROM metadata_sources
WHERE kind = 'offline_sqlite' AND enabled = 1
ORDER BY id ASC`)
				if qErr != nil {
					report.Failures = append(report.Failures, fmt.Sprintf("query_metadata_sources_failed:%v", qErr))
				} else {
					defer rows.Close()
					for rows.Next() {
						var id, sidecarPath string
						var readyInt int
						if sErr := rows.Scan(&id, &sidecarPath, &readyInt); sErr != nil {
							report.Failures = append(report.Failures, fmt.Sprintf("scan_metadata_sources_failed:%v", sErr))
							continue
						}
						resolvedSidecar := resolveSidecarPathForVerify(dirResolved, id, sidecarPath)
						scRes := sidecarVerifyResult{
							ID:    id,
							Path:  resolvedSidecar,
							Ready: readyInt != 0,
						}
						if _, statErr := statRegularFile(resolvedSidecar); statErr != nil {
							report.Failures = append(report.Failures, fmt.Sprintf("sidecar_missing:%s:%s", id, resolvedSidecar))
							report.Sidecars = append(report.Sidecars, scRes)
							continue
						}
						scRes.Present = true
						scDB, oErr := openReadOnlySQLite(resolvedSidecar)
						if oErr != nil {
							report.Failures = append(report.Failures, fmt.Sprintf("sidecar_open_failed:%s:%v", id, oErr))
							report.Sidecars = append(report.Sidecars, scRes)
							continue
						}
						qc, qcErr := runQuickCheck(ctx, scDB)
						scRes.QuickCheck = qc
						if qcErr != nil || !isQuickCheckOK(qc) {
							report.Failures = append(report.Failures, fmt.Sprintf("sidecar_quick_check_failed:%s:%v:%v", id, qc, qcErr))
						}
						scRes.CJKIndexVersion, _ = queryKV(ctx, scDB, "ext_meta", "key", "value", "cjk_index_version")
						_ = scDB.Close()
						if expectUpgraded {
							if !scRes.Ready {
								report.Failures = append(report.Failures, fmt.Sprintf("sidecar_not_ready:%s", id))
							}
							if scRes.CJKIndexVersion != targetCJKIndexVersion {
								report.Failures = append(report.Failures,
									fmt.Sprintf("sidecar_cjk_index_version_mismatch:%s:got=%q,want=%q", id, scRes.CJKIndexVersion, targetCJKIndexVersion))
							}
						}
						report.Sidecars = append(report.Sidecars, scRes)
					}
					if rErr := rows.Err(); rErr != nil {
						report.Failures = append(report.Failures, fmt.Sprintf("iterate_metadata_sources_failed:%v", rErr))
					}
					_ = rows.Close()
				}
			}
			if requireSidecars && len(report.Sidecars) == 0 {
				report.Failures = append(report.Failures, "no_enabled_extmeta_sidecars_found")
			}

			if strings.TrimSpace(prepareReportPath) != "" {
				audit, auditErr := runConservationAudit(ctx, dirResolved, mainDB, prepareReportPath, expectUpgraded)
				if auditErr != nil {
					report.Failures = append(report.Failures, fmt.Sprintf("conservation_audit_error:%v", auditErr))
				} else {
					report.ConservationAudit = audit
					report.Failures = append(report.Failures, audit.Failures...)
				}
			}
		}
	}

	// 2. Bangumi offline archive check.
	bgmPath := filepath.Join(dirResolved, bangumiDirName, bangumiDBFilename)
	report.BangumiArchiveDB = dbCheckResult{Path: bgmPath}
	bgmHasSubjects := false
	if _, err := statRegularFile(bgmPath); err != nil {
		if requireBangumi {
			report.Failures = append(report.Failures, fmt.Sprintf("bangumi_archive_missing:%s", bgmPath))
		}
	} else {
		report.BangumiArchiveDB.Present = true
		bgmDB, err := openReadOnlySQLite(bgmPath)
		if err != nil {
			report.Failures = append(report.Failures, fmt.Sprintf("bangumi_archive_open_failed:%v", err))
		} else {
			defer bgmDB.Close()
			qc, qcErr := runQuickCheck(ctx, bgmDB)
			report.BangumiArchiveDB.QuickCheck = qc
			if qcErr != nil || !isQuickCheckOK(qc) {
				report.Failures = append(report.Failures, fmt.Sprintf("bangumi_archive_quick_check_failed:%v:%v", qc, qcErr))
			}
			report.BangumiTermsVersion, _ = queryKV(ctx, bgmDB, "meta", "key", "value", "terms_schema_version")
			var idxCount int
			if qErr := bgmDB.QueryRowContext(
				ctx,
				`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
				bangumiRelReverseIndex,
			).Scan(&idxCount); qErr == nil && idxCount > 0 {
				report.BangumiRelRevIndex = true
			}
			if hasSubj, _ := tableExists(ctx, bgmDB, "bgm_subjects"); hasSubj {
				var exists int
				if sErr := bgmDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bgm_subjects)`).Scan(&exists); sErr == nil && exists > 0 {
					bgmHasSubjects = true
				}
			}
			if expectUpgraded {
				if report.BangumiTermsVersion != targetTermsSchemaVersion {
					report.Failures = append(report.Failures,
						fmt.Sprintf("bangumi_terms_schema_version_mismatch:got=%q,want=%q", report.BangumiTermsVersion, targetTermsSchemaVersion))
				}
				if !report.BangumiRelRevIndex {
					report.Failures = append(report.Failures, "bangumi_rel_reverse_index_missing:"+bangumiRelReverseIndex)
				}
			}
		}
	}

	// 3. Bangumi companion FTS database check.
	ftsPath := filepath.Join(dirResolved, bangumiDirName, bangumiFTSFilename)
	report.BangumiFTSDB = dbCheckResult{Path: ftsPath}
	if _, err := statRegularFile(ftsPath); err != nil {
		if expectUpgraded && report.BangumiArchiveDB.Present && bgmHasSubjects {
			report.Failures = append(report.Failures, fmt.Sprintf("bangumi_fts_missing:%s", ftsPath))
		}
	} else {
		report.BangumiFTSDB.Present = true
		ftsDB, err := openReadOnlySQLite(ftsPath)
		if err != nil {
			report.Failures = append(report.Failures, fmt.Sprintf("bangumi_fts_open_failed:%v", err))
		} else {
			defer ftsDB.Close()
			qc, qcErr := runQuickCheck(ctx, ftsDB)
			report.BangumiFTSDB.QuickCheck = qc
			if qcErr != nil || !isQuickCheckOK(qc) {
				report.Failures = append(report.Failures, fmt.Sprintf("bangumi_fts_quick_check_failed:%v:%v", qc, qcErr))
			}
			report.BangumiFTSVersion, _ = queryKV(ctx, ftsDB, "fts_meta", "key", "value", "fts_schema_version")
			report.BangumiFTSSourceSig, _ = queryKV(ctx, ftsDB, "fts_meta", "key", "value", "source_sig")
			if expectUpgraded {
				if report.BangumiFTSVersion != targetFTSSchemaVersion {
					report.Failures = append(report.Failures,
						fmt.Sprintf("bangumi_fts_schema_version_mismatch:got=%q,want=%q", report.BangumiFTSVersion, targetFTSSchemaVersion))
				}
				wantSigToken := "|t" + targetTermsSchemaVersion + "|"
				if !strings.Contains(report.BangumiFTSSourceSig, wantSigToken) {
					report.Failures = append(report.Failures,
						fmt.Sprintf("bangumi_fts_source_sig_mismatch:got=%q,want_contains=%q", report.BangumiFTSSourceSig, wantSigToken))
				}
			}
		}
	}

	report.Passed = len(report.Failures) == 0
	report.DurationMs = time.Since(started).Milliseconds()

	if err := writeJSON(stdout, report); err != nil {
		return err
	}
	if !report.Passed {
		return fmt.Errorf("verification failed (%d issue(s)): %s", len(report.Failures), strings.Join(report.Failures, "; "))
	}
	return nil
}

func runBackup(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
	fs := flag.NewFlagSet("canaryprep backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var srcDB, dstDB string
	fs.StringVar(&srcDB, "src-db", "", "source SQLite database path (opened strictly read-only)")
	fs.StringVar(&dstDB, "dst-db", "", "destination hot backup file path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	if strings.TrimSpace(srcDB) == "" || strings.TrimSpace(dstDB) == "" {
		return errors.New("--src-db and --dst-db are required")
	}

	srcAbs, err := filepath.Abs(srcDB)
	if err != nil {
		return fmt.Errorf("resolve --src-db: %w", err)
	}
	if eval, evalErr := filepath.EvalSymlinks(srcAbs); evalErr == nil {
		srcAbs = eval
	}
	srcInfo, err := statRegularFile(srcAbs)
	if err != nil {
		return fmt.Errorf("source database %s: %w", srcAbs, err)
	}

	dstResolved, err := resolvePathAllowMissing(dstDB)
	if err != nil {
		return fmt.Errorf("resolve --dst-db: %w", err)
	}
	if isForbiddenBackupTarget(srcAbs, dstResolved) {
		return fmt.Errorf("--dst-db must not overwrite --src-db or its SQLite WAL/SHM/journal sidecar (%s)", dstResolved)
	}
	if err := os.MkdirAll(filepath.Dir(dstResolved), 0o700); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}
	dstAbs := dstResolved
	if dstParentEval, evalErr := filepath.EvalSymlinks(filepath.Dir(dstAbs)); evalErr == nil {
		dstAbs = filepath.Join(dstParentEval, filepath.Base(dstAbs))
	}
	if isForbiddenBackupTarget(srcAbs, dstAbs) {
		return fmt.Errorf("--dst-db must not overwrite --src-db or its SQLite WAL/SHM/journal sidecar (%s)", dstAbs)
	}

	suffix, err := randomHex(8)
	if err != nil {
		return err
	}
	tmpDst := dstAbs + ".tmp." + suffix
	defer os.Remove(tmpDst)

	dstBytes, err := vacuumIntoReadOnly(ctx, srcAbs, tmpDst)
	if err != nil {
		return fmt.Errorf("VACUUM INTO hot backup failed: %w", err)
	}

	checkDB, err := openReadOnlySQLite(tmpDst)
	if err != nil {
		return fmt.Errorf("open backup for quick_check: %w", err)
	}
	qc, qcErr := runQuickCheck(ctx, checkDB)
	_ = checkDB.Close()
	if qcErr != nil || !isQuickCheckOK(qc) {
		return fmt.Errorf("backup quick_check failed (%v): %w", qc, qcErr)
	}

	if err := os.Chmod(tmpDst, 0o600); err != nil {
		return fmt.Errorf("chmod backup: %w", err)
	}
	if err := os.Rename(tmpDst, dstAbs); err != nil {
		return fmt.Errorf("publish backup: %w", err)
	}

	report := backupReport{
		SrcDB:      srcAbs,
		DstDB:      dstAbs,
		SrcBytes:   srcInfo.Size(),
		DstBytes:   dstBytes,
		QuickCheck: qc,
		Passed:     true,
		DurationMs: time.Since(started).Milliseconds(),
	}
	return writeJSON(stdout, report)
}

// vacuumIntoReadOnly opens srcPath strictly read-only (zero writes / zero locks on
// source) and snapshots it into dstPath via SQLite VACUUM INTO. Because persistent
// MangaAlpha schemas never reference runtime Go SQLite functions, VACUUM INTO works
// cleanly across main, Bangumi, and extmeta databases.
func vacuumIntoReadOnly(ctx context.Context, srcPath, dstPath string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, err
	}
	for _, stale := range []string{dstPath, dstPath + "-wal", dstPath + "-shm"} {
		if err := os.Remove(stale); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("remove existing target %s: %w", stale, err)
		}
	}

	srcDB, err := openReadOnlyForVacuumInto(srcPath)
	if err != nil {
		return 0, err
	}
	defer srcDB.Close()

	if _, err := srcDB.ExecContext(ctx, "VACUUM INTO ?", dstPath); err != nil {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("VACUUM INTO %s: %w", dstPath, err)
	}
	if err := os.Chmod(dstPath, 0o600); err != nil {
		return 0, err
	}
	info, err := os.Stat(dstPath)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// openReadOnlyForVacuumInto opens the source SQLite database with OS-level
// SQLITE_OPEN_READONLY (mode=ro) so the source file is strictly immutable while
// still permitting SQLite's VACUUM INTO to write to the new destination target
// (connection-level PRAGMA query_only=ON rejects VACUUM INTO target writes with
// SQLITE_READONLY (8)).
func openReadOnlyForVacuumInto(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=ro&_pragma=busy_timeout(10000)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func openReadOnlySQLite(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(10000)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func openReadWriteSQLite(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=rw&_txlock=immediate&_pragma=busy_timeout(10000)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

type metadataSourceRow struct {
	id          string
	kind        string
	schemaType  string
	localPath   string
	sidecarPath string
	enabled     bool
	ready       bool
}

type extmetaUpdatePlan struct {
	id          string
	enable      bool
	ready       bool
	localPath   string
	sidecarPath string
}

type sandboxMainPrepOpts struct {
	srcDataDir          string
	auxFallbackDir      string
	thumbsSrcDir        string
	dstDataDir          string
	dstMainDB           string
	synthRows           int
	legacyBgmUpgradeSig string
	preserveVersions    bool
	ensureAuxSurgical   bool
}

type sandboxMainPrepResult struct {
	rawAPIKey             string
	adminUserID           string
	sanitizedTables       []string
	extInfos              []extmetaPrepInfo
	synthUsed             bool
	cjkRollbacks          int
	sentinelsInjected     bool
	sentinelCaps          sentinelInjectedCaps
	sampledThumbnails     []sampledThumbnailInfo
	sampledThumbnailSkips map[string]int
	baseline              conservationBaseline
}

type fallbackExtmetaSource struct {
	id           string
	name         string
	schemaType   string
	upstreamPath string
	sidecarPath  string
	entryCount   int64
	fileSize     int64
}

func sanitizeAndPrepareSandboxMain(
	ctx context.Context,
	opts sandboxMainPrepOpts,
) (res sandboxMainPrepResult, retErr error) {
	res.extInfos = make([]extmetaPrepInfo, 0)
	res.sanitizedTables = make([]string, 0)
	res.sampledThumbnails = make([]sampledThumbnailInfo, 0)
	res.sampledThumbnailSkips = make(map[string]int)

	db, err := openReadWriteSQLite(opts.dstMainDB)
	if err != nil {
		return res, fmt.Errorf("open sandbox main DB: %w", err)
	}
	defer db.Close()

	// Step 1: Plan and clone eligible local offline_sqlite sidecars before the write transaction
	// so VACUUM INTO I/O never holds a write transaction open on the main DB.
	var updatePlans []extmetaUpdatePlan
	var fallbackExtSources []fallbackExtmetaSource
	hasMetadataSources, err := tableExists(ctx, db, "metadata_sources")
	if err != nil {
		return res, err
	}
	clonedCount := 0
	if hasMetadataSources {
		sources, err := readMetadataSources(ctx, db)
		if err != nil {
			return res, fmt.Errorf("read metadata_sources: %w", err)
		}
		for _, src := range sources {
			if src.kind != "offline_sqlite" {
				updatePlans = append(updatePlans, extmetaUpdatePlan{
					id:     src.id,
					enable: src.kind == "bangumi_archive" && src.enabled,
					ready:  src.kind == "bangumi_archive" && src.ready,
				})
				continue
			}
			if !src.enabled || !src.ready || !isValidSourceID(src.id) {
				updatePlans = append(updatePlans, extmetaUpdatePlan{id: src.id})
				continue
			}

			srcUpstream, srcSidecar := resolveSourceExtmetaPaths(opts.srcDataDir, opts.auxFallbackDir, src)
			upInfo, upErr := statRegularFile(srcUpstream)
			scInfo, scErr := statRegularFile(srcSidecar)
			if upErr != nil || scErr != nil {
				updatePlans = append(updatePlans, extmetaUpdatePlan{id: src.id})
				res.extInfos = append(res.extInfos, extmetaPrepInfo{
					ID:         src.id,
					Action:     "disabled_missing",
					SchemaType: src.schemaType,
					Reason:     "upstream or sidecar artifact missing locally",
				})
				continue
			}
			if upInfo.Size() > maxCloneExtmetaSize || scInfo.Size() > maxCloneExtmetaSize {
				updatePlans = append(updatePlans, extmetaUpdatePlan{id: src.id})
				res.extInfos = append(res.extInfos, extmetaPrepInfo{
					ID:         src.id,
					Action:     "disabled_oversize",
					SchemaType: src.schemaType,
					Reason:     fmt.Sprintf("file size exceeds 1.5 GiB limit (upstream=%d, sidecar=%d)", upInfo.Size(), scInfo.Size()),
				})
				continue
			}

			dstUpstream := filepath.Join(opts.dstDataDir, extmetaDirName, src.id+".sqlite")
			dstSidecar := filepath.Join(opts.dstDataDir, extmetaDirName, src.id+".index.db")
			if _, err := vacuumIntoReadOnly(ctx, srcUpstream, dstUpstream); err != nil {
				return res, fmt.Errorf("clone extmeta upstream %s: %w", src.id, err)
			}
			if _, err := vacuumIntoReadOnly(ctx, srcSidecar, dstSidecar); err != nil {
				return res, fmt.Errorf("clone extmeta sidecar %s: %w", src.id, err)
			}
			rolledBack, rbErr := maybeRollbackClonedSidecar(ctx, dstSidecar, opts.preserveVersions, opts.ensureAuxSurgical)
			if rbErr != nil {
				return res, fmt.Errorf("rollback extmeta sidecar %s: %w", src.id, rbErr)
			}
			if rolledBack {
				res.cjkRollbacks++
			}
			clonedCount++
			updatePlans = append(updatePlans, extmetaUpdatePlan{
				id:          src.id,
				enable:      true,
				ready:       true,
				localPath:   dstUpstream,
				sidecarPath: dstSidecar,
			})
			res.extInfos = append(res.extInfos, extmetaPrepInfo{
				ID:           src.id,
				Action:       "cloned",
				SchemaType:   src.schemaType,
				UpstreamPath: dstUpstream,
				SidecarPath:  dstSidecar,
			})
		}
	}

	// Step 1b: When primary main DB had no cloneable local offline_sqlite sidecars and
	// --live-aux-fallback-dir was provided, clone eligible sidecars discovered there.
	if clonedCount == 0 && opts.auxFallbackDir != "" && hasMetadataSources {
		discovered, dErr := discoverAuxFallbackExtmeta(ctx, opts.auxFallbackDir)
		if dErr != nil {
			return res, fmt.Errorf("discover fallback extmeta: %w", dErr)
		}
		for _, cand := range discovered {
			dstUpstream := filepath.Join(opts.dstDataDir, extmetaDirName, cand.id+".sqlite")
			dstSidecar := filepath.Join(opts.dstDataDir, extmetaDirName, cand.id+".index.db")
			if _, err := vacuumIntoReadOnly(ctx, cand.upstreamPath, dstUpstream); err != nil {
				return res, fmt.Errorf("clone fallback extmeta upstream %s: %w", cand.id, err)
			}
			if _, err := vacuumIntoReadOnly(ctx, cand.sidecarPath, dstSidecar); err != nil {
				return res, fmt.Errorf("clone fallback extmeta sidecar %s: %w", cand.id, err)
			}
			rolledBack, rbErr := maybeRollbackClonedSidecar(ctx, dstSidecar, opts.preserveVersions, opts.ensureAuxSurgical)
			if rbErr != nil {
				return res, fmt.Errorf("rollback fallback extmeta sidecar %s: %w", cand.id, rbErr)
			}
			if rolledBack {
				res.cjkRollbacks++
			}
			clonedCount++
			fallbackExtSources = append(fallbackExtSources, fallbackExtmetaSource{
				id:           cand.id,
				name:         cand.name,
				schemaType:   cand.schemaType,
				upstreamPath: dstUpstream,
				sidecarPath:  dstSidecar,
				entryCount:   cand.entryCount,
				fileSize:     cand.fileSize,
			})
			res.extInfos = append(res.extInfos, extmetaPrepInfo{
				ID:           cand.id,
				Action:       "cloned",
				SchemaType:   cand.schemaType,
				UpstreamPath: dstUpstream,
				SidecarPath:  dstSidecar,
				RowCount:     cand.entryCount,
			})
		}
	}

	// Step 2: If no local offline_sqlite sidecar was cloned, synthesize a gallery_v1 upstream
	// in <sandbox_dir>/extmeta/synth/ and matching legacy v1 sidecar at <sandbox_dir>/extmeta/<id>.index.db
	// whenever rollback mode is active or --ensure-aux-surgical-exercise is explicitly requested.
	// Under --preserve-versions without --ensure-aux-surgical-exercise (Track 2), zero artificial
	// v1 rollback sidecars are injected.
	var synthUpstreamPath, synthSidecarPath string
	var synthUpstreamSize int64
	shouldSynthExtmeta := clonedCount == 0 && (!opts.preserveVersions || opts.ensureAuxSurgical)
	if shouldSynthExtmeta && (hasMetadataSources || !opts.preserveVersions) {
		synthUpstreamPath = filepath.Join(opts.dstDataDir, extmetaDirName, "synth", "upstream.sqlite")
		synthSidecarPath = filepath.Join(opts.dstDataDir, extmetaDirName, synthSourceID+".index.db")
		var err error
		synthUpstreamSize, err = generateSynthGalleryV1AndLegacySidecar(ctx, synthUpstreamPath, synthSidecarPath, opts.synthRows)
		if err != nil {
			return res, fmt.Errorf("synthesize gallery_v1 sidecar: %w", err)
		}
		res.synthUsed = true
		res.cjkRollbacks++
		res.extInfos = append(res.extInfos, extmetaPrepInfo{
			ID:           synthSourceID,
			Action:       "synthesized",
			SchemaType:   "gallery_v1",
			UpstreamPath: synthUpstreamPath,
			SidecarPath:  synthSidecarPath,
			RowCount:     int64(opts.synthRows),
		})
	}

	sentinelPNG, err := makeSentinelSolidPNG()
	if err != nil {
		return res, fmt.Errorf("encode sentinel cover PNG: %w", err)
	}

	// Step 3: Single transaction to neutralize all network/credential/scheduler tables,
	// apply metadata_sources updates, optionally dial back main FTS/upgrade flags,
	// create admin API key with full visibility, and inject living-fossil sentinels (S1-S5).
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("begin sanitize tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if ok, _ := tableExists(ctx, tx, "provider_accounts"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM provider_accounts`); err != nil {
			return res, fmt.Errorf("sanitize provider_accounts: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "provider_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "webdav_accounts"); ok {
		cols, cErr := tableColumnSet(ctx, tx, "webdav_accounts")
		if cErr != nil {
			return res, cErr
		}
		if err := updateDynamicTx(ctx, tx, "webdav_accounts", cols, []colVal{
			{"base_url", "http://127.0.0.1:1/disabled"},
			{"username", ""},
			{"password", ""},
		}, ""); err != nil {
			return res, fmt.Errorf("sanitize webdav_accounts: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "webdav_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "user_bangumi_trackers"); ok {
		cols, cErr := tableColumnSet(ctx, tx, "user_bangumi_trackers")
		if cErr != nil {
			return res, cErr
		}
		if err := updateDynamicTx(ctx, tx, "user_bangumi_trackers", cols, []colVal{
			{"enabled", 0},
			{"access_token", ""},
			{"refresh_token", ""},
		}, ""); err != nil {
			return res, fmt.Errorf("sanitize user_bangumi_trackers: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "user_bangumi_trackers")
	}

	if ok, _ := tableExists(ctx, tx, "library_schedules"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE library_schedules SET enabled = 0`); err != nil {
			return res, fmt.Errorf("sanitize library_schedules: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "library_schedules")
	}

	if ok, _ := tableExists(ctx, tx, "library_sweep_prefs"); ok {
		cols, cErr := tableColumnSet(ctx, tx, "library_sweep_prefs")
		if cErr != nil {
			return res, cErr
		}
		if err := updateDynamicTx(ctx, tx, "library_sweep_prefs", cols, []colVal{
			{"remembered", 0},
			{"extract_local_cover", 0},
			{"extract_remote_cover", 0},
		}, ""); err != nil {
			return res, fmt.Errorf("sanitize library_sweep_prefs: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "library_sweep_prefs")
	}

	if ok, _ := tableExists(ctx, tx, "auth_sessions"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions`); err != nil {
			return res, fmt.Errorf("sanitize auth_sessions: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "auth_sessions")
	}

	if ok, _ := tableExists(ctx, tx, "auth_client_connections"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_client_connections`); err != nil {
			return res, fmt.Errorf("sanitize auth_client_connections: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "auth_client_connections")
	}

	if ok, _ := tableExists(ctx, tx, "downurl_cache"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM downurl_cache`); err != nil {
			return res, fmt.Errorf("sanitize downurl_cache: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "downurl_cache")
	}

	if ok, _ := tableExists(ctx, tx, "archive_password_bindings"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM archive_password_bindings`); err != nil {
			return res, fmt.Errorf("sanitize archive_password_bindings: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "archive_password_bindings")
	}

	if ok, _ := tableExists(ctx, tx, "archive_passwords"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM archive_passwords`); err != nil {
			return res, fmt.Errorf("sanitize archive_passwords: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "archive_passwords")
	}

	if ok, _ := tableExists(ctx, tx, "kobo_device_entitlements"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_device_entitlements`); err != nil {
			return res, fmt.Errorf("sanitize kobo_device_entitlements: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "kobo_device_entitlements")
	}

	if ok, _ := tableExists(ctx, tx, "kobo_device_dismissed_items"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_device_dismissed_items`); err != nil {
			return res, fmt.Errorf("sanitize kobo_device_dismissed_items: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "kobo_device_dismissed_items")
	}

	if ok, _ := tableExists(ctx, tx, "kobo_devices"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_devices`); err != nil {
			return res, fmt.Errorf("sanitize kobo_devices: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "kobo_devices")
	}

	if ok, _ := tableExists(ctx, tx, "metadata_repos"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE metadata_repos SET enabled = 0`); err != nil {
			return res, fmt.Errorf("sanitize metadata_repos: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "metadata_repos")
	}

	if ok, _ := tableExists(ctx, tx, "libraries"); ok {
		if hasWatchCol, _ := columnExists(ctx, tx, "libraries", "watch_enabled"); hasWatchCol {
			if _, err := tx.ExecContext(ctx, `UPDATE libraries SET watch_enabled = 0`); err != nil {
				return res, fmt.Errorf("sanitize libraries.watch_enabled: %w", err)
			}
			res.sanitizedTables = append(res.sanitizedTables, "libraries.watch_enabled")
		}
	}

	if ok, _ := tableExists(ctx, tx, "settings"); ok {
		if err := sanitizeSettingsTx(ctx, tx, now, opts.legacyBgmUpgradeSig, opts.preserveVersions); err != nil {
			return res, fmt.Errorf("sanitize settings: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "settings")
	}

	if hasMetadataSources {
		msCols, cErr := tableColumnSet(ctx, tx, "metadata_sources")
		if cErr != nil {
			return res, cErr
		}
		for _, plan := range updatePlans {
			enableInt := 0
			if plan.enable {
				enableInt = 1
			}
			readyInt := 0
			if plan.ready {
				readyInt = 1
			}
			if err := updateDynamicTx(ctx, tx, "metadata_sources", msCols, []colVal{
				{"enabled", enableInt},
				{"ready", readyInt},
				{"auto_update", "manual"},
				{"online_enabled", 0},
				{"download_url", ""},
				{"manifest_url", ""},
				{"release_api_url", ""},
				{"online_api_url", ""},
				{"local_path", plan.localPath},
				{"sidecar_path", plan.sidecarPath},
				{"updated_at", now},
			}, "id = ?", plan.id); err != nil {
				return res, fmt.Errorf("update metadata_sources %s: %w", plan.id, err)
			}
		}
		for _, fb := range fallbackExtSources {
			if err := upsertOfflineMetadataSourceTx(ctx, tx, fb.id, fb.name, fb.schemaType, fb.upstreamPath, fb.sidecarPath, fb.entryCount, fb.fileSize, now); err != nil {
				return res, fmt.Errorf("register fallback metadata_sources %s: %w", fb.id, err)
			}
		}
		if res.synthUsed {
			if err := upsertSynthMetadataSourceTx(ctx, tx, synthSourceID, synthSourceName, synthUpstreamPath, synthSidecarPath, int64(opts.synthRows), synthUpstreamSize, now); err != nil {
				return res, fmt.Errorf("register synthetic metadata_sources: %w", err)
			}
		}
		res.sanitizedTables = append(res.sanitizedTables, "metadata_sources")
	}

	adminUserID, rawAPIKey, err := ensureAdminAndMintAPIKeyTx(ctx, tx, now)
	if err != nil {
		return res, fmt.Errorf("mint canary admin API key: %w", err)
	}
	res.adminUserID = adminUserID
	res.rawAPIKey = rawAPIKey
	res.sanitizedTables = append(res.sanitizedTables, "users", "auth_api_keys")

	injected, sentinelCaps, err := injectLivingFossilSentinelsTx(ctx, tx, adminUserID, int64(len(sentinelPNG)), nowTime, now)
	if err != nil {
		return res, fmt.Errorf("inject living-fossil sentinels: %w", err)
	}
	res.sentinelsInjected = injected
	res.sentinelCaps = sentinelCaps

	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("commit sanitize tx: %w", err)
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)

	// Step 4: Write sentinel cover files, clone/materialize sampled real covers,
	// and snapshot the 9-dim pre-upgrade conservation baseline.
	if res.sentinelsInjected {
		sentinelThumbs, err := writeSentinelThumbnails(opts.dstDataDir, sentinelPNG, sentinelCaps)
		if err != nil {
			return res, fmt.Errorf("write sentinel thumbnails: %w", err)
		}
		res.sampledThumbnails = append(res.sampledThumbnails, sentinelThumbs...)
	}

	if opts.thumbsSrcDir != "" {
		realThumbs, thumbSkips, err := sampleOrMaterializeRealThumbnails(ctx, db, opts.thumbsSrcDir, opts.dstDataDir, nowTime)
		if err != nil {
			return res, fmt.Errorf("sample/materialize real thumbnails from --thumbs-src-dir: %w", err)
		}
		res.sampledThumbnails = append(res.sampledThumbnails, realThumbs...)
		res.sampledThumbnailSkips = thumbSkips
	} else if opts.srcDataDir != "" {
		realThumbs, thumbSkips, err := sampleRealThumbnails(ctx, db, opts.srcDataDir, opts.dstDataDir, nowTime)
		if err != nil {
			return res, fmt.Errorf("sample real thumbnails: %w", err)
		}
		res.sampledThumbnails = append(res.sampledThumbnails, realThumbs...)
		res.sampledThumbnailSkips = thumbSkips
	}

	baseline, err := snapshotConservationBaseline(ctx, db, nowTime, false)
	if err != nil {
		return res, fmt.Errorf("compute conservation baseline: %w", err)
	}
	res.baseline = baseline

	return res, nil
}

func sanitizeSettingsTx(ctx context.Context, tx *sql.Tx, now, legacyBgmUpgradeSig string, preserveVersions bool) error {
	keysToDelete := []string{
		"listen_port",
		"kobo_base_url",
		"kobo_compat_host",
		"update_check_cache_json",
		"update_dismissed_version",
		"bangumi_archive_schedule_json",
		"bangumi_archive_source",
		"bangumi_archive_custom_url",
		"bangumi_archive_metadata_managed",
		"bangumi_proxy_url",
		"bangumi_tracker_enabled",
		"bangumi_tracker_token",
		"bangumi_tracker_refresh_token",
		"bangumi_tracker_auth_mode",
		"bangumi_tracker_expires_at",
		"bangumi_tracker_last_refresh_at",
		"bangumi_tracker_last_refresh_error",
		"bangumi_tracker_oauth_redirect_uri",
		"bangumi_tracker_oauth_client_id",
		"bangumi_tracker_oauth_client_secret",
		"bangumi_tracker_username",
		"bangumi_tracker_nickname",
		"bangumi_tracker_user_id",
		"bangumi_tracker_nsfw_mode",
		"bangumi_tracker_private_default",
		"cd2_watch_config",
		"cd2_watch_token_secret",
		"feedback_code_secret",
		"auto_scan_enabled",
		"auto_scan_interval_minutes",
		"scan_on_startup",
	}
	if !preserveVersions {
		keysToDelete = append(keysToDelete,
			shortIDReadySettingKey,
			seriesSortKeysV2SettingKey,
			bookVersionV2SettingKey,
		)
	}
	args := make([]any, len(keysToDelete))
	for i, k := range keysToDelete {
		args[i] = k
	}
	if _, err := tx.ExecContext(ctx, database.ExpandInPlaceholders(`DELETE FROM settings WHERE key IN (?...)`, len(args)), args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM settings
WHERE key LIKE '%\_secret' ESCAPE '\'
   OR key LIKE '%\_token%' ESCAPE '\'
   OR key LIKE '%\_cookie%' ESCAPE '\'
   OR key LIKE '%\_password%' ESCAPE '\'
   OR lower(key) LIKE '%webhook%'
   OR lower(key) LIKE '%smb\_%' ESCAPE '\'`); err != nil {
		return err
	}

	// Disable automatic update checks & Kobo preconversion explicitly and ensure
	// full sandbox admin NSFW visibility. Only dial back main FTS versions when
	// --preserve-versions is false.
	upserts := [][2]string{
		{"update_check_enabled", "false"},
		{"kobo_auto_preconvert_enabled", "false"},
		{"show_nsfw", "true"},
	}
	if !preserveVersions {
		upserts = append(upserts,
			[2]string{"search_fts_series_version", legacyMainFTSVersion},
			[2]string{"search_fts_books_version", legacyMainFTSVersion},
		)
	}
	if legacyBgmUpgradeSig != "" {
		// Pre-record the exact signature checked by bangumi.Service.StartLegacyArchiveAutoUpgrade
		// so a legacy import_format_version (< 6) sandbox never fires an online dump download.
		upserts = append(upserts, [2]string{settingArchiveLegacyUpgradeAttempt, legacyBgmUpgradeSig})
	}
	for _, kv := range upserts {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES(?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			kv[0], kv[1], now,
		); err != nil {
			return err
		}
	}
	return nil
}

func ensureAdminAndMintAPIKeyTx(ctx context.Context, tx *sql.Tx, now string) (string, string, error) {
	adminID := database.PrimaryAdminUserID

	hasUsers, err := tableExists(ctx, tx, "users")
	if err != nil {
		return "", "", err
	}
	hasAuthAdmin, err := tableExists(ctx, tx, "auth_admin")
	if err != nil {
		return "", "", err
	}

	// Wipe all real password hashes across users and auth_admin before seeding/updating admin.
	if hasUsers {
		userCols, cErr := tableColumnSet(ctx, tx, "users")
		if cErr != nil {
			return "", "", cErr
		}
		if userCols["password_hash"] {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?`, placeholderAdminHash); err != nil {
				return "", "", err
			}
		}
		// Always satisfy database.Store.HasAdmin() (users id='admin' AND role='admin')
		// with enabled=1 so sandbox admin API keys never receive 401 SETUP_REQUIRED even
		// on unclaimed databases or databases that only have non-primary admin rows.
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id = ?`, database.PrimaryAdminUserID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			username := "canaryadmin"
			var nameTaken int
			if qErr := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM users WHERE lower(username) = lower(?)`, username,
			).Scan(&nameTaken); qErr == nil && nameTaken > 0 {
				suffix, rErr := randomHex(4)
				if rErr != nil {
					return "", "", rErr
				}
				username = "canaryadmin_" + suffix
			}
			if iErr := insertDynamicTx(ctx, tx, "users", userCols, []colVal{
				{"id", database.PrimaryAdminUserID},
				{"username", username},
				{"password_hash", placeholderAdminHash},
				{"role", "admin"},
				{"enabled", 1},
				{"all_libraries", 1},
				{"allow_nsfw", 1},
				{"show_nsfw", 1},
				{"created_at", now},
				{"updated_at", now},
			}); iErr != nil {
				return "", "", iErr
			}
			if hasAuthAdmin {
				if _, aErr := tx.ExecContext(ctx, `
INSERT INTO auth_admin(id, username, password_hash, created_at, updated_at)
VALUES(1, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
					username, placeholderAdminHash, now, now); aErr != nil {
					return "", "", aErr
				}
			}
		} else if err != nil {
			return "", "", err
		} else {
			// Guarantee full sandbox admin visibility (allow_nsfw=1, show_nsfw=1,
			// all_libraries=1) while keeping libraries.enabled untouched.
			if uErr := updateDynamicTx(ctx, tx, "users", userCols, []colVal{
				{"password_hash", placeholderAdminHash},
				{"role", "admin"},
				{"enabled", 1},
				{"all_libraries", 1},
				{"allow_nsfw", 1},
				{"show_nsfw", 1},
				{"updated_at", now},
			}, "id = ?", database.PrimaryAdminUserID); uErr != nil {
				return "", "", uErr
			}
		}
		if hasAuthAdmin {
			if _, aErr := tx.ExecContext(ctx, `UPDATE auth_admin SET password_hash = ?`, placeholderAdminHash); aErr != nil {
				return "", "", aErr
			}
		}
		if hasHiddenLibs, _ := tableExists(ctx, tx, "user_hidden_libraries"); hasHiddenLibs {
			if _, dErr := tx.ExecContext(ctx, `DELETE FROM user_hidden_libraries WHERE user_id = ?`, database.PrimaryAdminUserID); dErr != nil {
				return "", "", dErr
			}
		}
		adminID = database.PrimaryAdminUserID
	} else if hasAuthAdmin {
		if _, aErr := tx.ExecContext(ctx, `UPDATE auth_admin SET password_hash = ?`, placeholderAdminHash); aErr != nil {
			return "", "", aErr
		}
		// Legacy pre-v3.0 database without users table: ensure auth_admin(id=1) exists
		// so multi-user migration creates primary admin and Store.HasAdmin() returns true.
		if _, aErr := tx.ExecContext(ctx, `
INSERT INTO auth_admin(id, username, password_hash, created_at, updated_at)
VALUES(1, 'canaryadmin', ?, ?, ?)
ON CONFLICT(id) DO NOTHING`, placeholderAdminHash, now, now); aErr != nil {
			return "", "", aErr
		}
	}

	rawRandom, err := randomURLToken(28)
	if err != nil {
		return "", "", err
	}
	rawKey := "fk115_" + rawRandom
	keyID, err := randomHex(16)
	if err != nil {
		return "", "", err
	}
	prefix := rawKey[:12]
	keyHash := sha256Hex(rawKey)

	hasAPIKeys, err := tableExists(ctx, tx, "auth_api_keys")
	if err != nil {
		return "", "", err
	}
	if hasAPIKeys {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_api_keys`); err != nil {
			return "", "", err
		}
		keyCols, cErr := tableColumnSet(ctx, tx, "auth_api_keys")
		if cErr != nil {
			return "", "", cErr
		}
		if err := insertDynamicTx(ctx, tx, "auth_api_keys", keyCols, []colVal{
			{"id", keyID},
			{"user_id", adminID},
			{"name", "canaryprep-ephemeral"},
			{"key_prefix", prefix},
			{"key_hash", keyHash},
			{"created_at", now},
		}); err != nil {
			return "", "", err
		}
	}

	return adminID, rawKey, nil
}

func upsertSynthMetadataSourceTx(
	ctx context.Context,
	tx *sql.Tx,
	id, name, upstreamPath, sidecarPath string,
	entryCount, fileSize int64,
	now string,
) error {
	return upsertOfflineMetadataSourceTx(ctx, tx, id, name, "gallery_v1", upstreamPath, sidecarPath, entryCount, fileSize, now)
}

func upsertOfflineMetadataSourceTx(
	ctx context.Context,
	tx *sql.Tx,
	id, name, schemaType, upstreamPath, sidecarPath string,
	entryCount, fileSize int64,
	now string,
) error {
	cols, err := tableColumnSet(ctx, tx, "metadata_sources")
	if err != nil {
		return err
	}
	if schemaType == "" {
		schemaType = "gallery_v1"
	}
	allVals := []colVal{
		{"id", id},
		{"repo_id", ""},
		{"source_key", id},
		{"kind", "offline_sqlite"},
		{"schema_type", schemaType},
		{"name", name},
		{"description", "Offline SQLite fixture for canary upgrade verification"},
		{"download_url", ""},
		{"manifest_url", ""},
		{"release_api_url", ""},
		{"asset_name", ""},
		{"compression", ""},
		{"local_path", upstreamPath},
		{"sidecar_path", sidecarPath},
		{"tag_dict_source_id", ""},
		{"tag_display_mode", "zh"},
		{"nsfw_rule", "non_h_safe"},
		{"auto_update", "manual"},
		{"online_api_url", ""},
		{"online_enabled", 0},
		{"import_covers", 0},
		{"import_covers_auto", 0},
		{"enabled", 1},
		{"ready", 1},
		{"entry_count", entryCount},
		{"file_size", fileSize},
		{"remote_etag", ""},
		{"remote_last_mod", ""},
		{"remote_updated_at", ""},
		{"local_sha256", ""},
		{"last_checked_at", now},
		{"last_updated_at", now},
		{"last_error", ""},
		{"created_at", now},
		{"updated_at", now},
		{"title_mode", "zh_clean"},
	}
	var names []string
	var placeholders []string
	var args []any
	var updates []string
	for _, cv := range allVals {
		if !cols[strings.ToLower(cv.name)] {
			continue
		}
		names = append(names, cv.name)
		placeholders = append(placeholders, "?")
		args = append(args, cv.val)
		if cv.name != "id" && cv.name != "created_at" {
			updates = append(updates, cv.name+" = excluded."+cv.name)
		}
	}
	if len(names) == 0 {
		return errors.New("metadata_sources has no matching columns")
	}
	//nolint:gosec // G201: column names come strictly from PRAGMA table_info allowlist; values bound via ?
	stmt := fmt.Sprintf(
		`INSERT INTO metadata_sources(%s) VALUES(%s) ON CONFLICT(id) DO UPDATE SET %s`,
		strings.Join(names, ", "),
		strings.Join(placeholders, ", "),
		strings.Join(updates, ", "),
	)
	_, err = tx.ExecContext(ctx, stmt, args...)
	return err
}

func readMetadataSources(ctx context.Context, db *sql.DB) ([]metadataSourceRow, error) {
	cols, err := tableColumnSet(ctx, db, "metadata_sources")
	if err != nil {
		return nil, err
	}
	colOrEmpty := func(col string) string {
		if cols[col] {
			return "COALESCE(" + col + ", '')"
		}
		return "''"
	}
	colOrZero := func(col string) string {
		if cols[col] {
			return "COALESCE(" + col + ", 0)"
		}
		return "0"
	}
	//nolint:gosec // G201: column projections are hardcoded constant literals via colOrEmpty/colOrZero
	q := fmt.Sprintf(`
SELECT id, %s, %s, %s, %s, %s, %s
FROM metadata_sources
ORDER BY id ASC`,
		colOrEmpty("kind"),
		colOrEmpty("schema_type"),
		colOrEmpty("local_path"),
		colOrEmpty("sidecar_path"),
		colOrZero("enabled"),
		colOrZero("ready"),
	)
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []metadataSourceRow
	for rows.Next() {
		var r metadataSourceRow
		var enabledInt, readyInt int
		if err := rows.Scan(&r.id, &r.kind, &r.schemaType, &r.localPath, &r.sidecarPath, &enabledInt, &readyInt); err != nil {
			return nil, err
		}
		r.enabled = enabledInt != 0
		r.ready = readyInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

type colVal struct {
	name string
	val  any
}

func tableColumnSet(ctx context.Context, q sqlQueryer, table string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[strings.ToLower(name)] = true
	}
	return out, rows.Err()
}

func insertDynamicTx(ctx context.Context, tx *sql.Tx, table string, cols map[string]bool, values []colVal) error {
	var names []string
	var placeholders []string
	var args []any
	for _, cv := range values {
		if !cols[strings.ToLower(cv.name)] {
			continue
		}
		names = append(names, cv.name)
		placeholders = append(placeholders, "?")
		args = append(args, cv.val)
	}
	if len(names) == 0 {
		return fmt.Errorf("insertDynamicTx(%s): no matching columns", table)
	}
	//nolint:gosec // G201: table/column identifiers are internal canary schema constants; values bound via ?
	stmt := fmt.Sprintf(`INSERT INTO %s(%s) VALUES(%s)`, table, strings.Join(names, ", "), strings.Join(placeholders, ", "))
	_, err := tx.ExecContext(ctx, stmt, args...)
	return err
}

func updateDynamicTx(ctx context.Context, tx *sql.Tx, table string, cols map[string]bool, sets []colVal, whereClause string, whereArgs ...any) error {
	var setParts []string
	var args []any
	for _, cv := range sets {
		if !cols[strings.ToLower(cv.name)] {
			continue
		}
		setParts = append(setParts, cv.name+" = ?")
		args = append(args, cv.val)
	}
	if len(setParts) == 0 {
		return nil
	}
	//nolint:gosec // G201: table/column/where fragments are internal canary schema constants; values bound via ?
	stmt := fmt.Sprintf(`UPDATE %s SET %s`, table, strings.Join(setParts, ", "))
	if strings.TrimSpace(whereClause) != "" {
		stmt += " WHERE " + whereClause
		args = append(args, whereArgs...)
	}
	_, err := tx.ExecContext(ctx, stmt, args...)
	return err
}

func resolveExistingFile(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if _, err := statRegularFile(resolved); err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func validateDstAgainstSources(dstPath, srcDir, srcMainDB, auxFallbackDir, thumbsSrcDir string) error {
	checkDir := func(label, dir string) error {
		if dir == "" {
			return nil
		}
		if dstPath == dir || isWithinDir(dir, dstPath) || isWithinDir(dstPath, dir) {
			return fmt.Errorf("--dst-data-dir must be distinct from, outside, and not an ancestor of %s", label)
		}
		return nil
	}
	if err := checkDir("--src-data-dir", srcDir); err != nil {
		return err
	}
	if err := checkDir("--live-aux-fallback-dir", auxFallbackDir); err != nil {
		return err
	}
	if err := checkDir("--thumbs-src-dir", thumbsSrcDir); err != nil {
		return err
	}
	if srcMainDB != "" {
		if dstPath == srcMainDB || isWithinDir(dstPath, srcMainDB) || filepath.Join(dstPath, mainDBFilename) == srcMainDB {
			return errors.New("--dst-data-dir must not overlap or enclose --src-main-db")
		}
	}
	return nil
}

// discoverSourceBangumiDBs locates bangumi-archive.db and optional bangumi-archive.fts.db,
// supporting both <dir>/bangumi/bangumi-archive.db and flat <dir>/bangumi-archive.db layouts
// with fallback to --live-aux-fallback-dir when not present in the primary source dir.
func discoverSourceBangumiDBs(srcDir, auxFallbackDir string) (bgmPath, ftsPath string) {
	searchRoots := make([]string, 0, 2)
	if srcDir != "" {
		searchRoots = append(searchRoots, srcDir)
	}
	if auxFallbackDir != "" {
		searchRoots = append(searchRoots, auxFallbackDir)
	}
	for _, root := range searchRoots {
		candidates := []struct {
			bgm  string
			ftss []string
		}{
			{
				bgm: filepath.Join(root, bangumiDirName, bangumiDBFilename),
				ftss: []string{
					filepath.Join(root, bangumiDirName, bangumiFTSFilename),
					filepath.Join(root, bangumiFTSFilename),
				},
			},
			{
				bgm: filepath.Join(root, bangumiDBFilename),
				ftss: []string{
					filepath.Join(root, bangumiFTSFilename),
					filepath.Join(root, bangumiDirName, bangumiFTSFilename),
				},
			},
		}
		for _, cand := range candidates {
			if _, err := statRegularFile(cand.bgm); err == nil {
				bgmPath = cand.bgm
				for _, f := range cand.ftss {
					if _, fErr := statRegularFile(f); fErr == nil {
						ftsPath = f
						break
					}
				}
				return bgmPath, ftsPath
			}
		}
	}
	return "", ""
}

func isBangumiArchiveAtLatestV6(ctx context.Context, bgmPath string) (bool, error) {
	db, err := openReadOnlySQLite(bgmPath)
	if err != nil {
		return false, err
	}
	defer db.Close()
	hasMeta, err := tableExists(ctx, db, "meta")
	if err != nil || !hasMeta {
		return false, err
	}
	verStr, err := queryKV(ctx, db, "meta", "key", "value", "terms_schema_version")
	if err != nil {
		return false, err
	}
	verInt, _ := strconv.Atoi(strings.TrimSpace(verStr))
	targetInt, _ := strconv.Atoi(targetTermsSchemaVersion)
	hasRelIdx, err := indexExists(ctx, db, bangumiRelReverseIndex)
	if err != nil {
		return false, err
	}
	return verInt >= targetInt && hasRelIdx, nil
}

func isBangumiFTSAtLatestV4(ctx context.Context, ftsPath string) (bool, error) {
	db, err := openReadOnlySQLite(ftsPath)
	if err != nil {
		return false, err
	}
	defer db.Close()
	hasMeta, err := tableExists(ctx, db, "fts_meta")
	if err != nil || !hasMeta {
		return false, err
	}
	verStr, err := queryKV(ctx, db, "fts_meta", "key", "value", "fts_schema_version")
	if err != nil {
		return false, err
	}
	verInt, _ := strconv.Atoi(strings.TrimSpace(verStr))
	targetInt, _ := strconv.Atoi(targetFTSSchemaVersion)
	return verInt >= targetInt, nil
}

func isSidecarAtLatestV2(ctx context.Context, sidecarPath string) (bool, error) {
	db, err := openReadOnlySQLite(sidecarPath)
	if err != nil {
		return false, err
	}
	defer db.Close()
	hasMeta, err := tableExists(ctx, db, "ext_meta")
	if err != nil || !hasMeta {
		return false, err
	}
	verStr, err := queryKV(ctx, db, "ext_meta", "key", "value", "cjk_index_version")
	if err != nil {
		return false, err
	}
	verInt, _ := strconv.Atoi(strings.TrimSpace(verStr))
	targetInt, _ := strconv.Atoi(targetCJKIndexVersion)
	return verInt >= targetInt, nil
}

func maybeRollbackClonedSidecar(ctx context.Context, dstSidecar string, preserveVersions, ensureAuxSurgical bool) (bool, error) {
	if !preserveVersions {
		return true, rollbackSidecarCJKVersion(ctx, dstSidecar)
	}
	if !ensureAuxSurgical {
		return false, nil
	}
	isLatest, err := isSidecarAtLatestV2(ctx, dstSidecar)
	if err != nil || !isLatest {
		return false, err
	}
	return true, rollbackSidecarCJKVersion(ctx, dstSidecar)
}

func resolveSourceExtmetaPaths(srcDataDir, auxFallbackDir string, src metadataSourceRow) (upstream, sidecar string) {
	var upCandidates, scCandidates []string
	if srcDataDir != "" {
		upCandidates = append(upCandidates, filepath.Join(srcDataDir, extmetaDirName, src.id+".sqlite"))
		scCandidates = append(scCandidates, filepath.Join(srcDataDir, extmetaDirName, src.id+".index.db"))
	}
	if auxFallbackDir != "" {
		upCandidates = append(upCandidates, filepath.Join(auxFallbackDir, extmetaDirName, src.id+".sqlite"))
		scCandidates = append(scCandidates, filepath.Join(auxFallbackDir, extmetaDirName, src.id+".index.db"))
	}
	if lp := strings.TrimSpace(src.localPath); lp != "" {
		upCandidates = append(upCandidates, lp)
	}
	if sp := strings.TrimSpace(src.sidecarPath); sp != "" {
		scCandidates = append(scCandidates, sp)
	}
	for _, p := range upCandidates {
		if _, err := statRegularFile(p); err == nil {
			upstream = p
			break
		}
	}
	if upstream == "" && len(upCandidates) > 0 {
		upstream = upCandidates[0]
	}
	for _, p := range scCandidates {
		if _, err := statRegularFile(p); err == nil {
			sidecar = p
			break
		}
	}
	if sidecar == "" && len(scCandidates) > 0 {
		sidecar = scCandidates[0]
	}
	return upstream, sidecar
}

func discoverAuxFallbackExtmeta(ctx context.Context, auxFallbackDir string) ([]fallbackExtmetaSource, error) {
	var out []fallbackExtmetaSource
	seen := make(map[string]bool)

	// 1. Prefer enabled+ready offline_sqlite sources from fallback main DB if present.
	fbMain := filepath.Join(auxFallbackDir, mainDBFilename)
	if _, err := statRegularFile(fbMain); err == nil {
		if fbDB, oErr := openReadOnlySQLite(fbMain); oErr == nil {
			if hasMS, _ := tableExists(ctx, fbDB, "metadata_sources"); hasMS {
				if rows, rErr := readMetadataSources(ctx, fbDB); rErr == nil {
					for _, src := range rows {
						if src.kind != "offline_sqlite" || !src.enabled || !src.ready || !isValidSourceID(src.id) || seen[src.id] {
							continue
						}
						up, sc := resolveSourceExtmetaPaths(auxFallbackDir, "", src)
						upInfo, uErr := statRegularFile(up)
						scInfo, sErr := statRegularFile(sc)
						if uErr != nil || sErr != nil || upInfo.Size() > maxCloneExtmetaSize || scInfo.Size() > maxCloneExtmetaSize {
							continue
						}
						schemaType, entryCount := inspectSidecarMetadata(ctx, sc)
						if schemaType == "" {
							schemaType = src.schemaType
						}
						seen[src.id] = true
						out = append(out, fallbackExtmetaSource{
							id:           src.id,
							name:         src.id,
							schemaType:   schemaType,
							upstreamPath: up,
							sidecarPath:  sc,
							entryCount:   entryCount,
							fileSize:     upInfo.Size(),
						})
					}
				}
			}
			_ = fbDB.Close()
		}
	}
	if len(out) > 0 {
		return out, nil
	}

	// 2. Fallback: scan <auxFallbackDir>/extmeta/*.index.db paired with <id>.sqlite.
	extDir := filepath.Join(auxFallbackDir, extmetaDirName)
	entries, err := os.ReadDir(extDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".index.db") {
			continue
		}
		srcID := strings.TrimSuffix(entry.Name(), ".index.db")
		if !isValidSourceID(srcID) || seen[srcID] {
			continue
		}
		scPath := filepath.Join(extDir, entry.Name())
		upPath := filepath.Join(extDir, srcID+".sqlite")
		if _, err := statRegularFile(upPath); err != nil && srcID == synthSourceID {
			upPath = filepath.Join(extDir, "synth", "upstream.sqlite")
		}
		upInfo, uErr := statRegularFile(upPath)
		scInfo, sErr := statRegularFile(scPath)
		if uErr != nil || sErr != nil || upInfo.Size() > maxCloneExtmetaSize || scInfo.Size() > maxCloneExtmetaSize {
			continue
		}
		schemaType, entryCount := inspectSidecarMetadata(ctx, scPath)
		seen[srcID] = true
		out = append(out, fallbackExtmetaSource{
			id:           srcID,
			name:         srcID,
			schemaType:   schemaType,
			upstreamPath: upPath,
			sidecarPath:  scPath,
			entryCount:   entryCount,
			fileSize:     upInfo.Size(),
		})
	}
	return out, nil
}

func inspectSidecarMetadata(ctx context.Context, scPath string) (schemaType string, entryCount int64) {
	db, err := openReadOnlySQLite(scPath)
	if err != nil {
		return "", 0
	}
	defer db.Close()
	if ok, _ := tableExists(ctx, db, "ext_meta"); ok {
		schemaType, _ = queryKV(ctx, db, "ext_meta", "key", "value", "schema")
		if rawCnt, _ := queryKV(ctx, db, "ext_meta", "key", "value", "entry_count"); rawCnt != "" {
			if n, pErr := strconv.ParseInt(strings.TrimSpace(rawCnt), 10, 64); pErr == nil && n > 0 {
				entryCount = n
			}
		}
	}
	return schemaType, entryCount
}

// rollbackBangumiArchive dials terms_schema_version back to "5" and drops the reverse
// relation index so startup must exercise preloadChildTankobonIDs and recreate
// idx_bgm_subject_relations_rel without correlated subqueries. INVARIANT(§2.8, §2.9)
func rollbackBangumiArchive(ctx context.Context, bgmPath string) error {
	db, err := openReadWriteSQLite(bgmPath)
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key, value) VALUES('terms_schema_version', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, legacyTermsSchemaVersion); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+bangumiRelReverseIndex); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	return nil
}

func rollbackBangumiFTS(ctx context.Context, ftsPath string) error {
	db, err := openReadWriteSQLite(ftsPath)
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO fts_meta(key, value) VALUES('fts_schema_version', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, legacyFTSSchemaVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	return nil
}

// rollbackSidecarCJKVersion sets ext_meta.cjk_index_version back to "1" and leaves
// the sidecar in DELETE journal mode so runtime immutable=1 mounts stay valid.
func rollbackSidecarCJKVersion(ctx context.Context, sidecarPath string) error {
	db, err := openReadWriteSQLite(sidecarPath)
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO ext_meta(key, value) VALUES('cjk_index_version', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, legacyCJKIndexVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	return nil
}

// generateSynthGalleryV1AndLegacySidecar builds a SchemaGalleryV1 upstream database
// and matching cjk_index_version='1' sidecar in single high-throughput transactions,
// preserving monotonic ext_entries.rowid / ext_fts.rowid order and DELETE journal
// mode for runtime immutable=1 mounts.
func generateSynthGalleryV1AndLegacySidecar(
	ctx context.Context,
	upstreamPath, sidecarPath string,
	rowCount int,
) (int64, error) {
	if rowCount < 1 {
		return 0, errors.New("rowCount must be positive")
	}
	if err := os.MkdirAll(filepath.Dir(upstreamPath), 0o700); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(sidecarPath), 0o700); err != nil {
		return 0, err
	}
	for _, p := range []string{
		upstreamPath, upstreamPath + "-wal", upstreamPath + "-shm",
		sidecarPath, sidecarPath + "-wal", sidecarPath + "-shm",
	} {
		_ = os.Remove(p)
	}

	dirtyPositions := pickDirtyRowPositions(rowCount)

	// 1. Build SchemaGalleryV1 upstream.sqlite.
	upDB, err := sql.Open("sqlite", database.SQLiteFileURI(upstreamPath, "mode=rwc&_pragma=busy_timeout(10000)"))
	if err != nil {
		return 0, fmt.Errorf("create synthetic upstream: %w", err)
	}
	upDB.SetMaxOpenConns(1)
	if _, err := upDB.ExecContext(ctx, `
PRAGMA journal_mode = OFF;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
PRAGMA cache_size = -65536;
PRAGMA locking_mode = EXCLUSIVE;
CREATE TABLE gallery (
  gid INTEGER PRIMARY KEY,
  token TEXT,
  title TEXT,
  title_jpn TEXT,
  category TEXT,
  thumb TEXT,
  uploader TEXT,
  posted INTEGER,
  filecount INTEGER,
  filesize INTEGER,
  expunged INTEGER DEFAULT 0,
  removed INTEGER DEFAULT 0,
  replaced INTEGER DEFAULT 0,
  rating REAL DEFAULT 4.5,
  root_gid INTEGER DEFAULT 0
);
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT UNIQUE);
CREATE TABLE gid_tid (gid INTEGER, tid INTEGER);
CREATE TABLE gallery_meta (key TEXT PRIMARY KEY, value TEXT);
`); err != nil {
		_ = upDB.Close()
		return 0, fmt.Errorf("init synthetic upstream schema: %w", err)
	}
	upTx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		_ = upDB.Close()
		return 0, err
	}
	if _, err := upTx.ExecContext(ctx, `
WITH RECURSIVE ordinal(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM ordinal WHERE n < ?
)
INSERT INTO gallery(gid, token, title, title_jpn, category, thumb, uploader, posted, filecount, filesize, rating)
SELECT n,
       printf('tok%08d', n),
       printf('synthgallery %06d', n),
       '',
       'Non-H',
       printf('https://covers.example.test/synth/%06d.jpg', n),
       'synth',
       1700000000 + n,
       24,
       1048576,
       4.5
FROM ordinal`, rowCount); err != nil {
		_ = upTx.Rollback()
		_ = upDB.Close()
		return 0, fmt.Errorf("populate synthetic gallery rows: %w", err)
	}
	for gid, seed := range dirtyPositions {
		if _, err := upTx.ExecContext(ctx,
			`UPDATE gallery SET title = ?, title_jpn = ? WHERE gid = ?`,
			seed.title, seed.titleJPN, gid,
		); err != nil {
			_ = upTx.Rollback()
			_ = upDB.Close()
			return 0, fmt.Errorf("inject dirty gallery row %d: %w", gid, err)
		}
	}
	if _, err := upTx.ExecContext(ctx, `INSERT INTO gallery_meta(key, value) VALUES('schema', 'gallery_v1')`); err != nil {
		_ = upTx.Rollback()
		_ = upDB.Close()
		return 0, err
	}
	if err := upTx.Commit(); err != nil {
		_ = upDB.Close()
		return 0, fmt.Errorf("commit synthetic upstream: %w", err)
	}
	_, _ = upDB.ExecContext(ctx, `PRAGMA locking_mode = NORMAL; PRAGMA journal_mode = DELETE;`)
	if err := upDB.Close(); err != nil {
		return 0, err
	}
	if err := os.Chmod(upstreamPath, 0o600); err != nil {
		return 0, err
	}
	upInfo, err := os.Stat(upstreamPath)
	if err != nil {
		return 0, err
	}

	// 2. Build matching cjk_index_version='1' sidecar index.db.
	sideDB, err := sql.Open("sqlite", database.SQLiteFileURI(sidecarPath, "mode=rwc&_pragma=busy_timeout(10000)"))
	if err != nil {
		return 0, fmt.Errorf("create synthetic sidecar: %w", err)
	}
	sideDB.SetMaxOpenConns(1)
	if _, err := sideDB.ExecContext(ctx, `
PRAGMA journal_mode = OFF;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
PRAGMA cache_size = -65536;
PRAGMA locking_mode = EXCLUSIVE;
CREATE TABLE ext_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE ext_entries (
  entry_id TEXT PRIMARY KEY,
  norm_title TEXT NOT NULL,
  norm_alt TEXT NOT NULL,
  raw_title TEXT NOT NULL,
  thumb_sha1 TEXT NOT NULL,
  category TEXT NOT NULL,
  is_nsfw INTEGER NOT NULL
);
CREATE TABLE ext_entry_keys (
  entry_id TEXT NOT NULL,
  norm_key TEXT NOT NULL,
  match_kind INTEGER NOT NULL DEFAULT 0
);
CREATE VIRTUAL TABLE ext_fts USING fts5(
  entry_id UNINDEXED,
  text,
  tokenize='unicode61'
);
`); err != nil {
		_ = sideDB.Close()
		return 0, fmt.Errorf("init synthetic sidecar schema: %w", err)
	}

	sideTx, err := sideDB.BeginTx(ctx, nil)
	if err != nil {
		_ = sideDB.Close()
		return 0, err
	}
	if _, err := sideTx.ExecContext(ctx, `
WITH RECURSIVE ordinal(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM ordinal WHERE n < ?
)
INSERT INTO ext_entries(rowid, entry_id, norm_title, norm_alt, raw_title, thumb_sha1, category, is_nsfw)
SELECT n,
       CAST(n AS TEXT),
       printf('synthgallery%06d', n),
       '',
       printf('synthgallery %06d', n),
       '',
       'Non-H',
       0
FROM ordinal`, rowCount); err != nil {
		_ = sideTx.Rollback()
		_ = sideDB.Close()
		return 0, fmt.Errorf("populate synthetic ext_entries: %w", err)
	}
	if _, err := sideTx.ExecContext(ctx, `
WITH RECURSIVE ordinal(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM ordinal WHERE n < ?
)
INSERT INTO ext_fts(rowid, entry_id, text)
SELECT n,
       CAST(n AS TEXT),
       printf('synthgallery %06d', n)
FROM ordinal`, rowCount); err != nil {
		_ = sideTx.Rollback()
		_ = sideDB.Close()
		return 0, fmt.Errorf("populate synthetic ext_fts: %w", err)
	}

	for gid, seed := range dirtyPositions {
		entryID := fmt.Sprintf("%d", gid)
		rawTitle := strings.TrimSpace(seed.title)
		if rawTitle == "" {
			rawTitle = strings.TrimSpace(seed.titleJPN)
		}
		if _, err := sideTx.ExecContext(ctx,
			`UPDATE ext_entries SET norm_title = ?, norm_alt = ?, raw_title = ? WHERE rowid = ?`,
			seed.legacyNormTitle, seed.legacyNormAlt, rawTitle, gid,
		); err != nil {
			_ = sideTx.Rollback()
			_ = sideDB.Close()
			return 0, fmt.Errorf("update dirty ext_entries row %d: %w", gid, err)
		}
		if _, err := sideTx.ExecContext(ctx, `DELETE FROM ext_fts WHERE rowid = ?`, gid); err != nil {
			_ = sideTx.Rollback()
			_ = sideDB.Close()
			return 0, fmt.Errorf("delete dirty ext_fts row %d: %w", gid, err)
		}
		if !seed.omitLegacyFTS && seed.legacyFTSText != "" {
			if _, err := sideTx.ExecContext(ctx,
				`INSERT INTO ext_fts(rowid, entry_id, text) VALUES(?, ?, ?)`,
				gid, entryID, seed.legacyFTSText,
			); err != nil {
				_ = sideTx.Rollback()
				_ = sideDB.Close()
				return 0, fmt.Errorf("reinsert dirty ext_fts row %d: %w", gid, err)
			}
		}
	}

	if _, err := sideTx.ExecContext(ctx, `
INSERT INTO ext_meta(key, value) VALUES
  ('schema', 'gallery_v1'),
  ('entry_count', ?),
  ('cjk_index_version', ?);
CREATE INDEX idx_ext_entries_norm_title ON ext_entries(norm_title);
CREATE INDEX idx_ext_entries_norm_alt ON ext_entries(norm_alt);
CREATE INDEX idx_ext_entries_thumb_sha1 ON ext_entries(thumb_sha1) WHERE thumb_sha1 <> '';
CREATE INDEX idx_ext_entry_keys_norm ON ext_entry_keys(norm_key);
INSERT INTO ext_fts(ext_fts) VALUES('optimize');
`, fmt.Sprintf("%d", rowCount), legacyCJKIndexVersion); err != nil {
		_ = sideTx.Rollback()
		_ = sideDB.Close()
		return 0, fmt.Errorf("finalize synthetic sidecar indexes: %w", err)
	}
	if err := sideTx.Commit(); err != nil {
		_ = sideDB.Close()
		return 0, fmt.Errorf("commit synthetic sidecar: %w", err)
	}
	_, _ = sideDB.ExecContext(ctx, `PRAGMA locking_mode = NORMAL; PRAGMA journal_mode = DELETE;`)
	if err := sideDB.Close(); err != nil {
		return 0, err
	}
	if err := os.Chmod(sidecarPath, 0o600); err != nil {
		return 0, err
	}
	return upInfo.Size(), nil
}

func pickDirtyRowPositions(rowCount int) map[int64]dirtyGallerySeed {
	out := make(map[int64]dirtyGallerySeed, len(synthDirtyGalleryEntries))
	if rowCount <= 0 {
		return out
	}
	if rowCount <= len(synthDirtyGalleryEntries) {
		for i := 0; i < rowCount; i++ {
			out[int64(i+1)] = synthDirtyGalleryEntries[i]
		}
		return out
	}
	candidates := []int64{
		1,
		int64(rowCount / 4),
		int64(rowCount / 2),
		int64((3 * rowCount) / 4),
		int64(rowCount),
	}
	for i, seed := range synthDirtyGalleryEntries {
		pos := candidates[i]
		if pos < 1 {
			pos = 1
		}
		if pos > int64(rowCount) {
			pos = int64(rowCount)
		}
		for {
			if _, used := out[pos]; !used {
				break
			}
			pos++
			if pos > int64(rowCount) {
				pos = 1
			}
		}
		out[pos] = seed
	}
	return out
}

func resolveSidecarPathForVerify(dataDir, id, recordedSidecarPath string) string {
	managed := filepath.Join(dataDir, extmetaDirName, id+".index.db")
	if _, err := statRegularFile(managed); err == nil {
		return managed
	}
	if trimmed := strings.TrimSpace(recordedSidecarPath); trimmed != "" {
		return trimmed
	}
	return managed
}

func runQuickCheck(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA quick_check`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return results, err
		}
		results = append(results, line)
	}
	return results, rows.Err()
}

func isQuickCheckOK(results []string) bool {
	return len(results) == 1 && results[0] == "ok"
}

type sqlQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func tableExists(ctx context.Context, q sqlQueryer, name string) (bool, error) {
	var found int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`,
		name,
	).Scan(&found)
	return found > 0, err
}

func columnExists(ctx context.Context, q sqlQueryer, table, column string) (bool, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func queryKV(ctx context.Context, q sqlQueryer, table, keyCol, valCol, key string) (string, error) {
	var val string
	err := q.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM %s WHERE %s = ?`, valCol, table, keyCol),
		key,
	).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func isValidSourceID(id string) bool {
	if id == "" || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	return validSourceIDRe.MatchString(id)
}

// inspectBangumiLegacyUpgradeSignature computes the exact signature that
// internal/bangumi.ArchiveIndex.NeedsLegacyFormatUpgrade() produces when a
// bangumi-archive.db has import_format_version < 6, or "" if not legacy/empty.
func inspectBangumiLegacyUpgradeSignature(ctx context.Context, bgmPath string) (string, error) {
	db, err := openReadOnlySQLite(bgmPath)
	if err != nil {
		return "", err
	}
	defer db.Close()

	meta := make(map[string]string)
	if hasMeta, _ := tableExists(ctx, db, "meta"); hasMeta {
		rows, err := db.QueryContext(ctx, `SELECT key, value FROM meta`)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				meta[k] = v
			}
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
		_ = rows.Close()
	}

	actualFormat, _ := strconv.Atoi(strings.TrimSpace(meta["import_format_version"]))
	if actualFormat >= targetImportFormatVersionInt {
		return "", nil
	}

	var subjectCount int64
	if parsed, err := strconv.ParseInt(meta["subject_count"], 10, 64); err == nil && parsed >= 0 {
		subjectCount = parsed
	} else if hasSubjects, _ := tableExists(ctx, db, "bgm_subjects"); hasSubjects {
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bgm_subjects`).Scan(&subjectCount)
	}
	if subjectCount <= 0 {
		return "", nil
	}

	dumpName := meta["dump_name"]
	dumpCreatedAt := meta["dump_created_at"]
	dumpDigest := meta["dump_digest"]
	if dumpName != "" || dumpCreatedAt != "" || dumpDigest != "" {
		return dumpName + "|" + dumpCreatedAt + "|" + dumpDigest, nil
	}
	return "legacy:" + strconv.FormatInt(subjectCount, 10), nil
}

// resolvePathAllowMissing converts p to a clean absolute path and canonicalizes
// symlinks via its deepest existing ancestor without creating any directories.
func resolvePathAllowMissing(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	var suffix []string
	cur := abs
	for {
		resolved, evalErr := filepath.EvalSymlinks(cur)
		if evalErr == nil {
			out := resolved
			for i := len(suffix) - 1; i >= 0; i-- {
				out = filepath.Join(out, suffix[i])
			}
			return filepath.Clean(out), nil
		}
		if !errors.Is(evalErr, os.ErrNotExist) {
			return "", evalErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func isForbiddenBackupTarget(srcAbs, dstAbs string) bool {
	for _, forbidden := range []string{srcAbs, srcAbs + "-wal", srcAbs + "-shm", srcAbs + "-journal"} {
		if dstAbs == forbidden {
			return true
		}
	}
	return false
}

func resolveExistingDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", resolved)
	}
	return filepath.Clean(resolved), nil
}

func isWithinDir(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func statRegularFile(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	return info, nil
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func writeJSON(w io.Writer, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(raw, '\n'))
	return err
}

func indexExists(ctx context.Context, q sqlQueryer, name string) (bool, error) {
	var found int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
		name,
	).Scan(&found)
	return found > 0, err
}

// Package-private row structs mirror SQLite columns without referencing
// internal/database exported model structs so salt-ledger analysis remains clean.
type canaryBookRow struct {
	id             string
	shortID        string
	libraryID      string
	fileID         string
	name           string
	size           int64
	sha1           string
	fileModifiedAt sql.NullString
}

func canaryArchiveFormat(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasSuffix(lower, ".epub") {
		return "epub"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".zip", ".cbz":
		return "zip"
	case ".rar", ".cbr":
		return "rar"
	case ".pdf":
		return "pdf"
	default:
		return ""
	}
}

func formatCanaryBookModified(raw sql.NullString) string {
	if !raw.Valid || raw.String == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw.String)
	if err != nil {
		parsed = time.Unix(0, 0).UTC()
	}
	return parsed.UTC().Format(time.RFC3339Nano)
}

func canaryBookVersionPrefix(b canaryBookRow) string {
	return fmt.Sprintf("%s:%s:%d:%s:", b.fileID, canaryArchiveFormat(b.name), b.size, b.sha1)
}

func canaryBookVersion(b canaryBookRow) string {
	return canaryBookVersionPrefix(b) + formatCanaryBookModified(b.fileModifiedAt)
}

// isDerivedVersionValid validates a stored derived BookVersion string against a
// book row. When strictExact is true (post-upgrade verification), only exact
// string equality with canaryBookVersion(b) is accepted. When strictExact is
// false (pre-upgrade baseline), legacy nanosecond-truncation, epoch-cleaning,
// and union NULL-timestamp equivalents matching canonicalizeDerivedBookVersion
// are also counted as valid so conservation audits detect any drop.
func isDerivedVersionValid(storedVer string, b canaryBookRow, isUnion bool, now time.Time, strictExact bool) bool {
	if storedVer == "" {
		return false
	}
	exactVer := canaryBookVersion(b)
	if storedVer == exactVer {
		return true
	}
	if strictExact {
		return false
	}
	prefix := canaryBookVersionPrefix(b)
	if !strings.HasPrefix(storedVer, prefix) {
		return false
	}
	storedMod := storedVer[len(prefix):]
	bookMod := exactVer[len(prefix):]

	cleanStored := database.SanitizeFileTimeString(storedMod, now)
	cleanBook := database.SanitizeFileTimeString(b.fileModifiedAt.String, now)
	if cleanStored != "" && cleanStored == cleanBook {
		return true
	}
	if cleanStored != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, cleanStored); err == nil && parsed.UTC().Format(time.RFC3339Nano) == bookMod {
			return true
		}
	} else if bookMod == "" || cleanBook == "" {
		return true
	}
	if isUnion && (storedMod == "" || cleanStored == "") && bookMod != "" {
		return true
	}
	return false
}

// makeSentinelSolidPNG generates a valid 1x1 non-transparent solid-color RGB PNG
// (distinct from the server's 1x1 transparent placeholder PNG).
func makeSentinelSolidPNG() ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xFF})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// makeDeterministicProbePNG generates a valid 8x8 opaque RGB PNG with a
// deterministic non-transparent color derived from seed so every materialized
// thumbnail probe has a unique non-placeholder SHA-256 and decodes cleanly.
func makeDeterministicProbePNG(seed string) ([]byte, error) {
	sum := sha256.Sum256([]byte("canary-probe-png:" + seed))
	r := 0x20 + (sum[0] % 0xC0)
	g := 0x20 + (sum[1] % 0xC0)
	b := 0x20 + (sum[2] % 0xC0)
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: r ^ uint8((x*7+y*3)&0x0F),
				G: g ^ uint8((x*5+y*11)&0x0F),
				B: b ^ uint8((x*13+y*17)&0x0F),
				A: 0xFF,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type sentinelReadyFlags struct {
	shortIDReady       bool
	seriesSortKeysV2   bool
	bookVersionV2Ready bool
}

func readSentinelReadyFlagsTx(ctx context.Context, tx *sql.Tx) (sentinelReadyFlags, error) {
	var flags sentinelReadyFlags
	hasSettings, err := tableExists(ctx, tx, "settings")
	if err != nil || !hasSettings {
		return flags, err
	}
	if v, err := queryKV(ctx, tx, "settings", "key", "value", shortIDReadySettingKey); err != nil {
		return flags, err
	} else if v == "1" {
		flags.shortIDReady = true
	}
	if v, err := queryKV(ctx, tx, "settings", "key", "value", seriesSortKeysV2SettingKey); err != nil {
		return flags, err
	} else if v == "1" {
		flags.seriesSortKeysV2 = true
	}
	if v, err := queryKV(ctx, tx, "settings", "key", "value", bookVersionV2SettingKey); err != nil {
		return flags, err
	} else if v == "1" {
		flags.bookVersionV2Ready = true
	}
	return flags, nil
}

func seedCanaryTSIDFloorTx(ctx context.Context, tx *sql.Tx) error {
	tables := []struct {
		table string
		index string
	}{
		{"libraries", "idx_libraries_short_id"},
		{"series", "idx_series_short_id"},
		{"books", "idx_books_short_id"},
		{"collections", "idx_collections_short_id"},
		{"readlists", "idx_readlists_short_id"},
	}
	maxIDs := make([]string, 0, len(tables))
	for _, t := range tables {
		hasTbl, err := tableExists(ctx, tx, t.table)
		if err != nil {
			return err
		}
		if !hasTbl {
			continue
		}
		hasCol, err := columnExists(ctx, tx, t.table, "short_id")
		if err != nil {
			return err
		}
		if !hasCol {
			continue
		}
		hasIdx, err := indexExists(ctx, tx, t.index)
		if err != nil {
			return err
		}
		// Seek highest existing 13-char short_id via partial index when present.
		q := `SELECT short_id FROM ` + t.table + ` WHERE short_id <> '' AND length(short_id) = 13 ORDER BY short_id DESC LIMIT 1`
		if hasIdx {
			q = `SELECT short_id FROM ` + t.table + ` INDEXED BY ` + t.index + ` WHERE short_id <> '' AND length(short_id) = 13 ORDER BY short_id DESC LIMIT 1`
		}
		var maxShortID string
		err = tx.QueryRowContext(ctx, q).Scan(&maxShortID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if maxShortID != "" {
			maxIDs = append(maxIDs, maxShortID)
		}
	}
	if len(maxIDs) > 0 {
		id.SeedTSIDFloorFromStrings(maxIDs...)
	}
	return nil
}

// injectLivingFossilSentinelsTx idempotently seeds an enabled local library +
// optional union library with 5 living-fossil sentinels (S1-S5) covering nanosecond
// timestamps across derived tables, Windows drive-letter colon paths, epoch cleanup,
// union zip_indexes propagation, and admin user assets. All INSERTs adapt dynamically
// via PRAGMA table_info so pre-v4.7.0 / legacy schemas are fully supported, and also
// adapt to preserved upgrade readiness markers (short_id_v1_ready, series_sort_keys_v2,
// book_version_v2_ready) when --preserve-versions runs on an already-upgraded DB.
func injectLivingFossilSentinelsTx(
	ctx context.Context,
	tx *sql.Tx,
	adminUserID string,
	pngBytes int64,
	nowTime time.Time,
	now string,
) (bool, sentinelInjectedCaps, error) {
	var caps sentinelInjectedCaps
	for _, reqTbl := range []string{"libraries", "series", "books"} {
		ok, err := tableExists(ctx, tx, reqTbl)
		if err != nil {
			return false, caps, err
		}
		if !ok {
			return false, caps, nil
		}
	}

	// Clean any pre-existing canary_fossil_* rows in child-to-parent FK order
	// (avoiding REPLACE INTO on stats_rollup-tracked tables).
	cleanupSteps := []struct {
		table string
		col   string
	}{
		{"kobo_device_entitlements", "device_id"},
		{"kobo_device_dismissed_items", "device_id"},
		{"kobo_devices", "id"},
		{"readlist_books", "readlist_id"},
		{"readlists", "id"},
		{"collection_series", "collection_id"},
		{"collections", "id"},
		{"book_read_progress", "book_id"},
		{"union_book_sources", "union_book_id"},
		{"union_series_sources", "union_series_id"},
		{"union_layers", "union_library_id"},
		{"book_metadata", "book_id"},
		{"zip_indexes", "book_id"},
		{"book_thumbnails", "book_id"},
		{"series_thumbnails", "series_id"},
		{"books", "id"},
		{"series", "id"},
		{"libraries", "id"},
	}
	for _, step := range cleanupSteps {
		if ok, _ := tableExists(ctx, tx, step.table); !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+step.table+` WHERE `+step.col+` >= ? AND `+step.col+` < ?`, //nolint:gosec // G202: step.table/col come from hardcoded cleanupSteps slice
			canaryFossilPrefix, canaryFossilPrefixUpper,
		); err != nil {
			return false, caps, fmt.Errorf("clean sentinel %s: %w", step.table, err)
		}
	}

	readyFlags, err := readSentinelReadyFlagsTx(ctx, tx)
	if err != nil {
		return false, caps, fmt.Errorf("read sentinel readiness flags: %w", err)
	}

	var mintedShortIDs []string
	mintPos := 0
	if readyFlags.shortIDReady {
		if err := seedCanaryTSIDFloorTx(ctx, tx); err != nil {
			return false, caps, fmt.Errorf("seed TSID floor for sentinels: %w", err)
		}
		// Maximum 12 sentinel entities: 2 libraries + 2 series + 6 books + 1 collection + 1 readlist.
		mintedShortIDs = id.MintTSIDBatch(12)
	}
	nextShortID := func() string {
		if !readyFlags.shortIDReady {
			return ""
		}
		if mintPos >= len(mintedShortIDs) {
			return id.NewTSID()
		}
		v := mintedShortIDs[mintPos]
		mintPos++
		return v
	}

	libCols, err := tableColumnSet(ctx, tx, "libraries")
	if err != nil {
		return false, caps, err
	}
	seriesCols, err := tableColumnSet(ctx, tx, "series")
	if err != nil {
		return false, caps, err
	}
	bookCols, err := tableColumnSet(ctx, tx, "books")
	if err != nil {
		return false, caps, err
	}

	hasUnionLayers, _ := tableExists(ctx, tx, "union_layers")
	hasUnionSeriesSrc, _ := tableExists(ctx, tx, "union_series_sources")
	hasUnionBookSrc, _ := tableExists(ctx, tx, "union_book_sources")
	canInjectUnion := libCols["provider_type"] && hasUnionLayers && hasUnionSeriesSrc && hasUnionBookSrc

	// Insert enabled local (and optional union) sentinel libraries.
	if err := insertDynamicTx(ctx, tx, "libraries", libCols, []colVal{
		{"id", canaryFossilLocalLibID},
		{"short_id", nextShortID()},
		{"name", "Canary Fossil Local"},
		{"provider_type", "local"},
		{"root_cid", "local:canary_fossil_root"},
		{"root_path", "/canary-fossil/local"},
		{"enabled", 1},
		{"created_at", now},
		{"updated_at", now},
	}); err != nil {
		return false, caps, fmt.Errorf("insert sentinel local library: %w", err)
	}
	if canInjectUnion {
		if err := insertDynamicTx(ctx, tx, "libraries", libCols, []colVal{
			{"id", canaryFossilUnionLibID},
			{"short_id", nextShortID()},
			{"name", "Canary Fossil Union"},
			{"provider_type", "union"},
			{"root_cid", "union:canary_fossil_union"},
			{"root_path", ""},
			{"enabled", 1},
			{"created_at", now},
			{"updated_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel union library: %w", err)
		}
		caps.Union = true
	}

	batchNow := database.FormatBatchMillis(nowTime)
	seriesSortFields := func() []colVal {
		if !readyFlags.seriesSortKeysV2 {
			return nil
		}
		// S2 aligned mtime (2025-09-01) is the latest across S1/S2/S3 (S3 epoch cleaned to NULL).
		latestMod := canaryFossilS2AlignedMtime
		return []colVal{
			{"latest_book_modified_at", latestMod},
			{"latest_book_created_at", nil},
			{"ingest_batch_at", batchNow},
			{"latest_book_content_updated_at", batchNow},
			{"sort_created_at", database.BuildSeriesSortCreatedAt(batchNow, "", latestMod, "", nowTime)},
			{"sort_modified_at", database.BuildSeriesSortModifiedAt(batchNow, latestMod, "", nowTime)},
		}
	}

	// Insert local (and optional union) sentinel series.
	localSeriesVals := []colVal{
		{"id", canaryFossilSeriesS1ID},
		{"short_id", nextShortID()},
		{"library_id", canaryFossilLocalLibID},
		{"cid", "canary_fossil_cid_s1"},
		{"name", "Canary Fossil Chronicles"},
		{"relative_path", "Canary Fossil Chronicles"},
		{"books_count", 3},
		{"created_at", now},
		{"updated_at", now},
		{"seen_scan_id", "canary_fossil_scan"},
	}
	localSeriesVals = append(localSeriesVals, seriesSortFields()...)
	if err := insertDynamicTx(ctx, tx, "series", seriesCols, localSeriesVals); err != nil {
		return false, caps, fmt.Errorf("insert sentinel local series: %w", err)
	}
	if caps.Union {
		unionSeriesVals := []colVal{
			{"id", canaryFossilSeriesUnionID},
			{"short_id", nextShortID()},
			{"library_id", canaryFossilUnionLibID},
			{"cid", "canary_fossil_cid_union"},
			{"name", "Canary Fossil Chronicles"},
			{"relative_path", "Canary Fossil Chronicles"},
			{"books_count", 3},
			{"created_at", now},
			{"updated_at", now},
			{"seen_scan_id", "canary_fossil_scan"},
		}
		unionSeriesVals = append(unionSeriesVals, seriesSortFields()...)
		if err := insertDynamicTx(ctx, tx, "series", seriesCols, unionSeriesVals); err != nil {
			return false, caps, fmt.Errorf("insert sentinel union series: %w", err)
		}
	}

	s1LegacyVer := canaryBookVersion(canaryBookRow{
		fileID:         canaryFossilS1FileID,
		name:           "Vol01.cbz",
		size:           canaryFossilS1Size,
		sha1:           canaryFossilS1SHA1,
		fileModifiedAt: sql.NullString{String: canaryFossilS1LegacyMtime, Valid: true},
	})
	s2LegacyVer := canaryBookVersion(canaryBookRow{
		fileID:         canaryFossilS2FileID,
		name:           "Vol02.cbz",
		size:           canaryFossilS2Size,
		sha1:           canaryFossilS2SHA1,
		fileModifiedAt: sql.NullString{String: canaryFossilS2LegacyMtime, Valid: true},
	})
	s3LegacyVer := canaryBookVersion(canaryBookRow{
		fileID:         canaryFossilS3FileID,
		name:           "Vol03.cbz",
		size:           canaryFossilS3Size,
		sha1:           canaryFossilS3SHA1,
		fileModifiedAt: sql.NullString{String: canaryFossilS3LegacyMtime, Valid: true},
	})

	s1Ver, s2Ver, s3Ver := s1LegacyVer, s2LegacyVer, s3LegacyVer
	var s4AlignedVer, s4s2AlignedVer, s4s3AlignedVer string
	if readyFlags.bookVersionV2Ready {
		s1Ver = canaryBookVersion(canaryBookRow{
			fileID:         canaryFossilS1FileID,
			name:           "Vol01.cbz",
			size:           canaryFossilS1Size,
			sha1:           canaryFossilS1SHA1,
			fileModifiedAt: sql.NullString{String: canaryFossilS1AlignedMtime, Valid: true},
		})
		s2Ver = canaryBookVersion(canaryBookRow{
			fileID:         canaryFossilS2FileID,
			name:           "Vol02.cbz",
			size:           canaryFossilS2Size,
			sha1:           canaryFossilS2SHA1,
			fileModifiedAt: sql.NullString{String: canaryFossilS2AlignedMtime, Valid: true},
		})
		s3Ver = canaryBookVersion(canaryBookRow{
			fileID:         canaryFossilS3FileID,
			name:           "Vol03.cbz",
			size:           canaryFossilS3Size,
			sha1:           canaryFossilS3SHA1,
			fileModifiedAt: sql.NullString{},
		})
		s4AlignedVer = canaryBookVersion(canaryBookRow{
			fileID:         canaryFossilS4FileID,
			name:           "Vol01.cbz",
			size:           canaryFossilS1Size,
			sha1:           canaryFossilS1SHA1,
			fileModifiedAt: sql.NullString{String: canaryFossilS1AlignedMtime, Valid: true},
		})
		s4s2AlignedVer = canaryBookVersion(canaryBookRow{
			fileID:         canaryFossilS4S2FileID,
			name:           "Vol02.cbz",
			size:           canaryFossilS2Size,
			sha1:           canaryFossilS2SHA1,
			fileModifiedAt: sql.NullString{String: canaryFossilS2AlignedMtime, Valid: true},
		})
		s4s3AlignedVer = canaryBookVersion(canaryBookRow{
			fileID:         canaryFossilS4S3FileID,
			name:           "Vol03.cbz",
			size:           canaryFossilS3Size,
			sha1:           canaryFossilS3SHA1,
			fileModifiedAt: sql.NullString{},
		})
	}

	var s1Mtime, s2Mtime, s3Mtime, s4Mtime, s4s2Mtime, s4s3Mtime any
	if readyFlags.seriesSortKeysV2 {
		s1Mtime = canaryFossilS1AlignedMtime
		s2Mtime = canaryFossilS2AlignedMtime
		s3Mtime = nil
		s4Mtime = canaryFossilS1AlignedMtime
		s4s2Mtime = canaryFossilS2AlignedMtime
		s4s3Mtime = nil
	} else {
		s1Mtime = canaryFossilS1LegacyMtime
		s2Mtime = canaryFossilS2LegacyMtime
		s3Mtime = canaryFossilS3LegacyMtime
		s4Mtime = nil
		s4s2Mtime = nil
		s4s3Mtime = nil
	}

	caps.EPUBLayoutVersion = bookCols["epub_layout_version"]

	// Insert S1, S2, S3 (physical local books) + optional S4 (union virtual books linked to S1/S2/S3).
	type sentinelBookSpec struct {
		id, seriesID, libID, fileID, parentCID, name, sha1, epubVer string
		size                                                        int64
		mtime                                                       any
		numSort                                                     float64
	}
	bookSpecs := []sentinelBookSpec{
		{canaryFossilBookS1ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS1FileID, "canary_fossil_cid_s1", "Vol01.cbz", canaryFossilS1SHA1, s1Ver, canaryFossilS1Size, s1Mtime, 1},
		{canaryFossilBookS2ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS2FileID, "canary_fossil_cid_s1", "Vol02.cbz", canaryFossilS2SHA1, "", canaryFossilS2Size, s2Mtime, 2},
		{canaryFossilBookS3ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS3FileID, "canary_fossil_cid_s1", "Vol03.cbz", canaryFossilS3SHA1, "", canaryFossilS3Size, s3Mtime, 3},
	}
	if caps.Union {
		bookSpecs = append(bookSpecs,
			sentinelBookSpec{canaryFossilBookS4ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4FileID, "canary_fossil_cid_union", "Vol01.cbz", canaryFossilS1SHA1, "", canaryFossilS1Size, s4Mtime, 1},
			sentinelBookSpec{canaryFossilBookS4S2ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4S2FileID, "canary_fossil_cid_union", "Vol02.cbz", canaryFossilS2SHA1, "", canaryFossilS2Size, s4s2Mtime, 2},
			sentinelBookSpec{canaryFossilBookS4S3ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4S3FileID, "canary_fossil_cid_union", "Vol03.cbz", canaryFossilS3SHA1, "", canaryFossilS3Size, s4s3Mtime, 3},
		)
	}
	for _, spec := range bookSpecs {
		bookVals := []colVal{
			{"id", spec.id},
			{"short_id", nextShortID()},
			{"series_id", spec.seriesID},
			{"library_id", spec.libID},
			{"file_id", spec.fileID},
			{"parent_cid", spec.parentCID},
			{"name", spec.name},
			{"size", spec.size},
			{"pick_code", ""},
			{"sha1", spec.sha1},
			{"file_modified_at", spec.mtime},
			{"number_sort", spec.numSort},
			{"created_at", now},
			{"updated_at", now},
			{"seen_scan_id", "canary_fossil_scan"},
			{"epub_layout_version", spec.epubVer},
		}
		if readyFlags.seriesSortKeysV2 {
			mtimeStr, _ := spec.mtime.(string)
			bookVals = append(bookVals,
				colVal{"content_updated_at", batchNow},
				colVal{"sort_created_at", database.BuildBookSortCreatedAt(batchNow, "", mtimeStr, nowTime)},
				colVal{"sort_modified_at", database.BuildBookSortModifiedAt(batchNow, mtimeStr, nowTime)},
			)
		}
		if err := insertDynamicTx(ctx, tx, "books", bookCols, bookVals); err != nil {
			return false, caps, fmt.Errorf("insert sentinel book %s: %w", spec.id, err)
		}
	}

	// Populate S1 series_thumbnails.
	if ok, _ := tableExists(ctx, tx, "series_thumbnails"); ok {
		stCols, cErr := tableColumnSet(ctx, tx, "series_thumbnails")
		if cErr != nil {
			return false, caps, cErr
		}
		if err := insertDynamicTx(ctx, tx, "series_thumbnails", stCols, []colVal{
			{"series_id", canaryFossilSeriesS1ID},
			{"source_book_id", canaryFossilBookS1ID},
			{"source_version", s1Ver},
			{"path", "canary_fossil_series_s1.png"},
			{"media_type", "image/png"},
			{"width", 1},
			{"height", 1},
			{"size", pngBytes},
			{"generation_duration_ns", 1},
			{"created_at", now},
			{"updated_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel series_thumbnails: %w", err)
		}
		caps.SeriesThumbnails = true
	}

	// Populate S1, S2, S3 book_thumbnails.
	if ok, _ := tableExists(ctx, tx, "book_thumbnails"); ok {
		btCols, cErr := tableColumnSet(ctx, tx, "book_thumbnails")
		if cErr != nil {
			return false, caps, cErr
		}
		for _, bt := range []struct {
			bookID, ver, path string
		}{
			{canaryFossilBookS1ID, s1Ver, "canary_fossil_book_s1.png"},
			{canaryFossilBookS2ID, s2Ver, "canary_fossil_book_s2.png"},
			{canaryFossilBookS3ID, s3Ver, "canary_fossil_book_s3.png"},
		} {
			if err := insertDynamicTx(ctx, tx, "book_thumbnails", btCols, []colVal{
				{"book_id", bt.bookID},
				{"source_version", bt.ver},
				{"path", bt.path},
				{"media_type", "image/png"},
				{"width", 1},
				{"height", 1},
				{"size", pngBytes},
				{"generation_duration_ns", 1},
				{"created_at", now},
				{"updated_at", now},
			}); err != nil {
				return false, caps, fmt.Errorf("insert sentinel book_thumbnails %s: %w", bt.bookID, err)
			}
		}
		caps.BookThumbnails = true
	}

	// Populate S1, S2, S3 zip_indexes; when book_version_v2_ready='1' is preserved,
	// also populate aligned S4 union zip_indexes since startup upgrade skips Path 3.
	if ok, _ := tableExists(ctx, tx, "zip_indexes"); ok {
		ziCols, cErr := tableColumnSet(ctx, tx, "zip_indexes")
		if cErr != nil {
			return false, caps, cErr
		}
		minimalIndexJSON := fmt.Sprintf(`[{"number":1,"name":"001.png","mediaType":"image/png","size":%d}]`, pngBytes)
		zipSpecs := []struct {
			bookID, ver string
		}{
			{canaryFossilBookS1ID, s1Ver},
			{canaryFossilBookS2ID, s2Ver},
			{canaryFossilBookS3ID, s3Ver},
		}
		if readyFlags.bookVersionV2Ready && caps.Union {
			zipSpecs = append(zipSpecs,
				struct{ bookID, ver string }{canaryFossilBookS4ID, s4AlignedVer},
				struct{ bookID, ver string }{canaryFossilBookS4S2ID, s4s2AlignedVer},
				struct{ bookID, ver string }{canaryFossilBookS4S3ID, s4s3AlignedVer},
			)
		}
		for _, zi := range zipSpecs {
			if err := insertDynamicTx(ctx, tx, "zip_indexes", ziCols, []colVal{
				{"book_id", zi.bookID},
				{"version", zi.ver},
				{"page_count", 1},
				{"index_json", minimalIndexJSON},
				{"index_duration_ns", 1},
				{"created_at", now},
				{"updated_at", now},
			}); err != nil {
				return false, caps, fmt.Errorf("insert sentinel zip_indexes %s: %w", zi.bookID, err)
			}
		}
		caps.ZipIndexes = true
	}

	// Populate S1 book_metadata.comicinfo_version.
	if ok, _ := tableExists(ctx, tx, "book_metadata"); ok {
		bmCols, cErr := tableColumnSet(ctx, tx, "book_metadata")
		if cErr != nil {
			return false, caps, cErr
		}
		if bmCols["comicinfo_version"] {
			if err := insertDynamicTx(ctx, tx, "book_metadata", bmCols, []colVal{
				{"book_id", canaryFossilBookS1ID},
				{"title", "Canary Fossil Vol 01"},
				{"cover_source", "book"},
				{"comicinfo_version", s1Ver},
				{"comicinfo_status", "parsed"},
				{"updated_at", now},
			}); err != nil {
				return false, caps, fmt.Errorf("insert sentinel book_metadata: %w", err)
			}
			caps.BookMetadataComicInfo = true
		}
	}

	// Link S4 union library, series, and books to S1/S2/S3 physical sources.
	if caps.Union {
		ulCols, _ := tableColumnSet(ctx, tx, "union_layers")
		if err := insertDynamicTx(ctx, tx, "union_layers", ulCols, []colVal{
			{"union_library_id", canaryFossilUnionLibID},
			{"member_library_id", canaryFossilLocalLibID},
			{"priority", 1},
			{"created_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel union_layers: %w", err)
		}
		ussCols, _ := tableColumnSet(ctx, tx, "union_series_sources")
		if err := insertDynamicTx(ctx, tx, "union_series_sources", ussCols, []colVal{
			{"union_series_id", canaryFossilSeriesUnionID},
			{"priority", 1},
			{"source_series_id", canaryFossilSeriesS1ID},
			{"source_library_id", canaryFossilLocalLibID},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel union_series_sources: %w", err)
		}
		ubsCols, _ := tableColumnSet(ctx, tx, "union_book_sources")
		for _, ubs := range []struct {
			unionID, srcID string
			size           int64
		}{
			{canaryFossilBookS4ID, canaryFossilBookS1ID, canaryFossilS1Size},
			{canaryFossilBookS4S2ID, canaryFossilBookS2ID, canaryFossilS2Size},
			{canaryFossilBookS4S3ID, canaryFossilBookS3ID, canaryFossilS3Size},
		} {
			if err := insertDynamicTx(ctx, tx, "union_book_sources", ubsCols, []colVal{
				{"union_book_id", ubs.unionID},
				{"priority", 1},
				{"source_book_id", ubs.srcID},
				{"source_library_id", canaryFossilLocalLibID},
				{"source_size", ubs.size},
			}); err != nil {
				return false, caps, fmt.Errorf("insert sentinel union_book_sources %s: %w", ubs.unionID, err)
			}
		}
	}

	// S5: User assets bound to sandbox admin.
	if ok, _ := tableExists(ctx, tx, "book_read_progress"); ok {
		brpCols, cErr := tableColumnSet(ctx, tx, "book_read_progress")
		if cErr != nil {
			return false, caps, cErr
		}
		if err := insertDynamicTx(ctx, tx, "book_read_progress", brpCols, []colVal{
			{"user_id", adminUserID},
			{"book_id", canaryFossilBookS1ID},
			{"series_id", canaryFossilSeriesS1ID},
			{"completed", 0},
			{"page", 12},
			{"read_date", now},
			{"completed_at", nil},
			{"updated_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel book_read_progress S1: %w", err)
		}
		if err := insertDynamicTx(ctx, tx, "book_read_progress", brpCols, []colVal{
			{"user_id", adminUserID},
			{"book_id", canaryFossilBookS2ID},
			{"series_id", canaryFossilSeriesS1ID},
			{"completed", 1},
			{"page", 1},
			{"read_date", now},
			{"completed_at", now},
			{"updated_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel book_read_progress S2: %w", err)
		}
		caps.ReadProgress = true
	}
	if ok, _ := tableExists(ctx, tx, "collections"); ok {
		colCols, cErr := tableColumnSet(ctx, tx, "collections")
		if cErr != nil {
			return false, caps, cErr
		}
		if err := insertDynamicTx(ctx, tx, "collections", colCols, []colVal{
			{"id", canaryFossilColS5ID},
			{"short_id", nextShortID()},
			{"user_id", adminUserID},
			{"name", "Canary Fossil Collection"},
			{"ordered", 0},
			{"created_at", now},
			{"updated_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel collections: %w", err)
		}
		if csOK, _ := tableExists(ctx, tx, "collection_series"); csOK {
			targetSeriesID := canaryFossilSeriesS1ID
			if caps.Union {
				targetSeriesID = canaryFossilSeriesUnionID
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id, series_id, position)
VALUES(?, ?, 0)`, canaryFossilColS5ID, targetSeriesID); err != nil {
				return false, caps, fmt.Errorf("insert sentinel collection_series: %w", err)
			}
			caps.Collections = true
		}
	}
	if ok, _ := tableExists(ctx, tx, "readlists"); ok {
		rlCols, cErr := tableColumnSet(ctx, tx, "readlists")
		if cErr != nil {
			return false, caps, cErr
		}
		if err := insertDynamicTx(ctx, tx, "readlists", rlCols, []colVal{
			{"id", canaryFossilRLS5ID},
			{"short_id", nextShortID()},
			{"user_id", adminUserID},
			{"name", "Canary Fossil ReadList"},
			{"summary", "Living fossil sentinel readlist"},
			{"ordered", 1},
			{"created_at", now},
			{"updated_at", now},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel readlists: %w", err)
		}
		if rbOK, _ := tableExists(ctx, tx, "readlist_books"); rbOK {
			targetBookID := canaryFossilBookS1ID
			if caps.Union {
				targetBookID = canaryFossilBookS4ID
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id, book_id, position)
VALUES(?, ?, 0)`, canaryFossilRLS5ID, targetBookID); err != nil {
				return false, caps, fmt.Errorf("insert sentinel readlist_books: %w", err)
			}
			caps.Readlists = true
		}
	}
	if ok, _ := tableExists(ctx, tx, "kobo_devices"); ok {
		kdCols, cErr := tableColumnSet(ctx, tx, "kobo_devices")
		if cErr != nil {
			return false, caps, cErr
		}
		sentinelTokenHash := sha256Hex("canary_fossil_kobo_token_placeholder")
		if err := insertDynamicTx(ctx, tx, "kobo_devices", kdCols, []colVal{
			{"id", canaryFossilKoboDevID},
			{"user_id", adminUserID},
			{"name", "Canary Fossil Kobo"},
			{"token_hash", sentinelTokenHash},
			{"token_preview", "foss..."},
			{"created_at", 1700000000},
			{"updated_at", 1700000000},
		}); err != nil {
			return false, caps, fmt.Errorf("insert sentinel kobo_devices: %w", err)
		}
		if entOK, _ := tableExists(ctx, tx, "kobo_device_entitlements"); entOK {
			kdeCols, _ := tableColumnSet(ctx, tx, "kobo_device_entitlements")
			if err := insertDynamicTx(ctx, tx, "kobo_device_entitlements", kdeCols, []colVal{
				{"device_id", canaryFossilKoboDevID},
				{"item_type", "comic"},
				{"item_id", canaryFossilBookS1ID},
				{"revision", "canary_fossil_rev_1"},
				{"is_removed", 0},
				{"updated_at", 1700000000},
			}); err != nil {
				return false, caps, fmt.Errorf("insert sentinel kobo_device_entitlements: %w", err)
			}
			caps.Kobo = true
		}
	}

	return true, caps, nil
}

func writeSentinelThumbnails(dstDataDir string, pngBytes []byte, caps sentinelInjectedCaps) ([]sampledThumbnailInfo, error) {
	type sentinelThumbSpec struct {
		kind       string
		internalID string
		fileID     string
		cid        string
		name       string
		relPath    string
		enabled    bool
	}
	specs := []sentinelThumbSpec{
		{"series", canaryFossilSeriesS1ID, "", "canary_fossil_cid_s1", "Canary Fossil Chronicles", seriesThumbsRelDir + "/canary_fossil_series_s1.png", caps.SeriesThumbnails},
		{"book", canaryFossilBookS1ID, canaryFossilS1FileID, "", "Vol01.cbz", bookThumbsRelDir + "/canary_fossil_book_s1.png", caps.BookThumbnails},
		{"book", canaryFossilBookS2ID, canaryFossilS2FileID, "", "Vol02.cbz", bookThumbsRelDir + "/canary_fossil_book_s2.png", caps.BookThumbnails},
		{"book", canaryFossilBookS3ID, canaryFossilS3FileID, "", "Vol03.cbz", bookThumbsRelDir + "/canary_fossil_book_s3.png", caps.BookThumbnails},
	}
	expectedHash := sha256HexBytes(pngBytes)
	out := make([]sampledThumbnailInfo, 0, len(specs))
	for _, spec := range specs {
		if !spec.enabled {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(spec.relPath))
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dstPath, pngBytes, 0o600); err != nil {
			return nil, err
		}
		out = append(out, sampledThumbnailInfo{
			Kind:           spec.kind,
			InternalID:     spec.internalID,
			FileID:         spec.fileID,
			CID:            spec.cid,
			Name:           spec.name,
			RelPath:        spec.relPath,
			Bytes:          int64(len(pngBytes)),
			ExpectedSHA256: expectedHash,
			IsSentinel:     true,
		})
	}
	return out, nil
}

func loadUnionLibSet(ctx context.Context, q sqlQueryer) (map[string]bool, error) {
	out := make(map[string]bool)
	if ok, _ := tableExists(ctx, q, "libraries"); !ok {
		return out, nil
	}
	if hasProv, _ := columnExists(ctx, q, "libraries", "provider_type"); !hasProv {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id FROM libraries WHERE provider_type = 'union'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var libID string
		if err := rows.Scan(&libID); err != nil {
			return nil, err
		}
		out[libID] = true
	}
	return out, rows.Err()
}

type seriesThumbCandidate struct {
	seriesID      string
	seriesCID     string
	seriesName    string
	sourceBookID  string
	sourceVersion string
	thumbPath     string
	book          canaryBookRow
}

type bookThumbCandidate struct {
	bookID        string
	sourceVersion string
	thumbPath     string
	book          canaryBookRow
}

func queryEligibleSeriesThumbCandidates(ctx context.Context, db *sql.DB) ([]seriesThumbCandidate, string, error) {
	for _, tbl := range []string{"series_thumbnails", "series", "books", "libraries"} {
		if ok, _ := tableExists(ctx, db, tbl); !ok {
			return nil, "", nil
		}
	}
	libCols, err := tableColumnSet(ctx, db, "libraries")
	if err != nil {
		return nil, "", err
	}
	seriesCols, err := tableColumnSet(ctx, db, "series")
	if err != nil {
		return nil, "", err
	}
	bookCols, err := tableColumnSet(ctx, db, "books")
	if err != nil {
		return nil, "", err
	}

	hasUnionLayers, _ := tableExists(ctx, db, "union_layers")
	hasUnionSeriesSources, _ := tableExists(ctx, db, "union_series_sources")
	hasUnionBookSources, _ := tableExists(ctx, db, "union_book_sources")
	hasSeriesMeta, _ := tableExists(ctx, db, "series_metadata")
	hasSeriesCandidates, _ := tableExists(ctx, db, "series_cover_candidates")
	hasBookMeta, _ := tableExists(ctx, db, "book_metadata")

	var smCols, bmCols map[string]bool
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, db, "series_metadata")
	}
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, db, "book_metadata")
	}

	firstBookQuery := `SELECT id FROM books WHERE series_id = ? ORDER BY number_sort ASC, name COLLATE NOCASE ASC, id ASC LIMIT 1`
	if bookCols["number_sort_override"] {
		firstBookQuery = `SELECT id FROM books WHERE series_id = ? ORDER BY COALESCE(number_sort_override, number_sort) ASC, name COLLATE NOCASE ASC, id ASC LIMIT 1`
	}

	cidExpr := `''`
	if seriesCols["cid"] {
		cidExpr = `COALESCE(s.cid, '')`
	}
	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(b.sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `b.file_modified_at`
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT st.series_id, ` + cidExpr + `, COALESCE(s.name, ''), st.source_book_id, st.source_version, st.path,
       b.library_id, b.file_id, b.name, b.size, ` + sha1Expr + `, ` + mtimeExpr + `
FROM series_thumbnails st
JOIN series s ON s.id = st.series_id
JOIN libraries l ON l.id = s.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	sb.WriteString(`
JOIN books b ON b.id = st.source_book_id AND b.series_id = st.series_id`)
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = st.series_id`)
	}
	sb.WriteString(`
WHERE (s.id < ? OR s.id >= ?)`)
	appendSeriesDirectCoverPredicates(&sb, "st.series_id", "b.id", hasUnionLayers, hasSeriesMeta, smCols, hasSeriesCandidates, hasUnionSeriesSources, hasBookMeta, bmCols, hasUnionBookSources)
	sb.WriteString(`
ORDER BY st.rowid ASC
LIMIT 500`)

	rows, err := db.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var cands []seriesThumbCandidate
	for rows.Next() {
		var c seriesThumbCandidate
		if err := rows.Scan(
			&c.seriesID, &c.seriesCID, &c.seriesName, &c.sourceBookID, &c.sourceVersion, &c.thumbPath,
			&c.book.libraryID, &c.book.fileID, &c.book.name, &c.book.size, &c.book.sha1, &c.book.fileModifiedAt,
		); err != nil {
			return nil, "", err
		}
		cands = append(cands, c)
	}
	return cands, firstBookQuery, rows.Err()
}

func appendSeriesDirectCoverPredicates(
	sb *strings.Builder,
	seriesIDExpr, bookIDExpr string,
	hasUnionLayers, hasSeriesMeta bool,
	smCols map[string]bool,
	hasSeriesCandidates, hasUnionSeriesSources, hasBookMeta bool,
	bmCols map[string]bool,
	hasUnionBookSources bool,
) {
	if hasUnionLayers {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id = l.id)`)
	}
	if hasSeriesMeta {
		if smCols["custom_cover_path"] {
			sb.WriteString(`
  AND COALESCE(sm.custom_cover_path, '') = ''`)
		}
		if smCols["custom_cover_url"] {
			sb.WriteString(`
  AND COALESCE(sm.custom_cover_url, '') = ''`)
		}
		if smCols["imported_cover_path"] {
			sb.WriteString(`
  AND COALESCE(sm.imported_cover_path, '') = ''`)
		}
	}
	if hasSeriesCandidates {
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM series_cover_candidates scc
    WHERE scc.series_id = ` + seriesIDExpr + `
      AND (scc.source_id = 'manual' OR scc.cover_kind = 'imported_file')
  )`)
		if hasUnionSeriesSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
    WHERE uss.union_series_id = ` + seriesIDExpr + `
      AND (scc.source_id = 'manual' OR scc.cover_kind = 'imported_file')
  )`)
		}
	}
	if bookIDExpr != "" && hasBookMeta && (bmCols["custom_cover_path"] || bmCols["custom_cover_url"]) {
		var customPreds []string
		if bmCols["custom_cover_path"] {
			customPreds = append(customPreds, `COALESCE(bm.custom_cover_path, '') <> ''`)
		}
		if bmCols["custom_cover_url"] {
			customPreds = append(customPreds, `COALESCE(bm.custom_cover_url, '') <> ''`)
		}
		customClause := strings.Join(customPreds, " OR ")
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM book_metadata bm
    WHERE bm.book_id = ` + bookIDExpr + ` AND (` + customClause + `)
  )`)
		if hasUnionBookSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources ubs
    JOIN book_metadata bm ON bm.book_id = ubs.source_book_id
    WHERE ubs.union_book_id = ` + bookIDExpr + ` AND (` + customClause + `)
  )`)
		}
	}
	if hasSeriesMeta && smCols["cover_source"] {
		sb.WriteString(`
  AND (
    COALESCE(sm.cover_source, '') IN ('book', 'archive')
    OR (
      COALESCE(sm.cover_source, '') IN ('', 'auto')`)
		if smCols["bgm_subject_id"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if smCols["bgm_cover_url"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_cover_url, '') = ''`)
		}
		if smCols["bgm_cover_path"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_cover_path, '') = ''`)
		}
		if smCols["ext_cover_url"] {
			sb.WriteString(`
      AND COALESCE(sm.ext_cover_url, '') = ''`)
		}
		if smCols["ext_cover_path"] {
			sb.WriteString(`
      AND COALESCE(sm.ext_cover_path, '') = ''`)
		}
		if hasSeriesCandidates {
			sb.WriteString(`
      AND NOT EXISTS (SELECT 1 FROM series_cover_candidates scc WHERE scc.series_id = ` + seriesIDExpr + `)`)
			if hasUnionSeriesSources {
				sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
        WHERE uss.union_series_id = ` + seriesIDExpr + `
      )`)
			}
		}
		sb.WriteString(`
    )
  )`)
	} else {
		if hasSeriesMeta {
			if smCols["bgm_subject_id"] {
				sb.WriteString(`
  AND COALESCE(sm.bgm_subject_id, 0) = 0`)
			}
			if smCols["bgm_cover_url"] {
				sb.WriteString(`
  AND COALESCE(sm.bgm_cover_url, '') = ''`)
			}
			if smCols["bgm_cover_path"] {
				sb.WriteString(`
  AND COALESCE(sm.bgm_cover_path, '') = ''`)
			}
			if smCols["ext_cover_url"] {
				sb.WriteString(`
  AND COALESCE(sm.ext_cover_url, '') = ''`)
			}
			if smCols["ext_cover_path"] {
				sb.WriteString(`
  AND COALESCE(sm.ext_cover_path, '') = ''`)
			}
		}
		if hasSeriesCandidates {
			sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM series_cover_candidates scc WHERE scc.series_id = ` + seriesIDExpr + `)`)
			if hasUnionSeriesSources {
				sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
    WHERE uss.union_series_id = ` + seriesIDExpr + `
  )`)
			}
		}
	}
}

func queryEligibleBookThumbCandidates(ctx context.Context, db *sql.DB) ([]bookThumbCandidate, error) {
	for _, tbl := range []string{"book_thumbnails", "books", "libraries"} {
		if ok, _ := tableExists(ctx, db, tbl); !ok {
			return nil, nil
		}
	}
	libCols, err := tableColumnSet(ctx, db, "libraries")
	if err != nil {
		return nil, err
	}
	bookCols, err := tableColumnSet(ctx, db, "books")
	if err != nil {
		return nil, err
	}
	hasUnionLayers, _ := tableExists(ctx, db, "union_layers")
	hasUnionBookSources, _ := tableExists(ctx, db, "union_book_sources")
	hasUnionSeriesSources, _ := tableExists(ctx, db, "union_series_sources")
	hasBookMeta, _ := tableExists(ctx, db, "book_metadata")
	hasSeriesMeta, _ := tableExists(ctx, db, "series_metadata")
	hasBookCandidates, _ := tableExists(ctx, db, "book_cover_candidates")

	var bmCols, smCols map[string]bool
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, db, "book_metadata")
	}
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, db, "series_metadata")
	}

	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(b.sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `b.file_modified_at`
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT bt.book_id, bt.source_version, bt.path,
       b.library_id, b.file_id, b.name, b.size, ` + sha1Expr + `, ` + mtimeExpr + `
FROM book_thumbnails bt
JOIN books b ON b.id = bt.book_id
JOIN libraries l ON l.id = b.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	if hasBookMeta {
		sb.WriteString(`
LEFT JOIN book_metadata bm ON bm.book_id = bt.book_id`)
	}
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id`)
	}
	sb.WriteString(`
WHERE (bt.book_id < ? OR bt.book_id >= ?)`)
	appendBookDirectCoverPredicates(&sb, "bt.book_id", hasUnionLayers, hasBookMeta, bmCols, hasSeriesMeta, smCols, hasBookCandidates, hasUnionBookSources, hasUnionSeriesSources)
	sb.WriteString(`
ORDER BY bt.rowid ASC
LIMIT 500`)

	rows, err := db.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cands []bookThumbCandidate
	for rows.Next() {
		var c bookThumbCandidate
		if err := rows.Scan(
			&c.bookID, &c.sourceVersion, &c.thumbPath,
			&c.book.libraryID, &c.book.fileID, &c.book.name, &c.book.size, &c.book.sha1, &c.book.fileModifiedAt,
		); err != nil {
			return nil, err
		}
		cands = append(cands, c)
	}
	return cands, rows.Err()
}

func appendBookDirectCoverPredicates(
	sb *strings.Builder,
	bookIDExpr string,
	hasUnionLayers, hasBookMeta bool,
	bmCols map[string]bool,
	hasSeriesMeta bool,
	smCols map[string]bool,
	hasBookCandidates, hasUnionBookSources, hasUnionSeriesSources bool,
) {
	appendUnionBookTier2Exclusions := func() {
		if hasUnionBookSources && hasBookMeta {
			var srcMetaPreds []string
			if bmCols["bgm_subject_id"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_subject_id, 0) <> 0`)
			}
			if bmCols["bgm_cover_url"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_cover_url, '') <> ''`)
			}
			if bmCols["bgm_cover_path"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_cover_path, '') <> ''`)
			}
			if bmCols["ext_cover_url"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.ext_cover_url, '') <> ''`)
			}
			if bmCols["ext_cover_path"] {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.ext_cover_path, '') <> ''`)
			}
			if len(srcMetaPreds) > 0 {
				sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_book_sources ubs
        JOIN book_metadata sbm ON sbm.book_id = ubs.source_book_id
        WHERE ubs.union_book_id = ` + bookIDExpr + `
          AND (` + strings.Join(srcMetaPreds, " OR ") + `)
      )`)
			}
		}
		if hasUnionBookSources && hasBookCandidates {
			sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_book_sources ubs
        JOIN book_cover_candidates sbcc ON sbcc.book_id = ubs.source_book_id
        WHERE ubs.union_book_id = ` + bookIDExpr + `
      )`)
		}
		if hasUnionSeriesSources && hasSeriesMeta && smCols["bgm_subject_id"] {
			sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_metadata ssm ON ssm.series_id = uss.source_series_id
        WHERE uss.union_series_id = b.series_id
          AND COALESCE(ssm.bgm_subject_id, 0) <> 0
      )`)
		}
	}

	if hasUnionLayers {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id = l.id)`)
	}
	// Tier 1 custom covers are evaluated BEFORE cover_source in internal/thumbnail/book_cover.go
	// across both the target book and all union_book_sources member layers, so non-empty
	// custom_cover_path / custom_cover_url must be excluded unconditionally.
	if hasBookMeta {
		if bmCols["custom_cover_path"] {
			sb.WriteString(`
  AND COALESCE(bm.custom_cover_path, '') = ''`)
		}
		if bmCols["custom_cover_url"] {
			sb.WriteString(`
  AND COALESCE(bm.custom_cover_url, '') = ''`)
		}
	}
	if hasUnionBookSources && hasBookMeta && (bmCols["custom_cover_path"] || bmCols["custom_cover_url"]) {
		var customPreds []string
		if bmCols["custom_cover_path"] {
			customPreds = append(customPreds, `COALESCE(sbm.custom_cover_path, '') <> ''`)
		}
		if bmCols["custom_cover_url"] {
			customPreds = append(customPreds, `COALESCE(sbm.custom_cover_url, '') <> ''`)
		}
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources ubs
    JOIN book_metadata sbm ON sbm.book_id = ubs.source_book_id
    WHERE ubs.union_book_id = ` + bookIDExpr + `
      AND (` + strings.Join(customPreds, " OR ") + `)
  )`)
	}
	if hasBookMeta && bmCols["cover_source"] {
		sb.WriteString(`
  AND (
    COALESCE(bm.cover_source, '') IN ('book', 'archive')
    OR (
      COALESCE(bm.cover_source, '') IN ('', 'auto')`)
		if bmCols["bgm_subject_id"] {
			sb.WriteString(`
      AND COALESCE(bm.bgm_subject_id, 0) = 0`)
		}
		if bmCols["bgm_cover_url"] {
			sb.WriteString(`
      AND COALESCE(bm.bgm_cover_url, '') = ''`)
		}
		if bmCols["bgm_cover_path"] {
			sb.WriteString(`
      AND COALESCE(bm.bgm_cover_path, '') = ''`)
		}
		if bmCols["ext_cover_url"] {
			sb.WriteString(`
      AND COALESCE(bm.ext_cover_url, '') = ''`)
		}
		if bmCols["ext_cover_path"] {
			sb.WriteString(`
      AND COALESCE(bm.ext_cover_path, '') = ''`)
		}
		if hasSeriesMeta && smCols["bgm_subject_id"] {
			sb.WriteString(`
      AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if hasBookCandidates {
			sb.WriteString(`
      AND NOT EXISTS (SELECT 1 FROM book_cover_candidates bcc WHERE bcc.book_id = b.id)`)
		}
		appendUnionBookTier2Exclusions()
		sb.WriteString(`
    )
  )`)
	} else {
		if hasBookMeta {
			if bmCols["bgm_subject_id"] {
				sb.WriteString(`
  AND COALESCE(bm.bgm_subject_id, 0) = 0`)
			}
			if bmCols["bgm_cover_url"] {
				sb.WriteString(`
  AND COALESCE(bm.bgm_cover_url, '') = ''`)
			}
			if bmCols["bgm_cover_path"] {
				sb.WriteString(`
  AND COALESCE(bm.bgm_cover_path, '') = ''`)
			}
			if bmCols["ext_cover_url"] {
				sb.WriteString(`
  AND COALESCE(bm.ext_cover_url, '') = ''`)
			}
			if bmCols["ext_cover_path"] {
				sb.WriteString(`
  AND COALESCE(bm.ext_cover_path, '') = ''`)
			}
		}
		if hasSeriesMeta && smCols["bgm_subject_id"] {
			sb.WriteString(`
  AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if hasBookCandidates {
			sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM book_cover_candidates bcc WHERE bcc.book_id = b.id)`)
		}
		appendUnionBookTier2Exclusions()
	}
}

func sampleRealThumbnails(
	ctx context.Context,
	db *sql.DB,
	srcDataDir, dstDataDir string,
	now time.Time,
) ([]sampledThumbnailInfo, map[string]int, error) {
	skips := make(map[string]int)
	seriesSampled, seriesEligible, err := sampleRealSeriesThumbnails(ctx, db, srcDataDir, dstDataDir, now, skips)
	if err != nil {
		return nil, skips, err
	}
	bookSampled, bookEligible, err := sampleRealBookThumbnails(ctx, db, srcDataDir, dstDataDir, now, skips)
	if err != nil {
		return nil, skips, err
	}
	out := make([]sampledThumbnailInfo, 0, len(seriesSampled)+len(bookSampled))
	out = append(out, seriesSampled...)
	out = append(out, bookSampled...)
	totalEligible := seriesEligible + bookEligible
	if totalEligible > 0 && len(out) == 0 {
		return nil, skips, fmt.Errorf(
			"zero real thumbnails copied despite %d eligible direct-thumbnail candidate(s) (skips=%v)",
			totalEligible, skips,
		)
	}
	return out, skips, nil
}

func sampleRealSeriesThumbnails(
	ctx context.Context,
	db *sql.DB,
	srcDataDir, dstDataDir string,
	now time.Time,
	skips map[string]int,
) ([]sampledThumbnailInfo, int, error) {
	cands, firstBookQuery, err := queryEligibleSeriesThumbCandidates(ctx, db)
	if err != nil || len(cands) == 0 {
		return nil, 0, err
	}

	picked := make([]sampledThumbnailInfo, 0, maxSampledThumbCount)
	seenSeries := make(map[string]struct{}, maxSampledThumbCount)
	seenFiles := make(map[string]struct{}, maxSampledThumbCount)
	eligible := 0

	for _, c := range cands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenSeries[c.seriesID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, false) {
			skips["invalid_version"]++
			continue
		}
		var firstBookID string
		if err := db.QueryRowContext(ctx, firstBookQuery, c.seriesID).Scan(&firstBookID); err != nil || firstBookID != c.sourceBookID {
			skips["stale_first_book"]++
			continue
		}
		eligible++
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		srcPath := filepath.Join(srcDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
		copiedBytes, copiedHash, skipReason, err := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
		if err != nil {
			skips[skipReason]++
			continue
		}
		seenSeries[c.seriesID] = struct{}{}
		seenFiles[base] = struct{}{}
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "series",
			InternalID:     c.seriesID,
			CID:            c.seriesCID,
			Name:           c.seriesName,
			RelPath:        seriesThumbsRelDir + "/" + base,
			Bytes:          copiedBytes,
			ExpectedSHA256: copiedHash,
			IsSentinel:     false,
		})
	}
	return picked, eligible, nil
}

func sampleRealBookThumbnails(
	ctx context.Context,
	db *sql.DB,
	srcDataDir, dstDataDir string,
	now time.Time,
	skips map[string]int,
) ([]sampledThumbnailInfo, int, error) {
	cands, err := queryEligibleBookThumbCandidates(ctx, db)
	if err != nil || len(cands) == 0 {
		return nil, 0, err
	}

	picked := make([]sampledThumbnailInfo, 0, maxSampledThumbCount)
	seenBooks := make(map[string]struct{}, maxSampledThumbCount)
	seenFiles := make(map[string]struct{}, maxSampledThumbCount)
	eligible := 0

	for _, c := range cands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenBooks[c.bookID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, false) {
			skips["invalid_version"]++
			continue
		}
		eligible++
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		srcPath := filepath.Join(srcDataDir, filepath.FromSlash(bookThumbsRelDir), base)
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), base)
		copiedBytes, copiedHash, skipReason, err := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
		if err != nil {
			skips[skipReason]++
			continue
		}
		seenBooks[c.bookID] = struct{}{}
		seenFiles[base] = struct{}{}
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "book",
			InternalID:     c.bookID,
			FileID:         c.book.fileID,
			Name:           c.book.name,
			RelPath:        bookThumbsRelDir + "/" + base,
			Bytes:          copiedBytes,
			ExpectedSHA256: copiedHash,
			IsSentinel:     false,
		})
	}
	return picked, eligible, nil
}

func findThumbInSrcDir(thumbsSrcDir, kind, base, entityID string) (srcPath string, stemMatched bool) {
	var subdirs []string
	if kind == "series" {
		subdirs = []string{
			filepath.FromSlash(seriesThumbsRelDir),
			"series",
			"thumbnails",
			"",
		}
	} else {
		subdirs = []string{
			filepath.FromSlash(bookThumbsRelDir),
			filepath.FromSlash("thumbnails/book-thumbnails"),
			filepath.FromSlash("thumbnails/books"),
			"thumbnails",
			"",
		}
	}
	// First check exact filename from DB record.
	if isSafeSingleFilename(base) {
		for _, sub := range subdirs {
			p := filepath.Join(thumbsSrcDir, sub, base)
			if linfo, err := os.Lstat(p); err == nil && linfo.Mode()&os.ModeSymlink == 0 && linfo.Mode().IsRegular() && linfo.Size() > 0 && linfo.Size() <= maxSampledThumbFileSize {
				return p, false
			}
		}
	}
	// Next check <entityID>.{png,jpg,jpeg,webp} stem matches.
	if isSafeSingleFilename(entityID) {
		for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp"} {
			name := entityID + ext
			for _, sub := range subdirs {
				p := filepath.Join(thumbsSrcDir, sub, name)
				if linfo, err := os.Lstat(p); err == nil && linfo.Mode()&os.ModeSymlink == 0 && linfo.Mode().IsRegular() && linfo.Size() > 0 && linfo.Size() <= maxSampledThumbFileSize {
					return p, true
				}
			}
		}
	}
	return "", false
}

func mediaTypeForExt(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

// sampleOrMaterializeRealThumbnails supports --thumbs-src-dir on historical backups
// that contain SQLite snapshots without bundled thumbnails/ directories:
//  1. Copies matching regular files read-only from --thumbs-src-dir (and its thumbnails/ subdirs).
//  2. If fewer than 15 real thumbnails matched (e.g. legacy long-ID filename mismatch),
//     writes valid non-placeholder opaque PNGs (recording expected_sha256) for existing
//     eligible series_thumbnails/book_thumbnails rows first, and then for additional real
//     enabled non-sentinel series/books, guaranteeing >= 15 bare /thumbnail HTTP probes
//     whenever >= 15 eligible real entities exist.
func sampleOrMaterializeRealThumbnails(
	ctx context.Context,
	db *sql.DB,
	thumbsSrcDir, dstDataDir string,
	now time.Time,
) ([]sampledThumbnailInfo, map[string]int, error) {
	skips := make(map[string]int)
	picked := make([]sampledThumbnailInfo, 0, maxSampledThumbCount*2)
	seenSeries := make(map[string]struct{}, maxSampledThumbCount)
	seenBooks := make(map[string]struct{}, maxSampledThumbCount)
	seenSeriesFiles := make(map[string]struct{}, maxSampledThumbCount)
	seenBookFiles := make(map[string]struct{}, maxSampledThumbCount)

	unionLibs, err := loadUnionLibSet(ctx, db)
	if err != nil {
		return nil, skips, err
	}

	type mediaUpdate struct {
		table     string
		idCol     string
		idVal     string
		mediaType string
		size      int64
	}
	var copiedMediaUpdates []mediaUpdate

	seriesCands, firstBookQuery, err := queryEligibleSeriesThumbCandidates(ctx, db)
	if err != nil {
		return nil, skips, err
	}
	var missingSeriesCands []seriesThumbCandidate
	seriesCopied := 0
	for _, c := range seriesCands {
		if _, dup := seenSeries[c.seriesID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, unionLibs[c.book.libraryID], now, false) {
			skips["invalid_version"]++
			continue
		}
		var firstBookID string
		if err := db.QueryRowContext(ctx, firstBookQuery, c.seriesID).Scan(&firstBookID); err != nil || firstBookID != c.sourceBookID {
			skips["stale_first_book"]++
			continue
		}
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenSeriesFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		if seriesCopied < maxSampledThumbCount {
			if srcPath, stemMatched := findThumbInSrcDir(thumbsSrcDir, "series", base, c.seriesID); srcPath != "" {
				dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
				copiedBytes, copiedHash, skipReason, cErr := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
				if cErr == nil {
					seenSeries[c.seriesID] = struct{}{}
					seenSeriesFiles[base] = struct{}{}
					seriesCopied++
					if stemMatched {
						if mt := mediaTypeForExt(srcPath); mt != "" {
							copiedMediaUpdates = append(copiedMediaUpdates, mediaUpdate{
								table: "series_thumbnails", idCol: "series_id", idVal: c.seriesID, mediaType: mt, size: copiedBytes,
							})
						}
					}
					picked = append(picked, sampledThumbnailInfo{
						Kind:           "series",
						InternalID:     c.seriesID,
						CID:            c.seriesCID,
						Name:           c.seriesName,
						RelPath:        seriesThumbsRelDir + "/" + base,
						Bytes:          copiedBytes,
						ExpectedSHA256: copiedHash,
						IsSentinel:     false,
					})
					continue
				}
				skips[skipReason]++
			}
		}
		missingSeriesCands = append(missingSeriesCands, c)
	}

	bookCands, err := queryEligibleBookThumbCandidates(ctx, db)
	if err != nil {
		return nil, skips, err
	}
	var missingBookCands []bookThumbCandidate
	bookCopied := 0
	for _, c := range bookCands {
		if _, dup := seenBooks[c.bookID]; dup {
			continue
		}
		if !isDerivedVersionValid(c.sourceVersion, c.book, unionLibs[c.book.libraryID], now, false) {
			skips["invalid_version"]++
			continue
		}
		base := strings.TrimSpace(c.thumbPath)
		if !isSafeSingleFilename(base) {
			skips["unsafe_name"]++
			continue
		}
		if _, dup := seenBookFiles[base]; dup {
			skips["duplicate_file"]++
			continue
		}
		if bookCopied < maxSampledThumbCount {
			if srcPath, stemMatched := findThumbInSrcDir(thumbsSrcDir, "book", base, c.bookID); srcPath != "" {
				dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), base)
				copiedBytes, copiedHash, skipReason, cErr := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
				if cErr == nil {
					seenBooks[c.bookID] = struct{}{}
					seenBookFiles[base] = struct{}{}
					bookCopied++
					if stemMatched {
						if mt := mediaTypeForExt(srcPath); mt != "" {
							copiedMediaUpdates = append(copiedMediaUpdates, mediaUpdate{
								table: "book_thumbnails", idCol: "book_id", idVal: c.bookID, mediaType: mt, size: copiedBytes,
							})
						}
					}
					picked = append(picked, sampledThumbnailInfo{
						Kind:           "book",
						InternalID:     c.bookID,
						FileID:         c.book.fileID,
						Name:           c.book.name,
						RelPath:        bookThumbsRelDir + "/" + base,
						Bytes:          copiedBytes,
						ExpectedSHA256: copiedHash,
						IsSentinel:     false,
					})
					continue
				}
				skips[skipReason]++
			}
		}
		missingBookCands = append(missingBookCands, c)
	}

	if len(picked) >= maxSampledThumbCount && len(copiedMediaUpdates) == 0 {
		return picked, skips, nil
	}

	// Apply any stem-matched media_type updates and materialize non-placeholder 8x8
	// opaque PNGs to sandbox thumbnails/ until >= 15 real thumbnails are available.
	nowStr := now.UTC().Format(time.RFC3339Nano)
	writeProbePNG := func(dstPath, seed string) (int64, string, error) {
		rawPNG, err := makeDeterministicProbePNG(seed)
		if err != nil {
			return 0, "", err
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return 0, "", err
		}
		if err := os.WriteFile(dstPath, rawPNG, 0o600); err != nil {
			return 0, "", err
		}
		return int64(len(rawPNG)), sha256HexBytes(rawPNG), nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, skips, err
	}
	defer func() { _ = tx.Rollback() }()

	hasSeriesThumbs, _ := tableExists(ctx, tx, "series_thumbnails")
	hasBookThumbs, _ := tableExists(ctx, tx, "book_thumbnails")
	var stCols, btCols map[string]bool
	if hasSeriesThumbs {
		stCols, _ = tableColumnSet(ctx, tx, "series_thumbnails")
	}
	if hasBookThumbs {
		btCols, _ = tableColumnSet(ctx, tx, "book_thumbnails")
	}

	for _, upd := range copiedMediaUpdates {
		cols := stCols
		if upd.table == "book_thumbnails" {
			cols = btCols
		}
		if err := updateDynamicTx(ctx, tx, upd.table, cols, []colVal{
			{"media_type", upd.mediaType},
			{"size", upd.size},
			{"updated_at", nowStr},
		}, upd.idCol+" = ?", upd.idVal); err != nil {
			return nil, skips, err
		}
	}

	// Phase 1a: Materialize missing files for existing eligible series_thumbnails rows.
	for _, c := range missingSeriesCands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		base := strings.TrimSpace(c.thumbPath)
		if _, dup := seenSeries[c.seriesID]; dup {
			continue
		}
		if _, dup := seenSeriesFiles[base]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), base)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "series:"+c.seriesID)
		if wErr != nil {
			return nil, skips, wErr
		}
		if err := updateDynamicTx(ctx, tx, "series_thumbnails", stCols, []colVal{
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"updated_at", nowStr},
		}, "series_id = ?", c.seriesID); err != nil {
			return nil, skips, err
		}
		seenSeries[c.seriesID] = struct{}{}
		seenSeriesFiles[base] = struct{}{}
		skips["materialized_series_existing"]++
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "series",
			InternalID:     c.seriesID,
			CID:            c.seriesCID,
			Name:           c.seriesName,
			RelPath:        seriesThumbsRelDir + "/" + base,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}

	// Phase 1b: Materialize missing files for existing eligible book_thumbnails rows.
	for _, c := range missingBookCands {
		if len(picked) >= maxSampledThumbCount {
			break
		}
		base := strings.TrimSpace(c.thumbPath)
		if _, dup := seenBooks[c.bookID]; dup {
			continue
		}
		if _, dup := seenBookFiles[base]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), base)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "book:"+c.bookID)
		if wErr != nil {
			return nil, skips, wErr
		}
		if err := updateDynamicTx(ctx, tx, "book_thumbnails", btCols, []colVal{
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"updated_at", nowStr},
		}, "book_id = ?", c.bookID); err != nil {
			return nil, skips, err
		}
		seenBooks[c.bookID] = struct{}{}
		seenBookFiles[base] = struct{}{}
		skips["materialized_book_existing"]++
		picked = append(picked, sampledThumbnailInfo{
			Kind:           "book",
			InternalID:     c.bookID,
			FileID:         c.book.fileID,
			Name:           c.book.name,
			RelPath:        bookThumbsRelDir + "/" + base,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}

	// Phase 2a: If still < 15, materialize series_thumbnails rows + PNGs for real
	// enabled non-sentinel series that do not yet have a series_thumbnails row.
	if len(picked) < maxSampledThumbCount && hasSeriesThumbs {
		if err := materializeMissingSeriesProbeRowsTx(ctx, tx, stCols, dstDataDir, nowStr, seenSeries, seenSeriesFiles, writeProbePNG, skips, &picked); err != nil {
			return nil, skips, err
		}
	}

	// Phase 2b: If still < 15 and book_thumbnails exists, materialize book_thumbnails
	// rows + PNGs for real enabled non-sentinel books without existing rows.
	if len(picked) < maxSampledThumbCount && hasBookThumbs {
		if err := materializeMissingBookProbeRowsTx(ctx, tx, btCols, dstDataDir, nowStr, seenBooks, seenBookFiles, writeProbePNG, skips, &picked); err != nil {
			return nil, skips, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, skips, err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	return picked, skips, nil
}

func materializeMissingSeriesProbeRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	stCols map[string]bool,
	dstDataDir, nowStr string,
	seenSeries, seenSeriesFiles map[string]struct{},
	writeProbePNG func(dstPath, seed string) (int64, string, error),
	skips map[string]int,
	picked *[]sampledThumbnailInfo,
) error {
	for _, tbl := range []string{"series", "books", "libraries"} {
		if ok, _ := tableExists(ctx, tx, tbl); !ok {
			return nil
		}
	}
	libCols, _ := tableColumnSet(ctx, tx, "libraries")
	seriesCols, _ := tableColumnSet(ctx, tx, "series")
	bookCols, _ := tableColumnSet(ctx, tx, "books")
	hasUnionLayers, _ := tableExists(ctx, tx, "union_layers")
	hasUnionSeriesSources, _ := tableExists(ctx, tx, "union_series_sources")
	hasSeriesMeta, _ := tableExists(ctx, tx, "series_metadata")
	hasSeriesCandidates, _ := tableExists(ctx, tx, "series_cover_candidates")
	hasBookMeta, _ := tableExists(ctx, tx, "book_metadata")
	hasUnionBookSources, _ := tableExists(ctx, tx, "union_book_sources")
	var smCols, bmCols map[string]bool
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, tx, "series_metadata")
	}
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, tx, "book_metadata")
	}

	cidExpr := `''`
	if seriesCols["cid"] {
		cidExpr = `COALESCE(s.cid, '')`
	}
	var sb strings.Builder
	sb.WriteString(`
SELECT s.id, ` + cidExpr + `, COALESCE(s.name, '')
FROM series s
JOIN libraries l ON l.id = s.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = s.id`)
	}
	sb.WriteString(`
WHERE (s.id < ? OR s.id >= ?)
  AND NOT EXISTS (SELECT 1 FROM series_thumbnails st WHERE st.series_id = s.id)`)
	appendSeriesDirectCoverPredicates(&sb, "s.id", "", hasUnionLayers, hasSeriesMeta, smCols, hasSeriesCandidates, hasUnionSeriesSources, hasBookMeta, bmCols, hasUnionBookSources)
	sb.WriteString(`
ORDER BY s.rowid ASC
LIMIT 200`)

	rows, err := tx.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return err
	}
	defer rows.Close()
	type seriesSeed struct {
		id, cid, name string
	}
	var candidates []seriesSeed
	for rows.Next() {
		var s seriesSeed
		if err := rows.Scan(&s.id, &s.cid, &s.name); err != nil {
			return err
		}
		candidates = append(candidates, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()

	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `file_modified_at`
	}
	orderExpr := `number_sort ASC, name COLLATE NOCASE ASC, id ASC`
	if bookCols["number_sort_override"] {
		orderExpr = `COALESCE(number_sort_override, number_sort) ASC, name COLLATE NOCASE ASC, id ASC`
	}
	firstBookSQL := `SELECT id, library_id, file_id, name, size, ` + sha1Expr + `, ` + mtimeExpr + ` FROM books WHERE series_id = ? ORDER BY ` + orderExpr + ` LIMIT 1`

	for _, s := range candidates {
		if len(*picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenSeries[s.id]; dup {
			continue
		}
		var b canaryBookRow
		if err := tx.QueryRowContext(ctx, firstBookSQL, s.id).Scan(
			&b.id, &b.libraryID, &b.fileID, &b.name, &b.size, &b.sha1, &b.fileModifiedAt,
		); err != nil {
			continue
		}
		// Skip if the first book itself has a custom cover override that would bypass series_thumbnails.
		if hasBookMeta && (bmCols["custom_cover_path"] || bmCols["custom_cover_url"]) {
			var customCnt int
			var preds []string
			if bmCols["custom_cover_path"] {
				preds = append(preds, `COALESCE(custom_cover_path, '') <> ''`)
			}
			if bmCols["custom_cover_url"] {
				preds = append(preds, `COALESCE(custom_cover_url, '') <> ''`)
			}
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM book_metadata WHERE book_id = ? AND (`+strings.Join(preds, " OR ")+`)`, b.id).Scan(&customCnt)
			if customCnt > 0 {
				continue
			}
		}
		fname := "canary_probe_s_" + sha256Hex(s.id)[:16] + ".png"
		if _, dup := seenSeriesFiles[fname]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(seriesThumbsRelDir), fname)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "series:"+s.id)
		if wErr != nil {
			return wErr
		}
		ver := canaryBookVersion(b)
		if err := insertDynamicTx(ctx, tx, "series_thumbnails", stCols, []colVal{
			{"series_id", s.id},
			{"source_book_id", b.id},
			{"source_version", ver},
			{"path", fname},
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"generation_duration_ns", 1},
			{"created_at", nowStr},
			{"updated_at", nowStr},
		}); err != nil {
			return err
		}
		seenSeries[s.id] = struct{}{}
		seenSeriesFiles[fname] = struct{}{}
		skips["materialized_series_new"]++
		*picked = append(*picked, sampledThumbnailInfo{
			Kind:           "series",
			InternalID:     s.id,
			CID:            s.cid,
			Name:           s.name,
			RelPath:        seriesThumbsRelDir + "/" + fname,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}
	return nil
}

func materializeMissingBookProbeRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	btCols map[string]bool,
	dstDataDir, nowStr string,
	seenBooks, seenBookFiles map[string]struct{},
	writeProbePNG func(dstPath, seed string) (int64, string, error),
	skips map[string]int,
	picked *[]sampledThumbnailInfo,
) error {
	for _, tbl := range []string{"books", "libraries"} {
		if ok, _ := tableExists(ctx, tx, tbl); !ok {
			return nil
		}
	}
	libCols, _ := tableColumnSet(ctx, tx, "libraries")
	bookCols, _ := tableColumnSet(ctx, tx, "books")
	hasUnionLayers, _ := tableExists(ctx, tx, "union_layers")
	hasUnionBookSources, _ := tableExists(ctx, tx, "union_book_sources")
	hasUnionSeriesSources, _ := tableExists(ctx, tx, "union_series_sources")
	hasBookMeta, _ := tableExists(ctx, tx, "book_metadata")
	hasSeriesMeta, _ := tableExists(ctx, tx, "series_metadata")
	hasBookCandidates, _ := tableExists(ctx, tx, "book_cover_candidates")
	var bmCols, smCols map[string]bool
	if hasBookMeta {
		bmCols, _ = tableColumnSet(ctx, tx, "book_metadata")
	}
	if hasSeriesMeta {
		smCols, _ = tableColumnSet(ctx, tx, "series_metadata")
	}

	sha1Expr := `''`
	if bookCols["sha1"] {
		sha1Expr = `COALESCE(b.sha1, '')`
	}
	mtimeExpr := `NULL`
	if bookCols["file_modified_at"] {
		mtimeExpr = `b.file_modified_at`
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT b.id, b.library_id, b.file_id, b.name, b.size, ` + sha1Expr + `, ` + mtimeExpr + `
FROM books b
JOIN libraries l ON l.id = b.library_id`)
	if libCols["enabled"] {
		sb.WriteString(` AND l.enabled = 1`)
	}
	if hasBookMeta {
		sb.WriteString(`
LEFT JOIN book_metadata bm ON bm.book_id = b.id`)
	}
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id`)
	}
	sb.WriteString(`
WHERE (b.id < ? OR b.id >= ?)
  AND NOT EXISTS (SELECT 1 FROM book_thumbnails bt WHERE bt.book_id = b.id)`)
	appendBookDirectCoverPredicates(&sb, "b.id", hasUnionLayers, hasBookMeta, bmCols, hasSeriesMeta, smCols, hasBookCandidates, hasUnionBookSources, hasUnionSeriesSources)
	sb.WriteString(`
ORDER BY b.rowid ASC
LIMIT 200`)

	rows, err := tx.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return err
	}
	defer rows.Close()
	var candidates []canaryBookRow
	for rows.Next() {
		var b canaryBookRow
		if err := rows.Scan(&b.id, &b.libraryID, &b.fileID, &b.name, &b.size, &b.sha1, &b.fileModifiedAt); err != nil {
			return err
		}
		candidates = append(candidates, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()

	for _, b := range candidates {
		if len(*picked) >= maxSampledThumbCount {
			break
		}
		if _, dup := seenBooks[b.id]; dup {
			continue
		}
		fname := "canary_probe_b_" + sha256Hex(b.id)[:16] + ".png"
		if _, dup := seenBookFiles[fname]; dup {
			continue
		}
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(bookThumbsRelDir), fname)
		nBytes, hashHex, wErr := writeProbePNG(dstPath, "book:"+b.id)
		if wErr != nil {
			return wErr
		}
		ver := canaryBookVersion(b)
		if err := insertDynamicTx(ctx, tx, "book_thumbnails", btCols, []colVal{
			{"book_id", b.id},
			{"source_version", ver},
			{"path", fname},
			{"media_type", "image/png"},
			{"width", 8},
			{"height", 8},
			{"size", nBytes},
			{"generation_duration_ns", 1},
			{"created_at", nowStr},
			{"updated_at", nowStr},
		}); err != nil {
			return err
		}
		seenBooks[b.id] = struct{}{}
		seenBookFiles[fname] = struct{}{}
		skips["materialized_book_new"]++
		*picked = append(*picked, sampledThumbnailInfo{
			Kind:           "book",
			InternalID:     b.id,
			FileID:         b.fileID,
			Name:           b.name,
			RelPath:        bookThumbsRelDir + "/" + fname,
			Bytes:          nBytes,
			ExpectedSHA256: hashHex,
			IsSentinel:     false,
		})
	}
	return nil
}

func isSafeSingleFilename(base string) bool {
	if base == "" || base == "." || base == ".." {
		return false
	}
	return !strings.ContainsAny(base, `/\`) && filepath.Base(base) == base
}

func copyRegularFileBounded(srcPath, dstPath string, maxBytes int64) (int64, string, string, error) {
	linfo, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, "", "missing_file", err
		}
		return 0, "", "copy_error", err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return 0, "", "symlink", fmt.Errorf("symlink not allowed: %s", srcPath)
	}
	if !linfo.Mode().IsRegular() {
		return 0, "", "copy_error", fmt.Errorf("not a regular file: %s", srcPath)
	}
	if linfo.Size() <= 0 || linfo.Size() > maxBytes {
		return 0, "", "invalid_size", fmt.Errorf("file size %d out of bounds (1..%d): %s", linfo.Size(), maxBytes, srcPath)
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return 0, "", "copy_error", err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, "", "copy_error", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".canary-thumb-*")
	if err != nil {
		return 0, "", "copy_error", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return 0, "", "copy_error", err
	}
	hasher := sha256.New()
	n, err := io.Copy(tmp, io.TeeReader(io.LimitReader(in, maxBytes+1), hasher))
	if err != nil {
		_ = tmp.Close()
		return 0, "", "copy_error", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "", "copy_error", err
	}
	if n <= 0 || n > maxBytes {
		return 0, "", "invalid_size", fmt.Errorf("copied %d bytes out of bounds: %s", n, srcPath)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return 0, "", "copy_error", err
	}
	return n, hex.EncodeToString(hasher.Sum(nil)), "", nil
}

// snapshotConservationBaseline is the adaptive entry point for snapshotting all
// 9 conservation dimensions over legacy and modern schemas via sqlite_master and
// PRAGMA table_info.
func snapshotConservationBaseline(
	ctx context.Context,
	db *sql.DB,
	now time.Time,
	strictExact bool,
) (conservationBaseline, error) {
	return computeConservationBaseline(ctx, db, now, strictExact)
}

// computeConservationBaseline snapshots all 9 conservation dimensions strictly
// over non-sentinel real rows (excluding canary_fossil_* so sentinel union
// rebuilds can never mask lost real rows), using idx_zip_indexes_summary for
// zip_indexes and idx_books_epub_state_nonempty when present.
func computeConservationBaseline(
	ctx context.Context,
	db *sql.DB,
	now time.Time,
	strictExact bool,
) (conservationBaseline, error) {
	var b conservationBaseline
	hasBooks, err := tableExists(ctx, db, "books")
	if err != nil {
		return b, err
	}
	if !hasBooks {
		return b, nil
	}
	bookCols, err := tableColumnSet(ctx, db, "books")
	if err != nil {
		return b, err
	}
	unionLibs, err := loadUnionLibSet(ctx, db)
	if err != nil {
		return b, err
	}

	bLibExpr := `b.library_id`
	if !bookCols["library_id"] {
		bLibExpr = `''`
	}
	bSha1Expr := `COALESCE(b.sha1, '')`
	if !bookCols["sha1"] {
		bSha1Expr = `''`
	}
	bMtimeExpr := `b.file_modified_at`
	if !bookCols["file_modified_at"] {
		bMtimeExpr = `NULL`
	}
	bookColsSQL := bLibExpr + `, b.file_id, b.name, b.size, ` + bSha1Expr + `, ` + bMtimeExpr

	// 1. booksTotal (non-sentinel real books only)
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM books WHERE (id < ? OR id >= ?)`,
		canaryFossilPrefix, canaryFossilPrefixUpper,
	).Scan(&b.BooksTotal); err != nil {
		return b, fmt.Errorf("count books: %w", err)
	}

	// 2. seriesTotal (non-sentinel real series only)
	if ok, _ := tableExists(ctx, db, "series"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM series WHERE (id < ? OR id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.SeriesTotal); err != nil {
			return b, fmt.Errorf("count series: %w", err)
		}
	}

	countValidDerived := func(query string, args ...any) (int64, error) {
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		var count int64
		for rows.Next() {
			var storedVer string
			var book canaryBookRow
			if err := rows.Scan(
				&storedVer,
				&book.libraryID, &book.fileID, &book.name, &book.size, &book.sha1, &book.fileModifiedAt,
			); err != nil {
				return 0, err
			}
			if isDerivedVersionValid(storedVer, book, unionLibs[book.libraryID], now, strictExact) {
				count++
			}
		}
		return count, rows.Err()
	}

	// 3. validSeriesThumbnails (non-sentinel real series only)
	if ok, _ := tableExists(ctx, db, "series_thumbnails"); ok {
		n, err := countValidDerived(`
SELECT st.source_version, `+bookColsSQL+`
FROM series_thumbnails st
JOIN books b ON b.id = st.source_book_id
WHERE (st.series_id < ? OR st.series_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid series_thumbnails: %w", err)
		}
		b.ValidSeriesThumbnails = n
	}

	// 4. validBookThumbnails (non-sentinel real books only)
	if ok, _ := tableExists(ctx, db, "book_thumbnails"); ok {
		n, err := countValidDerived(`
SELECT bt.source_version, `+bookColsSQL+`
FROM book_thumbnails bt
JOIN books b ON b.id = bt.book_id
WHERE (bt.book_id < ? OR bt.book_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid book_thumbnails: %w", err)
		}
		b.ValidBookThumbnails = n
	}

	// 5. validZipIndexes (non-sentinel real books only; uses idx_zip_indexes_summary).
	if ok, _ := tableExists(ctx, db, "zip_indexes"); ok {
		zipQuery := `
SELECT z.version, ` + bookColsSQL + `
FROM zip_indexes z
JOIN books b ON b.id = z.book_id
WHERE (z.book_id < ? OR z.book_id >= ?)`
		if hasIdx, _ := indexExists(ctx, db, "idx_zip_indexes_summary"); hasIdx {
			zipQuery = `
SELECT z.version, ` + bookColsSQL + `
FROM zip_indexes z INDEXED BY idx_zip_indexes_summary
JOIN books b ON b.id = z.book_id
WHERE (z.book_id < ? OR z.book_id >= ?)`
		}
		n, err := countValidDerived(zipQuery, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid zip_indexes: %w", err)
		}
		b.ValidZipIndexes = n
	}

	// 6. validComicInfoVersions (non-sentinel real books only)
	if ok, _ := tableExists(ctx, db, "book_metadata"); ok {
		if hasCI, _ := columnExists(ctx, db, "book_metadata", "comicinfo_version"); hasCI {
			n, err := countValidDerived(`
SELECT bm.comicinfo_version, `+bookColsSQL+`
FROM book_metadata bm
JOIN books b ON b.id = bm.book_id
WHERE bm.comicinfo_version <> ''
  AND (bm.book_id < ? OR bm.book_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper)
			if err != nil {
				return b, fmt.Errorf("count valid comicinfo_version: %w", err)
			}
			b.ValidComicInfoVersions = n
		}
	}

	// 7. validEPUBLayoutVersions (non-sentinel real books only)
	if bookCols["epub_layout_version"] {
		epubQuery := `
SELECT b.epub_layout_version, ` + bookColsSQL + `
FROM books b
WHERE b.epub_layout_version <> ''
  AND (b.id < ? OR b.id >= ?)`
		if hasIdx, _ := indexExists(ctx, db, "idx_books_epub_state_nonempty"); hasIdx {
			epubQuery = `
SELECT b.epub_layout_version, ` + bookColsSQL + `
FROM books b INDEXED BY idx_books_epub_state_nonempty
WHERE (b.epub_layout <> '' OR b.epub_layout_version <> '' OR b.reading_dir_hint <> '')
  AND b.epub_layout_version <> ''
  AND (b.id < ? OR b.id >= ?)`
		}
		n, err := countValidDerived(epubQuery, canaryFossilPrefix, canaryFossilPrefixUpper)
		if err != nil {
			return b, fmt.Errorf("count valid epub_layout_version: %w", err)
		}
		b.ValidEPUBLayoutVersions = n
	}

	// 8. readProgressTotal & readProgressCompleted (non-sentinel real rows only)
	if ok, _ := tableExists(ctx, db, "book_read_progress"); ok {
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(CASE WHEN completed <> 0 THEN 1 ELSE 0 END), 0)
FROM book_read_progress
WHERE (book_id < ? OR book_id >= ?)`, canaryFossilPrefix, canaryFossilPrefixUpper).Scan(&b.ReadProgressTotal, &b.ReadProgressCompleted); err != nil {
			return b, fmt.Errorf("count book_read_progress: %w", err)
		}
	}

	// 9. collections, readlists, Kobo entitlements & series_tags (non-sentinel real rows only)
	if ok, _ := tableExists(ctx, db, "collections"); ok {
		var n int64
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM collections WHERE (id < ? OR id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&n); err != nil {
			return b, fmt.Errorf("count collections: %w", err)
		}
		b.CollectionsTotal = &n
	}
	if ok, _ := tableExists(ctx, db, "collection_series"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM collection_series WHERE (collection_id < ? OR collection_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.CollectionSeriesTotal); err != nil {
			return b, fmt.Errorf("count collection_series: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, db, "readlists"); ok {
		var n int64
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM readlists WHERE (id < ? OR id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&n); err != nil {
			return b, fmt.Errorf("count readlists: %w", err)
		}
		b.ReadlistsTotal = &n
	}
	if ok, _ := tableExists(ctx, db, "readlist_books"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM readlist_books WHERE (readlist_id < ? OR readlist_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.ReadlistBooksTotal); err != nil {
			return b, fmt.Errorf("count readlist_books: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, db, "series_tags"); ok {
		var n int64
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM series_tags WHERE (series_id < ? OR series_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&n); err != nil {
			return b, fmt.Errorf("count series_tags: %w", err)
		}
		b.SeriesTagsTotal = &n
	}
	if ok, _ := tableExists(ctx, db, "kobo_device_entitlements"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM kobo_device_entitlements WHERE is_removed = 0 AND (device_id < ? OR device_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.KoboActiveEntitlementsTotal); err != nil {
			return b, fmt.Errorf("count kobo_device_entitlements: %w", err)
		}
	}

	return b, nil
}

func thumbnailEndpoint(kind, publicID string) string {
	switch kind {
	case "series":
		return "/api/v1/series/" + publicID + "/thumbnail"
	case "book":
		return "/api/v1/books/" + publicID + "/thumbnail"
	default:
		return ""
	}
}

// resolveEntityForAudit resolves a pre-upgrade internal ID to its post-upgrade
// (internalID, publicID) pair, supporting:
//  1. Direct PK match (id = ? -> publicID = COALESCE(NULLIF(short_id, ”), id))
//  2. short_id match (if caller passed an already-canonical TSID)
//  3. Optional id_aliases lookup (if a cross-generation migration rewrote PKs)
//  4. Natural-key lookup fallback (books.file_id, series.cid, libraries.root_cid, or name)
func resolveEntityForAudit(
	ctx context.Context,
	db *sql.DB,
	table, rawID, naturalCol, naturalVal string,
) (resolvedID, publicID string, ok bool) {
	hasShortID, _ := columnExists(ctx, db, table, "short_id")
	pubExpr := `id`
	if hasShortID {
		pubExpr = `COALESCE(NULLIF(short_id, ''), id)`
	}

	// 1. Direct primary key lookup.
	if err := db.QueryRowContext(ctx, `SELECT id, `+pubExpr+` FROM `+table+` WHERE id = ?`, rawID).Scan(&resolvedID, &publicID); err == nil {
		return resolvedID, publicID, true
	}

	// 2. short_id lookup (if rawID is already a TSID).
	if hasShortID {
		if norm, isTSID := id.NormalizeIncomingTSID(rawID); isTSID {
			if err := db.QueryRowContext(ctx, `SELECT id, `+pubExpr+` FROM `+table+` WHERE short_id = ? AND short_id <> ''`, norm).Scan(&resolvedID, &publicID); err == nil {
				return resolvedID, publicID, true
			}
		}
	}

	// 3. Optional id_aliases table lookup.
	if hasAliases, _ := tableExists(ctx, db, "id_aliases"); hasAliases {
		if aliasCols, cErr := tableColumnSet(ctx, db, "id_aliases"); cErr == nil {
			for _, pair := range [][2]string{
				{"old_id", "new_id"},
				{"legacy_id", "new_id"},
				{"legacy_id", "current_id"},
				{"source_id", "target_id"},
			} {
				if aliasCols[pair[0]] && aliasCols[pair[1]] {
					var mapped string
					if err := db.QueryRowContext(ctx,
						`SELECT `+pair[1]+` FROM id_aliases WHERE `+pair[0]+` = ? LIMIT 1`, rawID,
					).Scan(&mapped); err == nil && mapped != "" {
						if err := db.QueryRowContext(ctx, `SELECT id, `+pubExpr+` FROM `+table+` WHERE id = ?`, mapped).Scan(&resolvedID, &publicID); err == nil {
							return resolvedID, publicID, true
						}
					}
					break
				}
			}
		}
	}

	// 4. Natural-key lookup fallback.
	if naturalCol != "" && naturalVal != "" {
		if hasCol, _ := columnExists(ctx, db, table, naturalCol); hasCol {
			if err := db.QueryRowContext(ctx,
				`SELECT id, `+pubExpr+` FROM `+table+` WHERE `+naturalCol+` = ? LIMIT 1`, naturalVal,
			).Scan(&resolvedID, &publicID); err == nil {
				return resolvedID, publicID, true
			}
		}
	}

	return "", "", false
}

func resolveSampledThumbnailList(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	items []sampledThumbnailInfo,
	expectUpgraded bool,
) ([]resolvedSampledThumbnail, []string) {
	resolved := make([]resolvedSampledThumbnail, 0, len(items))
	failures := make([]string, 0)

	for _, item := range items {
		diskPath := filepath.Join(dataDir, filepath.FromSlash(item.RelPath))
		info, statErr := statRegularFile(diskPath)
		if statErr != nil || info.Size() <= 0 {
			failures = append(failures,
				fmt.Sprintf("sampled_thumbnail_missing_on_disk:%s:%s:%s", item.Kind, item.InternalID, item.RelPath))
			continue
		}
		diskHash, hashErr := sha256File(diskPath)
		if hashErr != nil {
			failures = append(failures,
				fmt.Sprintf("sampled_thumbnail_hash_error:%s:%s:%v", item.Kind, item.InternalID, hashErr))
			continue
		}
		if item.ExpectedSHA256 != "" && diskHash != item.ExpectedSHA256 {
			failures = append(failures,
				fmt.Sprintf("sampled_thumbnail_sha256_mismatch:%s:%s:got=%s,want=%s", item.Kind, item.InternalID, diskHash, item.ExpectedSHA256))
			continue
		}

		var table, natCol, natVal string
		switch item.Kind {
		case "series":
			table = "series"
			if item.CID != "" {
				natCol, natVal = "cid", item.CID
			} else if item.Name != "" {
				natCol, natVal = "name", item.Name
			}
		case "book":
			table = "books"
			if item.FileID != "" {
				natCol, natVal = "file_id", item.FileID
			} else if item.Name != "" {
				natCol, natVal = "name", item.Name
			}
		default:
			failures = append(failures, fmt.Sprintf("sampled_thumbnail_unknown_kind:%q:%s", item.Kind, item.InternalID))
			continue
		}

		resolvedID, publicID, ok := resolveEntityForAudit(ctx, mainDB, table, item.InternalID, natCol, natVal)
		if !ok {
			failures = append(failures, fmt.Sprintf("sampled_thumbnail_entity_missing:%s:%s", item.Kind, item.InternalID))
			continue
		}
		if expectUpgraded && !id.IsCanonicalTSID(publicID) {
			failures = append(failures, fmt.Sprintf("sampled_thumbnail_short_id_invalid:%s:%s:got=%q", item.Kind, resolvedID, publicID))
		}
		minBytes := item.Bytes
		if minBytes <= 0 {
			minBytes = info.Size()
		}
		resolved = append(resolved, resolvedSampledThumbnail{
			Kind:             item.Kind,
			InternalID:       resolvedID,
			PublicID:         publicID,
			Endpoint:         thumbnailEndpoint(item.Kind, publicID),
			RelPath:          item.RelPath,
			ExpectedMinBytes: minBytes,
			ExpectedSHA256:   diskHash,
			IsSentinel:       item.IsSentinel,
		})
	}
	return resolved, failures
}

func discoverUpgradedThumbnailProbes(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	expectUpgraded bool,
) ([]resolvedSampledThumbnail, []string) {
	now := time.Now().UTC()
	var items []sampledThumbnailInfo

	if seriesCands, firstBookQuery, err := queryEligibleSeriesThumbCandidates(ctx, mainDB); err == nil {
		count := 0
		for _, c := range seriesCands {
			if count >= maxSampledThumbCount {
				break
			}
			if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, expectUpgraded) {
				continue
			}
			var firstBookID string
			if qErr := mainDB.QueryRowContext(ctx, firstBookQuery, c.seriesID).Scan(&firstBookID); qErr != nil || firstBookID != c.sourceBookID {
				continue
			}
			base := strings.TrimSpace(c.thumbPath)
			if !isSafeSingleFilename(base) {
				continue
			}
			diskPath := filepath.Join(dataDir, filepath.FromSlash(seriesThumbsRelDir), base)
			info, sErr := statRegularFile(diskPath)
			if sErr != nil || info.Size() <= 0 {
				continue
			}
			items = append(items, sampledThumbnailInfo{
				Kind:       "series",
				InternalID: c.seriesID,
				CID:        c.seriesCID,
				Name:       c.seriesName,
				RelPath:    seriesThumbsRelDir + "/" + base,
				Bytes:      info.Size(),
				IsSentinel: false,
			})
			count++
		}
	}

	if bookCands, err := queryEligibleBookThumbCandidates(ctx, mainDB); err == nil {
		count := 0
		for _, c := range bookCands {
			if count >= maxSampledThumbCount {
				break
			}
			if !isDerivedVersionValid(c.sourceVersion, c.book, false, now, expectUpgraded) {
				continue
			}
			base := strings.TrimSpace(c.thumbPath)
			if !isSafeSingleFilename(base) {
				continue
			}
			diskPath := filepath.Join(dataDir, filepath.FromSlash(bookThumbsRelDir), base)
			info, sErr := statRegularFile(diskPath)
			if sErr != nil || info.Size() <= 0 {
				continue
			}
			items = append(items, sampledThumbnailInfo{
				Kind:       "book",
				InternalID: c.bookID,
				FileID:     c.book.fileID,
				Name:       c.book.name,
				RelPath:    bookThumbsRelDir + "/" + base,
				Bytes:      info.Size(),
				IsSentinel: false,
			})
			count++
		}
	}

	return resolveSampledThumbnailList(ctx, dataDir, mainDB, items, expectUpgraded)
}

func runConservationAudit(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	prepareReportPath string,
	expectUpgraded bool,
) (*conservationAuditReport, error) {
	prepRep, err := loadPrepareReport(prepareReportPath)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	post, err := snapshotConservationBaseline(ctx, mainDB, now, expectUpgraded)
	if err != nil {
		return nil, err
	}

	audit := &conservationAuditReport{
		Pre:                       prepRep.ConservationBaseline,
		Post:                      post,
		ResolvedSampledThumbnails: make([]resolvedSampledThumbnail, 0, len(prepRep.SampledThumbnails)),
		Failures:                  make([]string, 0),
	}

	checkExact := func(metric string, preVal, postVal int64) {
		if postVal < preVal {
			audit.Failures = append(audit.Failures, fmt.Sprintf("%s: post=%d < pre=%d", metric, postVal, preVal))
		} else if postVal != preVal {
			audit.Failures = append(audit.Failures, fmt.Sprintf("%s: post=%d != pre=%d", metric, postVal, preVal))
		}
	}
	checkAtLeast := func(metric string, preVal, postVal int64) {
		if postVal < preVal {
			audit.Failures = append(audit.Failures, fmt.Sprintf("%s: post=%d < pre=%d", metric, postVal, preVal))
		}
	}

	checkExact("booksTotal", audit.Pre.BooksTotal, audit.Post.BooksTotal)
	checkExact("seriesTotal", audit.Pre.SeriesTotal, audit.Post.SeriesTotal)
	checkAtLeast("validSeriesThumbnails", audit.Pre.ValidSeriesThumbnails, audit.Post.ValidSeriesThumbnails)
	checkAtLeast("validBookThumbnails", audit.Pre.ValidBookThumbnails, audit.Post.ValidBookThumbnails)
	checkAtLeast("validZipIndexes", audit.Pre.ValidZipIndexes, audit.Post.ValidZipIndexes)
	checkAtLeast("validComicInfoVersions", audit.Pre.ValidComicInfoVersions, audit.Post.ValidComicInfoVersions)
	checkAtLeast("validEPUBLayoutVersions", audit.Pre.ValidEPUBLayoutVersions, audit.Post.ValidEPUBLayoutVersions)
	checkExact("readProgressTotal", audit.Pre.ReadProgressTotal, audit.Post.ReadProgressTotal)
	checkExact("readProgressCompleted", audit.Pre.ReadProgressCompleted, audit.Post.ReadProgressCompleted)
	checkExact("collectionSeriesTotal", audit.Pre.CollectionSeriesTotal, audit.Post.CollectionSeriesTotal)
	checkExact("readlistBooksTotal", audit.Pre.ReadlistBooksTotal, audit.Post.ReadlistBooksTotal)
	checkExact("koboActiveEntitlementsTotal", audit.Pre.KoboActiveEntitlementsTotal, audit.Post.KoboActiveEntitlementsTotal)
	if audit.Pre.CollectionsTotal != nil && audit.Post.CollectionsTotal != nil {
		checkExact("collectionsTotal", *audit.Pre.CollectionsTotal, *audit.Post.CollectionsTotal)
	}
	if audit.Pre.ReadlistsTotal != nil && audit.Post.ReadlistsTotal != nil {
		checkExact("readlistsTotal", *audit.Pre.ReadlistsTotal, *audit.Post.ReadlistsTotal)
	}
	if audit.Pre.SeriesTagsTotal != nil && audit.Post.SeriesTagsTotal != nil {
		checkExact("seriesTagsTotal", *audit.Pre.SeriesTagsTotal, *audit.Post.SeriesTagsTotal)
	}

	if prepRep.SentinelsInjected && expectUpgraded {
		adminID := prepRep.AdminUserID
		if adminID == "" {
			adminID = database.PrimaryAdminUserID
		}
		caps := fullSentinelCaps()
		if prepRep.SentinelCapabilities != nil {
			caps = *prepRep.SentinelCapabilities
		}
		sentinelFailures := verifyLivingFossilSentinels(ctx, mainDB, adminID, caps)
		if len(sentinelFailures) == 0 {
			audit.SentinelsVerified = true
		} else {
			audit.Failures = append(audit.Failures, sentinelFailures...)
		}
	}

	// Verify all sentinel & sampled thumbnail files still exist on disk and resolve publicId + endpoint.
	resolvedThumbs, thumbFailures := resolveSampledThumbnailList(ctx, dataDir, mainDB, prepRep.SampledThumbnails, expectUpgraded)
	audit.ResolvedSampledThumbnails = resolvedThumbs
	audit.Failures = append(audit.Failures, thumbFailures...)

	audit.Passed = len(audit.Failures) == 0
	return audit, nil
}

func verifyLivingFossilSentinels(ctx context.Context, db *sql.DB, adminUserID string, caps sentinelInjectedCaps) []string {
	var failures []string
	fail := func(format string, args ...any) {
		failures = append(failures, fmt.Sprintf(format, args...))
	}

	resolveSentinel := func(table, legacyID, natCol, natVal string) (string, string, bool) {
		return resolveEntityForAudit(ctx, db, table, legacyID, natCol, natVal)
	}

	// 1. All injected sentinel entities must exist and have canonical 13-char uppercase TSID public IDs.
	type shortIDCheck struct {
		table, id, natCol, natVal string
		enabled                   bool
	}
	shortIDChecks := []shortIDCheck{
		{"libraries", canaryFossilLocalLibID, "root_cid", "local:canary_fossil_root", true},
		{"libraries", canaryFossilUnionLibID, "root_cid", "union:canary_fossil_union", caps.Union},
		{"series", canaryFossilSeriesS1ID, "cid", "canary_fossil_cid_s1", true},
		{"series", canaryFossilSeriesUnionID, "cid", "canary_fossil_cid_union", caps.Union},
		{"books", canaryFossilBookS1ID, "file_id", canaryFossilS1FileID, true},
		{"books", canaryFossilBookS2ID, "file_id", canaryFossilS2FileID, true},
		{"books", canaryFossilBookS3ID, "file_id", canaryFossilS3FileID, true},
		{"books", canaryFossilBookS4ID, "file_id", canaryFossilS4FileID, caps.Union},
		{"books", canaryFossilBookS4S2ID, "file_id", canaryFossilS4S2FileID, caps.Union},
		{"books", canaryFossilBookS4S3ID, "file_id", canaryFossilS4S3FileID, caps.Union},
		{"collections", canaryFossilColS5ID, "name", "Canary Fossil Collection", caps.Collections},
		{"readlists", canaryFossilRLS5ID, "name", "Canary Fossil ReadList", caps.Readlists},
	}
	resolvedIDs := make(map[string]string, len(shortIDChecks))
	for _, chk := range shortIDChecks {
		if !chk.enabled {
			continue
		}
		resID, pubID, ok := resolveSentinel(chk.table, chk.id, chk.natCol, chk.natVal)
		if !ok {
			fail("sentinel_missing:%s:%s", chk.table, chk.id)
			continue
		}
		resolvedIDs[chk.id] = resID
		if !id.IsCanonicalTSID(pubID) {
			fail("sentinel_short_id_invalid:%s:%s:got=%q", chk.table, chk.id, pubID)
		}
	}

	idFor := func(legacyID string) string {
		if r := resolvedIDs[legacyID]; r != "" {
			return r
		}
		return legacyID
	}

	loadBook := func(legacyBookID string) (canaryBookRow, bool) {
		bookID := idFor(legacyBookID)
		var b canaryBookRow
		err := db.QueryRowContext(ctx, `
SELECT id, COALESCE(short_id, ''), library_id, file_id, name, size, sha1, file_modified_at
FROM books WHERE id = ?`, bookID).Scan(
			&b.id, &b.shortID, &b.libraryID, &b.fileID, &b.name, &b.size, &b.sha1, &b.fileModifiedAt,
		)
		if err != nil {
			fail("sentinel_book_missing:%s:%v", legacyBookID, err)
			return b, false
		}
		return b, true
	}

	hasZipIdxSummary, _ := indexExists(ctx, db, "idx_zip_indexes_summary")
	queryZipVer := func(bookID string) (string, error) {
		q := `SELECT version FROM zip_indexes WHERE book_id = ?`
		if hasZipIdxSummary {
			q = `SELECT version FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id = ?`
		}
		var ver string
		err := db.QueryRowContext(ctx, q, bookID).Scan(&ver)
		return ver, err
	}

	// 2. S1: nanosecond truncation + all injected derived tables strictly aligned.
	if s1, ok := loadBook(canaryFossilBookS1ID); ok {
		if !s1.fileModifiedAt.Valid || s1.fileModifiedAt.String != canaryFossilS1AlignedMtime {
			fail("sentinel_s1_mtime_mismatch:got=%q,want=%q", s1.fileModifiedAt.String, canaryFossilS1AlignedMtime)
		}
		wantVer := canaryBookVersion(s1)

		if caps.SeriesThumbnails {
			var stVer string
			if err := db.QueryRowContext(ctx, `SELECT source_version FROM series_thumbnails WHERE series_id = ?`, idFor(canaryFossilSeriesS1ID)).Scan(&stVer); err != nil || stVer != wantVer {
				fail("sentinel_s1_series_thumbnail_mismatch:got=%q,want=%q,err=%v", stVer, wantVer, err)
			}
		}
		if caps.BookThumbnails {
			var btVer string
			if err := db.QueryRowContext(ctx, `SELECT source_version FROM book_thumbnails WHERE book_id = ?`, s1.id).Scan(&btVer); err != nil || btVer != wantVer {
				fail("sentinel_s1_book_thumbnail_mismatch:got=%q,want=%q,err=%v", btVer, wantVer, err)
			}
		}
		if caps.ZipIndexes {
			if zVer, err := queryZipVer(s1.id); err != nil || zVer != wantVer {
				fail("sentinel_s1_zip_index_mismatch:got=%q,want=%q,err=%v", zVer, wantVer, err)
			}
		}
		if caps.BookMetadataComicInfo {
			var ciVer string
			if err := db.QueryRowContext(ctx, `SELECT comicinfo_version FROM book_metadata WHERE book_id = ?`, s1.id).Scan(&ciVer); err != nil || ciVer != wantVer {
				fail("sentinel_s1_comicinfo_version_mismatch:got=%q,want=%q,err=%v", ciVer, wantVer, err)
			}
		}
		if caps.EPUBLayoutVersion {
			var epubVer string
			if err := db.QueryRowContext(ctx, `SELECT epub_layout_version FROM books WHERE id = ?`, s1.id).Scan(&epubVer); err != nil || epubVer != wantVer {
				fail("sentinel_s1_epub_layout_version_mismatch:got=%q,want=%q,err=%v", epubVer, wantVer, err)
			}
		}
	}

	// 3. S2: Windows drive-letter colon path preserved + nanosecond derived tables aligned.
	if s2, ok := loadBook(canaryFossilBookS2ID); ok {
		if s2.fileID != canaryFossilS2FileID {
			fail("sentinel_s2_file_id_corrupted:got=%q,want=%q", s2.fileID, canaryFossilS2FileID)
		}
		if !s2.fileModifiedAt.Valid || s2.fileModifiedAt.String != canaryFossilS2AlignedMtime {
			fail("sentinel_s2_mtime_mismatch:got=%q,want=%q", s2.fileModifiedAt.String, canaryFossilS2AlignedMtime)
		}
		wantVer := canaryBookVersion(s2)
		if caps.BookThumbnails {
			var btVer string
			if err := db.QueryRowContext(ctx, `SELECT source_version FROM book_thumbnails WHERE book_id = ?`, s2.id).Scan(&btVer); err != nil || btVer != wantVer {
				fail("sentinel_s2_book_thumbnail_mismatch:got=%q,want=%q,err=%v", btVer, wantVer, err)
			}
		}
		if caps.ZipIndexes {
			if zVer, err := queryZipVer(s2.id); err != nil || zVer != wantVer {
				fail("sentinel_s2_zip_index_mismatch:got=%q,want=%q,err=%v", zVer, wantVer, err)
			}
		}
	}

	// 4. S3: Epoch 1970-01-01T00:00:00Z cleaned to NULL/empty + derived tables aligned.
	if s3, ok := loadBook(canaryFossilBookS3ID); ok {
		if s3.fileModifiedAt.Valid && s3.fileModifiedAt.String != "" {
			fail("sentinel_s3_epoch_not_cleaned:got=%q", s3.fileModifiedAt.String)
		}
		wantVer := canaryBookVersion(s3)
		if caps.BookThumbnails {
			var btVer string
			if err := db.QueryRowContext(ctx, `SELECT source_version FROM book_thumbnails WHERE book_id = ?`, s3.id).Scan(&btVer); err != nil || btVer != wantVer {
				fail("sentinel_s3_book_thumbnail_mismatch:got=%q,want=%q,err=%v", btVer, wantVer, err)
			}
		}
		if caps.ZipIndexes {
			if zVer, err := queryZipVer(s3.id); err != nil || zVer != wantVer {
				fail("sentinel_s3_zip_index_mismatch:got=%q,want=%q,err=%v", zVer, wantVer, err)
			}
		}
	}

	// 5. S4: All 3 union virtual books inherited physical mtimes & resurrected aligned zip_indexes.
	if caps.Union {
		for _, s4Spec := range []struct {
			label         string
			bookID        string
			wantMtime     string
			expectCleaned bool
		}{
			{"s4", canaryFossilBookS4ID, canaryFossilS1AlignedMtime, false},
			{"s4_s2", canaryFossilBookS4S2ID, canaryFossilS2AlignedMtime, false},
			{"s4_s3", canaryFossilBookS4S3ID, "", true},
		} {
			if ub, ok := loadBook(s4Spec.bookID); ok {
				if s4Spec.expectCleaned {
					if ub.fileModifiedAt.Valid && ub.fileModifiedAt.String != "" {
						fail("sentinel_%s_union_mtime_not_cleaned:got=%q", s4Spec.label, ub.fileModifiedAt.String)
					}
				} else {
					if !ub.fileModifiedAt.Valid || ub.fileModifiedAt.String != s4Spec.wantMtime {
						fail("sentinel_%s_union_mtime_mismatch:got=%q,want=%q", s4Spec.label, ub.fileModifiedAt.String, s4Spec.wantMtime)
					}
				}
				if caps.ZipIndexes {
					wantVer := canaryBookVersion(ub)
					if zVer, err := queryZipVer(ub.id); err != nil || zVer != wantVer {
						fail("sentinel_%s_union_zip_index_mismatch:got=%q,want=%q,err=%v", s4Spec.label, zVer, wantVer, err)
					}
				}
			}
		}
	}

	// 6. S5: User assets bound to sandbox admin intact.
	if caps.ReadProgress {
		var page sql.NullInt64
		var completed int
		if err := db.QueryRowContext(ctx, `
SELECT page, completed FROM book_read_progress WHERE user_id = ? AND book_id = ?`,
			adminUserID, idFor(canaryFossilBookS1ID),
		).Scan(&page, &completed); err != nil || !page.Valid || page.Int64 != 12 || completed != 0 {
			fail("sentinel_s5_s1_progress_mismatch:page=%v,completed=%d,err=%v", page, completed, err)
		}
		if err := db.QueryRowContext(ctx, `
SELECT completed FROM book_read_progress WHERE user_id = ? AND book_id = ?`,
			adminUserID, idFor(canaryFossilBookS2ID),
		).Scan(&completed); err != nil || completed != 1 {
			fail("sentinel_s5_s2_progress_mismatch:completed=%d,err=%v", completed, err)
		}
	}
	if caps.Collections {
		targetSeriesID := idFor(canaryFossilSeriesS1ID)
		if caps.Union {
			targetSeriesID = idFor(canaryFossilSeriesUnionID)
		}
		var cnt int
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM collection_series WHERE collection_id = ? AND series_id = ?`,
			idFor(canaryFossilColS5ID), targetSeriesID,
		).Scan(&cnt); err != nil || cnt != 1 {
			fail("sentinel_s5_collection_series_missing:count=%d,err=%v", cnt, err)
		}
	}
	if caps.Readlists {
		targetBookID := idFor(canaryFossilBookS1ID)
		if caps.Union {
			targetBookID = idFor(canaryFossilBookS4ID)
		}
		var cnt int
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM readlist_books WHERE readlist_id = ? AND book_id = ?`,
			idFor(canaryFossilRLS5ID), targetBookID,
		).Scan(&cnt); err != nil || cnt != 1 {
			fail("sentinel_s5_readlist_books_missing:count=%d,err=%v", cnt, err)
		}
	}
	if caps.Kobo {
		koboDevID := canaryFossilKoboDevID
		if rID, _, ok := resolveSentinel("kobo_devices", canaryFossilKoboDevID, "name", "Canary Fossil Kobo"); ok {
			koboDevID = rID
		}
		var cnt int
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM kobo_device_entitlements
WHERE device_id = ? AND item_type = 'comic' AND item_id = ? AND is_removed = 0`,
			koboDevID, idFor(canaryFossilBookS1ID),
		).Scan(&cnt); err != nil || cnt != 1 {
			fail("sentinel_s5_kobo_entitlement_missing:count=%d,err=%v", cnt, err)
		}
	}

	return failures
}
