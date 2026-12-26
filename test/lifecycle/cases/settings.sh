#!/usr/bin/env bash
# shellcheck shell=bash
# Values in config.yaml, and the default seccomp filter. Sourced by run-all.sh.

# SECCOMP prints the seccomp mode of life-a: 2 is a filter, 0 is none.
SECCOMP='seccomp() {
    for pid in $(pgrep -f "echo start >> /state/life-a"); do
        sed -n "s/^Seccomp:[[:space:]]*//p" "/proc/${pid}/status"
    done | sort -u
}'

log_step "Settings in config.yaml"
node_reset new
BEFORE="$(node_processes)"
check "a value without quotes works" "set_config pruningFrequency 0
set_config shutdownGracePeriodSeconds 60
service restart
wait_for ${READY_SEC} all_running"
check "an out-of-range value stops the start with a clear error" "
set_config shutdownGracePeriodSeconds 9999
service restart || true
sleep 10
! engine_ready
{ journalctl -u edgelet -n 50 --no-pager 2>/dev/null || true; tail -n 50 /var/log/edgelet/daemon.log 2>/dev/null || true; } \
    | grep 'shutdownGracePeriodSeconds must be between'"
check "Edgelet starts after the value is corrected" "
set_config shutdownGracePeriodSeconds ''
service restart
wait_for ${READY_SEC} all_running"
check_same_processes "microservices kept running" "${BEFORE}"

log_step "Seccomp filter"
check "the default filter is on" "${SECCOMP}
[ \"\$(seccomp)\" = 2 ] || { echo \"mode: \$(seccomp)\"; exit 1; }"
check "seccompDefault: \"off\" applies to a new container" "${SECCOMP}
set_config seccompDefault '\"off\"'
service restart
wait_for ${READY_SEC} all_running
edgelet ms rm life-a
deploy life-a
wait_for ${READY_SEC} all_running
[ \"\$(seccomp)\" = 0 ] || { echo \"mode: \$(seccomp)\"; exit 1; }"
check "back to the default" "set_config seccompDefault ''
service restart"
assert_ok "microservices run again" node_wait_running
