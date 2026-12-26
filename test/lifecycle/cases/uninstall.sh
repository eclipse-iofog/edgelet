#!/usr/bin/env bash
# shellcheck shell=bash
# Uninstall stops the microservices and leaves nothing behind. Sourced by run-all.sh.

check_nothing_left() {
    check "no microservice, daemon, containerd or shim process is left" "
no_containers || { workload_processes; exit 1; }
! pgrep -fl 'edgelet daemon|[-]-edgelet-containerd-child|[c]ontainerd-shim'"
    check "no service file and no program is left" "
for f in /etc/systemd/system/edgelet.service /etc/systemd/system/edgelet.service.d \
    /etc/systemd/system/edgelet-containerd.service /etc/init.d/edgelet /etc/init.d/edgelet-containerd \
    /usr/local/bin/edgelet /usr/libexec/edgelet /usr/share/edgelet; do
    [ ! -e \"\$f\" ] || { echo \"left: \$f\"; exit 1; }
done"
    check "no bridge, network namespace or mount is left" "
[ ! -e /sys/class/net/edgelet0 ] || { echo 'left: edgelet0'; exit 1; }
[ -z \"\$(container_namespaces)\" ] || { container_namespaces; exit 1; }
! grep -E ' (/run|/var/run|/var/lib)/(edgelet|containerd|edgelet-containerd)/' /proc/mounts"
}

log_step "Uninstall that keeps the data"
node_reset new
assert_ok_verbose "uninstall" node_run "sh /usr/share/edgelet/uninstall.sh"
check_nothing_left
check_counts "each microservice ended after SIGTERM" '1/1 1/1'
check "configuration and data stay" "[ -s ${LC_STAGE}/new/edgelet ] && [ -s \"\${CONFIG}\" ] && [ -d /var/lib/edgelet ]"
assert_ok_verbose "install again" node_install new --version=new
assert_ok "microservices are back" node_wait_running
check_counts "each microservice started once more" '2/1 2/1'

log_step "Uninstall with --remove-data while the service is stopped"
check "microservices run without the service" "service stop; ! no_containers"
assert_ok_verbose "uninstall --remove-data" node_run "sh ${LC_STAGE}/new/uninstall.sh --remove-data"
check_nothing_left
check_counts "each microservice ended after SIGTERM" '2/2 2/2'
check "no data is left" "
for d in /var/lib/edgelet /var/lib/edgelet-containerd /run/edgelet /var/log/edgelet \
    /var/backups/edgelet /etc/edgelet; do
    [ ! -e \"\$d\" ] || { echo \"left: \$d\"; ls -la \"\$d\"; exit 1; }
done"
