// Derived cover caching for single-archive virtual chapters, reusing the
// generational derived/e<epoch>/vc/ cache with zero implicit archive unpacking.
// INVARIANT(§5.17)

package thumbnail

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
)

const virtualChapterDerivedBucket = "vc"

func virtualChapterDerivedKey(parent database.Book, startPage int) string {
	return hashDerivedKey("vc", parent.ID, archive.BookVersion(parent), strconv.Itoa(startPage))
}

// GetCachedVirtualChapterThumbnail returns an already-derived virtual chapter cover
// from the active generational derived cache without touching any archive file.
func (s *Service) GetCachedVirtualChapterThumbnail(parent database.Book, startPage int) (Data, bool) {
	if s == nil || parent.ID == "" || startPage < 1 {
		return Data{}, false
	}
	return s.getDerivedCachedOnly(virtualChapterDerivedBucket, virtualChapterDerivedKey(parent, startPage))
}

// DeriveVirtualChapterThumbnail validates raw page bytes, derives a JPEG thumbnail
// at the active cover preset, and persists it in derived/e<epoch>/vc/ atomically.
func (s *Service) DeriveVirtualChapterThumbnail(ctx context.Context, parent database.Book, startPage int, pageBytes []byte) (Data, error) {
	if s == nil || parent.ID == "" || startPage < 1 || len(pageBytes) == 0 {
		return Data{}, ErrInvalidCoverImage
	}
	key := virtualChapterDerivedKey(parent, startPage)
	data, err := s.deriveCover(ctx, virtualChapterDerivedBucket, key, pageBytes)
	if err != nil {
		return Data{}, err
	}
	// If deriveCover passed a small JPEG through without writing disk, persist it so
	// future GET /books/{vc_id}/thumbnail calls hit disk even after page cache eviction.
	s.persistSmallVirtualChapterDerived(key, data.Bytes)
	return data, nil
}

func (s *Service) persistSmallVirtualChapterDerived(key string, jpegBytes []byte) {
	if s == nil || s.derivedDir == "" || len(jpegBytes) == 0 || s.serviceClosing() {
		return
	}
	_, epoch, dirName := s.activeDerivedTarget()
	dst := s.derivedFilePath(dirName, virtualChapterDerivedBucket, key)
	if info, err := os.Stat(dst); err == nil && !info.IsDir() && info.Size() > 0 {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return
	}
	if _, curEpoch, _ := s.activeDerivedTarget(); curEpoch != epoch || s.serviceClosing() {
		return
	}
	if err := writeAtomic(dst, jpegBytes); err != nil {
		return
	}
	s.recordDerivedWrite(dirName, false, 0, int64(len(jpegBytes)))
}

// MaybeGenerateVirtualChapterThumbnail asynchronously derives and caches a virtual chapter's
// cover from page bytes that were already read for the user (zero extra archive I/O).
func (s *Service) MaybeGenerateVirtualChapterThumbnail(parent database.Book, startPage int, pageBytes []byte) {
	if s == nil || parent.ID == "" || startPage < 1 || len(pageBytes) == 0 {
		return
	}
	key := "vc\x00" + parent.ID + "\x00" + archive.BookVersion(parent) + "\x00" + strconv.Itoa(startPage)
	if !s.claim(key) {
		return
	}
	rawCopy := append([]byte(nil), pageBytes...)
	go func() {
		defer s.inflightWG.Done()
		defer s.release(key)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := s.DeriveVirtualChapterThumbnail(ctx, parent, startPage, rawCopy); err != nil && s.logger != nil {
			s.logger.Warn("could not cache virtual chapter thumbnail", "book", parent.ID, "start_page", startPage)
		}
	}()
}
