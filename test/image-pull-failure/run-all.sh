#!/usr/bin/env bash
# test/image-pull-failure/run-all.sh
#
# A missing image leaves a new microservice queued, and does not replace a running controller.
# Runs with the Docker engine on the engine-lifecycle VM, after a clean install.
# The embedded suite runs the same checks: ./test/embedded/vm-test.sh --case=image-pull
#
# Usage:
#   ./test/image-pull-failure/run-all.sh [--skip-setup] [--skip-build] [--skip-start] [--vm-name=NAME] [--arch=ARCH]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
ENGINE_SUITE="${REPO_ROOT}/test/engine-lifecycle"
# shellcheck source=test/lima/lib/log.sh
source "${REPO_ROOT}/test/lima/lib/log.sh"
# shellcheck source=test/lima/lib/arch.sh
source "${REPO_ROOT}/test/lima/lib/arch.sh"
# shellcheck source=test/image-pull-failure/lib/checks.sh
source "${SCRIPT_DIR}/lib/checks.sh"

SKIP_SETUP=false
SKIP_BUILD=false
SKIP_START=false
VM_NAME="edgelet-engine-lifecycle"
TARGET_ARCH="$(lima_target_arch)"

for arg in "$@"; do
    case "${arg}" in
        --skip-setup) SKIP_SETUP=true ;;
        --skip-build) SKIP_BUILD=true ;;
        --skip-start) SKIP_START=true ;;
        --vm-name=*) VM_NAME="${arg#*=}" ;;
        --arch=*) TARGET_ARCH="${arg#*=}" ;;
        -h|--help)
            sed -n '/^# Usage:/,/^$/p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *) die "Unknown option: ${arg}" ;;
    esac
done

[[ "${SKIP_SETUP}" == true ]] || "${ENGINE_SUITE}/setup.sh"
[[ "${SKIP_BUILD}" == true ]] || "${ENGINE_SUITE}/build.sh" --arch="${TARGET_ARCH}"
[[ "${SKIP_START}" == true ]] || "${ENGINE_SUITE}/vm-start.sh" --vm-name="${VM_NAME}"
"${ENGINE_SUITE}/vm-install.sh" --vm-name="${VM_NAME}" --start-engine=docker --arch="${TARGET_ARCH}"

log_step "Image pull failure checks on ${VM_NAME}"
image_pull_failure_checks "${VM_NAME}"
log_success "Image pull failure checks passed"
