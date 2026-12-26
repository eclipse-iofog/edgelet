#!/usr/bin/env bash
# Drain checks with a persistent volume that a process keeps locked.
#
# Runs inside the embedded Lima VM (after vm-install.sh):
#   ./test/embedded/volume-drain.sh --vm-name=iofog-test
#
# With a second binary whose embed hash differs, it also upgrades with --drain
# while /run is mounted noexec, then restores the mount option:
#   ./test/embedded/volume-drain.sh --vm-name=iofog-test \
#       --upgrade-bin=/path/to/edgelet-linux-arm64
#
# The script deploys one microservice with a private volume, restarts edgelet
# (its shims stay), then locks that volume from a host process and drains.
# Volume files are not deleted.

set -euo pipefail

# Guest runs as a copied file. A stdin launch (bash -s) has no BASH_SOURCE under set -u.
_script="${BASH_SOURCE[0]:-$0}"
if [[ -n "${_script}" && -f "${_script}" ]]; then
    SCRIPT_DIR="$(cd "$(dirname "${_script}")" && pwd)"
    REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
else
    SCRIPT_DIR=""
    REPO_ROOT=""
fi

# Survives run_guest so the EXIT trap can read it after the function returns.
lock_pid=""

GUEST=0
VM_NAME=""
UPGRADE_BIN=""

for arg in "$@"; do
    case "${arg}" in
        --guest) GUEST=1 ;;
        --vm-name=*) VM_NAME="${arg#*=}" ;;
        --upgrade-bin=*) UPGRADE_BIN="${arg#*=}" ;;
        -h|--help)
            if [[ -n "${_script}" && -f "${_script}" ]]; then
                sed -n '2,15p' "${_script}"
            fi
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: ${arg}" >&2
            exit 2
            ;;
    esac
done

fail() {
    echo "ERROR: $*" >&2
    exit 1
}

run_guest() {
    local name="volume-drain-hold"
    local disk="/var/lib/edgelet"
    local shim_file
    shim_file="$(mktemp)"
    lock_pid=""
    run_exec_restore=0

    command -v edgelet >/dev/null || fail "edgelet is not installed"
    command -v python3 >/dev/null || fail "python3 is required for the volume lock fixture"
    [[ "$(id -u)" -eq 0 ]] || fail "live checks must run as root"

    cleanup_lock() {
        local pid="${lock_pid:-}"
        lock_pid=""
        if [[ -n "${pid}" ]] && kill -0 "${pid}" 2>/dev/null; then
            kill -KILL "${pid}" 2>/dev/null || true
            wait "${pid}" 2>/dev/null || true
        fi
    }
    restore_run_exec() {
        if [[ "${run_exec_restore:-0}" -eq 1 ]]; then
            mount -o remount,exec /run || echo "WARNING: could not restore exec on /run" >&2
            run_exec_restore=0
        fi
    }
    cleanup_guest() {
        restore_run_exec
        cleanup_lock
    }
    trap cleanup_guest EXIT

    ms_uuid() {
        edgelet ms inspect "edgelet.${name}" 2>/dev/null \
            | sed -n 's/^  "uuid": "\([^"]*\)".*/\1/p' | head -n1
    }

    wait_running() {
        local inspect
        for _ in $(seq 1 90); do
            inspect="$(edgelet ms inspect "edgelet.${name}" 2>/dev/null || true)"
            if echo "${inspect}" | grep -Eq '^  "state": "running"'; then
                return 0
            fi
            sleep 2
        done
        echo "workload ${name} did not reach running" >&2
        edgelet ms inspect "edgelet.${name}" >&2 || true
        return 1
    }

    holder_gone() {
        local pid="$1" state
        if ! kill -0 "${pid}" 2>/dev/null; then
            return 0
        fi
        state="$(awk '{print $3}' "/proc/${pid}/stat" 2>/dev/null || echo gone)"
        [[ "${state}" == "Z" || "${state}" == "gone" ]]
    }

    embed_hash_of() {
        "$1" version --verbose 2>/dev/null | sed -n 's/^  embed hash: //p' | head -1
    }

    ready_current_hash() {
        local cur fat
        cur="$(readlink -f "${disk}/data/current" 2>/dev/null || true)"
        fat="${cur}/bin/edgelet"
        [[ -n "${cur}" && -x "${fat}" ]] || return 0
        basename "${cur}"
    }

    start_lock() {
        local path="$1"
        python3 - "${path}" <<'PY' &
import fcntl, signal, sys, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
f = open(sys.argv[1], "a+")
fcntl.flock(f.fileno(), fcntl.LOCK_EX)
while True:
    time.sleep(3600)
PY
        lock_pid=$!
        # Drop the job so a later SIGKILL is not reported as a shell job death.
        disown "${lock_pid}" 2>/dev/null || true
        for _ in $(seq 1 50); do
            if python3 - "${path}" <<'PY'
import fcntl, sys
f = open(sys.argv[1], "a+")
try:
    fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit(0)
sys.exit(1)
PY
            then
                return 0
            fi
            sleep 0.1
        done
        fail "volume lock fixture did not take the lock"
    }

    # wait_new_owner waits until another container than OLD holds the lock.
    wait_new_owner() {
        local old="$1" now
        for _ in $(seq 1 90); do
            now="$(cat "${vol}/owner" 2>/dev/null || true)"
            if [[ -n "${now}" && "${now}" != "${old}" ]]; then
                return 0
            fi
            sleep 2
        done
        return 1
    }

    lock_is_free() {
        python3 - "$1" <<'PY'
import fcntl, sys
f = open(sys.argv[1], "a+")
try:
    fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit(1)
fcntl.flock(f.fileno(), fcntl.LOCK_UN)
sys.exit(0)
PY
    }

    assert_no_lock_loop() {
        local uuid="$1"
        if edgelet ms inspect "${uuid}" 2>/dev/null | grep -q 'Cannot lock file'; then
            fail "microservice inspect reports Cannot lock file"
        fi
        if command -v journalctl >/dev/null 2>&1; then
            if journalctl -u edgelet --since "10 min ago" --no-pager 2>/dev/null \
                | grep -q 'Cannot lock file'; then
                fail "journal reports Cannot lock file"
            fi
        fi
    }

    restart_edgelet() {
        if command -v systemctl >/dev/null 2>&1 && systemctl cat edgelet.service >/dev/null 2>&1; then
            systemctl restart edgelet
            return
        fi
        if command -v rc-service >/dev/null 2>&1; then
            rc-service edgelet restart
            return
        fi
        fail "no edgelet service to restart"
    }

    echo ">>> deploy private volume workload"
    local uuid vol marker lockfile
    uuid="$(ms_uuid || true)"
    if [[ -z "${uuid}" ]]; then
        cat >/tmp/volume-drain-hold.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: volume-drain-hold
spec:
  image: docker.io/library/alpine:3.19
  registry: 1
  container:
    hostNetworkMode: false
    isPrivileged: false
    commands:
      - /bin/sh
      - -c
      # Ignores SIGTERM and locks a file on the volume. The owner file changes
      # each time a new container gets the lock.
      - |
        trap '' TERM
        exec 9>>/data/service.lock
        flock 9
        cat /proc/sys/kernel/random/uuid > /data/owner
        while :; do sleep 5; done
    volumes:
      - hostDestination: volume-drain-data
        containerDestination: /data
        accessMode: rw
        type: volume
  schedule: 50
EOF
        edgelet deploy -f /tmp/volume-drain-hold.yaml >/dev/null
    fi
    wait_running || fail "workload did not reach running"
    uuid="$(ms_uuid || true)"
    [[ -n "${uuid}" ]] || fail "workload uuid is empty"

    vol="${disk}/volumes/data/${uuid}/volume-drain-data"
    [[ -d "${vol}" ]] || fail "private volume directory missing: ${vol}"
    marker="${vol}/marker"
    lockfile="${vol}/status"
    echo keep-volume-drain > "${marker}"
    : > "${lockfile}"

    echo ">>> a restart of edgelet leaves shim processes"
    local current newbin
    current="$(ready_current_hash)"
    newbin="$(embed_hash_of /usr/local/bin/edgelet)"
    [[ -n "${current}" && "${current}" == "${newbin}" ]] \
        || fail "ready current ${current} does not match installed embed hash ${newbin}"
    pgrep -f '[c]ontainerd-shim' > "${shim_file}" || fail "no shim processes while the workload is running"
    local shim
    restart_edgelet
    sleep 3
    while read -r shim; do
        [[ -n "${shim}" ]] || continue
        kill -0 "${shim}" 2>/dev/null || fail "shim ${shim} exited after the restart"
    done < "${shim_file}"
    wait_running || fail "workload not running after the restart"
    [[ -f "${marker}" ]] || fail "volume marker disappeared during the restart"

    echo ">>> exclusive lock on the private volume, then a direct drain"
    local owner
    wait_new_owner "" || fail "workload did not lock its volume"
    owner="$(cat "${vol}/owner")"
    start_lock "${lockfile}"
    local holder="${lock_pid}"
    if ! edgelet --quiet runtime drain --direct --timeout 90; then
        fail "drain did not verify"
    fi
    if ! holder_gone "${holder}"; then
        fail "lock holder ${holder} still running after drain"
    fi
    wait "${holder}" 2>/dev/null || true
    lock_pid=""
    lock_is_free "${lockfile}" || fail "exclusive lock still held after drain"
    [[ -d "${vol}" && -f "${marker}" ]] || fail "volume data was removed during drain"
    wait_new_owner "${owner}" || fail "the new container did not get its volume lock after the drain"
    wait_running || fail "workload did not return after drain"
    assert_no_lock_loop "${uuid}"

    if [[ -x /tmp/volume-drain-upgrade-bin && -f /tmp/volume-drain-install.sh ]]; then
        local upgrade_hash
        upgrade_hash="$(embed_hash_of /tmp/volume-drain-upgrade-bin)"
        if [[ -z "${upgrade_hash}" || "${upgrade_hash}" == "${current}" ]]; then
            echo ">>> upgrade binary embed hash matches current; skipping the upgrade"
        else
            echo ">>> upgrade --drain ${current} -> ${upgrade_hash} with /run noexec"
            local receipt="/var/backups/edgelet/install-receipt"
            local before_sha=""
            if [[ -f "${receipt}" ]]; then
                before_sha="$(sed -n 's/^binary_sha256=//p' "${receipt}" | head -n1)"
            fi
            if findmnt -n -o OPTIONS /run | tr ',' '\n' | grep -qx noexec; then
                echo ">>> /run is already noexec"
            else
                mount -o remount,noexec /run || fail "could not remount /run noexec"
                run_exec_restore=1
            fi
            findmnt -n -o OPTIONS /run | tr ',' '\n' | grep -qx noexec \
                || fail "/run is not mounted noexec"
            owner="$(cat "${vol}/owner")"
            bash /tmp/volume-drain-install.sh --upgrade --drain --airgap --bin-path=/tmp/volume-drain-upgrade-bin
            [[ -d "${vol}" && -f "${marker}" ]] || fail "volume data was removed during the upgrade"
            local after
            after="$(ready_current_hash)"
            [[ "${after}" == "${upgrade_hash}" ]] || fail "ready current ${after} != upgrade hash ${upgrade_hash}"
            local after_sha=""
            [[ -f "${receipt}" ]] || fail "install receipt missing after the upgrade"
            after_sha="$(sed -n 's/^binary_sha256=//p' "${receipt}" | head -n1)"
            [[ -n "${after_sha}" && "${after_sha}" != "${before_sha}" ]] \
                || fail "install receipt binary_sha256 did not change"
            uuid="$(ms_uuid || true)"
            [[ -n "${uuid}" ]] || fail "workload missing after the upgrade"
            vol="${disk}/volumes/data/${uuid}/volume-drain-data"
            wait_new_owner "${owner}" || fail "the new container did not get its volume lock after the upgrade"
            wait_running || fail "workload not running after the upgrade"
            assert_no_lock_loop "${uuid}"
        fi
    else
        echo ">>> upgrade not requested (pass --upgrade-bin to run it)"
    fi

    echo ">>> PASS: restart kept shims; drain released the volume lock"
    trap - EXIT
    cleanup_guest
}

if [[ "${GUEST}" -eq 1 ]]; then
    run_guest
    exit 0
fi

[[ -n "${VM_NAME}" ]] || fail "--vm-name is required, for example --vm-name=iofog-test"

command -v limactl >/dev/null || fail "limactl is required for --vm-name"
if ! limactl list 2>/dev/null | grep -q "${VM_NAME}"; then
    fail "Lima VM ${VM_NAME} is not running. Start it with ./test/embedded/vm-start.sh then re-run this script."
fi

echo ">>> staging install.sh into ${VM_NAME}"
limactl --tty=false shell "${VM_NAME}" -- sudo tee /tmp/volume-drain-install.sh >/dev/null < "${REPO_ROOT}/install.sh"
if [[ -n "${UPGRADE_BIN}" ]]; then
    [[ -f "${UPGRADE_BIN}" ]] || fail "upgrade binary not found: ${UPGRADE_BIN}"
    limactl copy "${UPGRADE_BIN}" "${VM_NAME}:/tmp/volume-drain-upgrade-bin"
    limactl --tty=false shell "${VM_NAME}" -- sudo chmod 755 /tmp/volume-drain-upgrade-bin
fi

limactl --tty=false shell "${VM_NAME}" -- sudo tee /tmp/volume-drain.sh >/dev/null < "${_script}"
limactl --tty=false shell "${VM_NAME}" -- sudo bash /tmp/volume-drain.sh --guest
