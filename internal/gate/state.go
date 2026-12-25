package gate

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strconv"
	"time"

	modernsqlite "modernc.org/sqlite"
)

// stateSchema is per-session scratch data. Losing the file costs at most one
// repeated hint, so nothing in it is synced to disk.
const stateSchema = `
CREATE TABLE IF NOT EXISTS session (
	id TEXT PRIMARY KEY, calls INTEGER NOT NULL, injected INTEGER NOT NULL DEFAULT 0, at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS seen (
	session TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL,
	n INTEGER NOT NULL, call INTEGER NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (session, kind, key)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS injected (
	session TEXT NOT NULL, item TEXT NOT NULL, path TEXT NOT NULL, query TEXT NOT NULL,
	call INTEGER NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (session, item)
) WITHOUT ROWID;`

// Kinds of seen rows.
const (
	kindTouched   = "touched"
	kindEdited    = "edited"
	kindSignature = "signature"
	kindEntity    = "entity"
)

// State is the per-session memory of the gate in its own small SQLite file.
type State struct{ db *sql.DB }

// OpenState opens or creates the state file. busy bounds each wait for another
// hook process, so it must fit inside the caller's deadline.
func OpenState(ctx context.Context, path string, busy time.Duration) (*State, error) {
	// SQLite would create the file readable by everyone.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	// Not WAL: a hook process exits without closing the file, so the log would
	// never be reset, and each new process would read all of it.
	query := url.Values{
		"_busy_timeout": {strconv.FormatInt(max(busy.Milliseconds(), 1), 10)},
		"_journal_mode": {"TRUNCATE"},
		"_synchronous":  {"OFF"},
		"_txlock":       {"immediate"},
	}
	connector, err := modernsqlite.NewConnector((&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, stateSchema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &State{db: db}, nil
}

// Close releases the state file.
func (s *State) Close() error { return s.db.Close() }

func (s *State) update(ctx context.Context, change func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := change(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// countCall numbers this tool call within its session. The first call of a
// session also drops the sessions that expired.
func countCall(ctx context.Context, tx *sql.Tx, session string, now time.Time, ttl time.Duration) (call, injected int64, err error) {
	err = tx.QueryRowContext(ctx, `INSERT INTO session (id, calls, at) VALUES (?, 1, ?)
		ON CONFLICT (id) DO UPDATE SET calls = calls + 1, at = excluded.at
		RETURNING calls, injected`, session, now.UnixMicro()).Scan(&call, &injected)
	if err != nil || call != 1 {
		return call, injected, err
	}
	expired := now.Add(-ttl).UnixMicro()
	for _, statement := range []string{
		`DELETE FROM seen WHERE session IN (SELECT id FROM session WHERE at < ?)`,
		`DELETE FROM injected WHERE session IN (SELECT id FROM session WHERE at < ?)`,
		`DELETE FROM session WHERE at < ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, expired); err != nil {
			return call, injected, err
		}
	}
	return call, injected, nil
}

// see records one key and returns how often it was seen, starting over when the
// previous time is more than window calls ago. A zero window never starts over.
func see(ctx context.Context, tx *sql.Tx, session, kind, key string, call int64, now time.Time, window int64) (int64, error) {
	var n int64
	err := tx.QueryRowContext(ctx, `INSERT INTO seen (session, kind, key, n, call, at) VALUES (?1, ?2, ?3, 1, ?4, ?5)
		ON CONFLICT (session, kind, key) DO UPDATE SET
			n = CASE WHEN ?6 > 0 AND ?4 - call > ?6 THEN 1 ELSE n + 1 END, call = ?4, at = ?5
		RETURNING n`, session, kind, key, call, now.UnixMicro(), window).Scan(&n)
	return n, err
}

type injection struct {
	item, path, query string
	call              int64
}

func injections(ctx context.Context, tx *sql.Tx, session string) ([]injection, error) {
	rows, err := tx.QueryContext(ctx, `SELECT item, path, query, call FROM injected WHERE session = ? ORDER BY call DESC, item`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []injection
	for rows.Next() {
		var i injection
		if err := rows.Scan(&i.item, &i.path, &i.query, &i.call); err != nil {
			return nil, err
		}
		all = append(all, i)
	}
	return all, rows.Err()
}

// seenRow is one seen key with its last time.
type seenRow struct {
	key string
	at  int64
}

func recent(ctx context.Context, tx *sql.Tx, session, kind string, limit int) ([]seenRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key, at FROM seen WHERE session = ? AND kind = ? ORDER BY call DESC, key LIMIT ?`, session, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []seenRow
	for rows.Next() {
		var row seenRow
		if err := rows.Scan(&row.key, &row.at); err != nil {
			return nil, err
		}
		all = append(all, row)
	}
	return all, rows.Err()
}
