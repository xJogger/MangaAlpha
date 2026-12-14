package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestBookReadProgressClientUpdatedAtGuardsCrossDeviceRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "progress-ts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, s, "lib", "ser", "book-1")
	book := Book{ID: "book-1", SeriesID: "ser"}
	scope := WithUserScope(ctx, UserScope{UserID: "reader", AllLibraries: true})

	// Seed server progress updated at T0.
	serverTime := time.Now().UTC().Truncate(time.Second)
	execV33(t, s, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,updated_at)
VALUES('reader','book-1','ser',0,20,?,?)`,
		serverTime.Format(time.RFC3339Nano), serverTime.Format(time.RFC3339Nano))

	// 1. Stale client replay (5s older than server, exceeding 2s tolerance) -> ErrStaleBookProgressWrite, DB untouched.
	stalePage := 5
	staleCtx := WithBookProgressClientUpdatedAt(scope, serverTime.Add(-5*time.Second))
	if err := s.UpdateBookReadProgress(staleCtx, book, nil, &stalePage); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale UpdateBookReadProgress err = %v, want ErrStaleBookProgressWrite", err)
	}
	if err := s.DeleteBookReadProgress(staleCtx, book.ID); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale DeleteBookReadProgress err = %v, want ErrStaleBookProgressWrite", err)
	}
	got, found, err := s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 20 {
		t.Fatalf("stale replay mutated DB progress: %+v found=%v err=%v", got, found, err)
	}

	// 2. Within 2s tolerance (1s older) -> allowed.
	nearPage := 22
	nearCtx := WithBookProgressClientUpdatedAt(scope, serverTime.Add(-1*time.Second))
	if err := s.UpdateBookReadProgress(nearCtx, book, nil, &nearPage); err != nil {
		t.Fatalf("within-tolerance UpdateBookReadProgress err = %v", err)
	}
	got, found, err = s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 22 {
		t.Fatalf("expected page=22, got %+v found=%v err=%v", got, found, err)
	}

	// 3. Newer client delete succeeds and writes tombstone; stale replay afterwards cannot resurrect deleted progress.
	if err := s.DeleteBookReadProgress(WithBookProgressClientUpdatedAt(scope, time.Now().UTC().Add(time.Second)), book.ID); err != nil {
		t.Fatalf("fresh DeleteBookReadProgress err = %v", err)
	}
	if err := s.UpdateBookReadProgress(staleCtx, book, nil, &stalePage); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale replay after newer delete err = %v, want ErrStaleBookProgressWrite", err)
	}
	if _, found, err := s.BookReadProgress(scope, book.ID); err != nil || found {
		t.Fatalf("stale replay resurrected deleted progress: found=%v err=%v", found, err)
	}
}

func TestBookReadProgressNASClockSkew60sSameDeviceAndBaselineCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "progress-skew-60s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, s, "lib", "ser", "book-skew")
	if err := s.RecordArchiveIndexBuild(ctx, "book-skew", "v1", `["1.jpg","2.jpg","3.jpg","4.jpg","5.jpg","6.jpg","7.jpg","8.jpg","9.jpg","10.jpg","11.jpg","12.jpg","13.jpg","14.jpg","15.jpg","16.jpg","17.jpg","18.jpg","19.jpg","20.jpg","21.jpg","22.jpg","23.jpg","24.jpg","25.jpg"]`, 25, 0); err != nil {
		t.Fatal(err)
	}
	book := Book{ID: "book-skew", SeriesID: "ser"}
	user, err := s.CreateUser(ctx, CreateUserInput{
		Username: "skew-reader", Password: t.Name() + "-pass", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := WithUserScope(ctx, user.Scope())

	writerA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	writerB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	// Device A writes page 10 online at NAS server clock T_nas (60s ahead of browser clock).
	p10 := 10
	res10, err := s.UpdateBookReadProgressWithResult(WithBookProgressOrder(scope, writerA, 10), book, nil, &p10)
	if err != nil {
		t.Fatalf("device A online page 10 err = %v", err)
	}
	if res10.Completed || res10.NewlyCompleted || res10.UpdatedAt.IsZero() {
		t.Fatalf("unexpected page 10 result: %+v", res10)
	}
	nasBaseline := res10.UpdatedAt

	// 1. +60s NAS clock skew: Device A drafts page 11 offline 1s later with browser Date.now() 59s BEHIND NAS clock.
	//    Because last_writer_id == writerA, same-device pass-through allows seq=11 even WITHOUT baseline header!
	p11 := 11
	skewClientTime := nasBaseline.Add(-59 * time.Second)
	sameDevCtx := WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerA, 11), skewClientTime)
	res11, err := s.UpdateBookReadProgressWithResult(sameDevCtx, book, nil, &p11)
	if err != nil {
		t.Fatalf("same-device +60s clock skew draft rejected unexpectedly: %v", err)
	}
	if res11.Completed || res11.NewlyCompleted {
		t.Fatalf("page 11 should not be completed: %+v", res11)
	}
	got, found, err := s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 11 {
		t.Fatalf("expected page=11 after same-device skew replay, got %+v found=%v err=%v", got, found, err)
	}

	// Same-device stale sequence (seq=9 < 11) is STILL rejected by monotonic sequence lock!
	p9 := 9
	staleSeqCtx := WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerA, 9), nasBaseline.Add(time.Minute))
	if err := s.UpdateBookReadProgress(staleSeqCtx, book, nil, &p9); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("same-device stale sequence err = %v, want ErrStaleBookProgressWrite", err)
	}

	// 2. Cross-device write with server-clock CAS baseline: Device B read the book at res11.UpdatedAt,
	//    went offline with +60s NAS skew (client clock 59s behind), and replays page 12 with baseline = res11.UpdatedAt.
	p12 := 12
	bBaselineCtx := WithBookProgressBaselineUpdatedAt(
		WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerB, 1), res11.UpdatedAt.Add(-59*time.Second)),
		res11.UpdatedAt,
	)
	res12, err := s.UpdateBookReadProgressWithResult(bBaselineCtx, book, nil, &p12)
	if err != nil {
		t.Fatalf("cross-device CAS baseline under +60s clock skew err = %v", err)
	}
	got, found, err = s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 12 {
		t.Fatalf("expected page=12 after baseline CAS replay, got %+v found=%v err=%v", got, found, err)
	}

	// 3. Another device (Device B) advances to page 20 at T_b = res12.UpdatedAt + 5s.
	//    Device A's stale offline draft (writerA seq=12, baseline = res11.UpdatedAt) MUST yield (ErrStaleBookProgressWrite)!
	laterTime := res12.UpdatedAt.Add(5 * time.Second).Format(time.RFC3339Nano)
	execV33(t, s, `UPDATE book_read_progress SET page=20, updated_at=? WHERE user_id=? AND book_id='book-skew'`, laterTime, user.ID)
	execV33(t, s, `UPDATE book_progress_write_order SET sequence=2, updated_at=? WHERE user_id=? AND book_id='book-skew' AND writer_id=?`, laterTime, user.ID, writerB)

	p13 := 13
	staleACtx := WithBookProgressBaselineUpdatedAt(
		WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerA, 12), res11.UpdatedAt.Add(-58*time.Second)),
		res11.UpdatedAt,
	)
	if err := s.UpdateBookReadProgress(staleACtx, book, nil, &p13); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale device A draft after device B advance err = %v, want ErrStaleBookProgressWrite", err)
	}
	got, found, err = s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 20 {
		t.Fatalf("stale device A draft rolled back device B progress: %+v found=%v err=%v", got, found, err)
	}

	// 4. Unordered cross-device write (e.g. Kobo without writerId) advancing updated_at after writerB
	//    invalidates writerB's same-device pass-through so writerB's stale draft cannot roll back Kobo!
	koboTime := res12.UpdatedAt.Add(15 * time.Second).Format(time.RFC3339Nano)
	execV33(t, s, `UPDATE book_read_progress SET page=23, updated_at=? WHERE user_id=? AND book_id='book-skew'`, koboTime, user.ID)
	p14 := 14
	staleBCtx := WithBookProgressBaselineUpdatedAt(
		WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerB, 3), res12.UpdatedAt.Add(-55*time.Second)),
		res12.UpdatedAt,
	)
	if err := s.UpdateBookReadProgress(staleBCtx, book, nil, &p14); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale device B draft after unordered Kobo write err = %v, want ErrStaleBookProgressWrite", err)
	}
	got, found, err = s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 23 {
		t.Fatalf("stale device B draft rolled back Kobo progress: %+v found=%v err=%v", got, found, err)
	}

	// 5. Verify UpdateBookReadProgressWithResult NewlyCompleted transitions (P2-2).
	pLast := 25
	resDone1, err := s.UpdateBookReadProgressWithResult(scope, book, nil, &pLast)
	if err != nil {
		t.Fatalf("last page write err = %v", err)
	}
	if !resDone1.Completed || !resDone1.NewlyCompleted {
		t.Fatalf("first completion = %+v, want Completed=true NewlyCompleted=true", resDone1)
	}
	resDone2, err := s.UpdateBookReadProgressWithResult(scope, book, nil, &pLast)
	if err != nil {
		t.Fatalf("repeat last page write err = %v", err)
	}
	if !resDone2.Completed || resDone2.NewlyCompleted {
		t.Fatalf("repeat completion = %+v, want Completed=true NewlyCompleted=false", resDone2)
	}
}

func TestDeleteBookReadProgressRFC3339NanoAndCalibratedWriteAfterTombstone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "progress-delete-nano.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, s, "lib", "ser", "book-del")
	book := Book{ID: "book-del", SeriesID: "ser"}
	user, err := s.CreateUser(ctx, CreateUserInput{
		Username: "del-nano-reader", Password: t.Name() + "-pass", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := WithUserScope(ctx, user.Scope())

	writerA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	writerB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	// 1. Device A writes progress, then Device B deletes it immediately (potentially within the same wall-clock second).
	p10 := 10
	res10, err := s.UpdateBookReadProgressWithResult(WithBookProgressOrder(scope, writerA, 1), book, nil, &p10)
	if err != nil {
		t.Fatalf("initial write: %v", err)
	}
	if err := s.DeleteBookReadProgress(WithBookProgressOrder(scope, writerB, 1), book.ID); err != nil {
		t.Fatalf("DeleteBookReadProgress: %v", err)
	}

	var rawDeletedAt string
	if err := s.DB().QueryRowContext(ctx, `
SELECT deleted_at FROM book_read_progress_tombstones WHERE user_id=? AND book_id='book-del'`, user.ID).Scan(&rawDeletedAt); err != nil {
		t.Fatalf("query tombstone: %v", err)
	}
	deletedAt, err := time.Parse(time.RFC3339Nano, rawDeletedAt)
	if err != nil {
		t.Fatalf("tombstone deleted_at %q is not valid RFC3339Nano: %v", rawDeletedAt, err)
	}
	// Nanosecond precision guarantees tombstone never truncates backward before the write it deleted.
	if deletedAt.Before(res10.UpdatedAt) {
		t.Fatalf("tombstone deleted_at %s truncated before prior updated_at %s", deletedAt.Format(time.RFC3339Nano), res10.UpdatedAt.Format(time.RFC3339Nano))
	}

	// 2. Stale offline draft older than the tombstone is rejected without resurrecting progress.
	pStale := 4
	staleCtx := WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerA, 2), deletedAt.Add(-5*time.Second))
	if err := s.UpdateBookReadProgress(staleCtx, book, nil, &pStale); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale write after tombstone err = %v, want ErrStaleBookProgressWrite", err)
	}

	// 3. Calibrated write newer than the tombstone (with server baseline or calibrated client timestamp) persists cleanly.
	p3 := 3
	calibratedCtx := WithBookProgressBaselineUpdatedAt(
		WithBookProgressClientUpdatedAt(WithBookProgressOrder(scope, writerA, 3), deletedAt.Add(50*time.Millisecond)),
		deletedAt,
	)
	if err := s.UpdateBookReadProgress(calibratedCtx, book, nil, &p3); err != nil {
		t.Fatalf("calibrated write after tombstone err = %v", err)
	}
	got, found, err := s.BookReadProgress(scope, book.ID)
	if err != nil || !found || got.Page == nil || *got.Page != 3 {
		t.Fatalf("expected page=3 after calibrated write, got %+v found=%v err=%v", got, found, err)
	}
}
