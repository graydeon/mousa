package sqlite

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graydeon/mousa/internal/checkpoint"
	"github.com/graydeon/mousa/internal/mousa"
)

const stageTestRequestID = "AAAAAAAAAAAAAAAAAAAAAAAAAA"

func stageTestAdmission() mousa.RequestAdmission {
	return mousa.RequestAdmission{Authenticated: true, Operation: mousa.RequestOperationQuery,
		Principal: "audit-test", ReceivedAtUsec: 1, RequestID: stageTestRequestID}
}

func TestWriteGrantRevokedAfterAdmission(t *testing.T) {
	for _, op := range []mousa.RequestOperation{mousa.RequestOperationMove, mousa.RequestOperationDocument, mousa.RequestOperationNote} {
		t.Run(string(op), func(t *testing.T) {
			ctx := t.Context()
			s := openLexicalStore(t)
			var sourceID mousa.SourceID
			if op == mousa.RequestOperationNote {
				source := testSourceNamed(t, "notes")
				if err := s.PutSource(ctx, source); err != nil {
					t.Fatal(err)
				}
				sourceID = source.ID
			} else {
				sourceID, _ = seedAuditItem(t, s, "the-item", "harbor evidence")
			}
			if _, _, err := s.SetSourceAccess(ctx, sourceID, mousa.SourceAccessAllow, "test"); err != nil {
				t.Fatal(err)
			}
			admission := stageTestAdmission()
			admission.Operation = op
			grant := mousa.GrantEvent{Principal: admission.Principal, Direction: mousa.GrantWrite, State: mousa.EventOn, Target: "all"}
			if err := s.SetGrants(ctx, []mousa.GrantEvent{grant}); err != nil {
				t.Fatal(err)
			}
			if err := s.AdmitRequest(ctx, admission); err != nil {
				t.Fatal(err)
			}
			grant.State = mousa.EventOff
			if err := s.SetGrants(ctx, []mousa.GrantEvent{grant}); err != nil {
				t.Fatal(err)
			}
			var err error
			switch op {
			case mousa.RequestOperationMove:
				_, err = s.Move(ctx, sourceID, mousa.MoveSelector{ItemID: "the-item", To: "moved"}, admission.Principal, &admission)
			case mousa.RequestOperationDocument:
				_, err = s.ApplyRequestDocument(ctx, admission, sourceID, "the-item", nil, func(*Store) (string, error) {
					t.Fatal("revoked document reached the write")
					return "", nil
				})
			case mousa.RequestOperationNote:
				_, _, err = s.RememberAdmitted(ctx, sourceID, []byte("new note"), nil, nil, nil, admission, func(*Store, string, int64) error {
					t.Fatal("revoked note reached the write")
					return nil
				})
			}
			if !IsCode(err, CodeAccessDenied) {
				t.Fatalf("write after revoke: %v", err)
			}
		})
	}
}

// stagedStore seeds an allowed source in a closed store and returns its path.
func stagedStore(t *testing.T) (string, mousa.SourceID) {
	t.Helper()
	s := openLexicalStore(t)
	a, _ := seedAuditItem(t, s, "the-item", "harbor evidence")
	if _, _, err := s.SetSourceAccess(t.Context(), a, mousa.SourceAccessAllow, "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrants(t.Context(), []mousa.GrantEvent{
		{Principal: "audit-test", Direction: mousa.GrantRead, State: mousa.EventOn, Target: "all"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return s.path, a
}

// TestStageCrashHelper is a subprocess: it serves one admitted query through
// the stage and exits at the step named by MOUSA_STAGE_CRASH_AT ("point:n",
// the nth time the point is reached).
func TestStageCrashHelper(t *testing.T) {
	target := os.Getenv("MOUSA_STAGE_CRASH_AT")
	if target == "" {
		t.Skip("subprocess helper")
	}
	foldInBackground = false
	seen := map[string]int{}
	crashPoint = func(point string) {
		seen[point]++
		if fmt.Sprintf("%s:%d", point, seen[point]) == target {
			fmt.Println("crashed")
			os.Exit(0)
		}
	}
	ctx := context.Background()
	source, err := hex.DecodeString(os.Getenv("MOUSA_STAGE_CRASH_SOURCE"))
	if err != nil {
		os.Exit(2)
	}
	s, err := Open(ctx, os.Getenv("MOUSA_STAGE_CRASH_PATH"))
	if err != nil {
		os.Exit(3)
	}
	if err := s.EnableRequestStage(ctx); err != nil {
		os.Exit(4)
	}
	admission := stageTestAdmission()
	if err := s.AdmitRequest(ctx, admission); err != nil {
		os.Exit(5)
	}
	result, err := s.QueryAdmitted(ctx, auditRequest(mousa.SourceID(source)), admission)
	if err != nil {
		os.Exit(6)
	}
	fmt.Println("answered", hex.EncodeToString(result.Trail.ID[:]))
	if err := s.Close(); err != nil {
		os.Exit(7)
	}
	fmt.Println("closed")
	os.Exit(0)
}

// A process stopped at any step of staging or folding loses no released
// answer's trail and duplicates nothing: reopening folds what was staged,
// recovery closes an admission that was never answered, and the store
// verifies with the trail's leaf after its snapshot.
func TestStageCrashAtEveryStep(t *testing.T) {
	for _, tt := range []struct {
		at       string
		answered bool
	}{
		{"stage-before-commit:1", false}, // admission not durable
		{"stage-after-commit:1", false},  // admission durable, query not run
		{"stage-before-commit:2", false}, // trail not durable, answer not released
		{"stage-after-commit:2", true},   // trail durable, answer about to be released
		{"fold-mid-transaction:1", true}, // canonical fold transaction uncommitted
		{"fold-after-commit:1", true},    // folded, stage rows not yet deleted
		{"fold-after-delete:1", true},    // folded and deleted
		{"none", true},                   // clean close
	} {
		t.Run(tt.at, func(t *testing.T) {
			path, source := stagedStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestStageCrashHelper$")
			command.Env = append(os.Environ(), "MOUSA_STAGE_CRASH_AT="+tt.at,
				"MOUSA_STAGE_CRASH_PATH="+path, "MOUSA_STAGE_CRASH_SOURCE="+hex.EncodeToString(source[:]))
			output, err := command.Output()
			if err != nil {
				t.Fatalf("helper: %v\n%s", err, output)
			}
			crashed := strings.Contains(string(output), "crashed")
			if crashed == (tt.at == "none") {
				t.Fatalf("helper output %q for %s", output, tt.at)
			}
			if released := strings.Contains(string(output), "answered"); released && !tt.answered {
				t.Fatalf("answer released at %s", tt.at)
			}
			if _, err := os.Stat(path + ".stage"); err != nil {
				t.Fatalf("stage file: %v", err)
			}

			ctx := t.Context()
			s, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.RecoverRequests(ctx); err != nil {
				t.Fatal(err)
			}
			count := func(q string, args ...any) int {
				var n int
				if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			var staged int
			if err := s.stage.db.QueryRowContext(ctx, `SELECT count(*) FROM staged`).Scan(&staged); err != nil || staged != 0 {
				t.Fatalf("staged rows after reopen = %d, %v", staged, err)
			}
			trails := count(`SELECT count(*) FROM log WHERE kind = 'trail'`)
			if want := map[bool]int{false: 0, true: 1}[tt.answered]; trails != want {
				t.Fatalf("trail leaves = %d, want %d", trails, want)
			}
			admitted := tt.at != "stage-before-commit:1"
			if n := count(`SELECT count(*) FROM log WHERE kind = 'request_admission'`); n != map[bool]int{false: 0, true: 1}[admitted] {
				t.Fatalf("admission leaves = %d", n)
			}
			if admitted {
				outcome, _, err := readRequestOutcome(ctx, s.db, stageTestRequestID)
				if err != nil {
					t.Fatal(err)
				}
				want := mousa.RequestStateInterrupted
				if tt.answered {
					want = mousa.RequestStateCommitted
				}
				if outcome.State != want || (tt.answered && outcome.Evidence.TrailID == nil) {
					t.Fatalf("outcome = %+v, want %s", outcome, want)
				}
			}
			if tt.answered {
				var raw []byte
				if err := s.db.QueryRowContext(ctx, `SELECT record_id FROM log WHERE kind = 'trail'`).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				id := mousa.SourceTrailID(raw)
				snapshot, err := s.CheckpointSnapshot(ctx, &id, nil)
				if err != nil {
					t.Fatal(err)
				}
				// The receipt inputs: inclusion of the exact trail bytes and
				// a leaf that follows the trail's snapshot.
				proof, err := snapshot.Leaves.ProveInclusion(snapshot.TrailIndex)
				if err != nil {
					t.Fatal(err)
				}
				leaf := mousa.LogLeafHash(snapshot.TrailBytes)
				if !bytes.Equal(proof.LeafHash[:], leaf[:]) || !checkpoint.VerifyInclusion(proof.LeafHash, proof.LeafIndex,
					uint64(len(snapshot.Leaves)), proof.Path, snapshot.Leaves.Root()) {
					t.Fatal("trail inclusion does not verify")
				}
				trail, err := mousa.DecodeTrail(snapshot.TrailBytes)
				if err != nil || trail.AsOf > proof.LeafIndex {
					t.Fatalf("trail as_of %d after leaf %d: %v", trail.AsOf, proof.LeafIndex, err)
				}
			}
			if _, err := s.Verify(ctx); err != nil {
				t.Fatalf("verify: %v", err)
			}
		})
	}
}

// A stage file never folds into another store.
func TestStageBelongsToItsStore(t *testing.T) {
	path, _ := stagedStore(t)
	other := filepath.Join(t.TempDir(), "other.sqlite")
	fresh, err := Open(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.EnableRequestStage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path + ".stage")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other+".stage", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), other); !IsCode(err, CodeIntegrity) {
		t.Fatalf("open with a foreign stage = %v, want integrity", err)
	}
}

// A read-only store reports a staged trail as busy, not missing; a writable
// one folds it on demand. Lists and old stores without a stage are untouched.
func TestStagedTrailReads(t *testing.T) {
	ctx := t.Context()
	path, source := stagedStore(t)
	foldInBackground = false
	t.Cleanup(func() { foldInBackground = true })
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".stage"); !os.IsNotExist(err) {
		t.Fatalf("plain open created a stage file: %v", err)
	}
	if err := s.EnableRequestStage(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := s.Query(ctx, auditRequest(source))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.GetTrail(ctx, result.Trail.ID, nil); !IsCode(err, CodeBusy) {
		t.Fatalf("read-only staged trail = %v, want busy", err)
	}
	if _, err := s.GetTrail(ctx, result.Trail.ID, nil); err != nil {
		t.Fatalf("writable staged trail: %v", err)
	}
	if _, err := reader.GetTrail(ctx, result.Trail.ID, nil); err != nil {
		t.Fatalf("read-only folded trail: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// A stage file left without its schema (a crash while creating it) holds
// nothing: a read-only store ignores it and a writable one completes it.
func TestEmptyStageFileOpens(t *testing.T) {
	path, _ := stagedStore(t)
	if err := os.WriteFile(path+".stage", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatalf("read-only open with an empty stage: %v", err)
	}
	if reader.stage != nil {
		t.Fatal("read-only store attached an empty stage")
	}
	_ = reader.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("writable open with an empty stage: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// Staging after Close is refused, never a panic.
func TestStageAfterCloseIsBusy(t *testing.T) {
	path, source := stagedStore(t)
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableRequestStage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.closeStage(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Query(t.Context(), auditRequest(source)); !IsCode(err, CodeBusy) {
		t.Fatalf("query after stage close = %v, want busy", err)
	}
	_ = s.reads.Close()
	_ = s.db.Close()
}

// TestStagedReadAcrossFold: a read that misses the log, then misses the stage
// because a fold committed and deleted in between, finds the record in the log.
func TestStagedReadAcrossFold(t *testing.T) {
	ctx := t.Context()
	path, source := stagedStore(t)
	foldInBackground = false
	t.Cleanup(func() { foldInBackground = true })
	writer, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.EnableRequestStage(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := writer.Query(ctx, auditRequest(source))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	id := result.Trail.ID
	first := true
	trail, err := stagedRead(ctx, reader, queryTrailKind, id[:], func() (mousa.Trail, error) {
		got, err := reader.getTrail(ctx, id, nil)
		if first {
			first = false
			if !IsCode(err, CodeNotFound) {
				t.Fatalf("initial canonical read = %v, want staged-only", err)
			}
			if err := writer.foldPending(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return got, err
	})
	if err != nil || trail.ID != id {
		t.Fatalf("read spanning a completed fold = %v, %v; want %v", trail.ID, err, id)
	}
}

// TestFinishPastFoldBatch: finishing a request whose admission is staged past
// the first foldBatch rows succeeds.
func TestFinishPastFoldBatch(t *testing.T) {
	ctx := t.Context()
	path, _ := stagedStore(t)
	foldInBackground = false
	t.Cleanup(func() { foldInBackground = true })
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnableRequestStage(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range foldBatch {
		admission := stageTestAdmission()
		id := []byte(admission.RequestID)
		id[0], id[1] = 'A'+byte(i/26), 'A'+byte(i%26)
		admission.RequestID = string(id)
		if err := s.AdmitRequest(ctx, admission); err != nil {
			t.Fatal(err)
		}
	}
	terminal := stageTestAdmission()
	terminal.RequestID = "ZZZZZZZZZZZZZZZZZZZZZZZZZZ"
	if err := s.AdmitRequest(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRequest(ctx, terminal, mousa.RequestStateCanceled, mousa.RequestErrorCanceled); err != nil {
		t.Fatalf("finish durably admitted request past fold prefix: %v", err)
	}
}

// TestFinishWhileStageWriterHeld: with another stage writer blocking the
// post-fold delete, finishing a request staged past the first foldBatch rows
// succeeds, and the next fold deletes the folded rows once the writer lets go.
func TestFinishWhileStageWriterHeld(t *testing.T) {
	ctx := t.Context()
	path, _ := stagedStore(t)
	foldInBackground = false
	t.Cleanup(func() { foldInBackground = true })
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnableRequestStage(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range foldBatch {
		admission := stageTestAdmission()
		id := []byte(admission.RequestID)
		id[0], id[1] = 'A'+byte(i/26), 'A'+byte(i%26)
		admission.RequestID = string(id)
		if err := s.AdmitRequest(ctx, admission); err != nil {
			t.Fatal(err)
		}
	}
	terminal := stageTestAdmission()
	terminal.RequestID = "ZZZZZZZZZZZZZZZZZZZZZZZZZZ"
	if err := s.AdmitRequest(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	writer, err := s.stage.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRequest(ctx, terminal, mousa.RequestStateCanceled, mousa.RequestErrorCanceled); err != nil {
		t.Fatalf("finish with stage writer held: %v", err)
	}
	if _, err := writer.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := s.foldPending(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := s.stage.db.QueryRowContext(ctx, `SELECT count(*) FROM staged`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("stage retained %d already canonical rows after contention cleared and folder reran; want 0", remaining)
	}
}

// TestBackupHoldsStagedAnswers: Store.Backup, the supported online backup,
// contains an answer that was still staged when it started.
func TestBackupHoldsStagedAnswers(t *testing.T) {
	ctx := t.Context()
	path, source := stagedStore(t)
	foldInBackground = false
	t.Cleanup(func() { foldInBackground = true })
	writer, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.EnableRequestStage(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := writer.Query(ctx, auditRequest(source))
	if err != nil {
		t.Fatal(err)
	}
	id := result.Trail.ID
	if !writer.isStaged(ctx, queryTrailKind, id[:]) {
		t.Fatal("answered trail was not staged")
	}
	backup := filepath.Join(t.TempDir(), "store.backup")
	if err := writer.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenReadOnly(ctx, backup)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if _, err := restored.GetTrail(ctx, id, nil); err != nil {
		t.Fatalf("backup lacks the staged answer: %v", err)
	}
}
