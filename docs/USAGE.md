# Use Mousa

Start with the [README](../README.md) for installation and session search.
Use the CLI help for the flags in your build.

## Set up Claude Code

`mousa init` reads Claude Code transcripts, stores the fixes for errors that
happened more than once, and installs the hooks:

```sh
mousa init
mousa doctor
```

Init reads `projects/**/*.jsonl` under `--claude-dir`, else
`$CLAUDE_CONFIG_DIR`, else `~/.claude`. Transcripts are only read. It scans the
newest 300 by modification time; `--max-sessions` changes that. No model and no
network are involved beyond a configured loopback endpoint.

With no store configured, init creates `$XDG_DATA_HOME/mousa/mousa.sqlite`
(else `~/.local/share/mousa/mousa.sqlite`) and names it in the client
configuration if that file does not exist. An existing configuration is never
changed. With a served endpoint the notes go to the served store, and the
collection `recall` is left to its owner.

A fix is another attempt that passed shortly after a command failed: the same
program on at least the same arguments in the same directory, with an option or
a step changed or added. An edit of a file the error names, followed by the same
command passing, is one too. When the link is in doubt, nothing is recorded. Each
fix is one note in source `memory`, at a path under `gotchas/`, with secrets
redacted and the home directory written as `~`. Redaction matches known secret shapes and
cannot recognise every secret. Running init again writes nothing for an
unchanged pattern and supersedes the note of a changed one. A note you hide
stays hidden.

`mousa doctor` prints `ok`, `warn` or `fail` for the binary, the store, each
hook and the hook latency, and exits 1 on any failure. Latency above 20 ms is a
warning.

## Hooks

```sh
mousa hooks install
mousa hooks uninstall
```

`--agent` names the agent, `claude-code` when absent. `--dir` names its
configuration directory, else the variable below, else the default.

| `--agent` | Directory | What install writes |
| --- | --- | --- |
| `claude-code` | `$CLAUDE_CONFIG_DIR`, `~/.claude` | Entries in `settings.json`, described below. |
| `codex` | `$CODEX_HOME`, `~/.codex` | A `PostToolUse` entry for `Bash\|apply_patch` in `hooks.json`. Codex asks you to review a new hook in `/hooks` before it runs it. |
| `grok` | `$GROK_HOME`, `~/.grok` | `hooks/mousa.json`. Grok Build also runs the hooks of Claude Code, so install one of the two, not both. |
| `pi`, `omp` | `$PI_CODING_AGENT_DIR`, `~/.pi/agent`, `~/.omp/agent` | The extension `extensions/mousa.ts`, which adds the note to the result of the tool. |
| `hermes` | `$HERMES_HOME`, `~/.hermes` | The plugin `plugins/mousa-recall`. Enable it with `hermes plugins enable mousa-recall`. |

Uninstall removes only what install wrote. An extension or plugin file that
Mousa did not write is refused. These agents get the notes at the three moments the
README lists; restoring notes after a compaction is for Claude Code only.

For Claude Code:

Both edit `settings.json` in the Claude directory (`--claude-dir` as above).
Install adds `PostToolUseFailure`, `PostToolUse` for `Bash|Edit|Write|Read`,
and `SessionStart` for `compact`, each running this binary by its absolute
path, with `--timeout 150ms` when the memory is served. A `-store` or `-endpoint`
given to `init` or `hooks install` is repeated in the hooks. Run it again after
moving the binary. Uninstall removes only Mousa's entries. Other settings keep
their values and order; whitespace is reformatted. Before any change the old
file is copied beside it as `settings.json.mousa-backup-<time>`. A file that is
not valid JSON is refused.

## Index and search

Use a local store path with `-store`. Preview a directory before its first sync
or after changing the selection. A successful directory sync retires items
that are no longer selected. Repeat the same selection flags on each sync.

```sh
mousa -store memory.sqlite sync --preview ./documents
mousa -store memory.sqlite sync ./documents
mousa -store memory.sqlite query --limit 5 ./documents 'harbor inspection'
```

JSONL sync uses an explicit source. Reuse an item ID for an update and send
`{"id":"example","deleted":true}` to retire it. Omitted IDs stay in the store.

```sh
printf '%s\n' '{"id":"inspection","text":"The harbor inspection moved to Friday."}' |
  mousa -store memory.sqlite sync --source inspection-notes
mousa -store memory.sqlite query --source inspection-notes 'harbor inspection'
```

A query accepts a directory, one or more `--source` flags, or one named
`--collection`. Results follow lexical rank, adjusted for notes: a note loses up
to a fifth of its score as it ages, with a half-life of 30 days. Documents and
imported notes keep their full score. `--limit` defaults to 10 passages.
`--budget-bytes` defaults to 8192 text bytes. Divide that budget by `--limit`
and round down to get the cap for each passage. A passage that exceeds its cap
is clipped to a UTF-8-safe prefix. Use `--full` for passage metadata, which
includes the `lexical`, `recency` and `final` parts of each score.

```sh
mousa -store memory.sqlite collection create fieldwork
mousa -store memory.sqlite collection add --source inspection-notes fieldwork
mousa -store memory.sqlite query --collection fieldwork 'harbor inspection'
```

Use `status` to check a source and `withdraw` to remove an entire source from
recall. Withdrawal retains its records. Treat it as permanent.

## Maintain notes

Pass the note text as one argument, or omit it to read exact text from stdin.
Set a location with `--path`. Cite a query result by its item ID with repeatable
`--from`. Replace a note by writing its successor with `--supersedes NOTE_ID`.
Repeat `--supersedes` to consolidate multiple notes into one. Default recall
omits replaced notes. Include them with `--include-superseded`.

Without `--supersedes`, `remember` lists up to three active notes of the same
source that share rare terms with the new one on stderr. It prints their ID,
write time and path. To replace one, write a merged note that supersedes both.
Repeating the same text with a different `--supersedes` list is refused. So is
repeating the text of a replaced or hidden note, because a source holds one note
per exact text. Reword it and supersede the current note, or move the hidden
note to another path. Turn
the list off with `--quiet` or `--no-suggest`. The read log records these reads
as `suggest-superseded`, and `stats` does not count them.

Active notes with different write times that share a rare query term and at
least half of the matched query terms are in conflict: neither supersedes the
other. Query puts such a group newest first and lists the other note IDs in
`conflicts`.

```sh
mousa -store memory.sqlite remember --source notes --from inspection --why 'confirm schedule' 'Inspection is Friday.'
mousa -store memory.sqlite notes export --source notes > notes.jsonl
mousa -store restored.sqlite notes import --source notes < notes.jsonl
```

Use `move` with `--note`, `--item`, or `--prefix` and a destination
`--to`. Prefixes and their destinations end in `/`. A destination uses lowercase
letters, digits, `.`, `_` and `-`, or is the item's own ID. A prefix move or
`hide` keeps the rest of a name as it is, such as `hidden/docs/README.md`.

`hide` moves notes or items under `hidden/`, keeping their text and old path
after the prefix. Query leaves `hidden/` out unless `--include-hidden`. Pass
note IDs or item IDs, `-` to read IDs from stdin, or `--prefix P/`. Move an
item back to its old path to unhide it. IDs on stdin are read as `stats` prints
them, with `%20` for a space and `%25` for a percent sign.

`notes export` and `query` count as reads, so this example stores a new note first.
An empty id list makes `hide` exit 2.

```sh
mousa -store memory.sqlite remember --source notes 'A note nobody has read.'
mousa -store memory.sqlite stats | awk '$1 == 0 && $5 == "live" && $6 == "notes" {print $7}' |
  mousa -store memory.sqlite hide --source notes --why 'never read' -
```

`query --plain` prints each passage as a line `== time kind path id`, then its
text and a blank line. The time is RFC3339 UTC to the second, such as
`2026-01-05T14:30:00Z`, the same as `date` in the JSON output. A note in conflict
has a line `conflicts: ID...` between the header and the text. Path and id
escape spaces, controls, and percent signs the same way `stats` does, so each
stays one field. A document imported with a source time shows that time.

A query ranks by every word it holds. When a very long question meets a very
large source, ranking leaves out the words that cost the most and say the least:
words in at least half of the stored segments, then repeats, then the most common
words left.

## Read activity

Pass `--why` to attach a reason to a write or a release of text. Local
commands use `MOUSA_HARNESS` when set. Served operations use the token
principal. Keep credentials out of reasons.

Successful text releases append to `reads-YYYY-MM.log` beside the store. Each
line carries Unix seconds, agent, item ID and reason. Missing fields use `-`.
The agent and item fields escape whitespace, control characters and percent
signs. The reason replaces whitespace and control characters with hyphens.

```sh
mousa -store memory.sqlite changes --activity --since 0
```

Continue with the returned `next_index`. Follow `more` until you reach
the end of the page sequence, or pass `--plain` to print every page as
`seq time agent kind id why` lines. A served store answers
`changes --activity --plain` too, at `GET /v1/changes?since=SEQ`. Activity includes attributed item changes,
notes, moves and withdrawals. The cursor is a global log sequence. Its
historical values can have gaps after migration.

`stats` combines the read and change logs into one line per note or document.
Its fields are `reads last-read writes last-write state source id path`. Times
are Unix seconds, with zero for missing times. Read counts are keyed by item
ID, so a document ID reused across sources shares its read counts. A served
store answers `stats` too, at `GET /v1/stats`.

```sh
mousa -store memory.sqlite stats | awk '$1 == 0 && $5 == "live"'
```

## Recall inside the agent

`mousa hook` reads one hook event from stdin, in the form Claude Code, Codex or
Grok Build sends it. The Pi, OMP and Hermes extensions build the same form. It prints a note
from memory when the note matches what just went wrong, and otherwise stays
silent. It always exits 0 and never calls a model.

```sh
mousa hook --event PostToolUseFailure <event.json
```

`--event` takes `PostToolUse`, `PostToolUseFailure` or `SessionStartCompact`.
The hook queries the `recall` collection and injects at most 400 bytes.
Change these with `--collection` and `--budget-bytes`. `--timeout` is a hard
deadline for the whole call, 50 ms by default. Allow more for a served store.

The hook looks into memory in three cases:

- a tool call failed with an error line that has distinctive words (a failed command whose output holds no error line stays silent)
- a file was edited a third time without a passing test in between
- a command names a host or systemd unit for the first time in the session

A note that records an error must match that error exactly. Other text must
contain most of the distinctive terms. A note is shown once per session, and
at least 20 tool calls separate two notes. The hook skips superseded notes and
files the agent has already opened. Notes that share a topic without superseding
one another are shown together, newest first, and marked as conflicting.

After a compaction, `SessionStartCompact` prints the notes shown earlier that
are still current.

The hook finds the store as other commands do. A served store needs
`token_file` or `MOUSA_TOKEN`, because the hook does not run `token_command`.
Session state is in `hook-state.sqlite` and decisions are in `hooks-YYYY-MM.log`,
both under `$XDG_DATA_HOME/mousa`, else `~/.local/share/mousa`. Set
`MOUSA_HOOK_DIR` to move them. The state holds file paths and shortened error
lines for about two weeks. Each log line has Unix seconds, session, event,
action, reason and item IDs. Calls with nothing to look up are not logged.

```sh
awk '{print $4, $5}' ~/.local/share/mousa/hooks-*.log | sort | uniq -c
```

## Share a store on loopback

Create a token per agent and keep the token files private. A token gives
the agent read and write access to the shared store. The principal ID
attributes served reads and writes. Existing principal files can be reused.
The server ignores legacy `read_sources` and `write_sources` fields.

A new server needs a store file. Run the empty sync below once if you have
yet to index any content.

```sh
mousa -store memory.sqlite sync --source bootstrap </dev/null
mousa agent add reader --config principals.json --token-file reader.token
mousa -store memory.sqlite serve --config principals.json --listen 127.0.0.1:8787
```

Put the following in `mousa/client.json` under your user configuration directory,
or point `MOUSA_CONFIG` at the file. Set `token_file` to your token's path.

```json
{"endpoint":"http://127.0.0.1:8787","token_file":"~/.config/mousa/tokens/{harness}"}
```

The hook reads the collection `recall`, which `mousa init` does not create on a
served store. After `mousa init`, create it once on the store file. The server
can keep running.

```sh
mousa -store memory.sqlite collection create recall
mousa -store memory.sqlite collection add --source memory recall
```

Set `MOUSA_HARNESS` to select the agent's token when using `{harness}`. Agents
can then use `query`, `remember`, `sync`, and `move` against the endpoint.
For a one-off client, `-endpoint` overrides `MOUSA_ENDPOINT` and the configured
endpoint. A token can also come from `MOUSA_TOKEN` or configured `token_command`
argv. `-store` selects direct-store mode.

The HTTP API accepts JSON at `POST /v1/query`, `/v1/notes`, `/v1/documents`,
and `/v1/moves`. Use the configured bearer token. Include `why` in the
JSON to pass a reason. Check readiness with `GET /healthz`.

## Back up and upgrade

Stop the service and make a consistent SQLite backup before migration.
The schema-13 binary upgrades schema 11 or 12 in place. For schemas 7 through
10, first migrate with a schema-12 binary. Keep a pre-migration copy and
the prior binary for rollback. Resolve any pending writes with the prior
service before stopping it for migration.

```sh
mousa -store memory.sqlite migrate
mousa -store memory.sqlite verify
```

`verify` checks the persisted store on a consistent copy. Use `verify --log`
for the retained write log. See [input formats and limits](CAPABILITIES.md).
