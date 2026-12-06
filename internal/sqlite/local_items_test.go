package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
	driverSQLite "modernc.org/sqlite"
)

func TestItemChangeProjectsActivationDate(t *testing.T) {
	ctx := t.Context()
	db, err := connect(ctx, filepath.Join(t.TempDir(), "store.sqlite"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := createSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	source, repr := mousa.SourceID{1}, mousa.RepresentationID{1}
	if _, err := db.ExecContext(ctx, `INSERT INTO sources VALUES (?1, x'01');
		INSERT INTO representations VALUES (?2, x'01');
		INSERT INTO local_items (source_id, item_id, representation_id, active, path)
		VALUES (?1, 'doc', ?2, 1, 'doc')`, source[:], repr[:]); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	if err := store.writeImmediate(ctx, "activate test item", func(conn *sql.Conn) error {
		return appendItemChange(ctx, conn, source, "doc", nil, &repr, "doc", Activity{})
	}); err != nil {
		t.Fatal(err)
	}
	var date sql.NullInt64
	var seq uint64
	var record []byte
	if err := db.QueryRowContext(ctx, `SELECT d.activation_seq, d.activated_at_usec, c.record_json
		FROM local_items d JOIN log l ON l.seq = d.activation_seq
		JOIN item_changes c ON c.id = l.record_id`).Scan(&seq, &date, &record); err != nil {
		t.Fatal(err)
	}
	change, err := mousa.DecodeItemChange(record)
	if err != nil {
		t.Fatal(err)
	}
	recorded := change.ActivatedAtUsec
	if !date.Valid || date.Int64 != recorded || recorded <= 0 {
		t.Fatalf("projected date = %v, want recorded date %d", date, recorded)
	}
	if got, err := readItemActivationTime(ctx, db, seq, source, "doc", repr); got != recorded || err != nil {
		t.Fatalf("read activation date = %d, %v; want %d", got, err, recorded)
	}
	if _, err := db.ExecContext(ctx, `UPDATE local_items SET activated_at_usec = activated_at_usec + 1`); err != nil {
		t.Fatal(err)
	}
	heads := map[localItemKey]localItemHead{}
	if err := applyVerifiedItemChange(heads, change); err != nil {
		t.Fatal(err)
	}
	if err := verifyItemChangeHeads(ctx, db, heads); !IsCode(err, CodeIntegrity) {
		t.Fatalf("verify tampered activation date = %v, want integrity error", err)
	}
}

func prepareLocalRevision(t *testing.T, store *Store, item, text string, policies ...string) (mousa.Source, mousa.Representation, []byte) {
	t.Helper()
	ctx := context.Background()
	sourceID, err := mousa.NewSourceID("mousa-local", "activation-test")
	if err != nil {
		t.Fatal(err)
	}
	source := mousa.Source{Schema: mousa.SourceSchema, ID: sourceID, Namespace: "mousa-local", ExternalSourceID: "activation-test"}
	digest := testDigest(text)
	external := fmt.Sprintf("item/%s@%x", item, digest)
	observationID, err := mousa.NewObservationID(sourceID, external)
	if err != nil {
		t.Fatal(err)
	}
	observation := mousa.Observation{Schema: mousa.ObservationSchema, ID: observationID, SourceID: sourceID, ExternalObservationID: external}
	artifactID, err := mousa.NewArtifactID(observationID, "body")
	if err != nil {
		t.Fatal(err)
	}
	artifact := mousa.Artifact{Schema: mousa.ArtifactSchema, ID: artifactID, ObservationID: observationID, ArtifactKey: "body", MediaType: mousa.UTF8TextMediaType, ContentSHA256: digest, ByteLength: uint64(len(text))}
	batch := mousa.IngestBatch{AdapterID: "test", AdapterVersion: "1", Initiative: mousa.InitiativePush, Form: mousa.FormItem, CapturedAtUsec: 1, Source: source, Observation: observation, Artifacts: []mousa.Artifact{artifact}}
	if err := store.ApplyIngest(ctx, batch); err != nil {
		t.Fatal(err)
	}
	policy := mousa.TextSegmentFixedV1
	if len(policies) > 0 {
		policy = policies[0]
	}
	representation, normalized, err := mousa.NormalizeUTF8TextWithPolicy(artifact, []byte(text), policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutRepresentation(ctx, representation); err != nil {
		t.Fatal(err)
	}
	segments, err := mousa.SegmentUTF8Text(representation, normalized)
	if err != nil {
		t.Fatal(err)
	}
	for _, segment := range segments {
		if err := store.PutSegment(ctx, segment); err != nil {
			t.Fatal(err)
		}
	}
	return source, representation, normalized
}

func assertOnlyLocalText(t *testing.T, store *Store, want string) {
	t.Helper()
	got, err := store.SearchLexical(context.Background(), "oldterm OR newterm", 10)
	if err != nil || len(got) != 1 || got[0].Text != want {
		t.Fatalf("retrieved revisions = %#v, %v; want only %q", got, err, want)
	}
}

func TestLocalItemReplacementAndDeletionRollBackTogether(t *testing.T) {
	ctx := context.Background()
	store := openLexicalStore(t)
	defer store.Close()
	source, old, oldText := prepareLocalRevision(t, store, "doc", "oldterm evidence")
	if _, err := store.ActivateLocalItem(ctx, source.ID, "doc", old.ID, oldText, nil, ""); err != nil {
		t.Fatal(err)
	}
	_, next, nextText := prepareLocalRevision(t, store, "doc", "newterm evidence")
	if _, err := store.db.ExecContext(ctx, `CREATE TEMP TRIGGER reject_local_activation BEFORE UPDATE ON local_items BEGIN SELECT RAISE(ABORT, 'injected activation failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ActivateLocalItem(ctx, source.ID, "doc", next.ID, nextText, nil, ""); err == nil {
		t.Fatal("replacement ignored injected failure")
	}
	assertOnlyLocalText(t, store, string(oldText))
	if _, err := store.DeleteLocalItem(ctx, source.ID, "doc"); err == nil {
		t.Fatal("deletion ignored injected failure")
	}
	assertOnlyLocalText(t, store, string(oldText))
	if _, err := store.db.ExecContext(ctx, `DROP TRIGGER reject_local_activation`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ActivateLocalItem(ctx, source.ID, "doc", next.ID, nextText, nil, ""); err != nil {
		t.Fatal(err)
	}
	assertOnlyLocalText(t, store, string(nextText))
	if _, err := store.DeleteLocalItem(ctx, source.ID, "doc"); err != nil {
		t.Fatal(err)
	}
	got, err := store.SearchLexical(ctx, "oldterm OR newterm", 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("deleted evidence = %#v, %v", got, err)
	}
}

func TestLocalItemReaderSeesOneActivationSnapshot(t *testing.T) {
	ctx := context.Background()
	store := openLexicalStore(t)
	defer store.Close()
	source, old, oldText := prepareLocalRevision(t, store, "doc", "oldterm evidence")
	if _, err := store.ActivateLocalItem(ctx, source.ID, "doc", old.ID, oldText, nil, ""); err != nil {
		t.Fatal(err)
	}
	_, next, nextText := prepareLocalRevision(t, store, "doc", "newterm evidence")
	reader, err := connect(ctx, store.path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	before, err := getLocalItem(ctx, tx, source.ID, "doc")
	if err != nil || before.RepresentationID != old.ID {
		t.Fatalf("initial snapshot = %#v, %v", before, err)
	}
	if _, err := store.ActivateLocalItem(ctx, source.ID, "doc", next.ID, nextText, nil, ""); err != nil {
		t.Fatal(err)
	}
	var text string
	if err := tx.QueryRowContext(ctx, `SELECT text FROM segment_lexical_fts WHERE segment_lexical_fts MATCH 'oldterm OR newterm'`).Scan(&text); err != nil || text != string(oldText) {
		t.Fatalf("existing reader saw %q, %v; want old revision", text, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertOnlyLocalText(t, store, string(nextText))
}

func TestLocalItemAbruptExitBeforeCommitRetainsOldEvidence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "crash.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	source, old, oldText := prepareLocalRevision(t, store, "doc", "oldterm evidence")
	if _, err := store.ActivateLocalItem(ctx, source.ID, "doc", old.ID, oldText, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLocalItemCrashHelper$")
	cmd.Env = append(os.Environ(), "MOUSA_LOCAL_CRASH_PATH="+path)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 77 {
		t.Fatalf("crash helper = %v; output %s", err, out)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	assertOnlyLocalText(t, store, string(oldText))
	current, err := store.GetLocalItem(ctx, source.ID, "doc")
	if err != nil || current.RepresentationID != old.ID || !current.Active {
		t.Fatalf("recovered activation = %#v, %v", current, err)
	}
	_, next, nextText := prepareLocalRevision(t, store, "doc", "newterm evidence")
	if action, err := store.ActivateLocalItem(ctx, source.ID, "doc", next.ID, nextText, nil, ""); err != nil || action != "updated" {
		t.Fatalf("retry = %q, %v", action, err)
	}
	assertOnlyLocalText(t, store, string(nextText))
}

func TestLocalItemCrashHelper(t *testing.T) {
	path := os.Getenv("MOUSA_LOCAL_CRASH_PATH")
	if path == "" {
		t.Skip("subprocess helper")
	}
	driverSQLite.MustRegisterScalarFunction("crash_before_local_commit", 0, func(*driverSQLite.FunctionContext, []driver.Value) (driver.Value, error) {
		os.Exit(77)
		return nil, nil
	})
	store, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	policy := os.Getenv("MOUSA_LOCAL_CRASH_POLICY")
	if policy == "" {
		policy = mousa.TextSegmentFixedV1
	}
	source, next, text := prepareLocalRevision(t, store, "doc", "newterm evidence", policy)
	if _, err := store.db.Exec(`CREATE TEMP TRIGGER crash_local_activation AFTER UPDATE ON local_items BEGIN SELECT crash_before_local_commit(); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ActivateLocalItem(context.Background(), source.ID, "doc", next.ID, text, nil, ""); err != nil {
		t.Fatal(err)
	}
	t.Fatal("activation did not reach crash point")
}

// A failed item must not let another writer in before the prefix commits:
// the prefix stays under the batch's original writer lock.
func TestDocumentBatchPrefixSurvivesInterveningWithdrawal(t *testing.T) {
	ctx := t.Context()
	s := openLexicalStore(t)
	defer s.Close()
	seed := testPushBatch(t, "review-seed", nil)
	prefix := testPushBatch(t, "review-prefix", nil)
	if err := s.ApplyIngest(ctx, seed); err != nil {
		t.Fatal(err)
	}
	id, err := mousa.NewWithdrawalID(seed.Source.ID, "review-withdrawal")
	if err != nil {
		t.Fatal(err)
	}
	withdraw := mousa.SourceWithdrawal{
		Schema: mousa.SourceWithdrawalSchema, ID: id, SourceID: seed.Source.ID,
		ExternalWithdrawalID: "review-withdrawal", AdapterID: seed.AdapterID,
		AdapterVersion: seed.AdapterVersion, OccurredAtUsec: 2,
	}
	writer, err := Open(ctx, s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	acquisitions := 0
	observed := s.Observed(func(o mousa.StageObservation) {
		if o.Stage == mousa.StageQueue && o.Phase == mousa.StagePhaseStart {
			acquisitions++
			if acquisitions == 2 {
				if err := writer.WithdrawSource(ctx, withdraw); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	itemErr := errors.New("second item could not be applied")
	n, err := observed.ApplyDocumentBatch(ctx, 2, func(scoped *Store, i int) error {
		if i == 1 {
			return itemErr
		}
		return scoped.ApplyIngest(ctx, prefix)
	})
	_, getErr := s.GetObservation(ctx, prefix.Observation.ID)
	if n != 1 || !errors.Is(err, itemErr) || getErr != nil {
		t.Fatalf("previously successful prefix lost: acquisitions=%d, committed=%d, error=%v, observation=%v", acquisitions, n, err, getErr)
	}
}
