# init-edgelet.sh — install linux init unit for edgelet (sourced by install.sh)

EDGELET_LIBEXEC="/usr/libexec/edgelet"
EDGELET_INIT_SHARE="/usr/share/edgelet/init"

init_packaging_root() {
    if [ -n "${EDGELET_INIT_DIR}" ] && [ -d "${EDGELET_INIT_DIR}" ]; then
        echo "${EDGELET_INIT_DIR}"
        return 0
    fi
    if [ -d "${SCRIPT_DIR}/packaging/init" ]; then
        echo "${SCRIPT_DIR}/packaging/init"
        return 0
    fi
    if [ -d "${EDGELET_INIT_SHARE}" ]; then
        echo "${EDGELET_INIT_SHARE}"
        return 0
    fi
    die "Init templates not found (packaging/init or ${EDGELET_INIT_SHARE})"
}

edgelet_shutdown_script() {
    if [ -f "${SCRIPT_DIR}/scripts/edgelet-shutdown" ]; then
        echo "${SCRIPT_DIR}/scripts/edgelet-shutdown"
        return 0
    fi
    if [ -f "${SHARE_DIR}/edgelet-shutdown" ]; then
        echo "${SHARE_DIR}/edgelet-shutdown"
        return 0
    fi
    die "Missing edgelet-shutdown helper (scripts/edgelet-shutdown)"
}

install_init_helpers() {
    _shutdown="$(edgelet_shutdown_script)"
    mkdir -p "${EDGELET_LIBEXEC}"
    install_file 755 "${_shutdown}" "${EDGELET_LIBEXEC}/edgelet-shutdown"
}

openrc_engine_need_line() {
    case "$1" in
        docker) printf '%s\n' '    need docker' ;;
        podman) printf '%s\n' '    need podman' ;;
        *)      printf '%s\n' '' ;;
    esac
}

apply_openrc_engine_deps() {
    _eng="$1"
    _dest="$2"
    _need="$(openrc_engine_need_line "${_eng}")"
    if [ -f "${_dest}" ]; then
        # shellcheck disable=SC2016
        awk -v need="${_need}" '
            /%%EDGELET_ENGINE_NEED%%/ {
                if (need != "") print need
                next
            }
            { print }
        ' "${_dest}" > "${_dest}.tmp" && mv "${_dest}.tmp" "${_dest}"
    fi
}

install_systemd_dropin() {
    _eng="$1"
    _root="$2"
    _dropdir="/etc/systemd/system/edgelet.service.d"
    mkdir -p "${_dropdir}"
    rm -f "${_dropdir}/docker.conf" "${_dropdir}/podman.conf" "${_dropdir}/edgelet.conf"
    case "${_eng}" in
        docker)
            install_file 644 "${_root}/systemd/edgelet.service.d/docker.conf" "${_dropdir}/docker.conf"
            ;;
        podman)
            install_file 644 "${_root}/systemd/edgelet.service.d/podman.conf" "${_dropdir}/podman.conf"
            ;;
    esac
}

install_rc_links() {
    for _level in 0 1 2 3 4 5 6; do
        case "$_level" in 0 | 1 | 6) _link=K01edgelet ;; *) _link=S99edgelet ;; esac
        for _dir in "/etc/rc${_level}.d" "/etc/rc.d/rc${_level}.d"; do
            [ ! -d "$_dir" ] || ln -sfn /etc/init.d/edgelet "${_dir}/${_link}"
        done
    done
}

# check_service_started fails the installation when no daemon runs.
check_service_started() {
    # Without a running init system, for example in an image build, nothing starts.
    [ -n "$(running_init)" ] || return 0
    _waited=0
    while [ -z "$(daemon_pids)" ]; do
        [ "$_waited" -lt 15 ] || die "The edgelet service is installed, but Edgelet does not run. See /var/log/edgelet and the log of the init system."
        sleep 1
        _waited=$((_waited + 1))
    done
}

install_init_unit() {
    _init="$1"
    _eng="$2"
    _root="$(init_packaging_root)"
    mkdir -p /var/log/edgelet
    install_init_helpers
    retire_containerd_service "${_init}"

    case "${_init}" in
        systemd)
            _unit="${_root}/systemd/edgelet.service"
            [ -f "$_unit" ] || die "Missing ${_unit}"
            mkdir -p /etc/cni/net.d /run/edgelet /run/containerd
            chmod 755 /run/edgelet /run/containerd 2>/dev/null || true
            install_file 644 "$_unit" /etc/systemd/system/edgelet.service
            install_systemd_dropin "${_eng}" "${_root}"
            systemctl daemon-reload
            systemctl enable edgelet
            systemctl stop edgelet 2>/dev/null || true
            systemctl reset-failed edgelet 2>/dev/null || true
            systemctl start edgelet
            info "systemd unit edgelet.service installed (engine=${_eng} drop-in)."
            ;;
        openrc)
            install_file 755 "${_root}/openrc/edgelet.init" /etc/init.d/edgelet
            apply_openrc_engine_deps "${_eng}" /etc/init.d/edgelet
            chmod 755 /etc/init.d/edgelet
            if [ -f "${_root}/openrc/edgelet-cgroup-prep.init" ]; then
                install_file 755 "${_root}/openrc/edgelet-cgroup-prep.init" /etc/init.d/edgelet-cgroup-prep
                rc-update add edgelet-cgroup-prep sysinit 2>/dev/null || true
            fi
            rc-update add edgelet default 2>/dev/null || true
            rc-service edgelet restart 2>/dev/null || rc-service edgelet start
            info "OpenRC service edgelet installed (engine=${_eng})."
            ;;
        procd)
            install_file 755 "${_root}/procd/edgelet" /etc/init.d/edgelet
            /etc/init.d/edgelet enable 2>/dev/null || true
            /etc/init.d/edgelet stop 2>/dev/null || true
            /etc/init.d/edgelet start
            info "procd init script edgelet installed (engine=${_eng})."
            ;;
        sysvinit)
            install_file 755 "${_root}/sysvinit/edgelet.init" /etc/init.d/edgelet
            if command -v update-rc.d >/dev/null 2>&1; then
                update-rc.d edgelet defaults 2>/dev/null || true
            elif command -v chkconfig >/dev/null 2>&1; then
                chkconfig --add edgelet 2>/dev/null || true
            else
                install_rc_links
            fi
            # The earlier script left this file. "edgelet shutdown" would wait for it.
            rm -f /var/run/edgelet.pid
            /etc/init.d/edgelet restart
            info "SysV init script edgelet installed."
            ;;
        busybox)
            # rcS starts the scripts whose names start with S.
            install_file 755 "${_root}/sysvinit/edgelet.init" /etc/init.d/S99edgelet
            # Earlier installers left these files, as on SysV init.
            rm -f /etc/init.d/edgelet /var/run/edgelet.pid
            /etc/init.d/S99edgelet restart
            info "BusyBox init script S99edgelet installed."
            ;;
        upstart)
            install_file 644 "${_root}/upstart/edgelet.conf" /etc/init/edgelet.conf
            initctl reload-configuration 2>/dev/null || true
            initctl restart edgelet 2>/dev/null || initctl start edgelet
            info "Upstart job edgelet installed."
            ;;
        s6)
            _live=$(s6_live)
            for _dest in "${_live}/edgelet" "${S6_BOOT}/edgelet"; do
                # Only s6-linux-init has the second directory.
                [ "$_dest" = "${_live}/edgelet" ] || [ -d "$S6_BOOT" ] || continue
                mkdir -p "${_dest}"
                install_file 755 "${_root}/s6/run" "${_dest}/run"
                install_file 755 "${_root}/s6/finish" "${_dest}/finish"
            done
            rm -rf /etc/s6/edgelet
            if [ -d "${_live}/edgelet/supervise" ]; then
                s6-svc -u "${_live}/edgelet"
            else
                s6-svscanctl -a "${_live}" 2>/dev/null || true
            fi
            info "s6 service installed under ${_live}/edgelet."
            if [ ! -d "$S6_BOOT" ]; then
                case "${_live}" in
                    /run/* | /var/run/* | /tmp/*)
                        info "WARNING: ${_live} is in memory. Add edgelet to the services that your system starts at boot."
                        ;;
                esac
            fi
            ;;
        runit)
            mkdir -p /etc/runit/edgelet
            install_file 755 "${_root}/runit/run" /etc/runit/edgelet/run
            mkdir -p /etc/runit/edgelet/control
            install_file 755 "${_root}/runit/control-t" /etc/runit/edgelet/control/t
            if [ -f "${_root}/runit/finish" ]; then
                install_file 755 "${_root}/runit/finish" /etc/runit/edgelet/finish
            fi
            _live=$(runit_live)
            mkdir -p "${_live}"
            # runsvdir looks for new services every 5 s and starts them.
            ln -sfn /etc/runit/edgelet "${_live}/edgelet"
            [ ! -d /etc/runit/edgelet/supervise ] || sv up "${_live}/edgelet" >/dev/null 2>&1 || true
            info "runit service installed under /etc/runit/edgelet."
            ;;
        *)
            die "No supported init system detected (${_init}). Use systemd, procd, openrc, sysvinit, busybox, upstart, s6, or runit."
            ;;
    esac
    check_service_started
}
