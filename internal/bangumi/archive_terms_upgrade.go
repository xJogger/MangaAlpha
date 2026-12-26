package bangumi

// INVARIANT(§2.8, §5.16)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
)

// WaitForBackgroundTasks waits until any active background local schema upgrade
// and companion FTS build have completed (or ctx is canceled). Returns nil
// immediately when no background tasks are active.
func (a *ArchiveIndex) WaitForBackgroundTasks(ctx context.Context) error {
	if a == nil {
		return nil
	}
	for {
		a.mu.RLock()
		upCh := a.upgradeDoneCh
		ftsCh := a.ftsDoneCh
		biCh := a.biEncDoneCh
		a.mu.RUnlock()

		if upCh != nil {
			select {
			case <-upCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if ftsCh != nil {
			select {
			case <-ftsCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if biCh != nil {
			select {
			case <-biCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		// Re-check in case a completed local upgrade scheduled a companion FTS or bi-encoder build.
		a.mu.RLock()
		nextUp := a.upgradeDoneCh
		nextFTS := a.ftsDoneCh
		nextBi := a.biEncDoneCh
		a.mu.RUnlock()
		if nextUp == upCh && nextFTS == ftsCh && nextBi == biCh {
			return nil
		}
	}
}

// HasPendingStartupUpgrade reports whether a local archive schema/terms/index
// upgrade or companion FTS build scheduled by mountAndScheduleUpgradeIfNeeded
// is still running. Routine warm restarts mount an up-to-date companion FTS DB
// synchronously without creating ftsDoneCh; routine online archive updates
// (CheckAndUpdate / ImportArchiveZip) never trigger this during startup.
func (a *ArchiveIndex) HasPendingStartupUpgrade() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.upgradeDoneCh != nil {
		select {
		case <-a.upgradeDoneCh:
		default:
			return true
		}
	}
	if a.ftsDoneCh != nil {
		select {
		case <-a.ftsDoneCh:
		default:
			return true
		}
	}
	return false
}

// waitUpgradeAndFTS waits strictly for local archive schema/terms upgrades and
// companion FTS builds without blocking on the pure-memory bi-encoder build.
func (a *ArchiveIndex) waitUpgradeAndFTS(ctx context.Context) error {
	if a == nil {
		return nil
	}
	for {
		a.mu.RLock()
		upCh := a.upgradeDoneCh
		ftsCh := a.ftsDoneCh
		a.mu.RUnlock()

		if upCh != nil {
			select {
			case <-upCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if ftsCh != nil {
			select {
			case <-ftsCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		// Re-check in case a completed local upgrade scheduled a companion FTS build.
		a.mu.RLock()
		nextUp := a.upgradeDoneCh
		nextFTS := a.ftsDoneCh
		a.mu.RUnlock()
		if nextUp == upCh && nextFTS == ftsCh {
			return nil
		}
	}
}

// WaitStartupUpgrade waits until any startup-mounted local archive upgrade
// and companion FTS build complete (or ctx is canceled). It intentionally does
// not wait on biEncDoneCh so UpgradeMaintenanceGate (HTTP 503) is never delayed
// by background bi-encoder indexing.
func (a *ArchiveIndex) WaitStartupUpgrade(ctx context.Context) error {
	return a.waitUpgradeAndFTS(ctx)
}

func (a *ArchiveIndex) cancelAndWaitLocalUpgradeOnly() {
	a.mu.Lock()
	cancel := a.upgradeCancel
	a.upgradeCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.upgradeWg.Wait()
}

func (a *ArchiveIndex) cancelAndWaitLocalUpgrade() {
	a.cancelAndWaitLocalUpgradeOnly()
	a.cancelAndWaitBiEncoder()
}

func insertSubjectTerms(
	ctx context.Context,
	termStmt *sql.Stmt,
	subjectID int64,
	nameCN string,
	name string,
	aliases []database.AlternateTitle,
) error {
	insertRaw := func(raw string, primary int) error {
		k := NormalizeMatchKey(raw)
		if k == "" {
			return nil
		}
		if _, err := termStmt.ExecContext(ctx, k, subjectID, primary); err != nil {
			return err
		}
		simp := ToSimplified(raw)
		for _, derived := range []string{
			editionRe.ReplaceAllString(simp, " "),
			stripTrailingParens(simp),
			editionRe.ReplaceAllString(stripTrailingParens(simp), " "),
		} {
			dk := NormalizeMatchKey(derived)
			if dk != "" && dk != k && len([]rune(dk)) >= 2 {
				if _, err := termStmt.ExecContext(ctx, dk, subjectID, 0); err != nil {
					return err
				}
			}
		}
		if key := crossTitleKey(simp); key != "" && key != k {
			if _, err := termStmt.ExecContext(ctx, key, subjectID, primary); err != nil {
				return err
			}
		}
		if rk := romanFoldTitleKey(simp); rk != "" && rk != k {
			if _, err := termStmt.ExecContext(ctx, rk, subjectID, primary); err != nil {
				return err
			}
		}
		return nil
	}
	if err := insertRaw(nameCN, 1); err != nil {
		return err
	}
	if err := insertRaw(name, 1); err != nil {
		return err
	}
	for _, alt := range aliases {
		rawTitle := strings.TrimSpace(alt.Title)
		parts := SplitSafeAliases(rawTitle)
		if len(parts) == 0 {
			parts = []string{rawTitle}
		}
		if len(parts) > 1 && strings.Contains(rawTitle, "、") {
			if err := insertRaw(rawTitle, 0); err != nil {
				return err
			}
		}
		for _, part := range parts {
			if err := insertRaw(part, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

type sqlQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const createRelReverseIndexSQL = `CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_rel
  ON bgm_subject_relations(relation_type, related_subject_id, subject_id)`

type archiveCapabilities struct {
	hasNSFWCol          bool
	hasISBNCol          bool
	hasRelTable         bool
	hasRelRevIdx        bool
	hasTotalEpisodesCol bool
}

type archiveTermSource struct {
	id          int64
	name        string
	nameCN      string
	aliasesJSON string
}

// preloadChildTankobonIDs loads all child tankobon subject IDs (relation_type=1003
// whose parent subject has is_series=1) in a single O(R) linear pass without any
// correlated EXISTS subquery. INVARIANT(§2.8)
func preloadChildTankobonIDs(ctx context.Context, q sqlQueryer) (map[int64]struct{}, bool, error) {
	var relExists int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name='bgm_subject_relations'`).Scan(&relExists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if relExists != 1 {
		return nil, false, nil
	}
	rows, err := q.QueryContext(ctx, `
SELECT r.related_subject_id
FROM bgm_subject_relations r
JOIN bgm_subjects p ON p.id = r.subject_id
WHERE r.relation_type = 1003 AND coalesce(p.is_series, 0) = 1`)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()

	childTankobons := make(map[int64]struct{})
	rowCount := 0
	for rows.Next() {
		rowCount++
		if rowCount%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, true, err
			}
		}
		var cid int64
		if err := rows.Scan(&cid); err != nil {
			return nil, true, err
		}
		if cid > 0 {
			childTankobons[cid] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	return childTankobons, true, nil
}

func subjectNeedsUnicodeRepair(name, nameCN, aliasesJSON string) bool {
	if cjk.NeedsUnicodeRepair(name) ||
		cjk.NeedsUnicodeRepair(nameCN) ||
		cjk.NeedsUnicodeRepair(aliasesJSON) {
		return true
	}
	if strings.Contains(aliasesJSON, `\u`) {
		var aliases []database.AlternateTitle
		if json.Unmarshal([]byte(aliasesJSON), &aliases) == nil {
			for _, alt := range aliases {
				if cjk.NeedsUnicodeRepair(alt.Title) {
					return true
				}
			}
		}
	}
	return false
}

// scanTermSources scans non-child-tankobon subjects using the shared O(R)
// preloadChildTankobonIDs helper and in-memory filtering (zero correlated subqueries). INVARIANT(§2.8)
func scanTermSources(ctx context.Context, q sqlQueryer, dirtyOnly bool) ([]archiveTermSource, bool, error) {
	childTankobons, hasRel, err := preloadChildTankobonIDs(ctx, q)
	if err != nil {
		return nil, false, err
	}
	query := `SELECT id, 0, name, name_cn, aliases_json FROM bgm_subjects`
	if hasRel {
		query = `SELECT id, coalesce(is_series, 0), name, name_cn, aliases_json FROM bgm_subjects`
	}
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, hasRel, err
	}
	defer rows.Close()

	var out []archiveTermSource
	rowCount := 0
	for rows.Next() {
		rowCount++
		if rowCount%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, hasRel, err
			}
		}
		var (
			item     archiveTermSource
			isSeries int
		)
		if err := rows.Scan(&item.id, &isSeries, &item.name, &item.nameCN, &item.aliasesJSON); err != nil {
			return nil, hasRel, err
		}
		if isSeries == 0 {
			if _, isChild := childTankobons[item.id]; isChild {
				continue
			}
		}
		if dirtyOnly && !subjectNeedsUnicodeRepair(item.name, item.nameCN, item.aliasesJSON) {
			continue
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, hasRel, err
	}
	return out, hasRel, nil
}

func archiveNeedsLocalUpgrade(schemaVer string, caps archiveCapabilities, backfill map[string]int64) bool {
	return schemaVer != currentTermsSchemaVersion ||
		!caps.hasNSFWCol ||
		!caps.hasISBNCol ||
		!caps.hasRelTable ||
		(caps.hasRelTable && !caps.hasRelRevIdx) ||
		len(backfill) > 0
}

func (a *ArchiveIndex) upgradeExistingIndexIfNeeded() {
	a.mu.RLock()
	if a.closed {
		a.mu.RUnlock()
		return
	}
	a.mu.RUnlock()
	if _, err := os.Stat(a.dbPath); err != nil {
		return
	}
	a.cancelAndWaitLocalUpgrade()

	checkDB, meta, caps, _, _, backfill, ok := openArchiveReadOnlySnapshot(a.dbPath, a.logger)
	if !ok {
		return
	}
	_ = checkDB.Close()

	schemaVer := meta["terms_schema_version"]
	if !archiveNeedsLocalUpgrade(schemaVer, caps, backfill) {
		return
	}
	sig, dumpDigest, isReady := a.executeLocalUpgradeTwoPhase(context.Background(), schemaVer, caps, backfill)
	if isReady {
		a.syncCompanionFTSAsync(sig, dumpDigest)
		a.syncBiEncoderAsync(sig)
	}
}

func inspectArchiveCapabilities(db sqlQueryer) archiveCapabilities {
	var caps archiveCapabilities
	if cRows, err := db.QueryContext(context.Background(), `PRAGMA table_info(bgm_subjects)`); err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var cid, notNull, pk int
			var cName, cType string
			var dflt sql.NullString
			if cRows.Scan(&cid, &cName, &cType, &notNull, &dflt, &pk) == nil {
				switch strings.ToLower(strings.TrimSpace(cName)) {
				case "is_nsfw":
					caps.hasNSFWCol = true
				case "isbn":
					caps.hasISBNCol = true
				case "total_episodes":
					caps.hasTotalEpisodesCol = true
				}
			}
		}
		_ = cRows.Err()
		_ = cRows.Close()
	}
	if sRows, err := db.QueryContext(context.Background(), `
SELECT type, name FROM sqlite_master
WHERE (type='table' AND name='bgm_subject_relations')
   OR (type='index' AND name='idx_bgm_subject_relations_rel')`); err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var objType, objName string
			if sRows.Scan(&objType, &objName) == nil {
				if objType == "table" && objName == "bgm_subject_relations" {
					caps.hasRelTable = true
				} else if objType == "index" && objName == "idx_bgm_subject_relations_rel" {
					caps.hasRelRevIdx = true
				}
			}
		}
		_ = sRows.Err()
		_ = sRows.Close()
	}
	return caps
}

func upgradeArchiveRelationsSchema(ctx context.Context, db *sql.DB, addISBN, addRelTable bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := upgradeArchiveRelationsSchemaTx(ctx, tx, addISBN, addRelTable); err != nil {
		return err
	}
	return tx.Commit()
}

func upgradeArchiveRelationsSchemaTx(ctx context.Context, tx *sql.Tx, addISBN, addRelTable bool) error {
	if addISBN {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE bgm_subjects ADD COLUMN isbn TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if addRelTable {
		if _, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_src
  ON bgm_subject_relations(subject_id, relation_type, sort_order);
`+createRelReverseIndexSQL+`;`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value)
SELECT ?, count(*) FROM bgm_subject_relations WHERE relation_type=?
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, archiveTankobonCountKey, relationTypeTankobon); err != nil {
			return err
		}
	}
	return nil
}

func upgradeArchiveTerms(ctx context.Context, db *sql.DB, addNSFW, rebuild bool, prevSchemaVer string) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	count, err := upgradeArchiveTermsTx(ctx, tx, addNSFW, rebuild, prevSchemaVer, nil, false)
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

func upgradeArchiveTermsTx(
	ctx context.Context,
	tx *sql.Tx,
	addNSFW, rebuild bool,
	prevSchemaVer string,
	precomputedDirty []archiveTermSource,
	hasPrecomputed bool,
) (int, error) {
	if addNSFW {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE bgm_subjects ADD COLUMN is_nsfw INTEGER NOT NULL DEFAULT 0`); err != nil {
			return 0, err
		}
	}
	if !rebuild {
		return 0, nil
	}

	// Incremental v5 -> v6 Unicode repair path: reuse Phase 1 precomputed dirty rows
	// (or scan via shared O(R) preloadChildTankobonIDs), delete their old terms in a
	// single pass via a temporary ID table, and re-insert only those affected rows.
	if prevSchemaVer == "5" && !addNSFW {
		var (
			dirty  []archiveTermSource
			hasRel bool
			err    error
		)
		if hasPrecomputed {
			dirty = precomputedDirty
			hasRel = true
		} else {
			dirty, hasRel, err = scanTermSources(ctx, tx, true)
			if err != nil {
				return 0, err
			}
		}
		if len(dirty) > 0 {
			if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE _repair_ids(id INTEGER PRIMARY KEY)`); err != nil {
				return 0, err
			}
			insID, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO _repair_ids(id) VALUES(?)`)
			if err != nil {
				return 0, err
			}
			defer insID.Close()
			for _, src := range dirty {
				if _, err := insID.ExecContext(ctx, src.id); err != nil {
					return 0, err
				}
			}
			if err := insID.Close(); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM bgm_terms WHERE subject_id IN (SELECT id FROM _repair_ids)`); err != nil {
				return 0, err
			}
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES(?,?,?)
ON CONFLICT(term_key,subject_id) DO UPDATE SET is_primary=MAX(bgm_terms.is_primary, excluded.is_primary)`)
			if err != nil {
				return 0, err
			}
			defer stmt.Close()
			for _, src := range dirty {
				var aliases []database.AlternateTitle
				if err := json.Unmarshal([]byte(src.aliasesJSON), &aliases); err != nil {
					return 0, fmt.Errorf("decode aliases for subject %d: %w", src.id, err)
				}
				if err := insertSubjectTerms(ctx, stmt, src.id, src.nameCN, src.name, aliases); err != nil {
					return 0, err
				}
			}
			if err := stmt.Close(); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS _repair_ids`); err != nil {
				return 0, err
			}
		}
		if hasRel {
			if _, err := tx.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
				return 0, err
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES('terms_schema_version',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, currentTermsSchemaVersion); err != nil {
			return 0, err
		}
		return len(dirty), nil
	}

	sources, hasRel, err := scanTermSources(ctx, tx, false)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_bgm_terms_key; DELETE FROM bgm_terms;`); err != nil {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES(?,?,?)
ON CONFLICT(term_key,subject_id) DO UPDATE SET is_primary=MAX(bgm_terms.is_primary, excluded.is_primary)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, src := range sources {
		var aliases []database.AlternateTitle
		if err := json.Unmarshal([]byte(src.aliasesJSON), &aliases); err != nil {
			return 0, fmt.Errorf("decode aliases for subject %d: %w", src.id, err)
		}
		if err := insertSubjectTerms(ctx, stmt, src.id, src.nameCN, src.name, aliases); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_bgm_terms_key ON bgm_terms(term_key)`); err != nil {
		return 0, err
	}
	if hasRel {
		if _, err := tx.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES('terms_schema_version',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, currentTermsSchemaVersion); err != nil {
		return 0, err
	}
	return len(sources), nil
}

func (a *ArchiveIndex) runBackgroundLocalUpgrade(
	ctx context.Context,
	cancel context.CancelFunc,
	doneCh chan struct{},
	initialSchemaVer string,
	initialCaps archiveCapabilities,
	initialBackfill map[string]int64,
) {
	defer close(doneCh)
	defer a.upgradeWg.Done()
	defer cancel()

	sig, dumpDigest, isReady := a.executeLocalUpgradeTwoPhase(ctx, initialSchemaVer, initialCaps, initialBackfill)
	if ctx.Err() != nil {
		return
	}
	if isReady {
		a.syncCompanionFTSAsync(sig, dumpDigest)
		a.syncBiEncoderAsync(sig)
	}
}

func (a *ArchiveIndex) executeLocalUpgradeTwoPhase(
	ctx context.Context,
	initialSchemaVer string,
	initialCaps archiveCapabilities,
	initialBackfill map[string]int64,
) (sig string, dumpDigest string, isReady bool) {
	currentStatus := func() (string, string, bool) {
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.closed {
			return "", "", false
		}
		return archiveFTSSignature(a.status), strings.ToLower(strings.TrimSpace(a.status.DumpDigest)), a.status.Ready
	}

	// Phase 1: Non-blocking read-only precomputation for incremental v5 -> v6 upgrade.
	// a.db stays mounted and serves concurrent queries throughout Phase 1.
	var (
		precomputedDirty []archiveTermSource
		hasPrecomputed   bool
		scanDuration     time.Duration
	)
	if initialSchemaVer == "5" && initialCaps.hasNSFWCol && initialCaps.hasISBNCol && initialCaps.hasRelTable {
		if ctx.Err() != nil {
			return "", "", false
		}
		scanStart := time.Now()
		roDB, err := openArchiveSQLite(database.SQLiteFileURI(a.dbPath, "mode=ro&_pragma=query_only(1)"))
		if err != nil {
			if a.logger != nil {
				a.logger.Warn("open readonly Bangumi archive for phase-1 upgrade precompute", "error", err)
			}
			return currentStatus()
		}
		roDB.SetMaxOpenConns(1)
		dirty, _, scanErr := scanTermSources(ctx, roDB, true)
		_ = roDB.Close()
		if scanErr != nil {
			if ctx.Err() != nil {
				return "", "", false
			}
			if a.logger != nil {
				a.logger.Warn("phase-1 Bangumi archive unicode scan failed", "error", scanErr)
			}
			return currentStatus()
		}
		scanDuration = time.Since(scanStart)
		precomputedDirty = dirty
		hasPrecomputed = true
	}

	if ctx.Err() != nil {
		return "", "", false
	}

	// Phase 2: Stop any in-flight companion FTS or bi-encoder build (no locks held during Wait).
	a.cancelAndWaitBiEncoder()
	a.mu.Lock()
	if a.closed || ctx.Err() != nil || a.status.Updating {
		a.mu.Unlock()
		return "", "", false
	}
	a.ftsBuildGen++
	if a.ftsCancel != nil {
		a.ftsCancel()
		a.ftsCancel = nil
	}
	a.mu.Unlock()
	a.ftsWg.Wait()

	// Acquire ftsReadMu.Lock() -> mu.Lock() (strict global lock order).
	// Drain all in-flight db/ftsDB readers and hold ftsReadMu.Lock() across close,
	// short write tx, and read-only remount so concurrent readers never observe db == nil. INVARIANT(§5.16)
	a.ftsReadMu.Lock()
	defer a.ftsReadMu.Unlock()

	a.mu.Lock()
	if a.closed || ctx.Err() != nil || a.status.Updating {
		a.mu.Unlock()
		return "", "", false
	}
	oldDB := a.db
	oldFTS := a.ftsDB
	a.db = nil
	a.ftsDB = nil
	a.ftsSig = ""
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	a.upgradingSwap = true
	a.mu.Unlock()

	if oldFTS != nil {
		_ = oldFTS.Close()
	}
	if oldDB != nil {
		_ = oldDB.Close()
	}

	// Guarantee read-only remount on every exit path (success, read-only FS failure,
	// or cancellation by runOnlineUpdate), unless the index has been closed.
	defer func() {
		a.mu.Lock()
		closed := a.closed
		if closed {
			a.upgradingSwap = false
		}
		a.mu.Unlock()
		if closed {
			sig, dumpDigest, isReady = "", "", false
			return
		}
		reopenedDB, meta, caps, count, tankobons, _, ok := openArchiveReadOnlySnapshot(a.dbPath, a.logger)
		a.mu.Lock()
		a.upgradingSwap = false
		if a.closed {
			a.mu.Unlock()
			if reopenedDB != nil {
				_ = reopenedDB.Close()
			}
			sig, dumpDigest, isReady = "", "", false
			return
		}
		if ok {
			a.db = reopenedDB
			a.applyArchiveSnapshotLocked(meta, caps, count, tankobons)
			sig = archiveFTSSignature(a.status)
			dumpDigest = strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
			isReady = a.status.Ready
		}
		a.mu.Unlock()
	}()

	if ctx.Err() != nil {
		return "", "", false
	}
	a.runLocalArchiveUpgradeWrite(ctx, precomputedDirty, hasPrecomputed, initialBackfill, scanDuration)
	return "", "", false
}

func (a *ArchiveIndex) runLocalArchiveUpgradeWrite(
	ctx context.Context,
	precomputedDirty []archiveTermSource,
	hasPrecomputed bool,
	backfill map[string]int64,
	scanDuration time.Duration,
) {
	rwDB, err := openArchiveSQLite(database.SQLiteFileURI(a.dbPath, "_pragma=busy_timeout(5000)"))
	if err != nil {
		if a.logger != nil {
			a.logger.Warn("open Bangumi archive index for local upgrade", "error", err)
		}
		return
	}
	rwDB.SetMaxOpenConns(1)
	defer rwDB.Close()

	var schemaVer string
	_ = rwDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='terms_schema_version'`).Scan(&schemaVer)
	caps := inspectArchiveCapabilities(rwDB)

	needRelSchema := !caps.hasISBNCol || !caps.hasRelTable
	needTerms := !caps.hasNSFWCol || schemaVer != currentTermsSchemaVersion
	needRevIdx := (caps.hasRelTable || needRelSchema) && !caps.hasRelRevIdx
	needBackfill := len(backfill) > 0
	if !needRelSchema && !needTerms && !needRevIdx && !needBackfill {
		return
	}

	writeStart := time.Now()
	tx, err := rwDB.BeginTx(ctx, nil)
	if err != nil {
		if ctx.Err() == nil && a.logger != nil {
			a.logger.Warn("begin Bangumi archive local upgrade transaction", "error", err)
		}
		return
	}
	defer func() { _ = tx.Rollback() }()

	if needRelSchema {
		if err := upgradeArchiveRelationsSchemaTx(ctx, tx, !caps.hasISBNCol, !caps.hasRelTable); err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("upgrade Bangumi archive relations schema", "error", err)
			}
			return
		}
	}

	var upgradedCount int
	if needTerms {
		usePrecomputed := hasPrecomputed && schemaVer == "5" && caps.hasNSFWCol && caps.hasISBNCol && caps.hasRelTable
		upgradedCount, err = upgradeArchiveTermsTx(ctx, tx, !caps.hasNSFWCol, schemaVer != currentTermsSchemaVersion, schemaVer, precomputedDirty, usePrecomputed)
		if err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("upgrade Bangumi offline index terms", "error", err)
			}
			return
		}
	}

	if needRevIdx {
		if _, err := tx.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("create Bangumi archive reverse relations index", "error", err)
			}
			return
		}
	}

	if needBackfill {
		for key, value := range backfill {
			if key == archiveTankobonCountKey && !caps.hasRelTable && needRelSchema {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES(?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, strconv.FormatInt(value, 10)); err != nil {
				if ctx.Err() == nil && a.logger != nil {
					a.logger.Warn("backfill Bangumi archive count metadata", "error", err)
				}
				return
			}
		}
	}

	if err := tx.Commit(); err != nil {
		if ctx.Err() == nil && a.logger != nil {
			a.logger.Warn("commit Bangumi offline index local upgrade", "error", err)
		}
		return
	}
	if a.logger != nil && (needRelSchema || needTerms || needRevIdx) {
		a.logger.Info("Bangumi offline index upgraded locally",
			"subjects", upgradedCount, "schema", currentTermsSchemaVersion,
			"rel_schema", needRelSchema, "terms", needTerms, "rev_idx", needRevIdx,
			"scan_ms", scanDuration.Milliseconds(),
			"duration_ms", max(int64(1), (scanDuration+time.Since(writeStart)).Milliseconds()))
	}
}
