#!/usr/bin/env bash
# shellcheck shell=bash
# The commands of crictl work with the containerd of edgelet-kube. Sourced by run-all.sh.

CRICTL='
crictl() { "${PROGRAM}" crictl "$@"; }
id=$(crictl ps --quiet --label io.kubernetes.pod.name=life-a)
[ -n "${id}" ]'

log_step "crictl"
node_reset new
check "ps, pods and images" "${CRICTL}
crictl ps | grep -q life-a
crictl pods | grep -q life-b
crictl images | grep -q library/alpine"
check "exec, also with a flag of the command" "${CRICTL}
[ \"\$(crictl exec \"\${id}\" echo --data-dir=/data)\" = '--data-dir=/data' ]"
check "inspect, inspectp, info and stats" "${CRICTL}
crictl inspect \"\${id}\" | grep -q '\"io.kubernetes.pod.name\": \"life-a\"'
crictl inspectp \"\$(crictl pods --quiet --name life-a)\" >/dev/null
crictl info >/dev/null
crictl stats \"\${id}\" >/dev/null"
check "a config file for another runtime is not used" "${CRICTL}
printf 'runtime-endpoint: unix:///run/other/other.sock\n' > ${LC_STAGE}/crictl.yaml
CRI_CONFIG_FILE=${LC_STAGE}/crictl.yaml CONTAINER_RUNTIME_ENDPOINT=unix:///run/other/other.sock \"\${PROGRAM}\" crictl ps | grep -q life-a"
check "logs" "${CRICTL}
k run life-log --image=docker.io/library/alpine:3.19 --image-pull-policy=IfNotPresent --restart=Never -- echo hello
log_is_there() { crictl logs \"\$(crictl ps --all --quiet --label io.kubernetes.pod.name=life-log)\" 2>/dev/null | grep -q hello; }
wait_for 60 log_is_there
k delete pod life-log"
check "a stopped container is started again by kubelet" "${CRICTL}
crictl stop --timeout 20 \"\${id}\"
wait_for 60 counts_are '2/1 1/0'
wait_for 60 node_works"
