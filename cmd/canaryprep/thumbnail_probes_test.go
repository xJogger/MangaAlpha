package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/app"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
)

func TestCanaryPrepStrictRealCoverSamplingExclusionsSkipsAndExactRange(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimAdmin(ctx, "realadmin", "RealAdminPass123!"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pngBytes, err := makeSentinelSolidPNG()
	if err != nil {
		t.Fatal(err)
	}

	srcSeriesDir := filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir))
	srcBookDir := filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir))
	if err := os.MkdirAll(srcSeriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcBookDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(srcSeriesDir, "ok_s.png"),
		filepath.Join(srcSeriesDir, "bgm_s.png"),
		filepath.Join(srcSeriesDir, "manual_cand_s.png"),
		filepath.Join(srcSeriesDir, "union_clean_s.png"),
		filepath.Join(srcSeriesDir, "union_dirty_s.png"),
		filepath.Join(srcSeriesDir, "member_s.png"),
		filepath.Join(srcBookDir, "ok_b.png"),
		filepath.Join(srcBookDir, "ok_bgm_book_override.png"),
		filepath.Join(srcBookDir, "bgm_series_nobm_b.png"),
		filepath.Join(srcBookDir, "bgm_series_auto_b.png"),
		filepath.Join(srcBookDir, "custom_even_book_b.png"),
		filepath.Join(srcBookDir, "cand_b.png"),
		filepath.Join(srcBookDir, "union_clean_b.png"),
		filepath.Join(srcBookDir, "union_dirty_b.png"),
		filepath.Join(srcBookDir, "member_b.png"),
		filepath.Join(srcBookDir, "like_tricky_b.png"),
	} {
		if err := os.WriteFile(p, pngBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Create 0-byte invalid_size file and (on Unix) a symlink file for skip-counter observability.
	if err := os.WriteFile(filepath.Join(srcBookDir, "empty_b.png"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hasSymlink := false
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(srcBookDir, "ok_b.png"), filepath.Join(srcBookDir, "symlink_b.png")); err == nil {
			hasSymlink = true
		}
	}

	const mtime = "2025-07-02T10:11:12.345Z"
	mkVer := func(fid string) string {
		return fid + ":zip:1024:sha1:" + mtime
	}

	db := store.DB()
	stmts := []string{
		// Libraries: direct local, member local, union
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at) VALUES
		 ('lib-direct', 'Direct', 'local', 'local:direct', '/tmp/direct', 1, '` + now + `', '` + now + `'),
		 ('lib-member', 'Member', 'local', 'local:member', '/tmp/member', 1, '` + now + `', '` + now + `'),
		 ('lib-union', 'Union', 'union', 'union:u1', '', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at)
		 VALUES('lib-union', 'lib-member', 1, '` + now + `')`,

		// Series:
		// - ok-s: clean direct series (MUST BE SAMPLED)
		// - bgm-s: Bangumi-bound series (sm.bgm_subject_id=1234, cover_source='auto') -> series EXCLUDED
		// - manual-cand-s: cover_source='book' WITH manual series_cover_candidates -> series EXCLUDED
		// - union-clean-s: union series whose member source has NO cover override -> MUST BE SAMPLED
		// - union-dirty-s: union series whose member source has series_cover_candidates -> EXCLUDED
		// - member-s / member-dirty-s: hidden union member series -> EXCLUDED
		// - canaryXfossilXs: ID where '_' wildcard in LIKE 'canary_fossil_%' would falsely match!
		`INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
		 ('ok-s', 'lib-direct', 'c-ok', 'Clean Direct Series', 'Clean', 1, '` + now + `', '` + now + `', 's1'),
		 ('bgm-s', 'lib-direct', 'c-bgm', 'Bangumi Bound Series', 'BGM', 3, '` + now + `', '` + now + `', 's1'),
		 ('manual-cand-s', 'lib-direct', 'c-mc', 'Manual Cover Series', 'MC', 1, '` + now + `', '` + now + `', 's1'),
		 ('union-clean-s', 'lib-union', 'c-uc', 'Clean Union Series', 'UC', 1, '` + now + `', '` + now + `', 's1'),
		 ('union-dirty-s', 'lib-union', 'c-ud', 'Dirty Union Series', 'UD', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-s', 'lib-member', 'c-m', 'Member Clean Series', 'M', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-dirty-s', 'lib-member', 'c-md', 'Member Dirty Series', 'MD', 1, '` + now + `', '` + now + `', 's1'),
		 ('canaryXfossilXs', 'lib-direct', 'c-lx', 'Underscore Wildcard Trap', 'LX', 1, '` + now + `', '` + now + `', 's1')`,

		`INSERT INTO union_series_sources(union_series_id, priority, source_series_id, source_library_id) VALUES
		 ('union-clean-s', 1, 'member-s', 'lib-member'),
		 ('union-dirty-s', 1, 'member-dirty-s', 'lib-member')`,

		`INSERT INTO series_metadata(series_id, bgm_subject_id, cover_source, updated_at) VALUES
		 ('bgm-s', 12345, 'auto', '` + now + `'),
		 ('manual-cand-s', 0, 'book', '` + now + `')`,
		`INSERT INTO series_cover_candidates(series_id, source_id, cover_kind, cover_ref, updated_at) VALUES
		 ('manual-cand-s', 'manual', 'imported_file', 'custom_manual.jpg', '` + now + `'),
		 ('member-dirty-s', 'ext_src', 'http_url', 'https://covers.example.test/member.jpg', '` + now + `')`,

		// Books:
		`INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id) VALUES
		 ('ok-b', 'ok-s', 'lib-direct', 'f:ok', 'c-ok', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('bgm-nobm-b', 'bgm-s', 'lib-direct', 'f:bgm1', 'c-bgm', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('bgm-auto-b', 'bgm-s', 'lib-direct', 'f:bgm2', 'c-bgm', 'v2.cbz', 1024, '', 'sha1', '` + mtime + `', 2, '` + now + `', '` + now + `', 's1'),
		 ('ok-bgm-book-override', 'bgm-s', 'lib-direct', 'f:bgm3', 'c-bgm', 'v3.cbz', 1024, '', 'sha1', '` + mtime + `', 3, '` + now + `', '` + now + `', 's1'),
		 ('custom-even-book-b', 'ok-s', 'lib-direct', 'f:cust', 'c-ok', 'v2.cbz', 1024, '', 'sha1', '` + mtime + `', 2, '` + now + `', '` + now + `', 's1'),
		 ('cand-b', 'ok-s', 'lib-direct', 'f:cand', 'c-ok', 'v3.cbz', 1024, '', 'sha1', '` + mtime + `', 3, '` + now + `', '` + now + `', 's1'),
		 ('union-clean-b', 'union-clean-s', 'lib-union', 'f:uc', 'c-uc', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('union-dirty-b', 'union-dirty-s', 'lib-union', 'f:ud', 'c-ud', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-b', 'member-s', 'lib-member', 'f:member', 'c-m', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-dirty-b', 'member-dirty-s', 'lib-member', 'f:md', 'c-md', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('manual-cand-b', 'manual-cand-s', 'lib-direct', 'f:mcb', 'c-mc', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('skip-missing-b', 'ok-s', 'lib-direct', 'f:miss', 'c-ok', 'v4.cbz', 1024, '', 'sha1', '` + mtime + `', 4, '` + now + `', '` + now + `', 's1'),
		 ('skip-empty-b', 'ok-s', 'lib-direct', 'f:empty', 'c-ok', 'v5.cbz', 1024, '', 'sha1', '` + mtime + `', 5, '` + now + `', '` + now + `', 's1'),
		 ('skip-unsafe-b', 'ok-s', 'lib-direct', 'f:unsafe', 'c-ok', 'v6.cbz', 1024, '', 'sha1', '` + mtime + `', 6, '` + now + `', '` + now + `', 's1'),
		 ('skip-badver-b', 'ok-s', 'lib-direct', 'f:badver', 'c-ok', 'v7.cbz', 1024, '', 'sha1', '` + mtime + `', 7, '` + now + `', '` + now + `', 's1'),
		 ('skip-symlink-b', 'ok-s', 'lib-direct', 'f:sym', 'c-ok', 'v8.cbz', 1024, '', 'sha1', '` + mtime + `', 8, '` + now + `', '` + now + `', 's1'),
		 ('canaryXfossilXb', 'canaryXfossilXs', 'lib-direct', 'f:lx', 'c-lx', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1')`,

		`INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id, source_size) VALUES
		 ('union-clean-b', 1, 'member-b', 'lib-member', 1024),
		 ('union-dirty-b', 1, 'member-dirty-b', 'lib-member', 1024)`,

		`INSERT INTO book_metadata(book_id, cover_source, custom_cover_path, bgm_subject_id, updated_at) VALUES
		 ('bgm-auto-b', 'auto', '', 0, '` + now + `'),
		 ('ok-bgm-book-override', 'book', '', 0, '` + now + `'),
		 ('custom-even-book-b', 'book', 'uploaded_custom.jpg', 0, '` + now + `'),
		 ('cand-b', 'auto', '', 0, '` + now + `'),
		 ('member-dirty-b', 'auto', '', 54321, '` + now + `')`,
		`INSERT INTO book_cover_candidates(book_id, source_id, cover_kind, cover_ref, updated_at)
		 VALUES('cand-b', 'ext_src', 'http_url', 'https://covers.example.test/1.jpg', '` + now + `')`,

		`INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at) VALUES
		 ('ok-s', 'ok-b', '` + mkVer("f:ok") + `', 'ok_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('bgm-s', 'bgm-nobm-b', '` + mkVer("f:bgm1") + `', 'bgm_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('manual-cand-s', 'manual-cand-b', '` + mkVer("f:mcb") + `', 'manual_cand_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-clean-s', 'union-clean-b', '` + mkVer("f:uc") + `', 'union_clean_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-dirty-s', 'union-dirty-b', '` + mkVer("f:ud") + `', 'union_dirty_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('member-s', 'member-b', '` + mkVer("f:member") + `', 'member_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,

		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at) VALUES
		 ('ok-b', '` + mkVer("f:ok") + `', 'ok_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('bgm-nobm-b', '` + mkVer("f:bgm1") + `', 'bgm_series_nobm_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('bgm-auto-b', '` + mkVer("f:bgm2") + `', 'bgm_series_auto_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('ok-bgm-book-override', '` + mkVer("f:bgm3") + `', 'ok_bgm_book_override.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('custom-even-book-b', '` + mkVer("f:cust") + `', 'custom_even_book_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('cand-b', '` + mkVer("f:cand") + `', 'cand_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-clean-b', '` + mkVer("f:uc") + `', 'union_clean_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-dirty-b', '` + mkVer("f:ud") + `', 'union_dirty_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('member-b', '` + mkVer("f:member") + `', 'member_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-missing-b', '` + mkVer("f:miss") + `', 'does_not_exist.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-empty-b', '` + mkVer("f:empty") + `', 'empty_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-unsafe-b', '` + mkVer("f:unsafe") + `', '../escape.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-badver-b', 'stale:wrong:version', 'ok_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('canaryXfossilXb', '` + mkVer("f:lx") + `', 'like_tricky_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,
	}
	if hasSymlink {
		stmts = append(stmts,
			`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
			 VALUES('skip-symlink-b', '`+mkVer("f:sym")+`', 'symlink_b.png', 'image/png', 1, 1, 69, 1, '`+now+`', '`+now+`')`,
		)
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed stmt (%s): %v", stmt, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstDir, "--synth-extmeta-rows", "10",
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("prepare failed: %v\nstderr=%s", err, prepErr.String())
	}
	var rep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &rep); err != nil {
		t.Fatalf("parse prepare JSON: %v", err)
	}

	sampledReal := make(map[string]bool)
	for _, item := range rep.SampledThumbnails {
		if !item.IsSentinel {
			sampledReal[item.Kind+":"+item.InternalID] = true
		}
	}

	// Must include genuinely direct covers, clean union covers (no source-side metadata overrides),
	// AND the underscore-wildcard-trap non-sentinel book.
	for _, want := range []string{
		"series:ok-s",
		"series:union-clean-s",
		"book:ok-b",
		"book:union-clean-b",
		"book:ok-bgm-book-override",
		"book:canaryXfossilXb",
	} {
		if !sampledReal[want] {
			t.Fatalf("expected %s to be sampled, got sampledReal=%+v", want, sampledReal)
		}
	}
	// Must EXCLUDE Bangumi-bound series/books, custom covers even with cover_source='book',
	// manual series_cover_candidates, book_cover_candidates, union items with source-side overrides,
	// and hidden union member libraries.
	for _, forbidden := range []string{
		"series:bgm-s",
		"series:manual-cand-s",
		"series:union-dirty-s",
		"series:member-s",
		"book:bgm-nobm-b",
		"book:bgm-auto-b",
		"book:custom-even-book-b",
		"book:cand-b",
		"book:union-dirty-b",
		"book:member-b",
	} {
		if sampledReal[forbidden] {
			t.Fatalf("forbidden cover %s leaked into real-cover sampling! sampledReal=%+v", forbidden, sampledReal)
		}
	}

	// Verify observable skip counters.
	for reason, wantMin := range map[string]int{
		"missing_file":    1,
		"invalid_size":    1,
		"unsafe_name":     1,
		"invalid_version": 1,
	} {
		if rep.SampledThumbnailSkips[reason] < wantMin {
			t.Fatalf("sampledThumbnailSkips[%q] = %d, want >= %d (all=%+v)",
				reason, rep.SampledThumbnailSkips[reason], wantMin, rep.SampledThumbnailSkips)
		}
	}
	if hasSymlink && rep.SampledThumbnailSkips["symlink"] < 1 {
		t.Fatalf("sampledThumbnailSkips[\"symlink\"] = %d, want >= 1 (all=%+v)",
			rep.SampledThumbnailSkips["symlink"], rep.SampledThumbnailSkips)
	}

	// Verify exact ASCII range cleanup preserved canaryXfossilXs & canaryXfossilXb (NOT falsely matched by LIKE '_').
	dstDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	var trickyCnt int
	if err := dstDB.QueryRow(`SELECT COUNT(*) FROM books WHERE id = 'canaryXfossilXb'`).Scan(&trickyCnt); err != nil || trickyCnt != 1 {
		_ = dstDB.Close()
		t.Fatalf("non-sentinel canaryXfossilXb was erroneously deleted! count=%d err=%v", trickyCnt, err)
	}
	_ = dstDB.Close()

	// Part 2: Zero-real-sample safeguard — when eligible direct-thumbnail rows exist in DB
	// yet 0 real thumbnails can be copied from disk, prepare MUST fail clearly!
	srcEmptyDisk := filepath.Join(root, "src-zero-real")
	dstEmptyDisk := filepath.Join(root, "dst-zero-real")
	if err := os.MkdirAll(srcEmptyDisk, 0o700); err != nil {
		t.Fatal(err)
	}
	zStore, err := database.OpenWithOptions(filepath.Join(srcEmptyDisk, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zStore.ClaimAdmin(ctx, "realadmin", "RealAdminPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
		 VALUES('lib-z', 'Z', 'local', 'local:z', '/tmp/z', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
		 VALUES('s-z', 'lib-z', 'c-z', 'Z Series', 'Z', 1, '` + now + `', '` + now + `', 's1')`,
		`INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id)
		 VALUES('b-z', 's-z', 'lib-z', 'f:z', 'c-z', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1')`,
		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
		 VALUES('b-z', '` + mkVer("f:z") + `', 'missing_on_disk.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,
	} {
		if _, err := zStore.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := zStore.Close(); err != nil {
		t.Fatal(err)
	}
	var zOut, zErr bytes.Buffer
	err = run(ctx, []string{
		"prepare", "--src-data-dir", srcEmptyDisk, "--dst-data-dir", dstEmptyDisk, "--synth-extmeta-rows", "10",
	}, &zOut, &zErr)
	if err == nil || !strings.Contains(err.Error(), "zero real thumbnails copied") {
		t.Fatalf("expected zero-real-sample safeguard failure, got err=%v", err)
	}
}
func TestCanaryPrepPreV470SchemaEndToEndPrepareUpgradeAuditAndThumbnailProbes(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "pre-v470-src")
	thumbsDir := filepath.Join(root, "live-thumbs")
	dstDir := filepath.Join(root, "sandbox")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(thumbsDir, filepath.FromSlash(seriesThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}

	srcMainPath := filepath.Join(srcDir, mainDBFilename)
	seedPreV470LegacyMainDB(t, srcMainPath)

	// Provide ONLY 2 real matching thumbnails in --thumbs-src-dir so the remaining >= 13
	// real series probes exercise existing-row & new-row non-placeholder PNG materialization.
	thumb1Bytes, err := makeDeterministicProbePNG("external-thumb-1")
	if err != nil {
		t.Fatal(err)
	}
	thumb2Bytes, err := makeDeterministicProbePNG("external-thumb-2")
	if err != nil {
		t.Fatal(err)
	}
	t1Path := filepath.Join(thumbsDir, filepath.FromSlash(seriesThumbsRelDir), "s_legacy_001.png")
	t2Path := filepath.Join(thumbsDir, "thumbnails", "s_legacy_002.png")
	if err := os.WriteFile(t1Path, thumb1Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(t2Path, thumb2Bytes, 0o600); err != nil {
		t.Fatal(err)
	}

	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	for _, p := range []string{srcMainPath, t1Path, t2Path} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	beforeSrcMain := snapshotFile(t, srcMainPath)
	beforeT1 := snapshotFile(t, t1Path)
	beforeT2 := snapshotFile(t, t2Path)

	// 1. Run `canaryprep prepare --preserve-versions --thumbs-src-dir` on pre-v4.7.0 backup.
	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--preserve-versions",
		"--thumbs-src-dir", thumbsDir,
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("prepare pre-v4.7.0 failed: %v\nstderr=%s", err, prepErr.String())
	}

	// Source DB and --thumbs-src-dir files remain 100% untouched.
	assertFileUnchanged(t, srcMainPath, beforeSrcMain)
	assertFileUnchanged(t, t1Path, beforeT1)
	assertFileUnchanged(t, t2Path, beforeT2)

	var prepRep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &prepRep); err != nil {
		t.Fatalf("parse prepare JSON: %v", err)
	}
	if !prepRep.SentinelsInjected || prepRep.SentinelCapabilities == nil {
		t.Fatalf("expected sentinels & capabilities populated, got %+v", prepRep)
	}
	if prepRep.SentinelCapabilities.BookThumbnails || prepRep.SentinelCapabilities.EPUBLayoutVersion || prepRep.SentinelCapabilities.Kobo {
		t.Fatalf("expected absent pre-v4.7.0 tables/cols marked false in SentinelCapabilities, got %+v", *prepRep.SentinelCapabilities)
	}
	if !prepRep.SentinelCapabilities.SeriesThumbnails || !prepRep.SentinelCapabilities.ZipIndexes || !prepRep.SentinelCapabilities.Union {
		t.Fatalf("expected present pre-v4.7.0 tables marked true in SentinelCapabilities, got %+v", *prepRep.SentinelCapabilities)
	}

	realThumbCnt := 0
	for _, item := range prepRep.SampledThumbnails {
		if item.ExpectedSHA256 == "" {
			t.Fatalf("sampled thumbnail missing expected_sha256: %+v", item)
		}
		if !item.IsSentinel {
			realThumbCnt++
		}
	}
	if realThumbCnt < 15 {
		t.Fatalf("expected >= 15 real accessible thumbnails with --thumbs-src-dir, got %d (total=%d)",
			realThumbCnt, len(prepRep.SampledThumbnails))
	}

	prepReportPath := filepath.Join(root, "pre470-prepare-report.json")
	if err := os.WriteFile(prepReportPath, prepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Run real database.OpenWithOptions + RunStartupUpgrade (authentic pre-v4.7.0 -> current migration).
	dstMainPath := filepath.Join(dstDir, mainDBFilename)
	upStore, err := database.OpenWithOptions(dstMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("database.OpenWithOptions on pre-v4.7.0 sandbox: %v", err)
	}
	if err := upStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = upStore.Close()
		t.Fatalf("RunStartupUpgrade on pre-v4.7.0 sandbox: %v", err)
	}
	if err := upStore.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Run `canaryprep audit-upgraded` -> 9-dim conservation + 5 sentinels + resolved TSID probes ALL PASS!
	var auditOut, auditErr bytes.Buffer
	if err := run(ctx, []string{
		"audit-upgraded",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
	}, &auditOut, &auditErr); err != nil {
		t.Fatalf("audit-upgraded failed: %v\nstdout=%s\nstderr=%s", err, auditOut.String(), auditErr.String())
	}
	var auditRep verifyReport
	if err := json.Unmarshal(auditOut.Bytes(), &auditRep); err != nil {
		t.Fatalf("parse audit-upgraded JSON: %v", err)
	}
	if !auditRep.Passed || auditRep.ConservationAudit == nil || !auditRep.ConservationAudit.Passed || !auditRep.ConservationAudit.SentinelsVerified {
		t.Fatalf("expected audit-upgraded PASS, got %+v", auditRep)
	}
	if auditRep.ConservationAudit.Post.SeriesTotal != 16 || auditRep.ConservationAudit.Post.BooksTotal != 16 ||
		auditRep.ConservationAudit.Post.ValidSeriesThumbnails != 15 || auditRep.ConservationAudit.Post.ValidZipIndexes != 6 ||
		auditRep.ConservationAudit.Post.ReadProgressTotal != 5 || auditRep.ConservationAudit.Post.ReadProgressCompleted != 2 ||
		auditRep.ConservationAudit.Post.CollectionSeriesTotal != 3 || auditRep.ConservationAudit.Post.ReadlistBooksTotal != 2 ||
		auditRep.ConservationAudit.Post.SeriesTagsTotal == nil || *auditRep.ConservationAudit.Post.SeriesTagsTotal != 4 {
		t.Fatalf("unexpected post-upgrade conservation counts: %+v", auditRep.ConservationAudit.Post)
	}

	// 4. Run `canaryprep resolve-thumbnail-probes --expect-upgraded` and verify >= 15 real TSID bare /thumbnail probes.
	var probeOut, probeErr bytes.Buffer
	if err := run(ctx, []string{
		"resolve-thumbnail-probes",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
		"--expect-upgraded",
	}, &probeOut, &probeErr); err != nil {
		t.Fatalf("resolve-thumbnail-probes failed: %v\nstdout=%s\nstderr=%s", err, probeOut.String(), probeErr.String())
	}
	var probeRep resolveThumbnailProbesReport
	if err := json.Unmarshal(probeOut.Bytes(), &probeRep); err != nil {
		t.Fatalf("parse resolve-thumbnail-probes JSON: %v", err)
	}
	if !probeRep.Passed || len(probeRep.Probes) < 15 {
		t.Fatalf("expected >= 15 resolved probes, got passed=%v count=%d", probeRep.Passed, len(probeRep.Probes))
	}
	for _, p := range probeRep.Probes {
		if !id.IsCanonicalTSID(p.PublicID) {
			t.Fatalf("probe %+v publicId is not canonical TSID", p)
		}
		if strings.Contains(p.Endpoint, "placeholder") || !strings.HasSuffix(p.Endpoint, "/thumbnail") {
			t.Fatalf("probe %+v endpoint must be bare /thumbnail without placeholder", p)
		}
		if p.ExpectedSHA256 == "" {
			t.Fatalf("probe %+v missing expected_sha256", p)
		}
	}

	// 5. Boot real MangaAlpha app on the upgraded sandbox and probe EVERY bare /thumbnail URL via HTTP.
	keyBytes, err := os.ReadFile(prepRep.APIKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dstDir,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          time.Hour,
			FTSStartDelay:           time.Hour,
			GalleryMaintenanceDelay: time.Hour,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New on upgraded pre-v4.7.0 sandbox: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = a.Shutdown(shutCtx)
		cancel()
		_ = a.Close()
		if exitErr := <-errCh; exitErr != nil {
			t.Logf("app exit: %v", exitErr)
		}
	}()

	origin := "http://" + a.ListenAddr()
	httpClient := &http.Client{Timeout: 5 * time.Second}
	if err := waitForHealthNotUpgrading(ctx, httpClient, origin, 15*time.Second); err != nil {
		t.Fatal(err)
	}

	for _, p := range probeRep.Probes {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+p.Endpoint, nil)
		req.Header.Set("X-API-Key", string(keyBytes))
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			t.Fatalf("GET %s failed: %v", p.Endpoint, reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s (%s %s) = %d, want 200 (body=%q)", p.Endpoint, p.Kind, p.InternalID, res.StatusCode, string(body))
		}
		if gotHash := sha256HexBytes(body); gotHash != p.ExpectedSHA256 {
			t.Fatalf("GET %s sha256 = %s, want %s", p.Endpoint, gotHash, p.ExpectedSHA256)
		}
		img, _, decErr := image.Decode(bytes.NewReader(body))
		if decErr != nil {
			t.Fatalf("GET %s invalid image bytes: %v", p.Endpoint, decErr)
		}
		_, _, _, alpha := img.At(0, 0).RGBA()
		if alpha != 0xffff {
			t.Fatalf("GET %s returned transparent pixel alpha=%x, want opaque non-placeholder", p.Endpoint, alpha)
		}
	}

	// 6. Verify resolveEntityForAudit id_aliases fallback when a PK is rewritten.
	aliasDBPath := filepath.Join(root, "alias-check.db")
	aliasDB, err := sql.Open("sqlite", database.SQLiteFileURI(aliasDBPath, "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	defer aliasDB.Close()
	if _, err := aliasDB.ExecContext(ctx, `
CREATE TABLE series (id TEXT PRIMARY KEY, short_id TEXT NOT NULL DEFAULT '', cid TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '');
CREATE TABLE id_aliases (old_id TEXT PRIMARY KEY, new_id TEXT NOT NULL);
INSERT INTO series(id, short_id, cid, name) VALUES('01J9ABCDEF123', '01J9ABCDEF123', 'cid_alias_1', 'Alias Series');
INSERT INTO id_aliases(old_id, new_id) VALUES('s_old_long_id', '01J9ABCDEF123');
`); err != nil {
		t.Fatal(err)
	}
	resID, pubID, ok := resolveEntityForAudit(ctx, aliasDB, "series", "s_old_long_id", "cid", "cid_alias_1")
	if !ok || resID != "01J9ABCDEF123" || pubID != "01J9ABCDEF123" {
		t.Fatalf("id_aliases resolution = (%q, %q, %v), want (01J9ABCDEF123, 01J9ABCDEF123, true)", resID, pubID, ok)
	}
}
func TestCanaryPrepTrack1AdjacentUpgradedEndToEnd(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "track1-src")
	dstDir := filepath.Join(root, "track1-sandbox")
	if err := os.MkdirAll(filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}

	// Build a genuine already-upgraded Track 1 source data directory:
	// seed realistic data + real series/book thumbnails, then run real
	// database.OpenWithOptions + RunStartupUpgrade so all real rows possess
	// canonical 13-char TSIDs, aligned sort keys, aligned derived versions,
	// FTS v4, and ready markers ('1').
	_, _ = seedRealisticSourceDataDir(t, srcDir)

	srcMainPath := filepath.Join(srcDir, mainDBFilename)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sThumbBytes, err := makeDeterministicProbePNG("track1-real-series-1")
	if err != nil {
		t.Fatal(err)
	}
	bThumbBytes, err := makeDeterministicProbePNG("track1-real-book-1")
	if err != nil {
		t.Fatal(err)
	}
	sThumbPath := filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir), "ser-1.png")
	bThumbPath := filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir), "book-1.png")
	if err := os.WriteFile(sThumbPath, sThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bThumbPath, bThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Attach valid thumbnails + zip_indexes + read progress to the source book/series
	// and clear readiness flags so RunStartupUpgrade migrates the source DB cleanly.
	srcRW, err := openReadWriteSQLite(srcMainPath)
	if err != nil {
		t.Fatal(err)
	}
	bookVer := canaryBookVersion(canaryBookRow{
		fileID: "file-1",
		name:   "vol01.cbz",
		size:   1024,
	})
	for _, stmt := range []string{
		`INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
		 VALUES('ser-1', 'book-1', '` + bookVer + `', 'ser-1.png', 'image/png', 8, 8, ` + fmt.Sprintf("%d", len(sThumbBytes)) + `, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
		 VALUES('book-1', '` + bookVer + `', 'book-1.png', 'image/png', 8, 8, ` + fmt.Sprintf("%d", len(bThumbBytes)) + `, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at)
		 VALUES('book-1', '` + bookVer + `', 2, '[{"number":1,"name":"001.png","mediaType":"image/png","size":64}]', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at)
		 VALUES('admin', 'book-1', 'ser-1', 0, 5, '` + now + `', NULL, '` + now + `')`,
		`DELETE FROM settings WHERE key IN ('short_id_v1_ready', 'series_sort_keys_v2', 'book_version_v2_ready')`,
	} {
		if _, err := srcRW.ExecContext(ctx, stmt); err != nil {
			_ = srcRW.Close()
			t.Fatalf("seed track1 source stmt (%s): %v", stmt, err)
		}
	}
	_, _ = srcRW.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	_ = srcRW.Close()

	srcStore, err := database.OpenWithOptions(srcMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("open source store for authentic upgrade: %v", err)
	}
	if err := srcStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = srcStore.Close()
		t.Fatalf("upgrade track1 source store: %v", err)
	}
	if err := srcStore.Close(); err != nil {
		t.Fatal(err)
	}

	// Snapshot source files before prepare to prove 0-byte writes to source.
	srcBgmPath := filepath.Join(srcDir, bangumiDirName, bangumiDBFilename)
	srcFTSPath := filepath.Join(srcDir, bangumiDirName, bangumiFTSFilename)
	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	watched := []string{srcMainPath, srcBgmPath, srcFTSPath, sThumbPath, bThumbPath}
	before := make(map[string]fileFingerprint, len(watched))
	for _, p := range watched {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
		before[p] = snapshotFile(t, p)
	}

	// 1. Run `canaryprep prepare --preserve-versions --ensure-aux-surgical-exercise`.
	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--preserve-versions",
		"--ensure-aux-surgical-exercise",
		"--synth-extmeta-rows", "50",
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("track1 prepare failed: %v\nstderr=%s", err, prepErr.String())
	}
	for _, p := range watched {
		assertFileUnchanged(t, p, before[p])
	}

	var prepRep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &prepRep); err != nil {
		t.Fatalf("decode track1 prepare JSON: %v", err)
	}
	if !prepRep.PreserveVersions || !prepRep.EnsureAuxSurgicalExercise || !prepRep.SentinelsInjected {
		t.Fatalf("unexpected track1 prepare flags: %+v", prepRep)
	}
	if prepRep.Rollbacks.ShortIDReadyReset || prepRep.Rollbacks.SeriesSortKeysV2Reset || prepRep.Rollbacks.BookVersionV2Reset ||
		prepRep.Rollbacks.MainFTSSeriesVersion != "" || prepRep.Rollbacks.MainFTSBooksVersion != "" {
		t.Fatalf("track1 must preserve main DB version markers, got rollbacks=%+v", prepRep.Rollbacks)
	}
	if !prepRep.Rollbacks.BangumiRelIdxDropped || prepRep.Rollbacks.BangumiTermsVersion != "5" ||
		prepRep.Rollbacks.BangumiFTSVersion != "3" || !prepRep.SynthExtmeta || prepRep.Rollbacks.ExtmetaCJKVersionsSet != 1 {
		t.Fatalf("track1 expected auxiliary surgical exercise rollbacks, got %+v", prepRep.Rollbacks)
	}

	prepReportPath := filepath.Join(root, "track1-prepare-report.json")
	if err := os.WriteFile(prepReportPath, prepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify BEFORE booting server that all 5 tables have 0 empty short_id (including all injected sentinels)
	// and that S4 union zip_indexes are pre-populated in canonical aligned state.
	dstMainPath := filepath.Join(dstDir, mainDBFilename)
	preCheckDB, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
		var emptyCnt int
		if err := preCheckDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl+` WHERE short_id = ''`).Scan(&emptyCnt); err != nil || emptyCnt != 0 {
			_ = preCheckDB.Close()
			t.Fatalf("track1 pre-boot empty short_id count in %s = %d (err=%v), want 0", tbl, emptyCnt, err)
		}
	}
	var s4ZipCnt int
	if err := preCheckDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id IN (?, ?, ?)`,
		canaryFossilBookS4ID, canaryFossilBookS4S2ID, canaryFossilBookS4S3ID,
	).Scan(&s4ZipCnt); err != nil || s4ZipCnt != 3 {
		_ = preCheckDB.Close()
		t.Fatalf("track1 pre-boot S4 union zip_indexes count = %d (err=%v), want 3", s4ZipCnt, err)
	}
	_ = preCheckDB.Close()

	// 2. Real `database.OpenWithOptions` + `RunStartupUpgrade`: confirm server SKIPS main-DB migration!
	chkStore, err := database.OpenWithOptions(dstMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("open track1 sandbox store: %v", err)
	}
	needsUpgrade, err := chkStore.NeedsStartupUpgrade(ctx)
	if err != nil {
		_ = chkStore.Close()
		t.Fatalf("NeedsStartupUpgrade: %v", err)
	}
	if needsUpgrade {
		_ = chkStore.Close()
		t.Fatal("expected already-upgraded Track 1 main DB to skip main migration (NeedsStartupUpgrade == false)")
	}
	if err := chkStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = chkStore.Close()
		t.Fatalf("RunStartupUpgrade on Track 1 sandbox: %v", err)
	}
	if err := chkStore.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Boot real MangaAlpha app so auxiliary surgical upgrades (Bangumi v5->v6 + rev idx,
	// Bangumi FTS v3->v4, synthetic Extmeta v1->v2) execute, then probe EVERY bare /thumbnail URL via HTTP.
	keyBytes, err := os.ReadFile(prepRep.APIKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dstDir,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          10 * time.Millisecond,
			FTSStartDelay:           10 * time.Millisecond,
			GalleryMaintenanceDelay: 10 * time.Millisecond,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New on Track 1 sandbox: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start on Track 1 sandbox: %v", err)
	}
	origin := "http://" + a.ListenAddr()
	httpClient := &http.Client{Timeout: 5 * time.Second}
	if err := waitForHealthNotUpgrading(ctx, httpClient, origin, 30*time.Second); err != nil {
		_ = a.Close()
		t.Fatal(err)
	}

	// Wait for auxiliary DB surgical upgrades to finish converging.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var pollOut, pollErr bytes.Buffer
		if run(ctx, []string{"verify", "--data-dir", dstDir, "--expect-upgraded", "--prepare-report", prepReportPath}, &pollOut, &pollErr) == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = a.Close()
			t.Fatalf("timed out waiting for Track 1 aux surgical upgrades; last verify output:\n%s", pollOut.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 4. Run `resolve-thumbnail-probes --expect-upgraded` and probe EVERY bare /thumbnail URL via HTTP!
	var probeOut, probeErr bytes.Buffer
	if err := run(ctx, []string{
		"resolve-thumbnail-probes",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
		"--expect-upgraded",
	}, &probeOut, &probeErr); err != nil {
		_ = a.Close()
		t.Fatalf("resolve-thumbnail-probes --expect-upgraded failed: %v\nstdout=%s\nstderr=%s",
			err, probeOut.String(), probeErr.String())
	}
	var probeRep resolveThumbnailProbesReport
	if err := json.Unmarshal(probeOut.Bytes(), &probeRep); err != nil {
		_ = a.Close()
		t.Fatalf("decode probe report: %v", err)
	}
	if !probeRep.Passed || len(probeRep.Probes) < 6 {
		_ = a.Close()
		t.Fatalf("expected >= 6 probes (4 sentinels + 2 real), got passed=%v count=%d", probeRep.Passed, len(probeRep.Probes))
	}
	for _, p := range probeRep.Probes {
		if !id.IsCanonicalTSID(p.PublicID) {
			_ = a.Close()
			t.Fatalf("probe %+v publicId is not canonical 13-char TSID", p)
		}
		if strings.Contains(p.Endpoint, "placeholder") || !strings.HasSuffix(p.Endpoint, "/thumbnail") {
			_ = a.Close()
			t.Fatalf("probe %+v endpoint must be bare /thumbnail", p)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+p.Endpoint, nil)
		req.Header.Set("X-API-Key", string(keyBytes))
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			_ = a.Close()
			t.Fatalf("GET %s failed: %v", p.Endpoint, reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			_ = a.Close()
			t.Fatalf("GET %s (%s %s) = %d, want 200 (body=%q)", p.Endpoint, p.Kind, p.InternalID, res.StatusCode, string(body))
		}
		if gotHash := sha256HexBytes(body); gotHash != p.ExpectedSHA256 {
			_ = a.Close()
			t.Fatalf("GET %s sha256 = %s, want %s", p.Endpoint, gotHash, p.ExpectedSHA256)
		}
		img, _, decErr := image.Decode(bytes.NewReader(body))
		if decErr != nil {
			_ = a.Close()
			t.Fatalf("GET %s invalid image bytes: %v", p.Endpoint, decErr)
		}
		_, _, _, alpha := img.At(0, 0).RGBA()
		if alpha != 0xffff {
			_ = a.Close()
			t.Fatalf("GET %s returned transparent pixel alpha=%x, want opaque non-placeholder", p.Endpoint, alpha)
		}
	}

	shutCtx, cancelShut := context.WithTimeout(ctx, 10*time.Second)
	defer cancelShut()
	if err := a.Shutdown(shutCtx); err != nil {
		t.Fatalf("app.Shutdown: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
	select {
	case srvErr := <-errCh:
		if srvErr != nil {
			t.Fatalf("server exited with error: %v", srvErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server exit channel")
	}

	// 5. Post-shutdown `audit-upgraded --expect-upgraded` -> 100% PASS (main + aux + 9-dim conservation + S1-S5)!
	var auditOut, auditErr bytes.Buffer
	if err := run(ctx, []string{
		"audit-upgraded",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
		"--expect-upgraded",
	}, &auditOut, &auditErr); err != nil {
		t.Fatalf("audit-upgraded --expect-upgraded failed: %v\nstdout=%s\nstderr=%s",
			err, auditOut.String(), auditErr.String())
	}
	var auditRep verifyReport
	if err := json.Unmarshal(auditOut.Bytes(), &auditRep); err != nil {
		t.Fatalf("decode audit-upgraded JSON: %v", err)
	}
	if !auditRep.Passed ||
		auditRep.ConservationAudit == nil ||
		!auditRep.ConservationAudit.Passed ||
		!auditRep.ConservationAudit.SentinelsVerified ||
		auditRep.ShortIDReady != "1" ||
		auditRep.SeriesSortKeysV2 != "1" ||
		auditRep.BookVersionV2Ready != "1" ||
		auditRep.BangumiTermsVersion != "6" ||
		!auditRep.BangumiRelRevIndex ||
		auditRep.BangumiFTSVersion != "4" ||
		len(auditRep.Sidecars) != 1 ||
		auditRep.Sidecars[0].CJKIndexVersion != "2" {
		t.Fatalf("unexpected Track 1 audit-upgraded report: %+v", auditRep)
	}

	// 6. Partial-flag adaptability (v4.7.1 state: short_id_v1_ready='1' & series_sort_keys_v2='1',
	// book_version_v2_ready absent): sentinels get canonical TSIDs + aligned mtimes, legacy derived
	// versions + omitted S4 zip_indexes; RunStartupUpgrade runs Path 3 and audit-upgraded PASSES!
	partialSrc := filepath.Join(root, "partial-v471-src")
	partialDst := filepath.Join(root, "partial-v471-dst")
	if err := os.MkdirAll(filepath.Join(partialSrc, filepath.FromSlash(seriesThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(partialSrc, filepath.FromSlash(bookThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialSrc, filepath.FromSlash(seriesThumbsRelDir), "ser-1.png"), sThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialSrc, filepath.FromSlash(bookThumbsRelDir), "book-1.png"), bThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuumIntoReadOnly(ctx, srcMainPath, filepath.Join(partialSrc, mainDBFilename)); err != nil {
		t.Fatal(err)
	}
	pRW, err := openReadWriteSQLite(filepath.Join(partialSrc, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pRW.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, bookVersionV2SettingKey); err != nil {
		_ = pRW.Close()
		t.Fatal(err)
	}
	_, _ = pRW.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	_ = pRW.Close()

	var pPrepOut, pPrepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", partialSrc, "--dst-data-dir", partialDst, "--preserve-versions",
	}, &pPrepOut, &pPrepErr); err != nil {
		t.Fatalf("partial prepare failed: %v\nstderr=%s", err, pPrepErr.String())
	}
	pPrepPath := filepath.Join(root, "partial-prepare.json")
	if err := os.WriteFile(pPrepPath, pPrepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-upgrade: S4 union zip_indexes must still be absent (left for Path 3 resurrection),
	// while sentinel short_ids are already canonical 13-char TSIDs.
	pRO, err := openReadOnlySQLite(filepath.Join(partialDst, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	var pS4ZipCnt, pEmptyShort int
	_ = pRO.QueryRowContext(ctx, `SELECT COUNT(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id IN (?, ?, ?)`,
		canaryFossilBookS4ID, canaryFossilBookS4S2ID, canaryFossilBookS4S3ID).Scan(&pS4ZipCnt)
	_ = pRO.QueryRowContext(ctx, `SELECT COUNT(*) FROM books WHERE short_id = ''`).Scan(&pEmptyShort)
	_ = pRO.Close()
	if pS4ZipCnt != 0 || pEmptyShort != 0 {
		t.Fatalf("partial pre-upgrade expected (s4Zip=0, emptyShort=0), got (%d, %d)", pS4ZipCnt, pEmptyShort)
	}

	pStore, err := database.OpenWithOptions(filepath.Join(partialDst, mainDBFilename), database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = pStore.Close()
		t.Fatalf("partial RunStartupUpgrade: %v", err)
	}
	if err := pStore.Close(); err != nil {
		t.Fatal(err)
	}

	var pAuditOut, pAuditErr bytes.Buffer
	if err := run(ctx, []string{
		"audit-upgraded", "--data-dir", partialDst, "--prepare-report", pPrepPath, "--expect-upgraded",
	}, &pAuditOut, &pAuditErr); err != nil {
		t.Fatalf("partial audit-upgraded failed: %v\nstdout=%s\nstderr=%s", err, pAuditOut.String(), pAuditErr.String())
	}
}
