#!/usr/bin/env bash
# Print the changelog section of a release tag, for the GitHub release page.
# Usage: scripts/release-notes.sh TAG
#
#   v*               CHANGELOG.md
#   edgelet-kube-v*  kube/CHANGELOG.md
#
# The section is the one with the version of the tag, for example [v1.2.0]. A
# pre-release without a section of its own gets the section of its final
# version, or [Unreleased] when that does not exist yet. Any other tag without
# a section, and an empty section, is an error.
#
# CHANGELOG_ROOT        directory with the changelogs (default: the repository)
# GITHUB_REPOSITORY     owner/name; when set, links to files of the repository
#                       point to the files of the tag

set -euo pipefail

ROOT="${CHANGELOG_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
# GitHub refuses a release text of more than 125000 characters. The workflow
# adds the list of downloads.
MAX_BYTES=120000

die() {
  echo "release-notes: $*" >&2
  exit 1
}

[ "$#" -eq 1 ] || die "usage: release-notes.sh TAG"
TAG="$1"

case "$TAG" in
  edgelet-kube-v[0-9]*) DIR="kube/" VERSION="${TAG#edgelet-kube-}" ;;
  v[0-9]*) DIR="" VERSION="$TAG" ;;
  *) die "$TAG is not a release tag of Edgelet or edgelet-kube" ;;
esac
NAME="${DIR}CHANGELOG.md"
FILE="${ROOT}/${NAME}"
[ -f "$FILE" ] || die "$NAME not found"

# v1.38.0-rc.1+edgelet1 is a pre-release of v1.38.0+edgelet1.
CORE="${VERSION%%+*}"
BUILD="${VERSION#"$CORE"}"
FINAL="${CORE%%-*}${BUILD}"

has_section() {
  grep -qF "## [$1]" "$FILE"
}

section() {
  awk -v want="## [$1]" '
    /^## \[/ { found = index($0, want) == 1; next }
    found { print }
  ' "$FILE"
}

if has_section "$VERSION"; then
  SECTION="$VERSION"
elif [ "$VERSION" = "$FINAL" ]; then
  die "$NAME has no section [$VERSION]. Rename [Unreleased] to it before you set the tag"
elif has_section "$FINAL"; then
  SECTION="$FINAL"
else
  SECTION="Unreleased"
  has_section "$SECTION" || die "$NAME has no section [$VERSION], [$FINAL] or [Unreleased]"
fi

BODY="$(section "$SECTION")"
# Headings alone are not an entry.
if ! awk '!/^#/ && /[^[:space:]]/ { found = 1 } END { exit !found }' <<<"$BODY"; then
  die "section [$SECTION] in $NAME is empty"
fi

if [ -n "${GITHUB_REPOSITORY:-}" ]; then
  # A + in a path of a web address can be read as a space.
  BASE="https://github.com/${GITHUB_REPOSITORY}/blob/${TAG//+/%2B}/${DIR}"
  # Leave web addresses (they have a colon) and links within the page (#) alone.
  BODY="$(printf '%s\n' "$BODY" | sed "s|](\([^):#][^):]*\))|](${BASE}\1)|g")"
fi

NOTES="## Changes
"
if [ "$VERSION" != "$FINAL" ] && [ "$SECTION" != "$VERSION" ]; then
  NOTES="${NOTES}
This is a pre-release. The list has all changes since the last release, not only those since the previous pre-release.
"
fi
# The section starts with the empty line below its heading. $(...) removed the
# empty lines at its end.
NOTES="${NOTES}
$(printf '%s\n' "$BODY" | sed '/./,$!d')"
if [ -n "${GITHUB_REPOSITORY:-}" ]; then
  NOTES="${NOTES}

Earlier versions: [${NAME}](${BASE}CHANGELOG.md)"
fi

BYTES="$(printf '%s\n' "$NOTES" | wc -c | tr -d ' ')"
[ "$BYTES" -le "$MAX_BYTES" ] || die "the notes have $BYTES bytes, more than the $MAX_BYTES that fit on a release page"
printf '%s\n' "$NOTES"
