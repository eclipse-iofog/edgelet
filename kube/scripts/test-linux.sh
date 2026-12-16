#!/usr/bin/env bash
# Run the kube module tests in Linux Docker (macOS-friendly parity with ci-kube.yml).
set -euo pipefail

KUBE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ROOT="$(cd "${KUBE}/.." && pwd)"

GO_IMAGE="${GO_IMAGE:-golang:1.26.11}"
GOARCH="${GOARCH:-$(go env GOARCH)}"

echo "=== test-linux-kube (linux/${GOARCH}) ==="

modcache="${TEST_MODCACHE:-${HOME}/.cache/edgelet-kube/mod}"
buildcache="${TEST_GOCACHE:-${HOME}/.cache/edgelet-kube/build}"
mkdir -p "${modcache}" "${buildcache}"

docker run --rm --platform "linux/${GOARCH}" \
	-e GOWORK=off \
	-v "${ROOT}:/src" -w /src/kube \
	-v "${modcache}:/go/pkg/mod" \
	-v "${buildcache}:/root/.cache/go-build" \
	"${GO_IMAGE}" bash -euxo pipefail -c '
		go version
		go mod download
		go test -count=1 ./internal/... -skip "^TestChildUsesRuntimePaths$"
		go test -c -o /tmp/containerd.test ./internal/containerd/
		/tmp/containerd.test -test.count=1 -test.v -test.run "^TestChildUsesRuntimePaths$"
	'

echo "test-linux-kube (linux/${GOARCH}): passed"