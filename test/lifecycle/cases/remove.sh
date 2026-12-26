#!/usr/bin/env bash
# shellcheck shell=bash
# edgelet ms rm: by name, with an unknown name, during a restart and during a deploy.
# Sourced by run-all.sh.

# REMOVED: life-a is not listed and only the containers of life-b still run.
REMOVED='only_life_b() { ! listed life-a && containers_are 2; }
wait_for 60 only_life_b || { edgelet ms ls; workload_processes; exit 1; }'

# REMOVE_RETRY: remove life-a as soon as the daemon accepts it.
REMOVE_RETRY='wait_for 120 edgelet --quiet ms rm life-a'

log_step "Remove a microservice"
node_reset new
check "an unknown name gives an error" "! edgelet ms rm no-such-microservice"
check "remove by name" "edgelet ms rm life-a
${REMOVED}"
check "deploy it again" "deploy life-a
wait_for ${READY_SEC} all_running"

check "remove during a restart of the service" "service restart &
${REMOVE_RETRY}
wait
wait_for ${READY_SEC} engine_ready
${REMOVED}"
check "it does not come back" "sleep 20
${REMOVED}"

check "remove during a deploy" "deploy life-a >/dev/null 2>&1 &
${REMOVE_RETRY}
wait || true
${REMOVED}"
check "it does not come back" "sleep 20
${REMOVED}
running life-b"
