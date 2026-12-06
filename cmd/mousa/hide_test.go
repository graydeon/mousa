package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestHideAndStats hides a note by note ID and a document by item ID, checks
// both keep their text under hidden/ and the store verifies, then checks the
// stats lines agents filter with awk.
func TestHideAndStats(t *testing.T) {
	run, _ := setup(t)
	t.Setenv("MOUSA_HARNESS", "fixture-harness")
	run.run(false, "access", "--source", "notes", "--create", "allow")
	run.run(false, "access", "--source", "docs", "--create", "allow")
	_, kept := run.run(false, "remember", "--source", "notes", "--path", "keep", "Kept juniper note.")
	_, gone := run.run(false, "remember", "--source", "notes", "--path", "old/stale", "Stale juniper note.")
	run.runInput(record("plan", "Juniper plan document.")+"\n"+record("keep", "Juniper keep document.")+"\n", false, "sync", "--source", "docs")
	run.run(false, "query", "--source", "docs", "--why", "look", "juniper")

	_, hid := run.run(false, "hide", "--source", "notes", "--why", "stale juniper", gone["id"].(string))
	moved := hid["moved"].([]any)
	if len(moved) != 1 || moved[0].(map[string]any)["new_path"] != "hidden/old/stale" {
		t.Fatalf("hide note: %v", hid)
	}
	run.runInput("plan\n\n", false, "hide", "--source", "docs", "--why", "stale plan", "-")
	_, again := run.run(false, "hide", "--source", "docs", "plan")
	if len(again["moved"].([]any)) != 0 {
		t.Fatalf("second hide moved again: %v", again)
	}
	run.run(true, "hide", "--source", "notes")
	run.run(true, "hide", "--source", "docs", "missing")
	run.run(false, "verify")
	entries := activityEntries(activityPage(t, run, 0))
	requireActivityWhy(t, entries, "stale juniper", "moved", "fixture-harness")
	requireActivityWhy(t, entries, "stale plan", "moved", "fixture-harness")

	out, err := exec.Command(run.binary, "-store", run.store, "stats").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ // id -> "reads writes state source path"
		kept["id"].(string): "0 1 live notes keep",
		gone["id"].(string): "0 1 hidden notes hidden/old/stale",
		"plan":              "1 1 hidden docs hidden/plan",
		"keep":              "1 1 live docs keep",
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(want) {
		t.Fatalf("stats lines: %q", out)
	}
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) != 8 || want[f[6]] != strings.Join([]string{f[0], f[2], f[4], f[5], f[7]}, " ") {
			t.Fatalf("stats line %q, want %q", line, want[f[6]])
		}
		if f[2] != "0" && f[3] == "0" {
			t.Fatalf("stats line %q has writes but no write time", line)
		}
	}

	config := filepath.Join(t.TempDir(), "principals.json")
	token := addTestAgent(t, run, config, "keeper", "--all")
	d := startDaemon(t, run.store, config)
	code, served, stderr := runEndpoint(t, d.url, token, "", "hide", "--source", "notes", "--why", "served hide", kept["id"].(string))
	if code != 0 || !strings.Contains(served, "hidden/keep") {
		t.Fatalf("served hide: %d %s %s", code, served, stderr)
	}
}
