package bangumi

// INVARIANT(§2.5, §2.8, §5.16)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	ftsCompanionFilename = "bangumi-archive.fts.db"
	ftsSchemaVersion     = "4"

	RecallTierExact     = 1 // Tier 2A: bgm_terms + bgm_extra_terms exact
	RecallTierPrefix    = 2 // Tier 2B: B-Tree prefix
	RecallTierFTS       = 3 // Tier 2C: bgm_fts FTS5 character BM25
	RecallTierAuthor    = 4 // Tier 2D: bgm_author_works author-anchored fallback
	RecallTierPhonetic  = 5 // Tier 2E: bgm_phonetic_fts coarse phonetic skeleton recall (>=4 syllables, 3A)
	RecallTierBiEncoder = 6 // Tier 2F: dynamic in-memory 64-bit POPCNT + 64d int8 bi-encoder recall
)

// SearchHit pairs a retrieved SubjectCandidate with the best (lowest) recall tier
// that surfaced it.
type SearchHit struct {
	Candidate  SubjectCandidate
	RecallTier int
}

func archiveFTSSignature(st ArchiveStatus) string {
	base := strings.TrimSpace(st.DumpName) + "|" + strings.TrimSpace(st.ImportedAt) + "|" + strconv.FormatInt(st.SubjectCount, 10)
	if d := strings.ToLower(strings.TrimSpace(st.DumpDigest)); d != "" {
		base = d
	}
	dictCRC := uint32(0)
	if dict := DefaultCrossLingualDict(); dict != nil {
		dictCRC = dict.CRC32()
	}
	sig := fmt.Sprintf("%s|t%s|d%08x", base, currentTermsSchemaVersion, dictCRC)
	if pd := loadCJKPhoneticTable(); pd != nil && pd.version >= phonVersionV3 {
		sig = fmt.Sprintf("%s|p%08x", sig, pd.crc32)
	}
	return sig
}

func (a *ArchiveIndex) closeDetachedFTS(db *sql.DB) {
	if db == nil {
		return
	}
	// Write barrier waits for in-flight RLock readers to drain before closing old DB.
	a.ftsReadMu.Lock()
	a.ftsReadMu.Unlock() //nolint:staticcheck // SA2001: intentional RWMutex write barrier (INVARIANT §5.16)
	_ = db.Close()
}

func cleanupStaleFTSTempFiles(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	for _, pat := range []string{
		filepath.Join(dir, ftsCompanionFilename+".tmp.*"),
		filepath.Join(dir, ".bangumi-archive.fts.staging.db*"),
		filepath.Join(dir, biEncoderCacheFilename+".tmp.*"),
	} {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, p := range matches {
			_ = os.Remove(p)
		}
	}
}

func tryOpenCompanionFTS(ftsPath, expectedSig string) (*sql.DB, bool) {
	if _, err := os.Stat(ftsPath); err != nil {
		return nil, false
	}
	db, err := openArchiveSQLite(database.SQLiteFileURI(ftsPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return nil, false
	}
	db.SetMaxOpenConns(4)
	meta := map[string]string{}
	rows, err := db.Query(`SELECT key, value FROM fts_meta`)
	if err != nil {
		_ = db.Close()
		return nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			meta[k] = v
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = db.Close()
		return nil, false
	}
	_ = rows.Close()
	if meta["fts_schema_version"] != ftsSchemaVersion || meta["source_sig"] != expectedSig {
		_ = db.Close()
		return nil, false
	}
	return db, true
}

// FTSReady reports whether the read-only companion FTS/alias/author index is mounted.
func (a *ArchiveIndex) FTSReady() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ftsDB != nil
}

// WaitFTSReady waits until any active background local upgrade and companion FTS
// build complete (or ctx is canceled). Returns nil immediately if no build is running.
func (a *ArchiveIndex) WaitFTSReady(ctx context.Context) error {
	return a.waitUpgradeAndFTS(ctx)
}

// BuildFTSCompanionSync synchronously builds and mounts the companion FTS DB
// into the archive index's directory (intended for offline tools and tests).
func (a *ArchiveIndex) BuildFTSCompanionSync(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Preserve global lock order (WaitGroup.Wait() -> ftsReadMu -> mu):
	// wait for any active background local upgrade/FTS build to finish first so
	// we build against the latest upgraded archive without file races. INVARIANT(§2.8, §5.16)
	if err := a.waitUpgradeAndFTS(ctx); err != nil {
		return err
	}
	a.cancelAndWaitLocalUpgradeOnly()

	var (
		gen         uint64
		sig         string
		digest      string
		srcPath     string
		ftsPath     string
		buildCtx    context.Context
		buildCancel context.CancelFunc
		doneCh      chan struct{}
	)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return nil
		}
		prevCancel := a.ftsCancel
		a.ftsCancel = nil
		a.ftsBuildGen++
		gen = a.ftsBuildGen
		a.mu.Unlock()

		if prevCancel != nil {
			prevCancel()
		}
		a.ftsWg.Wait()

		a.ftsReadMu.Lock()
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			a.ftsReadMu.Unlock()
			return nil
		}
		if a.ftsBuildGen != gen || a.ftsCancel != nil {
			a.mu.Unlock()
			a.ftsReadMu.Unlock()
			continue
		}
		if !a.status.Ready || a.dbPath == "" || a.ftsPath == "" {
			a.mu.Unlock()
			a.ftsReadMu.Unlock()
			return nil
		}
		oldFTS := a.ftsDB
		a.ftsDB = nil
		a.ftsSig = ""
		sig = archiveFTSSignature(a.status)
		digest = strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
		srcPath = a.dbPath
		ftsPath = a.ftsPath
		buildCtx, buildCancel = context.WithCancel(ctx)
		a.ftsCancel = buildCancel
		doneCh = make(chan struct{})
		a.ftsDoneCh = doneCh
		a.ftsWg.Add(1)
		a.mu.Unlock()
		a.ftsReadMu.Unlock()

		// All in-flight readers have drained and a.ftsDB is nil, so closing oldFTS
		// releases all open handles on ftsPath before os.Rename (Windows-safe).
		if oldFTS != nil {
			_ = oldFTS.Close()
		}
		break
	}

	defer func() {
		a.mu.Lock()
		if a.ftsBuildGen == gen {
			a.ftsCancel = nil
		}
		a.mu.Unlock()
		buildCancel()
		a.ftsWg.Done()
		close(doneCh)
	}()

	if err := buildFTSCompanionFile(buildCtx, srcPath, ftsPath, sig, digest); err != nil {
		return err
	}
	db, ok := tryOpenCompanionFTS(ftsPath, sig)
	if !ok {
		return fmt.Errorf("reopen built companion FTS index %s", ftsPath)
	}
	a.ftsReadMu.Lock()
	a.mu.Lock()
	if a.closed || a.ftsBuildGen != gen || archiveFTSSignature(a.status) != sig {
		a.mu.Unlock()
		a.ftsReadMu.Unlock()
		_ = db.Close()
		return nil
	}
	prev := a.ftsDB
	a.ftsDB = db
	a.ftsSig = sig
	a.mu.Unlock()
	a.ftsReadMu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return nil
}

func (a *ArchiveIndex) syncCompanionFTSAsync(sig, dumpDigest string) {
	a.mu.Lock()
	if a.closed || !a.status.Ready {
		a.mu.Unlock()
		return
	}
	if a.ftsDB != nil && a.ftsSig == sig {
		a.mu.Unlock()
		return
	}
	ftsPath := a.ftsPath
	srcPath := a.dbPath
	a.mu.Unlock()

	if db, ok := tryOpenCompanionFTS(ftsPath, sig); ok {
		a.mu.Lock()
		if a.closed || archiveFTSSignature(a.status) != sig {
			a.mu.Unlock()
			_ = db.Close()
			return
		}
		old := a.ftsDB
		a.ftsDB = db
		a.ftsSig = sig
		a.mu.Unlock()
		a.closeDetachedFTS(old)
		return
	}

	// Companion DB is missing or stale: cancel and drain any prior FTS build
	// (with no locks held), immediately detach stale DB, and schedule a single
	// low-priority background build without blocking cold startup!
	a.mu.Lock()
	if a.closed || archiveFTSSignature(a.status) != sig {
		a.mu.Unlock()
		return
	}
	prevCancel := a.ftsCancel
	a.ftsCancel = nil
	a.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
		a.ftsWg.Wait()
	}

	a.mu.Lock()
	if a.closed || archiveFTSSignature(a.status) != sig {
		a.mu.Unlock()
		return
	}
	oldFTS := a.ftsDB
	a.ftsDB = nil
	a.ftsSig = ""
	ctx, cancel := context.WithCancel(context.Background())
	a.ftsCancel = cancel
	a.ftsBuildGen++
	gen := a.ftsBuildGen
	doneCh := make(chan struct{})
	a.ftsDoneCh = doneCh
	a.ftsWg.Add(1)
	a.mu.Unlock()

	a.closeDetachedFTS(oldFTS)

	go func() {
		defer func() {
			a.mu.Lock()
			if a.ftsBuildGen == gen {
				a.ftsCancel = nil
			}
			a.mu.Unlock()
			cancel()
			a.ftsWg.Done()
			close(doneCh)
		}()

		started := time.Now()
		err := buildFTSCompanionFile(ctx, srcPath, ftsPath, sig, dumpDigest)
		if err != nil {
			if ctx.Err() == nil && a.logger != nil {
				a.logger.Warn("build Bangumi companion FTS index failed", "error", err)
			}
			return
		}
		db, ok := tryOpenCompanionFTS(ftsPath, sig)
		if !ok {
			return
		}
		a.mu.Lock()
		if a.closed || a.ftsBuildGen != gen || archiveFTSSignature(a.status) != sig {
			a.mu.Unlock()
			_ = db.Close()
			return
		}
		prev := a.ftsDB
		a.ftsDB = db
		a.ftsSig = sig
		a.mu.Unlock()
		a.closeDetachedFTS(prev)
		if a.logger != nil {
			a.logger.Info("Bangumi companion FTS index mounted", "duration_ms", time.Since(started).Milliseconds())
		}
	}()
}

// BuildFTSCompanionStandalone builds a companion FTS DB at dstFTSPath by reading
// srcArchivePath strictly read-only (useful for dry-run tooling targeting /tmp).
func BuildFTSCompanionStandalone(ctx context.Context, srcArchivePath, dstFTSPath string) error {
	srcDB, err := openArchiveSQLite(database.SQLiteFileURI(srcArchivePath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return err
	}
	meta := map[string]string{}
	if rows, qErr := srcDB.QueryContext(ctx, `SELECT key, value FROM meta`); qErr == nil {
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				meta[k] = v
			}
		}
		_ = rows.Err()
		_ = rows.Close()
	}
	var cnt int64
	_ = srcDB.QueryRowContext(ctx, `SELECT count(*) FROM bgm_subjects`).Scan(&cnt)
	_ = srcDB.Close()

	st := ArchiveStatus{
		DumpName:     meta["dump_name"],
		DumpDigest:   meta["dump_digest"],
		ImportedAt:   meta["imported_at"],
		SubjectCount: cnt,
	}
	return buildFTSCompanionFile(ctx, srcArchivePath, dstFTSPath, archiveFTSSignature(st), strings.ToLower(strings.TrimSpace(meta["dump_digest"])))
}

func buildFTSCompanionFile(ctx context.Context, srcDBPath, dstFTSPath, sourceSig, dumpDigest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	srcDB, err := openArchiveSQLite(database.SQLiteFileURI(srcDBPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return fmt.Errorf("open readonly bangumi archive: %w", err)
	}
	defer srcDB.Close()
	srcDB.SetMaxOpenConns(1)

	// Preload child tankobon subject IDs in a single O(R) linear scan via shared helper
	// instead of a correlated EXISTS subquery. INVARIANT(§2.8, §5.16)
	childTankobons, _, err := preloadChildTankobonIDs(ctx, srcDB)
	if err != nil {
		return fmt.Errorf("preload child tankobons for companion fts: %w", err)
	}
	const chunkQuery = `SELECT id, coalesce(is_series, 0), name, name_cn, coalesce(publisher, ''), authors_json, aliases_json FROM bgm_subjects WHERE id > ? ORDER BY id ASC LIMIT 4000`

	var randBuf [6]byte
	_, _ = rand.Read(randBuf[:])
	tmpPath := fmt.Sprintf("%s.tmp.%d.%s", dstFTSPath, os.Getpid(), hex.EncodeToString(randBuf[:]))
	_ = os.Remove(tmpPath)
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	const (
		ftsHeavyBuildMinBytes = 4 << 20 // 4 MiB
		ftsHeavyBuildMinRows  = 1000
	)
	useHeavyCache := false
	if fi, statErr := os.Stat(srcDBPath); statErr == nil && fi.Size() >= ftsHeavyBuildMinBytes {
		useHeavyCache = true
	} else {
		var cntStr string
		if qErr := srcDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, archiveSubjectCountKey).Scan(&cntStr); qErr == nil {
			if cnt, pErr := strconv.ParseInt(strings.TrimSpace(cntStr), 10, 64); pErr == nil && cnt >= ftsHeavyBuildMinRows {
				useHeavyCache = true
			}
		}
	}

	buildDB, err := openArchiveSQLite(database.SQLiteFileURI(tmpPath, ""))
	if err != nil {
		return fmt.Errorf("create companion fts tmp db: %w", err)
	}
	buildDB.SetMaxOpenConns(1)
	buildDB.SetMaxIdleConns(1)
	closed := false
	var subjectCount int64
	// Companion FTS build uses an isolated ephemeral single connection; when source
	// volume reaches the heavy threshold (>=4 MiB or >=1000 rows), elevate cache_size
	// dynamically and physically release SQLite C-heap pages via FreeOSMemory on exit.
	defer func() {
		if !closed {
			shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = buildDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
			shrinkCancel()
			_ = buildDB.Close()
		}
		if useHeavyCache || subjectCount >= ftsHeavyBuildMinRows {
			debug.FreeOSMemory()
		}
	}()

	if useHeavyCache {
		cacheKB, releaseBudget := database.AcquireHeavySQLiteCacheBudget()
		defer releaseBudget()
		if _, err := buildDB.ExecContext(ctx, fmt.Sprintf("PRAGMA cache_size = %d", cacheKB)); err != nil {
			return fmt.Errorf("configure companion fts cache_size: %w", err)
		}
	}
	if _, err := buildDB.ExecContext(ctx, `
PRAGMA journal_mode = MEMORY;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
CREATE TABLE fts_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_extra_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  is_weak INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(term_key, subject_id)
);
CREATE TABLE bgm_author_works (
  author_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  PRIMARY KEY(author_key, subject_id)
);
CREATE VIRTUAL TABLE bgm_fts USING fts5(
  subject_id UNINDEXED,
  titles,
  authors,
  tokenize='unicode61'
);
CREATE VIRTUAL TABLE bgm_phonetic_fts USING fts5(
  subject_id UNINDEXED,
  skeletons,
  tokenize='unicode61'
);
`); err != nil {
		return fmt.Errorf("init companion fts schema: %w", err)
	}

	tx, err := buildDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	extraStmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_extra_terms(term_key, subject_id, is_primary, is_weak) VALUES(?, ?, ?, ?)
ON CONFLICT(term_key, subject_id) DO UPDATE SET is_weak = MIN(bgm_extra_terms.is_weak, excluded.is_weak)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	authorStmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO bgm_author_works(author_key, subject_id) VALUES(?, ?)`)
	if err != nil {
		_ = extraStmt.Close()
		_ = tx.Rollback()
		return err
	}
	ftsStmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_fts(subject_id, titles, authors) VALUES(?, ?, ?)`)
	if err != nil {
		_ = authorStmt.Close()
		_ = extraStmt.Close()
		_ = tx.Rollback()
		return err
	}
	phonStmt, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_phonetic_fts(subject_id, skeletons) VALUES(?, ?)`)
	if err != nil {
		_ = ftsStmt.Close()
		_ = authorStmt.Close()
		_ = extraStmt.Close()
		_ = tx.Rollback()
		return err
	}
	closeAllStmts := func() {
		_ = phonStmt.Close()
		_ = ftsStmt.Close()
		_ = authorStmt.Close()
		_ = extraStmt.Close()
	}
	crossDict := DefaultCrossLingualDict()
	// Preload primary title owners (bgm_terms WHERE is_primary=1) in a single pass so
	// 1B cross-lingual aliases never hijack another subject's exact primary title and
	// create synthetic 2A homonym collisions (e.g. sequel/remake Wikipedia redirects).
	var primaryTitleOwners map[string]int64
	if crossDict != nil && crossDict.Len() > 0 {
		primaryTitleOwners, _ = loadPrimaryTitleOwners(ctx, srcDB)
	}

	type rawSubj struct {
		id          int64
		isSeries    int
		name        string
		nameCN      string
		publisher   string
		authorsJSON string
		aliasStr    string
	}
	var (
		lastID      int64
		batch       = make([]rawSubj, 0, 4000)
		authorsList []database.Author
		aliasesList []database.AlternateTitle
	)
	for {
		if err := ctx.Err(); err != nil {
			closeAllStmts()
			_ = tx.Rollback()
			return err
		}
		batch = batch[:0]
		if err := func() error {
			rows, err := srcDB.QueryContext(ctx, chunkQuery, lastID)
			if err != nil {
				return fmt.Errorf("scan bangumi archive for companion fts: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var item rawSubj
				if scanErr := rows.Scan(&item.id, &item.isSeries, &item.name, &item.nameCN, &item.publisher, &item.authorsJSON, &item.aliasStr); scanErr != nil {
					return scanErr
				}
				lastID = item.id
				if item.isSeries == 0 {
					if _, isChild := childTankobons[item.id]; isChild {
						continue
					}
				}
				batch = append(batch, item)
			}
			return rows.Err()
		}(); err != nil {
			closeAllStmts()
			_ = tx.Rollback()
			return err
		}
		if len(batch) == 0 && lastID == 0 {
			break
		}
		if len(batch) == 0 {
			// Still check if a full 4000-row chunk was skipped because all rows were child tankobons!
			var nextExists int
			qErr := srcDB.QueryRowContext(ctx, `SELECT 1 FROM bgm_subjects WHERE id > ? LIMIT 1`, lastID).Scan(&nextExists)
			if errors.Is(qErr, sql.ErrNoRows) {
				break
			}
			if qErr != nil {
				closeAllStmts()
				_ = tx.Rollback()
				return fmt.Errorf("probe next subject chunk after %d: %w", lastID, qErr)
			}
			continue
		}

		for _, item := range batch {
			id := item.id
			name, nameCN, authorsJSON, aliasStr := item.name, item.nameCN, item.authorsJSON, item.aliasStr

			authorsList = authorsList[:0]
			aliasesList = aliasesList[:0]
			_ = json.Unmarshal([]byte(authorsJSON), &authorsList)
			_ = json.Unmarshal([]byte(aliasStr), &aliasesList)
			extraDictAliases, extraDictPubs := crossDict.Lookup(id)
			mergedPub := item.publisher
			if len(extraDictPubs) > 0 {
				mergedPub = mergePublisherStrings(mergedPub, extraDictPubs)
			}
			authorPubKeys := buildSubjectAuthorPubKeys(authorsList, mergedPub)

			titleTexts := make([]string, 0, 2+len(aliasesList)+len(extraDictAliases))
			if s := strings.TrimSpace(nameCN); s != "" {
				titleTexts = append(titleTexts, s)
				if rk := romanFoldTitleKey(s); rk != "" {
					if _, err := extraStmt.ExecContext(ctx, rk, id, 1, 0); err != nil {
						closeAllStmts()
						_ = tx.Rollback()
						return err
					}
				}
			}
			if s := strings.TrimSpace(name); s != "" && s != strings.TrimSpace(nameCN) {
				titleTexts = append(titleTexts, s)
				if rk := romanFoldTitleKey(s); rk != "" {
					if _, err := extraStmt.ExecContext(ctx, rk, id, 1, 0); err != nil {
						closeAllStmts()
						_ = tx.Rollback()
						return err
					}
				}
			}

			for _, alt := range aliasesList {
				rawAlias := strings.TrimSpace(alt.Title)
				if rawAlias == "" {
					continue
				}
				parts := SplitSafeAliases(rawAlias)
				if len(parts) == 0 {
					parts = []string{rawAlias}
				}
				if len(parts) > 1 && strings.Contains(rawAlias, "、") {
					if rk := NormalizeMatchKey(rawAlias); rk != "" && !authorPubKeys[rk] {
						titleTexts = appendUniqueText(titleTexts, rawAlias)
						if err := insertExtraTermKeys(ctx, extraStmt, id, rawAlias, nameCN, name, 0); err != nil {
							closeAllStmts()
							_ = tx.Rollback()
							return err
						}
					}
				}
				for _, part := range parts {
					// Discard glued-alias fragment identical to this subject's own author/publisher
					// (e.g. "StudioAlpha/奇迹.轨迹" -> drop fake title fragment "StudioAlpha").
					if len(parts) > 1 {
						if pk := NormalizeMatchKey(part); pk != "" && authorPubKeys[pk] {
							continue
						}
					}
					titleTexts = appendUniqueText(titleTexts, part)
					// Resurrect glued multi-aliases (len(parts) > 1) and mark ultra-short
					// (<=2 rune) fragments sharing zero runes with primary titles as weak.
					if len(parts) > 1 {
						isWeak := 0
						if isWeakSplitAliasFragment(part, nameCN, name) {
							isWeak = 1
						}
						if err := insertExtraTermKeys(ctx, extraStmt, id, part, nameCN, name, isWeak); err != nil {
							closeAllStmts()
							_ = tx.Rollback()
							return err
						}
					} else if rk := romanFoldTitleKey(part); rk != "" {
						if _, err := extraStmt.ExecContext(ctx, rk, id, 0, 0); err != nil {
							closeAllStmts()
							_ = tx.Rollback()
							return err
						}
					}
				}
			}

			// Inject 1B authoritative cross-lingual aliases (HK/TW/CN Wikidata/zhwiki/anime backflow)
			// into bgm_extra_terms + bgm_fts + bgm_phonetic_fts while respecting author/publisher
			// and primary-title collision guards.
			for _, dictAlias := range extraDictAliases {
				dictAlias = strings.TrimSpace(dictAlias)
				if dictAlias == "" {
					continue
				}
				dk := NormalizeMatchKey(dictAlias)
				if len([]rune(dk)) < 2 || authorPubKeys[dk] {
					continue
				}
				if owner, exists := primaryTitleOwners[dk]; exists && owner != id {
					continue
				}
				titleTexts = appendUniqueText(titleTexts, dictAlias)
				if err := insertExtraTermKeys(ctx, extraStmt, id, dictAlias, nameCN, name, 0); err != nil {
					closeAllStmts()
					_ = tx.Rollback()
					return err
				}
			}

			authorTexts := make([]string, 0, len(authorsList))
			seenAuthorKey := make(map[string]struct{}, len(authorsList)*2)
			addAuthorKey := func(raw string) error {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					return nil
				}
				ak := NormalizeMatchKey(raw)
				if len([]rune(ak)) < 2 {
					return nil
				}
				if _, ok := seenAuthorKey[ak]; ok {
					return nil
				}
				seenAuthorKey[ak] = struct{}{}
				_, err := authorStmt.ExecContext(ctx, ak, id)
				return err
			}
			for _, a := range authorsList {
				an := strings.TrimSpace(a.Name)
				if an == "" {
					continue
				}
				authorTexts = appendUniqueText(authorTexts, an)
				if err := addAuthorKey(an); err != nil {
					closeAllStmts()
					_ = tx.Rollback()
					return err
				}
				for _, part := range splitAuthorsToken(an) {
					if err := addAuthorKey(part); err != nil {
						closeAllStmts()
						_ = tx.Rollback()
						return err
					}
				}
			}

			ftsTitles := cjk.FTSJoinValues(titleTexts)
			ftsAuthors := cjk.FTSJoinValues(authorTexts)
			if ftsTitles != "" || ftsAuthors != "" {
				if _, err := ftsStmt.ExecContext(ctx, id, ftsTitles, ftsAuthors); err != nil {
					closeAllStmts()
					_ = tx.Rollback()
					return err
				}
			}

			// Index >=4-syllable coarse phonetic syllable-bigram skeletons (3A).
			var phonSkels []string
			for _, tt := range titleTexts {
				for _, sk := range BuildPhoneticFTSIndexStrings(tt) {
					phonSkels = appendUniqueText(phonSkels, sk)
				}
			}
			if len(phonSkels) > 0 {
				if _, err := phonStmt.ExecContext(ctx, id, strings.Join(phonSkels, " ")); err != nil {
					closeAllStmts()
					_ = tx.Rollback()
					return err
				}
			}
			subjectCount++
		}
	}
	closeAllStmts()

	builtAt := time.Now().UTC().Format(time.RFC3339)
	for k, v := range map[string]string{
		"fts_schema_version": ftsSchemaVersion,
		"source_sig":         sourceSig,
		"dump_digest":        dumpDigest,
		"built_at":           builtAt,
		"subject_count":      strconv.FormatInt(subjectCount, 10),
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO fts_meta(key, value) VALUES(?, ?)`, k, v); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := buildDB.ExecContext(ctx, `
CREATE INDEX idx_bgm_extra_terms_key ON bgm_extra_terms(term_key);
INSERT INTO bgm_fts(bgm_fts) VALUES('optimize');
INSERT INTO bgm_phonetic_fts(bgm_phonetic_fts) VALUES('optimize');
PRAGMA journal_mode = DELETE;
`); err != nil {
		return fmt.Errorf("finalize companion fts db: %w", err)
	}
	shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = buildDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
	shrinkCancel()
	closed = true
	if err := buildDB.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return err
	}
	if f, err := os.OpenFile(tmpPath, os.O_RDWR, 0o600); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
	if err := os.Rename(tmpPath, dstFTSPath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

// isWeakSplitAliasFragment reports whether a fragment produced by splitting a
// glued multi-alias is an ultra-short (<= 2 rune) token sharing zero rune
// overlap with the subject's primary titles (NameCN / Name). Such generic
// fragments must never trigger high-confidence direct binding without author
// corroboration.
func isWeakSplitAliasFragment(part, nameCN, name string) bool {
	pk := NormalizeMatchKey(part)
	pRunes := []rune(pk)
	if len(pRunes) == 0 || len(pRunes) > 2 {
		return false
	}
	primRunes := make(map[rune]struct{}, 32)
	for _, raw := range []string{nameCN, name} {
		for _, r := range NormalizeMatchKey(raw) {
			primRunes[r] = struct{}{}
		}
	}
	for _, r := range pRunes {
		if _, ok := primRunes[r]; ok {
			return false
		}
	}
	return true
}

func insertExtraTermKeys(ctx context.Context, stmt *sql.Stmt, subjectID int64, raw, nameCN, name string, isWeak int) error {
	k := NormalizeMatchKey(raw)
	if k == "" {
		return nil
	}
	if _, err := stmt.ExecContext(ctx, k, subjectID, 0, isWeak); err != nil {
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
			dWeak := isWeak
			if dWeak == 0 && isWeakSplitAliasFragment(dk, nameCN, name) {
				dWeak = 1
			}
			if _, err := stmt.ExecContext(ctx, dk, subjectID, 0, dWeak); err != nil {
				return err
			}
		}
	}
	if ck := crossTitleKey(simp); ck != "" && ck != k {
		cWeak := isWeak
		if cWeak == 0 && isWeakSplitAliasFragment(ck, nameCN, name) {
			cWeak = 1
		}
		if _, err := stmt.ExecContext(ctx, ck, subjectID, 0, cWeak); err != nil {
			return err
		}
	}
	if rk := romanFoldTitleKey(simp); rk != "" && rk != k {
		rWeak := isWeak
		if rWeak == 0 && isWeakSplitAliasFragment(rk, nameCN, name) {
			rWeak = 1
		}
		if _, err := stmt.ExecContext(ctx, rk, subjectID, 0, rWeak); err != nil {
			return err
		}
	}
	return nil
}

// queryCompanionFTS performs Tier 2C character-level FTS5 BM25 recall on bgm_fts.
func queryCompanionFTS(ctx context.Context, ftsDB *sql.DB, parsed ParsedQuery, limit int) []int64 {
	if ftsDB == nil || limit <= 0 {
		return nil
	}
	titles := parsed.lookupTitles()
	if len(titles) == 0 {
		return nil
	}
	maxTitles := min(2, len(titles))
	seen := make(map[int64]bool, limit*2)
	var out []int64

	runMatch := func(matchExpr string, rowLimit int) int {
		if matchExpr == "" {
			return 0
		}
		rows, err := ftsDB.QueryContext(ctx,
			`SELECT subject_id FROM bgm_fts WHERE bgm_fts MATCH ? ORDER BY bm25(bgm_fts) LIMIT ?`,
			matchExpr, rowLimit)
		if err != nil {
			return 0
		}
		defer rows.Close()
		added := 0
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil && id > 0 && !seen[id] {
				seen[id] = true
				out = append(out, id)
				added++
			}
		}
		if err := rows.Err(); err != nil {
			return added
		}
		return added
	}

	for i := 0; i < maxTitles && len(out) < limit; i++ {
		toks := extractFTSTokens(titles[i])
		if len(toks) < 2 {
			continue
		}
		// 1. Strict AND query across distinct tokens (capped at 12 tokens)
		uniq := dedupeStringsPreserveOrder(toks)
		andToks := uniq
		if len(andToks) > 12 {
			andToks = andToks[:12]
		}
		andExpr := buildFTSColumnExpr("titles", andToks, " AND ")
		hits := runMatch(andExpr, limit)

		// 2. If AND returned < 3 hits and query has >= 4 distinct tokens, use a bounded
		// union of 3-token AND clauses (pigeonhole 1-2 char edit coverage) instead of a
		// raw single-token OR that would scan tens of thousands of common CJK postings.
		if hits < 3 && len(uniq) >= 4 {
			probeToks := uniq
			if len(probeToks) > 8 {
				probeToks = probeToks[:8]
			}
			relaxedExpr := buildFTSRelaxed3GramExpr("titles", probeToks)
			func() {
				rows, err := ftsDB.QueryContext(ctx,
					`SELECT subject_id, titles FROM bgm_fts WHERE bgm_fts MATCH ? ORDER BY bm25(bgm_fts) LIMIT 60`,
					relaxedExpr)
				if err != nil {
					return
				}
				defer rows.Close()
				need := (len(uniq)*3 + 3) / 4 // ceil(0.75 * len(uniq))
				for rows.Next() {
					var id int64
					var indexedTitles string
					if rows.Scan(&id, &indexedTitles) != nil || id <= 0 || seen[id] {
						continue
					}
					if countFTSTokenHits(indexedTitles, uniq) >= need {
						seen[id] = true
						out = append(out, id)
						if len(out) >= limit {
							break
						}
					}
				}
				_ = rows.Err()
			}()
		}
	}

	// 3. Optional title + author constrained FTS recall when author hints exist
	if len(out) < 5 && len(parsed.Authors) > 0 && len(titles) > 0 {
		tToks := dedupeStringsPreserveOrder(extractFTSTokens(titles[0]))
		aToks := dedupeStringsPreserveOrder(extractFTSTokens(parsed.Authors[0]))
		if len(tToks) >= 2 && len(aToks) >= 2 {
			if len(tToks) > 6 {
				tToks = tToks[:6]
			}
			if len(aToks) > 4 {
				aToks = aToks[:4]
			}
			expr := "(" + buildFTSColumnExpr("titles", tToks, " OR ") + ") AND (" + buildFTSColumnExpr("authors", aToks, " AND ") + ")"
			runMatch(expr, min(12, limit))
		}
	}
	return out
}

// queryCompanionAuthors performs Tier 2D author-anchored lookup on bgm_author_works.
func queryCompanionAuthors(ctx context.Context, ftsDB *sql.DB, parsed ParsedQuery, primaryTitleKey string, limit int) []int64 {
	if ftsDB == nil || len(parsed.Authors) == 0 || limit <= 0 {
		return nil
	}
	var authorKeys []string
	for _, raw := range parsed.Authors {
		if k := NormalizeMatchKey(raw); len([]rune(k)) >= 2 && k != primaryTitleKey {
			authorKeys = appendUniqueText(authorKeys, k)
		}
		for _, part := range splitAuthorsToken(raw) {
			if k := NormalizeMatchKey(part); len([]rune(k)) >= 2 && k != primaryTitleKey {
				authorKeys = appendUniqueText(authorKeys, k)
			}
		}
	}
	if len(authorKeys) == 0 {
		return nil
	}
	if len(authorKeys) > 6 {
		authorKeys = authorKeys[:6]
	}
	args := make([]any, len(authorKeys)+1)
	for i, k := range authorKeys {
		args[i] = k
	}
	args[len(authorKeys)] = limit
	rows, err := ftsDB.QueryContext(ctx,
		database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_author_works WHERE author_key IN (?...) LIMIT ?`, len(authorKeys)),
		args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil && id > 0 {
			out = append(out, id)
		}
	}
	if err := rows.Err(); err != nil {
		return out
	}
	return out
}

// queryCompanionPhonetic executes Tier 2E coarse phonetic syllable-bigram recall
// on bgm_phonetic_fts (3A boundary: strictly requires >=4 coarse syllables to
// avoid short 1-3 syllable homophone explosion).
func queryCompanionPhonetic(ctx context.Context, ftsDB *sql.DB, parsed ParsedQuery, limit int) []int64 {
	if ftsDB == nil || limit <= 0 {
		return nil
	}
	titles := parsed.lookupTitles()
	if len(titles) == 0 {
		return nil
	}
	maxTitles := min(2, len(titles))
	seen := make(map[int64]bool, limit*2)
	var out []int64

	runVariant := func(bis []string) {
		uniq := dedupeStringsPreserveOrder(bis)
		if len(uniq) < 2 || len(out) >= limit {
			return
		}
		// 1. Exact-all AND across up to 8 distinct syllable bigrams (fast indexed seek)
		andToks := uniq
		if len(andToks) > 8 {
			andToks = andToks[:8]
		}
		expr := buildFTSColumnExpr("skeletons", andToks, " AND ")
		added := 0
		func() {
			rows, err := ftsDB.QueryContext(ctx,
				`SELECT subject_id FROM bgm_phonetic_fts WHERE bgm_phonetic_fts MATCH ? LIMIT ?`,
				expr, limit)
			if err != nil {
				return
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil && id > 0 && !seen[id] {
					seen[id] = true
					out = append(out, id)
					added++
				}
			}
			_ = rows.Err()
		}()
		// 2. Bounded 2-bigram relaxed disjunction ONLY when strict AND returned 0 hits and len(uniq) >= 4
		if added == 0 && len(uniq) >= 4 && len(out) < limit {
			probe := uniq
			if len(probe) > 6 {
				probe = probe[:6]
			}
			var clauses []string
			for i := 0; i+1 < len(probe) && len(clauses) < 4; i += 2 {
				clauses = append(clauses, `("`+probe[i]+`" AND "`+probe[i+1]+`")`)
			}
			if len(probe) >= 3 && len(clauses) < 4 {
				clauses = append(clauses, `("`+probe[0]+`" AND "`+probe[len(probe)-1]+`")`)
			}
			relExpr := "skeletons : (" + strings.Join(clauses, " OR ") + ")"
			need := max(2, (len(uniq)*3+4)/5) // >= 60% syllable bigram hit
			func() {
				rows, err := ftsDB.QueryContext(ctx,
					`SELECT subject_id, skeletons FROM bgm_phonetic_fts WHERE bgm_phonetic_fts MATCH ? LIMIT 32`,
					relExpr)
				if err != nil {
					return
				}
				defer rows.Close()
				for rows.Next() {
					var id int64
					var skel string
					if rows.Scan(&id, &skel) != nil || id <= 0 || seen[id] {
						continue
					}
					if countFTSTokenHits(skel, uniq) >= need {
						seen[id] = true
						out = append(out, id)
						if len(out) >= limit {
							break
						}
					}
				}
				_ = rows.Err()
			}()
		}
	}

	for i := 0; i < maxTitles && len(out) < limit; i++ {
		pBi := PhoneticBigramTokens(titles[i], false)
		if len(pBi) >= 3 {
			runVariant(pBi)
		}
		var cBi []string
		if len(out) < 2 {
			cBi = PhoneticBigramTokens(titles[i], true)
			if len(cBi) >= 3 && !equalStringSlices(pBi, cBi) {
				runVariant(cBi)
			}
		}
		if len(out) < 2 && hasCJKPhoneticV3() && hasHanRune(titles[i]) {
			jpKun := PhoneticBigramTokensJP(titles[i], true)
			if len(jpKun) >= 3 && !equalStringSlices(jpKun, pBi) && !equalStringSlices(jpKun, cBi) {
				runVariant(jpKun)
			}
			if len(out) < 2 {
				jpOn := PhoneticBigramTokensJP(titles[i], false)
				if len(jpOn) >= 3 && !equalStringSlices(jpOn, pBi) && !equalStringSlices(jpOn, cBi) && !equalStringSlices(jpOn, jpKun) {
					runVariant(jpOn)
				}
			}
		}
	}
	return out
}

func mergePublisherStrings(base string, extras []string) string {
	if len(extras) == 0 {
		return base
	}
	var out []string
	seen := make(map[string]bool, 4+len(extras))
	add := func(raw string) {
		for _, part := range strings.Split(raw, "/") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			k := strings.ToLower(ToSimplified(p))
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, p)
		}
	}
	add(base)
	for _, ex := range extras {
		add(ex)
	}
	return strings.Join(out, " / ")
}

func extractFTSTokens(input string) []string {
	idx := cjk.FTSIndexText(input)
	if idx == "" {
		return nil
	}
	fields := strings.Fields(idx)
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f == cjk.FTSSeparator {
			break // ignore appended camel subparts duplicated after separator
		}
		out = append(out, f)
	}
	return out
}

func dedupeStringsPreserveOrder(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it != "" && !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	return out
}

func buildFTSColumnExpr(col string, toks []string, op string) string {
	if len(toks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(col)
	b.WriteString(" : (")
	for i, tok := range toks {
		if i > 0 {
			b.WriteString(op)
		}
		b.WriteByte('"')
		b.WriteString(strings.ReplaceAll(tok, `"`, `""`))
		b.WriteByte('"')
	}
	b.WriteByte(')')
	return b.String()
}

// buildFTSRelaxed3GramExpr builds a bounded disjunction of 3-token AND clauses
// so 1-2 character edits still recall reliably without scanning raw single-char
// OR posting lists across tens of thousands of CJK documents.
func buildFTSRelaxed3GramExpr(col string, toks []string) string {
	n := len(toks)
	if n < 3 {
		return buildFTSColumnExpr(col, toks, " AND ")
	}
	var triples [][3]int
	if n == 3 {
		triples = [][3]int{{0, 1, 2}}
	} else if n == 4 {
		// All 4 choose-3 combinations: exact 1-char edit guarantee on 4-token titles.
		triples = [][3]int{{0, 1, 2}, {0, 1, 3}, {0, 2, 3}, {1, 2, 3}}
	} else {
		// Overlapping head, tail, outer+mid, even-strided, and odd-strided 3-grams.
		mid := n / 2
		candidates := [][3]int{
			{0, 1, 2},
			{n - 3, n - 2, n - 1},
			{0, mid, n - 1},
			{0, 2, min(4, n-1)},
			{1, 3, min(5, n-1)},
		}
		seen := make(map[[3]int]bool, len(candidates))
		for _, c := range candidates {
			if c[0] < c[1] && c[1] < c[2] && !seen[c] {
				seen[c] = true
				triples = append(triples, c)
			}
		}
	}
	var b strings.Builder
	b.WriteString(col)
	b.WriteString(" : (")
	for i, tr := range triples {
		if i > 0 {
			b.WriteString(" OR ")
		}
		b.WriteByte('(')
		for j, idx := range tr {
			if j > 0 {
				b.WriteString(" AND ")
			}
			b.WriteByte('"')
			b.WriteString(strings.ReplaceAll(toks[idx], `"`, `""`))
			b.WriteByte('"')
		}
		b.WriteByte(')')
	}
	b.WriteByte(')')
	return b.String()
}

func countFTSTokenHits(indexed string, queryToks []string) int {
	if indexed == "" || len(queryToks) == 0 {
		return 0
	}
	set := make(map[string]struct{}, 64)
	for _, tok := range strings.Fields(indexed) {
		set[tok] = struct{}{}
	}
	hits := 0
	for _, qt := range queryToks {
		if _, ok := set[qt]; ok {
			hits++
		}
	}
	return hits
}

func isExtraTankobonTitle(name, nameCN string) bool {
	combined := strings.ToLower(ToSimplified(strings.TrimSpace(name + " " + nameCN)))
	if combined == "" {
		return false
	}
	for _, kw := range vmExtraCJKKeywords {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return vmExtraLatinRe.MatchString(combined)
}

// CountLinkedTankobonsBatch counts non-extra linked single-volume (relation_type=1003)
// tankobons for a batch of parent subject IDs using a single read-only SQL query.
// Used as fallback official volume count when bgm_subjects.total_volumes IS NULL.
func (a *ArchiveIndex) CountLinkedTankobonsBatch(ctx context.Context, subjectIDs []int64) (map[int64]int, error) {
	out := make(map[int64]int)
	if a == nil || len(subjectIDs) == 0 {
		return out, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	hasRel := a.hasRelationsTable
	a.mu.RUnlock()
	if db == nil || !hasRel {
		return out, nil
	}
	uniq := make([]int64, 0, len(subjectIDs))
	seen := make(map[int64]bool, len(subjectIDs))
	for _, id := range subjectIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return out, nil
	}
	const chunkSize = 200
	for start := 0; start < len(uniq); start += chunkSize {
		end := min(len(uniq), start+chunkSize)
		chunk := uniq[start:end]
		args := make([]any, len(chunk)+1)
		args[0] = relationTypeTankobon
		for i, id := range chunk {
			args[i+1] = id
		}
		if err := func() error {
			rows, err := db.QueryContext(ctx, database.ExpandInPlaceholders(`
SELECT r.subject_id, coalesce(c.name,''), coalesce(c.name_cn,'')
FROM bgm_subject_relations r
JOIN bgm_subjects c ON c.id = r.related_subject_id
WHERE r.relation_type = ? AND r.subject_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var parentID int64
				var cName, cNameCN string
				if rows.Scan(&parentID, &cName, &cNameCN) == nil {
					if !isExtraTankobonTitle(cName, cNameCN) {
						out[parentID]++
					}
				}
			}
			return rows.Err()
		}(); err != nil {
			msg := strings.ToLower(err.Error())
			if strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column") {
				return out, nil
			}
			return out, err
		}
	}
	return out, nil
}

// authorFallbackCharF1 computes character-multiset F1 between two normalized keys.
func charMultisetF1(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	if a == b {
		return 1
	}
	ca := make(map[rune]int, len(ra))
	for _, r := range ra {
		ca[r]++
	}
	cb := make(map[rune]int, len(rb))
	for _, r := range rb {
		cb[r]++
	}
	inter := 0
	for r, cntA := range ca {
		if cntB := cb[r]; cntB > 0 {
			inter += min(cntA, cntB)
		}
	}
	if inter == 0 {
		return 0
	}
	return float64(2*inter) / float64(len(ra)+len(rb))
}

func sortSearchHits(hits []SearchHit, exactQuery string, oneShot bool) {
	if len(hits) <= 1 {
		return
	}
	cands := make([]SubjectCandidate, len(hits))
	tierByID := make(map[int64]int, len(hits))
	for i, h := range hits {
		cands[i] = h.Candidate
		tierByID[h.Candidate.ID] = h.RecallTier
	}
	sortSubjectCandidates(cands, exactQuery, oneShot)
	for i, c := range cands {
		hits[i] = SearchHit{Candidate: c, RecallTier: tierByID[c.ID]}
	}
	_ = slices.Clip(hits)
}
