// Package store keeps all team-worker state in one SQLite database.
// Only team-workerd opens it, so every write goes through a single connection.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/benlocal/team-worker/internal/model"
)

// Kind classifies store errors so the server can map them to HTTP status codes.
type Kind int

const (
	KindInvalid Kind = iota + 1
	KindNotFound
	KindConflict
)

type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func invalidf(format string, args ...any) error {
	return &Error{Kind: KindInvalid, Msg: fmt.Sprintf(format, args...)}
}

func notFoundf(format string, args ...any) error {
	return &Error{Kind: KindNotFound, Msg: fmt.Sprintf(format, args...)}
}

func conflictf(format string, args ...any) error {
	return &Error{Kind: KindConflict, Msg: fmt.Sprintf(format, args...)}
}

// KindOf returns the error kind, or 0 for unexpected errors.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}

// ProbeFunc checks a running agent's process. known=false means the answer
// is unavailable, which keeps task locks in place. It runs inside write
// transactions, so it must not touch the store.
type ProbeFunc func(a model.Agent) (alive, known bool)

type Store struct {
	db  *sql.DB
	rdb *sql.DB
	// hookCount caches the number of configured event hooks so emit can skip
	// SQL and JSON marshaling when no hooks are installed.
	hookCount atomic.Int64
	stmtMu    sync.RWMutex
	readStmts map[string]*sql.Stmt
	// Now returns the current time; tests replace it.
	Now func() time.Time
	// OnChange runs after every committed write.
	OnChange func()
	// Probe decides whether a task lock held by a running agent may be taken over.
	Probe ProbeFunc
}

func (s *Store) readDB() *sql.DB {
	if s.rdb != nil {
		return s.rdb
	}
	return s.db
}

// readStmt returns a cached prepared statement on readDB for fixed SQL templates.
func (s *Store) readStmt(ctx context.Context, query string) (*sql.Stmt, error) {
	s.stmtMu.RLock()
	stmt := s.readStmts[query]
	s.stmtMu.RUnlock()
	if stmt != nil {
		return stmt, nil
	}
	prepared, err := s.readDB().PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	s.stmtMu.Lock()
	if s.readStmts == nil {
		s.readStmts = map[string]*sql.Stmt{}
	}
	if existing := s.readStmts[query]; existing != nil {
		s.stmtMu.Unlock()
		prepared.Close()
		return existing, nil
	}
	s.readStmts[query] = prepared
	s.stmtMu.Unlock()
	return prepared, nil
}

func Open(path string) (*Store, error) {
	location := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	dsn := location.String() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)" +
		"&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{
		db:    db,
		Now:   time.Now,
		Probe: func(model.Agent) (bool, bool) { return false, false },
	}
	if err := s.migrate(context.Background(), path, migrationFiles); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	var hooks int64
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM event_hooks").Scan(&hooks); err != nil {
		db.Close()
		return nil, fmt.Errorf("count event hooks %s: %w", path, err)
	}
	s.hookCount.Store(hooks)
	if path != ":memory:" && !strings.Contains(path, ":memory:") {
		rdsn := location.String() +
			"?_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=foreign_keys(1)" +
			"&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)"
		rdb, err := sql.Open("sqlite", rdsn)
		if err != nil {
			db.Close()
			return nil, err
		}
		rdb.SetMaxOpenConns(8)
		s.rdb = rdb
	}
	return s, nil
}

func (s *Store) Close() error {
	var err error
	s.stmtMu.Lock()
	for k, stmt := range s.readStmts {
		err = errors.Join(err, stmt.Close())
		delete(s.readStmts, k)
	}
	s.stmtMu.Unlock()
	if s.rdb != nil && s.rdb != s.db {
		err = errors.Join(err, s.rdb.Close())
	}
	return errors.Join(err, s.db.Close())
}

// write runs fn in a transaction and fires OnChange after a successful commit.
func (s *Store) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return canceledTx(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return canceledTx(ctx, err)
	}
	if s.OnChange != nil {
		s.OnChange()
	}
	return nil
}

// canceledTx reports a transaction that its context ended as the context's
// error: database/sql rolls such a transaction back in the background, so the
// next call on it fails with sql.ErrTxDone, which would read as a server error
// instead of a shutdown the client should retry.
func canceledTx(ctx context.Context, err error) error {
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// queryer is satisfied by both *sql.DB and *sql.Tx.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func scanSlice[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func querySlice[T any](ctx context.Context, q queryer, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanSlice(rows, scan)
}

// timestamp matches Python's datetime.isoformat() for UTC, e.g. 2026-10-29T05:00:00.123456+00:00.
func (s *Store) timestamp() string {
	return s.Now().UTC().Format("2006-01-02T15:04:05.000000-07:00")
}

func randomHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)[:n]
}

// NewAgentID returns a 12-character agent id, the format ClawTeam uses.
func NewAgentID() string { return randomHex(12) }

func requireTeam(ctx context.Context, q queryer, team string) error {
	if err := validate(team, "team name"); err != nil {
		return err
	}
	var one int
	err := q.QueryRowContext(ctx, "SELECT 1 FROM teams WHERE name = ?", team).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return notFoundf("Team '%s' not found", team)
	}
	return err
}
