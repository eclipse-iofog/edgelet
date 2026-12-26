#!/usr/bin/env bash
# test/init/lib/embed-runtime.sh — Alpine/BusyBox helpers for embedded engine IT.
# Source from test/init/*-smoke.sh — do not execute directly.

# shellcheck shell=bash

# shellcheck source=test/init/lib/openrc-gate.sh
_SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck disable=SC1091
source "${_SCRIPT_DIR}/openrc-gate.sh"

# Remote bash snippet: assert fat edgelet is statically linked (file(1) or readelf fallback).
EMBED_RUNTIME_ASSERT_STATIC_SNIPPET='set -e
fat=$(readlink -f /var/lib/edgelet/data/current/bin/edgelet)
test -x "${fat}"
if command -v file >/dev/null 2>&1; then
  file -b "${fat}" | grep -q "statically linked"
elif command -v readelf >/dev/null 2>&1; then
  ! readelf -l "${fat}" 2>/dev/null | grep -q "INTERP"
else
  echo "need file or readelf to verify static fat edgelet" >&2
  exit 1
fi'
