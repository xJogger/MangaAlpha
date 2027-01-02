// Single-page favorites coordinate translation for single-archive virtual chapters:
// persists against the parent physical book's absolute page so delete-detach and live NSFW
// guarantees remain intact with zero schema changes to user_page_favorites.
// INVARIANT(§5.17)

package pagefavorites

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// ListVirtualChapterFavorites lists the caller's saved favorites falling within target's page span,
// translating page numbers back to 1-based chapter-relative coordinates.
func (s *Service) ListVirtualChapterFavorites(
	ctx context.Context,
	target database.VirtualChapterWithParent,
) ([]database.PageFavorite, error) {
	userID := database.UserIDFromContext(ctx)
	all, err := s.store.ListBookPageFavorites(ctx, userID, target.Parent.ID)
	if err != nil {
		return nil, err
	}
	start := target.Chapter.StartPage
	end := start + target.Chapter.PageCount - 1
	out := make([]database.PageFavorite, 0)
	for _, item := range all {
		if item.PageNumber < start || item.PageNumber > end {
			continue
		}
		item.PageNumber = item.PageNumber - start + 1
		item.BookPublicID = target.Chapter.ID
		out = append(out, item)
	}
	return out, nil
}

// CreateForVirtualChapter saves a page favorite for chapter-relative relPageNumber by mapping
// it to the parent archive's absolute page and labeling the snapshot with the chapter title.
func (s *Service) CreateForVirtualChapter(
	ctx context.Context,
	target database.VirtualChapterWithParent,
	relPageNumber int,
	cropPtr *[4]float64,
) (database.PageFavorite, bool, error) {
	if relPageNumber < 1 || relPageNumber > target.Chapter.PageCount {
		return database.PageFavorite{}, false, ErrPageOutOfRange
	}
	crop, err := NormalizeCrop(cropPtr)
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	series, err := s.store.SeriesByID(ctx, target.Parent.SeriesID)
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	absPage := target.Chapter.StartPage + relPageNumber - 1
	userID := database.UserIDFromContext(ctx)
	if existing, ok, err := s.store.FindPageFavoriteBySlot(ctx, userID, target.Parent.ID, absPage, crop); err != nil {
		return database.PageFavorite{}, false, err
	} else if ok {
		existing.SourceAvailable = true
		existing.BookPublicID = target.Chapter.ID
		existing.SeriesPublicID = series.PublicID()
		existing.PageNumber = relPageNumber
		if chTitle := strings.TrimSpace(target.Chapter.Title); chTitle != "" {
			existing.BookTitle = chTitle
		}
		if chNum := strings.TrimSpace(target.Chapter.NumberLabel); chNum != "" {
			existing.BookNumberLabel = chNum
		}
		return existing, false, nil
	}
	if s.archive == nil {
		return database.PageFavorite{}, false, errors.New("archive service unavailable")
	}
	pageData, err := s.archive.ReadPage(database.WithOptionalCacheWrites(ctx, s.logger), target.Parent, absPage)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return database.PageFavorite{}, false, ErrPageOutOfRange
		}
		return database.PageFavorite{}, false, err
	}
	if len(pageData.Data) == 0 {
		return database.PageFavorite{}, false, ErrInvalidImage
	}
	if len(pageData.Data) > MaxPageFavoriteImageBytes {
		return database.PageFavorite{}, false, ErrImageTooLarge
	}
	prepared, err := s.prepareAssetsBounded(ctx, pageData.Data)
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	fav := s.buildFavoriteRecord(ctx, userID, target.Parent, series, absPage, crop, prepared)
	if chTitle := strings.TrimSpace(target.Chapter.Title); chTitle != "" {
		fav.BookTitle = chTitle
	}
	if chNum := strings.TrimSpace(target.Chapter.NumberLabel); chNum != "" {
		fav.BookNumberLabel = chNum
	}
	saved, created, err := s.persistFavoriteAtomic(ctx, fav, pageData.Data, prepared.thumbBytes, target.Chapter.ID, series.PublicID())
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	saved.BookPublicID = target.Chapter.ID
	saved.PageNumber = relPageNumber
	return saved, created, nil
}

// DeleteForVirtualChapterPage removes the full-page favorite corresponding to chapter-relative relPageNumber.
func (s *Service) DeleteForVirtualChapterPage(
	ctx context.Context,
	target database.VirtualChapterWithParent,
	relPageNumber int,
) (bool, error) {
	if relPageNumber < 1 || relPageNumber > target.Chapter.PageCount {
		return false, ErrPageOutOfRange
	}
	absPage := target.Chapter.StartPage + relPageNumber - 1
	userID := database.UserIDFromContext(ctx)
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	deleted, orphanImg, orphanThumb, err := s.store.DeletePageFavoriteByBookPage(ctx, userID, target.Parent.ID, absPage, DefaultFullPageCrop)
	if err != nil || !deleted {
		return deleted, err
	}
	s.removeOrphanAssetLocked(orphanImg)
	s.removeOrphanAssetLocked(orphanThumb)
	return true, nil
}
