#!/usr/bin/env bash
# shellcheck shell=bash
# Crashes of containerd and of the daemon keep the microservices running.
# Sourced by run-all.sh.

# kill_containerd — kill it and wait for a new one, or for the daemon to end.
KILL_CONTAINERD='
kill_containerd() {
    _old=$(containerd_pid)
    kill -KILL "${_old}"
    wait_for 60 new_containerd "${_old}"
}'

log_step "Crash of containerd and of the daemon"
node_reset new
BEFORE="$(node_processes)"

check "containerd starts again and the daemon stays" "${KILL_CONTAINERD}
daemon=\$(daemon_pid)
kill_containerd
wait_for 120 engine_ready
[ \"\$(daemon_pid)\" = \"\${daemon}\" ]"
check_same_processes "a containerd crash keeps the same processes" "${BEFORE}"

check "the init system starts the daemon again after a crash" "
daemon=\$(daemon_pid)
kill -KILL \"\${daemon}\"
wait_for 60 new_daemon \"\${daemon}\"
wait_for ${READY_SEC} all_running"
check_same_processes "a daemon crash keeps the same processes" "${BEFORE}"

check "five containerd crashes within five minutes end the daemon" "${KILL_CONTAINERD}
daemon=\$(daemon_pid)
for n in 1 2 3 4; do
    kill_containerd
    [ \"\$(daemon_pid)\" = \"\${daemon}\" ] || { echo \"the daemon ended after \${n} crashes\"; exit 1; }
done
kill -KILL \"\$(containerd_pid)\"
wait_for 60 new_daemon \"\${daemon}\"
wait_for ${READY_SEC} all_running"
check_same_processes "repeated crashes keep the same processes" "${BEFORE}"
check_counts "no microservice was stopped" '1/0 1/0'
check "exactly one containerd runs" "[ \"\$(pgrep -f -- '[-]-edgelet-containerd-child' | wc -l)\" -eq 1 ]"
