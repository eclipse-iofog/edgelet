#!/usr/bin/env bash
# test/lima/lib/install-embedded.sh — install.sh with the embedded engine in a Lima VM.
# Source only; requires log.sh, remote.sh and embedded-gate.sh from the same directory.

# lima_edgelet_bin REPO_ROOT ARCH
lima_edgelet_bin() {
    echo "${1}/build/edgelet-linux-${2}"
}

# lima_install_embedded REPO_ROOT VM ARCH [VERSION]
# Stages the install bundle and runs install.sh --container-engine=edgelet.
lima_install_embedded() {
    local _root="$1" _vm="$2" _arch="$3" _version="${4:-dev-lima}"
    local _bin _stage _ssh_config _ssh_host

    _bin="$(lima_edgelet_bin "${_root}" "${_arch}")"
    [[ -f "${_bin}" ]] || die "Missing ${_bin}; run test/embedded/build.sh first"

    # shellcheck source=test/init/lib/stage-install-bundle.sh
    source "${_root}/test/init/lib/stage-install-bundle.sh"
    validate_install_bundle_sources "${_root}"

    _stage="/tmp/edgelet-lima-install"
    _ssh_config="$(lima_ssh_config "${_vm}")"
    _ssh_host="$(lima_ssh_host "${_vm}")"

    log_step "Installing edgelet via install.sh on ${_vm}"
    stage_install_bundle_ssh "${_ssh_config}" "${_ssh_host}" "${_stage}" "${_root}" "${_bin}"

    lima_remote "${_vm}" "
        set -e
        chmod +x ${_stage}/install.sh ${_stage}/edgelet
        ${_stage}/install.sh --bin-path=${_stage}/edgelet --version=${_version} --arch=${_arch} --container-engine=edgelet
    "

    lima_wait_embedded "${_vm}" 240 \
        || die "edgelet with the embedded engine is not ready after install.sh, or edgelet-containerd.service is still there"
    log_ok "Embedded install complete on ${_vm}"
}
