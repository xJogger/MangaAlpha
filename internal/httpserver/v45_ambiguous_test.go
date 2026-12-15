package httpserver

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

func TestV45AmbiguousSeriesDTOFilterAndBindClearsCandidates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv, store, bgm := newV27TestServer(t, "")
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "v45 admin")
	if err != nil {
		t.Fatal(err)
	}

	// Import a 2-homonym Bangumi archive so BindSubject can bind offline too
	bgmZip := filepath.Join(t.TempDir(), "bgm-v45.zip")
	{
		f, err := os.Create(bgmZip)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		w, err := zw.Create("subject.jsonlines")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintln(w, `{"id":55001,"type":1,"platform":1001,"series":true,"name":"星海A","name_cn":"星海奇谭","infobox":"{{Infobox\n|作者= 作者甲\n|册数= 10\n}}","score":8.0,"rank":4000}`)
		_, _ = fmt.Fprintln(w, `{"id":55002,"type":1,"platform":1001,"series":true,"name":"星海B","name_cn":"星海奇谭","infobox":"{{Infobox\n|作者= 作者乙\n|册数= 12\n}}","score":7.9,"rank":4200}`)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := bgm.ImportArchiveZip(ctx, bgmZip, "bgm-v45.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	handler := srv.WithMetadata(manager).Handler()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at) VALUES('lib1','Lib','root1',1,?,?);
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_amb','lib1','c1','星海奇谭','星海奇谭',2,?,?,'scan1'),
      ('s_other','lib1','c2','其他作品','其他作品',1,?,?,'scan1');
`, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	sAmb, err := store.SeriesByID(ctx, "s_amb")
	if err != nil {
		t.Fatal(err)
	}
	matched, meta, _, err := bgm.AutoScrapeOneDetailed(ctx, sAmb)
	if err != nil || matched || meta.ScrapeStatus != database.ScrapeStatusAmbiguous || len(meta.ScrapeCandidates) != 2 {
		t.Fatalf("AutoScrapeOneDetailed = (matched=%v, status=%q, cands=%d, err=%v)", matched, meta.ScrapeStatus, len(meta.ScrapeCandidates), err)
	}

	doReq := func(method, target, body string, wantCode int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("X-API-Key", adminKey)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != wantCode {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, target, w.Code, wantCode, w.Body.String())
		}
		return w.Body.Bytes()
	}

	// 1. Komga list filter ?scrape_status=ambiguous returns only s_amb with scrapeCandidates
	var listResp struct {
		Content []struct {
			ID               string                            `json:"id"`
			ScrapeStatus     string                            `json:"scrapeStatus"`
			ScrapeCandidates []database.ScrapeCandidateSummary `json:"scrapeCandidates"`
		} `json:"content"`
	}
	if err := json.Unmarshal(doReq(http.MethodGet, "/api/v1/series?scrape_status=ambiguous", "", http.StatusOK), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Content) != 1 || listResp.Content[0].ID != "s_amb" ||
		listResp.Content[0].ScrapeStatus != "ambiguous" || len(listResp.Content[0].ScrapeCandidates) != 2 {
		t.Fatalf("GET /api/v1/series?scrape_status=ambiguous = %+v", listResp.Content)
	}

	// 2. Detail endpoint (/admin/api/series/{id}/detail) returns rawMeta.scrapeCandidates & series.scrapeCandidates
	var detailResp struct {
		Series struct {
			ScrapeStatus     string                            `json:"scrapeStatus"`
			ScrapeCandidates []database.ScrapeCandidateSummary `json:"scrapeCandidates"`
		} `json:"series"`
		RawMeta struct {
			ScrapeStatus     string                            `json:"scrapeStatus"`
			ScrapeCandidates []database.ScrapeCandidateSummary `json:"scrapeCandidates"`
		} `json:"rawMeta"`
	}
	if err := json.Unmarshal(doReq(http.MethodGet, "/admin/api/series/s_amb/detail", "", http.StatusOK), &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.RawMeta.ScrapeStatus != "ambiguous" || len(detailResp.RawMeta.ScrapeCandidates) != 2 || len(detailResp.Series.ScrapeCandidates) != 2 {
		t.Fatalf("detail DTO missing scrapeCandidates: %+v", detailResp)
	}

	// 3. Non-ambiguous series returns empty JSON array [] (never null)
	rawOther := doReq(http.MethodGet, "/api/v1/series/s_other", "", http.StatusOK)
	if !strings.Contains(string(rawOther), `"scrapeCandidates":[]`) {
		t.Fatalf("non-ambiguous /api/v1/series/s_other must serialize scrapeCandidates:[], got: %s", string(rawOther))
	}

	// 4. Agent metadata bindings endpoint returns scrapeCandidates
	var agentResp struct {
		ScrapeStatus     string                            `json:"scrapeStatus"`
		ScrapeCandidates []database.ScrapeCandidateSummary `json:"scrapeCandidates"`
	}
	if err := json.Unmarshal(doReq(http.MethodGet, "/api/agent/v1/series/s_amb/metadata/bindings", "", http.StatusOK), &agentResp); err != nil {
		t.Fatal(err)
	}
	if agentResp.ScrapeStatus != "ambiguous" || len(agentResp.ScrapeCandidates) != 2 {
		t.Fatalf("agent metadata endpoint = %+v, want ambiguous with 2 candidates", agentResp)
	}

	// 5. Binding subject 55002 clears scrapeCandidates back to []
	// Point live API to a failing test transport so BindSubject falls back cleanly to local offline archive.
	bgm.SetAPIBaseURLForTest("http://127.0.0.1:1")
	doReq(http.MethodPost, "/admin/api/series/s_amb/bangumi/bind", `{"subjectId":55002}`, http.StatusOK)

	afterRaw := doReq(http.MethodGet, "/admin/api/series/s_amb/detail", "", http.StatusOK)
	var afterDetail struct {
		RawMeta struct {
			ScrapeStatus     string                            `json:"scrapeStatus"`
			BgmSubjectID     *int64                            `json:"bgmSubjectId"`
			ScrapeCandidates []database.ScrapeCandidateSummary `json:"scrapeCandidates"`
		} `json:"rawMeta"`
	}
	if err := json.Unmarshal(afterRaw, &afterDetail); err != nil {
		t.Fatal(err)
	}
	if afterDetail.RawMeta.ScrapeStatus != "matched" || afterDetail.RawMeta.BgmSubjectID == nil || *afterDetail.RawMeta.BgmSubjectID != 55002 || len(afterDetail.RawMeta.ScrapeCandidates) != 0 {
		t.Fatalf("after bind detail = %+v, want matched #55002 with empty scrapeCandidates", afterDetail.RawMeta)
	}
}
