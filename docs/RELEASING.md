# Releasing Mousa

**Status:** `v0.1.0-alpha.1` was tagged and published as a GitHub pre-release on
2026-11-30. The release workflow publishes every tag as a pre-release. This file records the
procedure for each new release, how to install one, and how to reproduce its build.

The release dry run is evidence only. It does not tag, upload, or publish
anything by itself.

## What happens on a tag

`.github/workflows/release.yml` runs only when a `v*` tag is pushed. The job:

1. checks out the tagged commit;
2. runs `eval/release/dryrun.sh` with `MOUSA_RELEASE_VERSION` set to the tag;
3. creates a GitHub pre-release with the tag as its title; and
4. attaches exactly these four files:

```text
mousa-linux-amd64
mousa-linux-arm64
mousa-darwin-arm64
SHA256SUMS
```

The workflow uses GitHub's token with `contents: write` on that job only. The
token is not used by the dry run or the install test.

## Maintainer procedure

Start on a Linux amd64 host with `git`, Python 3 with `venv` and `pip`,
`curl`, `sha256sum`, and the Go release toolchain used by the release CI job.
At the time of writing that job uses Go 1.25.0 and Python 3.12. The dry run
installs the pinned Python verifier dependencies from PyPI into a temporary
virtual environment. Use the commit intended for release, with CI green for
that commit.

Set the two release values before running the commands. The version is the new
tag, which must not exist yet:

```sh
set -eu
source_commit=0000000000000000000000000000000000000000  # replace with the full commit
version=vX.Y.Z-alpha.N  # replace with the new tag
```

Check out exactly that commit in a clean tree:

```sh
git fetch origin --tags
git switch --detach "$source_commit"
test "$(git rev-parse HEAD)" = "$source_commit"
test -z "$(git status --porcelain)"
go version
```

Refuse to reuse an existing tag:

```sh
if git rev-parse -q --verify "refs/tags/$version" >/dev/null 2>&1; then
  printf 'tag already exists: %s\n' "$version" >&2
  exit 1
fi
```

Run the release-candidate dry run before tagging. It builds linux/amd64,
linux/arm64, and darwin/arm64 twice with separate Go caches, verifies
`SHA256SUMS` across both builds, runs the README quickstart exactly as written,
verifies the quickstart receipt with the Go CLI and independent Python
verifier, checks rejection of a one-byte receipt mutation, and tests
`install.sh` against the built artifacts on a local file server:

```sh
build_log=$(mktemp)
MOUSA_SOURCE_COMMIT=$source_commit \
MOUSA_RELEASE_VERSION=$version \
  sh eval/release/dryrun.sh >"$build_log" 2>&1
cat "$build_log"
```

The linux/amd64 artifact's `version` output must contain both the full
`source_commit` and the tag as `release_version`.

Only after the dry run passes, create and push the annotated tag. Pushing the
tag is the point of publication: it starts the workflow that creates the
GitHub pre-release and attaches the four files.

```sh
git tag -a "$version" "$source_commit" -m "mousa $version"
git push origin "$version"
```

Inspect the release workflow run and the created pre-release before pointing
users at it. The uploaded assets must be exactly the four files listed above.

## Installing a release

To avoid piping straight into a shell, download the installer to a temporary file and run
it only after `curl` completes successfully. This checks the installer
transport before the shell reads it:

```sh
installer=$(mktemp)
if curl -fsSL https://raw.githubusercontent.com/graydeon/mousa/main/install.sh -o "$installer"; then
  sh "$installer"
fi
rm -f "$installer"
```

To install a chosen release instead of the newest release, pass its tag:

```sh
installer=$(mktemp)
if curl -fsSL https://raw.githubusercontent.com/graydeon/mousa/main/install.sh -o "$installer"; then
  sh "$installer" v0.1.0-alpha.1
fi
rm -f "$installer"
```

`install.sh` supports linux/amd64, linux/arm64, and darwin/arm64. It downloads
only the matching binary and `SHA256SUMS` for a named release. When no release
is named, it first makes one GitHub release-list API call because GitHub's
`/releases/latest` download redirect does not select pre-releases. It verifies
the binary checksum, stages the executable beside the destination, runs
`mousa version` on that staged executable, and only then renames it to
`~/.local/bin/mousa` without sudo. It prints the installed path and version.
It has no telemetry and makes no network calls outside GitHub release
resolution and those two downloads.

## Reproducing a release build

Release builds are reproducible. Anyone can rebuild a release on a Linux amd64
host and check that the published checksums correspond to the source at the
tagged commit. You need the published `SHA256SUMS`,
the artifact you plan to run, Git, Python 3 with `venv` and `pip`, `curl`,
`sha256sum`, and the same Go toolchain recorded for the release.

Clone the public source and check out the tag:

```sh
git clone https://github.com/graydeon/mousa.git
cd mousa
git fetch origin --tags
git checkout v0.1.0-alpha.1  # replace with the release tag
source_commit=$(git rev-parse HEAD)
version=v0.1.0-alpha.1       # replace with the release tag
```

Rebuild all three targets and run the same checks:

```sh
build_log=$(mktemp)
MOUSA_SOURCE_COMMIT=$source_commit \
MOUSA_RELEASE_VERSION=$version \
  sh eval/release/dryrun.sh >"$build_log" 2>&1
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

The version output's `source_commit` must be the commit of the release tag and
its `release_version` must be the tag. If any checksum, commit, or version
differs, do not run the artifact.

A byte match means the artifact and the rebuild were produced from the same
source commit, release-version stamp, pinned module inputs, build flags,
target settings, and compatible Go toolchain. It does not replace signatures
or provenance: `SHA256SUMS` is only as trustworthy as the channel that served
it. Releases do not yet have signatures or provenance attestations.
