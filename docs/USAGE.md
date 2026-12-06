# Use Mousa

Start with the [README](../README.md) for installation and session search.
Use the CLI help for the flags in your build.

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
`--collection`. Results follow lexical rank. `--limit` defaults to 10 passages.
`--budget-bytes` defaults to 8192 text bytes. Divide that budget by `--limit`
and round down to get the cap for each passage. A passage that exceeds its cap
is clipped to a UTF-8-safe prefix. Use `--full` for passage metadata.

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

```sh
mousa -store memory.sqlite remember --source notes --from inspection --why 'confirm schedule' 'Inspection is Friday.'
mousa -store memory.sqlite notes export --source notes > notes.jsonl
mousa -store restored.sqlite notes import --source notes < notes.jsonl
```

Use `move` with `--note`, `--item`, or `--prefix` and a destination
`--to`. Prefixes and their destinations end in `/`.

`hide` moves notes or items under `hidden/`, keeping their text and old path
after the prefix. Query leaves `hidden/` out unless `--include-hidden`. Pass
note IDs or item IDs, `-` to read IDs from stdin, or `--prefix P/`. Move an
item back to unhide it.

`notes export` and `query` count as reads, so this example stores a new note first.
An empty id list makes `hide` exit 2.

```sh
mousa -store memory.sqlite remember --source notes 'A note nobody has read.'
mousa -store memory.sqlite stats | awk '$1 == 0 && $5 == "live" && $6 == "notes" {print $7}' |
  mousa -store memory.sqlite hide --source notes --why 'never read' -
```

`query --plain` prints each passage as a line `== date kind path id`, then its
text and a blank line. Path and id escape spaces, controls, and percent signs
the same way `stats` does, so each stays one field. A document imported with
a source time shows that date.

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
