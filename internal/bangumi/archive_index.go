package bangumi

// INVARIANT(§2.8, §5.10, §5.16)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	OfficialArchiveMetaURL      = "https://raw.githubusercontent.com/bangumi/Archive/master/aux/latest.json"
	ChineseArchiveMetaURL       = "https://raw.githubusercontent.com/xJogger/bangumi-archive-zh/main/aux/latest.json"
	ChineseArchiveMirrorMetaURL = "https://dl.malpha.cc/metadata/bgm-zh-cn/latest.json"
	DefaultArchiveMetaURL       = ChineseArchiveMetaURL
	ArchiveSourceZH             = "zh_cn"
	ArchiveSourceOfficial       = "official"
	ArchiveSourceCustom         = "custom"
	SettingArchiveSource        = "bangumi_archive_source"
	SettingArchiveCustomMetaURL = "bangumi_archive_custom_url"
	archiveUserAgent            = "xJogger/fake-komga-115/2.5 (https://github.com/xJogger/MangaAlpha)"
	currentTermsSchemaVersion   = "6"
	currentImportFormatVersion  = "6"
	archiveSubjectCountKey      = "subject_count"
	archiveTankobonCountKey     = "tankobon_relation_count"
)

var (
	archiveSQLiteDriverMu     sync.RWMutex
	archiveSQLiteDriverName   = "sqlite"
	archiveSlowQueryThreshold time.Duration
	archiveSlowQueryLogger    *slog.Logger
)

func openArchiveSQLite(dsn string) (*sql.DB, error) {
	archiveSQLiteDriverMu.RLock()
	driverName := archiveSQLiteDriverName
	threshold := archiveSlowQueryThreshold
	logger := archiveSlowQueryLogger
	archiveSQLiteDriverMu.RUnlock()
	return database.OpenSQLiteWithSlowQuery(driverName, dsn, threshold, logger)
}

// SetTestSQLiteDriver overrides the SQLite driver name used by bangumi archive
// connections (production default is "sqlite") and returns a restore callback.
func SetTestSQLiteDriver(name string) func() {
	if strings.TrimSpace(name) == "" {
		name = "sqlite"
	}
	archiveSQLiteDriverMu.Lock()
	prev := archiveSQLiteDriverName
	archiveSQLiteDriverName = name
	archiveSQLiteDriverMu.Unlock()
	return func() {
		archiveSQLiteDriverMu.Lock()
		archiveSQLiteDriverName = prev
		archiveSQLiteDriverMu.Unlock()
	}
}

// TankobonSubject describes a single-volume (tankobon) entry linked from a series subject.
type TankobonSubject struct {
	RelationType  int               `json:"relationType"`
	RelationLabel string            `json:"relationLabel"`
	IsSeries      bool              `json:"isSeries"`
	SubTankobons  []TankobonSubject `json:"-"`
	SubjectID     int64             `json:"subjectId"`
	Name          string            `json:"name"`
	NameCN        string            `json:"nameCn"`
	Date          string            `json:"date"`
	Summary       string            `json:"summary"`
	ISBN          string            `json:"isbn"`
	Order         int               `json:"order"`
	NSFW          bool              `json:"nsfw"`
	NSFWKnown     bool              `json:"nsfwKnown"`
	CoverURL      string            `json:"coverUrl"`
}

type ArchiveStatus struct {
	NeedsTankobonReimport bool   `json:"needsTankobonReimport"`
	TankobonRelationCount int    `json:"tankobonRelationCount"`
	Ready                 bool   `json:"ready"`
	DumpName              string `json:"dumpName"`
	DumpCreatedAt         string `json:"dumpCreatedAt"`
	DumpDigest            string `json:"dumpDigest"`
	ImportedAt            string `json:"importedAt"`
	SubjectCount          int64  `json:"subjectCount"`
	Updating              bool   `json:"updating"`
	Phase                 string `json:"phase"`
	Downloaded            int64  `json:"downloadedBytes"`
	TotalBytes            int64  `json:"totalBytes"`
	LastError             string `json:"lastError"`
	LastCheckAt           string `json:"lastCheckAt"`
	LastCheckResult       string `json:"lastCheckResult"`
	LastSyncAt            string `json:"lastSyncAt"`
	LastSyncDump          string `json:"lastSyncDump"`
	LastSyncUpdatedSeries int    `json:"lastSyncUpdatedSeries"`
	LastSyncError         string `json:"lastSyncError"`
}

type ArchiveIndex struct {
	dir     string
	dbPath  string
	ftsPath string
	metaURL string
	logger  *slog.Logger

	clientMu   sync.RWMutex
	httpClient *http.Client
	proxyRaw   string

	mu                       sync.RWMutex
	ftsReadMu                sync.RWMutex // guards in-flight db/ftsDB reads against premature Close() during hot-swap/upgrade/close (ALWAYS outer to mu)
	db                       *sql.DB
	archiveEpoch             uint64 // incremented only on new archive import or Close(); preserved across local upgrade remounts
	ftsDB                    *sql.DB
	ftsSig                   string
	ftsBuildGen              uint64
	ftsCancel                context.CancelFunc
	ftsDoneCh                chan struct{}
	ftsWg                    sync.WaitGroup
	biEncOpMu                sync.Mutex
	biEncWg                  sync.WaitGroup
	biEncMu                  sync.RWMutex
	biEnc                    *biEncoderIndex
	biEncSig                 string
	biEncGen                 uint64
	biEncCancel              context.CancelFunc
	biEncDoneCh              chan struct{}
	biEncDeferred            bool
	biEncPendingSig          string
	upgradeCancel            context.CancelFunc
	upgradeDoneCh            chan struct{}
	upgradeWg                sync.WaitGroup
	upgradingSwap            bool
	updateWg                 sync.WaitGroup
	closed                   bool
	hasRelationsTable        bool
	importFormatVersion      string
	hasISBNCol               bool
	hasTotalEpisodesCol      bool
	primaryTitleOwners       map[string]int64
	primaryTitleOwnersLoaded bool
	status                   ArchiveStatus
	cancel                   context.CancelFunc
	onImport                 func()
	onUpdateDone             func(result, dumpName, errMsg string)
}

func NewArchiveIndex(dir string, logger *slog.Logger) (*ArchiveIndex, error) {
	idx, err := newArchiveIndexUnmounted(dir, logger, false)
	if err != nil {
		return nil, err
	}
	idx.mountAndScheduleUpgradeIfNeeded()
	return idx, nil
}

func newArchiveIndex(dir string, logger *slog.Logger, deferBiEncoder bool) (*ArchiveIndex, error) {
	idx, err := newArchiveIndexUnmounted(dir, logger, deferBiEncoder)
	if err != nil {
		return nil, err
	}
	idx.mountAndScheduleUpgradeIfNeeded()
	return idx, nil
}

func newArchiveIndexUnmounted(dir string, logger *slog.Logger, deferBiEncoder bool) (*ArchiveIndex, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	client, err := newArchiveDownloadClient("")
	if err != nil {
		return nil, err
	}
	idx := &ArchiveIndex{
		dir:           dir,
		dbPath:        filepath.Join(dir, "bangumi-archive.db"),
		ftsPath:       filepath.Join(dir, ftsCompanionFilename),
		metaURL:       DefaultArchiveMetaURL,
		httpClient:    client,
		logger:        logger,
		biEncDeferred: deferBiEncoder,
	}
	cleanupStaleFTSTempFiles(dir)
	return idx, nil
}

func (a *ArchiveIndex) SetMetaURL(metaURL string) {
	metaURL = strings.TrimSpace(metaURL)
	if metaURL == "" {
		metaURL = DefaultArchiveMetaURL
	}
	a.mu.Lock()
	a.metaURL = metaURL
	a.mu.Unlock()
}

func (a *ArchiveIndex) MetaURL() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if strings.TrimSpace(a.metaURL) == "" {
		return DefaultArchiveMetaURL
	}
	return a.metaURL
}

func (a *ArchiveIndex) SetProxyURL(proxyURL string) error {
	_, normalized, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return err
	}
	a.clientMu.RLock()
	same := a.httpClient != nil && a.proxyRaw == normalized
	a.clientMu.RUnlock()
	if same {
		return nil
	}
	nextClient, err := newArchiveDownloadClient(normalized)
	if err != nil {
		return err
	}
	a.clientMu.Lock()
	if a.httpClient != nil && a.proxyRaw == normalized {
		a.clientMu.Unlock()
		nextClient.CloseIdleConnections()
		return nil
	}
	prev := a.httpClient
	a.httpClient = nextClient
	a.proxyRaw = normalized
	a.clientMu.Unlock()
	if prev != nil {
		prev.CloseIdleConnections()
	}
	return nil
}

func (a *ArchiveIndex) clientAndProxy() (*http.Client, string) {
	a.clientMu.RLock()
	defer a.clientMu.RUnlock()
	return a.httpClient, a.proxyRaw
}

func (a *ArchiveIndex) Close() error {
	a.mu.Lock()
	a.closed = true
	a.archiveEpoch++
	a.ftsBuildGen++
	a.biEncGen++
	cancelUpdate := a.cancel
	cancelUpgrade := a.upgradeCancel
	a.upgradeCancel = nil
	cancelBiEnc := a.biEncCancel
	a.biEncCancel = nil
	cancelFTS := a.ftsCancel
	a.ftsCancel = nil
	a.mu.Unlock()

	if cancelUpdate != nil {
		cancelUpdate()
	}
	if cancelUpgrade != nil {
		cancelUpgrade()
	}
	if cancelBiEnc != nil {
		cancelBiEnc()
	}
	if cancelFTS != nil {
		cancelFTS()
	}

	a.upgradeWg.Wait()
	a.biEncWg.Wait()
	a.updateWg.Wait()
	a.ftsWg.Wait()

	a.ftsReadMu.Lock()
	a.mu.Lock()
	db := a.db
	a.db = nil
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	ftsDB := a.ftsDB
	a.ftsDB = nil
	a.ftsSig = ""
	a.biEncSig = ""
	a.biEncPendingSig = ""
	a.mu.Unlock()
	a.ftsReadMu.Unlock()
	a.clearBiEncoder()

	a.clientMu.RLock()
	client := a.httpClient
	a.clientMu.RUnlock()
	if client != nil {
		client.CloseIdleConnections()
	}
	if ftsDB != nil {
		_ = ftsDB.Close()
	}
	if db != nil {
		return db.Close()
	}
	return nil
}

func (a *ArchiveIndex) Status() ArchiveStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.status
}

// NeedsLegacyFormatUpgrade reports whether a ready index predates the current relation import.
func (a *ArchiveIndex) NeedsLegacyFormatUpgrade() (bool, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.status.Ready || !legacyArchiveFormat(a.importFormatVersion) {
		return false, ""
	}
	signature := archiveDumpSignature(a.status)
	if signature == "" {
		signature = "legacy:" + strconv.FormatInt(a.status.SubjectCount, 10)
	}
	return true, signature
}

func (a *ArchiveIndex) Ready() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.status.Ready && !a.closed && (a.db != nil || a.upgradingSwap)
}

func openArchiveReadOnlySnapshot(dbPath string, logger *slog.Logger) (
	db *sql.DB,
	meta map[string]string,
	caps archiveCapabilities,
	count int64,
	tankobons int64,
	backfill map[string]int64,
	ok bool,
) {
	opened, err := openArchiveSQLite(database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		if logger != nil {
			logger.Warn("open Bangumi archive index", "error", err)
		}
		return nil, nil, archiveCapabilities{}, 0, 0, nil, false
	}
	opened.SetMaxOpenConns(4)
	meta = map[string]string{}
	rows, err := opened.Query(`SELECT key,value FROM meta`)
	if err != nil {
		_ = opened.Close()
		return nil, nil, archiveCapabilities{}, 0, 0, nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			meta[k] = v
		}
	}
	_ = rows.Err()
	_ = rows.Close()

	caps = inspectArchiveCapabilities(opened)
	backfill = make(map[string]int64)
	readCount := func(key, query string, args ...any) int64 {
		if c, err := strconv.ParseInt(meta[key], 10, 64); err == nil && c >= 0 {
			return c
		}
		var c int64
		if err := opened.QueryRow(query, args...).Scan(&c); err == nil {
			backfill[key] = c
		}
		return c
	}
	count = readCount(archiveSubjectCountKey, `SELECT count(*) FROM bgm_subjects`)
	if caps.hasRelTable {
		tankobons = readCount(archiveTankobonCountKey,
			`SELECT count(*) FROM bgm_subject_relations WHERE relation_type=?`, relationTypeTankobon)
	}
	return opened, meta, caps, count, tankobons, backfill, true
}

func (a *ArchiveIndex) applyArchiveSnapshotLocked(meta map[string]string, caps archiveCapabilities, count, tankobons int64) {
	a.primaryTitleOwners = nil
	a.primaryTitleOwnersLoaded = false
	a.hasRelationsTable = caps.hasRelTable
	a.importFormatVersion = meta["import_format_version"]
	a.hasISBNCol = caps.hasISBNCol
	a.hasTotalEpisodesCol = caps.hasTotalEpisodesCol
	a.status.Ready = count > 0
	a.status.TankobonRelationCount = int(tankobons)
	a.status.NeedsTankobonReimport = a.status.Ready && legacyArchiveFormat(a.importFormatVersion)
	a.status.DumpName = meta["dump_name"]
	a.status.DumpCreatedAt = meta["dump_created_at"]
	a.status.DumpDigest = meta["dump_digest"]
	a.status.ImportedAt = meta["imported_at"]
	a.status.SubjectCount = count
	if !a.status.Updating {
		a.status.Phase = "idle"
	}
}

func (a *ArchiveIndex) openExistingIfPresent() {
	a.mountAndScheduleUpgradeIfNeeded()
}

// mountAndScheduleUpgradeIfNeeded mounts an existing bangumi-archive.db strictly
// read-only (<5ms, zero write transactions, zero full-table scans on cached counts)
// and defers any required schema/terms/index upgrade to a two-phase background worker.
func (a *ArchiveIndex) mountAndScheduleUpgradeIfNeeded() {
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
	a.cancelAndWaitBiEncoder()

	db, meta, caps, count, tankobons, backfill, ok := openArchiveReadOnlySnapshot(a.dbPath, a.logger)
	if !ok {
		return
	}

	schemaVer := meta["terms_schema_version"]
	needsUpgrade := archiveNeedsLocalUpgrade(schemaVer, caps, backfill)

	var (
		sig           string
		dumpDigest    string
		isReady       bool
		startUpgrade  bool
		upgradeCtx    context.Context
		upgradeCancel context.CancelFunc
		upgradeDoneCh chan struct{}
	)

	a.ftsReadMu.Lock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		a.ftsReadMu.Unlock()
		_ = db.Close()
		return
	}
	oldDB := a.db
	a.db = db
	a.applyArchiveSnapshotLocked(meta, caps, count, tankobons)
	sig = archiveFTSSignature(a.status)
	dumpDigest = strings.ToLower(strings.TrimSpace(a.status.DumpDigest))
	isReady = a.status.Ready
	if needsUpgrade && !a.status.Updating {
		upgradeCtx, upgradeCancel = context.WithCancel(context.Background())
		a.upgradeCancel = upgradeCancel
		upgradeDoneCh = make(chan struct{})
		a.upgradeDoneCh = upgradeDoneCh
		a.upgradeWg.Add(1)
		startUpgrade = true
	}
	a.mu.Unlock()
	if oldDB != nil {
		_ = oldDB.Close()
	}
	a.ftsReadMu.Unlock()

	if startUpgrade {
		go a.runBackgroundLocalUpgrade(upgradeCtx, upgradeCancel, upgradeDoneCh, schemaVer, caps, backfill)
		return
	}
	if isReady {
		a.syncCompanionFTSAsync(sig, dumpDigest)
		a.syncBiEncoderAsync(sig)
	}
}

func (a *ArchiveIndex) Search(
	ctx context.Context,
	parsed ParsedQuery,
	targetIsOneShot bool,
	limit int,
) ([]SubjectCandidate, error) {
	hits, err := a.SearchDetailed(ctx, parsed, targetIsOneShot, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SubjectCandidate, len(hits))
	for i, h := range hits {
		out[i] = h.Candidate
	}
	return out, nil
}

// SearchDetailed executes four-tier progressive offline recall across
// bangumi-archive.db and the lock-free companion bangumi-archive.fts.db:
//
//	Tier 2A: bgm_terms + bgm_extra_terms (resurrected split aliases) exact lookup
//	Tier 2B: B-Tree prefix lookup (when < 8 candidates)
//	Tier 2C: bgm_fts single-character FTS5 BM25 recall (when < 5 or no exact hit)
//	Tier 2D: bgm_author_works author-anchored fallback (when author hint exists and
//	         tiers 2A-2C yielded no high-confidence candidate)
func (a *ArchiveIndex) SearchDetailed(
	ctx context.Context,
	parsed ParsedQuery,
	targetIsOneShot bool,
	limit int,
) ([]SearchHit, error) {
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db, ftsDB, hasTotalEpisodes := a.db, a.ftsDB, a.hasTotalEpisodesCol
	a.mu.RUnlock()
	if db == nil {
		return nil, errors.New("Bangumi offline index is not initialized")
	}
	if limit <= 0 || limit > 50 {
		limit = 15
	}

	var keys []string
	for _, cand := range parsed.lookupTitles() {
		if k := NormalizeMatchKey(cand); k != "" {
			keys = appendUniqueText(keys, k)
		}
		if k := crossTitleKey(cand); k != "" {
			keys = appendUniqueText(keys, k)
		}
		if k := romanFoldTitleKey(cand); k != "" {
			keys = appendUniqueText(keys, k)
		}
	}
	if len(keys) == 0 && len(parsed.Authors) == 0 {
		return nil, nil
	}

	subjectTiers := make(map[int64]int)
	strongExactIDs := make(map[int64]bool)
	weakOnlyExtraIDs := make(map[int64]bool)
	recordTier := func(id int64, tier int) {
		if id <= 0 {
			return
		}
		if prev, ok := subjectTiers[id]; !ok || tier < prev {
			subjectTiers[id] = tier
		}
	}

	// Tier 2A: Exact dictionary lookup (bgm_terms + companion bgm_extra_terms).
	if len(keys) > 0 {
		args := make([]any, len(keys))
		for i, k := range keys {
			args[i] = k
		}
		rows, err := db.QueryContext(ctx,
			database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key IN (?...) LIMIT 120`, len(args)), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				strongExactIDs[id] = true
				delete(weakOnlyExtraIDs, id)
				recordTier(id, RecallTierExact)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		_ = rows.Close()

		if ftsDB != nil {
			if eRows, eErr := ftsDB.QueryContext(ctx,
				database.ExpandInPlaceholders(`SELECT subject_id, MIN(is_weak) FROM bgm_extra_terms WHERE term_key IN (?...) GROUP BY subject_id LIMIT 80`, len(args)), args...); eErr == nil {
				defer eRows.Close()
				for eRows.Next() {
					var id int64
					var isWeak int
					if eRows.Scan(&id, &isWeak) == nil {
						if isWeak == 0 {
							strongExactIDs[id] = true
							delete(weakOnlyExtraIDs, id)
							recordTier(id, RecallTierExact)
						} else if !strongExactIDs[id] {
							weakOnlyExtraIDs[id] = true
							recordTier(id, RecallTierExact)
						}
					}
				}
				_ = eRows.Err()
				_ = eRows.Close()
			} else if eRows, eErr := ftsDB.QueryContext(ctx,
				database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key IN (?...) LIMIT 80`, len(args)), args...); eErr == nil {
				defer eRows.Close()
				for eRows.Next() {
					var id int64
					if eRows.Scan(&id) == nil {
						recordTier(id, RecallTierExact)
					}
				}
				_ = eRows.Err()
				_ = eRows.Close()
			}
		}
	}

	// Tier 2B: B-Tree prefix fallback on top candidate keys.
	probePrefix := func(prefix string) {
		pRows, err := db.QueryContext(ctx,
			`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key>=? AND term_key<? LIMIT 60`,
			prefix, prefix+"\uffff")
		if err == nil {
			defer pRows.Close()
			for pRows.Next() {
				var id int64
				if pRows.Scan(&id) == nil {
					recordTier(id, RecallTierPrefix)
				}
			}
			_ = pRows.Err()
			_ = pRows.Close()
		}
		if ftsDB != nil {
			if epRows, eErr := ftsDB.QueryContext(ctx,
				`SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key>=? AND term_key<? LIMIT 40`,
				prefix, prefix+"\uffff"); eErr == nil {
				defer epRows.Close()
				for epRows.Next() {
					var id int64
					if epRows.Scan(&id) == nil {
						recordTier(id, RecallTierPrefix)
					}
				}
				_ = epRows.Err()
				_ = epRows.Close()
			}
		}
	}
	prefixKeys := keys[:min(2, len(keys))]
	if len(subjectTiers) < 8 {
		for _, key := range prefixKeys {
			if len([]rune(key)) >= 3 {
				probePrefix(key)
			}
		}
	}
	if len(subjectTiers) == 0 {
		for _, key := range prefixKeys {
			runes := []rune(key)
			if len(runes) < 8 {
				continue
			}
			probePrefix(string(runes[:max(6, len(runes)*2/3)]))
			if len(subjectTiers) == 0 && len(runes) >= 12 {
				probePrefix(string(runes[:max(6, len(runes)/2)]))
			}
		}
	}

	scoredHitIDs := make(map[int64]bool, 64)
	biEncScores := make(map[int64]float64)
	subCtx := analyzeSubtitleQuery(parsed)
	primaryOwners := a.getPrimaryTitleOwners(ctx, db)
	loadAndScore := func(ids []int64, allowAuthorFallback bool) ([]SearchHit, float64, error) {
		if len(ids) == 0 {
			return nil, 0, nil
		}
		idArgs := make([]any, len(ids))
		for i, id := range ids {
			idArgs[i] = id
		}
		sRows, err := db.QueryContext(ctx, archiveSubjectSelectInSQL(hasTotalEpisodes, len(idArgs)), idArgs...)
		if err != nil {
			return nil, 0, err
		}
		defer sRows.Close()

		var (
			hits    []SearchHit
			maxConf float64
		)
		primaryKey := ""
		if len(keys) > 0 {
			primaryKey = keys[0]
		}
		for sRows.Next() {
			cand, err := scanSubjectCandidateRowWithOwners(sRows, primaryOwners)
			if err != nil {
				return nil, 0, err
			}
			tier := subjectTiers[cand.ID]
			score, breakdown := scoreCandidateDetailedWithSubCtx(parsed, subCtx, cand, targetIsOneShot)
			if score == 0 && (tier == RecallTierFTS || tier == RecallTierPhonetic || tier == RecallTierBiEncoder || (allowAuthorFallback && tier == RecallTierAuthor)) {
				bestF1 := 0.0
				bestPhonF1 := 0.0
				for _, qk := range keys[:min(2, len(keys))] {
					qkFold := NormalizeMatchKey(normalizeNoToZhi(qk))
					for _, rawTitle := range []string{cand.NameCN, cand.Name} {
						if ck := NormalizeMatchKey(normalizeNoToZhi(rawTitle)); ck != "" {
							bestF1 = max(bestF1, charMultisetF1(qkFold, ck))
						}
					}
					for _, alt := range cand.AlternateTitles {
						for _, part := range SplitSafeAliases(alt.Title) {
							if ck := NormalizeMatchKey(normalizeNoToZhi(part)); ck != "" {
								bestF1 = max(bestF1, charMultisetF1(qkFold, ck))
							}
						}
					}
				}
				if tier == RecallTierPhonetic || tier == RecallTierBiEncoder {
					qLookup := parsed.lookupTitles()
					for _, qt := range qLookup[:min(2, len(qLookup))] {
						for _, rawTitle := range []string{cand.NameCN, cand.Name} {
							if pf := PhoneticSkeletonF1(qt, rawTitle); pf > bestPhonF1 {
								bestPhonF1 = pf
							}
						}
						for _, alt := range cand.AlternateTitles {
							if pf := PhoneticSkeletonF1(qt, alt.Title); pf > bestPhonF1 {
								bestPhonF1 = pf
							}
						}
					}
				}
				authorHit := false
				if len(parsed.Authors) > 0 && len(cand.Authors) > 0 {
					for _, qa := range parsed.Authors {
						qak := NormalizeMatchKey(qa)
						if len([]rune(qak)) < 2 || qak == primaryKey {
							continue
						}
						for _, ca := range cand.Authors {
							if authorsMatch(qa, ca.Name) {
								authorHit = true
								break
							}
						}
						if authorHit {
							break
						}
					}
				}
				if tier == RecallTierFTS && bestF1 >= 0.65 {
					// Fuzzy FTS5 character match (e.g. 1-2 char HK/TW variant).
					// Keep strictly below AutoMatchMinConfidence (0.72) unless Module C's
					// Head B + author/volume evidence confirms it.
					base := 0.36 + 0.28*bestF1
					if authorHit {
						base += 0.06
						breakdown.AuthorDelta = 0.14
					}
					score = round3(min(0.70, base))
					breakdown.TitleScore = round3(bestF1 * 0.72)
					breakdown.Final = score
				} else if tier == RecallTierPhonetic && bestPhonF1 >= 0.65 {
					// Tier 2E coarse phonetic recall (3A, >=4 syllables): keep strictly below
					// AutoMatchMinConfidence (0.72) so legacy callers never blind-bind purely
					// by phonetic overlap while letting MASM-CE v2 + author/volume verify.
					base := 0.34 + 0.24*bestPhonF1
					if authorHit {
						base += 0.08
						breakdown.AuthorDelta = 0.14
					}
					score = round3(min(0.66, base))
					breakdown.TitleScore = round3(max(bestF1*0.65, bestPhonF1*0.58))
					breakdown.Final = score
				} else if tier == RecallTierBiEncoder {
					cos := biEncScores[cand.ID]
					authorConflict := !authorHit && len(parsed.Authors) > 0 && len(cand.Authors) > 0
					if !authorConflict && cos >= biEncoderMinCosine && (bestPhonF1 >= 0.60 || bestF1 >= 0.55 || authorHit || cos >= 0.72) {
						sig := max(cos, max(bestPhonF1, bestF1))
						base := 0.34 + 0.24*sig
						if authorHit {
							base += 0.08
							breakdown.AuthorDelta = 0.14
						}
						score = round3(min(0.66, base))
						breakdown.TitleScore = round3(max(bestF1*0.65, max(bestPhonF1*0.58, cos*0.58)))
						breakdown.Final = score
					}
				} else if allowAuthorFallback && tier == RecallTierAuthor && authorHit {
					// Keep strictly below AutoMatchMinConfidence (0.72) so legacy callers
					// never blind-bind purely by author while letting Head B + volume
					// disambiguation inspect and decide.
					score = round3(min(0.62, 0.36+0.25*bestF1))
					breakdown.AuthorDelta = 0.14
					breakdown.TitleScore = round3(bestF1 * 0.5)
					breakdown.Final = score
				}
			}
			if weakOnlyExtraIDs[cand.ID] && breakdown.AuthorDelta <= 0 && score > 0.58 {
				// Weak split alias fragment (<=2 rune, zero overlap with primary title)
				// must never trigger high-confidence direct binding without author support.
				score = 0.58
				breakdown.Final = score
			}
			cand.Confidence = score
			cand.Breakdown = &breakdown
			if cand.Confidence > 0 {
				if cand.Confidence > maxConf {
					maxConf = cand.Confidence
				}
				scoredHitIDs[cand.ID] = true
				hits = append(hits, SearchHit{Candidate: cand, RecallTier: tier})
			}
		}
		if err := sRows.Err(); err != nil {
			return nil, 0, err
		}
		return hits, maxConf, nil
	}

	initialIDs := make([]int64, 0, len(subjectTiers))
	for id := range subjectTiers {
		initialIDs = append(initialIDs, id)
	}
	hits, maxConf, err := loadAndScore(initialIDs, false)
	if err != nil {
		return nil, err
	}

	hasCompatibleHighConfHit := func(list []SearchHit) bool {
		for _, h := range list {
			if h.Candidate.Confidence >= AutoMatchMinConfidence &&
				h.Candidate.Breakdown != nil &&
				h.Candidate.Breakdown.PlatformDelta >= 0 &&
				h.Candidate.Breakdown.EditionDelta >= 0 &&
				!weakOnlyExtraIDs[h.Candidate.ID] {
				return true
			}
		}
		return false
	}
	hasCompatibleHighConf := hasCompatibleHighConfHit(hits)

	// When Tiers 2A-2B yielded no edition/platform-compatible high-confidence hit
	// (e.g. a 5-rune HK/TW title like "异界笔记本" matching only a stripped alias on
	// "文库版" / "完全收录版"), probe the 1-rune trimmed exact stem (coverage >= 80%)
	// so the standard main edition enters the candidate pool immediately.
	if !hasCompatibleHighConf && len(prefixKeys) > 0 {
		var trimKeys []string
		for _, key := range prefixKeys {
			runes := []rune(key)
			if len(runes) >= 5 {
				trimKeys = appendUniqueText(trimKeys, string(runes[:len(runes)-1]))
			}
		}
		if len(trimKeys) > 0 {
			var trimIDs []int64
			trimArgs := make([]any, len(trimKeys))
			for i, k := range trimKeys {
				trimArgs[i] = k
			}
			if tRows, tErr := db.QueryContext(ctx,
				database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key IN (?...) LIMIT 60`, len(trimKeys)), trimArgs...); tErr == nil {
				defer tRows.Close()
				for tRows.Next() {
					var id int64
					if tRows.Scan(&id) == nil && id > 0 {
						if _, exists := subjectTiers[id]; !exists {
							subjectTiers[id] = RecallTierPrefix
							trimIDs = append(trimIDs, id)
						}
					}
				}
				_ = tRows.Err()
				_ = tRows.Close()
			}
			if ftsDB != nil {
				if etRows, eErr := ftsDB.QueryContext(ctx,
					database.ExpandInPlaceholders(`SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key IN (?...) AND is_weak=0 LIMIT 40`, len(trimKeys)), trimArgs...); eErr == nil {
					defer etRows.Close()
					for etRows.Next() {
						var id int64
						if etRows.Scan(&id) == nil && id > 0 {
							if _, exists := subjectTiers[id]; !exists {
								subjectTiers[id] = RecallTierPrefix
								trimIDs = append(trimIDs, id)
							}
						}
					}
					_ = etRows.Err()
					_ = etRows.Close()
				}
			}
			if len(trimIDs) > 0 {
				trimHits, trimMax, tErr := loadAndScore(trimIDs, false)
				if tErr == nil {
					hits = append(hits, trimHits...)
					if trimMax > maxConf {
						maxConf = trimMax
					}
					if !hasCompatibleHighConf {
						hasCompatibleHighConf = hasCompatibleHighConfHit(trimHits)
					}
				}
			}
		}

		// When a long compound/spin-off title (>= 10 runes) already had initial Tier 2A/2B
		// hits (so the len(subjectTiers)==0 shortened probe above was skipped) yet none was a
		// compatible high-confidence hit (e.g. blocked parent work), probe a bounded 2/3 prefix
		// on the primary title key so spin-offs with trailing transliteration differences enter hits.
		if !hasCompatibleHighConf && len(initialIDs) > 0 {
			var shortPrefixIDs []int64
			for _, key := range prefixKeys[:min(1, len(prefixKeys))] {
				runes := []rune(key)
				if len(runes) < 10 {
					continue
				}
				pref := string(runes[:max(6, len(runes)*2/3)])
				func() {
					pRows, pErr := db.QueryContext(ctx,
						`SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key>=? AND term_key<? LIMIT 30`,
						pref, pref+"\uffff")
					if pErr != nil {
						return
					}
					defer pRows.Close()
					for pRows.Next() {
						var id int64
						if pRows.Scan(&id) == nil && id > 0 {
							if _, exists := subjectTiers[id]; !exists {
								subjectTiers[id] = RecallTierPrefix
								shortPrefixIDs = append(shortPrefixIDs, id)
							}
						}
					}
					_ = pRows.Err()
				}()
			}
			if len(shortPrefixIDs) > 0 {
				spHits, spMax, spErr := loadAndScore(shortPrefixIDs, false)
				if spErr == nil {
					hits = append(hits, spHits...)
					if spMax > maxConf {
						maxConf = spMax
					}
					if !hasCompatibleHighConf {
						hasCompatibleHighConf = hasCompatibleHighConfHit(spHits)
					}
				}
			}
		}
	}

	// Tier 2C: Companion FTS5 single-character BM25 recall when Tiers 2A-2B produced
	// no edition/platform-compatible high-confidence match yet.
	if ftsDB != nil && len(keys) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) {
		var newFTSIDs []int64
		for _, id := range queryCompanionFTS(ctx, ftsDB, parsed, 20) {
			if _, exists := subjectTiers[id]; !exists {
				subjectTiers[id] = RecallTierFTS
				newFTSIDs = append(newFTSIDs, id)
			}
		}
		if len(newFTSIDs) > 0 {
			ftsHits, ftsMax, fErr := loadAndScore(newFTSIDs, false)
			if fErr == nil {
				hits = append(hits, ftsHits...)
				if ftsMax > maxConf {
					maxConf = ftsMax
				}
				if !hasCompatibleHighConf {
					hasCompatibleHighConf = hasCompatibleHighConfHit(ftsHits)
				}
			}
		}
	}

	// Tier 2D: Author-anchored fallback via bgm_author_works when clear author hints exist
	// and Tiers 2A-2C produced no edition/platform-compatible high-confidence match.
	if ftsDB != nil && len(parsed.Authors) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) {
		primaryKey := ""
		if len(keys) > 0 {
			primaryKey = keys[0]
		}
		var newAuthorIDs []int64
		for _, id := range queryCompanionAuthors(ctx, ftsDB, parsed, primaryKey, 120) {
			if _, exists := subjectTiers[id]; !exists || (subCtx.subHanKey != "" && !scoredHitIDs[id]) {
				subjectTiers[id] = RecallTierAuthor
				newAuthorIDs = append(newAuthorIDs, id)
			}
		}
		if len(newAuthorIDs) > 0 {
			extraHits, aMax, aErr := loadAndScore(newAuthorIDs, true)
			if aErr == nil {
				hits = append(hits, extraHits...)
				if aMax > maxConf {
					maxConf = aMax
				}
				if !hasCompatibleHighConf {
					hasCompatibleHighConf = hasCompatibleHighConfHit(extraHits)
				}
			}
		}
	}

	// Tier 2E: Coarse phonetic syllable-bigram recall via bgm_phonetic_fts (3A boundary:
	// strictly >=4 syllables; triggered only when Tiers 2A-2D found no compatible high-conf hit).
	if ftsDB != nil && len(keys) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) {
		var newPhonIDs []int64
		for _, id := range queryCompanionPhonetic(ctx, ftsDB, parsed, 16) {
			if _, exists := subjectTiers[id]; !exists {
				subjectTiers[id] = RecallTierPhonetic
				newPhonIDs = append(newPhonIDs, id)
			}
		}
		if len(newPhonIDs) > 0 {
			phonHits, pMax, pErr := loadAndScore(newPhonIDs, false)
			if pErr == nil {
				hits = append(hits, phonHits...)
				if pMax > maxConf {
					maxConf = pMax
				}
				if !hasCompatibleHighConf {
					hasCompatibleHighConf = hasCompatibleHighConfHit(phonHits)
				}
			}
		}
	}

	// Tier 2F: Dynamic in-memory 64-bit POPCNT + 64d int8 bi-encoder recall
	// (only when biEnc is mounted and Tiers 2A-2E found no compatible high-conf hit).
	if len(keys) > 0 && (maxConf < AutoMatchMinConfidence || !hasCompatibleHighConf) && a.BiEncoderReady() {
		qLookup := parsed.lookupTitles()
		var newBiIDs []int64
		for _, qt := range qLookup[:min(2, len(qLookup))] {
			for _, bh := range a.QueryBiEncoderTopK(qt, biEncoderMaxTopK) {
				if bh.CosineScore < biEncoderMinCosine {
					continue
				}
				if prev, ok := biEncScores[bh.SubjectID]; !ok || bh.CosineScore > prev {
					biEncScores[bh.SubjectID] = bh.CosineScore
				}
				if _, exists := subjectTiers[bh.SubjectID]; !exists {
					subjectTiers[bh.SubjectID] = RecallTierBiEncoder
					newBiIDs = append(newBiIDs, bh.SubjectID)
				}
			}
		}
		if len(newBiIDs) > 0 {
			biHits, _, bErr := loadAndScore(newBiIDs, false)
			if bErr == nil {
				hits = append(hits, biHits...)
			}
		}
	}

	if len(hits) == 0 {
		return nil, nil
	}
	exactQuery := parsed.Raw
	if len(parsed.Candidates) > 0 {
		exactQuery = parsed.Candidates[0]
	}
	sortSearchHits(hits, exactQuery, targetIsOneShot)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (a *ArchiveIndex) SubjectByID(ctx context.Context, subjectID int64) (SubjectCandidate, bool, error) {
	if a == nil {
		return SubjectCandidate{}, false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db, hasTotalEpisodes := a.db, a.hasTotalEpisodesCol
	a.mu.RUnlock()
	if db == nil {
		return SubjectCandidate{}, false, nil
	}
	primaryOwners := a.getPrimaryTitleOwners(ctx, db)
	row := db.QueryRowContext(ctx, archiveSubjectSelectByIDSQL(hasTotalEpisodes), subjectID)
	cand, err := scanSubjectCandidateRowWithOwners(row, primaryOwners)
	if errors.Is(err, sql.ErrNoRows) {
		return SubjectCandidate{}, false, nil
	}
	if err != nil {
		return SubjectCandidate{}, false, err
	}
	cand.Confidence = 1.0
	return cand, true, nil
}

// SummaryByID performs a fast primary-key lookup of a subject's summary from the local archive index.
func (a *ArchiveIndex) SummaryByID(ctx context.Context, subjectID int64) (string, bool, error) {
	if a == nil || subjectID <= 0 {
		return "", false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return "", false, nil
	}
	var summary string
	err := db.QueryRowContext(ctx, `SELECT summary FROM bgm_subjects WHERE id=?`, subjectID).Scan(&summary)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return "", false, nil
	}
	return summary, true, nil
}

// Tankobons returns linked tankobon single-volume subjects for parentSubjectID from the local archive DB.
// On older archive databases lacking bgm_subject_relations, it gracefully returns (nil, false, nil).
func (a *ArchiveIndex) Tankobons(ctx context.Context, parentSubjectID int64) ([]TankobonSubject, bool, error) {
	if a == nil || parentSubjectID <= 0 {
		return nil, false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	hasRel := a.hasRelationsTable
	hasISBN := a.hasISBNCol
	a.mu.RUnlock()
	if db == nil || !hasRel {
		return nil, false, nil
	}

	items, err := loadArchiveTankobonsBatch(ctx, db, hasISBN, []int64{parentSubjectID})
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column") {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := items[parentSubjectID]
	return out, len(out) > 0, nil
}

func (a *ArchiveIndex) loadSubjectsBatchForSync(ctx context.Context, expectedDumpSig string, ids []int64) (map[int64]SubjectCandidate, error) {
	if a == nil || len(ids) == 0 {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db, hasTotalEpisodes, closed := a.db, a.hasTotalEpisodesCol, a.closed
	curSig := seriesBackfillSignature(a.status)
	a.mu.RUnlock()
	if closed || db == nil || (expectedDumpSig != "" && curSig != expectedDumpSig) {
		return nil, errors.New("Bangumi archive changed during offline metadata sync")
	}
	primaryOwners := a.getPrimaryTitleOwners(ctx, db)
	return loadArchiveSubjectsBatch(ctx, db, hasTotalEpisodes, ids, primaryOwners)
}

func (a *ArchiveIndex) matchesTankobonSyncLocked(expectedEpoch uint64, expectedSig string) bool {
	if a.closed || a.db == nil || a.archiveEpoch != expectedEpoch {
		return false
	}
	if expectedSig != "" && tankobonBackfillSignature(a.status) != expectedSig {
		return false
	}
	return true
}

func (a *ArchiveIndex) matchesTankobonSync(expectedEpoch uint64, expectedSig string) bool {
	if a == nil {
		return false
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.matchesTankobonSyncLocked(expectedEpoch, expectedSig)
}

func (a *ArchiveIndex) loadBookRelationsBatchForSync(ctx context.Context, expectedEpoch uint64, expectedSig string, parents []int64, automatic bool) (map[int64]SeriesBookRelations, error) {
	if a == nil || len(parents) == 0 {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	if !a.matchesTankobonSyncLocked(expectedEpoch, expectedSig) {
		a.mu.RUnlock()
		return nil, errors.New("Bangumi archive changed during tankobon backfill")
	}
	db, hasISBN := a.db, a.hasISBNCol
	a.mu.RUnlock()
	return loadArchiveBookRelations(ctx, db, hasISBN, parents, automatic)
}

func (a *ArchiveIndex) loadBookSubjectsBatchForSync(ctx context.Context, expectedEpoch uint64, expectedSig string, ids []int64) (map[int64]TankobonSubject, error) {
	if a == nil || len(ids) == 0 {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	if !a.matchesTankobonSyncLocked(expectedEpoch, expectedSig) {
		a.mu.RUnlock()
		return nil, errors.New("Bangumi archive changed during tankobon backfill")
	}
	db, hasISBN := a.db, a.hasISBNCol
	a.mu.RUnlock()
	return loadArchiveBookSubjects(ctx, db, hasISBN, ids)
}

func loadArchiveTankobonsBatch(ctx context.Context, db *sql.DB, hasISBN bool, parents []int64) (map[int64][]TankobonSubject, error) {
	return loadArchiveRelatedRows(ctx, db, hasISBN, parents, []int{relationTypeTankobon})
}

const archiveSubjectBaseColumns = `id,platform,is_series,coalesce(is_nsfw,0),name,name_cn,summary,publisher,status,release_date,
 total_volumes,score,rank,genres_json,tags_json,authors_json,aliases_json`

func archiveSubjectSelectByIDSQL(hasTotalEpisodes bool) string {
	if hasTotalEpisodes {
		return "SELECT " + archiveSubjectBaseColumns + ",total_episodes FROM bgm_subjects WHERE id=?"
	}
	return "SELECT " + archiveSubjectBaseColumns + ",NULL FROM bgm_subjects WHERE id=?"
}

func archiveSubjectSelectInSQL(hasTotalEpisodes bool, count int) string {
	if hasTotalEpisodes {
		return database.ExpandInPlaceholders("SELECT "+archiveSubjectBaseColumns+",total_episodes FROM bgm_subjects WHERE id IN (?...)", count)
	}
	return database.ExpandInPlaceholders("SELECT "+archiveSubjectBaseColumns+",NULL FROM bgm_subjects WHERE id IN (?...)", count)
}

// loadPrimaryTitleOwners scans bgm_terms WHERE is_primary = 1 into an immutable map of
// normalized primary title key -> sole owner subject_id (or -1 when >= 2 subjects share
// the exact same primary key). Used by both companion FTS building and query-time
// candidate scanning so 1B cross-lingual aliases never collide with another book's
// primary title.
func loadPrimaryTitleOwners(ctx context.Context, db *sql.DB) (map[string]int64, error) {
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT term_key, subject_id FROM bgm_terms WHERE is_primary = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owners := make(map[string]int64, 200000)
	for rows.Next() {
		var tk string
		var sid int64
		if rows.Scan(&tk, &sid) == nil && tk != "" {
			if prev, exists := owners[tk]; !exists {
				owners[tk] = sid
			} else if prev != sid {
				owners[tk] = -1
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return owners, nil
}

func (a *ArchiveIndex) getPrimaryTitleOwners(ctx context.Context, db *sql.DB) map[string]int64 {
	if a == nil || db == nil {
		return nil
	}
	crossDict := DefaultCrossLingualDict()
	if crossDict == nil || crossDict.Len() == 0 {
		return nil
	}
	a.mu.RLock()
	if a.db == db && a.primaryTitleOwnersLoaded {
		owners := a.primaryTitleOwners
		a.mu.RUnlock()
		return owners
	}
	a.mu.RUnlock()

	owners, err := loadPrimaryTitleOwners(ctx, db)
	if err != nil {
		return nil
	}
	a.mu.Lock()
	if a.db == db {
		if a.primaryTitleOwnersLoaded {
			owners = a.primaryTitleOwners
		} else {
			a.primaryTitleOwners = owners
			a.primaryTitleOwnersLoaded = true
		}
	}
	a.mu.Unlock()
	return owners
}

func scanSubjectCandidateRow(scanner interface{ Scan(...any) error }) (SubjectCandidate, error) {
	return scanSubjectCandidateRowWithOwners(scanner, nil)
}

func scanSubjectCandidateRowWithOwners(scanner interface{ Scan(...any) error }, primaryTitleOwners map[string]int64) (SubjectCandidate, error) {
	var (
		c                          SubjectCandidate
		isSeries                   int
		isNSFW                     int
		totalVols, totalEpisodes   sql.NullInt64
		score                      sql.NullFloat64
		genresJSON, tagsJSON       string
		authorsJSON, altTitlesJSON string
	)
	if err := scanner.Scan(
		&c.ID, &c.Platform, &isSeries, &isNSFW, &c.Name, &c.NameCN, &c.Summary,
		&c.Publisher, &c.Status, &c.ReleaseDate, &totalVols, &score, &c.Rank,
		&genresJSON, &tagsJSON, &authorsJSON, &altTitlesJSON, &totalEpisodes,
	); err != nil {
		return SubjectCandidate{}, err
	}
	c.PlatformLabel = PlatformName(c.Platform)
	c.IsSeries = isSeries != 0
	c.NSFW = isNSFW != 0
	c.CoverURL = CoverEndpointURL(c.ID)
	if totalVols.Valid && totalVols.Int64 > 0 {
		v := int(totalVols.Int64)
		c.TotalVolumes = &v
	}
	if totalEpisodes.Valid && totalEpisodes.Int64 > 0 {
		v := int(totalEpisodes.Int64)
		c.TotalEpisodes = &v
	}
	if score.Valid && score.Float64 > 0 {
		v := score.Float64
		c.Score = &v
	}
	_ = json.Unmarshal([]byte(genresJSON), &c.Genres)
	_ = json.Unmarshal([]byte(tagsJSON), &c.Tags)
	_ = json.Unmarshal([]byte(authorsJSON), &c.Authors)
	extraDictAliases, extraDictPubs := DefaultCrossLingualDict().Lookup(c.ID)
	if len(extraDictPubs) > 0 {
		c.Publisher = mergePublisherStrings(c.Publisher, extraDictPubs)
	}
	var rawAlts []database.AlternateTitle
	_ = json.Unmarshal([]byte(altTitlesJSON), &rawAlts)
	if len(rawAlts) > 0 || len(extraDictAliases) > 0 {
		authorPubKeys := buildSubjectAuthorPubKeys(c.Authors, c.Publisher)
		expanded := make([]database.AlternateTitle, 0, len(rawAlts)+len(extraDictAliases))
		seenAlt := make(map[string]bool, len(rawAlts)+len(extraDictAliases))
		seenAltKey := make(map[string]bool, len(rawAlts)+len(extraDictAliases))
		splitKeys := make(map[string]bool)
		intactKeys := make(map[string]bool)
		weakKeys := make(map[string]bool)
		strongKeys := make(map[string]bool)
		for _, alt := range rawAlts {
			rawTitle := strings.TrimSpace(alt.Title)
			parts := SplitSafeAliases(rawTitle)
			if len(parts) == 0 {
				parts = []string{rawTitle}
			}
			isSplit := len(parts) > 1
			// Preserve intact sentence-style aliases containing Japanese/Chinese enumeration
			// comma "、" (e.g. "勇者大人、洗澡水温合适吗？") alongside split parts so exact
			// lookup and Head B never lose the original unsplit alias.
			if isSplit && strings.Contains(rawTitle, "、") && !seenAlt[rawTitle] {
				if rk := NormalizeMatchKey(rawTitle); rk != "" && !authorPubKeys[rk] {
					intactKeys[rk] = true
					strongKeys[rk] = true
					seenAltKey[rk] = true
					seenAlt[rawTitle] = true
					expanded = append(expanded, database.AlternateTitle{Label: alt.Label, Title: rawTitle})
				}
			}
			for _, part := range parts {
				if part == "" {
					continue
				}
				k := NormalizeMatchKey(part)
				if isSplit && k != "" && authorPubKeys[k] {
					// Discard glued-alias fragment colliding with this subject's own author/publisher
					// (e.g. "StudioAlpha/奇迹.轨迹" -> drop fake title "StudioAlpha", keep "奇迹.轨迹").
					continue
				}
				if k != "" {
					if isSplit {
						splitKeys[k] = true
						if isWeakSplitAliasFragment(part, c.NameCN, c.Name) {
							weakKeys[k] = true
						} else {
							strongKeys[k] = true
						}
					} else {
						intactKeys[k] = true
						strongKeys[k] = true
					}
					seenAltKey[k] = true
				}
				if seenAlt[part] {
					continue
				}
				seenAlt[part] = true
				expanded = append(expanded, database.AlternateTitle{Label: alt.Label, Title: part})
			}
		}
		for _, da := range extraDictAliases {
			da = strings.TrimSpace(da)
			if da == "" {
				continue
			}
			k := NormalizeMatchKey(da)
			if len([]rune(k)) < 2 || authorPubKeys[k] {
				continue
			}
			if owner, exists := primaryTitleOwners[k]; exists && owner != c.ID {
				continue
			}
			intactKeys[k] = true
			strongKeys[k] = true
			if seenAlt[da] || seenAltKey[k] {
				continue
			}
			seenAlt[da] = true
			seenAltKey[k] = true
			expanded = append(expanded, database.AlternateTitle{Label: "权威异译", Title: da})
		}
		c.AlternateTitles = expanded
		for k := range splitKeys {
			if !intactKeys[k] {
				c.splitAliasKeys = append(c.splitAliasKeys, k)
			}
		}
		for k := range weakKeys {
			if !strongKeys[k] {
				c.weakSplitAliasKeys = append(c.weakSplitAliasKeys, k)
			}
		}
	}
	return c, nil
}
