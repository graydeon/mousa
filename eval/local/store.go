package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/graydeon/mousa/internal/mine"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// seed writes the notes, in order, into a new store as `mousa init` lays them
// out: source "memory" in collection "recall". It returns each note's item ID.
func seed(ctx context.Context, dir string, notes []memoryNote) (*sqlite.Store, string, map[string]string, error) {
	path := filepath.Join(dir, "replay.sqlite")
	store, err := sqlite.Open(ctx, path)
	if err != nil {
		return nil, "", nil, err
	}
	store = store.WithActivity(sqlite.Activity{Agent: "replay", Why: "replay"})
	items, err := write(ctx, store, notes)
	if err != nil {
		store.Close()
		return nil, "", nil, err
	}
	return store, path, items, nil
}

func write(ctx context.Context, store *sqlite.Store, notes []memoryNote) (map[string]string, error) {
	sourceID, err := mousa.NewSourceID("mousa-jsonl", "memory")
	if err != nil {
		return nil, err
	}
	source := mousa.Source{Schema: mousa.SourceSchema, ID: sourceID, Namespace: "mousa-jsonl", ExternalSourceID: "memory"}
	if err := store.PutSource(ctx, source); err != nil {
		return nil, err
	}
	if err := store.CreateCollection(ctx, "recall"); err != nil {
		return nil, err
	}
	if err := store.SetCollectionSource(ctx, "recall", sourceID, true); err != nil {
		return nil, err
	}
	items := map[string]string{}
	for _, note := range notes {
		text := []byte(note.text)
		var path *string
		if note.path != "" {
			path = &note.path
		}
		written, err := store.Remember(ctx, sourceID, "replay", text, nil, nil, func(scoped *sqlite.Store, itemID string, _ int64) error {
			return ingest(ctx, scoped, source, itemID, text, path)
		})
		if err != nil {
			return nil, err
		}
		items[note.name] = written.ItemID
	}
	return items, nil
}

// ingest indexes a new note's item. It is the first-revision path of applyItem
// in cmd/mousa, which is not importable.
func ingest(ctx context.Context, store *sqlite.Store, source mousa.Source, itemID string, text []byte, path *string) error {
	digest := mousa.SHA256(sha256.Sum256(text))
	external := fmt.Sprintf("item/%s@%x", itemID, digest)
	observationID, err := mousa.NewObservationID(source.ID, external)
	if err != nil {
		return err
	}
	artifactID, err := mousa.NewArtifactID(observationID, "body")
	if err != nil {
		return err
	}
	artifact := mousa.Artifact{Schema: mousa.ArtifactSchema, ID: artifactID, ObservationID: observationID, ArtifactKey: "body",
		MediaType: mousa.UTF8TextMediaType, ContentSHA256: digest, ByteLength: uint64(len(text))}
	representation, normalized, err := mousa.NormalizeUTF8TextWithPolicy(artifact, text, mousa.TextSegmentNoteV1)
	if err != nil {
		return err
	}
	segments, err := mousa.SegmentUTF8Text(representation, normalized)
	if err != nil {
		return err
	}
	observation := mousa.Observation{Schema: mousa.ObservationSchema, ID: observationID, SourceID: source.ID, ExternalObservationID: external}
	if err := store.ApplyItemIngest(ctx, source, observation, artifact, nil); err != nil {
		return err
	}
	if err := store.PutRepresentation(ctx, representation); err != nil {
		return err
	}
	for _, segment := range segments {
		if err := store.PutSegment(ctx, segment); err != nil {
			return err
		}
	}
	_, err = store.ActivateLocalItem(ctx, source.ID, itemID, representation.ID, normalized, path, "")
	return err
}

// mined turns the transcripts into notes as `mousa init` does.
func mined(paths []string) ([]memoryNote, error) {
	var notes []memoryNote
	for _, p := range mine.Patterns(paths) {
		notes = append(notes, memoryNote{name: p.Path(), path: p.Path(), text: p.Note()})
	}
	if len(paths) == 0 {
		return nil, errors.New("no older transcripts to seed the store from; lower --max-sessions")
	}
	return notes, nil
}
