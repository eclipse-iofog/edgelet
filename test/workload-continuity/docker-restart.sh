#!/usr/bin/env bash
# docker-restart — docker leave-running: restart edgelet control plane; MS keep same container ID.
#
# Usage:
#   ./test/workload-continuity/docker-restart.sh [--vm-name=edgelet-engine-lifecycle]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/embedded/lib/log.sh
source "${REPO_ROOT}/test/embedded/lib/log.sh"
# shellcheck source=test/workload-continuity/lib/ensure-vm.sh
source "${SCRIPT_DIR}/lib/ensure-vm.sh"

VM_NAME="edgelet-engine-lifecycle"
MS_NAME="workload-ms"
for arg in "$@"; do
    case "${arg}" in --vm-name=*) VM_NAME="${arg#*=}" ;; esac
done

command -v limactl >/dev/null || die "limactl required"

R() { wc_remote "${VM_NAME}" "$*"; }

log_step "docker-restart: three restarts of edgelet leave the microservice running"

assert_ok "edgelet active before restart" \
    R "systemctl is-active --quiet edgelet"

CONTAINER_ID="$(wc_docker_ms_container_id "${VM_NAME}" "${MS_NAME}")"
[[ -n "${CONTAINER_ID}" ]] || die "No running ${MS_NAME} found — deploy an MS before docker-restart"

log_info "MS container before restart: ${CONTAINER_ID}"

for cycle in 1 2 3; do
    R "systemctl restart edgelet"
    wc_wait_edgelet_api "${VM_NAME}" 120 || die "edgelet API not ready after restart ${cycle}"

    AFTER_ID="$(wc_wait_docker_ms_container_id "${VM_NAME}" "${MS_NAME}" "${CONTAINER_ID}" 120 || true)"
    assert_ok "same Docker container after restart ${cycle}" \
        test "${CONTAINER_ID}" = "${AFTER_ID}"
    [[ "${CONTAINER_ID}" == "${AFTER_ID}" ]] || log_info "container after the restart: ${AFTER_ID:-none}"
done

print_summary
