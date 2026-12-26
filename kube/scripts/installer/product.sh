# What the install and uninstall scripts of edgelet-kube share.

SERVICE=edgelet-kube
BIN_DIR=/usr/local/bin
PROGRAM=$BIN_DIR/edgelet-kube
ARGUMENTS=server
PACKAGE=package_file
LOG_FILE=/var/log/edgelet-kube.log
DATA_DIR=/var/lib/edgelet-kube
CONFIG_DIR=/etc/edgelet-kube
# The binary and the state of the cluster from before the last upgrade. They
# belong together: an older version may not read newer data.
BACKUP_DIR=$DATA_DIR/backup
BACKUP=$BACKUP_DIR/edgelet-kube
STATE=$BACKUP_DIR/cluster.backup
UNINSTALLER=$BIN_DIR/edgelet-kube-uninstall.sh
CLIENTS="kubectl ctr crictl"

require_root() {
	if [ -z "$ROOT" ] && [ "$(id -u)" -ne 0 ]; then die "run this script as root"; fi
}

# config_value NAME prints a setting of the config files. The last file wins.
config_value() {
	cat "$ROOT$CONFIG_DIR/config.yaml" "$ROOT$CONFIG_DIR"/config.yaml.d/*.yaml 2>/dev/null |
		sed -n "s/^$1:[[:space:]]*//p" | tail -n 1 |
		sed -e 's/[[:space:]]#.*//' -e 's/[[:space:]]*$//' -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'\$/\1/"
}

# our_link NAME: BIN_DIR/NAME is the link this installer makes.
our_link() { [ -L "$ROOT$BIN_DIR/$1" ] && [ "$(readlink "$ROOT$BIN_DIR/$1")" = "$PROGRAM" ]; }

# choose_init sets INIT from --init or from the init system that runs.
choose_init() {
	if [ -z "$INIT" ]; then INIT=$(detect_init); fi
	case $INIT in
	systemd | openrc | sysv | busybox | runit | s6 | unknown) ;;
	procd) die "OpenWrt (procd) is not supported. It keeps /var in memory, so the cluster would be lost at each reboot" ;;
	upstart) die "Upstart is not supported" ;;
	*) die "unknown init system: $INIT. Use systemd, openrc, sysv, busybox, runit, or s6" ;;
	esac
}
