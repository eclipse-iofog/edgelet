#!/usr/bin/env bash
# Lifecycle suite for edgelet-kube: restart, crash, reboot, network policies, backup, upgrade,
# crictl, container security, uninstall.
# Runs on Ubuntu (systemd), Alpine (OpenRC) and AlmaLinux (systemd, SELinux). It reinstalls
# edgelet-kube, deletes its data and reboots the VM.
#
# Usage:
#   ./test/edgelet-kube/lifecycle/run-all.sh [--node=ubuntu|alpine|almalinux] [--case=NAME[,NAME]] [options]
#
# Options:
#   --node=NAME            ubuntu (default), alpine or almalinux
#   --case=NAMES           restart, crash, policy, reboot, backup, upgrade, crictl, security,
#                          uninstall (default: all)
#   --old-bin=FILE         Older binary for the upgrade case (default: a changed copy of the build)
#   --vm-name=NAME         Lima VM (default: edgelet-kube-NODE)
#   --image-archive=FILE   docker.io/library/alpine:3.19 and the pause image, for a node without a registry
#   --skip-build           Use the binary in kube/build/
#   --skip-start           The VM is already running
#
# See test/edgelet-kube/lifecycle/README.md

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SUITE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
# shellcheck source=test/edgelet-kube/lifecycle/lib/node.sh
source "${SCRIPT_DIR}/lib/node.sh"

ALL_CASES="restart crash policy reboot backup upgrade crictl security uninstall"
NODE=ubuntu
CASES="${ALL_CASES}"
OLD_BIN=""
VM_NAME=""
IMAGE_ARCHIVE=""
SKIP_BUILD=false
SKIP_START=false
TARGET_ARCH="$(lima_target_arch)"

for arg in "$@"; do
    case "${arg}" in
        --node=*)          NODE="${arg#*=}" ;;
        --case=*)          CASES="${arg#*=}"; CASES="${CASES//,/ }" ;;
        --old-bin=*)       OLD_BIN="${arg#*=}" ;;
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
    ubuntu|alpine|almalinux) VM_NAME="${VM_NAME:-edgelet-kube-${NODE}}" ;;
    *) die "Unknown node: ${NODE}. Use ubuntu, alpine or almalinux" ;;
esac
command -v limactl >/dev/null || die "limactl required"

if [[ "${SKIP_BUILD}" == false ]]; then
    "${SUITE_DIR}/build.sh" --arch="${TARGET_ARCH}"
fi
if [[ "${SKIP_START}" == false ]]; then
    "${SUITE_DIR}/vm-start.sh" --node="${NODE}" --vm-name="${VM_NAME}" --arch="${TARGET_ARCH}"
fi

node_stage
for _case in ${CASES}; do
    # shellcheck disable=SC1090 # one file per case
    source "${SCRIPT_DIR}/cases/${_case}.sh"
done
print_summary
