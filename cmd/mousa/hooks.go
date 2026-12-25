package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/redact"
)

// servedHookTimeout leaves room for a served query, which crosses a socket.
const servedHookTimeout = "150ms"

// wantedHooks are the Claude Code entries Mousa owns, one per event.
var wantedHooks = []struct{ event, matcher, argument string }{
	{cue.PostToolUseFailure, "", cue.PostToolUseFailure},
	{cue.PostToolUse, "Bash|Edit|Write|Read", cue.PostToolUse},
	{cue.SessionStart, "compact", cue.SessionStartCompact},
}

func hooksCommand(endpoint string, memoryFlags, args []string) error {
	if len(args) == 0 || (args[0] != "install" && args[0] != "uninstall") {
		return usageError{"hooks requires install or uninstall"}
	}
	flags := newCommandFlags("hooks " + args[0])
	claudeDir := flags.String("claude-dir", "", "Claude Code configuration directory")
	if err := flags.Parse(args[1:]); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 {
		return usageError{"hooks " + args[0] + " takes no arguments"}
	}
	dir, err := resolveClaudeDir(*claudeDir)
	if err != nil {
		return err
	}
	changed, err := editHooks(dir, args[0] == "install", endpoint != "", memoryFlags)
	if err != nil {
		return err
	}
	state := "unchanged"
	if changed {
		state = args[0] + "ed"
	}
	fmt.Printf("hooks: %s in %s\n", state, redact.Text(filepath.Join(dir, "settings.json")))
	return nil
}

func resolveClaudeDir(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot resolve the home directory; pass --claude-dir")
	}
	return filepath.Join(home, ".claude"), nil
}

// editHooks installs or removes Mousa's entries in <dir>/settings.json and
// reports whether it wrote. Everything it does not own keeps its bytes apart
// from whitespace. A change is preceded by a backup beside the file.
func editHooks(dir string, install, served bool, memoryFlags []string) (bool, error) {
	executable, err := os.Executable()
	if err != nil {
		return false, errors.New("cannot resolve the path of this binary")
	}
	path := filepath.Join(dir, "settings.json")
	target := path
	mode := fs.FileMode(0o600)
	original, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Lstat(path); err == nil {
			return false, errors.New("settings.json is a link to a missing file")
		}
		if !install {
			return false, nil
		}
	case err != nil:
		return false, fmt.Errorf("read settings.json: %w", err)
	default:
		if target, err = filepath.EvalSymlinks(path); err != nil {
			return false, fmt.Errorf("resolve settings.json: %w", err)
		}
		info, err := os.Stat(target)
		if err != nil {
			return false, fmt.Errorf("read settings.json: %w", err)
		}
		mode = info.Mode().Perm()
	}
	source := original
	if source == nil {
		source = []byte("{}")
	}
	updated, changed, err := rewriteHooks(source, executable, install, served, memoryFlags)
	if err != nil {
		return false, fmt.Errorf("settings.json was not changed: %w", err)
	}
	if !changed {
		return false, nil
	}
	if original == nil {
		updated = append(updated, '\n')
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, err
		}
	} else {
		if bytes.HasSuffix(original, []byte("\n")) {
			updated = append(updated, '\n')
		}
		backup := path + ".mousa-backup-" + time.Now().UTC().Format("20060102T150405.000000000Z")
		if err := writeNewFile(backup, original, mode); err != nil {
			return false, fmt.Errorf("back up settings.json: %w", err)
		}
	}
	temporary := fmt.Sprintf("%s.mousa-tmp-%d", target, os.Getpid())
	if err := writeNewFile(temporary, updated, mode); err != nil {
		return false, fmt.Errorf("write settings.json: %w", err)
	}
	if err := os.Rename(temporary, target); err != nil {
		_ = os.Remove(temporary)
		return false, fmt.Errorf("replace settings.json: %w", err)
	}
	return true, nil
}

func writeNewFile(path string, data []byte, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	// The umask must not narrow or widen the mode being preserved.
	err = file.Chmod(mode)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

// jsonObject keeps members in file order with their values' exact bytes.
type jsonObject []jsonMember

type jsonMember struct {
	name  string
	value json.RawMessage
}

func parseObject(data []byte) (jsonObject, error) {
	if !json.Valid(data) {
		return nil, errors.New("invalid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	object := jsonObject{}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil, errors.New("invalid JSON")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil && !errors.Is(err, io.EOF) {
			return nil, errors.New("invalid JSON")
		}
		if object.index(name) >= 0 {
			return nil, fmt.Errorf("duplicate key %q", name)
		}
		object = append(object, jsonMember{name, value})
	}
	return object, nil
}

func (object jsonObject) index(name string) int {
	return slices.IndexFunc(object, func(m jsonMember) bool { return m.name == name })
}

func (object jsonObject) get(name string) json.RawMessage {
	if i := object.index(name); i >= 0 {
		return object[i].value
	}
	return nil
}

// set replaces or appends a member; a nil value removes it.
func (object jsonObject) set(name string, value json.RawMessage) jsonObject {
	i := object.index(name)
	switch {
	case i < 0 && value != nil:
		return append(object, jsonMember{name, value})
	case i < 0:
		return object
	case value == nil:
		return slices.Delete(object, i, i+1)
	}
	object[i].value = value
	return object
}

// encode writes compact framing around the untouched values. json.Marshal
// would rewrite strings inside them.
func (object jsonObject) encode() json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, member := range object {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(jsonString(member.name))
		out.WriteByte(':')
		out.Write(member.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

func jsonString(value string) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value) // a string always encodes
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

func jsonArray(values []json.RawMessage) json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('[')
	for i, value := range values {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(value)
	}
	out.WriteByte(']')
	return out.Bytes()
}

// hookWords returns the program and arguments of a settings command when it
// runs Mousa's hook, else nil.
func hookWords(command, executable string) []string {
	segments := cue.Words(command)
	if len(segments) != 1 {
		return nil
	}
	words := segments[0]
	at := 1
	if len(words) > 2 && (words[1] == "-store" || words[1] == "-endpoint") {
		at = 3
	}
	if len(words) < at+2 || words[at] != "hook" || !strings.HasPrefix(words[at+1], "--event") {
		return nil
	}
	if strings.TrimSuffix(filepath.Base(words[0]), ".exe") != "mousa" && words[0] != executable {
		return nil
	}
	return words
}

// hookGroup is one matcher group of an event, split into Mousa's entries and
// the rest.
type hookGroup struct {
	matcher string
	members jsonObject
	ours    []json.RawMessage
	others  []json.RawMessage
}

func splitGroup(raw json.RawMessage, executable string) hookGroup {
	var group hookGroup
	members, err := parseObject(raw)
	if err != nil {
		return group // not ours to judge; it is kept as it is
	}
	group.members = members
	_ = json.Unmarshal(members.get("matcher"), &group.matcher)
	var entries []json.RawMessage
	_ = json.Unmarshal(members.get("hooks"), &entries)
	for _, entry := range entries {
		var hook struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(entry, &hook) == nil && hookWords(hook.Command, executable) != nil {
			group.ours = append(group.ours, entry)
		} else {
			group.others = append(group.others, entry)
		}
	}
	return group
}

func compactJSON(raw []byte) string {
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return ""
	}
	return out.String()
}

func shellQuote(path string) string {
	plain := func(r rune) bool {
		return strings.ContainsRune("/._-+", r) || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
	}
	if strings.IndexFunc(path, func(r rune) bool { return !plain(r) }) < 0 {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

func hookEntry(executable, argument string, served bool, memoryFlags []string) json.RawMessage {
	command := shellQuote(executable)
	for _, word := range memoryFlags {
		command += " " + shellQuote(word)
	}
	command += " hook --event " + argument
	if served {
		command += " --timeout " + servedHookTimeout
	}
	return jsonObject{
		{"type", jsonString("command")},
		{"command", jsonString(command)},
		{"timeout", json.RawMessage("5")},
	}.encode()
}

// rewriteHooks returns settings with Mousa's entries as requested. An event
// that already holds exactly the wanted entry is not touched, and only
// containers emptied here are removed.
func rewriteHooks(data []byte, executable string, install, served bool, memoryFlags []string) ([]byte, bool, error) {
	settings, err := parseObject(data)
	if err != nil {
		return nil, false, err
	}
	hooks := jsonObject{}
	if raw := settings.get("hooks"); raw != nil {
		if hooks, err = parseObject(raw); err != nil {
			return nil, false, fmt.Errorf("hooks: %w", err)
		}
	}
	events := []string{}
	for _, member := range hooks {
		events = append(events, member.name)
	}
	if install {
		for _, want := range wantedHooks {
			if !slices.Contains(events, want.event) {
				events = append(events, want.event)
			}
		}
	}
	changed, emptied := false, false
	for _, event := range events {
		var groups []json.RawMessage
		if raw := hooks.get(event); raw != nil {
			if err := json.Unmarshal(raw, &groups); err != nil {
				return nil, false, fmt.Errorf("hooks.%s is not an array", event)
			}
		}
		var wantEntry json.RawMessage
		wantMatcher := ""
		for _, want := range wantedHooks {
			if install && want.event == event {
				wantEntry, wantMatcher = hookEntry(executable, want.argument, served, memoryFlags), want.matcher
			}
		}
		var split []hookGroup
		found, exact := 0, false
		for _, raw := range groups {
			group := splitGroup(raw, executable)
			split = append(split, group)
			for _, entry := range group.ours {
				found++
				exact = group.matcher == wantMatcher && compactJSON(entry) == string(wantEntry)
			}
		}
		if wantEntry == nil && found == 0 || wantEntry != nil && found == 1 && exact {
			continue
		}
		kept := []json.RawMessage{}
		for i, group := range split {
			switch {
			case len(group.ours) == 0:
				kept = append(kept, groups[i])
			case len(group.others) != 0:
				kept = append(kept, group.members.set("hooks", jsonArray(group.others)).encode())
			}
		}
		if wantEntry != nil {
			group := jsonObject{}
			if wantMatcher != "" {
				group = group.set("matcher", jsonString(wantMatcher))
			}
			kept = append(kept, group.set("hooks", jsonArray([]json.RawMessage{wantEntry})).encode())
		}
		changed = true
		if len(kept) == 0 {
			hooks, emptied = hooks.set(event, nil), true
		} else {
			hooks = hooks.set(event, jsonArray(kept))
		}
	}
	if !changed {
		return nil, false, nil
	}
	if emptied && len(hooks) == 0 {
		settings = settings.set("hooks", nil)
	} else {
		settings = settings.set("hooks", hooks.encode())
	}
	var out bytes.Buffer
	if err := json.Indent(&out, settings.encode(), "", indentOf(data)); err != nil {
		return nil, false, errors.New("cannot format the result")
	}
	return out.Bytes(), true, nil
}

// indentOf is the file's own indentation, two spaces if it shows none.
func indentOf(data []byte) string {
	if _, rest, ok := bytes.Cut(data, []byte("\n")); ok {
		if n := len(rest) - len(bytes.TrimLeft(rest, " \t")); n > 0 {
			return string(rest[:n])
		}
	}
	return "  "
}
