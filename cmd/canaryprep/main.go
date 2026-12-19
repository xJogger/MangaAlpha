package main

import (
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
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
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

type prepareReport struct {
	SrcDataDir       string            `json:"srcDataDir"`
	DstDataDir       string            `json:"dstDataDir"`
	APIKeyPath       string            `json:"apiKeyPath"`
	AdminUserID      string            `json:"adminUserId"`
	MainDB           clonedDBInfo      `json:"mainDb"`
	BangumiArchiveDB *clonedDBInfo     `json:"bangumiArchiveDb,omitempty"`
	BangumiFTSDB     *clonedDBInfo     `json:"bangumiFtsDb,omitempty"`
	SynthExtmeta     bool              `json:"synthExtmeta"`
	SynthExtmetaRows int               `json:"synthExtmetaRows,omitempty"`
	ExtmetaSources   []extmetaPrepInfo `json:"extmetaSources"`
	SanitizedTables  []string          `json:"sanitizedTables"`
	Rollbacks        rollbackSummary   `json:"rollbacks"`
	DurationMs       int64             `json:"durationMs"`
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
	DataDir             string                `json:"dataDir"`
	ExpectUpgraded      bool                  `json:"expectUpgraded"`
	Passed              bool                  `json:"passed"`
	MainDB              dbCheckResult         `json:"mainDb"`
	MainFTSSeriesVer    string                `json:"mainFtsSeriesVersion,omitempty"`
	MainFTSBooksVer     string                `json:"mainFtsBooksVersion,omitempty"`
	ShortIDReady        string                `json:"shortIdV1Ready,omitempty"`
	SeriesSortKeysV2    string                `json:"seriesSortKeysV2,omitempty"`
	BookVersionV2Ready  string                `json:"bookVersionV2Ready,omitempty"`
	EmptyShortIDCounts  map[string]int64      `json:"emptyShortIdCounts,omitempty"`
	BangumiArchiveDB    dbCheckResult         `json:"bangumiArchiveDb"`
	BangumiTermsVersion string                `json:"bangumiTermsVersion,omitempty"`
	BangumiRelRevIndex  bool                  `json:"bangumiRelReverseIndexPresent"`
	BangumiFTSDB        dbCheckResult         `json:"bangumiFtsDb"`
	BangumiFTSVersion   string                `json:"bangumiFtsVersion,omitempty"`
	BangumiFTSSourceSig string                `json:"bangumiFtsSourceSig,omitempty"`
	Sidecars            []sidecarVerifyResult `json:"sidecars"`
	Failures            []string              `json:"failures"`
	DurationMs          int64                 `json:"durationMs"`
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
	fmt.Fprintln(w, "  canaryprep verify  --data-dir <sandbox_dir> [--expect-upgraded]")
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
	// dial back main FTS versions, and mint a one-time admin API key.
	rawAPIKey, adminUserID, sanitized, extInfos, synthUsed, cjkRollbacks, err := sanitizeAndPrepareSandboxMain(
		ctx, srcResolved, dstResolved, dstMain, synthRows, legacyBgmUpgradeSig,
	)
	if err != nil {
		return err
	}

	keyPath := filepath.Join(dstResolved, canaryAPIKeyFile)
	if err := os.WriteFile(keyPath, []byte(rawAPIKey), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", keyPath, err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", keyPath, err)
	}

	report.APIKeyPath = keyPath
	report.AdminUserID = adminUserID
	report.SanitizedTables = sanitized
	report.ExtmetaSources = extInfos
	report.SynthExtmeta = synthUsed
	if synthUsed {
		report.SynthExtmetaRows = synthRows
	}
	report.Rollbacks.MainFTSSeriesVersion = legacyMainFTSVersion
	report.Rollbacks.MainFTSBooksVersion = legacyMainFTSVersion
	report.Rollbacks.ShortIDReadyReset = true
	report.Rollbacks.SeriesSortKeysV2Reset = true
	report.Rollbacks.BookVersionV2Reset = true
	report.Rollbacks.ExtmetaCJKVersionsSet = cjkRollbacks
	report.DurationMs = time.Since(started).Milliseconds()

	return writeJSON(stdout, report)
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
	fs := flag.NewFlagSet("canaryprep verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dataDir string
	var expectUpgraded bool
	fs.StringVar(&dataDir, "data-dir", "", "sandbox data directory to verify")
	fs.BoolVar(&expectUpgraded, "expect-upgraded", false, "require all databases to have completed version/index upgrades")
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

func sanitizeAndPrepareSandboxMain(
	ctx context.Context,
	srcDataDir, dstDataDir, dstMainDB string,
	synthRows int,
	legacyBgmUpgradeSig string,
) (
	rawAPIKey string,
	adminUserID string,
	sanitizedTables []string,
	extInfos []extmetaPrepInfo,
	synthUsed bool,
	cjkRollbacks int,
	retErr error,
) {
	db, err := openReadWriteSQLite(dstMainDB)
	if err != nil {
		return "", "", nil, nil, false, 0, fmt.Errorf("open sandbox main DB: %w", err)
	}
	defer db.Close()

	// Step 1: Plan and clone eligible local offline_sqlite sidecars before the write transaction
	// so VACUUM INTO I/O never holds a write transaction open on the main DB.
	var updatePlans []extmetaUpdatePlan
	hasMetadataSources, err := tableExists(ctx, db, "metadata_sources")
	if err != nil {
		return "", "", nil, nil, false, 0, err
	}
	clonedCount := 0
	if hasMetadataSources {
		sources, err := readMetadataSources(ctx, db)
		if err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("read metadata_sources: %w", err)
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
				extInfos = append(extInfos, extmetaPrepInfo{
					ID:         src.id,
					Action:     "disabled_missing",
					SchemaType: src.schemaType,
					Reason:     "upstream or sidecar artifact missing locally",
				})
				continue
			}
			if upInfo.Size() > maxCloneExtmetaSize || scInfo.Size() > maxCloneExtmetaSize {
				updatePlans = append(updatePlans, extmetaUpdatePlan{id: src.id})
				extInfos = append(extInfos, extmetaPrepInfo{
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
				return "", "", nil, nil, false, 0, fmt.Errorf("clone extmeta upstream %s: %w", src.id, err)
			}
			if _, err := vacuumIntoReadOnly(ctx, srcSidecar, dstSidecar); err != nil {
				return "", "", nil, nil, false, 0, fmt.Errorf("clone extmeta sidecar %s: %w", src.id, err)
			}
			if err := rollbackSidecarCJKVersion(ctx, dstSidecar); err != nil {
				return "", "", nil, nil, false, 0, fmt.Errorf("rollback extmeta sidecar %s: %w", src.id, err)
			}
			clonedCount++
			cjkRollbacks++
			updatePlans = append(updatePlans, extmetaUpdatePlan{
				id:          src.id,
				enable:      true,
				ready:       true,
				localPath:   dstUpstream,
				sidecarPath: dstSidecar,
			})
			extInfos = append(extInfos, extmetaPrepInfo{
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
			return "", "", nil, nil, false, 0, fmt.Errorf("synthesize gallery_v1 sidecar: %w", err)
		}
		synthUsed = true
		cjkRollbacks++
		extInfos = append(extInfos, extmetaPrepInfo{
			ID:           synthSourceID,
			Action:       "synthesized",
			SchemaType:   "gallery_v1",
			UpstreamPath: synthUpstreamPath,
			SidecarPath:  synthSidecarPath,
			RowCount:     int64(synthRows),
		})
	}

	// Step 3: Single transaction to neutralize all network/credential/scheduler tables,
	// apply metadata_sources updates, dial back main FTS versions, and create admin API key.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", nil, nil, false, 0, fmt.Errorf("begin sanitize tx: %w", err)
	}
	defer tx.Rollback()

	if ok, _ := tableExists(ctx, tx, "provider_accounts"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM provider_accounts`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize provider_accounts: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "provider_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "webdav_accounts"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE webdav_accounts SET base_url = 'http://127.0.0.1:1/disabled', username = '', password = ''`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize webdav_accounts: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "webdav_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "user_bangumi_trackers"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE user_bangumi_trackers SET enabled = 0, access_token = '', refresh_token = ''`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize user_bangumi_trackers: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "user_bangumi_trackers")
	}

	if ok, _ := tableExists(ctx, tx, "library_schedules"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE library_schedules SET enabled = 0`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize library_schedules: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "library_schedules")
	}

	if ok, _ := tableExists(ctx, tx, "library_sweep_prefs"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE library_sweep_prefs SET remembered = 0, extract_local_cover = 0, extract_remote_cover = 0`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize library_sweep_prefs: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "library_sweep_prefs")
	}

	if ok, _ := tableExists(ctx, tx, "auth_sessions"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize auth_sessions: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "auth_sessions")
	}

	if ok, _ := tableExists(ctx, tx, "auth_client_connections"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_client_connections`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize auth_client_connections: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "auth_client_connections")
	}

	if ok, _ := tableExists(ctx, tx, "downurl_cache"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM downurl_cache`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize downurl_cache: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "downurl_cache")
	}

	if ok, _ := tableExists(ctx, tx, "archive_password_bindings"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM archive_password_bindings`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize archive_password_bindings: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "archive_password_bindings")
	}

	if ok, _ := tableExists(ctx, tx, "archive_passwords"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM archive_passwords`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize archive_passwords: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "archive_passwords")
	}

	if ok, _ := tableExists(ctx, tx, "kobo_device_entitlements"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_device_entitlements`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize kobo_device_entitlements: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "kobo_device_entitlements")
	}

	if ok, _ := tableExists(ctx, tx, "kobo_device_dismissed_items"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_device_dismissed_items`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize kobo_device_dismissed_items: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "kobo_device_dismissed_items")
	}

	if ok, _ := tableExists(ctx, tx, "kobo_devices"); ok {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_devices`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize kobo_devices: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "kobo_devices")
	}

	if ok, _ := tableExists(ctx, tx, "metadata_repos"); ok {
		if _, err := tx.ExecContext(ctx, `UPDATE metadata_repos SET enabled = 0`); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize metadata_repos: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "metadata_repos")
	}

	if ok, _ := tableExists(ctx, tx, "libraries"); ok {
		if hasWatchCol, _ := columnExists(ctx, tx, "libraries", "watch_enabled"); hasWatchCol {
			if _, err := tx.ExecContext(ctx, `UPDATE libraries SET watch_enabled = 0`); err != nil {
				return "", "", nil, nil, false, 0, fmt.Errorf("sanitize libraries.watch_enabled: %w", err)
			}
			sanitizedTables = append(sanitizedTables, "libraries.watch_enabled")
		}
	}

	if ok, _ := tableExists(ctx, tx, "settings"); ok {
		if err := sanitizeSettingsTx(ctx, tx, now, legacyBgmUpgradeSig); err != nil {
			return "", "", nil, nil, false, 0, fmt.Errorf("sanitize settings: %w", err)
		}
		sanitizedTables = append(sanitizedTables, "settings")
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
				return "", "", nil, nil, false, 0, fmt.Errorf("update metadata_sources %s: %w", plan.id, err)
			}
		}
		if synthUsed {
			if err := upsertSynthMetadataSourceTx(ctx, tx, synthSourceID, synthSourceName, synthUpstreamPath, synthSidecarPath, int64(synthRows), synthUpstreamSize, now); err != nil {
				return "", "", nil, nil, false, 0, fmt.Errorf("register synthetic metadata_sources: %w", err)
			}
		}
		sanitizedTables = append(sanitizedTables, "metadata_sources")
	}

	adminUserID, rawAPIKey, err = ensureAdminAndMintAPIKeyTx(ctx, tx, now)
	if err != nil {
		return "", "", nil, nil, false, 0, fmt.Errorf("mint canary admin API key: %w", err)
	}
	sanitizedTables = append(sanitizedTables, "auth_api_keys")

	if err := tx.Commit(); err != nil {
		return "", "", nil, nil, false, 0, fmt.Errorf("commit sanitize tx: %w", err)
	}
	_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)

	return rawAPIKey, adminUserID, sanitizedTables, extInfos, synthUsed, cjkRollbacks, nil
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

	// Disable automatic update checks & Kobo preconversion explicitly, and dial back
	// main FTS versions so startup exercises background upgrade convergence.
	upserts := [][2]string{
		{"update_check_enabled", "false"},
		{"kobo_auto_preconvert_enabled", "false"},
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
VALUES(?, ?, ?, 'admin', 1, 1, 1, 0, ?, ?)`,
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
		} else if primaryRole != "admin" || primaryEnabled != 1 {
			if _, uErr := tx.ExecContext(ctx, `
UPDATE users SET role = 'admin', enabled = 1, all_libraries = 1, updated_at = ?
WHERE id = ?`, now, database.PrimaryAdminUserID); uErr != nil {
				return "", "", uErr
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
