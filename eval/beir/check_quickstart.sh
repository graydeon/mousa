#!/bin/sh
# Run the copy block in docs/QUICKSTART.md exactly as a reader would.
set -eu
cd "$(dirname "$0")/../.."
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
' docs/QUICKSTART.md); then
	printf '%s\n' 'docs/QUICKSTART.md: expected one complete, non-empty sh block' >&2
	exit 1
fi
printf '%s\n' "$script" | sh
