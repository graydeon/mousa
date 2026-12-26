package cue

import (
	"cmp"
	"encoding/json"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// maxCommand bounds how much of a shell command is parsed. What follows is
// almost always a here-document.
const maxCommand = 4 << 10

// Cue is what one tool call says about itself.
type Cue struct {
	// Signature is set only for a failure.
	Signature string
	// Command is the shell command, bounded; Primary its command and subcommand.
	Command string
	Primary string
	// Touched holds the absolute files that the call read or edited, and Edited
	// the one it edited.
	Touched []string
	Edited  string
	Hosts   []string
	Units   []string
	// Passed reports a test command that succeeded.
	Passed bool
}

// Extract reads the cues of one tool event.
func Extract(event Event) Cue {
	var c Cue
	if event.IsInterrupt {
		return c
	}
	var input struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Notebook string `json:"notebook_path"`
		Path     string `json:"path"` // Pi
	}
	// A tool with other argument types leaves the fields empty.
	_ = json.Unmarshal(event.ToolInput, &input)
	if input.FilePath == "" && input.Notebook == "" {
		input.FilePath = input.Path
	}
	c.Command = input.Command[:min(len(input.Command), maxCommand)]
	c.Primary = PrimaryCommand(c.Command)
	c.Hosts, c.Units = entities(c.Command)
	if text, failed := failure(event); failed {
		c.Signature = Signature(text)
		return c
	}
	switch event.ToolName {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		c.Edited = absolute(event.CWD, input.FilePath+input.Notebook)
		c.Touched = appendPath(c.Touched, c.Edited)
	case "Read", "NotebookRead":
		c.Touched = appendPath(c.Touched, absolute(event.CWD, input.FilePath+input.Notebook))
	case "Bash":
		segments := commandSegments(c.Command)
		if len(segments) != 0 && slices.Contains([]string{"cat", "head", "tail", "less", "sed"}, segments[0][0]) {
			for _, word := range segments[0][1:] {
				if !strings.HasPrefix(word, "-") && strings.ContainsAny(word, "./") && !strings.ContainsAny(word, " *$") {
					c.Touched = appendPath(c.Touched, absolute(event.CWD, word))
				}
			}
		}
		// A pipeline or a later command can hide the exit code of the tests, so
		// the output must not report a failure either.
		c.Passed = slices.ContainsFunc(Steps(c.Command), func(step Step) bool { return isTest(step.Primary) }) &&
			!strings.Contains(string(event.ToolResponse), "FAIL") &&
			!(strings.ContainsAny(c.Command, "|;\n") && printsError(event.ToolResponse))
	}
	return c
}

// failure returns the error text of a failed call. Claude Code reports one as
// PostToolUseFailure, or in PostToolUse as a string that starts with a nonzero
// exit code. Grok sends an object with the exit code. Codex sends the bare
// output of a command and no exit code, so there a line with the shape of an
// error is the only sign.
func failure(event Event) (string, bool) {
	if event.Name == PostToolUseFailure {
		return event.Error, true
	}
	response := string(event.ToolResponse)
	if strings.HasPrefix(response, "{") {
		var result struct {
			ExitCode int    `json:"exit_code"`
			Output   string `json:"output_for_prompt"`
		}
		if json.Unmarshal(event.ToolResponse, &result) != nil || result.ExitCode == 0 {
			return "", false
		}
		return cmp.Or(result.Output, response), true
	}
	var text string
	if !strings.HasPrefix(response, `"`) || json.Unmarshal(event.ToolResponse, &text) != nil {
		return "", false
	}
	if rest, ok := strings.CutPrefix(text, "Exit code "); ok {
		first, _, _ := strings.Cut(rest, "\n")
		code, err := strconv.Atoi(strings.TrimSpace(first))
		return text, err == nil && code != 0
	}
	return text, event.ToolName == "Bash" && Signature(text) != ""
}

// printsError reports whether the output of a call has a line shaped like an error.
func printsError(response json.RawMessage) bool {
	var output struct {
		Stdout, Stderr string
		Prompt         string `json:"output_for_prompt"` // Grok
	}
	if json.Unmarshal(response, &output) != nil {
		_ = json.Unmarshal(response, &output.Stdout)
	}
	return Signature(output.Stdout+"\n"+output.Stderr+"\n"+output.Prompt) != ""
}

func absolute(cwd, path string) string {
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	return filepath.Clean(path)
}

func appendPath(paths []string, path string) []string {
	if path == "" {
		return paths
	}
	return append(paths, path)
}

// RepoRoot walks up from the directory to the nearest .git, or returns "".
func RepoRoot(dir string) string {
	for range 12 {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir || !filepath.IsAbs(dir) {
			break
		}
		dir = parent
	}
	return ""
}

func isTest(primary string) bool {
	if primary == "test" { // test -f x
		return false
	}
	for word := range strings.FieldsSeq(primary) {
		word, _, _ = strings.Cut(word, ":") // npm run test:unit
		switch word {
		case "test", "check", "pytest", "jest", "vitest", "ctest", "rspec", "tox", "nextest":
			return true
		}
	}
	return false
}

// subcommands lists the programs whose first plain argument names the action.
var subcommands = map[string]bool{
	"apt": true, "brew": true, "bun": true, "bundle": true, "cargo": true, "deno": true, "docker": true, "dotnet": true,
	"gh": true, "git": true, "go": true, "gradle": true, "helm": true, "just": true, "kubectl": true,
	"make": true, "mousa": true, "mvn": true, "npm": true, "npx": true, "pip": true, "pip3": true, "pnpm": true,
	"podman": true, "poetry": true, "rails": true, "systemctl": true, "terraform": true, "uv": true, "yarn": true,
}

// PrimaryCommand returns the program and subcommand that a shell command is
// about, such as "go test" for `cd x && CGO_ENABLED=0 timeout 60 go test ./...`.
func PrimaryCommand(command string) string {
	segments := commandSegments(command)
	if len(segments) == 0 {
		return ""
	}
	return primary(segments[0])
}

func primary(words []string) string {
	program := filepath.Base(words[0])
	args := make([]string, 0, 2)
	for i := 1; i < len(words) && len(args) < 2; i++ {
		word := words[i]
		if word == "-m" && strings.HasPrefix(program, "python") && i+1 < len(words) {
			return program + " " + words[i+1]
		}
		if !strings.HasPrefix(word, "-") {
			args = append(args, word)
			continue
		}
		// `git -C dir`, `kubectl -n space`, `npm --prefix dir` and the like carry a value.
		if slices.Contains([]string{"-C", "-n", "-c", "-f", "--prefix", "--dir", "--cwd"}, word) {
			i++
		}
	}
	if !subcommands[program] || len(args) == 0 || strings.ContainsAny(args[0], "/<>$*.:=") {
		return program
	}
	// npm run build and docker compose up, but not go run ./cmd/x or docker run
	// image: there the second word is an operand.
	runsOperand := program == "go" || program == "cargo" || program == "docker" || program == "podman"
	if len(args) == 2 && (args[0] == "compose" || args[0] == "run" && !runsOperand) {
		return program + " " + args[0] + " " + args[1]
	}
	return program + " " + args[0]
}

// commandSegments splits a command at its unquoted operators and drops what
// only prepares the real command: cd, assignments, sudo, timeout and similar.
func commandSegments(command string) [][]string {
	command = command[:min(len(command), maxCommand)]
	var segments [][]string
	for _, words := range Words(command) {
		if words = withoutPrefixes(words); len(words) != 0 {
			segments = append(segments, words)
		}
	}
	return segments
}

func withoutPrefixes(words []string) []string {
	for len(words) != 0 {
		word := filepath.Base(words[0])
		if name, _, ok := strings.Cut(words[0], "="); ok && name != "" && !strings.ContainsAny(name, "/ -") {
			words = words[1:]
			continue
		}
		switch word {
		case "cd", "pushd", "popd", "export", "unset", "set", "source", ".", "true", ":", "echo", "printf", "sleep", "umask", "ulimit",
			"for", "case", "select", "function", "done", "fi", "esac", "}", "[", "[[":
			return nil
		case "sudo", "env", "nice", "nohup", "time", "command", "exec", "stdbuf", "timeout", "then", "do", "if", "elif", "else", "while", "until", "!", "{":
			words = words[1:]
			for len(words) != 0 && strings.HasPrefix(words[0], "-") {
				takesValue := word == "sudo" && (words[0] == "-u" || words[0] == "-g") ||
					word == "timeout" && (words[0] == "-k" || words[0] == "-s") || word == "nice" && words[0] == "-n"
				words = words[1:]
				if takesValue && len(words) != 0 {
					words = words[1:]
				}
			}
			if word == "timeout" && len(words) != 0 {
				words = words[1:]
			}
			continue
		}
		return words
	}
	return nil
}

// Step is one pipeline of a command. What the output is piped into and where it
// is redirected do not count: they say nothing about what was run.
type Step struct {
	// Raw holds the words of the pipeline's first real command, Words the same
	// without assignments, sudo and similar. Words is empty when the pipeline only
	// prepares or reports, such as cd or echo.
	Raw, Words []string
	// Primary is the command and subcommand of Words.
	Primary string
}

// Steps returns the pipelines of a shell command in order.
func Steps(command string) []Step {
	var steps []Step
	for _, segment := range lex(command[:min(len(command), maxCommand)]) {
		raw := segment.arguments()
		words := withoutPrefixes(raw)
		step := Step{Raw: raw, Words: words}
		if len(words) != 0 {
			step.Primary = primary(words)
		}
		switch last := len(steps) - 1; {
		case !segment.piped || last < 0:
			steps = append(steps, step)
		case len(steps[last].Words) == 0:
			steps[last] = step // echo x | tool
		}
	}
	return steps
}

// segment is one simple command. redirects marks the words that are unquoted
// redirections, and piped says that it reads the output of the one before.
type segment struct {
	words     []string
	redirects []bool
	piped     bool
}

// arguments returns the words without redirections and their files.
func (s segment) arguments() []string {
	var words []string
	for i := 0; i < len(s.words); i++ {
		if !s.redirects[i] {
			words = append(words, s.words[i])
		} else if strings.HasSuffix(s.words[i], ">") || strings.HasSuffix(s.words[i], "<") {
			i++ // the file is the next word
		}
	}
	return words
}

// Words splits a command into its simple commands and their words.
func Words(command string) [][]string {
	var segments [][]string
	for _, segment := range lex(command) {
		segments = append(segments, segment.words)
	}
	return segments
}

// lex is a small shell lexer: quotes and backslashes group characters,
// ; & | ( ) and newlines end a command, and # starts a comment. It expands nothing.
func lex(command string) []segment {
	var segments []segment
	var current segment
	var word strings.Builder
	inWord, quoted := false, false
	var quote byte
	endWord := func() {
		if inWord {
			text := word.String()
			operator := strings.TrimLeft(text, "0123456789&")
			current.words = append(current.words, text)
			current.redirects = append(current.redirects, !quoted && operator != "" && (operator[0] == '>' || operator[0] == '<'))
			word.Reset()
			inWord, quoted = false, false
		}
	}
	endSegment := func() {
		endWord()
		if len(current.words) != 0 {
			segments = append(segments, current)
			current = segment{}
		}
	}
	for i := 0; i < len(command); i++ {
		b := command[i]
		switch {
		case b == '\\' && quote != '\'' && i+1 < len(command):
			i++
			if command[i] != '\n' {
				quoted = quoted || !inWord
				word.WriteByte(command[i])
				inWord = true
			}
		case quote != 0:
			if b == quote {
				quote = 0
			} else {
				word.WriteByte(b)
			}
		case b == '\'' || b == '"':
			quoted = quoted || !inWord
			quote, inWord = b, true
		case b == ' ' || b == '\t':
			endWord()
		case b == '#' && !inWord:
			for i+1 < len(command) && command[i+1] != '\n' {
				i++
			}
		case b == '&' && (i > 0 && command[i-1] == '>' || i+1 < len(command) && command[i+1] == '>'):
			word.WriteByte(b)
			inWord = true
		case strings.IndexByte(";&|()\n", b) >= 0:
			endSegment()
			switch {
			case b == '|' && i+1 < len(command) && command[i+1] == '|':
				i++
				current.piped = false
			case b == '|':
				current.piped = true
			case b != '\n' && b != '&': // a pipeline goes on after |& and a line end
				current.piped = false
			}
		default:
			word.WriteByte(b)
			inWord = true
		}
	}
	endSegment()
	return segments
}

// entities returns the hosts and systemd units that a command names, also
// inside a quoted remote command.
func entities(command string) (hosts, units []string) {
	addHost := func(value string) {
		if host := hostName(value); host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	addUnit := func(value string) {
		if !plainName(value) {
			return
		}
		if !hasUnitSuffix(value) {
			value += ".service"
		}
		if value = strings.ToLower(value); !slices.Contains(units, value) {
			units = append(units, value)
		}
	}
	var scan func(command string, depth int)
	scan = func(command string, depth int) {
		for _, words := range commandSegments(command) {
			program := filepath.Base(words[0])
			verb, target := "", false
			for i := 1; i < len(words); i++ {
				word := words[i]
				if strings.Contains(word, " ") {
					if depth == 0 {
						scan(word, depth+1)
					}
					continue
				}
				if len(word) > 1 && word[0] == '-' {
					value, inline := "", false
					if _, value, inline = strings.Cut(word, "="); !inline && i+1 < len(words) {
						value = words[i+1]
					}
					switch {
					case program == "journalctl" && (strings.HasPrefix(word, "--unit") || word[1:2] != "-" && strings.HasSuffix(word, "u")):
						addUnit(value)
					case program == "ssh" && !target && len(word) == 2 && strings.Contains("bcDEeFIiJLlmOopQRSWw", word[1:]):
						i++
					}
					continue
				}
				if strings.Contains(word, "://") {
					if parsed, err := url.Parse(word); err == nil {
						addHost(parsed.Hostname())
					}
					continue
				}
				switch program {
				case "ssh":
					if !target {
						target = true
						addHost(word[strings.LastIndexByte(word, '@')+1:])
						// The rest is the remote command.
						if rest := withoutPrefixes(words[i+1:]); len(rest) != 0 && depth == 0 {
							scan(strings.Join(rest, " "), depth+1)
						}
						i = len(words)
					}
					continue
				case "scp", "rsync":
					if host, _, remote := strings.Cut(word, ":"); remote && !strings.Contains(host, "/") {
						addHost(host[strings.LastIndexByte(host, '@')+1:])
					}
					continue
				case "systemctl":
					if verb == "" {
						verb = word
					} else {
						addUnit(word)
					}
					continue
				}
				if hasUnitSuffix(word) {
					addUnit(filepath.Base(word))
				}
				bare := word
				if host, _, ok := strings.Cut(word, ":"); ok && strings.Count(word, ":") == 1 {
					bare = host
				}
				if _, err := netip.ParseAddr(bare); err == nil {
					addHost(bare)
				}
			}
		}
	}
	scan(command, 0)
	return hosts, units
}

func hasUnitSuffix(value string) bool {
	return strings.HasSuffix(value, ".service") || strings.HasSuffix(value, ".timer") || strings.HasSuffix(value, ".socket")
}

func plainName(value string) bool {
	return value != "" && len(value) <= 128 && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-@", r))
	}) < 0
}

// hostName normalizes a host and drops loopback and the public code hosts that
// every session talks to.
func hostName(value string) string {
	value = strings.ToLower(strings.TrimSuffix(value, "."))
	if address, err := netip.ParseAddr(value); err == nil {
		if address.IsLoopback() || address.IsUnspecified() {
			return ""
		}
		return address.String()
	}
	switch value {
	case "localhost", "github.com", "api.github.com", "raw.githubusercontent.com", "gitlab.com", "pypi.org", "registry.npmjs.org":
		return ""
	}
	if !plainName(value) || strings.HasSuffix(value, ".localhost") {
		return ""
	}
	return value
}
