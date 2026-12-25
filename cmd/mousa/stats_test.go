package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestStats checks the per-item lines agents filter with awk: read and
// write counts, state, source, note ID for notes and path.
func TestStats(t *testing.T) {
	run, _ := setup(t)
	_, kept := run.run(false, "remember", "--source", "notes", "--path", "keep", "Kept juniper note.")
	_, old := run.run(false, "remember", "--source", "notes", "--path", "old", "Old juniper note.")
	run.run(false, "remember", "--source", "notes", "--supersedes", old["id"].(string), "--path", "new", "New larch note.")
	run.runInput(record("plan", "Juniper plan.")+"\n"+record("gone", "Gone document.")+"\n", false, "sync", "--source", "docs")
	run.runInput(record("plan", "Juniper plan revised.")+"\n"+`{"id":"gone","deleted":true}`+"\n", false, "sync", "--source", "docs")
	run.run(false, "query", "--source", "docs", "juniper")
	run.run(false, "query", "--source", "docs", "juniper")

	out, err := exec.Command(run.binary, "-store", run.store, "stats").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ // path -> "reads writes state source id"
		"keep": "0 1 live notes " + kept["id"].(string),
		"old":  "0 1 superseded notes " + old["id"].(string),
		"plan": "2 2 live docs plan",
		"gone": "0 1 retired docs gone",
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 5 {
		t.Fatalf("stats lines: %q", out)
	}
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) != 8 {
			t.Fatalf("stats line %q", line)
		}
		if w, ok := want[f[7]]; ok && w != strings.Join([]string{f[0], f[2], f[4], f[5], f[6]}, " ") {
			t.Fatalf("stats line %q, want %q", line, w)
		}
		if f[2] != "0" && f[3] == "0" || f[0] != "0" && f[1] == "0" {
			t.Fatalf("stats line %q has a count without a time", line)
		}
	}

	endpoint, writerToken, _ := readLogDaemon(t, run)
	code, served, stderr := runEndpoint(t, endpoint, writerToken, "", "stats")
	if code != 0 {
		t.Fatalf("served stats: %d %s", code, stderr)
	}
	if served != string(out) {
		t.Fatalf("served stats differ from local:\nlocal:\n%s\nserved:\n%s", out, served)
	}
}

func TestServedLongLineListsMatchLocal(t *testing.T) {
	run, _ := setup(t)
	var input strings.Builder
	suffix := strings.Repeat("a", 4090)
	for i := range 2100 {
		fmt.Fprintln(&input, record(fmt.Sprintf("%06d%s", i, suffix), "Sample text."))
	}
	run.runInput(input.String(), false, "sync", "--source", "docs")
	endpoint, writerToken, _ := readLogDaemon(t, run)
	for _, args := range [][]string{{"stats"}, {"changes", "--activity", "--plain", "--since", "0"}} {
		t.Run(args[0], func(t *testing.T) {
			_, local, _ := run.runExit(args...)
			if len(local) <= nativeMaxResponseBytes {
				t.Fatalf("local output is %d bytes, fixture must exceed the JSON response limit", len(local))
			}
			code, served, stderr := runEndpoint(t, endpoint, writerToken, "", args...)
			if code != 0 || served != local {
				t.Fatalf("served result: status %d, %d bytes, want %d bytes; stderr: %s", code, len(served), len(local), stderr)
			}
		})
	}
}

// A read with a very long reason breaks neither the log nor stats, and stats
// reads a log that already holds such a line.
func TestStatsReadsLongReasons(t *testing.T) {
	run, _ := setup(t)
	run.runInput(record("plan", "Juniper plan.")+"\n", false, "sync", "--source", "docs")
	long := strings.Repeat("\u00e9", 40000)
	run.run(false, "query", "--source", "docs", "--why", long, "juniper")
	logs, err := filepath.Glob(filepath.Join(filepath.Dir(run.store), "reads-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("read logs %v, %v", logs, err)
	}
	log, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(log) > 2000 {
		t.Errorf("one read logged %d bytes", len(log))
	}
	if err := os.WriteFile(logs[0], append(log, "1700000000 agent plan "+long+"\n1700000001 agent plan last"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := run.runExit("stats"); code != 0 || !strings.HasPrefix(out, "3 ") {
		t.Fatalf("stats: %d %q %s", code, out, stderr)
	}
}
