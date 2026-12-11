package database

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestOpenTestStoreMatchesFreshOpenAndIsolatesState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fresh, err := Open(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatalf("Open(fresh): %v", err)
	}
	defer fresh.Close()

	cloned, err := OpenTestStore(t, filepath.Join(t.TempDir(), "cloned.db"))
	if err != nil {
		t.Fatalf("OpenTestStore(cloned): %v", err)
	}
	defer cloned.Close()

	readSchemaObjects := func(s *Store) map[string]string {
		t.Helper()
		rows, err := s.DB().QueryContext(ctx, `SELECT type || ':' || name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY 1`)
		if err != nil {
			t.Fatalf("query sqlite_master: %v", err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatalf("scan sqlite_master: %v", err)
			}
			out[k] = v
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows sqlite_master: %v", err)
		}
		return out
	}

	if got, want := readSchemaObjects(cloned), readSchemaObjects(fresh); !reflect.DeepEqual(got, want) {
		t.Fatalf("cloned sqlite_master objects diverged from fresh Open (cloned=%d fresh=%d)", len(got), len(want))
	}

	var journalMode string
	if err := cloned.DB().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}
	var cacheSize int
	if err := cloned.DB().QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		t.Fatalf("PRAGMA cache_size: %v", err)
	}
	if cacheSize != defaultSQLiteCacheSizeKB {
		t.Fatalf("cache_size = %d, want %d", cacheSize, defaultSQLiteCacheSizeKB)
	}
	var fk int
	if err := cloned.DB().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}

	// Verify concurrent clones are isolated and reopening an existing path preserves data.
	existingPath := filepath.Join(t.TempDir(), "existing.db")
	var wg sync.WaitGroup
	for i := range 4 {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := filepath.Join(t.TempDir(), "concurrent.db")
			if idx == 0 {
				p = existingPath
			}
			s, err := OpenTestStore(t, p)
			if err != nil {
				t.Errorf("concurrent OpenTestStore(%d): %v", idx, err)
				return
			}
			if err := s.SetSetting(ctx, "isolation_key", string(rune('a'+idx))); err != nil {
				t.Errorf("SetSetting(%d): %v", idx, err)
			}
			got, err := s.GetSetting(ctx, "isolation_key")
			if err != nil || got != string(rune('a'+idx)) {
				t.Errorf("GetSetting(%d) = %q, err=%v", idx, got, err)
			}
			if err := s.Close(); err != nil {
				t.Errorf("Close(%d): %v", idx, err)
			}
		}()
	}
	wg.Wait()

	reopened, err := OpenTestStore(t, existingPath)
	if err != nil {
		t.Fatalf("reopen existing via OpenTestStore: %v", err)
	}
	defer reopened.Close()
	val, err := reopened.GetSetting(ctx, "isolation_key")
	if err != nil || val != "a" {
		t.Fatalf("reopen existing setting = %q, err=%v, want \"a\"", val, err)
	}
}
