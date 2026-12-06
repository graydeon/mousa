package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

func TestVerifyRejectsCrossSourceCurrentWithdrawalProjection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mousa.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	first := testSourceNamed(t, "cross-source-first")
	if err := store.PutSource(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := testSourceNamed(t, "cross-source-second")
	if err := store.PutSource(ctx, second); err != nil {
		t.Fatal(err)
	}
	firstWithdrawalID, _ := mousa.NewWithdrawalID(first.ID, "cross-source-first")
	firstWithdrawal := mousa.SourceWithdrawal{Schema: mousa.SourceWithdrawalSchema, ID: firstWithdrawalID, SourceID: first.ID, ExternalWithdrawalID: "cross-source-first", AdapterID: "test.adapter", AdapterVersion: "1", OccurredAtUsec: 2}
	if err := store.WithdrawSource(ctx, firstWithdrawal); err != nil {
		t.Fatal(err)
	}
	secondWithdrawalID, _ := mousa.NewWithdrawalID(second.ID, "cross-source-second")
	secondWithdrawal := mousa.SourceWithdrawal{Schema: mousa.SourceWithdrawalSchema, ID: secondWithdrawalID, SourceID: second.ID, ExternalWithdrawalID: "cross-source-second", AdapterID: "test.adapter", AdapterVersion: "1", OccurredAtUsec: 2}
	if err := store.WithdrawSource(ctx, secondWithdrawal); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	rawExec(t, path, `UPDATE source_ingest_state SET current_withdrawal_id = (SELECT id FROM source_withdrawals WHERE source_id = x'`+second.ID.String()+`') WHERE source_id = x'`+first.ID.String()+`'`)
	if err := verifyPath(ctx, path); !IsCode(err, CodeIntegrity) {
		t.Fatalf("verify = %v, want integrity", err)
	}
}

func TestReadOnlyIngestMethodsRejectBeforeValidation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mousa.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	readOnly, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	if err := readOnly.ApplyItemIngest(ctx, mousa.Source{}, mousa.Observation{}, mousa.Artifact{}, nil); !IsCode(err, CodeReadOnly) {
		t.Fatalf("ApplyItemIngest = %v", err)
	}
	if err := readOnly.WithdrawSource(ctx, mousa.SourceWithdrawal{}); !IsCode(err, CodeReadOnly) {
		t.Fatalf("WithdrawSource = %v", err)
	}
}

func TestDocumentBatchWaitsForWriterWithoutReplaying(t *testing.T) {
	for _, cancelWait := range []bool{false, true} {
		name := "writer releases"
		if cancelWait {
			name = "caller cancels"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "busy.sqlite")
			store, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			locker, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Close()
			conn, err := locker.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := store.db.ExecContext(ctx, `PRAGMA busy_timeout = 25`); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
				t.Fatal(err)
			}
			var released chan error
			if cancelWait {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				defer conn.ExecContext(context.Background(), `ROLLBACK`)
			} else {
				released = make(chan error, 1)
				time.AfterFunc(300*time.Millisecond, func() {
					_, err := conn.ExecContext(context.Background(), `ROLLBACK`)
					released <- err
				})
			}
			source := testSourceNamed(t, "wait")
			calls := 0
			count, err := store.ApplyDocumentBatch(ctx, 1, func(scoped *Store, _ int) error {
				calls++
				return scoped.PutSource(ctx, source)
			})
			if cancelWait {
				if !errors.Is(err, context.DeadlineExceeded) || calls != 0 || count != 0 {
					t.Fatalf("canceled batch = (%d, %v) with %d calls", count, err, calls)
				}
				return
			}
			if releaseErr := <-released; releaseErr != nil {
				t.Fatal(releaseErr)
			}
			if err != nil || count != 1 || calls != 1 {
				t.Fatalf("batch = (%d, %v) with %d calls, want one committed call", count, err, calls)
			}
			if got, err := store.GetSource(ctx, source.ID); err != nil || got != source {
				t.Fatalf("source = (%#v, %v), want committed source", got, err)
			}
		})
	}
}
