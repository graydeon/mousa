package main

import (
	"crypto/rand"
	"encoding/json"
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
		postAudit(t, "write note", noteURL, write.token,
			nativeNote{Scope: nativeScope{Source: "notes"}, Text: write.text}, http.StatusOK)
	}
	denied, _ := postAudit(t, "read-only note write", noteURL, reader,
		nativeNote{Scope: nativeScope{Source: "notes"}, Text: "Herons gather at dusk."}, http.StatusForbidden)
	detail := requestDetailByID(t, daemon.url, first, denied, http.StatusOK)
	if detail.Admission.Principal != "reader" || detail.Outcome.State != "denied" ||
		detail.Outcome.ErrorCode != "source_denied" || detail.Outcome.Evidence.NoteID != "" {
		t.Fatalf("read-only write audit = %+v", detail.requestEntry)
	}

	queryID, body := postAudit(t, "query collection", daemon.url+"/v1/query", reader,
		nativeQuery{Scope: nativeScope{Collection: "field-notes"}, Text: "herons", BudgetBytes: 4096}, http.StatusOK)
	var result nativeQueryResult
	if err := json.Unmarshal(auditResult(t, body), &result); err != nil {
		t.Fatal(err)
	}
	if result.Trail.Request.RequestID != queryID || len(result.Passages) != len(authors) {
		t.Fatalf("query did not release the two expected notes under its own trail: %+v", result)
	}
	for _, passage := range result.Passages {
		want := authors[passage.Text]
		if want == "" || passage.Note == nil || passage.Note.Author != want {
			t.Fatalf("passage %q does not carry its expected author %q: %+v", passage.Text, want, passage.Note)
		}
		delete(authors, passage.Text)
	}

	daemon.stop(t)
	run.run(false, "verify")
}
