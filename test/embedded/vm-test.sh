#!/usr/bin/env bash
# test/embedded/vm-test.sh
#
# Runs the test cases for the embedded engine against a Lima VM with Edgelet installed.
# Each case is one file in cases/ and can run on its own.
#
# Usage:
#   ./test/embedded/vm-test.sh [--vm-name=iofog-test] [--case=NAME[,NAME]]
#
# Cases, in order:
#   engine        One service, engine health, host settings, CLI basics
#   network       Local deployment, bridge network, DNS
#   restart       Ten restarts and a containerd crash; containers keep running
#   webassembly   RuntimeClass, the Spin and Edgelet shims
#   registries    Built-in and user registries
#   models        Model downloads, catalog bind, container fields
#   volumes       Persistent volumes: keep and reclaim
#   knowledge     Knowledge downloads and catalog bind
#   image-pull    A missing image: queued workload, running controller stays

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${REPO_ROOT}/test/lima/lib/log.sh"
# shellcheck source=test/lima/lib/remote.sh
source "${REPO_ROOT}/test/lima/lib/remote.sh"
# shellcheck source=test/lima/lib/embedded-gate.sh
source "${REPO_ROOT}/test/lima/lib/embedded-gate.sh"
# shellcheck source=test/embedded/lib/dns-workloads.sh
source "${SCRIPT_DIR}/lib/dns-workloads.sh"
# shellcheck source=test/image-pull-failure/lib/checks.sh
source "${REPO_ROOT}/test/image-pull-failure/lib/checks.sh"

ALL_CASES="engine network restart webassembly registries models volumes knowledge image-pull"
CASES="${ALL_CASES}"
VM_NAME="iofog-test"
for arg in "$@"; do
    case "${arg}" in
        --vm-name=*) VM_NAME="${arg#*=}" ;;
        --case=*)    CASES="${arg#*=}"; CASES="${CASES//,/ }" ;;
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

# R 'script' — run a script in the VM as root.
# The script goes through stdin, because Lima's 9p mount can serve old file content.
R() { lima_remote "${VM_NAME}" "$*"; }

# CPU name in shim release files: aarch64 or x86_64.
# shellcheck disable=SC2034 # used by cases/webassembly.sh
VM_CPU="$(R 'uname -m')"

log_step "Embedded engine tests on ${VM_NAME}: ${CASES}"
for _case in ${CASES}; do
    # shellcheck disable=SC1090 # one file per case
    source "${SCRIPT_DIR}/cases/${_case}.sh"
done
print_summary
