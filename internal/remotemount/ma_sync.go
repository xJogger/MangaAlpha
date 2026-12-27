package remotemount

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func (m *Manager) syncRemoteMA(ctx context.Context, lib database.Library) (SyncCounts, error) {
	acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
	if err != nil {
		return SyncCounts{}, err
	}
	if acct.Kind != database.RemoteAccountKindMangaAlpha {
		return SyncCounts{}, database.ErrRemoteAccountKindMismatch
	}

	const maxSnapshotRevisionRestarts = 2

	reqCursor := strings.TrimSpace(lib.RemoteSyncCursor)
	_ = parseRemoteCursor(reqCursor)

	var (
		allSeries     []maSnapshotSeries
		deletedIDs    []string
		fullSnapshot  bool
		finalCursor   string
		upstreamID    string
		snapshotRev   int64
		restarts      int
		seenCursors   = make(map[string]struct{})
		pageIteration = 0
	)

	for {
		if ctx.Err() != nil {
			return SyncCounts{}, ctx.Err()
		}
		pageIteration++
		if pageIteration > maxSnapshotPages {
			return SyncCounts{}, fmt.Errorf("remote_ma snapshot exceeded max pages (%d)", maxSnapshotPages)
		}

		snap, respInstID, err := m.maFetchSnapshotPage(ctx, acct, rt, lib.RemoteTargetID, reqCursor, defaultSnapshotLimit)
		if err != nil {
			return SyncCounts{}, err
		}
		if respInstID != "" {
			upstreamID = respInstID
		}
		if strings.TrimSpace(snap.Cursor) != "" {
			finalCursor = strings.TrimSpace(snap.Cursor)
		}

		if pageIteration == 1 {
			if upstreamID != "" && acct.RemoteInstanceID != upstreamID {
				_ = m.store.UpdateRemoteAccountInstanceID(ctx, acct.ID, upstreamID)
			}
			if snap.Unchanged {
				if finalCursor != "" && finalCursor != strings.TrimSpace(lib.RemoteSyncCursor) {
					if err := m.store.UpdateLibraryRemoteCursor(ctx, lib.ID, finalCursor); err != nil {
						return SyncCounts{}, err
					}
				}
				return m.currentLibraryCounts(ctx, lib.ID)
			}
			fullSnapshot = snap.FullSnapshot
			snapshotRev = snap.CatalogRevision
		} else {
			if snap.CursorReset {
				restarts++
				if restarts > maxSnapshotRevisionRestarts {
					return SyncCounts{}, fmt.Errorf("%w: remote_ma snapshot revision drifted repeatedly during pagination", ErrTransientUpstream)
				}
				allSeries = nil
				deletedIDs = nil
				seenCursors = make(map[string]struct{})
				fullSnapshot = snap.FullSnapshot
				snapshotRev = snap.CatalogRevision
			} else if snapshotRev > 0 && snap.CatalogRevision > 0 && snap.CatalogRevision != snapshotRev {
				restarts++
				if restarts > maxSnapshotRevisionRestarts {
					return SyncCounts{}, fmt.Errorf("%w: remote_ma snapshot revision drifted repeatedly during pagination", ErrTransientUpstream)
				}
				allSeries = nil
				deletedIDs = nil
				seenCursors = make(map[string]struct{})
				fullSnapshot = false
				snapshotRev = 0
				reqCursor = ""
				pageIteration = 0
				continue
			} else if snap.FullSnapshot {
				fullSnapshot = true
			}
		}

		allSeries = append(allSeries, snap.Series...)
		deletedIDs = append(deletedIDs, snap.DeletedSeriesIDs...)

		if !snap.HasMore {
			break
		}
		next := strings.TrimSpace(snap.NextCursor)
		if next == "" || next == reqCursor {
			return SyncCounts{}, fmt.Errorf("%w: remote_ma snapshot indicated hasMore=true without advancing nextCursor (%q)", ErrTransientUpstream, next)
		}
		if _, dup := seenCursors[next]; dup {
			return SyncCounts{}, fmt.Errorf("remote_ma snapshot pagination cursor repeated: %q", next)
		}
		seenCursors[next] = struct{}{}
		reqCursor = next
	}

	desiredSeries := make([]desiredRemoteSeries, 0, len(allSeries))
	for _, s := range allSeries {
		sid := strings.TrimSpace(s.ID)
		if sid == "" {
			continue
		}
		meta := buildRemoteMADesiredMetadata(s.Metadata)
		displayName := nonEmptyString(strings.TrimSpace(s.Name), meta.Title)
		if displayName == "" {
			displayName = sid
		}
		relPath := normalizeRelativeSeriesPath(lib.Name, s.RelativePath, displayName, sid)
		cid := PrefixRMASeries + sid

		books := make([]desiredRemoteBook, 0, len(s.Books))
		for idx, b := range s.Books {
			bid := strings.TrimSpace(b.ID)
			if bid == "" {
				continue
			}
			bName := strings.TrimSpace(b.Name)
			if bName == "" {
				bName = strings.TrimSpace(b.Title)
			}
			if bName == "" {
				bName = bid + ".cbz"
			}
			numSort := b.NumberSort
			if math.IsNaN(numSort) || math.IsInf(numSort, 0) {
				numSort = float64(idx + 1)
			}
			sha1Val := strings.TrimSpace(b.SHA1)
			if sha1Val == "" {
				sha1Val = deriveRemoteMAFallbackToken(bid, b.Size, b.UpdatedAt, b.FileModifiedAt)
			}
			books = append(books, desiredRemoteBook{
				FileID:         PrefixRMABook + bid,
				ParentCID:      cid,
				Name:           bName,
				Title:          strings.TrimSpace(b.Title),
				Size:           max(int64(0), b.Size),
				PickCode:       bid,
				SHA1:           sha1Val,
				NumberSort:     numSort,
				PageCount:      max(0, b.PageCount),
				FileCreatedAt:  parseFlexibleTime(b.FileCreatedAt),
				FileModifiedAt: parseFlexibleTime(nonEmptyString(b.FileModifiedAt, b.UpdatedAt)),
				ReadingDirHint: b.ReadingDirHint,
			})
		}

		desiredSeries = append(desiredSeries, desiredRemoteSeries{
			CID:            cid,
			Name:           displayName,
			RelativePath:   relPath,
			OneShot:        s.OneShot,
			CoverRevision:  strings.TrimSpace(s.CoverRevision),
			FileModifiedAt: parseFlexibleTime(s.UpdatedAt),
			Metadata:       meta,
			Books:          books,
		})
	}

	deletedCIDs := make([]string, 0, len(deletedIDs))
	for _, rawID := range deletedIDs {
		idVal := strings.TrimSpace(rawID)
		if idVal == "" {
			continue
		}
		if strings.HasPrefix(idVal, PrefixRMASeries) {
			deletedCIDs = append(deletedCIDs, idVal)
		} else {
			deletedCIDs = append(deletedCIDs, PrefixRMASeries+idVal)
		}
	}

	hasCustomChain, err := m.store.HasCustomLibraryMetadataSources(ctx, lib.ID)
	if err != nil {
		return SyncCounts{}, err
	}

	commitRes, err := m.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot:        fullSnapshot,
		PreserveLocalScrape: hasCustomChain,
		SeenScanID:          "remote_ma",
		Series:              desiredSeries,
		DeletedSeriesCIDs:   deletedCIDs,
	})
	if err != nil {
		return SyncCounts{}, err
	}

	if finalCursor != "" && finalCursor != strings.TrimSpace(lib.RemoteSyncCursor) {
		if err := m.store.UpdateLibraryRemoteCursor(ctx, lib.ID, finalCursor); err != nil {
			return commitRes.Counts, err
		}
	}
	return commitRes.Counts, nil
}

func (m *Manager) currentLibraryCounts(ctx context.Context, libraryID string) (SyncCounts, error) {
	var counts SyncCounts
	if err := m.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, libraryID).Scan(&counts.Series); err != nil {
		return SyncCounts{}, err
	}
	if err := m.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, libraryID).Scan(&counts.Books); err != nil {
		return SyncCounts{}, err
	}
	return counts, nil
}

func buildRemoteMADesiredMetadata(in *maSnapshotMetadata) desiredRemoteMetadata {
	if in == nil {
		return desiredRemoteMetadata{}
	}
	out := desiredRemoteMetadata{
		HasMetadata: true,
		Title:       strings.TrimSpace(in.Title),
		Summary:     strings.TrimSpace(in.Summary),
		Status:      strings.TrimSpace(in.Status),
		Publisher:   strings.TrimSpace(in.Publisher),
		Language:    strings.TrimSpace(in.Language),
		IsNSFW:      in.IsNSFW,
		Genres:      in.Genres,
		Tags:        in.Tags,
		Authors:     in.Authors,
	}
	if in.AgeRating != nil && *in.AgeRating > 0 {
		v := *in.AgeRating
		out.AgeRating = &v
	}
	if in.BgmSubjectID > 0 {
		v := in.BgmSubjectID
		out.BgmSubjectID = &v
	}
	return out
}

func deriveRemoteMAFallbackToken(remoteBookID string, size int64, updatedAt, fileModifiedAt string) string {
	stamp := strings.TrimSpace(nonEmptyString(updatedAt, fileModifiedAt))
	if stamp == "" {
		return "rma:" + remoteBookID + ":" + strconv.FormatInt(max(int64(0), size), 10)
	}
	return "rma:" + remoteBookID + ":" + strconv.FormatInt(max(int64(0), size), 10) + ":" + stamp
}
