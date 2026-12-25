package main

// INVARIANT(§2.9)

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
)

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

	if ok, _ := tableExists(ctx, tx, "gdrive_accounts"); ok {
		cols, cErr := tableColumnSet(ctx, tx, "gdrive_accounts")
		if cErr != nil {
			return res, cErr
		}
		if err := updateDynamicTx(ctx, tx, "gdrive_accounts", cols, []colVal{
			{"client_id", ""},
			{"client_secret", ""},
			{"token_json", ""},
			{"email", ""},
		}, ""); err != nil {
			return res, fmt.Errorf("sanitize gdrive_accounts: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "gdrive_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "remote_accounts"); ok {
		cols, cErr := tableColumnSet(ctx, tx, "remote_accounts")
		if cErr != nil {
			return res, cErr
		}
		if err := updateDynamicTx(ctx, tx, "remote_accounts", cols, []colVal{
			{"base_url", "http://127.0.0.1:1/disabled"},
			{"username", ""},
			{"secret", ""},
			{"push_progress", 0},
		}, ""); err != nil {
			return res, fmt.Errorf("sanitize remote_accounts: %w", err)
		}
		res.sanitizedTables = append(res.sanitizedTables, "remote_accounts")
	}

	if ok, _ := tableExists(ctx, tx, "libraries"); ok {
		cols, cErr := tableColumnSet(ctx, tx, "libraries")
		if cErr != nil {
			return res, cErr
		}
		if cols["crypt_password"] || cols["crypt_password2"] {
			if err := updateDynamicTx(ctx, tx, "libraries", cols, []colVal{
				{"crypt_password", ""},
				{"crypt_password2", ""},
			}, ""); err != nil {
				return res, fmt.Errorf("sanitize libraries crypt passwords: %w", err)
			}
			res.sanitizedTables = append(res.sanitizedTables, "libraries(crypt)")
		}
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
	// Regenerate an independent sandbox instance_identity_id whenever the table exists
	// so the cloned sandbox never shares the production server's mount identity UUID.
	sandboxInstanceID, err := database.NewUUIDv4()
	if err != nil {
		return fmt.Errorf("generate sandbox instance_identity_id: %w", err)
	}
	upserts := [][2]string{
		{"update_check_enabled", "false"},
		{"kobo_auto_preconvert_enabled", "false"},
		{"show_nsfw", "true"},
		{database.SettingInstanceIdentityID, sandboxInstanceID},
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
