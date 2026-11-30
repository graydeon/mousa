#!/bin/sh
# Build the release-candidate binaries twice, verify reproducible hashes, and
# smoke the linux/amd64 binary through the README quickstart shape in an empty
# directory. Nothing is tagged or published.
set -eu
cd "$(dirname "$0")/../.."

out=$(mktemp -d)
printf 'workspace: %s\n' "$out"
go version
mkdir "$out/first" "$out/second" "$out/empty"

build_set() {
	dest=$1
	cache=$out/gocache-${dest##*/}
	GOCACHE="$cache" GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$dest/mousa-linux-amd64" ./cmd/mousa
	GOCACHE="$cache" GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$dest/mousa-linux-arm64" ./cmd/mousa
	GOCACHE="$cache" GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$dest/mousa-darwin-arm64" ./cmd/mousa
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

# The README quickstart does not supply sample documents. Keep its command
# sequence and supply one minimal fixture so the query is a real end-to-end check.
mkdir "$out/empty/documents"
printf '%s\n' 'The harbor inspection uses dry dock 3.' > "$out/empty/documents/harbor.md"
cp "$out/first/mousa-linux-amd64" "$out/empty/mousa"
(
	cd "$out/empty"
	./mousa -store local.sqlite sync --preview ./documents > preview.json
	./mousa -store local.sqlite sync --allow ./documents > sync.json
	./mousa -store local.sqlite query --budget-bytes 4096 ./documents 'harbor inspection' > answer.json
	trail_id=$(python3 -c 'import json; print(json.load(open("answer.json", encoding="utf-8"))["trail"])')
	./mousa -store local.sqlite trail "$trail_id" > trail.json
)
python3 - "$out/empty/answer.json" "$out/empty/trail.json" <<'PY'
import json
import sys
answer = json.load(open(sys.argv[1], encoding='utf-8'))
trail = json.load(open(sys.argv[2], encoding='utf-8'))
assert answer['trail'], answer
assert trail['id'] == answer['trail'], (answer, trail)
assert any('harbor inspection' in passage['text'] for passage in answer['passages']), answer
print('README quickstart smoke: OK')
print('passages:', len(answer['passages']))
PY
