package mine

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReadSkipsBadAndHugeLines(t *testing.T) {
	use := `{"type":"assistant","sessionId":"s","cwd":"/w","timestamp":"2026-01-02T03:04:05Z","message":{"content":[{"type":"text","text":"x"},{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"true"}}]}}`
	result := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"u1","is_error":true,"content":[{"type":"text","text":"Exit code 1"},{"type":"text","text":"boom"}]}]}}`
	huge := `{"type":"assistant","x":"tool_use` + strings.Repeat("a", maxLineBytes) + `"}`
	transcript := strings.Join([]string{`{"type":"summary"}`, `not json "tool_use"`, huge, use, `{"type":"user","message":{"content":"a \"tool_result\""}}`, result}, "\n")
	var calls []Call
	if err := Read(strings.NewReader(transcript), func(c Call) bool { calls = append(calls, c); return true }); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].ToolName != "Bash" || calls[0].Output != "Exit code 1\nboom" || !calls[0].IsError ||
		calls[0].SessionID != "s" || calls[0].CWD != "/w" || calls[0].Time.IsZero() {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestRetries(t *testing.T) {
	for _, test := range []struct {
		failed, passed string
		want           bool
	}{
		{"npm test", "npm ci && npm test", true},
		{"make", "make -j1", true},
		{"go run ./cmd/x", "go run -tags y ./cmd/x", true},
		{"python3 a.py 2>&1 | tail -20", ". venv/bin/activate; python3 a.py --fast > log", true},
		{"cd /w && go build ./cmd/x", "go build -mod=mod ./cmd/x", true},
		{"go build -mod=vendor ./cmd/x", "go build ./cmd/x", true},
		{"cat a.txt; ls /tmp/b", "cat > c.py <<'E'\nprint(1)\nE", false},
		{"rg -n foo src | tail -3 a b", "rg -n 'other thing' docs lib web", false},
		// Only the subcommand, a redirection or a later pipeline stage is shared.
		{"go build ./cmd/pay", "go build ./cmd/docs", false},
		{"python3 import_users.py 2>&1 | tail -20", "python3 print_version.py 2>&1 | tail -20", false},
		{"python3 a.py > out.txt", "python3 b.py > out.txt", false},
		{"python3 -m pytest a.py", "python3 -m pytest b.py", false},
		{"grep '>a' src lib", "grep '>b' src lib", false},
		// Narrower or other work.
		{"go build", "go build ./cmd/docs", false},
		{"pytest", "pytest -q tests/test_b.py", false},
		{"go test -run=TestA ./x", "go test -run=TestB ./x", false},
		{"TARGET=a make", "TARGET=b make", false},
		{"go vet ./a && go build ./b", "go vet -v ./a", false},
		{"cd /w/one && go build ./...", "cd /w/two && go build -v ./...", false},
		{"python3 - <<'E'\nimport a\nE", "python3 - <<'E'\nimport b\nE", false},
	} {
		if got, _ := retries(attempt{test.failed, "/w"}, attempt{test.passed, "/w"}); got != test.want {
			t.Errorf("retries(%q, %q) = %v", test.failed, test.passed, got)
		}
	}
}

// mined runs one failure and what followed it, in two sessions, and returns the
// recorded fix or "". An empty edit is left out.
func mined(failed, errorText, edit, passed string) string {
	calls := func(session string) *miner {
		m := &miner{}
		add := func(tool, key, value, output string, isError bool) {
			input, _ := json.Marshal(map[string]string{key: value})
			m.add(Call{SessionID: session, CWD: "/w", ToolUseID: session + tool + output, ToolName: tool, Input: input, Output: output, IsError: isError})
		}
		add("Bash", "command", failed, "Exit code 1\n"+errorText, true)
		if edit != "" {
			add("Edit", "file_path", edit, "ok", false)
		}
		add("Bash", "command", passed, "ok", false)
		return m
	}
	a, b := calls("a"), calls("b")
	patterns := rank(append(a.seen, b.seen...), append(a.found, b.found...))
	if len(patterns) == 0 {
		return ""
	}
	return patterns[0].Fix
}

func TestUnrelatedCommandIsNoFix(t *testing.T) {
	for _, test := range []struct{ failed, errorText, passed, want string }{
		{"python3 import_users.py 2>&1 | tail -20", "ModuleNotFoundError: No module named 'harborlib'", "python3 print_version.py 2>&1 | tail -20", ""},
		{"go build ./cmd/pay", "./cmd/pay/main.go:9:2: undefined: Charge", "go build ./cmd/docs", ""},
		{"go test ./...", "--- FAIL: TestPort (0.00s)", "go test -run TestHost ./...", ""},
		{"tidesync pull", "tidesync: cannot open cache: schema version 3", "tidesync pull --rebuild-cache", "tidesync pull --rebuild-cache"},
	} {
		if got := mined(test.failed, test.errorText, "", test.passed); got != test.want {
			t.Errorf("%q then %q: fix = %q, want %q", test.failed, test.passed, got, test.want)
		}
	}
}

func TestEditIsTheFixWhenTheCommandIsRespelled(t *testing.T) {
	const undefined = "./cmd/tax/main.go:9:2: undefined: Levy"
	for _, test := range []struct{ failed, edit, passed, want string }{
		{"go vet ./cmd/tax", "/w/cmd/tax/main.go", "go vet ./cmd/tax", "edit cmd/tax/main.go"},
		{"go vet ./cmd/tax 2>&1", "/w/cmd/tax/main.go", "go vet ./cmd/tax", "edit cmd/tax/main.go"},
		{"go vet ./cmd/tax", "/w/cmd/tax/main.go", "go vet -v ./cmd/tax 2>&1 | head -5", "edit cmd/tax/main.go"},
		{"cd /w && go vet ./cmd/tax", "/w/cmd/tax/main.go", "go vet ./cmd/tax; echo $?", "edit cmd/tax/main.go"},
		{"go vet ./cmd/tax", "/w/cmd/tax/main.go", "gofmt -l . && go vet ./cmd/tax", "edit cmd/tax/main.go"},
		// The passing command did not check the edit.
		{"go vet ./cmd/tax", "/w/cmd/tax/main.go", "go vet ./cmd/docs", ""},
		{"go vet ./cmd/tax", "/w/cmd/tax/main.go", "cd /other && go vet ./cmd/tax", ""},
		// The error does not name the edited file.
		{"go vet ./cmd/tax", "/w/README.md", "go vet ./cmd/tax 2>&1", ""},
		// Without an edit, the failed command in other words is no fix.
		{"go vet ./cmd/tax 2>&1", "", "go vet ./cmd/tax | head -5", ""},
		{"go vet ./cmd/tax", "", "set -e; cd /w; go vet ./cmd/tax && go test ./cmd/tax", ""},
		{"go vet ./cmd/tax", "", "GOFLAGS=-mod=mod go vet ./cmd/tax", "GOFLAGS=-mod=mod go vet ./cmd/tax"},
		{"go vet ./cmd/tax", "", "git diff | cat; go vet ./cmd/tax", ""},
	} {
		if got := mined(test.failed, undefined, test.edit, test.passed); got != test.want {
			t.Errorf("%q, edit %q, %q: fix = %q, want %q", test.failed, test.edit, test.passed, got, test.want)
		}
	}
}
