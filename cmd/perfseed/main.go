package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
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
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/perfbench"
	_ "modernc.org/sqlite"
)

const (
	legacyMainDBName           = "fake-komga-115.db"
	legacyBangumiDirName       = "bangumi"
	legacyBangumiDBName        = "bangumi-archive.db"
	legacyBangumiFTSName       = "bangumi-archive.fts.db"
	legacyExtmetaDirName       = "extmeta"
	legacyExtmetaSourceID      = "perf_legacy_gallery"
	legacyExtmetaSourceName    = "Perf Legacy Gallery"
	legacyTermsSchemaVersion   = "5"
	legacyCJKIndexVersion      = "1"
	legacyMainFTSVersion       = "v3"
	shortIDReadySettingKey     = "short_id_v1_ready"
	seriesSortKeysV2SettingKey = "series_sort_keys_v2"
	bookVersionV2SettingKey    = "book_version_v2_ready"
	legacyFixtureStamp         = "2025-01-01T00:00:00Z"
	// Strictly exceeds extmeta surgicalPatchThreshold() = 100_000 so default
	// legacy fixtures exercise in-place surgical patching rather than full rebuild.
	defaultLegacyExtmetaRows = 100001
	envExtmetaRowsKey        = "PERFSEED_EXTMETA_ROWS"

	// Synthetic S1-S5 cross-platform boundary sentinel constants (100% synthetic, zero private data).
	perfFossilPrefix        = "perf_fossil_"
	perfFossilPrefixUpper   = "perf_fossil`" // ASCII '_' (0x5F) + 1 == '`' (0x60)
	perfFossilLocalLibID    = "perf_fossil_lib_local"
	perfFossilUnionLibID    = "perf_fossil_lib_union"
	perfFossilSeriesS1ID    = "perf_fossil_series_s1"
	perfFossilSeriesUnionID = "perf_fossil_series_union"
	perfFossilBookS1ID      = "perf_fossil_book_s1"
	perfFossilBookS2ID      = "perf_fossil_book_s2"
	perfFossilBookS3ID      = "perf_fossil_book_s3"
	perfFossilBookS4ID      = "perf_fossil_book_s4"
	perfFossilBookS4S2ID    = "perf_fossil_book_s4_s2"
	perfFossilBookS4S3ID    = "perf_fossil_book_s4_s3"
	perfFossilColS5ID       = "perf_fossil_col_s5"
	perfFossilRLS5ID        = "perf_fossil_rl_s5"
	perfFossilKoboDevID     = "perf_fossil_kobo_dev"

	perfFossilS1FileID       = "local:perf_fossil/FossilSeries/Vol01.cbz"
	perfFossilS1LegacyMtime  = "2025-08-12T14:03:22.184920311Z"
	perfFossilS1AlignedMtime = "2025-08-12T14:03:22.184Z"
	perfFossilS1SHA1         = "f055110000000000000000000000000000000101"
	perfFossilS1Size         = int64(1048576)

	perfFossilS2FileID       = `local:C:\SynthVault\PerfFossil\Vol02.cbz`
	perfFossilS2LegacyMtime  = "2025-09-01T08:15:09.907654321Z"
	perfFossilS2AlignedMtime = "2025-09-01T08:15:09.907Z"
	perfFossilS2SHA1         = "f055110000000000000000000000000000000102"
	perfFossilS2Size         = int64(2097152)

	perfFossilS3FileID      = "local:perf_fossil/FossilSeries/Vol03.cbz"
	perfFossilS3LegacyMtime = "1970-01-01T00:00:00Z"
	perfFossilS3SHA1        = "f055110000000000000000000000000000000103"
	perfFossilS3Size        = int64(3145728)

	perfFossilS4FileID   = "union:perf_fossil/FossilSeries/Vol01.cbz"
	perfFossilS4S2FileID = "union:perf_fossil/FossilSeries/Vol02.cbz"
	perfFossilS4S3FileID = "union:perf_fossil/FossilSeries/Vol03.cbz"
)

type legacyAuxOptions struct {
	Enabled        bool
	UpgradePending bool
	BgmSubjects    int
	BgmRelations   int
	ExtmetaRows    int
}

type legacyDirtyGallerySeed struct {
	title           string
	titleJPN        string
	legacyNormTitle string
	legacyNormAlt   string
	legacyFTSText   string
	omitLegacyFTS   bool
}

var legacyDirtyGallerySeeds = []legacyDirtyGallerySeed{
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

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "perfseed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var options perfbench.Options
	var legacyOpts legacyAuxOptions
	var runHTTP bool
	var rounds int
	var outJSON, outMD string
	flags := flag.NewFlagSet("perfseed", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&options.Scale, "scale", "smoke", "fixture scale (smoke, medium, c1)")
	flags.Int64Var(&options.Seed, "seed", perfbench.DefaultSeed, "deterministic synthetic seed")
	flags.StringVar(&options.OutDir, "out-dir", "", "required new or empty fixture directory")
	flags.StringVar(&options.CacheDir, "cache-dir", "", "optional reusable fixture cache")
	flags.BoolVar(&options.Analyze, "analyze", false, "generate SQLite planner statistics")
	flags.StringVar(&options.WebDAVURL, "webdav-url", "", "optional loopback mock WebDAV base URL")
	flags.StringVar(&options.WebDAVUser, "webdav-user", "perfdav", "mock WebDAV username")
	flags.StringVar(&options.WebDAVPass, "webdav-pass", "perfdavpass", "mock WebDAV password")
	var legacyExtmetaRowsFlag int
	var extmetaRowsFlag int
	flags.BoolVar(&legacyOpts.Enabled, "with-legacy-aux-dbs", false, "generate legacy v5 Bangumi archive (without reverse relation index), v1 gallery_v1 sidecar, v3 main FTS versions, and pre-TSID upgrade gate state")
	flags.BoolVar(&legacyOpts.UpgradePending, "legacy-upgrade-pending", false, "place main DB into pending UpgradeMaintenanceGate state (short_id/sort_keys_v2/book_version_v2/FTS v3) and inject synthetic S1-S5 cross-platform boundary records")
	flags.IntVar(&legacyOpts.BgmSubjects, "legacy-bgm-subjects", 50000, "Bangumi subject count when --with-legacy-aux-dbs is set")
	flags.IntVar(&legacyOpts.BgmRelations, "legacy-bgm-relations", 50000, "Bangumi relation count when --with-legacy-aux-dbs is set")
	flags.IntVar(&legacyExtmetaRowsFlag, "legacy-extmeta-rows", defaultLegacyExtmetaRows, "gallery_v1 sidecar row count when --with-legacy-aux-dbs is set")
	flags.IntVar(&extmetaRowsFlag, "extmeta-rows", defaultLegacyExtmetaRows, "alias for --legacy-extmeta-rows (default 100001; overridable via PERFSEED_EXTMETA_ROWS)")
	flags.BoolVar(&runHTTP, "run-http-bench", false, "measure the fixture in both SQLite planner states")
	flags.IntVar(&rounds, "http-rounds", 5, "HTTP measurement rounds per cache and planner state")
	flags.StringVar(&outJSON, "out-json", "", "JSON report path (default out-dir/http-bench.json, or - for stdout)")
	flags.StringVar(&outMD, "out-md", "", "Markdown report path (default out-dir/http-bench.md, or - for stdout)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("unexpected positional arguments")
	}
	var sawLegacyExtmetaRows, sawExtmetaRows bool
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "legacy-extmeta-rows":
			sawLegacyExtmetaRows = true
		case "extmeta-rows":
			sawExtmetaRows = true
		}
	})
	switch {
	case sawLegacyExtmetaRows && sawExtmetaRows && legacyExtmetaRowsFlag != extmetaRowsFlag:
		return errors.New("--legacy-extmeta-rows and --extmeta-rows conflict with different values")
	case sawExtmetaRows:
		legacyOpts.ExtmetaRows = extmetaRowsFlag
	case sawLegacyExtmetaRows:
		legacyOpts.ExtmetaRows = legacyExtmetaRowsFlag
	default:
		legacyOpts.ExtmetaRows = defaultLegacyExtmetaRows
		if envRaw := strings.TrimSpace(os.Getenv(envExtmetaRowsKey)); envRaw != "" {
			parsed, pErr := strconv.Atoi(envRaw)
			if pErr != nil || parsed < 1 {
				return fmt.Errorf("%s must be a positive integer, got %q", envExtmetaRowsKey, envRaw)
			}
			legacyOpts.ExtmetaRows = parsed
		}
	}
	if runHTTP && rounds < 1 {
		return errors.New("--http-rounds must be positive")
	}
	if outJSON == "-" && outMD == "-" {
		return errors.New("only one HTTP report may use stdout")
	}
	if legacyOpts.Enabled {
		if legacyOpts.BgmSubjects < 1 {
			return errors.New("--legacy-bgm-subjects must be positive")
		}
		if legacyOpts.BgmRelations < 0 {
			return errors.New("--legacy-bgm-relations must be non-negative")
		}
		if legacyOpts.ExtmetaRows < 1 {
			return errors.New("--legacy-extmeta-rows / --extmeta-rows must be positive")
		}
	}
	start := time.Now()
	m, err := perfbench.Generate(ctx, options)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "Generated %s fixture in %s (%d visible series, %d books, %d duplicate Bangumi groups)\n",
		m.Scale, time.Since(start).Round(time.Millisecond), m.Counts.VisibleSeries, m.Counts.Books, m.Counts.DupBgmGroups)
	dataDir := filepath.Join(options.OutDir, m.DataDir)
	if legacyOpts.Enabled {
		auxStart := time.Now()
		actualRel, err := seedLegacyAuxDBs(ctx, dataDir, options.Seed, legacyOpts)
		if err != nil {
			return fmt.Errorf("seed legacy aux DBs: %w", err)
		}
		fmt.Fprintf(stderr, "Seeded legacy aux DBs in %s (bgm_subjects=%d, bgm_relations=%d, extmeta_rows=%d, main_fts=%s)\n",
			time.Since(auxStart).Round(time.Millisecond), legacyOpts.BgmSubjects, actualRel, legacyOpts.ExtmetaRows, legacyMainFTSVersion)
	}
	if legacyOpts.UpgradePending {
		pendStart := time.Now()
		if err := seedLegacyUpgradePendingMainDB(ctx, dataDir); err != nil {
			return fmt.Errorf("seed legacy upgrade-pending main DB: %w", err)
		}
		fmt.Fprintf(stderr, "Configured legacy upgrade-pending main DB with S1-S5 sentinels in %s\n",
			time.Since(pendStart).Round(time.Millisecond))
	}
	if !runHTTP {
		return nil
	}
	if outJSON == "" {
		outJSON = filepath.Join(options.OutDir, "http-bench.json")
	}
	if outMD == "" {
		outMD = filepath.Join(options.OutDir, "http-bench.md")
	}
	start = time.Now()
	report, benchErr := perfbench.RunHTTPBench(ctx, options.OutDir, rounds)
	jsonBytes, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return errors.Join(benchErr, err)
	}
	jsonErr := writeReport(stdout, outJSON, append(jsonBytes, '\n'))
	mdErr := writeReport(stdout, outMD, []byte(report.Markdown()))
	fmt.Fprintf(stderr, "Measured %d HTTP case states in %s\n", len(report.Results), time.Since(start).Round(time.Millisecond))
	return errors.Join(benchErr, jsonErr, mdErr)
}

func seedLegacyAuxDBs(ctx context.Context, dataDir string, seed int64, opts legacyAuxOptions) (int, error) {
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return 0, err
	}
	if resolved, evalErr := filepath.EvalSymlinks(absDir); evalErr == nil {
		absDir = resolved
	}
	absDir = filepath.Clean(absDir)

	// 1. Rebuild Bangumi archive at terms_schema_version='5' without idx_bgm_subject_relations_rel.
	bgmPath := filepath.Join(absDir, legacyBangumiDirName, legacyBangumiDBName)
	bgmFTSPath := filepath.Join(absDir, legacyBangumiDirName, legacyBangumiFTSName)
	for _, stale := range []string{bgmFTSPath, bgmFTSPath + "-wal", bgmFTSPath + "-shm"} {
		_ = os.Remove(stale)
	}
	actualRel, err := buildLegacyBangumiArchive(ctx, bgmPath, opts.BgmSubjects, opts.BgmRelations, seed)
	if err != nil {
		return 0, fmt.Errorf("build legacy bangumi archive: %w", err)
	}

	// 2. Build gallery_v1 upstream + legacy cjk_index_version='1' sidecar.
	upstreamPath := filepath.Join(absDir, legacyExtmetaDirName, "synth", "upstream.sqlite")
	sidecarPath := filepath.Join(absDir, legacyExtmetaDirName, legacyExtmetaSourceID+".index.db")
	upstreamSize, err := buildLegacyGalleryV1AndSidecar(ctx, upstreamPath, sidecarPath, opts.ExtmetaRows)
	if err != nil {
		return 0, fmt.Errorf("build legacy gallery_v1 sidecar: %w", err)
	}

	// 3. Register sidecar in main DB metadata_sources and dial back main FTS versions to "v3".
	mainPath := filepath.Join(absDir, legacyMainDBName)
	if err := patchMainDBForLegacyAux(ctx, mainPath, upstreamPath, sidecarPath, int64(opts.ExtmetaRows), upstreamSize); err != nil {
		return 0, fmt.Errorf("patch main DB for legacy aux DBs: %w", err)
	}

	return actualRel, nil
}

// buildLegacyBangumiArchive generates a synthetic v5 bangumi-archive.db without
// idx_bgm_subject_relations_rel so startup exercises preloadChildTankobonIDs
// and async two-phase upgrade without blocking the main thread.
func buildLegacyBangumiArchive(ctx context.Context, bgmPath string, subjects, relations int, seed int64) (int, error) {
	if err := os.MkdirAll(filepath.Dir(bgmPath), 0o700); err != nil {
		return 0, err
	}
	for _, stale := range []string{bgmPath, bgmPath + "-wal", bgmPath + "-shm"} {
		_ = os.Remove(stale)
	}

	db, err := sql.Open("sqlite", database.SQLiteFileURI(bgmPath, "mode=rwc&_pragma=busy_timeout(10000)"))
	if err != nil {
		return 0, err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
PRAGMA journal_mode = OFF;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
PRAGMA cache_size = -65536;
PRAGMA locking_mode = EXCLUSIVE;
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL,
  PRIMARY KEY(term_key, subject_id)
);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(subject_id, relation_type, related_subject_id)
);
`); err != nil {
		return 0, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	seriesCount := subjects / 2
	if seriesCount < 1 {
		seriesCount = 1
	}
	volCount := subjects - seriesCount

	if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE ordinal(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM ordinal WHERE n < ?
)
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status, release_date,
  total_volumes, total_episodes, score, rank, genres_json, tags_json, authors_json, aliases_json, isbn
)
SELECT 3000000 + n,
       1001,
       CASE WHEN n <= ? THEN 1 ELSE 0 END,
       0,
       printf('PerfArchive%016x%06d', ?, n),
       printf('合成图鉴%016x%06d', ?, n),
       '纯合成离线漫画资料。',
       'Perf Archive Press',
       'ENDED',
       '2020-01-01',
       CASE WHEN n <= ? THEN 1 ELSE NULL END,
       NULL,
       5.0 + (n % 50) / 10.0,
       n,
       '["Fantasy"]',
       '["perf-archive"]',
       '[]',
       '[]',
       ''
FROM ordinal`, subjects, seriesCount, seed, seed, seriesCount); err != nil {
		return 0, err
	}

	// Inject a few dirty Unicode series subjects so v5 -> v6 exercises _repair_ids.
	dirtyBgm := []struct {
		name   string
		nameCN string
	}{
		{"⿁火のランタン", "⿁火灯笼"},
		{"ｽﾀｰﾗｲﾄ星図", "星光图鉴"},
		{"あおそ\u3099ら物語", "青空物语"},
		{"Cafe\u0301 Lumie\u0300re", "咖啡馆故事"},
	}
	for i, d := range dirtyBgm {
		if i+1 > seriesCount {
			break
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE bgm_subjects SET name = ?, name_cn = ? WHERE id = ?`,
			d.name, d.nameCN, 3000000+i+1,
		); err != nil {
			return 0, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_terms(term_key, subject_id, is_primary)
SELECT lower(name), id, 1 FROM bgm_subjects WHERE is_series = 1
UNION ALL
SELECT name_cn, id, 1 FROM bgm_subjects WHERE is_series = 1;
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE INDEX idx_bgm_subject_relations_src ON bgm_subject_relations(subject_id, relation_type, sort_order);
`); err != nil {
		return 0, err
	}

	actualRel := 0
	if volCount > 0 && relations > 0 {
		maxPairs := int64(seriesCount) * int64(volCount)
		targetRel := int64(relations)
		if targetRel > maxPairs {
			targetRel = maxPairs
		}
		actualRel = int(targetRel)
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE rel_ord(k) AS (
  SELECT 0
  UNION ALL
  SELECT k + 1 FROM rel_ord WHERE k + 1 < ?
)
INSERT INTO bgm_subject_relations(subject_id, relation_type, related_subject_id, sort_order)
SELECT 3000001 + (k % ?),
       1003,
       3000001 + ? + (((k % ?) + (k / ?)) % ?),
       (k / ?) + 1
FROM rel_ord`, actualRel, seriesCount, seriesCount, seriesCount, seriesCount, volCount, seriesCount); err != nil {
			return 0, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key, value) VALUES
  ('dump_name', 'perfseed-legacy-v5'),
  ('import_format_version', '6'),
  ('terms_schema_version', ?),
  ('dump_created_at', ?),
  ('imported_at', ?),
  ('includes_nsfw', '1'),
  ('subject_count', ?),
  ('tankobon_relation_count', ?)`,
		legacyTermsSchemaVersion, legacyFixtureStamp, legacyFixtureStamp,
		strconv.Itoa(subjects), strconv.Itoa(actualRel),
	); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA locking_mode = NORMAL; PRAGMA journal_mode = DELETE;`)
	if err := os.Chmod(bgmPath, 0o600); err != nil {
		return 0, err
	}
	return actualRel, nil
}

// buildLegacyGalleryV1AndSidecar generates a SchemaGalleryV1 upstream database
// and matching cjk_index_version='1' sidecar in DELETE journal mode so runtime
// immutable=1 mounts and v1 -> v2 background upgrades work seamlessly.
func buildLegacyGalleryV1AndSidecar(ctx context.Context, upstreamPath, sidecarPath string, rowCount int) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(upstreamPath), 0o700); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(sidecarPath), 0o700); err != nil {
		return 0, err
	}
	for _, stale := range []string{
		upstreamPath, upstreamPath + "-wal", upstreamPath + "-shm",
		sidecarPath, sidecarPath + "-wal", sidecarPath + "-shm",
	} {
		_ = os.Remove(stale)
	}

	dirtyPositions := pickLegacyDirtyPositions(rowCount)

	upDB, err := sql.Open("sqlite", database.SQLiteFileURI(upstreamPath, "mode=rwc&_pragma=busy_timeout(10000)"))
	if err != nil {
		return 0, err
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
		return 0, err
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
		return 0, err
	}
	for gid, d := range dirtyPositions {
		if _, err := upTx.ExecContext(ctx, `UPDATE gallery SET title = ?, title_jpn = ? WHERE gid = ?`, d.title, d.titleJPN, gid); err != nil {
			_ = upTx.Rollback()
			_ = upDB.Close()
			return 0, err
		}
	}
	if _, err := upTx.ExecContext(ctx, `INSERT INTO gallery_meta(key, value) VALUES('schema', 'gallery_v1')`); err != nil {
		_ = upTx.Rollback()
		_ = upDB.Close()
		return 0, err
	}
	if err := upTx.Commit(); err != nil {
		_ = upDB.Close()
		return 0, err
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

	sideDB, err := sql.Open("sqlite", database.SQLiteFileURI(sidecarPath, "mode=rwc&_pragma=busy_timeout(10000)"))
	if err != nil {
		return 0, err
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
		return 0, err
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
		return 0, err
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
		return 0, err
	}
	for gid, d := range dirtyPositions {
		entryID := strconv.FormatInt(gid, 10)
		rawTitle := strings.TrimSpace(d.title)
		if rawTitle == "" {
			rawTitle = strings.TrimSpace(d.titleJPN)
		}
		if _, err := sideTx.ExecContext(ctx,
			`UPDATE ext_entries SET norm_title = ?, norm_alt = ?, raw_title = ? WHERE rowid = ?`,
			d.legacyNormTitle, d.legacyNormAlt, rawTitle, gid,
		); err != nil {
			_ = sideTx.Rollback()
			_ = sideDB.Close()
			return 0, err
		}
		if _, err := sideTx.ExecContext(ctx, `DELETE FROM ext_fts WHERE rowid = ?`, gid); err != nil {
			_ = sideTx.Rollback()
			_ = sideDB.Close()
			return 0, err
		}
		if !d.omitLegacyFTS && d.legacyFTSText != "" {
			if _, err := sideTx.ExecContext(ctx,
				`INSERT INTO ext_fts(rowid, entry_id, text) VALUES(?, ?, ?)`,
				gid, entryID, d.legacyFTSText,
			); err != nil {
				_ = sideTx.Rollback()
				_ = sideDB.Close()
				return 0, err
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
`, strconv.Itoa(rowCount), legacyCJKIndexVersion); err != nil {
		_ = sideTx.Rollback()
		_ = sideDB.Close()
		return 0, err
	}
	if err := sideTx.Commit(); err != nil {
		_ = sideDB.Close()
		return 0, err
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

func pickLegacyDirtyPositions(rowCount int) map[int64]legacyDirtyGallerySeed {
	out := make(map[int64]legacyDirtyGallerySeed, len(legacyDirtyGallerySeeds))
	if rowCount <= 0 {
		return out
	}
	if rowCount <= len(legacyDirtyGallerySeeds) {
		for i := 0; i < rowCount; i++ {
			out[int64(i+1)] = legacyDirtyGallerySeeds[i]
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
	for i, d := range legacyDirtyGallerySeeds {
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
		out[pos] = d
	}
	return out
}

func patchMainDBForLegacyAux(
	ctx context.Context,
	mainPath, upstreamPath, sidecarPath string,
	entryCount, fileSize int64,
) error {
	db, err := sql.Open("sqlite", database.SQLiteFileURI(mainPath, "mode=rw&_txlock=immediate&_pragma=busy_timeout(10000)"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	hasTitleMode := false
	if rows, qErr := tx.QueryContext(ctx, `PRAGMA table_info(metadata_sources)`); qErr == nil {
		defer rows.Close()
		for rows.Next() {
			var cid, notNull, pk int
			var name, colType string
			var dflt sql.NullString
			if rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk) == nil && strings.EqualFold(name, "title_mode") {
				hasTitleMode = true
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
	}

	if hasTitleMode {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO metadata_sources(
  id, repo_id, source_key, kind, schema_type, name, description,
  download_url, manifest_url, release_api_url, asset_name, compression,
  local_path, sidecar_path, tag_dict_source_id, tag_display_mode, nsfw_rule, auto_update,
  online_api_url, online_enabled, import_covers, import_covers_auto,
  enabled, ready, entry_count, file_size,
  remote_etag, remote_last_mod, remote_updated_at, local_sha256,
  last_checked_at, last_updated_at, last_error, created_at, updated_at, title_mode
) VALUES(
  ?, '', ?, 'offline_sqlite', 'gallery_v1', ?, 'Synthetic legacy v1 gallery_v1 sidecar for migration verification',
  '', '', '', '', '',
  ?, ?, '', 'zh', 'non_h_safe', 'manual',
  '', 0, 0, 0,
  1, 1, ?, ?,
  '', '', '', '',
  ?, ?, '', ?, ?, 'zh_clean'
)
ON CONFLICT(id) DO UPDATE SET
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
  updated_at = excluded.updated_at,
  title_mode = excluded.title_mode`,
			legacyExtmetaSourceID, legacyExtmetaSourceID, legacyExtmetaSourceName,
			upstreamPath, sidecarPath, entryCount, fileSize, now, now, now, now,
		); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO metadata_sources(
  id, repo_id, source_key, kind, schema_type, name, description,
  download_url, manifest_url, release_api_url, asset_name, compression,
  local_path, sidecar_path, tag_dict_source_id, tag_display_mode, nsfw_rule, auto_update,
  online_api_url, online_enabled, import_covers, import_covers_auto,
  enabled, ready, entry_count, file_size,
  remote_etag, remote_last_mod, remote_updated_at, local_sha256,
  last_checked_at, last_updated_at, last_error, created_at, updated_at
) VALUES(
  ?, '', ?, 'offline_sqlite', 'gallery_v1', ?, 'Synthetic legacy v1 gallery_v1 sidecar for migration verification',
  '', '', '', '', '',
  ?, ?, '', 'zh', 'non_h_safe', 'manual',
  '', 0, 0, 0,
  1, 1, ?, ?,
  '', '', '', '',
  ?, ?, '', ?, ?
)
ON CONFLICT(id) DO UPDATE SET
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
  updated_at = excluded.updated_at`,
			legacyExtmetaSourceID, legacyExtmetaSourceID, legacyExtmetaSourceName,
			upstreamPath, sidecarPath, entryCount, fileSize, now, now, now, now,
		); err != nil {
			return err
		}
	}

	// Seed 1 synthetic legacy collection & readlist with empty short_id so
	// UpgradeMaintenanceGate backfills all 5 short_id tables (libraries, series,
	// books, collections, readlists) and canaryprep verify --expect-upgraded
	// exercises the full 5-table contract.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO collections(id, short_id, user_id, name, ordered, created_at, updated_at)
VALUES('perf-legacy-collection', '', ?, 'Perf Legacy Collection', 0, ?, ?)
ON CONFLICT(id) DO UPDATE SET short_id = '', updated_at = excluded.updated_at`,
		database.PrimaryAdminUserID, now, now,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO readlists(id, short_id, user_id, name, summary, ordered, created_at, updated_at)
VALUES('perf-legacy-readlist', '', ?, 'Perf Legacy ReadList', 'Synthetic legacy readlist for upgrade verification', 1, ?, ?)
ON CONFLICT(id) DO UPDATE SET short_id = '', updated_at = excluded.updated_at`,
		database.PrimaryAdminUserID, now, now,
	); err != nil {
		return err
	}

	// Reset UpgradeMaintenanceGate completion markers so startup runs the full
	// fused 5-table TSID + two-tier sort-key + book_version_v2 + FTS v4 upgrade
	// (matching canaryprep prepare).
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM settings WHERE key IN (?, ?, ?)`,
		shortIDReadySettingKey, seriesSortKeysV2SettingKey, bookVersionV2SettingKey,
	); err != nil {
		return err
	}

	for _, kv := range [][2]string{
		{"search_fts_series_version", legacyMainFTSVersion},
		{"search_fts_books_version", legacyMainFTSVersion},
		{"update_check_enabled", "false"},
		{"kobo_auto_preconvert_enabled", "false"},
	} {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES(?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			kv[0], kv[1], now,
		); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return nil
}

func makePerfFossilSolidPNG() ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 0x22, G: 0x77, B: 0x55, A: 0xFF})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func perfFossilBookVersion(fileID, name string, size int64, sha1, modTime string) string {
	format := "zip"
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasSuffix(lower, ".epub") {
		format = "epub"
	}
	return fmt.Sprintf("%s:%s:%d:%s:%s", fileID, format, size, sha1, modTime)
}

func perfSHA256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// seedLegacyUpgradePendingMainDB places the synthetic main DB into a pending
// UpgradeMaintenanceGate state (resetting short_id_v1_ready, series_sort_keys_v2,
// book_version_v2_ready, and main FTS versions to v3) and injects synthetic S1-S5
// cross-platform boundary sentinels using plain INSERTs (zero REPLACE INTO so
// global_stats_rollup triggers remain zero-drift).
func seedLegacyUpgradePendingMainDB(ctx context.Context, dataDir string) error {
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if resolved, evalErr := filepath.EvalSymlinks(absDir); evalErr == nil {
		absDir = resolved
	}
	absDir = filepath.Clean(absDir)

	pngBytes, err := makePerfFossilSolidPNG()
	if err != nil {
		return fmt.Errorf("encode sentinel PNG: %w", err)
	}
	pngLen := int64(len(pngBytes))

	mainPath := filepath.Join(absDir, legacyMainDBName)
	db, err := sql.Open("sqlite", database.SQLiteFileURI(mainPath, "mode=rw&_txlock=immediate&_pragma=busy_timeout(10000)"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Clean any prior perf_fossil_* sentinels in child-to-parent FK order.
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
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+step.table+` WHERE `+step.col+` >= ? AND `+step.col+` < ?`, //nolint:gosec // G202: step.table/col come from hardcoded cleanupSteps slice
			perfFossilPrefix, perfFossilPrefixUpper,
		); err != nil {
			return fmt.Errorf("clean sentinel %s: %w", step.table, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
VALUES
  (?, 'Perf Fossil Local', 'local', 'local:perf_fossil_root', '/perf-fossil/local', 1, ?, ?),
  (?, 'Perf Fossil Union', 'union', 'union:perf_fossil_union', '', 1, ?, ?)`,
		perfFossilLocalLibID, now, now,
		perfFossilUnionLibID, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel libraries: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES
  (?, ?, 'perf_fossil_cid_s1', 'Perf Fossil Chronicles', 'Perf Fossil Chronicles', 3, ?, ?, 'perf_fossil_scan'),
  (?, ?, 'perf_fossil_cid_union', 'Perf Fossil Chronicles', 'Perf Fossil Chronicles', 3, ?, ?, 'perf_fossil_scan')`,
		perfFossilSeriesS1ID, perfFossilLocalLibID, now, now,
		perfFossilSeriesUnionID, perfFossilUnionLibID, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel series: %w", err)
	}

	s1LegacyVer := perfFossilBookVersion(perfFossilS1FileID, "Vol01.cbz", perfFossilS1Size, perfFossilS1SHA1, perfFossilS1LegacyMtime)
	s2LegacyVer := perfFossilBookVersion(perfFossilS2FileID, "Vol02.cbz", perfFossilS2Size, perfFossilS2SHA1, perfFossilS2LegacyMtime)
	s3LegacyVer := perfFossilBookVersion(perfFossilS3FileID, "Vol03.cbz", perfFossilS3Size, perfFossilS3SHA1, perfFossilS3LegacyMtime)

	// S1 (nanosecond across 5 derived tables), S2 (Windows drive colon), S3 (1970 epoch),
	// and S4 (union books with NULL file_modified_at & missing zip_indexes to test resurrection).
	if _, err := tx.ExecContext(ctx, `
INSERT INTO books(
  id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1,
  file_modified_at, number_sort, created_at, updated_at, seen_scan_id, epub_layout_version
) VALUES
  (?, ?, ?, ?, 'perf_fossil_cid_s1', 'Vol01.cbz', ?, '', ?, ?, 1, ?, ?, 'perf_fossil_scan', ?),
  (?, ?, ?, ?, 'perf_fossil_cid_s1', 'Vol02.cbz', ?, '', ?, ?, 2, ?, ?, 'perf_fossil_scan', ''),
  (?, ?, ?, ?, 'perf_fossil_cid_s1', 'Vol03.cbz', ?, '', ?, ?, 3, ?, ?, 'perf_fossil_scan', ''),
  (?, ?, ?, ?, 'perf_fossil_cid_union', 'Vol01.cbz', ?, '', ?, NULL, 1, ?, ?, 'perf_fossil_scan', ''),
  (?, ?, ?, ?, 'perf_fossil_cid_union', 'Vol02.cbz', ?, '', ?, NULL, 2, ?, ?, 'perf_fossil_scan', ''),
  (?, ?, ?, ?, 'perf_fossil_cid_union', 'Vol03.cbz', ?, '', ?, NULL, 3, ?, ?, 'perf_fossil_scan', '')`,
		perfFossilBookS1ID, perfFossilSeriesS1ID, perfFossilLocalLibID, perfFossilS1FileID, perfFossilS1Size, perfFossilS1SHA1, perfFossilS1LegacyMtime, now, now, s1LegacyVer,
		perfFossilBookS2ID, perfFossilSeriesS1ID, perfFossilLocalLibID, perfFossilS2FileID, perfFossilS2Size, perfFossilS2SHA1, perfFossilS2LegacyMtime, now, now,
		perfFossilBookS3ID, perfFossilSeriesS1ID, perfFossilLocalLibID, perfFossilS3FileID, perfFossilS3Size, perfFossilS3SHA1, perfFossilS3LegacyMtime, now, now,
		perfFossilBookS4ID, perfFossilSeriesUnionID, perfFossilUnionLibID, perfFossilS4FileID, perfFossilS1Size, perfFossilS1SHA1, now, now,
		perfFossilBookS4S2ID, perfFossilSeriesUnionID, perfFossilUnionLibID, perfFossilS4S2FileID, perfFossilS2Size, perfFossilS2SHA1, now, now,
		perfFossilBookS4S3ID, perfFossilSeriesUnionID, perfFossilUnionLibID, perfFossilS4S3FileID, perfFossilS3Size, perfFossilS3SHA1, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel books: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO series_thumbnails(
  series_id, source_book_id, source_version, path, media_type, width, height, size,
  generation_duration_ns, created_at, updated_at
) VALUES(?, ?, ?, 'perf_fossil_series_s1.png', 'image/png', 1, 1, ?, 1, ?, ?)`,
		perfFossilSeriesS1ID, perfFossilBookS1ID, s1LegacyVer, pngLen, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel series_thumbnails: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_thumbnails(
  book_id, source_version, path, media_type, width, height, size,
  generation_duration_ns, created_at, updated_at
) VALUES
  (?, ?, 'perf_fossil_book_s1.png', 'image/png', 1, 1, ?, 1, ?, ?),
  (?, ?, 'perf_fossil_book_s2.png', 'image/png', 1, 1, ?, 1, ?, ?),
  (?, ?, 'perf_fossil_book_s3.png', 'image/png', 1, 1, ?, 1, ?, ?)`,
		perfFossilBookS1ID, s1LegacyVer, pngLen, now, now,
		perfFossilBookS2ID, s2LegacyVer, pngLen, now, now,
		perfFossilBookS3ID, s3LegacyVer, pngLen, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel book_thumbnails: %w", err)
	}

	minimalIndexJSON := fmt.Sprintf(`[{"number":1,"name":"001.png","mediaType":"image/png","size":%d}]`, pngLen)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at)
VALUES
  (?, ?, 1, ?, 1, ?, ?),
  (?, ?, 1, ?, 1, ?, ?),
  (?, ?, 1, ?, 1, ?, ?)`,
		perfFossilBookS1ID, s1LegacyVer, minimalIndexJSON, now, now,
		perfFossilBookS2ID, s2LegacyVer, minimalIndexJSON, now, now,
		perfFossilBookS3ID, s3LegacyVer, minimalIndexJSON, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel zip_indexes: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_metadata(
  book_id, title, cover_source, comicinfo_version, comicinfo_status, updated_at
) VALUES(?, 'Perf Fossil Vol 01', 'book', ?, 'parsed', ?)`,
		perfFossilBookS1ID, s1LegacyVer, now,
	); err != nil {
		return fmt.Errorf("insert sentinel book_metadata: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at)
VALUES(?, ?, 1, ?)`, perfFossilUnionLibID, perfFossilLocalLibID, now); err != nil {
		return fmt.Errorf("insert sentinel union_layers: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO union_series_sources(union_series_id, priority, source_series_id, source_library_id)
VALUES(?, 1, ?, ?)`, perfFossilSeriesUnionID, perfFossilSeriesS1ID, perfFossilLocalLibID); err != nil {
		return fmt.Errorf("insert sentinel union_series_sources: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id, source_size)
VALUES
  (?, 1, ?, ?, ?),
  (?, 1, ?, ?, ?),
  (?, 1, ?, ?, ?)`,
		perfFossilBookS4ID, perfFossilBookS1ID, perfFossilLocalLibID, perfFossilS1Size,
		perfFossilBookS4S2ID, perfFossilBookS2ID, perfFossilLocalLibID, perfFossilS2Size,
		perfFossilBookS4S3ID, perfFossilBookS3ID, perfFossilLocalLibID, perfFossilS3Size,
	); err != nil {
		return fmt.Errorf("insert sentinel union_book_sources: %w", err)
	}

	// S5: Admin user assets (progress, collection, readlist, Kobo device & entitlement).
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at)
VALUES
  (?, ?, ?, 0, 12, ?, NULL, ?),
  (?, ?, ?, 1, 1, ?, ?, ?)`,
		database.PrimaryAdminUserID, perfFossilBookS1ID, perfFossilSeriesS1ID, now, now,
		database.PrimaryAdminUserID, perfFossilBookS2ID, perfFossilSeriesS1ID, now, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel book_read_progress: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO collections(id, short_id, user_id, name, ordered, created_at, updated_at)
VALUES(?, '', ?, 'Perf Fossil Collection', 0, ?, ?)`,
		perfFossilColS5ID, database.PrimaryAdminUserID, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel collections: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id, series_id, position)
VALUES(?, ?, 0)`, perfFossilColS5ID, perfFossilSeriesUnionID); err != nil {
		return fmt.Errorf("insert sentinel collection_series: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO readlists(id, short_id, user_id, name, summary, ordered, created_at, updated_at)
VALUES(?, '', ?, 'Perf Fossil ReadList', 'Synthetic boundary sentinel readlist', 1, ?, ?)`,
		perfFossilRLS5ID, database.PrimaryAdminUserID, now, now,
	); err != nil {
		return fmt.Errorf("insert sentinel readlists: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id, book_id, position)
VALUES(?, ?, 0)`, perfFossilRLS5ID, perfFossilBookS4ID); err != nil {
		return fmt.Errorf("insert sentinel readlist_books: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO kobo_devices(id, user_id, name, token_hash, token_preview, created_at, updated_at)
VALUES(?, ?, 'Perf Fossil Kobo', ?, 'foss...', 1700000000, 1700000000)`,
		perfFossilKoboDevID, database.PrimaryAdminUserID, perfSHA256Hex("perf_fossil_kobo_token_placeholder"),
	); err != nil {
		return fmt.Errorf("insert sentinel kobo_devices: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO kobo_device_entitlements(device_id, item_type, item_id, revision, is_removed, updated_at)
VALUES(?, 'comic', ?, 'perf_fossil_rev_1', 0, 1700000000)`,
		perfFossilKoboDevID, perfFossilBookS1ID,
	); err != nil {
		return fmt.Errorf("insert sentinel kobo_device_entitlements: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM settings WHERE key IN (?, ?, ?)`,
		shortIDReadySettingKey, seriesSortKeysV2SettingKey, bookVersionV2SettingKey,
	); err != nil {
		return err
	}
	for _, kv := range [][2]string{
		{"search_fts_series_version", legacyMainFTSVersion},
		{"search_fts_books_version", legacyMainFTSVersion},
		{"update_check_enabled", "false"},
		{"kobo_auto_preconvert_enabled", "false"},
	} {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES(?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			kv[0], kv[1], now,
		); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)

	thumbFiles := []string{
		filepath.Join(absDir, "thumbnails", "series", "perf_fossil_series_s1.png"),
		filepath.Join(absDir, "book-thumbnails", "perf_fossil_book_s1.png"),
		filepath.Join(absDir, "book-thumbnails", "perf_fossil_book_s2.png"),
		filepath.Join(absDir, "book-thumbnails", "perf_fossil_book_s3.png"),
	}
	for _, dst := range thumbFiles {
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return fmt.Errorf("mkdir sentinel thumbnail dir: %w", err)
		}
		if err := os.WriteFile(dst, pngBytes, 0o600); err != nil {
			return fmt.Errorf("write sentinel thumbnail %s: %w", filepath.Base(dst), err)
		}
	}
	return nil
}

func writeReport(stdout io.Writer, path string, data []byte) error {
	if path == "-" {
		_, err := stdout.Write(data)
		return err
	}
	// Exclusive creation also prevents a report path from clobbering a fixture artifact.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
