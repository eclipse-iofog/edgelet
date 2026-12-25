#!/bin/sh
# Stop and remove edgelet-kube.
#
#   sudo edgelet-kube-uninstall.sh                 keep the cluster data
#   sudo edgelet-kube-uninstall.sh --remove-data   delete it as well
#
# After a failure, run it again. It continues where it ended.
set -eu

# BEGIN FILES
# A release has the content of these files here. See scripts/pack-installer.sh.
SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
package_file() { cat "$SCRIPT_DIR/../packaging/$1"; }
. "$SCRIPT_DIR/installer/service-lib.sh"
. "$SCRIPT_DIR/installer/product.sh"
# END FILES

usage() {
	cat <<EOF
Usage: edgelet-kube-uninstall.sh [options]

Stops all pods and removes edgelet-kube from this host.

  --remove-data   Also delete $DATA_DIR and $CONFIG_DIR: the
                  cluster database, the certificates, the settings, and every
                  volume of the local-path storage class. A path that the
                  settings move elsewhere is named and kept.
  --init=NAME     systemd, openrc, sysv, busybox, runit, or s6.
                  Default: the init system that runs.
  --help, -h      Show this help.
EOF
}

INIT='' REMOVE_DATA=0
for option in "$@"; do
	case $option in
	--remove-data) REMOVE_DATA=1 ;;
	--init=?*) INIT=${option#*=} ;;
	--help | -h)
		usage
		exit 0
		;;
	*) die "unknown option: $option" ;;
	esac
done

remove_data() {
	# The kernel lists mounts without symbolic links.
	real=$(cd -P -- "$ROOT$DATA_DIR" 2>/dev/null && pwd -P) || real=$ROOT$DATA_DIR
	if [ "$real" = / ]; then die "$DATA_DIR is a link to /"; fi
	if awk -v dir="$real/" 'index($2, dir) == 1 { found = 1 } END { exit !found }' /proc/mounts; then
		die "something is still mounted below $DATA_DIR. Unmount it and run this script again"
	fi
	for name in data-dir default-local-storage-path log write-kubeconfig; do
		path=$(config_value "$name")
		case $path/ in
		/ | "$DATA_DIR"/* | "$CONFIG_DIR"/* | "$LOG_FILE"/) ;;
		*) if [ -e "$ROOT$path" ]; then say "Kept $path, the $name of the settings. Delete it yourself if you do not need it"; fi ;;
		esac
	done
	say "Deleting $DATA_DIR and $CONFIG_DIR, volumes included"
	# The directory stays when it is a mount point itself.
	rm -rf "${real:?}" 2>/dev/null || true
	if [ -n "$(ls -A "$real" 2>/dev/null)" ]; then die "could not delete everything in $DATA_DIR"; fi
	if [ -L "$ROOT$DATA_DIR" ]; then rm -f "$ROOT${DATA_DIR:?}"; fi
	rm -rf "$ROOT${CONFIG_DIR:?}"
	rm -f "$ROOT${LOG_FILE:?}" "$ROOT${LOG_FILE:?}".[0-9]
}

require_root
choose_init
if [ "$INIT" != unknown ]; then
	say "Stopping the service"
	service_stop "$INIT" || die "the server does not stop. Its process id is $(server_pids)"
elif [ -n "$(server_pids)" ]; then
	die "stop the server first. Its process id is $(server_pids)"
fi
# Without the binary, an earlier run got past this step.
if [ -x "$ROOT$PROGRAM" ]; then
	say "Stopping the pods and removing what they left"
	"$ROOT$PROGRAM" cleanup || die "the cleanup did not finish. Run this script again"
fi
if [ -e "$ROOT/sys/fs/selinux/enforce" ] && [ -x "$ROOT$PROGRAM" ]; then
	"$ROOT$PROGRAM" selinux remove || say "Could not remove the SELinux policy module. Do it with: semodule -r edgelet-kube"
fi
# Systemd keeps the groups of the pods until it is told to stop them. Another
# kubelet uses the same name, so a group with a process stays.
pod_groups=/sys/fs/cgroup/kubepods.slice
if [ "$INIT" = systemd ] && [ -d "$pod_groups" ] && [ -z "$(find "$pod_groups" -name cgroup.procs -exec cat {} + 2>/dev/null)" ]; then
	systemctl stop kubepods.slice || true
fi
if [ "$INIT" != unknown ]; then
	say "Removing the service"
	service_remove "$INIT"
fi
for name in $CLIENTS; do
	if our_link "$name"; then rm -f "$ROOT${BIN_DIR:?}/$name"; fi
done
rm -f "$ROOT${PROGRAM:?}" "$ROOT${BACKUP:?}"
if [ "$REMOVE_DATA" -eq 1 ]; then
	remove_data
else
	# The programs the binary extracted. The next install extracts them again.
	rm -rf "$ROOT${DATA_DIR:?}/data" "$ROOT${DATA_DIR:?}/backup"
	if [ -d "$ROOT$DATA_DIR" ]; then
		say "Kept $DATA_DIR and $CONFIG_DIR with the cluster data and the settings"
		if [ -f "$ROOT$LOG_FILE" ]; then say "Kept the log $LOG_FILE"; fi
	fi
fi
rm -f "$ROOT${UNINSTALLER:?}"
say "edgelet-kube is removed"
