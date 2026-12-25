package redact

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Secret-like values are assembled at run time so that secret scanners do not
// flag this file. None of them is real.
func fake(prefix string) string { return prefix + "FAKETESTTOKENNOTAKEY" }

func redacted(t *testing.T, text, secret, kind string) string {
	t.Helper()
	out := secrets(text)
	if strings.Contains(out, secret) || !strings.Contains(out, "[REDACTED:"+kind) {
		t.Errorf("secrets(%q) = %q, want %q redacted as %s", text, out, secret, kind)
	}
	if again := secrets(out); again != out {
		t.Errorf("not idempotent: %q then %q", out, again)
	}
	return out
}

func TestSecrets(t *testing.T) {
	for _, label := range []string{"RSA PRIVATE KEY", "OPENSSH PRIVATE KEY", "PGP PRIVATE KEY BLOCK"} {
		block := "-----BEGIN " + label + "-----\nZmFrZS1rZXk=\n-----END " + label + "-----"
		redacted(t, "before\n"+block+"\nafter", block, "private-key]")
	}
	for prefix, kind := range map[string]string{
		"sk-": "openai-key", "sk-ant-": "openai-key", "sk-proj-": "openai-key",
		"ghp_": "github-token", "gho_": "github-token", "ghs_": "github-token", "ghu_": "github-token",
		"github_" + "pat_": "github-token", "glpat-": "gitlab-token", "xoxb-": "slack-token",
		"AIza": "google-api-key", "hf_": "huggingface-token", "gsk_": "groq-api-key",
		"tskey-": "tailscale-key", "npm_": "npm-token", "sk_" + "live_": "stripe-key", "rk_" + "live_": "stripe-key",
	} {
		redacted(t, "value is "+fake(prefix), fake(prefix), kind+"]")
	}
	for _, prefix := range []string{"AKIA", "ASIA"} {
		redacted(t, "id "+prefix+"FAKETESTNOTAKEY0", prefix+"FAKETESTNOTAKEY0", "aws-access-key]")
	}

	jwt := "eyJ" + "hbGciOiJIUzI1NiJ9" + "." + "eyJ" + "zdWIiOiIxMjM0NTYifQ" + ".dummy_signature_part"
	redacted(t, "JWT "+jwt, jwt, "jwt]")
	segment := "x7WvU6tS5rP4oN3mL2kJ1hGz"
	for _, text := range []string{"FOO_AUTH='eyJ" + segment + "'", "API_KEY=" + segment, "eyJ" + segment} {
		redacted(t, text, segment, "")
	}
	redacted(t, "my_token=abcdefgh12345678", "abcdefgh12345678", "")

	token := "abc123.def456ghi789jkl"
	redacted(t, "Authorization: Bearer "+token+"\nnext", token, "authorization]")
	redacted(t, "prefix Bearer "+token+" suffix", token, "bearer-token]")
	redacted(t, `{"Authorization": "Bearer `+token+`"}`, token, "authorization]")

	webhook := "https://hooks.slack.com" + "/services/TFAKE0000/BFAKE0000/faketesttokennotakey"
	redacted(t, "hook "+webhook, webhook, "slack-webhook]")

	value := "fakepassword" + "notreal"
	for _, pair := range [][2]string{
		{"API_KEY=", ""}, {"export access-key = ", ""}, {`{"client_secret": "`, `"}`},
		{"password: ", ""}, {"cmd --password ", ""}, {"cmd --token=", ""}, {"passwd='", "'"}, {"token_id: ", ""},
	} {
		out := redacted(t, pair[0]+value+pair[1], value, "assignment]")
		if !strings.HasPrefix(out, pair[0]) {
			t.Errorf("prefix %q lost: %q", pair[0], out)
		}
	}

	want := "https://user:[REDACTED:url-password]@example.test/x"
	if got := secrets("https://user:p@ss@word@example.test/x"); got != want {
		t.Errorf("url password = %q", got)
	}
	want = "postgres://u:[REDACTED:url-password]@db.test/name?next=a@b"
	if got := secrets("postgres://u:pw@db.test/name?next=a@b"); got != want {
		t.Errorf("url password = %q", got)
	}
	out := redacted(t, "curl -sS -u user:"+value+" https://example.test", value, "curl-user]")
	if !strings.HasPrefix(out, "curl -sS -u [REDACTED:curl-user]") {
		t.Errorf("curl = %q", out)
	}

	hex := strings.Repeat("a1b2c3d4e5f6", 4)
	redacted(t, "hex "+hex, hex, "hex]")
	blob := "Q9xW7vU6tS5rP4oN3m" + "L2kJ1hG0fD8sA7zX6cV5bN"
	redacted(t, "blob "+blob, blob, "high-entropy]")
}

func TestKeepsOrdinaryText(t *testing.T) {
	for _, text := range []string{
		"a1b2c3d4e5f60718293a4b5c6d7e8f90123456",
		"550e8400-e29b-41d4-a716-446655440000",
		"ordinary/relative/path/file-name.txt",
		"ordinary prose about passwords, tokens, and keys without assignments",
		"example.test/ordinary/module/path",
		"PATH=/usr/bin",
		"curl -sS https://example.test",
		"token id is a field name in this API",
	} {
		if got := secrets(text); got != text {
			t.Errorf("secrets(%q) = %q", text, got)
		}
	}
}

func TestMixedText(t *testing.T) {
	in := strings.Join([]string{
		"punctuation: commas, semicolons; brackets [] {}",
		"Authorızatıon: Bearer abcdefghijklmnop",
		"https://user:urlsecret@example.test/path",
		"curl -sS\t-u user:pass https://example.test",
		"lowerpass=" + "abcdefgh12345678",
		"ASIA" + "FAKETESTNOTAKEY0",
		fake("ghu_"),
		"ordinary prose without secrets",
	}, "\n")
	want := strings.Join([]string{
		"punctuation: commas, semicolons; brackets [] {}",
		"Authorızatıon: [REDACTED:authorization]",
		"https://user:[REDACTED:url-password]@example.test/path",
		"curl -sS\t-u [REDACTED:curl-user] https://example.test",
		"lowerpass=[REDACTED:assign]",
		"[REDACTED:aws-access-key]",
		"[REDACTED:github-token]",
		"ordinary prose without secrets",
	}, "\n")
	if got := secrets(in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestHome(t *testing.T) {
	t.Setenv("HOME", "/home/someone")
	got := Text("open /home/someone/x and /home/someone, not /home/someone2/y: /home/someone")
	if want := "open ~/x and ~, not /home/someone2/y: ~"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

// The Python scrubber checks the same file, so both redact the same text. Every
// credential in it is made up.
func TestSharedCases(t *testing.T) {
	file, err := os.ReadFile("testdata/cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(file)), "\n") {
		var c struct{ In, Want string }
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		if got := secrets(c.In); got != c.Want {
			t.Errorf("secrets(%q)\n got %q\nwant %q", c.In, got, c.Want)
		}
		if got := secrets(c.Want); got != c.Want {
			t.Errorf("not idempotent: %q then %q", c.Want, got)
		}
	}
}
