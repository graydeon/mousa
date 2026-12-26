package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/cue"
)

// hookRun calls the built binary as Claude Code does, with its own hook
// directory. The long timeout keeps a loaded test machine out of the results.
type hookRun struct {
	testRun
	dir  string
	args []string
	env  []string
}

func newHookRun(t *testing.T) hookRun {
	run, _ := setup(t)
	run.run(false, "sync", "--source", "bootstrap")
	run.run(false, "collection", "create", "recall")
	return hookRun{testRun: run, dir: t.TempDir(), args: []string{"-store", run.store}}
}

func (h hookRun) remember(path, text string) {
	h.t.Helper()
	h.run(false, "remember", "--source", "memory", "--path", path, text)
	h.run(false, "collection", "add", "--source", "memory", "recall")
}

func (h hookRun) hook(event, timeout string, stdin []byte) string {
	h.t.Helper()
	cmd := exec.Command(h.binary, append(h.args, "hook", "--event", event, "--timeout", timeout)...)
	cmd.Env = append(os.Environ(), append([]string{"MOUSA_HOOK_DIR=" + h.dir}, h.env...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stderr.Len() != 0 {
		h.t.Errorf("hook failed: %v\n%s", err, stderr.String())
	}
	return stdout.String()
}

func (h hookRun) log() string {
	h.t.Helper()
	names, _ := filepath.Glob(filepath.Join(h.dir, "hooks-*.log"))
	var all strings.Builder
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			h.t.Fatal(err)
		}
		all.Write(data)
	}
	return all.String()
}

func hookEvent(session, command, failure string) []byte {
	event := map[string]any{"session_id": session, "cwd": "/w/app", "tool_name": "Bash", "tool_input": map[string]string{"command": command}}
	if failure != "" {
		event["error"] = "Exit code 1\n" + failure
	} else {
		event["tool_response"] = map[string]any{"stdout": "ok", "stderr": "", "interrupted": false}
	}
	data, _ := json.Marshal(event)
	return data
}

const hookFailure = "main.go:12:3: undefined: frobHandler in tidewatch"

func gotcha() string {
	return "Error: " + cue.Signature(hookFailure) + "\nCommand: go build\nFix: edit internal/frob.go\nSeen: 3 times, last 2026-01-01T00:00:00Z, session other"
}

func injectedContext(t *testing.T, event, out string) string {
	t.Helper()
	var reply map[string]map[string]string
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply["hookSpecificOutput"]["hookEventName"] != event {
		t.Fatalf("hook printed %q: %v", out, err)
	}
	return reply["hookSpecificOutput"]["additionalContext"]
}

func TestHookInjectsRecurringError(t *testing.T) {
	h := newHookRun(t)
	h.remember("gotchas/0123456789ab", gotcha())
	for _, command := range []string{"ls", "git status", "go test ./..."} {
		if out := h.hook(cue.PostToolUse, "10s", hookEvent("s one", command, "")); out != "" {
			t.Errorf("%q printed %q", command, out)
		}
	}
	if log := h.log(); log != "" {
		t.Errorf("calls without a cue were logged: %q", log)
	}
	text := injectedContext(t, cue.PostToolUseFailure, h.hook(cue.PostToolUseFailure, "10s", hookEvent("s one", "go build", hookFailure)))
	if !strings.Contains(text, "gotchas/0123456789ab") || !strings.Contains(text, "edit internal/frob.go") || len(text) > 400 {
		t.Errorf("context = %q", text)
	}
	fields := strings.Fields(h.log())
	if len(fields) != 6 || fields[1] != "s%20one" || fields[2] != cue.PostToolUseFailure || fields[3] != "INJECTED" || fields[4] != "failure" {
		t.Fatalf("log = %q", h.log())
	}
	reads, _ := filepath.Glob(filepath.Join(filepath.Dir(h.store), "reads-*.log"))
	if len(reads) != 1 {
		t.Fatalf("read logs = %v", reads)
	}
	if data, _ := os.ReadFile(reads[0]); !strings.Contains(string(data), " "+fields[5]+" hook\n") {
		t.Errorf("read log = %q", data)
	}
	compact := h.hook(cue.SessionStartCompact, "10s", []byte(`{"session_id":"s one","source":"compact"}`))
	if strings.HasPrefix(compact, "{") || !strings.Contains(compact, "gotchas/0123456789ab") || !strings.Contains(compact, "undefined: frobHandler") {
		t.Errorf("compact = %q", compact)
	}
	if out := h.hook(cue.SessionStartCompact, "10s", []byte(`{"session_id":"fresh","source":"compact"}`)); out != "" {
		t.Errorf("a new session restored %q", out)
	}
}

func TestHookStaysSilent(t *testing.T) {
	h := newHookRun(t)
	h.remember("notes/other", "The undefined behaviour of main.go in another project was a generic failure.")
	big, err := json.Marshal(map[string]any{"session_id": "s", "tool_name": "Bash", "tool_input": map[string]string{"command": "ls"},
		"tool_response": map[string]string{"stdout": strings.Repeat("a \"line\"\n", 5<<20/9)}})
	if err != nil {
		t.Fatal(err)
	}
	for name, stdin := range map[string][]byte{
		"empty": nil, "malformed": []byte(`{"session_id":`), "array": []byte(`[]`), "5 MB": big,
		"oversized": bytes.Repeat([]byte(" "), cue.MaxPayloadBytes+1<<20), "wrong topic": hookEvent("s", "go build", hookFailure),
	} {
		if out := h.hook(cue.PostToolUseFailure, "10s", stdin); out != "" {
			t.Errorf("%s printed %q", name, out)
		}
	}
	if out := h.hook("Stop", "10s", hookEvent("s", "go build", hookFailure)); out != "" {
		t.Errorf("unknown event printed %q", out)
	}
	if log := h.log(); strings.Count(log, "\n") != 1 || !strings.Contains(log, "SUPPRESSED below_threshold -") {
		t.Errorf("log = %q", log)
	}
}

func TestHookWithoutMemory(t *testing.T) {
	h := newHookRun(t)
	failed := hookEvent("s", "go build", hookFailure)
	h.args = nil
	if out := h.hook(cue.PostToolUseFailure, "10s", failed); out != "" || h.log() != "" {
		t.Errorf("no store: %q, log %q", out, h.log())
	}
	missing := filepath.Join(t.TempDir(), "none.sqlite")
	h.args = []string{"-store", missing}
	if out := h.hook(cue.PostToolUseFailure, "10s", failed); out != "" || !strings.Contains(h.log(), "SUPPRESSED error -") {
		t.Errorf("missing store: %q, log %q", out, h.log())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the hook created the store: %v", err)
	}
}

func TestHookDeadline(t *testing.T) {
	h := newHookRun(t)
	h.remember("gotchas/0123456789ab", gotcha())
	failed := hookEvent("s", "go build", hookFailure)
	lock := func(path string) {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		for _, statement := range []string{"PRAGMA locking_mode=EXCLUSIVE", "BEGIN EXCLUSIVE", "CREATE TABLE IF NOT EXISTS locked (x)"} {
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	silent := func(name string) {
		t.Helper()
		start := time.Now()
		out := h.hook(cue.PostToolUseFailure, "300ms", failed)
		if took := time.Since(start); out != "" || took > 3*time.Second {
			t.Errorf("%s: printed %q after %v", name, out, took)
		}
		if log := h.log(); !strings.Contains(log, "SUPPRESSED error -") && !strings.Contains(log, "SUPPRESSED timeout -") {
			t.Errorf("%s: log = %q", name, log)
		}
	}
	lock(filepath.Join(h.dir, hookStateFile))
	silent("locked state")
	h.dir = t.TempDir()
	lock(h.store)
	silent("locked store")

	// A writer that never closes stdin cannot hold the hook.
	cmd := exec.Command(h.binary, "-store", h.store, "hook", "--event", cue.PostToolUse, "--timeout", "100ms")
	cmd.Env = append(os.Environ(), "MOUSA_HOOK_DIR="+h.dir)
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if out, err := cmd.Output(); err != nil || len(out) != 0 || time.Since(start) > 3*time.Second {
		t.Errorf("open stdin: %q, %v after %v", out, err, time.Since(start))
	}
}

func TestHookParallelDuplicatesInjectOnce(t *testing.T) {
	h := newHookRun(t)
	h.remember("gotchas/0123456789ab", gotcha())
	var wg sync.WaitGroup
	outputs := make([]string, 20)
	for i := range outputs {
		wg.Go(func() { outputs[i] = h.hook(cue.PostToolUseFailure, "20s", hookEvent("s", "go build", hookFailure)) })
	}
	wg.Wait()
	injected := 0
	for _, out := range outputs {
		if out != "" {
			injected++
		}
	}
	if injected != 1 || strings.Count(h.log(), "INJECTED") != 1 || strings.Count(h.log(), "\n") != 20 {
		t.Errorf("injected %d times, log:\n%s", injected, h.log())
	}
}

func TestHookShowsConflictNewestFirst(t *testing.T) {
	h := newHookRun(t)
	h.remember("notes/a", "main.go frobHandler of tidewatch comes from make generate")
	h.remember("notes/b", "main.go frobHandler of tidewatch was removed, delete the call")
	text := injectedContext(t, cue.PostToolUseFailure, h.hook(cue.PostToolUseFailure, "10s", hookEvent("s", "go build", hookFailure)))
	a, b := strings.Index(text, "notes/a"), strings.Index(text, "notes/b")
	if !strings.HasPrefix(text, "Conflicting memory: 2 unreconciled") || b < 0 || a < b || len(text) > 400 {
		t.Errorf("context = %q", text)
	}
}

func TestHookServedStore(t *testing.T) {
	h := newHookRun(t)
	h.remember("gotchas/0123456789ab", gotcha())
	token := rand.Text()
	principals := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(principals, fmt.Appendf(nil, `{"principals":[{"id":"agent","token_sha256":%q}]}`, tokenHash(token)), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon := startDaemon(t, h.store, principals)
	directory := t.TempDir()
	ran := filepath.Join(directory, "ran")
	config, _ := json.Marshal(map[string]any{"endpoint": daemon.url, "token_command": []string{"touch", ran}})
	writeFile(t, directory, "client.json", string(config))
	h.args, h.env = nil, []string{"MOUSA_CONFIG=" + filepath.Join(directory, "client.json")}
	if out := h.hook(cue.PostToolUseFailure, "10s", hookEvent("s", "go build", hookFailure)); out != "" || !strings.Contains(h.log(), "SUPPRESSED error") {
		t.Errorf("without a token: %q, log %q", out, h.log())
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Errorf("the hook ran token_command: %v", err)
	}
	h.env = append(h.env, "MOUSA_TOKEN="+token)
	text := injectedContext(t, cue.PostToolUseFailure, h.hook(cue.PostToolUseFailure, "10s", hookEvent("s", "go build", hookFailure)))
	if !strings.Contains(text, "gotchas/0123456789ab") {
		t.Errorf("context = %q", text)
	}
}

// Codex sends the bare output of a command in PostToolUse, and Grok an object
// with the exit code under its own tool name.
func TestHookOtherAgents(t *testing.T) {
	h := newHookRun(t)
	h.remember("gotchas/0123456789ab", gotcha())
	for session, response := range map[string]any{
		"codex": hookFailure + "\n",
		"grok":  map[string]any{"type": "Bash", "exit_code": 1, "output_for_prompt": hookFailure},
	} {
		tool := "Bash"
		if session == "grok" {
			tool = "run_terminal_command"
		}
		event, _ := json.Marshal(map[string]any{"session_id": session, "cwd": "/w/app", "hook_event_name": cue.PostToolUse,
			"tool_name": tool, "tool_input": map[string]string{"command": "go build"}, "tool_response": response})
		if text := injectedContext(t, cue.PostToolUse, h.hook(cue.PostToolUse, "10s", event)); !strings.Contains(text, "edit internal/frob.go") {
			t.Errorf("%s: context = %q", session, text)
		}
	}
}
