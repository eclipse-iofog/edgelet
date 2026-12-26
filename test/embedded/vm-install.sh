#!/usr/bin/env bash
# test/embedded/vm-install.sh
#
# Installs edgelet with the embedded engine through the production install.sh.
# Skips the install when the VM already runs the binary in build/.
#
# Usage:
#   ./test/embedded/vm-install.sh [--vm-name=iofog-test] [--arch=arm64]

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

VM_NAME="iofog-test"
TARGET_ARCH="$(lima_target_arch)"

for arg in "$@"; do
    case "${arg}" in
        --vm-name=*) VM_NAME="${arg#*=}" ;;
        --arch=*)    TARGET_ARCH="${arg#*=}" ;;
    esac
done

if lima_embedded_current "${REPO_ROOT}" "${VM_NAME}" "${TARGET_ARCH}"; then
    if lima_wait_edgelet_api "${VM_NAME}" 180; then
        log_info "This build is already installed on '${VM_NAME}' — skipping reinstall"
        exit 0
    fi
    log_info "edgelet is active but the runtime is not ready — reinstalling"
fi

lima_install_embedded "${REPO_ROOT}" "${VM_NAME}" "${TARGET_ARCH}" "dev-embedded"

log_success "Installation complete in VM '${VM_NAME}'"
echo ""
echo "  Logs:         limactl shell ${VM_NAME}  (then: sudo journalctl -fu edgelet)"
echo "  CLI status:   limactl shell ${VM_NAME}  (then: sudo edgelet system status)"
