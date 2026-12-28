#!/usr/bin/env bash
# test/install/install-linux.sh — the ways to install Edgelet with install.sh, on a Linux host.
# It changes the host: Edgelet is installed, and an Edgelet that is there is replaced.
#
# Usage:
#   sudo ./test/install/install-linux.sh [--arch=ARCH] [--case=NAME[,NAME]]
#
# Cases, in order:
#   release-files    A directory with only install.sh and the binary, as in a release
#   curl-pipe        curl | sh, without files beside the script
#   airgap           --airgap with the right checksum
#   wrong-checksum   A wrong checksum is refused, and the installed version stays
#   rollback         Upgrade to another version label, then --rollback
#
# Needs build/edgelet-linux-<arch>. On macOS, run it in a Lima VM that mounts the repository:
#   limactl shell VM -- sudo sh -c 'cd /path/to/edgelet && ./test/install/install-linux.sh'

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${REPO_ROOT}/test/lima/lib/log.sh"

RECEIPT=/var/backups/edgelet/install-receipt
PREVIOUS=/var/backups/edgelet/previous-release
CACHE_DIR=/var/backups/edgelet/cache
ALL_CASES="release-files curl-pipe airgap wrong-checksum rollback"
CASES="${ALL_CASES}"
ARCH=""

for arg in "$@"; do
    case "${arg}" in
        --arch=*) ARCH="${arg#*=}" ;;
        --case=*) CASES="${arg#*=}"; CASES="${CASES//,/ }" ;;
        -h|--help)
            sed -n '/^# Usage:/,/^$/p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *) die "Unknown option: ${arg}" ;;
    esac
done

if [[ -z "${ARCH}" ]]; then
    case "$(uname -m)" in
        x86_64|amd64) ARCH=amd64 ;;
        aarch64|arm64) ARCH=arm64 ;;
        armv7l|armv6l|arm) ARCH=arm ;;
        riscv64) ARCH=riscv64 ;;
        *) die "Unsupported CPU $(uname -m); pass --arch=" ;;
    esac
fi
[[ "$(uname -s)" == Linux ]] || die "Linux only"
[[ "$(id -u)" -eq 0 ]] || die "Run as root"
[[ -f "${REPO_ROOT}/build/edgelet-linux-${ARCH}" ]] \
    || die "Missing build/edgelet-linux-${ARCH}; run: make build-linux-${ARCH}"

# Only the two files of a release, away from the repository.
STAGE="$(mktemp -d /tmp/edgelet-install-test.XXXXXX)"
trap 'rm -rf "${STAGE}"' EXIT
cp "${REPO_ROOT}/install.sh" "${STAGE}/install.sh"
cp "${REPO_ROOT}/build/edgelet-linux-${ARCH}" "${STAGE}/edgelet-linux-${ARCH}"
chmod 755 "${STAGE}/install.sh" "${STAGE}/edgelet-linux-${ARCH}"
BIN="${STAGE}/edgelet-linux-${ARCH}"
BIN_SUM="$(sha256sum "${BIN}" | awk '{print $1}')"

# receipt KEY — a value of the install receipt.
receipt() { sed -n "s/^$1=//p" "${RECEIPT}"; }

installed_sum() { sha256sum /usr/local/bin/edgelet | awk '{print $1}'; }

# check_installed VERSION METHOD
check_installed() {
    assert_ok "the receipt says version $1" test "$(receipt installed_version)" = "$1"
    assert_ok "the receipt says $2" test "$(receipt install_method)" = "$2"
    assert_ok "the binary is installed" test "$(installed_sum)" = "${BIN_SUM}"
    assert_ok "edgelet is in the PATH and answers" edgelet version
    if [[ -d /run/systemd/system ]]; then
        assert_ok "the service is active" systemctl is-active --quiet edgelet
    fi
    assert_ok "install.sh is kept for upgrades" test -f /usr/share/edgelet/install.sh
    assert_ok "uninstall.sh is kept" test -f /usr/share/edgelet/uninstall.sh
}

case_release_files() {
    assert_ok_verbose "install.sh with only the binary beside it" \
        "${STAGE}/install.sh" --bin-path="${BIN}" --version=dev-it-files --arch="${ARCH}"
    check_installed dev-it-files install
}

case_curl_pipe() {
    assert_ok_verbose "curl | sh" sh -c \
        "curl -fsSL 'file://${STAGE}/install.sh' | sh -s -- --bin-path='${BIN}' --version=dev-it-pipe --arch=${ARCH}"
    check_installed dev-it-pipe install
}

case_airgap() {
    assert_ok_verbose "install.sh --airgap with the right checksum" \
        "${STAGE}/install.sh" --airgap --bin-path="${BIN}" --expected-sha256="${BIN_SUM}" --version=dev-it-airgap --arch="${ARCH}"
    check_installed dev-it-airgap install-airgap
}

# refused OPTION... — install.sh fails with a checksum error for a changed binary.
refused() {
    local _out
    if _out="$("${STAGE}/install.sh" --airgap --bin-path="${STAGE}/changed/edgelet-linux-${ARCH}" --version=dev-it-wrong --arch="${ARCH}" "$@" 2>&1)"; then
        echo "${_out}"
        return 1
    fi
    echo "${_out}"
    [[ "${_out}" == *"SHA256 mismatch"* ]]
}

case_wrong_checksum() {
    local _before
    if [[ ! -f "${RECEIPT}" ]]; then
        "${STAGE}/install.sh" --bin-path="${BIN}" --version=dev-it-files --arch="${ARCH}"
    fi
    _before="$(cat "${RECEIPT}")"
    mkdir -p "${STAGE}/changed"
    cp "${BIN}" "${STAGE}/changed/"
    echo changed >> "${STAGE}/changed/edgelet-linux-${ARCH}"
    printf '%s  %s\n' "${BIN_SUM}" "edgelet-linux-${ARCH}" > "${STAGE}/SHA256SUMS"

    assert_ok_verbose "a wrong --expected-sha256 is refused" refused --expected-sha256="${BIN_SUM}"
    assert_ok_verbose "a wrong sum in --checksum-path is refused" refused --checksum-path="${STAGE}/SHA256SUMS"
    assert_ok "the receipt did not change" test "$(cat "${RECEIPT}")" = "${_before}"
    assert_ok "the installed binary did not change" test "$(installed_sum)" = "${BIN_SUM}"
    if [[ -d /run/systemd/system ]]; then
        assert_ok "the service is still active" systemctl is-active --quiet edgelet
    fi
}

case_rollback() {
    assert_ok_verbose "install version a" \
        "${STAGE}/install.sh" --bin-path="${BIN}" --version=dev-it-a --arch="${ARCH}"
    assert_ok_verbose "upgrade to version b" \
        "${STAGE}/install.sh" --upgrade --bin-path="${BIN}" --version=dev-it-b --arch="${ARCH}"
    assert_ok "the receipt says version b" test "$(receipt installed_version)" = dev-it-b
    assert_ok "version a is recorded as the previous one" grep -q '^previous_version=dev-it-a$' "${PREVIOUS}"
    assert_ok "the binary of version a is cached" test -f "${CACHE_DIR}/edgelet-dev-it-a-linux-${ARCH}"
    assert_ok_verbose "rollback" "${STAGE}/install.sh" --rollback
    assert_ok "the receipt says version a" test "$(receipt installed_version)" = dev-it-a
}

for _case in ${CASES}; do
    [[ " ${ALL_CASES} " == *" ${_case} "* ]] || die "Unknown case: ${_case}. Cases: ${ALL_CASES}"
done
for _case in ${CASES}; do
    log_step "Install: ${_case}"
    "case_${_case//-/_}"
done
print_summary
