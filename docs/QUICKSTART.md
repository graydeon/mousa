# Five-minute public quickstart

Build Mousa, index a small public retrieval corpus, ask one question, inspect the
returned evidence and verify its trail. The commands use only the Mousa CLI,
the BEIR NFCorpus subset, and short Python standard-library
conversion and display steps; Mousa does not generate an answer or judge
factual truth.

## Requirements

A Linux checkout of this repository with:

- Go 1.25 or newer
- Python 3.9 or newer (standard library only)
- `curl` and `sha256sum`
- network access for Go modules and one 2.3 MiB corpus download

Run the commands from the repository root. They create one temporary directory,
print its path, and leave the downloaded corpus, converted input, store, and JSON
responses there for inspection.

## Corpus and license

The corpus is the BEIR `nfcorpus` subset: 3,633 medical-document records in
`corpus.jsonl`, compressed to about 2.3 MiB. It is the smallest of the pinned
BEIR datasets already used by `eval/beir/fetch.sh`, and its nutrition and health
queries produce directly inspectable evidence. The example question, “Is liquid
smoke safe?”, is from that public query set.

There is no single license statement. The
[BEIR NFCorpus dataset card](https://huggingface.co/datasets/BeIR/nfcorpus)
declares CC BY-SA 4.0, while the
[upstream NFCorpus terms](https://www.cl.uni-heidelberg.de/statnlpgroup/nfcorpus/)
say the corpus is free for academic purposes and direct other uses of the
NutritionFacts.org-derived material to the NutritionFacts.org terms and author.
Check those upstream terms before redistribution or commercial use. Mousa does
not vendor the corpus; these commands download it from BEIR's public archive.

## Run it

Copy this whole block into a shell. It stops if a command fails. Build and
indexing can each take tens of seconds with no terminal output; the indexing
step took 44.60 seconds in the measured run below.

```sh
(
set -eu
quickstart_dir=$(mktemp -d)
printf 'workspace: %s\n' "$quickstart_dir"
CGO_ENABLED=0 go build -o "$quickstart_dir/mousa" ./cmd/mousa
cd "$quickstart_dir"

curl -fsSLo nfcorpus.zip https://public.ukp.informatik.tu-darmstadt.de/thakur/BEIR/datasets/nfcorpus.zip
echo "efe5be03f8c5b86a5870102d0599d227c8c6e2484328e68c6522560385671b0b  nfcorpus.zip" | sha256sum -c -
python3 -m zipfile -e nfcorpus.zip .

python3 - <<'PY' > nfcorpus-items.jsonl
import json
with open('nfcorpus/corpus.jsonl', encoding='utf-8') as corpus:
    for line in corpus:
        document = json.loads(line)
        text = (document.get('title', '').strip() + '\n\n' + document['text'].strip()).strip()
        print(json.dumps({'id': document['_id'], 'text': text}, ensure_ascii=False, separators=(',', ':')))
PY

./mousa -store quickstart.sqlite sync --source nfcorpus --allow < nfcorpus-items.jsonl > sync.json
python3 - <<'PY'
import json
result = json.load(open('sync.json', encoding='utf-8'))
summary = {key: result[key] for key in ('source', 'input', 'segment_policy', 'total_items', 'store_bytes', 'elapsed_seconds', 'access')}
print(json.dumps(summary, indent=2))
PY

./mousa -store quickstart.sqlite query --source nfcorpus --budget-bytes 4096 'Is liquid smoke safe?' > answer.json
python3 - <<'PY'
import json
result = json.load(open('answer.json', encoding='utf-8'))
print('trail:', result['trail'])
for passage in result['passages']:
    text = passage['text']
    if len(text) > 900:
        text = text[:900] + '…'
    print('\n---', passage['path'], '---')
    print(text)
PY

TRAIL_ID=$(python3 -c 'import json; print(json.load(open("answer.json", encoding="utf-8"))["trail"])')
./mousa -store quickstart.sqlite trail "$TRAIL_ID" > trail.json
python3 - <<'PY'
import json
trail = json.load(open('trail.json', encoding='utf-8'))
summary = {
    'id': trail['id'],
    'result_sha256': trail['result_sha256'],
    'as_of': trail['as_of'],
    'sources': trail['sources'],
    'packing': trail['packing'],
}
print(json.dumps(summary, indent=2))
PY

./mousa -store quickstart.sqlite verify --trail "$TRAIL_ID"
./mousa -store quickstart.sqlite verify
)
```

## Real output excerpts

One clean Linux worker completed the block end to end in 74.73 seconds on
2026-11-29. That wall time is a conservative measurement of one run, not a
performance guarantee; the sync summary's own `elapsed_seconds` was 44.60.
Workspace names, access event IDs, trail IDs, digests and timings differ between
runs. These excerpts keep the emitted structure but omit the licensed corpus
passage text; the commands print that text in the terminal.

```text
workspace: /tmp/tmp.moWhNREERE
nfcorpus.zip: OK
{
  "source": "nfcorpus",
  "input": "jsonl",
  "segment_policy": "fixed-v1",
  "total_items": 3633,
  "store_bytes": 37171200,
  "elapsed_seconds": 44.603102964,
  "access": "allow"
}
trail: 5aee165c0d1188ea0f73c6df5719fac766afd1e41c00129657de481412880e17

--- MED-2678 ---
[passage text printed by the command]

--- MED-2675 ---
[passage text printed by the command]

--- MED-2172 ---
[passage text printed by the command]
{
  "id": "5aee165c0d1188ea0f73c6df5719fac766afd1e41c00129657de481412880e17",
  "result_sha256": "429b634cb621908c0058f448873bba20797a2cb921c61a0c183ee462c4c8798b",
  "as_of": 7267,
  "sources": [
    {
      "access": "allow",
      "access_event_id": "475d1dbe2af53472e80f4fa2bf326066f0e18ca5d7c585231428e6949666e984",
      "head": {
        "leaf_sha256": "d4c2283675630547c933361d665fd9c0ebf2cad9e17992aeab6b0c0012343a80",
        "seq": 7267
      },
      "outcome": "allow",
      "reasons": [
        "allow"
      ],
      "source_id": "c39badebee052b0f1b5829f7a73e1fae5df553ed06b8b833847c9c17a0d885ab"
    }
  ],
  "packing": {
    "policy": "first-fit-v1",
    "used": 3863
  }
}
{
  "scope": "trails",
  "record_counts": {
    "trail": 1
  }
}
{
  "scope": "store",
  "record_counts": {
    "access_event": 1,
    "artifact": 3633,
    "ingest_receipt": 3633,
    "item_change": 3633,
    "note": 0,
    "observation": 3633,
    "path_move": 0,
    "representation": 3633,
    "request_admission": 0,
    "request_outcome": 0,
    "segment": 3647,
    "source": 1,
    "source_history": 0,
    "source_ingest_state": 1,
    "source_withdrawal": 0,
    "trail": 1
  }
}
```

## What the output means

The sync summary reports 3,633 current items and records the initial `allow`
access event. The query output starts with the best-packed passages. Each
passage's `path` is the NFCorpus document ID because the conversion used that ID
as the Mousa item ID. The terminal display truncates each passage; `answer.json`
contains the full query response. The first result should be the liquid-smoke
polycyclic aromatic hydrocarbon abstract. The result is lexical evidence, not a
generated answer or medical advice.

The trail summary is the durable record for that exact query: store snapshot,
source access decision, request, score evidence (in the complete `trail.json`),
packing decision, and result digest. `verify --trail` checks the named trail;
the final `verify` scans the whole store, including canonical records, lookup
projections, the append-only log, and full-text index integrity.

The byte budget is released evidence text, not JSON overhead or model tokens.
Passage coordinates and digests are available with `query --full`; see
[verify a selected passage's location](CAPABILITIES.md#verify-a-selected-passages-location)
for their exact normalization contract.

## If something fails

- checksum failure: remove `nfcorpus.zip` in the temporary workspace and retry;
  do not bypass the digest check.
- `access_default` or an empty result: rerun the sync command exactly as written;
  `--allow` is required because Mousa sources default to deny.
- A store schema error: rebuild the current binary and create a fresh temporary
  workspace. Do not pass a store written by another schema.
- Network or archive failures leave no Mousa store changes outside the temporary
  workspace.

## Keep going

- [Usage guide](USAGE.md) for directory input, collections, notes, service mode,
  access control, backup and recovery.
- [Capability matrix](CAPABILITIES.md) for supported behavior and limitations.
- `eval/beir/check_quickstart.sh` runs this guide's command block as a rot check.
