package extmeta

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

func TestCleanWesternComicTitleVariants(t *testing.T) {
	cases := []struct {
		name        string
		input       string
		wantTagOnly string
		wantContain []string
		wantNil     bool
	}{
		{
			name:        "Batman 2016 digital zone-empire",
			input:       "Batman (2016) (Digital) (Zone-Empire)",
			wantTagOnly: "Batman (2016)",
			wantContain: []string{"Batman (2016)", "Batman"},
		},
		{
			name:        "Amazing Spider-Man v2 1999 TPB",
			input:       "Amazing Spider-Man v2 (1999) (TPB)",
			wantTagOnly: "Amazing Spider-Man v2 (1999)",
			wantContain: []string{"Amazing Spider-Man v2 (1999)", "Amazing Spider-Man (1999)", "Amazing Spider-Man"},
		},
		{
			name:        "Saga 2012 Omnibus",
			input:       "Saga (2012) (Omnibus)",
			wantTagOnly: "Saga (2012)",
			wantContain: []string{"Saga (2012)", "Saga"},
		},
		{
			name:        "Watchmen 1986 c2c",
			input:       "Watchmen (1986) (c2c)",
			wantTagOnly: "Watchmen (1986)",
			wantContain: []string{"Watchmen (1986)", "Watchmen"},
		},
		{
			name:        "Spider-Man 2019 1r0n ScanGroup",
			input:       "Spider-Man (2019) (1r0n) (ScanGroup)",
			wantTagOnly: "Spider-Man (2019)",
			wantContain: []string{"Spider-Man (2019)", "Spider-Man"},
		},
		{
			name:    "Numeric-only title 1984 untouched",
			input:   "1984",
			wantNil: true,
		},
		{
			name:    "Pure CJK untouched",
			input:   "海贼王",
			wantNil: true,
		},
		{
			name:    "Pure CJK with year untouched",
			input:   "进击的巨人 (2013)",
			wantNil: true,
		},
		{
			name:    "Pure CJK with brackets untouched",
			input:   "[尾田荣一郎] 海贼王 (电子版)",
			wantNil: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTag := stripWesternReleaseTagsOnly(tc.input)
			if gotTag != tc.wantTagOnly {
				t.Fatalf("stripWesternReleaseTagsOnly(%q) = %q, want %q", tc.input, gotTag, tc.wantTagOnly)
			}
			got := cleanWesternComicTitleVariants(tc.input)
			if tc.wantNil {
				if len(got) != 0 {
					t.Fatalf("cleanWesternComicTitleVariants(%q) = %v, want empty", tc.input, got)
				}
				return
			}
			for _, want := range tc.wantContain {
				if !slices.Contains(got, want) {
					t.Fatalf("cleanWesternComicTitleVariants(%q) = %v, missing %q", tc.input, got, want)
				}
			}
		})
	}
}

func TestWesternComicSidecarMatchingAndYearDisambiguation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "gcd.sqlite")
	sidecarPath := filepath.Join(dir, "gcd.index.db")

	db, err := sql.Open("sqlite", upstreamPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE entries (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	title_alt TEXT,
	authors TEXT,
	summary TEXT,
	tags TEXT,
	category TEXT,
	cover_url TEXT,
	is_nsfw INTEGER NOT NULL DEFAULT 0,
	rating REAL NOT NULL DEFAULT 0
)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][]any{
		{"gcd-bat-1940", "Batman (1940)", "", `["Bill Finger","Bob Kane"]`, "Golden Age Batman", `["DC"]`, "Comics", "", 0, 8.5},
		{"gcd-bat-2016", "Batman (2016)", "", `["Tom King","David Finch"]`, "Rebirth Batman", `["DC"]`, "Comics", "", 0, 8.7},
		{"gcd-asm-1963", "Amazing Spider-Man (1963)", "", `["Stan Lee"]`, "Original run", `["Marvel"]`, "Comics", "", 0, 9.0},
		{"gcd-asm-1999", "Amazing Spider-Man (1999)", "", `["Howard Mackie"]`, "Volume 2 relaunch", `["Marvel"]`, "Comics", "", 0, 8.0},
		{"gcd-saga", "Saga", "", `["Brian K. Vaughan"]`, "Space opera", `["Image"]`, "Comics", "", 0, 9.2},
		{"gcd-watchmen", "Watchmen", "", `["Alan Moore"]`, "Graphic novel", `["DC"]`, "Comics", "", 0, 9.5},
		{"gcd-spidey-2019", "Spider-Man (2019)", "", `["J.J. Abrams"]`, "Miniseries", `["Marvel"]`, "Comics", "", 0, 7.6},
	} {
		if _, err := db.Exec(`INSERT INTO entries(id,title,title_alt,authors,summary,tags,category,cover_url,is_nsfw,rating) VALUES(?,?,?,?,?,?,?,?,?,?)`, row...); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaMangaAlphaMetaV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	store, err := OpenSidecarStore("gcd-test", upstreamPath, sidecarPath, SchemaMangaAlphaMetaV1)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	matchCases := []struct {
		query  string
		wantID string
	}{
		{"Batman (2016) (Digital) (Zone-Empire)", "gcd-bat-2016"},
		{"Amazing Spider-Man v2 (1999) (TPB)", "gcd-asm-1999"},
		{"Saga (2012) (Omnibus)", "gcd-saga"},
		{"Watchmen (1986) (c2c)", "gcd-watchmen"},
		{"Spider-Man (2019) (1r0n) (ScanGroup)", "gcd-spidey-2019"},
	}

	for _, tc := range matchCases {
		t.Run(tc.query, func(t *testing.T) {
			hits, err := store.searchWithPlanForAutoMatch(ctx, []string{tc.query}, nil, []string{tc.query}, 10, false)
			if err != nil {
				t.Fatalf("searchWithPlanForAutoMatch(%q): %v", tc.query, err)
			}
			best, ok := selectOpenMetaMatch(hits, false)
			if !ok || best.EntryID != tc.wantID {
				t.Fatalf("query %q -> ok=%v best=%+v (all=%+v), want %q", tc.query, ok, best, hits, tc.wantID)
			}
		})
	}

	// Ensure gallery_v1 plan does NOT activate Western launch-year conflict logic.
	galPlan := buildSidecarSearchPlan([]string{"Batman (2016) (Digital)"}, nil, true, []string{"Batman (2016) (Digital)"})
	if galPlan.hasWesternYear {
		t.Fatalf("gallery_v1 search plan must not set hasWesternYear: %+v", galPlan)
	}
}
