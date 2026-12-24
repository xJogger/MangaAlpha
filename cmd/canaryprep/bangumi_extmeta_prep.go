package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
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

type fallbackExtmetaSource struct {
	id           string
	name         string
	schemaType   string
	upstreamPath string
	sidecarPath  string
	entryCount   int64
	fileSize     int64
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

// rollbackBangumiArchive dials terms_schema_version back to "5" and drops the reverse
// relation index so startup must exercise preloadChildTankobonIDs and recreate
// idx_bgm_subject_relations_rel without correlated subqueries. INVARIANT(§2.8)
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
