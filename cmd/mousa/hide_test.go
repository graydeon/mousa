package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestHideAndStats hides a note by note ID and a document by item ID, checks
// both keep their text under hidden/ and the store verifies, then checks the
// stats lines agents filter with awk.
func TestHideAndStats(t *testing.T) {
	run, _ := setup(t)
	t.Setenv("MOUSA_HARNESS", "fixture-harness")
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
	out, _ := run.run(false, "query", "--source", "notes", "juniper")
	if strings.Contains(out, "Stale juniper") || !strings.Contains(out, "Kept juniper") {
		t.Fatalf("hidden note still searched: %s", out)
	}
	out, _ = run.run(false, "query", "--source", "docs", "juniper")
	if strings.Contains(out, "plan document") || !strings.Contains(out, "keep document") {
		t.Fatalf("hidden document still searched: %s", out)
	}
	out, _ = run.run(false, "query", "--include-hidden", "--source", "docs", "juniper")
	if !strings.Contains(out, "plan document") {
		t.Fatalf("--include-hidden left out the hidden document: %s", out)
	}
	run.run(false, "verify")
	entries := activityEntries(activityPage(t, run, 0))
	requireActivityWhy(t, entries, "stale juniper", "moved", "fixture-harness")
	requireActivityWhy(t, entries, "stale plan", "moved", "fixture-harness")

	stats, err := exec.Command(run.binary, "-store", run.store, "stats").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ // id -> "reads writes state source path"
		kept["id"].(string): "1 1 live notes keep",
		gone["id"].(string): "0 1 hidden notes hidden/old/stale",
		"plan":              "2 1 hidden docs hidden/plan",
		"keep":              "3 1 live docs keep",
	}
	lines := strings.Split(strings.TrimSpace(string(stats)), "\n")
	if len(lines) != len(want) {
		t.Fatalf("stats lines: %q", stats)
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

	_, plain, _ := run.runExit("changes", "--activity", "--plain", "--since", "0")
	if !strings.Contains(plain, " fixture-harness moved old/stale>hidden/old/stale stale juniper\n") ||
		!strings.Contains(plain, " note "+gone["id"].(string)+" -\n") {
		t.Fatalf("plain changes:\n%s", plain)
	}
	config := filepath.Join(t.TempDir(), "principals.json")
	token := addTestAgent(t, run, config, "keeper")
	d := startDaemon(t, run.store, config)
	code, served, stderr := runEndpoint(t, d.url, token, "", "hide", "--source", "notes", "--why", "served hide", kept["id"].(string))
	if code != 0 || !strings.Contains(served, "hidden/keep") {
		t.Fatalf("served hide: %d %s %s", code, served, stderr)
	}
	code, served, stderr = runEndpoint(t, d.url, token, "", "changes", "--activity", "--plain", "--since", "0")
	if code != 0 || !strings.Contains(served, " keeper moved keep>hidden/keep served hide\n") || !strings.Contains(served, " moved old/stale>hidden/old/stale stale juniper\n") {
		t.Fatalf("served changes: %d %q %s", code, served, stderr)
	}
	if code, _, _ := runEndpoint(t, d.url, token, "", "changes", "--since", "0"); code == 0 {
		t.Fatal("served changes without --activity --plain succeeded")
	}
	code, served, stderr = runEndpoint(t, d.url, token, "", "stats")
	if code != 0 || !strings.Contains(served, " hidden notes "+kept["id"].(string)+" hidden/keep\n") || strings.Count(served, "\n") != 4 {
		t.Fatalf("served stats: %d %q %s", code, served, stderr)
	}
}

// TestHideInCollection hides items in the second source of a collection,
// including text shared byte for byte with a live item in the first source.
func TestHideInCollection(t *testing.T) {
	run, _ := setup(t)
	run.runInput(record("a", "Walrus shared text.")+"\n", false, "sync", "--source", "one")
	run.runInput(record("b", "Walrus shared text.")+"\n"+record("c", "Walrus unique second.")+"\n", false, "sync", "--source", "two")
	run.run(false, "collection", "create", "both")
	run.run(false, "collection", "add", "--source", "one", "both")
	run.run(false, "collection", "add", "--source", "two", "both")
	items := func() []string {
		_, out := run.run(false, "query", "--collection", "both", "walrus")
		var ids []string
		for _, raw := range out["passages"].([]any) {
			ids = append(ids, raw.(map[string]any)["item"].(string))
		}
		slices.Sort(ids)
		return ids
	}
	run.run(false, "hide", "--source", "two", "b", "c")
	if got := items(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after hiding two/b and two/c: %v", got)
	}
	run.run(false, "move", "--source", "two", "--item", "b", "--to", "b")
	run.run(false, "hide", "--source", "one", "a")
	if got := items(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("after hiding only one/a: %v", got)
	}
	// A document item ID that looks like a note ID still hides.
	hexID := strings.Repeat("ab", 32)
	run.runInput(record(hexID, "Walrus hex document.")+"\n", false, "sync", "--source", "two")
	if _, hid := run.run(false, "hide", "--source", "two", hexID); len(hid["moved"].([]any)) != 1 {
		t.Fatalf("hide hex document ID: %v", hid)
	}
	zeroID := strings.Repeat("0", 64)
	run.runInput(record(zeroID, "Walrus zero document.")+"\n", false, "sync", "--source", "two")
	if _, hid := run.run(false, "hide", "--source", "two", zeroID); len(hid["moved"].([]any)) != 1 {
		t.Fatalf("hide zero-hex document ID: %v", hid)
	}
	run.run(false, "move", "--source", "two", "--item", zeroID, "--to", "unhidden")
	config := filepath.Join(t.TempDir(), "principals.json")
	token := addTestAgent(t, run, config, "keeper")
	d := startDaemon(t, run.store, config)
	code, served, stderr := runEndpoint(t, d.url, token, "", "hide", "--source", "two", zeroID)
	if code != 0 || !strings.Contains(served, "hidden/unhidden") {
		t.Fatalf("served hide zero-hex document ID: %d %s %s", code, served, stderr)
	}
}

// TestStatsMarksWithdrawnSources: an item in a withdrawn source is not "live".
func TestStatsMarksWithdrawnSources(t *testing.T) {
	run, _ := setup(t)
	run.runInput(record("plan", "Walrus plan.")+"\n", false, "sync", "--source", "gone")
	run.runInput(record("kept", "Walrus kept.")+"\n", false, "sync", "--source", "here")
	run.run(false, "withdraw", "--source", "gone")
	out, err := exec.Command(cliBinary, "-store", run.store, "stats").Output()
	if err != nil {
		t.Fatal(err)
	}
	stats := string(out)
	if !strings.Contains(stats, " withdrawn gone plan plan\n") || !strings.Contains(stats, " live here kept kept\n") {
		t.Fatalf("stats = %q", stats)
	}
}
