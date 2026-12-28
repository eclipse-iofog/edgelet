#!/usr/bin/env bash
# shellcheck shell=bash
# Containers run with a seccomp filter, and with AppArmor or SELinux where the host has it.
# Sourced by run-all.sh.

SECCOMP='seccomp_of() { awk "/^Seccomp:/ { print \$2 }" "/proc/$(process_of "$1")/status"; }'

log_step "Container security"
node_reset new
check "a container has the default seccomp filter" "${SECCOMP}
[ \"\$(seccomp_of life-a)\" = 2 ]"
check "a container has the profile or label of the host's security module" "
label=\$(tr -d '\\0' < \"/proc/\$(process_of life-a)/attr/current\" 2>/dev/null || true)
if [ -e /sys/fs/selinux/enforce ]; then
    [ \"\$(cat /sys/fs/selinux/enforce)\" = 1 ] || { echo 'SELinux does not enforce on this node'; exit 1; }
    echo \"label: \${label}\"
    echo \"\${label}\" | grep -q ':container_t:'
elif [ -d /sys/kernel/security/apparmor ] && [ -e /sbin/apparmor_parser ]; then
    echo \"profile: \${label}\"
    echo \"\${label}\" | grep -q '(enforce)'
fi"
check "seccomp-default: false turns the filter off for new containers" "${SECCOMP}
echo 'seccomp-default: false' >> \${CONFIG_DIR}/config.yaml
service restart
wait_for ${READY_SEC} node_works
k delete pod life-a
pod_manifest life-a | k apply -f -
wait_for ${READY_SEC} node_works
[ \"\$(seccomp_of life-a)\" = 0 ]"
