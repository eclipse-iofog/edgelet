#!/usr/bin/env bash
# test/lima/lib/install-embedded.sh — install.sh in a Lima VM.
# Source only; requires log.sh, remote.sh and embedded-gate.sh from the same directory.

# lima_edgelet_bin REPO_ROOT ARCH
lima_edgelet_bin() {
    echo "${1}/build/edgelet-linux-${2}"
}

# lima_install REPO_ROOT VM ARCH ENGINE VERSION [--clean]
# Copies install.sh, uninstall.sh and the binary to the VM and installs with that engine.
# --clean removes an installed Edgelet first, with its data and its containers in Docker.
lima_install() {
    local _root="$1" _vm="$2" _arch="$3" _engine="$4" _version="$5" _clean="${6:-}"
    local _bin _stage=/tmp/edgelet-lima-install

    _bin="$(lima_edgelet_bin "${_root}" "${_arch}")"
    [[ -f "${_bin}" ]] || die "Missing ${_bin}; run test/embedded/build.sh first"

    # shellcheck source=test/init/lib/stage-install-bundle.sh
    source "${_root}/test/init/lib/stage-install-bundle.sh"
    validate_install_bundle_sources "${_root}"

    log_step "Installing edgelet with the ${_engine} engine on ${_vm}"
    stage_install_bundle_ssh "$(lima_ssh_config "${_vm}")" "$(lima_ssh_host "${_vm}")" "${_stage}" "${_root}" "${_bin}"

    lima_remote "${_vm}" "
        set -e
        chmod +x ${_stage}/install.sh ${_stage}/edgelet
        if [ '${_clean}' = --clean ]; then
            sh ${_stage}/uninstall.sh --remove-data
            # The uninstall leaves microservices in Docker.
            if command -v docker >/dev/null; then
                docker ps -aq --filter label=edgelet.iofog.org/microservice-uid | xargs -r docker rm -f
            fi
        fi
        ${_stage}/install.sh --bin-path=${_stage}/edgelet --version=${_version} --arch=${_arch} --container-engine=${_engine}
    "

    lima_wait_edgelet_api "${_vm}" 240 || die "edgelet is not ready after install.sh"
    lima_remote "${_vm}" "edgelet system status | grep -q 'runtime.engine: ${_engine}'" \
        || die "edgelet does not use the ${_engine} engine after install.sh"
}

# lima_install_embedded REPO_ROOT VM ARCH [VERSION]
# lima_install with the embedded engine, and a check that there is one service.
lima_install_embedded() {
    lima_install "$1" "$2" "$3" edgelet "${4:-dev-lima}"
    lima_wait_embedded "$2" 240 \
        || die "the embedded engine is not ready after install.sh, or edgelet-containerd.service is still there"
    log_ok "Embedded install complete on $2"
}
