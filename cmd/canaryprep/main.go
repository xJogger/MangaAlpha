package main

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
	canaryAPIKeyFile   = ".canary_api_key"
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
	Kind       string `json:"kind"` // "series" | "book"
	InternalID string `json:"internalId"`
	RelPath    string `json:"relPath"`
	Bytes      int64  `json:"bytes"`
	IsSentinel bool   `json:"isSentinel"`
}

type conservationBaseline struct {
	BooksTotal                  int64 `json:"booksTotal"`
	SeriesTotal                 int64 `json:"seriesTotal"`
	ValidSeriesThumbnails       int64 `json:"validSeriesThumbnails"`
	ValidBookThumbnails         int64 `json:"validBookThumbnails"`
	ValidZipIndexes             int64 `json:"validZipIndexes"`
	ValidComicInfoVersions      int64 `json:"validComicInfoVersions"`
	ValidEPUBLayoutVersions     int64 `json:"validEPUBLayoutVersions"`
	ReadProgressTotal           int64 `json:"readProgressTotal"`
	ReadProgressCompleted       int64 `json:"readProgressCompleted"`
	CollectionSeriesTotal       int64 `json:"collectionSeriesTotal"`
	ReadlistBooksTotal          int64 `json:"readlistBooksTotal"`
	KoboActiveEntitlementsTotal int64 `json:"koboActiveEntitlementsTotal"`
}

type resolvedSampledThumbnail struct {
	Kind             string `json:"kind"` // "series" | "book"
	InternalID       string `json:"internalId"`
	PublicID         string `json:"publicId"`
	RelPath          string `json:"relPath"`
	ExpectedMinBytes int64  `json:"expectedMinBytes"`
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
	SrcDataDir            string                 `json:"srcDataDir"`
	DstDataDir            string                 `json:"dstDataDir"`
	APIKeyPath            string                 `json:"apiKeyPath"`
	AdminUserID           string                 `json:"adminUserId"`
	MainDB                clonedDBInfo           `json:"mainDb"`
	BangumiArchiveDB      *clonedDBInfo          `json:"bangumiArchiveDb,omitempty"`
	BangumiFTSDB          *clonedDBInfo          `json:"bangumiFtsDb,omitempty"`
	SynthExtmeta          bool                   `json:"synthExtmeta"`
	SynthExtmetaRows      int                    `json:"synthExtmetaRows,omitempty"`
	ExtmetaSources        []extmetaPrepInfo      `json:"extmetaSources"`
	SanitizedTables       []string               `json:"sanitizedTables"`
	SentinelsInjected     bool                   `json:"sentinelsInjected"`
	SampledThumbnails     []sampledThumbnailInfo `json:"sampledThumbnails"`
	SampledThumbnailSkips map[string]int         `json:"sampledThumbnailSkips"`
	ConservationBaseline  conservationBaseline   `json:"conservationBaseline"`
	Rollbacks             rollbackSummary        `json:"rollbacks"`
	DurationMs            int64                  `json:"durationMs"`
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
		return errors.New("subcommand required: prepare, verify, or backup")
	}
	switch args[0] {
	case "prepare":
		return runPrepare(ctx, args[1:], stdout, stderr)
	case "verify":
		return runVerify(ctx, args[1:], stdout, stderr)
	case "backup":
		return runBackup(ctx, args[1:], stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q (want prepare, verify, or backup)", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintf(w, "  canaryprep prepare --src-data-dir <dir> --dst-data-dir <sandbox_dir> [--synth-extmeta-rows %d]\n", defaultSynthExtmetaRows)
	fmt.Fprintln(w, "  canaryprep verify  --data-dir <sandbox_dir> [--expect-upgraded] [--prepare-report <prepare-report.json>]")
	fmt.Fprintln(w, "  canaryprep backup  --src-db <db_path> --dst-db <backup_path>")
}

func runPrepare(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
	fs := flag.NewFlagSet("canaryprep prepare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var srcDir, dstDir string
	var synthRows int
	fs.StringVar(&srcDir, "src-data-dir", "", "source data directory (opened strictly read-only)")
	fs.StringVar(&dstDir, "dst-data-dir", "", "destination sandbox data directory")
	fs.IntVar(&synthRows, "synth-extmeta-rows", defaultSynthExtmetaRows, "synthetic gallery_v1 row count when no eligible local extmeta sidecar exists")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	if strings.TrimSpace(srcDir) == "" || strings.TrimSpace(dstDir) == "" {
		return errors.New("--src-data-dir and --dst-data-dir are required")
	}
	if synthRows < 1 {
		return errors.New("--synth-extmeta-rows must be positive")
	}

	srcResolved, err := resolveExistingDir(srcDir)
	if err != nil {
		return fmt.Errorf("resolve --src-data-dir: %w", err)
	}
	// Canonicalize dst via its deepest existing ancestor BEFORE os.MkdirAll so
	// invalid/nested paths touch 0 bytes in --src-data-dir (bidirectional guard).
	dstPreResolved, err := resolvePathAllowMissing(dstDir)
	if err != nil {
		return fmt.Errorf("resolve --dst-data-dir: %w", err)
	}
	if dstPreResolved == srcResolved || isWithinDir(srcResolved, dstPreResolved) || isWithinDir(dstPreResolved, srcResolved) {
		return errors.New("--dst-data-dir must be distinct from, outside, and not an ancestor of --src-data-dir")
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
	if dstResolved == srcResolved || isWithinDir(srcResolved, dstResolved) || isWithinDir(dstResolved, srcResolved) {
		return errors.New("--dst-data-dir must be distinct from, outside, and not an ancestor of --src-data-dir")
	}

	srcMain := filepath.Join(srcResolved, mainDBFilename)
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
		SrcDataDir: srcResolved,
		DstDataDir: dstResolved,
		MainDB: clonedDBInfo{
			SrcPath:  srcMain,
			DstPath:  dstMain,
			SrcBytes: srcMainInfo.Size(),
			DstBytes: dstMainBytes,
		},
		ExtmetaSources:  make([]extmetaPrepInfo, 0),
		SanitizedTables: make([]string, 0),
	}

	// Clone optional Bangumi archive and companion FTS databases read-only via VACUUM INTO.
	var legacyBgmUpgradeSig string
	srcBgm := filepath.Join(srcResolved, bangumiDirName, bangumiDBFilename)
	if info, err := statRegularFile(srcBgm); err == nil {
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
		if err := rollbackBangumiArchive(ctx, dstBgm); err != nil {
			return fmt.Errorf("rollback bangumi archive: %w", err)
		}
		sig, sigErr := inspectBangumiLegacyUpgradeSignature(ctx, dstBgm)
		if sigErr != nil {
			return fmt.Errorf("inspect bangumi legacy format signature: %w", sigErr)
		}
		legacyBgmUpgradeSig = sig
		report.Rollbacks.BangumiTermsVersion = legacyTermsSchemaVersion
		report.Rollbacks.BangumiRelIdxDropped = true
	}

	srcBgmFTS := filepath.Join(srcResolved, bangumiDirName, bangumiFTSFilename)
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
		if err := rollbackBangumiFTS(ctx, dstBgmFTS); err != nil {
			return fmt.Errorf("rollback bangumi companion FTS: %w", err)
		}
		report.Rollbacks.BangumiFTSVersion = legacyFTSSchemaVersion
	}

	// Sanitize sandbox main database, clone or synthesize extmeta sidecars,
	// inject living-fossil sentinels, clone sampled covers, snapshot baseline,
	// dial back main FTS versions, and mint a one-time admin API key.
	prepResult, err := sanitizeAndPrepareSandboxMain(
		ctx, srcResolved, dstResolved, dstMain, synthRows, legacyBgmUpgradeSig,
	)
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
	report.SampledThumbnails = prepResult.sampledThumbnails
	report.SampledThumbnailSkips = prepResult.sampledThumbnailSkips
	report.ConservationBaseline = prepResult.baseline
	report.Rollbacks.MainFTSSeriesVersion = legacyMainFTSVersion
	report.Rollbacks.MainFTSBooksVersion = legacyMainFTSVersion
	report.Rollbacks.ShortIDReadyReset = true
	report.Rollbacks.SeriesSortKeysV2Reset = true
	report.Rollbacks.BookVersionV2Reset = true
	report.Rollbacks.ExtmetaCJKVersionsSet = prepResult.cjkRollbacks
	report.DurationMs = time.Since(started).Milliseconds()

	return writeJSON(stdout, report)
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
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

	dirResolved, err := resolveExistingDir(dataDir)
	if err != nil {
		return fmt.Errorf("resolve --data-dir: %w", err)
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
			if expectUpgraded && len(report.Sidecars) == 0 {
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
		if expectUpgraded {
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
// cleanly across main, Bangumi, and extmeta databases. INVARIANT(§2.8, §2.9)
func vacuumIntoReadOnly(ctx context.Context, srcPath, dstPath string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, err
	}
	for _, stale := range []string{dstPath, dstPath + "-wal", dstPath + "-shm"} {
		if err := os.Remove(stale); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("remove existing target %s: %w", stale, err)
		}
	}

	srcDB, err := openReadOnlySQLite(srcPath)
	if err != nil {
		return 0, err
	}
	defer srcDB.Close()

	escapedDst := strings.ReplaceAll(dstPath, "'", "''")
	if _, err := srcDB.ExecContext(ctx, "VACUUM INTO '"+escapedDst+"'"); err != nil {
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

func openReadOnlySQLite(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=ro&_pragma=busy_timeout(10000)"))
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

type sandboxMainPrepResult struct {
	rawAPIKey             string
	adminUserID           string
	sanitizedTables       []string
	extInfos              []extmetaPrepInfo
	synthUsed             bool
	cjkRollbacks          int
	sentinelsInjected     bool
	sampledThumbnails     []sampledThumbnailInfo
	sampledThumbnailSkips map[string]int
	baseline              conservationBaseline
}

func sanitizeAndPrepareSandboxMain(
	ctx context.Context,
	srcDataDir, dstDataDir, dstMainDB string,
	synthRows int,
	legacyBgmUpgradeSig string,
) (res sandboxMainPrepResult, retErr error) {
	res.extInfos = make([]extmetaPrepInfo, 0)
	res.sanitizedTables = make([]string, 0)
	res.sampledThumbnails = make([]sampledThumbnailInfo, 0)
	res.sampledThumbnailSkips = make(map[string]int)

	db, err := openReadWriteSQLite(dstMainDB)
	if err != nil {
		return res, fmt.Errorf("open sandbox main DB: %w", err)
	}
	defer db.Close()

	// Step 1: Plan and clone eligible local offline_sqlite sidecars before the write transaction
	// so VACUUM INTO I/O never holds a write transaction open on the main DB.
	var updatePlans []extmetaUpdatePlan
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

			srcUpstream := strings.TrimSpace(src.localPath)
			if srcUpstream == "" {
				srcUpstream = filepath.Join(srcDataDir, extmetaDirName, src.id+".sqlite")
			}
			srcSidecar := filepath.Join(srcDataDir, extmetaDirName, src.id+".index.db")
			if _, statErr := statRegularFile(srcSidecar); statErr != nil && strings.TrimSpace(src.sidecarPath) != "" {
				srcSidecar = strings.TrimSpace(src.sidecarPath)
			}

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

			dstUpstream := filepath.Join(dstDataDir, extmetaDirName, src.id+".sqlite")
			dstSidecar := filepath.Join(dstDataDir, extmetaDirName, src.id+".index.db")
			if _, err := vacuumIntoReadOnly(ctx, srcUpstream, dstUpstream); err != nil {
				return res, fmt.Errorf("clone extmeta upstream %s: %w", src.id, err)
			}
			if _, err := vacuumIntoReadOnly(ctx, srcSidecar, dstSidecar); err != nil {
				return res, fmt.Errorf("clone extmeta sidecar %s: %w", src.id, err)
			}
			if err := rollbackSidecarCJKVersion(ctx, dstSidecar); err != nil {
				return res, fmt.Errorf("rollback extmeta sidecar %s: %w", src.id, err)
			}
			clonedCount++
			res.cjkRollbacks++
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

	// Step 2: If no local offline_sqlite sidecar was cloned, synthesize a gallery_v1 upstream
	// in <sandbox_dir>/extmeta/synth/ and matching legacy v1 sidecar at <sandbox_dir>/extmeta/<id>.index.db.
	var synthUpstreamPath, synthSidecarPath string
	var synthUpstreamSize int64
	if clonedCount == 0 {
		synthUpstreamPath = filepath.Join(dstDataDir, extmetaDirName, "synth", "upstream.sqlite")
		synthSidecarPath = filepath.Join(dstDataDir, extmetaDirName, synthSourceID+".index.db")
		var err error
		synthUpstreamSize, err = generateSynthGalleryV1AndLegacySidecar(ctx, synthUpstreamPath, synthSidecarPath, synthRows)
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
			RowCount:     int64(synthRows),
		})
	}

	sentinelPNG, err := makeSentinelSolidPNG()
	if err != nil {
		return res, fmt.Errorf("encode sentinel cover PNG: %w", err)
	}

	// Step 3: Single transaction to neutralize all network/credential/scheduler tables,
	// apply metadata_sources updates, dial back main FTS versions, create admin API key
	// with full visibility, and inject living-fossil sentinels (S1-S5).
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("begin sanitize tx: %w", err)
	}
	defer tx.Rollback()

	if ok, _ := tableExists(ctx, tx, "provider_accounts"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM provider_accounts`); err != nil {
			return res, fmt.Errorf("sanitize provider_accounts: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "provider_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "webdav_accounts"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE webdav_accounts SET base_url = 'http://127.0.0.1:1/disabled', username = '', password = ''`); err != nil {
			return res, fmt.Errorf("sanitize webdav_accounts: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "webdav_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "user_bangumi_trackers"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE user_bangumi_trackers SET enabled = 0, access_token = '', refresh_token = ''`); err != nil {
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
		if _, err := tx.ExecContext(ctx, `UPDATE library_sweep_prefs SET remembered = 0, extract_local_cover = 0, extract_remote_cover = 0`); err != nil {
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
		if err := sanitizeSettingsTx(ctx, tx, now, legacyBgmUpgradeSig); err != nil {
			return res, fmt.Errorf("sanitize settings: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "settings")
	}

	if hasMetadataSources {
		for _, plan := range updatePlans {
			enableInt := 0
			if plan.enable {
				enableInt = 1
			}
			readyInt := 0
			if plan.ready {
				readyInt = 1
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE metadata_sources
SET enabled = ?,
    ready = ?,
    auto_update = 'manual',
    online_enabled = 0,
    download_url = '',
    manifest_url = '',
    release_api_url = '',
    online_api_url = '',
    local_path = ?,
    sidecar_path = ?,
    updated_at = ?
WHERE id = ?`,
				enableInt, readyInt, plan.localPath, plan.sidecarPath, now, plan.id,
			); err != nil {
				return res, fmt.Errorf("update metadata_sources %s: %w", plan.id, err)
			}
		}
		if res.synthUsed {
			if err := upsertSynthMetadataSourceTx(ctx, tx, synthSourceID, synthSourceName, synthUpstreamPath, synthSidecarPath, int64(synthRows), synthUpstreamSize, now); err != nil {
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
	res.sanitizedTables = append(res.sanitizedTables, "auth_api_keys")

	injected, err := injectLivingFossilSentinelsTx(ctx, tx, adminUserID, int64(len(sentinelPNG)), now)
	if err != nil {
		return res, fmt.Errorf("inject living-fossil sentinels: %w", err)
	}
	res.sentinelsInjected = injected

	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("commit sanitize tx: %w", err)
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)

	// Step 4: Write sentinel cover files, clone sampled real covers read-only from
	// --src-data-dir, and snapshot the 9-dim pre-upgrade conservation baseline.
	if res.sentinelsInjected {
		sentinelThumbs, err := writeSentinelThumbnails(dstDataDir, sentinelPNG)
		if err != nil {
			return res, fmt.Errorf("write sentinel thumbnails: %w", err)
		}
		res.sampledThumbnails = append(res.sampledThumbnails, sentinelThumbs...)
	}

	realThumbs, thumbSkips, err := sampleRealThumbnails(ctx, db, srcDataDir, dstDataDir, nowTime)
	if err != nil {
		return res, fmt.Errorf("sample real thumbnails: %w", err)
	}
	res.sampledThumbnails = append(res.sampledThumbnails, realThumbs...)
	res.sampledThumbnailSkips = thumbSkips

	baseline, err := computeConservationBaseline(ctx, db, nowTime, false)
	if err != nil {
		return res, fmt.Errorf("compute conservation baseline: %w", err)
	}
	res.baseline = baseline

	return res, nil
}

func sanitizeSettingsTx(ctx context.Context, tx *sql.Tx, now, legacyBgmUpgradeSig string) error {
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
		shortIDReadySettingKey,
		seriesSortKeysV2SettingKey,
		bookVersionV2SettingKey,
	}
	placeholders := make([]string, len(keysToDelete))
	args := make([]any, len(keysToDelete))
	for i, k := range keysToDelete {
		placeholders[i] = "?"
		args[i] = k
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key IN (`+strings.Join(placeholders, ",")+`)`, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key LIKE '%\_secret' ESCAPE '\'`); err != nil {
		return err
	}

	// Disable automatic update checks & Kobo preconversion explicitly, ensure
	// full sandbox admin NSFW visibility, and dial back main FTS versions so
	// startup exercises background upgrade convergence.
	upserts := [][2]string{
		{"update_check_enabled", "false"},
		{"kobo_auto_preconvert_enabled", "false"},
		{"show_nsfw", "true"},
		{"search_fts_series_version", legacyMainFTSVersion},
		{"search_fts_books_version", legacyMainFTSVersion},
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

	if hasUsers {
		// Always satisfy database.Store.HasAdmin() (users id='admin' AND role='admin')
		// with enabled=1 so sandbox admin API keys never receive 401 SETUP_REQUIRED even
		// on unclaimed databases or databases that only have non-primary admin rows.
		var primaryRole string
		var primaryEnabled int
		err := tx.QueryRowContext(ctx, `
SELECT role, enabled FROM users WHERE id = ?`, database.PrimaryAdminUserID).Scan(&primaryRole, &primaryEnabled)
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
			if _, iErr := tx.ExecContext(ctx, `
INSERT INTO users(id, username, password_hash, role, enabled, all_libraries, allow_nsfw, show_nsfw, created_at, updated_at)
VALUES(?, ?, ?, 'admin', 1, 1, 1, 1, ?, ?)`,
				database.PrimaryAdminUserID, username, placeholderAdminHash, now, now,
			); iErr != nil {
				return "", "", iErr
			}
			if hasAuthAdmin {
				if _, aErr := tx.ExecContext(ctx, `
INSERT INTO auth_admin(id, username, password_hash, created_at, updated_at)
VALUES(1, ?, ?, ?, ?)
ON CONFLICT(id) DO NOTHING`, username, placeholderAdminHash, now, now); aErr != nil {
					return "", "", aErr
				}
			}
		} else if err != nil {
			return "", "", err
		} else {
			_ = primaryRole
			_ = primaryEnabled
			// Guarantee full sandbox admin visibility (allow_nsfw=1, show_nsfw=1,
			// all_libraries=1) while keeping libraries.enabled untouched.
			if _, uErr := tx.ExecContext(ctx, `
UPDATE users SET role = 'admin', enabled = 1, all_libraries = 1, allow_nsfw = 1, show_nsfw = 1, updated_at = ?
WHERE id = ?`, now, database.PrimaryAdminUserID); uErr != nil {
				return "", "", uErr
			}
		}
		if hasHiddenLibs, _ := tableExists(ctx, tx, "user_hidden_libraries"); hasHiddenLibs {
			if _, dErr := tx.ExecContext(ctx, `DELETE FROM user_hidden_libraries WHERE user_id = ?`, database.PrimaryAdminUserID); dErr != nil {
				return "", "", dErr
			}
		}
		adminID = database.PrimaryAdminUserID
	} else if hasAuthAdmin {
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
		hasUserIDCol, _ := columnExists(ctx, tx, "auth_api_keys", "user_id")
		if hasUserIDCol {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO auth_api_keys(id, user_id, name, key_prefix, key_hash, created_at)
VALUES(?, ?, 'canaryprep-ephemeral', ?, ?, ?)`,
				keyID, adminID, prefix, keyHash, now,
			); err != nil {
				return "", "", err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO auth_api_keys(id, name, key_prefix, key_hash, created_at)
VALUES(?, 'canaryprep-ephemeral', ?, ?, ?)`,
				keyID, prefix, keyHash, now,
			); err != nil {
				return "", "", err
			}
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
	hasTitleMode, _ := columnExists(ctx, tx, "metadata_sources", "title_mode")
	if hasTitleMode {
		_, err := tx.ExecContext(ctx, `
INSERT INTO metadata_sources(
  id, repo_id, source_key, kind, schema_type, name, description,
  download_url, manifest_url, release_api_url, asset_name, compression,
  local_path, sidecar_path, tag_dict_source_id, tag_display_mode, nsfw_rule, auto_update,
  online_api_url, online_enabled, import_covers, import_covers_auto,
  enabled, ready, entry_count, file_size,
  remote_etag, remote_last_mod, remote_updated_at, local_sha256,
  last_checked_at, last_updated_at, last_error, created_at, updated_at, title_mode
) VALUES(
  ?, '', ?, 'offline_sqlite', 'gallery_v1', ?, 'Synthetic offline gallery_v1 fixture for canary upgrade verification',
  '', '', '', '', '',
  ?, ?, '', 'zh', 'non_h_safe', 'manual',
  '', 0, 0, 0,
  1, 1, ?, ?,
  '', '', '', '',
  ?, ?, '', ?, ?, 'zh_clean'
)
ON CONFLICT(id) DO UPDATE SET
  kind = excluded.kind,
  schema_type = excluded.schema_type,
  name = excluded.name,
  local_path = excluded.local_path,
  sidecar_path = excluded.sidecar_path,
  auto_update = 'manual',
  online_enabled = 0,
  enabled = 1,
  ready = 1,
  entry_count = excluded.entry_count,
  file_size = excluded.file_size,
  last_checked_at = excluded.last_checked_at,
  last_updated_at = excluded.last_updated_at,
  last_error = '',
  updated_at = excluded.updated_at,
  title_mode = excluded.title_mode`,
			id, id, name, upstreamPath, sidecarPath, entryCount, fileSize, now, now, now, now,
		)
		return err
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO metadata_sources(
  id, repo_id, source_key, kind, schema_type, name, description,
  download_url, manifest_url, release_api_url, asset_name, compression,
  local_path, sidecar_path, tag_dict_source_id, tag_display_mode, nsfw_rule, auto_update,
  online_api_url, online_enabled, import_covers, import_covers_auto,
  enabled, ready, entry_count, file_size,
  remote_etag, remote_last_mod, remote_updated_at, local_sha256,
  last_checked_at, last_updated_at, last_error, created_at, updated_at
) VALUES(
  ?, '', ?, 'offline_sqlite', 'gallery_v1', ?, 'Synthetic offline gallery_v1 fixture for canary upgrade verification',
  '', '', '', '', '',
  ?, ?, '', 'zh', 'non_h_safe', 'manual',
  '', 0, 0, 0,
  1, 1, ?, ?,
  '', '', '', '',
  ?, ?, '', ?, ?
)
ON CONFLICT(id) DO UPDATE SET
  kind = excluded.kind,
  schema_type = excluded.schema_type,
  name = excluded.name,
  local_path = excluded.local_path,
  sidecar_path = excluded.sidecar_path,
  auto_update = 'manual',
  online_enabled = 0,
  enabled = 1,
  ready = 1,
  entry_count = excluded.entry_count,
  file_size = excluded.file_size,
  last_checked_at = excluded.last_checked_at,
  last_updated_at = excluded.last_updated_at,
  last_error = '',
  updated_at = excluded.updated_at`,
		id, id, name, upstreamPath, sidecarPath, entryCount, fileSize, now, now, now, now,
	)
	return err
}

func readMetadataSources(ctx context.Context, db *sql.DB) ([]metadataSourceRow, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, COALESCE(kind, ''), COALESCE(schema_type, ''),
       COALESCE(local_path, ''), COALESCE(sidecar_path, ''),
       COALESCE(enabled, 0), COALESCE(ready, 0)
FROM metadata_sources
ORDER BY id ASC`)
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
	defer tx.Rollback()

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
	defer tx.Rollback()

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
// the sidecar in DELETE journal mode so runtime immutable=1 mounts stay valid. INVARIANT(§2.8, §2.9)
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
	defer tx.Rollback()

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
// mode for runtime immutable=1 mounts. INVARIANT(§2.8, §2.9)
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
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				meta[k] = v
			}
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

// injectLivingFossilSentinelsTx idempotently seeds an enabled local library +
// union library with 5 living-fossil sentinels (S1-S5) covering nanosecond
// timestamps across all 5 derived tables, Windows drive-letter colon paths,
// epoch cleanup, union zip_indexes propagation, and admin user assets.
func injectLivingFossilSentinelsTx(
	ctx context.Context,
	tx *sql.Tx,
	adminUserID string,
	pngBytes int64,
	now string,
) (bool, error) {
	for _, reqTbl := range []string{"libraries", "series", "books"} {
		ok, err := tableExists(ctx, tx, reqTbl)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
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
			`DELETE FROM `+step.table+` WHERE `+step.col+` >= ? AND `+step.col+` < ?`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		); err != nil {
			return false, fmt.Errorf("clean sentinel %s: %w", step.table, err)
		}
	}

	// Insert enabled local + union sentinel libraries with empty short_id.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
VALUES
  (?, 'Canary Fossil Local', 'local', 'local:canary_fossil_root', '/canary-fossil/local', 1, ?, ?),
  (?, 'Canary Fossil Union', 'union', 'union:canary_fossil_union', '', 1, ?, ?)`,
		canaryFossilLocalLibID, now, now,
		canaryFossilUnionLibID, now, now,
	); err != nil {
		return false, fmt.Errorf("insert sentinel libraries: %w", err)
	}

	// Insert local + union sentinel series with empty short_id.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES
  (?, ?, 'canary_fossil_cid_s1', 'Canary Fossil Chronicles', 'Canary Fossil Chronicles', 3, ?, ?, 'canary_fossil_scan'),
  (?, ?, 'canary_fossil_cid_union', 'Canary Fossil Chronicles', 'Canary Fossil Chronicles', 3, ?, ?, 'canary_fossil_scan')`,
		canaryFossilSeriesS1ID, canaryFossilLocalLibID, now, now,
		canaryFossilSeriesUnionID, canaryFossilUnionLibID, now, now,
	); err != nil {
		return false, fmt.Errorf("insert sentinel series: %w", err)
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

	// Insert S1, S2, S3 (physical local books) + S4 (union virtual books linked to S1/S2/S3).
	hasEPUBLayoutVer, _ := columnExists(ctx, tx, "books", "epub_layout_version")
	if hasEPUBLayoutVer {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO books(
  id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1,
  file_modified_at, number_sort, created_at, updated_at, seen_scan_id, epub_layout_version
) VALUES
  (?, ?, ?, ?, 'canary_fossil_cid_s1', 'Vol01.cbz', ?, '', ?, ?, 1, ?, ?, 'canary_fossil_scan', ?),
  (?, ?, ?, ?, 'canary_fossil_cid_s1', 'Vol02.cbz', ?, '', ?, ?, 2, ?, ?, 'canary_fossil_scan', ''),
  (?, ?, ?, ?, 'canary_fossil_cid_s1', 'Vol03.cbz', ?, '', ?, ?, 3, ?, ?, 'canary_fossil_scan', ''),
  (?, ?, ?, ?, 'canary_fossil_cid_union', 'Vol01.cbz', ?, '', ?, NULL, 1, ?, ?, 'canary_fossil_scan', ''),
  (?, ?, ?, ?, 'canary_fossil_cid_union', 'Vol02.cbz', ?, '', ?, NULL, 2, ?, ?, 'canary_fossil_scan', ''),
  (?, ?, ?, ?, 'canary_fossil_cid_union', 'Vol03.cbz', ?, '', ?, NULL, 3, ?, ?, 'canary_fossil_scan', '')`,
			canaryFossilBookS1ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS1FileID, canaryFossilS1Size, canaryFossilS1SHA1, canaryFossilS1LegacyMtime, now, now, s1LegacyVer,
			canaryFossilBookS2ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS2FileID, canaryFossilS2Size, canaryFossilS2SHA1, canaryFossilS2LegacyMtime, now, now,
			canaryFossilBookS3ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS3FileID, canaryFossilS3Size, canaryFossilS3SHA1, canaryFossilS3LegacyMtime, now, now,
			canaryFossilBookS4ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4FileID, canaryFossilS1Size, canaryFossilS1SHA1, now, now,
			canaryFossilBookS4S2ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4S2FileID, canaryFossilS2Size, canaryFossilS2SHA1, now, now,
			canaryFossilBookS4S3ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4S3FileID, canaryFossilS3Size, canaryFossilS3SHA1, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel books: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO books(
  id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1,
  file_modified_at, number_sort, created_at, updated_at, seen_scan_id
) VALUES
  (?, ?, ?, ?, 'canary_fossil_cid_s1', 'Vol01.cbz', ?, '', ?, ?, 1, ?, ?, 'canary_fossil_scan'),
  (?, ?, ?, ?, 'canary_fossil_cid_s1', 'Vol02.cbz', ?, '', ?, ?, 2, ?, ?, 'canary_fossil_scan'),
  (?, ?, ?, ?, 'canary_fossil_cid_s1', 'Vol03.cbz', ?, '', ?, ?, 3, ?, ?, 'canary_fossil_scan'),
  (?, ?, ?, ?, 'canary_fossil_cid_union', 'Vol01.cbz', ?, '', ?, NULL, 1, ?, ?, 'canary_fossil_scan'),
  (?, ?, ?, ?, 'canary_fossil_cid_union', 'Vol02.cbz', ?, '', ?, NULL, 2, ?, ?, 'canary_fossil_scan'),
  (?, ?, ?, ?, 'canary_fossil_cid_union', 'Vol03.cbz', ?, '', ?, NULL, 3, ?, ?, 'canary_fossil_scan')`,
			canaryFossilBookS1ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS1FileID, canaryFossilS1Size, canaryFossilS1SHA1, canaryFossilS1LegacyMtime, now, now,
			canaryFossilBookS2ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS2FileID, canaryFossilS2Size, canaryFossilS2SHA1, canaryFossilS2LegacyMtime, now, now,
			canaryFossilBookS3ID, canaryFossilSeriesS1ID, canaryFossilLocalLibID, canaryFossilS3FileID, canaryFossilS3Size, canaryFossilS3SHA1, canaryFossilS3LegacyMtime, now, now,
			canaryFossilBookS4ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4FileID, canaryFossilS1Size, canaryFossilS1SHA1, now, now,
			canaryFossilBookS4S2ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4S2FileID, canaryFossilS2Size, canaryFossilS2SHA1, now, now,
			canaryFossilBookS4S3ID, canaryFossilSeriesUnionID, canaryFossilUnionLibID, canaryFossilS4S3FileID, canaryFossilS3Size, canaryFossilS3SHA1, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel books: %w", err)
		}
	}

	// Populate S1 series_thumbnails.
	if ok, _ := tableExists(ctx, tx, "series_thumbnails"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_thumbnails(
  series_id, source_book_id, source_version, path, media_type, width, height, size,
  generation_duration_ns, created_at, updated_at
) VALUES(?, ?, ?, 'canary_fossil_series_s1.png', 'image/png', 1, 1, ?, 1, ?, ?)`,
			canaryFossilSeriesS1ID, canaryFossilBookS1ID, s1LegacyVer, pngBytes, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel series_thumbnails: %w", err)
		}
	}

	// Populate S1, S2, S3 book_thumbnails.
	if ok, _ := tableExists(ctx, tx, "book_thumbnails"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_thumbnails(
  book_id, source_version, path, media_type, width, height, size,
  generation_duration_ns, created_at, updated_at
) VALUES
  (?, ?, 'canary_fossil_book_s1.png', 'image/png', 1, 1, ?, 1, ?, ?),
  (?, ?, 'canary_fossil_book_s2.png', 'image/png', 1, 1, ?, 1, ?, ?),
  (?, ?, 'canary_fossil_book_s3.png', 'image/png', 1, 1, ?, 1, ?, ?)`,
			canaryFossilBookS1ID, s1LegacyVer, pngBytes, now, now,
			canaryFossilBookS2ID, s2LegacyVer, pngBytes, now, now,
			canaryFossilBookS3ID, s3LegacyVer, pngBytes, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel book_thumbnails: %w", err)
		}
	}

	// Populate S1, S2, S3 zip_indexes (leave S4 empty so startup upgrade resurrects S4 from S1).
	if ok, _ := tableExists(ctx, tx, "zip_indexes"); ok {
		minimalIndexJSON := fmt.Sprintf(`[{"number":1,"name":"001.png","mediaType":"image/png","size":%d}]`, pngBytes)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at)
VALUES
  (?, ?, 1, ?, 1, ?, ?),
  (?, ?, 1, ?, 1, ?, ?),
  (?, ?, 1, ?, 1, ?, ?)`,
			canaryFossilBookS1ID, s1LegacyVer, minimalIndexJSON, now, now,
			canaryFossilBookS2ID, s2LegacyVer, minimalIndexJSON, now, now,
			canaryFossilBookS3ID, s3LegacyVer, minimalIndexJSON, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel zip_indexes: %w", err)
		}
	}

	// Populate S1 book_metadata.comicinfo_version.
	if ok, _ := tableExists(ctx, tx, "book_metadata"); ok {
		if hasCI, _ := columnExists(ctx, tx, "book_metadata", "comicinfo_version"); hasCI {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO book_metadata(
  book_id, title, cover_source, comicinfo_version, comicinfo_status, updated_at
) VALUES(?, 'Canary Fossil Vol 01', 'book', ?, 'parsed', ?)`,
				canaryFossilBookS1ID, s1LegacyVer, now,
			); err != nil {
				return false, fmt.Errorf("insert sentinel book_metadata: %w", err)
			}
		}
	}

	// Link S4 union library, series, and books to S1/S2/S3 physical sources.
	if ok, _ := tableExists(ctx, tx, "union_layers"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at)
VALUES(?, ?, 1, ?)`, canaryFossilUnionLibID, canaryFossilLocalLibID, now); err != nil {
			return false, fmt.Errorf("insert sentinel union_layers: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, tx, "union_series_sources"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO union_series_sources(union_series_id, priority, source_series_id, source_library_id)
VALUES(?, 1, ?, ?)`, canaryFossilSeriesUnionID, canaryFossilSeriesS1ID, canaryFossilLocalLibID); err != nil {
			return false, fmt.Errorf("insert sentinel union_series_sources: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, tx, "union_book_sources"); ok {
		hasSrcSize, _ := columnExists(ctx, tx, "union_book_sources", "source_size")
		if hasSrcSize {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id, source_size)
VALUES
  (?, 1, ?, ?, ?),
  (?, 1, ?, ?, ?),
  (?, 1, ?, ?, ?)`,
				canaryFossilBookS4ID, canaryFossilBookS1ID, canaryFossilLocalLibID, canaryFossilS1Size,
				canaryFossilBookS4S2ID, canaryFossilBookS2ID, canaryFossilLocalLibID, canaryFossilS2Size,
				canaryFossilBookS4S3ID, canaryFossilBookS3ID, canaryFossilLocalLibID, canaryFossilS3Size,
			); err != nil {
				return false, fmt.Errorf("insert sentinel union_book_sources: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id)
VALUES
  (?, 1, ?, ?),
  (?, 1, ?, ?),
  (?, 1, ?, ?)`,
				canaryFossilBookS4ID, canaryFossilBookS1ID, canaryFossilLocalLibID,
				canaryFossilBookS4S2ID, canaryFossilBookS2ID, canaryFossilLocalLibID,
				canaryFossilBookS4S3ID, canaryFossilBookS3ID, canaryFossilLocalLibID,
			); err != nil {
				return false, fmt.Errorf("insert sentinel union_book_sources: %w", err)
			}
		}
	}

	// S5: User assets bound to sandbox admin.
	if ok, _ := tableExists(ctx, tx, "book_read_progress"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at)
VALUES
  (?, ?, ?, 0, 12, ?, NULL, ?),
  (?, ?, ?, 1, 1, ?, ?, ?)`,
			adminUserID, canaryFossilBookS1ID, canaryFossilSeriesS1ID, now, now,
			adminUserID, canaryFossilBookS2ID, canaryFossilSeriesS1ID, now, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel book_read_progress: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, tx, "collections"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO collections(id, user_id, name, ordered, created_at, updated_at)
VALUES(?, ?, 'Canary Fossil Collection', 0, ?, ?)`,
			canaryFossilColS5ID, adminUserID, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel collections: %w", err)
		}
		if csOK, _ := tableExists(ctx, tx, "collection_series"); csOK {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id, series_id, position)
VALUES(?, ?, 0)`, canaryFossilColS5ID, canaryFossilSeriesUnionID); err != nil {
				return false, fmt.Errorf("insert sentinel collection_series: %w", err)
			}
		}
	}
	if ok, _ := tableExists(ctx, tx, "readlists"); ok {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO readlists(id, user_id, name, summary, ordered, created_at, updated_at)
VALUES(?, ?, 'Canary Fossil ReadList', 'Living fossil sentinel readlist', 1, ?, ?)`,
			canaryFossilRLS5ID, adminUserID, now, now,
		); err != nil {
			return false, fmt.Errorf("insert sentinel readlists: %w", err)
		}
		if rbOK, _ := tableExists(ctx, tx, "readlist_books"); rbOK {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id, book_id, position)
VALUES(?, ?, 0)`, canaryFossilRLS5ID, canaryFossilBookS4ID); err != nil {
				return false, fmt.Errorf("insert sentinel readlist_books: %w", err)
			}
		}
	}
	if ok, _ := tableExists(ctx, tx, "kobo_devices"); ok {
		sentinelTokenHash := sha256Hex("canary_fossil_kobo_token_placeholder")
		if _, err := tx.ExecContext(ctx, `
INSERT INTO kobo_devices(id, user_id, name, token_hash, token_preview, created_at, updated_at)
VALUES(?, ?, 'Canary Fossil Kobo', ?, 'foss...', 1700000000, 1700000000)`,
			canaryFossilKoboDevID, adminUserID, sentinelTokenHash,
		); err != nil {
			return false, fmt.Errorf("insert sentinel kobo_devices: %w", err)
		}
		if entOK, _ := tableExists(ctx, tx, "kobo_device_entitlements"); entOK {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO kobo_device_entitlements(device_id, item_type, item_id, revision, is_removed, updated_at)
VALUES(?, 'comic', ?, 'canary_fossil_rev_1', 0, 1700000000)`,
				canaryFossilKoboDevID, canaryFossilBookS1ID,
			); err != nil {
				return false, fmt.Errorf("insert sentinel kobo_device_entitlements: %w", err)
			}
		}
	}

	return true, nil
}

func writeSentinelThumbnails(dstDataDir string, pngBytes []byte) ([]sampledThumbnailInfo, error) {
	specs := []struct {
		kind       string
		internalID string
		relPath    string
	}{
		{"series", canaryFossilSeriesS1ID, seriesThumbsRelDir + "/canary_fossil_series_s1.png"},
		{"book", canaryFossilBookS1ID, bookThumbsRelDir + "/canary_fossil_book_s1.png"},
		{"book", canaryFossilBookS2ID, bookThumbsRelDir + "/canary_fossil_book_s2.png"},
		{"book", canaryFossilBookS3ID, bookThumbsRelDir + "/canary_fossil_book_s3.png"},
	}
	out := make([]sampledThumbnailInfo, 0, len(specs))
	for _, spec := range specs {
		dstPath := filepath.Join(dstDataDir, filepath.FromSlash(spec.relPath))
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dstPath, pngBytes, 0o600); err != nil {
			return nil, err
		}
		out = append(out, sampledThumbnailInfo{
			Kind:       spec.kind,
			InternalID: spec.internalID,
			RelPath:    spec.relPath,
			Bytes:      int64(len(pngBytes)),
			IsSentinel: true,
		})
	}
	return out, nil
}

func loadUnionLibSet(ctx context.Context, q sqlQueryer) (map[string]bool, error) {
	out := make(map[string]bool)
	if ok, _ := tableExists(ctx, q, "libraries"); !ok {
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
	for _, tbl := range []string{"series_thumbnails", "series", "books", "libraries"} {
		if ok, _ := tableExists(ctx, db, tbl); !ok {
			return nil, 0, nil
		}
	}
	hasUnionLayers, _ := tableExists(ctx, db, "union_layers")
	hasUnionSeriesSources, _ := tableExists(ctx, db, "union_series_sources")
	hasUnionBookSources, _ := tableExists(ctx, db, "union_book_sources")
	hasSeriesMeta, _ := tableExists(ctx, db, "series_metadata")
	hasSeriesCandidates, _ := tableExists(ctx, db, "series_cover_candidates")
	hasBookMeta, _ := tableExists(ctx, db, "book_metadata")
	hasNumOverride, _ := columnExists(ctx, db, "books", "number_sort_override")

	hasSMCustomPath := false
	hasSMCustomURL := false
	hasSMImportedPath := false
	hasSMBgmURL := false
	hasSMBgmPath := false
	hasSMExtURL := false
	hasSMExtPath := false
	if hasSeriesMeta {
		hasSMCustomPath, _ = columnExists(ctx, db, "series_metadata", "custom_cover_path")
		hasSMCustomURL, _ = columnExists(ctx, db, "series_metadata", "custom_cover_url")
		hasSMImportedPath, _ = columnExists(ctx, db, "series_metadata", "imported_cover_path")
		hasSMBgmURL, _ = columnExists(ctx, db, "series_metadata", "bgm_cover_url")
		hasSMBgmPath, _ = columnExists(ctx, db, "series_metadata", "bgm_cover_path")
		hasSMExtURL, _ = columnExists(ctx, db, "series_metadata", "ext_cover_url")
		hasSMExtPath, _ = columnExists(ctx, db, "series_metadata", "ext_cover_path")
	}
	hasBMCustomPath := false
	hasBMCustomURL := false
	if hasBookMeta {
		hasBMCustomPath, _ = columnExists(ctx, db, "book_metadata", "custom_cover_path")
		hasBMCustomURL, _ = columnExists(ctx, db, "book_metadata", "custom_cover_url")
	}

	firstBookQuery := `SELECT id FROM books WHERE series_id = ? ORDER BY number_sort ASC, name COLLATE NOCASE ASC, id ASC LIMIT 1`
	if hasNumOverride {
		firstBookQuery = `SELECT id FROM books WHERE series_id = ? ORDER BY COALESCE(number_sort_override, number_sort) ASC, name COLLATE NOCASE ASC, id ASC LIMIT 1`
	}

	type seriesThumbCandidate struct {
		seriesID      string
		sourceBookID  string
		sourceVersion string
		thumbPath     string
		book          canaryBookRow
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT st.series_id, st.source_book_id, st.source_version, st.path,
       b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
FROM series_thumbnails st
JOIN series s ON s.id = st.series_id
JOIN libraries l ON l.id = s.library_id AND l.enabled = 1
JOIN books b ON b.id = st.source_book_id AND b.series_id = st.series_id`)
	if hasSeriesMeta {
		sb.WriteString(`
LEFT JOIN series_metadata sm ON sm.series_id = st.series_id`)
	}
	sb.WriteString(`
WHERE (s.id < ? OR s.id >= ?)`)
	if hasUnionLayers {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id = l.id)`)
	}
	if hasSMCustomPath {
		sb.WriteString(`
  AND COALESCE(sm.custom_cover_path, '') = ''`)
	}
	if hasSMCustomURL {
		sb.WriteString(`
  AND COALESCE(sm.custom_cover_url, '') = ''`)
	}
	if hasSMImportedPath {
		sb.WriteString(`
  AND COALESCE(sm.imported_cover_path, '') = ''`)
	}
	if hasSeriesCandidates {
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM series_cover_candidates scc
    WHERE scc.series_id = st.series_id
      AND (scc.source_id = 'manual' OR scc.cover_kind = 'imported_file')
  )`)
		if hasUnionSeriesSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
    WHERE uss.union_series_id = st.series_id
      AND (scc.source_id = 'manual' OR scc.cover_kind = 'imported_file')
  )`)
		}
	}
	if hasBookMeta && (hasBMCustomPath || hasBMCustomURL) {
		var customPreds []string
		if hasBMCustomPath {
			customPreds = append(customPreds, `COALESCE(bm.custom_cover_path, '') <> ''`)
		}
		if hasBMCustomURL {
			customPreds = append(customPreds, `COALESCE(bm.custom_cover_url, '') <> ''`)
		}
		customClause := strings.Join(customPreds, " OR ")
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM book_metadata bm
    WHERE bm.book_id = b.id AND (` + customClause + `)
  )`)
		if hasUnionBookSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources ubs
    JOIN book_metadata bm ON bm.book_id = ubs.source_book_id
    WHERE ubs.union_book_id = b.id AND (` + customClause + `)
  )`)
		}
	}
	if hasSeriesMeta {
		sb.WriteString(`
  AND (
    COALESCE(sm.cover_source, '') IN ('book', 'archive')
    OR (
      COALESCE(sm.cover_source, '') IN ('', 'auto')
      AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		if hasSMBgmURL {
			sb.WriteString(`
      AND COALESCE(sm.bgm_cover_url, '') = ''`)
		}
		if hasSMBgmPath {
			sb.WriteString(`
      AND COALESCE(sm.bgm_cover_path, '') = ''`)
		}
		if hasSMExtURL {
			sb.WriteString(`
      AND COALESCE(sm.ext_cover_url, '') = ''`)
		}
		if hasSMExtPath {
			sb.WriteString(`
      AND COALESCE(sm.ext_cover_path, '') = ''`)
		}
		if hasSeriesCandidates {
			sb.WriteString(`
      AND NOT EXISTS (SELECT 1 FROM series_cover_candidates scc WHERE scc.series_id = st.series_id)`)
			if hasUnionSeriesSources {
				sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
        WHERE uss.union_series_id = st.series_id
      )`)
			}
		}
		sb.WriteString(`
    )
  )`)
	} else if hasSeriesCandidates {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM series_cover_candidates scc WHERE scc.series_id = st.series_id)`)
		if hasUnionSeriesSources {
			sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_series_sources uss
    JOIN series_cover_candidates scc ON scc.series_id = uss.source_series_id
    WHERE uss.union_series_id = st.series_id
  )`)
		}
	}
	sb.WriteString(`
ORDER BY st.rowid ASC
LIMIT 500`)

	rows, err := db.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return nil, 0, err
	}
	var cands []seriesThumbCandidate
	for rows.Next() {
		var c seriesThumbCandidate
		if err := rows.Scan(
			&c.seriesID, &c.sourceBookID, &c.sourceVersion, &c.thumbPath,
			&c.book.libraryID, &c.book.fileID, &c.book.name, &c.book.size, &c.book.sha1, &c.book.fileModifiedAt,
		); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, err
	}
	_ = rows.Close()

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
		copiedBytes, skipReason, err := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
		if err != nil {
			skips[skipReason]++
			continue
		}
		seenSeries[c.seriesID] = struct{}{}
		seenFiles[base] = struct{}{}
		picked = append(picked, sampledThumbnailInfo{
			Kind:       "series",
			InternalID: c.seriesID,
			RelPath:    seriesThumbsRelDir + "/" + base,
			Bytes:      copiedBytes,
			IsSentinel: false,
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
	for _, tbl := range []string{"book_thumbnails", "books", "libraries"} {
		if ok, _ := tableExists(ctx, db, tbl); !ok {
			return nil, 0, nil
		}
	}
	hasUnionLayers, _ := tableExists(ctx, db, "union_layers")
	hasUnionBookSources, _ := tableExists(ctx, db, "union_book_sources")
	hasUnionSeriesSources, _ := tableExists(ctx, db, "union_series_sources")
	hasBookMeta, _ := tableExists(ctx, db, "book_metadata")
	hasSeriesMeta, _ := tableExists(ctx, db, "series_metadata")
	hasBookCandidates, _ := tableExists(ctx, db, "book_cover_candidates")

	hasBMCustomPath := false
	hasBMCustomURL := false
	hasBMBgmSubjectID := false
	hasBMBgmURL := false
	hasBMBgmPath := false
	hasBMExtURL := false
	hasBMExtPath := false
	if hasBookMeta {
		hasBMCustomPath, _ = columnExists(ctx, db, "book_metadata", "custom_cover_path")
		hasBMCustomURL, _ = columnExists(ctx, db, "book_metadata", "custom_cover_url")
		hasBMBgmSubjectID, _ = columnExists(ctx, db, "book_metadata", "bgm_subject_id")
		hasBMBgmURL, _ = columnExists(ctx, db, "book_metadata", "bgm_cover_url")
		hasBMBgmPath, _ = columnExists(ctx, db, "book_metadata", "bgm_cover_path")
		hasBMExtURL, _ = columnExists(ctx, db, "book_metadata", "ext_cover_url")
		hasBMExtPath, _ = columnExists(ctx, db, "book_metadata", "ext_cover_path")
	}
	hasSMBgmSubjectID := false
	if hasSeriesMeta {
		hasSMBgmSubjectID, _ = columnExists(ctx, db, "series_metadata", "bgm_subject_id")
	}

	type bookThumbCandidate struct {
		bookID        string
		sourceVersion string
		thumbPath     string
		book          canaryBookRow
	}

	appendUnionBookTier2Exclusions := func(sb *strings.Builder) {
		if hasUnionBookSources && hasBookMeta {
			var srcMetaPreds []string
			if hasBMBgmSubjectID {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_subject_id, 0) <> 0`)
			}
			if hasBMBgmURL {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_cover_url, '') <> ''`)
			}
			if hasBMBgmPath {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.bgm_cover_path, '') <> ''`)
			}
			if hasBMExtURL {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.ext_cover_url, '') <> ''`)
			}
			if hasBMExtPath {
				srcMetaPreds = append(srcMetaPreds, `COALESCE(sbm.ext_cover_path, '') <> ''`)
			}
			if len(srcMetaPreds) > 0 {
				sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_book_sources ubs
        JOIN book_metadata sbm ON sbm.book_id = ubs.source_book_id
        WHERE ubs.union_book_id = bt.book_id
          AND (` + strings.Join(srcMetaPreds, " OR ") + `)
      )`)
			}
		}
		if hasUnionBookSources && hasBookCandidates {
			sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_book_sources ubs
        JOIN book_cover_candidates sbcc ON sbcc.book_id = ubs.source_book_id
        WHERE ubs.union_book_id = bt.book_id
      )`)
		}
		if hasUnionSeriesSources && hasSeriesMeta && hasSMBgmSubjectID {
			sb.WriteString(`
      AND NOT EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_metadata ssm ON ssm.series_id = uss.source_series_id
        WHERE uss.union_series_id = b.series_id
          AND COALESCE(ssm.bgm_subject_id, 0) <> 0
      )`)
		}
	}

	var sb strings.Builder
	sb.WriteString(`
SELECT bt.book_id, bt.source_version, bt.path,
       b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
FROM book_thumbnails bt
JOIN books b ON b.id = bt.book_id
JOIN libraries l ON l.id = b.library_id AND l.enabled = 1`)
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
	if hasUnionLayers {
		sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id = l.id)`)
	}
	// Tier 1 custom covers are evaluated BEFORE cover_source in internal/thumbnail/book_cover.go
	// across both the target book and all union_book_sources member layers, so non-empty
	// custom_cover_path / custom_cover_url must be excluded unconditionally.
	if hasBMCustomPath {
		sb.WriteString(`
  AND COALESCE(bm.custom_cover_path, '') = ''`)
	}
	if hasBMCustomURL {
		sb.WriteString(`
  AND COALESCE(bm.custom_cover_url, '') = ''`)
	}
	if hasUnionBookSources && hasBookMeta && (hasBMCustomPath || hasBMCustomURL) {
		var customPreds []string
		if hasBMCustomPath {
			customPreds = append(customPreds, `COALESCE(sbm.custom_cover_path, '') <> ''`)
		}
		if hasBMCustomURL {
			customPreds = append(customPreds, `COALESCE(sbm.custom_cover_url, '') <> ''`)
		}
		sb.WriteString(`
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources ubs
    JOIN book_metadata sbm ON sbm.book_id = ubs.source_book_id
    WHERE ubs.union_book_id = bt.book_id
      AND (` + strings.Join(customPreds, " OR ") + `)
  )`)
	}
	if hasBookMeta {
		sb.WriteString(`
  AND (
    COALESCE(bm.cover_source, '') IN ('book', 'archive')
    OR (
      COALESCE(bm.cover_source, '') IN ('', 'auto')
      AND COALESCE(bm.bgm_subject_id, 0) = 0`)
		if hasBMBgmURL {
			sb.WriteString(`
      AND COALESCE(bm.bgm_cover_url, '') = ''`)
		}
		if hasBMBgmPath {
			sb.WriteString(`
      AND COALESCE(bm.bgm_cover_path, '') = ''`)
		}
		if hasBMExtURL {
			sb.WriteString(`
      AND COALESCE(bm.ext_cover_url, '') = ''`)
		}
		if hasBMExtPath {
			sb.WriteString(`
      AND COALESCE(bm.ext_cover_path, '') = ''`)
		}
		if hasSeriesMeta && hasSMBgmSubjectID {
			sb.WriteString(`
      AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if hasBookCandidates {
			sb.WriteString(`
      AND NOT EXISTS (SELECT 1 FROM book_cover_candidates bcc WHERE bcc.book_id = b.id)`)
		}
		appendUnionBookTier2Exclusions(&sb)
		sb.WriteString(`
    )
  )`)
	} else {
		if hasSeriesMeta && hasSMBgmSubjectID {
			sb.WriteString(`
  AND COALESCE(sm.bgm_subject_id, 0) = 0`)
		}
		if hasBookCandidates {
			sb.WriteString(`
  AND NOT EXISTS (SELECT 1 FROM book_cover_candidates bcc WHERE bcc.book_id = b.id)`)
		}
		appendUnionBookTier2Exclusions(&sb)
	}
	sb.WriteString(`
ORDER BY bt.rowid ASC
LIMIT 500`)

	rows, err := db.QueryContext(ctx, sb.String(), canaryFossilPrefix, canaryFossilPrefixUpper)
	if err != nil {
		return nil, 0, err
	}
	var cands []bookThumbCandidate
	for rows.Next() {
		var c bookThumbCandidate
		if err := rows.Scan(
			&c.bookID, &c.sourceVersion, &c.thumbPath,
			&c.book.libraryID, &c.book.fileID, &c.book.name, &c.book.size, &c.book.sha1, &c.book.fileModifiedAt,
		); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, err
	}
	_ = rows.Close()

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
		copiedBytes, skipReason, err := copyRegularFileBounded(srcPath, dstPath, maxSampledThumbFileSize)
		if err != nil {
			skips[skipReason]++
			continue
		}
		seenBooks[c.bookID] = struct{}{}
		seenFiles[base] = struct{}{}
		picked = append(picked, sampledThumbnailInfo{
			Kind:       "book",
			InternalID: c.bookID,
			RelPath:    bookThumbsRelDir + "/" + base,
			Bytes:      copiedBytes,
			IsSentinel: false,
		})
	}
	return picked, eligible, nil
}

func isSafeSingleFilename(base string) bool {
	if base == "" || base == "." || base == ".." {
		return false
	}
	return !strings.ContainsAny(base, `/\`) && filepath.Base(base) == base
}

func copyRegularFileBounded(srcPath, dstPath string, maxBytes int64) (int64, string, error) {
	linfo, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, "missing_file", err
		}
		return 0, "copy_error", err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return 0, "symlink", fmt.Errorf("symlink not allowed: %s", srcPath)
	}
	if !linfo.Mode().IsRegular() {
		return 0, "copy_error", fmt.Errorf("not a regular file: %s", srcPath)
	}
	if linfo.Size() <= 0 || linfo.Size() > maxBytes {
		return 0, "invalid_size", fmt.Errorf("file size %d out of bounds (1..%d): %s", linfo.Size(), maxBytes, srcPath)
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return 0, "copy_error", err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, "copy_error", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".canary-thumb-*")
	if err != nil {
		return 0, "copy_error", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return 0, "copy_error", err
	}
	n, err := io.Copy(tmp, io.LimitReader(in, maxBytes+1))
	if err != nil {
		_ = tmp.Close()
		return 0, "copy_error", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "copy_error", err
	}
	if n <= 0 || n > maxBytes {
		return 0, "invalid_size", fmt.Errorf("copied %d bytes out of bounds: %s", n, srcPath)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return 0, "copy_error", err
	}
	return n, "", nil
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
	unionLibs, err := loadUnionLibSet(ctx, db)
	if err != nil {
		return b, err
	}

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
SELECT st.source_version, b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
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
SELECT bt.source_version, b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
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
SELECT z.version, b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
FROM zip_indexes z
JOIN books b ON b.id = z.book_id
WHERE (z.book_id < ? OR z.book_id >= ?)`
		if hasIdx, _ := indexExists(ctx, db, "idx_zip_indexes_summary"); hasIdx {
			zipQuery = `
SELECT z.version, b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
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
SELECT bm.comicinfo_version, b.library_id, b.file_id, b.name, b.size, b.sha1, b.file_modified_at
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
	if hasEPUBVer, _ := columnExists(ctx, db, "books", "epub_layout_version"); hasEPUBVer {
		epubQuery := `
SELECT epub_layout_version, library_id, file_id, name, size, sha1, file_modified_at
FROM books
WHERE epub_layout_version <> ''
  AND (id < ? OR id >= ?)`
		if hasIdx, _ := indexExists(ctx, db, "idx_books_epub_state_nonempty"); hasIdx {
			epubQuery = `
SELECT epub_layout_version, library_id, file_id, name, size, sha1, file_modified_at
FROM books INDEXED BY idx_books_epub_state_nonempty
WHERE (epub_layout <> '' OR epub_layout_version <> '' OR reading_dir_hint <> '')
  AND epub_layout_version <> ''
  AND (id < ? OR id >= ?)`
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

	// 9. collectionSeriesTotal, readlistBooksTotal, koboActiveEntitlementsTotal (non-sentinel real rows only)
	if ok, _ := tableExists(ctx, db, "collection_series"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM collection_series WHERE (collection_id < ? OR collection_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.CollectionSeriesTotal); err != nil {
			return b, fmt.Errorf("count collection_series: %w", err)
		}
	}
	if ok, _ := tableExists(ctx, db, "readlist_books"); ok {
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM readlist_books WHERE (readlist_id < ? OR readlist_id >= ?)`,
			canaryFossilPrefix, canaryFossilPrefixUpper,
		).Scan(&b.ReadlistBooksTotal); err != nil {
			return b, fmt.Errorf("count readlist_books: %w", err)
		}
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

func runConservationAudit(
	ctx context.Context,
	dataDir string,
	mainDB *sql.DB,
	prepareReportPath string,
	expectUpgraded bool,
) (*conservationAuditReport, error) {
	raw, err := os.ReadFile(prepareReportPath)
	if err != nil {
		return nil, fmt.Errorf("read --prepare-report %s: %w", prepareReportPath, err)
	}
	var prepRep prepareReport
	if err := json.Unmarshal(raw, &prepRep); err != nil {
		return nil, fmt.Errorf("parse --prepare-report %s: %w", prepareReportPath, err)
	}

	now := time.Now().UTC()
	post, err := computeConservationBaseline(ctx, mainDB, now, expectUpgraded)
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

	if prepRep.SentinelsInjected && expectUpgraded {
		adminID := prepRep.AdminUserID
		if adminID == "" {
			adminID = database.PrimaryAdminUserID
		}
		sentinelFailures := verifyLivingFossilSentinels(ctx, mainDB, adminID)
		if len(sentinelFailures) == 0 {
			audit.SentinelsVerified = true
		} else {
			audit.Failures = append(audit.Failures, sentinelFailures...)
		}
	}

	// Verify all sentinel & sampled thumbnail files still exist on disk and resolve publicId.
	for _, item := range prepRep.SampledThumbnails {
		diskPath := filepath.Join(dataDir, filepath.FromSlash(item.RelPath))
		info, statErr := statRegularFile(diskPath)
		if statErr != nil || info.Size() <= 0 {
			audit.Failures = append(audit.Failures,
				fmt.Sprintf("sampled_thumbnail_missing_on_disk:%s:%s:%s", item.Kind, item.InternalID, item.RelPath))
			continue
		}
		var table string
		switch item.Kind {
		case "series":
			table = "series"
		case "book":
			table = "books"
		default:
			audit.Failures = append(audit.Failures, fmt.Sprintf("sampled_thumbnail_unknown_kind:%q:%s", item.Kind, item.InternalID))
			continue
		}
		var publicID string
		qErr := mainDB.QueryRowContext(ctx,
			`SELECT COALESCE(NULLIF(short_id, ''), id) FROM `+table+` WHERE id = ?`,
			item.InternalID,
		).Scan(&publicID)
		if qErr != nil {
			audit.Failures = append(audit.Failures, fmt.Sprintf("sampled_thumbnail_entity_missing:%s:%s:%v", item.Kind, item.InternalID, qErr))
			continue
		}
		if expectUpgraded && !id.IsCanonicalTSID(publicID) {
			audit.Failures = append(audit.Failures, fmt.Sprintf("sampled_thumbnail_short_id_invalid:%s:%s:got=%q", item.Kind, item.InternalID, publicID))
		}
		audit.ResolvedSampledThumbnails = append(audit.ResolvedSampledThumbnails, resolvedSampledThumbnail{
			Kind:             item.Kind,
			InternalID:       item.InternalID,
			PublicID:         publicID,
			RelPath:          item.RelPath,
			ExpectedMinBytes: item.Bytes,
			IsSentinel:       item.IsSentinel,
		})
	}

	audit.Passed = len(audit.Failures) == 0
	return audit, nil
}

func verifyLivingFossilSentinels(ctx context.Context, db *sql.DB, adminUserID string) []string {
	var failures []string
	fail := func(format string, args ...any) {
		failures = append(failures, fmt.Sprintf(format, args...))
	}

	// 1. All sentinel entities must have canonical 13-char uppercase TSID short_ids.
	shortIDChecks := []struct {
		table string
		id    string
	}{
		{"libraries", canaryFossilLocalLibID},
		{"libraries", canaryFossilUnionLibID},
		{"series", canaryFossilSeriesS1ID},
		{"series", canaryFossilSeriesUnionID},
		{"books", canaryFossilBookS1ID},
		{"books", canaryFossilBookS2ID},
		{"books", canaryFossilBookS3ID},
		{"books", canaryFossilBookS4ID},
		{"books", canaryFossilBookS4S2ID},
		{"books", canaryFossilBookS4S3ID},
		{"collections", canaryFossilColS5ID},
		{"readlists", canaryFossilRLS5ID},
	}
	for _, chk := range shortIDChecks {
		var shortID string
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(short_id, '') FROM `+chk.table+` WHERE id = ?`, chk.id).Scan(&shortID); err != nil {
			fail("sentinel_missing:%s:%s:%v", chk.table, chk.id, err)
			continue
		}
		if !id.IsCanonicalTSID(shortID) {
			fail("sentinel_short_id_invalid:%s:%s:got=%q", chk.table, chk.id, shortID)
		}
	}

	loadBook := func(bookID string) (canaryBookRow, bool) {
		var b canaryBookRow
		err := db.QueryRowContext(ctx, `
SELECT id, COALESCE(short_id, ''), library_id, file_id, name, size, sha1, file_modified_at
FROM books WHERE id = ?`, bookID).Scan(
			&b.id, &b.shortID, &b.libraryID, &b.fileID, &b.name, &b.size, &b.sha1, &b.fileModifiedAt,
		)
		if err != nil {
			fail("sentinel_book_missing:%s:%v", bookID, err)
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

	// 2. S1: nanosecond truncation + all 5 derived tables strictly aligned.
	if s1, ok := loadBook(canaryFossilBookS1ID); ok {
		if !s1.fileModifiedAt.Valid || s1.fileModifiedAt.String != canaryFossilS1AlignedMtime {
			fail("sentinel_s1_mtime_mismatch:got=%q,want=%q", s1.fileModifiedAt.String, canaryFossilS1AlignedMtime)
		}
		wantVer := canaryBookVersion(s1)

		var stVer string
		if err := db.QueryRowContext(ctx, `SELECT source_version FROM series_thumbnails WHERE series_id = ?`, canaryFossilSeriesS1ID).Scan(&stVer); err != nil || stVer != wantVer {
			fail("sentinel_s1_series_thumbnail_mismatch:got=%q,want=%q,err=%v", stVer, wantVer, err)
		}
		var btVer string
		if err := db.QueryRowContext(ctx, `SELECT source_version FROM book_thumbnails WHERE book_id = ?`, canaryFossilBookS1ID).Scan(&btVer); err != nil || btVer != wantVer {
			fail("sentinel_s1_book_thumbnail_mismatch:got=%q,want=%q,err=%v", btVer, wantVer, err)
		}
		if zVer, err := queryZipVer(canaryFossilBookS1ID); err != nil || zVer != wantVer {
			fail("sentinel_s1_zip_index_mismatch:got=%q,want=%q,err=%v", zVer, wantVer, err)
		}
		var ciVer string
		if err := db.QueryRowContext(ctx, `SELECT comicinfo_version FROM book_metadata WHERE book_id = ?`, canaryFossilBookS1ID).Scan(&ciVer); err != nil || ciVer != wantVer {
			fail("sentinel_s1_comicinfo_version_mismatch:got=%q,want=%q,err=%v", ciVer, wantVer, err)
		}
		var epubVer string
		if err := db.QueryRowContext(ctx, `SELECT epub_layout_version FROM books WHERE id = ?`, canaryFossilBookS1ID).Scan(&epubVer); err != nil || epubVer != wantVer {
			fail("sentinel_s1_epub_layout_version_mismatch:got=%q,want=%q,err=%v", epubVer, wantVer, err)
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
		var btVer string
		if err := db.QueryRowContext(ctx, `SELECT source_version FROM book_thumbnails WHERE book_id = ?`, canaryFossilBookS2ID).Scan(&btVer); err != nil || btVer != wantVer {
			fail("sentinel_s2_book_thumbnail_mismatch:got=%q,want=%q,err=%v", btVer, wantVer, err)
		}
		if zVer, err := queryZipVer(canaryFossilBookS2ID); err != nil || zVer != wantVer {
			fail("sentinel_s2_zip_index_mismatch:got=%q,want=%q,err=%v", zVer, wantVer, err)
		}
	}

	// 4. S3: Epoch 1970-01-01T00:00:00Z cleaned to NULL/empty + derived tables aligned.
	if s3, ok := loadBook(canaryFossilBookS3ID); ok {
		if s3.fileModifiedAt.Valid && s3.fileModifiedAt.String != "" {
			fail("sentinel_s3_epoch_not_cleaned:got=%q", s3.fileModifiedAt.String)
		}
		wantVer := canaryBookVersion(s3)
		var btVer string
		if err := db.QueryRowContext(ctx, `SELECT source_version FROM book_thumbnails WHERE book_id = ?`, canaryFossilBookS3ID).Scan(&btVer); err != nil || btVer != wantVer {
			fail("sentinel_s3_book_thumbnail_mismatch:got=%q,want=%q,err=%v", btVer, wantVer, err)
		}
		if zVer, err := queryZipVer(canaryFossilBookS3ID); err != nil || zVer != wantVer {
			fail("sentinel_s3_zip_index_mismatch:got=%q,want=%q,err=%v", zVer, wantVer, err)
		}
	}

	// 5. S4: All 3 union virtual books inherited physical mtimes & resurrected aligned zip_indexes.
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
			wantVer := canaryBookVersion(ub)
			if zVer, err := queryZipVer(s4Spec.bookID); err != nil || zVer != wantVer {
				fail("sentinel_%s_union_zip_index_mismatch:got=%q,want=%q,err=%v", s4Spec.label, zVer, wantVer, err)
			}
		}
	}

	// 6. S5: User assets bound to sandbox admin intact.
	{
		var page sql.NullInt64
		var completed int
		if err := db.QueryRowContext(ctx, `
SELECT page, completed FROM book_read_progress WHERE user_id = ? AND book_id = ?`,
			adminUserID, canaryFossilBookS1ID,
		).Scan(&page, &completed); err != nil || !page.Valid || page.Int64 != 12 || completed != 0 {
			fail("sentinel_s5_s1_progress_mismatch:page=%v,completed=%d,err=%v", page, completed, err)
		}
		if err := db.QueryRowContext(ctx, `
SELECT completed FROM book_read_progress WHERE user_id = ? AND book_id = ?`,
			adminUserID, canaryFossilBookS2ID,
		).Scan(&completed); err != nil || completed != 1 {
			fail("sentinel_s5_s2_progress_mismatch:completed=%d,err=%v", completed, err)
		}
		var cnt int
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM collection_series WHERE collection_id = ? AND series_id = ?`,
			canaryFossilColS5ID, canaryFossilSeriesUnionID,
		).Scan(&cnt); err != nil || cnt != 1 {
			fail("sentinel_s5_collection_series_missing:count=%d,err=%v", cnt, err)
		}
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM readlist_books WHERE readlist_id = ? AND book_id = ?`,
			canaryFossilRLS5ID, canaryFossilBookS4ID,
		).Scan(&cnt); err != nil || cnt != 1 {
			fail("sentinel_s5_readlist_books_missing:count=%d,err=%v", cnt, err)
		}
		if err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM kobo_device_entitlements
WHERE device_id = ? AND item_type = 'comic' AND item_id = ? AND is_removed = 0`,
			canaryFossilKoboDevID, canaryFossilBookS1ID,
		).Scan(&cnt); err != nil || cnt != 1 {
			fail("sentinel_s5_kobo_entitlement_missing:count=%d,err=%v", cnt, err)
		}
	}

	return failures
}
