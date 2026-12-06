package main

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestServedSharedNotesAttribution(t *testing.T) {
	run, _ := setup(t)
	run.run(false, "access", "--source", "notes", "--create", "allow")
	run.run(false, "collection", "create", "field-notes")
	run.run(false, "collection", "add", "--source", "notes", "field-notes")

	first, second, reader := rand.Text(), rand.Text(), rand.Text()
	config := fmt.Sprintf(`{"principals":[
        {"id":"first","token_sha256":%q,"read_sources":["notes"],"write_sources":["notes"],"operator":true},
        {"id":"second","token_sha256":%q,"write_sources":["notes"]},
        {"id":"reader","token_sha256":%q,"read_sources":["notes"]}
    ]}`, tokenHash(first), tokenHash(second), tokenHash(reader))
	configPath := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	seedTestGrants(t, run.store, configPath)
	daemon := startDaemon(t, run.store, configPath)
	noteURL := daemon.url + "/v1/notes"

	authors := map[string]string{
		"Herons nest beside the pond.": "first",
		"Herons feed in the marsh.":    "second",
	}
	for _, write := range []struct{ token, text string }{
		{first, "Herons nest beside the pond."},
		{second, "Herons feed in the marsh."},
	} {
		body := fmt.Sprintf(`{"scope":{"source":"notes"},"text":%q}`, write.text)
		status, _, data := postNative(t, noteURL, write.token, []byte(body))
		if status != http.StatusOK {
			t.Fatalf("write note status = %d: %s", status, data)
		}
	}
	status, _, data := postNative(t, noteURL, reader, []byte(`{"scope":{"source":"notes"},"text":"Herons gather at dusk."}`))
	if status != http.StatusForbidden {
		t.Fatalf("read-only write status = %d, want forbidden: %s", status, data)
	}
	if _, code := envelopeError(t, data); code != "source_denied" {
		t.Fatalf("read-only write error = %q, want source_denied: %s", code, data)
	}

	status, _, data = postNative(t, daemon.url+"/v1/query", reader,
		[]byte(`{"scope":{"collection":"field-notes"},"text":"herons","budget_bytes":4096}`))
	if status != http.StatusOK {
		t.Fatalf("query collection status = %d: %s", status, data)
	}
	result := envelopeResult(t, data)
	passages := hits(result)
	if len(passages) != len(authors) {
		t.Fatalf("query did not release the two expected notes: %+v", result)
	}
	for _, raw := range passages {
		passage := raw.(map[string]any)
		text, _ := passage["text"].(string)
		want := authors[text]
		note, _ := passage["note"].(map[string]any)
		if want == "" || note["author"] != want {
			t.Fatalf("passage %q does not carry its expected author %q: %+v", text, want, passage)
		}
		delete(authors, text)
	}

	daemon.stop(t)
	run.run(false, "verify")
}
