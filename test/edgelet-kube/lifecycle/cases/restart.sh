#!/usr/bin/env bash
# shellcheck shell=bash
# A restart or a stop of the service keeps the pods running. Sourced by run-all.sh.

log_step "Restart and stop of the service"
node_reset new
BEFORE="$(node_processes)"

for _n in 1 2 3; do
    check "restart ${_n}: the server starts again" "
old=\$(server_pid)
service restart
wait_for 60 new_server \"\${old}\""
    check_works "restart ${_n}: the node and its pods work"
done
check_same_processes "three restarts keep the same processes" "${BEFORE}"

check "a stop ends the server and containerd" "
service stop
wait_for 50 server_gone
[ -z \"\$(containerd_pid)\" ]"
check_same_processes "the pods run while the service is stopped" "${BEFORE}"
check "the service starts" "service start"
check_works "the node and its pods work after the start"
check_same_processes "a stop and a start keep the same processes" "${BEFORE}"
check_counts "no pod was stopped" '1/0 1/0'
