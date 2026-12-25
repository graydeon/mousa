// Package redact removes secrets and the home directory from text before it is
// stored. The rules are a port of adapters/sessions/scrub.py; keep them in step.
package redact

import (
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
)

// Marker starts every replacement of a secret.
const Marker = "[REDACTED:"

// lazy compiles a pattern on first use. Every mousa command links this package,
// and a hook call without an error needs none of the patterns.
func lazy(pattern string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(pattern) })
}

var (
	privateKeyBegin = lazy(`-----BEGIN ((?:RSA |EC |DSA |ENCRYPTED |OPENSSH |PGP )?PRIVATE KEY(?: BLOCK)?)-----`)
	slackWebhook    = lazy(`https://hooks\.slack\.com/services/[A-Za-z0-9/_-]+`)
	urlUserinfo     = lazy(`(?i)\b([a-z][a-z0-9+.-]*://)([^\s/@:]*):([^\s/"'<>]+)@`)
	// An Authorization value ends where its quotes end: a header at the start of a
	// line takes the whole line, then come "..." and '...', where the quote opens
	// before the name or before the value. Anything else stops at the next quote that
	// does not open a parameter (token="...") or, inside a string, at an escaped \r
	// or \n. Last is a call that passes the name and the value: Set("Authorization",
	// "Basic ...").
	authorization = lazy(`(?im)^([ \t]*` + authName + `\s*:\s*)[^\r\n]+` +
		`|((?:^|[^\\])"[A-Za-z0-9_-]*` + authName + `[ \t]*:[ \t]*|` + authKey + `\s*:\s*[bf]?"|` + authName + `\\*["']\s*:\s*[bf]?"[ \t]*)` +
		`(?:` + inDouble + `|[^"\\ \t\r\n])(?:` + inDouble + `|[^"\\\r\n])*` +
		`|((?:^|[^\\])'[A-Za-z0-9_-]*` + authName + `[ \t]*:[ \t]*|` + authKey + `\s*:\s*[bf]?'|` + authName + `\\*["']\s*:\s*[bf]?'[ \t]*)[^' \t\r\n][^'\r\n]*` +
		`|(` + authKey + `[ \t]*:[ \t]*(?:\\+["']|` + "`" + `)?)` +
		`(?:` + unquoted + `|[^"'` + "`" + `\\ \t\r\n])(?:` + unquoted + `|[^"'` + "`" + `\\\r\n])*` +
		`|(` + authName + `\\*["']\s*,\s*\\*["'](?:Basic|Digest|Token)[ \t]+)[^"'\\\s][^"'\\\r\n]*`)
	bearer = lazy(`(?i)\b(Bearer\s+)[A-Za-z0-9._~+/=-]+`)
	// A curl command runs to an unquoted | ; & or line end. A quote opens after a
	// blank or =, or before a word; any other quote closes one opened earlier.
	curlCommand = lazy(`\b(?i:curl)\b(?:[^|;&\\\r\n"' \t=$]+` +
		`|[ \t=]"(?:[^"\\]|\\[\s\S])*"|[ \t=]'[^']*'` +
		`|"[^\s"\\|;&,)}\]](?:[^"\\\r\n]|\\.)*"|'[^\s'|;&,)}\]][^'\r\n]*'` +
		`|` + subshell + `|\\\r?\n|\\[^\r\n]|&[^\s&]|[^|;&\\\r\n])*`)
	// Only flags that take no argument can come before the u in one word: -XPUT
	// and -Fuser=x are not logins.
	curlUser = lazy(`(\s(?:-[#012346aBfgGiIjJklLMnNOpqRsSvVZ]*[uU]|--(?:proxy-)?user(?:=|\s|\\\r?\n))(?:\s|\\\r?\n)*)` +
		`(?:` + quoted + `(?:` + curlWord + `)*|(?:\\*["'])?(?:` + curlWord + `)+)`)
	// The value can be on the next line, after a backslash. An option is no value.
	cliSecret = lazy(`(?i)(--` + key + `(?:\s|\\\r?\n)+)(?:[^\s\\-]|\\\S|-[^\s-])\S*`)
	// A value in a string that is itself in a string opens with \" and holds \\\" for
	// a quote of its own; one level deeper these are \\\" and \\\\\\\".
	// A bare value goes on after , } or ] unless a blank, a quote or the end follows.
	// A marker comes first and alone, so that it takes no secret after it along.
	assignment = lazy(`(?i)(["']?` + key + `(?:\\*["'])?\s*[:=]\s*)(?:\\*["']?\[REDACTED:[a-z-]+\]|` +
		`(\\")(?:[^"\\\r\n]|\\{3}"|\\+[^"\\\r\n])+|(\\{3}")(?:[^"\\\r\n]|\\{7}"|\\+[^"\\\r\n])+|(\\+")(?:[^"\\\r\n]|\\+[^"\\\r\n])+` +
		`|(\\')(?:[^'\\\r\n]|\\{3}'|\\+[^'\\\r\n])+|(\\+')(?:[^'\\\r\n]|\\+[^'\\\r\n])+` +
		`|(")(?:(?:[^"\\\r\n]|\\.)+|[^"\r\n]+)"|(')(?:(?:[^'\\\r\n]|\\.)+|[^'\r\n]+)'` +
		`|(?:\\*[^\s"',}\]\\\r\n]|[,}\]]+[^\s"',}\]\\\r\n])+)`)
	shell    = lazy(`(?i)\b([A-Za-z_]*(?:AUTH|TOKEN|SECRET|PASS|KEY)[A-Za-z_]*=)(['"]?)([^'"\s]{8,})`)
	jwtLike  = lazy(`eyJ[A-Za-z0-9_-]{16,}(?:\.[A-Za-z0-9_-]*)*`)
	tokenish = lazy(`[A-Za-z0-9+=_-]{40,}`)
	hexOnly  = lazy(`^[0-9a-fA-F]+$`)
)

const key = `(?:password|passwd|pwd|secret|token|token[_-]?id|api[_-]?key|access[_-]?key|client[_-]?secret)`

const (
	// The dotless i matches what Python's case folding accepts.
	authName = `Author[iı]zat[iı]on`
	authKey  = authName + `(?:\\*["'])?`
	subshell = `\$\([^()\r\n]*\)`
	inDouble = `\\[^nr\r\n]|` + subshell
	unquoted = `\\[^"'nr\r\n]|` + subshell + `|[A-Za-z]=\\*["'][^"'\s,;)}\]\\][^"'\r\n]*["']`
	quoted   = `(?:"(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*'|\\"(?:[^"\\\r\n]|\\{3}"|\\+[^"\\\r\n])*\\"|\\+"(?:[^"\\\r\n]|\\+[^"\\\r\n])*\\+")`
	curlWord = `:` + quoted + `|` + subshell + `|\\[^"'\r\n]|\\?["'][^\s"'\\|;&,)}\]]|[^\s"'\\]`
)

var providers = []struct {
	kind    string
	pattern func() *regexp.Regexp
}{
	{"openai-key", lazy(`\b(?:sk-ant|sk-proj|sk)-[A-Za-z0-9_-]{10,}\b`)},
	{"github-token", lazy(`\b(?:ghp|gho|ghs|ghu)_[A-Za-z0-9_]{10,}\b`)},
	{"github-token", lazy(`\bgithub_pat_[A-Za-z0-9_]{10,}\b`)},
	{"gitlab-token", lazy(`\bglpat-[A-Za-z0-9_-]{10,}\b`)},
	{"slack-token", lazy(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`)},
	{"aws-access-key", lazy(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)},
	{"google-api-key", lazy(`\bAIza[A-Za-z0-9_-]{10,}\b`)},
	{"huggingface-token", lazy(`\bhf_[A-Za-z0-9]{10,}\b`)},
	{"groq-api-key", lazy(`\bgsk_[A-Za-z0-9]{10,}\b`)},
	{"tailscale-key", lazy(`\btskey-[A-Za-z0-9-]{10,}\b`)},
	{"npm-token", lazy(`\bnpm_[A-Za-z0-9]{10,}\b`)},
	{"jwt", lazy(`\beyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)},
	{"stripe-key", lazy(`\b(?:sk|rk)_live_[A-Za-z0-9]{10,}\b`)},
}

// Text returns text with secrets replaced by [REDACTED:kind] and the home
// directory replaced by ~.
func Text(text string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return replaceHome(secrets(text), home)
}

// replaceHome rewrites home only where it ends a path component, so a longer
// sibling name is left alone.
func replaceHome(text, home string) string {
	home = strings.TrimRight(home, "/")
	if home == "" {
		return text
	}
	var out strings.Builder
	for {
		at := strings.Index(text, home)
		if at < 0 {
			out.WriteString(text)
			return out.String()
		}
		rest := text[at+len(home):]
		out.WriteString(text[:at])
		if rest != "" && nameByte(rest[0]) {
			out.WriteString(home)
		} else {
			out.WriteByte('~')
		}
		text = rest
	}
}

func nameByte(c byte) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// replace calls with for each match; group holds the submatches, "" if absent.
func replace(pattern *regexp.Regexp, text string, with func(group []string) string) string {
	matches := pattern.FindAllStringSubmatchIndex(text, -1)
	if matches == nil {
		return text
	}
	var out strings.Builder
	end := 0
	group := make([]string, pattern.NumSubexp()+1)
	for _, m := range matches {
		for i := range group {
			group[i] = ""
			if m[2*i] >= 0 {
				group[i] = text[m[2*i]:m[2*i+1]]
			}
		}
		out.WriteString(text[end:m[0]])
		out.WriteString(with(group))
		end = m[1]
	}
	out.WriteString(text[end:])
	return out.String()
}

func privateKeys(text string) string {
	var out strings.Builder
	for {
		m := privateKeyBegin().FindStringSubmatchIndex(text)
		if m == nil {
			break
		}
		closing := "-----END " + text[m[2]:m[3]] + "-----"
		at := strings.Index(text[m[1]:], closing)
		if at < 0 {
			out.WriteString(text[:m[1]])
			text = text[m[1]:]
			continue
		}
		out.WriteString(text[:m[0]] + Marker + "private-key]")
		text = text[m[1]+at+len(closing):]
	}
	out.WriteString(text)
	return out.String()
}

func secrets(text string) string {
	text = privateKeys(text)
	text = slackWebhook().ReplaceAllLiteralString(text, Marker+"slack-webhook]")
	text = replace(urlUserinfo(), text, func(g []string) string {
		if strings.HasPrefix(g[3], Marker) {
			return g[0]
		}
		return g[1] + g[2] + ":" + Marker + "url-password]@"
	})
	text = authorization().ReplaceAllString(text, "${1}${2}${3}${4}${5}"+Marker+"authorization]")
	text = bearer().ReplaceAllString(text, "${1}"+Marker+"bearer-token]")
	text = curlCommand().ReplaceAllStringFunc(text, func(command string) string {
		return curlUser().ReplaceAllString(command, "${1}"+Marker+"curl-user]")
	})
	text = cliSecret().ReplaceAllString(text, "${1}"+Marker+"assignment]")
	text = replace(assignment(), text, func(g []string) string {
		if strings.HasPrefix(strings.TrimLeft(g[0][len(g[1]):], `\"'`), Marker) {
			return g[0]
		}
		// At most one of the quotes is set. Only a plain one is closed in the match.
		return g[1] + strings.Join(g[2:], "") + Marker + "assignment]" + g[7] + g[8]
	})
	for _, provider := range providers {
		text = provider.pattern().ReplaceAllLiteralString(text, Marker+provider.kind+"]")
	}
	text = replace(shell(), text, func(g []string) string {
		if strings.HasPrefix(g[3], Marker) {
			return g[0]
		}
		return g[1] + g[2] + Marker + "assign]"
	})
	text = jwtLike().ReplaceAllLiteralString(text, Marker+"jwt]")
	return tokenish().ReplaceAllStringFunc(text, func(value string) string {
		switch {
		case hexOnly().MatchString(value):
			// 40 hex digits is an ordinary commit ID.
			if len(value) >= 48 {
				return Marker + "hex]"
			}
		case entropy(value) > 4:
			return Marker + "high-entropy]"
		}
		return value
	})
}

func entropy(value string) float64 {
	var counts [256]int
	for i := range len(value) {
		counts[value[i]]++
	}
	total := 0.0
	for _, count := range counts {
		if count != 0 {
			p := float64(count) / float64(len(value))
			total -= p * math.Log2(p)
		}
	}
	return total
}
