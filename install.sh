#!/bin/sh
# Install a prebuilt Mousa release binary after verifying its checksum.
set -eu

fail() {
	printf 'mousa install: %s\n' "$1" >&2
	exit 1
}

main() {
	if [ $# -gt 1 ]; then
		printf '%s\n' 'usage: install.sh [vRELEASE]' >&2
		exit 2
	fi

	platform=$(uname -s)/$(uname -m)
	case $platform in
		Linux/x86_64 | Linux/amd64)
			binary=mousa-linux-amd64
			;;
		Linux/aarch64 | Linux/arm64)
			binary=mousa-linux-arm64
			;;
		Darwin/arm64)
			binary=mousa-darwin-arm64
			;;
		*)
			fail "unsupported platform $platform; prebuilt binaries exist for linux/amd64, linux/arm64 and darwin/arm64"
			;;
	esac

	if ! command -v curl >/dev/null 2>&1; then
		fail 'curl is required'
	fi
	if command -v shasum >/dev/null 2>&1; then
		:
	elif command -v sha256sum >/dev/null 2>&1; then
		:
	else
		fail 'shasum or sha256sum is required'
	fi

	if [ $# -eq 1 ]; then
		release=$1
		case $release in
			v[0-9]*) ;;
			*) fail "release must be a v* tag, got $release" ;;
		esac
	else
		if ! releases=$(curl -fsSL 'https://api.github.com/repos/graydeon/mousa/releases?per_page=1'); then
			fail 'could not list releases'
		fi
		release=$(printf '%s\n' "$releases" | tr ',' '\n' | sed -n 's/^[[:space:]]*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
		case $release in
			v[0-9]*) ;;
			*) fail 'could not resolve the latest release tag' ;;
		esac
	fi

	if [ -n "${MOUSA_INSTALL_BASE_URL:-}" ]; then
		download_base=${MOUSA_INSTALL_BASE_URL%/}
	else
		download_base=https://github.com/graydeon/mousa/releases/download/$release
	fi

	if [ -z "${HOME:-}" ]; then
		fail 'HOME is not set'
	fi
	install_dir=$HOME/.local/bin
	destination=$install_dir/mousa
	if [ -d "$destination" ]; then
		fail "$destination is a directory"
	fi
	mkdir -p "$install_dir"

	temporary=$(mktemp -d "${TMPDIR:-/tmp}/mousa-install.XXXXXX")
	stage=
	cleanup() {
		rm -rf "$temporary"
		if [ -n "$stage" ]; then
			rm -f "$stage"
		fi
	}
	trap cleanup EXIT
	printf 'downloading %s %s\n' "$binary" "$release" >&2
	if ! curl -fsSL "$download_base/$binary" -o "$temporary/$binary"; then
		fail "could not download $binary"
	fi
	if ! curl -fsSL "$download_base/SHA256SUMS" -o "$temporary/SHA256SUMS"; then
		fail 'could not download SHA256SUMS'
	fi

	if ! (cd "$temporary" && grep " $binary\$" SHA256SUMS > checksum); then
		fail "SHA256SUMS does not contain $binary"
	fi
	if command -v shasum >/dev/null 2>&1; then
		if ! (cd "$temporary" && shasum -a 256 -c checksum >/dev/null); then
			fail 'checksum verification failed; refusing to install'
		fi
	else
		if ! (cd "$temporary" && sha256sum -c checksum >/dev/null); then
			fail 'checksum verification failed; refusing to install'
		fi
	fi

	stage=$(mktemp "$install_dir/.mousa-new.XXXXXX")
	install -m 0755 "$temporary/$binary" "$stage"
	if ! version_output=$("$stage" version); then
		fail 'downloaded binary failed its version check; refusing to install'
	fi
	mv -f "$stage" "$destination"
	stage=
	printf 'installed: %s\n' "$destination"
	printf '%s\n' "$version_output"
}

{
	main "$@"
}
