package httpserver

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func TestKoboLegacyV1ToV2DegradedSyncRetryPreservesTombstones(t *testing.T) {
	t.Parallel()
	type wireEntry struct {
		ChangedEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"ChangedEntitlement"`
		NewEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"NewEntitlement"`
	}

	countDegradeEvents := func(rec *diagnostics.Recorder) int {
		n := 0
		for _, ev := range rec.Recent(100) {
			if ev.Component == "kobo" && ev.Action == "degrade_full_sync" {
				n++
			}
		}
		return n
	}

	t.Run("single page <=100 legacy items with foreign and unknown tokens", func(t *testing.T) {
		tokens := []struct {
			name  string
			token string
		}{
			{
				name:  "foreign_kobo_token",
				token: base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"rawKoboStoreToken":"fixture-store-tok"}}`)),
			},
			{
				name:  "unknown_stale_v1_cursor",
				token: koboCursor("stale-missing-v1-cursor"),
			},
		}

		for _, tc := range tokens {
			t.Run(tc.name, func(t *testing.T) {
				f := newKoboHTTPFixture(t)
				diagRec, err := diagnostics.New(t.TempDir(), true)
				if err != nil {
					t.Fatal(err)
				}
				f.server.WithDiagnostics(diagRec)

				const owner = "fixture-owner"
				book := f.seedComic(false)
				col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
					map[string]any{"name": "V1 Retry Col", "seriesIds": []string{book.SeriesID}}, 200))
				f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]bool{"koboSync": true}, 204)

				v1Path, v1ID := f.createDevice(owner, map[string]any{"name": "Legacy V1 Single"})
				f.sql(`UPDATE kobo_devices SET id_format_version=1, sync_point_json='{"cursor":"different-old-cursor"}', last_sync_at=100 WHERE id=?`, v1ID)
				f.sql(`INSERT INTO kobo_device_entitlements(device_id,item_type,item_id,revision,is_removed,updated_at)
VALUES(?,'comic',?,'oldrev',0,100),(?,'comic','old-extra','oldrev',0,100)`, v1ID, book.ID, v1ID)

				comicAlias := database.KoboAliasID("comic", book.ID)

				// 1st attempt: non-empty incompatible/unknown token degrades & migrates v1 -> v2,
				// committing resetExisting=true and id_format_version=2 before response is sent.
				first := f.request("GET", v1Path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": tc.token}, 200)
				newToken := first.Header().Get("x-kobo-synctoken")
				if newToken == "" {
					t.Fatal("first degraded migration missing x-kobo-synctoken")
				}
				firstEntries := koboTestDecode[[]wireEntry](t, first)
				// 2 legacy tombstones + 1 active v2 alias entitlement = 3 entries.
				if len(firstEntries) != 3 {
					t.Fatalf("first migration returned %d entries, want 3: %s", len(firstEntries), first.Body.String())
				}
				if got := countDegradeEvents(diagRec); got != 1 {
					t.Fatalf("expected 1 degrade event after first sync, got %d", got)
				}

				// 2nd attempt (Wi-Fi retry with the exact same old non-empty x-kobo-synctoken):
				// must replay identical LegacyRemovals + Page + token without recording another degrade.
				retry := f.request("GET", v1Path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": tc.token}, 200)
				if retry.Header().Get("x-kobo-synctoken") != newToken {
					t.Fatalf("retry x-kobo-synctoken = %q, want %q", retry.Header().Get("x-kobo-synctoken"), newToken)
				}
				if !bytes.Equal(retry.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("retry body diverged from first migration:\nfirst: %s\nretry: %s", first.Body.String(), retry.Body.String())
				}
				if got := countDegradeEvents(diagRec); got != 1 {
					t.Fatalf("retry unexpectedly recorded another degrade event: count=%d, want 1", got)
				}

				retryEntries := koboTestDecode[[]wireEntry](t, retry)
				seenTombstones := map[string]bool{}
				seenNew := map[string]bool{}
				for _, e := range retryEntries {
					if e.ChangedEntitlement != nil {
						be := e.ChangedEntitlement.BookEntitlement
						if !be.IsRemoved {
							t.Fatalf("legacy removal must have IsRemoved=true: %+v", be)
						}
						seenTombstones[be.ID] = true
					}
					if e.NewEntitlement != nil {
						be := e.NewEntitlement.BookEntitlement
						if be.IsRemoved {
							t.Fatalf("new entitlement must have IsRemoved=false: %+v", be)
						}
						seenNew[be.ID] = true
					}
				}
				if !seenTombstones["comic:"+book.ID] || !seenTombstones["comic:old-extra"] {
					t.Fatalf("retry dropped legacy tombstones: %+v", seenTombstones)
				}
				if !seenNew[comicAlias] || len(seenNew) != 1 {
					t.Fatalf("retry missing v2 alias NewEntitlement %s: %+v", comicAlias, seenNew)
				}

				// Verify device format version and stored entitlements remain consistent.
				dev, err := f.store.KoboDeviceByID(t.Context(), v1ID)
				if err != nil || dev.IDFormatVersion != database.KoboDeviceFormatVersionV2 {
					t.Fatalf("device id_format_version = %d (err=%v), want 2", dev.IDFormatVersion, err)
				}
				rows, err := f.store.ListKoboEntitlements(t.Context(), v1ID)
				if err != nil || len(rows) != 1 || rows[0].ItemType != "comic" || rows[0].ItemID != book.ID || rows[0].IsRemoved {
					t.Fatalf("unexpected DB entitlements after retry: %+v (err=%v)", rows, err)
				}

				// Subsequent incremental sync with the new v2 token returns empty delta.
				f.sync(v1Path, newToken, "", "")
			})
		}
	})

	t.Run("multi page >100 legacy items preserves tombstones across retries", func(t *testing.T) {
		f := newKoboHTTPFixture(t)
		diagRec, err := diagnostics.New(t.TempDir(), true)
		if err != nil {
			t.Fatal(err)
		}
		f.server.WithDiagnostics(diagRec)

		const owner = "fixture-owner"
		book := f.seedComic(false)
		col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
			map[string]any{"name": "V1 Big Retry Col", "seriesIds": []string{book.SeriesID}}, 200))
		f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]bool{"koboSync": true}, 204)

		bigPath, bigID := f.createDevice(owner, map[string]any{"name": "Legacy V1 Multi"})
		f.sql(`UPDATE kobo_devices SET id_format_version=1, sync_point_json='{"cursor":"old-v1-cur"}', last_sync_at=100 WHERE id=?`, bigID)
		f.sql(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n < 105)
INSERT INTO kobo_device_entitlements(device_id,item_type,item_id,revision,is_removed,updated_at)
SELECT ?,'comic',printf('old-%03d',n),'rev',0,100 FROM seq`, bigID)

		foreignToken := base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"rawKoboStoreToken":"big-fixture-tok"}}`))

		// Page 1: degraded v1->v2 sync emits first 100 legacy tombstones and keeps id_format_version=1.
		p1 := f.request("GET", bigPath+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": foreignToken}, 200)
		p1Token := p1.Header().Get("x-kobo-synctoken")
		if p1Token == "" || p1.Header().Get("x-kobo-sync") != "continue" {
			t.Fatalf("page 1 missing token or continue header: token=%q sync=%q", p1Token, p1.Header().Get("x-kobo-sync"))
		}
		p1Entries := koboTestDecode[[]wireEntry](t, p1)
		if len(p1Entries) != koboSyncPageSize {
			t.Fatalf("page 1 entries = %d, want %d", len(p1Entries), koboSyncPageSize)
		}
		if got := countDegradeEvents(diagRec); got != 1 {
			t.Fatalf("expected 1 degrade event on page 1, got %d", got)
		}

		// Wi-Fi drop on Page 1: retry with the SAME foreignToken must replay all 100 legacy tombstones identically.
		p1Retry := f.request("GET", bigPath+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": foreignToken}, 200)
		if p1Retry.Header().Get("x-kobo-synctoken") != p1Token || p1Retry.Header().Get("x-kobo-sync") != "continue" {
			t.Fatalf("page 1 retry headers changed: token=%q sync=%q", p1Retry.Header().Get("x-kobo-synctoken"), p1Retry.Header().Get("x-kobo-sync"))
		}
		if !bytes.Equal(p1Retry.Body.Bytes(), p1.Body.Bytes()) {
			t.Fatal("page 1 retry body did not match original page 1 tombstones")
		}
		if got := countDegradeEvents(diagRec); got != 1 {
			t.Fatalf("page 1 retry unexpectedly recorded extra degrade event: count=%d", got)
		}
		dev, err := f.store.KoboDeviceByID(t.Context(), bigID)
		if err != nil || dev.IDFormatVersion != database.KoboDeviceFormatVersionV1 {
			t.Fatalf("page 1 should keep id_format_version=1, got %d (err=%v)", dev.IDFormatVersion, err)
		}

		// Page 2: advances with p1Token, emits remaining 5 legacy tombstones + 1 v2 alias NewEntitlement, upgrades to v2.
		p2 := f.request("GET", bigPath+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": p1Token}, 200)
		p2Token := p2.Header().Get("x-kobo-synctoken")
		if p2Token == "" || p2.Header().Get("x-kobo-sync") != "" {
			t.Fatalf("page 2 headers invalid: token=%q sync=%q", p2Token, p2.Header().Get("x-kobo-sync"))
		}
		p2Entries := koboTestDecode[[]wireEntry](t, p2)
		if len(p2Entries) != 6 {
			t.Fatalf("page 2 entries = %d, want 6 (5 tombstones + 1 new)", len(p2Entries))
		}

		// Wi-Fi drop on Page 2: retry with p1Token replays all 5 tombstones + 1 v2 item identically.
		p2Retry := f.request("GET", bigPath+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": p1Token}, 200)
		if p2Retry.Header().Get("x-kobo-synctoken") != p2Token || !bytes.Equal(p2Retry.Body.Bytes(), p2.Body.Bytes()) {
			t.Fatal("page 2 retry did not replay identically")
		}

		// Verify all 105 legacy IDs were tombstoned across page 1 + page 2 without loss or duplication.
		tombstoned := map[string]bool{}
		for _, e := range append(koboTestDecode[[]wireEntry](t, p1Retry), koboTestDecode[[]wireEntry](t, p2Retry)...) {
			if e.ChangedEntitlement != nil {
				id := e.ChangedEntitlement.BookEntitlement.ID
				if !e.ChangedEntitlement.BookEntitlement.IsRemoved || !strings.HasPrefix(id, "comic:old-") {
					t.Fatalf("unexpected legacy tombstone: %+v", e.ChangedEntitlement.BookEntitlement)
				}
				tombstoned[id] = true
			}
		}
		if len(tombstoned) != 105 {
			t.Fatalf("total distinct legacy tombstones = %d, want 105", len(tombstoned))
		}
		for n := 1; n <= 105; n++ {
			id := fmt.Sprintf("comic:old-%03d", n)
			if !tombstoned[id] {
				t.Fatalf("missing tombstone for %s", id)
			}
		}

		dev, err = f.store.KoboDeviceByID(t.Context(), bigID)
		if err != nil || dev.IDFormatVersion != database.KoboDeviceFormatVersionV2 {
			t.Fatalf("page 2 should upgrade id_format_version=2, got %d (err=%v)", dev.IDFormatVersion, err)
		}
		f.sync(bigPath, p2Token, "", "")
	})
}
