#!/usr/bin/env bash
# embedded-restart — a restart, or a stop and a later start, of edgelet leaves microservices
# running: same container IDs, same processes.
#
# Usage:
#   ./test/workload-continuity/embedded-restart.sh [--vm-name=iofog-test]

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

log_step "embedded-restart: restart, stop and start keep microservices running"

wc_embedded_ready "${VM_NAME}" || die "embedded engine is not active with a running microservice — use run-all.sh"

BEFORE="$(lima_workload_processes "${VM_NAME}")"
[[ -n "${BEFORE}" ]] || die "No running container — deploy a microservice first"
log_info "Containers before (id pid start-time):"
echo "${BEFORE}"

R "systemctl restart edgelet"
lima_wait_embedded "${VM_NAME}" 180 || die "edgelet not ready after restart"
assert_ok "restart keeps the same containers and processes" \
    lima_wait_same_processes "${VM_NAME}" "${BEFORE}" 60

R "systemctl stop edgelet"
assert_ok "containerd ends with the service" \
    R "! pgrep -f -- '[-]-edgelet-containerd-child' >/dev/null"
assert_ok "container processes run while edgelet is stopped" \
    R "while read -r _id pid _start; do kill -0 \"\${pid}\" || exit 1; done <<'PIDS'
${BEFORE}
PIDS"

R "systemctl start edgelet"
lima_wait_embedded "${VM_NAME}" 180 || die "edgelet not ready after start"
assert_ok "stop and start keep the same containers and processes" \
    lima_wait_same_processes "${VM_NAME}" "${BEFORE}" 60

print_summary
