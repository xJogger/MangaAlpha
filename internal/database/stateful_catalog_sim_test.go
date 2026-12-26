package database_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
	"github.com/xJogger/fake-komga-115/internal/testutil/unpacktrap"
)

const (
	simLibLocal   = "lib_local"
	simLibLocal2  = "lib_local2"
	simLibGDCrypt = "lib_gd_crypt"
	simLibRMA     = "lib_rma"
	simLibSuw     = "lib_suw"
	simReaderID   = "reader_sub"
)

var simBaseLibs = []string{simLibLocal, simLibLocal2, simLibGDCrypt, simLibRMA, simLibSuw}
var simPhysicalBaseLibs = []string{simLibLocal, simLibLocal2, simLibGDCrypt}
var simVirtualBaseLibs = []string{simLibRMA, simLibSuw}

type simSeriesSpec struct {
	key    string // matches NormalizeUnionSeriesPath(rootName + "/" + name) across all 4 sources
	maID   string // stable upstream remote_ma series ID
	suwID  int    // stable upstream Suwayomi manga ID
	name   string
	isNSFW bool
}

var simSeriesPool = []simSeriesSpec{
	{key: "Alpha", maID: "alpha", suwID: 1, name: "Alpha", isNSFW: false},
	{key: "Beta", maID: "beta", suwID: 2, name: "Beta", isNSFW: false},
	{key: "星尘航海录", maID: "starcjk", suwID: 3, name: "星尘航海录", isNSFW: false},
	{key: "黎明之刃", maID: "dawncjk", suwID: 4, name: "黎明之刃", isNSFW: false},
	{key: "NightArchive", maID: "nightnsfw", suwID: 5, name: "NightArchive", isNSFW: true},
	{key: "SuwClash", maID: "suwclash", suwID: 6, name: "SuwClash", isNSFW: false},
}

func simSeriesSpecByKey(key string) (simSeriesSpec, bool) {
	for _, spec := range simSeriesPool {
		if spec.key == key {
			return spec, true
		}
	}
	return simSeriesSpec{}, false
}

type simActionKind uint8

const (
	ActCreateOrToggleLibrary simActionKind = iota
	ActMutateSourceTree
	ActRunFullScan
	ActCommitScopedRefresh
	ActMutateUnionLayers
	ActCalibrateColdBookSize
	ActSaveReadProgress
	ActClearProgressTombstone
	ActDeleteAndRestoreUD03
	ActMutateUserACL
	ActQueryCatalogAndMountSnapshot
	ActDrainSearchFTS
	simActionKindCount
)

func (k simActionKind) String() string {
	switch k {
	case ActCreateOrToggleLibrary:
		return "ActCreateOrToggleLibrary"
	case ActMutateSourceTree:
		return "ActMutateSourceTree"
	case ActRunFullScan:
		return "ActRunFullScan"
	case ActCommitScopedRefresh:
		return "ActCommitScopedRefresh"
	case ActMutateUnionLayers:
		return "ActMutateUnionLayers"
	case ActCalibrateColdBookSize:
		return "ActCalibrateColdBookSize"
	case ActSaveReadProgress:
		return "ActSaveReadProgress"
	case ActClearProgressTombstone:
		return "ActClearProgressTombstone"
	case ActDeleteAndRestoreUD03:
		return "ActDeleteAndRestoreUD03"
	case ActMutateUserACL:
		return "ActMutateUserACL"
	case ActQueryCatalogAndMountSnapshot:
		return "ActQueryCatalogAndMountSnapshot"
	case ActDrainSearchFTS:
		return "ActDrainSearchFTS"
	default:
		return fmt.Sprintf("UnknownAction(%d)", k)
	}
}

// simAction is a purely symbolic, replayable action so ddmin can remove arbitrary
// subsets without dangling database primary keys.
type simAction struct {
	Kind    simActionKind
	LibIdx  int
	SerIdx  int
	BookIdx int
	UserIdx int // 0 = admin, 1 = reader_sub
	ParamA  int
	ParamB  int
	Mask    int
	FlagA   bool
	FlagB   bool
}

func (a simAction) String() string {
	return fmt.Sprintf("%s(lib=%d ser=%d book=%d user=%d a=%d b=%d mask=%d fA=%v fB=%v)",
		a.Kind, a.LibIdx, a.SerIdx, a.BookIdx, a.UserIdx, a.ParamA, a.ParamB, a.Mask, a.FlagA, a.FlagB)
}

// Weighted action table keeps all 12 actions thoroughly exercised across every seed batch
// while balancing heavy multi-tx macro actions (UD-03 delete/restore, full catalog+mount snapshot)
// against lighter state-space transitions.
var simWeightedActions = []simActionKind{
	ActCreateOrToggleLibrary,
	ActMutateSourceTree, ActMutateSourceTree, ActMutateSourceTree,
	ActRunFullScan, ActRunFullScan,
	ActCommitScopedRefresh, ActCommitScopedRefresh,
	ActMutateUnionLayers, ActMutateUnionLayers,
	ActCalibrateColdBookSize, ActCalibrateColdBookSize,
	ActSaveReadProgress, ActSaveReadProgress, ActSaveReadProgress,
	ActClearProgressTombstone, ActClearProgressTombstone,
	ActDeleteAndRestoreUD03,
	ActMutateUserACL, ActMutateUserACL,
	ActQueryCatalogAndMountSnapshot,
	ActDrainSearchFTS, ActDrainSearchFTS,
}

func generateSimActions(seed uint64, steps int) []simAction {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	out := make([]simAction, steps)
	for i := range steps {
		var kind simActionKind
		// Ensure early steps bootstrap multiple libraries & union quickly while staying
		// fully driven by the seed RNG.
		switch {
		case i < len(simBaseLibs):
			kind = ActCreateOrToggleLibrary
		case i == len(simBaseLibs):
			kind = ActMutateSourceTree
		case i == len(simBaseLibs)+1:
			kind = ActRunFullScan
		default:
			kind = simWeightedActions[rng.IntN(len(simWeightedActions))]
		}
		libIdx := rng.IntN(len(simBaseLibs))
		if i < len(simBaseLibs) {
			libIdx = i
		} else if i == len(simBaseLibs)+1 {
			libIdx = out[len(simBaseLibs)].LibIdx
		}
		out[i] = simAction{
			Kind:    kind,
			LibIdx:  libIdx,
			SerIdx:  rng.IntN(len(simSeriesPool)),
			BookIdx: rng.IntN(3),
			UserIdx: rng.IntN(2),
			ParamA:  rng.IntN(32),
			ParamB:  rng.IntN(32),
			Mask:    rng.IntN(16),
			FlagA:   rng.IntN(2) == 1,
			FlagB:   rng.IntN(2) == 1,
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Naive pure-Go reference model (independent of SQLite internals)
// ---------------------------------------------------------------------------

type refUpstreamBook struct {
	fileID          string
	remoteBookID    string // remote_ma upstream book ID
	suwChapterID    int    // Suwayomi integer chapter ID
	suwRawName      string // raw Suwayomi chapter name before formatSuwayomiChapterName
	suwScanlator    string
	suwSourceOrder  int
	name            string
	size            int64
	rawSize         int64
	needCalibration bool
	sha1            string
	numberSort      float64
	modTime         time.Time
}

type refUpstreamSeries struct {
	key     string
	cid     string
	name    string
	relPath string
	isNSFW  bool
	books   map[string]*refUpstreamBook // keyed by fileID
}

type refBook struct {
	dbID            string
	seriesDBID      string
	seriesKey       string
	libID           string
	fileID          string
	name            string
	size            int64
	rawSize         int64
	needCalibration bool
	numberSort      float64
}

type refSeries struct {
	dbID            string
	libID           string
	key             string
	cid             string
	name            string
	relPath         string
	isNSFW          bool
	manualTitle     string
	manualTitleLock bool
	books           map[string]*refBook // keyed by fileID
}

type refLibrary struct {
	id           string
	provider     string
	cryptEnabled bool
	created      bool
	enabled      bool
	series       map[string]*refSeries // keyed by seriesKey (NormalizeUnionSeriesPath)
}

type refProgress struct {
	exists        bool
	page          int
	completed     bool
	updatedAtNano int64
	tombstoneNano int64
}

type refUserBookKey struct {
	userID string
	bookID string
}

type refReaderACL struct {
	allLibraries  bool
	allowedLibs   map[string]bool
	mountableLibs map[string]bool
	allowNSFW     bool
	showNSFW      bool
}

func (a refReaderACL) effectiveShowNSFW() bool { return a.allowNSFW && a.showNSFW }

func (a refReaderACL) allowsLibrary(libID string) bool {
	if libID == simLibRMA {
		return false
	}
	if a.allLibraries {
		return true
	}
	return a.allowedLibs[libID]
}

func (a refReaderACL) canMountLibrary(libID string) bool {
	if libID == "" || !a.allowsLibrary(libID) {
		return false
	}
	return a.mountableLibs[libID]
}

type refUnionBook struct {
	dbID       string
	seriesDBID string
	seriesKey  string
	fileKey    string // sKey + "\x00" + name
	name       string
	size       int64
	winLibID   string
	winBookID  string
	sourceIDs  []string // ordered by priority asc
}

type refUnionSeries struct {
	dbID   string
	key    string
	name   string
	isNSFW bool
	books  map[string]*refUnionBook // keyed by fileKey
}

type refCatalogModel struct {
	upstream map[string]map[string]*refUpstreamSeries // libID -> seriesKey -> upstream series
	libs     map[string]*refLibrary

	unionCreated bool
	unionID      string
	unionEnabled bool
	unionMembers []string // priority order
	unionSeries  map[string]*refUnionSeries

	progress map[refUserBookKey]*refProgress
	acl      refReaderACL

	crossSeriesZeroSizeMismatches int
}

func newRefCatalogModel() *refCatalogModel {
	m := &refCatalogModel{
		upstream: map[string]map[string]*refUpstreamSeries{},
		libs: map[string]*refLibrary{
			simLibLocal:   {id: simLibLocal, provider: database.ProviderLocal, series: map[string]*refSeries{}},
			simLibLocal2:  {id: simLibLocal2, provider: database.ProviderLocal, series: map[string]*refSeries{}},
			simLibGDCrypt: {id: simLibGDCrypt, provider: database.ProviderGDrive, cryptEnabled: true, series: map[string]*refSeries{}},
			simLibRMA:     {id: simLibRMA, provider: database.ProviderRemoteMA, series: map[string]*refSeries{}},
			simLibSuw:     {id: simLibSuw, provider: database.ProviderSuwayomi, series: map[string]*refSeries{}},
		},
		unionSeries: map[string]*refUnionSeries{},
		progress:    map[refUserBookKey]*refProgress{},
		acl: refReaderACL{
			allowedLibs:   map[string]bool{},
			mountableLibs: map[string]bool{},
		},
	}
	for _, lid := range simBaseLibs {
		m.upstream[lid] = map[string]*refUpstreamSeries{}
	}
	return m
}

func (m *refCatalogModel) isUnionMember(libID string) bool {
	return m.unionCreated && slices.Contains(m.unionMembers, libID)
}

func (m *refCatalogModel) visibleTopLevelLibIDs(isAdmin bool) map[string]bool {
	out := map[string]bool{}
	for _, lid := range simBaseLibs {
		lib := m.libs[lid]
		if !lib.created || !lib.enabled || m.isUnionMember(lid) {
			continue
		}
		if isAdmin || m.acl.allowsLibrary(lid) {
			out[lid] = true
		}
	}
	if m.unionCreated && m.unionEnabled {
		if isAdmin || m.acl.allowsLibrary(m.unionID) {
			out[m.unionID] = true
		}
	}
	return out
}

func (m *refCatalogModel) expectedVisibleSeriesIDs(isAdmin bool) map[string]bool {
	showNSFW := isAdmin || m.acl.effectiveShowNSFW()
	visLibs := m.visibleTopLevelLibIDs(isAdmin)
	out := map[string]bool{}
	for _, lid := range simBaseLibs {
		if !visLibs[lid] {
			continue
		}
		for _, s := range m.libs[lid].series {
			if s.isNSFW && !showNSFW {
				continue
			}
			out[s.dbID] = true
		}
	}
	if m.unionCreated && visLibs[m.unionID] {
		for _, us := range m.unionSeries {
			if us.isNSFW && !showNSFW {
				continue
			}
			out[us.dbID] = true
		}
	}
	return out
}

func (m *refCatalogModel) expectedVisibleBookIDs(isAdmin bool) map[string]bool {
	showNSFW := isAdmin || m.acl.effectiveShowNSFW()
	visLibs := m.visibleTopLevelLibIDs(isAdmin)
	out := map[string]bool{}
	for _, lid := range simBaseLibs {
		if !visLibs[lid] {
			continue
		}
		for _, s := range m.libs[lid].series {
			if s.isNSFW && !showNSFW {
				continue
			}
			for _, b := range s.books {
				out[b.dbID] = true
			}
		}
	}
	if m.unionCreated && visLibs[m.unionID] {
		for _, us := range m.unionSeries {
			if us.isNSFW && !showNSFW {
				continue
			}
			for _, ub := range us.books {
				out[ub.dbID] = true
			}
		}
	}
	return out
}

func (m *refCatalogModel) expectedMountableLibIDs(isAdmin bool) map[string]bool {
	out := map[string]bool{}
	for _, lid := range simBaseLibs {
		lib := m.libs[lid]
		if !lib.created || !lib.enabled || m.isUnionMember(lid) {
			continue
		}
		if database.IsRemoteMountProvider(lib.provider) {
			continue
		}
		if isAdmin || (m.acl.allowsLibrary(lid) && m.acl.canMountLibrary(lid)) {
			out[lid] = true
		}
	}
	if m.unionCreated && m.unionEnabled {
		if isAdmin || (m.acl.allowsLibrary(m.unionID) && m.acl.canMountLibrary(m.unionID)) {
			out[m.unionID] = true
		}
	}
	return out
}

func (m *refCatalogModel) progressOf(userID, bookID string) *refProgress {
	k := refUserBookKey{userID: userID, bookID: bookID}
	p, ok := m.progress[k]
	if !ok {
		p = &refProgress{}
		m.progress[k] = p
	}
	return p
}

func (m *refCatalogModel) unionBookSourcesFor(unionBookID string) []string {
	if !m.unionCreated {
		return nil
	}
	for _, us := range m.unionSeries {
		for _, ub := range us.books {
			if ub.dbID == unionBookID {
				return ub.sourceIDs
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Simulation runner over real WAL *database.Store + armed traps
// ---------------------------------------------------------------------------

type simObserverHub struct {
	mu      sync.RWMutex
	workers map[string]*unpacktrap.ZeroUnpackTrapGuard
	restore func()
}

func newSimObserverHub() *simObserverHub {
	h := &simObserverHub{
		workers: make(map[string]*unpacktrap.ZeroUnpackTrapGuard),
	}
	h.restore = localfs.SetOpenBookObserverForTest(func(rootPath, relativePath string) error {
		cleanRoot := filepath.Clean(rootPath)
		h.mu.RLock()
		var guard *unpacktrap.ZeroUnpackTrapGuard
		for base, g := range h.workers {
			if cleanRoot == base || strings.HasPrefix(cleanRoot, base+string(filepath.Separator)) {
				guard = g
				break
			}
		}
		h.mu.RUnlock()
		if guard != nil {
			if err := guard.RecordAccess(unpacktrap.SourceLocalDisk, "localfs.OpenBook", relativePath, ""); err != nil {
				return fmt.Errorf("%w: %w", os.ErrPermission, err)
			}
		}
		return nil
	})
	return h
}

func (h *simObserverHub) register(baseDir string, guard *unpacktrap.ZeroUnpackTrapGuard) {
	h.mu.Lock()
	h.workers[filepath.Clean(baseDir)] = guard
	h.mu.Unlock()
}

func (h *simObserverHub) unregister(baseDir string) {
	h.mu.Lock()
	delete(h.workers, filepath.Clean(baseDir))
	h.mu.Unlock()
}

func (h *simObserverHub) close() {
	if h.restore != nil {
		h.restore()
	}
}

type simWorker struct {
	baseDir     string
	unpackGuard *unpacktrap.ZeroUnpackTrapGuard
	remoteTrap  *remotemountmock.RemotePageFetchTrapGuard
	mockMA      *remotemountmock.MockUpstreamMangaAlpha
	mockSuw     *remotemountmock.MockSuwayomiServer
	gdEmptyMock *unpacktrap.GDriveMock
	gdCryptCfg  cryptwrap.Config
	hub         *simObserverHub
}

func newSimWorker(tb testing.TB, rootTmp string, hub *simObserverHub) (*simWorker, error) {
	wDir, err := os.MkdirTemp(rootTmp, "sim-w-*")
	if err != nil {
		return nil, err
	}
	guard := unpacktrap.New()
	rTrap := remotemountmock.NewRemotePageFetchTrapGuard()
	rTrap.Arm()
	if hub != nil {
		hub.register(wDir, guard)
	}

	cryptCfg, err := cryptwrap.ValidateAndNormalizeConfig(cryptwrap.Config{
		Enabled:                 true,
		Password:                "sim-crypt-password",
		Password2:               "sim-crypt-salt",
		FilenameEncryption:      cryptwrap.FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        cryptwrap.FilenameEncodingBase32,
		EncryptedSuffix:         ".bin",
	}, false)
	if err != nil {
		if hub != nil {
			hub.unregister(wDir)
		}
		_ = os.RemoveAll(wDir)
		return nil, fmt.Errorf("init sim crypt config: %w", err)
	}

	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(nil, rTrap)
	mockMA.SetAPIKey("sim-api-key")
	mockMA.AddLibrary(remotemountmock.MALibrary{
		ID:           "UP-LIB-1",
		Name:         "RemoteMASim",
		ProviderType: "local",
	})

	mockSuw := remotemountmock.NewMockSuwayomiServer(nil, rTrap)
	mockSuw.SetAuthMode("none", "", "")

	return &simWorker{
		baseDir:     wDir,
		unpackGuard: guard,
		remoteTrap:  rTrap,
		mockMA:      mockMA,
		mockSuw:     mockSuw,
		gdCryptCfg:  cryptCfg,
		hub:         hub,
	}, nil
}

func (w *simWorker) ensureGDEmptyMock(tb testing.TB) *unpacktrap.GDriveMock {
	if w.gdEmptyMock == nil {
		m := unpacktrap.NewGDriveMock(tb, w.unpackGuard, nil, false)
		m.SetRootEmpty(true)
		w.gdEmptyMock = m
	}
	return w.gdEmptyMock
}

func (w *simWorker) resetMocks() {
	w.unpackGuard.Reset()
	w.remoteTrap.ResetCounts()
	w.mockMA.SetEmptySnapshotFault("UP-LIB-1", false)
	w.mockSuw.SetEmptyCatalogFault(false)
	for _, spec := range simSeriesPool {
		w.mockMA.DeleteSeries("UP-LIB-1", spec.maID)
		w.mockSuw.SetMangaInLibrary(spec.suwID, false)
	}
}

func (w *simWorker) close() {
	if w.mockMA != nil {
		w.mockMA.Close()
	}
	if w.mockSuw != nil {
		w.mockSuw.Close()
	}
	if w.hub != nil {
		w.hub.unregister(w.baseDir)
	}
	_ = os.RemoveAll(w.baseDir)
}

type simEnv struct {
	tb            testing.TB
	ctx           context.Context
	worker        *simWorker
	seedDir       string
	localRoot     string
	localRoot2    string
	emptyRoot     string
	store         *database.Store
	ingestCoord   *ingest.Coordinator
	extMgr        *extmeta.Manager
	rmMgr         *remotemount.Manager
	unpackGuard   *unpacktrap.ZeroUnpackTrapGuard
	remoteTrap    *remotemountmock.RemotePageFetchTrapGuard
	discardLogger *slog.Logger

	gdAcctID  string
	rmaAcctID string
	suwAcctID string

	ref                        *refCatalogModel
	scanSeq                    int
	clockSeq                   int
	calibratedSinceCatalogBump bool
	wroteLocalFiles            bool
	lastStepCheckedLibs        bool
	lastStepCheckedIso         bool
	ftsCheckedSinceCatalogBump bool
	cachedReaderCtx            context.Context
	nsfwPersisted              map[string]bool
	rmaDirtyKeys               map[string]bool
	suwDirtyKeys               map[string]bool
	rmaURLSynced               bool
	suwURLSynced               bool

	// Prepared read/oracle/sync statements to avoid re-running modernc.org/sqlite's
	// SQL parser & trigger compiler on identical static SQL 40-80x per seed.
	stmtCatalogRev    *sql.Stmt
	stmtOracle1Stats  *sql.Stmt
	stmtOracle1Books  *sql.Stmt
	stmtOracle1Series *sql.Stmt
	stmtOracle4Prog   *sql.Stmt
	stmtFKCheck       *sql.Stmt
	stmtRefSeriesLib  *sql.Stmt
	stmtRefBooksLib   *sql.Stmt
	stmtUnionSeries   *sql.Stmt
	stmtUnionBooks    *sql.Stmt
	stmtFTSDirty      *sql.Stmt
	stmtFTSBooks      *sql.Stmt
}

func newSimEnv(tb testing.TB, worker *simWorker) (*simEnv, error) {
	ctx := context.Background()
	seedDir, err := os.MkdirTemp(worker.baseDir, "seed-*")
	if err != nil {
		return nil, err
	}
	localRoot := filepath.Join(seedDir, "local_comics")
	localRoot2 := filepath.Join(seedDir, "local_comics_2")
	emptyRoot := filepath.Join(seedDir, "empty_root")
	if err := os.MkdirAll(localRoot, 0o755); err != nil {
		_ = os.RemoveAll(seedDir)
		return nil, err
	}
	if err := os.MkdirAll(localRoot2, 0o755); err != nil {
		_ = os.RemoveAll(seedDir)
		return nil, err
	}

	dbPath := filepath.Join(seedDir, "sim.db")
	store, err := database.OpenTestStore(tb, dbPath)
	if err != nil {
		_ = os.RemoveAll(seedDir)
		return nil, err
	}
	// Disposable per-seed WAL temp DB: skip kernel fdatasync() stalls while preserving
	// real journal_mode=WAL, _txlock=immediate, foreign_keys=1, triggers, and FTS5.
	store.DB().SetMaxOpenConns(2)
	store.DB().SetMaxIdleConns(2)
	if os.Getenv("MA_TEST_SYNC_OFF") != "1" {
		if _, err := store.DB().ExecContext(ctx, `PRAGMA synchronous=OFF`); err != nil {
			_ = store.Close()
			_ = os.RemoveAll(seedDir)
			return nil, err
		}
	}
	// Seed admin, reader_sub, and the 3 mock upstream account FK fixtures (skipped when
	// already pre-baked into the shared template DB in sharded mode).
	gdAcctID := "gd_sim_acct"
	rmaAcctID := "rma_sim_acct"
	suwAcctID := "suw_sim_acct"
	if os.Getenv("MA_SIM_PREBUILT_FIXTURES") != "1" {
		if err := seedSimBaseFixtures(ctx, store); err != nil {
			_ = store.Close()
			_ = os.RemoveAll(seedDir)
			return nil, err
		}
	}

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	env := &simEnv{
		tb:            tb,
		ctx:           ctx,
		worker:        worker,
		seedDir:       seedDir,
		localRoot:     localRoot,
		localRoot2:    localRoot2,
		emptyRoot:     emptyRoot,
		store:         store,
		unpackGuard:   worker.unpackGuard,
		remoteTrap:    worker.remoteTrap,
		discardLogger: discardLogger,
		gdAcctID:      gdAcctID,
		rmaAcctID:     rmaAcctID,
		suwAcctID:     suwAcctID,
		ref:           newRefCatalogModel(),
		nsfwPersisted: map[string]bool{},
		rmaDirtyKeys:  map[string]bool{},
		suwDirtyKeys:  map[string]bool{},
	}
	if err := env.prepareStmts(); err != nil {
		env.close()
		return nil, err
	}
	return env, nil
}

func (e *simEnv) prepareStmts() error {
	var err error
	prep := func(dst **sql.Stmt, q string) bool {
		if err != nil {
			return false
		}
		*dst, err = e.store.DB().PrepareContext(e.ctx, q) //nolint:sqlclosecheck // closed in simEnv.close()
		return err == nil
	}
	prep(&e.stmtCatalogRev, `SELECT catalog FROM shelf_revision WHERE id=1`)
	prep(&e.stmtOracle1Stats, `
SELECT
	r.bulk_mode,
	g.zip_index_count, g.thumb_count, g.thumb_bytes, g.dl_bytes, g.dl_duration_ns, g.dl_samples,
	z.cnt, t.cnt, t.sz, d.bytes, d.dur, d.samples
FROM shelf_revision r
JOIN global_stats_rollup g ON g.id=1
JOIN (SELECT count(*) AS cnt FROM zip_indexes INDEXED BY idx_zip_indexes_summary) z
JOIN (SELECT count(*) AS cnt, coalesce(sum(max(0,size)),0) AS sz FROM series_thumbnails) t
JOIN (SELECT coalesce(sum(max(0,bytes)),0) AS bytes, coalesce(sum(max(0,duration_ns)),0) AS dur, coalesce(sum(max(0,samples)),0) AS samples FROM book_download_stats) d
WHERE r.id=1`)
	prep(&e.stmtOracle1Books, `SELECT series_id, library_id, count(*), coalesce(sum(size),0) FROM books GROUP BY series_id, library_id`)
	prep(&e.stmtOracle1Series, `SELECT id, library_id, books_count FROM series`)
	prep(&e.stmtOracle4Prog, `SELECT user_id, book_id, coalesce(page,0), completed FROM book_read_progress`)
	prep(&e.stmtFKCheck, `PRAGMA foreign_key_check`)
	prep(&e.stmtRefSeriesLib, `SELECT id, cid, name FROM series WHERE library_id=?`)
	prep(&e.stmtRefBooksLib, `SELECT id, series_id, file_id, size, raw_size, need_size_calibration FROM books WHERE library_id=?`)
	return err
}

func (e *simEnv) ensureUnionSyncStmts() error {
	if e.stmtUnionSeries != nil {
		return nil
	}
	var err error
	e.stmtUnionSeries, err = e.store.DB().PrepareContext(e.ctx, `
SELECT s.id, s.cid, COALESCE(sm.is_nsfw, 0)
FROM series s
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.library_id=?`)
	if err != nil {
		return err
	}
	e.stmtUnionBooks, err = e.store.DB().PrepareContext(e.ctx, `SELECT b.id, b.series_id, b.file_id, b.size FROM books b WHERE b.library_id=?`)
	return err
}

func (e *simEnv) ensureRemoteMgr(libID string) (*remotemount.Manager, error) {
	if libID == simLibRMA && !e.rmaURLSynced {
		if _, err := e.store.DB().ExecContext(e.ctx, `UPDATE remote_accounts SET base_url=? WHERE id=?`, e.worker.mockMA.URL(), e.rmaAcctID); err != nil {
			return nil, err
		}
		e.rmaURLSynced = true
	}
	if libID == simLibSuw && !e.suwURLSynced {
		if _, err := e.store.DB().ExecContext(e.ctx, `UPDATE remote_accounts SET base_url=? WHERE id=?`, e.worker.mockSuw.URL(), e.suwAcctID); err != nil {
			return nil, err
		}
		e.suwURLSynced = true
	}
	if e.rmMgr == nil {
		e.rmMgr = remotemount.New(e.store, nil, e.discardLogger, remotemount.WithAllowLoopbackForTest(true))
	}
	return e.rmMgr, nil
}

func (e *simEnv) close() {
	for _, st := range []*sql.Stmt{
		e.stmtCatalogRev, e.stmtOracle1Stats, e.stmtOracle1Books, e.stmtOracle1Series,
		e.stmtOracle4Prog, e.stmtFKCheck, e.stmtRefSeriesLib, e.stmtRefBooksLib,
		e.stmtUnionSeries, e.stmtUnionBooks, e.stmtFTSDirty, e.stmtFTSBooks,
	} {
		if st != nil {
			_ = st.Close()
		}
	}
	if e.rmMgr != nil {
		_ = e.rmMgr.Close()
	}
	if e.ingestCoord != nil {
		e.ingestCoord.Close()
	}
	if e.extMgr != nil {
		e.extMgr.Close()
	}
	if e.store != nil {
		_ = e.store.Close()
	}
	// Restore file permissions in local roots before removal (POSIX chmod 0o000 trap files).
	if e.wroteLocalFiles {
		for _, root := range []string{e.localRoot, e.localRoot2} {
			_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					_ = os.Chmod(p, 0o644)
				}
				return nil
			})
		}
	}
	_ = os.RemoveAll(e.seedDir)
}

func (e *simEnv) adminCtx() context.Context {
	return database.WithUserScope(e.ctx, database.UserScope{
		UserID:       database.PrimaryAdminUserID,
		Username:     "admin",
		IsAdmin:      true,
		AllLibraries: true,
		AllowNSFW:    true,
		ShowNSFW:     true,
	})
}

func (e *simEnv) readerCtx() (context.Context, error) {
	if e.cachedReaderCtx != nil {
		return e.cachedReaderCtx, nil
	}
	u, err := e.store.UserByID(e.ctx, simReaderID)
	if err != nil {
		return nil, err
	}
	e.cachedReaderCtx = database.WithUserScope(e.ctx, u.Scope())
	return e.cachedReaderCtx, nil
}

func (e *simEnv) invalidateReaderCtx() {
	e.cachedReaderCtx = nil
}

func (e *simEnv) catalogRev() (int64, error) {
	var rev int64
	err := e.stmtCatalogRev.QueryRowContext(e.ctx).Scan(&rev)
	return rev, err
}

func (e *simEnv) nextModTime() time.Time {
	e.clockSeq++
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(e.clockSeq) * time.Minute)
}

func (e *simEnv) ensureIngestCoord() *ingest.Coordinator {
	if e.ingestCoord == nil {
		e.ingestCoord = ingest.NewWithOptions(e.store, nil, nil, nil, e.discardLogger, ingest.Options{
			DelayUnit: time.Millisecond,
		})
	}
	return e.ingestCoord
}

func (e *simEnv) ensureExtMgr() (*extmeta.Manager, error) {
	if e.extMgr == nil {
		mgr, err := extmeta.NewManager(e.store, nil, nil, e.seedDir, e.discardLogger, extmeta.ManagerOptions{})
		if err != nil {
			return nil, err
		}
		e.extMgr = mgr
	}
	return e.extMgr, nil
}

func (e *simEnv) localRootFor(libID string) string {
	if libID == simLibLocal2 {
		return e.localRoot2
	}
	return e.localRoot
}

func (e *simEnv) writeLocalTrapFileFor(libID, relFile string) {
	abs := filepath.Join(e.localRootFor(libID), filepath.FromSlash(relFile))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return
	}
	_ = os.Chmod(abs, 0o644)
	_ = os.WriteFile(abs, []byte("PK\x03\x04sim-trapped-archive-bytes"), 0o644)
	if os.Geteuid() != 0 {
		_ = os.Chmod(abs, 0o000)
	}
	e.wroteLocalFiles = true
}

func (e *simEnv) removeLocalTrapFileFor(libID, relFile string) {
	abs := filepath.Join(e.localRootFor(libID), filepath.FromSlash(relFile))
	_ = os.Chmod(abs, 0o644)
	_ = os.Remove(abs)
}

func (e *simEnv) writeLocalTrapFile(relFile string) {
	e.writeLocalTrapFileFor(simLibLocal, relFile)
}

func (e *simEnv) removeLocalTrapFile(relFile string) {
	e.removeLocalTrapFileFor(simLibLocal, relFile)
}

// ---------------------------------------------------------------------------
// 7 Step-by-Step Rigid Oracles
// ---------------------------------------------------------------------------

func (e *simEnv) verifyStepOracles(stepIdx int, act simAction, revBefore int64, expectSilence bool) error {
	// Oracle 5: shelf_revision.catalog monotonic silence on read-only/progress/calibration/ACL/FTS/rejected paths.
	revAfter, err := e.catalogRev()
	if err != nil {
		return fmt.Errorf("oracle5 read catalog rev: %w", err)
	}
	if revAfter < revBefore {
		return fmt.Errorf("oracle5 step %d (%s): shelf_revision.catalog decreased %d -> %d", stepIdx, act.Kind, revBefore, revAfter)
	}
	if revAfter > revBefore {
		e.calibratedSinceCatalogBump = false
		e.ftsCheckedSinceCatalogBump = false
	}
	if expectSilence && revAfter != revBefore {
		return fmt.Errorf("oracle5 step %d (%s): silent path bumped shelf_revision.catalog %d -> %d", stepIdx, act.Kind, revBefore, revAfter)
	}

	// Oracle 3: zero-unpack & zero-remote-page-fetch traps must stay strictly 0!
	if e.unpackGuard.Hits() != 0 || len(e.unpackGuard.Violations()) != 0 {
		return fmt.Errorf("oracle3 step %d (%s): ZeroUnpackTrapGuard triggered hits=%d violations=%v",
			stepIdx, act.Kind, e.unpackGuard.Hits(), e.unpackGuard.Violations())
	}
	if e.remoteTrap.PageFetchHits() != 0 || e.remoteTrap.ManifestHits() != 0 ||
		e.remoteTrap.FetchChapterPagesHits() != 0 || e.remoteTrap.SuwayomiPageImageHits() != 0 ||
		len(e.remoteTrap.Violations()) != 0 {
		return fmt.Errorf("oracle3 step %d (%s): RemotePageFetchTrapGuard violated: %v",
			stepIdx, act.Kind, e.remoteTrap.Violations())
	}

	// ActMutateSourceTree only mutates in-memory upstream & local stub files (zero SQLite calls);
	// Oracle 3 (traps) + Oracle 5 (catalogRev) + Oracle 7 (FK check) already prove zero DB drift.
	e.lastStepCheckedLibs = false
	e.lastStepCheckedIso = false
	if act.Kind != ActMutateSourceTree {
		// Oracle 1: global_stats_rollup + series.books_count + bulk_mode==0 exact zero drift!
		checkLibsAPI := revAfter != revBefore || act.Kind == ActCalibrateColdBookSize
		if err := e.verifyOracle1Rollups(checkLibsAPI); err != nil {
			return fmt.Errorf("oracle1 step %d (%s): %w", stepIdx, act.Kind, err)
		}
		e.lastStepCheckedLibs = checkLibsAPI || act.Kind == ActQueryCatalogAndMountSnapshot

		// Oracle 2: multi-tenant ACL/NSFW/can_mount & 1-Hop physical isolation!
		// (ActQueryCatalogAndMountSnapshot already verified SeriesPage+BooksPage+Libraries for reader_sub.)
		checkIsolation := revAfter != revBefore || act.Kind == ActMutateUserACL || act.Kind == ActCreateOrToggleLibrary || act.Kind == ActMutateUnionLayers
		if checkIsolation {
			if err := e.verifyOracle2Isolation(); err != nil {
				return fmt.Errorf("oracle2 step %d (%s): %w", stepIdx, act.Kind, err)
			}
			e.lastStepCheckedIso = true
		} else if act.Kind == ActQueryCatalogAndMountSnapshot {
			e.lastStepCheckedIso = true
		}

		// Oracle 4: UD-03 progress conservation & zero cross-series size==0 mismatches!
		if err := e.verifyOracle4ProgressAndUD03(); err != nil {
			return fmt.Errorf("oracle4 step %d (%s): %w", stepIdx, act.Kind, err)
		}
	}

	// Oracle 7 (per-step): PRAGMA foreign_key_check == 0 rows!
	fkRows, err := e.stmtFKCheck.QueryContext(e.ctx)
	if err != nil {
		return fmt.Errorf("oracle7 step %d foreign_key_check: %w", stepIdx, err)
	}
	defer func() { _ = fkRows.Close() }()
	if fkRows.Next() {
		return fmt.Errorf("oracle7 step %d (%s): PRAGMA foreign_key_check reported violation(s)", stepIdx, act.Kind)
	}
	return fkRows.Err()
}

func (e *simEnv) verifyOracle1Rollups(checkLibsAPI bool) error {
	var (
		bulkMode                                                   int
		rZip, rThumbCnt, rThumbBytes, rDLBytes, rDLDur, rDLSamples int64
		aZip, aThumbCnt, aThumbBytes, aDLBytes, aDLDur, aDLSamples int64
	)
	if err := e.stmtOracle1Stats.QueryRowContext(e.ctx).Scan(
		&bulkMode,
		&rZip, &rThumbCnt, &rThumbBytes, &rDLBytes, &rDLDur, &rDLSamples,
		&aZip, &aThumbCnt, &aThumbBytes, &aDLBytes, &aDLDur, &aDLSamples,
	); err != nil {
		return err
	}
	if bulkMode != 0 {
		return fmt.Errorf("shelf_revision.bulk_mode stuck at %d", bulkMode)
	}
	if rZip != aZip || rThumbCnt != aThumbCnt || rThumbBytes != aThumbBytes ||
		rDLBytes != aDLBytes || rDLDur != aDLDur || rDLSamples != aDLSamples {
		return fmt.Errorf("global_stats_rollup drift: rollup=(%d,%d,%d,%d,%d,%d) actual=(%d,%d,%d,%d,%d,%d)",
			rZip, rThumbCnt, rThumbBytes, rDLBytes, rDLDur, rDLSamples,
			aZip, aThumbCnt, aThumbBytes, aDLBytes, aDLDur, aDLSamples)
	}

	// Verify series.books_count AND Store.Libraries rollup counts in 2 flat scans (zero correlated subquery).
	bookCntBySeries := map[string]int64{}
	type bookAgg struct {
		cnt, bytes int64
	}
	bookAggByLib := map[string]bookAgg{}
	if err := func() error {
		bRows, err := e.stmtOracle1Books.QueryContext(e.ctx)
		if err != nil {
			return err
		}
		defer func() { _ = bRows.Close() }()
		for bRows.Next() {
			var sid, lid string
			var cnt, sz int64
			if err := bRows.Scan(&sid, &lid, &cnt, &sz); err != nil {
				return err
			}
			bookCntBySeries[sid] += cnt
			agg := bookAggByLib[lid]
			agg.cnt += cnt
			agg.bytes += sz
			bookAggByLib[lid] = agg
		}
		return bRows.Err()
	}(); err != nil {
		return err
	}

	seriesCntByLib := map[string]int64{}
	if err := func() error {
		sRows, err := e.stmtOracle1Series.QueryContext(e.ctx)
		if err != nil {
			return err
		}
		defer func() { _ = sRows.Close() }()
		for sRows.Next() {
			var sid, lid string
			var recorded int64
			if err := sRows.Scan(&sid, &lid, &recorded); err != nil {
				return err
			}
			seriesCntByLib[lid]++
			if actual := bookCntBySeries[sid]; recorded != actual {
				return fmt.Errorf("series %s (lib=%s) books_count=%d != actual %d", sid, lid, recorded, actual)
			}
		}
		return sRows.Err()
	}(); err != nil {
		return err
	}

	if !checkLibsAPI {
		return nil
	}
	libs, err := e.store.Libraries(e.adminCtx(), false)
	if err != nil {
		return err
	}
	for _, l := range libs {
		sCnt := seriesCntByLib[l.ID]
		bAgg := bookAggByLib[l.ID]
		if l.SeriesCount != sCnt || l.BookCount != bAgg.cnt || (!e.calibratedSinceCatalogBump && l.ComicBytes != bAgg.bytes) {
			return fmt.Errorf("library %s rollup (%d,%d,%d) != live (%d,%d,%d) (calibratedSinceBump=%v)",
				l.ID, l.SeriesCount, l.BookCount, l.ComicBytes, sCnt, bAgg.cnt, bAgg.bytes, e.calibratedSinceCatalogBump)
		}
	}
	return nil
}

func (e *simEnv) verifyOracle2Isolation() error {
	rCtx, err := e.readerCtx()
	if err != nil {
		return err
	}
	series, _, err := e.store.SeriesPage(rCtx, database.SeriesQuery{Unpaged: true})
	if err != nil {
		return err
	}
	wantS := e.ref.expectedVisibleSeriesIDs(false)
	if len(series) != len(wantS) {
		return fmt.Errorf("reader_sub visible series=%d, model wants %d", len(series), len(wantS))
	}
	for _, s := range series {
		if !wantS[s.ID] {
			return fmt.Errorf("reader_sub leaked series %s (lib=%s)", s.ID, s.LibraryID)
		}
	}

	physLibs, err := e.store.ListPhysicalLibraries(e.adminCtx(), nil)
	if err != nil {
		return err
	}
	for _, pl := range physLibs {
		if !database.IsPhysicalArchiveProvider(pl.ProviderType) {
			return fmt.Errorf("ListPhysicalLibraries leaked non-physical library %+v", pl)
		}
	}
	return nil
}

func (e *simEnv) verifyOracle4ProgressAndUD03() error {
	if e.ref.crossSeriesZeroSizeMismatches != 0 {
		return fmt.Errorf("detected %d cross-series size==0 mismatches", e.ref.crossSeriesZeroSizeMismatches)
	}
	// Load all book_read_progress rows in a single SQL query and check exact equivalence
	// for every live visible book across admin & reader_sub.
	type dbProg struct {
		page      int
		completed bool
	}
	liveDB := make(map[refUserBookKey]dbProg)
	if err := func() error {
		rows, err := e.stmtOracle4Prog.QueryContext(e.ctx)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var uid, bid string
			var p int
			var done bool
			if err := rows.Scan(&uid, &bid, &p, &done); err != nil {
				return err
			}
			liveDB[refUserBookKey{userID: uid, bookID: bid}] = dbProg{page: p, completed: done}
		}
		return rows.Err()
	}(); err != nil {
		return err
	}

	liveBooks := e.ref.expectedVisibleBookIDs(true)
	for _, uid := range []string{database.PrimaryAdminUserID, simReaderID} {
		for bid := range liveBooks {
			k := refUserBookKey{userID: uid, bookID: bid}
			want := e.ref.progress[k]
			got, found := liveDB[k]
			wantExists := want != nil && want.exists
			if found != wantExists {
				return fmt.Errorf("progress existence mismatch user=%s book=%s: db=%v model=%v", uid, bid, found, wantExists)
			}
			if wantExists && (got.page != want.page || got.completed != want.completed) {
				return fmt.Errorf("progress value mismatch user=%s book=%s: db=(p=%d,done=%v) model=(p=%d,done=%v)",
					uid, bid, got.page, got.completed, want.page, want.completed)
			}
		}
	}
	return nil
}

func (e *simEnv) verifyOracle6FTSEquivalence(selector int) error {
	if e.stmtFTSDirty == nil {
		var err error
		if e.stmtFTSDirty, err = e.store.DB().PrepareContext(e.ctx, `SELECT count(*) FROM search_fts_dirty`); err != nil {
			return err
		}
		if e.stmtFTSBooks, err = e.store.DB().PrepareContext(e.ctx, `
SELECT b.id FROM books_search_fts f JOIN books b ON b.rowid=f.rowid
WHERE f.books_search_fts MATCH ?`); err != nil {
			return err
		}
	}
	var dirty int
	if err := e.stmtFTSDirty.QueryRowContext(e.ctx).Scan(&dirty); err != nil {
		return err
	}
	if dirty != 0 {
		return fmt.Errorf("search_fts_dirty still has %d rows after DrainSearchFTSDirty", dirty)
	}

	seriesTerms := []string{"星尘", "黎明", "Alpha", "Beta", "Night"}
	term := seriesTerms[selector%len(seriesTerms)]
	termKey := cjk.SearchKey(term)

	adminVisibleSeries := e.ref.expectedVisibleSeriesIDs(true)
	wantSeries := map[string]bool{}
	checkSeries := func(dbID, name string) {
		if !adminVisibleSeries[dbID] {
			return
		}
		if strings.Contains(cjk.SearchKey(name), termKey) {
			wantSeries[dbID] = true
		}
	}
	for _, lid := range simBaseLibs {
		for _, s := range e.ref.libs[lid].series {
			checkSeries(s.dbID, s.name)
		}
	}
	if e.ref.unionCreated {
		for _, us := range e.ref.unionSeries {
			checkSeries(us.dbID, us.name)
		}
	}

	gotSeries, _, err := e.store.SeriesPage(e.adminCtx(), database.SeriesQuery{Search: term, Unpaged: true})
	if err != nil {
		return fmt.Errorf("SeriesPage FTS(%q): %w", term, err)
	}
	if len(gotSeries) != len(wantSeries) {
		return fmt.Errorf("SeriesPage FTS(%q) got %d hits, model wants %d", term, len(gotSeries), len(wantSeries))
	}
	for _, s := range gotSeries {
		if !wantSeries[s.ID] {
			return fmt.Errorf("SeriesPage FTS(%q) returned unexpected series %s (%q)", term, s.ID, s.Name)
		}
	}

	// Verify books_search_fts direct equivalence for "Ch" / "Vol".
	bookTerms := []string{"Vol", "Ch"}
	bTerm := bookTerms[selector%len(bookTerms)]
	bKey := cjk.SearchKey(bTerm)
	wantBooks := map[string]bool{}
	checkBook := func(dbID, name string) {
		if strings.Contains(cjk.SearchKey(name), bKey) {
			wantBooks[dbID] = true
		}
	}
	for _, lid := range simBaseLibs {
		for _, s := range e.ref.libs[lid].series {
			for _, b := range s.books {
				checkBook(b.dbID, b.name)
			}
		}
	}
	if e.ref.unionCreated {
		for _, us := range e.ref.unionSeries {
			for _, ub := range us.books {
				checkBook(ub.dbID, ub.name)
			}
		}
	}
	rows, err := e.stmtFTSBooks.QueryContext(e.ctx, "name_fts : "+cjk.FTSQueryPhrase(bTerm))
	if err != nil {
		return fmt.Errorf("books_search_fts(%q): %w", bTerm, err)
	}
	defer func() { _ = rows.Close() }()
	gotBooks := map[string]bool{}
	for rows.Next() {
		var bid string
		if err := rows.Scan(&bid); err != nil {
			return err
		}
		gotBooks[bid] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(gotBooks) != len(wantBooks) {
		return fmt.Errorf("books_search_fts(%q) got %d hits, model wants %d", bTerm, len(gotBooks), len(wantBooks))
	}
	for bid := range gotBooks {
		if !wantBooks[bid] {
			return fmt.Errorf("books_search_fts(%q) returned unexpected book %s", bTerm, bid)
		}
	}
	return nil
}

func runSimTrace(tb testing.TB, worker *simWorker, actions []simAction) error {
	worker.resetMocks()

	env, err := newSimEnv(tb, worker)
	if err != nil {
		return fmt.Errorf("init simEnv: %w", err)
	}
	defer env.close()

	for stepIdx, act := range actions {
		revBefore, err := env.catalogRev()
		if err != nil {
			return fmt.Errorf("step %d read revBefore: %w", stepIdx, err)
		}
		expectSilence, err := env.executeAction(act)
		if err != nil {
			return fmt.Errorf("step %d (%s): %w", stepIdx, act, err)
		}
		if err := env.verifyStepOracles(stepIdx, act, revBefore, expectSilence); err != nil {
			return err
		}
	}

	// End-of-seed final Oracle 1 + Oracle 2 + Oracle 6 (final FTS drain) + Oracle 7 (PRAGMA quick_check).
	if !env.lastStepCheckedLibs {
		if err := env.verifyOracle1Rollups(true); err != nil {
			return fmt.Errorf("final oracle1: %w", err)
		}
	}
	if !env.lastStepCheckedIso {
		if err := env.verifyOracle2Isolation(); err != nil {
			return fmt.Errorf("final oracle2: %w", err)
		}
	}
	if !env.ftsCheckedSinceCatalogBump {
		if err := env.store.DrainSearchFTSDirty(env.ctx); err != nil {
			return fmt.Errorf("final DrainSearchFTSDirty: %w", err)
		}
		if err := env.verifyOracle6FTSEquivalence(0); err != nil {
			return fmt.Errorf("final oracle6: %w", err)
		}
	}
	var qc string
	if err := env.store.DB().QueryRowContext(env.ctx, `PRAGMA quick_check`).Scan(&qc); err != nil {
		return fmt.Errorf("final PRAGMA quick_check: %w", err)
	}
	if qc != "ok" {
		return fmt.Errorf("final PRAGMA quick_check = %q, want ok", qc)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Zeller's ddmin binary delta-debugging shrinker
// ---------------------------------------------------------------------------

func ddminShrink[T any](seq []T, fails func([]T) bool) []T {
	cur := slices.Clone(seq)
	if len(cur) <= 1 || !fails(cur) {
		return cur
	}
	n := 2
	for len(cur) >= 2 {
		chunkSize := (len(cur) + n - 1) / n
		reduced := false
		// 1. Try single chunks (aggressive halving).
		for start := 0; start < len(cur); start += chunkSize {
			end := min(start+chunkSize, len(cur))
			if end-start == len(cur) {
				continue
			}
			subset := slices.Clone(cur[start:end])
			if fails(subset) {
				cur = subset
				n = 2
				reduced = true
				break
			}
		}
		if reduced {
			continue
		}
		// 2. Try complements (removing one chunk at a time).
		for start := 0; start < len(cur); start += chunkSize {
			end := min(start+chunkSize, len(cur))
			if start == 0 && end == len(cur) {
				continue
			}
			comp := make([]T, 0, len(cur)-(end-start))
			comp = append(comp, cur[:start]...)
			comp = append(comp, cur[end:]...)
			if fails(comp) {
				cur = comp
				n = max(2, n-1)
				reduced = true
				break
			}
		}
		if reduced {
			continue
		}
		if n >= len(cur) {
			break
		}
		n = min(len(cur), n*2)
	}
	return cur
}

func envIntOrDefault(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

func TestStatefulCatalogSimulation_DDMinShrinkSelfTest(t *testing.T) {
	t.Parallel()
	trace := make([]int, 40)
	for i := range trace {
		trace[i] = i
	}
	// Failure occurs iff both 7 and 29 appear in order.
	fails := func(sub []int) bool {
		seen7 := false
		for _, v := range sub {
			if v == 7 {
				seen7 = true
			} else if v == 29 && seen7 {
				return true
			}
		}
		return false
	}
	shrunk := ddminShrink(trace, fails)
	if !slices.Equal(shrunk, []int{7, 29}) {
		t.Fatalf("ddminShrink(40) = %v, want [7 29]", shrunk)
	}
}

func TestStatefulCatalogSimulation(t *testing.T) {
	started := time.Now()
	numSeeds := envIntOrDefault("MA_SIM_SEEDS", 200)
	stepsPerSeed := envIntOrDefault("MA_SIM_STEPS", 40)

	// Child worker mode: pull seed numbers dynamically from stdin and run each seed sequentially
	// in its own OS process (eliminates both modernc.org/libc global allocator mutex contention
	// AND static modulo straggler skew).
	if os.Getenv("MA_SIM_CHILD_WORKER") == "1" {
		runSimChildWorkerLoop(t, stepsPerSeed)
		return
	}

	// Optional single-seed targeted replay via MA_SIM_SEED (always runs in-process).
	if rawSingle := strings.TrimSpace(os.Getenv("MA_SIM_SEED")); rawSingle != "" {
		parsed, err := strconv.ParseUint(rawSingle, 10, 64)
		if err != nil {
			t.Fatalf("invalid MA_SIM_SEED=%q: %v", rawSingle, err)
		}
		runSimSeedsInProcess(t, []uint64{parsed}, stepsPerSeed, 1, started)
		return
	}

	// Multi-process dynamic worker pool bypasses modernc.org/libc's process-global Xmalloc/Xfree
	// mutex so 200 seeds x 40 steps scales linearly across cores (< 4s on multi-core hosts)
	// and 50,000 seeds finishes within CI/soak budgets without weakening any oracle.
	defaultShards := min(max(1, runtime.GOMAXPROCS(0)), 12)
	if numSeeds < 16 {
		defaultShards = 1
	}
	shards := envIntOrDefault("MA_SIM_SHARDS", defaultShards)
	shards = min(shards, numSeeds)
	if shards > 1 {
		if exe, err := os.Executable(); err == nil && exe != "" {
			runSimShardedPool(t, exe, numSeeds, stepsPerSeed, shards, started)
			return
		}
	}

	seeds := make([]uint64, numSeeds)
	for i := range numSeeds {
		seeds[i] = uint64(i + 1)
	}
	runSimSeedsInProcess(t, seeds, stepsPerSeed, 1, started)
}

func runSimChildWorkerLoop(t *testing.T, stepsPerSeed int) {
	t.Helper()
	rootTmp := simRootTempDir(t)
	obsHub := newSimObserverHub()
	defer obsHub.close()
	w, err := newSimWorker(t, rootTmp, obsHub)
	if err != nil {
		t.Fatalf("init sim worker: %v", err)
	}
	defer w.close()

	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		seed, err := strconv.ParseUint(line, 10, 64)
		if err != nil {
			t.Fatalf("invalid seed line %q: %v", line, err)
		}
		actions := generateSimActions(seed, stepsPerSeed)
		if err := runSimTrace(t, w, actions); err != nil {
			var lastErr error
			minimal := ddminShrink(actions, func(sub []simAction) bool {
				subErr := runSimTrace(t, w, sub)
				if subErr != nil {
					lastErr = subErr
					return true
				}
				return false
			})
			var sb strings.Builder
			fmt.Fprintf(&sb, "stateful catalog simulation FAILED on seed=%d (shrunk %d -> %d actions; replay: MA_SIM_SEED=%d MA_SIM_STEPS=%d)\ninitial error: %v\nminimal error: %v\nminimal reproducer:\n",
				seed, len(actions), len(minimal), seed, stepsPerSeed, err, lastErr)
			for i, a := range minimal {
				fmt.Fprintf(&sb, "  [%02d] %s\n", i, a)
			}
			t.Fatal(sb.String())
		}
		_, _ = fmt.Fprintf(os.Stdout, "MA_SIM_OK %d\n", seed)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("worker stdin scan: %v", err)
	}
}

func seedSimBaseFixtures(ctx context.Context, store *database.Store) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO users(id,username,password_hash,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at)
VALUES('admin','admin','sim-hash','admin',1,1,1,1,?,?),
      (?, ?, 'sim-hash', 'user', 1, 0, 0, 0, ?, ?)`,
			now, now, simReaderID, simReaderID, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO gdrive_accounts(id,name,auth_mode,token_json,rate_per_second,created_at,updated_at)
VALUES('gd_sim_acct','SimGDrive',?,?,1000,?,?)`,
			database.GDriveAuthModeTokenJSON, `{"access_token":"mock-gd-access-token","token_type":"Bearer","refresh_token":"mock-ref","expiry":"2099-01-01T00:00:00Z"}`, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO remote_accounts(id,name,kind,base_url,auth_mode,secret,rate_per_second,created_at,updated_at)
VALUES('rma_sim_acct','SimRemoteMA',?,'http://127.0.0.1:1',?,'sim-api-key',1000,?,?),
      ('suw_sim_acct','SimSuwayomi',?,'http://127.0.0.1:1',?,'',1000,?,?)`,
			database.RemoteAccountKindMangaAlpha, database.RemoteAuthModeAPIKey, now, now,
			database.RemoteAccountKindSuwayomi, database.RemoteAuthModeNone, now, now); err != nil {
			return err
		}
		return nil
	})
}

func runSimShardedPool(t *testing.T, exe string, numSeeds, stepsPerSeed, shards int, started time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	seedCh := make(chan uint64, numSeeds)
	for i := range numSeeds {
		seedCh <- uint64(i + 1)
	}
	close(seedCh)

	// Materialize one cleanly migrated + base-fixture-seeded template DB in parent directly
	// via Open() so child worker processes skip redundant Open() migrations AND setup txns.
	tmplDir := simRootTempDir(t)
	tmplPath := filepath.Join(tmplDir, "shared-template.db")
	tmplStore, err := database.Open(tmplPath)
	if err != nil {
		t.Fatalf("prepare shared template DB: %v", err)
	}
	if err := seedSimBaseFixtures(ctx, tmplStore); err != nil {
		_ = tmplStore.Close()
		t.Fatalf("seed shared template DB: %v", err)
	}
	_, _ = tmplStore.DB().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	_ = tmplStore.Close()

	baseEnv := make([]string, 0, len(os.Environ())+9)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "MA_SIM_CHILD_WORKER=") || strings.HasPrefix(kv, "GOMAXPROCS=") ||
			strings.HasPrefix(kv, "MA_TEST_TEMPLATE_DB=") || strings.HasPrefix(kv, "MA_TEST_SYNC_OFF=") ||
			strings.HasPrefix(kv, "MA_TEST_MANUAL_FTS=") || strings.HasPrefix(kv, "MA_SIM_PREBUILT_FIXTURES=") ||
			strings.HasPrefix(kv, "MA_SIM_WORK_ROOT=") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	baseEnv = append(baseEnv,
		"MA_SIM_CHILD_WORKER=1",
		"MA_SIM_PREBUILT_FIXTURES=1",
		"MA_TEST_SYNC_OFF=1",
		"MA_TEST_MANUAL_FTS=1",
		fmt.Sprintf("MA_SIM_STEPS=%d", stepsPerSeed),
		"MA_TEST_TEMPLATE_DB="+tmplPath,
		"MA_SIM_WORK_ROOT="+tmplDir,
		"GOMAXPROCS=1",
	)

	var (
		failMu    sync.Mutex
		firstFail string
		completed atomic.Int64
		wg        sync.WaitGroup
	)
	recordFail := func(msg string) {
		failMu.Lock()
		if firstFail == "" {
			firstFail = msg
			cancel()
		}
		failMu.Unlock()
	}

	for i := range shards {
		wg.Add(1)
		go func(workerIdx int) {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestStatefulCatalogSimulation$", "-test.count=1")
			cmd.Env = baseEnv
			var stderrBuf bytes.Buffer
			cmd.Stderr = &stderrBuf
			stdin, err := cmd.StdinPipe()
			if err != nil {
				recordFail(fmt.Sprintf("worker %d stdin pipe: %v", workerIdx, err))
				return
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				recordFail(fmt.Sprintf("worker %d stdout pipe: %v", workerIdx, err))
				return
			}
			if err := cmd.Start(); err != nil {
				recordFail(fmt.Sprintf("worker %d start: %v", workerIdx, err))
				return
			}

			outScanner := bufio.NewScanner(stdout)
			outScanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			var extraOut strings.Builder
			workerFailed := false
			for seed := range seedCh {
				if ctx.Err() != nil {
					break
				}
				if _, wErr := fmt.Fprintf(stdin, "%d\n", seed); wErr != nil {
					workerFailed = true
					break
				}
				wantAck := fmt.Sprintf("MA_SIM_OK %d", seed)
				acked := false
				for outScanner.Scan() {
					line := outScanner.Text()
					if line == wantAck {
						acked = true
						break
					}
					extraOut.WriteString(line)
					extraOut.WriteByte('\n')
				}
				if !acked {
					workerFailed = true
					break
				}
				completed.Add(1)
			}
			_ = stdin.Close()
			for outScanner.Scan() {
				extraOut.WriteString(outScanner.Text())
				extraOut.WriteByte('\n')
			}
			waitErr := cmd.Wait()
			if (workerFailed || waitErr != nil) && ctx.Err() == nil {
				recordFail(fmt.Sprintf("worker %d/%d failed (%v):\n%s%s",
					workerIdx, shards, waitErr, extraOut.String(), stderrBuf.String()))
			}
		}(i)
	}
	wg.Wait()

	if firstFail != "" {
		t.Fatal(firstFail)
	}
	if int(completed.Load()) != numSeeds {
		t.Fatalf("completed %d/%d seeds", completed.Load(), numSeeds)
	}

	elapsed := time.Since(started)
	t.Logf("[StatefulCatalogSim] PASS: seeds=%d steps=%d shards=%d elapsed=%s (%.2fms/seed)",
		numSeeds, stepsPerSeed, shards, elapsed.Round(time.Millisecond),
		float64(elapsed)/float64(time.Millisecond)/float64(max(1, numSeeds)))
}

func simRootTempDir(t *testing.T) string {
	t.Helper()
	// Child shard workers place their temp roots under parent's tmplDir so even a
	// parent CommandContext SIGKILL leaves zero /dev/shm residue after parent t.Cleanup.
	if parentRoot := strings.TrimSpace(os.Getenv("MA_SIM_WORK_ROOT")); parentRoot != "" {
		if dir, err := os.MkdirTemp(parentRoot, "worker-*"); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}
	}
	if st, err := os.Stat("/dev/shm"); err == nil && st.IsDir() {
		if dir, err := os.MkdirTemp("/dev/shm", "fk115-sim-*"); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}
	}
	return t.TempDir()
}

func runSimSeedsInProcess(t *testing.T, seeds []uint64, stepsPerSeed, workerCount int, started time.Time) {
	t.Helper()
	rootTmp := simRootTempDir(t)
	workerCount = min(len(seeds), max(1, workerCount))
	obsHub := newSimObserverHub()
	defer obsHub.close()

	type failureReport struct {
		seed    uint64
		actions []simAction
		err     error
	}

	seedCh := make(chan uint64, len(seeds))
	for _, s := range seeds {
		seedCh <- s
	}
	close(seedCh)

	var stop atomic.Bool
	var completed atomic.Int64
	var failMu sync.Mutex
	var firstFail *failureReport

	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := newSimWorker(t, rootTmp, obsHub)
			if err != nil {
				failMu.Lock()
				if firstFail == nil {
					firstFail = &failureReport{err: err}
					stop.Store(true)
				}
				failMu.Unlock()
				return
			}
			defer w.close()

			for seed := range seedCh {
				if stop.Load() {
					return
				}
				actions := generateSimActions(seed, stepsPerSeed)
				if err := runSimTrace(t, w, actions); err != nil {
					failMu.Lock()
					if firstFail == nil {
						firstFail = &failureReport{seed: seed, actions: actions, err: err}
						stop.Store(true)
					}
					failMu.Unlock()
					return
				}
				completed.Add(1)
			}
		}()
	}
	wg.Wait()

	if firstFail != nil {
		if len(firstFail.actions) > 0 {
			shrinkWorker, wErr := newSimWorker(t, rootTmp, obsHub)
			if wErr == nil {
				defer shrinkWorker.close()
				var lastErr error
				minimal := ddminShrink(firstFail.actions, func(sub []simAction) bool {
					err := runSimTrace(t, shrinkWorker, sub)
					if err != nil {
						lastErr = err
						return true
					}
					return false
				})
				var sb strings.Builder
				fmt.Fprintf(&sb, "stateful catalog simulation FAILED on seed=%d (shrunk %d -> %d actions; replay: MA_SIM_SEED=%d MA_SIM_STEPS=%d)\ninitial error: %v\nminimal error: %v\nminimal reproducer:\n",
					firstFail.seed, len(firstFail.actions), len(minimal), firstFail.seed, stepsPerSeed, firstFail.err, lastErr)
				for i, a := range minimal {
					fmt.Fprintf(&sb, "  [%02d] %s\n", i, a)
				}
				t.Fatal(sb.String())
			}
		}
		t.Fatalf("stateful catalog simulation failed on seed=%d: %v", firstFail.seed, firstFail.err)
	}

	elapsed := time.Since(started)
	t.Logf("[StatefulCatalogSim] PASS: seeds=%d steps=%d workers=%d elapsed=%s (%.2fms/seed)",
		completed.Load(), stepsPerSeed, workerCount, elapsed.Round(time.Millisecond),
		float64(elapsed)/float64(time.Millisecond)/float64(max(1, completed.Load())))
}
