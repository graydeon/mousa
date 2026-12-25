// Package cue turns one Claude Code hook payload into the few exact terms that
// are worth looking up in memory. Only Decode reads and only RepoRoot looks at
// the file system.
package cue

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// Hook event names as Claude Code sends them. SessionStartCompact is the
// --event spelling for SessionStart with source "compact".
const (
	PostToolUse         = "PostToolUse"
	PostToolUseFailure  = "PostToolUseFailure"
	SessionStart        = "SessionStart"
	SessionStartCompact = "SessionStartCompact"
)

// MaxPayloadBytes bounds one hook payload in memory.
const MaxPayloadBytes = 16 << 20

// Event is the part of a hook payload Mousa reads.
type Event struct {
	SessionID    string          `json:"session_id"`
	CWD          string          `json:"cwd"`
	Name         string          `json:"hook_event_name"`
	Source       string          `json:"source"`
	ToolName     string          `json:"tool_name"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	Error        string          `json:"error"`
	IsInterrupt  bool            `json:"is_interrupt"`
}

// keptString is how much of each end of a long JSON string Decode keeps. It
// leaves Signature its full window of decoded text.
const keptString = 2 * signatureWindow

// Decode reads one payload and rejects anything past MaxPayloadBytes. It
// consumes an oversized payload to the end so that the writer never sees a
// broken pipe, and keeps only the head and tail of very long strings.
func Decode(r io.Reader) (Event, error) {
	var event Event
	var data bytes.Buffer
	if _, err := data.ReadFrom(io.LimitReader(r, MaxPayloadBytes+1)); err != nil {
		return event, err
	}
	if data.Len() > MaxPayloadBytes {
		_, err := io.Copy(io.Discard, r)
		return event, errors.Join(errors.New("hook payload is too large"), err)
	}
	return event, json.Unmarshal(trimStrings(data.Bytes()), &event)
}

// trimStrings cuts the middle out of long JSON string literals without parsing
// the rest, so a payload of megabytes costs one memory scan.
func trimStrings(data []byte) []byte {
	if len(data) <= 2*keptString {
		return data
	}
	var out []byte
	for {
		open := bytes.IndexByte(data, '"')
		if open < 0 {
			return append(out, data...)
		}
		end := open + 1
		for end < len(data) && data[end] != '"' {
			if data[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(data) {
			return append(out, data...)
		}
		if value := data[open+1 : end]; len(value) > 2*keptString {
			out = append(out, data[:open+1]...)
			out = append(out, value[:escapeBoundary(value, keptString)]...)
			out = append(out, `\n`...)
			out = append(out, value[escapeBoundary(value, len(value)-keptString):]...)
			out = append(out, '"')
		} else {
			out = append(out, data[:end+1]...)
		}
		data = data[end+1:]
	}
}

// escapeBoundary returns the last position at or before i that does not split a
// JSON escape. A split UTF-8 rune needs no care: decoding replaces it.
func escapeBoundary(value []byte, i int) int {
	for back := 1; back <= 5 && back <= i; back++ {
		if value[i-back] != '\\' {
			continue
		}
		before := bytes.TrimRight(value[:i-back], `\`)
		if starts := (i-back-len(before))%2 == 0; starts && (back == 1 || value[i-back+1] == 'u') {
			return i - back
		}
		break
	}
	return i
}
