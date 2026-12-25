package cd2watch

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountExcludedFromCD2WatchLookup(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "cd2-remote-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_loc", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	sub := NewSubscriber(store, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), SubscriberOptions{})
	defer sub.Close()

	if _, ok := sub.lookupPhysicalLibrary(ctx, "lib_loc"); !ok {
		t.Fatal("expected local physical library to be accepted by cd2watch")
	}
	if _, ok := sub.lookupPhysicalLibrary(ctx, "lib_rma"); ok {
		t.Fatal("remote_ma library must be rejected by cd2watch")
	}
	if _, ok := sub.lookupPhysicalLibrary(ctx, "lib_suw"); ok {
		t.Fatal("suwayomi library must be rejected by cd2watch")
	}
}
