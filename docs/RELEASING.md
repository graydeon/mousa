# Releasing Mousa

**Status: not yet done.** No Mousa release has been tagged or published. This
file records the release procedure to follow when a first release is approved;
it is not evidence that a release exists.

The release dry run is continuous-integration evidence only. It does not sign,
tag, upload, or publish anything.

## Maintainer procedure

Start on a Linux amd64 host with `git`, Python 3 with `venv` and `pip`,
`sha256sum`, and the Go release toolchain used by the `release-dry-run` CI job.
The dry run installs the pinned Python verifier dependencies from PyPI into a
temporary virtual environment. At the time of writing that job uses Go 1.25.0
and Python 3.12. Use the commit intended for release, with CI green for that
commit.

Set the two release values before running the commands. The version below is an
example, not a chosen release number:

```sh
set -eu
source_commit=0000000000000000000000000000000000000000  # replace with the full commit
version=v0.1.0                                          # replace with the approved tag
```

Check out exactly that commit in a clean tree:

```sh
git fetch origin --tags
git switch --detach "$source_commit"
test "$(git rev-parse HEAD)" = "$source_commit"
test -z "$(git status --porcelain)"
go version
```

Refuse to reuse an existing tag, then create the annotated tag locally:

```sh
if git rev-parse -q --verify "refs/tags/$version" >/dev/null 2>&1; then
  printf 'tag already exists: %s\n' "$version" >&2
  exit 1
fi
git tag -a "$version" "$source_commit" -m "mousa $version"
```

Build and check the release candidate. The script builds linux/amd64,
linux/arm64, and darwin/arm64 twice with separate Go caches, verifies
`SHA256SUMS` across both builds, runs the README quickstart exactly as written,
and checks that the binary reports the same source commit. It then exports the
quickstart answer's receipt, verifies it store-free with the Go CLI and the
independent Python verifier, changes one byte of the receipt, and checks that
both verifiers reject it:

```sh
build_log=$(mktemp)
MOUSA_SOURCE_COMMIT=$source_commit sh eval/release/dryrun.sh >"$build_log" 2>&1
cat "$build_log"
workspace=$(sed -n 's/^workspace: //p' "$build_log" | head -n 1)
test -n "$workspace"
```

Collect the first artifact set and its checksum file outside the repository:

```sh
release_dir=$(mktemp -d)/mousa-$version
mkdir -p "$release_dir"
cp "$workspace/first/mousa-linux-amd64" \
  "$workspace/first/mousa-linux-arm64" \
  "$workspace/first/mousa-darwin-arm64" \
  "$workspace/first/SHA256SUMS" \
  "$release_dir/"
printf 'release directory: %s\n' "$release_dir"
(
  cd "$release_dir"
  sha256sum -c SHA256SUMS
)
```

On the Linux build host, confirm that the linux/amd64 artifact reports the
release commit:

```sh
test "$("$release_dir/mousa-linux-amd64" version | python3 -c 'import json,sys; print(json.load(sys.stdin)["source_commit"])')" = "$source_commit"
```

Only after those checks pass, push the tag and publish the three binaries and
`SHA256SUMS` together as the release artifacts:

```sh
git push origin "$version"
```

The publication step has not been performed. When it is performed, attach
exactly these four files to the GitHub release for the tag:

```text
mousa-linux-amd64
mousa-linux-arm64
mousa-darwin-arm64
SHA256SUMS
```

## How a stranger rebuilds and compares

A stranger can check that the published checksums correspond to the source at
the tagged commit. They need the published `SHA256SUMS`, the artifact they plan
to run, Git, Python 3, `sha256sum`, and the same Go toolchain recorded for the
release.

Clone the public source and check out the tag:

```sh
git clone https://github.com/graydeon/mousa.git
cd mousa
git fetch origin --tags
git checkout v0.1.0  # replace with the release tag
source_commit=$(git rev-parse HEAD)
```

Rebuild all three targets and run the same quickstart check:

```sh
build_log=$(mktemp)
MOUSA_SOURCE_COMMIT=$source_commit sh eval/release/dryrun.sh >"$build_log" 2>&1
cat "$build_log"
workspace=$(sed -n 's/^workspace: //p' "$build_log" | head -n 1)
test -n "$workspace"
```

If the downloaded release files are in `$download_dir`, compare the published
checksums with every freshly rebuilt artifact:

```sh
(
  cd "$workspace/first"
  sha256sum -c "$download_dir/SHA256SUMS"
)
```

Then check the downloaded artifact itself. For the linux/amd64 artifact:

```sh
(
  cd "$download_dir"
  grep ' mousa-linux-amd64$' SHA256SUMS | sha256sum -c -
  ./mousa-linux-amd64 version
)
```

The version output's `source_commit` must be the commit of the release tag. If
any checksum or commit differs, do not run the artifact.

A byte match means the artifact and the rebuild were produced from the same
source commit with the same pinned module inputs, build flags, target settings,
and compatible Go toolchain. It does not replace signatures or provenance:
`SHA256SUMS` is only as trustworthy as the channel that served it. Releases do
not yet have signatures or provenance attestations.
