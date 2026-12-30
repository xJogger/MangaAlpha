package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

func TestBookCoverPriorityAndSourceOverride(t *testing.T) {
	store, first, second := thumbnailTestStore(t)
	ctx := t.Context()
	dir := t.TempDir()
	s, err := NewWithDataDir(store, filepath.Join(dir, "series"), dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	page, bgm, ext, custom := testPNG(t, 80, 120), testPNG(t, 33, 55), testPNG(t, 24, 27), testPNG(t, 45, 60)
	assertCover := func(id string, width, height int) []byte {
		t.Helper()
		data, ok, err := s.GetBookCover(ctx, id)
		if err != nil || ok != (width > 0) {
			t.Fatalf("cover %s found=%v err=%v", id, ok, err)
		}
		if ok {
			image, _, err := image.DecodeConfig(bytes.NewReader(data.Bytes))
			if err != nil || image.Width != width || image.Height != height {
				t.Fatalf("cover %s size=%dx%d err=%v, want %dx%d", id, image.Width, image.Height, err, width, height)
			}
		}
		return data.Bytes
	}
	assertCover(second.ID, 0, 0)
	var indexCount int
	if err := store.DB().QueryRow(`SELECT count(*) FROM zip_indexes`).Scan(&indexCount); err != nil || indexCount != 0 {
		t.Fatalf("cover lookup indexed archive: count=%d err=%v", indexCount, err)
	}
	if err := s.GenerateBookThumbnail(ctx, second, page); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 80, 120)
	s.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgm, nil })
	s.SetBookExternalCoverFetcher(func(_ context.Context, source, entry, _, ref string) ([]byte, string, error) {
		if source != "catalog" || entry != "external-book" || ref != "https://example.invalid/cover.png" {
			t.Errorf("unexpected external reference %q %q %q", source, entry, ref)
		}
		return ext, "image/png", nil
	})
	if err := store.UpsertBookScrapedMetadata(ctx, second.ID, database.BookScrapedMetadata{BgmSubjectID: 42}); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 33, 55)
	if _, err := os.Stat(filepath.Join(dir, "bangumi", "originals", "bgm_42.common.png.public")); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, second.ID, database.BookScrapedMetadata{
		ExtSourceID: "catalog", ExtEntryID: "external-book", ExtCoverURL: "https://example.invalid/cover.png",
	}); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 24, 27)
	for _, source := range []database.MetadataSource{
		{ID: "catalog", Kind: "offline_sqlite", Name: "Catalog", Enabled: true, Ready: true},
		{ID: "custom-archive", Kind: "bangumi_archive", Name: "Custom archive", Enabled: true, Ready: true},
	} {
		if _, err := store.UpsertMetadataSource(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetLibraryMetadataSources(ctx, second.LibraryID, []string{"catalog", "custom-archive"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{
		{BookID: second.ID, SourceID: "custom-archive", EntryID: "42", RankOrder: 1,
			CoverKind: database.CoverKindBangumi, CoverRef: "https://bgm.tv/subject/42", NSFWKnown: true},
		{BookID: second.ID, SourceID: "third", EntryID: "third-book", RankOrder: 2,
			CoverKind: database.CoverKindHTTPURL, CoverRef: "https://example.invalid/third.png", NSFWKnown: true, IsNSFW: true},
	}); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 24, 27)
	if err := store.SetBookCoverSource(ctx, second.ID, "bangumi"); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 33, 55)
	if err := store.SetBookCoverSource(ctx, second.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBookCustomCover(ctx, second.ID, custom); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 45, 60)
	for _, tc := range []struct {
		mode string
		w, h int
	}{
		{"ext", 45, 60}, {"bangumi", 45, 60}, {"book", 45, 60}, {"custom", 45, 60}, {"auto", 45, 60},
	} {
		if err := store.SetBookCoverSource(ctx, second.ID, tc.mode); err != nil {
			t.Fatal(err)
		}
		assertCover(second.ID, tc.w, tc.h)
	}
	if err := s.DeleteBookCustomCover(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 24, 27)
	if err := store.SetLibraryMetadataSources(ctx, second.LibraryID, []string{"bangumi", "catalog", "custom-archive"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
UPDATE book_cover_candidates SET rank_order=rank_order+1 WHERE book_id=?`, second.ID); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 33, 55)
	if err := store.SetBookCoverSource(ctx, second.ID, "book"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE books SET size=size+1 WHERE id=?`, second.ID); err != nil {
		t.Fatal(err)
	}
	assertCover(second.ID, 0, 0)
	assertCover(first.ID, 0, 0)
	blocked := database.WithUserScope(ctx, database.UserScope{UserID: "reader"})
	if _, _, err := s.GetBookCover(blocked, second.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty library whitelist allowed cover: %v", err)
	}
	if _, err := store.DB().Exec(`UPDATE libraries SET enabled=0 WHERE id=?`, second.LibraryID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetBookCover(ctx, second.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("hidden library allowed cover: %v", err)
	}
}

func TestUnionBookCoverPrefersHigherMemberCandidate(t *testing.T) {
	store, member, _ := thumbnailTestStore(t)
	ctx := t.Context()
	dir := t.TempDir()
	s, err := NewWithDataDir(store, filepath.Join(dir, "series"), dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at,provider_type)
VALUES ('union','Union','union-root',1,'','','union');
INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES ('union','lib',1,'');
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES ('union-series','union','union-cid','Series','Series','','','scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES ('union-book','union-series','union','union-file','union-cid','001.cbz',123,'',1,'','','scan');
INSERT INTO union_book_sources(union_book_id,source_book_id,source_library_id,priority)
VALUES ('union-book','first','lib',1);
`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMetadataSource(ctx, database.MetadataSource{
		ID: "komga", Kind: "offline_sqlite", Name: "Komga", Enabled: true, Ready: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, library := range []string{member.LibraryID, "union"} {
		if err := store.SetLibraryMetadataSources(ctx, library, []string{"komga", "bangumi"}); err != nil {
			t.Fatal(err)
		}
	}
	imported, bgmPNG, external := testPNG(t, 24, 27), testPNG(t, 33, 55), testPNG(t, 36, 49)
	defaultSpec := DefaultCoverPreset()
	bgm, _, _, err := encodeCoverJPEG(bgmPNG, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}
	externalDerived, _, _, err := encodeCoverJPEG(external, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}
	ref := fmt.Sprintf("%x.png", sha256.Sum256(imported))
	path, _ := importedcover.Path(s.importedCoversDir, ref)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, imported, 0o600); err != nil {
		t.Fatal(err)
	}
	memberCover := database.BookCoverCandidate{
		BookID: member.ID, SourceID: "komga", EntryID: "imported", RankOrder: 0,
		CoverKind: database.CoverKindImportedFile, CoverRef: ref, NSFWKnown: true,
	}
	if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{
		memberCover,
		{BookID: "union-book", SourceID: "bangumi", EntryID: "42", RankOrder: 1,
			CoverKind: database.CoverKindBangumi, CoverRef: "https://bgm.tv/subject/42", NSFWKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	bgmFetches := 0
	s.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		bgmFetches++
		return bgmPNG, nil
	})
	s.SetBookExternalCoverFetcher(func(context.Context, string, string, string, string) ([]byte, string, error) {
		return external, "image/png", nil
	})
	assertCover := func(ctx context.Context, want []byte) {
		t.Helper()
		data, ok, err := s.GetBookCover(ctx, "union-book")
		if err != nil || !ok || !bytes.Equal(data.Bytes, want) {
			t.Fatalf("union book cover found=%t, matched=%t, err=%v", ok, bytes.Equal(data.Bytes, want), err)
		}
	}
	allowed := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader", AllowedLibraryIDs: []string{"union", member.LibraryID},
	})
	unionOnly := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader", AllowedLibraryIDs: []string{"union"},
	})
	assertEffective := func(ctx context.Context, source string) {
		t.Helper()
		got, err := s.ResolveEffectiveBookCover(ctx, "union-book", nil)
		if err != nil || got.Source != source {
			t.Fatalf("effective union cover = %+v, %v, want %q", got, err, source)
		}
	}
	assertEffective(allowed, "ext")
	assertEffective(unionOnly, "placeholder")
	derived, _, _, err := encodeCoverJPEG(imported, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, derived)
	if bgmFetches != 0 {
		t.Fatal("Bangumi cover was fetched before the higher-priority member cover")
	}
	assertCover(unionOnly, bgm)
	assertEffective(unionOnly, "bangumi")
	if err := store.SetBookCoverSource(ctx, "union-book", database.CoverSourceBangumi); err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, bgm)
	if err := store.SetBookCoverSource(ctx, "union-book", database.CoverSourceAuto); err != nil {
		t.Fatal(err)
	}
	memberCover.IsNSFW = true
	if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{memberCover}); err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, bgm)
	assertEffective(allowed, "bangumi")

	// The union's chain also identifies a higher-priority source when the
	// member's recorded rank is stale.
	memberCover.IsNSFW = false
	memberCover.RankOrder = 2
	memberCover.CoverKind = database.CoverKindHTTPURL
	memberCover.CoverRef = "https://example.invalid/vol.png"
	if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{memberCover}); err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, externalDerived)
	if _, err := store.DB().ExecContext(ctx, `
DELETE FROM book_cover_candidates WHERE book_id=? AND source_id=?`, member.ID, memberCover.SourceID); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, member.ID, database.BookScrapedMetadata{
		ExtSourceID: memberCover.SourceID, ExtEntryID: memberCover.EntryID, ExtCoverURL: memberCover.CoverRef,
	}); err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, externalDerived)
	assertCover(unionOnly, bgm)
	customRaw := testPNG(t, 45, 60)
	customName, err := s.SaveBookCustomCover(ctx, "union-book", customRaw)
	if err != nil {
		t.Fatal(err)
	}
	customOnDisk, err := os.ReadFile(filepath.Join(s.bookCoverDir, customName))
	if err != nil || !bytes.Equal(customOnDisk, customRaw) {
		t.Fatalf("custom cover master on disk mismatch: err=%v len=%d want=%d", err, len(customOnDisk), len(customRaw))
	}
	customDerived, _, _, err := encodeCoverJPEG(customRaw, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, customDerived)
	assertEffective(allowed, "custom")
	// Replicas contribute custom covers only to callers authorized for the layer.
	if err := os.WriteFile(filepath.Join(s.bookCoverDir, "replica.jpg"), customDerived, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCustomCover(ctx, member.ID, "replica.jpg", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBookCustomCover(ctx, "union-book"); err != nil {
		t.Fatal(err)
	}
	assertCover(allowed, customDerived)
	assertEffective(allowed, "custom")
	assertEffective(unionOnly, "bangumi")
}

func TestReadingSecondVolumeCachesThumbnailBelowCustom(t *testing.T) {
	store, first, second := thumbnailTestStore(t)
	ctx := t.Context()
	s, err := New(store, filepath.Join(t.TempDir(), "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	page, custom := testPNG(t, 450, 600), testPNG(t, 120, 160)
	if _, err := s.SaveBookCustomCover(ctx, second.ID, custom); err != nil {
		t.Fatal(err)
	}
	before, _, err := s.GetBookCover(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.MaybeGenerate(second, 2, page)
	if _, ok, err := s.readBookThumbnail(ctx, second); err != nil || ok {
		t.Fatalf("page 2 generated a cover: %v %v", ok, err)
	}
	s.MaybeGenerate(second, 1, page)
	s.MaybeGenerate(second, 1, page)
	for deadline := time.Now().Add(3 * time.Second); ; {
		s.inflightMu.Lock()
		count := len(s.inflight)
		s.inflightMu.Unlock()
		if count == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cover generation did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	cover, ok, err := s.readBookThumbnail(ctx, second)
	if err != nil || !ok || cover.Width != 450 || cover.Height != 600 {
		t.Fatalf("thumbnail cover=%dx%d found=%v err=%v", cover.Width, cover.Height, ok, err)
	}
	var version string
	if err := store.DB().QueryRow(`SELECT source_version FROM book_thumbnails WHERE book_id=?`, second.ID).Scan(&version); err != nil || version != archive.BookVersion(second) {
		t.Fatalf("thumbnail version=%q err=%v", version, err)
	}
	if _, found, err := s.Get(ctx, first.SeriesID); err != nil || found {
		t.Fatalf("second volume became series cover: found=%v err=%v", found, err)
	}
	after, _, err := s.GetBookCover(ctx, second.ID)
	if err != nil || !bytes.Equal(before.Bytes, after.Bytes) {
		t.Fatalf("reading changed custom cover: %v", err)
	}
}

func TestBookCoverOfflineMatchAndNSFWCacheIsolation(t *testing.T) {
	store, _, book := thumbnailTestStore(t)
	ctx := t.Context()
	s, err := New(store, filepath.Join(t.TempDir(), "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES(?,40,'')`, book.SeriesID); err != nil {
		t.Fatal(err)
	}
	matchCalls, fetchCalls := 0, 0
	s.SetTankobonMatcher(func(_ context.Context, _ database.Series, _ database.SeriesMetadata, books []VolumeMatchBook, allowLive bool) ([]VolumeMatchResult, error) {
		matchCalls++
		if allowLive || len(books) != 2 {
			t.Fatalf("reader matcher received live=%v books=%v", allowLive, books)
		}
		return []VolumeMatchResult{{BookID: book.ID, SubjectID: 42, NSFW: true, NSFWKnown: true}}, nil
	})
	raw := testPNG(t, 30, 40)
	s.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		fetchCalls++
		return raw, nil
	})
	scope := database.UserScope{UserID: "reader", AllowedLibraryIDs: []string{book.LibraryID}, AllowNSFW: true}
	restricted := database.WithUserScope(ctx, scope)
	if _, ok, err := s.GetBookCover(restricted, book.ID); err != nil || ok || fetchCalls != 0 {
		t.Fatalf("restricted requester fetched NSFW image: %v %v", ok, err)
	}
	scope.ShowNSFW = true
	if _, ok, err := s.GetBookCover(database.WithUserScope(ctx, scope), book.ID); err != nil || !ok || fetchCalls != 1 {
		t.Fatalf("authorized requester could not fetch image: %v %v", ok, err)
	}
	if _, ok, err := s.GetBookCover(restricted, book.ID); err != nil || ok || matchCalls != 2 || fetchCalls != 1 {
		t.Fatalf("private image served from disk after switching scopes: %v %v", ok, err)
	}
	if err := store.SetBookBangumiBinding(ctx, book, 0, database.BookScrapedMetadata{}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.GetBookCover(database.WithUserScope(ctx, scope), book.ID); err != nil || ok || matchCalls != 2 || fetchCalls != 1 {
		t.Fatalf("cover lookup rematched a cleared volume: ok=%t matches=%d fetches=%d err=%v", ok, matchCalls, fetchCalls, err)
	}

}

func TestUnknownTankobonCoverRequiresPublicVerification(t *testing.T) {
	store, book, _ := thumbnailTestStore(t)
	dir := t.TempDir()
	s, err := NewWithDataDir(store, filepath.Join(dir, "series"), dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	raw := testPNG(t, 15, 20)
	publicFetcherCalls, verifiedFetcherCalls := 0, 0
	verificationDenied := errors.New("subject rating could not be verified")
	s.SetPublicBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		publicFetcherCalls++
		return raw, nil
	})
	s.SetBangumiCoverFetcher(func(ctx context.Context, _ string, _ int64) ([]byte, error) {
		verifiedFetcherCalls++
		scope, _ := database.UserScopeFromContext(ctx)
		if !scope.EffectiveShowNSFW() {
			return nil, verificationDenied
		}
		return raw, nil
	})
	scope := database.UserScope{UserID: "reader", AllowNSFW: true, ShowNSFW: true}
	match := VolumeMatchResult{BookID: book.ID, SubjectID: 42}
	meta := database.BookMetadata{}
	if cover, _, err := s.CacheBookBangumiCover(database.WithUserScope(t.Context(), scope), book.ID, meta, &match, false); err != nil || len(cover.Bytes) == 0 {
		t.Fatalf("authorized fetch failed: %v", err)
	}
	scope.ShowNSFW = false
	if cover, _, err := s.CacheBookBangumiCover(database.WithUserScope(t.Context(), scope), book.ID, meta, &match, false); err != nil || len(cover.Bytes) != 0 {
		t.Fatalf("unknown cover bypassed public verification: len=%d err=%v", len(cover.Bytes), err)
	}
	if publicFetcherCalls != 0 || verifiedFetcherCalls != 1 {
		t.Fatalf("unchecked fetches=%d checked fetches=%d", publicFetcherCalls, verifiedFetcherCalls)
	}
	if saved, _, err := store.BookMetadataByID(t.Context(), book.ID); err != nil || saved.BgmSubjectID != 0 {
		t.Fatalf("unknown rating was persisted: %+v err=%v", saved, err)
	}
	if _, err := os.Stat(filepath.Join(s.bookBgmDir, "bgm_42_unverified.jpg.public")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unverified cover marked public: %v", err)
	}
}

func TestEffectiveBookCoverReadsCachedOfflineMatchWithoutBinding(t *testing.T) {
	store, book, _ := thumbnailTestStore(t)
	ctx := t.Context()
	s, err := New(store, filepath.Join(t.TempDir(), "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES(?,12,'time')`, book.SeriesID); err != nil {
		t.Fatal(err)
	}
	s.SetTankobonMatcher(func(_ context.Context, _ database.Series, _ database.SeriesMetadata, _ []VolumeMatchBook, allowLive bool) ([]VolumeMatchResult, error) {
		if allowLive {
			t.Fatal("effective cover resolution enabled live matching")
		}
		return []VolumeMatchResult{{BookID: book.ID, SubjectID: 13, ParentSubjectID: 12, NSFWKnown: true}}, nil
	})
	s.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		t.Error("effective cover fetched a Bangumi image")
		return nil, os.ErrNotExist
	})
	image := testPNG(t, 40, 50)
	if err := os.WriteFile(s.bookBangumiPath(13), image, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.bookBangumiPath(13)+".public", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveEffectiveBookCover(ctx, book.ID, nil)
	if err != nil || got.Source != "bangumi" {
		t.Fatalf("cached offline match = %+v, %v", got, err)
	}
	if _, found, err := store.BookMetadataByID(ctx, book.ID); err != nil || found {
		t.Fatalf("source lookup modified the binding: found=%v, err=%v", found, err)
	}
}

func TestHasBookMetadataCoverRespectsCoverSourceBookAndTier1UnionCustomCover(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "union-cover-source.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "phys", Name: "Physical", ProviderType: database.ProviderLocal, RootPath: tmp, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ps','phys','ps','Work','Work',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('pb','ps','phys','Work/01.cbz','ps','','01.cbz',100,1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"phys"})
	if err != nil {
		t.Fatal(err)
	}
	var unionBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionBookID); err != nil {
		t.Fatal(err)
	}
	unionBook, err := store.BookByID(ctx, unionBookID)
	if err != nil {
		t.Fatal(err)
	}

	s, err := New(store, filepath.Join(tmp, "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Member has Tier 2 Bangumi + external metadata cover, union book has cover_source='book' (no custom cover):
	//    HasBookMetadataCover must skip Tier 2 and return false!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,ext_cover_url) VALUES('pb',99,'https://covers.example.test/ext.jpg')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,cover_source) VALUES(?,'book')`, unionBook.ID); err != nil {
		t.Fatal(err)
	}
	if has, err := s.HasBookMetadataCover(ctx, unionBook); err != nil || has {
		t.Fatalf("union book with cover_source='book' and member Tier 2 only: HasBookMetadataCover=(%v,%v), want (false,nil)", has, err)
	}

	// 2. Member gains a Tier 1 custom cover while union book still has cover_source='book':
	//    Tier 1 custom cover across the full candidate chain MUST still return true!
	if _, err := store.DB().ExecContext(ctx, `UPDATE book_metadata SET custom_cover_url='https://covers.example.test/custom.jpg' WHERE book_id='pb'`); err != nil {
		t.Fatal(err)
	}
	if has, err := s.HasBookMetadataCover(ctx, unionBook); err != nil || !has {
		t.Fatalf("union book with cover_source='book' and member Tier 1 custom cover: HasBookMetadataCover=(%v,%v), want (true,nil)", has, err)
	}
}

func TestNeedsEPUBCoverReusesHasBookMetadataCoverForUnionAndCandidates(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "needs-epub-cover.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "phys", Name: "Physical", ProviderType: database.ProviderLocal, RootPath: tmp, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ps','phys','ps','EPUB Work','EPUB Work',2,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('pb1','ps','phys','EPUB Work/01.epub','ps','','01.epub',100,1,?,?,'scan'),
  ('pb2','ps','phys','EPUB Work/02.epub','ps','','02.epub',200,2,?,?,'scan')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionEPUB", true, []string{"phys"})
	if err != nil {
		t.Fatal(err)
	}
	var ub1ID, ub2ID string
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='pb1'`).Scan(&ub1ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='pb2'`).Scan(&ub2ID); err != nil {
		t.Fatal(err)
	}
	_ = unionLib
	pb1, err := store.BookByID(ctx, "pb1")
	if err != nil {
		t.Fatal(err)
	}
	ub1, err := store.BookByID(ctx, ub1ID)
	if err != nil {
		t.Fatal(err)
	}
	ub2, err := store.BookByID(ctx, ub2ID)
	if err != nil {
		t.Fatal(err)
	}

	s, err := New(store, filepath.Join(tmp, "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	// Initially no thumbnails or metadata covers -> NeedsEPUBCover must be true.
	if !s.NeedsEPUBCover(ctx, pb1) || !s.NeedsEPUBCover(ctx, ub1) || !s.NeedsEPUBCover(ctx, ub2) {
		t.Fatal("expected NeedsEPUBCover == true before any covers exist")
	}

	// 1. book_cover_candidates on physical member suppresses EPUB cover extraction on BOTH member and union book.
	if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{{
		BookID:    "pb1",
		SourceID:  "ext-src",
		EntryID:   "e1",
		CoverKind: database.CoverKindHTTPURL,
		CoverRef:  "https://covers.example.test/e1.jpg",
		NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if s.NeedsEPUBCover(ctx, pb1) {
		t.Fatal("NeedsEPUBCover(pb1) with book_cover_candidates must return false")
	}
	if s.NeedsEPUBCover(ctx, ub1) {
		t.Fatal("NeedsEPUBCover(ub1) inheriting member book_cover_candidates must return false")
	}

	// 2. Union book with cover_source='book' ignores member Tier 2 candidate -> needs EPUB cover again.
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO book_metadata(book_id,cover_source) VALUES(?,'book')`, ub1.ID); err != nil {
		t.Fatal(err)
	}
	if !s.NeedsEPUBCover(ctx, ub1) {
		t.Fatal("NeedsEPUBCover(ub1) with cover_source='book' and no Tier 1 custom cover must return true")
	}

	// 3. Member Tier 1 custom cover overrides cover_source='book' -> false.
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO book_metadata(book_id,custom_cover_url) VALUES('pb1','https://covers.example.test/c1.jpg')`); err != nil {
		t.Fatal(err)
	}
	if s.NeedsEPUBCover(ctx, ub1) {
		t.Fatal("NeedsEPUBCover(ub1) with member Tier 1 custom cover must return false")
	}

	// 4. Member Bangumi binding (bgm_subject_id > 0, no bgm_cover_url) suppresses union book EPUB extraction.
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO book_metadata(book_id,bgm_subject_id) VALUES('pb2',12345)`); err != nil {
		t.Fatal(err)
	}
	if s.NeedsEPUBCover(ctx, ub2) {
		t.Fatal("NeedsEPUBCover(ub2) inheriting member bgm_subject_id must return false")
	}
}

func TestRemoveUnusedBookCustomCoversProtectsLiveSharedBookMetadata(t *testing.T) {
	store, first, second := thumbnailTestStore(t)
	ctx := t.Context()
	dir := t.TempDir()
	s, err := NewWithDataDir(store, filepath.Join(dir, "series"), dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	store.SetBookCustomCoverCleanup(s.RemoveUnusedBookCustomCovers)

	// Upload a custom cover on `first` (saved to book-covers/<name>).
	coverName, err := s.SaveBookCustomCover(ctx, first.ID, testPNG(t, 45, 60))
	if err != nil {
		t.Fatalf("SaveBookCustomCover: %v", err)
	}
	diskPath := filepath.Join(dir, "book-covers", coverName)
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("expected custom cover on disk: %v", err)
	}

	// Create a second library + live book sharing the EXACT same custom_cover_path
	// (simulating union inheritance / regroup / re-import reuse).
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib-keep", Name: "KeepLib", RootCID: "r-keep", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s-keep','lib-keep','cid-keep','KeepSeries','KeepSeries',?,?,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-keep','s-keep','lib-keep','fid-keep','cid-keep','001.cbz',100,'',1,?,?,'scan');`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCustomCover(ctx, "b-keep", coverName, ""); err != nil {
		t.Fatal(err)
	}

	// 1. Delete `first`'s library (retains custom cover in vault), then permanently CLEAR the vault:
	//    RemoveUnusedBookCustomCovers MUST NOT delete diskPath because live `b-keep` still references it!
	if err := store.DeleteLibrary(ctx, first.LibraryID); err != nil {
		t.Fatalf("DeleteLibrary: %v", err)
	}
	if _, err := store.ClearRetainedRecords(ctx); err != nil {
		t.Fatalf("ClearRetainedRecords: %v", err)
	}
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("live shared custom cover %q was erroneously deleted on vault clear: %v", coverName, err)
	}

	// 2. Also test two live books sharing coverName when DeleteBookCustomCover clears one of them:
	//    diskPath MUST stay intact while the other live book still points to coverName!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-keep-2','s-keep','lib-keep','fid-keep-2','cid-keep','002.cbz',100,'',2,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCustomCover(ctx, "b-keep-2", coverName, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBookCustomCover(ctx, "b-keep-2"); err != nil {
		t.Fatalf("DeleteBookCustomCover(b-keep-2): %v", err)
	}
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("shared custom cover %q deleted while b-keep still references it: %v", coverName, err)
	}

	// 3. Once the last live reference is cleared, RemoveUnusedBookCustomCovers cleans diskPath.
	if err := store.ClearBookCustomCover(ctx, "b-keep"); err != nil {
		t.Fatal(err)
	}
	s.RemoveUnusedBookCustomCovers(ctx, []string{coverName})
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("unreferenced custom cover %q should have been removed, err=%v", coverName, err)
	}
	_ = second
}

func TestHasBookHigherPriorityCoverTiersAndIncludeMatched(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "higher-priority-cover.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "Lib", ProviderType: database.ProviderLocal, RootPath: tmp, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','s1','Series','Series',6,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"b-custom-path", "b-custom-url", "b-lock-bgm", "b-lock-ext", "b-lock-empty", "b-auto-matched"} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'s1','lib1',?,'s1','',?,100,?,?,?,'scan')`, id, "Series/"+id+".cbz", id+".cbz", i+1, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,custom_cover_path,cover_source) VALUES('b-custom-path','custom.jpg','book');
INSERT INTO book_metadata(book_id,custom_cover_url,cover_source) VALUES('b-custom-url','https://covers.example.test/c.jpg','auto');
INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source) VALUES('b-lock-bgm',42,'bangumi');
INSERT INTO book_metadata(book_id,ext_cover_url,cover_source) VALUES('b-lock-ext','https://covers.example.test/e.jpg','ext');
INSERT INTO book_metadata(book_id,cover_source) VALUES('b-lock-empty','bangumi');
INSERT INTO book_metadata(book_id,bgm_subject_id,ext_cover_url,cover_source) VALUES('b-auto-matched',43,'https://covers.example.test/a.jpg','auto');`); err != nil {
		t.Fatal(err)
	}

	s, err := New(store, filepath.Join(tmp, "thumbs"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)

	mustBook := func(id string) database.Book {
		t.Helper()
		b, err := store.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// Under metadata_first:
	for _, tc := range []struct {
		id             string
		includeMatched bool
		want           bool
	}{
		{"b-custom-path", false, true},
		{"b-custom-path", true, true},
		{"b-custom-url", false, true},
		{"b-custom-url", true, true},
		{"b-lock-bgm", false, true},
		{"b-lock-bgm", true, true},
		{"b-lock-ext", false, true},
		{"b-lock-ext", true, true},
		// Locked to bangumi with NO actual bangumi cover/candidates -> allow fallback page-1 extraction.
		{"b-lock-empty", false, false},
		{"b-lock-empty", true, false},
		// Auto matched book: skipped when includeMatched=false under metadata_first, allowed when includeMatched=true.
		{"b-auto-matched", false, true},
		{"b-auto-matched", true, false},
	} {
		got, err := s.HasBookHigherPriorityCover(ctx, mustBook(tc.id), tc.includeMatched)
		if err != nil || got != tc.want {
			t.Fatalf("metadata_first %s includeMatched=%v => (%v,%v), want (%v,nil)", tc.id, tc.includeMatched, got, err, tc.want)
		}
	}

	// Switch library to local_first: Tier-1 and Tier-2 locked covers MUST STILL return true,
	// while auto-matched book returns false even when includeMatched=false.
	localPolicy := database.CoverPolicyLocalFirst
	if _, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "lib1", nil, nil, nil, nil, &localPolicy); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id             string
		includeMatched bool
		want           bool
	}{
		{"b-custom-path", true, true},
		{"b-custom-url", true, true},
		{"b-lock-bgm", false, true},
		{"b-lock-bgm", true, true},
		{"b-lock-ext", false, true},
		{"b-lock-ext", true, true},
		{"b-auto-matched", false, false},
		{"b-auto-matched", true, false},
	} {
		got, err := s.HasBookHigherPriorityCover(ctx, mustBook(tc.id), tc.includeMatched)
		if err != nil || got != tc.want {
			t.Fatalf("local_first %s includeMatched=%v => (%v,%v), want (%v,nil)", tc.id, tc.includeMatched, got, err, tc.want)
		}
	}
}

func TestGetBookCoverNSFWMatchDoesNotBumpShelfCatalogRevision(t *testing.T) {
	store, _, book := thumbnailTestStore(t)
	ctx := t.Context()
	s, err := New(store, filepath.Join(t.TempDir(), "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES(?,40,'')`, book.SeriesID); err != nil {
		t.Fatal(err)
	}
	s.SetTankobonMatcher(func(_ context.Context, _ database.Series, _ database.SeriesMetadata, _ []VolumeMatchBook, _ bool) ([]VolumeMatchResult, error) {
		return []VolumeMatchResult{{BookID: book.ID, SubjectID: 99, ParentSubjectID: 40, NSFW: true, NSFWKnown: true}}, nil
	})
	raw := testPNG(t, 30, 40)
	s.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		return raw, nil
	})
	var revBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore); err != nil {
		t.Fatal(err)
	}
	scope := database.UserScope{UserID: "reader", AllowedLibraryIDs: []string{book.LibraryID}, AllowNSFW: true, ShowNSFW: true}
	if data, ok, err := s.GetBookCover(database.WithUserScope(ctx, scope), book.ID); err != nil || !ok || len(data.Bytes) == 0 {
		t.Fatalf("GetBookCover NSFW match = (ok=%v len=%d err=%v)", ok, len(data.Bytes), err)
	}
	var revAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter); err != nil {
		t.Fatal(err)
	}
	if revAfter != revBefore {
		t.Fatalf("read-only GetBookCover bumped shelf_revision.catalog: %d -> %d", revBefore, revAfter)
	}
}
