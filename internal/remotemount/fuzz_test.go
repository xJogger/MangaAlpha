package remotemount

import (
	"encoding/json"
	"strings"
	"testing"
)

func FuzzRemoteMountCursorAndManifest(f *testing.F) {
	seeds := []struct {
		raw       string
		secondary string
		num       float64
	}{
		{"rev:0", "ScanGroup", 1.0},
		{"rev:42", "[Team A]", 12.5},
		{"rev:99999999999999999999999999", "", -1},
		{`{"catalog":123,"cursor":"rev:123"}`, "B组", 0},
		{`{"catalogRevision":"55"}`, "Group/Name", 3.14},
		{`{"instanceId":"u1","libraryId":"l1","cursor":"rev:7","fullSnapshot":true,"series":[{"id":"s1","name":"Test","relativePath":"Root/Test","books":[{"id":"b1","name":"01.cbz","size":1024,"pageCount":20}]}]}`, "A", 1},
		{`[{"number":1,"fileName":"001.png","mediaType":"image/png","width":800,"height":1200}]`, "", 2},
		{`{"readingOrder":[{"href":"/api/v1/books/b1/pages/1","type":"image/jpeg","width":640,"height":960}]}`, "", 3},
		{`{"data":{"mangas":{"nodes":[{"id":10,"title":"Sample","chapters":{"nodes":[{"id":99,"name":"Ch.1","chapterNumber":1,"scanlator":"Team","uploadDate":1700000000000,"pageCount":0,"sourceOrder":1}]}}]}}}`, "Team", 1},
		{`{"fetchChapterPages":{"pages":["/api/v1/manga/10/chapter/1/page/0","/api/v1/manga/10/chapter/1/page/1"]}}`, "", 4},
		{`../../etc/passwd`, "カ\u3099", -99},
		{"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR", "", 0},
		{"", "", 0},
		{"   \r\n\t\x00   ", "[[nested]]\n\t", 1e308},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.secondary, s.num)
	}

	f.Fuzz(func(t *testing.T, raw, secondary string, num float64) {
		_ = parseRemoteCursor(raw)
		_ = parseFlexibleTime(raw)

		rawBytes := []byte(raw)
		_, _ = decodeMASnapshotJSON(rawBytes)
		_, _ = parseMAPagesOrManifestJSON(rawBytes)
		_, _ = decodeSuwayomiGraphQLResponse(rawBytes)
		_, _ = parseSuwayomiCatalogData(json.RawMessage(rawBytes), false)
		_, _ = parseSuwayomiCatalogData(json.RawMessage(rawBytes), true)
		_, _ = parseSuwayomiChapterPagesData(json.RawMessage(rawBytes))
		_, _ = validateRemoteImageData(rawBytes)

		chName := formatSuwayomiChapterName(raw, secondary, num, 1)
		if chName == "" {
			t.Fatalf("formatSuwayomiChapterName returned empty for (%q, %q, %v)", raw, secondary, num)
		}
		if strings.ContainsAny(chName, "\r\n") {
			t.Fatalf("formatSuwayomiChapterName returned control newline: %q", chName)
		}

		relPath := normalizeRelativeSeriesPath("RemoteLib", raw, secondary, "fallback-id")
		if !strings.Contains(relPath, "/") {
			t.Fatalf("normalizeRelativeSeriesPath missing root separator: %q", relPath)
		}
		for _, seg := range strings.Split(relPath, "/") {
			if seg == ".." {
				t.Fatalf("normalizeRelativeSeriesPath retained parent traversal segment: %q", relPath)
			}
		}
	})
}
