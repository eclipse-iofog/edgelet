#!/usr/bin/env bash
# shellcheck shell=bash
# Local deployment, bridge network and DNS, also without upstream DNS.
# Sourced by vm-test.sh.

log_step "Network: deployment, bridge and DNS"

assert_ok "ms ls is reachable (table or empty state)" \
    R "set -e
out=\$(edgelet ms ls || true)
echo \"\${out}\" | grep -Eq 'MICROSERVICENAME|No microservices found.'"

assert_contains "auth whoami returns claims payload" "\"claims\"" \
    R "edgelet auth whoami"

assert_ok "seed/list local registries before deploy tests" \
    R "edgelet registry ls"

assert_ok "create temporary local deploy manifest" \
    R "cat >/tmp/iofog-local-ms.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: local-test-ms
spec:
  image: docker.io/library/alpine:3.19
  registry: 1
  container:
    hostNetworkMode: false
    isPrivileged: false
    commands:
      - /bin/sh
      - -lc
      - sleep 14000
  schedule: 50
EOF"

assert_contains "deploy -f submits manifest via CLI" "microservice manifest applied successfully" \
    R "edgelet deploy -f /tmp/iofog-local-ms.yaml"

ensure_dns_workloads

assert_ok "local workloads are attached to canonical single-bridge CIDR (172.18.x.x)" \
    R "set -e
source /tmp/dns-probe.env
inspect_a=\$(edgelet ms inspect \"\${DNS_A_UUID}\")
inspect_b=\$(edgelet ms inspect \"\${DNS_B_UUID}\")
echo \"\${inspect_a}\" | grep -Eq '\"iofog-ip\": \"172\\.18\\.'
echo \"\${inspect_b}\" | grep -Eq '\"iofog-ip\": \"172\\.18\\.'"

assert_ok "local DNS probe resolves peer from inside container" \
    R "set -e
source /tmp/dns-probe.env
for i in \$(seq 1 20); do
  if edgelet ms exec \"\${DNS_A_UUID}\" -- nslookup edgelet.local-dns-b >/dev/null 2>&1; then
    exit 0
  fi
  sleep 3
done
exit 1"

assert_ok "reserved agent alias resolves from local workload" \
    R "set -e
source /tmp/dns-probe.env
edgelet ms exec \"\${DNS_A_UUID}\" -- nslookup edgelet.default.svc.bridge.local >/dev/null 2>&1"

assert_ok "status exposes DNS operability fields" \
    R "set -e
out=\$(edgelet system status)
echo \"\${out}\" | grep -q 'dnsHealth'
echo \"\${out}\" | grep -q 'dnsScopeManagedListening'
echo \"\${out}\" | grep -q 'dnsRateLimitEnabled'"

assert_ok "metrics endpoint exposes DNS series" \
    R "set -e
if command -v curl >/dev/null 2>&1; then
  metrics=\$(curl -ksSf https://127.0.0.1:54321/metrics || curl --unix-socket /var/run/edgelet.sock -sSf http://localhost/metrics)
  echo \"\${metrics}\" | grep -q 'iofog_dns_queries_total'
  echo \"\${metrics}\" | grep -q 'iofog_dns_forwarding_degraded'
  echo \"\${metrics}\" | grep -q 'iofog_dns_rate_limited_total'
else
  exit 1
fi"

assert_ok "airgapped forward-fail keeps internal local resolution working" \
    R "set -e
source /tmp/dns-probe.env
orig_target=\$(readlink -f /etc/resolv.conf)
cp -a \"\${orig_target}\" /tmp/resolv.conf.edgelet-test.bak
trap 'cat /tmp/resolv.conf.edgelet-test.bak > \"\${orig_target}\"; rm -f /tmp/resolv.conf.edgelet-test.bak' EXIT
before=\$(edgelet system status)
before_q=\$(echo \"\${before}\" | awk -F': ' '/dnsQueriesTotal/{print \$2}')
before_succ=\$(echo \"\${before}\" | awk -F': ' '/dnsSuccessTotal/{print \$2}')
before_ferr=\$(echo \"\${before}\" | awk -F': ' '/dnsForwardErrTotal/{print \$2}')
before_srv=\$(echo \"\${before}\" | awk -F': ' '/dnsServFailTotal/{print \$2}')
printf 'nameserver 203.0.113.1\noptions timeout:1 attempts:1\n' >\"\${orig_target}\"
set +e
edgelet ms exec \"\${DNS_A_UUID}\" -- nslookup example.com >/tmp/dns-airgap-external.out 2>&1
edgelet ms exec \"\${DNS_A_UUID}\" -- nslookup edgelet.local-dns-b >/tmp/dns-airgap-internal.out 2>&1
set -e
after=\$(edgelet system status)
after_q=\$(echo \"\${after}\" | awk -F': ' '/dnsQueriesTotal/{print \$2}')
after_succ=\$(echo \"\${after}\" | awk -F': ' '/dnsSuccessTotal/{print \$2}')
after_ferr=\$(echo \"\${after}\" | awk -F': ' '/dnsForwardErrTotal/{print \$2}')
after_srv=\$(echo \"\${after}\" | awk -F': ' '/dnsServFailTotal/{print \$2}')
test \"\${after_q}\" -gt \"\${before_q}\"
test \"\${after_succ}\" -gt \"\${before_succ}\"
test \"\${after_ferr}\" -gt \"\${before_ferr}\"
test \"\${after_srv}\" -gt \"\${before_srv}\"
echo \"\${after}\" | grep -q 'dnsForwardingDegraded: true'
cat /tmp/resolv.conf.edgelet-test.bak > \"\${orig_target}\"
rm -f /tmp/resolv.conf.edgelet-test.bak
trap - EXIT"
