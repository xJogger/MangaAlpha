package extmeta

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"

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
