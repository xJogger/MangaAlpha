// INVARIANT(§2.1)

package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"modernc.org/libc"
)

const (
	defaultSlowQueryThreshold = 500 * time.Millisecond
	slowQueryMaxSQLLen        = 512
)

type slowQueryConfig struct {
	threshold time.Duration // 0 uses defaultSlowQueryThreshold; < 0 disables logging
	logger    *slog.Logger  // nil falls back to slog.Default()
}

func newSlowQueryConfig(threshold time.Duration, logger *slog.Logger) *slowQueryConfig {
	return &slowQueryConfig{
		threshold: threshold,
		logger:    logger,
	}
}

func (c *slowQueryConfig) effectiveThreshold() time.Duration {
	if c == nil || c.threshold == 0 {
		return defaultSlowQueryThreshold
	}
	if c.threshold < 0 {
		return 0
	}
	return c.threshold
}

func (c *slowQueryConfig) effectiveLogger() *slog.Logger {
	if c != nil && c.logger != nil {
		return c.logger
	}
	return slog.Default()
}

// logSlow emits a structured WARN log for any SQLite operation whose total
// elapsed time (including lock wait) reaches or exceeds the threshold.
// Bound parameter values are structurally excluded from the signature so
// credentials, tokens, cookies, and storage secrets can never enter logs.
func (c *slowQueryConfig) logSlow(op, rawSQL string, elapsed time.Duration, err error) {
	logger := c.effectiveLogger()
	sanitizedSQL := sanitizeSlowQuerySQL(rawSQL)
	durMS := elapsed.Milliseconds()
	if err != nil {
		logger.Warn("sqlite slow query",
			"op", op,
			"duration_ms", durMS,
			"sql", sanitizedSQL,
			"err", diagnostics.SanitizeText(err.Error()),
		)
		return
	}
	logger.Warn("sqlite slow query",
		"op", op,
		"duration_ms", durMS,
		"sql", sanitizedSQL,
	)
}

// sanitizeSlowQuerySQL normalizes whitespace, strips SQL comments, handles all
// SQLite quoting forms (single-quoted literals, hex blobs, double-quoted
// DQS literals/identifiers, backtick and bracket identifiers), applies
// diagnostics.SanitizeText, and truncates safely on a UTF-8 rune boundary.
func sanitizeSlowQuerySQL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), slowQueryMaxSQLLen+16))
	lastSpace := true
	writeSpace := func() {
		if !lastSpace && b.Len() > 0 {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	for i := 0; i < len(trimmed); {
		ch := trimmed[i]
		// Strip single-line SQL comments: -- ...
		if ch == '-' && i+1 < len(trimmed) && trimmed[i+1] == '-' {
			i += 2
			for i < len(trimmed) && trimmed[i] != '\n' {
				i++
			}
			writeSpace()
			continue
		}
		// Strip block SQL comments: /* ... */
		if ch == '/' && i+1 < len(trimmed) && trimmed[i+1] == '*' {
			i += 2
			for i+1 < len(trimmed) && !(trimmed[i] == '*' && trimmed[i+1] == '/') {
				i++
			}
			if i+1 < len(trimmed) {
				i += 2
			} else {
				i = len(trimmed)
			}
			writeSpace()
			continue
		}
		// Mask hex blob literals X'...' / x'...'
		if (ch == 'X' || ch == 'x') && i+1 < len(trimmed) && trimmed[i+1] == '\'' &&
			(i == 0 || !isSQLIdentByte(trimmed[i-1])) {
			i += 2
			for i < len(trimmed) {
				if trimmed[i] == '\'' {
					i++
					if i < len(trimmed) && trimmed[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			b.WriteString("X'?'")
			lastSpace = false
			continue
		}
		// Mask single-quoted string literals '...'
		if ch == '\'' {
			i++
			for i < len(trimmed) {
				if trimmed[i] == '\'' {
					i++
					if i < len(trimmed) && trimmed[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			b.WriteString("'?'")
			lastSpace = false
			continue
		}
		// Mask double-quoted tokens "..." (SQLite DQS_DML string literals or
		// quoted identifiers) so embedded quotes/comments cannot desync the
		// lexer and double-quoted secrets never leak.
		if ch == '"' {
			i++
			for i < len(trimmed) {
				if trimmed[i] == '"' {
					i++
					if i < len(trimmed) && trimmed[i] == '"' {
						i++
						continue
					}
					break
				}
				i++
			}
			b.WriteString(`"?"`)
			lastSpace = false
			continue
		}
		// Consume backtick-quoted SQLite identifiers `...` (with `` escaping)
		// without letting inner quotes or comment markers trigger other branches.
		if ch == '`' {
			start := i
			i++
			closed := false
			for i < len(trimmed) {
				if trimmed[i] == '`' {
					i++
					if i < len(trimmed) && trimmed[i] == '`' {
						i++
						continue
					}
					closed = true
					break
				}
				i++
			}
			if closed {
				b.WriteString(trimmed[start:i])
			} else {
				b.WriteString("`?`")
			}
			lastSpace = false
			continue
		}
		// Consume bracket-quoted SQLite identifiers [...] without letting inner
		// quotes or comment markers trigger other branches.
		if ch == '[' {
			start := i
			i++
			closed := false
			for i < len(trimmed) {
				if trimmed[i] == ']' {
					i++
					closed = true
					break
				}
				i++
			}
			if closed {
				b.WriteString(trimmed[start:i])
			} else {
				b.WriteString("[?]")
			}
			lastSpace = false
			continue
		}
		// Collapse whitespace.
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			writeSpace()
			i++
			continue
		}
		b.WriteByte(ch)
		lastSpace = false
		i++
	}
	cleaned := diagnostics.SanitizeText(strings.TrimSpace(b.String()))
	return truncateSlowQuerySQL(cleaned, slowQueryMaxSQLLen)
}

func isSQLIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func truncateSlowQuerySQL(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "..."
}

var (
	sqliteBaseDriversMu sync.RWMutex
	sqliteBaseDrivers   = make(map[string]driver.Driver)
)

func resolveSQLiteBaseDriver(driverName string) (driver.Driver, error) {
	if strings.TrimSpace(driverName) == "" {
		driverName = "sqlite"
	}
	sqliteBaseDriversMu.RLock()
	drv, ok := sqliteBaseDrivers[driverName]
	sqliteBaseDriversMu.RUnlock()
	if ok && drv != nil {
		return drv, nil
	}
	tmpDB, err := sql.Open(driverName, "")
	if err != nil {
		return nil, err
	}
	drv = tmpDB.Driver()
	_ = tmpDB.Close()
	if drv == nil {
		return nil, errors.New("resolved nil sqlite driver")
	}
	sqliteBaseDriversMu.Lock()
	sqliteBaseDrivers[driverName] = drv
	sqliteBaseDriversMu.Unlock()
	return drv, nil
}

// OpenSQLiteWithSlowQuery opens a SQLite *sql.DB wrapped with structured
// slow-query WARN logging (including lock wait). threshold == 0 defaults to
// 500ms; threshold < 0 disables logging; nil logger falls back to slog.Default().
func OpenSQLiteWithSlowQuery(driverName, dsn string, threshold time.Duration, logger *slog.Logger) (*sql.DB, error) {
	return openSQLiteDriverWithConfig(driverName, dsn, newSlowQueryConfig(threshold, logger))
}

func openSQLiteDriverWithConfig(driverName, dsn string, cfg *slowQueryConfig) (*sql.DB, error) {
	base, err := resolveSQLiteBaseDriver(driverName)
	if err != nil {
		return nil, err
	}
	if existing, ok := base.(*slowQueryDriver); ok {
		base = existing.base
	}
	return sql.OpenDB(&slowQueryConnector{
		base: base,
		dsn:  dsn,
		cfg:  cfg,
	}), nil
}

type slowQueryConnector struct {
	base driver.Driver
	dsn  string
	cfg  *slowQueryConfig
}

func (c *slowQueryConnector) Driver() driver.Driver {
	return &slowQueryDriver{base: c.base, cfg: c.cfg}
}

func (c *slowQueryConnector) Connect(ctx context.Context) (driver.Conn, error) {
	threshold := c.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	var (
		conn driver.Conn
		err  error
	)
	if dc, ok := c.base.(driver.DriverContext); ok {
		var innerConn driver.Connector
		innerConn, err = dc.OpenConnector(c.dsn)
		if err == nil {
			conn, err = innerConn.Connect(ctx)
		}
	} else {
		conn, err = c.base.Open(c.dsn)
	}
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			c.cfg.logSlow("connect", "CONNECT", elapsed, err)
		}
	}
	if err != nil {
		return nil, err
	}
	return newSlowQueryConn(conn, c.cfg), nil
}

type slowQueryDriver struct {
	base driver.Driver
	cfg  *slowQueryConfig
}

func (d *slowQueryDriver) Open(name string) (driver.Conn, error) {
	threshold := d.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	conn, err := d.base.Open(name)
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			d.cfg.logSlow("connect", "CONNECT", elapsed, err)
		}
	}
	if err != nil {
		return nil, err
	}
	return newSlowQueryConn(conn, d.cfg), nil
}

type slowQueryConn struct {
	inner driver.Conn
	cfg   *slowQueryConfig
	// Mirror modernc.org/sqlite's (*conn).db and (*conn).tls handles once at
	// open time so sql.Conn.Raw(...) diagnostic/perf-gate callers remain
	// 100% compatible without unwrapping layers.
	db  uintptr
	tls *libc.TLS
}

// Compile-time assertions matching modernc.org/sqlite's full driver.Conn surface.
var (
	_ driver.Conn               = (*slowQueryConn)(nil)
	_ driver.ConnPrepareContext = (*slowQueryConn)(nil)
	_ driver.ConnBeginTx        = (*slowQueryConn)(nil)
	_ driver.ExecerContext      = (*slowQueryConn)(nil)
	_ driver.QueryerContext     = (*slowQueryConn)(nil)
	_ driver.Pinger             = (*slowQueryConn)(nil)
	_ driver.SessionResetter    = (*slowQueryConn)(nil)
	_ driver.Validator          = (*slowQueryConn)(nil)
	_ driver.NamedValueChecker  = (*slowQueryConn)(nil)

	_ driver.Stmt              = (*slowQueryStmt)(nil)
	_ driver.StmtExecContext   = (*slowQueryStmt)(nil)
	_ driver.StmtQueryContext  = (*slowQueryStmt)(nil)
	_ driver.NamedValueChecker = (*slowQueryStmt)(nil)

	_ driver.Tx = (*slowQueryTx)(nil)
)

func newSlowQueryConn(inner driver.Conn, cfg *slowQueryConfig) *slowQueryConn {
	dbHandle, tlsPtr := extractModerncConnHandles(inner)
	return &slowQueryConn{
		inner: inner,
		cfg:   cfg,
		db:    dbHandle,
		tls:   tlsPtr,
	}
}

// extractModerncConnHandles inspects conn (walking through wrapper connections
// such as testsqlplan's planConn) using pure reflect.Value traversal to mirror
// modernc.org/sqlite's db/tls fields without calling Interface() on unexported fields.
func extractModerncConnHandles(conn driver.Conn) (uintptr, *libc.TLS) {
	if conn == nil {
		return 0, nil
	}
	rv := reflect.ValueOf(conn)
	tlsType := reflect.TypeFor[*libc.TLS]()
	for range 4 {
		for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				return 0, nil
			}
			rv = rv.Elem()
		}
		if rv.Kind() != reflect.Struct {
			return 0, nil
		}
		dbField := rv.FieldByName("db")
		tlsField := rv.FieldByName("tls")
		if dbField.IsValid() && dbField.Kind() == reflect.Uintptr &&
			tlsField.IsValid() && tlsField.Type() == tlsType {
			return uintptr(dbField.Uint()), (*libc.TLS)(tlsField.UnsafePointer())
		}
		next := rv.FieldByName("inner")
		if !next.IsValid() {
			next = rv.FieldByName("Conn")
		}
		if !next.IsValid() {
			return 0, nil
		}
		rv = next
	}
	return 0, nil
}

func (c *slowQueryConn) Close() error {
	c.db = 0
	c.tls = nil
	return c.inner.Close()
}

func (c *slowQueryConn) Prepare(query string) (driver.Stmt, error) {
	threshold := c.cfg.effectiveThreshold()
	if threshold <= 0 {
		st, err := c.inner.Prepare(query)
		if err != nil {
			return nil, err
		}
		return &slowQueryStmt{inner: st, query: query, cfg: c.cfg}, nil
	}
	start := time.Now()
	st, err := c.inner.Prepare(query)
	if elapsed := time.Since(start); elapsed >= threshold {
		c.cfg.logSlow("prepare", query, elapsed, err)
	}
	if err != nil {
		return nil, err
	}
	return &slowQueryStmt{inner: st, query: query, cfg: c.cfg}, nil
}

func (c *slowQueryConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	threshold := c.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	var (
		st  driver.Stmt
		err error
	)
	if pc, ok := c.inner.(driver.ConnPrepareContext); ok {
		st, err = pc.PrepareContext(ctx, query)
	} else {
		st, err = c.inner.Prepare(query)
	}
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			c.cfg.logSlow("prepare", query, elapsed, err)
		}
	}
	if err != nil {
		return nil, err
	}
	return &slowQueryStmt{inner: st, query: query, cfg: c.cfg}, nil
}

func (c *slowQueryConn) Begin() (driver.Tx, error) {
	threshold := c.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	tx, err := c.inner.Begin() //nolint:staticcheck // SA1019: required by database/sql/driver.Conn interface
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			c.cfg.logSlow("begin_tx", "BEGIN", elapsed, err)
		}
	}
	if err != nil {
		return nil, err
	}
	return &slowQueryTx{inner: tx, cfg: c.cfg}, nil
}

func (c *slowQueryConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	threshold := c.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	var (
		tx  driver.Tx
		err error
	)
	if bt, ok := c.inner.(driver.ConnBeginTx); ok {
		tx, err = bt.BeginTx(ctx, opts)
	} else {
		tx, err = c.inner.Begin() //nolint:staticcheck // SA1019: fallback for drivers without ConnBeginTx
	}
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			c.cfg.logSlow("begin_tx", "BEGIN", elapsed, err)
		}
	}
	if err != nil {
		return nil, err
	}
	return &slowQueryTx{inner: tx, cfg: c.cfg}, nil
}

func (c *slowQueryConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	ex, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	threshold := c.cfg.effectiveThreshold()
	if threshold <= 0 {
		return ex.ExecContext(ctx, query, args)
	}
	start := time.Now()
	res, err := ex.ExecContext(ctx, query, args)
	if !errors.Is(err, driver.ErrSkip) {
		if elapsed := time.Since(start); elapsed >= threshold {
			c.cfg.logSlow("exec", query, elapsed, err)
		}
	}
	return res, err
}

func (c *slowQueryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qr, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	threshold := c.cfg.effectiveThreshold()
	if threshold <= 0 {
		return qr.QueryContext(ctx, query, args)
	}
	start := time.Now()
	rows, err := qr.QueryContext(ctx, query, args)
	if !errors.Is(err, driver.ErrSkip) {
		if elapsed := time.Since(start); elapsed >= threshold {
			c.cfg.logSlow("query", query, elapsed, err)
		}
	}
	return rows, err
}

func (c *slowQueryConn) Ping(ctx context.Context) error {
	if p, ok := c.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *slowQueryConn) ResetSession(ctx context.Context) error {
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *slowQueryConn) IsValid() bool {
	if v, ok := c.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *slowQueryConn) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := c.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type slowQueryStmt struct {
	inner driver.Stmt
	query string
	cfg   *slowQueryConfig
}

func (s *slowQueryStmt) Close() error {
	return s.inner.Close()
}

func (s *slowQueryStmt) NumInput() int {
	return s.inner.NumInput()
}

func (s *slowQueryStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := s.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (s *slowQueryStmt) Exec(args []driver.Value) (driver.Result, error) {
	threshold := s.cfg.effectiveThreshold()
	if threshold <= 0 {
		return s.inner.Exec(args) //nolint:staticcheck // SA1019: required by database/sql/driver.Stmt interface
	}
	start := time.Now()
	res, err := s.inner.Exec(args) //nolint:staticcheck // SA1019: required by database/sql/driver.Stmt interface
	if elapsed := time.Since(start); elapsed >= threshold {
		s.cfg.logSlow("stmt_exec", s.query, elapsed, err)
	}
	return res, err
}

func (s *slowQueryStmt) Query(args []driver.Value) (driver.Rows, error) {
	threshold := s.cfg.effectiveThreshold()
	if threshold <= 0 {
		return s.inner.Query(args) //nolint:staticcheck // SA1019: required by database/sql/driver.Stmt interface
	}
	start := time.Now()
	rows, err := s.inner.Query(args) //nolint:staticcheck // SA1019: required by database/sql/driver.Stmt interface
	if elapsed := time.Since(start); elapsed >= threshold {
		s.cfg.logSlow("stmt_query", s.query, elapsed, err)
	}
	return rows, err
}

func (s *slowQueryStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	threshold := s.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	var (
		res driver.Result
		err error
	)
	if se, ok := s.inner.(driver.StmtExecContext); ok {
		res, err = se.ExecContext(ctx, args)
	} else {
		res, err = s.inner.Exec(slowQueryNamedToValues(args)) //nolint:staticcheck // SA1019: fallback for drivers without StmtExecContext
	}
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			s.cfg.logSlow("stmt_exec", s.query, elapsed, err)
		}
	}
	return res, err
}

func (s *slowQueryStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	threshold := s.cfg.effectiveThreshold()
	var start time.Time
	if threshold > 0 {
		start = time.Now()
	}
	var (
		rows driver.Rows
		err  error
	)
	if sq, ok := s.inner.(driver.StmtQueryContext); ok {
		rows, err = sq.QueryContext(ctx, args)
	} else {
		rows, err = s.inner.Query(slowQueryNamedToValues(args)) //nolint:staticcheck // SA1019: fallback for drivers without StmtQueryContext
	}
	if threshold > 0 {
		if elapsed := time.Since(start); elapsed >= threshold {
			s.cfg.logSlow("stmt_query", s.query, elapsed, err)
		}
	}
	return rows, err
}

func slowQueryNamedToValues(args []driver.NamedValue) []driver.Value {
	if len(args) == 0 {
		return nil
	}
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return vals
}

type slowQueryTx struct {
	inner driver.Tx
	cfg   *slowQueryConfig
}

func (t *slowQueryTx) Commit() error {
	threshold := t.cfg.effectiveThreshold()
	if threshold <= 0 {
		return t.inner.Commit()
	}
	start := time.Now()
	err := t.inner.Commit()
	if elapsed := time.Since(start); elapsed >= threshold {
		t.cfg.logSlow("commit", "COMMIT", elapsed, err)
	}
	return err
}

func (t *slowQueryTx) Rollback() error {
	threshold := t.cfg.effectiveThreshold()
	if threshold <= 0 {
		return t.inner.Rollback()
	}
	start := time.Now()
	err := t.inner.Rollback()
	if elapsed := time.Since(start); elapsed >= threshold {
		t.cfg.logSlow("rollback", "ROLLBACK", elapsed, err)
	}
	return err
}

func observeDBConnAcquire(db *sql.DB, elapsed time.Duration, err error) {
	if db == nil {
		return
	}
	sqd, ok := db.Driver().(*slowQueryDriver)
	if !ok || sqd == nil {
		return
	}
	threshold := sqd.cfg.effectiveThreshold()
	if threshold > 0 && elapsed >= threshold {
		sqd.cfg.logSlow("acquire_conn", "ACQUIRE_CONN", elapsed, err)
	}
}
