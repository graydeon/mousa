#!/bin/sh
# Execute every shell block in docs/QUICKSTART.md so the public guide cannot rot.
set -eu
cd "$(dirname "$0")/../.."
awk '
	/^```sh$/ { in_block = 1; next }
	/^```$/ {
		if (in_block) {
			in_block = 0
			print ""
		}
		next
	}
	in_block { print }
' docs/QUICKSTART.md | sh -eu
