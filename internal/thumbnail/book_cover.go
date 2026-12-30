package thumbnail

// INVARIANT(§2.8)

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
)

const maxCustomBookCoverSize = 10 << 20

type VolumeMatchBook struct {
	BookID string
	Name   string
	Number string
}

type VolumeMatchResult struct {
	BookID          string
	SubjectID       int64
	ParentSubjectID int64
	CoverURL        string
	NSFW            bool
	NSFWKnown       bool
}

// TankobonMatcher aligns local volume names with a series' Bangumi volumes.
type TankobonMatcher func(context.Context, database.Series, database.SeriesMetadata, []VolumeMatchBook, bool) ([]VolumeMatchResult, error)

func (s *Service) SetTankobonMatcher(matcher TankobonMatcher) {
	s.externalMu.Lock()
	defer s.externalMu.Unlock()
	s.tankobonMatcher = matcher
}

func (s *Service) MatchTankobons(ctx context.Context, series database.Series, meta database.SeriesMetadata, books []VolumeMatchBook, allowLive bool) ([]VolumeMatchResult, error) {
	s.externalMu.RLock()
	matcher := s.tankobonMatcher
	s.externalMu.RUnlock()
	if matcher == nil || meta.BgmSubjectID == nil || *meta.BgmSubjectID <= 0 || len(books) == 0 {
		return nil, nil
	}
	return matcher(ctx, series, meta, books, allowLive)
}

type bookCoverCandidate struct {
	book    database.Book
	meta    database.BookMetadata
	allowed bool
}

func (s *Service) bookCoverCandidates(ctx context.Context, book database.Book) ([]bookCoverCandidate, error) {
	meta, _, err := s.store.BookMetadataByID(ctx, book.ID)
	sources, _, sourceErr := s.store.UnionBookSourceBooks(ctx, book.ID)
	if err != nil && len(sources) == 0 {
		return nil, err
	}
	if sourceErr != nil {
		return nil, sourceErr
	}
	out := []bookCoverCandidate{{book, meta, true}}
	if len(sources) == 0 {
		return out, nil
	}
	scope, scoped := database.UserScopeFromContext(ctx)
	for _, source := range sources {
		var enabled, nsfw bool
		err := s.store.DB().QueryRowContext(ctx, `
SELECT l.enabled,coalesce(sm.is_nsfw,0) FROM libraries l
LEFT JOIN series_metadata sm ON sm.series_id=? WHERE l.id=?`, source.SeriesID, source.LibraryID).Scan(&enabled, &nsfw)
		if err != nil || !enabled || (nsfw && !s.store.ShowNSFW(ctx)) {
			continue
		}
		var sourceMeta database.BookMetadata
		allowed := !scoped || scope.AllowsLibrary(source.LibraryID)
		if allowed {
			sourceMeta, _, _ = s.store.BookMetadataByID(ctx, source.ID)
		}
		out = append(out, bookCoverCandidate{source, sourceMeta, allowed})
	}
	return out, nil
}

// GetBookCoverForThumbnail returns ErrCoverWarming if the ordered lookup is still running.
func (s *Service) GetBookCoverForThumbnail(ctx context.Context, bookID string) (Data, bool, error) {
	return s.waitForThumbnailWithMeta(ctx, "book", bookID, func(ctx context.Context) (Data, bool, error) {
		return s.GetBookCover(ctx, bookID)
	})
}

// GetBookCover resolves a visible book's cover using metadata and image caches.
func (s *Service) GetBookCover(ctx context.Context, bookID string) (Data, bool, error) {
	s.externalMu.RLock()
	external := s.bookExternalFetcher
	s.externalMu.RUnlock()
	hit, err := (bookCoverResolver{Service: s, external: external}).resolve(ctx, bookID)
	return hit.Data, hit.source != "", err
}

type bookCoverHit struct {
	Data
	source, sourceID string
}

type bookCoverResolver struct {
	*Service
	external  BookExternalCoverFetcher
	cacheOnly bool
}

type EffectiveBookCover struct {
	Source string `json:"effectiveCoverSource"`
	Label  string `json:"effectiveCoverLabel"`
}

// ResolveEffectiveBookCover reports the custom binding or the first available
// fallback in rendering order, without downloading images.
func (s *Service) ResolveEffectiveBookCover(ctx context.Context, bookID string, cachedExternal BookExternalCoverFetcher) (EffectiveBookCover, error) {
	s.externalMu.RLock()
	externalConfigured := s.bookExternalFetcher != nil
	s.externalMu.RUnlock()
	if !externalConfigured {
		cachedExternal = nil
	}
	hit, err := (bookCoverResolver{Service: s, external: cachedExternal, cacheOnly: true}).resolve(ctx, bookID)
	if err != nil {
		return EffectiveBookCover{}, err
	}
	label := map[string]string{
		"custom":  "自定义封面",
		"ext":     "离线库封面",
		"bangumi": "Bangumi 单卷封面",
		"book":    "归档首页（已缓存）",
		"remote":  "远端书库封面",
	}[hit.source]
	if hit.source == "" {
		return EffectiveBookCover{Source: "placeholder", Label: "默认占位图"}, nil
	}
	scope, scoped := database.UserScopeFromContext(ctx)
	if hit.source == "ext" && hit.sourceID != "" && (!scoped || scope.IsAdmin) {
		if source, err := s.store.GetMetadataSource(ctx, hit.sourceID); err == nil && source.Name != "" {
			label += "（" + source.Name + "）"
		}
	}
	return EffectiveBookCover{Source: hit.source, Label: label}, nil
}

func (s bookCoverResolver) resolve(ctx context.Context, bookID string) (bookCoverHit, error) {
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return bookCoverHit{}, err
	}
	bookID = book.ID
	if _, scoped := database.UserScopeFromContext(ctx); !scoped {
		ctx = database.WithUserScope(ctx, database.UserScope{
			UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: s.store.ShowNSFW(ctx),
		})
	}
	candidates, err := s.bookCoverCandidates(ctx, book)
	if err != nil {
		return bookCoverHit{}, err
	}
	for _, item := range candidates {
		if !item.allowed {
			continue
		}
		if s.cacheOnly && (item.meta.CustomCoverPath != "" || item.meta.CustomCoverURL != "") {
			return s.visibleBookCover(ctx, bookID, bookCoverHit{source: "custom"})
		}
		if data := s.fetchBookUserCover(ctx, item.book, item.meta, "custom"); len(data.Bytes) > 0 {
			return s.visibleBookCover(ctx, bookID, data)
		}
	}
	mode := strings.ToLower(strings.TrimSpace(candidates[0].meta.CoverSource))
	if isExplicitLocalCoverMode(mode) {
		mode = database.CoverSourceBook
	}
	if mode == "external" {
		mode = "ext"
	}
	localChecked := false
	if mode == "" || mode == database.CoverSourceAuto {
		if policy, pErr := s.store.EffectiveLibraryCoverPolicy(ctx, book.LibraryID); pErr == nil && policy == database.CoverPolicyLocalFirst {
			localChecked = true
			for _, item := range candidates {
				data, ok, rErr := s.readBookThumbnail(ctx, item.book)
				if rErr != nil {
					return bookCoverHit{}, rErr
				}
				if ok {
					return s.visibleBookCover(ctx, bookID, bookCoverHit{Data: data, source: "book"})
				}
			}
		}
	}
	if mode != database.CoverSourceBook {
		memberBangumi := !database.ProtectedBookMatch(candidates[0].meta.MatchOrigin)
		var hasOwnChain bool
		for i, item := range candidates {
			if !item.allowed {
				continue
			}
			var members []bookCoverCandidate
			if i == 0 && mode != database.CoverSourceBangumi {
				members = candidates[1:]
			}
			cover, hasChain := s.resolveBookMetadataCover(ctx, item, mode, members, i == 0 || memberBangumi, memberBangumi)
			if i == 0 {
				hasOwnChain = hasChain
			}
			if len(cover.Bytes) > 0 {
				return s.visibleBookCover(ctx, bookID, cover)
			}
		}
		if !hasOwnChain && (mode == "" || mode == database.CoverSourceAuto || mode == database.CoverSourceBangumi) && candidates[0].meta.BgmSubjectID <= 0 {
			if hit := s.matchBookCover(ctx, book, candidates[0].meta); len(hit.Bytes) > 0 {
				return s.visibleBookCover(ctx, bookID, hit)
			}
		}
	}
	if !localChecked {
		for _, item := range candidates {
			data, ok, err := s.readBookThumbnail(ctx, item.book)
			if err != nil {
				return bookCoverHit{}, err
			}
			if ok {
				return s.visibleBookCover(ctx, bookID, bookCoverHit{Data: data, source: "book"})
			}
		}
	}
	if hit, vErr := s.resolveVirtualBookCover(ctx, candidates, s.cacheOnly); vErr != nil {
		return bookCoverHit{}, vErr
	} else if hit.source != "" {
		return s.visibleBookCover(ctx, bookID, hit)
	}

	if err := ctx.Err(); err != nil {
		return bookCoverHit{}, err
	}
	return bookCoverHit{}, nil
}

func (s bookCoverResolver) resolveBookMetadataCover(ctx context.Context, item bookCoverCandidate, mode string, members []bookCoverCandidate, allowBangumi, memberBangumi bool) (bookCoverHit, bool) {
	candidates, err := s.store.ListBookCoverCandidates(ctx, item.book.ID)
	if err != nil {
		return bookCoverHit{}, true
	}
	if !allowBangumi {
		candidates = slices.DeleteFunc(candidates, func(c database.BookCoverCandidate) bool {
			return c.CoverKind == database.CoverKindBangumi
		})
	}
	var chain []database.LibraryMetadataSource
	chainLoaded := false
	higherChain := func(rank int) []database.LibraryMetadataSource {
		if !chainLoaded {
			chain, _ = s.store.ListLibraryMetadataSources(ctx, item.book.LibraryID)
			if len(chain) == 0 {
				if defIDs, dErr := s.store.GetDefaultMetadataChain(ctx); dErr == nil {
					for idx, cid := range defIDs {
						chain = append(chain, database.LibraryMetadataSource{
							LibraryID: item.book.LibraryID,
							SourceID:  cid,
							Priority:  idx + 1,
							Enabled:   true,
						})
					}
				}
			}
			chainLoaded = true
		}
		return chain[:min(len(chain), rank)]
	}
	// A backfilled Bangumi candidate can be the first chain row for a book
	// whose older external cover is still stored in book_metadata.
	if len(candidates) > 0 && candidates[0].CoverKind == database.CoverKindBangumi && candidates[0].RankOrder > 0 &&
		mode != database.CoverSourceBangumi && item.meta.ExtSourceID != "" && item.meta.ExtCoverURL != "" {
		if data := s.fetchLegacyBookCoverInChain(ctx, item, higherChain(candidates[0].RankOrder)); len(data.Bytes) > 0 {
			return data, true
		}
	}
	preferred := func(c database.BookCoverCandidate) bool {
		switch mode {
		case database.CoverSourceBangumi:
			return c.CoverKind == database.CoverKindBangumi
		case "ext":
			return c.CoverKind != database.CoverKindBangumi
		default:
			return true
		}
	}
	fetchCandidate := func(c database.BookCoverCandidate) bookCoverHit {
		if !s.coverRatingAllowed(ctx, c.IsNSFW, c.NSFWKnown) {
			return bookCoverHit{}
		}
		// Check higher-priority member covers before loading a lower-priority union cover.
		if len(members) > 0 && c.RankOrder > 0 {
			if data := s.fetchHigherMemberBookCover(ctx, members, higherChain(c.RankOrder), c.RankOrder, mode, memberBangumi); len(data.Bytes) > 0 {
				return data
			}
		}
		return s.fetchRankedBookCover(ctx, c)
	}
	for _, c := range candidates {
		if preferred(c) {
			if data := fetchCandidate(c); len(data.Bytes) > 0 {
				return data, true
			}
		}
	}
	if len(candidates) == 0 {
		if mode != database.CoverSourceBangumi {
			if data := s.fetchBookUserCover(ctx, item.book, item.meta, "ext"); len(data.Bytes) > 0 {
				return data, false
			}
		}
		if allowBangumi && item.meta.BgmSubjectID > 0 {
			if data := s.loadBangumi(ctx, item.meta); len(data.Bytes) > 0 {
				return data, false
			}
		}
	}
	for _, c := range candidates {
		if !preferred(c) {
			if data := fetchCandidate(c); len(data.Bytes) > 0 {
				return data, true
			}
		}
	}
	return bookCoverHit{}, len(candidates) > 0
}

func (s bookCoverResolver) fetchLegacyBookCoverInChain(ctx context.Context, item bookCoverCandidate, chain []database.LibraryMetadataSource) bookCoverHit {
	if item.meta.ExtSourceID == "" || item.meta.ExtCoverURL == "" {
		return bookCoverHit{}
	}
	for _, link := range chain {
		if link.SourceID == "bangumi" || link.SourceKind == "bangumi_archive" {
			break
		}
		if link.SourceID == item.meta.ExtSourceID && link.Enabled && link.SourceEnabled {
			return s.fetchBookUserCover(ctx, item.book, item.meta, "ext")
		}
	}
	return bookCoverHit{}
}

func (s bookCoverResolver) fetchHigherMemberBookCover(ctx context.Context, members []bookCoverCandidate, chain []database.LibraryMetadataSource, rank int, mode string, allowBangumi bool) bookCoverHit {
	for _, member := range members {
		if !member.allowed {
			continue
		}
		covers, err := s.store.ListBookCoverCandidates(ctx, member.book.ID)
		if err != nil {
			continue
		}
		for _, c := range covers {
			if ((mode == "ext" || !allowBangumi) && c.CoverKind == database.CoverKindBangumi) ||
				!s.coverRatingAllowed(ctx, c.IsNSFW, c.NSFWKnown) {
				continue
			}
			if c.RankOrder < rank || slices.ContainsFunc(chain, func(link database.LibraryMetadataSource) bool {
				return link.SourceID == c.SourceID
			}) {
				if data := s.fetchRankedBookCover(ctx, c); len(data.Bytes) > 0 {
					return data
				}
			}
		}
		if data := s.fetchLegacyBookCoverInChain(ctx, member, chain); len(data.Bytes) > 0 {
			return data
		}
	}
	return bookCoverHit{}
}

func (s bookCoverResolver) fetchRankedBookCover(ctx context.Context, c database.BookCoverCandidate) bookCoverHit {
	switch c.CoverKind {
	case database.CoverKindImportedFile:
		return bookCoverHit{Data: s.importedCover(ctx, c.CoverRef), source: "ext", sourceID: c.SourceID}
	case database.CoverKindBangumi:
		id, _ := strconv.ParseInt(c.EntryID, 10, 64)
		if id > 0 {
			return s.loadBangumi(ctx, database.BookMetadata{BgmSubjectID: id, BgmCoverURL: c.CoverRef, BgmIsNSFW: c.IsNSFW || !c.NSFWKnown})
		}
	case database.CoverKindHTTPURL:
		return s.fetchExternalBookCover(ctx, c.SourceID, c.EntryID, c.SeriesEntryID, c.CoverRef)
	}
	return bookCoverHit{}
}

func (s bookCoverResolver) visibleBookCover(ctx context.Context, id string, data bookCoverHit) (bookCoverHit, error) {
	if _, err := s.store.BookByID(ctx, id); err != nil {
		return bookCoverHit{}, err
	}
	return data, nil
}

func (s bookCoverResolver) fetchBookUserCover(ctx context.Context, book database.Book, m database.BookMetadata, source string) bookCoverHit {
	var sourceID, entryID, parentEntryID, coverURL string
	switch source {
	case "custom":
		if m.CustomCoverPath != "" && filepath.Base(m.CustomCoverPath) == m.CustomCoverPath {
			path := filepath.Join(s.bookCoverDir, m.CustomCoverPath)
			s.bookCoverMu.RLock()
			raw, err := os.ReadFile(path)
			s.bookCoverMu.RUnlock()
			if err == nil && len(raw) > 0 {
				if s.cacheOnly {
					return bookCoverHit{Data: Data{Bytes: raw, MediaType: detectImageMediaType(raw)}, source: "custom"}
				}
				if derived, dErr := s.deriveCover(ctx, "custom", hashDerivedKeyWithBytes("custom:"+m.CustomCoverPath, raw), raw); dErr == nil && len(derived.Bytes) > 0 {
					return bookCoverHit{Data: derived, source: "custom"}
				}
			}
		}
		entryID, coverURL = book.ID, m.CustomCoverURL
	case "ext":
		sourceID, entryID, coverURL = m.ExtSourceID, m.ExtEntryID, m.ExtCoverURL
		if sourceID != "" && coverURL != "" {
			_ = s.store.DB().QueryRowContext(ctx, `
SELECT ext_entry_id FROM series_metadata WHERE series_id=? AND ext_source_id=?`, book.SeriesID, sourceID).Scan(&parentEntryID)
		}
	}
	hit := s.fetchExternalBookCover(ctx, sourceID, entryID, parentEntryID, coverURL)
	hit.source = source
	return hit
}

func (s bookCoverResolver) fetchExternalBookCover(ctx context.Context, sourceID, entryID, parentEntryID, coverURL string) bookCoverHit {
	if s.external != nil && coverURL != "" {
		if raw, mediaType, err := s.external(ctx, sourceID, entryID, parentEntryID, coverURL); err == nil && len(raw) > 0 {
			if s.cacheOnly {
				return bookCoverHit{Data: Data{Bytes: raw, MediaType: mediaType}, source: "ext", sourceID: sourceID}
			}
			if derived, dErr := s.deriveCover(ctx, "extmeta", hashDerivedKeyWithBytes("extbook:"+sourceID+":"+entryID, raw), raw); dErr == nil && len(derived.Bytes) > 0 {
				return bookCoverHit{Data: derived, source: "ext", sourceID: sourceID}
			}
		}
	}
	return bookCoverHit{}
}

func (s bookCoverResolver) loadBangumi(ctx context.Context, meta database.BookMetadata) bookCoverHit {
	var data Data
	if s.cacheOnly {
		showNSFW := s.store.ShowNSFW(ctx)
		if !meta.BgmIsNSFW || showNSFW {
			if s.hasCachedBangumiCover(meta.BgmSubjectID, !showNSFW || !meta.BgmIsNSFW) {
				data = Data{Bytes: []byte{1}, MediaType: "image/jpeg"}
			}
		}
	} else {
		data, _ = s.getBookBangumiCover(ctx, meta)
	}
	return bookCoverHit{Data: data, source: "bangumi"}
}

func (s *Service) cachedBookMatch(bookID string, parentSubjectID int64) (VolumeMatchResult, bool) {
	if s == nil {
		return VolumeMatchResult{}, false
	}
	s.bookMatchMu.RLock()
	match, ok := s.bookMatchCache[bookID]
	s.bookMatchMu.RUnlock()
	if !ok || match.SubjectID <= 0 || (parentSubjectID > 0 && match.ParentSubjectID != 0 && match.ParentSubjectID != parentSubjectID) {
		return VolumeMatchResult{}, false
	}
	return match, true
}

func (s *Service) storeBookMatch(bookID string, match VolumeMatchResult) {
	if s == nil || bookID == "" || match.SubjectID <= 0 {
		return
	}
	s.bookMatchMu.Lock()
	defer s.bookMatchMu.Unlock()
	if s.bookMatchCache == nil {
		s.bookMatchCache = make(map[string]VolumeMatchResult)
	}
	if len(s.bookMatchCache) >= maxBookMatchCache {
		clear(s.bookMatchCache)
	}
	s.bookMatchCache[bookID] = match
}

func (s bookCoverResolver) matchBookCover(ctx context.Context, book database.Book, meta database.BookMetadata) bookCoverHit {
	if database.ProtectedBookMatch(meta.MatchOrigin) {
		return bookCoverHit{}
	}
	match, ok := s.lookupOrFindBookCoverMatch(ctx, book, meta)
	if !ok || !match.NSFWKnown {
		return bookCoverHit{}
	}
	if match.NSFW && !s.store.ShowNSFW(ctx) {
		return bookCoverHit{}
	}
	// Read-only book thumbnail requests must never mutate book_metadata or bump shelf_revision.catalog.
	// Cache the verified match in memory and fetch only the cover image file to disk.
	if !s.cacheOnly {
		s.storeBookMatch(book.ID, match)
	}
	return s.loadBangumi(ctx, database.BookMetadata{
		BgmSubjectID: match.SubjectID,
		BgmCoverURL:  match.CoverURL,
		BgmIsNSFW:    match.NSFW,
	})
}

func (s *Service) hasBookMatchCached(bookID string) bool {
	if s == nil {
		return false
	}
	s.bookMatchMu.RLock()
	match, ok := s.bookMatchCache[bookID]
	s.bookMatchMu.RUnlock()
	return ok && match.SubjectID > 0
}

func (s *Service) hasTankobonMatcher() bool {
	if s == nil {
		return false
	}
	s.externalMu.RLock()
	ok := s.tankobonMatcher != nil
	s.externalMu.RUnlock()
	return ok
}

func (s *Service) lookupOrFindBookCoverMatch(ctx context.Context, book database.Book, meta database.BookMetadata) (VolumeMatchResult, bool) {
	hasCached := s.hasBookMatchCached(book.ID)
	hasMatcher := s.hasTankobonMatcher()
	if !hasCached && !hasMatcher {
		return VolumeMatchResult{}, false
	}
	series, err := s.store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		return VolumeMatchResult{}, false
	}
	seriesMeta, err := s.store.SeriesMetadataByID(ctx, series)
	if err != nil || seriesMeta.BgmSubjectID == nil || *seriesMeta.BgmSubjectID <= 0 {
		return VolumeMatchResult{}, false
	}
	if cached, ok := s.cachedBookMatch(book.ID, *seriesMeta.BgmSubjectID); ok {
		return cached, true
	}
	if !hasMatcher {
		return VolumeMatchResult{}, false
	}
	return s.findBookCoverMatchWithSeries(ctx, book, meta, series, seriesMeta)
}

func (s *Service) findBookCoverMatch(ctx context.Context, book database.Book, meta database.BookMetadata) (VolumeMatchResult, bool) {
	if !s.hasTankobonMatcher() || database.ProtectedBookMatch(meta.MatchOrigin) {
		return VolumeMatchResult{}, false
	}
	series, err := s.store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		return VolumeMatchResult{}, false
	}
	seriesMeta, err := s.store.SeriesMetadataByID(ctx, series)
	if err != nil || seriesMeta.BgmSubjectID == nil || *seriesMeta.BgmSubjectID <= 0 {
		return VolumeMatchResult{}, false
	}
	return s.findBookCoverMatchWithSeries(ctx, book, meta, series, seriesMeta)
}

func (s *Service) findBookCoverMatchWithSeries(ctx context.Context, book database.Book, meta database.BookMetadata, series database.Series, seriesMeta database.SeriesMetadata) (VolumeMatchResult, bool) {
	if database.ProtectedBookMatch(meta.MatchOrigin) {
		return VolumeMatchResult{}, false
	}
	rows, err := s.store.DB().QueryContext(ctx, `
SELECT b.id,b.name,coalesce(m.number,'') FROM books b
LEFT JOIN book_metadata m ON m.book_id=b.id WHERE b.series_id=?`, series.ID)
	if err != nil {
		return VolumeMatchResult{}, false
	}
	defer rows.Close()
	var volumes []VolumeMatchBook
	for rows.Next() {
		var volume VolumeMatchBook
		if err := rows.Scan(&volume.BookID, &volume.Name, &volume.Number); err != nil {
			return VolumeMatchResult{}, false
		}
		volumes = append(volumes, volume)
	}
	if rows.Err() != nil {
		return VolumeMatchResult{}, false
	}
	rows.Close()
	matches, err := s.MatchTankobons(ctx, series, seriesMeta, volumes, false)
	if err != nil {
		return VolumeMatchResult{}, false
	}
	for _, match := range matches {
		if match.BookID == book.ID && match.NSFWKnown && match.SubjectID > 0 {
			return match, true
		}
	}
	return VolumeMatchResult{}, false
}

// CacheBookBangumiCover resolves an existing binding or an eligible new match.
func (s *Service) CacheBookBangumiCover(ctx context.Context, bookID string, meta database.BookMetadata, match *VolumeMatchResult, force bool) (Data, bool, error) {
	if match != nil && match.SubjectID > 0 && !database.ProtectedBookMatch(meta.MatchOrigin) && (meta.BgmSubjectID == 0 || force) {
		if !match.NSFWKnown {
			if !s.store.ShowNSFW(ctx) {
				return Data{}, false, nil
			}
			path := filepath.Join(s.bookBgmDir, fmt.Sprintf("bgm_%d_unverified.jpg", match.SubjectID))
			cached := len(s.readBangumiCover(path, !s.store.ShowNSFW(ctx))) > 0
			data, err := s.fetchBangumiCover(ctx, match.SubjectID, match.CoverURL, path, match.NSFW, false)
			return data, !cached && len(data.Bytes) > 0, err
		}
		if match.NSFW && !s.store.ShowNSFW(ctx) {
			return Data{}, false, nil
		}
		if meta.BgmSubjectID != match.SubjectID || meta.BgmCoverURL != match.CoverURL || meta.BgmIsNSFW != match.NSFW ||
			(meta.MatchOrigin == "" && meta.ExtEntryID == "") {
			var err error
			meta, err = s.bindBookBangumiCover(ctx, bookID, meta.BgmSubjectID, *match, force)
			if err != nil {
				return Data{}, false, err
			}
		}
	}
	if meta.BgmSubjectID <= 0 || (meta.BgmIsNSFW && !s.store.ShowNSFW(ctx)) {
		return Data{}, false, nil
	}
	cached := s.hasCachedBangumiCover(meta.BgmSubjectID, !s.store.ShowNSFW(ctx) || !meta.BgmIsNSFW)
	data, err := s.getBookBangumiCover(ctx, meta)
	return data, !cached && len(data.Bytes) > 0, err
}

func (s *Service) bindBookBangumiCover(ctx context.Context, bookID string, previousID int64, match VolumeMatchResult, force bool) (database.BookMetadata, error) {
	// Update only the volume binding, with a compare-and-set to preserve
	// manual bindings and matches stored while this lookup was in flight.
	_, err := s.store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_cover_url,bgm_is_nsfw,match_origin,updated_at)
SELECT b.id,?,?,?,'auto',? FROM books b WHERE b.id=?
 AND (?=0 OR EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.bgm_subject_id=?))
 AND (NOT ? OR NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.nsfw_lock=1 AND sm.is_nsfw=0))
ON CONFLICT(book_id) DO UPDATE SET
 bgm_subject_id=excluded.bgm_subject_id,bgm_cover_url=excluded.bgm_cover_url,bgm_is_nsfw=excluded.bgm_is_nsfw,
 bgm_cover_path=CASE WHEN book_metadata.bgm_subject_id=excluded.bgm_subject_id
 AND book_metadata.bgm_cover_url=excluded.bgm_cover_url THEN book_metadata.bgm_cover_path ELSE '' END,
 match_origin=CASE WHEN book_metadata.match_origin='' AND book_metadata.ext_entry_id='' THEN 'auto' ELSE book_metadata.match_origin END,
 updated_at=excluded.updated_at
WHERE book_metadata.bgm_subject_id=? AND coalesce(book_metadata.match_origin,'') NOT IN ('manual','agent','manual_unmatched')
 AND (book_metadata.bgm_subject_id=0 OR (? AND book_metadata.match_origin<>''))
 AND NOT (book_metadata.bgm_subject_id=excluded.bgm_subject_id AND book_metadata.bgm_cover_url=excluded.bgm_cover_url
  AND book_metadata.bgm_is_nsfw=excluded.bgm_is_nsfw AND (book_metadata.match_origin<>'' OR book_metadata.ext_entry_id<>''))`,
		match.SubjectID, match.CoverURL, match.NSFW, time.Now().UTC().Format(time.RFC3339Nano),
		bookID, match.ParentSubjectID, match.ParentSubjectID, match.NSFW, previousID, force)
	if err != nil {
		return database.BookMetadata{}, err
	}
	meta, _, err := s.store.BookMetadataByID(ctx, bookID)
	return meta, err
}

func (s *Service) getBookBangumiCover(ctx context.Context, meta database.BookMetadata) (Data, error) {
	if meta.BgmIsNSFW && !s.store.ShowNSFW(ctx) {
		return Data{}, nil
	}
	return s.fetchCanonicalBangumiCover(ctx, meta.BgmSubjectID, meta.BgmCoverURL, meta.BgmIsNSFW, !meta.BgmIsNSFW)
}

func (s *Service) bookBangumiPath(subjectID int64) string {
	return filepath.Join(s.bookBgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
}

type BookExternalCoverFetcher func(ctx context.Context, sourceID, entryID, parentEntryID, coverURL string) ([]byte, string, error)

func (s *Service) SetBookExternalCoverFetcher(fetcher BookExternalCoverFetcher) {
	s.externalMu.Lock()
	defer s.externalMu.Unlock()
	s.bookExternalFetcher = fetcher
}

// HasSourceBookBangumiCover resolves existing bindings on eligible union layers.
func (s *Service) HasSourceBookBangumiCover(ctx context.Context, book database.Book) (bool, error) {
	candidates, err := s.bookCoverCandidates(ctx, book)
	if err != nil {
		return false, err
	}
	if database.ProtectedBookMatch(candidates[0].meta.MatchOrigin) {
		return false, nil
	}
	for _, candidate := range candidates[1:] {
		if candidate.meta.BgmSubjectID <= 0 {
			continue
		}
		if data, err := s.getBookBangumiCover(ctx, candidate.meta); err == nil && len(data.Bytes) > 0 {
			return true, nil
		}
	}
	return false, ctx.Err()
}

func (s *Service) HasBookUserCover(ctx context.Context, book database.Book) (bool, error) {
	return s.hasBookMetadataCover(ctx, book, false, false, false)
}

// HasBookMetadataCover checks configured covers without fetching an image.
func (s *Service) HasBookMetadataCover(ctx context.Context, book database.Book) (bool, error) {
	return s.HasBookHigherPriorityCover(ctx, book, false)
}

// HasBookHigherPriorityCover reports whether a book already has a higher-priority
// cover that must skip archive page-1 unpacking:
//   - Tier 1 (CustomCoverPath/CustomCoverURL anywhere in the allowed candidate chain)
//     ALWAYS returns true regardless of includeMatched or cover_source.
//   - Tier 2 (explicit external lock cover_source IN ('bangumi','ext','external')
//     with an effective external/Bangumi cover) ALWAYS returns true regardless of includeMatched.
//   - Tier 3/4 (cover_source == "" / "auto", or explicit local cover_source):
//     returns false when includeMatched is true (or explicit local / local_first policy),
//     otherwise returns true iff an effective external/Bangumi cover exists.
func (s *Service) HasBookHigherPriorityCover(ctx context.Context, book database.Book, includeMatched bool) (bool, error) {
	return s.hasBookMetadataCover(ctx, book, true, true, includeMatched)
}

func (s *Service) hasBookMetadataCover(ctx context.Context, book database.Book, includeBangumi, respectBookSource, includeMatched bool) (bool, error) {
	candidates, err := s.bookCoverCandidates(ctx, book)
	if err != nil {
		return false, err
	}
	if len(candidates) == 0 {
		return false, nil
	}
	// Tier 1: custom covers always take precedence across the full candidate chain.
	for _, candidate := range candidates {
		if !candidate.allowed {
			continue
		}
		if candidate.meta.CustomCoverPath != "" || candidate.meta.CustomCoverURL != "" {
			return true, nil
		}
	}
	src := ""
	if respectBookSource {
		src = strings.ToLower(strings.TrimSpace(candidates[0].meta.CoverSource))
		if isExplicitLocalCoverMode(src) {
			return false, nil
		}
		switch src {
		case "", database.CoverSourceAuto:
			if includeMatched {
				return false, nil
			}
			if policy, pErr := s.store.EffectiveLibraryCoverPolicy(ctx, book.LibraryID); pErr == nil && policy == database.CoverPolicyLocalFirst {
				return false, nil
			}
		case database.CoverSourceBangumi, "ext", "external":
			// Tier 2: explicit external lock always checks for an effective external/Bangumi cover,
			// never bypassed by includeMatched or local_first policy.
		default:
			if includeMatched {
				return false, nil
			}
		}
	}
	showNSFW := s.store.ShowNSFW(ctx)
	memberBangumi := !database.ProtectedBookMatch(candidates[0].meta.MatchOrigin)
	allowLegacyExt := !respectBookSource || src != database.CoverSourceBangumi
	for i, candidate := range candidates {
		if !candidate.allowed {
			continue
		}
		m := candidate.meta
		allowBangumi := includeBangumi && (i == 0 || memberBangumi)
		if (allowLegacyExt && (m.ExtCoverPath != "" || m.ExtCoverURL != "")) ||
			(allowBangumi && m.BgmSubjectID > 0 && (showNSFW || !m.BgmIsNSFW)) {
			return true, nil
		}
		covers, err := s.store.ListBookCoverCandidates(ctx, candidate.book.ID)
		if err != nil {
			return false, err
		}
		for _, cover := range covers {
			if cover.IsExternalCover(showNSFW) {
				return true, nil
			}
			if allowBangumi && cover.CoverKind == database.CoverKindBangumi && cover.CoverRef != "" &&
				(showNSFW || (cover.NSFWKnown && !cover.IsNSFW)) {
				if id, err := strconv.ParseInt(cover.EntryID, 10, 64); err == nil && id > 0 {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func (s *Service) HasBookThumbnail(ctx context.Context, book database.Book) (bool, error) {
	candidates, err := s.bookCoverCandidates(ctx, book)
	if err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		s.bookThumbnailMu.RLock()
		item, ok, err := s.bookThumbnail(ctx, candidate.book)
		if ok {
			_, _, exists, sErr := s.findBookThumbOnDisk(item.Path)
			ok = exists
			err = sErr
		}
		s.bookThumbnailMu.RUnlock()
		if err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (s *Service) bookThumbnail(ctx context.Context, book database.Book) (metadata, bool, error) {
	var item metadata
	err := s.store.DB().QueryRowContext(ctx, `
SELECT path,media_type,width,height FROM book_thumbnails WHERE book_id=? AND source_version=?`,
		book.ID, archive.BookVersion(book)).Scan(&item.Path, &item.MediaType, &item.Width, &item.Height)
	if errors.Is(err, sql.ErrNoRows) {
		return metadata{}, false, nil
	}
	return item, err == nil, err
}

func (s *Service) readBookThumbnail(ctx context.Context, book database.Book) (Data, bool, error) {
	s.bookThumbnailMu.RLock()
	item, ok, err := s.bookThumbnail(ctx, book)
	if !ok || err != nil {
		s.bookThumbnailMu.RUnlock()
		return Data{}, false, err
	}
	diskPath, isOriginal, exists, statErr := s.findBookThumbOnDisk(item.Path)
	if statErr != nil || !exists {
		s.bookThumbnailMu.RUnlock()
		return Data{}, false, nil
	}
	if !isOriginal {
		raw, rErr := os.ReadFile(diskPath)
		s.bookThumbnailMu.RUnlock()
		if rErr != nil {
			return Data{}, false, nil
		}
		return Data{Bytes: raw, MediaType: item.MediaType, Width: item.Width, Height: item.Height}, len(raw) > 0, nil
	}
	derivedKey := hashDerivedKey(book.ID, archive.BookVersion(book), item.Path)
	if derived, hit := s.getDerivedCachedOnly("books", derivedKey); hit {
		s.bookThumbnailMu.RUnlock()
		return derived, true, nil
	}
	masterBytes, rErr := os.ReadFile(diskPath)
	s.bookThumbnailMu.RUnlock()
	if rErr != nil || len(masterBytes) == 0 {
		return Data{}, false, nil
	}
	derived, dErr := s.deriveCover(ctx, "books", derivedKey, masterBytes)
	if dErr != nil {
		return Data{}, false, nil
	}
	return derived, len(derived.Bytes) > 0, nil
}

// GenerateBookThumbnail caches the first page already read by a reader or maintenance job.
func (s *Service) GenerateBookThumbnail(ctx context.Context, book database.Book, page []byte) error {
	return s.GenerateBookThumbnailWithOptions(ctx, book, page, false)
}

// NeedsEPUBCover reports whether book should cache an out-of-spine or reflow EPUB OPF cover-image.
// It avoids extra reads when a thumbnail is already cached or a higher-priority custom/offline cover exists.
func (s *Service) NeedsEPUBCover(ctx context.Context, book database.Book) bool {
	if ok, err := s.HasBookThumbnail(ctx, book); err == nil && ok {
		return false
	}
	if ok, err := s.HasBookMetadataCover(ctx, book); err == nil && ok {
		return false
	}
	return true
}

// SaveEPUBCover caches an OPF cover-image extracted during an authorized EPUB open without duplicating comic pages.
func (s *Service) SaveEPUBCover(ctx context.Context, book database.Book, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	err := s.GenerateBookThumbnail(ctx, book, data)
	_ = s.Generate(ctx, book, data)
	return err
}

func (s *Service) GenerateBookThumbnailWithOptions(ctx context.Context, book database.Book, page []byte, force bool) error {
	derivedKey, master, err := s.writeBookThumbnailMaster(ctx, book, page, force)
	if err != nil || len(master) == 0 {
		return err
	}
	s.warmDerivedFromBytes(ctx, "books", derivedKey, master)
	return nil
}

func (s *Service) writeBookThumbnailMaster(ctx context.Context, book database.Book, page []byte, force bool) (string, []byte, error) {
	started := time.Now()
	s.bookThumbnailMu.Lock()
	defer s.bookThumbnailMu.Unlock()

	current, err := s.store.BookByIDAny(ctx, book.ID)
	if err != nil {
		return "", nil, err
	}
	if !calibratedBookMatches(book, current) {
		return "", nil, nil
	}
	book = current
	version := archive.BookVersion(current)
	if !force {
		if item, ok, err := s.bookThumbnail(ctx, book); err != nil {
			return "", nil, err
		} else if ok {
			if _, _, exists, sErr := s.findBookThumbOnDisk(item.Path); sErr == nil && exists {
				return "", nil, nil
			}
		}
	}
	master, mediaType, ext, width, height, err := prepareLocalArchiveMaster(page)
	if err != nil {
		return "", nil, err
	}
	name := masterFileName(book.ID+"\x00"+version, ext)
	target := s.origBookPath(name)
	derivedKey := hashDerivedKey(book.ID, version, name)

	var previous, prevVersion string
	if err := s.store.DB().QueryRowContext(ctx, `SELECT path,source_version FROM book_thumbnails WHERE book_id=?`, book.ID).
		Scan(&previous, &prevVersion); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if err := writeAtomic(target, master); err != nil {
		return "", nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.store.DB().ExecContext(ctx, `
INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(book_id) DO UPDATE SET source_version=excluded.source_version,path=excluded.path,
media_type=excluded.media_type,width=excluded.width,height=excluded.height,size=excluded.size,
generation_duration_ns=excluded.generation_duration_ns,updated_at=excluded.updated_at`,
		book.ID, version, name, mediaType, width, height, len(master), time.Since(started).Nanoseconds(), now, now)
	if err != nil {
		if previous != name {
			_ = os.Remove(target)
		}
		return "", nil, err
	}
	s.cleanupReplacedBookThumbFiles(book.ID, previous, prevVersion, name, derivedKey, force)
	return derivedKey, master, nil
}

func (s *Service) cleanupReplacedBookThumbFiles(bookID, previous, prevVersion, newName, derivedKey string, force bool) {
	if previous != "" && previous != newName {
		_ = os.Remove(s.origBookPath(previous))
		if s.bookThumbnailDir != "" {
			_ = os.Remove(filepath.Join(s.bookThumbnailDir, filepath.Base(previous)))
		}
		s.removeDerivedFile("books", hashDerivedKey(bookID, prevVersion, previous))
	}
	if force {
		s.removeDerivedFile("books", derivedKey)
	}
	if s.bookThumbnailDir != "" {
		_ = os.Remove(filepath.Join(s.bookThumbnailDir, filepath.Base(newName)))
	}
}

func (s *Service) SaveBookCustomCover(ctx context.Context, bookID string, raw []byte) (string, error) {
	if scope, ok := database.UserScopeFromContext(ctx); ok && !scope.IsAdmin {
		return "", sql.ErrNoRows
	}
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return "", err
	}
	if len(raw) > maxCustomBookCoverSize {
		return "", errors.New("book cover exceeds 10 MiB")
	}
	_, ext, _, _, err := validateRawCoverOriginal(raw)
	if err != nil {
		return "", err
	}
	name := bookCustomCoverNameForExt(book.ID, ext)
	target := filepath.Join(s.bookCoverDir, name)
	s.bookCoverMu.Lock()
	defer s.bookCoverMu.Unlock()
	prevMeta, _, _ := s.store.BookMetadataByID(ctx, book.ID)
	previous, readErr := os.ReadFile(target)
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return "", readErr
	}
	if err := writeAtomic(target, raw); err != nil {
		return "", err
	}
	if err := s.store.SetBookCustomCover(ctx, book.ID, name, ""); err != nil {
		if readErr == nil {
			return "", errors.Join(err, writeAtomic(target, previous))
		}
		return "", errors.Join(err, os.Remove(target))
	}
	if prevMeta.CustomCoverPath != "" && prevMeta.CustomCoverPath != name &&
		filepath.IsLocal(prevMeta.CustomCoverPath) && filepath.Base(prevMeta.CustomCoverPath) == prevMeta.CustomCoverPath {
		if retained, rErr := s.store.IsBookCustomCoverRefRetained(ctx, prevMeta.CustomCoverPath); rErr == nil && !retained {
			_ = os.Remove(filepath.Join(s.bookCoverDir, prevMeta.CustomCoverPath))
		}
	}
	return name, nil
}

func (s *Service) DeleteBookCustomCover(ctx context.Context, bookID string) error {
	if scope, ok := database.UserScopeFromContext(ctx); ok && !scope.IsAdmin {
		return sql.ErrNoRows
	}
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return err
	}
	s.bookCoverMu.Lock()
	defer s.bookCoverMu.Unlock()
	meta, _, err := s.store.BookMetadataByID(ctx, book.ID)
	if err != nil {
		return err
	}
	if err := s.store.ClearBookCustomCover(ctx, book.ID); err != nil {
		return err
	}
	if meta.CustomCoverPath == "" || !filepath.IsLocal(meta.CustomCoverPath) || filepath.Base(meta.CustomCoverPath) != meta.CustomCoverPath {
		return nil
	}
	// Fail-closed: never unlink a shared book-covers/ file while retained_cover_refs or any
	// other live book_metadata.custom_cover_path row still references it.
	if retained, rErr := s.store.IsBookCustomCoverRefRetained(ctx, meta.CustomCoverPath); rErr != nil || retained {
		return nil
	}
	// The binding has been removed. A stale disk entry cannot affect resolution.
	_ = os.Remove(filepath.Join(s.bookCoverDir, meta.CustomCoverPath))
	return nil
}

// RemoveUnusedBookCustomCovers removes orphaned book-covers/ files freed when
// retained user records are permanently deleted from the vault. It checks both
// retained_cover_refs and live book_metadata.custom_cover_path (fail-closed).
func (s *Service) RemoveUnusedBookCustomCovers(ctx context.Context, names []string) {
	if s == nil || s.store == nil || s.bookCoverDir == "" || len(names) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.bookCoverMu.Lock()
	defer s.bookCoverMu.Unlock()
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		base := filepath.Base(strings.TrimSpace(name))
		if base == "" || base == "." || base == ".." || base != strings.TrimSpace(name) || !filepath.IsLocal(base) || strings.ContainsAny(base, `/\:`) {
			continue
		}
		if _, dup := seen[base]; dup {
			continue
		}
		seen[base] = struct{}{}
		retained, err := s.store.IsBookCustomCoverRefRetained(ctx, base)
		if err != nil || retained {
			continue
		}
		_ = os.Remove(filepath.Join(s.bookCoverDir, base))
	}
}

func bookCustomCoverName(id string) string {
	return bookCustomCoverNameForExt(id, ".jpg")
}

func bookCustomCoverNameForExt(id, ext string) string {
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	if filepath.IsLocal(id) && filepath.Base(id) == id && !strings.ContainsAny(id, `/\:`) {
		return id + ext
	}
	return masterFileName(id, ext)
}
