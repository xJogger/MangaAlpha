package testsqlplan

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sqlite "modernc.org/sqlite"
)

// DriverName is the global database/sql driver name registered lazily by Register().
const DriverName = "sqlite-testplan"

var (
	registerOnce   sync.Once
	baseDriverOnce sync.Once
	baseDriverInst driver.Driver

	sessionsMu     sync.RWMutex
	activeSessions []*Tracker
)

func resolveBaseSQLiteDriver() driver.Driver {
	baseDriverOnce.Do(func() {
		if db, err := sql.Open("sqlite", ":memory:"); err == nil {
			baseDriverInst = db.Driver()
			_ = db.Close()
		}
		if baseDriverInst == nil {
			baseDriverInst = &sqlite.Driver{}
		}
	})
	return baseDriverInst
}

// Register lazily registers the "sqlite-testplan" wrapper driver with database/sql
// (using sync.Once rather than package init() to comply with zero-heavy-init gates).
// INVARIANT(§2.9)
func Register() string {
	registerOnce.Do(func() {
		sql.Register(DriverName, &planDriver{base: resolveBaseSQLiteDriver()})
	})
	return DriverName
}

// CapturedQuery holds one intercepted SQL execution along with its EXPLAIN QUERY PLAN
// output and any rule violations discovered under the tracker's Config.
type CapturedQuery struct {
	SQL        string
	Op         string
	DSN        string
	CallSite   string
	PlanRows   []PlanRow
	PlanTree   string
	Violations []RuleViolation
	ExplainErr error
}

// Tracker collects intercepted SQL statements and EXPLAIN QUERY PLAN diagnostics
// in a concurrency-safe manner suitable for -race testing.
type Tracker struct {
	cfg        Config
	registered bool

	mu      sync.Mutex
	records []CapturedQuery
	closed  bool
}

// NewTracker creates an isolated Tracker not attached to the global driver registry.
// Use with OpenTrackedSQLite or WrapConnector for parallel or :memory: tests.
func NewTracker(cfg Config) *Tracker {
	Register()
	return &Tracker{cfg: cfg}
}

// StartSession registers a Tracker with the global "sqlite-testplan" driver so any
// connection opened via sql.Open("sqlite-testplan", dsn) matching cfg's DSN filter
// is intercepted across main threads, background upgrade workers, and staging builders.
func StartSession(cfg Config) *Tracker {
	Register()
	tr := &Tracker{cfg: cfg, registered: true}
	sessionsMu.Lock()
	activeSessions = append(activeSessions, tr)
	sessionsMu.Unlock()
	return tr
}

// NewSession starts a global "sqlite-testplan" session and registers t.Cleanup(tr.Close).
func NewSession(t testing.TB, cfg Config) *Tracker {
	t.Helper()
	tr := StartSession(cfg)
	t.Cleanup(tr.Close)
	return tr
}

// Close detaches the tracker from the global driver session registry (idempotent).
func (tr *Tracker) Close() {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	if tr.closed {
		tr.mu.Unlock()
		return
	}
	tr.closed = true
	wasReg := tr.registered
	tr.mu.Unlock()

	if wasReg {
		sessionsMu.Lock()
		for i, s := range activeSessions {
			if s == tr {
				activeSessions = append(activeSessions[:i], activeSessions[i+1:]...)
				break
			}
		}
		sessionsMu.Unlock()
	}
}

func (tr *Tracker) matchesDSN(dsn string) bool {
	if tr.cfg.DSNContains != "" {
		normDSN := filepath.ToSlash(dsn)
		normNeedle := filepath.ToSlash(tr.cfg.DSNContains)
		if !strings.Contains(normDSN, normNeedle) {
			return false
		}
	}
	if tr.cfg.DSNFilter != nil && !tr.cfg.DSNFilter(dsn) {
		return false
	}
	return true
}

func (tr *Tracker) record(query, op, dsn, callSite string, planRows []PlanRow, explainErr error) {
	roots := ParsePlanTree(planRows)
	planTree := FormatPlanTree(roots)
	var violations []RuleViolation
	if explainErr == nil && len(planRows) > 0 {
		violations = Analyze(query, planRows, tr.cfg)
		for i := range violations {
			violations[i].CallSite = callSite
			violations[i].DSN = dsn
		}
	}
	rec := CapturedQuery{
		SQL:        query,
		Op:         op,
		DSN:        dsn,
		CallSite:   callSite,
		PlanRows:   slices.Clone(planRows),
		PlanTree:   planTree,
		Violations: violations,
		ExplainErr: explainErr,
	}
	tr.mu.Lock()
	tr.records = append(tr.records, rec)
	tr.mu.Unlock()
}

// Records returns a snapshot copy of all captured queries.
func (tr *Tracker) Records() []CapturedQuery {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := make([]CapturedQuery, len(tr.records))
	copy(out, tr.records)
	return out
}

// Count returns the total number of captured explainable SQL executions.
func (tr *Tracker) Count() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return len(tr.records)
}

// Violations returns all rule violations across captured queries.
func (tr *Tracker) Violations() []RuleViolation {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var out []RuleViolation
	for _, r := range tr.records {
		out = append(out, r.Violations...)
	}
	return out
}

// ExplainErrors returns all captured statements whose EXPLAIN QUERY PLAN failed
// despite the underlying statement executing successfully.
func (tr *Tracker) ExplainErrors() []CapturedQuery {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var out []CapturedQuery
	for _, r := range tr.records {
		if r.ExplainErr != nil {
			out = append(out, r)
		}
	}
	return out
}

// Reset clears all captured query records.
func (tr *Tracker) Reset() {
	tr.mu.Lock()
	tr.records = nil
	tr.mu.Unlock()
}

// AssertNoViolations fails the test with full diagnostic details if any query
// triggered R1, R2, R3, or FTS_UNINDEXED, or if EXPLAIN QUERY PLAN failed on a
// statement that executed successfully.
func (tr *Tracker) AssertNoViolations(t testing.TB) {
	t.Helper()
	violations := tr.Violations()
	if len(violations) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "detected %d SQLite query plan violation(s):\n", len(violations))
		for i, v := range violations {
			fmt.Fprintf(&b, "\n--- Violation #%d ---\n%s\n", i+1, v.String())
		}
		t.Fatal(b.String())
	}
	explainErrs := tr.ExplainErrors()
	if len(explainErrs) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "detected %d EXPLAIN QUERY PLAN error(s) on succeeding SQL statements:\n", len(explainErrs))
		for i, rec := range explainErrs {
			fmt.Fprintf(&b, "\n--- ExplainError #%d (%s at %s) ---\n  err: %v\n  sql: %s\n",
				i+1, rec.Op, rec.CallSite, rec.ExplainErr, normalizeSQLWhitespace(rec.SQL))
		}
		t.Fatal(b.String())
	}
}

// OpenTrackedSQLite opens a *sql.DB bound exclusively to a dedicated Tracker via
// sql.OpenDB, suitable for parallel tests and :memory: fixtures.
func OpenTrackedSQLite(t testing.TB, dsn string, cfg Config) (*sql.DB, *Tracker) {
	t.Helper()
	tr := NewTracker(cfg)
	db := sql.OpenDB(WrapConnector(nil, dsn, tr))
	t.Cleanup(func() {
		_ = db.Close()
		tr.Close()
	})
	return db, tr
}

// WrapConnector wraps a SQLite driver (or the default modernc.org/sqlite driver if
// base is nil) into a driver.Connector bound to tracker.
func WrapConnector(base driver.Driver, dsn string, tracker *Tracker) driver.Connector {
	Register()
	if base == nil {
		base = resolveBaseSQLiteDriver()
	}
	return &planConnector{
		base:    base,
		dsn:     dsn,
		tracker: tracker,
	}
}

type planDriver struct {
	base driver.Driver
}

func (d *planDriver) Open(name string) (driver.Conn, error) {
	base := d.base
	if base == nil {
		base = resolveBaseSQLiteDriver()
	}
	conn, err := base.Open(name)
	if err != nil {
		return nil, err
	}
	return newPlanConn(conn, name, nil), nil
}

type planConnector struct {
	base    driver.Driver
	dsn     string
	tracker *Tracker
}

func (c *planConnector) Driver() driver.Driver {
	return &planDriver{base: c.base}
}

func (c *planConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return newPlanConn(conn, c.dsn, c.tracker), nil
}

type planConn struct {
	inner driver.Conn
	dsn   string
	bound *Tracker
}

func newPlanConn(inner driver.Conn, dsn string, bound *Tracker) *planConn {
	return &planConn{
		inner: inner,
		dsn:   dsn,
		bound: bound,
	}
}

// Compile-time interface assertions for full database/sql driver interception.
var (
	_ driver.Conn               = (*planConn)(nil)
	_ driver.ConnPrepareContext = (*planConn)(nil)
	_ driver.ConnBeginTx        = (*planConn)(nil)
	_ driver.QueryerContext     = (*planConn)(nil)
	_ driver.ExecerContext      = (*planConn)(nil)
	_ driver.Pinger             = (*planConn)(nil)
	_ driver.SessionResetter    = (*planConn)(nil)
	_ driver.Validator          = (*planConn)(nil)
	_ driver.NamedValueChecker  = (*planConn)(nil)

	_ driver.Stmt              = (*planStmt)(nil)
	_ driver.StmtQueryContext  = (*planStmt)(nil)
	_ driver.StmtExecContext   = (*planStmt)(nil)
	_ driver.NamedValueChecker = (*planStmt)(nil)
)

func (c *planConn) matchingTrackers() []*Tracker {
	if c.bound != nil {
		if c.bound.matchesDSN(c.dsn) {
			return []*Tracker{c.bound}
		}
		return nil
	}
	sessionsMu.RLock()
	if len(activeSessions) == 0 {
		sessionsMu.RUnlock()
		return nil
	}
	var matched []*Tracker
	for _, s := range activeSessions {
		if s.matchesDSN(c.dsn) {
			matched = append(matched, s)
		}
	}
	sessionsMu.RUnlock()
	return matched
}

func (c *planConn) Prepare(query string) (driver.Stmt, error) {
	st, err := c.inner.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &planStmt{conn: c, inner: st, query: query}, nil
}

func (c *planConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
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
	return &planStmt{conn: c, inner: st, query: query}, nil
}

func (c *planConn) Close() error {
	return c.inner.Close()
}

func (c *planConn) Begin() (driver.Tx, error) {
	return c.inner.Begin() //nolint:staticcheck // SA1019: required by database/sql/driver.Conn interface
}

func (c *planConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.inner.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	return c.inner.Begin() //nolint:staticcheck // SA1019: fallback for drivers without ConnBeginTx
}

func (c *planConn) Ping(ctx context.Context) error {
	if p, ok := c.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *planConn) ResetSession(ctx context.Context) error {
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *planConn) IsValid() bool {
	if v, ok := c.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *planConn) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := c.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *planConn) queryInner(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if q, ok := c.inner.(driver.QueryerContext); ok {
		rows, err := q.QueryContext(ctx, query, args)
		if !errors.Is(err, driver.ErrSkip) {
			return rows, err
		}
	}
	// Fallback through PrepareContext/Prepare if inner QueryerContext returned ErrSkip or is absent.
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
	var rows driver.Rows
	if sq, ok := st.(driver.StmtQueryContext); ok {
		rows, err = sq.QueryContext(ctx, args)
	} else {
		rows, err = st.Query(namedToValues(args)) //nolint:staticcheck // SA1019: fallback for drivers without StmtQueryContext
	}
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	return &stmtClosingRows{Rows: rows, stmt: st}, nil
}

func (c *planConn) execInner(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if ex, ok := c.inner.(driver.ExecerContext); ok {
		return ex.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *planConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	trackers := c.matchingTrackers()
	var (
		shouldRecord bool
		planRows     []PlanRow
		explainErr   error
	)
	if len(trackers) > 0 && ctx.Err() == nil && ShouldExplainSQL(query) {
		shouldRecord = true
		planRows, explainErr = c.explainOnSameConn(ctx, query, args)
	}
	rows, err := c.queryInner(ctx, query, args)
	if err == nil && shouldRecord {
		site := captureCallSite()
		for _, tr := range trackers {
			tr.record(query, "QueryContext", c.dsn, site, planRows, explainErr)
		}
	}
	return rows, err
}

func (c *planConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	trackers := c.matchingTrackers()
	if len(trackers) == 0 || ctx.Err() != nil {
		return c.execInner(ctx, query, args)
	}

	stmts := SplitSQLStatements(query)
	if len(stmts) <= 1 {
		stmt := query
		if len(stmts) == 1 {
			stmt = stmts[0]
		}
		var (
			shouldRecord bool
			planRows     []PlanRow
			explainErr   error
		)
		if ShouldExplainSQL(stmt) {
			shouldRecord = true
			planRows, explainErr = c.explainOnSameConn(ctx, stmt, args)
		}
		res, err := c.execInner(ctx, query, args)
		if err == nil && shouldRecord {
			site := captureCallSite()
			for _, tr := range trackers {
				tr.record(stmt, "ExecContext", c.dsn, site, planRows, explainErr)
			}
		}
		return res, err
	}

	// Multi-statement ExecContext batch: identify explainable sub-statements.
	subs, seenDDL := classifyMultiStmtSubPlans(stmts)
	if len(subs) == 0 {
		return c.execInner(ctx, query, args)
	}

	// When a multi-statement batch mixes DDL and DML, execute statement-by-statement
	// on the same connection so each explainable DML is analyzed at the exact schema
	// state where SQLite executes it (catching pre-index unindexed writes and avoiding
	// false errors when temp tables are dropped later in the same batch).
	if seenDDL && (len(args) == 0 || len(subs) == 1) {
		return c.execMultiStmtSequential(ctx, stmts, args, len(subs) == 1, trackers)
	}

	// Pre-explain sub-statements that do not depend on DDL earlier in this same Exec batch.
	for i := range subs {
		if !subs[i].afterDDL {
			var subArgs []driver.NamedValue
			if len(subs) == 1 {
				subArgs = args
			}
			subs[i].planRows, subs[i].explainErr = c.explainOnSameConn(ctx, subs[i].sql, subArgs)
		}
	}
	res, err := c.execInner(ctx, query, args)
	if err != nil {
		return res, err
	}
	site := captureCallSite()
	for i := range subs {
		if subs[i].afterDDL {
			var subArgs []driver.NamedValue
			if len(subs) == 1 {
				subArgs = args
			}
			subs[i].planRows, subs[i].explainErr = c.explainOnSameConn(ctx, subs[i].sql, subArgs)
		}
		for _, tr := range trackers {
			tr.record(subs[i].sql, "ExecContext", c.dsn, site, subs[i].planRows, subs[i].explainErr)
		}
	}
	return res, nil
}

type multiStmtSubPlan struct {
	sql        string
	afterDDL   bool
	planRows   []PlanRow
	explainErr error
}

func classifyMultiStmtSubPlans(stmts []string) ([]multiStmtSubPlan, bool) {
	var subs []multiStmtSubPlan
	seenDDL := false
	for _, st := range stmts {
		toks := tokenizeSQL(st)
		if len(toks) == 0 {
			continue
		}
		switch toks[0].upper {
		case "CREATE", "ALTER", "DROP", "ATTACH":
			seenDDL = true
			continue
		}
		if ShouldExplainSQL(st) {
			subs = append(subs, multiStmtSubPlan{sql: st, afterDDL: seenDDL})
		}
	}
	return subs, seenDDL
}

func (c *planConn) execMultiStmtSequential(
	ctx context.Context,
	stmts []string,
	args []driver.NamedValue,
	bindArgsToExplainable bool,
	trackers []*Tracker,
) (driver.Result, error) {
	site := captureCallSite()
	var lastRes driver.Result
	for _, st := range stmts {
		trimmed := strings.TrimSpace(st)
		if trimmed == "" {
			continue
		}
		explainable := ShouldExplainSQL(trimmed)
		var stArgs []driver.NamedValue
		if explainable && bindArgsToExplainable {
			stArgs = args
		}
		var (
			planRows   []PlanRow
			explainErr error
		)
		if explainable {
			planRows, explainErr = c.explainOnSameConn(ctx, trimmed, stArgs)
		}
		res, err := c.execInner(ctx, trimmed, stArgs)
		if err != nil {
			return res, err
		}
		lastRes = res
		if explainable {
			for _, tr := range trackers {
				tr.record(trimmed, "ExecContext", c.dsn, site, planRows, explainErr)
			}
		}
	}
	return lastRes, nil
}

// explainOnSameConn runs EXPLAIN QUERY PLAN directly on the same driver.Conn
// (so :memory:, temp tables, and in-transaction schema changes are visible)
// and drains + closes the rows cursor immediately before the real statement runs.
func (c *planConn) explainOnSameConn(ctx context.Context, query string, args []driver.NamedValue) ([]PlanRow, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	explainSQL := "EXPLAIN QUERY PLAN " + strings.TrimSpace(query)
	rows, err := c.queryInner(ctx, explainSQL, args)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := rows.Columns()
	if len(cols) < 4 {
		return nil, fmt.Errorf("unexpected EXPLAIN QUERY PLAN column count %d", len(cols))
	}
	dest := make([]driver.Value, len(cols))
	var out []PlanRow
	for {
		if err := rows.Next(dest); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		out = append(out, PlanRow{
			ID:      driverValueToInt(dest[0]),
			Parent:  driverValueToInt(dest[1]),
			NotUsed: driverValueToInt(dest[2]),
			Detail:  driverValueToString(dest[3]),
		})
	}
	return out, nil
}

type planStmt struct {
	conn      *planConn
	inner     driver.Stmt
	query     string
	explained atomic.Bool
}

func (s *planStmt) Close() error {
	return s.inner.Close()
}

func (s *planStmt) NumInput() int {
	return s.inner.NumInput()
}

func (s *planStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := s.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (s *planStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	trackers := s.conn.matchingTrackers()
	var (
		shouldRecord bool
		planRows     []PlanRow
		explainErr   error
	)
	if len(trackers) > 0 && !s.explained.Load() && ctx.Err() == nil && ShouldExplainSQL(s.query) {
		shouldRecord = true
		planRows, explainErr = s.conn.explainOnSameConn(ctx, s.query, args)
	}
	var (
		rows driver.Rows
		err  error
	)
	if sq, ok := s.inner.(driver.StmtQueryContext); ok {
		rows, err = sq.QueryContext(ctx, args)
	} else {
		rows, err = s.inner.Query(namedToValues(args)) //nolint:staticcheck // SA1019: fallback for drivers without StmtQueryContext
	}
	if err == nil && shouldRecord {
		s.explained.Store(true)
		site := captureCallSite()
		for _, tr := range trackers {
			tr.record(s.query, "StmtQueryContext", s.conn.dsn, site, planRows, explainErr)
		}
	}
	return rows, err
}

func (s *planStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	trackers := s.conn.matchingTrackers()
	var (
		shouldRecord bool
		planRows     []PlanRow
		explainErr   error
	)
	if len(trackers) > 0 && !s.explained.Load() && ctx.Err() == nil && ShouldExplainSQL(s.query) {
		shouldRecord = true
		planRows, explainErr = s.conn.explainOnSameConn(ctx, s.query, args)
	}
	var (
		res driver.Result
		err error
	)
	if se, ok := s.inner.(driver.StmtExecContext); ok {
		res, err = se.ExecContext(ctx, args)
	} else {
		res, err = s.inner.Exec(namedToValues(args)) //nolint:staticcheck // SA1019: fallback for drivers without StmtExecContext
	}
	if err == nil && shouldRecord {
		s.explained.Store(true)
		site := captureCallSite()
		for _, tr := range trackers {
			tr.record(s.query, "StmtExecContext", s.conn.dsn, site, planRows, explainErr)
		}
	}
	return res, err
}

func (s *planStmt) Query(args []driver.Value) (driver.Rows, error) {
	trackers := s.conn.matchingTrackers()
	var (
		shouldRecord bool
		planRows     []PlanRow
		explainErr   error
	)
	if len(trackers) > 0 && !s.explained.Load() && ShouldExplainSQL(s.query) {
		shouldRecord = true
		planRows, explainErr = s.conn.explainOnSameConn(context.Background(), s.query, valuesToNamed(args))
	}
	rows, err := s.inner.Query(args) //nolint:staticcheck // SA1019: required by database/sql/driver.Stmt interface
	if err == nil && shouldRecord {
		s.explained.Store(true)
		site := captureCallSite()
		for _, tr := range trackers {
			tr.record(s.query, "StmtQuery", s.conn.dsn, site, planRows, explainErr)
		}
	}
	return rows, err
}

func (s *planStmt) Exec(args []driver.Value) (driver.Result, error) {
	trackers := s.conn.matchingTrackers()
	var (
		shouldRecord bool
		planRows     []PlanRow
		explainErr   error
	)
	if len(trackers) > 0 && !s.explained.Load() && ShouldExplainSQL(s.query) {
		shouldRecord = true
		planRows, explainErr = s.conn.explainOnSameConn(context.Background(), s.query, valuesToNamed(args))
	}
	res, err := s.inner.Exec(args) //nolint:staticcheck // SA1019: required by database/sql/driver.Stmt interface
	if err == nil && shouldRecord {
		s.explained.Store(true)
		site := captureCallSite()
		for _, tr := range trackers {
			tr.record(s.query, "StmtExec", s.conn.dsn, site, planRows, explainErr)
		}
	}
	return res, err
}

type stmtClosingRows struct {
	driver.Rows
	stmt driver.Stmt
}

func (r *stmtClosingRows) Close() error {
	err1 := r.Rows.Close()
	err2 := r.stmt.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

func namedToValues(args []driver.NamedValue) []driver.Value {
	if len(args) == 0 {
		return nil
	}
	out := make([]driver.Value, len(args))
	for i, a := range args {
		out[i] = a.Value
	}
	return out
}

func valuesToNamed(args []driver.Value) []driver.NamedValue {
	if len(args) == 0 {
		return nil
	}
	out := make([]driver.NamedValue, len(args))
	for i, v := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out
}

func driverValueToInt(v driver.Value) int {
	switch x := v.(type) {
	case int64:
		return int(x)
	case int:
		return x
	case int32:
		return int(x)
	default:
		return 0
	}
}

func driverValueToString(v driver.Value) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func captureCallSite() string {
	var pcs [24]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	fallback := ""
	for {
		frame, more := frames.Next()
		fn := frame.Function
		isTestSQLPlanProd := strings.Contains(fn, "/internal/testsqlplan.") && !strings.HasSuffix(frame.File, "_test.go")
		if !strings.HasPrefix(fn, "database/sql.") &&
			!isTestSQLPlanProd &&
			!strings.HasPrefix(fn, "runtime.") &&
			!strings.HasPrefix(fn, "testing.") {
			site := fmt.Sprintf("%s:%d", filepath.Base(frame.File), frame.Line)
			if !strings.HasSuffix(frame.File, "_test.go") {
				return site
			}
			if fallback == "" {
				fallback = site
			}
		}
		if !more {
			break
		}
	}
	if fallback != "" {
		return fallback
	}
	return "unknown"
}
