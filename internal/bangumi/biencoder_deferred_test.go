package bangumi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestNewServiceDeferredGatesBiEncoderUntilStartBackgroundLoops(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bgmDir := filepath.Join(dir, "bangumi")
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	dbPath := filepath.Join(bgmDir, "bangumi-archive.db")
	seedV5ArchiveWithRelationsFixture(t, dbPath, 15)

	store, err := database.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	defer store.Close()

	// 1. Deferred service must NOT mount or launch bi-encoder build before StartBackgroundLoops,
	// even after the lightweight Bangumi local schema/FTS startup upgrade finishes.
	svc, err := NewServiceDeferred(store, bgmDir, nil)
	if err != nil {
		t.Fatalf("NewServiceDeferred: %v", err)
	}
	defer func() { _ = svc.Close() }()

	upCtx, upCancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer upCancel()
	if err := svc.WaitStartupUpgrade(upCtx); err != nil {
		t.Fatalf("WaitStartupUpgrade: %v", err)
	}
	if svc.archive.BiEncoderReady() {
		t.Fatal("NewServiceDeferred must defer bi-encoder index build until StartBackgroundLoops")
	}
	svc.archive.mu.RLock()
	pendingSig := svc.archive.biEncPendingSig
	biCh := svc.archive.biEncDoneCh
	svc.archive.mu.RUnlock()
	if pendingSig == "" {
		t.Fatal("expected biEncPendingSig to record deferred archive fingerprint")
	}
	if biCh != nil {
		t.Fatal("expected biEncDoneCh == nil while bi-encoder build is deferred")
	}

	// 2. StartBackgroundLoops lifts deferral and launches the bi-encoder build cleanly.
	svc.StartBackgroundLoops()
	waitCtx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := svc.archive.WaitBiEncoderReady(waitCtx); err != nil {
		t.Fatalf("WaitBiEncoderReady after StartBackgroundLoops: %v", err)
	}
	if !svc.archive.BiEncoderReady() {
		t.Fatal("expected BiEncoderReady() == true after StartBackgroundLoops")
	}

	// 3. Closing a deferred service without ever calling StartBackgroundLoops must be clean.
	bgmDir2 := filepath.Join(dir, "bangumi2")
	if err := os.MkdirAll(bgmDir2, 0o700); err != nil {
		t.Fatalf("MkdirAll #2: %v", err)
	}
	seedV5ArchiveWithRelationsFixture(t, filepath.Join(bgmDir2, "bangumi-archive.db"), 5)
	svc2, err := NewServiceDeferred(store, bgmDir2, nil)
	if err != nil {
		t.Fatalf("NewServiceDeferred #2: %v", err)
	}
	if err := svc2.Close(); err != nil {
		t.Fatalf("Close before StartBackgroundLoops: %v", err)
	}
	svc2.StartBackgroundLoops()
	if svc2.archive.BiEncoderReady() {
		t.Fatal("late StartBackgroundLoops after Close must not mount bi-encoder")
	}
}
