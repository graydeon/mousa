package mine

import (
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
		{"cat a.txt; ls /tmp/b", "cat > c.py <<'E'\nprint(1)\nE", false},
		{"rg -n foo src | tail -3 a b", "rg -n 'other thing' docs lib web", false},
	} {
		if got := retries(test.failed, test.passed); got != test.want {
			t.Errorf("retries(%q, %q) = %v", test.failed, test.passed, got)
		}
	}
}
