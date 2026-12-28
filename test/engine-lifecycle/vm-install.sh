#!/usr/bin/env bash
# test/engine-lifecycle/vm-install.sh — clean install with install.sh, with the engine to start with.
# Removes the Edgelet that is on the VM, with its data.
#
# Usage:
#   ./test/engine-lifecycle/vm-install.sh [--vm-name=NAME] [--start-engine=edgelet|docker] [--arch=ARCH]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${REPO_ROOT}/test/lima/lib/log.sh"
# shellcheck source=test/lima/lib/arch.sh
source "${REPO_ROOT}/test/lima/lib/arch.sh"
# shellcheck source=test/lima/lib/remote.sh
source "${REPO_ROOT}/test/lima/lib/remote.sh"
# shellcheck source=test/lima/lib/embedded-gate.sh
source "${REPO_ROOT}/test/lima/lib/embedded-gate.sh"
# shellcheck source=test/lima/lib/install-embedded.sh
source "${REPO_ROOT}/test/lima/lib/install-embedded.sh"

VM_NAME="edgelet-engine-lifecycle"
START_ENGINE="edgelet"
TARGET_ARCH="$(lima_target_arch)"
for arg in "$@"; do
    case "${arg}" in
        --vm-name=*) VM_NAME="${arg#*=}" ;;
        --start-engine=*) START_ENGINE="${arg#*=}" ;;
        --arch=*) TARGET_ARCH="${arg#*=}" ;;
        *) die "Unknown option: ${arg}" ;;
    esac
done

lima_install "${REPO_ROOT}" "${VM_NAME}" "${TARGET_ARCH}" "${START_ENGINE}" dev-engine-lifecycle --clean
log_success "Installed edgelet with the ${START_ENGINE} engine"
