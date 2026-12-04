#!/bin/sh
# Build the release-candidate binaries twice, verify reproducible hashes,
# and smoke-test the Linux binary and installer. Nothing is tagged or published.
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

binary=$out/first/mousa-linux-amd64
printf '%s\n' '{"id":"inspection","text":"The harbor inspection uses dry dock 3."}' |
	"$binary" -store "$out/smoke.sqlite" sync --allow --source release-smoke > /dev/null
"$binary" -store "$out/smoke.sqlite" query --source release-smoke 'harbor inspection' > "$out/answer.json"
"$binary" version > "$out/version.json"
python3 - "$out/answer.json" "$out/version.json" "$source_commit" "$release_version" <<'PY'
import json
import sys

with open(sys.argv[1], encoding='utf-8') as f:
    answer = json.load(f)
with open(sys.argv[2], encoding='utf-8') as f:
    version = json.load(f)
assert any('harbor inspection' in passage['text'] for passage in answer['passages']), answer
assert version['source_commit'] == sys.argv[3], version
if sys.argv[4]:
    assert version['release_version'] == sys.argv[4], version
else:
    assert 'release_version' not in version, version
print('release binary sync and query: OK')
PY

python3 eval/release/test_install.py install.sh "$out/first" "$release_version"
python3 eval/release/test_review_contract.py .
