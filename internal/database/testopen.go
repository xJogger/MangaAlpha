package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const testStoreDSNQuery = "_txlock=immediate&_pragma=busy_timeout(30000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-16384)&_pragma=temp_store(MEMORY)"

var (
	testTemplateOnce  sync.Once
	testTemplateBytes []byte
	testTemplateErr   error
)

func loadTestTemplateDB() ([]byte, error) {
	testTemplateOnce.Do(func() {
		tmpDir, err := os.MkdirTemp("", "fk115-db-template-*")
		if err != nil {
			testTemplateErr = fmt.Errorf("create template temp dir: %w", err)
			return
		}
		defer os.RemoveAll(tmpDir)

		tmplPath := filepath.Join(tmpDir, "template.db")
		store, err := Open(tmplPath)
		if err != nil {
			testTemplateErr = fmt.Errorf("initialize template database: %w", err)
			return
		}
		if _, err := store.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			_ = store.Close()
			testTemplateErr = fmt.Errorf("checkpoint template WAL: %w", err)
			return
		}
		if err := store.Close(); err != nil {
			testTemplateErr = fmt.Errorf("close template database: %w", err)
			return
		}
		if walInfo, err := os.Stat(tmplPath + "-wal"); err == nil && walInfo.Size() > 0 {
			testTemplateErr = fmt.Errorf("template WAL not cleanly flushed (%d bytes remaining)", walInfo.Size())
			return
		}
		raw, err := os.ReadFile(tmplPath)
		if err != nil {
			testTemplateErr = fmt.Errorf("read template database: %w", err)
			return
		}
		testTemplateBytes = raw
	})
	return testTemplateBytes, testTemplateErr
}

// OpenTestStore clones a process-wide cleanly migrated empty SQLite template
// database to path and opens a fresh isolated *Store without re-running schema
// and migration setup. It panics outside `go test` and never modifies
// production Open() behavior.
//
// Tests that specifically verify schema creation, legacy upgrades, trigger
// drift repair, migration PRAGMA cache_size restoration, or first-time rollup
// backfill must call Open() directly instead of OpenTestStore(). INVARIANT(§5.8)
func OpenTestStore(tb testing.TB, path string) (*Store, error) {
	if tb == nil || !testing.Testing() {
		panic("database.OpenTestStore may only be called from tests")
	}
	tb.Helper()

	// Never overwrite an already-created database (e.g., reopen or legacy-upgrade tests).
	if _, err := os.Stat(path); err == nil {
		return Open(path)
	}

	raw, err := loadTestTemplateDB()
	if err != nil {
		return nil, err
	}
	registerCJKSQLFunctions()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}

	dsn := SQLiteFileURI(path, testStoreDSNQuery)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)

	ftsCtx, ftsCancel := context.WithCancel(context.Background())
	absPath := path
	if resolved, aErr := filepath.Abs(path); aErr == nil {
		absPath = filepath.Clean(resolved)
	}
	s := &Store{
		db:             db,
		path:           absPath,
		basicAuthCache: make(map[string]time.Time),
		ftsStopCtx:     ftsCtx,
		ftsStopCancel:  ftsCancel,
		ftsWake:        make(chan struct{}, 1),
	}
	s.startSearchFTSWorker()
	return s, nil
}
