package remotemount

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/natsort"
)

func (m *Manager) syncSuwayomi(ctx context.Context, lib database.Library) (SyncCounts, error) {
	acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
	if err != nil {
		return SyncCounts{}, err
	}
	if acct.Kind != database.RemoteAccountKindSuwayomi {
		return SyncCounts{}, database.ErrRemoteAccountKindMismatch
	}

	mangas, err := m.suwayomiFetchCatalog(ctx, acct, rt, lib.RemoteTargetID)
	if err != nil {
		return SyncCounts{}, err
	}

	desiredSeries := make([]desiredRemoteSeries, 0, len(mangas))
	for _, manga := range mangas {
		if manga.ID <= 0 {
			continue
		}
		mangaIDStr := strconv.Itoa(manga.ID)
		title := sanitizeSingleLineText(manga.Title)
		if title == "" {
			title = "Manga " + mangaIDStr
		}
		cid := PrefixSuwayomiSeries + mangaIDStr
		relPath := normalizeRelativeSeriesPath(lib.Name, "", title, mangaIDStr)

		if thumb := strings.TrimSpace(manga.ThumbnailURL); thumb != "" {
			m.putSuwayomiThumbPath(acct.ID, mangaIDStr, thumb)
		}

		chapters := slices.Clone(manga.Chapters.Nodes)
		sortSuwayomiChapters(chapters)

		books := make([]desiredRemoteBook, 0, len(chapters))
		for idx, ch := range chapters {
			if ch.ID <= 0 {
				continue
			}
			numSort := resolveSuwayomiNumberSort(ch.ChapterNumber, ch.SourceOrder, idx+1)
			uploadTime := parseFlexibleTime(string(ch.UploadDate))
			chName := formatSuwayomiChapterName(ch.Name, ch.Scanlator, ch.ChapterNumber, ch.SourceOrder)

			books = append(books, desiredRemoteBook{
				FileID:         PrefixSuwayomiBook + strconv.Itoa(ch.ID),
				ParentCID:      cid,
				Name:           chName,
				Title:          database.StripArchiveExt(chName),
				Size:           0,
				PickCode:       strconv.Itoa(ch.SourceOrder),
				SHA1:           "",
				NumberSort:     numSort,
				PageCount:      max(0, ch.PageCount),
				FileCreatedAt:  uploadTime,
				FileModifiedAt: uploadTime,
			})
		}

		desiredSeries = append(desiredSeries, desiredRemoteSeries{
			CID:           cid,
			Name:          title,
			RelativePath:  relPath,
			OneShot:       false,
			CoverRevision: strings.TrimSpace(manga.ThumbnailURL),
			Metadata:      buildSuwayomiDesiredMetadata(manga, title),
			Books:         books,
		})
	}

	commitRes, err := m.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot:        true,
		PreserveLocalScrape: true,
		SeenScanID:          "suwayomi",
		Series:              desiredSeries,
	})
	if err != nil {
		return SyncCounts{}, err
	}

	// Best-effort lightweight timestamp cursor update (never fails the completed sync).
	cursor := "synced"
	if ts, tsErr := m.suwayomiFetchLastUpdateTimestamp(ctx, acct, rt); tsErr == nil && ts > 0 {
		cursor = "ts:" + strconv.FormatInt(ts, 10)
		m.syncMu.Lock()
		m.suwLastTS[acct.ID] = ts
		m.syncMu.Unlock()
	}
	if cursor != strings.TrimSpace(lib.RemoteSyncCursor) {
		_ = m.store.UpdateLibraryRemoteCursor(ctx, lib.ID, cursor)
	}
	return commitRes.Counts, nil
}

func sortSuwayomiChapters(chapters []suwayomiChapterNode) {
	slices.SortStableFunc(chapters, func(a, b suwayomiChapterNode) int {
		aValid := !math.IsNaN(a.ChapterNumber) && !math.IsInf(a.ChapterNumber, 0) && a.ChapterNumber >= 0
		bValid := !math.IsNaN(b.ChapterNumber) && !math.IsInf(b.ChapterNumber, 0) && b.ChapterNumber >= 0
		if aValid && bValid && a.ChapterNumber != b.ChapterNumber {
			if a.ChapterNumber < b.ChapterNumber {
				return -1
			}
			return 1
		}
		if aValid != bValid {
			if aValid {
				return -1
			}
			return 1
		}
		if a.SourceOrder != b.SourceOrder {
			if a.SourceOrder < b.SourceOrder {
				return -1
			}
			return 1
		}
		if a.Name != b.Name {
			if natsort.Less(a.Name, b.Name) {
				return -1
			}
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
}

func resolveSuwayomiNumberSort(chapterNumber float64, sourceOrder, fallbackPos int) float64 {
	if !math.IsNaN(chapterNumber) && !math.IsInf(chapterNumber, 0) && chapterNumber >= 0 {
		return chapterNumber
	}
	if sourceOrder > 0 {
		return float64(sourceOrder)
	}
	return float64(max(1, fallbackPos))
}

func mapSuwayomiStatus(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "COMPLETED", "ENDED":
		return "ENDED"
	case "CANCELLED", "CANCELED", "ABANDONED":
		return "ABANDONED"
	case "ON_HIATUS", "HIATUS":
		return "HIATUS"
	default:
		return "ONGOING"
	}
}

func buildSuwayomiDesiredMetadata(manga suwayomiMangaNode, title string) desiredRemoteMetadata {
	authors := make([]database.Author, 0, 2)
	if a := sanitizeSingleLineText(manga.Author); a != "" {
		authors = append(authors, database.Author{Name: a, Role: "writer"})
	}
	if art := sanitizeSingleLineText(manga.Artist); art != "" {
		authors = append(authors, database.Author{Name: art, Role: "penciller"})
	}
	return desiredRemoteMetadata{
		HasMetadata: true,
		Title:       title,
		Summary:     strings.TrimSpace(manga.Description),
		Status:      mapSuwayomiStatus(manga.Status),
		Genres:      manga.Genre,
		Authors:     authors,
	}
}
