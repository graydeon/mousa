package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The resync tests cover one invariant: a second directory sync over a grown
// or shrunken folder ingests only the revisions that really changed, no matter
// where unchanged items sort.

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
	run.run(false, "sync", root)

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
			run.run(false, "sync", root)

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
	run.run(false, "sync", root)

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
	run.run(false, "sync", root)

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
	run.run(false, "sync", root)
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
	run.run(false, "sync", root)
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

func TestDirectoryResyncDoesNotWriteReceipts(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "m.md", "Marmosets stay unchanged.")
	writeFile(t, root, "z.md", "Zebrafish swim in the first revision.")
	run.run(false, "sync", root)
	writeResyncRepro(t, root)
	run.run(false, "sync", root)
	var tables int
	if err := openRawStore(t, run.store).QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN ('ingest_receipts', 'ingest_gaps')`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("ingest history tables = %d, err = %v; want none", tables, err)
	}
	run.run(false, "verify")
}
