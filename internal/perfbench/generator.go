package perfbench

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const (
	DefaultSeed    = 20261203
	databaseName   = "fake-komga-115.db"
	slotsName      = "slots.json"
	fixtureVersion = 2
	mainLibrary    = "perf-main"
	secondLibrary  = "perf-secondary"
	vaultLibrary   = "perf-vault"
	unionLibrary   = "perf-union"
	localLibrary   = "perf-local"
	davLibrary     = "perf-webdav"
	davAccount     = "perf-dav-account"
	commonTag      = "perf-common-fantasy"
	rareTag        = "perf-rare-chronicle"
	ftsChinese     = "潮汐邮局"
	ftsLatin       = "PerfAnchorAlpha"
	shelfPageSize  = 60
)

type Options struct {
	Scale      string
	Seed       int64
	OutDir     string
	CacheDir   string
	Analyze    bool
	WebDAVURL  string
	WebDAVUser string
	WebDAVPass string
}

type Credential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type Credentials struct {
	Admin  Credential `json:"admin"`
	Reader Credential `json:"reader"`
}

type Counts struct {
	Libraries     int `json:"libraries"`
	Series        int `json:"series"`
	VisibleSeries int `json:"visibleSeries"`
	Books         int `json:"books"`
	DupBgmGroups  int `json:"dupBgmGroups"`
}

type Slots struct {
	MainLibraryID              string `json:"mainLibraryId"`
	UnionLibraryID             string `json:"unionLibraryId"`
	SyntheticLocalLibraryID    string `json:"syntheticLocalLibraryId"`
	SyntheticWebDAVLibraryID   string `json:"syntheticWebdavLibraryId"`
	BigSeriesID                string `json:"bigSeriesId"`
	MonsterSeriesID            string `json:"monsterSeriesId"`
	MedianSeriesID             string `json:"medianSeriesId"`
	OneshotSeriesID            string `json:"oneshotSeriesId"`
	DupBgmSeriesID             string `json:"dupBgmSeriesId"`
	UnionSeriesID              string `json:"unionSeriesId"`
	FirstBookID                string `json:"firstBookId"`
	MidBookID                  string `json:"midBookId"`
	LastBookID                 string `json:"lastBookId"`
	UnionBookID                string `json:"unionBookId"`
	SyntheticCBZSeriesID       string `json:"syntheticCbzSeriesId"`
	SyntheticCBZBookID         string `json:"syntheticCbzBookId"`
	SyntheticPDFSeriesID       string `json:"syntheticPdfSeriesId"`
	SyntheticPDFBookID         string `json:"syntheticPdfBookId"`
	SyntheticEncSeriesID       string `json:"syntheticEncSeriesId"`
	SyntheticEncBookID         string `json:"syntheticEncBookId"`
	SyntheticWebDAVCBZSeriesID string `json:"syntheticWebdavCbzSeriesId"`
	SyntheticWebDAVCBZBookID   string `json:"syntheticWebdavCbzBookId"`
	CommonTag                  string `json:"commonTag"`
	RareTag                    string `json:"rareTag"`
	FTSQuery                   string `json:"ftsQuery"`
	DeepPage                   int    `json:"deepPage"`
}

type Manifest struct {
	SchemaVersion   int         `json:"schemaVersion"`
	Scale           string      `json:"scale"`
	Seed            int64       `json:"seed"`
	Analyze         bool        `json:"analyze"`
	DataDir         string      `json:"dataDir"`
	ArchivesDir     string      `json:"archivesDir"`
	Credentials     Credentials `json:"credentials"`
	ArchivePassword string      `json:"archivePassword"`
	Counts          Counts      `json:"counts"`
	Slots           Slots       `json:"slots"`
}

type scaleSpec struct {
	visible, books, groups, big, monster int
	zipIndexes, downloads, cacheEntries  int
	bangumiSubjects                      int
}

var scales = map[string]scaleSpec{
	"smoke": {
		visible: 240, books: 2400, groups: 40, big: 72, monster: 96,
		zipIndexes: 240, downloads: 600, cacheEntries: 200, bangumiSubjects: 500,
	},
	"medium": {
		visible: 3000, books: 50_000, groups: 600, big: 130, monster: 1000,
		zipIndexes: 3000, downloads: 10_000, cacheEntries: 2000, bangumiSubjects: 5000,
	},
	"c1": {
		visible: 21_000, books: 500_000, groups: 4000, big: 130, monster: 1000,
		zipIndexes: 30_000, downloads: 100_000, cacheEntries: 20_000, bangumiSubjects: 40_000,
	},
}

// Generate creates a synthetic fixture in a new or empty directory. Seed zero
// is a valid explicit seed. The CLI supplies DefaultSeed when omitted.
func Generate(ctx context.Context, options Options) (Manifest, error) {
	if options.Scale == "" {
		options.Scale = "smoke"
	}
	spec, ok := scales[options.Scale]
	if !ok {
		return Manifest{}, fmt.Errorf("unknown scale %q (want smoke, medium or c1)", options.Scale)
	}
	if strings.TrimSpace(options.OutDir) == "" {
		return Manifest{}, errors.New("an output directory is required")
	}
	out, err := filepath.Abs(options.OutDir)
	if err != nil {
		return Manifest{}, err
	}
	if err := checkEmptyOutput(out); err != nil {
		return Manifest{}, err
	}
	if options.WebDAVURL != "" {
		options.WebDAVURL, err = loopbackWebDAVURL(options.WebDAVURL)
		if err != nil {
			return Manifest{}, err
		}
		if options.WebDAVUser == "" {
			options.WebDAVUser = "perfdav"
		}
		if options.WebDAVPass == "" {
			options.WebDAVPass = "perfdavpass"
		}
	}
	parent := filepath.Dir(out)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return Manifest{}, err
	}
	stage, err := os.MkdirTemp(parent, ".perfseed-*")
	if err != nil {
		return Manifest{}, err
	}
	defer os.RemoveAll(stage)
	var m Manifest
	if options.CacheDir == "" {
		m, err = buildBase(ctx, stage, options, spec)
	} else {
		cacheDir, absErr := filepath.Abs(options.CacheDir)
		if absErr != nil {
			return Manifest{}, absErr
		}
		rel, relErr := filepath.Rel(out, cacheDir)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return Manifest{}, errors.New("the cache directory must be outside the output directory")
		}
		m, err = cachedBase(ctx, cacheDir, stage, options, spec)
	}
	if err != nil {
		return Manifest{}, err
	}
	if err := configureOutput(ctx, stage, out, options, &m); err != nil {
		return Manifest{}, err
	}
	if err := writeManifest(stage, m); err != nil {
		return Manifest{}, err
	}
	// Recheck at publish time in case another invocation used the same path.
	if err := checkEmptyOutput(out); err != nil {
		return Manifest{}, err
	}
	if err := os.Remove(out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, err
	}
	if err := os.Rename(stage, out); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func checkEmptyOutput(out string) error {
	info, err := os.Lstat(out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("output path must be a new or empty directory: %s", out)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("output directory is not empty: %s", out)
	}
	return nil
}

func loopbackWebDAVURL(raw string) (string, error) {
	clean, err := webdav.ValidateBaseURL(raw)
	if err != nil {
		return "", errors.New("invalid mock WebDAV URL")
	}
	u, err := url.Parse(clean)
	if err != nil || u.User != nil {
		return "", errors.New("invalid mock WebDAV URL")
	}
	if strings.EqualFold(u.Hostname(), "localhost") {
		port := u.Port()
		u.Host = "127.0.0.1"
		if port != "" {
			u.Host += ":" + port
		}
	} else if ip, err := netip.ParseAddr(u.Hostname()); err != nil || !ip.IsLoopback() {
		return "", errors.New("mock WebDAV URL must use a loopback address")
	}
	return u.String(), nil
}

func dbPath(root string) string {
	return filepath.Join(root, "data", databaseName)
}

func writeManifest(root string, m Manifest) error {
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, slotsName), append(body, '\n'), 0o600)
}

func readManifest(root string) (Manifest, error) {
	data, err := readFixtureFile(filepath.Join(root, slotsName))
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, err
	}
	if m.SchemaVersion != fixtureVersion || m.DataDir != "data" || m.ArchivesDir != "archives" ||
		m.Credentials.Admin.Username != "perfadmin" || m.Slots.MainLibraryID != mainLibrary {
		return Manifest{}, errors.New("invalid perfseed fixture manifest")
	}
	return m, nil
}

func configureOutput(ctx context.Context, stage, out string, options Options, m *Manifest) (err error) {
	// Roots on the immutable cache are relative placeholders. Bind a fresh
	// copy to its final destination, including when the cache itself was moved.
	roots := map[string]string{
		mainLibrary: "catalog/main", secondLibrary: "catalog/secondary", vaultLibrary: "catalog/vault",
		localLibrary: m.ArchivesDir,
	}
	for _, rel := range roots {
		if err := os.MkdirAll(filepath.Join(stage, rel), 0o700); err != nil {
			return err
		}
	}
	// The cache base already has the production schema. Only a new WebDAV
	// book needs the production FTS worker to drain its new dirty rows.
	var db *sql.DB
	var store *database.Store
	if options.WebDAVURL != "" {
		store, err = database.Open(dbPath(stage))
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, store.Close()) }()
		db = store.DB()
	} else {
		db, err = sqlOpenFixture(stage)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for id, rel := range roots {
		if _, err := tx.ExecContext(ctx, "UPDATE libraries SET root_path=? WHERE id=?", filepath.Join(out, rel), id); err != nil {
			return err
		}
	}
	if options.WebDAVURL != "" {
		stamp := fixtureTime.Format(timeLayout)
		if _, err := tx.ExecContext(ctx, `INSERT INTO webdav_accounts
(id,name,base_url,username,password,rate_per_second,created_at,updated_at) VALUES(?,?,?,?,?,100,?,?)`,
			davAccount, "Perf mock WebDAV", options.WebDAVURL, options.WebDAVUser, options.WebDAVPass, stamp, stamp); err != nil {
			return err
		}
		if err := insertLibrary(ctx, tx, davLibrary, "Perf WebDAV archives", "webdav", "/", davAccount); err != nil {
			return err
		}
		seriesID, bookID, err := insertArchiveBook(ctx, tx, stage, davLibrary, "webdav-cbz", "Perf WebDAV CBZ", cbzName)
		if err != nil {
			return err
		}
		m.Slots.SyntheticWebDAVLibraryID, m.Slots.SyntheticWebDAVCBZSeriesID, m.Slots.SyntheticWebDAVCBZBookID = davLibrary, seriesID, bookID
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if options.WebDAVURL != "" {
		if err := store.WaitSearchIndexReady(ctx); err != nil {
			return err
		}
		if options.Analyze {
			if _, err := db.ExecContext(ctx, "ANALYZE"); err != nil {
				return err
			}
		}
		if err := readCounts(ctx, db, m); err != nil {
			return err
		}
	}
	return checkpoint(ctx, db)
}

func readCounts(ctx context.Context, db *sql.DB, m *Manifest) error {
	// Same top-level, safe-for-work visibility used by the default admin shelf.
	const visible = `FROM series s JOIN libraries l ON l.id=s.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE l.enabled=1 AND IFNULL(sm.is_nsfw,0)=0 AND NOT EXISTS
(SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)`
	err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM libraries),
(SELECT count(*) FROM series), (SELECT count(*) `+visible+`),
(SELECT count(*) FROM books),
(SELECT count(*) FROM (SELECT sm.bgm_subject_id `+visible+`
AND s.one_shot=0 AND sm.bgm_subject_id>0 GROUP BY sm.bgm_subject_id HAVING count(*)>1))`).Scan(
		&m.Counts.Libraries, &m.Counts.Series, &m.Counts.VisibleSeries, &m.Counts.Books, &m.Counts.DupBgmGroups)
	m.Slots.DeepPage = int(0.9 * float64(m.Counts.VisibleSeries-1) / shelfPageSize)
	return err
}
