#!/bin/sh
# Check the service files, the install script, and the uninstall script. The
# scripts run with a stand-in for systemctl and for the binary, below a
# directory of their own.
set -eu

cd "$(dirname "$0")/.."

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

need() { grep -q -- "$1" "$2" || fail "missing [$1] in $2"; }

work=$(mktemp -d)
finish() {
	if [ -f "$work/pids" ]; then
		while read -r pid; do kill "$pid" 2>/dev/null || true; done <"$work/pids"
	fi
	rm -rf "${work:?}"
}
trap finish EXIT

# Service files. All of them run the same command and never stop a pod at a
# restart.
unit=packaging/systemd/edgelet-kube.service
need '^ExecStart=/usr/local/bin/edgelet-kube server$' "$unit"
need '^KillMode=process$' "$unit"
need '^Delegate=yes$' "$unit"
need '^Restart=always$' "$unit"
need '^RestartSec=5s$' "$unit"
need '^TimeoutStopSec=40s$' "$unit"
if grep -q -e ExecStartPre -e DelegateSubgroup "$unit"; then fail "the unit has a setting it must not have"; fi
need '^command="/usr/local/bin/edgelet-kube"$' packaging/openrc/edgelet-kube
need '^command_args="server"$' packaging/openrc/edgelet-kube
need '^retry="TERM/40/KILL/5"$' packaging/openrc/edgelet-kube
need '^STOP_WAIT=40$' packaging/sysv/edgelet-kube
for file in packaging/runit/run packaging/s6/run; do
	need '^exec /usr/local/bin/edgelet-kube server >>' "$file"
done
for file in packaging/sysv/edgelet-kube packaging/runit/* packaging/s6/* scripts/install.sh scripts/uninstall.sh scripts/pack-installer.sh; do
	sh -n "$file" || fail "$file does not parse"
done
# The Edgelet agent can run on the same host.
if grep -n 'edgelet\.service' -r packaging scripts/install.sh scripts/uninstall.sh scripts/installer; then
	fail "the service of the agent is named"
fi

# A release has the packed scripts, so the packed ones are tested.
sh scripts/pack-installer.sh "$work/packed"
cp -R "$work/packed" "$work/alone"
for name in install.sh uninstall.sh; do
	sh -n "$work/packed/$name" || fail "packed $name does not parse"
done
install=$work/alone/install.sh
export ROOT="$work/root"
export RECORD="$work/record"
mkdir -p "$ROOT/etc/edgelet-kube" "$ROOT/usr/local/bin" "$RECORD" "$work/stubs"
bin=$ROOT/usr/local/bin
data=$ROOT/var/lib/edgelet-kube
# So that the test runs on a host with cgroup v1 too.
echo 'kubelet-arg: [fail-cgroupv1=false]' >"$ROOT/etc/edgelet-kube/config.yaml"

# The stand-in for the binary. The server leaves a process behind, as a pod.
cat >"$work/node.c" <<'EOF'
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static void quit(int s) { (void)s; _exit(0); }

int main(int argc, char **argv) {
	char path[4096];
	const char *command = argc > 1 ? argv[1] : "";
	snprintf(path, sizeof path, "%s/calls", getenv("RECORD"));
	FILE *calls = fopen(path, "a");
	if (strcmp(command, "kubectl") != 0) fprintf(calls, "%s\n", command);
	fclose(calls);
	if (strcmp(command, "kubectl") == 0) {
		/* The first answer is what the server before this one wrote. */
		const char *stale = getenv("STALE");
		puts(stale != NULL && remove(stale) == 0 ? "True 2000-01-01T00:00:00Z" : "True 2999-01-01T00:00:00Z");
		if (stale != NULL) {
			snprintf(path, sizeof path, "%s.answers", stale);
			FILE *answers = fopen(path, "a");
			fputs("answer\n", answers);
			fclose(answers);
		}
		return 0;
	}
	if (strcmp(command, "selinux") == 0) return getenv("SELINUX_FAILS") != NULL;
	if (strcmp(command, "cleanup") == 0) return getenv("CLEANUP_FAILS") != NULL;
	if (strcmp(command, "backup") == 0) {
		if (getenv("BACKUP_FAILS") != NULL) return 1;
		FILE *state = fopen(argv[2], "w");
		fputs("state\n", state);
		return fclose(state);
	}
	if (strcmp(command, "restore") == 0) return getenv("RESTORE_FAILS") != NULL || access(argv[2], R_OK) != 0;
	if (strcmp(command, "server") != 0) return 2;
	signal(SIGTERM, quit);
	for (;;) pause();
}
EOF
command -v cc >/dev/null 2>&1 || fail "cc is required"
cc -o "$work/binary" "$work/node.c"
cp "$work/binary" "$work/binary-new"
printf 'new' >>"$work/binary-new"

cat >"$work/stubs/systemctl" <<EOF
#!/bin/sh
echo "\$*" >>"$work/systemctl.log"
server=\$(cat "$work/server" 2>/dev/null)
case \$1 in
restart | stop)
	if [ -n "\$server" ]; then
		kill "\$server" 2>/dev/null
		while kill -0 "\$server" 2>/dev/null; do sleep 0.1; done
		: >"$work/server"
	fi
	;;
esac
if [ "\$1" = restart ] && [ -z "\${SERVER_FAILS:-}" ]; then
	"$bin/edgelet-kube" server </dev/null >/dev/null 2>&1 &
	echo \$! >"$work/server"
	echo \$! >>"$work/pids"
fi
exit 0
EOF
printf '#!/bin/sh\necho "log line of the server"\n' >"$work/stubs/journalctl"
chmod 0755 "$work/stubs/systemctl" "$work/stubs/journalctl"
# The clients of the host must not be found by the test.
PATH="$work/stubs:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH

expect_calls() {
	printf '%s\n' "$@" >"$work/want"
	cmp -s "$work/want" "$work/systemctl.log" || {
		cat "$work/systemctl.log" >&2
		fail "systemctl calls"
	}
	: >"$work/systemctl.log"
}

echo "first install"
echo 'another kubectl' >"$bin/kubectl"
sh "$install" --init=systemd --bin-path="$work/binary" >"$work/out" 2>&1 || {
	cat "$work/out" >&2
	fail "install"
}
cmp -s "$work/binary" "$bin/edgelet-kube" || fail "installed binary differs"
cmp -s "$unit" "$ROOT/etc/systemd/system/edgelet-kube.service" || fail "installed unit differs"
cmp -s "$work/packed/uninstall.sh" "$bin/edgelet-kube-uninstall.sh" || fail "installed uninstall script differs"
[ "$(cat "$bin/kubectl")" = 'another kubectl' ] || fail "a kubectl of the host was replaced"
need 'Kept /usr/local/bin/kubectl' "$work/out"
need 'The node is Ready' "$work/out"
for name in ctr crictl; do
	command -v "$name" >/dev/null 2>&1 && continue
	[ "$(readlink "$bin/$name")" = /usr/local/bin/edgelet-kube ] || fail "$name is no link to the binary"
done
[ ! -e "$data/backup/edgelet-kube" ] || fail "a first install made a backup"
expect_calls 'daemon-reload' 'enable edgelet-kube.service' 'restart edgelet-kube.service'

echo "upgrade without a cluster to save"
if sh "$install" --init=systemd --bin-path="$work/binary-new" --no-start >"$work/out" 2>&1; then fail "an upgrade of a running server without its cluster was not refused"; fi
need 'nothing was changed' "$work/out"
cmp -s "$work/binary" "$bin/edgelet-kube" || fail "a refused upgrade replaced the binary"

echo "upgrade"
mkdir -p "$data/db" "$data/server/tls"
echo key >"$data/server/tls/ca.key"
echo database >"$data/db/state.db"
old=$(cat "$work/server")
: >"$work/stale"
STALE=$work/stale sh "$install" --init=systemd --bin-path="$work/binary-new" >"$work/out" 2>&1 || fail "upgrade"
[ "$(grep -c answer "$work/stale.answers")" -eq 2 ] || fail "the status of the old server was taken for the new one"
cmp -s "$work/binary-new" "$bin/edgelet-kube" || fail "upgrade did not replace the binary"
cmp -s "$work/binary" "$data/backup/edgelet-kube" || fail "the old binary was not kept"
[ "$(cat "$data/backup/cluster.backup")" = state ] || fail "no backup of the cluster was kept"
[ "$(cat "$data/db/state.db")" = database ] || fail "the database changed"
[ "$(cat "$work/server")" != "$old" ] || fail "the server was not restarted"
: >"$work/systemctl.log"

echo "upgrade without a start"
running=$(cat "$work/server")
sh "$install" --init=systemd --bin-path="$work/binary-new" --no-start >"$work/out" 2>&1 || fail "--no-start"
[ "$(cat "$work/server")" = "$running" ] || fail "--no-start restarted the server"
expect_calls 'daemon-reload' 'enable edgelet-kube.service'

echo "server that does not run"
if SERVER_FAILS=1 sh "$install" --init=systemd --bin-path="$work/binary" >"$work/out" 2>&1; then
	fail "an install without a server succeeded"
fi
need 'does not keep running' "$work/out"
need 'log line of the server' "$work/out"
need 'run this script with --rollback' "$work/out"

echo "rollback"
if sh "$install" --init=systemd --bin-path="$data/backup/edgelet-kube" >"$work/out" 2>&1; then fail "the kept binary was installed without its cluster"; fi
need 'use --rollback' "$work/out"
[ -e "$data/backup/edgelet-kube" ] || fail "the kept binary is gone"
: >"$RECORD/calls"
: >"$work/systemctl.log"
if RESTORE_FAILS=1 sh "$install" --init=systemd --rollback >"$work/out" 2>&1; then fail "a failed restore was ignored"; fi
cmp -s "$work/binary" "$bin/edgelet-kube" || fail "the binary was replaced after a failed restore"
sh "$install" --init=systemd --rollback >"$work/out" 2>&1 || {
	cat "$work/out" >&2
	fail "rollback"
}
need 'Changes to the cluster since then are lost' "$work/out"
need 'The node is Ready' "$work/out"
cmp -s "$work/binary-new" "$bin/edgelet-kube" || fail "the old binary is not back"
expect_calls 'stop edgelet-kube.service' 'restart edgelet-kube.service' 'stop edgelet-kube.service' 'restart edgelet-kube.service'
if sh "$install" --init=systemd --rollback >"$work/out" 2>&1; then fail "a second rollback was not refused"; fi
need 'already has the version' "$work/out"
[ ! -s "$work/systemctl.log" ] || fail "a refused rollback touched the service"
if sh "$install" --rollback --bin-path="$work/binary" >"$work/out" 2>&1; then fail "--rollback took a binary"; fi

echo "upgrade without a backup"
if BACKUP_FAILS=1 sh "$install" --init=systemd --bin-path="$work/binary" --no-start >"$work/out" 2>&1; then fail "a failed backup was ignored"; fi
need 'nothing was changed' "$work/out"
cmp -s "$work/binary-new" "$bin/edgelet-kube" || fail "the binary was replaced without a backup"
[ -e "$data/backup/cluster.backup" ] || fail "a failed backup removed the one before"
[ ! -e "$data/backup.new" ] || fail "a failed backup left files"
BACKUP_FAILS=1 sh "$install" --init=systemd --bin-path="$work/binary" --no-start --no-backup >"$work/out" 2>&1 || fail "--no-backup"
[ ! -e "$data/backup" ] || fail "an old backup stayed beside a newer binary"
if sh "$install" --init=systemd --rollback >"$work/out" 2>&1; then fail "a rollback without a backup succeeded"; fi

echo "download"
cat >"$work/stubs/curl" <<EOF
#!/bin/sh
# curl [options] -o FILE URL
while [ \$# -gt 1 ]; do
	if [ "\$1" = -o ]; then out=\$2; fi
	shift
done
echo "\$1" >>"$work/urls"
case \$1 in
*/releases?per_page=100) cat "$work/releases" >"\$out" ;;
*/SHA256SUMS) cat "$work/sums" >"\$out" ;;
*/edgelet-kube-linux-*) cat "$work/binary" >"\$out" ;;
*) exit 22 ;;
esac
EOF
chmod 0755 "$work/stubs/curl"
printf '%s' '[{"tag_name":"v9.9.9","name":"agent"},{"tag_name": "edgelet-kube-v1.38.0-rc1+edgelet1"},{"tag_name":"edgelet-kube-v1.36.9+edgelet1"},{"tag_name":"edgelet-kube-v1.37.2+edgelet2"},{"tag_name":"edgelet-kube-v1.37.2+edgelet1"}]' >"$work/releases"
sum=$(sha256sum "$work/binary" | awk '{ print $1 }')
for arch in amd64 arm64 arm riscv64; do echo "$sum  edgelet-kube-linux-$arch"; done >"$work/sums"
sh "$install" --init=systemd >"$work/out" 2>&1 || {
	cat "$work/out" >&2
	fail "install from a release"
}
need 'releases/download/edgelet-kube-v1.37.2%2Bedgelet2/SHA256SUMS' "$work/urls"
cmp -s "$work/binary" "$bin/edgelet-kube" || fail "the release was not installed"
cp "$work/binary-new" "$bin/new" && mv -f "$bin/new" "$bin/edgelet-kube"
sed 's/^../00/' "$work/sums" >"$work/sums.bad"
mv "$work/sums.bad" "$work/sums"
if sh "$install" --init=systemd >"$work/out" 2>&1; then fail "a wrong checksum was accepted"; fi
need 'does not match SHA256SUMS' "$work/out"
cmp -s "$work/binary-new" "$bin/edgelet-kube" || fail "a binary with a wrong checksum was installed"
: >"$work/sums"
if sh "$install" --init=systemd >"$work/out" 2>&1; then fail "a missing checksum was accepted"; fi
if sh "$install" --init=systemd --version=v1.1.5 >"$work/out" 2>&1; then fail "an agent release was accepted"; fi

echo "host with SELinux"
mkdir -p "$ROOT/sys/fs/selinux"
echo 1 >"$ROOT/sys/fs/selinux/enforce"
cat >"$work/stubs/semodule" <<EOF
#!/bin/sh
if [ -e "$work/policy" ]; then echo container; fi
EOF
cat >"$work/stubs/dnf" <<EOF
#!/bin/sh
echo "\$*" >>"$work/dnf.log"
if [ -n "\${DNF_FAILS:-}" ]; then echo "no network"; exit 1; fi
: >"$work/policy"
EOF
cat >"$work/stubs/restorecon" <<EOF
#!/bin/sh
echo "\$*" >>"$work/restorecon.log"
EOF
chmod 0755 "$work/stubs/semodule" "$work/stubs/dnf" "$work/stubs/restorecon"
if DNF_FAILS=1 sh "$install" --init=systemd --bin-path="$work/binary" --no-start >"$work/out" 2>&1; then fail "an install without the container policy succeeded"; fi
need 'package container-selinux is needed' "$work/out"
cmp -s "$work/binary-new" "$bin/edgelet-kube" || fail "the binary was replaced without the container policy"
echo 0 >"$ROOT/sys/fs/selinux/enforce"
DNF_FAILS=1 SELINUX_FAILS=1 sh "$install" --init=systemd --bin-path="$work/binary-new" --no-start >"$work/out" 2>&1 || fail "a permissive host without the container policy was refused"
need 'container-selinux is missing' "$work/out"
need 'Before SELinux enforces, run' "$work/out"
echo 1 >"$ROOT/sys/fs/selinux/enforce"
if SELINUX_FAILS=1 sh "$install" --init=systemd --bin-path="$work/binary-new" --no-start >"$work/out" 2>&1; then fail "an install without our policy succeeded on an enforcing host"; fi
need "bin/edgelet-kube\$" "$work/restorecon.log"
rm -f "$work/policy"
: >"$RECORD/calls"
sh "$install" --init=systemd --bin-path="$work/binary-new" --no-start >"$work/out" 2>&1 || fail "install with SELinux"
need '^install -y container-selinux$' "$work/dnf.log"
need '^selinux$' "$RECORD/calls"
: >"$RECORD/calls"
: >"$work/dnf.log"
cp "$ROOT/etc/edgelet-kube/config.yaml" "$work/config.yaml"
echo 'selinux: false' >>"$ROOT/etc/edgelet-kube/config.yaml"
sh "$install" --init=systemd --bin-path="$work/binary-new" --no-start >"$work/out" 2>&1 || fail "install with SELinux turned off"
if [ -s "$RECORD/calls" ] || [ -s "$work/dnf.log" ]; then fail "selinux: false did not keep the installer away from SELinux"; fi
cp "$work/config.yaml" "$ROOT/etc/edgelet-kube/config.yaml"
mv "$ROOT/sys" "$work/sys"
: >"$work/systemctl.log"

echo "kernel without br_netfilter"
modules=$ROOT/lib/modules/$(uname -r)
mkdir -p "$modules/kernel"
: >"$modules/modules.builtin"
sh "$bin/edgelet-kube-uninstall.sh" --init=systemd >"$work/out" 2>&1 || fail "uninstall before the check of br_netfilter"
: >"$work/systemctl.log"
bridge_install() { sh "$install" --init=systemd --bin-path="$work/binary" --no-start >"$work/out" 2>&1; }
if bridge_install; then fail "an install without br_netfilter succeeded"; fi
need "br_netfilter is missing for the running kernel $(uname -r)" "$work/out"
[ ! -e "$bin/edgelet-kube" ] && [ ! -s "$work/systemctl.log" ] || fail "a refused install changed the host"
printf '#!/bin/sh\ncase $1 in -r) echo 6.12.0-1.el10.aarch64 ;; *) echo Linux ;; esac\n' >"$work/stubs/uname"
chmod 0755 "$work/stubs/uname"
mv "$modules" "$ROOT/lib/modules/6.12.0-1.el10.aarch64"
if bridge_install; then fail "an install without the package of br_netfilter succeeded"; fi
need 'dnf install kernel-modules-extra-6.12.0-1.el10.aarch64' "$work/out"
rm "$work/stubs/uname"
mv "$ROOT/lib/modules/6.12.0-1.el10.aarch64" "$modules"
mkdir -p "$ROOT/proc/sys/net/bridge"
: >"$ROOT/proc/sys/net/bridge/bridge-nf-call-iptables"
bridge_install || fail "br_netfilter that is loaded was not found"
rm -r "$ROOT/proc"
: >"$modules/kernel/br_netfilter.ko.xz"
bridge_install || fail "br_netfilter as a file was not found"
rm "$modules/kernel/br_netfilter.ko.xz"
echo "kernel/net/bridge/br_netfilter.ko" >"$modules/modules.builtin"
bridge_install || fail "br_netfilter in the kernel was not found"

echo "kernel without ipset support"
for module in ip_set ip_set_hash_ip ip_set_hash_net xt_physdev xt_multiport; do
	echo "kernel/net/$module.ko" >>"$modules/modules.builtin"
done
: >"$modules/kernel/xt_NFLOG.ko.zst"
sh "$install" --init=systemd --bin-path="$work/binary" --no-start >"$work/out" 2>&1 || fail "install without xt_set"
need 'NetworkPolicy objects will have no effect. The kernel modules are missing: xt_set$' "$work/out"
cp "$ROOT/etc/edgelet-kube/config.yaml" "$work/config.yaml"
echo 'disable-network-policy: true' >>"$ROOT/etc/edgelet-kube/config.yaml"
sh "$install" --init=systemd --bin-path="$work/binary" --no-start >"$work/out" 2>&1 || fail "install without policies"
if grep -q NetworkPolicy "$work/out"; then fail "a warning about policies that are off"; fi
cp "$work/config.yaml" "$ROOT/etc/edgelet-kube/config.yaml"

echo "options"
for option in --bin-path= --bin-path="$work/missing" --images="$work/missing" --init=launchd --init=procd --unknown; do
	if sh "$install" "$option" >/dev/null 2>&1; then fail "$option was accepted"; fi
done
echo images >"$work/images.tar.zst"
sh "$install" --init=systemd --bin-path="$work/binary" --images="$work/images.tar.zst" --no-start >/dev/null 2>&1 || fail "--images"
cmp -s "$work/images.tar.zst" "$data/agent/images/images.tar.zst" || fail "images were not added"

echo "uninstall that fails, then finishes"
uninstall=$bin/edgelet-kube-uninstall.sh
if CLEANUP_FAILS=1 sh "$uninstall" --init=systemd >"$work/out" 2>&1; then fail "a failed cleanup was ignored"; fi
[ -x "$bin/edgelet-kube" ] || fail "the binary is gone after a failed cleanup"
[ -e "$ROOT/etc/systemd/system/edgelet-kube.service" ] || fail "the unit is gone after a failed cleanup"
: >"$RECORD/calls"
sh "$uninstall" --init=systemd >"$work/out" 2>&1 || {
	cat "$work/out" >&2
	fail "uninstall"
}
[ "$(cat "$RECORD/calls")" = cleanup ] || fail "cleanup did not run once"
[ "$(ls "$bin")" = kubectl ] || fail "left in $bin: $(ls "$bin")"
[ ! -e "$ROOT/etc/systemd/system/edgelet-kube.service" ] || fail "the unit is still there"
[ "$(cat "$data/db/state.db")" = database ] || fail "the database is gone without --remove-data"
sh "$work/alone/uninstall.sh" --init=systemd --remove-data >"$work/out" 2>&1 || fail "second uninstall"
[ ! -e "$data" ] && [ ! -e "$ROOT/etc/edgelet-kube" ] || fail "--remove-data left data"

echo "data behind a symbolic link"
mkdir -p "$work/disk/edgelet-kube/db" "$ROOT/etc/edgelet-kube" "$ROOT/mnt/volumes"
ln -s "$work/disk/edgelet-kube" "$data"
echo 'default-local-storage-path: "/mnt/volumes" # a disk' >"$ROOT/etc/edgelet-kube/config.yaml"
sh "$work/alone/uninstall.sh" --init=systemd --remove-data >"$work/out" 2>&1 || fail "uninstall with a link"
[ ! -L "$data" ] && [ ! -e "$work/disk/edgelet-kube" ] || fail "--remove-data left data behind a link"
need 'Kept /mnt/volumes, the default-local-storage-path' "$work/out"
[ -d "$ROOT/mnt/volumes" ] || fail "a path outside the data directory was deleted"

# A volume that is still mounted must never be deleted. It needs root.
if [ "$(id -u)" -eq 0 ] && unshare -m true 2>/dev/null; then
	mkdir -p "$work/disk/edgelet-kube/agent" "$work/volume" "$ROOT/etc/edgelet-kube"
	ln -s "$work/disk/edgelet-kube" "$data"
	echo keep >"$work/volume/file"
	if unshare -m sh -c 'mount --bind "$1" "$2" && sh "$3" --init=systemd --remove-data' sh \
		"$work/volume" "$work/disk/edgelet-kube/agent" "$work/alone/uninstall.sh" >"$work/out" 2>&1; then
		fail "a mounted volume was not noticed"
	fi
	need 'still mounted' "$work/out"
	[ "$(cat "$work/volume/file")" = keep ] || fail "a mounted volume was deleted"
fi

echo "ok"
