#!/usr/bin/env bash
# shellcheck shell=bash
# A stop of the service keeps microservices running; a drain stops them cleanly.
# Sourced by run-all.sh.

log_step "Stop, drain, and shutdownPolicy"
node_reset new
BEFORE="$(node_processes)"

check "stop of the service ends the daemon and containerd" "
service stop
wait_for 30 no_containerd"
check_same_processes "microservices run while the service is stopped" "${BEFORE}"
check "start of the service" "service start"
assert_ok "microservices run after the start" node_wait_running
check_same_processes "the start keeps the same processes" "${BEFORE}"

check "edgelet shutdown --drain stops all microservices" "
edgelet shutdown --drain
service stop
wait_for 60 no_containers"
check_counts "each microservice ended after SIGTERM" '1/1 1/1'
check "start after the drain" "service start"
assert_ok "microservices run after the drain" node_wait_running
check_counts "each microservice started once more" '2/1 2/1'
check_single_containers

check "shutdownPolicy: drain-all stops microservices at a service stop" "
set_config shutdownPolicy drain-all
service restart
wait_for ${READY_SEC} all_running
service stop
wait_for 60 no_containers"
check_counts "each microservice ended after SIGTERM" '2/2 2/2'
check "back to the default policy" "
set_config shutdownPolicy ''
service start"
assert_ok "microservices run again" node_wait_running
check_counts "each microservice started once more" '3/2 3/2'
check_single_containers
