package gate

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/graydeon/mousa/internal/mousa"
)

// minText is the least note text worth showing when a note must be cut.
const minText = 40

// render states the passages as facts within budget bytes and returns the ones
// it used, or "" when nothing useful fits. topic counts all notes on the topic,
// also those that are not shown again.
func render(found trigger, passages []mousa.Passage, topic, budget int) (string, []mousa.Passage) {
	if topic == 1 {
		lead := "Memory note "
		if found.exact(passages[0]) {
			lead = "This error is recorded in memory note "
		}
		text := entry(lead, passages[0], budget, found.exact(passages[0]))
		return text, passages[:1]
	}
	for count := min(len(passages), 3); count > 0; count-- {
		text := fmt.Sprintf("Conflicting memory: %d unreconciled notes cover this topic. Newest first:", topic)
		for i, p := range passages[:count] {
			share := (budget-len(text))/(count-i) - 1
			line := entry("- ", p, share, found.exact(p))
			if line == "" {
				text = ""
				break
			}
			text += "\n" + line
		}
		if text != "" {
			return text, passages[:count]
		}
	}
	return "", nil
}

// renderCompact lists earlier notes, dropping what does not fit.
func renderCompact(notes []mousa.Passage, budget int) (string, []mousa.Passage) {
	text := "Memory notes shown earlier in this session, still current:"
	var shown []mousa.Passage
	for _, p := range notes {
		line := entry("- ", p, min(DefaultBudgetBytes, budget-len(text)-1), false)
		if line == "" {
			break
		}
		text += "\n" + line
		shown = append(shown, p)
	}
	if len(shown) == 0 {
		return "", nil
	}
	return text, shown
}

// entry is one line: the link to the passage, its write time and its text. An
// exact match leaves out the error that the agent has just seen.
func entry(lead string, p mousa.Passage, budget int, exact bool) string {
	kind := "document"
	if p.Note != nil {
		kind = "note"
	}
	head := fmt.Sprintf("%s%s (%s %.8s, written %s): ", lead, clean(p.Path), kind, itemKey(p),
		time.UnixMicro(writtenAt(p)).UTC().Format("2006-01-02 15:04 UTC"))
	body := p.Text
	if mined(body) {
		seen, _, _ := strings.Cut(field(body, "Seen: "), ", session ")
		body = fmt.Sprintf("Fix: %s. Command: %s. Seen: %s.", field(body, "Fix: "), field(body, "Command: "), seen)
		if !exact {
			body = fmt.Sprintf("Error: %s. %s", field(p.Text, "Error: "), body)
		}
	}
	body = clean(body)
	room := budget - len(head)
	if body == "" || room < min(len(body), minText) {
		return ""
	}
	if len(body) > room {
		cut := room - len("...")
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = strings.TrimSpace(body[:cut]) + "..."
	}
	return head + body
}

// clean makes stored text safe to quote in a prompt: valid UTF-8 on one line,
// without control or invisible formatting characters or system-reminder tags.
func clean(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	const tag = "system-reminder"
	for i := 0; i+len(tag) <= len(text); {
		if !strings.EqualFold(text[i:i+len(tag)], tag) {
			i++
			continue
		}
		// Removing one tag can join the halves of another, so start over.
		before := strings.TrimSuffix(strings.TrimRight(text[:i], " "), "/")
		text = strings.TrimSuffix(strings.TrimRight(before, " "), "<") + strings.TrimPrefix(strings.TrimLeft(text[i+len(tag):], " "), ">")
		i = 0
	}
	return strings.Join(strings.Fields(text), " ")
}
