# Service functions for the install and uninstall scripts. Plain POSIX shell.
# The caller sets:
#   SERVICE    service name
#   PROGRAM    the installed program
#   ARGUMENTS  its arguments in the service files
#   PACKAGE    a function that prints a file of packaging/, such as openrc/NAME
#   LOG_FILE   the log without systemd
# ROOT is a prefix for the paths, with systemd only. The script tests set it.
# Every removal uses ${NAME:?}, which ends the script when NAME is empty.

ROOT=${ROOT:-}
# A stop takes up to 40 s, and the service manager then kills the server.
SERVICE_WAIT=50

die() {
	echo "ERROR: $1" >&2
	exit 1
}

say() { echo "$1"; }

# command_line PID prints the arguments of a process with one space after each.
command_line() { tr '\0' ' ' 2>/dev/null <"/proc/$1/cmdline"; }

# on_host PROC: the process does not run in a container. /proc shows those too.
on_host() {
	_own=$(readlink /proc/self/ns/pid 2>/dev/null) || return 0
	[ "$(readlink "$1/ns/pid" 2>/dev/null)" = "$_own" ]
}

# host_process PID NAME: the process has this name and is not in a container.
# A pod can bring its own supervisor, for example s6. With hostPID it shares
# the process namespace of the host, but not the mounts.
host_process() {
	[ "$(cat "/proc/$1/comm" 2>/dev/null)" = "$2" ] && on_host "/proc/$1" &&
		[ "$(readlink "/proc/$1/ns/mnt" 2>/dev/null)" = "$(readlink /proc/self/ns/mnt 2>/dev/null)" ]
}

# supervisor_runs NAME: a supervisor such as s6-svscan runs on this host.
supervisor_runs() {
	for _proc in /proc/[0-9]*; do
		if host_process "${_proc#/proc/}" "$1"; then return 0; fi
	done
	return 1
}

# supervised_dir NAME prints the directory a supervisor such as runsvdir serves.
supervised_dir() {
	for _proc in /proc/[0-9]*; do
		if host_process "${_proc#/proc/}" "$1"; then
			for _word in $(command_line "${_proc#/proc/}"); do
				case $_word in
				/*/*) if [ "${_word##*/}" != "$1" ] && [ -d "$_word" ]; then
					echo "$_word"
					return 0
				fi ;;
				esac
			done
		fi
	done
	return 1
}

# process_named NAME: a process with this name runs outside of containers.
process_named() {
	for _proc in /proc/[0-9]*; do
		if [ "$(cat "$_proc/comm" 2>/dev/null)" = "$1" ] && on_host "$_proc"; then return 0; fi
	done
	return 1
}

# detect_init prints the init system that runs, not one that is only installed.
detect_init() {
	_first=$(cat /proc/1/comm 2>/dev/null)
	_exe=$(readlink /proc/1/exe 2>/dev/null) || _exe=''
	if [ -d /run/systemd/system ]; then
		echo systemd
	elif [ "$_first" = procd ]; then
		echo procd
	elif [ -d /run/openrc ]; then
		echo openrc
	elif [ "$_first" = s6-svscan ] || { [ "$_first" != runit ] && supervisor_runs s6-svscan; }; then
		echo s6
	elif [ "$_first" = runit ] || supervisor_runs runsvdir; then
		echo runit
	elif [ -d /etc/init.d ]; then
		case $_first:$_exe in
		*:*/busybox*) echo busybox ;;
		init:*) if [ -x /sbin/initctl ] && /sbin/initctl version 2>/dev/null | grep -q upstart; then
			echo upstart
		else
			echo sysv
		fi ;;
		*) echo unknown ;;
		esac
	else
		echo unknown
	fi
}

# server_pids prints the processes of the server. Its containerd child has
# another first argument.
server_pids() {
	for _proc in /proc/[0-9]*; do
		case $(command_line "${_proc#/proc/}") in
		"$ROOT$PROGRAM $ARGUMENTS "*) if on_host "$_proc"; then echo "${_proc#/proc/}"; fi ;;
		esac
	done
}

wait_server_end() {
	_waited=0
	while [ -n "$(server_pids)" ]; do
		if [ "$_waited" -ge "$SERVICE_WAIT" ]; then return 1; fi
		sleep 1
		_waited=$((_waited + 1))
	done
}

# put FILE MODE PATH writes one file of packaging/ to PATH.
put() {
	mkdir -p "$ROOT${3%/*}"
	"$PACKAGE" "$1" >"$ROOT$3.new" || die "the installer has no file $1"
	chmod "$2" "$ROOT$3.new"
	mv -f "$ROOT$3.new" "$ROOT$3"
}

# Directories of the supervision tools. They depend on the distribution, so a
# running supervisor is asked first.
runit_live() { supervised_dir runsvdir || echo /etc/service; }
runit_store() { if [ -d /etc/runit/sv ]; then echo /etc/runit/sv; else echo /etc/sv; fi; }
s6_live() { supervised_dir s6-svscan || echo /run/service; }
# s6-linux-init copies this directory to the live one at each boot.
S6_BOOT=/etc/s6-linux-init/current/run-image/service

s6_files() {
	put s6/run 0755 "$1/run"
	put s6/finish 0755 "$1/finish"
}

link_level() {
	for _dir in /etc/rc$1.d /etc/rc.d/rc$1.d; do
		if [ -d "$ROOT$_dir" ]; then ln -sfn "/etc/init.d/$SERVICE" "$ROOT$_dir/$2$SERVICE"; fi
	done
}

# service_install INIT writes the service files and enables the service at boot.
service_install() {
	case $1 in
	systemd)
		put "systemd/$SERVICE.service" 0644 "/etc/systemd/system/$SERVICE.service"
		systemctl daemon-reload
		systemctl enable "$SERVICE.service"
		;;
	openrc)
		put "openrc/$SERVICE" 0755 "/etc/init.d/$SERVICE"
		rc-update add "$SERVICE" default
		;;
	sysv)
		put "sysv/$SERVICE" 0755 "/etc/init.d/$SERVICE"
		if command -v update-rc.d >/dev/null 2>&1; then
			update-rc.d "$SERVICE" defaults
		elif command -v chkconfig >/dev/null 2>&1; then
			chkconfig --add "$SERVICE"
		else
			for _level in 2 3 4 5; do link_level "$_level" S99; done
			for _level in 0 1 6; do link_level "$_level" K01; done
		fi
		;;
	busybox) put "sysv/$SERVICE" 0755 "/etc/init.d/S99$SERVICE" ;;
	runit)
		_store=$(runit_store)/$SERVICE
		put runit/run 0755 "$_store/run"
		put runit/finish 0755 "$_store/finish"
		;;
	s6)
		_live=$(s6_live)
		s6_files "$_live/$SERVICE"
		if [ -d "$ROOT$S6_BOOT" ]; then
			s6_files "$S6_BOOT/$SERVICE"
		else
			case $_live in
			/run/* | /tmp/* | /dev/*) say "WARNING: $_live is in memory. Add $_live/$SERVICE to the services your system starts at boot." ;;
			esac
		fi
		;;
	esac
}

# service_start INIT starts the service. A service that runs is restarted. The
# old server has ended when it returns.
service_start() {
	_running=$(server_pids)
	case $1 in
	systemd) systemctl restart "$SERVICE.service" ;;
	openrc) if [ -n "$_running" ]; then rc-service "$SERVICE" restart; else rc-service "$SERVICE" start; fi ;;
	sysv) "/etc/init.d/$SERVICE" restart ;;
	busybox) "/etc/init.d/S99$SERVICE" restart ;;
	runit)
		_live=$(runit_live)
		if [ -e "$_live/$SERVICE" ]; then
			sv -w "$SERVICE_WAIT" restart "$_live/$SERVICE"
		else
			# runsvdir looks for new services every 5 s and starts them.
			ln -sfn "$(runit_store)/$SERVICE" "$_live/$SERVICE"
		fi
		;;
	s6)
		_live=$(s6_live)
		if [ -d "$_live/$SERVICE/supervise" ]; then
			s6-svc -u "$_live/$SERVICE"
			if [ -n "$_running" ]; then s6-svc -r "$_live/$SERVICE"; fi
		else
			s6-svscanctl -a "$_live"
		fi
		;;
	esac
	# Not every service manager waits for the end of the old server.
	_waited=0
	for _pid in $_running; do
		while [ -d "/proc/$_pid" ] && [ "$_waited" -lt "$SERVICE_WAIT" ]; do
			sleep 1
			_waited=$((_waited + 1))
		done
	done
}

# service_stop INIT stops the service and returns when the server has ended.
# Pods keep running. A service that does not run is no error.
service_stop() {
	case $1 in
	systemd) systemctl stop "$SERVICE.service" 2>/dev/null ;;
	openrc) if [ -x "/etc/init.d/$SERVICE" ]; then rc-service "$SERVICE" stop; fi ;;
	sysv) if [ -x "/etc/init.d/$SERVICE" ]; then "/etc/init.d/$SERVICE" stop; fi ;;
	busybox) if [ -x "/etc/init.d/S99$SERVICE" ]; then "/etc/init.d/S99$SERVICE" stop; fi ;;
	runit)
		_live=$(runit_live)
		if [ -d "$_live/$SERVICE/supervise" ]; then sv -w "$SERVICE_WAIT" down "$_live/$SERVICE"; fi
		;;
	s6)
		_live=$(s6_live)
		if [ -d "$_live/$SERVICE/supervise" ]; then s6-svc -d "$_live/$SERVICE"; fi
		;;
	esac || true
	wait_server_end
}

# service_remove INIT removes the service files of a stopped service.
service_remove() {
	case $1 in
	systemd)
		if [ -e "$ROOT/etc/systemd/system/$SERVICE.service" ]; then
			systemctl disable "$SERVICE.service"
			rm -f "$ROOT/etc/systemd/system/${SERVICE:?}.service"
			systemctl daemon-reload
			systemctl reset-failed "$SERVICE.service" 2>/dev/null || true
		fi
		;;
	openrc)
		if [ -e "/etc/init.d/$SERVICE" ]; then
			rc-update -a del "$SERVICE" >/dev/null 2>&1 || true
			rm -f "/etc/init.d/${SERVICE:?}"
			rmdir "/sys/fs/cgroup/openrc.${SERVICE:?}" 2>/dev/null || true
		fi
		;;
	sysv)
		if command -v chkconfig >/dev/null 2>&1 && [ -e "/etc/init.d/$SERVICE" ]; then chkconfig --del "$SERVICE" || true; fi
		rm -f "/etc/init.d/${SERVICE:?}"
		if command -v update-rc.d >/dev/null 2>&1; then update-rc.d "$SERVICE" remove >/dev/null 2>&1 || true; fi
		for _dir in /etc/rc[0-6].d /etc/rc.d/rc[0-6].d; do
			rm -f "${_dir:?}/S99${SERVICE:?}" "${_dir:?}/K01${SERVICE:?}"
		done
		;;
	busybox) rm -f "/etc/init.d/S99${SERVICE:?}" ;;
	runit)
		_live=$(runit_live)
		_store=$(runit_store)/$SERVICE
		if [ -d "$_store/supervise" ]; then sv exit "$_live/$SERVICE" >/dev/null 2>&1 || true; fi
		rm -f "${_live:?}/${SERVICE:?}"
		remove_supervised "$_store"
		;;
	s6)
		_live=$(s6_live)
		if [ -d "$S6_BOOT/$SERVICE" ]; then remove_supervised "$S6_BOOT/$SERVICE"; fi
		if [ -d "$_live/$SERVICE" ]; then
			# A name with a dot is no service. The scan then ends its supervisor.
			mv "$_live/$SERVICE" "$_live/.$SERVICE-removed"
			s6-svscanctl -an "$_live" || true
		fi
		if [ -d "$_live/.$SERVICE-removed" ]; then remove_supervised "$_live/.$SERVICE-removed"; fi
		;;
	esac
}

# remove_supervised DIR removes a service directory. Its supervisor can still
# write there for a moment.
remove_supervised() {
	for _try in 1 2 3 4 5 6 7 8 9 10; do
		if rm -rf "${1:?}" 2>/dev/null && [ ! -e "$1" ]; then return 0; fi
		sleep 1
	done
	die "could not remove $1"
}

# service_log INIT prints the last lines of the service log.
service_log() {
	if [ "$1" = systemd ]; then
		journalctl -u "$SERVICE.service" -n 20 --no-pager 2>/dev/null || true
	else
		tail -n 20 "$ROOT$LOG_FILE" 2>/dev/null || true
	fi
}
