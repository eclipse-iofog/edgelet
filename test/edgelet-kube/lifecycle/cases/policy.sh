#!/usr/bin/env bash
# shellcheck shell=bash
# A NetworkPolicy is enforced, also while the server is stopped, and can be turned off.
# Sourced by run-all.sh.

log_step "Network policies"
node_reset new
IP="$(node_run "pod_ip life-a")"

check "without a policy, a pod reaches another one" "wait_for 30 connects ${IP}"
check "a call to a Service without a ready pod is refused at once, and works when the pod is ready" "
k create service clusterip life-none --tcp=8080:8080
service_ip=\$(k get service life-none -o jsonpath='{.spec.clusterIP}')
for n in 1 2 3; do refused \"\${service_ip}\"; done
k label pod life-a app=life-none --overwrite
wait_for 30 connects \"\${service_ip}\"
k label pod life-a app=life-a --overwrite
wait_for 30 refused \"\${service_ip}\"
k delete service life-none"
check "a new pod with the address of an old one is reached at once" "reused_address"
check "a policy blocks a pod that it does not allow" "
apply_policy
wait_for 30 blocked ${IP}"
check "a pod with the label of the policy connects" "
k label pod life-b access=yes
wait_for 30 connects ${IP}"
check "without the label it is blocked again" "
k label pod life-b access-
wait_for 30 blocked ${IP}"
check "the node itself still reaches the pod" "nsenter -t \"\$(process_of life-b)\" -m /usr/bin/nc -w 3 ${IP} 8080 </dev/null | grep -q ok"
check "the policy stays active while the server is stopped" "
service stop
wait_for 50 server_gone
for n in 1 2 3; do blocked ${IP}; done"
check "the policy is active during and after the start" "
service start
end=\$(( \$(date +%s) + ${READY_SEC} ))
until node_works; do
    blocked ${IP} || { echo 'the pod was open during the start'; exit 1; }
    [ \"\$(date +%s)\" -lt \"\${end}\" ]
done
blocked ${IP}"
check "a deleted policy opens the pod" "
k delete networkpolicy life-a
wait_for 30 connects ${IP}"
check "disable-network-policy removes the rules" "
apply_policy
wait_for 30 blocked ${IP}
echo 'disable-network-policy: true' >> \${CONFIG_DIR}/config.yaml
service restart
wait_for ${READY_SEC} node_works
wait_for 60 connects ${IP}"
check_counts "no pod was stopped" '1/0 1/0'
