package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestJSONLBatchRollsBackFailedItem(t *testing.T) {
	run, _ := setup(t)
	run.runInput(`{"id":"seed","text":"original harbor plan"}`+"\n", false,
		"sync", "--source", "probe")
	rawExec(t, run.store, `
		CREATE TRIGGER fail_second_batch_item BEFORE INSERT ON segment_lexical_rows
		WHEN (SELECT count(*) FROM segment_lexical_rows) = 2
		BEGIN SELECT RAISE(ABORT, 'injected batch failure'); END`)
	run.runInput(record("first", "harbor weather")+"\n"+record("second", "harbor tides")+"\n", true,
		"sync", "--source", "probe")
	_, status := run.run(false, "status", "--source", "probe")
	if status["active_items"] != float64(2) || status["observations"] != float64(2) {
		t.Fatalf("wanted the committed prefix and no partial failed item: %v", status)
	}
}

// The JSONL stream tests run the built CLI against a fresh store and exercise
// the stream input form through the supported interface: identity by record
// id, digest-driven replay, revision replacement, explicit deletion, malformed
// records, partial failure, and status reporting.

func record(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"text":%q}`, id, text)
}

func jsonlSync(t *testing.T, run testRun, sourceID, stream string) map[string]any {
	t.Helper()
	_, report := run.runInput(stream, false, "sync", "--source", sourceID)
	return report
}

func querySource(t *testing.T, run testRun, sourceID, query string) map[string]any {
	t.Helper()
	_, report := run.runInput("", false, "query", "--full", "--source", sourceID, query)
	return report
}

func hits(report map[string]any) []any {
	if passages, ok := report["passages"].([]any); ok {
		return passages
	}
	return nil
}

func firstItem(t *testing.T, report map[string]any) string {
	t.Helper()
	evidence := hits(report)
	if len(evidence) == 0 {
		t.Fatalf("query returned no evidence: %v", report)
	}
	item, _ := evidence[0].(map[string]any)["item"].(string)
	return item
}

func TestJSONLStreamImportsRecordsAndRetrievesProvenance(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/notes"
	stream := strings.Join([]string{
		record("doc-1", "Walruses gather on the northern shore."),
		record("doc-2", "Quokkas prefer dense brush at dusk."),
		record("doc-3", ""),
	}, "\n") + "\n"
	report := jsonlSync(t, run, source, stream)
	if got := report["input"].(string); got != "jsonl" {
		t.Fatalf("sync input = %q, want jsonl", got)
	}
	if got := lenOf(report, "added"); got != 3 {
		t.Fatalf("import should report 3 added, got %d: %v", got, report)
	}
	if got := report["total_items"].(float64); got != 3 {
		t.Fatalf("total_items = %v, want 3", got)
	}
	found := querySource(t, run, source, "walruses")
	if item := firstItem(t, found); item != "doc-1" {
		t.Fatalf("provenance item = %q, want doc-1", item)
	}
}

func TestJSONLStreamResyncOfSameRecordsIsNoOp(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/replay"
	stream := strings.Join([]string{
		record("a", "Replay safety depends on content digests."),
		record("b", "The second record mentions pangolins."),
	}, "\n") + "\n"
	jsonlSync(t, run, source, stream)
	replay := jsonlSync(t, run, source, stream)
	if got := lenOf(replay, "unchanged"); got != 2 {
		t.Fatalf("replay unchanged = %d, want 2: %v", got, replay)
	}
	if lenOf(replay, "added") != 0 || lenOf(replay, "updated") != 0 || lenOf(replay, "deleted") != 0 {
		t.Fatalf("replay reported changes: %v", replay)
	}
}

func TestJSONLStreamChangedTextReplacesRetrievableContent(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/updates"
	jsonlSync(t, run, source, record("a", "The first revision mentions walruses."))
	jsonlSync(t, run, source, record("a", "The second revision mentions ferrets."))
	stale := querySource(t, run, source, "walruses")
	if len(hits(stale)) != 0 {
		t.Fatalf("old revision still retrievable: %v", stale)
	}
	fresh := querySource(t, run, source, "ferrets")
	if item := firstItem(t, fresh); item != "a" {
		t.Fatalf("provenance item = %q, want a", item)
	}
}

func TestJSONLStreamTombstoneRemovesContentAndReaddRestoresIt(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/lifecycle"
	content := record("doc-9", "Zebra herds cross the flooded plain each spring.")
	jsonlSync(t, run, source, content)
	jsonlSync(t, run, source, `{"id":"doc-9","deleted":true}`)
	if len(hits(querySource(t, run, source, "zebra"))) != 0 {
		t.Fatalf("tombstoned content still retrievable")
	}
	// Re-adding the same record restores retrievability instead of silently
	// leaving a stored-but-unindexed revision behind.
	restored := jsonlSync(t, run, source, content)
	if got := lenOf(restored, "restored"); got != 1 {
		t.Fatalf("re-add should report restored, got %d: %v", got, restored)
	}
	if item := firstItem(t, querySource(t, run, source, "zebra")); item != "doc-9" {
		t.Fatalf("restored content not retrievable under doc-9")
	}
}

func TestJSONLStreamTombstoneForUnknownItemIsReportedAbsent(t *testing.T) {
	run, _ := setup(t)
	_, report := run.runInput(`{"id":"ghost","deleted":true}`+"\n", false, "sync", "--source", "pipeline/absent")
	if got := lenOf(report, "absent"); got != 1 {
		t.Fatalf("unknown tombstone should be reported absent, got %d: %v", got, report)
	}
	if report["total_items"].(float64) != 1 {
		t.Fatalf("tombstone should count as one item: %v", report)
	}
}

func TestJSONLStreamRejectsInvalidRecords(t *testing.T) {
	cases := []struct {
		name    string
		stream  string
		wantErr []string
	}{
		{
			name:    "not json",
			stream:  "hello\n",
			wantErr: []string{"line 1"},
		},
		{
			name:    "unknown field",
			stream:  `{"id":"a","text":"x","extra":1}` + "\n",
			wantErr: []string{"line 1", "extra"},
		},
		{
			name:    "missing id",
			stream:  `{"text":"x"}` + "\n",
			wantErr: []string{"line 1", "id"},
		},
		{
			name:    "empty id",
			stream:  `{"id":"","text":"x"}` + "\n",
			wantErr: []string{"line 1", "id"},
		},
		{
			name:    "duplicate field",
			stream:  `{"id":"first","id":"second","text":"x"}`,
			wantErr: []string{"line 1"},
		},
		{
			name:    "unpaired Unicode surrogate",
			stream:  `{"id":"\ud800","text":"x"}`,
			wantErr: []string{"line 1"},
		},
		{
			name:    "null deletion",
			stream:  `{"id":"a","deleted":null}`,
			wantErr: []string{"line 1"},
		},
		{
			name:    "null text",
			stream:  `{"id":"a","text":null}`,
			wantErr: []string{"line 1"},
		},
		{
			name:    "text without deleted flag",
			stream:  `{"id":"a"}` + "\n",
			wantErr: []string{"line 1", "text"},
		},
		{
			name:    "deleted record carrying text",
			stream:  `{"id":"a","text":"x","deleted":true}` + "\n",
			wantErr: []string{"line 1", "text"},
		},
		{
			name:    "invalid utf-8",
			stream:  "{\"id\":\"a\",\"text\":\"\xff\xfe\"}\n",
			wantErr: []string{"line 1", "UTF-8"},
		},
		{
			name:    "trailing data on one line",
			stream:  `{"id":"a","text":"x"} {"id":"b","text":"y"}` + "\n",
			wantErr: []string{"line 1", "trailing"},
		},
		{
			name:    "duplicate item id",
			stream:  record("a", "first") + "\n" + record("a", "second") + "\n",
			wantErr: []string{"line 2", "already named on line 1"},
		},
		{
			name:    "error names the offending line",
			stream:  record("a", "fine") + "\n" + "\n" + "{oops}\n",
			wantErr: []string{"line 3"},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			run, _ := setup(t)
			out, _ := run.runInput(test.stream, true, "sync", "--source", "pipeline/invalid")
			for _, fragment := range test.wantErr {
				if !strings.Contains(out, fragment) {
					t.Fatalf("stderr %q does not contain %q", out, fragment)
				}
			}
		})
	}
}

func TestJSONLStreamPartialFailureKeepsCommittedPrefixAndReplayCompletes(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/partial"
	broken := strings.Join([]string{
		record("doc-1", "Walruses arrive first."),
		record("doc-2", "Quokkas follow the walruses."),
		"{not a record}",
	}, "\n") + "\n"
	out, _ := run.runInput(broken, true, "sync", "--source", source)
	if !strings.Contains(out, "line 3") || !strings.Contains(out, "committed prefix: 2 row(s)") {
		t.Fatalf("failure should name line 3 and the committed prefix, got %q", out)
	}
	// The prefix stays committed and retrievable.
	if item := firstItem(t, querySource(t, run, source, "walruses")); item != "doc-1" {
		t.Fatalf("committed prefix lost: %v", out)
	}
	out, _ = run.runInput(broken, true, "sync", "--source", source)
	if !strings.Contains(out, "line 3") {
		t.Fatalf("replay should fail on line 3 again, got %q", out)
	}
	// A repaired stream completes the remainder.
	fixed := strings.Replace(broken, "{not a record}", record("doc-3", "Ferrets arrive last."), 1)
	final := jsonlSync(t, run, source, fixed)
	if got := lenOf(final, "added"); got != 1 {
		t.Fatalf("repaired stream should add only doc-3, got %d: %v", got, final)
	}
	if got := lenOf(final, "unchanged"); got != 2 {
		t.Fatalf("repaired stream should leave the prefix unchanged, got %d: %v", got, final)
	}
	if item := firstItem(t, querySource(t, run, source, "ferrets")); item != "doc-3" {
		t.Fatalf("repaired record not retrievable")
	}
}

func TestJSONLStreamStatusReportsSourceState(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/status"
	jsonlSync(t, run, "pipeline/other", record("a", "one")+"\n") // status needs a store
	_, status := run.runInput("", false, "status", "--source", source)
	if status["collection_state"] != "absent" {
		t.Fatalf("unknown source status = %v, want absent", status)
	}
	jsonlSync(t, run, source, strings.Join([]string{
		record("a", "one"),
		record("b", "two"),
	}, "\n")+"\n")
	_, status = run.runInput("", false, "status", "--source", source)
	if status["collection_state"] != "active" {
		t.Fatalf("status collection_state = %v, want active", status)
	}
	if got := status["observations"].(float64); got != 2 {
		t.Fatalf("observations = %v, want 2", got)
	}
}

func TestJSONLSourceCannotCollideWithDirectoryPath(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc", "Directory walruses.")
	run.run(false, "sync", "--all-text", root)
	jsonlSync(t, run, root, record("doc@draft", "Stream ferrets."))
	_, directory := run.run(false, "query", "--full", root, "walruses ferrets")
	if firstItem(t, directory) != "doc" || len(hits(directory)) != 1 {
		t.Fatalf("directory source mixed with stream source: %v", directory)
	}
	stream := querySource(t, run, root, "walruses ferrets")
	if firstItem(t, stream) != "doc@draft" || len(hits(stream)) != 1 {
		t.Fatalf("stream source mixed with directory source: %v", stream)
	}
}

func TestJSONLStreamUnicodeIdentitySurvivesReplay(t *testing.T) {
	run, _ := setup(t)
	const input = `{"id":"\ud83d\udc0b@draft","text":"Walrus observations."}`
	jsonlSync(t, run, "unicode", input)
	replayed := jsonlSync(t, run, "unicode", input)
	if lenOf(replayed, "unchanged") != 1 || firstItem(t, querySource(t, run, "unicode", "walrus")) != "\U0001f40b@draft" {
		t.Fatalf("Unicode identity did not round-trip: %v", replayed)
	}
}

func TestJSONLRecordLimitRetainsOnlyAcceptedPrefix(t *testing.T) {
	run, _ := setup(t)
	var input strings.Builder
	for i := range maxItemRecords - 1 {
		fmt.Fprintf(&input, "{\"id\":\"absent-%d\",\"deleted\":true}\n", i)
	}
	input.WriteString(record("accepted", "Walrus observations.") + "\n")
	input.WriteString(record("late", "Walrus sightings after the limit.") + "\n")
	run.runInput(input.String(), true, "sync", "--source", "bounded")
	found := querySource(t, run, "bounded", "walrus")
	if len(hits(found)) != 1 || firstItem(t, found) != "accepted" {
		t.Fatalf("record cap did not preserve exactly the accepted prefix: %v", found)
	}
}

func TestJSONLLineLimitRetainsCommittedPrefix(t *testing.T) {
	run, _ := setup(t)
	input := record("accepted", "Walrus observations.") + "\n" +
		record("oversized", strings.Repeat("x", maxItemRecordBytes)) + "\n"
	run.runInput(input, true, "sync", "--source", "line-limit")
	found := querySource(t, run, "line-limit", "walrus")
	if len(hits(found)) != 1 || firstItem(t, found) != "accepted" {
		t.Fatalf("oversized record discarded accepted evidence: %v", found)
	}
}

// When an item in a directory batch fails, the prefix before it is applied
// again inside the same transaction and stays committed.
func TestDirectoryBatchReplayKeepsPrefix(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "seed.md", "original harbor plan")
	run.run(false, "sync", root)
	rawExec(t, run.store, `
		CREATE TRIGGER fail_second_batch_item BEFORE INSERT ON segment_lexical_rows
		WHEN (SELECT count(*) FROM segment_lexical_rows) = 2
		BEGIN SELECT RAISE(ABORT, 'injected batch failure'); END`)
	writeFile(t, root, "a.md", "harbor weather")
	writeFile(t, root, "b.md", "harbor tides")
	run.run(true, "sync", root)
	_, status := run.run(false, "status", root)
	if status["active_items"] != float64(2) {
		t.Fatalf("wanted seed plus the committed prefix: %v", status)
	}
}

func TestJSONLB1DocumentImportRevisesInPlace(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/imported-memory"
	first := `{"text":"Walruses remember the first harbor.","path":"memory/harbor","time":1000000000000,"author":"example-adapter","origin_system":"markdown","origin_id":"notes/harbor.md"}` + "\n"
	report := jsonlSync(t, run, source, first)
	if lenOf(report, "added") != 1 {
		t.Fatalf("B1 document import did not add one item: %v", report)
	}
	found := querySource(t, run, source, "walruses")
	if item := firstItem(t, found); item != "markdown/notes/harbor.md" {
		t.Fatalf("B1 provenance item = %q", item)
	}
	replay := jsonlSync(t, run, source, first)
	if lenOf(replay, "unchanged") != 1 || lenOf(replay, "updated") != 0 {
		t.Fatalf("B1 replay was not unchanged: %v", replay)
	}
	changed := `{"text":"Ferrets remember the second harbor.","path":"memory/harbor","time":1000000000001,"author":"example-adapter","origin_system":"markdown","origin_id":"notes/harbor.md"}` + "\n"
	update := jsonlSync(t, run, source, changed)
	if lenOf(update, "updated") != 1 {
		t.Fatalf("changed B1 text did not revise in place: %v", update)
	}
	if len(hits(querySource(t, run, source, "walruses"))) != 0 {
		t.Fatalf("old imported revision still retrievable")
	}
	if item := firstItem(t, querySource(t, run, source, "ferrets")); item != "markdown/notes/harbor.md" {
		t.Fatalf("changed revision lost stable provenance identity")
	}

	db := openRawStore(t, run.store)
	rows, err := db.Query(`SELECT record_json FROM observations`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	schemas := map[string]bool{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var observation map[string]any
		if err := json.Unmarshal([]byte(raw), &observation); err != nil {
			t.Fatal(err)
		}
		schemas[observation["schema"].(string)] = true
		if observation["schema"] == "mousa.observation.v2" && (observation["origin_system"] != "markdown" || observation["origin_id"] != "notes/harbor.md" || observation["origin_author"] != "example-adapter") {
			t.Fatalf("observation lost origin lineage: %v", observation)
		}
	}
	if !schemas["mousa.observation.v2"] {
		t.Fatalf("imported revisions did not use observation.v2: %v", schemas)
	}
	originRows, err := db.Query(`SELECT origin_time_usec FROM observations WHERE origin_time_usec IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer originRows.Close()
	sourceTimes := map[int64]bool{}
	for originRows.Next() {
		var origin int64
		if err := originRows.Scan(&origin); err != nil {
			t.Fatal(err)
		}
		sourceTimes[origin] = true
	}
	if !sourceTimes[1000000000000] || !sourceTimes[1000000000001] {
		t.Fatalf("observations lost source-reported times: %v", sourceTimes)
	}
	run.run(false, "verify")
}

func TestJSONLB1SameTextWithChangedProvenanceConflicts(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/import-conflict"
	base := `{"text":"Harbor memory text.","time":1000000000000,"author":"example-adapter","origin_system":"markdown","origin_id":"note.md"}` + "\n"
	jsonlSync(t, run, source, base)
	for _, test := range []struct{ name, replacement, want string }{
		{"time", "1000000000000", "1000000000001"},
		{"author", "example-adapter", "other-adapter"},
	} {
		changed := strings.Replace(base, test.replacement, test.want, 1)
		stderrText, _ := run.runInput(changed, true, "sync", "--source", source)
		if !strings.Contains(stderrText, "provenance") {
			t.Fatalf("%s change did not conflict as provenance: %q", test.name, stderrText)
		}
	}
}

func TestJSONLB1RejectsLegacyItemIDCollision(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/import-collision"
	jsonlSync(t, run, source, `{"id":"markdown/note.md","text":"Legacy harbor text."}`)
	imported := `{"text":"Imported harbor text.","time":1000000000000,"author":"example-adapter","origin_system":"markdown","origin_id":"note.md"}` + "\n"
	stderrText, _ := run.runInput(imported, true, "sync", "--source", source)
	if !strings.Contains(stderrText, "legacy") && !strings.Contains(stderrText, "provenance") {
		t.Fatalf("legacy collision was not rejected clearly: %q", stderrText)
	}
	if item := firstItem(t, querySource(t, run, source, "legacy")); item != "markdown/note.md" {
		t.Fatalf("legacy item was overwritten: %v", item)
	}
}

func TestJSONLB1MalformedRecordsAreRejectedBeforeApply(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/import-invalid"
	stderrText, _ := run.runInput(`{"text":"x","time":1000000000000,"author":"a","origin_system":"Markdown","origin_id":"x.md"}`+"\n", true, "sync", "--source", source)
	if !strings.Contains(stderrText, "line 1") || !strings.Contains(stderrText, "origin_system") {
		t.Fatalf("invalid B1 record error is unclear: %q", stderrText)
	}
	if counts := memoryCounts(t, run.store); counts["observations"] != 0 {
		t.Fatalf("malformed B1 record was applied: %v", counts)
	}
}

func TestJSONLLegacyRecordCannotOverwriteImportedMemory(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/import-legacy-reverse"
	imported := `{"text":"Imported harbor text.","time":1000000000000,"author":"example-adapter","origin_system":"markdown","origin_id":"note.md"}` + "\n"
	jsonlSync(t, run, source, imported)
	stderrText, _ := run.runInput(`{"id":"markdown/note.md","text":"Legacy overwrite."}`+"\n", true, "sync", "--source", source)
	if !strings.Contains(stderrText, "provenance") {
		t.Fatalf("legacy overwrite was not rejected as provenance: %q", stderrText)
	}
	if item := firstItem(t, querySource(t, run, source, "imported")); item != "markdown/note.md" {
		t.Fatalf("legacy overwrite replaced imported memory: %v", item)
	}
}

// TestImportedMemoryReturnsToEarlierText undoes an edit: the current text
// differs, so the old text is a change even though its revision is stored.
func TestImportedMemoryReturnsToEarlierText(t *testing.T) {
	run, _ := setup(t)
	const source = "pipeline/undone-edit"
	line := func(id, text, author string, at int) string {
		return fmt.Sprintf(`{"text":%q,"time":%d,"author":%q,"origin_system":"markdown","origin_id":%q}`, text, at, author, id) + "\n"
	}
	jsonlSync(t, run, source, line("notes/a@b.md", "The ferry leaves friday.", "adapter", 1000))
	jsonlSync(t, run, source, line("notes/a@b.md", "The ferry leaves monday.", "adapter", 2000))
	back := line("notes/a@b.md", "The ferry leaves friday.", "adapter", 3000)
	report := jsonlSync(t, run, source, back+line("notes/later.md", "The later ferry record.", "adapter", 3000))
	if lenOf(report, "updated") != 1 || lenOf(report, "added") != 1 {
		t.Fatalf("return to earlier text = %v, want one update and the later record added", report)
	}
	out, _ := run.run(false, "query", "--source", source, "ferry")
	if !strings.Contains(out, "friday") || strings.Contains(out, "monday") || !strings.Contains(out, "later ferry") {
		t.Fatalf("query after the undone edit: %s", out)
	}
	if replay := jsonlSync(t, run, source, back); lenOf(replay, "unchanged") != 1 {
		t.Fatalf("replay = %v, want unchanged", replay)
	}
	// The current text still keeps its time.
	run.runInput(line("notes/a@b.md", "The ferry leaves friday.", "adapter", 4000), true, "sync", "--source", source)
	run.run(false, "verify")
}
