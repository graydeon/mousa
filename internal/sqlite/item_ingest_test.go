package sqlite

import (
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
)

func TestApplyItemIngestWithoutReceipt(t *testing.T) {
	ctx := t.Context()
	store := openFreshLexicalStore(t)
	defer store.Close()
	source, observation, artifact, _, _, _ := testRecordGraph(t)
	for range 2 {
		if err := store.ApplyItemIngest(ctx, source, observation, artifact, nil); err != nil {
			t.Fatalf("ApplyItemIngest: %v", err)
		}
	}
	got, err := store.GetObservation(ctx, observation.ID)
	if err != nil || got != observation {
		t.Fatalf("GetObservation = %#v, %v; want %#v", got, err, observation)
	}
	if _, err := store.ItemOriginTime(ctx, observation.ID); !IsCode(err, CodeNotFound) {
		t.Fatalf("ItemOriginTime error = %v, want CodeNotFound", err)
	}
	lifecycle, err := store.SourceLifecycle(ctx, source.ID)
	if err != nil || lifecycle.CollectionState != mousa.CollectionActive || lifecycle.CurrentWithdrawalID != nil {
		t.Fatalf("SourceLifecycle = %#v, %v; want active", lifecycle, err)
	}
	var tables int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = 'ingest_receipts'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("ingest receipt tables = %d, %v; want none", tables, err)
	}
}

func TestApplyItemIngestKeepsOriginTime(t *testing.T) {
	ctx := t.Context()
	store := openFreshLexicalStore(t)
	defer store.Close()
	source, observation, artifact, _, _, _ := testRecordGraph(t)
	observation.Schema = mousa.ObservationSchemaV2
	observation.OriginSystem = "markdown"
	observation.OriginID = "note.md"
	observation.OriginAuthor = "test"
	origin := int64(123)
	for range 2 {
		if err := store.ApplyItemIngest(ctx, source, observation, artifact, &origin); err != nil {
			t.Fatalf("ApplyItemIngest: %v", err)
		}
	}
	if got, err := store.ItemOriginTime(ctx, observation.ID); err != nil || got != origin {
		t.Fatalf("ItemOriginTime = %d, %v; want %d", got, err, origin)
	}
	changed := int64(321)
	if err := store.ApplyItemIngest(ctx, source, observation, artifact, &changed); !IsCode(err, CodeConflict) {
		t.Fatalf("changed origin error = %v, want CodeConflict", err)
	}
	if got, err := store.ItemOriginTime(ctx, observation.ID); err != nil || got != origin {
		t.Fatalf("ItemOriginTime after conflict = %d, %v; want %d", got, err, origin)
	}
}
