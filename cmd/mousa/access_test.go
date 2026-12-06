package main

import (
	"strings"
	"testing"
)

func TestWithdrawalIsOnlySourceHide(t *testing.T) {
	run, _ := setup(t)
	const source = "archive"
	payload := record("entry", "Walrus navigation entry.") + "\n"
	run.runInput(payload, false, "sync", "--source", source)
	if got := hits(querySource(t, run, source, "walrus")); len(got) != 1 {
		t.Fatalf("source needs access setup: %v", got)
	}
	_, first := run.run(false, "withdraw", "--source", source)
	_, again := run.run(false, "withdraw", "--source", source)
	id, ok := first["withdrawal_id"].(string)
	if !ok || id == "" {
		t.Fatalf("first withdrawal id is missing or empty: %v", first)
	}
	if first["collection_state"] != "withdrawn" || first["changed"] != true || again["changed"] != false || again["withdrawal_id"] != id {
		t.Fatalf("withdrawal not idempotent: first %v, repeated %v", first, again)
	}
	if got := hits(querySource(t, run, source, "walrus")); len(got) != 0 {
		t.Fatalf("withdrawn source released passages: %v", got)
	}
	run.runInput(payload, true, "sync", "--source", source)
	_, status := run.run(false, "status", "--source", source)
	if status["collection_state"] != "withdrawn" || status["active_items"] != float64(1) || status["observations"] != float64(1) {
		t.Fatalf("withdrawal deleted or changed stored source: %v", status)
	}
	run.run(false, "verify")
}

func TestSyncRejectsAllow(t *testing.T) {
	run, _ := setup(t)
	stderrText, _ := run.runInput(record("entry", "test item")+"\n", true, "sync", "--source", "archive", "--allow")
	if !strings.Contains(stderrText, "flag provided but not defined: -allow") {
		t.Fatalf("sync --allow diagnostic: %q", stderrText)
	}
}
