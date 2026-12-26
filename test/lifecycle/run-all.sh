#!/usr/bin/env bash
# Lifecycle suite for the embedded engine: upgrade, rollback, crash, drain, reboot, uninstall.
# Runs on Ubuntu (systemd) and Alpine (OpenRC). It reinstalls Edgelet and reboots the VM.
#
# Usage:
#   ./test/lifecycle/run-all.sh [--node=ubuntu|alpine] [--case=NAME[,NAME]] [options]
#
# Options:
#   --node=NAME            ubuntu (default) or alpine
#   --case=NAMES           upgrade, crash, drain, reboot, uninstall, remove, settings (default: all)
#   --from=VERSIONS        Releases for the upgrade case (default: v1.1.5,v1.2.0-rc.3)
#   --vm-name=NAME         Lima VM (default: iofog-test or edgelet-openrc)
#   --image-archive=FILE   docker.io/library/alpine:3.19 as an archive, for a node without a registry
#   --skip-build           Use the binary in build/
#   --skip-start           The VM is already running
#
# See test/lifecycle/README.md

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/lifecycle/lib/node.sh
source "${SCRIPT_DIR}/lib/node.sh"

ALL_CASES="upgrade crash drain reboot uninstall remove settings"
NODE=ubuntu
CASES="${ALL_CASES}"
FROM_VERSIONS="v1.1.5,v1.2.0-rc.3"
VM_NAME=""
IMAGE_ARCHIVE=""
SKIP_BUILD=false
SKIP_START=false
TARGET_ARCH="$(lima_target_arch)"

for arg in "$@"; do
    case "${arg}" in
        --node=*)          NODE="${arg#*=}" ;;
        --case=*)          CASES="${arg#*=}"; CASES="${CASES//,/ }" ;;
        --from=*)          FROM_VERSIONS="${arg#*=}" ;;
        --vm-name=*)       VM_NAME="${arg#*=}" ;;
        --image-archive=*) IMAGE_ARCHIVE="${arg#*=}" ;;
        --skip-build)      SKIP_BUILD=true ;;
        --skip-start)      SKIP_START=true ;;
        -h|--help)
            sed -n '/^# Usage:/,/^$/p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *) die "Unknown option: ${arg}" ;;
    esac
done

for _case in ${CASES}; do
    [[ -f "${SCRIPT_DIR}/cases/${_case}.sh" ]] || die "Unknown case: ${_case}. Cases: ${ALL_CASES}"
done
case "${NODE}" in
    ubuntu) VM_NAME="${VM_NAME:-iofog-test}"; START="${REPO_ROOT}/test/embedded/vm-start.sh" ;;
    alpine) VM_NAME="${VM_NAME:-edgelet-openrc}"; START="${REPO_ROOT}/test/init/vm-start-alpine.sh" ;;
    *) die "Unknown node: ${NODE}. Use ubuntu or alpine" ;;
esac
command -v limactl >/dev/null || die "limactl required"

if [[ "${SKIP_BUILD}" == false ]]; then
    "${REPO_ROOT}/test/embedded/build.sh" --arch="${TARGET_ARCH}"
fi
if [[ "${SKIP_START}" == false ]]; then
    "${START}" --vm-name="${VM_NAME}"
fi

node_stage
for _case in ${CASES}; do
    # shellcheck disable=SC1090 # one file per case
    source "${SCRIPT_DIR}/cases/${_case}.sh"
done
print_summary
