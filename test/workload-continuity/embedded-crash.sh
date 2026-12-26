#!/usr/bin/env bash
# embedded-crash — a crash of embedded containerd or of the daemon leaves microservices
# running: same container IDs, same processes.
#
# Usage:
#   ./test/workload-continuity/embedded-crash.sh [--vm-name=iofog-test]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/embedded/lib/log.sh
source "${REPO_ROOT}/test/embedded/lib/log.sh"
# shellcheck source=test/workload-continuity/lib/ensure-vm.sh
source "${SCRIPT_DIR}/lib/ensure-vm.sh"

VM_NAME="iofog-test"
for arg in "$@"; do
    case "${arg}" in --vm-name=*) VM_NAME="${arg#*=}" ;; esac
done

command -v limactl >/dev/null || die "limactl required"

R() { wc_remote "${VM_NAME}" "$*"; }

main_pid() { R "systemctl show edgelet -p MainPID --value"; }

# wait_new_child OLD_PID [TIMEOUT] — a new containerd process with a socket.
wait_new_child() {
    local _old="$1" _end=$(( SECONDS + ${2:-60} )) _pid=""
    while (( SECONDS < _end )); do
        _pid="$(lima_containerd_child_pid "${VM_NAME}")"
        if [[ -n "${_pid}" && "${_pid}" != "${_old}" ]] && R "test -S /run/edgelet/containerd.sock"; then
            return 0
        fi
        sleep 1
    done
    return 1
}

log_step "embedded-crash: a crash keeps microservices running"

wc_embedded_ready "${VM_NAME}" || die "embedded engine is not active with a running microservice — use run-all.sh"

BEFORE="$(lima_workload_processes "${VM_NAME}")"
[[ -n "${BEFORE}" ]] || die "No running container — deploy a microservice first"
log_info "Containers before (id pid start-time):"
echo "${BEFORE}"

DAEMON="$(main_pid)"
CHILD="$(lima_containerd_child_pid "${VM_NAME}")"
[[ -n "${CHILD}" ]] || die "embedded containerd process not found"

R "kill -KILL ${CHILD}"
assert_ok "edgelet starts containerd again after it was killed" wait_new_child "${CHILD}"
assert_ok "the daemon did not restart" test "$(main_pid)" = "${DAEMON}"
lima_wait_embedded "${VM_NAME}" 180 || die "engine not ready after the containerd crash"
assert_ok "containerd crash keeps the same containers and processes" \
    lima_wait_same_processes "${VM_NAME}" "${BEFORE}" 60

R "kill -KILL ${DAEMON}"
sleep 3
lima_wait_embedded "${VM_NAME}" 180 || die "edgelet not ready after the daemon crash"
assert_ok "systemd started a new daemon" test "$(main_pid)" != "${DAEMON}"
assert_ok "exactly one containerd process runs" \
    R "test \"\$(pgrep -fc -- '[-]-edgelet-containerd-child')\" -eq 1"
assert_ok "daemon crash keeps the same containers and processes" \
    lima_wait_same_processes "${VM_NAME}" "${BEFORE}" 60

print_summary
