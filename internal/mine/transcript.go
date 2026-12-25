// Package mine reads Claude Code transcripts and finds errors that were fixed
// more than once. It only reads; nothing is written here.
package mine

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	maxLineBytes = 16 << 20
	maxPending   = 1024
)

// Call is one finished tool call.
type Call struct {
	SessionID string
	CWD       string
	Time      time.Time // when the call was made
	ToolName  string
	ToolUseID string
	Input     json.RawMessage
	Output    string
	IsError   bool
}

type row struct {
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId"`
	CWD       string    `json:"cwd"`
	Timestamp time.Time `json:"timestamp"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// File calls yield for every finished tool call in one transcript, in the order
// their results appear, until yield returns false.
func File(path string, yield func(Call) bool) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return Read(file, yield)
}

// Read is File over an open transcript. Malformed and oversized lines are
// skipped; only a read failure is an error.
func Read(r io.Reader, yield func(Call) bool) error {
	reader := bufio.NewReaderSize(r, 64<<10)
	pending := map[string]Call{}
	var line []byte
	for {
		line = line[:0]
		long := false
		var err error
		for {
			var part []byte
			part, err = reader.ReadSlice('\n')
			if long = long || len(line)+len(part) > maxLineBytes; !long {
				line = append(line, part...)
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				break
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		// Most rows are not tool traffic; do not decode them.
		if !long && (bytes.Contains(line, []byte(`"tool_use"`)) || bytes.Contains(line, []byte(`"tool_result"`))) {
			var parsed row
			var blocks []block
			if json.Unmarshal(line, &parsed) == nil && json.Unmarshal(parsed.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					switch {
					case parsed.Type == "assistant" && b.Type == "tool_use" && b.ID != "":
						if len(pending) >= maxPending {
							clear(pending)
						}
						pending[b.ID] = Call{SessionID: parsed.SessionID, CWD: parsed.CWD, Time: parsed.Timestamp,
							ToolName: b.Name, ToolUseID: b.ID, Input: b.Input}
					case parsed.Type == "user" && b.Type == "tool_result":
						call, ok := pending[b.ToolUseID]
						if !ok {
							continue
						}
						delete(pending, b.ToolUseID)
						call.Output, call.IsError = resultText(b.Content), b.IsError
						if !yield(call) {
							return nil
						}
					}
				}
			}
		}
		if err != nil {
			return nil
		}
	}
}

func resultText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []textPart
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var out []string
	for _, part := range parts {
		if part.Type == "text" {
			out = append(out, part.Text)
		}
	}
	return strings.Join(out, "\n")
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Transcripts lists the newest max transcript files under dir by modification
// time, newest first. A missing dir has none.
func Transcripts(dir string, max int) ([]string, error) {
	type found struct {
		path string
		at   time.Time
	}
	// WalkDir does not follow a symlinked root.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	var all []found
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == dir && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		if entry.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") {
			if info, err := entry.Info(); err == nil {
				all = append(all, found{path, info.ModTime()})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, func(a, b found) int {
		return cmp.Or(b.at.Compare(a.at), strings.Compare(a.path, b.path))
	})
	paths := make([]string, min(len(all), max))
	for i := range paths {
		paths[i] = all[i].path
	}
	return paths, nil
}
