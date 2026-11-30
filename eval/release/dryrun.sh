#!/bin/sh
# Build the release-candidate binaries twice, verify reproducible hashes, run
# the README quickstart exactly as written, verify its receipt offline, and
# test install.sh locally. Nothing is tagged or published.
set -eu
cd "$(dirname "$0")/../.."

source_commit=${MOUSA_SOURCE_COMMIT:-}
if [ -z "$source_commit" ] && git rev-parse --verify HEAD >/dev/null 2>&1; then
	source_commit=$(git rev-parse HEAD)
fi
if [ ${#source_commit} -ne 40 ]; then
	printf '%s\n' 'source commit unavailable; set MOUSA_SOURCE_COMMIT to the full commit hash' >&2
	exit 1
fi
case $source_commit in
	*[!0-9a-f]*)
		printf '%s\n' 'MOUSA_SOURCE_COMMIT must be lowercase hexadecimal' >&2
		exit 1
		;;
esac
export MOUSA_SOURCE_COMMIT=$source_commit

release_version=${MOUSA_RELEASE_VERSION:-}
if [ -z "$release_version" ] && git describe --exact-match --tags HEAD >/dev/null 2>&1; then
	release_version=$(git describe --exact-match --tags HEAD)
fi
case $release_version in
	'' | v[0-9]*) ;;
	*)
		printf '%s\n' 'release version must be empty or a v* tag' >&2
		exit 1
		;;
esac

out=$(mktemp -d)
repo_root=$PWD
printf 'workspace: %s\n' "$out"
go version
mkdir "$out/first" "$out/second"
ldflags="-X main.sourceCommit=$source_commit"
if [ -n "$release_version" ]; then
	ldflags="$ldflags -X main.releaseVersion=$release_version"
fi

build_set() {
	dest=$1
	cache=$out/gocache-${dest##*/}
	GOCACHE="$cache" GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$dest/mousa-linux-amd64" ./cmd/mousa
	GOCACHE="$cache" GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$dest/mousa-linux-arm64" ./cmd/mousa
	GOCACHE="$cache" GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$dest/mousa-darwin-arm64" ./cmd/mousa
}

build_set "$out/first"
build_set "$out/second"
(
	cd "$out/first"
	sha256sum mousa-linux-amd64 mousa-linux-arm64 mousa-darwin-arm64 > SHA256SUMS
	sha256sum -c SHA256SUMS
)
(
	cd "$out/second"
	sha256sum -c "$out/first/SHA256SUMS"
)
printf '%s\n' 'reproducible builds: OK'
cat "$out/first/SHA256SUMS"

verifier_env=$out/verifier-env
python3 -m venv "$verifier_env"
"$verifier_env/bin/python" -m pip install --disable-pip-version-check -r verifier/python/requirements.txt
python_verify=$verifier_env/bin/python

if ! script=$(awk '
	/^```sh$/ {
		if (in_block || ++blocks > 1) exit 1
		in_block = 1
		next
	}
	/^```$/ && in_block { in_block = 0; next }
	in_block {
		if ($0 ~ /^[[:space:]]*[^[:space:]#]/) has_command = 1
		print
	}
	END { if (blocks != 1 || in_block || !has_command) exit 1 }
' README.md); then
	printf '%s\n' 'README.md: expected one complete, non-empty sh block' >&2
	exit 1
fi
quickstart_log=$out/readme-quickstart.out
quickstart_err=$out/readme-quickstart.err
if ! printf '%s\n' "$script" | sh >"$quickstart_log" 2>"$quickstart_err"; then
	cat "$quickstart_log" "$quickstart_err" >&2
	exit 1
fi
quickstart_workspace=$(sed -n 's/^workspace: //p' "$quickstart_log" | head -n 1)
if [ ! -x "$quickstart_workspace/mousa" ]; then
	printf '%s\n' 'README quickstart did not produce its binary' >&2
	exit 1
fi
if [ -z "$release_version" ]; then
	if ! cmp -s "$out/first/mousa-linux-amd64" "$quickstart_workspace/mousa"; then
		printf '%s\n' 'README quickstart binary differs from the linux/amd64 release artifact' >&2
		exit 1
	fi
	printf '%s\n' 'README build matches linux/amd64 artifact: OK'
else
	printf '%s\n' 'release-stamped artifact: README binary comparison skipped'
fi

"$out/first/mousa-linux-amd64" version > "$out/version.json"
python3 - "$quickstart_workspace/answer.json" "$quickstart_workspace/trail.json" "$out/version.json" "$source_commit" "$release_version" <<'PY'
import json
import sys
answer = json.load(open(sys.argv[1], encoding='utf-8'))
trail = json.load(open(sys.argv[2], encoding='utf-8'))
version = json.load(open(sys.argv[3], encoding='utf-8'))
assert answer['trail'], answer
assert trail['id'] == answer['trail'], (answer, trail)
assert any('harbor inspection' in passage['text'] for passage in answer['passages']), answer
assert version['source_commit'] == sys.argv[4], version
release_version = sys.argv[5]
if release_version:
    assert version['release_version'] == release_version, version
else:
    assert 'release_version' not in version, version
print('README quickstart smoke: OK')
print('passages:', len(answer['passages']))
print('source commit:', version['source_commit'])
PY

(
	cd "$quickstart_workspace"
	trail_id=$(python3 -c 'import json; print(json.load(open("answer.json", encoding="utf-8"))["trail"])')
	./mousa -store local.sqlite checkpoint --append-to checkpoints.jsonl >/dev/null
	./mousa -store local.sqlite receipt --trail "$trail_id" --against checkpoints.jsonl > receipt.json 2> receipt-export.err
	./mousa verify --receipt receipt.json --against checkpoints.jsonl > go-receipt.json
	"$python_verify" "$repo_root/verifier/python/mousa_verify.py" receipt \
		--against checkpoints.jsonl receipt.json > python-receipt.json
	python3 - "$trail_id" <<'PY'
import json
import sys
trail_id = sys.argv[1]
go_result = json.load(open('go-receipt.json', encoding='utf-8'))
python_result = json.load(open('python-receipt.json', encoding='utf-8'))
assert go_result == python_result, (go_result, python_result)
assert go_result['history'] == 'anchored', go_result
assert go_result['scope'] == 'receipt', go_result
assert go_result['trail_id'] == trail_id, (go_result, trail_id)
print('store-free receipt verification: OK')
PY
	python3 - <<'PY'
from pathlib import Path
source = Path('receipt.json').read_bytes()
marker = b'"trail":"'
start = source.index(marker) + len(marker)
mutated = bytearray(source)
mutated[start] = ord('B' if mutated[start:start + 1] == b'A' else 'A')
assert len(mutated) == len(source)
assert sum(left != right for left, right in zip(source, mutated)) == 1
Path('tampered-receipt.json').write_bytes(mutated)
PY
	if ./mousa verify --receipt tampered-receipt.json \
		--against checkpoints.jsonl > tampered-go.out 2>&1; then
		printf '%s\n' 'tampered receipt unexpectedly passed Go verification' >&2
		exit 1
	fi
	if "$python_verify" "$repo_root/verifier/python/mousa_verify.py" receipt \
		--against checkpoints.jsonl tampered-receipt.json > tampered-python.out 2>&1; then
		printf '%s\n' 'tampered receipt unexpectedly passed Python verification' >&2
		exit 1
	fi
	cat tampered-go.out tampered-python.out
	printf '%s\n' 'tampered receipt rejection: OK'
)

python3 eval/release/test_install.py install.sh "$out/first" "$release_version"
python3 eval/release/test_review_contract.py .
