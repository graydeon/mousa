# Mousa

Mousa copies agent sessions into scrubbed Markdown files you can search with
ripgrep. It also stores notes and documents in SQLite and searches them by
text. It runs locally and does not need a model or an API key.

The name is Greek for Muse. The Muses were daughters of Mnemosyne, memory;
a poet called on one to recall what happened and then told the story. Mousa
keeps the record, and the agent does the searching and the thinking.

## Install

From this checkout, with Go 1.25 or later:

```sh
mkdir -p "$HOME/.local/bin"
CGO_ENABLED=0 go build -o "$HOME/.local/bin/mousa" ./cmd/mousa
```

Put `$HOME/.local/bin` on your `PATH`. See [releases](docs/RELEASING.md#installing-a-release)
for prebuilt binaries. Older releases may have different commands.

## Search sessions

Install Python 3 and ripgrep. From the checkout:

```sh
sessions="$HOME/.local/share/mousa/sessions"
python3 adapters/sessions/refresh.py "$sessions"
rg -n 'harbor inspection' "$sessions"
```

Refresh reads the default session folders, skips missing harnesses, and uses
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

## How it was tested

We built and measured embeddings, model reranking, query rewriting, packing
to a budget, and one-shot retrieval. Plain files searched with ripgrep did as
well or better. On 38 recall tasks from real agent work, an agent searching
files with ripgrep found 33 with Opus and 31 with Haiku. The old Mousa query
found 30 and 24, respectively. One-shot retrieval found 10. This was a small
test from one person's setup.

[AGPL-3.0](LICENSE)
