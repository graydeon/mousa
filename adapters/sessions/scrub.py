#!/usr/bin/env python3
"""Metadata-preserving secret scrubber: stdin/stdout filter plus scrub(text)."""
import math
import re
import sys

PRIVATE_KEY_RE = re.compile(
    r"-----BEGIN ((?:RSA |EC |DSA |ENCRYPTED |OPENSSH |PGP )?PRIVATE KEY(?: BLOCK)?)-----.*?"
    r"-----END \1-----",
    re.DOTALL,
)
SLACK_WEBHOOK_RE = re.compile(r"https://hooks\.slack\.com/services/[A-Za-z0-9/_-]+")
URL_USERINFO_RE = re.compile(r"\b([a-z][a-z0-9+.-]*://)([^\s/@:]*):(?!\[REDACTED:)([^\s/\"'<>]+)@", re.IGNORECASE)
# An Authorization value ends where its quotes end: a header at the start of a line
# takes the whole line, then come "..." and '...', where the quote opens before the
# name or before the value. Anything else stops at the next quote that does not
# open a parameter (token="...") or, inside a string, at an escaped \r or \n.
# Last is a call that passes the name and the value: Set("Authorization", "Basic ...").
AUTH_NAME = r"[A-Za-z0-9_-]*Authorization"
AUTH_KEY = r"Authorization(?:\\*[\"'])?"
SUBSHELL = r"\$\([^()\r\n]*\)"
IN_DOUBLE = rf"\\[^nr\r\n]|{SUBSHELL}"
UNQUOTED = rf"\\[^\"'nr\r\n]|{SUBSHELL}|[A-Za-z]=\\*[\"'][^\"'\s,;)}}\]\\][^\"'\r\n]*[\"']"
AUTH_RE = re.compile(
    r"^([ \t]*Authorization\s*:\s*)[^\r\n]+"
    rf"|((?:^|[^\\])\"{AUTH_NAME}[ \t]*:[ \t]*|{AUTH_KEY}\s*:\s*[bf]?\"|Authorization\\*[\"']\s*:\s*[bf]?\"[ \t]*)"
    rf"(?:{IN_DOUBLE}|[^\"\\ \t\r\n])(?:{IN_DOUBLE}|[^\"\\\r\n])*"
    rf"|((?:^|[^\\])'{AUTH_NAME}[ \t]*:[ \t]*|{AUTH_KEY}\s*:\s*[bf]?'|Authorization\\*[\"']\s*:\s*[bf]?'[ \t]*)[^' \t\r\n][^'\r\n]*"
    rf"|({AUTH_KEY}[ \t]*:[ \t]*(?:\\+[\"']|`)?)"
    rf"(?:{UNQUOTED}|[^\"'`\\ \t\r\n])(?:{UNQUOTED}|[^\"'`\\\r\n])*"
    r"|(Authorization\\*[\"']\s*,\s*\\*[\"'](?:Basic|Digest|Token)[ \t]+)[^\"'\\\s][^\"'\\\r\n]*",
    re.IGNORECASE | re.MULTILINE,
)
BEARER_RE = re.compile(r"\b(Bearer\s+)[A-Za-z0-9._~+/=-]+", re.IGNORECASE)
# A curl command runs to an unquoted | ; & or line end. A quote opens after a
# blank or =, or before a word; any other quote closes one opened earlier.
CURL_COMMAND_RE = re.compile(
    r"\b(?i:curl)\b(?:[^|;&\\\r\n\"' \t=$]+"
    r"|[ \t=]\"(?:[^\"\\]|\\[\s\S])*\"|[ \t=]'[^']*'"
    r"|\"[^\s\"\\|;&,)}\]](?:[^\"\\\r\n]|\\.)*\"|'[^\s'|;&,)}\]][^'\r\n]*'"
    rf"|{SUBSHELL}|\\\r?\n|\\[^\r\n]|&[^\s&]|[^|;&\\\r\n])*"
)
QUOTED = r"(?:\"(?:[^\"\\\r\n]|\\.)*\"|'[^'\r\n]*'|\\\"(?:[^\"\\\r\n]|\\{3}\"|\\+[^\"\\\r\n])*\\\"|\\+\"(?:[^\"\\\r\n]|\\+[^\"\\\r\n])*\\+\")"
CURL_WORD = rf":{QUOTED}|{SUBSHELL}|\\[^\"'\r\n]|\\?[\"'][^\s\"'\\|;&,)}}\]]|[^\s\"'\\]"
# Only flags that take no argument can come before the u in one word: -XPUT and
# -Fuser=x are not logins.
CURL_USER_RE = re.compile(
    r"(\s(?:-[#012346aBfgGiIjJklLMnNOpqRsSvVZ]*[uU]|--(?:proxy-)?user(?:=|\s|\\\r?\n))(?:\s|\\\r?\n)*)"
    rf"(?:{QUOTED}(?:{CURL_WORD})*|(?:\\*[\"'])?(?:{CURL_WORD})+)"
)

KEY = r"(?:password|passwd|pwd|secret|token|token[_-]?id|api[_-]?key|access[_-]?key|client[_-]?secret)"
# A value in a string that is itself in a string opens with \" and holds \\\" for a
# quote of its own; one level deeper these are \\\" and seven backslashes.
# A bare value goes on after , } or ] unless a blank, a quote or the end follows.
ASSIGNMENT_RE = re.compile(
    rf"([\"']?{KEY}(?:\\*[\"'])?\s*[:=]\s*)(?![\\\"']*\[REDACTED:)(?:"
    r"(\\\")(?:[^\"\\\r\n]|\\{3}\"|\\+[^\"\\\r\n])+|(\\{3}\")(?:[^\"\\\r\n]|\\{7}\"|\\+[^\"\\\r\n])+|(\\+\")(?:[^\"\\\r\n]|\\+[^\"\\\r\n])+"
    r"|(\\')(?:[^'\\\r\n]|\\{3}'|\\+[^'\\\r\n])+|(\\+')(?:[^'\\\r\n]|\\+[^'\\\r\n])+"
    r"|(\")(?:(?:[^\"\\\r\n]|\\.)+|[^\"\r\n]+)\"|(')(?:(?:[^'\\\r\n]|\\.)+|[^'\r\n]+)'"
    r"|(?:\\*[^\s\"',}\]\\\r\n]|[,}\]]+[^\s\"',}\]\\\r\n])+)",
    re.IGNORECASE,
)
# The value can be on the next line, after a backslash. An option is no value.
CLI_SECRET_RE = re.compile(rf"(--{KEY}(?:\s|\\\r?\n)+)(?:[^\s\\-]|\\\S|-[^\s-])\S*", re.IGNORECASE)
SHELL_SECRET_RE = re.compile(
    r"\b([A-Za-z_]*(?:AUTH|TOKEN|SECRET|PASS|KEY)[A-Za-z_]*=)(['\"]?)(?!\[REDACTED:)[^'\"\s]{8,}",
    re.IGNORECASE,
)
JWT_LIKE_RE = re.compile(r"eyJ[A-Za-z0-9_-]{16,}(?:\.[A-Za-z0-9_-]*)*")

TOKEN_PATTERNS = [
    ("openai-key", ("sk-",), re.compile(r"\b(?:sk-ant|sk-proj|sk)-[A-Za-z0-9_-]{10,}\b")),
    ("github-token", ("ghp_", "gho_", "ghs_", "ghu_"), re.compile(r"\b(?:ghp|gho|ghs|ghu)_[A-Za-z0-9_]{10,}\b")),
    ("github-token", ("github_pat_",), re.compile(r"\bgithub_pat_[A-Za-z0-9_]{10,}\b")),
    ("gitlab-token", ("glpat-",), re.compile(r"\bglpat-[A-Za-z0-9_-]{10,}\b")),
    ("slack-token", ("xox",), re.compile(r"\bxox[abprs]-[A-Za-z0-9-]{10,}\b")),
    ("aws-access-key", ("AKIA", "ASIA"), re.compile(r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b")),
    ("google-api-key", ("AIza",), re.compile(r"\bAIza[A-Za-z0-9_-]{10,}\b")),
    ("huggingface-token", ("hf_",), re.compile(r"\bhf_[A-Za-z0-9]{10,}\b")),
    ("groq-api-key", ("gsk_",), re.compile(r"\bgsk_[A-Za-z0-9]{10,}\b")),
    ("tailscale-key", ("tskey-",), re.compile(r"\btskey-[A-Za-z0-9-]{10,}\b")),
    ("npm-token", ("npm_",), re.compile(r"\bnpm_[A-Za-z0-9]{10,}\b")),
    ("jwt", ("eyJ",), re.compile(r"\beyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b")),
    ("stripe-key", ("sk_live_", "rk_live_"), re.compile(r"\b(?:sk|rk)_live_[A-Za-z0-9]{10,}\b")),
]

TOKENISH_RE = re.compile(r"(?<![A-Za-z0-9+=_-])[A-Za-z0-9+=_-]{40,}(?![A-Za-z0-9+=_-])")
HEX_RE = re.compile(r"[0-9a-fA-F]+\Z")


def shannon_entropy(value):
    counts = {}
    for char in value:
        counts[char] = counts.get(char, 0) + 1
    length = len(value)
    return -sum((count / length) * math.log2(count / length) for count in counts.values())


def _replace_match(pattern, repl, text, count):
    text, made = pattern.subn(repl, text)
    return text, count + made


def _assignment_repl(match):
    # At most one of the quotes is set. Only a plain one is closed in the match.
    prefix, *quotes = (group or "" for group in match.groups())
    return prefix + "".join(quotes) + "[REDACTED:assignment]" + quotes[5] + quotes[6]


def _curl_redactions(text, count):
    def repl(match):
        nonlocal count
        command, count = _replace_match(CURL_USER_RE, r"\1[REDACTED:curl-user]", match.group(0), count)
        return command

    return CURL_COMMAND_RE.sub(repl, text), count


def _entropy_redactions(text, count):
    def repl(match):
        nonlocal count
        value = match.group(0)
        if HEX_RE.fullmatch(value):
            if len(value) >= 48:
                count += 1
                return "[REDACTED:hex]"
            return value
        if shannon_entropy(value) > 4.0:
            count += 1
            return "[REDACTED:high-entropy]"
        return value

    return TOKENISH_RE.sub(repl, text), count


def scrub(text):
    """Return (scrubbed_text, number_of_replacements)."""
    count = 0
    if "-----BEGIN " in text:
        text, count = _replace_match(PRIVATE_KEY_RE, "[REDACTED:private-key]", text, count)
    if "https://hooks.slack.com/services/" in text:
        text, count = _replace_match(SLACK_WEBHOOK_RE, "[REDACTED:slack-webhook]", text, count)
    if "://" in text and "@" in text:
        text, count = _replace_match(URL_USERINFO_RE, r"\1\2:[REDACTED:url-password]@", text, count)
    if ":" in text or "," in text:
        text, count = _replace_match(AUTH_RE, r"\1\2\3\4\5[REDACTED:authorization]", text, count)
    text, count = _replace_match(BEARER_RE, r"\1[REDACTED:bearer-token]", text, count)
    if "-" in text:
        text, count = _curl_redactions(text, count)
    if "--" in text:
        text, count = _replace_match(CLI_SECRET_RE, r"\1[REDACTED:assignment]", text, count)
    if "=" in text or ":" in text:
        text, count = _replace_match(ASSIGNMENT_RE, _assignment_repl, text, count)
    for kind, prefixes, pattern in TOKEN_PATTERNS:
        if any(prefix in text for prefix in prefixes):
            text, count = _replace_match(pattern, f"[REDACTED:{kind}]", text, count)
    if "=" in text:
        text, count = _replace_match(SHELL_SECRET_RE, r"\1\2[REDACTED:assign]", text, count)
    if "eyJ" in text:
        text, count = _replace_match(JWT_LIKE_RE, "[REDACTED:jwt]", text, count)
    text, count = _entropy_redactions(text, count)
    return text, count


def main():
    scrubbed, _ = scrub(sys.stdin.read())
    sys.stdout.write(scrubbed)


if __name__ == "__main__":
    main()
