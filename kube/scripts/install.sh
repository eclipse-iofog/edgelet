#!/bin/sh
# Install or upgrade edgelet-kube, a single-node Kubernetes.
#
#   sudo sh install.sh                          newest release
#   sudo sh install.sh --version=TAG            one release
#   sudo sh install.sh --bin-path=FILE          a binary on this host
#   sudo sh install.sh --rollback               undo the last upgrade
#
# Runs with systemd, OpenRC, SysV init, BusyBox init, runit, and s6.
# A second run is an upgrade. Pods keep running, and the data in
# /var/lib/edgelet-kube and the settings in /etc/edgelet-kube are kept. The
# old binary and a backup of the cluster are kept for --rollback.
set -eu

# BEGIN FILES
# A release has the content of these files here. See scripts/pack-installer.sh.
SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
package_file() { cat "$SCRIPT_DIR/../packaging/$1"; }
uninstall_script() { sh "$SCRIPT_DIR/pack-installer.sh" --print uninstall.sh; }
. "$SCRIPT_DIR/installer/service-lib.sh"
. "$SCRIPT_DIR/installer/product.sh"
# END FILES

REPO=${EDGELET_KUBE_GITHUB_REPO:-eclipse-iofog/edgelet}
GITHUB=https://github.com/$REPO/releases/download
GITHUB_API=https://api.github.com/repos/$REPO/releases
READY_WAIT=120

usage() {
	cat <<EOF
Usage: install.sh [options]

Installs edgelet-kube and starts it. A second run is an upgrade.

  --version=TAG     Release to install, such as edgelet-kube-v1.37.2+edgelet1.
                    Default: the newest release.
  --bin-path=FILE   Install this binary. Nothing is downloaded.
  --images=FILE     Image archive for a node without internet access.
  --init=NAME       systemd, openrc, sysv, busybox, runit, or s6.
                    Default: the init system that runs.
  --no-start        Install only. A running server is not restarted.
  --no-backup       Upgrade without a backup. --rollback is then not possible.
  --rollback        Go back to the version before the last upgrade, with the
                    cluster as it was then. Later changes are lost, and all
                    pods restart. Volumes stay as they are.
  --help, -h        Show this help.
EOF
}

VERSION='' BIN_PATH='' IMAGES='' INIT='' START=1 SAVE=1 ROLLBACK=0
value() {
	case $1 in
	*=?*) echo "${1#*=}" ;;
	*) die "${1%%=*} requires a value" ;;
	esac
}
for option in "$@"; do
	case $option in
	--version | --version=*) VERSION=$(value "$option") || exit 1 ;;
	--bin-path | --bin-path=*) BIN_PATH=$(value "$option") || exit 1 ;;
	--images | --images=*) IMAGES=$(value "$option") || exit 1 ;;
	--init | --init=*) INIT=$(value "$option") || exit 1 ;;
	--no-start) START=0 ;;
	--no-backup) SAVE=0 ;;
	--rollback) ROLLBACK=1 ;;
	--help | -h)
		usage
		exit 0
		;;
	*) die "unknown option: $option" ;;
	esac
done
if [ -n "$VERSION" ] && [ -n "$BIN_PATH" ]; then die "use --version or --bin-path, not both"; fi
if [ "$ROLLBACK" -eq 1 ] && [ "$VERSION$BIN_PATH$IMAGES$START$SAVE" != 11 ]; then
	die "--rollback works with --init only"
fi

# setting TEXT: a config file has a line with TEXT that is not a comment.
setting() {
	cat "$ROOT$CONFIG_DIR/config.yaml" "$ROOT$CONFIG_DIR"/config.yaml.d/*.yaml 2>/dev/null | grep -v '^[[:space:]]*#' | grep -q -- "$1"
}

# port_used HEX: a process listens on this TCP port.
port_used() {
	cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk -v port=":$1" '$4 == "0A" && substr($2, length($2) - 4) == port { found = 1 } END { exit !found }'
}

check_cgroups() {
	type=$(awk '$2 == "/sys/fs/cgroup" { type = $3 } END { print type }' /proc/mounts)
	if [ "$type" = cgroup2 ]; then return 0; fi
	if setting 'fail-cgroupv1=false'; then
		say "WARNING: cgroup v2 is not mounted. Continuing, because the settings have fail-cgroupv1=false."
		return 0
	fi
	fix='Mount cgroup v2 there at boot, and no cgroup v1'
	if [ "$INIT" = openrc ]; then
		# The service starts the cgroups service of OpenRC first.
		if [ -z "$type" ]; then return 0; fi
		fix='Set rc_cgroup_mode="unified" in /etc/rc.conf and reboot'
	fi
	die "cgroup v2 is not mounted at /sys/fs/cgroup. Kubernetes needs it. $fix"
}

# has_module NAME: the running kernel has this module, loaded, built in, or as a
# file. $modules is its directory.
has_module() {
	if [ -d "$ROOT/sys/module/$1" ] || grep -q "/$1\.ko" "$modules/modules.builtin"; then return 0; fi
	[ -n "$(find "$modules/" -name "$1.ko*" | head -n 1)" ]
}

# check_bridge_module stops when the server could not load br_netfilter. Some
# distributions have it in a package that a small image leaves out.
check_bridge_module() {
	case $(config_value protect-kernel-defaults) in
	true | True | TRUE) return 0 ;;
	esac
	kernel=$(uname -r)
	modules=$ROOT/lib/modules/$kernel
	# Without the list of the modules in the kernel, only the server can tell.
	if [ -e "$ROOT/proc/sys/net/bridge/bridge-nf-call-iptables" ] || [ ! -e "$modules/modules.builtin" ]; then return 0; fi
	if has_module br_netfilter; then return 0; fi
	fix="Install the package of your distribution that has it for this kernel"
	case $kernel in
	*uek*) ;;
	*.el[0-9]*) fix="Install it with: dnf install kernel-modules-extra-$kernel. If that package is not available, update the kernel, reboot, and try again" ;;
	esac
	die "the kernel module br_netfilter is missing for the running kernel $kernel. The pod network needs it. $fix"
}

check_other_kubernetes() {
	for process in kubelet k3s k3s-server k3s-agent rke2 k0s kubelite kubesolo; do
		if process_named "$process"; then die "another Kubernetes runs on this host: $process"; fi
	done
	if [ -e /sys/class/net/cni0 ] && [ ! -d "$DATA_DIR" ]; then
		die "the network interface cni0 exists. Another Kubernetes uses it, or left it behind"
	fi
	if port_used 192B && ! setting '^https-listen-port'; then
		die "port 6443 is in use. Set https-listen-port in $CONFIG_DIR/config.yaml to use another one"
	fi
	if port_used 280A; then die "port 10250 is in use. kubelet needs it"; fi
}

# selinux_host: the host runs SELinux, and the settings do not turn it off here.
selinux_host() {
	if [ ! -e "$ROOT/sys/fs/selinux/enforce" ]; then return 1; fi
	case $(config_value selinux) in
	false | False | FALSE) return 1 ;;
	esac
}

# selinux_required: the server does not start here without our policy.
selinux_required() {
	if [ "$(cat "$ROOT/sys/fs/selinux/enforce")" = 1 ]; then return 0; fi
	case $(config_value selinux) in
	true | True | TRUE) return 0 ;;
	esac
	return 1
}

# prepare_selinux installs the container policy of the distribution. Ours is a
# small addition to it. A permissive host gets it as well, so that it can
# enforce later, but it also runs pods without it.
prepare_selinux() {
	if ! selinux_host; then return 0; fi
	if command -v semodule >/dev/null 2>&1 && semodule -l | grep -q '^container\([[:space:]]\|$\)'; then return 0; fi
	say "This host runs SELinux. Installing the package container-selinux"
	say "This can update the SELinux policy of the host. New SSH logins can fail until it is done"
	for tool in dnf yum; do
		if command -v "$tool" >/dev/null 2>&1; then
			if "$tool" install -y container-selinux >"$WORK/packages" 2>&1; then return 0; fi
			tail -n 5 "$WORK/packages" >&2
			break
		fi
	done
	if selinux_required; then
		die "the package container-selinux is needed on a host with SELinux. Install it and run this script again"
	fi
	say "WARNING: the package container-selinux is missing. SELinux is permissive, so pods run, but without a label"
}

check_apparmor() {
	if [ -d "$ROOT/sys/kernel/security/apparmor" ] && [ ! -e "$ROOT/sbin/apparmor_parser" ]; then
		say "WARNING: AppArmor is on, but apparmor_parser is missing, so containers run without a profile. Install the package apparmor"
	fi
}

# check_network_policy warns when the kernel cannot enforce NetworkPolicy. The
# server tests it at every start, and names the reason in its log.
check_network_policy() {
	case $(config_value disable-network-policy) in
	true | True | TRUE) return 0 ;;
	esac
	modules=$ROOT/lib/modules/$(uname -r)
	if [ ! -e "$modules/modules.builtin" ]; then return 0; fi
	missing=''
	for module in ip_set ip_set_hash_ip ip_set_hash_net xt_set xt_physdev xt_multiport xt_NFLOG; do
		if ! has_module "$module"; then missing="$missing $module"; fi
	done
	if [ -n "$missing" ]; then
		say "WARNING: NetworkPolicy objects will have no effect. The kernel modules are missing:$missing"
	fi
}

architecture() {
	case $(uname -m) in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	armv7* | armv8l) echo arm ;;
	riscv64) echo riscv64 ;;
	*) die "no edgelet-kube for $(uname -m)" ;;
	esac
}

# download URL FILE
download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https' --retry 3 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		die "curl or wget is needed for a download. Or use --bin-path"
	fi
}

# newest_tag prints the edgelet-kube release with the highest version. The
# repository has releases of the Edgelet agent too, so "latest" is not used.
# GitHub lists by date, and a fix for an older version can be the last one.
newest_tag() {
	download "$GITHUB_API?per_page=100" "$WORK/releases" || return 1
	tr ',' '\n' <"$WORK/releases" | sed -n 's/.*"tag_name": *"\(edgelet-kube-v[^"]*\)".*/\1/p' |
		sed -n 's/^edgelet-kube-v\([0-9]*\)\.\([0-9]*\)\.\([0-9]*\)+edgelet\([0-9]*\)$/\1 \2 \3 \4 &/p' |
		sort -k1,1n -k2,2n -k3,3n -k4,4n | tail -n 1 | cut -d ' ' -f 5
}

fetch_release() {
	arch=$(architecture) || exit 1
	if [ -z "$VERSION" ]; then
		VERSION=$(newest_tag) || die "could not read the releases from $GITHUB_API"
		if [ -z "$VERSION" ]; then die "$REPO has no edgelet-kube release"; fi
	fi
	case $VERSION in
	edgelet-kube-v*) ;;
	*) die "$VERSION is not an edgelet-kube release. Its name starts with edgelet-kube-v" ;;
	esac
	file=edgelet-kube-linux-$arch
	# A plus sign in a URL path is written as %2B.
	url=$GITHUB/$(echo "$VERSION" | sed 's/+/%2B/g')
	say "Downloading $VERSION for $arch"
	download "$url/SHA256SUMS" "$WORK/SHA256SUMS" || die "could not download $url/SHA256SUMS"
	download "$url/$file" "$WORK/$file" || die "could not download $url/$file"
	verify "$file"
	BIN_PATH=$WORK/$file
}

verify() {
	want=$(awk -v name="$1" '$2 == name || $2 == "*" name { print $1 }' "$WORK/SHA256SUMS")
	got=$(sha256sum "$WORK/$1" | awk '{ print $1 }')
	if [ -z "$want" ] || [ "$want" != "$got" ]; then die "$1 does not match SHA256SUMS. Nothing was installed"; fi
}

# save_old keeps the old binary and a backup of the cluster, made by that
# binary, as a pair. Without a pair, the pair of an earlier upgrade is removed:
# it would take the cluster back too far.
save_old() {
	if [ ! -f "$ROOT$PROGRAM" ] || cmp -s "$ROOT$PROGRAM" "$BIN_PATH"; then return 0; fi
	data=$(config_value data-dir)
	if [ "$SAVE" -eq 0 ]; then
		rm -rf "$ROOT${BACKUP_DIR:?}"
		return 0
	fi
	if [ ! -e "$ROOT${data:-$DATA_DIR}/server/tls/ca.key" ]; then
		if [ -n "$(server_pids)" ]; then
			die "the server runs, but there is no cluster in ${data:-$DATA_DIR} to save, so nothing was changed. To upgrade without a backup, use --no-backup"
		fi
		say "WARNING: there is no cluster in ${data:-$DATA_DIR}, so nothing was saved. --rollback is not possible after this upgrade"
		rm -rf "$ROOT${BACKUP_DIR:?}"
		return 0
	fi
	say "Saving the cluster before the upgrade"
	next=$ROOT$BACKUP_DIR.new
	rm -rf "${next:?}"
	mkdir -p "$next"
	chmod 0700 "$next"
	if ! "$ROOT$PROGRAM" backup "$next/${STATE##*/}" >"$WORK/backup" 2>&1; then
		cat "$WORK/backup" >&2
		rm -rf "${next:?}"
		die "the backup failed, so nothing was changed. To upgrade without one, use --no-backup"
	fi
	cat "$WORK/backup"
	cp -p "$ROOT$PROGRAM" "$next/${BACKUP##*/}"
	sync
	rm -rf "$ROOT${BACKUP_DIR:?}"
	mv "$next" "$ROOT$BACKUP_DIR"
	say "Kept the old version in $BACKUP_DIR. To go back to it, use --rollback"
}

install_binary() {
	mkdir -p "$ROOT$BIN_DIR"
	cp "$BIN_PATH" "$ROOT$PROGRAM.new"
	chmod 0755 "$ROOT$PROGRAM.new"
	# The running server keeps the old file open, so the file is replaced, not written.
	mv -f "$ROOT$PROGRAM.new" "$ROOT$PROGRAM"
	# In an upgrade the policy is there already. The server does not start
	# from a file without its label, also when a later step fails.
	if selinux_host && command -v restorecon >/dev/null 2>&1; then restorecon "$ROOT$PROGRAM" || true; fi
	say "Installed $PROGRAM"
}

# link_clients links the client names to the binary. The invoked name selects
# the client. A program that is already there is kept.
link_clients() {
	for name in $CLIENTS; do
		if our_link "$name"; then continue; fi
		other=$(command -v "$name" 2>/dev/null) || other=''
		if [ -e "$ROOT$BIN_DIR/$name" ] || [ -L "$ROOT$BIN_DIR/$name" ]; then other=$BIN_DIR/$name; fi
		if [ -n "$other" ]; then
			say "Kept $other. Use: edgelet-kube $name"
			continue
		fi
		ln -s "$PROGRAM" "$ROOT$BIN_DIR/$name"
	done
}

# started_at PID prints the start time of a process as the API writes times.
started_at() {
	_ticks=$(awk '{ print $22 }' "/proc/$1/stat" 2>/dev/null) || return 1
	_boot=$(awk '$1 == "btime" { print $2 }' /proc/stat)
	if [ -z "$_ticks" ] || [ -z "$_boot" ]; then return 1; fi
	date -u -d "@$((_boot + _ticks / $(getconf CLK_TCK 2>/dev/null || echo 100)))" +%Y-%m-%dT%H:%M:%SZ
}

# node_ready PID reports whether the kubelet of this server has said Ready. The
# datastore still holds what the server before it said. A kubelet always
# reports once after its start.
node_ready() {
	_since=$(started_at "$1") || return 1
	KUBECONFIG=$(config_value write-kubeconfig) KUBECACHEDIR=$WORK/cache "$ROOT$PROGRAM" kubectl get nodes -o 'jsonpath={range .items[*].status.conditions[?(@.type=="Ready")]}{.status} {.lastHeartbeatTime}{"\n"}{end}' 2>/dev/null |
		awk -v since="$_since" '$1 == "True" && $2 "" >= since "" { found = 1 } END { exit !found }'
}

wait_ready() {
	say "Waiting for the node to be Ready"
	deadline=$(($(date +%s) + READY_WAIT))
	server='' starts=0 absent=0 problem="the node is not Ready after $READY_WAIT s"
	while [ "$(date +%s)" -lt "$deadline" ]; do
		found=$(server_pids | tail -n 1)
		if [ -z "$found" ]; then
			absent=$((absent + 1))
		elif [ "$found" != "$server" ]; then
			server=$found
			starts=$((starts + 1))
		fi
		# A server with a wrong setting ends at once, and is seldom seen here.
		if [ "$starts" -gt 3 ] || [ "$absent" -gt 10 ]; then
			problem="the server does not keep running"
			break
		fi
		if [ -n "$found" ] && node_ready "$found"; then
			say "The node is Ready. Try: edgelet-kube kubectl get pods -A"
			return 0
		fi
		sleep 2
	done
	echo "Last lines of the log:" >&2
	service_log "$INIT" >&2
	if [ -f "$ROOT$BACKUP" ]; then
		echo "To go back to the version before the last upgrade, run this script with --rollback" >&2
	fi
	die "$problem"
}

# rollback restores the cluster first. If it stops after that, the newer
# version can still read the older data, and a second run ends the work.
rollback() {
	if [ ! -f "$ROOT$BACKUP" ] || [ ! -f "$ROOT$STATE" ]; then
		die "there is no version to go back to in $BACKUP_DIR"
	fi
	# A second rollback would drop what changed in the cluster since the first.
	if cmp -s "$ROOT$PROGRAM" "$ROOT$BACKUP"; then
		die "this host already has the version from before the last upgrade. To restore the cluster of that time again, stop the service and run: $PROGRAM restore $STATE"
	fi
	if [ "$INIT" = unknown ]; then die "the init system of this host is not known. Use --init"; fi
	say "Going back to the version and the cluster from before the last upgrade"
	say "Changes to the cluster since then are lost, and all pods restart. Volumes stay as they are"
	case $(config_value datastore-endpoint) in
	'' | sqlite:*) ;;
	*) say "WARNING: the external datastore is not restored. The old version may not read what the new one wrote" ;;
	esac
	service_stop "$INIT" || die "the server does not stop. Its process id is $(server_pids)"
	if ! "$ROOT$BACKUP" restore "$ROOT$STATE"; then
		service_start "$INIT"
		die "the cluster was not restored. The lines above say why. The service runs again with the new version"
	fi
	BIN_PATH=$ROOT$BACKUP
	install_binary
	service_start "$INIT"
	wait_ready
}

require_root
if [ "$(uname -s)" != Linux ]; then die "edgelet-kube runs on Linux only"; fi
choose_init
if [ -n "$BIN_PATH" ] && [ ! -f "$BIN_PATH" ]; then die "no such file: $BIN_PATH"; fi
# The upgrade replaces this directory, and the binary belongs to its cluster.
if [ -n "$BIN_PATH" ] && [ -d "$ROOT$BACKUP_DIR" ] &&
	[ "$(cd -P -- "$(dirname -- "$BIN_PATH")" && pwd -P)" = "$(cd -P -- "$ROOT$BACKUP_DIR" && pwd -P)" ]; then
	die "to go back to the version in $BACKUP_DIR, use --rollback"
fi
if [ -n "$IMAGES" ] && [ ! -f "$IMAGES" ]; then die "no such file: $IMAGES"; fi
if [ -z "$(server_pids)" ]; then
	check_cgroups
	check_bridge_module
	check_other_kubernetes
fi

WORK=$(mktemp -d)
trap 'rm -rf "${WORK:?}"' EXIT
if [ "$ROLLBACK" -eq 1 ]; then
	rollback
	exit 0
fi
if [ -z "$BIN_PATH" ]; then fetch_release; fi
prepare_selinux
check_apparmor
check_network_policy

save_old
install_binary
link_clients
uninstall_script >"$ROOT$UNINSTALLER"
chmod 0755 "$ROOT$UNINSTALLER"
if [ -n "$IMAGES" ]; then
	mkdir -p "$ROOT$DATA_DIR/agent/images"
	cp "$IMAGES" "$ROOT$DATA_DIR/agent/images/"
	say "Added the images of $IMAGES"
fi
# The files need their labels before the first pod starts.
if selinux_host; then
	say "Installing the SELinux policy of edgelet-kube"
	if ! "$ROOT$PROGRAM" selinux install; then
		if selinux_required; then die "the SELinux policy was not installed. The lines above say why. Then run this script again"; fi
		say "WARNING: SELinux is permissive, so pods run, but without a label. Before SELinux enforces, run: edgelet-kube selinux install"
	fi
fi
if [ "$INIT" = unknown ]; then
	die "the init system of this host is not known, so no service was installed. Let it run this command as root, or use --init: $PROGRAM $ARGUMENTS"
fi

say "Installing the service for $INIT"
service_install "$INIT"
if [ "$START" -eq 0 ]; then
	say "Not started, as requested"
	if [ "$INIT" = runit ] && [ ! -e "$(runit_live)/$SERVICE" ]; then
		say "To start it now and at each boot: ln -s $(runit_store)/$SERVICE $(runit_live)/$SERVICE"
	fi
	exit 0
fi
service_start "$INIT"
wait_ready
