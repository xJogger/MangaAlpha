package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/libc"
)

type capturedLogEntry struct {
	Level   slog.Level
	Message string
	Attrs   map[string]any
}

type captureSlogHandler struct {
	mu      sync.Mutex
	entries []capturedLogEntry
}

func (h *captureSlogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.entries = append(h.entries, capturedLogEntry{
		Level:   r.Level,
		Message: r.Message,
		Attrs:   attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *captureSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureSlogHandler) slowEntries() []capturedLogEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []capturedLogEntry
	for _, e := range h.entries {
		if e.Message == "sqlite slow query" {
			out = append(out, e)
		}
	}
	return out
}

func (h *captureSlogHandler) reset() {
	h.mu.Lock()
	h.entries = nil
	h.mu.Unlock()
}

// delayTestDriver wraps a base driver.Driver and sleeps per operation when enabled,
// giving deterministic timing for slow-query driver unit tests without CPU flakiness.
type delayTestDriver struct {
	base  driver.Driver
	delay time.Duration
}

func (d *delayTestDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &delayTestConn{inner: c, delay: d.delay}, nil
}

type delayTestConn struct {
	inner driver.Conn
	delay time.Duration
}

func (c *delayTestConn) Prepare(query string) (driver.Stmt, error) {
	time.Sleep(c.delay)
	st, err := c.inner.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &delayTestStmt{inner: st, delay: c.delay}, nil
}

func (c *delayTestConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	time.Sleep(c.delay)
	var (
		st  driver.Stmt
		err error
	)
	if pc, ok := c.inner.(driver.ConnPrepareContext); ok {
		st, err = pc.PrepareContext(ctx, query)
	} else {
		st, err = c.inner.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &delayTestStmt{inner: st, delay: c.delay}, nil
}

func (c *delayTestConn) Close() error              { return c.inner.Close() }
func (c *delayTestConn) Begin() (driver.Tx, error) { return c.inner.Begin() } //nolint:staticcheck // SA1019

func (c *delayTestConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	time.Sleep(c.delay)
	if bt, ok := c.inner.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	return c.inner.Begin() //nolint:staticcheck // SA1019
}

func (c *delayTestConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	time.Sleep(c.delay)
	return c.inner.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *delayTestConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	time.Sleep(c.delay)
	return c.inner.(driver.QueryerContext).QueryContext(ctx, query, args)
}

type delayTestStmt struct {
	inner driver.Stmt
	delay time.Duration
}

func (s *delayTestStmt) Close() error  { return s.inner.Close() }
func (s *delayTestStmt) NumInput() int { return s.inner.NumInput() }
func (s *delayTestStmt) Exec(args []driver.Value) (driver.Result, error) {
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return s.ExecContext(context.Background(), named)
}
func (s *delayTestStmt) Query(args []driver.Value) (driver.Rows, error) {
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return s.QueryContext(context.Background(), named)
}
func (s *delayTestStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	time.Sleep(s.delay)
	return s.inner.(driver.StmtExecContext).ExecContext(ctx, args)
}
func (s *delayTestStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	time.Sleep(s.delay)
	return s.inner.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func TestSlowQueryDriverLogsSlowOpsSilentFastOpsAndRedactsSecrets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	baseDrv, err := resolveSQLiteBaseDriver("sqlite")
	if err != nil {
		t.Fatalf("resolveSQLiteBaseDriver: %v", err)
	}

	// 1. Fast queries (< threshold) MUST emit zero WARN logs.
	fastHandler := &captureSlogHandler{}
	fastCfg := newSlowQueryConfig(500*time.Millisecond, slog.New(fastHandler))
	fastDB := sql.OpenDB(&slowQueryConnector{
		base: baseDrv,
		dsn:  SQLiteFileURI(filepath.Join(t.TempDir(), "fast.db"), "_pragma=journal_mode(WAL)"),
		cfg:  fastCfg,
	})
	defer fastDB.Close()

	if _, err := fastDB.ExecContext(ctx, `CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fastDB.ExecContext(ctx, `INSERT INTO kv(k, v) VALUES(?, ?)`, "k1", "v1"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := fastDB.QueryRowContext(ctx, `SELECT v FROM kv WHERE k = ?`, "k1").Scan(&got); err != nil || got != "v1" {
		t.Fatalf("fast select = %q err=%v", got, err)
	}
	if slow := fastHandler.slowEntries(); len(slow) != 0 {
		t.Fatalf("fast queries emitted %d slow query logs, want 0: %+v", len(slow), slow)
	}

	// 2. Slow queries (>= threshold) MUST emit structured WARN logs with op/duration_ms/sql
	//    and MUST NEVER leak bound parameter values or inline sensitive literals/comments.
	slowHandler := &captureSlogHandler{}
	const threshold = 25 * time.Millisecond
	slowCfg := newSlowQueryConfig(threshold, slog.New(slowHandler))
	slowDB := sql.OpenDB(&slowQueryConnector{
		base: &delayTestDriver{base: baseDrv, delay: 40 * time.Millisecond},
		dsn:  SQLiteFileURI(filepath.Join(t.TempDir(), "slow.db"), "_pragma=journal_mode(WAL)"),
		cfg:  slowCfg,
	})
	defer slowDB.Close()

	if _, err := slowDB.ExecContext(ctx, `CREATE TABLE auth_test (id TEXT PRIMARY KEY, secret TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	slowHandler.reset()

	const (
		boundPassword = "SuperSecretPassword_999!"
		boundToken    = "tok_live_secret_xyz987"
		inlineSecret  = "inline_cookie_secret_456"
		inlineComment = "secret_comment_777"
		privatePath   = "/volume1/private/secret_library.db"
	)

	// Slow ExecContext with sensitive bound args.
	if _, err := slowDB.ExecContext(ctx,
		`INSERT INTO auth_test(id, secret) VALUES(?, ?) /* `+inlineComment+` */`,
		boundToken, boundPassword,
	); err != nil {
		t.Fatal(err)
	}

	// Slow QueryContext with inline string literal & path.
	rows, err := slowDB.QueryContext(ctx,
		`SELECT id FROM auth_test WHERE secret = '`+inlineSecret+`' OR id = '`+privatePath+`' OR id = ?`,
		boundToken,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	// Slow prepared statement (PrepareContext + StmtExecContext + StmtQueryContext).
	stmt, err := slowDB.PrepareContext(ctx, `SELECT id FROM auth_test WHERE id = ?`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	var scannedID string
	if err := stmt.QueryRowContext(ctx, boundToken).Scan(&scannedID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}

	entries := slowHandler.slowEntries()
	if len(entries) < 4 {
		t.Fatalf("expected >= 4 slow query WARN entries (exec, query, prepare, stmt_query), got %d: %+v", len(entries), entries)
	}

	seenOps := map[string]bool{}
	forbiddenSecrets := []string{boundPassword, boundToken, inlineSecret, inlineComment, privatePath}
	for _, entry := range entries {
		if entry.Level != slog.LevelWarn {
			t.Fatalf("expected LevelWarn, got %v", entry.Level)
		}
		op, _ := entry.Attrs["op"].(string)
		seenOps[op] = true
		durMS, ok := entry.Attrs["duration_ms"].(int64)
		if !ok || durMS < threshold.Milliseconds() {
			t.Fatalf("entry op=%q duration_ms=%v, want >= %d", op, entry.Attrs["duration_ms"], threshold.Milliseconds())
		}
		sqlStr, _ := entry.Attrs["sql"].(string)
		if sqlStr == "" {
			t.Fatalf("entry op=%q missing sql attribute", op)
		}
		serialized := fmt.Sprint(entry.Attrs)
		for _, secret := range forbiddenSecrets {
			if strings.Contains(serialized, secret) {
				t.Fatalf("slow query log leaked sensitive value %q in %s", secret, serialized)
			}
		}
	}
	for _, wantOp := range []string{"exec", "query", "prepare", "stmt_query"} {
		if !seenOps[wantOp] {
			t.Fatalf("missing slow query log for op=%q; got ops=%v", wantOp, seenOps)
		}
	}
}

func TestSlowQueryDriverCapturesSQLiteLockWaitAndPoolWaitAndRawHandles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	handler := &captureSlogHandler{}
	const threshold = 40 * time.Millisecond
	dbPath := filepath.Join(t.TempDir(), "lockwait.db")
	store, err := OpenWithOptions(dbPath, OpenOptions{
		Logger:             slog.New(handler),
		SlowQueryThreshold: threshold,
		DeferFTSStart:      true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer store.Close()

	// 1. Verify conn.Raw still exposes modernc db/tls fields transparently for perf gates.
	conn, err := store.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		rv := reflect.ValueOf(raw)
		if rv.Kind() != reflect.Pointer || rv.IsNil() {
			return fmt.Errorf("unexpected raw type %T", raw)
		}
		elem := rv.Elem()
		dbField := elem.FieldByName("db")
		tlsField := elem.FieldByName("tls")
		if !dbField.IsValid() || dbField.Kind() != reflect.Uintptr || dbField.Uint() == 0 {
			return fmt.Errorf("mirrored db handle missing or zero on %T", raw)
		}
		if !tlsField.IsValid() || tlsField.Type() != reflect.TypeFor[*libc.TLS]() || tlsField.IsNil() {
			return fmt.Errorf("mirrored tls pointer missing or nil on %T", raw)
		}
		return nil
	}); err != nil {
		_ = conn.Close()
		t.Fatalf("conn.Raw compatibility check failed: %v", err)
	}
	_ = conn.Close()

	// 2. Real SQLite write-lock contention: Goroutine 1 holds BEGIN IMMEDIATE for 110ms,
	//    Goroutine 2 blocks waiting on the lock and MUST trigger a slow-query WARN without leaking bound values.
	handler.reset()
	const secretVal = "locked_secret_token_abc123"
	txStarted := make(chan struct{})
	releaseTx := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- store.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings(key,value,updated_at) VALUES('lock_holder','1',?)`, nowText()); err != nil {
				return err
			}
			close(txStarted)
			<-releaseTx
			return nil
		})
	}()

	<-txStarted
	waiterDone := make(chan error, 1)
	go func() {
		waiterDone <- store.SetSetting(ctx, "lock_waiter_key", secretVal)
	}()

	time.Sleep(110 * time.Millisecond)
	close(releaseTx)

	if err := <-txDone; err != nil {
		t.Fatalf("lock holder tx: %v", err)
	}
	if err := <-waiterDone; err != nil {
		t.Fatalf("lock waiter write: %v", err)
	}

	lockEntries := handler.slowEntries()
	foundLockSlow := false
	for _, entry := range lockEntries {
		if strings.Contains(fmt.Sprint(entry.Attrs), secretVal) {
			t.Fatalf("lock-wait slow query log leaked bound secret %q: %+v", secretVal, entry.Attrs)
		}
		if dur, ok := entry.Attrs["duration_ms"].(int64); ok && dur >= threshold.Milliseconds() {
			foundLockSlow = true
		}
	}
	if !foundLockSlow {
		t.Fatalf("expected SQLite write-lock wait >= %v to emit slow query WARN, got %+v", threshold, lockEntries)
	}

	// 3. Connection-pool wait (MaxOpenConns=1): blocked beginDBTx acquisition emits op="acquire_conn".
	poolHandler := &captureSlogHandler{}
	poolStore, err := OpenWithOptions(filepath.Join(t.TempDir(), "poolwait.db"), OpenOptions{
		Logger:             slog.New(poolHandler),
		SlowQueryThreshold: threshold,
		DeferFTSStart:      true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions(pool): %v", err)
	}
	defer poolStore.Close()
	poolStore.DB().SetMaxOpenConns(1)
	poolStore.DB().SetMaxIdleConns(1)
	poolHandler.reset()

	poolHeld := make(chan struct{})
	poolRelease := make(chan struct{})
	holderErr := make(chan error, 1)
	go func() {
		holderErr <- poolStore.WithTx(ctx, func(tx *sql.Tx) error {
			close(poolHeld)
			<-poolRelease
			return nil
		})
	}()
	<-poolHeld
	poolWaiterErr := make(chan error, 1)
	go func() {
		poolWaiterErr <- poolStore.WithTx(ctx, func(tx *sql.Tx) error {
			return nil
		})
	}()
	time.Sleep(90 * time.Millisecond)
	close(poolRelease)
	if err := <-holderErr; err != nil {
		t.Fatalf("pool holder: %v", err)
	}
	if err := <-poolWaiterErr; err != nil {
		t.Fatalf("pool waiter: %v", err)
	}

	foundAcquire := false
	for _, e := range poolHandler.slowEntries() {
		if e.Attrs["op"] == "acquire_conn" {
			foundAcquire = true
		}
	}
	if !foundAcquire {
		t.Fatalf("expected pool-wait acquire_conn WARN log, got %+v", poolHandler.slowEntries())
	}
}

func TestSanitizeSlowQuerySQL(t *testing.T) {
	t.Parallel()
	in := `SELECT id, token -- private_comment_abc
FROM auth_sessions /* block_secret_xyz */
WHERE token = 'Bearer eyJhbGciOiJIUzI1NiJ9.secret'
  AND raw_blob = X'deadbeef'
  AND path = '/home/alice/secret.db'
  AND note = 'it''s a ''quoted'' secret'`
	got := sanitizeSlowQuerySQL(in)
	for _, forbidden := range []string{"private_comment_abc", "block_secret_xyz", "eyJhbGciOiJIUzI1NiJ9", "deadbeef", "/home/alice/secret.db", "quoted"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("sanitizeSlowQuerySQL leaked %q in: %s", forbidden, got)
		}
	}
	if !strings.Contains(got, "WHERE token = '?'") || !strings.Contains(got, "raw_blob = X'?'") {
		t.Fatalf("sanitizeSlowQuerySQL unexpected template: %s", got)
	}

	longSQL := "SELECT " + strings.Repeat("col_a, ", 200) + "id FROM books"
	trunc := sanitizeSlowQuerySQL(longSQL)
	if len(trunc) > slowQueryMaxSQLLen+3 || !strings.HasSuffix(trunc, "...") {
		t.Fatalf("expected truncation <= %d+3 with '...', got len=%d: %q", slowQueryMaxSQLLen, len(trunc), trunc)
	}
}

func TestSlowQuerySanitizeQuoteLexing_R1P1_3(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		sql       string
		forbidden []string
		wantSub   []string
	}{
		{
			name:      "double_quoted_ident_with_apostrophe_before_single_quoted_password",
			sql:       `SELECT "user's_col" FROM t WHERE password = 'MyPlaintextPassword123!'`,
			forbidden: []string{"MyPlaintextPassword123!", "user's_col"},
			wantSub:   []string{`SELECT "?" FROM t WHERE password = '?'`},
		},
		{
			name:      "bracket_ident_with_apostrophe_before_double_quoted_token",
			sql:       `SELECT [a'b] FROM t WHERE token = "SecretDoubleQuoteToken"`,
			forbidden: []string{"SecretDoubleQuoteToken"},
			wantSub:   []string{`SELECT [a'b] FROM t WHERE token = "?"`},
		},
		{
			name:      "backtick_ident_with_apostrophe_before_single_quoted_key",
			sql:       "SELECT `col'name` FROM t WHERE key = 'MySecretKey'",
			forbidden: []string{"MySecretKey"},
			wantSub:   []string{"SELECT `col'name` FROM t WHERE key = '?'"},
		},
		{
			name:      "escaped_double_quotes_and_comment_markers_inside_double_quotes",
			sql:       `SELECT "esc""quote'/*--still_secret" FROM t WHERE p = 'SecretAfterDouble'`,
			forbidden: []string{"still_secret", "SecretAfterDouble"},
			wantSub:   []string{`SELECT "?" FROM t WHERE p = '?'`},
		},
		{
			name:      "escaped_backticks_and_comment_markers_inside_backticks",
			sql:       "SELECT `esc``tick'/*--` FROM t WHERE p = 'SecretAfterBacktick'",
			forbidden: []string{"SecretAfterBacktick"},
			wantSub:   []string{"FROM t WHERE p = '?'"},
		},
		{
			name:      "escaped_backticks_and_line_comment_inside_backticks",
			sql:       "SELECT `esc``tick'--col` FROM t WHERE p = 'SecretAfterBacktick2'",
			forbidden: []string{"SecretAfterBacktick2"},
			wantSub:   []string{"SELECT `esc``tick'--col` FROM t WHERE p = '?'"},
		},
		{
			name:      "comment_markers_inside_brackets",
			sql:       `SELECT [brack'/*--] FROM t WHERE p = 'SecretAfterBracket'`,
			forbidden: []string{"SecretAfterBracket"},
			wantSub:   []string{`FROM t WHERE p = '?'`},
		},
		{
			name:      "line_comment_inside_brackets",
			sql:       `SELECT [brack'--col] FROM t WHERE p = 'SecretAfterBracket2'`,
			forbidden: []string{"SecretAfterBracket2"},
			wantSub:   []string{`SELECT [brack'--col] FROM t WHERE p = '?'`},
		},
		{
			name:      "unclosed_backtick_does_not_leak_tail_secret",
			sql:       "SELECT `unclosed 'SecretUnclosedBacktick'",
			forbidden: []string{"SecretUnclosedBacktick"},
			wantSub:   []string{"SELECT `?`"},
		},
		{
			name:      "unclosed_bracket_does_not_leak_tail_secret",
			sql:       `SELECT [unclosed 'SecretUnclosedBracket'`,
			forbidden: []string{"SecretUnclosedBracket"},
			wantSub:   []string{`SELECT [?]`},
		},
		{
			name:      "unclosed_double_quote_does_not_leak_tail_secret",
			sql:       `SELECT "unclosed 'SecretUnclosedDouble'`,
			forbidden: []string{"SecretUnclosedDouble"},
			wantSub:   []string{`SELECT "?"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeSlowQuerySQL(tc.sql)
			for _, f := range tc.forbidden {
				if strings.Contains(got, f) {
					t.Fatalf("sanitizeSlowQuerySQL(%q) leaked %q in %q", tc.sql, f, got)
				}
			}
			for _, w := range tc.wantSub {
				if !strings.Contains(got, w) {
					t.Fatalf("sanitizeSlowQuerySQL(%q) = %q, want substring %q", tc.sql, got, w)
				}
			}
		})
	}

	// End-to-end check through slowQueryDriver WARN log emission.
	baseDrv, err := resolveSQLiteBaseDriver("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	handler := &captureSlogHandler{}
	db := sql.OpenDB(&slowQueryConnector{
		base: &delayTestDriver{base: baseDrv, delay: 30 * time.Millisecond},
		dsn:  SQLiteFileURI(filepath.Join(t.TempDir(), "quotes.db"), "_pragma=journal_mode(WAL)"),
		cfg:  newSlowQueryConfig(15*time.Millisecond, slog.New(handler)),
	})
	defer db.Close()
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `CREATE TABLE qtest ("user's_col" TEXT, password TEXT, token TEXT)`); err != nil {
		t.Fatal(err)
	}
	handler.reset()
	rows, err := db.QueryContext(ctx, `SELECT "user's_col" FROM qtest WHERE password = 'MyPlaintextPassword123!' OR token = "SecretDoubleQuoteToken"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	entries := handler.slowEntries()
	if len(entries) == 0 {
		t.Fatal("expected slow query WARN entry for quoted query")
	}
	for _, e := range entries {
		s := fmt.Sprint(e.Attrs)
		for _, forbidden := range []string{"MyPlaintextPassword123!", "SecretDoubleQuoteToken"} {
			if strings.Contains(s, forbidden) {
				t.Fatalf("slow query log leaked %q in %s", forbidden, s)
			}
		}
	}
}
