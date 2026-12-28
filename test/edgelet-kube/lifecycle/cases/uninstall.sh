#!/usr/bin/env bash
# shellcheck shell=bash
# An uninstall leaves nothing that runs. The cluster data stays unless --remove-data is given.
# Sourced by run-all.sh.

NOTHING_LEFT="left=\$(leftovers)
[ -z \"\${left}\" ] || { echo \"\${left}\"; exit 1; }"

log_step "Uninstall"
node_reset new
check "the uninstall" "
mark before
apply_policy
sh /usr/local/bin/edgelet-kube-uninstall.sh"
check "no process, service, mount, network or firewall rule is left" "${NOTHING_LEFT}"
check_counts "each pod ended after SIGTERM" '1/1 1/1'
assert_ok_verbose "a new install" node_install new
check_works "the pods run again"
check "the cluster is the same" "marked before"
check_counts "each pod started once" '2/1 2/1'

log_step "Uninstall with --remove-data"
check "the uninstall" "sh /usr/local/bin/edgelet-kube-uninstall.sh --remove-data"
check "no process, service, mount, network or firewall rule is left" "${NOTHING_LEFT}"
check "no data and no settings are left" "! ls -d \${DATA_DIR} \${CONFIG_DIR} /var/log/edgelet-kube.log 2>/dev/null"
