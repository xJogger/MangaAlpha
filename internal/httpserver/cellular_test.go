package httpserver

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

func TestMeteredOfflineDownloadsRequireConfirmation(t *testing.T) {
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}

	downloads := make(chan string, 4)
	client := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		downloads <- r.URL.Host
		if r.URL.Host != "packs.example.test" {
			return nil, errors.New("fixture ends after the Bangumi metadata request")
		}
		rec := httptest.NewRecorder()
		_, _ = io.WriteString(rec, `{"packs":[]}`)
		return rec.Result(), nil
	})}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)
	if err := store.SetSetting(ctx, "bangumi_archive_metadata_managed", "true"); err != nil {
		t.Fatal(err)
	}
	src, err := manager.AddCustomSource(ctx, database.MetadataSource{
		Name: "Fixture pack", Kind: extmeta.KindMappingPack, Enabled: true, ManifestURL: "https://packs.example.test/index.json",
	})
	if err != nil {
		t.Fatal(err)
	}

	netguard.SetMetered(true)
	defer netguard.SetMetered(false)
	request := func(path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.SetBasicAuth("fixture-owner", v33TestPassword)
		return (v33HTTPFixture{handler: srv.Handler()}).serve(t, r, status)
	}
	bangumiPath := "/admin/api/bangumi/archive/update"
	metadataPath := "/admin/api/metadata/sources/" + src.ID + "/sync"
	for _, path := range []string{bangumiPath, "/api/agent/v1/bangumi/archive/update", metadataPath} {
		res := request(path, `{"force":true,"allowCellular":false}`, http.StatusConflict)
		got := decodeV33[map[string]string](t, res)
		if len(got) != 2 || got["code"] != "CELLULAR_CONFIRM_REQUIRED" || got["error"] != netguard.ErrCellularConfirmRequired.Error() {
			t.Fatalf("wrong confirmation response for %s: %v", path, got)
		}
	}
	if bgm.ArchiveStatus().Updating || len(manager.Syncs()) != 0 || len(downloads) != 0 {
		t.Fatal("unconfirmed metered action started a download")
	}
	request(bangumiPath, `{"allowCellular":true}`, http.StatusAccepted)
	request(metadataPath+"?allow_cellular=1", "", http.StatusAccepted)
	seen := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for !seen["packs.example.test"] || (!seen["dl.malpha.cc"] && !seen["raw.githubusercontent.com"]) {
		select {
		case provider := <-downloads:
			seen[provider] = true
		case <-deadline:
			t.Fatalf("confirmed requests did not reach both download transports: %v", seen)
		}
	}
}
