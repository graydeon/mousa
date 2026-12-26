package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// transcript builds one synthetic Claude Code session file.
type transcript struct {
	session string
	calls   int
	rows    bytes.Buffer
}

func (s *transcript) row(kind string, block map[string]any) {
	line, err := json.Marshal(map[string]any{"type": kind, "sessionId": s.session, "cwd": "/work/demo",
		"timestamp": time.Date(2026, 1, 2, 3, 0, s.calls, 0, time.UTC).Format(time.RFC3339),
		"message":   map[string]any{"content": []any{block}}})
	if err != nil {
		panic(err)
	}
	s.rows.Write(append(line, '\n'))
}

func (s *transcript) call(tool string, input map[string]any, output string, failed bool) {
	s.calls++
	id := fmt.Sprintf("%s-%d", s.session, s.calls)
	s.row("assistant", map[string]any{"type": "tool_use", "id": id, "name": tool, "input": input})
	s.row("user", map[string]any{"type": "tool_result", "tool_use_id": id, "content": output, "is_error": failed})
}

func (s *transcript) bash(command, output string, failed bool) {
	s.call("Bash", map[string]any{"command": command}, output, failed)
}

func (s *transcript) write(t *testing.T, claudeDir string) {
	t.Helper()
	writeFile(t, claudeDir, "projects/-work-demo/"+s.session+".jsonl", s.rows.String())
}

const (
	portError = "Exit code 1\nstarting\nError: listen tcp :8080: bind: address already in use"
	portFix   = "go run ./cmd/tidewatch --listen :9090"
)

// recurring writes two sessions that hit and fix the same error.
func recurring(t *testing.T, claudeDir string) {
	t.Helper()
	for _, name := range []string{"session-a", "session-b"} {
		s := &transcript{session: name}
		s.bash("go run ./cmd/tidewatch", portError, true)
		s.call("Read", map[string]any{"file_path": "/work/demo/main.go"}, "package main", false)
		s.bash(portFix, "listening", false)
		s.write(t, claudeDir)
	}
}

// home isolates a test from every real configuration, store and transcript.
func home(t *testing.T) (dir, claudeDir string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return dir, filepath.Join(dir, ".claude")
}

func mousaCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(cliBinary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

func mustCLI(t *testing.T, args ...string) string {
	t.Helper()
	code, stdout, stderr := mousaCLI(t, args...)
	if code != 0 {
		t.Fatalf("mousa %v exited %d: %s%s", args, code, stdout, stderr)
	}
	return stdout
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func memoryNotes(t *testing.T) []string {
	t.Helper()
	var texts []string
	for line := range strings.Lines(mustCLI(t, "notes", "export", "--source", "memory")) {
		var note struct {
			Text string `json:"text"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal([]byte(line), &note); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(note.Path, "gotchas/") || len(note.Path) != len("gotchas/")+12 {
			t.Fatalf("note path = %q", note.Path)
		}
		texts = append(texts, note.Text)
	}
	return texts
}

func TestInitStoresRecurringFixOnceAndSupersedesChanges(t *testing.T) {
	dir, claudeDir := home(t)
	recurring(t, claudeDir)
	out := mustCLI(t, "init")
	for _, want := range []string{"sessions scanned: 2", "1 found, 1 new, 0 updated", "hooks: installed", "next: mousa doctor"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "8080") || strings.Contains(out, dir) {
		t.Fatalf("summary carries private text:\n%s", out)
	}
	store := filepath.Join(dir, "data", "mousa", "mousa.sqlite")
	config := filepath.Join(dir, "config", "mousa", "client.json")
	if got := readFile(t, config); got != fmt.Sprintf("{\"store\":%q}\n", store) {
		t.Fatalf("config = %s", got)
	}
	want := "Error: Error: listen tcp :8080: bind: address already in use\nCommand: go run\nFix: " + portFix +
		"\nSeen: 2 times, last 2026-01-02T03:00:01Z, session session-b\n"
	if got := memoryNotes(t); len(got) != 1 || got[0] != want {
		t.Fatalf("notes = %q, want %q", got, want)
	}
	// The collection the hook queries finds it.
	if found := mustCLI(t, "query", "--collection", "recall", "--plain", "address already in use"); !strings.Contains(found, portFix) {
		t.Fatalf("recall = %s", found)
	}

	if out = mustCLI(t, "init"); !strings.Contains(out, "1 found, 0 new, 0 updated, 1 unchanged") ||
		!strings.Contains(out, "hooks: already installed") || len(memoryNotes(t)) != 1 {
		t.Fatalf("rerun:\n%s", out)
	}

	third := &transcript{session: "session-c"}
	third.bash("go run ./cmd/tidewatch", portError, true)
	third.bash(portFix, "listening", false)
	third.write(t, claudeDir)
	if out = mustCLI(t, "init"); !strings.Contains(out, "0 new, 1 updated") {
		t.Fatalf("changed pattern:\n%s", out)
	}
	stats := mustCLI(t, "stats")
	if strings.Count(stats, " superseded ") != 1 || strings.Count(stats, " live ") != 1 {
		t.Fatalf("stats after supersede:\n%s", stats)
	}

	// A hidden note is the user's removal; init does not bring it back.
	mustCLI(t, "hide", "--source", "memory", "--prefix", "gotchas/")
	third.bash("go run ./cmd/tidewatch", portError, true)
	third.bash(portFix, "listening", false)
	third.write(t, claudeDir)
	if out = mustCLI(t, "init"); !strings.Contains(out, "0 new, 0 updated, 0 unchanged, 1 hidden") {
		t.Fatalf("hidden pattern:\n%s", out)
	}
}

func TestInitKeepsExistingClientConfig(t *testing.T) {
	dir, claudeDir := home(t)
	recurring(t, claudeDir)
	config := filepath.Join(dir, "config", "mousa", "client.json")
	store := filepath.Join(dir, "elsewhere", "notes.sqlite")
	for _, content := range []string{fmt.Sprintf("{ \"store\": %q }", store), "{}"} {
		writeFile(t, dir, "config/mousa/client.json", content)
		mustCLI(t, "init", "--no-hooks")
		if got := readFile(t, config); got != content {
			t.Fatalf("config rewritten: %s", got)
		}
	}
	for _, path := range []string{store, filepath.Join(dir, "data", "mousa", "mousa.sqlite")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("--no-hooks wrote settings.json")
	}
}

func TestInitSkipsOneOffsNoiseAndSecrets(t *testing.T) {
	dir, claudeDir := home(t)
	secret := "ghp_" + "FAKETESTTOKENNOTAKEY"
	password := "hunter2" + "hunter2"
	for _, name := range []string{"one", "two"} {
		s := &transcript{session: name}
		// The error itself names a secret.
		s.bash("tidewatch push", "Exit code 1\nerror: token "+secret+" was rejected by the server", true)
		s.bash("tidewatch push --retry", "ok", false)
		// The fix carries one.
		s.bash("tidewatch deploy", "Exit code 2\nerror: deploy needs a password", true)
		s.bash("tidewatch deploy --password "+password, "deployed", false)
		// Ordinary non-errors.
		s.bash("grep -r needle .", "Exit code 1\n", true)
		s.bash("grep -r pin .", "match", false)
		// Flaky: the same command passes with nothing edited.
		s.bash("make check", "Exit code 2\nerror: connection refused by peer", true)
		s.bash("make check", "ok", false)
		// A rejection is not a failed command.
		s.bash("rm build", "The user doesn't want to proceed with this tool use.", true)
		s.bash("rm -f build", "", false)
		// A test failure fixed by editing code is not reusable.
		s.bash("go test ./...", "Exit code 1\n--- FAIL: TestPort (0.00s)", true)
		s.call("Edit", map[string]any{"file_path": "/work/demo/port_test.go"}, "ok", false)
		s.bash("go test ./...", "ok", false)
		// An edit of the file the error names is.
		s.bash("tidewatch check", "Exit code 1\nerror: missing field name in tidewatch.toml", true)
		s.call("Edit", map[string]any{"file_path": "/work/demo/conf/tidewatch.toml"}, "ok", false)
		s.bash("tidewatch check", "ok", false)
		// Seen only once.
		if name == "one" {
			s.bash("npm run build", "Exit code 1\nerror: cannot find module left-pad", true)
			s.bash("npm run build:all", "ok", false)
		}
		s.write(t, claudeDir)
		// A resumed session repeats rows; that is not a second sighting.
		if name == "one" {
			writeFile(t, claudeDir, "projects/-work-demo/copy.jsonl", s.rows.String())
		}
	}
	out := mustCLI(t, "init", "--no-hooks")
	notes := strings.Join(memoryNotes(t), "")
	if !strings.Contains(out, "2 found, 2 new") ||
		!strings.Contains(notes, "Fix: edit conf/tidewatch.toml\n") ||
		!strings.Contains(notes, "Fix: tidewatch deploy --password [REDACTED:assignment]\n") {
		t.Fatalf("%s\n%s", out, notes)
	}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.HasPrefix(path, claudeDir) {
			return err
		}
		if data := readFile(t, path); strings.Contains(data, secret) || strings.Contains(data, password) {
			t.Errorf("a secret reached %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInitWritesToServedStore(t *testing.T) {
	dir, claudeDir := home(t)
	recurring(t, claudeDir)
	run := testRun{t: t, binary: cliBinary, store: filepath.Join(dir, "served.sqlite")}
	initStore(t, run)
	serveConfig := filepath.Join(dir, "serve.json")
	tokenFile := filepath.Join(dir, "token")
	mustCLI(t, "-store", run.store, "agent", "add", "tester", "--config", serveConfig, "--token-file", tokenFile)
	daemon := startDaemon(t, run.store, serveConfig)
	config := fmt.Sprintf("{\"endpoint\":%q,\"token_file\":%q}", daemon.url, tokenFile)
	writeFile(t, dir, "config/mousa/client.json", config)

	if out := mustCLI(t, "init"); !strings.Contains(out, "1 new") || !strings.Contains(out, "memory: served store") {
		t.Fatalf("first:\n%s", out)
	}
	if out := mustCLI(t, "init"); !strings.Contains(out, "0 new, 0 updated, 1 unchanged") {
		t.Fatalf("rerun:\n%s", out)
	}
	third := &transcript{session: "session-c"}
	third.bash("go run ./cmd/tidewatch", portError, true)
	third.bash(portFix, "listening", false)
	third.write(t, claudeDir)
	if out := mustCLI(t, "init"); !strings.Contains(out, "0 new, 1 updated") {
		t.Fatalf("changed:\n%s", out)
	}
	if got := readFile(t, filepath.Join(dir, "config", "mousa", "client.json")); got != config {
		t.Fatalf("config rewritten: %s", got)
	}
	if settings := readFile(t, filepath.Join(claudeDir, "settings.json")); strings.Count(settings, "--timeout 150ms") != 3 {
		t.Fatalf("served hooks lack the timeout:\n%s", settings)
	}
	// The served store has no recall collection; init leaves that to its owner.
	if out := mustCLI(t, "doctor"); !strings.Contains(out, "warn store served at") {
		t.Fatalf("doctor:\n%s", out)
	}
}

const userSettings = `{
  "zeta": 1.50,
  "model": "a<b>&c\u00e9",
  "hooks": {
    "PostToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "other-tool --flag 2>&1",
            "timeout": 1e1
          }
        ]
      }
    ],
    "PostCompact": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "mousa-notes hook --event PostCompact"
          }
        ]
      }
    ]
  },
  "alpha": {"big": 12345678901234567890}
}
`

func decoded(t *testing.T, text string) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return value
}

func backups(t *testing.T, claudeDir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(claudeDir, "settings.json.mousa-backup-*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestHooksInstallAndUninstallPreserveSettings(t *testing.T) {
	dir, claudeDir := home(t)
	// settings.json is a link, as dotfile managers leave it.
	writeFile(t, dir, "dotfiles/settings.json", userSettings)
	target := filepath.Join(dir, "dotfiles", "settings.json")
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(claudeDir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	mustCLI(t, "hooks", "install")
	installed := readFile(t, target)
	for _, keep := range []string{`"zeta": 1.50`, `"a<b>&c\u00e9"`, `"other-tool --flag 2>&1"`, `1e1`, `12345678901234567890`,
		"mousa-notes hook --event PostCompact",
		cliBinary + " hook --event PostToolUseFailure", cliBinary + " hook --event SessionStartCompact",
		`"matcher": "Bash|Edit|Write|Read"`, `"matcher": "compact"`, `"timeout": 5`} {
		if !strings.Contains(installed, keep) {
			t.Fatalf("installed settings lack %s:\n%s", keep, installed)
		}
	}
	if strings.Contains(installed, "--timeout") || strings.Index(installed, `"zeta"`) > strings.Index(installed, `"alpha"`) {
		t.Fatalf("unexpected timeout or key order:\n%s", installed)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", info, err)
	}
	if info, err = os.Stat(target); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v %v", info.Mode(), err)
	}
	if found := backups(t, claudeDir); len(found) != 1 || readFile(t, found[0]) != userSettings {
		t.Fatalf("backups = %v", found)
	}

	if out := mustCLI(t, "hooks", "install"); !strings.Contains(out, "unchanged") ||
		readFile(t, target) != installed || len(backups(t, claudeDir)) != 1 {
		t.Fatalf("second install wrote: %s", out)
	}

	// A stale entry from a moved binary is replaced, not doubled.
	writeFile(t, dir, "dotfiles/settings.json", strings.ReplaceAll(installed, cliBinary, "/old/place/mousa"))
	mustCLI(t, "hooks", "install")
	if got := readFile(t, target); !reflect.DeepEqual(decoded(t, got), decoded(t, installed)) {
		t.Fatalf("stale entries:\n%s", got)
	}

	mustCLI(t, "hooks", "uninstall")
	if got := readFile(t, target); !reflect.DeepEqual(decoded(t, got), decoded(t, userSettings)) {
		t.Fatalf("uninstall:\n%s", got)
	}
	count := len(backups(t, claudeDir))
	mustCLI(t, "hooks", "uninstall")
	if len(backups(t, claudeDir)) != count {
		t.Fatal("a no-op uninstall made a backup")
	}
}

func TestHooksFromNothingAndInvalidJSON(t *testing.T) {
	_, claudeDir := home(t)
	settings := filepath.Join(claudeDir, "settings.json")
	mustCLI(t, "hooks", "uninstall")
	if _, err := os.Stat(settings); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("uninstall created settings.json")
	}
	mustCLI(t, "hooks", "install")
	mustCLI(t, "hooks", "uninstall")
	if got := readFile(t, settings); got != "{}\n" {
		t.Fatalf("after uninstall: %q", got)
	}
	for _, bad := range []string{"{\"hooks\": {},}", "// note\n{}", "[]", "", `{"hooks":{"PostToolUse":{}}}`, `{"a":1,"a":2}`} {
		writeFile(t, claudeDir, "settings.json", bad)
		before := len(backups(t, claudeDir))
		code, _, stderr := mousaCLI(t, "hooks", "install")
		if code != 1 || !strings.Contains(stderr, "settings.json was not changed") {
			t.Fatalf("%q: exit %d %s", bad, code, stderr)
		}
		if readFile(t, settings) != bad || len(backups(t, claudeDir)) != before {
			t.Fatalf("%q was touched", bad)
		}
	}
}

func TestDoctor(t *testing.T) {
	dir, claudeDir := home(t)
	code, out, _ := mousaCLI(t, "doctor")
	if code != 1 || !strings.Contains(out, "fail store none configured") || !strings.Contains(out, "fail hooks") {
		t.Fatalf("before init: %d\n%s", code, out)
	}
	recurring(t, claudeDir)
	mustCLI(t, "init")
	out = mustCLI(t, "doctor")
	for _, want := range []string{"ok binary ", "commit test-commit", "ok store ", "ok hook-PostToolUseFailure ",
		"ok hook-PostToolUse ", "ok hook-SessionStartCompact ", " latency p50 "} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor lacks %q:\n%s", want, out)
		}
	}
	for line := range strings.Lines(out) {
		if state, _, _ := strings.Cut(line, " "); state != "ok" && state != "warn" {
			t.Fatalf("line %q", line)
		}
	}

	settings := filepath.Join(claudeDir, "settings.json")
	writeFile(t, claudeDir, "settings.json", strings.ReplaceAll(readFile(t, settings), cliBinary, "/gone/mousa"))
	if code, out, _ = mousaCLI(t, "doctor"); code != 1 || !strings.Contains(out, "not an executable: /gone/mousa") {
		t.Fatalf("missing binary: %d\n%s", code, out)
	}
	writeFile(t, dir, "data/mousa/mousa.sqlite", "not a database")
	if code, out, _ = mousaCLI(t, "doctor"); code != 1 || !strings.Contains(out, "fail store ") {
		t.Fatalf("broken store: %d\n%s", code, out)
	}
}

// The whole path: mine a transcript, install, then run the installed command as
// Claude Code would when the same error comes back in a new session.
func TestInstalledHookFindsMinedError(t *testing.T) {
	dir, claudeDir := home(t)
	// A home outside the temporary directory, whose paths are normalized away.
	const user = "/home/frob"
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("HOME", user)
	failure := "Exit code 1\nError: cannot open " + user + "/app/frob.lock: held by tidewatch"
	for _, name := range []string{"session-a", "session-b"} {
		s := &transcript{session: name}
		s.bash("frobctl start", failure, true)
		s.bash("frobctl unlock && frobctl start", "", false)
		s.bash("frobctl start --unlock", "started", false)
		s.write(t, claudeDir)
	}
	store := filepath.Join(dir, "my store", "notes.sqlite")
	mustCLI(t, "-store", store, "init")
	if out := mustCLI(t, "-store", store, "init"); !strings.Contains(out, "1 unchanged") || !strings.Contains(out, "already installed") {
		t.Fatalf("second init:\n%s", out)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string }
		}
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(claudeDir, "settings.json"))), &settings); err != nil {
		t.Fatal(err)
	}
	command := settings.Hooks["PostToolUseFailure"][0].Hooks[0].Command
	payload, _ := json.Marshal(map[string]any{"session_id": "new", "cwd": "/w", "tool_name": "Bash",
		"tool_input": map[string]string{"command": "frobctl start"}, "error": failure})
	hook := exec.Command("sh", "-c", command+" --timeout 10s")
	hook.Stdin = bytes.NewReader(payload)
	out, err := hook.Output()
	if err != nil || !strings.Contains(string(out), "This error is recorded in memory note gotchas/") {
		t.Fatalf("%s printed %q: %v", command, out, err)
	}
	if strings.Contains(string(out), user) {
		t.Errorf("the hook printed the home directory: %s", out)
	}
	mustCLI(t, "hooks", "uninstall")
	if got := readFile(t, filepath.Join(claudeDir, "settings.json")); strings.Contains(got, "mousa") {
		t.Errorf("after uninstall: %s", got)
	}
}

func TestHooksInstallOtherAgents(t *testing.T) {
	dir, _ := home(t)
	const theirs = `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"other-tool"}]}]}}` + "\n"
	writeFile(t, dir, "codex/hooks.json", theirs)
	out := mustCLI(t, "hooks", "install", "--agent", "codex", "--dir", filepath.Join(dir, "codex"))
	codex := readFile(t, filepath.Join(dir, "codex/hooks.json"))
	if !strings.Contains(codex, cliBinary+" hook --event PostToolUse") || !strings.Contains(codex, "other-tool") ||
		!strings.Contains(codex, `"Bash|apply_patch"`) || strings.Contains(codex, "SessionStart") || !strings.Contains(out, "/hooks") {
		t.Fatalf("codex: %s\n%s", out, codex)
	}
	mustCLI(t, "hooks", "uninstall", "--agent", "codex", "--dir", filepath.Join(dir, "codex"))
	if got := readFile(t, filepath.Join(dir, "codex/hooks.json")); !reflect.DeepEqual(decoded(t, got), decoded(t, theirs)) {
		t.Fatalf("codex uninstall:\n%s", got)
	}

	mustCLI(t, "hooks", "install", "--agent", "grok", "--dir", filepath.Join(dir, "grok"))
	if grok := readFile(t, filepath.Join(dir, "grok/hooks/mousa.json")); !strings.Contains(grok, "PostToolUseFailure") || strings.Contains(grok, "SessionStart") {
		t.Fatalf("grok:\n%s", grok)
	}

	extension := filepath.Join(dir, "pi/extensions/mousa.ts")
	mustCLI(t, "hooks", "install", "--agent", "pi", "--dir", filepath.Join(dir, "pi"))
	if got := readFile(t, extension); !strings.Contains(got, `const mousa = "`+cliBinary+`";`) || !strings.Contains(got, `["hook"]`) {
		t.Fatalf("extension:\n%s", got)
	}
	if out := mustCLI(t, "hooks", "install", "--agent", "pi", "--dir", filepath.Join(dir, "pi")); !strings.Contains(out, "unchanged") {
		t.Fatalf("second install: %s", out)
	}
	mustCLI(t, "hooks", "uninstall", "--agent", "pi", "--dir", filepath.Join(dir, "pi"))
	if _, err := os.Stat(extension); err == nil {
		t.Fatal("the extension was not removed")
	}
	plugin := filepath.Join(dir, "hermes/plugins/mousa-recall")
	if out := mustCLI(t, "hooks", "install", "--agent", "hermes", "--dir", filepath.Join(dir, "hermes")); !strings.Contains(out, "hermes plugins enable") ||
		!strings.HasPrefix(readFile(t, filepath.Join(plugin, "__init__.py")), "# Written by") || !strings.Contains(readFile(t, filepath.Join(plugin, "plugin.yaml")), "mousa-recall") {
		t.Fatalf("hermes: %s", out)
	}
	mustCLI(t, "hooks", "uninstall", "--agent", "hermes", "--dir", filepath.Join(dir, "hermes"))
	if _, err := os.Stat(plugin); err == nil {
		t.Fatal("the plugin was not removed")
	}
	writeFile(t, dir, "pi/extensions/mousa.ts", "// mine\n")
	if code, _, _ := mousaCLI(t, "hooks", "install", "--agent", "pi", "--dir", filepath.Join(dir, "pi")); code == 0 || readFile(t, extension) != "// mine\n" {
		t.Fatalf("a file of the user was replaced, exit %d", code)
	}
}
