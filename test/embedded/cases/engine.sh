#!/usr/bin/env bash
# shellcheck shell=bash
# One service, engine health, host settings and CLI basics.
# Sourced by vm-test.sh.

log_step "Engine: service, health and CLI"

assert_ok "containerd socket exists" \
    R "test -S /run/edgelet/containerd.sock"

assert_ok "one service: no edgelet-containerd unit" \
    R "test \"\$(systemctl show edgelet-containerd -p LoadState --value)\" = not-found"

assert_ok "edgelet service is active with EdgeletAPI unix socket" \
    R "systemctl is-active --quiet edgelet && test -S /run/edgelet/edgelet.sock"

assert_contains "system status endpoint is reachable" "edgeletDaemon" \
    R "edgelet system status"

assert_contains "status exposes cgroup mode" "cgroupMode" \
    R "edgelet system status -o json"

assert_ok_verbose "daemon and containerd run in the edgelet service cgroup" \
    R "set -e
daemon=\$(systemctl show edgelet -p MainPID --value)
child=\$(pgrep -f -- '[-]-edgelet-containerd-child' | head -n1)
for pid in \"\${daemon}\" \"\${child}\"; do
  test -n \"\${pid}\"
  sed -n 's/^0:://p' /proc/\${pid}/cgroup | tee /dev/stderr | grep -q '^/system.slice/edgelet.service/supervisor'
done"

assert_ok_verbose "status reports the host cgroup policy" \
    R "set -e
status=\$(edgelet system status 2>/dev/null)
echo \"\${status}\" | grep -i cgroup
echo \"\${status}\" | grep -Eq '^cgroupMode: (v2|v1|hybrid)\$'
echo \"\${status}\" | grep -Eq '^cgroupDriver: (systemd|cgroupfs)\$'
echo \"\${status}\" | grep -q '^cgroupNested: false\$'"

assert_ok "runtime.engineReady before deploy-heavy phases" \
    R "set -e
_elapsed=0
while [ \${_elapsed} -lt 180 ]; do
  if edgelet system status 2>/dev/null | grep -q 'runtime.engineReady: true'; then
    exit 0
  fi
  sleep 2
  _elapsed=\$((_elapsed + 2))
done
echo 'runtime.engineReady not true after 180s' >&2
edgelet system status 2>/dev/null | grep -E 'runtime.engineReady:|runtime.agentPhase:' || true
exit 1"

assert_ok "containerd child re-execs extracted fat runtime" \
    R "set -e
child=\$(pgrep -f -- '--edgelet-containerd-child' | head -n1)
test -n \"\${child}\"
exe=\$(readlink -f /proc/\${child}/exe)
echo \"\${exe}\" | grep -Eq '/var/lib/edgelet/data/[^/]+/bin/edgelet\$'"

assert_ok "containerd-shim-runc-v2 not linked into the PATH of the host" \
    R "test \"\$(readlink /usr/local/bin/containerd-shim-runc-v2)\" != /var/lib/edgelet-containerd/bin/containerd-shim-runc-v2"

assert_ok "IP forwarding enabled" \
    R "cat /proc/sys/net/ipv4/ip_forward | grep -q 1"

assert_ok "crun is executable and reports version" \
    R "/var/lib/edgelet-containerd/bin/crun --version"

assert_contains "thin CLI version shows embedded engine without daemon extract" "embedded engine: true" \
    R "edgelet version"

assert_contains "thin CLI version lists allowed containerEngine values" "allowed containerEngine: edgelet,docker,podman" \
    R "edgelet version"

assert_contains "system info shows containerEngine=edgelet" "edgelet" \
    R "edgelet system info 2>/dev/null || edgelet system info"
