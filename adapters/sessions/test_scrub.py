#!/usr/bin/env python3
import json
import subprocess
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))
import fake_secrets
from scrub import SHELL_SECRET_RE, scrub


# Every secret here is made up. The random-looking ones were typed as samples for
# the entropy check, which plain words would not trigger; none was ever issued.
class ScrubTests(unittest.TestCase):
    def assert_redacted(self, text, secret, needle="[REDACTED:"):
        out, count = scrub(text)
        self.assertNotIn(secret, out)
        self.assertIn(needle, out)
        self.assertGreaterEqual(count, 1)
        return out

    def assert_kept(self, text):
        out, count = scrub(text)
        self.assertEqual(text, out)
        self.assertEqual(0, count)

    def test_private_key_blocks(self):
        key_body = "ZmFrZS1wcml2YXRlLWtleS1ibG9jaw==\n" * 4
        for label in ("RSA PRIVATE KEY", "OPENSSH PRIVATE KEY", "PGP PRIVATE KEY BLOCK"):
            secret = f"-----BEGIN {label}-----\n{key_body}-----END {label}-----"
            self.assert_redacted(f"before\n{secret}\nafter", secret, "[REDACTED:private-key]")

    def test_authorization_header_and_bearer(self):
        token = "abc123.def456ghi789jkl"
        out = self.assert_redacted(f"Authorization: Bearer {token}\nnext", token, "[REDACTED:authorization]")
        self.assertIn("Authorization: [REDACTED:authorization]", out)
        token2 = fake_secrets.BEARER
        out = self.assert_redacted(f"prefix Bearer {token2} suffix", token2, "[REDACTED:bearer-token]")
        self.assertIn("Bearer [REDACTED:bearer-token]", out)

    def test_json_authorization(self):
        token = "header-token-value-123456"
        out = self.assert_redacted('{"Authorization": "Bearer ' + token + '"}', token, "[REDACTED:authorization]")
        self.assertIn('"Authorization"', out)

    def test_known_token_shapes(self):
        cases = [
            ("sk-" + fake_secrets.BODY, "openai-key"),
            ("sk-ant-" + fake_secrets.BODY, "openai-key"),
            ("sk-proj-" + fake_secrets.BODY, "openai-key"),
            ("ghp_" + fake_secrets.BODY, "github-token"),
            ("gho_" + fake_secrets.BODY, "github-token"),
            ("ghs_" + fake_secrets.BODY, "github-token"),
            ("ghu_" + fake_secrets.BODY, "github-token"),
            ("github_pat_" + fake_secrets.BODY, "github-token"),
            ("glpat-" + fake_secrets.BODY, "gitlab-token"),
            ("xoxb-" + "123456789012-abcdefabcdef", "slack-token"),
            ("AKIA" + "FAKETESTNOTAKEY0", "aws-access-key"),
            ("ASIA" + "FAKETESTNOTAKEY0", "aws-access-key"),
            ("AIza" + fake_secrets.BODY, "google-api-key"),
            ("hf_" + fake_secrets.BODY, "huggingface-token"),
            ("gsk_" + fake_secrets.BODY, "groq-api-key"),
            ("tskey-" + fake_secrets.BODY, "tailscale-key"),
            ("npm_" + fake_secrets.BODY, "npm-token"),
            ("sk_live_" + fake_secrets.BODY, "stripe-key"),
            ("rk_live_" + fake_secrets.BODY, "stripe-key"),
        ]
        for token, kind in cases:
            with self.subTest(kind=kind):
                self.assert_redacted(f"token is {token}", token, f"[REDACTED:{kind}]")

    def test_jwt(self):
        token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ.dummy_signature_part"
        self.assert_redacted(f"JWT {token}", token, "[REDACTED:jwt]")

    def test_shell_secret_names_and_single_segment_jwt(self):
        random_part = "x7WvU6tS5rP4oN3mL2kJ1hGz"
        cases = [
            "FOO_AUTH='eyJ" + random_part + "'",
            "API_KEY=" + random_part,
            "eyJ" + random_part,
        ]
        for text in cases:
            with self.subTest(text=text):
                secret = "eyJ" + random_part if "eyJ" in text else random_part
                self.assert_redacted(text, secret, "[REDACTED:")

    def test_lowercase_shell_assignment(self):
        text = "my_token=abcdefgh12345678"
        self.assertIsNotNone(SHELL_SECRET_RE.search(text))
        self.assert_redacted(text, "abcdefgh12345678")

    def test_shell_path_assignment_is_kept(self):
        self.assert_kept("PATH=/usr/bin")

    def test_slack_webhook(self):
        url = "https://hooks.slack" + ".com/services/TFAKE0000/BFAKE0000/faketesttokennotakey"
        self.assert_redacted(f"hook {url}", url, "[REDACTED:slack-webhook]")

    def test_assignment_forms(self):
        cases = [
            ("API_KEY=fakepasswordnotreal", "fakepasswordnotreal", "API_KEY="),
            ("export access-key = fakepasswordnotreal", "fakepasswordnotreal", "access-key ="),
            ('{"client_secret": "fakepasswordnotreal"}', "fakepasswordnotreal", '"client_secret": "'),
            ("password: fakepasswordnotreal", "fakepasswordnotreal", "password:"),
            ("cmd --password fakepasswordnotreal", "fakepasswordnotreal", "--password "),
            ("cmd --token=fakepasswordnotreal", "fakepasswordnotreal", "--token="),
            ("passwd='fakepasswordnotreal'", "fakepasswordnotreal", "passwd='"),
        ]
        for text, secret, prefix in cases:
            with self.subTest(text=text):
                out = self.assert_redacted(text, secret, "[REDACTED:assignment]")
                self.assertIn(prefix, out)

    def test_url_userinfo_password_only(self):
        out = self.assert_redacted("https://user:fakepassword@example.test/path", "fakepassword", "[REDACTED:url-password]")
        self.assertIn("https://user:[REDACTED:url-password]@example.test/path", out)

    def test_url_password_containing_at(self):
        out = self.assert_redacted("https://user:p@ss@word@example.test/x", "ss@word", "[REDACTED:url-password]")
        self.assertEqual("https://user:[REDACTED:url-password]@example.test/x", out)
        out, _ = scrub("postgres://u:pw@db.test/name?next=a@b")
        self.assertEqual("postgres://u:[REDACTED:url-password]@db.test/name?next=a@b", out)

    def test_scrub_is_idempotent(self):
        cases = [
            "password=hunter2hunter2",
            "export API_KEY=sk-" + fake_secrets.BODY,
            "pwd: abc]",
            "api_key: 'abc'",
            "https://user:p@ss@example.test/x",
            "Authorization: Bearer abcdefghijklmnop",
            "curl -u user:pass https://example.test",
            "--token abcdefgh",
        ]
        for text in cases:
            once, _ = scrub(text)
            self.assertEqual(once, scrub(once)[0], text)

    def test_entropy_strings(self):
        hex_secret = ("a1b2c3d4e5f6" * 4)[:48]
        self.assert_redacted(f"hex {hex_secret}", hex_secret, "[REDACTED:hex]")
        b64_secret = "Q9xW7vU6tS5rP4oN3mL2kJ1hG0fD8sA7zX6cV5bN"
        self.assert_redacted(f"blob {b64_secret}", b64_secret, "[REDACTED:high-entropy]")

    def test_must_keep_ordinary_metadata_and_prose(self):
        keep_cases = [
            "a1b2c3d4e5f60718293a4b5c6d7e8f90123456",  # 40-char git SHA shape
            "550e8400-e29b-41d4-a716-446655440000",
            "ordinary/relative/path/file-name.txt",
            "ordinary prose about passwords, tokens, and keys without assignments",
            "example.test/ordinary/module/path",
        ]
        for text in keep_cases:
            with self.subTest(text=text):
                self.assert_kept(text)

    def test_curl_user_and_token_id(self):
        out = self.assert_redacted("curl -sS -u user:fakepasswordnotreal https://example.test", "user:fakepasswordnotreal", "[REDACTED:curl-user]")
        self.assertIn("curl -sS -u [REDACTED:curl-user]", out)
        out = self.assert_redacted("token_id: fakepasswordnotreal", "fakepasswordnotreal", "[REDACTED:assignment]")
        self.assertIn("token_id:", out)

    def test_curl_and_token_id_prose_are_kept(self):
        self.assert_kept("curl -sS https://example.test")
        self.assert_kept("token id is a field name in this API")

    def test_guarded_passes_preserve_exact_mixed_output(self):
        text = "\n".join((
            "punctuation: commas, semicolons; brackets [] {}",
            "Authorızatıon: Bearer abcdefghijklmnop",
            "https://user:urlsecret@example.test/path",
            "curl -sS\t-u user:pass https://example.test",
            "lowerpass=abcdefgh12345678",
            "ASIA" + "FAKETESTNOTAKEY0",
            "ghu_" + fake_secrets.BODY,
            "ordinary prose without secrets",
        ))
        expected = "\n".join((
            "punctuation: commas, semicolons; brackets [] {}",
            "Authorızatıon: [REDACTED:authorization]",
            "https://user:[REDACTED:url-password]@example.test/path",
            "curl -sS\t-u [REDACTED:curl-user] https://example.test",
            "lowerpass=[REDACTED:assign]",
            "[REDACTED:aws-access-key]",
            "[REDACTED:github-token]",
            "ordinary prose without secrets",
        ))
        out, count = scrub(text)
        self.assertEqual(expected, out)
        self.assertEqual(6, count)

    def test_cases_shared_with_go(self):
        # internal/redact checks the same file, so both redact the same text.
        cases = Path(__file__).parents[2] / "internal/redact/testdata/cases.jsonl"
        for line in cases.read_text().splitlines():
            case = json.loads(line)
            with self.subTest(text=case["in"]):
                self.assertEqual(case["want"], scrub(case["in"])[0])
                self.assertEqual(case["want"], scrub(case["want"])[0])

    def test_filter_cli(self):
        secret = "sk-" + fake_secrets.BODY
        proc = subprocess.run(
            [sys.executable, "-I", str(Path(__file__).with_name("scrub.py"))],
            input=f"before {secret} after\n",
            text=True,
            capture_output=True,
            check=True,
        )
        self.assertNotIn(secret, proc.stdout)
        self.assertIn("[REDACTED:openai-key]", proc.stdout)
        self.assertTrue(proc.stdout.endswith("after\n"))


if __name__ == "__main__":
    unittest.main()
