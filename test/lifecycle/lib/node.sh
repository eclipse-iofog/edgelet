#!/usr/bin/env bash
# test/lifecycle/lib/node.sh — runs lifecycle cases on a Lima node. Source only.
#
# Set by run-all.sh: VM_NAME, TARGET_ARCH, IMAGE_ARCHIVE (optional).

# shellcheck shell=bash

LC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${LC_ROOT}/test/lima/lib/log.sh"
# shellcheck source=test/lima/lib/arch.sh
source "${LC_ROOT}/test/lima/lib/arch.sh"
# shellcheck source=test/lima/lib/remote.sh
source "${LC_ROOT}/test/lima/lib/remote.sh"
# shellcheck source=test/lima/lib/embedded-gate.sh
source "${LC_ROOT}/test/lima/lib/embedded-gate.sh"
# shellcheck source=test/lima/lib/install-embedded.sh
source "${LC_ROOT}/test/lima/lib/install-embedded.sh"

LC_GUEST="${LC_ROOT}/test/lifecycle/lib/guest.sh"
LC_STAGE=/var/tmp/edgelet-lifecycle

# Longest time for a node to become ready, in seconds.
READY_SEC="${READY_SEC:-240}"

# node_run 'script' — run a script with the helpers from guest.sh, as root with sh.
node_run() {
    {
        cat "${LC_GUEST}"
        echo "workload_processes() {${WORKLOAD_PROCESSES_SNIPPET}"
        echo "}"
        echo "$*"
    } | limactl --tty=false shell "${VM_NAME}" -- sudo sh
}

# node_put FILE PATH — copy a file to the staging directory of the node.
node_put() {
    limactl --tty=false shell "${VM_NAME}" -- sudo sh -c "cat > ${LC_STAGE}/$2" < "$1"
}

# check 'description' 'script' — one assertion on the node, with its output when it fails.
check() {
    assert_ok_verbose "$1" node_run "set -e
$2"
}

# node_stage — the build under test and its scripts.
node_stage() {
    local _bin
    _bin="$(lima_edgelet_bin "${LC_ROOT}" "${TARGET_ARCH}")"
    [[ -f "${_bin}" ]] || die "Missing ${_bin}; build it or drop --skip-build"
    log_step "Copying the build and its scripts to ${VM_NAME}"
    node_run "mkdir -p ${LC_STAGE}/new ${LC_STAGE}/state"
    node_put "${_bin}" new/edgelet
    node_put "${LC_ROOT}/install.sh" new/install.sh
    node_put "${LC_ROOT}/uninstall.sh" new/uninstall.sh
    if [[ -n "${IMAGE_ARCHIVE:-}" ]]; then
        node_put "${IMAGE_ARCHIVE}" image.tar
    fi
    node_run "chmod 755 ${LC_STAGE}/new/edgelet"
}

# node_stage_release VERSION — a released binary with the install.sh of that release.
# Downloads once to build/releases/VERSION.
node_stage_release() {
    local _version="$1" _dir="${LC_ROOT}/build/releases/$1" _file _name
    local _url="https://github.com/${EDGELET_GITHUB_REPO:-eclipse-iofog/edgelet}/releases/download/${_version}"
    mkdir -p "${_dir}"
    for _file in "edgelet-linux-${TARGET_ARCH}" install.sh; do
        [[ -s "${_dir}/${_file}" ]] && continue
        log_info "Downloading ${_file} ${_version}"
        curl -fsSL -o "${_dir}/${_file}.part" "${_url}/${_file}" || die "Could not download ${_url}/${_file}"
        mv "${_dir}/${_file}.part" "${_dir}/${_file}"
    done
    node_run "mkdir -p ${LC_STAGE}/${_version}"
    for _file in "edgelet-linux-${TARGET_ARCH}" install.sh; do
        _name="${_file/edgelet-linux-${TARGET_ARCH}/edgelet}"
        node_put "${_dir}/${_file}" "${_version}/${_name}"
    done
    node_run "chmod 755 ${LC_STAGE}/${_version}/edgelet"
}

# node_install FROM [ARGS] — run install.sh. FROM is "new" or a release that was staged.
node_install() {
    local _from="$1"
    shift
    node_run "sh ${LC_STAGE}/${_from}/install.sh --airgap --bin-path=${LC_STAGE}/${_from}/edgelet --container-engine=edgelet $*"
}

# node_reset FROM — a clean node with FROM installed and both workloads running.
node_reset() {
    local _from="$1" _out
    log_info "Clean install of ${_from} with two microservices"
    _out="$(node_run "sh ${LC_STAGE}/new/uninstall.sh --remove-data" 2>&1)" \
        || die "could not clean ${VM_NAME}: ${_out}"
    # Leftovers of an earlier case would hide a leak in this one.
    _out="$(node_run "remove_namespaces")"
    [[ -z "${_out}" ]] || log_warn "removed network namespaces that were left on ${VM_NAME}: ${_out}"
    _out="$(node_install "${_from}" "--version=${_from}" 2>&1)" \
        || die "install of ${_from} failed: ${_out}"
    _out="$(node_run "
        set -e
        rm -f \${STATE}/*
        wait_for ${READY_SEC} engine_ready
        [ ! -f \${STAGE}/image.tar ] || edgelet image load -f \${STAGE}/image.tar
        deploy life-a
        deploy life-b
        wait_for ${READY_SEC} all_running
        wait_for 30 counts_are '1/0 1/0'
    " 2>&1)" || die "the microservices do not run after the install of ${_from}: ${_out}"
}

# node_wait_running — engine ready and both workloads running.
node_wait_running() {
    node_run "wait_for ${READY_SEC} all_running"
}

node_processes() { node_run "workload_processes"; }

# node_wait_same_processes BEFORE TIMEOUT — poll until node_processes prints BEFORE.
node_wait_same_processes() {
    local _end=$(( SECONDS + $2 ))
    while (( SECONDS < _end )); do
        [[ "$(node_processes)" == "$1" ]] && return 0
        sleep 2
    done
    return 1
}

# check_same_processes 'description' BEFORE
check_same_processes() {
    assert_ok "$1" node_wait_same_processes "$2" 60
}

# check_counts 'description' 'STARTS/STOPS STARTS/STOPS'
check_counts() {
    check "$1" "wait_for 60 counts_are '$2' || { echo \"starts/stops: \$(counts), expected $2\"; exit 1; }"
}

# check_single_containers — one container and one pause process per microservice.
check_single_containers() {
    check "each microservice runs once" \
        "wait_for 60 containers_are 4 || { workload_processes; exit 1; }"
}
