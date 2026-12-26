#!/usr/bin/env bash
# shellcheck shell=bash
# A host reboot stops microservices cleanly and starts each of them once, also when the
# image registry can't be reached. Sourced by run-all.sh.

# Longest time from a ready engine to running microservices without a registry. Waiting for
# a download first takes 30 to 60 seconds for each microservice.
OFFLINE_START_SEC="${OFFLINE_START_SEC:-45}"

BOOT_ID=/proc/sys/kernel/random/boot_id

node_reboot() {
    local _before _now _end=$(( SECONDS + 300 ))
    _before="$(node_run "cat ${BOOT_ID}")"
    node_run "nohup sh -c 'sleep 1; reboot' >/dev/null 2>&1 &" || true
    while (( SECONDS < _end )); do
        sleep 5
        _now="$(node_run "cat ${BOOT_ID}" 2>/dev/null || true)"
        [[ -n "${_now}" && "${_now}" != "${_before}" ]] && return 0
    done
    return 1
}

log_step "Reboot of the host"
node_reset new
assert_ok "the node reboots" node_reboot
assert_ok "microservices run after the reboot" node_wait_running
check_counts "each microservice ended after SIGTERM and started once" '2/1 2/1'
check_single_containers

log_step "Reboot without a registry"
# 192.0.2.1 is a documentation address that never answers.
node_run "grep -q '^192.0.2.1 ' /etc/hosts || echo '192.0.2.1 registry-1.docker.io auth.docker.io' >> /etc/hosts"
assert_ok "the node reboots" node_reboot
check "microservices run within ${OFFLINE_START_SEC}s after the engine is ready" "
wait_for ${READY_SEC} engine_ready
wait_for ${OFFLINE_START_SEC} all_running"
check_counts "each microservice ended after SIGTERM and started once" '3/2 3/2'
check_single_containers
node_run "sed '/^192.0.2.1 /d' /etc/hosts > ${LC_STAGE}/hosts && cat ${LC_STAGE}/hosts > /etc/hosts"
