#!/usr/bin/env bash
# shellcheck shell=bash
# test/image-pull-failure/lib/checks.sh — source only, requires test/lima/lib/remote.sh.

# image_pull_failure_checks VM — copy inside.sh and the manifests to the VM and run the checks.
image_pull_failure_checks() {
    local _vm="$1" _here _dir=/tmp/image-pull-failure
    _here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
    COPYFILE_DISABLE=1 tar -C "${_here}" -cf - inside.sh fixtures \
        | limactl --tty=false shell "${_vm}" -- sudo sh -c "rm -rf ${_dir} && mkdir -p ${_dir} && tar -xf - -C ${_dir}" \
        && limactl --tty=false shell "${_vm}" -- sudo bash "${_dir}/inside.sh" "${_dir}/fixtures" < /dev/null
}
