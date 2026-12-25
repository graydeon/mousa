# Mousa

Local memory for coding agents. Mousa turns the session logs that your agents
already write into clean files you can search, keeps notes in a SQLite file, and
can hand Claude Code the right note when an old error comes back. It calls no
model and needs no API key.

## Why not just `rg` the raw logs?

Keep using `rg`. Mousa gives it better files, and adds what a search cannot do.

| | `rg` over raw logs | Mousa |
| --- | --- | --- |
| Secrets | Prints the keys and passwords you pasted | Known secret shapes are replaced before anything is written |
| Several agents | A different folder and JSON format for each | One Markdown layout for Claude Code, Codex, Gemini CLI, Grok Build, Devin, Hermes, OMP and Pi |
| A match | One huge JSON line | The sentence, under a heading with its time, its author and the ID of the raw line |
| What you learned | Stays buried in the session | A note with an author, a date and a history, which a newer note can replace |
| Ranked search and access | None | SQLite full-text search, one token per agent, and plain-text logs of reads and changes |
| When the agent does not think to search | Nothing happens | The [hook](#what-the-hook-does) shows a matching note, and is otherwise silent |

Both are free, local and work offline. If you use one agent and never paste a
secret, `rg` alone may be enough. For finding things in old sessions, `rg` over
these files did as well as any search we built; see
[how search was tested](#how-search-was-tested).

## Quickstart

With Git, Python 3.11 or later and [ripgrep](https://github.com/BurntSushi/ripgrep):

```sh
git clone https://github.com/graydeon/mousa && cd mousa
python3 adapters/sessions/refresh.py ~/.local/share/mousa/sessions
rg -n 'connection refused' ~/.local/share/mousa/sessions
```

Search for any words you remember. This is the output from two made-up sessions,
with paths shortened:

```text
claude-code/2026-11/-work-harbor/7c1e.md
8:The deploy fails with: harbor-api: connection refused on port 5433. The database password=[REDACTED:assignment] is right.
12:Fixed: connection refused because the pooler listens on 6432, not 5433. I changed DB_PORT in deploy.env.

codex/2026-11/harbor/b2f0.md
9:Nightly job: connection refused again. Key is [REDACTED:openai-key]
```

A harness you do not use is reported as skipped. Your sessions are only read. Run the second command again to pick up new ones.
Redaction cannot recognise every secret, so keep the output private.

## Install the binary

The database, notes and hook need the `mousa` binary: one file, no C compiler
and no service. On Linux (x86-64 or ARM) and Apple silicon, the installer
downloads the newest release with `curl`, checks its checksum and puts it in
`~/.local/bin`. From the checkout:

```sh
sh install.sh
```

Or build it with Go 1.25 or later, which takes a minute or two the first time:

```sh
mkdir -p "$HOME/.local/bin"
CGO_ENABLED=0 go build -o "$HOME/.local/bin/mousa" ./cmd/mousa
```

Put `$HOME/.local/bin` on your `PATH`. `mousa help` lists every command. See
[releases](docs/RELEASING.md#installing-a-release) to install a chosen version.
Older releases may have different commands.

## Turn on the hook

```sh
mousa init
mousa doctor
```

`init` reads your Claude Code transcripts, stores a fix for each error that
came up at least twice, and installs the hooks. `doctor` checks the store,
the hooks and the hook latency. `mousa hooks uninstall` removes the hooks.
[Usage](docs/USAGE.md#set-up-claude-code) lists what `init` reads and writes.

Read what it learned, and add a note of your own for the hook to use:

```sh
mousa query --plain --collection recall 'connection refused'
mousa remember --source memory 'harbor-api connection refused on port 5433: the pooler listens on 6432.'
```

The hook looks only in the collection `recall`, where `init` puts the source
`memory`. It does not see notes saved under another source.

To watch it work on synthetic data in a temporary home directory, run
`sh docs/demo.sh` from the checkout. When the old error comes back, the agent
is given this line:

```text
This error is recorded in memory note gotchas/2d36dcec0304 (note 64ace251, written 2026-12-25 04:21 UTC): Fix: tidesync pull --rebuild-cache. Command: tidesync. Seen: 2 times, last 2026-01-05T09:00:00Z.
```

## What the hook does

It looks into memory when a tool call fails with a distinctive error, when a
file is edited a third time without a passing test in between, and when a
command names a host or systemd unit for the first time in a session. After a
compaction it restores the notes it showed earlier. It stays silent when
nothing matches well, when the note was already shown or its file already read,
and for 20 tool calls after it last spoke. A note is at most 400 bytes, and what
a compaction restores at most 1200. Notes on one topic that do not supersede
each other are shown together, newest first, and marked as conflicting.

## Compared with background-LLM memory

| | Memory kept by a background model | Mousa |
| --- | --- | --- |
| What writes memory | A model summarises sessions | `init` mines repeated error fixes by fixed rules; you and your agents write notes |
| Model tokens to keep it | Spent as you work | None |
| What it can capture | Whatever the model picks out, including decisions and prose | Only what the rules find or a note says |
| Needs | A model, hosted or local | No model, key or network |

Tools of the first kind differ in when and how they recall. This table compares
the approach, not any product, and the benchmark below does not include one.

## Benchmark

Five synthetic sessions, 391 tool calls and one compaction, with 8 notes and 4
labelled points where a note would help. Reproduce it from the checkout:

```sh
go run ./eval/local replay
```

| Arm | Injections | Trigger rate | Recall | False interruptions | Injected bytes per session | Background LLM tokens |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| No hook (agent must ask) | 0 | 0.0% | 0.0% (0/4) | 0.0% (0) | 0 | 0 |
| Top 3 notes on every call | 300 | 76.7% | 75.0% (3/4) | 76.5% (297) | 11786 | 0 |
| Mousa hook | 4 | 1.0% | 100.0% (4/4) | 0.0% (0) | 225 | 0 |

Read it as a check that the gate behaves as designed, not as a measure of your
sessions. We wrote the sessions, the notes and the labels, and the trigger rate
depends on how much ordinary work surrounds each event. "No hook" scores zero
because the traces contain no explicit query. Background LLM tokens are zero by
construction. To count injections on your own transcripts, without labels, see
[the replay](eval/local/README.md).

On one busy Linux machine, a whole `mousa hook` process took 6.5 ms at the
median, 9.6 ms at the 95th percentile and 13.7 ms at the 99th, over the 333
hooked calls of that suite with a small local store. A failed call that searches
a store of 400 notes took 21 ms at the median and about 30 ms at the 95th
percentile. A served store adds a request.

## Limits

- The hook and `init` support Claude Code only.
- `init` learns a fix only when a command exited nonzero, the error came up at
  least twice, and the same command passed with a change, or after an edit of a
  file the error names, within the next few calls. Expect few: 300 sessions of
  one developer gave five to ten. Run it again to pick up new ones.
- Matching is by exact error and shared words, not by meaning. A reworded
  error or note can be missed.
- Conflicts are detected by overlap, so two notes marked as conflicting may
  only add to each other, and a real contradiction can go unmarked.
- Redaction removes known secret shapes. It cannot recognise every secret.

## Search sessions

`refresh.py` reads the default session folders, skips missing harnesses, and uses
`zstd` for compressed Codex sessions. Keep the output private and outside your
source folders. Each Markdown file points back to the raw session. See the
[session adapters](adapters/sessions/README.md) for supported harnesses, source
folder overrides, and the reader check.

The [stream adapter](adapters/streams/README.md) also makes journals and logs
searchable and can query monitoring systems on demand.

## Store notes and documents

Use `sync` to index a directory or JSONL input, `query` to find passages,
and `remember` to save a note. Try these commands on a sample document.

```sh
demo_dir=$(mktemp -d)
mkdir "$demo_dir/documents"
printf '%s\n' 'The harbor inspection uses dry dock 3.' > "$demo_dir/documents/harbor.txt"
mousa -store "$demo_dir/memory.sqlite" sync "$demo_dir/documents"
mousa -store "$demo_dir/memory.sqlite" query "$demo_dir/documents" 'harbor inspection'
mousa -store "$demo_dir/memory.sqlite" remember --source notes 'The harbor inspection is Friday.'
mousa -store "$demo_dir/memory.sqlite" query --source notes 'harbor inspection'
```

For several agents, run `serve` on loopback and give each agent its own token.
The server owns the store; agents run the same commands through it. See
[usage](docs/USAGE.md) for setup, `--why`, and the read and change logs.

| Command | Purpose |
| --- | --- |
| `sync`, `query` | Index and search documents. |
| `remember`, `notes import`, `notes export` | Save or supersede a note; import and export notes as JSONL. |
| `move`, `hide`, `withdraw` | Move an item, hide items from search, or withdraw a source. |
| `collection create`, `list`, `add`, `remove` | Name and manage sets of sources. |
| `serve`, `agent add` | Share one store over loopback and issue a token per agent. |
| `changes`, `stats` | Read the change log and per-item activity counts. |
| `status`, `verify`, `recheck` | Inspect a source, check a store, or check a note's citations. |
| `migrate`, `version` | Upgrade a store and identify the binary. |

## How search was tested

We built and measured embeddings, model reranking, query rewriting, packing
to a budget, and one-shot retrieval. Plain files searched with ripgrep did as
well or better. On 38 recall tasks from real agent work, an agent searching
files with ripgrep found 33 with Opus and 31 with Haiku. The old Mousa query
found 30 and 24, respectively. One-shot retrieval found 10. This was a small
test from one person's setup.

## Name

Mousa is Greek for Muse. The Muses were daughters of Mnemosyne, memory; a poet
called on one to recall what happened and then told the story.

[AGPL-3.0](LICENSE)
