#!/usr/bin/env bash
# Test scripts/release-notes.sh with sample tags and sample changelogs.

set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/release-notes.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK:?}"' EXIT
export CHANGELOG_ROOT="$WORK"
unset GITHUB_REPOSITORY

FAILED=0
fail() {
  echo "FAIL: $*" >&2
  FAILED=1
}

# notes NAME TAG WANT... : the notes have every WANT; !TEXT must be absent.
notes() {
  local _name="$1" _tag="$2" _out _want
  shift 2
  if ! _out="$("$SCRIPT" "$_tag" 2>&1)"; then
    fail "$_name: $_out"
    return
  fi
  for _want in "$@"; do
    case "$_want" in
      !*) if grep -qF -- "${_want#!}" <<<"$_out"; then fail "$_name: has [${_want#!}]"; fi ;;
      *) grep -qF -- "$_want" <<<"$_out" || fail "$_name: lacks [$_want]" ;;
    esac
  done
}

# refused NAME TAG WANT : the script ends with an error that has WANT, and
# prints nothing that could become a release text.
refused() {
  local _name="$1" _tag="$2" _want="$3" _out
  if _out="$("$SCRIPT" "$_tag" 2>"$WORK/err")"; then
    fail "$_name: no error"
  fi
  [ -z "$_out" ] || fail "$_name: printed notes"
  grep -qF -- "$_want" "$WORK/err" || fail "$_name: wrong error: $(cat "$WORK/err")"
}

mkdir -p "$WORK/kube"
cat >"$WORK/CHANGELOG.md" <<'EOF'
# Changelog

## [Unreleased]

### Added

- agent-next

## [v1.3.0]

### Added

### Fixed

## [v1.2.10]

- agent-1.2.10

## [v1.2.1] - 01-02-2026

### Fixed

- agent-1.2.1 [policy](SECURITY.md) [web](https://example.com/a) [below](#x)

## [v1.1.0-rc.1]

- agent-1.1.0-rc.1

## [v1.1.0]

- agent-1.1.0
EOF
cat >"$WORK/kube/CHANGELOG.md" <<'EOF'
# Changelog

## [Unreleased]

- kube-next

## [v1.37.2+edgelet2]

- kube-second [guide](README.md)

## [v1.37.2+edgelet1]

- kube-first
EOF

pre='This is a pre-release.'
notes "release" v1.2.1 agent-1.2.1 "### Fixed" '!agent-1.2.10' '!agent-next' '!agent-1.1.0' '!kube-' '!## [' "!$pre"
notes "first of two similar versions" v1.2.10 agent-1.2.10 '!policy'
notes "last section of the file" v1.1.0 agent-1.1.0 '!rc.1'
notes "pre-release with its own section" v1.1.0-rc.1 agent-1.1.0-rc.1 "!$pre"
notes "pre-release without a section" v1.4.0-rc.1 agent-next "$pre" '!agent-1' '!kube-'
notes "pre-release, final section is there" v1.2.1-rc.3 agent-1.2.1 "$pre" '!agent-next'
notes "edgelet-kube release" edgelet-kube-v1.37.2+edgelet1 kube-first '!kube-second' '!agent-' '!kube-next'
notes "edgelet-kube pre-release" edgelet-kube-v1.38.0-rc1+edgelet1 kube-next "$pre" '!agent-'
notes "edgelet-kube pre-release of a second build" edgelet-kube-v1.37.2-rc.1+edgelet2 kube-second "$pre" '!kube-next'

refused "release without a section" v9.9.9 "no section [v9.9.9]"
refused "edgelet-kube release without a section" edgelet-kube-v1.37.2+edgelet3 "kube/CHANGELOG.md has no section [v1.37.2+edgelet3]"
refused "section with headings only" v1.3.0 "section [v1.3.0] in CHANGELOG.md is empty"
refused "dots are not wildcards" v1x2.1 "no section"
refused "unknown tag" test-1 "not a release tag"

# Both publishers: links point to the repository that runs the workflow.
for repo in example-a/edgelet example-b/edgelet; do
  export GITHUB_REPOSITORY="$repo"
  notes "links, $repo" v1.2.1 "[policy](https://github.com/$repo/blob/v1.2.1/SECURITY.md)" \
    "[web](https://example.com/a)" "[below](#x)" "(https://github.com/$repo/blob/v1.2.1/CHANGELOG.md)"
  notes "edgelet-kube links, $repo" edgelet-kube-v1.37.2+edgelet2 \
    "[guide](https://github.com/$repo/blob/edgelet-kube-v1.37.2%2Bedgelet2/kube/README.md)"
done
unset GITHUB_REPOSITORY

# After a release, [Unreleased] is empty until the first new entry.
printf '# Changelog\n\n## [Unreleased]\n\n## [v2.0.0]\n\n- agent-2.0.0\n' >"$WORK/CHANGELOG.md"
refused "pre-release with nothing unreleased" v2.1.0-rc.1 "section [Unreleased] in CHANGELOG.md is empty"
notes "release above it" v2.0.0 agent-2.0.0

{ printf '## [v3.0.0]\n\n'; for _ in $(seq 1300); do printf -- '- %0100d\n' 0; done; } >"$WORK/CHANGELOG.md"
refused "too long" v3.0.0 "fit on a release page"

rm "$WORK/kube/CHANGELOG.md"
refused "no changelog" edgelet-kube-v1.37.2+edgelet1 "kube/CHANGELOG.md not found"

[ "$FAILED" -eq 0 ] || exit 1
echo "release-notes: all tests passed"
