# Session adapters

These scripts turn agent session files (Claude Code, Codex, Hermes, OMP, Devin, Grok Build, Pi, Gemini CLI) into portable memory JSONL (one JSON record per line) for search files or optional sync into a store. They read session files without changing them, and reruns are safe: identical lines write nothing.

## Run

From the repo root, run this in Bash and replace `STORE` with your Mousa store path. Add `--tool-calls` after `~/.claude/projects` to include a short record for each tool call.

```bash
set -o pipefail
python3 adapters/sessions/claude_code.py ~/.claude/projects \
  | python3 adapters/sessions/sync_batches.py -- mousa -store STORE sync --source sessions
```

The other positional readers run the same way: `codex.py ~/.codex`, `hermes.py ~/.hermes`, `omp.py ~/.omp`, each with the same `--tool-calls` switch. Devin, Grok Build, Pi and Gemini CLI use `devin.py --root ~/.local/share/devin/cli/transcripts`, `grok.py --root ~/.grok/sessions`, `pi.py --root ~/.pi/agent/sessions` and `gemini.py --root ~/.gemini/tmp`; omitting `--root` uses those default roots. Codex's compressed `.jsonl.zst` files need the `zstd` binary on `PATH`. Codex skips automatic guardian review sessions by default; pass `--guardian-reviews` to include them.

With `pipefail`, the pipeline exits nonzero if either script fails; a partial run is safe to repeat because records already written replay as unchanged.
For a served store, use `mousa -endpoint URL sync --source sessions` as the sink.

## Session files

`session_files.py` turns the same record stream into one Markdown file per session, for searching with ripgrep and reading with plain shell tools. The tree is private: keep it outside any repository.

```bash
set -o pipefail
python3 adapters/sessions/claude_code.py ~/.claude/projects \
  | python3 adapters/sessions/session_files.py TREE --raw 'claude-code=~/.claude/projects/{id}.jsonl'
```

Files sit at `TREE/<harness>/<YYYY-MM>/<project>/<session>.md`, with `<session>-p01.md` and so on once a session passes 900 KB. Each turn starts with `## <UTC time> <author> <line id>` (a line in the text that starts the same way is written with one leading space, so only real headings start a line with `## `). The header shows where the raw records live and how to find a turn. For a root-aware reader (Codex, Hermes, Devin, Grok Build, Pi or Gemini CLI), pass `--raw SYSTEM=ROOT` when the reader used a root other than its default. For Hermes, author labels are inferred. Legacy JSON headings show session start, not message time. A previously generated guardian review file stays in an existing tree; it simply no longer appears in the default stream.
A rerun writes only files whose content changed. A tree file stays after its source session is gone. If the stream lacks a turn a session's tree files hold (a truncated source, a reader change), the writer keeps that session's files, names it on stderr with both turn counts and exits 1 after the other sessions; `--allow-fewer` replaces it on purpose. Part files beyond a session's new part count are removed only when the new parts hold every turn. Files are replaced through a hidden temporary file and a rename, so a reader never sees half a file.

## Refresh the tree

`refresh.py` runs each reader and pipes its records to `session_files.py`:

```bash
python3 adapters/sessions/refresh.py TREE
```

Run with `--help` to see the defaults and root overrides, such as `--claude-code-root DIR`. The refresh copies prose only (no `--tool-calls`), and Codex automatic guardian reviews stay excluded. OMP keeps a generic raw locator because one template cannot name both its default and profile sources.

A missing source is skipped. If a reader or writer fails, the remaining harnesses still run and the command exits nonzero at the end. Keep the private output tree separate from source folders. A rerun rewrites only files whose content changed.

Refresh skips an unchanged harness as a unit. It uses the harness output folder's modification time and checks the reader's source files and directories. If any input changes, the whole harness is read, so sessions spread across files stay complete. As a narrow exception, Claude Code reads only files changed since a valid seal when its one-file-per-Markdown mapping is structurally safe; directory, link, output, override or code changes fall back to a full read. Hermes treats its databases, write-ahead logs and older JSON as one input. Markdown file times change only when their bytes change. Use `--force` to rescan all sources. Root overrides always rescan; use one tree per default root set. Aliased source ancestors and a missing Codex decoder disable skipping.

## Check readers

```sh
python3 adapters/sessions/check_readers.py
```

The check reads the three newest sessions at each default source by modification
time. For Hermes it checks three recent sessions per database and three legacy
JSON sessions. A missing source is fine. If a sample has sessions but no text,
the check retries that reader across its full history. It exits nonzero and
names the harness if reading fails or the retry still produces no records.
It prints counts without transcript text and leaves session files alone.

## Records

Each record holds scrubbed `text` and these fields:

- `origin_system`: the reader's system (`claude-code`, `codex`, `hermes`, `omp`, `devin`, `grok-build`, `pi` or `gemini-cli`).
- `origin_id`: the exact source identity. For Claude Code, the relative file name without `.jsonl`, followed by the message UUID or tool call ID.
- `path`: the lowercased label shown in query hits, not the exact file name.
- `time`: the session timestamp in Unix microseconds.
- `author`: who produced the line, based on fields in the session file:
  `user` (a person typed it; `turnOrigin` is `human`), `parent-agent` (a prompt to a subagent; `isSidechain`),
  `harness:<kind>` (Claude Code injected a task notification, scheduled task, host-synthetic turn, system reminder, or local command output; determined by `turnOrigin`, `promptSource: system`, or the leading tag if neither field is present),
  or `sdk` (a program sent the turn through the SDK). For assistant lines, use the model ID from `message.model` (`harness:synthetic` for `<synthetic>`, `assistant` if absent).

The other readers use the same fields and author values:

| Reader | `origin_id` | Who typed a turn | Assistant author |
|---|---|---|---|
| `codex.py` | `<cwd folder>/<session id>/<message id>` (`L<line>` if none) | `content_item_kinds`: `user.*` is `user`, any other kind is `harness:<kind>`; session `source`: subagent is `parent-agent`, `exec` is `sdk`, guardian review is `harness:guardian-review`. Older files have no kinds: a leading `<tag>` is `harness:<tag>`. | `model` of the latest `turn_context` |
| `hermes.py` | `<profile>/<session id>/<message id>`; older JSON sessions `default/<session id>/L<n>` | Not recorded per message. `display_kind`, then session `source` (subagent, cron, oneshot), then known leading texts Hermes writes; otherwise `user`. | the session's `model` (not recorded per message) |
| `omp.py` | `<project>/<file under the project>/<line id>`; a profile's project is `<project>@<profile>` | `attribution`, `synthetic`, `steering`; `developer` and `custom` roles are `harness:` | `message.model` |
| `devin.py` | `transcripts/<file stem>/S<steps[].step_id>` | `source: user` is `user`; the source label is not proof of who typed it | step `model_name`, then transcript `agent.model_name`, then `assistant` |
| `grok.py` | `sessions/<session folder>/L<physical line>` | a user row without `synthetic_reason` is `user`; the type label is not proof of who typed it | row `model_id`, or `assistant` if missing or blank |
| `pi.py` | `<project>/<file stem>/<id>` | a user role is `user`; the role label is not proof of who typed it | message `model`, or `assistant` if missing or blank |
| `gemini.py` | `<project>/<file stem>/<id>` | a user type is `user`; the type label is not proof of who typed it | message `model`, or `assistant` if missing or blank |

Codex leaves out developer messages (its own instructions to the model), reasoning, and agent-to-agent messages (encrypted, or a copy of the subagent's own reply), and skips the parent history a forked subagent session starts with. Hermes's older `session_*.json` files have no per-message time; their records carry the session start, written as local time with no zone and read in the local zone (`TZ`).
Devin copies only the plain message text of user and agent steps; system steps, observations, reasoning and tool calls stay out. A transcript rewrite can assign new step ids and fold earlier steps into a system message, which this reader still skips. The writer then keeps `S` headings already in the tree, skips an exact text match, and appends the other stream turns. `--allow-fewer` still replaces the file.

Pi copies visible text from user and assistant message rows. Session, custom and tool-result rows, thinking blocks and tool calls stay out.

Gemini CLI reads legacy `session-*.json` and current `session-*.jsonl`. Both may exist during migration: legacy JSON is read first and current JSONL wins per valid visible message ID, without changing logical IDs. It copies visible text from `user` and `gemini` messages. For user messages it prefers `displayContent`, the text Gemini CLI's own UI shows, over `content`; thoughts, images, tool calls and info messages stay out. The latest valid visible full row for an ID replaces earlier full rows while keeping first-seen order. Header and metadata rows and `$patch`/`$rewindTo` context entries are not replayed, so recorded turns remain across rewinds. A truncated legacy whole JSON file is one malformed file, while a malformed entry in `messages[]` or a malformed current JSONL line is skipped and later entries can still be read. The Markdown header names both candidate files because either file may contain a turn.

Grok Build copies only plain visible text from user and assistant rows; system, reasoning and tool-result rows and tool calls stay out, exact `<user_info>` blocks are omitted, and exact `<user_query>` wrappers are unwrapped. Grok Build has no per-message time: records use the sibling `summary.json` creation time, or the positive placeholder 1 microsecond when creation time is unavailable. Use the parent sessions directory for Grok Build, not an individual session directory. If summary.json becomes available on a later run, the writer places the session under its creation month and retains the old 1970-01 file, like any other file absent from the stream.

Grok Build headings point to physical lines; a source rewrite or rewind can change what those line numbers refer to.

When Grok compaction checkpoints appear, the reader uses visible chunks in the sibling append-only `updates.jsonl` and marks them `U<physical line>`. The Markdown writer keeps pre-compaction `L`, `R` and `C...T...` headings already in the tree because compaction may rewrite or remove the chat rows they named; exact overlapping update chunks are not duplicated, while new `U` turns remain traceable to `updates.jsonl`.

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

Add one Python file beside `claude_code.py` for the new harness. Print records with the same fields to stdout, one per line. `common.py` holds the shared part: `record_line` scrubs the text with `scrub.py`, builds the path and fits the 1 MiB limit. `sync_batches.py` feeds the records to Mousa.

```sh
cd adapters/sessions && python3 -m unittest test_scrub test_sync_batches test_claude_code test_codex test_hermes test_omp test_devin_grok test_pi_gemini
```

The end-to-end tests build Mousa with Go. Set `MOUSA=<binary>` to use an existing binary instead.
