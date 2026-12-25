#!/usr/bin/env bash
# check-tag.sh TAG [CHANGELOG]
#
# Fails unless TAG is vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-rc.N and the
# changelog has a non-empty section for the version. Prints that section, which
# becomes the release notes. A release candidate uses the section of its base
# version.
set -euo pipefail

tag=${1:?usage: check-tag.sh TAG [CHANGELOG]}
changelog=${2:-CHANGELOG.md}
num='(0|[1-9][0-9]*)'
if [[ ! $tag =~ ^v$num\.$num\.$num(-rc\.[1-9][0-9]*)?$ ]]; then
  echo "check-tag: '$tag' is not vMAJOR.MINOR.PATCH[-rc.N]" >&2
  exit 1
fi
version=${tag#v}
version=${version%-rc.*}

# A section starts at "## [X.Y.Z]" or "## X.Y.Z" and ends at the next "## ".
notes=$(awk -v v="$version" '
  /^## / { found = ($2 == v || $2 == "[" v "]"); next }
  found  { print }
' "$changelog")
if [[ -z ${notes//[[:space:]]/} ]]; then
  echo "check-tag: $changelog has no section for $version" >&2
  exit 1
fi
printf '%s\n' "$notes"
