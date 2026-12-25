#!/bin/sh
# Shows the hook on synthetic data, in a temporary HOME that is removed on exit.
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

say() { printf '\n$ %s\n' "$*"; }

# event NAME COMMAND FIELD sends one hook payload, as Claude Code would.
event() {
	printf '{"session_id":"today","cwd":"/work/demo","tool_name":"Bash","tool_input":{"command":"%s"},%s}' "$2" "$3" |
		mousa hook --event "$1" --timeout 2s
}

say mousa init
mousa init
say mousa doctor
mousa doctor

printf '\n# The agent runs a command that works. The hook says nothing:\n'
event PostToolUse 'git status' '"tool_response":{"stdout":""}'
printf '\n# The agent hits the old error. The hook hands it the fix:\n'
event PostToolUseFailure 'tidesync pull' "\"error\":\"Exit code 1\\n$error\""
