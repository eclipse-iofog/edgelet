#!/usr/bin/env bash
# shellcheck shell=bash
# A host reboot stops the pods cleanly and starts each of them once, with a stored network
# policy, and without a registry. Sourced by run-all.sh.

log_step "Reboot of the host, with a network policy and without a registry"
node_reset new
check "a policy blocks life-b" "
apply_policy
wait_for 30 blocked \"\$(pod_ip life-a)\""
# 192.0.2.1 is a documentation address that never answers.
node_run "grep -q '^192.0.2.1 ' /etc/hosts || echo '192.0.2.1 registry-1.docker.io auth.docker.io' >> /etc/hosts"
assert_ok "the node reboots" node_reboot
check_works "the node and its pods work after the reboot"
check_counts "each pod ended after SIGTERM and started once" '2/1 2/1'
check "the policy is active after the reboot" "wait_for 30 blocked \"\$(pod_ip life-a)\""
check "a pod with the label of the policy connects" "
k label pod life-b access=yes
wait_for 30 connects \"\$(pod_ip life-a)\""
node_run "sed '/^192.0.2.1 /d' /etc/hosts > ${LC_STAGE}/hosts && cat ${LC_STAGE}/hosts > /etc/hosts"
