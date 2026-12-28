#!/usr/bin/env bash
# test/edgelet-kube/lifecycle/lib/node.sh — runs lifecycle cases on a Lima node. Source only.
#
# Set by run-all.sh: VM_NAME, TARGET_ARCH, OLD_BIN and IMAGE_ARCHIVE (both can be empty).

# shellcheck shell=bash

LC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${LC_ROOT}/test/lima/lib/log.sh"
# shellcheck source=test/lima/lib/arch.sh
source "${LC_ROOT}/test/lima/lib/arch.sh"

LC_GUEST="${LC_ROOT}/test/edgelet-kube/lifecycle/lib/guest.sh"
LC_STAGE=/var/tmp/edgelet-kube-lifecycle

# Longest time for a node and its pods to work, in seconds.
READY_SEC="${READY_SEC:-300}"

# Addons are off. The suite needs none, and vm-test.sh checks them.
NODE_CONFIG='disable: [coredns, servicelb, traefik, gateway-api-crd, local-storage, metrics-server, cert-manager, runtimes]'

# node_run 'script' — run a script with the helpers from guest.sh, as root with sh.
node_run() {
    {
        cat "${LC_GUEST}"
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

# node_stage — the build under test, another build for upgrades, and the scripts.
node_stage() {
    local _bin="${LC_ROOT}/kube/build/edgelet-kube" _name
    [[ -f "${_bin}" ]] || die "Missing ${_bin}; build it or drop --skip-build"
    log_step "Copying the build and its scripts to ${VM_NAME}"
    node_run "mkdir -p ${LC_STAGE}/state"
    node_put "${_bin}" new
    if [[ -n "${OLD_BIN}" ]]; then
        node_put "${OLD_BIN}" old
    else
        # The installer compares the files, so one more byte makes another version.
        node_run "cp ${LC_STAGE}/new ${LC_STAGE}/old && echo >> ${LC_STAGE}/old"
    fi
    for _name in install.sh uninstall.sh; do
        sh "${LC_ROOT}/kube/scripts/pack-installer.sh" --print "${_name}" \
            | limactl --tty=false shell "${VM_NAME}" -- sudo sh -c "cat > ${LC_STAGE}/${_name}"
    done
    if [[ -n "${IMAGE_ARCHIVE}" ]]; then
        node_put "${IMAGE_ARCHIVE}" images.tar
    fi
    node_run "chmod 755 ${LC_STAGE}/new ${LC_STAGE}/old
# A host with SELinux needs a container label on a directory that a pod mounts.
[ ! -e /sys/fs/selinux/enforce ] || chcon -t container_file_t ${LC_STAGE}/state"
}

# node_install BINARY [ARGS] — BINARY is "new" or "old". The images are already in the archive
# directory after the first install.
node_install() {
    local _binary="$1"
    shift
    node_run "images=
[ ! -f ${LC_STAGE}/images.tar ] || images=--images=${LC_STAGE}/images.tar
sh ${LC_STAGE}/install.sh --bin-path=${LC_STAGE}/${_binary} \${images} $*"
}

# node_reset BINARY ['more settings'] — a new cluster with both pods running.
node_reset() {
    local _binary="$1" _more="${2:-}" _out
    log_info "New cluster with two pods"
    _out="$(node_run "sh ${LC_STAGE}/uninstall.sh --remove-data" 2>&1)" \
        || die "could not clean ${VM_NAME}: ${_out}"
    node_run "rm -f \${STATE}/*
mkdir -p \${CONFIG_DIR}
cat > \${CONFIG_DIR}/config.yaml <<'YAML'
${NODE_CONFIG}
${_more}
YAML"
    _out="$(node_install "${_binary}" 2>&1)" || die "install failed: ${_out}"
    _out="$(node_run "
        set -e
        keep_iptables
        wait_for 60 k get serviceaccount default
        pod_manifest life-a | k apply -f -
        pod_manifest life-b | k apply -f -
        wait_for ${READY_SEC} node_works
        wait_for 30 counts_are '1/0 1/0'
    " 2>&1)" || die "the pods do not run after the install: ${_out}
$(node_run 'k describe pods; server_log 40' 2>&1)"
}

# check_works 'description'
check_works() {
    check "$1" "wait_for ${READY_SEC} node_works || { workload_processes; k get pods -o wide; server_log 30; exit 1; }"
}

node_processes() { node_run "workload_processes"; }

# check_same_processes 'description' BEFORE
check_same_processes() {
    check "$1" "[ \"\$(workload_processes)\" = '$2' ] || { echo 'before:'; echo '$2'; echo 'now:'; workload_processes; exit 1; }"
}

# check_counts 'description' 'STARTS/STOPS STARTS/STOPS'
check_counts() {
    check "$1" "wait_for 60 counts_are '$2' || { echo \"starts/stops: \$(counts), expected $2\"; exit 1; }"
}

# check_refused 'description' 'text of the error' 'script'
check_refused() {
    check "$1" "if out=\$( { $3
} 2>&1 ); then echo \"it was accepted: \${out}\"; exit 1; fi
echo \"\${out}\" | grep -q '$2' || { echo \"\${out}\"; exit 1; }"
}

# node_reboot — returns when the node answers with a new boot ID.
node_reboot() {
    local _before _now _end=$(( SECONDS + 420 ))
    _before="$(node_run "cat \${BOOT_ID}")"
    node_run "nohup sh -c 'sleep 1; reboot' >/dev/null 2>&1 &" || true
    while (( SECONDS < _end )); do
        sleep 5
        _now="$(node_run "cat \${BOOT_ID}" 2>/dev/null || true)"
        [[ -n "${_now}" && "${_now}" != "${_before}" ]] && return 0
    done
    return 1
}
