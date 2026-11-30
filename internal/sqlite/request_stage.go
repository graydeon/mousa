package sqlite

// The request stage is a sidecar SQLite file, <store>.stage, that a serving
// store uses to make request admissions, query trails and query outcomes
// durable without waiting for the canonical writer. Every staged row is later
// appended to the canonical log in stage order ("folded") by the same code
// that writes it directly, so the log, checkpoints, receipts and verification
// are unchanged. A fold runs at the start of every canonical write transaction,
// before any read that names a trail or request, at open, and in the
// background. Folding is idempotent: a row whose record the log already holds
// is checked byte for byte and skipped.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

// stageSchema numbers rows with AUTOINCREMENT so a sequence is never reused:
// deleting a folded prefix by sequence is then exact.
const stageSchema = `
CREATE TABLE stage_identity (
    store_id BLOB NOT NULL CHECK (typeof(store_id) = 'blob' AND length(store_id) = 16)
) STRICT;
CREATE TABLE staged (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL CHECK (kind IN ('request_admission', 'trail', 'request_outcome')),
    record_id BLOB NOT NULL CHECK (typeof(record_id) = 'blob' AND length(record_id) = 32),
    record BLOB NOT NULL CHECK (typeof(record) = 'blob' AND length(record) > 0),
    UNIQUE (kind, record_id)
) STRICT;`

// foldBatch bounds the rows one canonical transaction folds.
const foldBatch = 512

type requestStage struct {
	db *sql.DB
	// Set only while this store stages (EnableRequestStage).
	jobs       chan stageJob
	stagerDone chan struct{}
	stop       chan struct{}
	done       chan struct{}
	// mu orders stageRows against Close closing jobs.
	mu     sync.RWMutex
	closed bool
	// folded is the last stage seq this store committed to the log. Folds
	// read past it, so a prefix whose delete failed is not read again.
	folded atomic.Int64
}

type stagedRow struct {
	kind     string
	recordID []byte
	record   []byte
}

type stageJob struct {
	rows []stagedRow
	done chan error
}

// stagedOutcome is the stage's own encoding of a query outcome. The canonical
// outcome record carries its log sequence, so it is encoded only when folded.
type stagedOutcome struct {
	RequestID      string                 `json:"request_id"`
	State          mousa.RequestState     `json:"state"`
	ErrorCode      mousa.RequestErrorCode `json:"error_code,omitempty"`
	TrailID        mousa.SourceTrailID    `json:"trail_id"`
	FinishedAtUsec int64                  `json:"finished_at_usec"`
}

func stagePath(store *Store) string { return store.path + ".stage" }

// openStage attaches an existing stage file. A store that never served has
// none and behaves exactly as before.
func openStage(ctx context.Context, store *Store) error {
	if _, err := os.Stat(stagePath(store)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return wrap(CodeInternal, "open request stage", err)
	}
	extra := url.Values{}
	if store.readOnly {
		extra = url.Values{"mode": {"ro"}, "_query_only": {"1"}}
	}
	db, err := openPool(ctx, stagePath(store), extra, 2)
	if err != nil {
		return err
	}
	// A crash while creating the file can leave it without its schema, and
	// so without any staged row.
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = 'stage_identity'`).Scan(&tables); err != nil {
		_ = db.Close()
		return startupError("read request stage", err)
	}
	if tables == 0 && store.readOnly {
		return db.Close()
	}
	if tables == 0 {
		if err := createStage(ctx, store, db); err != nil {
			_ = db.Close()
			return err
		}
	}
	if err := checkStageIdentity(ctx, store, db); err != nil {
		_ = db.Close()
		return err
	}
	store.stage = &requestStage{db: db}
	if store.readOnly {
		return nil
	}
	// Recovery: whatever an earlier process staged reaches the log first.
	if err := store.foldPending(ctx); err != nil {
		_ = db.Close()
		store.stage = nil
		return err
	}
	return nil
}

func checkStageIdentity(ctx context.Context, store *Store, db *sql.DB) error {
	storeID, err := getStoreID(ctx, store.db)
	if err != nil {
		return err
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT store_id FROM stage_identity`).Scan(&raw); err != nil {
		return startupError("read request stage identity", err)
	}
	if !bytes.Equal(raw, storeID[:]) {
		return integrity("open request stage", "stage file belongs to another store")
	}
	return nil
}

// EnableRequestStage makes this store stage served admissions, query trails
// and query outcomes, creating the stage file if needed, and starts the
// background folder. Close drains and folds what is left.
func (store *Store) EnableRequestStage(ctx context.Context) error {
	if err := store.requireWritable("enable request stage"); err != nil {
		return err
	}
	if store.stage == nil {
		db, err := openPool(ctx, stagePath(store), url.Values{}, 2)
		if err != nil {
			return err
		}
		if err := createStage(ctx, store, db); err != nil {
			_ = db.Close()
			return err
		}
		// Make the new file's directory entry durable before anything is
		// staged in it, so a power cut cannot drop the whole file.
		if err := syncDir(filepath.Dir(stagePath(store))); err != nil {
			_ = db.Close()
			return err
		}
		if err := checkStageIdentity(ctx, store, db); err != nil {
			_ = db.Close()
			return err
		}
		store.stage = &requestStage{db: db}
	}
	stage := store.stage
	if stage.jobs != nil {
		return nil
	}
	stage.jobs = make(chan stageJob, 256)
	stage.stagerDone = make(chan struct{})
	stage.stop = make(chan struct{})
	stage.done = make(chan struct{})
	go store.stager()
	if foldInBackground {
		go store.folder()
	} else {
		close(stage.done)
	}
	return nil
}

func createStage(ctx context.Context, store *Store, db *sql.DB) error {
	storeID, err := getStoreID(ctx, store.db)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return classify("create request stage", err)
	}
	defer tx.Rollback()
	var tables int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = 'stage_identity'`).Scan(&tables); err != nil {
		return classify("create request stage", err)
	}
	if tables == 0 {
		if _, err := tx.ExecContext(ctx, stageSchema); err != nil {
			return classify("create request stage", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO stage_identity(store_id) VALUES(?)`, storeID[:]); err != nil {
			return classify("create request stage", err)
		}
	}
	return classify("create request stage", tx.Commit())
}

// staging reports whether served writes go to the stage.
func (store *Store) staging() bool { return store.stage != nil && store.stage.jobs != nil }

// stageRows makes rows durable in one stage transaction, shared with any
// other waiting jobs, and returns after that commit.
func (store *Store) stageRows(ctx context.Context, rows ...stagedRow) error {
	job := stageJob{rows: rows, done: make(chan error, 1)}
	finishCommit := store.StartStage(mousa.StageCommit)
	stage := store.stage
	stage.mu.RLock()
	if stage.closed {
		stage.mu.RUnlock()
		err := wrap(CodeBusy, "stage request", errors.New("store is closing"))
		finishCommit(err)
		return err
	}
	select {
	case stage.jobs <- job:
		stage.mu.RUnlock()
	case <-ctx.Done():
		stage.mu.RUnlock()
		finishCommit(ctx.Err())
		return classify("stage request", ctx.Err())
	}
	// The job is queued; its outcome must be awaited even if ctx ends, or a
	// staged trail could be committed for an answer reported as failed. That
	// is harmless, but waiting keeps the reported result exact.
	err := <-job.done
	finishCommit(err)
	return err
}

func (store *Store) stager() {
	stage := store.stage
	defer close(stage.stagerDone)
	for first := range stage.jobs {
		group := []stageJob{first}
	drain:
		for len(group) < 64 {
			select {
			case job, ok := <-stage.jobs:
				if !ok {
					break drain
				}
				group = append(group, job)
			default:
				break drain
			}
		}
		for i, err := range store.commitStaged(group) {
			group[i].done <- err
		}
	}
}

// commitStaged writes each job under its own savepoint, so one refused job
// leaves no rows and does not fail its neighbours, then commits once.
func (store *Store) commitStaged(group []stageJob) []error {
	ctx := context.Background()
	errs := make([]error, len(group))
	fail := func(err error) []error {
		for i := range errs {
			if errs[i] == nil {
				errs[i] = err
			}
		}
		return errs
	}
	conn, err := store.stage.db.Conn(ctx)
	if err != nil {
		return fail(classify("stage request", err))
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fail(classify("stage request", err))
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	for i, job := range group {
		if _, err := conn.ExecContext(ctx, `SAVEPOINT stage_job`); err != nil {
			return fail(classify("stage request", err))
		}
		errs[i] = writeStagedRows(ctx, conn, job.rows)
		if errs[i] != nil {
			if _, err := conn.ExecContext(ctx, `ROLLBACK TO stage_job`); err != nil {
				return fail(classify("stage request", err))
			}
		}
		if _, err := conn.ExecContext(ctx, `RELEASE stage_job`); err != nil {
			return fail(classify("stage request", err))
		}
	}
	crashPoint("stage-before-commit")
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fail(classify("stage request", err))
	}
	committed = true
	crashPoint("stage-after-commit")
	return errs
}

func writeStagedRows(ctx context.Context, conn *sql.Conn, rows []stagedRow) error {
	for _, row := range rows {
		if _, err := conn.ExecContext(ctx, `INSERT INTO staged(kind, record_id, record) VALUES(?, ?, ?)`,
			row.kind, row.recordID, row.record); err != nil {
			if sqliteConstraint(err) {
				return integrity("stage request", row.kind+" is already staged")
			}
			return classify("stage request", err)
		}
		var back []byte
		if err := conn.QueryRowContext(ctx, `SELECT record FROM staged WHERE kind = ? AND record_id = ?`,
			row.kind, row.recordID).Scan(&back); err != nil {
			return classify("stage request", err)
		}
		if !bytes.Equal(back, row.record) {
			return integrity("stage request", "exact read-back disagrees with write")
		}
	}
	return nil
}

// foldInterval coalesces background folds: each one is a durable canonical
// commit that competes with ingest for the writer, so it runs at most this
// often rather than once per staged group.
const foldInterval = 250 * time.Millisecond

// folder folds staged rows shortly after they commit, so they reach the log
// even when no other canonical write happens.
func (store *Store) folder() {
	stage := store.stage
	defer close(stage.done)
	tick := time.NewTicker(foldInterval)
	defer tick.Stop()
	for {
		select {
		case <-stage.stop:
			return
		case <-tick.C:
		}
		// An error leaves rows staged; the next attempt or write retries.
		_ = store.foldPending(context.Background())
	}
}

// foldPending folds until the stage is empty. Each canonical write folds the
// next prefix itself (see writeImmediateAttempts), so this needs no callback.
func (store *Store) foldPending(ctx context.Context) error {
	if store.stage == nil || store.readOnly {
		return nil
	}
	// Retry a delete that failed after an earlier fold committed.
	store.pruneFolded()
	var backlog int
	if err := store.stage.db.QueryRowContext(ctx, `SELECT count(*) FROM staged WHERE seq > ?`, store.stage.folded.Load()).Scan(&backlog); err != nil {
		return classify("read request stage", err)
	}
	// Bounded by the backlog seen now: rows staged meanwhile fold later.
	if backlog == 0 {
		return nil
	}
	for range (backlog + foldBatch - 1) / foldBatch {
		if err := store.writeImmediateAttempts(ctx, foldOp, syncWriteAttempts, func(*sql.Conn) error { return nil }); err != nil {
			return err
		}
	}
	return nil
}

const foldOp = "fold request stage"

// drainStage folds everything staged before a canonical write that is not
// itself a fold, so a write whose admission or trail sits past the first
// foldBatch rows still finds it in the log. Each fold stays one bounded
// transaction.
func (store *Store) drainStage(ctx context.Context, op string) error {
	if store.stage == nil || store.readOnly || op == foldOp {
		return nil
	}
	var past int
	if err := store.stage.db.QueryRowContext(ctx, `SELECT 1 FROM staged WHERE seq > ? LIMIT 1 OFFSET ?`, store.stage.folded.Load(), foldBatch).Scan(&past); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return classify("read request stage", err)
	}
	return store.foldPending(ctx)
}

// foldStage appends the next staged prefix to the log inside the caller's
// canonical write transaction and returns the last folded stage sequence.
func (store *Store) foldStage(ctx context.Context, conn *sql.Conn) (int64, error) {
	if store.stage == nil {
		return 0, nil
	}
	rows, err := store.stage.db.QueryContext(ctx, `SELECT seq, kind, record_id, record FROM staged WHERE seq > ? ORDER BY seq LIMIT ?`, store.stage.folded.Load(), foldBatch)
	if err != nil {
		return 0, classify("read request stage", err)
	}
	type staged struct {
		seq int64
		stagedRow
	}
	var batch []staged
	for rows.Next() {
		var s staged
		if err := rows.Scan(&s.seq, &s.kind, &s.recordID, &s.record); err != nil {
			rows.Close()
			return 0, classify("read request stage", err)
		}
		batch = append(batch, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, classify("read request stage", err)
	}
	for i, s := range batch {
		if err := foldRow(ctx, conn, s.stagedRow); err != nil {
			return 0, fmt.Errorf("fold stage row %d: %w", s.seq, err)
		}
		if i == len(batch)/2 {
			crashPoint("fold-mid-transaction")
		}
	}
	if len(batch) == 0 {
		return 0, nil
	}
	return batch[len(batch)-1].seq, nil
}

func foldRow(ctx context.Context, conn *sql.Conn, row stagedRow) error {
	switch row.kind {
	case mousa.LogKindRequestAdmission:
		admission, err := mousa.DecodeRequestAdmission(row.record)
		if err != nil {
			return wrap(CodeIntegrity, "fold request admission", err)
		}
		var existing []byte
		err = conn.QueryRowContext(ctx, `SELECT record_json FROM request_admissions WHERE id = ?`, row.recordID).Scan(&existing)
		if err == nil {
			if !bytes.Equal(existing, row.record) {
				return integrity("fold request admission", "staged admission disagrees with the log")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return classify("fold request admission", err)
		}
		return admitRequest(ctx, conn, admission, row.record)
	case queryTrailKind:
		var existing []byte
		err := conn.QueryRowContext(ctx, `SELECT record_json FROM trails WHERE id = ?`, row.recordID).Scan(&existing)
		if err == nil {
			if !bytes.Equal(existing, row.record) {
				return integrity("fold query trail", "staged trail disagrees with the log")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return classify("fold query trail", err)
		}
		trail, err := mousa.DecodeTrail(row.record)
		if err != nil {
			return wrap(CodeIntegrity, "fold query trail", err)
		}
		return putTrail(ctx, conn, trail)
	case mousa.LogKindRequestOutcome:
		var staged stagedOutcome
		if err := json.Unmarshal(row.record, &staged); err != nil {
			return wrap(CodeIntegrity, "fold request outcome", err)
		}
		if !bytes.Equal(requestRecordID(staged.RequestID), row.recordID) {
			return integrity("fold request outcome", "staged outcome names another request")
		}
		existing, _, err := readRequestOutcome(ctx, conn, staged.RequestID)
		if err == nil {
			if existing.State != staged.State || existing.ErrorCode != staged.ErrorCode ||
				existing.Evidence.TrailID == nil || *existing.Evidence.TrailID != staged.TrailID {
				return integrity("fold request outcome", "staged outcome disagrees with the log")
			}
			return nil
		}
		if !IsCode(err, CodeNotFound) {
			return err
		}
		admission, err := readRequestAdmission(ctx, conn, staged.RequestID)
		if err != nil {
			return err
		}
		return finishRequestAt(ctx, conn, admission, staged.State, staged.ErrorCode,
			mousa.RequestEvidence{TrailID: &staged.TrailID}, staged.FinishedAtUsec)
	}
	return integrity("fold request stage", "unknown staged kind "+row.kind)
}

// dropFolded records a folded prefix after its canonical commit and removes
// it. A failed delete leaves the rows staged; this store's later folds read
// past them, and another store's fold finds them in the log and skips them.
func (store *Store) dropFolded(last int64) {
	if last == 0 {
		return
	}
	for cur := store.stage.folded.Load(); cur < last && !store.stage.folded.CompareAndSwap(cur, last); cur = store.stage.folded.Load() {
	}
	crashPoint("fold-after-commit")
	store.pruneFolded()
	crashPoint("fold-after-delete")
}

// pruneFolded deletes the rows this store has committed to the log. A failure
// is retried by the next fold or foldPending.
func (store *Store) pruneFolded() {
	if last := store.stage.folded.Load(); last > 0 {
		_, _ = store.stage.db.ExecContext(context.Background(), `DELETE FROM staged WHERE seq <= ?`, last)
	}
}

func (store *Store) isStaged(ctx context.Context, kind string, recordID []byte) bool {
	var one int
	return store.stage.db.QueryRowContext(ctx, `SELECT 1 FROM staged WHERE kind = ? AND record_id = ?`, kind, recordID).Scan(&one) == nil
}

// stagedRead runs a read of one trail or request. When the record is still
// staged, a writable store folds the stage and reads again; a read-only store,
// which cannot fold, reports a retryable busy error instead of not found.
func stagedRead[T any](ctx context.Context, store *Store, kind string, recordID []byte, read func() (T, error)) (T, error) {
	value, err := read()
	if err == nil || store.stage == nil || !IsCode(err, CodeNotFound) {
		return value, err
	}
	if !store.isStaged(ctx, kind, recordID) {
		// A fold commits the log before it deletes the staged row, so a row
		// missing from the stage now is either unknown or already in the log.
		return read()
	}
	if store.readOnly {
		return value, wrap(CodeBusy, "read "+kind, errors.New("record is staged and not yet in the log; retry"))
	}
	if err := store.foldPending(ctx); err != nil {
		return value, err
	}
	return read()
}

// closeStage stops staging, folds what is left and closes the stage file.
func (store *Store) closeStage() error {
	stage := store.stage
	if stage == nil {
		return nil
	}
	stage.mu.Lock()
	if stage.closed {
		stage.mu.Unlock()
		return nil
	}
	stage.closed = true
	stage.mu.Unlock()
	var err error
	if stage.jobs != nil {
		close(stage.jobs)
		<-stage.stagerDone
		close(stage.stop)
		<-stage.done
	}
	if !store.readOnly {
		err = store.foldPending(context.Background())
	}
	return errors.Join(err, stage.db.Close())
}

// Test hooks: crashPoint stops a helper process at a named step, and
// foldInBackground lets a crash test decide when folds run.
var (
	crashPoint       = func(string) {}
	foldInBackground = true
)

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return wrap(CodeInternal, "sync stage directory", err)
	}
	defer d.Close()
	return wrap(CodeInternal, "sync stage directory", d.Sync())
}
