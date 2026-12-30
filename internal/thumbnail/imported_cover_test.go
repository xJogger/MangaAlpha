package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

func TestLargeImportedJPEGUsesDiskDerivative(t *testing.T) {
	service := newImportedCoverTestService(t)
	defer service.Close()
	ref, raw := writeImportedJPEG(t, service, 800)
	original, _ := importedcover.Path(service.importedCoversDir, ref)
	var group sync.WaitGroup
	results := make([]Data, 8)
	for i := range results {
		group.Go(func() { results[i] = service.importedCover(t.Context(), ref) })
	}
	group.Wait()
	_, _, dirName := service.activeDerivedTarget()
	path := service.derivedFilePath(dirName, "imported", hashDerivedKey("imported", ref))
	cached, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if result.MediaType != "image/jpeg" || !bytes.Equal(result.Bytes, cached) {
			t.Fatal("concurrent requests did not receive the same JPEG")
		}
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(cached))
	if err != nil || cfg.Width != 300 || cfg.Height != 600 || len(cached) >= len(raw) {
		t.Fatalf("derivative is %dx%d, %d bytes; original is %d bytes, decode error %v",
			cfg.Width, cfg.Height, len(cached), len(raw), err)
	}
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if data := service.importedCover(t.Context(), ref); !bytes.Equal(data.Bytes, cached) {
		t.Fatal("disk cache miss")
	}
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(stamp) {
		t.Fatal("cache hit rewrote the derived cover")
	}
	if data, err := os.ReadFile(original); err != nil || !bytes.Equal(data, raw) {
		t.Fatal("original imported cover changed")
	}
}

func newImportedCoverTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "covers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	service, err := New(store, filepath.Join(dir, "thumbnails"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func writeImportedJPEG(t *testing.T, service *Service, width int) (string, []byte) {
	t.Helper()
	imageData := image.NewRGBA(image.Rect(0, 0, width, 1600))
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, imageData, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	ref := fmt.Sprintf("%x.jpg", sha256.Sum256(raw.Bytes()))
	original, _ := importedcover.Path(service.importedCoversDir, ref)
	if err := os.MkdirAll(filepath.Dir(original), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return ref, raw.Bytes()
}

func TestColdImportedCoversRespectGenerationLimitAndCancellation(t *testing.T) {
	service := newImportedCoverTestService(t)
	defer service.Close()
	slots := cap(service.derivedSem)
	if slots < 2 || slots > 4 {
		t.Fatalf("unexpected cold generation limit: %d", slots)
	}
	refs := make([]string, slots+2)
	for i := range refs {
		refs[i], _ = writeImportedJPEG(t, service, 800+i)
	}
	for range slots {
		service.derivedSem <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _, dirName := service.activeDerivedTarget()
	key0 := hashDerivedKey("imported", refs[0])
	path := service.derivedFilePath(dirName, "imported", key0)
	raw0, _, err := importedcover.Read(service.importedCoversDir, refs[0])
	if err != nil {
		t.Fatal(err)
	}
	if data, err := service.deriveCover(ctx, "imported", key0, raw0); len(data.Bytes) != 0 || err != context.DeadlineExceeded {
		t.Fatalf("cold generation proceeded while all slots were occupied: len=%d err=%v", len(data.Bytes), err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("canceled request left a derivative: %v", err)
	}

	var group sync.WaitGroup
	results := make([]Data, len(refs))
	for i, ref := range refs {
		group.Go(func() { results[i] = service.importedCover(t.Context(), ref) })
	}
	for range slots {
		<-service.derivedSem
	}
	group.Wait()
	for i, ref := range refs {
		path := service.derivedFilePath(dirName, "imported", hashDerivedKey("imported", ref))
		cached, err := os.ReadFile(path)
		if err != nil || results[i].MediaType != "image/jpeg" || !bytes.Equal(cached, results[i].Bytes) {
			t.Fatalf("cover %d did not produce a disk derivative: %v", i, err)
		}
	}
}
