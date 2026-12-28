#!/usr/bin/env bash
# test/engine-lifecycle/engine-switch-test.sh
#
# Changes containerEngine on a running node and restarts Edgelet. The microservice must
# move to the new engine, and the Docker of the host must keep working.
#
# Usage:
#   ./test/engine-lifecycle/engine-switch-test.sh [--vm-name=NAME] [--switch=edgelet-to-docker|docker-to-edgelet]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${REPO_ROOT}/test/lima/lib/log.sh"
# shellcheck source=test/lima/lib/remote.sh
source "${REPO_ROOT}/test/lima/lib/remote.sh"
# shellcheck source=test/lima/lib/embedded-gate.sh
source "${REPO_ROOT}/test/lima/lib/embedded-gate.sh"

VM_NAME="edgelet-engine-lifecycle"
SWITCH="edgelet-to-docker"
for arg in "$@"; do
    case "${arg}" in
        --vm-name=*) VM_NAME="${arg#*=}" ;;
        --switch=*) SWITCH="${arg#*=}" ;;
        *) die "Unknown option: ${arg}" ;;
    esac
done

case "${SWITCH}" in
    edgelet-to-docker) START_ENGINE="edgelet"; TARGET_ENGINE="docker" ;;
    docker-to-edgelet) START_ENGINE="docker"; TARGET_ENGINE="edgelet" ;;
    *) die "Unknown switch case: ${SWITCH}" ;;
esac

MS_NAME="engine-switch-ms"
IMAGE="docker.io/library/alpine:3.19"
R() { lima_remote "${VM_NAME}" "$*"; }

# wait_for SECONDS 'script' — run the script in the VM until it succeeds.
wait_for() {
    local _end=$(( SECONDS + $1 ))
    until R "$2"; do
        (( SECONDS < _end )) || return 1
        sleep 2
    done
}

# runs_on ENGINE — the microservice is running, and its container is on that engine only.
runs_on() {
    local _id _in_docker=no
    _id="$(R "edgelet ms ls --source local | awk '\$3==\"${MS_NAME}\" && tolower(\$4)==\"running\" {print \$5}'")"
    [[ -n "${_id}" ]] || return 1
    [[ -z "$(R "docker ps -q --filter id=${_id}")" ]] || _in_docker=yes
    if [[ "$1" == docker ]]; then
        [[ "${_in_docker}" == yes && -z "$(lima_workload_processes "${VM_NAME}")" ]]
    else
        [[ "${_in_docker}" == no && "$(lima_workload_processes "${VM_NAME}")" == *"${_id}"* && -z "$(docker_microservices)" ]]
    fi
}

wait_runs_on() {
    local _end=$(( SECONDS + 120 ))
    until runs_on "$1"; do
        if (( SECONDS >= _end )); then
            R "edgelet ms ls; docker ps -a" || true
            lima_workload_processes "${VM_NAME}"
            return 1
        fi
        sleep 2
    done
}

# docker_microservices — containers of microservices in Docker.
docker_microservices() {
    R "docker ps -q --filter label=edgelet.iofog.org/microservice-uid"
}

# no_workload ENGINE — the container was removed from ENGINE.
no_workload() {
    local _end=$(( SECONDS + 30 )) _left
    while :; do
        if [[ "$1" == docker ]]; then _left="$(docker_microservices)"; else _left="$(lima_workload_processes "${VM_NAME}")"; fi
        [[ -n "${_left}" ]] || return 0
        (( SECONDS < _end )) || { echo "still running: ${_left}"; return 1; }
        sleep 1
    done
}

log_step "Change the engine from ${START_ENGINE} to ${TARGET_ENGINE}"
"${SCRIPT_DIR}/vm-install.sh" --vm-name="${VM_NAME}" --start-engine="${START_ENGINE}"
limactl --tty=false shell "${VM_NAME}" -- sudo sh -c 'cat > /tmp/engine-switch-ms.yaml' \
    < "${SCRIPT_DIR}/fixtures/engine-switch-ms.yaml"

assert_contains "deploy the microservice" "applied successfully" \
    R "edgelet deploy -f /tmp/engine-switch-ms.yaml"
assert_ok_verbose "it runs on ${START_ENGINE}" wait_runs_on "${START_ENGINE}"

assert_ok_verbose "set containerEngine to ${TARGET_ENGINE}" \
    wait_for 60 "edgelet config --container-engine ${TARGET_ENGINE}"
assert_ok "Edgelet reports that a restart is needed" \
    wait_for 15 "edgelet system status | grep -q 'runtime.pendingRestart: true'"
assert_ok_verbose "the container is removed from ${START_ENGINE} before the restart" \
    no_workload "${START_ENGINE}"

R "systemctl restart edgelet"
assert_ok "Edgelet is ready after the restart" lima_wait_edgelet_api "${VM_NAME}" 180
assert_ok "Edgelet uses ${TARGET_ENGINE}, and no restart is needed" \
    R "s=\$(edgelet system status); echo \"\$s\" | grep -q 'runtime.engine: ${TARGET_ENGINE}' && echo \"\$s\" | grep -q 'runtime.pendingRestart: false'"
assert_ok_verbose "the microservice runs on ${TARGET_ENGINE} only" wait_runs_on "${TARGET_ENGINE}"

log_step "Docker beside Edgelet"
assert_ok_verbose "Docker starts a container" \
    R "docker run --rm ${IMAGE} true"
assert_ok_verbose "Docker starts a container after a restart of containerd and Docker" \
    R "systemctl restart containerd docker && docker run --rm ${IMAGE} true"
assert_ok_verbose "the microservice still runs on ${TARGET_ENGINE}" wait_runs_on "${TARGET_ENGINE}"

print_summary
