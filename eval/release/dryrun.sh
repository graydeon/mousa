#!/bin/sh
# Build the release-candidate binaries twice, verify reproducible hashes, and
# run the README quickstart exactly as written. Nothing is tagged or published.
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

out=$(mktemp -d)
printf 'workspace: %s\n' "$out"
go version
mkdir "$out/first" "$out/second"
ldflags="-X main.sourceCommit=$source_commit"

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
if ! cmp -s "$out/first/mousa-linux-amd64" "$quickstart_workspace/mousa"; then
	printf '%s\n' 'README quickstart binary differs from the linux/amd64 release artifact' >&2
	exit 1
fi
printf '%s\n' 'README build matches linux/amd64 artifact: OK'

"$out/first/mousa-linux-amd64" version > "$out/version.json"
python3 - "$quickstart_workspace/answer.json" "$quickstart_workspace/trail.json" "$out/version.json" "$source_commit" <<'PY'
import json
import sys
answer = json.load(open(sys.argv[1], encoding='utf-8'))
trail = json.load(open(sys.argv[2], encoding='utf-8'))
version = json.load(open(sys.argv[3], encoding='utf-8'))
assert answer['trail'], answer
assert trail['id'] == answer['trail'], (answer, trail)
assert any('harbor inspection' in passage['text'] for passage in answer['passages']), answer
assert version['source_commit'] == sys.argv[4], version
print('README quickstart smoke: OK')
print('passages:', len(answer['passages']))
print('source commit:', version['source_commit'])
PY
