#!/bin/sh
# Write install.sh and uninstall.sh for a release. The files they need are
# inside, so that each script works alone.
#
#   pack-installer.sh DIR            write both to DIR
#   pack-installer.sh --print NAME   print one
set -eu

SCRIPTS=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
PACKAGING=$SCRIPTS/../packaging

# quoted MARK prints standard input as a here-document. A line equal to the
# mark would cut the file short.
quoted() {
	body=$(cat)
	if printf '%s\n' "$body" | grep -q -x "$1"; then
		echo "ERROR: a packed file has the line $1" >&2
		exit 1
	fi
	printf "cat <<'%s'\n%s\n%s\n" "$1" "$body" "$1"
}

files() {
	if [ "$1" = install.sh ]; then
		echo 'package_file() {'
		echo '	case $1 in'
		for file in systemd/edgelet-kube.service openrc/edgelet-kube sysv/edgelet-kube runit/run runit/finish s6/run s6/finish; do
			printf '%s)\n' "$file"
			quoted END_OF_SERVICE_FILE <"$PACKAGING/$file"
			echo ';;'
		done
		echo '*) return 1 ;;'
		echo '	esac'
		echo '}'
		echo 'uninstall_script() {'
		pack uninstall.sh | quoted END_OF_UNINSTALL_SCRIPT
		echo '}'
	fi
	cat "$SCRIPTS/installer/service-lib.sh" "$SCRIPTS/installer/product.sh"
}

pack() {
	sed '/^# BEGIN FILES$/,$d' "$SCRIPTS/$1"
	files "$1"
	sed '1,/^# END FILES$/d' "$SCRIPTS/$1"
}

case ${1:-} in
--print) pack "${2:?name is missing}" ;;
'' | -*)
	echo "usage: pack-installer.sh DIR | --print NAME" >&2
	exit 2
	;;
*)
	mkdir -p "$1"
	for name in install.sh uninstall.sh; do
		pack "$name" >"$1/$name"
		chmod 0755 "$1/$name"
	done
	;;
esac
