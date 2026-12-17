package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"time"
)

func isNoActiveTxError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no transaction is active")
}

// rollbackConnTx guarantees SQLite does not leave an uncommitted transaction open
// on conn before conn is returned to database/sql's pool.
func rollbackConnTx(ctx context.Context, conn *sql.Conn, tx *sql.Tx) {
	if tx != nil {
		if err := tx.Rollback(); err == nil {
			return
		}
	}
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := conn.ExecContext(rollbackCtx, "ROLLBACK"); err != nil && !isNoActiveTxError(err) {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}

// commitConnTx commits tx on conn. If Commit fails (for example due to SQLITE_BUSY
// or cancellation), database/sql has already marked tx closed while SQLite may still
// hold an active transaction on the underlying connection; rollbackConnTx ensures
// the connection is explicitly rolled back or discarded before returning to the pool. INVARIANT(§2.1)
func commitConnTx(ctx context.Context, conn *sql.Conn, tx *sql.Tx) error {
	err := tx.Commit()
	if err != nil {
		rollbackConnTx(ctx, conn, tx)
	}
	return err
}

type managedTx struct {
	tx      *sql.Tx
	conn    *sql.Conn
	ctx     context.Context
	ownConn bool
	done    bool
}

func beginDBTx(ctx context.Context, db *sql.DB) (*managedTx, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &managedTx{tx: tx, conn: conn, ctx: ctx, ownConn: true}, nil
}

func beginConnTx(ctx context.Context, conn *sql.Conn) (*managedTx, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &managedTx{tx: tx, conn: conn, ctx: ctx, ownConn: false}, nil
}

func (s *Store) beginTx(ctx context.Context) (*managedTx, error) {
	return beginDBTx(ctx, s.db)
}

func (m *managedTx) Rollback() {
	if m == nil {
		return
	}
	if !m.done {
		m.done = true
		rollbackConnTx(m.ctx, m.conn, m.tx)
	}
	if m.ownConn && m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
	}
}

func (m *managedTx) Commit() error {
	if m == nil {
		return nil
	}
	m.done = true
	err := commitConnTx(m.ctx, m.conn, m.tx)
	if m.ownConn && m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
	}
	return err
}

func withConnTx(ctx context.Context, conn *sql.Conn, fn func(*sql.Tx) error) error {
	mtx, err := beginConnTx(ctx, conn)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	if err := fn(mtx.tx); err != nil {
		return err
	}
	return mtx.Commit()
}

func withDBTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	mtx, err := beginDBTx(ctx, db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	if err := fn(mtx.tx); err != nil {
		return err
	}
	return mtx.Commit()
}

// WithTx executes fn inside a SQLite transaction on a pinned connection and ensures
// any failed commit or rollback never returns a dirty transaction connection to the pool. INVARIANT(§2.1)
func (s *Store) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	return withDBTx(ctx, s.db, fn)
}
