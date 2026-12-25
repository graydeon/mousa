package main

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/mine"
)

//go:embed testdata/*.jsonl
var fixtures embed.FS

const fixtureCWD = "/work/harbor"

// step is one tool call, or a compaction boundary, which is not a call.
type step struct {
	event   cue.Event
	compact bool
	// rescue names the fixture notes that would help here. Empty means that an
	// injection here is a false interruption.
	rescue []string
}

type session struct {
	name  string
	steps []step
}

// memoryNote is one note to seed, named for the fixtures' labels.
type memoryNote struct{ name, path, text string }

// line is one line of a fixture. Exactly one of note, gotcha, bash, tool,
// compact or filler says what it is.
type line struct {
	Note string `json:"note"`
	Path string `json:"path"`
	Text string `json:"text"`

	// A gotcha is a note in the miner's format, from a raw error.
	Gotcha  string `json:"gotcha"`
	Command string `json:"command"`
	Fix     string `json:"fix"`
	Seen    int    `json:"seen"`

	Bash   string `json:"bash"`
	Tool   string `json:"tool"`
	File   string `json:"file"`
	Error  string `json:"error"`
	Output string `json:"output"`

	Compact bool     `json:"compact"`
	Filler  int      `json:"filler"`
	Rescue  []string `json:"rescue"`
}

// readFixtures returns the committed suite: one session per file, and the notes
// of all files, which share one store.
func readFixtures() ([]session, []memoryNote, error) {
	names, err := fs.Glob(fixtures, "testdata/*.jsonl")
	if err != nil {
		return nil, nil, err
	}
	var sessions []session
	var notes []memoryNote
	known := map[string]bool{}
	for _, file := range names {
		data, err := fixtures.ReadFile(file)
		if err != nil {
			return nil, nil, err
		}
		s := session{name: strings.TrimSuffix(strings.TrimPrefix(file, "testdata/"), ".jsonl")}
		filled := 0
		for number, text := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var l line
			decoder := json.NewDecoder(strings.NewReader(text))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&l); err != nil {
				return nil, nil, fmt.Errorf("%s:%d: %w", file, number+1, err)
			}
			for _, name := range l.Rescue {
				if !known[name] {
					return nil, nil, fmt.Errorf("%s:%d: unknown note %q", file, number+1, name)
				}
			}
			switch {
			case l.Note != "":
				notes, known[l.Note] = append(notes, memoryNote{l.Note, l.Path, l.Text}), true
			case l.Gotcha != "":
				p := mine.Pattern{Signature: cue.Signature(l.Error), Command: l.Command, Fix: l.Fix, Seen: l.Seen,
					Last: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC), SessionID: "earlier"}
				notes, known[l.Gotcha] = append(notes, memoryNote{l.Gotcha, p.Path(), p.Note()}), true
			case l.Compact:
				s.steps = append(s.steps, step{compact: true, rescue: l.Rescue,
					event: cue.Event{SessionID: s.name, CWD: fixtureCWD, Name: cue.SessionStartCompact, Source: "compact"}})
			case l.Filler > 0:
				for range l.Filler {
					tool, input, output := filler(filled)
					filled++
					s.steps = append(s.steps, step{event: toolEvent(s.name, fixtureCWD, tool, input, output, false)})
				}
			case l.Bash != "" || l.Tool != "":
				tool, input := l.Tool, map[string]string{"file_path": fixtureCWD + "/" + l.File}
				if l.Bash != "" {
					tool, input = "Bash", map[string]string{"command": l.Bash}
				}
				raw, err := json.Marshal(input)
				if err != nil {
					return nil, nil, err
				}
				output, failed := l.Output, l.Error != ""
				if failed {
					output = "Exit code 1\n" + l.Error
				}
				s.steps = append(s.steps, step{rescue: l.Rescue, event: toolEvent(s.name, fixtureCWD, tool, raw, output, failed)})
			default:
				return nil, nil, fmt.Errorf("%s:%d: nothing to replay", file, number+1)
			}
		}
		sessions = append(sessions, s)
	}
	return sessions, notes, nil
}

// filler is the n-th ordinary successful call of a fixture session. Each edit
// goes to a new file, so filler alone never looks like thrash.
func filler(n int) (tool string, input json.RawMessage, output string) {
	areas := []string{"ingest", "render", "schedule", "billing", "search", "export", "auth"}
	area := areas[n%len(areas)]
	file := fmt.Sprintf("%s/internal/%s/step%d.go", fixtureCWD, area, n)
	var value map[string]string
	switch n % 6 {
	case 0:
		tool, value = "Read", map[string]string{"file_path": file}
	case 1:
		tool, value = "Bash", map[string]string{"command": "rg -n func internal/" + area}
	case 2:
		tool, value = "Edit", map[string]string{"file_path": file}
	case 3:
		tool, value = "Bash", map[string]string{"command": "git status --short"}
	case 4:
		tool, value, output = "Bash", map[string]string{"command": "go test ./internal/" + area}, "ok"
	case 5:
		tool, value = "Grep", map[string]string{"pattern": area}
	}
	input, _ = json.Marshal(value)
	return tool, input, output
}

// toolEvent is the hook payload of a finished call. A failed call is a
// PostToolUseFailure with the error, any other a PostToolUse.
func toolEvent(sessionID, cwd, tool string, input json.RawMessage, output string, failed bool) cue.Event {
	event := cue.Event{SessionID: sessionID, CWD: cwd, ToolName: tool, ToolInput: input}
	if failed {
		event.Name, event.Error = cue.PostToolUseFailure, output
		return event
	}
	event.Name = cue.PostToolUse
	event.ToolResponse, _ = json.Marshal(map[string]string{"stdout": output})
	return event
}

// readTranscript returns the calls of one Claude Code transcript and its
// compaction boundaries, which are the user rows marked isCompactSummary (see
// adapters/sessions/claude_code.py). mine.Read does the pairing of each part
// between two boundaries.
func readTranscript(path string) ([]step, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var steps []step
	var part bytes.Buffer
	flush := func() error {
		err := mine.Read(&part, func(call mine.Call) bool {
			steps = append(steps, step{event: toolEvent(call.SessionID, call.CWD, call.ToolName, call.Input, call.Output, call.IsError)})
			return true
		})
		part.Reset()
		return err
	}
	reader := bufio.NewReader(file)
	for {
		row, err := reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if bytes.Contains(row, []byte(`"isCompactSummary"`)) {
			var parsed struct {
				Type      string `json:"type"`
				SessionID string `json:"sessionId"`
				CWD       string `json:"cwd"`
				Summary   bool   `json:"isCompactSummary"`
			}
			if json.Unmarshal(row, &parsed) == nil && parsed.Type == "user" && parsed.Summary {
				if err := flush(); err != nil {
					return nil, err
				}
				steps = append(steps, step{compact: true, event: cue.Event{SessionID: parsed.SessionID, CWD: parsed.CWD, Name: cue.SessionStartCompact, Source: "compact"}})
				row = nil
			}
		}
		if bytes.Contains(row, []byte(`"tool_use"`)) || bytes.Contains(row, []byte(`"tool_result"`)) {
			part.Write(row)
		}
		if err != nil {
			return steps, flush()
		}
	}
}
