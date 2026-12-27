package database

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// IsBusyError reports SQLite write contention, including extended result codes.
func IsBusyError(err error) bool {
	if err == nil {
		return false
	}
	switch SQLiteErrorCode(err) & 0xff {
	case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") ||
		strings.Contains(message, "database table is locked") ||
		strings.Contains(message, "sqlite_busy") ||
		strings.Contains(message, "sqlite_locked")
}

// IsDiskFullError reports SQLite SQLITE_FULL (code 13, including extended result codes).
func IsDiskFullError(err error) bool {
	if err == nil {
		return false
	}
	if SQLiteErrorCode(err)&0xff == 13 { // SQLITE_FULL
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "sqlite_full") ||
		strings.Contains(message, "database or disk is full")
}

// SQLiteErrorCode returns the extended result code, or zero for non-SQLite errors.
func SQLiteErrorCode(err error) int {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code()
	}
	return 0
}

type optionalCacheWritesKey struct{}

// WithOptionalCacheWrites lets a page request use downloaded or rendered data
// when SQLite is too busy to persist a cache entry.
func WithOptionalCacheWrites(ctx context.Context, logger *slog.Logger) context.Context {
	if logger == nil {
		logger = slog.Default()
	}
	return context.WithValue(ctx, optionalCacheWritesKey{}, logger)
}

func OptionalCacheWrites(ctx context.Context) bool {
	return ctx.Value(optionalCacheWritesKey{}) != nil
}

// OptionalCacheWriteError must only be used for persistence, after data is available.
func OptionalCacheWriteError(ctx context.Context, operation string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	logger, ok := ctx.Value(optionalCacheWritesKey{}).(*slog.Logger)
	if ok && IsBusyError(err) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		logger.Warn("page cache write skipped", "operation", operation, "sqlite_code", SQLiteErrorCode(err))
		return nil
	}
	return err
}

// RetryOnBusy retries an operation that can safely be repeated after SQLITE_BUSY or SQLITE_LOCKED.
// maxAttempts includes the first call. The operation should use ctx for any blocking work.
func RetryOnBusy(ctx context.Context, maxAttempts int, fn func() error) error {
	backoff := 50 * time.Millisecond
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn()
		if !IsBusyError(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt >= maxAttempts {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(2*backoff, time.Second)
	}
}

func RetryOnBusyDefault(ctx context.Context, fn func() error) error {
	return RetryOnBusy(ctx, 8, fn)
}
