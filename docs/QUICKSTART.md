# Five-minute public quickstart

Build Mousa, index a small public retrieval corpus, ask one question, inspect the
returned evidence and verify its trail. The commands use only the Mousa CLI,
the BEIR NFCorpus subset, and short Python standard-library
conversion and display steps; the Python receipt verifier runs in a temporary
virtual environment with its one pinned dependency. Mousa does not generate an
answer or judge factual truth.

## Requirements

A Linux checkout of this repository with:

- Go 1.25 or newer
- Python 3.9 or newer, with `venv` support
- `curl` and `sha256sum`
- network access for Go modules, one 2.3 MiB corpus download, and the Python
  verifier's one pinned PyNaCl dependency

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
step took 36.85 seconds in the measured run below.

```sh
(
set -eu
repo_root=$PWD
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

./mousa -store quickstart.sqlite checkpoint --init-key > checkpoint.json
./mousa -store quickstart.sqlite receipt --trail "$TRAIL_ID" > receipt.json 2> receipt-export.err
TRUSTED_KEY=$(python3 -c 'import json; print(json.load(open("checkpoint.json", encoding="utf-8"))["public_key"])')
EXPECTED_STORE_ID=$(python3 -c 'import json; print(json.load(open("checkpoint.json", encoding="utf-8"))["store_id"])')
./mousa verify --receipt receipt.json --key "$TRUSTED_KEY" --store-id "$EXPECTED_STORE_ID"

python3 -m venv verifier-env
verifier-env/bin/pip install -q -r "$repo_root/verifier/python/requirements.txt"
verifier-env/bin/python "$repo_root/verifier/python/mousa_verify.py" receipt --key "$TRUSTED_KEY" --store-id "$EXPECTED_STORE_ID" receipt.json

python3 - <<'PY'
import base64
import json
receipt = json.load(open('receipt.json', encoding='utf-8'))
trail = bytearray(base64.b64decode(receipt['trail']))
position = trail.index(b'liquid smoke')
trail[position] = ord('L')
receipt['trail'] = base64.b64encode(bytes(trail)).decode('ascii')
with open('tampered-receipt.json', 'w', encoding='utf-8') as output:
    output.write(json.dumps(receipt, sort_keys=True, separators=(',', ':')) + '\n')
PY
if ./mousa verify --receipt tampered-receipt.json --key "$TRUSTED_KEY" --store-id "$EXPECTED_STORE_ID" > tampered-go.out 2>&1; then
    echo 'tampered receipt unexpectedly passed Go verification' >&2
    exit 1
fi
cat tampered-go.out
if verifier-env/bin/python "$repo_root/verifier/python/mousa_verify.py" receipt --key "$TRUSTED_KEY" --store-id "$EXPECTED_STORE_ID" tampered-receipt.json > tampered-python.out 2>&1; then
    echo 'tampered receipt unexpectedly passed Python verification' >&2
    exit 1
fi
cat tampered-python.out
)
```

## Real output excerpts

One clean Linux worker completed the block end to end in 68 seconds on
2026-11-29. That wall time is a conservative measurement of one run, not a
performance guarantee; the sync summary's own `elapsed_seconds` was 36.85.
Workspace names, access event IDs, trail IDs, digests and timings differ between
runs. These excerpts keep the emitted structure but omit the licensed corpus
passage text; the commands print that text in the terminal.

```text
workspace: /tmp/tmp.HW76ioJkCF
nfcorpus.zip: OK
{
  "source": "nfcorpus",
  "input": "jsonl",
  "segment_policy": "fixed-v1",
  "total_items": 3633,
  "store_bytes": 37163008,
  "elapsed_seconds": 36.851751341,
  "access": "allow"
}
trail: dbdedc6a17898b5f5713a82c2c68095750c1e8930766a5cb79e3faf1a2ad9301

--- MED-2678 ---
[passage text printed by the command]

--- MED-2675 ---
[passage text printed by the command]

--- MED-2172 ---
[passage text printed by the command]
{
  "id": "dbdedc6a17898b5f5713a82c2c68095750c1e8930766a5cb79e3faf1a2ad9301",
  "result_sha256": "e6d12e84f96952751bd2e9908eecb91cd78aedb49fcaa62daac2ae896e50050e",
  "as_of": 7267,
  "sources": [
    {
      "access": "allow",
      "access_event_id": "c421c90650fd8393a9fb149c4b80b32a303aa52e6da7a090e948cc755b80e45d",
      "head": {
        "leaf_sha256": "5a958c192483e9ca55cd987289eeab5f5d55786ae766b8e935c0d69e61c7e129",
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
{
  "history": "unchecked",
  "scope": "receipt",
  "store_id": "682bbaea69d511a0821ecd8b2eac01a3",
  "trail_id": "dbdedc6a17898b5f5713a82c2c68095750c1e8930766a5cb79e3faf1a2ad9301",
  "tree_size": 7268
}
mousa: receipt trail bytes do not match the leaf hash
invalid: trail bytes do not hash to the receipt leaf
```

The last two lines are the expected Go and Python verifier failures for the
deliberately tampered receipt. Successful Python output is omitted here; a zero
exit status is the acceptance signal.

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

The exported receipt carries the exact canonical trail bytes plus a signed
inclusion proof. It does not embed passage text; passages are represented in
the trail by coordinates and content digests. The offline Go and Python receipt
checks use only the exported receipt and key/store ID from the locally
initialized checkpoint. The tamper step changes one byte of the embedded
query text (`liquid` to `Liquid`). Both verifiers reject the edited receipt
because its trail bytes no longer match the receipt leaf hash. Editing the
displayed passage text in `answer.json` is not a receipt input and cannot be
detected by either offline receipt verifier.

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
