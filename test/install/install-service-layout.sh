#!/usr/bin/env bash
# How the installer stops Edgelet before it replaces the binary: what keeps
# microservices running, what drains them, and what aborts. Changes nothing on
# the host.
#
# Usage:
#   ./test/install/install-service-layout.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

fail() {
    echo "ERROR: $*" >&2
    exit 1
}

WORK=$(mktemp -d)
trap 'rm -rf "${WORK}"' EXIT
export EDGELET_RUN_DIR="${WORK}/run"
LOG="${WORK}/log"

# Binaries: "new" can hand microservices over, "old" can't.
for kind in old new; do
    cat > "${WORK}/${kind}" <<EOF
#!/bin/sh
echo "${kind}: \$*" >> "${LOG}"
case "\$*" in
    "version --verbose") [ ${kind} = old ] || echo "  workload handover: yes" ;;
    *"runtime drain --direct") [ ! -f "${WORK}/drain-fails" ] || exit 1; [ -f "${WORK}/unknown" ] || rm -f "${WORK}/running" ;;
    *"runtime reap-orphans --force") [ -f "${WORK}/drain-fails" ] || rm -f "${WORK}/running" ;;
esac
EOF
    chmod 755 "${WORK}/${kind}"
done

info() { :; }
die() { echo "die" >> "${LOG}"; exit 1; }
# shellcheck source=scripts/lib/init-layout.sh
source "${REPO_ROOT}/scripts/lib/init-layout.sh"

# Stand-ins for the host. They replace functions of the library.
# shellcheck disable=SC2317
{
    embedded_workloads_running() { [ -f "${WORK}/running" ]; }
    has_containerd_service() { [ -f "${WORK}/two-services" ]; }
    stop_edgelet_service() {
        echo "stop edgelet [$(ls "${EDGELET_RUN_DIR}" 2>/dev/null | tr '\n' ' ')]" >> "${LOG}"
        # Only a new daemon knows the drain request.
        if [ "${FROM}" = new ] && [ -f "${EDGELET_RUN_DIR}/drain-on-stop" ] && [ ! -f "${WORK}/drain-fails" ]; then
            rm -f "${WORK}/running"
        fi
    }
    stop_edgelet_containerd_unit() { echo "stop edgelet-containerd" >> "${LOG}"; }
    stop_stray_runtime_bootstrap() { :; }
    start_edgelet_services() { echo "start again" >> "${LOG}"; }
}

# check NAME FROM TO ENGINE_AFTER DRAIN EXPECTED: EXPECTED is "kept", "drained" or "aborted".
check() {
    local name="$1" to="$3" engine="$4" drain="$5" expected="$6" got
    FROM="$2"
    : > "${LOG}"
    touch "${WORK}/running"
    if (stop_for_replace test edgelet "${engine}" "${WORK}/${FROM}" "${WORK}/${to}" "${drain}"); then
        if [ -f "${WORK}/running" ]; then got=kept; else got=drained; fi
    else
        got=aborted
    fi
    [[ "${got}" == "${expected}" ]] || { cat "${LOG}" >&2; fail "${name}: ${got}, want ${expected}"; }
    [[ -z "$(ls "${EDGELET_RUN_DIR}" 2>/dev/null)" ]] || fail "${name}: a stop request was left behind"
    echo ">>> ${name}: ${got}"
}

check "upgrade" new new edgelet false kept
check "upgrade with --drain" new new edgelet true drained
check "engine change" new new docker false drained
check "back to a version without hand-over" new old edgelet false drained
touch "${WORK}/two-services"
check "two services to one" new new edgelet false kept
grep -q 'stop edgelet-containerd' "${LOG}" || fail "the second service was not stopped"
check "from a version without hand-over" old new edgelet false drained
# The old daemon would start drained microservices again.
[[ "$(grep -m1 -E 'stop edgelet |runtime drain' "${LOG}")" == "stop edgelet "* ]] || fail "microservices were drained while the old daemon ran"
touch "${WORK}/unknown"
check "microservices that containerd does not know" old new edgelet false drained
grep -q 'reap-orphans --force' "${LOG}" || fail "unknown containers were not stopped"
rm "${WORK}/unknown"
touch "${WORK}/drain-fails"
check "drain fails with two services" old new edgelet false aborted
! grep -q 'stop edgelet-containerd' "${LOG}" || fail "containerd was stopped although the drain failed"
grep -q 'start again' "${LOG}" || fail "Edgelet was not started again after the failed drain"
check "drain fails at the stop" new old edgelet false aborted
grep -q 'start again' "${LOG}" || fail "the services were not started again"

rm "${WORK}/two-services"
check "drain fails with one service" old new edgelet false aborted
! grep -q 'stop edgelet' "${LOG}" || fail "Edgelet was stopped although the drain failed"

# Rollback: which service files the previous version gets.
rm "${WORK}/drain-fails"
SHARE_DIR="${WORK}/share"
SERVICE_FILE="${WORK}/edgelet.service"
service_file_paths() { echo "${SERVICE_FILE}"; }
echo "files of v1" > "${SERVICE_FILE}"
save_service_files systemd v1 docker
echo "files of v2" > "${SERVICE_FILE}"
! restore_service_files systemd v1 podman podman || fail "files for another engine were restored"
restore_service_files systemd v1 docker podman || fail "the saved files were not restored"
grep -q 'files of v1' "${SERVICE_FILE}" || fail "rollback did not restore the files of v1"
echo "files of v3" > "${SERVICE_FILE}"
! restore_service_files systemd v2 docker docker || fail "files of another version were restored"
touch "${WORK}/two-services"
! restore_service_files systemd v2 docker podman || fail "service files of another engine were kept"
restore_service_files systemd v2 docker docker || fail "the two service files of the last installer were not kept"
grep -q 'files of v3' "${SERVICE_FILE}" || fail "the service files were replaced"


# An older installer upgraded v3 to v4 and left the two service files of v3.
# The next run keeps them for the rollback.
echo "two services" > "${SERVICE_FILE}"
keep_two_service_files systemd v3 edgelet
echo "one service" > "${SERVICE_FILE}"
rm "${WORK}/two-services"
keep_two_service_files systemd v3 edgelet
restore_service_files systemd v3 edgelet edgelet || fail "the two service files were not saved"
grep -q "two services" "${SERVICE_FILE}" || fail "rollback did not restore the two services"

echo ">>> passed"
