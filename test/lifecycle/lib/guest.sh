# test/lifecycle/lib/guest.sh — helpers that run on the node.
# shellcheck shell=sh
#
# POSIX sh and BusyBox only, no extra packages. node_run puts this file in front of every
# script that it sends. workload_processes comes from test/lima/lib/embedded-gate.sh.

STAGE=/var/tmp/edgelet-lifecycle
STATE="${STAGE}/state"
CONFIG=/etc/edgelet/config.yaml

# service start|stop|restart
service() {
    if [ -d /run/systemd/system ]; then
        [ "$1" = stop ] || systemctl reset-failed edgelet 2>/dev/null || true
        systemctl "$1" edgelet
    else
        rc-service edgelet "$1"
    fi
}

second_service() {
    [ -e /etc/systemd/system/edgelet-containerd.service ] || [ -e /etc/init.d/edgelet-containerd ]
}

daemon_pid() { pgrep -f '[e]dgelet daemon' | head -n1; }

containerd_pid() { pgrep -f -- '[-]-edgelet-containerd-child' | head -n1; }

containerd_socket() { [ -S /run/edgelet/containerd.sock ]; }

engine_ready() { edgelet system status 2>/dev/null | grep -q 'runtime.engineReady: true'; }

container_namespaces() {
    for _ns in /run/netns/cni-*; do
        [ ! -e "${_ns}" ] || basename "${_ns}"
    done
}

# remove_namespaces removes them and prints their names.
remove_namespaces() {
    for _ns in $(container_namespaces); do
        umount "/run/netns/${_ns}" 2>/dev/null || true
        rm -f "/run/netns/${_ns}" && echo "${_ns}"
    done
}

# wait_for SECONDS COMMAND...
wait_for() {
    _end=$(( $(date +%s) + $1 ))
    shift
    until "$@"; do
        [ "$(date +%s)" -lt "${_end}" ] || return 1
        sleep 1
    done
}

running() { edgelet ms ls 2>/dev/null | grep -w "$1" | grep -qw running; }

listed() { edgelet ms ls 2>/dev/null | grep -qw "$1"; }

all_running() { engine_ready && running life-a && running life-b; }

no_containers() { [ -z "$(workload_processes)" ]; }

# containers_are NUMBER — a microservice has two: its container and the pause container.
containers_are() { [ "$(workload_processes | wc -l)" -eq "$1" ]; }

no_containerd() { [ -z "$(containerd_pid)" ]; }

# new_containerd OLD_PID, new_daemon OLD_PID — another process took over.
new_containerd() {
    _pid=$(containerd_pid)
    [ -n "${_pid}" ] && [ "${_pid}" != "$1" ] && containerd_socket
}
new_daemon() {
    _pid=$(daemon_pid)
    [ -n "${_pid}" ] && [ "${_pid}" != "$1" ] && kill -0 "${_pid}" 2>/dev/null
}

# starts NAME, stops NAME — how often the workload started, and ended after SIGTERM.
starts() { grep -c '^start$' "${STATE}/$1" 2>/dev/null || true; }
stops() { grep -c '^term$' "${STATE}/$1" 2>/dev/null || true; }

# counts prints "starts/stops" of both workloads.
counts() { echo "$(starts life-a)/$(stops life-a) $(starts life-b)/$(stops life-b)"; }

counts_are() { [ "$(counts)" = "$1" ]; }

# set_config KEY VALUE — an empty VALUE removes the key.
set_config() {
    sed -i "/^    $1:/d" "${CONFIG}"
    [ -z "$2" ] || sed -i "s/^  production:.*/&\\
    $1: $2/" "${CONFIG}"
}

# manifest NAME — a workload that writes "start" and, when it gets SIGTERM, "term".
manifest() {
    cat <<YAML
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: $1
spec:
  image: docker.io/library/alpine:3.19
  registry: 1
  container:
    hostNetworkMode: false
    isPrivileged: false
    commands:
      - /bin/sh
      - -c
      - "trap 'echo term >> /state/$1; exit 0' TERM; echo start >> /state/$1; while :; do sleep 1; done"
    volumes:
      - hostDestination: ${STATE}
        containerDestination: /state
        accessMode: rw
        type: bind
  schedule: 50
YAML
}

# deploy NAME
deploy() {
    manifest "$1" > "${STAGE}/$1.yaml"
    edgelet deploy -f "${STAGE}/$1.yaml"
}
