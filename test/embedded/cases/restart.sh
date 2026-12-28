#!/usr/bin/env bash
# shellcheck shell=bash
# Ten restarts and a containerd crash. Containers and DNS keep working.
# Sourced by vm-test.sh.

log_step "Restart: ten restarts and a containerd crash"

ensure_dns_workloads

PROCESSES_BEFORE="$(lima_workload_processes "${VM_NAME}")"
assert_ok "containers run before the restart storm" test -n "${PROCESSES_BEFORE}"

assert_ok "restart storm converges across 10 systemctl restart cycles" \
    R "set -e
for i in \$(seq 1 10); do
  start_ts=\$(date +%s)
  systemctl restart edgelet
  ok=0
  for j in \$(seq 1 60); do
    if systemctl is-active --quiet edgelet \
       && test -S /run/edgelet/edgelet.sock \
       && test -S /run/edgelet/containerd.sock \
       && edgelet system status >/dev/null 2>&1; then
      ok=1
      break
    fi
    sleep 1
  done
  test \"\${ok}\" -eq 1
  elapsed=\$(( \$(date +%s) - start_ts ))
  test \"\${elapsed}\" -le 75
done"

assert_ok "restart storm keeps the same containers and processes" \
    lima_wait_same_processes "${VM_NAME}" "${PROCESSES_BEFORE}" 120

assert_ok "service leaves deactivating state after restart storm" \
    R "set -e
sub_state=\$(systemctl show -p SubState --value edgelet)
test \"\${sub_state}\" != \"deactivating\""

assert_ok "journald has no forbidden startup signatures" \
    R "set -e
! journalctl -u edgelet -n 800 --no-pager | grep -Eqi 'text file busy|ETXTBSY|Start request repeated too quickly'"

assert_ok_verbose "containerd crash: edgelet starts containerd again and does not restart itself" \
    R "set -e
daemon=\$(systemctl show edgelet -p MainPID --value)
old_child=\$(pgrep -f -- '[-]-edgelet-containerd-child' | head -n1)
test -n \"\${old_child}\"
kill -KILL \"\${old_child}\"
for i in \$(seq 1 60); do
  child=\$(pgrep -f -- '[-]-edgelet-containerd-child' | head -n1 || true)
  if [ -n \"\${child}\" ] && [ \"\${child}\" != \"\${old_child}\" ] \
     && edgelet system status 2>/dev/null | grep -q 'runtime.engineReady: true'; then
    test \"\$(systemctl show edgelet -p MainPID --value)\" = \"\${daemon}\"
    exit 0
  fi
  sleep 1
done
echo 'containerd did not come back' >&2
exit 1"

assert_ok "containerd crash keeps the same containers and processes" \
    lima_wait_same_processes "${VM_NAME}" "${PROCESSES_BEFORE}" 120

assert_ok "DNS convergence remains healthy after restart storm and crash recovery" \
    R "set -e
test -S /run/edgelet/containerd.sock
systemctl is-active --quiet edgelet
test -S /run/edgelet/edgelet.sock
edgelet system status >/dev/null 2>&1
source /tmp/dns-probe.env
ok=0
for i in \$(seq 1 60); do
  if edgelet ms exec \"\${DNS_A_UUID}\" -- nslookup edgelet.local-dns-b >/dev/null 2>&1; then
    ok=1
    break
  fi
  sleep 2
done
test \"\${ok}\" -eq 1
for i in \$(seq 1 10); do
  edgelet ms exec \"\${DNS_A_UUID}\" -- nslookup edgelet.local-dns-b >/dev/null 2>&1
done
status=\$(edgelet system status)
echo \"\${status}\" | grep -q 'dnsHealth: ready\\|dnsHealth: degraded'
echo \"\${status}\" | grep -q 'dnsForwardErrTotal'"
