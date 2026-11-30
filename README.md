![Mousa — an experimental memory instrument](assets/mousa_readme_banner_v2_1600x480.png)

# Mousa

Mousa is experimental auditable memory for agents. It indexes documents and
notes in SQLite, returns source-linked passages to agents and applications inside a
byte budget, and writes a record that lets you check how those passages were
selected.

Plain search returns ranked matches. Mousa adds three checkable outputs:

- **Budgeted packets:** released passage text is packed inside an explicit byte
  budget, with exact-content deduplication and the packing decision recorded.
- **Trails you can verify:** each query writes a durable trail containing the
  request, source access decision, score, ranking and packing evidence, and
  result digest.
- **Receipts a third party can check:** an exported receipt carries canonical
  trail bytes and a signed inclusion proof. With a trusted key or checkpoint
  journal, the Go CLI or independent Python verifier can check it offline,
  without the store. Verification replays the recorded ranking and packing and
  binds the exact trail bytes to the checkpoint.

[Public quickstart](docs/QUICKSTART.md) · [Trail contract](docs/TRAILS.md) ·
[Checkpoint and receipt contract](docs/CHECKPOINTS.md) ·
[Independent Python verifier](verifier/python/) · [Usage guide](docs/USAGE.md) ·
[Benchmarks](docs/BENCHMARKS.md)

Limits: retrieval is lexical only today. There is no model in the query path;
Mousa does not generate an answer or judge factual truth. This README quotes no
benchmark numbers; use reviewed benchmark reports for measurements.

## Why Mousa?

*Mousa* is the Ancient Greek singular of *Muse*. In Greek mythology,
Mnemosyne—the Titan goddess of memory—is the mother of the nine Muses.
The name gives Mousa a practical organizing idea: durable memory is not one act.
Sources move through nine explicit stages before they become usable context.

## Nine stages, one inspectable path

![Mousa's nine stages, read left to right and top to bottom: ingest, normalize, segment; index, match, rank; verify, trace, pack.](assets/mousa-nine-stages.svg)

Mousa prepares your material, finds matching evidence, and assembles passages with one durable query trail. Each stage has one responsibility; the diagram shows the logical backbone rather than the exact order of database operations.

[Explore each stage and its implementation boundary →](docs/OVERVIEW.md#the-nine-stage-retrieval-backbone)

> **Alpha.** The first pre-release is
> [v0.1.0-alpha.1](https://github.com/graydeon/mousa/releases/tag/v0.1.0-alpha.1): one
> binary for linux/amd64, linux/arm64 and darwin/arm64, with checksums and no
> signatures yet. Interfaces can still change; packages are internal and there is
> no stable SDK. See the [development status](docs/OVERVIEW.md#source-and-release-status).

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/graydeon/mousa/main/install.sh | sh
```

The installer verifies the binary against the release checksums and places it in
`~/.local/bin/mousa`. [Other ways to install](docs/RELEASING.md#installing-a-release),
or build from source with Go 1.25+ as in the quick start below.

## Why use it?

An agent needs relevant context without carrying every document into every request.
Mousa makes that context smaller and easier to inspect:

| Your need | What Mousa gives you |
|---|---|
| Find useful passages | Lexical retrieval over one source, a source list, or a named collection. |
| Control context size | A released-text byte budget, with exact-content deduplication. |
| Follow the evidence | Source identities, passage coordinates, digests and a durable Source Trail. |
| Keep up with edits | Resync current items, read changes since a log index, and recheck citations. |
| Use your own tools | One Go executable, SQLite storage, JSON output and an opt-in loopback HTTP service. |

Mousa retrieves evidence; your agent or application decides how to use it.
It does not generate answers or determine whether a passage is factually true.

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

## What works today?

Local directory and JSONL ingestion, lexical retrieval, source lifecycle checks, and byte-budget packing are implemented. One query writes one canonical `mousa.trail.v1` record as a log leaf; its `result_sha256` is stable for the same request and store state. Agents can save, export, import, and recall durable notes with authorship and citation status. The same executable can serve the store over loopback HTTP. Use `mousa -store STORE verify` to check a read-only snapshot of the store, or `verify --trail ID` to check a named trail.

Access defaults to deny. Denied sources do not contribute to lexical scores, even when named in the request. The owner reads full trails through the store file; served replies carry a caller view that omits denied-source details. Vector and hybrid retrieval are not supported by this schema.

Scale at 100k documents and 1M retrieval units is a development target, not a
property of today's binary. It remains a target until the scale probe passes at
both sizes. See [scale targets](docs/OVERVIEW.md#scale-targets).

The [capability matrix](docs/CAPABILITIES.md) is the detailed supported-behavior reference.

The source-built BEIR evaluator (`cmd/beir`) accepts
`-segment-policy fixed-v1|passage-v1`, default `fixed-v1`.

## Explore

| Start here | For |
|---|---|
| [Usage guide](docs/USAGE.md) | CLI commands, input limits, administration and consumer examples. |
| [How Mousa works](docs/OVERVIEW.md) | The nine-stage pipeline, Source Trails and design principles. |
| [Capability matrix](docs/CAPABILITIES.md) | Supported interfaces, exact contracts and limitations. |

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for issue and pull request templates,
required author-review attestations, testing evidence, and issue linking.

## Credits

README banner portrait source: Dante Gabriel Rossetti, *Mnemosyne* (c. 1876–1881), Delaware Art Museum, accession 1935-22. [Public-domain reproduction via Wikimedia Commons](https://commons.wikimedia.org/wiki/File:Mnemosyne_DAM.jpg). Materially transformed for Mousa.

## License

Mousa is licensed under the GNU Affero General Public License v3.0. See [`LICENSE`](LICENSE).
