package main

import (
	"net/http"
	"os"
	"testing"
)

func TestServeHasNoMonitorOrRequestAudit(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "docs", record("pilot", "cedar pilot")+"\n")
	endpoint, token, _ := readLogDaemon(t, run)
	for _, route := range []string{"/", "/app.js", "/style.css", "/v1/requests", "/v1/requests/old", "/v1/events", "/v1/recheck/old"} {
		getNative(t, endpoint+route, token, http.StatusNotFound, route)
	}
	status, _, data := postNative(t, endpoint+"/v1/query", token, []byte(`{"scope":{"source":"docs"},"text":"cedar","why":"fixture reason"}`))
	if status != http.StatusOK || len(hits(envelopeResult(t, data))) != 1 {
		t.Fatalf("query %d: %s", status, data)
	}
	var audited int
	if err := openRawStore(t, run.store).QueryRow(`SELECT (SELECT count(*) FROM request_admissions) + (SELECT count(*) FROM request_outcomes)`).Scan(&audited); err != nil || audited != 0 {
		t.Fatalf("request audit rows = %d, %v", audited, err)
	}
	if _, err := os.Stat(run.store + ".stage"); !os.IsNotExist(err) {
		t.Fatalf("stage sidecar: %v", err)
	}
	rows := readLogRows(t, run.store)
	if len(rows) != 1 || rows[0][1] != "writer" || rows[0][2] != "pilot" || rows[0][3] != "fixture-reason" {
		t.Fatalf("read log rows = %v", rows)
	}
}

func TestQueryDoesNotWriteAnAuditLeaf(t *testing.T) {
	run, _ := setup(t)
	jsonlSync(t, run, "docs", record("pilot", "cedar pilot")+"\n")
	_, before := run.run(false, "changes", "--activity", "--since", "0")
	for _, flags := range [][]string{nil, {"--full"}} {
		_, got := run.run(false, append([]string{"query", "--source", "docs", "cedar"}, flags...)...)
		if _, present := got["trail"]; present {
			t.Errorf("query returned a trail: %v", got)
		}
		passages := hits(got)
		if len(passages) != 1 {
			t.Fatalf("passages: %v", got)
		}
		hit := passages[0].(map[string]any)
		if hit["item"] != "pilot" || hit["text"] != "cedar pilot" {
			t.Errorf("wrong item: %v", hit)
		}
		source, _ := streamSource("docs")
		if hit["source_id"] != source.ID.String() {
			t.Errorf("wrong source: %v", hit)
		}
	}
	_, after := run.run(false, "changes", "--activity", "--since", "0")
	if before["next_index"] != after["next_index"] {
		t.Fatalf("read advanced change cursor: %v -> %v", before["next_index"], after["next_index"])
	}
}
