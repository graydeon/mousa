# Mousa

When an old error comes back, Mousa shows your coding agent the fix from last
time, in Claude Code, Codex, Grok Build, Hermes, OMP and Pi. The agent does not
have to search: a hook puts the note next to the error. Fixed rules decide when.
No model, no API key, no account.

![Mousa. Your agent fixed this error before. Beside it, a dithered picture of Mnemosyne, the Greek goddess of memory, develops out of noise.](docs/mousa.gif)

It is for people who use coding agents every day and keep watching them solve
the same problem again. To watch it work without installing anything into
an agent, run `sh docs/demo.sh`: made-up sessions, the real program, and a
script in place of the agent.

```sh
curl -fsSL https://raw.githubusercontent.com/graydeon/mousa/main/install.sh | sh
~/.local/bin/mousa init
```

[The installer](install.sh) checks the checksum and puts one file in
`~/.local/bin`. `init` reads your Claude Code logs, saves the fixes it finds in a
local SQLite file and adds the hook to Claude Code. For another agent, add the
hook by name:

```sh
mousa hooks install --agent codex    # or grok, hermes, omp, pi
```

Every agent reads the same memory, so a fix learned in one comes back in the
others. `mousa hooks uninstall`, with the same `--agent`, takes the hook out.

Before you install:

- **`init` finds fixes in Claude Code logs only.** In the other agents the
  hook shows those fixes and the notes you [add](#add-a-note). Their logs, and
  those of Gemini CLI and Devin, are [searchable](#search-old-sessions). Gemini
  CLI and Devin have no hook yet.
- **Expect few fixes at first.** 300 sessions of one developer gave five to ten.
  You can [add your own](#add-a-note).
- **It is alpha.** Binaries exist for Linux (x86-64 and ARM) and Apple silicon
  Macs, not for Windows or Intel Macs. The licence is AGPL-3.0.

## Similar tools

Checked in December 2026.

| Tool | What it does better | What Mousa does differently |
| --- | --- | --- |
| [cass](https://github.com/Dicklesworthstone/coding_agent_session_search) | Searching old sessions: more than 30 agents, a terminal interface, optional search by meaning, HTML export. It also redacts secrets by default. | Shows a fix when the error returns, without a search. Writes plain Markdown files. |
| [ctx](https://github.com/ctxrs/ctx) | Ranked search, optional search by meaning, and tracing a line of code to the session that wrote it. Apache-2.0. | Shows a fix when the error returns. Redacts known secret shapes; ctx keeps the text as it was. |
| [claude-mem](https://github.com/thedotmack/claude-mem) | Writes notes for you as you work, including decisions and context that fixed rules cannot find. Records many agents and has far more users. Apache-2.0. | No second agent and no model tokens. Notes come from fixed rules or from you. |
| [FixMyPrompt plugin](https://github.com/GDM-Digital-Media-Group/fmp-plugins) | The same goal, in Claude Code and Codex. The agent saves the steps that worked and what failed, and lists them when a session starts. | Runs when the error happens, not at session start. Local and free; FixMyPrompt memories are a paid hosted service. |
| [Auto memory](https://code.claude.com/docs/en/memory.md) in Claude Code | Built in and on by default. | Its documentation says it skips debugging fixes. Those are what `init` looks for. |
| `rg` on the raw logs | Nothing to install. | One format for eight agents, known secrets removed, and a hook for when the agent does not think to search. |

If you only want to search old sessions, use cass or ctx.

## What the hook does

It looks into memory at three moments:

- a tool call fails with a distinctive error;
- a file is edited a third time without a passing test in between;
- a command names a host or systemd unit for the first time in a session.

After a compaction in Claude Code it restores the notes it showed earlier. It stays silent when
nothing matches well, when the note was already shown or its file already read,
and for 20 tool calls after it last spoke. A note is at most 400 bytes, and what
a compaction restores at most 1200. Notes on one topic that do not supersede
each other are shown together, newest first, and marked as conflicting.

A [replay of synthetic sessions](eval/local/README.md) checks that the hook
speaks at the labelled points and nowhere else. The sessions, notes and labels
are ours, so it is a regression test and says nothing about your sessions.

`mousa doctor` checks the store, the hooks and how long the hook takes.
[Usage](docs/USAGE.md#set-up-claude-code) lists what `init` reads and writes.

## Add a note

Put `~/.local/bin` on your `PATH`. Then read what `init` learned, and add a note
for the hook to use:

```sh
mousa query --plain --collection recall 'connection refused'
mousa remember --source memory 'harbor-api connection refused on port 5433: the pooler listens on 6432.'
```

The hook looks only in the collection `recall`, where `init` puts the source
`memory`. It does not see notes saved under another source.

## Search old sessions

This part needs no binary, only Git, Python 3.11 or later and
[ripgrep](https://github.com/BurntSushi/ripgrep):

```sh
git clone https://github.com/graydeon/mousa && cd mousa
python3 adapters/sessions/refresh.py ~/.local/share/mousa/sessions
rg -n 'connection refused' ~/.local/share/mousa/sessions
```

This is the output from two made-up sessions, with paths shortened:

```text
claude-code/2026-11/-work-harbor/7c1e.md
8:The deploy fails with: harbor-api: connection refused on port 5433. The database password=[REDACTED:assignment] is right.
12:Fixed: connection refused because the pooler listens on 6432, not 5433. I changed DB_PORT in deploy.env.

codex/2026-11/harbor/b2f0.md
9:Nightly job: connection refused again. Key is [REDACTED:openai-key]
```

Your sessions are only read, and a harness you do not use is skipped. Run the
second command again to pick up new sessions. Each Markdown file points back to
the raw session. Compressed Codex sessions need `zstd`. Redaction replaces
known secret shapes and will miss others, so keep the output private and outside
your source folders. See the [session adapters](adapters/sessions/README.md) for
source folders and the reader check.

The [stream adapter](adapters/streams/README.md) also makes journals and logs
searchable and can query monitoring systems on demand.

## Limits

- `init` learns a fix only when a command exited nonzero, the error came up at
  least twice, and the same command passed with a change, or after an edit of a
  file the error names, within the next few calls. Run it again to pick up new
  ones.
- Matching is by exact error and shared words, not by meaning. A reworded
  error or note can be missed.
- Conflicts are detected by overlap, so two notes marked as conflicting may
  only add to each other, and a real contradiction can go unmarked.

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

## Build it yourself

With Go 1.25 or later, from a checkout:

```sh
mkdir -p "$HOME/.local/bin"
CGO_ENABLED=0 go build -o "$HOME/.local/bin/mousa" ./cmd/mousa
```

See [releases](docs/RELEASING.md#installing-a-release) to install a chosen
version. Older releases may have different commands.

## Why sessions are plain files

We built and measured embeddings, model reranking, query rewriting, packing to a
budget and one-shot retrieval. For finding things in old sessions, an agent
searching plain files with ripgrep did as well or better: it recovered 33 of 38
facts with Opus and 31 with Haiku, against 30 and 24 through the Mousa query of
that time. This was a small test on one person's sessions, which are private, so
it cannot be rerun. [Method and results](https://github.com/graydeon/mousa-benchmarks/tree/main/results/2026-12-03-final-ripgrep).

## Name

Mousa is Greek for Muse. The Muses were daughters of Mnemosyne, memory; a poet
called on one to recall what happened and then told the story.

[AGPL-3.0](LICENSE)
