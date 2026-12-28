#!/usr/bin/env bash
# shellcheck shell=bash
# An upgrade keeps the pods running. A rollback restores the binary and the cluster together.
# Sourced by run-all.sh.

log_step "Upgrade and rollback"
node_reset old
BEFORE="$(node_processes)"
node_run "mark before" >/dev/null

assert_ok_verbose "the upgrade" node_install new
check "the new binary is installed" "cmp ${LC_STAGE}/new \${PROGRAM}"
check_works "the node and its pods work after the upgrade"
check_same_processes "the upgrade keeps the same processes" "${BEFORE}"
check "the old binary and a backup are kept" "
cmp ${LC_STAGE}/old \${DATA_DIR}/backup/edgelet-kube
[ -s \${DATA_DIR}/backup/cluster.backup ]"

check "the rollback" "
mark after
sh ${LC_STAGE}/install.sh --rollback"
check "the old binary is installed" "cmp ${LC_STAGE}/old \${PROGRAM}"
check_works "the node and its pods work after the rollback"
check "the cluster is as before the upgrade" "
marked before
! marked after"
check_counts "each pod ended after SIGTERM and started once" '2/1 2/1'
check_refused "a second rollback is refused" "already has the version" \
    "sh ${LC_STAGE}/install.sh --rollback"

BEFORE="$(node_processes)"
assert_ok_verbose "an upgrade with --no-backup" node_install new --no-backup
check_works "the node and its pods work after the upgrade"
check_same_processes "the upgrade keeps the same processes" "${BEFORE}"
check_refused "a rollback without a backup is refused" "no version to go back to" \
    "sh ${LC_STAGE}/install.sh --rollback"
