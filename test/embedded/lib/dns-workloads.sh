#!/usr/bin/env bash
# shellcheck shell=bash
# test/embedded/lib/dns-workloads.sh — two microservices for the network and restart cases. Source only.

# ensure_dns_workloads — deploys local-dns-a and local-dns-b, unless both are there already.
# Writes their UUIDs to /tmp/dns-probe.env in the VM.
ensure_dns_workloads() {
    if R "edgelet ms ls 2>/dev/null | awk '\$3 ~ /^local-dns-[ab]\$/ && tolower(\$4)==\"running\" {n++} END{exit(n==2?0:1)}' \\
        && test -s /tmp/dns-probe.env"; then
        return 0
    fi

    # Not indented: the here-documents need their markers at the start of a line.
assert_ok "create DNS probe workload A manifest" \
    R "cat >/tmp/iofog-local-dns-a.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: local-dns-a
spec:
  image: docker.io/library/busybox:1.36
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

assert_ok "create DNS probe workload B manifest" \
    R "cat >/tmp/iofog-local-dns-b.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: local-dns-b
spec:
  image: docker.io/library/busybox:1.36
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

assert_contains "deploy DNS probe workload A" "microservice manifest applied successfully" \
    R "edgelet deploy -f /tmp/iofog-local-dns-a.yaml"

assert_contains "deploy DNS probe workload B" "microservice manifest applied successfully" \
    R "edgelet deploy -f /tmp/iofog-local-dns-b.yaml"

assert_ok "discover DNS probe UUID selectors" \
    R "set -e
for i in \$(seq 1 30); do
  ps_out=\$(edgelet ms ls || true)
  dns_a_uuid=\$(echo \"\${ps_out}\" | awk '\$3==\"local-dns-a\"{print \$1; exit}')
  dns_b_uuid=\$(echo \"\${ps_out}\" | awk '\$3==\"local-dns-b\"{print \$1; exit}')
  if [ -n \"\${dns_a_uuid}\" ] && [ -n \"\${dns_b_uuid}\" ]; then
    cat >/tmp/dns-probe.env <<EOF
DNS_A_UUID=\${dns_a_uuid}
DNS_B_UUID=\${dns_b_uuid}
EOF
    exit 0
  fi
  sleep 2
done
exit 1"

assert_ok "both DNS probe workloads are running" \
    R "for i in \$(seq 1 60); do
  edgelet ms ls 2>/dev/null | awk '\$3 ~ /^local-dns-[ab]\$/ && tolower(\$4)==\"running\" {n++} END{exit(n==2?0:1)}' && exit 0
  sleep 2
done
edgelet ms ls
exit 1"
}
