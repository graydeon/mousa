![Mousa — an experimental memory instrument](assets/mousa_readme_banner_v2_1600x480.png)

# Mousa

[![CI](https://github.com/graydeon/mousa/actions/workflows/ci.yml/badge.svg)](https://github.com/graydeon/mousa/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/graydeon/mousa?include_prereleases)](https://github.com/graydeon/mousa/releases)
[![License: AGPL v3](https://img.shields.io/github/license/graydeon/mousa)](LICENSE)

Mousa is auditable memory for AI agents. It indexes documents and notes in
SQLite, returns source-linked passages inside a byte budget, and records how
each result was selected so that anyone can verify it later.

- **Budgeted context:** passages are packed inside an explicit byte budget,
  with exact-content deduplication and the packing decision recorded.
- **Verifiable trails:** every query writes a durable trail with the request,
  the access decision, scores, ranking, packing and a result digest.
- **Offline receipts:** an exported receipt carries the trail and a signed
  inclusion proof. The Go CLI or the independent
  [Python verifier](verifier/python/) can check it without the store.
- **One binary, no model:** a single Go executable on SQLite FTS5. Retrieval is
  lexical; nothing in the query path generates or judges an answer.

> [!NOTE]
> Mousa is alpha software. The first pre-release is
> [v0.1.0-alpha.1](https://github.com/graydeon/mousa/releases/tag/v0.1.0-alpha.1).
> Commands and formats can still change, and there is no stable SDK.

## Installation

```bash
curl -fsSL https://raw.githubusercontent.com/graydeon/mousa/main/install.sh | sh
```

The installer downloads the binary for linux/amd64, linux/arm64 or darwin/arm64,
verifies it against the release checksums and places it in `~/.local/bin/mousa`.
Releases are not signed yet. See [installing a release](docs/RELEASING.md#installing-a-release)
for other options, or build from source with Go 1.25+ as shown below.

## Quick start

From the repository root, copy this whole block. It builds one binary, creates an
empty workspace with two small example documents, indexes them, queries them, and
reads the query trail. Python 3 is used only to read the trail ID from JSON.

```sh
(
set -eu
quickstart_dir=$(mktemp -d)
printf 'workspace: %s\n' "$quickstart_dir"
source_commit=${MOUSA_SOURCE_COMMIT:-$(git rev-parse HEAD)}
CGO_ENABLED=0 go build -trimpath -buildvcs=false \
  -ldflags "-X main.sourceCommit=$source_commit" \
  -o "$quickstart_dir/mousa" ./cmd/mousa
cd "$quickstart_dir"

mkdir documents
cat > documents/harbor.md <<'EOF'
# Harbor inspection

The harbor inspection uses dry dock 3.
EOF
cat > documents/tide.txt <<'EOF'
The tide table for the north pier is posted at dawn.
EOF

./mousa version
./mousa -store local.sqlite sync --preview ./documents
./mousa -store local.sqlite sync --allow ./documents
./mousa -store local.sqlite query --budget-bytes 4096 ./documents 'harbor inspection' > answer.json
cat answer.json
trail_id=$(python3 -c 'import json; print(json.load(open("answer.json", encoding="utf-8"))["trail"])')
./mousa -store local.sqlite trail "$trail_id" > trail.json
cat trail.json
)
```

`version` prints the source commit embedded in the binary. When building from a
source snapshot without git metadata, set `MOUSA_SOURCE_COMMIT` to that snapshot's
commit first. Commands return JSON. Query returns `passages` and the top-level
`trail` string read by the extraction above. The 4,096-byte budget covers
released passage text, not JSON overhead or model tokens. Preview shows what would
be imported without opening the store. A source with no access event is denied to
every caller; `--allow` records allow after the sync. Without it, the query above
would return empty `passages` with `access: "deny"`. See
[access](docs/USAGE.md#access).

**Next:** [directory selection and resync](docs/USAGE.md#local-usage-cmdmousa),
[JSONL input and administration](docs/USAGE.md#local-usage-cmdmousa), or
[connect an agent to a served store](docs/USAGE.md#cli-over-the-endpoint).

## Features

| Need | What Mousa provides |
|---|---|
| Find useful passages | Lexical retrieval over one source, a source list, or a named collection. |
| Control context size | A byte budget for returned text, with exact-content deduplication. |
| Follow the evidence | Source identities, passage coordinates, digests and a durable trail for every query. |
| Keep up with edits | Resync current items, read changes since a log index, and recheck citations. |
| Remember across sessions | Durable notes with authorship and citation status, which agents can save, export, import and recall. |
| Use your own tools | One Go executable, SQLite storage, JSON output and an opt-in loopback HTTP service. |

Access defaults to deny: a source contributes nothing to a query until it is
allowed, and denied sources do not affect scores.

## How it works

![Mousa's nine stages, read left to right and top to bottom: ingest, normalize, segment; index, match, rank; verify, trace, pack.](assets/mousa-nine-stages.svg)

Sources move through nine stages: Mousa prepares your material, finds matching
evidence, and assembles passages, writing one durable trail per query. The
diagram shows the logical pipeline rather than the exact order of database
operations. See [how Mousa works](docs/OVERVIEW.md#the-nine-stage-retrieval-backbone).

## Limitations

- Retrieval is lexical only. Vector and hybrid retrieval are not supported.
- Mousa returns evidence. It does not generate answers or decide whether a
  passage is true.
- There is no MCP server and no SDK; agents use the CLI or the loopback HTTP
  service.
- Scale at 100k documents and 1M retrieval units is a development target, not
  yet a measured property. See [scale targets](docs/OVERVIEW.md#scale-targets).

The [capability matrix](docs/CAPABILITIES.md) lists exactly what is supported.

## Benchmarks

Results and the commands to reproduce them are in
[docs/BENCHMARKS.md](docs/BENCHMARKS.md).

## Documentation

| Document | Contents |
|---|---|
| [Public quickstart](docs/QUICKSTART.md) | A full run on a public dataset, ending with a verified receipt. |
| [Usage guide](docs/USAGE.md) | CLI commands, input limits, administration and agent examples. |
| [How Mousa works](docs/OVERVIEW.md) | The nine-stage pipeline, trails and design principles. |
| [Capability matrix](docs/CAPABILITIES.md) | Supported interfaces, exact contracts and limitations. |
| [Tested models](docs/MODELS.md) | Offline replay results for planned model roles, including models not kept. |
| [Trails](docs/TRAILS.md) and [checkpoints and receipts](docs/CHECKPOINTS.md) | The formats a verifier checks. |
| [Releasing](docs/RELEASING.md) | Installing a release and [reproducing a release build](docs/RELEASING.md#reproducing-a-release-build). |

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## About the name

*Mousa* is the Ancient Greek singular of *Muse*. In Greek mythology, Mnemosyne,
the Titan goddess of memory, is the mother of the nine Muses, which is where
the nine stages come from.

The banner portrait is Dante Gabriel Rossetti, *Mnemosyne* (c. 1876–1881), Delaware Art Museum, accession 1935-22. [Public-domain reproduction via Wikimedia Commons](https://commons.wikimedia.org/wiki/File:Mnemosyne_DAM.jpg). Materially transformed for Mousa.

## License

Mousa is licensed under the GNU Affero General Public License v3.0. See [`LICENSE`](LICENSE).
