#!/bin/bash
# Usage: scripts/release-notes.sh vX.Y.Z[-PRE]
# Checks the tag and prints the section of CHANGELOG.md for its version. A prerelease uses the
# section of its base version: v0.2.0-rc.1 uses 0.2.0.
set -euo pipefail

tag=${1:?usage: scripts/release-notes.sh vX.Y.Z}
number='(0|[1-9][0-9]*)'
word='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
if ! [[ $tag =~ ^v($number\.$number\.$number)(-$word(\.$word)*)?$ ]]; then
  echo "release-notes: $tag is not a version tag like v1.2.3 or v1.2.3-rc.1" >&2
  exit 1
fi
version=${BASH_REMATCH[1]}

notes=$(awk -v heading="## [$version]" '
  /^## / { inside = (index($0, heading) == 1); next }
  /^\[[^]]*\]: / { next }
  inside { print }
' "$(dirname "$0")/../CHANGELOG.md")
if [ -z "${notes//[[:space:]]/}" ]; then
  echo "release-notes: CHANGELOG.md has no text under \"## [$version]\"" >&2
  exit 1
fi
printf '%s\n' "$notes"
