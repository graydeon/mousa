# Session adapters

These scripts turn Claude Code session files into portable memory JSONL (one JSON record per line) and feed it to `mousa sync --source sessions`. They read session files without changing them, and reruns are safe: identical lines write nothing.

## Run

From the repo root, run this in Bash and replace `STORE` with your Mousa store path. Add `--tool-calls` after `~/.claude/projects` to include a short record for each tool call.

```bash
set -o pipefail
python3 adapters/sessions/claude_code.py ~/.claude/projects \
  | python3 adapters/sessions/sync_batches.py -- mousa -store STORE sync --source sessions --allow
```

With `pipefail`, the pipeline exits nonzero if either script fails; a partial run is safe to repeat because records already written replay as unchanged.
For a served store, allow the source once offline with the server stopped (`mousa -store STORE access --source sessions --create allow`), then use `mousa -endpoint URL sync --source sessions` in place of `mousa -store STORE sync --source sessions --allow`; the server has no allow option. It sends one request per record, and each request is recorded, so a served rerun writes no items but still adds about 1 KB of request log per record.

## Session files

`session_files.py` turns the same record stream into one Markdown file per session, for searching with `rg` and reading with plain shell tools. The tree is private: keep it outside any repository.

```bash
set -o pipefail
python3 adapters/sessions/claude_code.py ~/.claude/projects \
  | python3 adapters/sessions/session_files.py TREE --raw 'claude-code=~/.claude/projects/{id}.jsonl'
```

Files sit at `TREE/<harness>/<YYYY-MM>/<project>/<session>.md`, with `<session>-p01.md` and so on once a session passes 900 KB. Each turn starts with `## <UTC time> <author> <line id>` (a line in the text that starts the same way is written with one leading space, so only real headings start a line with `## `); the file header names the raw file, and `grep -n <line id> <raw file>` finds the raw line.
A rerun writes only files whose content changed. A tree file stays after its source session is gone. If the stream lacks a turn a session's tree files hold (a truncated source, a reader change), the writer keeps that session's files, names it on stderr with both turn counts and exits 1 after the other sessions; `--allow-fewer` replaces it on purpose. Part files beyond a session's new part count are removed only when the new parts hold every turn. Files are replaced through a hidden temporary file and a rename, so a reader never sees half a file.

## Records

Each record holds scrubbed `text` and these fields:

- `origin_system`: `claude-code`.
- `origin_id`: the relative file name without `.jsonl`, followed by the message UUID or tool call ID. It keeps the exact names.
- `path`: the lowercased label shown in query hits, not the exact file name.
- `time`: the session timestamp in Unix microseconds.
- `author`: who produced the line, based on fields in the session file:
  `user` (a person typed it; `turnOrigin` is `human`), `parent-agent` (a prompt to a subagent; `isSidechain`),
  `harness:<kind>` (Claude Code injected a task notification, scheduled task, host-synthetic turn, system reminder, or local command output; determined by `turnOrigin`, `promptSource: system`, or the leading tag if neither field is present),
  or `sdk` (a program sent the turn through the SDK). For assistant lines, use the model ID from `message.model` (`harness:synthetic` for `<synthetic>`, `assistant` if absent).

Keep the author rule fixed once a store holds these items: Mousa treats the same text with a different author as a conflict.

## Find the raw line

The `path` ends in `<session>/<uuid>` or `<session>/subagents/<agent>/<uuid>`.
If the label changed a name, rerun the query with `--full` and read the exact `origin_id` after `claude-code/` in the hit's `item` field.
Replace the placeholders, including angle brackets, with the exact names. For tool calls, substitute the tool call ID for `<uuid>`.

```sh
grep -n <uuid> $(find ~/.claude/projects -name '<session>.jsonl')
grep -n <uuid> $(find ~/.claude/projects -path '*/<session>/subagents/<agent>.jsonl')
```

Tool results live on later lines in the same file.

## Skipped and cut input

The adapter leaves out tool results, meta lines, and compaction summaries.
If a JSONL record exceeds Mousa's 1 MiB line limit, the adapter shortens its text and adds `[cut by adapter: ...]`.
It reports malformed lines on stderr, counts them, and continues reading the file.
A resumed session copies earlier lines into the new session file; those lines (about 1,300 in one real install) become separate items, one per file.

## Add and test an adapter

Add one Python file beside `claude_code.py` for the new harness. Print records with the same fields to stdout, one per line. Reuse `scrub.py` to clean the text and `sync_batches.py` to feed the records to Mousa.

```sh
cd adapters/sessions && python3 -m unittest test_scrub test_sync_batches test_claude_code
```

The end-to-end tests build Mousa with Go. Set `MOUSA=<binary>` to use an existing binary instead.
