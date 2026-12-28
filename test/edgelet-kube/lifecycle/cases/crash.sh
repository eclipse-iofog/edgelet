#!/usr/bin/env bash
# shellcheck shell=bash
# Crashes of containerd and of the server keep the pods running. Sourced by run-all.sh.

log_step "Crash of containerd and of the server"
node_reset new
BEFORE="$(node_processes)"

check "containerd starts again and the server stays" "
server=\$(server_pid)
old=\$(containerd_pid)
kill -KILL \"\${old}\"
wait_for 60 new_containerd \"\${old}\"
[ \"\$(server_pid)\" = \"\${server}\" ]"
check_works "the node and its pods work after a containerd crash"
check_same_processes "a containerd crash keeps the same processes" "${BEFORE}"

check "the init system starts the server again after a crash" "
old=\$(server_pid)
kill -KILL \"\${old}\"
wait_for 60 new_server \"\${old}\""
check_works "the node and its pods work after a server crash"
check_same_processes "a server crash keeps the same processes" "${BEFORE}"

check "five containerd crashes within five minutes end the server" "
server=\$(server_pid)
for n in 1 2 3 4; do
    old=\$(containerd_pid)
    kill -KILL \"\${old}\"
    wait_for 60 new_containerd \"\${old}\"
    [ \"\$(server_pid)\" = \"\${server}\" ] || { echo \"the server ended after \${n} crashes\"; exit 1; }
done
kill -KILL \"\$(containerd_pid)\"
wait_for 90 new_server \"\${server}\""
check_works "the node and its pods work after repeated crashes"
check_same_processes "repeated crashes keep the same processes" "${BEFORE}"
check_counts "no pod was stopped" '1/0 1/0'
check "exactly one containerd runs" "[ \"\$(containerd_pids | wc -l)\" -eq 1 ]"
