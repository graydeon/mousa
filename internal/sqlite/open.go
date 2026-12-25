package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	modernsqlite "modernc.org/sqlite"
)

// Activity is write-attribution metadata kept outside canonical records.
type Activity struct {
	Agent string
	Why   string
}

// Store owns one physical SQLite write connection and, for a writable
// store, a pool of read-only connections that read query snapshots in
// parallel under WAL.
type Store struct {
	activity Activity
	db       *sql.DB
	reads    *sql.DB
	readOnly bool
	path     string
	// Scoped copies of Store let item writers join the owning transaction.
	writeConn *sql.Conn
	noteWrite bool
	// clock is nil outside tests.
	clock func() time.Time
}

// now dates new notes and measures the age of stored ones.
func (store *Store) now() time.Time {
	if store.clock != nil {
		return store.clock()
	}
	return time.Now()
}

// Open opens or creates a writable canonical record store.
func Open(ctx context.Context, path string) (*Store, error) {
	return open(ctx, path, false)
}

// OpenExisting opens a writable store that is already there. A mistyped path is
// an error and leaves no new store behind.
func OpenExisting(ctx context.Context, path string) (*Store, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, wrap(CodeNotFound, "open store", err)
	}
	return open(ctx, path, false)
}

// OpenReadOnly opens an existing canonical record store without mutating it.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	return open(ctx, path, true)
}

// Path returns the absolute store path this Store opened.
func (store *Store) Path() string { return store.path }

// WithActivity attributes writes through a copy, including scoped transactions.
func (store *Store) WithActivity(activity Activity) *Store {
	scoped := *store
	scoped.activity = activity
	return &scoped
}

func open(ctx context.Context, path string, readOnly bool) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, wrap(CodeInternal, "resolve database path", err)
	}
	if readOnly {
		db, err := connect(ctx, absolute, true)
		if err != nil {
			return nil, err
		}
		if err := initializeReadOnly(ctx, db); err != nil {
			_ = db.Close()
			return nil, err
		}
		return &Store{db: db, readOnly: true, path: absolute}, nil
	}
	// A writable connection switches the file to WAL, so identity is checked read-only first
	// and a store this binary refuses is never modified.
	if err := preflightWritable(ctx, absolute); err != nil {
		return nil, err
	}
	db, err := connect(ctx, absolute, false)
	if err != nil {
		return nil, err
	}
	if err := initializeWritable(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	// One read-only connection per CPU; each reads its own WAL snapshot.
	reads, err := openPool(ctx, absolute, url.Values{"mode": {"ro"}, "_query_only": {"1"}}, runtime.GOMAXPROCS(0))
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, reads: reads, path: absolute}, nil
}

// reader is the pool that serves read-only query snapshots.
func (store *Store) reader() *sql.DB {
	if store.reads != nil {
		return store.reads
	}
	return store.db
}

func connect(ctx context.Context, absolute string, readOnly bool) (*sql.DB, error) {
	extra := url.Values{}
	if readOnly {
		extra.Set("mode", "ro")
		extra.Set("_query_only", "1")
		// One command reads through this connection and exits. Mapping the
		// file saves it a copy and an allocation per page.
		extra["_pragma"] = []string{"trusted_schema(0)", "mmap_size(268435456)"}
	}
	return openPool(ctx, absolute, extra, 1)
}

// openPool opens a pool of at most conns connections. Writable DSNs keep the
// store's WAL and durability settings; extra overrides or adds parameters.
func openPool(ctx context.Context, absolute string, extra url.Values, conns int) (*sql.DB, error) {
	query := url.Values{
		"mode":          {"rwc"},
		"_foreign_keys": {"1"},
		"_busy_timeout": {"1000"},
		"_defensive":    {"1"},
		"_pragma":       {"trusted_schema(0)"},
	}
	if extra.Get("mode") != "ro" {
		query.Set("_journal_mode", "WAL")
		query.Set("_synchronous", "FULL")
		query.Add("_pragma", "wal_autocheckpoint(1000)")
		// Keeps the sync batch savepoint's statement journal in memory.
		query.Add("_pragma", "temp_store(2)")
	}
	for key, values := range extra {
		query[key] = values
	}
	dsn := (&url.URL{Scheme: "file", Path: absolute, RawQuery: query.Encode()}).String()
	connector, err := modernsqlite.NewConnector(dsn)
	if err != nil {
		return nil, wrap(CodeInternal, "create sqlite connector", err)
	}
	db := sql.OpenDB(stmtCacheConnector{connector})
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, startupError("open sqlite database", err)
	}
	return db, nil
}

func preflightWritable(ctx context.Context, path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return wrap(CodeInternal, "stat database", err)
	}
	if info.Size() == 0 {
		return nil
	}
	db, err := connect(ctx, path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = checkStoreIdentity(ctx, db)
	return err
}

func initializeWritable(ctx context.Context, db *sql.DB) error {
	empty, err := checkStoreIdentity(ctx, db)
	if err != nil {
		return err
	}
	if empty {
		return createSchema(ctx, db)
	}
	return nil
}

func initializeReadOnly(ctx context.Context, db *sql.DB) error {
	empty, err := checkStoreIdentity(ctx, db)
	if err != nil {
		return err
	}
	if empty {
		return wrap(CodeReadOnly, "open read-only database", errors.New("store is empty; open it writable to create it"))
	}
	return nil
}

// MainFileBytes reports the size of the main database file. WAL sidecar
// bytes are deliberately excluded, matching sync's store_bytes contract.
func (store *Store) MainFileBytes() int64 {
	info, err := os.Stat(store.path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// Close releases the prepared statements and the store connection.
func (store *Store) Close() error {
	if store == nil || store.db == nil {
		return nil
	}
	if store.reads != nil {
		return errors.Join(store.reads.Close(), store.db.Close())
	}
	return store.db.Close()
}
