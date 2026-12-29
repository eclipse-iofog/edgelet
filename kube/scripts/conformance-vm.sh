#!/usr/bin/env bash
# Run conformance.sh in a new virtual machine on this linux/amd64 host. It
# needs KVM and Lima.
#
# Usage:
#   ./conformance-vm.sh --node=alpine|almalinux \
#     --binary=dist/edgelet-kube-linux-amd64 \
#     --images=dist/edgelet-kube-airgap-images-amd64.tar.zst \
#     --installer=dist/edgelet-kube-install.sh
#
# alpine uses OpenRC. almalinux uses systemd, and SELinux enforces there.
# CONFORMANCE_TIMEOUT_MINUTES, RELEASE_NAME and CONFORMANCE_RESULTS mean the
# same as for conformance.sh. The virtual machine is deleted at the end.

set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
VM=edgelet-kube-conformance
GUEST_DIR=/var/tmp/conformance

die() {
	echo "ERROR: $1" >&2
	exit 1
}

node=
binary=
images=
installer=
for arg in "$@"; do
	case $arg in
	--node=*) node=${arg#*=} ;;
	--binary=*) binary=${arg#*=} ;;
	--images=*) images=${arg#*=} ;;
	--installer=*) installer=${arg#*=} ;;
	--help | -h)
		sed -n '2,14p' "$0"
		exit 0
		;;
	*) die "unknown option: $arg" ;;
	esac
done

case $node in
alpine) packages='apk add --no-cache bash curl file' ;;
almalinux) packages='dnf install -y curl file tar' ;;
*) die "--node must be alpine or almalinux" ;;
esac
for file in "$binary" "$images" "$installer"; do
	[ -f "$file" ] || die "--binary, --images and --installer must name files, not '$file'"
done
[ -w /dev/kvm ] || die "/dev/kvm is missing or not writable"
command -v limactl >/dev/null 2>&1 || die "limactl is required"

guest() { limactl --tty=false shell --workdir=/ "$VM" -- sudo "$@"; }

if limactl list --quiet | grep -Fx "$VM" >/dev/null; then
	die "the virtual machine $VM exists already"
fi
trap 'limactl --tty=false delete --force "$VM" >/dev/null 2>&1 || true' EXIT
limactl --tty=false start --name="$VM" --vm-type=qemu --mount-none --timeout=20m \
	--set='.cpus=4 | .memory="12GiB" | .disk="40GiB" | .networks=[]' \
	"${SCRIPT_DIR}/../../test/edgelet-kube/lima-${node}.yaml"

echo "Preparing the ${node} node"
# shellcheck disable=SC2086 # the words are the command
guest $packages
if [ "$node" = almalinux ]; then
	[ "$(guest getenforce)" = Enforcing ] || die "SELinux does not enforce"
fi
guest uname -a
guest df -h /
guest mkdir -p "$GUEST_DIR/airgap"
tar -C "$SCRIPT_DIR" -cf - conformance.sh conformance-known-failures.txt airgap/pins.txt | guest tar -C "$GUEST_DIR" -xf -
for file in "$binary" "$images" "$installer"; do
	guest sh -c "cat > '${GUEST_DIR}/$(basename "$file")'" <"$file"
done

status=0
guest env \
	CONFORMANCE_TIMEOUT_MINUTES="${CONFORMANCE_TIMEOUT_MINUTES:-240}" \
	RELEASE_NAME="${RELEASE_NAME:-}" \
	CONFORMANCE_RESULTS="$GUEST_DIR/results.tar.gz" \
	bash "$GUEST_DIR/conformance.sh" \
	--binary="$GUEST_DIR/$(basename "$binary")" \
	--images="$GUEST_DIR/$(basename "$images")" \
	--installer="$GUEST_DIR/$(basename "$installer")" || status=$?

results=${CONFORMANCE_RESULTS:-sonobuoy-results.tar.gz}
if guest test -f "$GUEST_DIR/results.tar.gz"; then
	guest cat "$GUEST_DIR/results.tar.gz" >"$results"
fi
guest cat "$GUEST_DIR/results-logs.txt" >"${results%.tar.gz}-logs.txt" || true
if [ "$node" = almalinux ]; then
	[ "$(guest getenforce)" = Enforcing ] || die "SELinux stopped enforcing during the tests"
fi
exit "$status"
