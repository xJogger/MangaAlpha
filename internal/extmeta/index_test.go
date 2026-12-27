package extmeta

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestSQLiteSidecarSpecialPaths(t *testing.T) {
	dirName := "漫画 #1 %20 100%"
	if runtime.GOOS != "windows" {
		dirName += "?"
	}
	root := t.TempDir()
	dir := filepath.Join(root, dirName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	upstream := filepath.Join(dir, "source.db")
	fixture := filepath.Join(root, "fixture.db")
	createManagerGallery(t, fixture, "Silver River")
	if err := os.Rename(fixture, upstream); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(dir, "sidecar.db")
	ctx := t.Context()
	if err := BuildSidecarIndex(ctx, upstream, sidecar, SchemaGalleryV1, nil); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSidecarStore("fixture", upstream, sidecar, SchemaGalleryV1)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	hits, err := store.SearchByTitle(ctx, "Silver River", 1)
	if err != nil || len(hits) != 1 || hits[0].EntryID != "101" {
		t.Fatalf("sidecar hits = %+v, err = %v", hits, err)
	}
	entry, err := store.GetEntry(ctx, "101")
	if err != nil || entry.Title != "Silver River" {
		t.Fatalf("upstream entry = %+v, err = %v", entry, err)
	}
	for name, db := range map[string]*sql.DB{"sidecar": store.sidecarDB, "upstream": store.upstreamDB} {
		var queryOnly int
		if err := db.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil || queryOnly != 1 {
			t.Errorf("%s query_only = %d, err = %v", name, queryOnly, err)
		}
	}
}

func TestGalleryCoreTitleAndEditionMatching(t *testing.T) {
	ctx := t.Context()
	_, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "gallery.sqlite")
	const rawTitle = "(Expo) [Studio (Artist One)] Silver River [Chinese] [Digital]"
	createManagerGallery(t, upstream, rawTitle)
	db, err := sql.Open("sqlite", upstream)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, db, `
UPDATE gallery SET title_jpn='(Expo) [Studio (Artist One)] 銀の川 [Digital]' WHERE gid=101;
INSERT INTO gallery(gid,title,title_jpn,category,expunged,removed,replaced,rating,root_gid) VALUES
  (201, '(Expo) [Studio (Artist One)] Moonlight Harbor [Chinese]', '', 'Non-H', 1,0,0,5.0,200),
  (202, '[Studio (Artist One)] 月光港 [Digital]', '', 'Non-H', 0,0,0,4.0,200),
  (203, '[Studio (Artist One)] 月光港 [Digital]', '', 'Non-H', 0,0,0,4.0,200),
  (204, '[Studio (Artist One)] 月光港 [Digital]', '', 'Non-H', 0,0,0,3.0,200),
  (205, '[Studio (Artist One)] 月光港 [Digital]', '', 'Non-H', 0,0,1,5.0,200),
  (206, '[Studio (Artist One)] 月光港 [Digital]', '', 'Non-H', 0,1,0,5.0,200),
  (301, '[Shared Circle (Artist One)] Golden Train [English]', '', 'Non-H', 0,0,0,5.0,0),
  (302, '[Shared Circle (Artist Two)] Golden Train [Digital]', '', 'Non-H', 0,0,0,4.0,0),
  (401, '[Artist One] A Very Long Name for the Quiet Library [Digital]', '', 'Non-H', 0,0,0,4.0,0),
  (402, '[Artist One] A Very Long Name for the Quiet Library: West [Digital]', '', 'Non-H', 0,0,0,4.0,0),
  (501, '[Artist One] Starry Garden [Digital]', '', 'Non-H', 0,0,0,2.0,0),
  (502, 'Starry Garden [Digital]', '', 'Non-H', 0,0,0,5.0,0),
  (601, '[Artist One] Bright Field [Chinese]', '[Artist One] 明るい野原 [Digital]', 'Non-H', 1,0,0,5.0,0),
  (602, '[Artist One] 明るい野原 [Digital]', '', 'Non-H', 0,0,0,4.0,0);
`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Fixture gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1,
	})
	syncManagerFixture(t, m, src, false, "success")
	m.mu.RLock()
	sidecar := m.sidecars[src.ID]
	m.mu.RUnlock()

	for _, query := range []string{
		"Silver River", "銀の川", rawTitle, "[Artist One] Silver River [Digital]",
	} {
		hits, err := sidecar.SearchByTitle(ctx, query, 1)
		if err != nil || len(hits) != 1 || hits[0].EntryID != "101" || hits[0].Score < 0.96 {
			t.Errorf("SearchByTitle(%q) = %+v, err = %v", query, hits, err)
		}
	}
	hits, err := sidecar.SearchWithHints(ctx, []string{"銀の川"}, []string{"Artist One"}, 1)
	if err != nil || len(hits) != 1 || hits[0].Score != 0.99 {
		t.Fatalf("nested artist credit was not scored: %+v, %v", hits, err)
	}

	for _, tc := range []struct {
		name, folder, want string
		aliases            []string
	}{
		{name: "raw folder without release tags", folder: "[Artist One] Silver River", want: "101"},
		{name: "translated and Japanese editions connected by root", folder: "Moonlight Harbor", aliases: []string{"月光港"}, want: "203"},
		{name: "shared Japanese core selects active edition", folder: "明るい野原", want: "602"},
		{name: "author wins before rating", folder: "[Artist One] Starry Garden", want: "501"},
		{name: "explicit author selects matching homonym", folder: "[Artist One] Golden Train", want: "301"},
		{name: "single hit rejects conflicting explicit artist", folder: "[Artist Three] Silver River"},
		{name: "same title with conflicting artists", folder: "Golden Train"},
		{name: "exact core beats lower-tier fuzzy subtitle", folder: "A Very Long Name for the Quiet Library", want: "401"},
		{name: "same-tier close scores with distinct titles", folder: "Silver River", aliases: []string{"Starry Garden"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed := bangumi.ParseSeriesName(tc.folder)
			titles := append(parsed.Candidates, tc.folder)
			titles = append(titles, tc.aliases...)
			entry, _, err := m.matchSidecar(ctx, src.ID, titles, parsed.Authors, "", nil, nil)
			var id string
			if entry != nil {
				id = entry.EntryID
			}
			if err != nil || id != tc.want {
				t.Fatalf("match = %q, want %q, err = %v", id, tc.want, err)
			}
		})
	}
}

type extmetaCaptureLogHandler struct {
	mu      sync.Mutex
	entries []map[string]any
}

func (h *extmetaCaptureLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *extmetaCaptureLogHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "sqlite slow query" || r.Level != slog.LevelWarn {
		return nil
	}
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.entries = append(h.entries, attrs)
	h.mu.Unlock()
	return nil
}
func (h *extmetaCaptureLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *extmetaCaptureLogHandler) WithGroup(string) slog.Handler      { return h }

var extmetaSlowDriverOnce sync.Once

type extmetaDelayDriver struct {
	base  driver.Driver
	delay time.Duration
}

func (d *extmetaDelayDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &extmetaDelayConn{inner: c, delay: d.delay}, nil
}

type extmetaDelayConn struct {
	inner driver.Conn
	delay time.Duration
}

func (c *extmetaDelayConn) Prepare(q string) (driver.Stmt, error) { return c.inner.Prepare(q) }
func (c *extmetaDelayConn) Close() error                          { return c.inner.Close() }
func (c *extmetaDelayConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *extmetaDelayConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.inner.(driver.ConnBeginTx).BeginTx(ctx, opts)
}
func (c *extmetaDelayConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	time.Sleep(c.delay)
	return c.inner.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c *extmetaDelayConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.inner.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func TestExtmetaSQLiteSlowQueryLogging(t *testing.T) {
	const driverName = "sqlite-extmeta-slow-test"
	extmetaSlowDriverOnce.Do(func() {
		tmp, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatalf("resolve base sqlite driver: %v", err)
		}
		base := tmp.Driver()
		_ = tmp.Close()
		sql.Register(driverName, &extmetaDelayDriver{base: base, delay: 35 * time.Millisecond})
	})

	handler := &extmetaCaptureLogHandler{}
	restoreDriver := SetTestSQLiteDriver(driverName)
	extmetaSQLiteDriverMu.Lock()
	prevThreshold := extmetaSlowQueryThreshold
	prevLogger := extmetaSlowQueryLogger
	extmetaSlowQueryThreshold = 15 * time.Millisecond
	extmetaSlowQueryLogger = slog.New(handler)
	extmetaSQLiteDriverMu.Unlock()
	t.Cleanup(func() {
		extmetaSQLiteDriverMu.Lock()
		extmetaSlowQueryThreshold = prevThreshold
		extmetaSlowQueryLogger = prevLogger
		extmetaSQLiteDriverMu.Unlock()
		restoreDriver()
	})

	db, err := openExtmetaSQLite(database.SQLiteFileURI(filepath.Join(t.TempDir(), "extmeta-slow.db"), ""))
	if err != nil {
		t.Fatalf("openExtmetaSQLite: %v", err)
	}
	defer db.Close()

	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `CREATE TABLE t ([a'b] TEXT, token TEXT)`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT [a'b] FROM t WHERE token = "ExtmetaSecretToken999!"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	handler.mu.Lock()
	entries := append([]map[string]any(nil), handler.entries...)
	handler.mu.Unlock()
	if len(entries) == 0 {
		t.Fatal("expected extmeta SQLite slow query WARN log, got 0")
	}
	for _, attrs := range entries {
		serialized := fmt.Sprint(attrs)
		if strings.Contains(serialized, "ExtmetaSecretToken999!") {
			t.Fatalf("extmeta slow query log leaked inline secret: %s", serialized)
		}
	}
}
