#!/usr/bin/env bash
# shellcheck shell=bash
# A backup brings the cluster back, on the same node and on a new installation.
# Sourced by run-all.sh.

log_step "Backup and restore"
node_reset new
check "a backup is made while the server runs, and only root can read it" "
mark before
rm -f ${LC_STAGE}/cluster.backup
\${PROGRAM} backup ${LC_STAGE}/cluster.backup
[ \"\$(stat -c %a ${LC_STAGE}/cluster.backup)\" = 600 ]
mark after"
check_refused "a restore is refused while the server runs" "Stop the service first" \
    "\${PROGRAM} restore ${LC_STAGE}/cluster.backup"
check_works "the node and its pods still work"

check "the service stops" "
service stop
wait_for 50 server_gone"
check_refused "a damaged backup is refused" "damaged" "
size=\$(wc -c < ${LC_STAGE}/cluster.backup)
head -c \$(( size / 2 )) ${LC_STAGE}/cluster.backup > ${LC_STAGE}/damaged.backup
\${PROGRAM} restore ${LC_STAGE}/damaged.backup"
check "the refused backup changed nothing" "
service start
wait_for ${READY_SEC} node_works
marked before
marked after"

check "a restore brings the cluster back" "
service stop
wait_for 50 server_gone
\${PROGRAM} restore ${LC_STAGE}/cluster.backup
service start
wait_for ${READY_SEC} node_works
marked before
! marked after"
check_counts "each pod ended after SIGTERM and started once" '2/1 2/1'

log_step "Restore on a new installation"
check "edgelet-kube and its data are removed" "sh ${LC_STAGE}/uninstall.sh --remove-data"
assert_ok_verbose "the installer runs with --no-start" node_install new --no-start
check "a restore brings the cluster back" "
\${PROGRAM} restore ${LC_STAGE}/cluster.backup
service start
wait_for ${READY_SEC} node_works
marked before
! marked after"
