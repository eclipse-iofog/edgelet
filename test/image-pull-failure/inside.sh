#!/usr/bin/env bash
# test/image-pull-failure/inside.sh — runs on the node as root, with any container engine.
#
# A missing image leaves a new microservice queued, and does not replace a
# controller container that is already running.
#
# Usage: inside.sh [DIR]    DIR has the manifests from fixtures/
set -euo pipefail

FIXTURES="${1:-/tmp/image-pull-failure}"
QUEUED_ID="edgelet.pull-miss-queued"
CP_ID="default.pull-miss-cp"

fail() {
    echo "[FAIL] $*" >&2
    exit 1
}
ok() { echo "[ OK ] $*"; }

cleanup() {
    edgelet controlplane delete >/dev/null 2>&1 || true
    edgelet ms rm "${QUEUED_ID}" >/dev/null 2>&1 || true
}

# field ID NAME — one top-level text field of `edgelet ms inspect`.
field() {
    edgelet ms inspect "$1" 2>/dev/null | sed -n "s/^  \"$2\": \"\([^\"]*\)\".*/\1/p" | head -n1
}

# same_id A B — container IDs, where one can be the short form of the other.
same_id() {
    [[ -n "$1" && -n "$2" && ( "$1" == "$2"* || "$2" == "$1"* ) ]]
}

# container_runs ID — the container has a process, seen in its cgroup.
container_runs() {
    local _file
    while read -r _file; do
        [[ -z "$(cat "${_file}" 2>/dev/null)" ]] || return 0
    done < <(find /sys/fs/cgroup -path "*$1*" -name cgroup.procs 2>/dev/null)
    return 1
}

# pull_miss ID STATE — the microservice is in STATE and reports the failed download.
pull_miss() {
    [[ "$(field "$1" state)" == "$2" && "$(field "$1" imagePullStatus)" == failed ]] \
        && edgelet ms inspect "$1" | grep -q 'unable to pull'
}

wait_pull_miss() {
    local _i
    for _i in $(seq 1 60); do
        pull_miss "$1" "$2" && return 0
        sleep 3
    done
    edgelet ms inspect "$1" >&2 || true
    return 1
}

# controller_unchanged — the first controller container still runs, and it is the one in the status.
controller_unchanged() {
    same_id "$(field "${CP_ID}" containerId)" "${BEFORE}" \
        || fail "the controller container changed: before=${BEFORE} after=$(field "${CP_ID}" containerId)"
    container_runs "${BEFORE}" || fail "the controller container has stopped"
}

trap cleanup EXIT
cleanup
BUSY="$(ss -H -ltn 'sport = :80 or sport = :51121')"
[[ -z "${BUSY}" ]] || fail "host port 80 or 51121 is in use: ${BUSY}"

edgelet --timeout 4m deploy -f "${FIXTURES}/queued-missing.yaml" || true
wait_pull_miss "${QUEUED_ID}" queued || fail "the queued microservice did not report the failed download"
CONTAINER="$(field "${QUEUED_ID}" containerId)"
[[ -z "${CONTAINER}" || "${CONTAINER}" == - ]] || fail "the queued microservice has a container: ${CONTAINER}"
if edgelet ms inspect "${QUEUED_ID}" | grep -Eq '"restartCount": [1-9]'; then
    fail "the failed download counted as a restart"
fi
ok "a new microservice with a missing image stays queued, without a container"

edgelet --timeout 8m deploy -f "${FIXTURES}/controlplane-cp.yaml"
for _ in $(seq 1 30); do
    [[ "$(field "${CP_ID}" state)" != running ]] || break
    sleep 2
done
BEFORE="$(field "${CP_ID}" containerId)"
[[ "$(field "${CP_ID}" state)" == running ]] || fail "the controller is not running"
container_runs "${BEFORE}" || fail "the controller container has no process"
ok "the controller runs in ${BEFORE}"

edgelet --timeout 4m deploy -f "${FIXTURES}/controlplane-missing.yaml" || true
wait_pull_miss "${CP_ID}" running || fail "the running controller did not report the failed download"
controller_unchanged
ok "a missing controller image leaves that container running"

sleep 25
pull_miss "${CP_ID}" running || fail "after the next try: state=$(field "${CP_ID}" state), imagePullStatus=$(field "${CP_ID}" imagePullStatus)"
controller_unchanged
ok "the next try leaves it running too"
