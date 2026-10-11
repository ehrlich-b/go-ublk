#!/usr/bin/env bash
# Print a version's CHANGELOG.md section, falling back to the docs site's
# historical releases page, for a GitHub release body.
# The section starts at "## v0.2.0" and ends before the next "## " heading.
set -euo pipefail
tag=${1:?usage: release-notes.sh vX.Y.Z[-prerelease]}
version=${tag%%+*}
version=${version%%-*}
root=$(dirname "$0")/..
extract() {
	awk -v v="$version" '
		$1 == "##" && $2 == v { on = 1; next }
		on && /^## / { exit }
		on { print }
	' "$1"
}
notes=$(extract "$root/CHANGELOG.md")
if [[ -z "$notes" ]]; then
	notes=$(extract "$root/site/content/go-ublk/releases.md")
fi
printf '%s\n' "$notes" | sed -e '/./,$!d' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}' \
	| sed -e 's#](/#](https://ublk.ehrlich.dev/#g'
