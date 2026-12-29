#!/usr/bin/env bash
# Install one linux/amd64 node from the release binary and the matching
# airgap archive, then run sonobuoy in certified-conformance mode.
# The default addons stay installed. A second node is not added.
#
# Usage:
#   sudo ./conformance.sh \
#     --binary=dist/edgelet-kube-linux-amd64 \
#     --images=dist/edgelet-kube-airgap-images-amd64.tar.zst
#
# --installer=FILE is the install script of the release. The default is the one
# in this directory. conformance-vm.sh runs this script in a virtual machine.
#
# CONFORMANCE_TIMEOUT_MINUTES is the job time limit in minutes (default 240).
# The sonobuoy run stops 45 minutes before that limit so install and
# retrieval finish inside it. RELEASE_NAME, when it is a release tag,
# must name the same Kubernetes patch the binary reports. The script fails when
# a test fails.

set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
KUBECONFIG_PATH=/etc/edgelet-kube/edgelet-kube.yaml
BINARY_NAME=edgelet-kube-linux-amd64
IMAGES_NAME=edgelet-kube-airgap-images-amd64.tar.zst
SONOBUOY_VERSION=0.57.5
SONOBUOY_SUM=7c5c2250e5103c98f4dad2bcab86baf954e319c57c419c113f28f5060e62f129

die() {
	echo "ERROR: $1" >&2
	exit 1
}

binary=
images=
installer=$SCRIPT_DIR/install.sh
for arg in "$@"; do
	case $arg in
	--binary=*)
		binary=${arg#*=}
		;;
	--images=*)
		images=${arg#*=}
		;;
	--installer=*)
		installer=${arg#*=}
		;;
	--help|-h)
		sed -n '2,19p' "$0"
		exit 0
		;;
	*)
		die "unknown option: $arg"
		;;
	esac
done

[ -n "$binary" ] || die "--binary is required"
[ -n "$images" ] || die "--images is required"
[ -f "$binary" ] || die "release binary not found: $binary"
[ -f "$images" ] || die "airgap archive not found: $images"
[ -f "$installer" ] || die "install script not found: $installer"
[ "$(basename "$binary")" = "$BINARY_NAME" ] || die "binary must be named $BINARY_NAME"
[ "$(basename "$images")" = "$IMAGES_NAME" ] || die "airgap archive must be named $IMAGES_NAME"
[ "$(uname -m)" = x86_64 ] || die "the conformance node is linux/amd64"

if [ "${SONOBUOY_MODE:-certified-conformance}" != certified-conformance ]; then
	die "mode must be certified-conformance"
fi

minutes=${CONFORMANCE_TIMEOUT_MINUTES:-240}
case $minutes in
''|*[!0-9]*) die "CONFORMANCE_TIMEOUT_MINUTES must be a number of minutes" ;;
esac
# Minutes kept for install and for retrieving results.
reserve_minutes=45
if [ "$minutes" -le $((reserve_minutes + 15)) ]; then
	die "CONFORMANCE_TIMEOUT_MINUTES must be greater than $((reserve_minutes + 15))"
fi
wait_minutes=$((minutes - reserve_minutes))
# Sonobuoy ends the tests first, so that it can still write its archive.
timeout_seconds=$((wait_minutes * 60 - 900))

pin=$(awk '$1 == "kubernetes" { print $2; exit }' "$SCRIPT_DIR/airgap/pins.txt")
[ -n "$pin" ] || die "kubernetes patch is not set"
release_name=${RELEASE_NAME:-}
case $release_name in
edgelet-kube-v*+edgelet*)
	named=${release_name#edgelet-kube-}
	named=${named%%+*}
	named=${named%%-*}
	[ "$named" = "$pin" ] || die "patch ${named} in ${release_name} is not ${pin}"
	;;
esac

command -v curl >/dev/null 2>&1 || die "curl is required"
command -v file >/dev/null 2>&1 || die "file is required"
file -b "$binary" | grep -q 'ELF 64-bit LSB executable, x86-64' || die "binary is not a linux/amd64 executable"

if [ "$(id -u)" -ne 0 ]; then
	exec sudo --preserve-env=CONFORMANCE_TIMEOUT_MINUTES,SONOBUOY_MODE,RELEASE_NAME,CONFORMANCE_RESULTS,PATH \
		env PATH="$PATH" bash "$0" "$@"
fi

refuse_disabled_addon() {
	local file=$1
	awk '
		/^[[:space:]]*#/ { next }
		/^[[:space:]]*disable\+?:/ { on = 1 }
		on && /^[^[:space:]#]/ && !/^[[:space:]]*disable\+?:/ { on = 0 }
		on && /traefik|cert-manager|metrics-server|local-storage|local-path/ { found = 1 }
		END { exit found ? 0 : 1 }
	' "$file"
}

shopt -s nullglob
for config in /etc/edgelet-kube/config.yaml /etc/edgelet-kube/config.yaml.d/*.yaml; do
	if [ -f "$config" ] && refuse_disabled_addon "$config"; then
		die "default addons are turned off in ${config}"
	fi
done
shopt -u nullglob

if swapon --show 2>/dev/null | grep -q .; then
	swapoff -a
fi

export KUBECONFIG=$KUBECONFIG_PATH

# The host can have another kubectl.
kubectl() { /usr/local/bin/edgelet-kube kubectl "$@"; }

results=${CONFORMANCE_RESULTS:-/var/tmp/sonobuoy-results.tar.gz}
logs=${results%.tar.gz}-logs.txt
mkdir -p "$(dirname "$results")"
tmp=$(mktemp -d)

# save_logs writes what helps to explain a failure. The host may be deleted.
save_logs() {
	{
		kubectl get nodes,pods -A -o wide
		kubectl get events -A --sort-by=.lastTimestamp
		kubectl -n sonobuoy logs sonobuoy --tail=500
		kubectl -n kube-system logs deployment/coredns --tail=1000
		tail -n +1 /etc/resolv.conf /run/systemd/resolve/resolv.conf
		dmesg | grep 'apparmor="DENIED"' | tail -n 100
		if command -v getenforce >/dev/null; then
			echo "SELinux: $(getenforce)"
			# Without auditd, the kernel log has the denials.
			{ cat /var/log/audit/audit.log || dmesg; } | grep 'avc: *denied' | tail -n 100
		fi
		cat /var/log/edgelet-kube.log || journalctl --no-pager -u edgelet-kube
	} >"$logs" 2>&1 || true
	rm -rf "$tmp"
}
trap save_logs EXIT

echo "Installing ${BINARY_NAME} with ${IMAGES_NAME}"
# The install script waits two minutes for the node. A slow host needs longer,
# and this script waits for the node too.
if ! sh "$installer" --bin-path="$binary" --images="$images"; then
	[ -x /usr/local/bin/edgelet-kube ] || die "edgelet-kube was not installed"
	echo "The install script reported an error. Waiting for the node."
fi

wait_until() {
	local label=$1 timeout=$2
	shift 2
	local end=$((SECONDS + timeout))
	while true; do
		if "$@"; then
			return 0
		fi
		if [ "$SECONDS" -ge "$end" ]; then
			echo "ERROR: timed out waiting for ${label}" >&2
			return 1
		fi
		sleep 5
	done
}

node_ready() {
	[ -f "$KUBECONFIG_PATH" ] || return 1
	local nodes count ready
	nodes=$(kubectl get nodes --no-headers 2>/dev/null || true)
	count=$(printf '%s\n' "$nodes" | awk 'NF { c++ } END { print c+0 }')
	ready=$(printf '%s\n' "$nodes" | awk '$2 == "Ready" { c++ } END { print c+0 }')
	if [ "$count" -gt 1 ]; then
		die "conformance target is one node"
	fi
	[ "$count" -eq 1 ] && [ "$ready" -eq 1 ]
}

echo "Waiting for the node"
wait_until "the node" 1200 node_ready

deploy_ready() {
	local ns=$1 name=$2 ready want
	kubectl -n "$ns" get deploy "$name" >/dev/null 2>&1 || return 1
	ready=$(kubectl -n "$ns" get deploy "$name" -o jsonpath='{.status.readyReplicas}')
	want=$(kubectl -n "$ns" get deploy "$name" -o jsonpath='{.spec.replicas}')
	[ -n "$ready" ] && [ "$ready" = "$want" ] && [ "$ready" != 0 ]
}

wait_deploy() {
	local ns=$1 name=$2
	echo "Waiting for deployment ${ns}/${name}"
	if ! wait_until "deployment ${ns}/${name}" 900 deploy_ready "$ns" "$name"; then
		kubectl get deploy -A -o wide || true
		kubectl get pods -A -o wide || true
		exit 1
	fi
}

wait_deploy kube-system coredns
wait_deploy kube-system traefik
wait_deploy kube-system metrics-server
wait_deploy kube-system local-path-provisioner
wait_deploy cert-manager cert-manager

count=$(kubectl get nodes --no-headers | awk 'NF { c++ } END { print c+0 }')
[ "$count" -eq 1 ] || die "conformance target is one node"

got=$(kubectl get --raw /version | sed -n 's/.*"gitVersion": *"\([^"]*\)".*/\1/p')
[ "$got" = "$pin" ] || die "gitVersion ${got} is not ${pin}"
if [ -n "$release_name" ] && [ "$got" = "$release_name" ]; then
	die "gitVersion is the release name"
fi

archive="sonobuoy_${SONOBUOY_VERSION}_linux_amd64.tar.gz"
curl -fsSL -o "$tmp/$archive" \
	"https://github.com/vmware-tanzu/sonobuoy/releases/download/v${SONOBUOY_VERSION}/${archive}"
echo "${SONOBUOY_SUM}  ${tmp}/${archive}" | sha256sum -c -
tar -C "$tmp" -xzf "$tmp/$archive" sonobuoy
install -m 0755 "$tmp/sonobuoy" /usr/local/bin/sonobuoy

echo "Running sonobuoy --mode certified-conformance (wait ${wait_minutes}m, job limit ${minutes}m)"
deadline=$((SECONDS + wait_minutes * 60))
# The other plugin of this mode reads the systemd journal, which not every host
# has. The conformance result does not use it.
/usr/local/bin/sonobuoy run \
	--plugin=e2e \
	--mode=certified-conformance \
	--kubeconfig="$KUBECONFIG_PATH" \
	--kubernetes-version="$pin" \
	--timeout="$timeout_seconds" \
	--wait="$wait_minutes" \
	--wait-output=progress || echo "Sonobuoy stopped waiting"

started() { kubectl -n sonobuoy get pod sonobuoy >/dev/null 2>&1; }
wait_until "the start of the tests" 60 started
# One failed call to the API server ends the wait of sonobuoy, but not the
# tests. The archive is whole only when the run has completed.
completed() { /usr/local/bin/sonobuoy status --kubeconfig="$KUBECONFIG_PATH" 2>/dev/null | grep -F 'Sonobuoy has completed' >/dev/null; }
left=$((deadline - SECONDS))
wait_until "the end of the tests" "$((left > 300 ? left : 300))" completed

# sonobuoy puts the file name below the directory, also when it is a full path.
retrieve_results() { /usr/local/bin/sonobuoy retrieve "$(dirname "$results")" --kubeconfig="$KUBECONFIG_PATH" --filename "$(basename "$results")"; }
wait_until "the results" 60 retrieve_results || die "no results"
# sonobuoy ends without an error when tests fail, so the report decides.
report=$(/usr/local/bin/sonobuoy results --plugin=e2e "$results")
printf '%s\n' "$report"
if grep -Fx 'Status: passed' <<<"$report" >/dev/null; then
	exit 0
fi

# Only the tests in the list may fail. The run is not a pass of the whole suite.
host=$(. /etc/os-release && echo "${ID}-${VERSION_ID:-}")
known=$(awk -F '\t' -v host="$host" '$1 == "all" || $1 == host { print $2 }' "$SCRIPT_DIR/conformance-known-failures.txt")
failed=$(sed -n '/^Failed tests:/,$ { s/^ *\(\[.*\)$/\1/p; }' <<<"$report")
count=$(sed -n 's/^Failed: *//p' <<<"$report")
[ -n "$failed" ] && [ "$(wc -l <<<"$failed")" -eq "$count" ] || die "conformance did not pass, and the list of failed tests is not complete"
new=$(grep -Fxv -f <(printf '%s\n' "$known") <<<"$failed" || true)
if [ -n "$new" ]; then
	printf 'Failed, and not a known failure:\n%s\n' "$new"
	die "conformance did not pass"
fi
echo "Only known failures on ${host}: ${count}"
fixed=$(grep -Fxv -f <(printf '%s\n' "$failed") <<<"$known" || true)
if [ -n "$fixed" ]; then
	printf 'Did not fail. Remove from the list of known failures:\n%s\n' "$fixed"
fi
