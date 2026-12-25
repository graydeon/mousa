package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func noteFixtureDate(t *testing.T, note map[string]any) string {
	t.Helper()
	usec, ok := note["created_at_usec"].(float64)
	if !ok || usec <= 0 {
		t.Fatalf("note fixture has no positive created_at_usec: %v", note)
	}
	return time.UnixMicro(int64(usec)).UTC().Format(time.RFC3339)
}

func requireNoTrail(t *testing.T, report map[string]any) {
	t.Helper()
	if _, present := report["trail"]; present {
		t.Fatalf("query returned a trail: %v", report)
	}
}

func requireCompactNote(t *testing.T, report map[string]any, sourceID, path, date, noteID, text string, superseded bool) map[string]any {
	t.Helper()
	requireNoTrail(t, report)
	passages := hits(report)
	if len(passages) != 1 {
		t.Fatalf("passages = %v, want one", passages)
	}
	hit := passages[0].(map[string]any)
	if hit["item"] == "" || hit["source_id"] != sourceID || hit["path"] != path || hit["date"] != date ||
		hit["kind"] != "note" || hit["author"] != "mousa-local.cli" || hit["note"] != noteID || hit["text"] != text {
		t.Fatalf("compact note passage = %v", hit)
	}
	if got := hit["superseded"] == true; got != superseded {
		t.Fatalf("compact note superseded = %v, want %t: %v", hit["superseded"], superseded, hit)
	}
	return hit
}

func TestCompactQueryLocal(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "doc.md", "Cedar trail reference.")
	run.run(false, "sync", root)
	_, original := run.run(false, "remember", "--source", "notes", "--path", "notes/cedar", "Cedar note original.")
	oldID := noteIDOf(t, original)
	oldDate := noteFixtureDate(t, original)

	writeFile(t, root, "doc.md", "Cedar trail replacement.")
	run.run(false, "sync", root)
	_, updated := run.run(false, "remember", "--source", "notes", "--path", "notes/cedar", "--supersedes", oldID, "Cedar note updated.")
	updatedID := noteIDOf(t, updated)
	updatedDate := noteFixtureDate(t, updated)
	notesSource, err := streamSource("notes")
	if err != nil {
		t.Fatal(err)
	}
	notesID := notesSource.ID.String()

	_, report := run.run(false, "query", "--source", "notes", "--include-superseded", "original")
	requireCompactNote(t, report, notesID, "notes/cedar", oldDate, oldID, "Cedar note original.", true)

	_, report = run.run(false, "query", "--source", "notes", "updated")
	requireCompactNote(t, report, notesID, "notes/cedar", updatedDate, updatedID, "Cedar note updated.", false)

	_, documentFull := run.run(false, "query", "--full", root, "replacement")
	documentDate := time.UnixMicro(documentActivation(t, documentFull)).UTC().Format(time.RFC3339)
	_, report = run.run(false, "query", root, "replacement")
	requireNoTrail(t, report)
	passages := hits(report)
	if len(passages) != 1 {
		t.Fatalf("document passages = %v, want one", passages)
	}
	hit := passages[0].(map[string]any)
	directory, _, err := directorySource(root)
	if err != nil {
		t.Fatal(err)
	}
	if hit["item"] != "doc.md" || hit["source_id"] != directory.ID.String() || hit["path"] != "doc.md" ||
		hit["date"] != documentDate || hit["kind"] != "document" || hit["text"] != "Cedar trail replacement." {
		t.Fatalf("compact document passage = %v", hit)
	}

	_, report = run.run(false, "query", "--source", "notes", "--source", "absent", "no-such-term")
	requireNoTrail(t, report)
	if len(hits(report)) != 0 {
		t.Fatalf("unmatched compact report = %v", report)
	}

	// Two allowed sources share BM25 statistics; a term in neither is named,
	// even when a source outside the query scope contains that term.
	run.run(false, "remember", "--source", "outside-scope", "--path", "notes/zeppelin", "Zeppelin outside.")
	_, fir := run.run(false, "remember", "--source", "more", "--path", "notes/fir", "Fir note.")
	_, report = run.run(false, "query", "--source", "notes", "--source", "more", "fir zeppelin zeppelin")
	moreSource, err := streamSource("more")
	if err != nil {
		t.Fatal(err)
	}
	requireCompactNote(t, report, moreSource.ID.String(), "notes/fir", noteFixtureDate(t, fir), noteIDOf(t, fir), "Fir note.", false)
	if got, _ := report["no_match"].([]any); len(got) != 1 || got[0] != "zeppelin" {
		t.Fatalf("no_match = %v, want zeppelin: %v", got, report)
	}
	_, report = run.run(false, "query", "--source", "notes", "--source", "more", "fir")
	requireCompactNote(t, report, moreSource.ID.String(), "notes/fir", noteFixtureDate(t, fir), noteIDOf(t, fir), "Fir note.", false)
	if _, present := report["no_match"]; present {
		t.Fatalf("fully matching query named no_match terms: %v", report)
	}

	run.run(false, "collection", "create", "empty")
	_, report = run.run(false, "query", "--collection", "empty", "no-such-term")
	requireNoTrail(t, report)
	if len(hits(report)) != 0 {
		t.Fatalf("empty collection report = %v", report)
	}

	run.run(false, "withdraw", "--source", "notes")
	_, report = run.run(false, "query", "--source", "notes", "updated")
	requireNoTrail(t, report)
	if len(hits(report)) != 0 || report["access"] != "deny" {
		t.Fatalf("withdrawn compact report = %v", report)
	}
}

func TestCompactQueryMarksExtracts(t *testing.T) {
	run, _ := setup(t)
	const source = "docs"
	text := "# Harbor\n" + strings.Repeat("Routine weather report.\n", 16) + "Harbor crane is open.\n"
	run.runInput(record("port", text)+"\n"+record("port-two", text)+"\n", false, "sync", "--source", source)
	_, compact := run.run(false, "query", "--source", source, "--limit", "2", "--budget-bytes", "256", "harbor")
	passages := hits(compact)
	if len(passages) != 2 {
		t.Fatalf("expected two clipped passages, got %v", passages)
	}
	for _, raw := range passages {
		passage := raw.(map[string]any)
		if passage["extract"] != true || len(passage["text"].(string)) != 128 {
			t.Fatalf("compact passage is not exactly one 128-byte clip: %v", passage)
		}
	}
}

func TestFullQueryLocal(t *testing.T) {
	run, _ := setup(t)
	const external = "docs"
	const item = "full.md"
	const text = "Full output fixture evidence."
	jsonlSync(t, run, external, record(item, text)+"\n")
	full, reply := run.run(false, "query", "--full", "--source", external, "fixture")
	requireNoTrail(t, reply)

	source, err := streamSource(external)
	if err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(t.Context(), run.store)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	expected, err := store.Query(t.Context(), mousa.QueryRequest{
		Scope:  mousa.Scope{Source: source.ID},
		Texts:  []string{"fixture"},
		Mode:   mousa.QueryLexical,
		Budget: mousa.Budget{Unit: mousa.BudgetBytes, Limit: 8192},
	})
	if err != nil {
		t.Fatal(err)
	}
	expectedBytes, err := json.MarshalIndent(expected, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if want := string(expectedBytes) + "\n"; full != want {
		t.Fatalf("full query output mismatch:\n got:\n%s\nwant:\n%s", full, want)
	}
}

func endpointFixtureID(char string) string {
	return strings.Repeat(char, 64)
}

func endpointQueryResultFixture() string {
	id := endpointFixtureID
	return `{"passages":[{"source_id":"` + id("3") + `","item":"cedar-note","segment_id":"` + id("8") + `","representation_id":"` + id("7") + `","representation_sha256":"` + id("9") + `","segment_policy":"note-v1","rank":1,"range":{"end":20,"start":0},"extract":false,"content_sha256":"` + id("6") + `","text":"Cedar \u003c\u0026\u003e note text.","path":"notes/cedar","note":{"id":"` + id("a") + `","author":"writer","created_at_usec":1700006400000000,"origin":"local","superseded_by":["` + id("b") + `"]}}],"future_result_field":"kept"}`
}

func indentedFixture(t *testing.T, compact string) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(compact), "", "  "); err != nil {
		t.Fatal(err)
	}
	out.WriteByte('\n')
	return out.String()
}

func TestCompactAndFullQueryEndpoint(t *testing.T) {
	t.Setenv("TZ", "America/Los_Angeles")
	result := endpointQueryResultFixture()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":` + result + `}`))
	}))
	defer server.Close()

	code, full, stderr := runEndpoint(t, server.URL, "fixture-token", "", "query", "--full", "--source", "notes", "cedar")
	if code != 0 {
		t.Fatalf("endpoint full query failed: %d %s", code, stderr)
	}
	if want := indentedFixture(t, result); full != want {
		t.Fatalf("endpoint full query mismatch:\n got:\n%s\nwant:\n%s", full, want)
	}

	code, compact, stderr := runEndpoint(t, server.URL, "fixture-token", "", "query", "--source", "notes", "cedar")
	if code != 0 {
		t.Fatalf("endpoint compact query failed: %d %s", code, stderr)
	}
	want := `{"passages":[{"item":"cedar-note","source_id":"` + endpointFixtureID("3") + `","path":"notes/cedar","date":"2023-11-15T00:00:00Z","kind":"note","author":"writer","note":"` + endpointFixtureID("a") + `","text":"Cedar <&> note text.","superseded":true}]}` + "\n"
	if compact != want {
		t.Fatalf("endpoint compact query mismatch:\n got: %q\nwant: %q", compact, want)
	}
}

// TestQueryPlain prints passages as text an agent reads like ripgrep output.
func TestQueryPlain(t *testing.T) {
	run, _ := setup(t)
	run.runInput(`{"id":"plan","path":"work/plan","text":"Walruses plan the harbor.\n"}`+"\n", false, "sync", "--source", "docs")
	_, note := run.run(false, "remember", "--source", "notes", "--path", "work/note", "Walruses keep notes.")
	_, full := run.run(false, "query", "--full", "--source", "docs", "walruses")
	at := outputTime(documentActivation(t, full))
	_, out, _ := run.runExit("query", "--plain", "--source", "docs", "walruses")
	if want := "== " + at + " document work/plan plan\nWalruses plan the harbor.\n\n"; out != want {
		t.Fatalf("plain document:\n%q\nwant\n%q", out, want)
	}
	_, out, _ = run.runExit("query", "--source", "notes", "walruses", "--plain")
	if want := "== " + noteFixtureDate(t, note) + " note work/note " + note["id"].(string) + "\nWalruses keep notes.\n\n"; out != want {
		t.Fatalf("plain note:\n%q\nwant\n%q", out, want)
	}
	run.run(true, "query", "--plain", "--full", "--source", "docs", "walruses")
}

// A plain header is five fields. Item ids may contain spaces or newlines;
// those bytes are escaped so path and id each stay one field.
func TestQueryPlainEscapesItemFields(t *testing.T) {
	run, _ := setup(t)
	run.runInput(strings.Join([]string{
		`{"id":"sea lion","text":"Sea lions share the rock."}`,
		`{"id":"a\nb","text":"Otters cross a newline id."}`,
	}, "\n")+"\n", false, "sync", "--source", "docs")
	headerTime := func(query string) string {
		_, full := run.run(false, "query", "--full", "--source", "docs", query)
		return outputTime(documentActivation(t, full))
	}
	_, out, _ := run.runExit("query", "--plain", "--source", "docs", "lions")
	if want := "== " + headerTime("lions") + " document sea%20lion sea%20lion\nSea lions share the rock.\n\n"; out != want {
		t.Fatalf("plain space:\n%q\nwant\n%q", out, want)
	}
	_, out, _ = run.runExit("query", "--plain", "--source", "docs", "otters")
	if want := "== " + headerTime("otters") + " document a%0Ab a%0Ab\nOtters cross a newline id.\n\n"; out != want {
		t.Fatalf("plain newline:\n%q\nwant\n%q", out, want)
	}
}
