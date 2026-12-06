package main

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// historyArg runs the opt-in revision-history flag against one source.
func historyResult(t *testing.T, run testRun, source, setting string) map[string]any {
	t.Helper()
	_, result := run.run(false, "access", "--source", source, "--history", setting)
	return result
}

func TestSourceRevisionHistorySetting(t *testing.T) {
	run, _ := setup(t)
	long := strings.Repeat("Otters cache their shells in the riverbank silt. ", 120)
	jsonlSync(t, run, "histdocs", record("small", "Otters dive for shellfish at dawn.")+"\n"+
		record("gone", "Retired otter habitat notes.")+"\n"+
		record("big", long)+"\n")

	first := historyResult(t, run, "histdocs", "on")
	if first["history"] != "on" || first["changed"] != true || first["history_event_id"] == "" || first["source"] != "histdocs" {
		t.Fatalf("history on result = %v", first)
	}
	again := historyResult(t, run, "histdocs", "on")
	if again["changed"] != false || again["history_event_id"] != first["history_event_id"] {
		t.Fatalf("repeat history on was not idempotent: %v", again)
	}
	off := historyResult(t, run, "histdocs", "off")
	if off["history"] != "off" || off["changed"] != true {
		t.Fatalf("history off result = %v", off)
	}
	if back := historyResult(t, run, "histdocs", "on"); back["changed"] != true {
		t.Fatalf("history back on result = %v", back)
	}
	for _, args := range [][]string{
		{"--source", "histdocs", "--history", "maybe"},
		{"--source", "histdocs", "--history="},
		{"--history", "on"},
		{"--source", "histdocs", "--history", "on", "extra"},
		{"--source", "histdocs", "--history", "on", "allow"},
		{"--source", "histdocs", "--create", "--history", "on"},
	} {
		if code, _, _ := run.runExit(append([]string{"access"}, args...)...); code == 0 {
			t.Fatalf("access %v unexpectedly succeeded", args)
		}
	}
	if stderr, _ := run.run(true, "access", "--source", "missing", "--history", "on"); !strings.Contains(stderr, "not_found") {
		t.Fatalf("history on a missing source stderr = %q", stderr)
	}

	before := querySource(t, run, "histdocs", "shellfish")
	historyResult(t, run, "histdocs", "off")
	historyResult(t, run, "histdocs", "on")
	after := querySource(t, run, "histdocs", "shellfish")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("history toggling changed released evidence: %v vs %v", before, after)
	}
}

// schema8Fixture unpacks the frozen schema-8 store for migration tests.
func schema8Fixture(t *testing.T) string {
	t.Helper()
	compressed, err := os.Open(filepath.Join("testdata", "schema8_fixture.sqlite.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	reader, err := gzip.NewReader(compressed)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "schema8.sqlite")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMigrateSchema8(t *testing.T) {
	fixture := schema8Fixture(t)
	run := testRun{t: t, binary: cliBinary, store: fixture}

	tables := []string{"log", "local_items", "path_moves", "note_supersessions", "notes",
		"note_citations", "trails", "request_admissions", "request_outcomes", "segments"}
	legacyColumns := map[string][]string{"log": {"seq", "kind", "record_id", "source_id", "leaf_hash"}, "local_items": {"source_id", "item_id", "representation_id", "active", "path"}}
	before := make(map[string]struct {
		count  int
		digest string
	})
	for _, table := range tables {
		count, digest := tableDigest(t, fixture, table, legacyColumns[table]...)
		before[table] = struct {
			count  int
			digest string
		}{count, digest}
	}

	stderr, _ := run.run(true, "verify")
	if !strings.Contains(stderr, "incompatible_schema") || !strings.Contains(stderr, "mousa migrate") {
		t.Fatalf("verify on schema 8 stderr = %q", stderr)
	}
	_, migrated := run.run(false, "migrate", "--offline")
	if migrated["schema"] != float64(12) {
		t.Fatalf("migrate = %v, want schema 12", migrated)
	}
	run.run(false, "verify")

	for _, table := range tables {
		count, digest := tableDigest(t, fixture, table, legacyColumns[table]...)
		want := before[table]
		if count != want.count || digest != want.digest {
			t.Fatalf("%s changed across migration: %d rows %s -> %d rows %s", table, want.count, want.digest, count, digest)
		}
	}

	// Exported notes are byte-identical to the schema-8 binary's own export.
	baseline, err := os.ReadFile(filepath.Join("testdata", "schema8_notes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	code, out, _ := run.runExit("notes", "export", "--source", "fixture-notes")
	if code != 0 {
		t.Fatalf("notes export failed: %s", out)
	}
	if out != string(baseline) {
		t.Fatalf("notes export changed across migration:\n%s\nwant\n%s", out, baseline)
	}

	// With history still unset, a retirement after migration keeps nothing.
	jsonlSync(t, run, "fixture-docs", record("docs/one", "Migrated fixture document one, now about otters again.")+"\n")
	run.run(false, "verify")
	db := openRawStore(t, fixture)
	var archived int
	if err := db.QueryRow(`SELECT count(*) FROM segment_history`).Scan(&archived); err != nil {
		t.Fatalf("count segment_history: %v", err)
	}
	if archived != 0 {
		t.Fatalf("default-off migration archived %d segment texts", archived)
	}
	var events int
	if err := db.QueryRow(`SELECT count(*) FROM source_history_events`).Scan(&events); err != nil {
		t.Fatalf("count source_history_events: %v", err)
	}
	if events != 0 {
		t.Fatalf("migration wrote %d source history events", events)
	}
	// The fixture contains legacy trail/request rows; successful verify above
	// pins that schema-12 verification skips those historical leaf kinds.
	var legacyTrailRows int
	if err := db.QueryRow(`SELECT count(*) FROM log WHERE kind IN ('trail', 'request_admission', 'request_outcome')`).Scan(&legacyTrailRows); err != nil {
		t.Fatal(err)
	}
	if legacyTrailRows == 0 {
		t.Fatal("schema-8 fixture no longer pins legacy trail/request verification")
	}
}
