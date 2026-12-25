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

// attempt is a shell command and the directory it started in.
type attempt struct{ command, cwd string }

type failure struct {
	attempt
	signature, primary, output, session string
	edited                              string
	left                                int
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
			// After an edit the retry may come behind other commands. Without one
			// the fix is the command itself, so it must be about the same program.
			if f.primary != primary && f.edited == "" {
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
			again, changed := retries(f.attempt, attempt{input.Command, call.CWD})
			fix := ""
			switch {
			case testSummary.MatchString(f.signature):
				// Tests that failed say nothing reusable, whether the code was edited
				// or other tests were run.
			case !again:
				// The same program doing something else is no fix.
				waiting = append(waiting, f)
				continue
			case f.edited != "":
				fix = "edit " + f.edited
			case changed:
				fix = oneLine(redact.Text(input.Command))
			}
			if fix != "" {
				m.found = append(m.found, incident{signature: f.signature, command: redact.Text(f.primary), fix: fix,
					session: f.session, passID: call.ToolUseID, at: call.Time})
			}
		}
		m.open = waiting
	}
}

// retries reports whether a command is another attempt at the failed one, and
// whether anything changed that could have made it pass. The hook tells an agent
// to run what is recorded, so a doubtful pair is no attempt: every step of the
// failed command must come back, in the same directory.
func retries(failed, passed attempt) (again, changed bool) {
	before, after := cue.Steps(failed.command), cue.Steps(passed.command)
	last, end := 0, 0
	for i, step := range before {
		if len(step.Words) == 0 {
			continue
		}
		at := slices.IndexFunc(after, func(other cue.Step) bool { return repeats(step, other) })
		if at < 0 {
			return false, false
		}
		last, end = i+1, max(end, at+1)
	}
	before, after = before[:last], after[:end]
	if last == 0 || directory(failed.cwd, before) != directory(passed.cwd, after) {
		return false, false
	}
	return true, !slices.EqualFunc(effective(before), effective(after), func(a, b cue.Step) bool { return slices.Equal(a.Raw, b.Raw) })
}

// effective drops the steps that only print, and cd, which directory covers.
func effective(steps []cue.Step) []cue.Step {
	return slices.DeleteFunc(slices.Clone(steps), func(step cue.Step) bool {
		return len(step.Words) == 0 && slices.Contains([]string{"cd", "echo", "printf", "set", "true", ":", "#"}, step.Raw[0])
	})
}

// repeats reports whether a step does what the failed one tried to do: the same
// program and subcommand on at least the same operands. Options may come and go,
// but one with another value can select other work, as -run=TestB does.
func repeats(failed, passed cue.Step) bool {
	if failed.Primary != passed.Primary {
		return false
	}
	want, have := operands(failed), operands(passed)
	// With no operand in common, a new one can narrow the work to what never
	// failed: go build, then go build ./cmd/docs.
	if len(want) == 0 && len(have) != 0 {
		return false
	}
	for _, word := range want {
		if !slices.Contains(have, word) {
			return false
		}
	}
	for _, word := range failed.Raw {
		name := setting(word)
		if name != "" && !slices.Contains(passed.Raw, word) &&
			slices.ContainsFunc(passed.Raw, func(other string) bool { return setting(other) == name }) {
			return false
		}
	}
	return true
}

// operands returns the arguments of a step that are no option, setting or
// subcommand. The value of an option counts, since it cannot be told apart.
func operands(step cue.Step) []string {
	subcommand := strings.Fields(step.Primary)[1:]
	var found []string
	for _, word := range step.Words[1:] {
		if len(subcommand) != 0 && word == subcommand[0] {
			subcommand = subcommand[1:]
			continue
		}
		if setting(word) == "" && !strings.HasPrefix(word, "-") {
			found = append(found, word)
		}
	}
	return found
}

var settingName = regexp.MustCompile(`^(?:-[\w.-]+|[A-Za-z_]\w*)$`)

// setting returns the name in --name=value or NAME=value, else "".
func setting(word string) string {
	if name, _, ok := strings.Cut(word, "="); ok && settingName.MatchString(name) {
		return name
	}
	return ""
}

// directory is where the last of the steps runs.
func directory(cwd string, steps []cue.Step) string {
	for _, step := range steps {
		if len(step.Raw) == 2 && step.Raw[0] == "cd" {
			if dir := step.Raw[1]; filepath.IsAbs(dir) {
				cwd = dir
			} else {
				cwd = filepath.Join(cwd, dir)
			}
		}
	}
	return filepath.Clean(cwd)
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
	m.open = append(m.open, failure{attempt: attempt{command, call.CWD}, signature: signature, primary: primary,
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
