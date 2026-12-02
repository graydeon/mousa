package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

// The resync tests cover one invariant: a second directory sync over a grown
// or shrunken folder must number only the revisions it really ingests, so the
// stored sequence stream stays contiguous no matter where unchanged items sort.

func writeResyncRepro(t *testing.T, root string) {
	t.Helper()
	writeFile(t, root, "a.md", "Aardvarks join the grown folder.")
	writeFile(t, root, "b.md", "Beetles join the grown folder.")
	writeFile(t, root, "z.md", "Zebrafish swim in the edited revision.")
}

func TestDirectoryResyncAfterGrowth(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "m.md", "Marmosets stay unchanged.")
	writeFile(t, root, "z.md", "Zebrafish swim in the first revision.")
	run.run(false, "sync", "--allow", root)

	writeResyncRepro(t, root)
	_, second := run.run(false, "sync", root)
	requireItemList(t, second, "added", "a.md", "b.md")
	requireItemList(t, second, "updated", "z.md")
	requireItemList(t, second, "unchanged", "m.md")
	requireItemList(t, second, "deleted")

	_, query := run.run(false, "query", "--full", root, "edited revision")
	if lenOf(query, "passages") != 1 {
		t.Fatalf("edited z.md text not retrievable: %v", query)
	}
	run.run(false, "verify")
}

func TestDirectoryResyncNewFileSortOrder(t *testing.T) {
	for _, test := range []struct {
		name      string
		firstNew  string
		secondNew string
	}{
		{"new files sort first", "a1.md", "a2.md"},
		{"new files sort middle", "p1.md", "p2.md"},
		{"new files sort last", "zz1.md", "zz2.md"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run, root := setup(t)
			writeFile(t, root, "d.md", "Dingoes stay unchanged.")
			writeFile(t, root, "m.md", "Marmosets stay unchanged.")
			writeFile(t, root, "s.md", "Salamanders stay unchanged.")
			writeFile(t, root, "t.md", "Toucans sit in the first revision.")
			run.run(false, "sync", "--allow", root)

			writeFile(t, root, test.firstNew, "Newcomer notes join the folder.")
			writeFile(t, root, test.secondNew, "Newcomer notes join the folder.")
			writeFile(t, root, "t.md", "Toucans sit in the edited revision.")
			_, second := run.run(false, "sync", root)
			requireItemList(t, second, "added", test.firstNew, test.secondNew)
			requireItemList(t, second, "updated", "t.md")
			requireItemList(t, second, "unchanged", "d.md", "m.md", "s.md")
			requireItemList(t, second, "deleted")

			_, query := run.run(false, "query", "--full", root, "edited revision")
			if lenOf(query, "passages") != 1 {
				t.Fatalf("edited t.md text not retrievable: %v", query)
			}
			run.run(false, "verify")
		})
	}
}

func TestDirectoryResyncRemovalsAndAdditions(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "beta.md", "Beetles leave the folder.")
	writeFile(t, root, "delta.md", "Dingoes stay unchanged.")
	writeFile(t, root, "epsilon.md", "Emus stay unchanged.")
	writeFile(t, root, "gamma.md", "Geckos sit in the first revision.")
	run.run(false, "sync", "--allow", root)

	if err := os.Remove(filepath.Join(root, "beta.md")); err != nil {
		t.Fatal(err)
	}
	// Three additions outweigh the one removal ahead of the edit.
	writeFile(t, root, "alpha.md", "Aardvarks join the folder.")
	writeFile(t, root, "amber.md", "Anteaters join the folder.")
	writeFile(t, root, "apex.md", "Axolotls join the folder.")
	writeFile(t, root, "gamma.md", "Geckos sit in the edited revision.")
	_, second := run.run(false, "sync", root)
	requireItemList(t, second, "added", "alpha.md", "amber.md", "apex.md")
	requireItemList(t, second, "updated", "gamma.md")
	requireItemList(t, second, "unchanged", "delta.md", "epsilon.md")
	requireItemList(t, second, "deleted", "beta.md")

	_, gone := run.run(false, "query", "--full", root, "Beetles")
	if lenOf(gone, "passages") != 0 {
		t.Fatalf("removed file still retrievable: %v", gone)
	}
	_, present := run.run(false, "query", "--full", root, "edited revision")
	if lenOf(present, "passages") != 1 {
		t.Fatalf("edited gamma.md text not retrievable: %v", present)
	}
	run.run(false, "verify")
}

func TestDirectoryResyncAcrossBatchBoundary(t *testing.T) {
	run, root := setup(t)
	for i := 0; i < 20; i++ {
		writeFile(t, root, fmt.Sprintf("f%02d.md", i), fmt.Sprintf("Filler file number %d stays unchanged.", i))
	}
	run.run(false, "sync", "--allow", root)

	// One addition and one edit sort below the batch boundary, one of each above.
	writeFile(t, root, "f05x.md", "Newcomer below the batch boundary.")
	writeFile(t, root, "f06x.md", "Newcomer below the batch boundary.")
	writeFile(t, root, "f07x.md", "Newcomer below the batch boundary.")
	writeFile(t, root, "f17x.md", "Newcomer above the batch boundary.")
	writeFile(t, root, "f02.md", "Edited below the batch boundary quuxbelow.")
	writeFile(t, root, "f18.md", "Edited above the batch boundary quuxabove.")
	_, second := run.run(false, "sync", root)
	requireItemList(t, second, "added", "f05x.md", "f06x.md", "f07x.md", "f17x.md")
	requireItemList(t, second, "updated", "f02.md", "f18.md")
	requireItemList(t, second, "deleted")
	if got := lenOf(second, "unchanged"); got != 18 {
		t.Fatalf("unchanged = %d, want 18: %v", got, second)
	}

	_, below := run.run(false, "query", "--full", root, "quuxbelow")
	if lenOf(below, "passages") != 1 {
		t.Fatalf("edit below the boundary not retrievable: %v", below)
	}
	_, above := run.run(false, "query", "--full", root, "quuxabove")
	if lenOf(above, "passages") != 1 {
		t.Fatalf("edit above the boundary not retrievable: %v", above)
	}
	run.run(false, "verify")
}

func TestDirectoryResyncTwiceUnchangedWritesNothing(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "a.md", "Aardvarks stay unchanged.")
	writeFile(t, root, "m.md", "Marmosets stay unchanged.")
	writeFile(t, root, "z.md", "Zebrafish stay unchanged.")
	run.run(false, "sync", "--allow", root)
	db := openRawStore(t, run.store)
	receiptsBefore := countRows(t, db, "ingest_receipts")
	observationsBefore := countRows(t, db, "observations")

	_, second := run.run(false, "sync", root)
	requireItemList(t, second, "unchanged", "a.md", "m.md", "z.md")
	for _, key := range []string{"added", "updated", "deleted"} {
		requireItemList(t, second, key)
	}
	if got := countRows(t, db, "ingest_receipts"); got != receiptsBefore {
		t.Fatalf("unchanged resync wrote receipts: before %d after %d", receiptsBefore, got)
	}
	if got := countRows(t, db, "observations"); got != observationsBefore {
		t.Fatalf("unchanged resync wrote observations: before %d after %d", observationsBefore, got)
	}
	run.run(false, "verify")
}

func TestDirectoryResyncThroughServer(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", "--allow", root)
	endpoint, token := startServedDirectoryTest(t, run)

	writeFile(t, root, "m.md", "Marmosets stay unchanged.")
	writeFile(t, root, "z.md", "Zebrafish swim in the first revision.")
	first := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, first, "added", "m.md", "z.md")

	writeResyncRepro(t, root)
	second := runServedDirectorySync(t, endpoint, token, root)
	requireItemList(t, second, "added", "a.md", "b.md")
	requireItemList(t, second, "updated", "z.md")
	requireItemList(t, second, "unchanged", "m.md")
	requireItemList(t, second, "deleted")

	_, query := run.run(false, "query", "--full", root, "edited revision")
	if lenOf(query, "passages") != 1 {
		t.Fatalf("edited z.md text not retrievable: %v", query)
	}
	run.run(false, "verify")
}

// directoryReceiptSequences returns each ingest receipt's sequence, nil when
// it carries none.
func directoryReceiptSequences(t *testing.T, store string) []*uint64 {
	t.Helper()
	rows, err := openRawStore(t, store).Query(`SELECT record_json FROM ingest_receipts`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sequences []*uint64
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			Sequence *uint64 `json:"sequence"`
		}
		if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
			t.Fatal(err)
		}
		sequences = append(sequences, receipt.Sequence)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return sequences
}

// File order in a folder is not delivery evidence, so a directory sync
// records no sequence.
func TestDirectoryResyncRecordsNoSequence(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "m.md", "Marmosets stay unchanged.")
	writeFile(t, root, "z.md", "Zebrafish swim in the first revision.")
	run.run(false, "sync", "--allow", root)
	writeResyncRepro(t, root)
	run.run(false, "sync", root)
	sequences := directoryReceiptSequences(t, run.store)
	if len(sequences) != 5 {
		t.Fatalf("receipts = %d, want 5", len(sequences))
	}
	for _, sequence := range sequences {
		if sequence != nil {
			t.Fatalf("directory receipt carries sequence %d", *sequence)
		}
	}
}

// seedNumberedReceipt accepts one item revision the way an older binary did,
// with the delivery sequence it gave the item's sorted position.
func seedNumberedReceipt(t *testing.T, store *sqlite.Store, source mousa.Source, id, content string, sequence uint64) {
	t.Helper()
	digest := mousa.SHA256(sha256.Sum256([]byte(content)))
	observationID, err := itemRevisionObservationID(source, id, digest)
	if err != nil {
		t.Fatal(err)
	}
	artifactID, err := mousa.NewArtifactID(observationID, segmentKeyPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyIngest(t.Context(), mousa.IngestBatch{
		AdapterID: adapterID, AdapterVersion: adapterVersion, Initiative: mousa.InitiativePush, Form: mousa.FormItem,
		CapturedAtUsec: 1_000_000, Sequence: &sequence, Source: source,
		Observation: mousa.Observation{Schema: mousa.ObservationSchema, ID: observationID, SourceID: source.ID, ExternalObservationID: fmt.Sprintf("%s%s@%x", itemPrefix, id, digest)},
		Artifacts: []mousa.Artifact{{
			Schema: mousa.ArtifactSchema, ID: artifactID, ObservationID: observationID, ArtifactKey: segmentKeyPrefix,
			MediaType: mousa.UTF8TextMediaType, ContentSHA256: digest, ByteLength: uint64(len(content)),
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

// A store an older binary numbered, including the repeated numbers a refused
// re-sync left behind, syncs and verifies: earlier receipts keep their
// numbers when their content returns, and new revisions carry none.
func TestDirectoryResyncKeepsOldNumberedReceipts(t *testing.T) {
	run, root := setup(t)
	run.run(false, "sync", "--allow", root)
	source, _, err := directorySource(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(t.Context(), run.store)
	if err != nil {
		t.Fatal(err)
	}
	// First old run over {m, z}, then the prefix {a, b} of a refused one.
	seedNumberedReceipt(t, store, source, "m.md", "harbor map", 1)
	seedNumberedReceipt(t, store, source, "z.md", "harbor zone", 2)
	seedNumberedReceipt(t, store, source, "a.md", "harbor anchor", 1)
	seedNumberedReceipt(t, store, source, "b.md", "harbor buoy", 2)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	writeFile(t, root, "a.md", "harbor anchor")
	writeFile(t, root, "b.md", "harbor buoy")
	writeFile(t, root, "m.md", "harbor map")
	writeFile(t, root, "z.md", "harbor zone revised")
	_, report := run.run(false, "sync", root)
	requireItemList(t, report, "added", "a.md", "b.md", "m.md", "z.md")
	writeFile(t, root, "z.md", "harbor zone")
	_, report = run.run(false, "sync", root)
	requireItemList(t, report, "updated", "z.md")
	requireItemList(t, report, "unchanged", "a.md", "b.md", "m.md")

	numbered := 0
	for _, sequence := range directoryReceiptSequences(t, run.store) {
		if sequence != nil {
			numbered++
		}
	}
	if numbered != 4 {
		t.Fatalf("numbered receipts = %d, want the 4 seeded ones", numbered)
	}
	_, found := run.run(false, "query", "--full", root, "zone")
	if item := firstItem(t, found); item != "z.md" {
		t.Fatalf("restored z.md not found, got %q", item)
	}
	run.run(false, "verify")
}
