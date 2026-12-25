package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/gate"
)

func output(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(t.Context(), append([]string{"replay"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestSuite(t *testing.T) {
	for _, format := range []string{"json", "markdown"} {
		first := output(t, "--no-latency", "--format", format)
		if again := output(t, "--no-latency", "--format", format); again != first {
			t.Errorf("two runs differ:\n%s\n%s", first, again)
		}
	}

	report, err := replay(t.Context(), options{noLatency: true})
	if err != nil {
		t.Fatal(err)
	}
	arms := map[string]*Arm{}
	for _, arm := range report.Arms {
		arms[arm.Name] = arm
		if arm.BackgroundLLMTokens != 0 || arm.Errors != 0 || arm.Calls != report.Calls {
			t.Errorf("%s: %+v", arm.Name, arm)
		}
	}
	if pull := arms[armPull]; pull.Injections != 0 || *pull.Rescued != 0 {
		t.Errorf("pull_only = %+v", pull)
	}
	if push := arms[armPush]; push.TriggerRate >= 0.05 || *push.Rescued != *push.RescuePoints || *push.FalseInterruptions != 0 {
		t.Errorf("deterministic_push = %+v", push)
	}
	if always := arms[armAlways]; always.Injections <= arms[armPush].Injections || *always.FalseInterruptions == 0 {
		t.Errorf("always_inject = %+v", always)
	}

	// Per scenario: everything the gate injected or silenced after a query.
	want := map[string][]string{
		"01-recurring-error":   {"INJECTED failure frob"},
		"02-conflicting-notes": {"INJECTED context tide-new,tide-old"},
		"03-already-read":      {"SUPPRESSED shadowed export-limit"},
		"04-after-compaction":  {"INJECTED failure tide", "INJECTED compact tide"},
	}
	texts := map[string][]string{}
	for _, s := range report.Scenarios {
		var got []string
		for _, e := range s.Arms[armPush] {
			if e.Action == gate.Injected {
				texts[s.Name] = append(texts[s.Name], e.Text)
			}
			// The noise session may look and stay silent; it must not speak.
			if s.Name == "05-noise" && e.Action != gate.Injected {
				continue
			}
			got = append(got, e.Action+" "+e.Reason+" "+strings.Join(e.Notes, ","))
		}
		if !slices.Equal(got, want[s.Name]) {
			t.Errorf("%s = %q, want %q", s.Name, got, want[s.Name])
		}
	}
	if len(report.Scenarios) != 5 {
		t.Fatalf("%d scenarios", len(report.Scenarios))
	}
	conflict := strings.Join(texts["02-conflicting-notes"], "")
	newer, older := strings.Index(conflict, "runbooks/charting"), strings.Index(conflict, "ops/tidewatch")
	if !strings.HasPrefix(conflict, "Conflicting memory: 2 unreconciled notes") || newer < 0 || older < newer {
		t.Errorf("conflict text = %q", conflict)
	}
}

// The note of the already-read scenario stays silent only because of the read.
func TestReadIsWhatShadows(t *testing.T) {
	sessions, notes, err := readFixtures()
	if err != nil {
		t.Fatal(err)
	}
	store, _, items, err := seed(t.Context(), t.TempDir(), notes)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state, err := gate.OpenState(t.Context(), filepath.Join(t.TempDir(), "state.sqlite"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	g := &gate.Gate{State: state, Recaller: store, Config: gate.DefaultConfig(), Now: time.Now}
	s := sessions[slices.IndexFunc(sessions, func(s session) bool { return s.name == "03-already-read" })]
	var injected []string
	for _, st := range s.steps {
		if st.event.ToolName == "Read" && strings.Contains(string(st.event.ToolInput), "export-limits.md") {
			continue
		}
		decision, err := g.Decide(t.Context(), st.event)
		if err != nil {
			t.Fatal(err)
		}
		if decision.Action == gate.Injected {
			for _, item := range decision.Items {
				injected = append(injected, item.ItemID)
			}
		}
	}
	if !slices.Equal(injected, []string{items["export-limit"]}) {
		t.Errorf("injected %q", injected)
	}
}

func TestTranscriptsStayPrivate(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "mousa")
	if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/mousa").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	home, temp, dir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", temp)

	const marker = "zzquarry"
	secret := "ghp_" + "FAKETESTTOKENNOTAKEY"
	failed := "error: " + marker + " ledger index is stale in module harbor"
	write := func(name string, age time.Duration, rows ...string) {
		t.Helper()
		path := filepath.Join(dir, "project-"+marker, name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	id := 0
	call := func(command, result string, isError bool) []string {
		id++
		use, _ := json.Marshal(map[string]any{"type": "assistant", "sessionId": "session-" + marker, "cwd": "/w/" + marker,
			"timestamp": "2026-01-05T09:00:00Z", "message": map[string]any{"content": []any{
				map[string]any{"type": "tool_use", "id": fmt.Sprintf("t%d", id), "name": "Bash", "input": map[string]string{"command": command}}}}})
		done, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprintf("t%d", id), "is_error": isError, "content": result}}}})
		return []string{string(use), string(done)}
	}
	fail := func() []string {
		return call("ledger sync --token="+secret+" "+marker, "Exit code 1\n"+secret+"\n"+failed, true)
	}
	fix := func() []string { return call("ledger sync --reindex "+marker, secret, false) }
	for _, name := range []string{"old-a", "old-b"} {
		write(name, 48*time.Hour, slices.Concat(fail(), fix())...)
	}
	summary := `{"type":"user","sessionId":"session-` + marker + `","isCompactSummary":true,"message":{"content":"` + marker + " " + secret + `"}}`
	newest := slices.Concat(call("cat notes/"+marker, secret, false), fail(), []string{summary}, fix())
	write("new", time.Hour, newest...)

	out := filepath.Join(t.TempDir(), "report.json")
	output(t, "--transcripts", dir, "--max-sessions", "1", "--hook-binary", binary, "--format", "json", "--out", out)
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	markdown := output(t, "--transcripts", dir, "--max-sessions", "1", "--hook-binary", binary)
	for _, text := range []string{string(data), markdown} {
		if strings.Contains(text, marker) || strings.Contains(text, secret) || strings.Contains(text, "stale") || strings.Contains(text, "ledger") {
			t.Errorf("private text in the report:\n%s", text)
		}
	}
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	push := report.Arms[2]
	if report.Sessions != 1 || report.Calls != 3 || report.Compactions != 1 || report.Scenarios != nil ||
		!strings.HasPrefix(report.Seeding, "1 patterns mined from 2 transcript files older") {
		t.Errorf("report = %s", data)
	}
	// The failure finds the mined note and the compaction restores it.
	if push.Injections != 2 || push.Recall != nil || push.FalseInterruptionRate != nil || report.Latency.Process.Injections != 2 {
		t.Errorf("deterministic_push = %+v, latency %+v", push, report.Latency)
	}
	if !strings.Contains(markdown, "n/a") {
		t.Errorf("markdown = %s", markdown)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("temporary files left: %v %v", left, err)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Errorf("files written to the home directory: %v %v", left, err)
	}

	var sink bytes.Buffer
	err = run(t.Context(), []string{"replay", "--transcripts", filepath.Join(dir, "missing-"+marker)}, &sink)
	if err == nil || strings.Contains(err.Error(), marker) || sink.Len() != 0 {
		t.Errorf("missing directory: %v %q", err, sink.String())
	}
}
