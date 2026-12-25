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

// TestHideDocumentNames hides, moves and unhides documents that sit at an item
// ID no explicit path could use: uppercase, spaces and accents.
func TestHideDocumentNames(t *testing.T) {
	run, _ := setup(t)
	ids := []string{"docs/README.md", "docs/My Notes/two.md", "docs/caf\u00e9.md", "\u00c9t\u00e9/plan.md", "docs/plain.md"}
	var input strings.Builder
	for _, id := range ids {
		input.WriteString(record(id, "Harbor text of "+id) + "\n")
	}
	run.runInput(input.String(), false, "sync", "--source", "docs")
	found := func() int {
		_, report := run.run(false, "query", "--full", "--source", "docs", "harbor")
		return len(hits(report))
	}
	newPaths := func(report map[string]any) (paths []string) {
		for _, entry := range report["moved"].([]any) {
			paths = append(paths, entry.(map[string]any)["new_path"].(string))
		}
		slices.Sort(paths)
		return paths
	}
	for _, id := range ids[:4] {
		_, hid := run.run(false, "hide", "--source", "docs", id)
		if got := newPaths(hid); !slices.Equal(got, []string{"hidden/" + id}) {
			t.Fatalf("hide %q = %v", id, got)
		}
	}
	if got := found(); got != 1 {
		t.Fatalf("documents found after hide = %d, want 1", got)
	}
	run.run(false, "verify")

	// Moving an item back to its own ID unhides it.
	for _, id := range ids[:4] {
		run.run(false, "move", "--source", "docs", "--item", id, "--to", id)
	}
	if got := found(); got != len(ids) {
		t.Fatalf("documents found after unhide = %d, want %d", got, len(ids))
	}

	_, hid := run.run(false, "hide", "--source", "docs", "--prefix", "docs/")
	if got := newPaths(hid); len(got) != 4 {
		t.Fatalf("hide docs/ = %v, want 4 items", got)
	}
	_, hid = run.run(false, "hide", "--source", "docs", "--prefix", "\u00c9t\u00e9/")
	if got := newPaths(hid); !slices.Equal(got, []string{"hidden/\u00c9t\u00e9/plan.md"}) {
		t.Fatalf("hide accented prefix = %v", got)
	}
	_, moved := run.run(false, "move", "--source", "docs", "--prefix", "hidden/docs/", "--to", "shelf/")
	want := []string{"shelf/My Notes/two.md", "shelf/README.md", "shelf/caf\u00e9.md", "shelf/plain.md"}
	if got := newPaths(moved); !slices.Equal(got, want) {
		t.Fatalf("prefix move = %v, want %v", got, want)
	}
	// A destination the user makes up still has to be a valid path.
	for _, to := range []string{"Shelf/README.md", "docs/plain.md/", "docs/Other.md"} {
		run.run(true, "move", "--source", "docs", "--item", "docs/README.md", "--to", to)
	}
	run.run(true, "move", "--source", "docs", "--prefix", "shelf/", "--to", "Shelf/")
	run.run(true, "hide", "--source", "docs", "--prefix", "/")
	run.run(false, "verify")
}

// The documented stats | awk | hide pipeline works for any item ID.
func TestHideReadsIDsAsStatsPrintsThem(t *testing.T) {
	run, _ := setup(t)
	ids := []string{"my file.md", "50%25.md", "ok.md"}
	var input, piped strings.Builder
	for _, id := range ids {
		input.WriteString(record(id, "Harbor text of "+id) + "\n")
	}
	run.runInput(input.String(), false, "sync", "--source", "docs")
	_, stats, _ := run.runExit("stats")
	for line := range strings.Lines(stats) {
		piped.WriteString(strings.Fields(line)[6] + "\n")
	}
	if _, hid := run.runInput(piped.String(), false, "hide", "--source", "docs", "-"); len(hid["moved"].([]any)) != len(ids) {
		t.Fatalf("hide moved %v, want %d items", hid, len(ids))
	}
}

// A failure names the ID and says that the ones before it are done.
func TestHideNamesTheFailingID(t *testing.T) {
	run, _ := setup(t)
	run.runInput(record("ok.md", "Harbor text.")+"\n", false, "sync", "--source", "docs")
	stderr, _ := run.run(true, "hide", "--source", "docs", "ok.md", "nosuch")
	if !strings.Contains(stderr, `hide "nosuch"`) || !strings.Contains(stderr, "1 in all, are hidden") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// The help shows move <dir> before its options; both orders work.
func TestMoveTakesTheDirectoryFirstOrLast(t *testing.T) {
	run, root := setup(t)
	writeFile(t, root, "a.txt", "Harbor text.")
	run.run(false, "sync", root)
	for _, args := range [][]string{
		{"move", root, "--item", "a.txt", "--to", "b.txt"},
		{"move", "--item", "a.txt", "--to", "c.txt", root},
	} {
		if _, moved := run.run(false, args...); len(moved["moved"].([]any)) != 1 {
			t.Fatalf("%v moved %v", args[1:], moved)
		}
	}
}
