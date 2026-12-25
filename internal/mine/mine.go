package mine

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/redact"
)

const (
	// DefaultMaxSessions bounds a scan to the newest transcripts.
	DefaultMaxSessions = 300
	maxPatterns        = 200
	// A fix is looked for among this many tool calls after the failure.
	window      = 8
	minSeen     = 2
	maxFixBytes = 500
)

// Pattern is one recurring error and what made it pass. Every field is safe to
// store.
type Pattern struct {
	Signature string
	Command   string
	Fix       string
	Seen      int
	Last      time.Time
	SessionID string
}

// Path is where the pattern's note lives.
func (p Pattern) Path() string {
	sum := sha256.Sum256([]byte(p.Signature))
	return fmt.Sprintf("gotchas/%x", sum[:6])
}

// Note is the note body. Its format is read by the hook.
func (p Pattern) Note() string {
	return fmt.Sprintf("Error: %s\nCommand: %s\nFix: %s\nSeen: %d times, last %s, session %s\n",
		p.Signature, p.Command, p.Fix, p.Seen, p.Last.UTC().Format(time.RFC3339), p.SessionID)
}

// incident is one failure paired with what passed after it.
type incident struct {
	signature, command, fix, session, passID string
	at                                       time.Time
}

type failure struct {
	signature, primary, command, output, session string
	edited                                       string
	left                                         int
}

// occurrence is one time an error came up. Failed retries of the same error
// belong to the occurrence that they follow.
type occurrence struct {
	signature, failID, session string
	at                         time.Time
}

type miner struct {
	open  []failure
	seen  []occurrence
	found []incident
}

var testSummary = regexp.MustCompile(`^(--- )?FAIL\b|\bFAILED\b|(?i)\b\d+ (tests? )?(failed|failures?)\b`)

var placeholder = regexp.MustCompile(`<[a-z]+>`)

// useful rejects signatures too thin to recognise an error by.
func useful(signature string) bool {
	words := 0
	for field := range strings.FieldsSeq(placeholder.ReplaceAllString(signature, "")) {
		if strings.IndexFunc(field, unicode.IsLetter) >= 0 {
			words++
		}
	}
	return words >= 2 && len(signature) >= 8
}

func (m *miner) add(call Call) {
	var input struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Notebook string `json:"notebook_path"`
	}
	_ = json.Unmarshal(call.Input, &input)
	live := m.open[:0]
	for _, f := range m.open {
		if f.left--; f.left >= 0 && f.session == call.SessionID {
			live = append(live, f)
		}
	}
	m.open = live

	switch call.ToolName {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		file := cmp.Or(input.FilePath, input.Notebook)
		base := filepath.Base(file)
		if call.IsError || file == "" || len(base) < 3 {
			return
		}
		for i, f := range m.open {
			if strings.Contains(f.command, base) || strings.Contains(f.output, base) {
				m.open[i].edited = relative(call.CWD, file)
			}
		}
	case "Bash":
		primary := cue.PrimaryCommand(input.Command)
		if primary == "" {
			return
		}
		if call.IsError {
			m.fail(call, primary, input.Command)
			return
		}
		signature := ""
		waiting := m.open[:0]
		for _, f := range m.open {
			if f.primary != primary {
				waiting = append(waiting, f)
				continue
			}
			if signature == "" {
				signature = cue.Signature(call.Output)
			}
			// A pipeline can exit 0 and still print the same error.
			if signature == f.signature {
				waiting = append(waiting, f)
				continue
			}
			fix := ""
			switch {
			case input.Command != f.command:
				if !retries(f.command, input.Command) {
					// The same program doing something else is no fix.
					waiting = append(waiting, f)
					continue
				}
				fix = oneLine(redact.Text(input.Command))
			case f.edited != "" && !testSummary.MatchString(f.signature):
				fix = "edit " + f.edited
			}
			if fix != "" {
				m.found = append(m.found, incident{signature: f.signature, command: redact.Text(primary), fix: fix,
					session: f.session, passID: call.ToolUseID, at: call.Time})
			}
		}
		m.open = waiting
	}
}

// retries reports whether a command is another attempt at the failed one: they
// share at least half of the arguments of the shorter command.
func retries(failed, passed string) bool {
	arguments := func(command string) map[string]bool {
		set := map[string]bool{}
		for _, words := range cue.Words(command[:min(len(command), 4<<10)]) {
			for _, word := range words[1:] {
				set[word] = true
			}
		}
		return set
	}
	a, b := arguments(failed), arguments(passed)
	shared := 0
	for word := range a {
		if b[word] {
			shared++
		}
	}
	return 2*shared >= min(len(a), len(b))
}

// fail opens a failure. Only a command that ran and exited nonzero counts: a
// denial, rejection or interrupt carries no exit code, or a signal's.
func (m *miner) fail(call Call, primary, command string) {
	rest, ok := strings.CutPrefix(call.Output, "Exit code ")
	if !ok {
		return
	}
	line, _, _ := strings.Cut(rest, "\n")
	if code, err := strconv.Atoi(strings.TrimSpace(line)); err != nil || code == 130 || code == 137 || code == 143 {
		return
	}
	signature := cue.Signature(call.Output)
	// An error about one scratch file says nothing about the next one.
	if !useful(signature) || strings.Contains(signature, redact.Marker) || strings.Contains(signature, "<tmp>") {
		return
	}
	output := call.Output
	if len(output) > 8<<10 {
		output = output[:4<<10] + output[len(output)-4<<10:]
	}
	if !slices.ContainsFunc(m.open, func(f failure) bool { return f.signature == signature }) {
		m.seen = append(m.seen, occurrence{signature, call.ToolUseID, call.SessionID, call.Time})
	}
	m.open = append(m.open, failure{signature: signature, primary: primary, command: command,
		output: output, session: call.SessionID, left: window})
}

func relative(cwd, file string) string {
	if rel, err := filepath.Rel(cwd, file); err == nil && filepath.IsLocal(rel) {
		file = rel
	}
	return oneLine(redact.Text(file))
}

// oneLine joins a command onto one bounded line. A heredoc body is dropped.
func oneLine(command string) string {
	command = strings.ReplaceAll(command, "\\\n", " ")
	var lines []string
	for line := range strings.SplitSeq(command, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		lines = append(lines, line)
		if strings.Contains(line, "<<") {
			lines = append(lines, "...")
			break
		}
	}
	text := strings.ToValidUTF8(strings.Join(lines, "; "), "")
	if len(text) > maxFixBytes {
		text = text[:maxFixBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		text += " ..."
	}
	return text
}

// Patterns mines the transcripts and returns the recurring fixes, most seen
// first. A file that cannot be read is skipped.
func Patterns(paths []string) []Pattern {
	perFile := make([]miner, len(paths))
	jobs := make(chan int)
	var group sync.WaitGroup
	for range min(8, runtime.GOMAXPROCS(0)) {
		group.Go(func() {
			for i := range jobs {
				m := &perFile[i]
				_ = File(paths[i], func(call Call) bool {
					m.add(call)
					return true
				})
			}
		})
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	group.Wait()
	var seen []occurrence
	var found []incident
	for _, m := range perFile {
		seen, found = append(seen, m.seen...), append(found, m.found...)
	}
	return rank(seen, found)
}

// rank keeps the errors that came up at least minSeen times and were fixed at
// least once.
func rank(occurrences []occurrence, incidents []incident) []Pattern {
	// A resumed session repeats rows in a second file.
	failed := map[string]bool{}
	times := map[string][]occurrence{}
	for _, one := range occurrences {
		if !failed[one.failID] {
			failed[one.failID] = true
			times[one.signature] = append(times[one.signature], one)
		}
	}
	// Newest first, so the first incident of a group dates it. The other keys
	// only make the result independent of file order.
	slices.SortFunc(incidents, func(a, b incident) int {
		return cmp.Or(b.at.Compare(a.at), strings.Compare(a.signature, b.signature),
			strings.Compare(a.fix, b.fix), strings.Compare(a.session, b.session))
	})
	// One passing call is one fix however often it was retried or copied.
	type sighting struct{ signature, passID string }
	seen := map[sighting]bool{}
	bySignature := map[string][]incident{}
	for _, one := range incidents {
		key := sighting{one.signature, one.passID}
		if seen[key] {
			continue
		}
		seen[key] = true
		bySignature[one.signature] = append(bySignature[one.signature], one)
	}
	var patterns []Pattern
	for _, signature := range slices.Sorted(maps.Keys(bySignature)) {
		group := bySignature[signature]
		if len(times[signature]) < minSeen {
			continue
		}
		last := slices.MaxFunc(times[signature], func(a, b occurrence) int {
			return cmp.Or(a.at.Compare(b.at), strings.Compare(a.session, b.session))
		})
		counts := map[string]int{}
		for _, one := range group {
			counts[one.fix]++
		}
		best := group[0]
		for _, one := range group {
			if counts[one.fix] > counts[best.fix] {
				best = one
			}
		}
		patterns = append(patterns, Pattern{Signature: signature, Command: best.command, Fix: best.fix,
			Seen: len(times[signature]), Last: last.at, SessionID: oneLine(redact.Text(last.session))})
	}
	slices.SortStableFunc(patterns, func(a, b Pattern) int {
		return cmp.Or(cmp.Compare(b.Seen, a.Seen), b.Last.Compare(a.Last))
	})
	return patterns[:min(len(patterns), maxPatterns)]
}
