#!/usr/bin/env bash
# test/lima/lib/embedded-gate.sh — readiness checks for the embedded engine. Source only.
#
# One service, edgelet, runs the daemon and embedded containerd.

# lima_embedded_active VM — edgelet runs with the embedded engine, without a second service.
lima_embedded_active() {
    local _vm="$1"
    lima_remote "${_vm}" "
        systemctl is-active --quiet edgelet \
            && test ! -e /etc/systemd/system/edgelet-containerd.service \
            && test -S /run/edgelet/containerd.sock \
            && edgelet system status 2>/dev/null | grep -q 'runtime.engine: edgelet'
    "
}

# lima_embedded_current REPO_ROOT VM ARCH — lima_embedded_active, and the VM runs the
# binary in build/. Without a local binary there is nothing to compare, so the installed one counts.
lima_embedded_current() {
    local _root="$1" _vm="$2" _arch="$3" _bin _sum
    lima_embedded_active "${_vm}" 2>/dev/null || return 1
    _bin="$(lima_edgelet_bin "${_root}" "${_arch}")"
    if [[ ! -f "${_bin}" ]]; then
        log_warn "No ${_bin}: testing the binary that is installed on ${_vm}"
        return 0
    fi
    _sum="$(openssl dgst -sha256 "${_bin}" | awk '{print $NF}')"
    lima_remote "${_vm}" "echo '${_sum}  /usr/local/bin/edgelet' | sha256sum -c --status"
}

# lima_wait_edgelet_api VM [TIMEOUT] — runtime.engineReady via EdgeletAPI.
lima_wait_edgelet_api() {
    local _vm="$1" _timeout="${2:-180}" _end
    _end=$(( SECONDS + _timeout ))
    while (( SECONDS < _end )); do
        if lima_remote "${_vm}" \
            "edgelet system status 2>/dev/null | grep -q 'runtime.engineReady: true'"; then
            return 0
        fi
        sleep 2
    done
    return 1
}

# lima_wait_embedded VM [TIMEOUT] — poll until lima_embedded_active and the engine is ready.
lima_wait_embedded() {
    local _vm="$1" _timeout="${2:-180}" _end
    _end=$(( SECONDS + _timeout ))
    while (( SECONDS < _end )); do
        if lima_embedded_active "${_vm}" \
            && lima_wait_edgelet_api "${_vm}" $(( _end - SECONDS )); then
            return 0
        fi
        sleep 2
    done
    lima_remote "${_vm}" "
        systemctl status edgelet --no-pager
        systemctl list-unit-files 'edgelet*' --no-pager
        journalctl -u edgelet -n 40 --no-pager
    " || true
    return 1
}

# lima_containerd_child_pid VM — PID of the embedded containerd process, empty when it is down.
lima_containerd_child_pid() {
    lima_remote "$1" "pgrep -f -- '[-]-edgelet-containerd-child' | head -n1"
}

# WORKLOAD_PROCESSES_SNIPPET prints one "container-id pid start-time" line per running container:
# the first process in its cgroup. Unchanged output means that no container was restarted or
# replaced. It reads cgroups, so it also works while containerd is down. POSIX sh and BusyBox.
WORKLOAD_PROCESSES_SNIPPET='
find /sys/fs/cgroup -path "*/k8s.io/*" -name cgroup.procs 2>/dev/null | while read -r file; do
    id=$(basename "$(dirname "${file}")")
    for pid in $(cat "${file}" 2>/dev/null); do
        start=$(sed "s/^.*) //" "/proc/${pid}/stat" 2>/dev/null | cut -d" " -f20)
        [ -n "${start}" ] && echo "${id} ${pid} ${start}"
    done
done | sort -u | sort -k1,1 -k3,3n -k2,2n | awk "!seen[\$1]++"'

# lima_workload_processes VM
lima_workload_processes() {
    lima_remote "$1" "${WORKLOAD_PROCESSES_SNIPPET}"
}

# lima_wait_same_processes VM BEFORE [TIMEOUT] — poll until lima_workload_processes prints BEFORE.
lima_wait_same_processes() {
    local _vm="$1" _before="$2" _timeout="${3:-120}" _end
    _end=$(( SECONDS + _timeout ))
    while (( SECONDS < _end )); do
        if [[ "$(lima_workload_processes "${_vm}")" == "${_before}" ]]; then
            return 0
        fi
        sleep 2
    done
    return 1
}
