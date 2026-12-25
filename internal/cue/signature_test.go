package cue

import (
	"slices"
	"strings"
	"testing"
)

func TestSignatureDropsVolatileParts(t *testing.T) {
	for _, pair := range [][2]string{
		{"Exit code 1\n2026-01-02T03:04:05Z ERROR open /tmp/a1b2/x.sock: permission denied",
			"Exit code 1\n2027-11-12T13:14:15.123Z ERROR open /tmp/zz9/y.sock: permission denied"},
		{"building\nmain.go:12:4: undefined: frob\nok", "building now\nmain.go:99:1: undefined: frob"},
		{"\x1b[31mfatal: pid 4312 died at 0xdeadbeef\x1b[0m", "fatal: pid 77 died at 0xc0de"},
	} {
		a, b := Signature(pair[0]), Signature(pair[1])
		if a == "" || a != b {
			t.Errorf("signatures differ:\n%q\n%q", a, b)
		}
	}
	if got := Signature("main.go:1: undefined: frob"); got == Signature("main.go:1: undefined: other") {
		t.Errorf("distinct errors share %q", got)
	}
	if got := Signature("Exit code 1\n\n"); got != "" {
		t.Errorf("empty output gave %q", got)
	}
	if got := Signature("error: " + strings.Repeat("é", 5<<20)); len(got) > maxSignature {
		t.Errorf("signature is %d bytes", len(got))
	}
}

func TestSignaturePicksErrorLines(t *testing.T) {
	for _, line := range []string{
		"fatal: Not possible to fast-forward, aborting.",
		"vet: internal/frob/frob_test.go: undefined: syscall",
		"/usr/bin/bash: line <n>: printf: write error: Disk quota exceeded",
		"bash: frobctl: command not found",
		"ssh: connect to host db1.example.internal port 22: Connection refused",
		"tar: Exiting with failure status due to previous errors",
		"Host key verification failed.",
		"E: Sub-process /usr/bin/dpkg returned an error code (1)",
		"E assert 1 == 2",
		"AssertionError: frobd: max_jobs must be 1 to 8",
		"app.cli.Fail: 429: too many requests",
		"Failed to start frobd.service: Unit frobd.service not found.",
		"Error response from daemon: no such container",
		"--- FAIL: TestExampleLoads (<n>s)",
		"make: *** No rule to make target 'docs'. Stop.",
		"export failed: row limit exceeded",
		"error[E0308]: mismatched types",
		"curl: (28) Connection timed out",
	} {
		// Output before and after the error must not win over it.
		if got := Signature("Exit code 1\nstarting\n" + strings.Replace(line, "E assert", "E   assert", 1) + "\ntotal 28"); got != line {
			t.Errorf("Signature(%q) = %q", line, got)
		}
	}
	for _, line := range []string{
		"total 28",
		"0123abc fix(frobd): start when a list is missing",
		"[detached HEAD 0123abc] fix(frobd): errors for an unknown host",
		"02:14 alice: bob: the build failed, unable to look now",
		"# frob review [PATH...] reports invalid or missing files",
		"feed runs ok/failed: (5, 2)",
		"if not self.allowed(): return self.respond({'error':'Invalid host'},403)",
		"except Exception: self.respond({'error':'Could not load'},500)",
		"Description=test-only mock for failed requests",
		"description: Use when a request was denied",
		"- [example/app](https://example.com/pulls): fix for a missing error",
		"hint: Diverging branches can't be fast-forwarded, you need to either:",
		"['run_id', 'error_text']",
		"Permission for this action was denied by the Claude Code auto mode classifier.",
		"The user doesn't want to take this action right now.",
		`actions[2] (computer:screenshot) failed: Error capturing screenshot`,
		"[Request interrupted by user for tool use]",
		"scan (partial): 12 files, matched 0, unreadable 3",
	} {
		if got := Signature("Exit code 1\n" + line); got != "" {
			t.Errorf("ordinary output gave %q", got)
		}
	}
	for _, line := range []string{"Dec 24 02:45:39 host1 frobd[812]: error: bad key", "Jan  5 11:00:01 host2 frobd[977]: error: bad key"} {
		if got := Signature(line); got != "frobd[<n>]: error: bad key" {
			t.Errorf("journal line gave %q", got)
		}
	}
}

func TestSignatureRedactsBeforeItCuts(t *testing.T) {
	t.Setenv("HOME", "/home/someone")
	secret := "ghp_" + "FAKETESTTOKENNOTAKEY"
	for _, line := range []string{
		"error: open /home/someone/app: bad key " + secret,
		"error: " + strings.Repeat("pad ", 45) + secret,
	} {
		if got := Signature(line); strings.Contains(got, "ghp_") || strings.Contains(got, "someone") {
			t.Errorf("signature = %q", got)
		}
	}
}

func TestWords(t *testing.T) {
	got := Words(`'/opt/my dir/mousa' hook --event "Post Tool"`)
	if len(got) != 1 || !slices.Equal(got[0], []string{"/opt/my dir/mousa", "hook", "--event", "Post Tool"}) {
		t.Fatalf("Words = %q", got)
	}
}
