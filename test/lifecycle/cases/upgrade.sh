#!/usr/bin/env bash
# shellcheck shell=bash
# Upgrade from each release in FROM_VERSIONS, rollback to it, upgrade again, and an upgrade
# between two installs of the new build. Sourced by run-all.sh.

NEW_SUM="$(node_run "sha256sum < ${LC_STAGE}/new/edgelet")"

upgrade_new() {
    node_install new "--upgrade --version=$1"
}

# upgrade_with_failing_drain — the build under test, but its drain always fails.
upgrade_with_failing_drain() {
    node_run "mkdir -p ${LC_STAGE}/no-drain
        cp ${LC_STAGE}/new/install.sh ${LC_STAGE}/no-drain/
        cat > ${LC_STAGE}/no-drain/edgelet <<'WRAPPER'
#!/bin/sh
case \"\$*\" in *'runtime drain'*) exit 1 ;; esac
exec ${LC_STAGE}/new/edgelet \"\$@\"
WRAPPER
        chmod 755 ${LC_STAGE}/no-drain/edgelet"
    node_install no-drain "--upgrade --version=lifecycle-no-drain"
}

check_new_installed() {
    check "the new build is installed" "[ \"\$(sha256sum < /usr/local/bin/edgelet)\" = '${NEW_SUM}' ]"
    check "one service, without edgelet-containerd" "! second_service"
}

for _from in ${FROM_VERSIONS//,/ }; do
    log_step "Upgrade from ${_from}, rollback, and upgrade again"
    node_stage_release "${_from}"
    node_reset "${_from}"

    OLD_SUM="$(node_run "sha256sum < /usr/local/bin/edgelet")"
    OLD_SERVICES="$(node_run "if second_service; then echo two; else echo one; fi")"
    # Versions that can hand over keep microservices running. Others stop them first.
    HANDOVER="$(node_run "edgelet version --verbose | grep -q 'workload handover: yes' && echo yes || echo no")"
    log_info "${_from}: services=${OLD_SERVICES} handover=${HANDOVER}"
    if [[ "${HANDOVER}" == yes ]]; then
        AFTER=('1/0 1/0' '1/0 1/0' '1/0 1/0')
    else
        AFTER=('2/1 2/1' '3/2 3/2' '4/3 4/3')
    fi
    BEFORE="$(node_processes)"

    if [[ "${HANDOVER}" != yes ]]; then
        _out="$(upgrade_with_failing_drain 2>&1)" && _out="the upgrade succeeded: ${_out}"
        assert_ok "an upgrade whose drain fails replaces nothing" grep -q 'nothing was changed' <<< "${_out}"
        check "${_from} is still installed" "[ \"\$(sha256sum < /usr/local/bin/edgelet)\" = '${OLD_SUM}' ]"
        assert_ok "Edgelet and the microservices run after the failed upgrade" node_wait_running
        check_same_processes "the failed upgrade keeps the same processes" "${BEFORE}"
        check_counts "the failed upgrade stops no microservice" '1/0 1/0'
    fi

    assert_ok_verbose "upgrade ${_from} to the new build" upgrade_new lifecycle-new
    assert_ok "microservices run after the upgrade" node_wait_running
    check_new_installed
    check_counts "each microservice started ${AFTER[0]%%/*} time(s) in total" "${AFTER[0]}"
    check_single_containers
    [[ "${HANDOVER}" != yes ]] || check_same_processes "the upgrade keeps the same processes" "${BEFORE}"

    assert_ok_verbose "rollback to ${_from}" node_run "sh ${LC_STAGE}/new/install.sh --rollback"
    assert_ok "microservices run after the rollback" node_wait_running
    check "${_from} is installed again" "[ \"\$(sha256sum < /usr/local/bin/edgelet)\" = '${OLD_SUM}' ]"
    if [[ "${OLD_SERVICES}" == two ]]; then
        check "the second service is back" "second_service"
    else
        check "still one service" "! second_service"
    fi
    check_counts "each microservice started ${AFTER[1]%%/*} time(s) in total" "${AFTER[1]}"
    check_single_containers
    [[ "${HANDOVER}" != yes ]] || check_same_processes "the rollback keeps the same processes" "${BEFORE}"

    assert_ok_verbose "upgrade ${_from} to the new build again" upgrade_new lifecycle-new
    assert_ok "microservices run after the second upgrade" node_wait_running
    check_new_installed
    check_counts "each microservice started ${AFTER[2]%%/*} time(s) in total" "${AFTER[2]}"
    check_single_containers
done

log_step "Upgrade between two installs of the new build"
node_reset new
BEFORE="$(node_processes)"
assert_ok_verbose "upgrade without --drain" upgrade_new lifecycle-new-2
assert_ok "microservices run after the upgrade" node_wait_running
check_same_processes "the upgrade keeps the same processes" "${BEFORE}"
check_counts "no microservice was stopped" '1/0 1/0'
assert_ok_verbose "upgrade with --drain" upgrade_new "lifecycle-new-3 --drain"
assert_ok "microservices run after the upgrade with --drain" node_wait_running
check_counts "each microservice stopped and started once" '2/1 2/1'
check_single_containers
