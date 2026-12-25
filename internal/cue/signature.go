package cue

import (
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/graydeon/mousa/internal/redact"
)

const (
	signatureWindow = 32 << 10
	maxSignature    = 200
	// maxErrorLine bounds the line that is redacted.
	maxErrorLine = 4 << 10
)

type rule struct {
	pattern *regexp.Regexp
	with    string
}

// The patterns compile on first use: every mousa command links this package,
// and a hook call without an error needs none of them.
var (
	ansi = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`) })
	// errorLine matches a line by its shape. A word such as "failed" alone also
	// occurs in listings, source code, commit titles and chat.
	errorLine = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(strings.Join([]string{
			// error: x, write error: x, error[E0308]: x, Error response from daemon: x
			`^(?i:(?:[\w./-]+ ){0,2}(?:error|fatal|panic|failed|failure)(?:\[\w+\])?(?: [\w ]{1,40})?:)(?:\s|$)`,
			// KeyError: x, pkg.module.SomeException: x
			`^[\w.]*[a-z.](?:Error|Exception|Fail|Failure):`,
			// ls: cannot x, main.go:3:1: undefined: x, ssh: connect to x: Connection refused
			`^(?:[\w./@+()-]+(?:\[\d+\])?(?::\d+)*:\s+)(?:.*:\s+)?(?:[^\s:]+ ){0,2}(?i:error|fatal|panic|exception|failed|failure|denied|refused|cannot|can't|could not|unable|undefined|unknown|unbound|unexpected|unrecognized|invalid|missing|not found|no such|not permitted|timed out|unreachable|exceeded)\b`,
			// Forms of common tools.
			`^(?:--- FAIL: |npm (?:ERR!|error) |make(?:\[\d+\])?: \*\*\* |E: |E {2,}\S|(?:ERROR|FATAL|CRITICAL)\b)`,
			`^(?:Host key verification failed|Permission denied|Connection (?:refused|reset|closed|timed out)|Segmentation fault|Failed to |Unable to |Could not |Cannot |Unit \S+ (?:could )?not |Job for \S+ failed|thread '.*' panicked)`,
			`\blevel=(?i:error|fatal)\b`,
		}, "|"))
	})
	// advice is a line with the shape of an error that a tool prints beside one.
	advice = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^(?:hint|note|warning|warn|info|debug|description):`)
	})
	// logTime is the time, and for a journal line the host, before a message.
	logTime = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:\[?(?:\d{4}[-/]\d\d[-/]\d\d[T ])?\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?\]?|[A-Z][a-z]{2} [ \d]\d \d\d:\d\d:\d\d \S+)\s+`)
	})
	volatile = sync.OnceValue(func() []rule {
		return []rule{
			{regexp.MustCompile(`\b\d{4}-\d\d-\d\d(?:[T ]\d\d:\d\d(?::\d\d)?(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?)?`), "<time>"},
			{regexp.MustCompile(`\b\d\d:\d\d:\d\d(?:[.,]\d+)?\b`), "<time>"},
			{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "<id>"},
			{regexp.MustCompile(`(?:/private)?(?:/var)?/tmp/[^\s:'",)]+|/var/folders/[^\s:'",)]+`), "<tmp>"},
			{regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`), "<hex>"},
			{regexp.MustCompile(`\b(?:[0-9]+[a-f]|[a-f]+[0-9])[0-9a-f]{5,}\b`), "<hex>"},
			{regexp.MustCompile(`(?i)\b(pid|process|line|column|col)([ =:#]+)\d+`), "$1$2<n>"},
			{regexp.MustCompile(`(\.[A-Za-z][A-Za-z0-9]*):\d+(?::\d+)?`), "$1:<n>"},
			{regexp.MustCompile(`\[\d+\]`), "[<n>]"},
			{regexp.MustCompile(`\b\d+(?:\.\d+)?(ms|s|m)\b`), "<n>$1"},
			{regexp.MustCompile(`\b\d{5,}\b`), "<n>"},
		}
	})
)

// errorIn returns a trimmed line that has the shape of an error, without its log
// time, or "". The words are a cheap necessary condition: the pattern is too
// slow to try on every line of a long output.
func errorIn(line string) string {
	lower := strings.ToLower(line)
	if !strings.HasPrefix(line, "E  ") && !slices.ContainsFunc(errorWords, func(word string) bool { return strings.Contains(lower, word) }) {
		return ""
	}
	line = line[len(logTime().FindString(line)):]
	if !errorLine().MatchString(line) || advice().MatchString(line) {
		return ""
	}
	return line
}

var errorWords = []string{"err", "fa", "panic", "exc", "e: ", "critical", "denied", "ref", "connection", "can", "could", "un", "inv", "mis", "not ", "no such", "timed", "***"}

// Signature reduces error output to one stable line: the first line with the
// shape of an error, with times, process IDs, temporary paths, addresses and
// line numbers replaced and secrets and the home directory redacted. It returns
// "" when no line has that shape: a command that prints a file and then exits
// nonzero says nothing about what went wrong. The miner and the live hook must
// agree on it, so both call this function.
func Signature(text string) string {
	if len(text) > 2*signatureWindow {
		text = text[:signatureWindow] + "\n" + text[len(text)-signatureWindow:]
	}
	text = ansi().ReplaceAllString(strings.ToValidUTF8(text, ""), "")
	found := ""
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if found = errorIn(line); found != "" {
			break
		}
	}
	// Redaction comes before the cut below, which could leave half a secret that
	// no pattern recognises.
	found = redact.Text(strings.ToValidUTF8(found[:min(len(found), maxErrorLine)], ""))
	for _, rule := range volatile() {
		found = rule.pattern.ReplaceAllString(found, rule.with)
	}
	found = strings.Join(strings.Fields(found), " ")
	if len(found) > maxSignature {
		found = found[:maxSignature]
		for !utf8.ValidString(found) {
			found = found[:len(found)-1]
		}
	}
	return found
}
