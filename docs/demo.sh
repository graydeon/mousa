#!/bin/sh
# Shows the hook on synthetic data, in a temporary HOME that is removed on exit.
# This script stands in for Claude Code: it runs the commands and calls the hook.
# Nothing of yours is read or changed. Builds the checkout if Go is installed,
# and otherwise uses the mousa on your PATH.
#
#   sh docs/demo.sh
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
demo=$(mktemp -d)
trap 'rm -rf "$demo"' EXIT

mkdir "$demo/bin"
if command -v go >/dev/null 2>&1; then
	# Build before HOME moves, so that Go keeps its caches.
	(cd "$root" && CGO_ENABLED=0 go build -o "$demo/bin/mousa" ./cmd/mousa)
elif installed=$(command -v mousa); then
	cp "$installed" "$demo/bin/mousa"
else
	echo 'demo: install mousa and put it on your PATH, or install Go' >&2
	exit 1
fi

unset CLAUDE_CONFIG_DIR XDG_CONFIG_HOME XDG_DATA_HOME \
	MOUSA_CONFIG MOUSA_ENDPOINT MOUSA_TOKEN MOUSA_HOOK_DIR MOUSA_HARNESS
export HOME="$demo/home" PATH="$demo/bin:$PATH"
project="$HOME/.claude/projects/demo"
mkdir -p "$project"

# call ID COMMAND IS_ERROR RESULT writes one tool call as Claude Code records it.
call() {
	printf '{"type":"assistant","sessionId":"%s","cwd":"/work/demo","timestamp":"2026-01-05T09:00:00Z","message":{"content":[{"type":"tool_use","id":"%s","name":"Bash","input":{"command":"%s"}}]}}\n' "$session" "$1" "$2"
	printf '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"%s","is_error":%s,"content":"%s"}]}}\n' "$1" "$3" "$4"
}

# Two earlier sessions hit the same error and fixed it the same way.
error='tidesync: cannot open cache: schema version 3 is newer than supported version 2'
for session in monday tuesday; do
	{
		call "$session-1" 'tidesync pull' true "Exit code 1\\n$error"
		call "$session-2" 'tidesync pull --rebuild-cache' false 'pulled 12 records'
	} >"$project/$session.jsonl"
done

# The tool in those sessions: a stub that really fails, and really passes with
# the flag.
cat >"$demo/bin/tidesync" <<EOF
#!/bin/sh
[ "\$*" = 'pull --rebuild-cache' ] && echo 'pulled 12 records' && exit
echo '$error' >&2
exit 1
EOF
chmod +x "$demo/bin/tidesync"

# With DEMO_PACE=1 the script pauses, for the recording in the README.
pause() { [ -z "${DEMO_PACE:-}" ] || sleep "$1"; }
note() { printf '\n\033[36m# %s\033[0m\n' "$*"; pause 1.6; }
show() { printf '\033[1m$ %s\033[0m\n' "$*"; pause 0.8; }

# agent COMMAND runs it and gives the result to the hook as Claude Code would.
# Whatever the hook prints is what the agent is told. Mostly it prints nothing.
agent() {
	show "$1"
	if output=$($1 2>&1); then
		event=PostToolUse
		result="\"tool_response\":{\"stdout\":\"$output\"}"
	else
		event=PostToolUseFailure
		result="\"error\":\"Exit code 1\\n$output\""
	fi
	printf '%s\n' "$output"
	pause 1.5
	told=$(printf '{"session_id":"today","cwd":"/work/demo","tool_name":"Bash","tool_input":{"command":"%s"},%s}' "$1" "$result" |
		mousa hook --event "$event" --timeout 2s |
		sed 's/.*"additionalContext":"//; s/"}}$//')
	[ -n "$told" ] || return 0
	note 'The hook recognises the error and tells the agent:'
	printf '\033[33m%s\033[0m\n' "$told" | fold -s -w 84
	pause 6
}

note 'Two old Claude Code sessions (made up) hit the same error and fixed it.'
show 'mousa init'
mousa init
pause 2.5

note 'A new session. The old error comes back.'
agent 'tidesync pull'
[ -n "$told" ] || { echo 'demo: the hook said nothing about the old error' >&2; exit 1; }
note 'The agent uses the fix. This time the hook stays silent.'
agent 'tidesync pull --rebuild-cache'
[ -z "$told" ] || { echo 'demo: the hook spoke after a command that passed' >&2; exit 1; }
pause 3
