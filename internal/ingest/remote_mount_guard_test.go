package ingest

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountIngestRejected(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "ingest-remote-guard.db"))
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
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", RootPath: "/mnt/shared", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", RootPath: "/mnt/suw", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	coord := New(store, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer coord.Close()

	for _, libID := range []string{"lib_rma", "lib_suw"} {
		if _, err := coord.Notify(ctx, NotifyRequest{
			Source:    "webhook",
			LibraryID: libID,
			Paths:     []string{"SeriesA"},
		}); !errors.Is(err, ErrRemoteMountNotDirectlyIngestible) {
			t.Fatalf("Notify(%s) = %v, want ErrRemoteMountNotDirectlyIngestible", libID, err)
		}
	}

	// Auto-matching without libraryId must skip remote mount libraries even if root_path overlaps.
	if _, err := coord.Notify(ctx, NotifyRequest{
		Source: "webhook",
		Paths:  []string{"/mnt/shared/SeriesA"},
	}); !errors.Is(err, ErrNoMatchingLibrary) {
		t.Fatalf("Notify(auto-match remote path) = %v, want ErrNoMatchingLibrary", err)
	}
}
