package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateSchema13(t *testing.T) {
	const imported = `{"text":"A synthetic imported sanderling document.","time":1700000000123456,"author":"fixture-origin","origin_system":"markdown","origin_id":"sanderling.md"}` + "\n"
	fixture := filepath.Join(t.TempDir(), "store.sqlite")
	copyGzipFixture(t, "schema12_fixture.sqlite.gz", fixture)
	run := testRun{t: t, binary: cliBinary, store: fixture}
	db := openRawStore(t, fixture)
	var oldTail, servedTime int64
	var localNoteID, foreignNoteID string
	scan := func(query string, dest ...any) {
		t.Helper()
		if err := db.QueryRow(query).Scan(dest...); err != nil {
			t.Fatal(err)
		}
	}
	scan(`SELECT max(seq) FROM log`, &oldTail)
	scan(`SELECT json_extract(CAST(o.record_json AS TEXT),'$.finished_at_usec')
		FROM local_items d JOIN log l ON l.seq = d.activation_seq + 1
		JOIN request_outcomes o ON o.id = l.record_id
		WHERE d.item_id = 'docs/served' AND l.kind = 'request_outcome'`, &servedTime)
	scan(`SELECT lower(hex(n.id)) FROM notes n JOIN local_items d USING (source_id,item_id)
		WHERE d.path = 'shelf/citation'`, &localNoteID)
	scan(`SELECT lower(hex(c.note_id)) FROM note_citations c
		LEFT JOIN trails t ON t.id = c.trail_id WHERE t.id IS NULL`, &foreignNoteID)
	noteCount, noteDigest := tableDigest(t, fixture, "notes")
	changeCount, changeDigest := tableDigest(t, fixture, "item_changes")
	var globalIndexCount int
	scan(`SELECT count(*) FROM segment_lexical_fts`, &globalIndexCount)
	type shardDigest struct {
		table  string
		count  int
		digest string
	}
	scopeRows, err := db.Query(`SELECT id FROM lexical_scopes ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var scopeIDs []int64
	for scopeRows.Next() {
		var id int64
		if err := scopeRows.Scan(&id); err != nil || id <= 0 {
			t.Fatalf("scan lexical scope id = %d, %v", id, err)
		}
		scopeIDs = append(scopeIDs, id)
	}
	if err := scopeRows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := scopeRows.Close(); err != nil {
		t.Fatal(err)
	}
	shardsBefore := make([]shardDigest, 0, len(scopeIDs))
	shardRows := 0
	for _, id := range scopeIDs {
		table := fmt.Sprintf("lexical_scope_%d", id)
		count, digest := tableDigest(t, fixture, table, "rowid", "text")
		shardsBefore = append(shardsBefore, shardDigest{table: table, count: count, digest: digest})
		shardRows += count
	}
	if shardRows != globalIndexCount {
		t.Fatalf("fixture shard rows = %d, want global rows %d", shardRows, globalIndexCount)
	}
	db.Close()

	_, migrated := run.run(false, "migrate")
	if migrated["schema"] != float64(13) || migrated["unresolved_citations"] != float64(1) {
		t.Fatalf("migration = %v; want schema 13 and one unresolved foreign reference", migrated)
	}
	db = openRawStore(t, fixture)
	var copiedTime int64
	scan(`SELECT activated_at_usec FROM local_items WHERE item_id = 'docs/served'`, &copiedTime)
	if servedTime <= 0 || copiedTime != servedTime {
		t.Fatalf("legacy activation date = %d, want %d", copiedTime, servedTime)
	}
	var unknown sql.NullInt64
	scan(`SELECT activated_at_usec FROM local_items WHERE item_id = 'docs/unknown'`, &unknown)
	if unknown.Valid {
		t.Fatalf("unknown activation acquired a date: %d", unknown.Int64)
	}
	var citation string
	scan(fmt.Sprintf(`SELECT item_id FROM note_item_citations WHERE lower(hex(note_id)) = '%s'`, localNoteID), &citation)
	if citation != "docs/mobility" {
		t.Fatalf("citation = %q, want original item ID (not its moved path)", citation)
	}
	var foreignCitations int
	scan(fmt.Sprintf(`SELECT count(*) FROM note_item_citations WHERE lower(hex(note_id)) = '%s'`, foreignNoteID), &foreignCitations)
	if foreignCitations != 0 {
		t.Fatal("migration invented a citation for a foreign trail")
	}
	var hidden, globalObjects, discarded int
	scan(`SELECT count(*) FROM source_ingest_state WHERE collection_state = 'withdrawn'`, &hidden)
	scan(`SELECT count(*) FROM sqlite_schema WHERE name='segment_lexical_fts' OR name GLOB 'segment_lexical_fts_*'`, &globalObjects)
	scan(`SELECT count(*) FROM log WHERE kind IN ('trail','request_admission','request_outcome','access_event','grant','collection_member','source_history','ingest_receipt')`, &discarded)
	if hidden != 2 || globalObjects != 0 || discarded != 0 {
		t.Fatalf("schema13: withdrawn=%d (want 2), global lexical objects=%d, old log entries=%d", hidden, globalObjects, discarded)
	}
	db.Close()

	for _, want := range []struct {
		table, digest string
		count         int
	}{
		{"notes", noteDigest, noteCount},
		{"item_changes", changeDigest, changeCount},
	} {
		if count, digest := tableDigest(t, fixture, want.table); count != want.count || digest != want.digest {
			t.Errorf("migration changed %s count or bytes", want.table)
		}
	}
	for _, shard := range shardsBefore {
		if count, digest := tableDigest(t, fixture, shard.table, "rowid", "text"); count != shard.count || digest != shard.digest {
			t.Errorf("migration changed %s row IDs or text bytes", shard.table)
		}
	}
	run.run(false, "verify")
	_, repeat := run.run(false, "migrate")
	if repeat["schema"] != float64(13) || repeat["unresolved_citations"] != float64(0) {
		t.Fatalf("repeat migration = %v; want schema 13 and no new unresolved citations", repeat)
	}
	_, served := run.run(false, "query", "--full", "--source", "fixture-docs", "restored")
	if got := documentActivation(t, served); got != servedTime {
		t.Fatalf("query displayed date %d, want %d", got, servedTime)
	}
	_, allowed := run.run(false, "query", "--full", "--source", "fixture-docs", "puffin")
	if got := documentPassage(t, allowed)["path"]; got != "shelf/mobility" {
		t.Fatalf("moved document path = %v", got)
	}
	_, lifecycle := run.run(false, "status", "--source", "fixture-denied")
	if lifecycle["collection_state"] != "withdrawn" || lifecycle["active_items"] != float64(1) {
		t.Fatalf("previously denied source = %v; want hidden with its item preserved", lifecycle)
	}
	code, out, _ := run.runExit("query", "--source", "fixture-denied", "barred owl")
	if code == 0 && strings.Contains(out, "barred owl") {
		t.Fatal("query revealed formerly denied text")
	}

	run.runInput(imported, false, "sync", "--source", "fixture-docs")
	code, _, diag := run.runExitInput(strings.Replace(imported, "1700000000123456", "1700000000123457", 1),
		"sync", "--source", "fixture-docs")
	if code == 0 || !strings.Contains(diag, "source time") {
		t.Fatalf("same-text origin drift: exit %d, stderr %q", code, diag)
	}

	code, raw, diag := run.runExit("notes", "export", "--source", "fixture-notes")
	if code != 0 {
		t.Fatalf("export: exit %d, stderr %q", code, diag)
	}
	fresh := testRun{t: t, binary: cliBinary, store: filepath.Join(t.TempDir(), "store.sqlite")}
	fresh.runInput(raw, false, "notes", "import", "--source", "fixture-notes")
	code, portable, diag := fresh.runExit("notes", "export", "--source", "fixture-notes")
	if code != 0 || portable != raw || !strings.Contains(portable, localNoteID) || !strings.Contains(portable, foreignNoteID) {
		t.Fatalf("portable round-trip did not preserve legacy IDs and note bytes (exit %d): %s", code, diag)
	}
	fresh.run(false, "verify")

	run.runInput(record("fresh", "New fixture activation.")+"\n", false, "sync", "--source", "fixture-docs")
	db = openRawStore(t, fixture)
	var firstNew, converted int64
	scan(`SELECT l.seq FROM log l JOIN item_changes c ON c.id = l.record_id
		WHERE l.kind = 'item_change' AND json_extract(CAST(c.record_json AS TEXT), '$.item_id') = 'fresh'`, &firstNew)
	scan(`SELECT l.seq FROM log l JOIN sources s ON s.id = l.source_id
		WHERE l.kind = 'source_withdrawal' AND
		  json_extract(CAST(s.record_json AS TEXT), '$.external_source_id') = 'fixture-denied'`, &converted)
	if converted != oldTail+1 || firstNew != converted+1 {
		t.Fatalf("new log sequences are %d and %d, want %d and %d", converted, firstNew, oldTail+1, oldTail+2)
	}
}

func TestMigrateSchema13RejectsDisagreeingShard(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "store.sqlite")
	copyGzipFixture(t, "schema12_fixture.sqlite.gz", fixture)
	run := testRun{t: t, binary: cliBinary, store: fixture}
	rawExec(t, fixture, "UPDATE lexical_scope_1 SET text = 'different' WHERE rowid = (SELECT min(rowid) FROM lexical_scope_1)")
	stderr, _ := run.run(true, "migrate")
	if !strings.Contains(stderr, "integrity") {
		t.Fatalf("migration error = %q, want integrity", stderr)
	}
	db := openRawStore(t, fixture)
	defer db.Close()
	var version, globalObjects int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = 'segment_lexical_fts'`).Scan(&globalObjects); err != nil {
		t.Fatal(err)
	}
	if version != 12 || globalObjects != 1 {
		t.Fatalf("rollback state: user_version=%d global table objects=%d, want 12 and 1", version, globalObjects)
	}
}

func TestMigrateSchema13From11(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "schema11.sqlite")
	copyGzipFixture(t, "schema11_fixture.sqlite.gz", fixture)
	run := testRun{t: t, binary: cliBinary, store: fixture}
	_, result := run.run(false, "migrate")
	if result["schema"] != float64(13) {
		t.Fatalf("migration = %v, want 13", result)
	}
	run.run(false, "verify")
}

func TestMigrateSchema13RefusesSchema10BeforeWrite(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "schema10.sqlite")
	copyGzipFixture(t, "schema10_fixture.sqlite.gz", fixture)
	before, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	run := testRun{t: t, binary: cliBinary, store: fixture}
	code, _, diag := run.runExit("migrate")
	if code == 0 || !strings.Contains(diag, "schema 12") {
		t.Fatalf("old-store migration: exit %d, stderr %q", code, diag)
	}
	after, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("refused migration changed the store")
	}
}
