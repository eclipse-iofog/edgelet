#!/usr/bin/env bash
# test/embedded/container-deploy-smoke.sh
#
# Documented gate for nested edgelet container + deploy smoke.
# Requires a locally built/pulled edgelet image and Docker with privileged support.
#
# Usage:
#   ./test/embedded/run-all-nested-docker.sh
#   EDGELET_IMAGE=edgelet:local ./test/embedded/container-deploy-smoke.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=test/lima/lib/log.sh
source "${REPO_ROOT}/test/lima/lib/log.sh"

IMAGE="${EDGELET_IMAGE:-edgelet:local}"
NAME="${EDGELET_CONTAINER_NAME:-edgelet-nested-smoke}"
LIB_VOL="${EDGELET_LIB_VOL:-edgelet-nested-smoke-lib}"
ETC_VOL="${EDGELET_ETC_VOL:-edgelet-nested-smoke-etc}"

cleanup() {
    docker rm -f "${NAME}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

if ! command -v docker >/dev/null; then
    die "docker CLI required for nested deploy smoke"
fi

# Fresh lib/etc volumes avoid stale extract or DB from prior failed runs.
docker rm -f "${NAME}" >/dev/null 2>&1 || true
docker volume rm "${LIB_VOL}" "${ETC_VOL}" >/dev/null 2>&1 || true

log_step "Starting privileged nested edgelet container (${IMAGE})"
docker run -d --name "${NAME}" --privileged \
    -v "${LIB_VOL}:/var/lib/edgelet" \
    -v "${ETC_VOL}:/etc/edgelet" \
    "${IMAGE}" >/dev/null

sleep 5

log_step "Checking cgroup bootstrap inside container"
docker exec "${NAME}" edgelet system status -o json | jq -e '.cgroupNested == "true"' >/dev/null

assert_ok "agent cgroup delegates cpu controller for nested CRI" \
    sh -c "docker exec \"${NAME}\" edgelet system status -o json | jq -e '.cgroupDelegatedControllers | test(\"cpu\")'"

log_step "Deploying microservice smoke workload"
cat >/tmp/smoke-ms.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: nested-smoke-ms
spec:
  image: docker.io/library/alpine:3.19
  registry: 1
  container:
    hostNetworkMode: false
    commands: [/bin/sh, -lc, "sleep 300"]
  schedule: 50
EOF
docker cp /tmp/smoke-ms.yaml "${NAME}:/tmp/smoke-ms.yaml"
docker exec "${NAME}" edgelet deploy -f /tmp/smoke-ms.yaml

# ms exec needs a live process, so it also catches a container that is only listed.
microservice_works() {
    local _i _uuid
    for _i in $(seq 1 60); do
        _uuid="$(docker exec "${NAME}" edgelet ms ls 2>/dev/null \
            | awk '$3=="nested-smoke-ms" && tolower($4)=="running" {print $1}')"
        if [[ -n "${_uuid}" ]] \
            && docker exec "${NAME}" edgelet ms exec "${_uuid}" -- cat /etc/alpine-release | grep -q '^3\.19'; then
            return 0
        fi
        sleep 2
    done
    docker exec "${NAME}" edgelet ms ls
    return 1
}
assert_ok_verbose "the microservice runs, and a command in it works" microservice_works

print_summary
