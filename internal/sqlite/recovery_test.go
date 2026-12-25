package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
	_ "modernc.org/sqlite"
)

func TestBackupCapturesWALAndNeverOverwrites(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(ctx, filepath.Join(dir, "live.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	source, observation, artifact, base, mixed, segment := testRecordGraph(t)
	for _, write := range []struct {
		name string
		put  func() error
	}{
		{"source", func() error { return store.PutSource(ctx, source) }},
		{"observation", func() error { return store.PutObservation(ctx, observation) }},
		{"artifact", func() error { return store.PutArtifact(ctx, artifact) }},
		{"base representation", func() error { return store.PutRepresentation(ctx, base) }},
		{"mixed representation", func() error { return store.PutRepresentation(ctx, mixed) }},
		{"segment", func() error { return store.PutSegment(ctx, segment) }},
	} {
		if err := write.put(); err != nil {
			t.Fatalf("put %s: %v", write.name, err)
		}
	}
	destination := filepath.Join(dir, "backup.sqlite")
	if err := store.Backup(ctx, destination); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	backup, err := OpenReadOnly(ctx, destination)
	if err != nil {
		t.Fatalf("OpenReadOnly backup: %v", err)
	}
	if _, err := backup.GetSegment(ctx, segment.ID); err != nil {
		t.Fatalf("GetSegment backup: %v", err)
	}
	if err := backup.Close(); err != nil {
		t.Fatalf("Close backup: %v", err)
	}
	before, err := os.ReadFile(destination)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if err := store.Backup(ctx, destination); !IsCode(err, CodeConflict) {
		t.Fatalf("second Backup error = %v, want conflict", err)
	}
	after, err := os.ReadFile(destination)
	if err != nil {
		t.Fatalf("read backup after refusal: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("refused backup changed destination")
	}
}

func TestRecordWritesFailClosedAndRetryExactly(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "records.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	source, observation, artifact, base, mixed, segment := testRecordGraph(t)
	if err := store.PutObservation(ctx, observation); !IsCode(err, CodeConflict) {
		t.Fatalf("missing parent error = %v, want conflict", err)
	}
	for _, put := range []func() error{
		func() error { return store.PutSource(ctx, source) },
		func() error { return store.PutObservation(ctx, observation) },
		func() error { return store.PutArtifact(ctx, artifact) },
		func() error { return store.PutRepresentation(ctx, base) },
		func() error { return store.PutRepresentation(ctx, mixed) },
		func() error { return store.PutSegment(ctx, segment) },
	} {
		if err := put(); err != nil {
			t.Fatalf("first write: %v", err)
		}
		if err := put(); err != nil {
			t.Fatalf("exact duplicate retry: %v", err)
		}
	}
	collision := artifact
	collision.ContentSHA256 = testDigest("different")
	if err := store.PutArtifact(ctx, collision); !IsCode(err, CodeConflict) {
		t.Fatalf("same-ID collision error = %v, want conflict", err)
	}
	outOfBounds := segment
	outOfBounds.Selector = mousa.NewTextByteRangeSelector(0, mixed.ByteLength+1)
	outOfBounds.ID, err = mousa.NewSegmentID(mixed.ID, outOfBounds.Selector, outOfBounds.ContentSHA256)
	if err != nil {
		t.Fatalf("NewSegmentID out of bounds: %v", err)
	}
	if err := store.PutSegment(ctx, outOfBounds); !IsCode(err, CodeInvalidRecord) {
		t.Fatalf("selector bounds error = %v, want invalid_record", err)
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM sources WHERE id = ?`, source.ID[:]); err == nil {
		t.Fatal("parent delete succeeded")
	}
	if _, err := store.GetSource(ctx, source.ID); err != nil {
		t.Fatalf("source after restricted delete: %v", err)
	}

	interrupted := errors.New("interrupt after insert")
	other := testSourceNamed(t, "other")
	data, err := mousa.EncodeSource(other)
	if err != nil {
		t.Fatalf("EncodeSource: %v", err)
	}
	err = store.writeImmediate(ctx, "interrupted test", func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `INSERT INTO sources(id, record_json) VALUES(?, ?)`, other.ID[:], data); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("interrupted write error = %v", err)
	}
	if _, err := store.GetSource(ctx, other.ID); !IsCode(err, CodeNotFound) {
		t.Fatalf("interrupted row error = %v, want not_found", err)
	}
}

func TestDamagedStoreFailsWithoutRepairWrites(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string)
	}{
		{"unexpected object", func(t *testing.T, path string) {
			rawExec(t, path, `CREATE TABLE unexpected_object(id INTEGER PRIMARY KEY) STRICT`)
		}},
		{"partial schema", func(t *testing.T, path string) {
			rawExec(t, path, `DROP TABLE segments`)
		}},
		{"malformed schema", func(t *testing.T, path string) {
			rawExec(t, path, `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql='broken' WHERE name='sources'; PRAGMA writable_schema=OFF`)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "damaged.sqlite")
			createCurrent(t, path)
			test.mutate(t, path)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read before open: %v", err)
			}
			if err := verifyPath(t.Context(), path); !IsCode(err, CodeIntegrity) {
				t.Fatalf("verify = %v, want integrity", err)
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatalf("read after open: %v", readErr)
			}
			if string(after) != string(before) {
				t.Fatal("failed startup changed database bytes")
			}
		})
	}
}

func TestBusyErrorIsRetryable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "busy.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	locker, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open locker: %v", err)
	}
	defer locker.Close()
	conn, err := locker.db.Conn(ctx)
	if err != nil {
		t.Fatalf("locker conn: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("begin lock: %v", err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	if _, err := store.db.ExecContext(ctx, `PRAGMA busy_timeout = 25`); err != nil {
		t.Fatal(err)
	}
	err = store.PutSource(ctx, testSourceNamed(t, "busy"))
	var storageErr *Error
	if !errors.As(err, &storageErr) || storageErr.Code != CodeBusy || !storageErr.Retryable {
		t.Fatalf("busy error = %#v, want retryable busy", err)
	}
}

func TestInterruptedWritesRecoverOnReopen(t *testing.T) {
	ctx := context.Background()
	t.Run("schema", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "schema.sqlite")
		runCrashHelper(t, "schema", path)
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("Open after interrupted schema creation: %v", err)
		}
		defer store.Close()
		var version int
		if err := store.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
			t.Fatalf("schema version = %d err=%v, want %d", version, err, schemaVersion)
		}
	})
	t.Run("record", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "record.sqlite")
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		runCrashHelper(t, "record", path)
		store, err = Open(ctx, path)
		if err != nil {
			t.Fatalf("Open after interrupted record: %v", err)
		}
		defer store.Close()
		id, err := mousa.NewSourceID("crash", "record")
		if err != nil {
			t.Fatalf("NewSourceID: %v", err)
		}
		if _, err := store.GetSource(ctx, id); !IsCode(err, CodeNotFound) {
			t.Fatalf("interrupted record error = %v, want not_found", err)
		}
	})
	t.Run("ingest", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ingest.sqlite")
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		runCrashHelper(t, "ingest", path)
		store, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		source, observation := recoveryObservation(t, "crash-ingest")
		if _, err := store.GetSource(ctx, source.ID); !IsCode(err, CodeNotFound) {
			t.Fatalf("interrupted ingest source = %v", err)
		}
		if _, err := store.GetObservation(ctx, observation.ID); !IsCode(err, CodeNotFound) {
			t.Fatalf("interrupted ingest observation = %v", err)
		}
		if _, err := store.SourceLifecycle(ctx, source.ID); !IsCode(err, CodeNotFound) {
			t.Fatalf("interrupted ingest lifecycle = %v", err)
		}
	})
	t.Run("withdrawal", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "withdrawal.sqlite")
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		source := testSource(t)
		if err := store.PutSource(ctx, source); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `INSERT INTO source_ingest_state(source_id, collection_state) VALUES(?, 'active')`, source.ID[:]); err != nil {
			t.Fatal(err)
		}
		priorState, err := store.SourceLifecycle(ctx, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		runCrashHelper(t, "withdrawal", path)
		store, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		state, err := store.SourceLifecycle(ctx, source.ID)
		if err != nil || !reflect.DeepEqual(state, priorState) {
			t.Fatalf("lifecycle = %#v err=%v, want %#v", state, err, priorState)
		}
		withdrawalID, _ := mousa.NewWithdrawalID(source.ID, "crash-withdrawal")
		if _, err := getSourceWithdrawal(ctx, store.db, withdrawalID); !IsCode(err, CodeNotFound) {
			t.Fatalf("interrupted withdrawal = %v", err)
		}
	})

}

func TestCrashHelper(t *testing.T) {
	mode := os.Getenv("MOUSA_SQLITE_CRASH_MODE")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	path := os.Getenv("MOUSA_SQLITE_CRASH_PATH")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		os.Exit(2)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		os.Exit(3)
	}
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		os.Exit(4)
	}
	switch mode {
	case "schema":
		if _, err := conn.ExecContext(context.Background(), schemaSQL); err != nil {
			os.Exit(5)
		}
	case "record":
		id, err := mousa.NewSourceID("crash", "record")
		if err != nil {
			os.Exit(7)
		}
		record := mousa.Source{Schema: mousa.SourceSchema, ID: id, Namespace: "crash", ExternalSourceID: "record"}
		data, err := mousa.EncodeSource(record)
		if err != nil {
			os.Exit(8)
		}
		if _, err := conn.ExecContext(context.Background(), `INSERT INTO sources(id, record_json) VALUES(?, ?)`, id[:], data); err != nil {
			os.Exit(9)
		}
	case "ingest":
		source, observation := recoveryObservation(t, "crash-ingest")
		sourceData, _ := mousa.EncodeSource(source)
		observationData, _ := mousa.EncodeObservation(observation)
		if _, err := conn.ExecContext(context.Background(), `INSERT INTO sources(id, record_json) VALUES(?, ?)`, source.ID[:], sourceData); err != nil {
			os.Exit(11)
		}
		if _, err := conn.ExecContext(context.Background(), `INSERT INTO observations(id, source_id, record_json) VALUES(?, ?, ?)`, observation.ID[:], source.ID[:], observationData); err != nil {
			os.Exit(12)
		}
		if _, err := conn.ExecContext(context.Background(), `INSERT INTO source_ingest_state(source_id, collection_state) VALUES(?, 'active')`, source.ID[:]); err != nil {
			os.Exit(19)
		}
	case "withdrawal":
		sourceID, _ := mousa.NewSourceID("test", "source-1")
		withdrawalID, _ := mousa.NewWithdrawalID(sourceID, "crash-withdrawal")
		withdrawal := mousa.SourceWithdrawal{Schema: mousa.SourceWithdrawalSchema, ID: withdrawalID, SourceID: sourceID, ExternalWithdrawalID: "crash-withdrawal", AdapterID: "test.adapter", AdapterVersion: "1", OccurredAtUsec: 2}
		data, _ := mousa.EncodeSourceWithdrawal(withdrawal)
		if _, err := conn.ExecContext(context.Background(), `INSERT INTO source_withdrawals(id, source_id, occurred_at_usec, record_json) VALUES(?, ?, ?, ?)`, withdrawalID[:], sourceID[:], withdrawal.OccurredAtUsec, data); err != nil {
			os.Exit(13)
		}
		if _, err := conn.ExecContext(context.Background(), `UPDATE source_ingest_state SET collection_state = ?, current_withdrawal_id = ? WHERE source_id = ?`, mousa.CollectionWithdrawn, withdrawalID[:], sourceID[:]); err != nil {
			os.Exit(20)
		}
	default:
		os.Exit(10)
	}
	if _, err := os.Stdout.Write([]byte("ready\n")); err != nil {
		os.Exit(21)
	}
	os.Exit(0)
}

func runCrashHelper(t *testing.T, mode, path string) {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
	command.Env = append(os.Environ(), "MOUSA_SQLITE_CRASH_MODE="+mode, "MOUSA_SQLITE_CRASH_PATH="+path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("crash helper %s: %v\n%s", mode, err, output)
	} else if string(output) != "ready\n" {
		t.Fatalf("crash helper %s marker = %q, want ready", mode, output)
	}
}

func TestCheckpointTruncatesOrReturnsRetryableBusy(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "checkpoint.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	if err := store.PutSource(ctx, testSourceNamed(t, "first")); err != nil {
		t.Fatalf("PutSource(first): %v", err)
	}
	if err := store.Checkpoint(ctx); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	reader, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_query_only=1&_busy_timeout=1000")
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer reader.Close()
	readerConn, err := reader.Conn(ctx)
	if err != nil {
		t.Fatalf("reader conn: %v", err)
	}
	defer readerConn.Close()
	if _, err := readerConn.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatalf("begin reader: %v", err)
	}
	defer readerConn.ExecContext(context.Background(), `ROLLBACK`)
	var count int
	if err := readerConn.QueryRowContext(ctx, `SELECT count(*) FROM sources`).Scan(&count); err != nil {
		t.Fatalf("establish reader snapshot: %v", err)
	}
	if err := store.PutSource(ctx, testSourceNamed(t, "second")); err != nil {
		t.Fatalf("PutSource(second): %v", err)
	}
	err = store.Checkpoint(ctx)
	var storageErr *Error
	if !errors.As(err, &storageErr) || storageErr.Code != CodeBusy || !storageErr.Retryable {
		t.Fatalf("Checkpoint error = %#v, want retryable busy", err)
	}
}

func TestBusyTimeoutIsBoundedNearOneSecond(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "busy-timing.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	locker, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open locker: %v", err)
	}
	defer locker.Close()
	conn, err := locker.db.Conn(ctx)
	if err != nil {
		t.Fatalf("locker conn: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("begin lock: %v", err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	if _, err := store.db.ExecContext(ctx, `PRAGMA busy_timeout = 25`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err = store.PutSource(ctx, testSourceNamed(t, "timed-busy"))
	elapsed := time.Since(started)
	var storageErr *Error
	if !errors.As(err, &storageErr) || storageErr.Code != CodeBusy || !storageErr.Retryable {
		t.Fatalf("busy error = %#v, want retryable busy", err)
	}
	if elapsed < 500*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("busy wait = %v, want bounded near one second", elapsed)
	}
}

func TestBackupSnapshotRestoresAndFailedBackupLeavesSourceUsable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.sqlite")
	backupPath := filepath.Join(dir, "backup.sqlite")
	store, err := Open(ctx, livePath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	before := testSourceNamed(t, "before-backup")
	if err := store.PutSource(ctx, before); err != nil {
		t.Fatalf("PutSource before backup: %v", err)
	}
	if err := store.Backup(ctx, backupPath); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	after := testSourceNamed(t, "after-backup")
	if err := store.PutSource(ctx, after); err != nil {
		t.Fatalf("PutSource after backup: %v", err)
	}
	if err := store.Backup(ctx, backupPath); !IsCode(err, CodeConflict) {
		t.Fatalf("second Backup error = %v, want conflict", err)
	}
	if _, err := store.GetSource(ctx, before.ID); err != nil {
		t.Fatalf("source unusable after failed backup: %v", err)
	}
	last := testSourceNamed(t, "after-failed-backup")
	if err := store.PutSource(ctx, last); err != nil {
		t.Fatalf("write after failed backup: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close live store: %v", err)
	}

	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	restoredPath := filepath.Join(dir, "restored.sqlite")
	if err := os.WriteFile(restoredPath, backupBytes, 0o600); err != nil {
		t.Fatalf("restore backup bytes: %v", err)
	}
	restored, err := Open(ctx, restoredPath)
	if err != nil {
		t.Fatalf("Open restored backup: %v", err)
	}
	defer restored.Close()
	if _, err := restored.GetSource(ctx, before.ID); err != nil {
		t.Fatalf("restored pre-backup source: %v", err)
	}
	for _, absent := range []mousa.SourceID{after.ID, last.ID} {
		if _, err := restored.GetSource(ctx, absent); !IsCode(err, CodeNotFound) {
			t.Fatalf("restored post-backup source error = %v, want not_found", err)
		}
	}
}

func TestBackupPreservesWithdrawalAndLifecycle(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "source.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	source := testSource(t)
	if err := store.PutSource(ctx, source); err != nil {
		t.Fatal(err)
	}
	withdrawalID, _ := mousa.NewWithdrawalID(source.ID, "backup-withdrawal")
	withdrawal := mousa.SourceWithdrawal{Schema: mousa.SourceWithdrawalSchema, ID: withdrawalID, SourceID: source.ID, ExternalWithdrawalID: "backup-withdrawal", AdapterID: "test.adapter", AdapterVersion: "1", OccurredAtUsec: 2}
	if err := store.WithdrawSource(ctx, withdrawal); err != nil {
		t.Fatal(err)
	}
	wantState, err := store.SourceLifecycle(ctx, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "backup.sqlite")
	if err := store.Backup(ctx, destination); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	backup, err := OpenReadOnly(ctx, destination)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	gotWithdrawal, err := getSourceWithdrawal(ctx, backup.db, withdrawal.ID)
	if err != nil || !reflect.DeepEqual(gotWithdrawal, withdrawal) {
		t.Fatalf("withdrawal = %#v err=%v, want %#v", gotWithdrawal, err, withdrawal)
	}
	state, err := backup.SourceLifecycle(ctx, source.ID)
	if err != nil || !reflect.DeepEqual(state, wantState) {
		t.Fatalf("lifecycle = %#v err=%v, want %#v", state, err, wantState)
	}
}

func TestSuccessfulCheckpointTruncatesWAL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "checkpoint-truncate.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	if err := store.PutSource(ctx, testSourceNamed(t, "checkpoint")); err != nil {
		t.Fatalf("PutSource: %v", err)
	}
	if err := store.Checkpoint(ctx); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	info, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatalf("stat WAL: %v", err)
	}
	if info.Size() != 0 {
		t.Fatalf("WAL size = %d, want 0 after TRUNCATE checkpoint", info.Size())
	}
}

func recoveryObservation(t *testing.T, name string) (mousa.Source, mousa.Observation) {
	t.Helper()
	source := testSource(t)
	id, err := mousa.NewObservationID(source.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	return source, mousa.Observation{Schema: mousa.ObservationSchema, ID: id, SourceID: source.ID, ExternalObservationID: name}
}

func testSourceNamed(t *testing.T, externalID string) mousa.Source {
	t.Helper()
	id, err := mousa.NewSourceID("test", externalID)
	if err != nil {
		t.Fatalf("NewSourceID: %v", err)
	}
	return mousa.Source{Schema: mousa.SourceSchema, ID: id, Namespace: "test", ExternalSourceID: externalID}
}
