package cue

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func bash(command, response string) Event {
	input, _ := json.Marshal(map[string]string{"command": command})
	return Event{Name: PostToolUse, SessionID: "s", CWD: "/w/app", ToolName: "Bash", ToolInput: input, ToolResponse: json.RawMessage(response)}
}

func TestPrimaryCommand(t *testing.T) {
	for command, want := range map[string]string{
		"go test ./...": "go test",
		"cd /w/app && CGO_ENABLED=0 timeout -k 5 60 go test ./... 2>&1 | tail -5": "go test",
		"sudo -u svc systemctl restart tidewatch":                                 "systemctl restart",
		"FOO='a b' env BAR=1 npm run build":                                       "npm run build",
		"git -C /w/app status":                                                    "git status",
		"python3 -m pytest -q":                                                    "python3 pytest",
		"/usr/bin/ls -la; rm x":                                                   "ls",
		"for f in a b; do convert $f out; done":                                   "convert",
		"until curl -sf http://192.0.2.7; do sleep 1; done":                       "curl",
		"[ -f x ] && make":                                                        "make",
		"cd /w":                                                                   "",
		"":                                                                        "",
		"grep 'unterminated":                                                      "grep",
		"echo 'a; b' | grep a":                                                    "grep",
		"docker compose up -d":                                                    "docker compose up",
		"go run ./cmd/app --port 1":                                               "go run",
		"make CC=gcc":                                                             "make",
	} {
		if got := PrimaryCommand(command); got != want {
			t.Errorf("PrimaryCommand(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestExtractEntities(t *testing.T) {
	for _, test := range []struct {
		command      string
		hosts, units []string
	}{
		{"ssh -p 22 admin@db1.example.internal 'sudo systemctl restart tidewatch'", []string{"db1.example.internal"}, []string{"tidewatch.service"}},
		{"journalctl -u tidewatch.timer -n 50", nil, []string{"tidewatch.timer"}},
		{"journalctl -xeu tidewatch", nil, []string{"tidewatch.service"}},
		{"journalctl -xe --user - tidewatch", nil, nil},
		{"curl -s http://192.0.2.7:8080/health", []string{"192.0.2.7"}, nil},
		{"scp a.txt web.example.internal:/srv/", []string{"web.example.internal"}, nil},
		{"curl http://localhost:80 https://github.com/x/y", nil, nil},
		{"go build ./...", nil, nil},
	} {
		c := Extract(bash(test.command, `{"stdout":""}`))
		if !reflect.DeepEqual(c.Hosts, test.hosts) || !reflect.DeepEqual(c.Units, test.units) {
			t.Errorf("%q gave hosts %q units %q", test.command, c.Hosts, c.Units)
		}
	}
}

func TestExtractOutcome(t *testing.T) {
	failed := bash("go build", "")
	failed.Name, failed.Error = PostToolUseFailure, "Exit code 1\nmain.go:4:2: undefined: frob"
	interrupted := failed
	interrupted.IsInterrupt = true
	edit := Event{Name: PostToolUse, CWD: "/w/app", ToolName: "Edit", ToolInput: json.RawMessage(`{"file_path":"a/b.go"}`)}
	const signature = "main.go:<n>: undefined: frob"
	for name, test := range map[string]struct {
		event     Event
		signature string
		touched   []string
		edited    string
		passed    bool
	}{
		"failure event":    {event: failed, signature: signature},
		"interrupt":        {event: interrupted},
		"string response":  {event: bash("go build", `"Exit code 2\nmain.go:9: undefined: frob"`), signature: signature},
		"exit code zero":   {event: bash("go build", `"Exit code 0\nerror: x"`)},
		"stderr noise":     {event: bash("go build", `{"stdout":"","stderr":"error: ignored"}`)},
		"passing test":     {event: bash("go test ./...", `{"stdout":"ok"}`), passed: true},
		"hidden test fail": {event: bash("go test ./... | tail", `{"stdout":"FAIL app"}`)},
		"edit":             {event: edit, touched: []string{"/w/app/a/b.go"}, edited: "/w/app/a/b.go"},
		"cat":              {event: bash("cat docs/x.md", `{"stdout":""}`), touched: []string{"/w/app/docs/x.md"}},
		"odd input":        {event: Event{Name: PostToolUse, ToolName: "Edit", ToolInput: json.RawMessage(`[1]`)}},
	} {
		c := Extract(test.event)
		if c.Signature != test.signature || !reflect.DeepEqual(c.Touched, test.touched) || c.Edited != test.edited || c.Passed != test.passed {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// The payloads have the fields that Codex, Grok and the Pi extension send.
func TestOtherAgents(t *testing.T) {
	const signature = "main.go:<n>: undefined: frob"
	for name, test := range map[string]struct {
		payload   string
		signature string
		edited    string
		passed    bool
	}{
		"codex failure": {payload: `{"tool_name":"Bash","tool_input":{"command":"go build"},"tool_response":"main.go:9: undefined: frob\n"}`, signature: signature},
		"codex success": {payload: `{"tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_response":"ok app 0.1s\n"}`, passed: true},
		"codex patch": {payload: `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: a/b.go\n@@\n-ssh db1\n"},"tool_response":"Success"}`,
			edited: "/w/app/a/b.go"},
		"grok failure": {payload: `{"tool_name":"run_terminal_command","tool_input":{"command":"go build"},"tool_response":{"type":"Bash","exit_code":1,"output_for_prompt":"main.go:9: undefined: frob"}}`,
			signature: signature},
		"grok success": {payload: `{"tool_name":"run_terminal_command","tool_input":{"command":"go test ./..."},"tool_response":{"type":"Bash","exit_code":0,"output_for_prompt":"error: ignored"}}`,
			passed: true},
		"grok edit": {payload: `{"tool_name":"search_replace","tool_input":{"file_path":"a/b.go"},"tool_response":{"type":"Edit"}}`, edited: "/w/app/a/b.go"},
		"pi edit":   {payload: `{"tool_name":"edit","tool_input":{"path":"a/b.go"},"tool_response":{"stdout":"ok"}}`, edited: "/w/app/a/b.go"},
	} {
		event, err := Decode(strings.NewReader(test.payload))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		event.Name, event.CWD = PostToolUse, "/w/app"
		c := Extract(event)
		if c.Signature != test.signature || c.Edited != test.edited || c.Passed != test.passed || len(c.Hosts) != 0 {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

func TestDecodeTrimsLongStrings(t *testing.T) {
	// Every offset puts the cuts at another place of the escapes.
	for offset := range 24 {
		text := strings.Repeat("x", offset) + strings.Repeat("a\"\\\\\u2028\né", 3*keptString/8)
		payload, err := json.Marshal(map[string]any{"session_id": "s", "error": text, "tool_input": map[string]string{"command": "ls"}})
		if err != nil {
			t.Fatal(err)
		}
		event, err := Decode(strings.NewReader(string(payload)))
		if err != nil || event.SessionID != "s" || string(event.ToolInput) != `{"command":"ls"}` {
			t.Fatalf("offset %d: %+v, %v", offset, event.SessionID, err)
		}
		if len(event.Error) >= len(text) || event.Error[:signatureWindow] != text[:signatureWindow] || !strings.HasSuffix(event.Error, text[len(text)-signatureWindow:]) {
			t.Fatalf("offset %d: kept %d of %d bytes and lost an end", offset, len(event.Error), len(text))
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	for _, payload := range []string{"", "{", "[]", `{"error":"` + strings.Repeat("x", 3*keptString)} {
		if _, err := Decode(strings.NewReader(payload)); err == nil {
			t.Errorf("decoded %.20q", payload)
		}
	}
	reader := strings.NewReader(strings.Repeat(" ", MaxPayloadBytes+100))
	if _, err := Decode(reader); err == nil {
		t.Error("decoded an oversized payload")
	}
	if rest, _ := io.Copy(io.Discard, reader); rest != 0 {
		t.Errorf("left %d bytes for a broken pipe", rest)
	}
}

func TestTermsAndRepoRoot(t *testing.T) {
	got := Terms(`Error: open /srv/app/x.toml: no such file, "db1.example.internal" 10.1.2.3 404 <n> frob FROB`)
	if want := []string{"/srv/app/x.toml", "db1.example.internal", "10.1.2.3", "frob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Terms = %q", got)
	}
	if set := TokenSet("see worker.service."); !set["worker"] || !set["worker.service"] {
		t.Errorf("TokenSet = %v", set)
	}
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := RepoRoot(deep); got != root {
		t.Errorf("RepoRoot = %q, want %q", got, root)
	}
}

func TestSteps(t *testing.T) {
	for command, want := range map[string]string{
		"cd /w && FOO=1 go vet ./x 2>&1 | tail -5": "cd /w; FOO=1 go vet ./x",
		"go vet ./x >out.txt 2> err.txt < in":      "go vet ./x",
		"go vet ./x &>log || make a |& tee b":      "go vet ./x; make a",
		"echo y | tool a |\n sort\nls '>a' \\>b":   "tool a; ls >a >b",
		"cat <<'E' > f\nbody\nE":                   "cat; body; E",
	} {
		var got []string
		for _, step := range Steps(command) {
			got = append(got, strings.Join(step.Raw, " "))
		}
		if joined := strings.Join(got, "; "); joined != want {
			t.Errorf("Steps(%q) = %q, want %q", command, joined, want)
		}
	}
}

func TestCommentsAreSkipped(t *testing.T) {
	for command, want := range map[string]string{
		"# Let's build\ngo build ./cmd/fee":   "go build",
		"# Now; then | build\ngo build":       "go build",
		"cd /w # don't stop\nmake":            "make",
		"go test ./... # it's slow":           "go test",
		"curl http://192.0.2.7/#it's && make": "curl",
		"'#x' y":                              "#x",
		"# only a comment":                    "",
	} {
		if got := PrimaryCommand(command); got != want {
			t.Errorf("PrimaryCommand(%q) = %q, want %q", command, got, want)
		}
	}
	if got := Words("make a#b # c d\nls"); !reflect.DeepEqual(got, [][]string{{"make", "a#b"}, {"ls"}}) {
		t.Errorf("Words = %q", got)
	}
}

func TestPassedFindsTheTest(t *testing.T) {
	for _, test := range []struct {
		command, output string
		passed          bool
	}{
		{"gofmt -w x.go && go test ./...", "ok", true},
		{"go build ./... && go test ./...", "ok", true},
		{"npm run test:unit", "ok", true},
		{"npm --prefix web test", "ok", true},
		{"go test ./... 2>&1 | tail -5", "ok", true},
		// The exit code of the test itself is enough.
		{"go test ./...", "error: a case that is expected", true},
		{"cargo check 2>&1 | tail -5", "error[E0308]: mismatched types", false},
		{"go vet ./...; go test ./...; ls", "main.go:4:2: undefined: frob", false},
		{"test -f go.mod && go build ./...", "", false},
		{"git commit -m test", "", false},
	} {
		response, _ := json.Marshal(map[string]string{"stdout": test.output})
		if got := Extract(bash(test.command, string(response))).Passed; got != test.passed {
			t.Errorf("%q with output %q: passed = %v", test.command, test.output, got)
		}
	}
}
