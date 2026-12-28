#!/bin/bash
# Build the thin edgelet-kube binary and the fat runtime it extracts.
# Thin is CGO_ENABLED=0. Fat is CGO_ENABLED=1 and linked statically, so it
# runs on hosts without glibc.
# The zstd bundle holds the fat runtime and the aux binaries. It holds no OCI image.
# The airgap image archive is published beside this binary. It is not embedded here.
# On macOS the Linux binaries are built inside the embed image, which has the C toolchain.
set -euo pipefail

cd "$(dirname "$0")/.."
export GOWORK=off

if [ "$(uname -s)" = Darwin ]; then
	case "$(uname -m)" in
	arm64|aarch64) arch=arm64 ;;
	*) arch=amd64 ;;
	esac
	for arg in "$@"; do
		case "$arg" in
		--arch=*) arch="${arg#*=}" ;;
		*)
			echo "unknown argument: $arg" >&2
			exit 2
			;;
		esac
	done
	case "$arch" in
	amd64|arm64|arm|riscv64) ;;
	*)
		echo "unsupported architecture: $arch" >&2
		exit 2
		;;
	esac
	repo="$(cd .. && pwd)"
	uid="$(id -u)"
	gid="$(id -g)"
	echo "building linux/${arch} inside the embed image"
	# arm and riscv64 cross-compile in the host image. amd64 and arm64 run as that platform.
	if [ "$arch" = amd64 ] || [ "$arch" = arm64 ]; then
		docker build --platform "linux/${arch}" -f "${repo}/build/Dockerfile.embedded" -t edgelet-embed-ci "${repo}"
		docker run --platform "linux/${arch}" --rm \
			-v "${repo}:/src" -w /src \
			-e GOWORK=off -e ARCH="${arch}" \
			edgelet-embed-ci \
			bash kube/scripts/build.sh
		docker run --platform "linux/${arch}" --rm \
			-v "${repo}:/src" -w /src \
			edgelet-embed-ci \
			chown -R "${uid}:${gid}" kube/build kube/cmd/edgelet-kube/embed
	else
		docker build -f "${repo}/build/Dockerfile.embedded" -t edgelet-embed-ci "${repo}"
		docker run --rm \
			-v "${repo}:/src" -w /src \
			-e GOWORK=off -e ARCH="${arch}" \
			edgelet-embed-ci \
			bash kube/scripts/build.sh
		docker run --rm \
			-v "${repo}:/src" -w /src \
			edgelet-embed-ci \
			chown -R "${uid}:${gid}" kube/build kube/cmd/edgelet-kube/embed
	fi
	exit 0
fi

cc_for_arch() {
	host=$(uname -m)
	case "$1" in
	amd64)
		if [ "$host" = x86_64 ]; then
			echo "${CC:-gcc}"
		else
			echo "${CC:-x86_64-linux-gnu-gcc}"
		fi
		;;
	arm64)
		if [ "$host" = aarch64 ] || [ "$host" = arm64 ]; then
			echo "${CC:-gcc}"
		else
			echo "${CC:-aarch64-linux-gnu-gcc}"
		fi
		;;
	arm) echo "${CC:-arm-linux-gnueabihf-gcc}" ;;
	riscv64) echo "${CC:-riscv64-linux-gnu-gcc}" ;;
	*)
		echo "unsupported architecture: $1" >&2
		return 1
		;;
	esac
}

# require_static fails when an ELF file under the given paths asks for a
# dynamic loader or a shared library.
require_static() {
	local file headers dynamic=0 checked=0
	while IFS= read -r -d '' file; do
		[ "$(head -c 4 "$file" | od -An -t x1 | tr -d ' \n')" = 7f454c46 ] || continue
		checked=$((checked + 1))
		headers=$(LC_ALL=C readelf -W -l -d "$file")
		if grep -Eq 'INTERP|\(NEEDED\)' <<<"$headers"; then
			echo "dynamic binary: $file" >&2
			grep -E 'interpreter|\(NEEDED\)' <<<"$headers" >&2 || true
			dynamic=1
		fi
	done < <(find "$@" -type f -print0)
	if [ "$checked" -eq 0 ]; then
		echo "no ELF binary in $*" >&2
		return 1
	fi
	[ "$dynamic" -eq 0 ] || return 1
	echo "static check: ${checked} binaries"
}

# require_version BINARY ARCH VERSION fails unless BINARY contains this Kubernetes
# version, starts, and reports it. A binary for another CPU does not start here, so
# only the contained version is checked then. The linker flags are not checked:
# -trimpath keeps them out of the build info, and the program sets the version
# from the same pin file at its start.
require_version() {
	local binary=$1 arch=$2 want=$3 built reported dir
	built=$(go version -m "$binary" | awk '$1 == "dep" && $2 == "k8s.io/kubernetes" { print $3 }')
	if [ "$built" != "$want" ]; then
		echo "$binary contains Kubernetes ${built:-unknown}, want $want" >&2
		return 1
	fi
	if [ "$arch" != "$(go env GOHOSTARCH)" ] || [ "$(go env GOHOSTOS)" != linux ]; then
		echo "version check: contains ${built}, not run on this CPU"
		return 0
	fi
	dir=$(mktemp -d)
	ln -s "$(realpath "$binary")" "$dir/kubectl"
	reported=$("$dir/kubectl" version --client | awk -F': ' '$1 == "Client Version" { print $2 }') || true
	rm -rf "$dir"
	if [ "$reported" != "$want" ]; then
		echo "$binary reports Kubernetes ${reported:-unknown}, want $want" >&2
		return 1
	fi
	echo "version check: ${reported}"
}

arch="${ARCH:-amd64}"
case "$arch" in
amd64|arm64|arm|riscv64) ;;
*)
	echo "unsupported architecture: $arch" >&2
	exit 2
	;;
esac
root="$(cd .. && pwd)"

bash scripts/bundle-stage.sh ensure "$root" "$arch"

mkdir -p build
k8s_version=$(awk '$1 == "kubernetes" { print $2; exit }' scripts/airgap/pins.txt)
k8s_rest=${k8s_version#v}
k8s_major=${k8s_rest%%.*}
k8s_minor=${k8s_rest#*.}
k8s_minor=${k8s_minor%%.*}
# -s -w omit the symbol table and DWARF info. The fat runtime is stripped
# before it is packed, so the thin binary does not carry them either.
version_ldflags="-X k8s.io/component-base/version.gitVersion=${k8s_version} -X k8s.io/component-base/version.gitMajor=${k8s_major} -X k8s.io/component-base/version.gitMinor=${k8s_minor} -X k8s.io/client-go/pkg/version.gitVersion=${k8s_version} -X k8s.io/client-go/pkg/version.gitMajor=${k8s_major} -X k8s.io/client-go/pkg/version.gitMinor=${k8s_minor}"
ldflags="-s -w ${version_ldflags} -extldflags \"-static -lm -ldl -lpthread\""
# Fat tags match the embed runtime. The thin launcher only drops CLI docs.
# netgo keeps name lookup in Go. Static glibc getaddrinfo loads the host NSS modules and can crash.
fat_tags="netgo osusergo static_build urfave_cli_no_docs sqlite_omit_load_extension apparmor seccomp"
thin_tags="urfave_cli_no_docs"
goarm=""
if [ "$arch" = arm ]; then
	goarm="${GOARM:-7}"
fi
goarm_env=()
if [ -n "$goarm" ]; then
	goarm_env=(GOARM="$goarm")
fi
cc=$(cc_for_arch "$arch") || exit 1
# env applies CC and GOARM. A prefix assignment after the empty GOARM array
# is parsed as the command name.
env CGO_ENABLED=1 GOOS=linux GOARCH="$arch" CC="$cc" "${goarm_env[@]}" \
	go build -trimpath -tags "${fat_tags}" -ldflags "${ldflags}" -o build/edgelet-kube-server ./cmd/edgelet-kube-server
require_version build/edgelet-kube-server "$arch" "$k8s_version"

# The stage stays after the build. The release SBOM lists its files.
stage=build/stage
rm -rf "$stage"
bash scripts/bundle-stage.sh assemble "$stage" "$root" build/edgelet-kube-server
require_static "$stage"
env -u GOOS -u GOARCH go run ./scripts/pack -stage "$stage" -out cmd/edgelet-kube/embed
env CGO_ENABLED=0 GOOS=linux GOARCH="$arch" "${goarm_env[@]}" \
	go build -trimpath -tags "${thin_tags}" -ldflags "-s -w" -o build/edgelet-kube ./cmd/edgelet-kube
require_static build/edgelet-kube
