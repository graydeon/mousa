package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func documentPassage(t *testing.T, report map[string]any) map[string]any {
	t.Helper()
	passages := hits(report)
	if len(passages) != 1 {
		t.Fatalf("document query returned %d passages, want 1: %v", len(passages), report)
	}
	passage, ok := passages[0].(map[string]any)
	if !ok {
		t.Fatalf("document passage is not an object: %v", passages[0])
	}
	return passage
}

func passageActivation(t *testing.T, passage map[string]any) int64 {
	t.Helper()
	raw, ok := passage["activated_at_usec"].(float64)
	if !ok || raw <= 0 {
		t.Fatalf("document passage lacks positive activated_at_usec: %v", passage)
	}
	return int64(raw)
}

func documentActivation(t *testing.T, report map[string]any) int64 {
	t.Helper()
	return passageActivation(t, documentPassage(t, report))
}

func compactDocument(t *testing.T, raw string) map[string]any {
	t.Helper()
	var reply struct {
		Passages []map[string]any `json:"passages"`
	}
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("compact query output is not JSON: %v\n%s", err, raw)
	}
	if len(reply.Passages) != 1 {
		t.Fatalf("compact query returned %d passages, want 1: %s", len(reply.Passages), raw)
	}
	return reply.Passages[0]
}

func requireDocumentDate(t *testing.T, run testRun, source, query, path string, usec int64) {
	t.Helper()
	raw, _ := run.run(false, "query", "--source", source, query)
	passage := compactDocument(t, raw)
	wantDate := time.UnixMicro(usec).UTC().Format(time.RFC3339)
	if passage["path"] != path || passage["kind"] != "document" || passage["date"] != wantDate {
		t.Fatalf("compact document passage = %v, want path %q kind document date %q", passage, path, wantDate)
	}
}

func TestDocumentActivationDates(t *testing.T) {
	run, _ := setup(t)
	const source = "dated-docs"
	const item = "docs/cedar"
	syncText := func(text string) (before, after int64) {
		before = time.Now().UnixMicro()
		run.runInput(record(item, text)+"\n", false, "sync", "--source", source)
		after = time.Now().UnixMicro()
		return before, after
	}
	activation := func() int64 {
		t.Helper()
		_, full := run.run(false, "query", "--full", "--source", source, "cedar")
		return documentActivation(t, full)
	}
	requireFresh := func(usec, before, after int64) {
		t.Helper()
		if usec < before || usec > after {
			t.Fatalf("activation time %d outside sync bounds [%d, %d]", usec, before, after)
		}
	}

	before, after := syncText("Cedar evidence original.")
	original := activation()
	requireFresh(original, before, after)
	requireDocumentDate(t, run, source, "cedar", item, original)

	syncText("Cedar evidence original.")
	unchanged := activation()
	if unchanged != original {
		t.Fatalf("unchanged sync changed activation time: %d -> %d", original, unchanged)
	}

	run.run(false, "move", "--source", source, "--item", item, "--to", "docs/moved")
	moved := activation()
	if moved != original {
		t.Fatalf("path move changed activation time: %d -> %d", original, moved)
	}
	_, movedFull := run.run(false, "query", "--full", "--source", source, "cedar")
	if path := documentPassage(t, movedFull)["path"]; path != "docs/moved" {
		t.Fatalf("moved passage path = %v, want docs/moved", path)
	}
	requireDocumentDate(t, run, source, "cedar", "docs/moved", original)

	time.Sleep(time.Millisecond)
	before, after = syncText("Cedar evidence second.")
	second := activation()
	requireFresh(second, before, after)
	if second <= original {
		t.Fatalf("updated activation time %d is not after original %d", second, original)
	}
	requireDocumentDate(t, run, source, "second", "docs/moved", second)

	time.Sleep(time.Millisecond)
	before, after = syncText("Cedar evidence original.")
	restored := activation()
	requireFresh(restored, before, after)
	if restored <= second {
		t.Fatalf("restored activation time %d is not after update %d", restored, second)
	}
	requireDocumentDate(t, run, source, "cedar", "docs/moved", restored)

	run.runInput(`{"id":"docs/cedar","deleted":true}`+"\n", false, "sync", "--source", source)
	if passages := hits(querySource(t, run, source, "cedar")); len(passages) != 0 {
		t.Fatalf("deleted document still returned: %v", passages)
	}

	time.Sleep(time.Millisecond)
	before, after = syncText("Cedar evidence original.")
	readded := activation()
	requireFresh(readded, before, after)
	if readded <= restored {
		t.Fatalf("re-added activation time %d is not after restoration %d", readded, restored)
	}
	requireDocumentDate(t, run, source, "cedar", "docs/moved", readded)
	run.run(false, "verify")
}

func TestServedDocumentActivationDate(t *testing.T) {
	run, _ := setup(t)
	writerToken := rand.Text()
	config := fmt.Sprintf(`{"principals":[{"id":"writer","token_sha256":%q,"read_sources":["served-docs"],"write_sources":["served-docs"]}]}`, tokenHash(writerToken))
	configPath := filepath.Join(t.TempDir(), "serve-config.json")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	initStore(t, run)
	daemon := startDaemon(t, run.store, configPath)

	before := time.Now().UnixMicro()
	status, _, data := postNative(t, daemon.url+"/v1/documents", writerToken,
		[]byte(`{"source":"served-docs","record":{"id":"docs/served","text":"Cedar evidence served."}}`))
	after := time.Now().UnixMicro()
	if status != 200 {
		t.Fatalf("served document write = %d: %s", status, data)
	}

	code, full, stderr := runEndpoint(t, daemon.url, writerToken, "", "query", "--full", "--source", "served-docs", "cedar")
	if code != 0 {
		t.Fatalf("served full query failed: %d %s", code, stderr)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(full), &report); err != nil {
		t.Fatalf("served full query is not JSON: %v\n%s", err, full)
	}
	activated := documentActivation(t, report)
	if activated < before || activated > after {
		t.Fatalf("served activation time %d outside write bounds [%d, %d]", activated, before, after)
	}
	if path := documentPassage(t, report)["path"]; path != "docs/served" {
		t.Fatalf("served passage path = %v, want docs/served", path)
	}

	code, compact, stderr := runEndpoint(t, daemon.url, writerToken, "", "query", "--source", "served-docs", "cedar")
	if code != 0 {
		t.Fatalf("served compact query failed: %d %s", code, stderr)
	}
	passage := compactDocument(t, compact)
	wantDate := time.UnixMicro(activated).UTC().Format(time.RFC3339)
	if passage["path"] != "docs/served" || passage["kind"] != "document" || passage["date"] != wantDate {
		t.Fatalf("served compact document passage = %v, want path docs/served kind document date %q", passage, wantDate)
	}
}

func TestVerifyDocumentActivationEvidence(t *testing.T) {
	run, _ := setup(t)
	const source = "tamper-docs"
	const item = "docs/tamper"
	jsonlSync(t, run, source, record(item, "Cedar evidence original.")+"\n")
	_, initial := run.run(false, "query", "--full", "--source", source, "cedar")
	documentActivation(t, initial)
	jsonlSync(t, run, source, record(item, "Cedar evidence replacement.")+"\n")
	jsonlSync(t, run, source, record(item, "Cedar evidence original.")+"\n")
	run.run(false, "verify", "--log")

	db := openRawStore(t, run.store)
	var earlier, restored int64
	if err := db.QueryRow(`SELECT min(l.seq), max(l.seq)
		FROM log l JOIN item_changes i ON i.id = l.record_id
		WHERE l.kind = 'item_change' AND json_extract(CAST(i.record_json AS TEXT), '$.item_id') = ?
		  AND json_type(CAST(i.record_json AS TEXT), '$.current') = 'text'
		GROUP BY json_extract(CAST(i.record_json AS TEXT), '$.current') HAVING count(*) = 2`, item).
		Scan(&earlier, &restored); err != nil {
		t.Fatalf("read reused activation seqs: %v", err)
	}
	rawExec(t, run.store, fmt.Sprintf(`UPDATE local_items SET activation_seq = %d WHERE item_id = %q`, earlier, item))
	if stderr, _ := run.run(true, "verify", "--log"); !strings.Contains(stderr, "integrity") {
		t.Fatalf("verify --log accepted an earlier activation pointer: %q", stderr)
	}

	var restoredAt int64
	if err := db.QueryRow(`SELECT activated_at_usec FROM local_items WHERE item_id = ?`, item).Scan(&restoredAt); err != nil {
		t.Fatal(err)
	}
	// The schema refuses a time without its pointer, so the pointer is lost together with its time.
	rawExec(t, run.store, fmt.Sprintf(`UPDATE local_items SET activation_seq = NULL, activated_at_usec = NULL WHERE item_id = %q`, item))
	if stderr, _ := run.run(true, "verify", "--log"); !strings.Contains(stderr, "integrity") {
		t.Fatalf("verify --log accepted a lost activation pointer: %q", stderr)
	}
	rawExec(t, run.store, fmt.Sprintf(`UPDATE local_items SET activation_seq = %d, activated_at_usec = %d WHERE item_id = %q`, restored, restoredAt, item))
	run.run(false, "verify", "--log")

	rawExec(t, run.store, fmt.Sprintf(`UPDATE item_changes SET record_json = CAST(json_set(CAST(record_json AS TEXT),
		'$.activated_at_usec', json_extract(CAST(record_json AS TEXT), '$.activated_at_usec') + 1) AS BLOB)
		WHERE id = (SELECT record_id FROM log WHERE seq = %d)`, restored))
	if stderr, _ := run.run(true, "verify", "--log"); !strings.Contains(stderr, "integrity") {
		t.Fatalf("verify --log accepted a changed canonical activation time: %q", stderr)
	}
}

// TestImportedDocumentDateIsOriginTime: a document synced as imported memory
// shows the time its source reported, not the sync date.
func TestImportedDocumentDateIsOriginTime(t *testing.T) {
	run, _ := setup(t)
	record := `{"text":"Walruses remember the old harbor.","time":1000000000000000,"author":"example-adapter","origin_system":"markdown","origin_id":"notes/harbor.md"}` + "\n"
	run.runInput(record, false, "sync", "--source", "memory")
	run.runInput(`{"id":"plain","text":"Walruses visit the new harbor."}`+"\n", false, "sync", "--source", "memory")
	_, out := run.run(false, "query", "--source", "memory", "walruses")
	_, full := run.run(false, "query", "--full", "--source", "memory", "visit")
	want := map[string]string{
		"Walruses remember the old harbor.": time.UnixMicro(1000000000000000).UTC().Format(time.RFC3339),
		"Walruses visit the new harbor.":    outputTime(documentActivation(t, full)),
	}
	passages := out["passages"].([]any)
	if len(passages) != 2 {
		t.Fatalf("passages: %v", out)
	}
	for _, raw := range passages {
		passage := raw.(map[string]any)
		if passage["date"] != want[passage["text"].(string)] {
			t.Fatalf("passage %v, want date %s", passage, want[passage["text"].(string)])
		}
	}
}
