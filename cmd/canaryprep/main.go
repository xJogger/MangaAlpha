package main

// INVARIANT(§2.8)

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
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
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

func indexExists(ctx context.Context, q sqlQueryer, name string) (bool, error) {
	var found int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
		name,
	).Scan(&found)
	return found > 0, err
}

func isValidSourceID(id string) bool {
	if id == "" || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	return validSourceIDRe.MatchString(id)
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
