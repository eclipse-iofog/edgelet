#!/usr/bin/env bash
# test/init/lib/openrc-gate.sh — OpenRC readiness checks for the embedded engine. Source only.

# shellcheck shell=bash

# Remote snippet: both sockets, the API and runtime.engineReady.
# Env: API_WAIT_SEC (default 180).
OPENRC_WAIT_READY_SNIPPET='set -e
_elapsed=0
_timeout="${API_WAIT_SEC:-180}"
while [ "${_elapsed}" -lt "${_timeout}" ]; do
  if { [ -S /run/edgelet/containerd.sock ] || [ -S /var/run/edgelet/containerd.sock ]; } && \
     { [ -S /run/edgelet/edgelet.sock ] || [ -S /var/run/edgelet/edgelet.sock ]; } && \
     edgelet system status 2>/dev/null | grep -q edgeletDaemon && \
     edgelet system status 2>/dev/null | grep -q "runtime.engineReady: true"; then
    exit 0
  fi
  sleep 2
  _elapsed=$(( _elapsed + 2 ))
done
echo "edgelet not ready after ${_timeout}s" >&2
pgrep -af "edgelet|containerd-child" 2>/dev/null || true
rc-status 2>/dev/null | grep -E "edgelet" || true
tail -n 60 /var/log/edgelet/edgelet.0.log 2>/dev/null || true
tail -n 40 /var/log/edgelet/daemon.log 2>/dev/null || true
exit 1'

# Remote snippet: poll until EdgeletAPI accepts requests, engineReady, and MS is running.
# Env: MS_NAME (required), MS_WAIT_SEC (default 240).
OPENRC_WAIT_MS_RUNNING_SNIPPET='set -e
_ms_name="${MS_NAME:?MS_NAME required}"
_elapsed=0
_timeout="${MS_WAIT_SEC:-240}"
while [ "${_elapsed}" -lt "${_timeout}" ]; do
  if edgelet system status 2>/dev/null | grep -q "runtime.engineReady: true" \
     && edgelet ms ls 2>/dev/null | grep -F "${_ms_name}" | grep -qi running; then
    exit 0
  fi
  sleep 2
  _elapsed=$(( _elapsed + 2 ))
done
echo "MS ${_ms_name} not running after ${_timeout}s (post-restart reconcile)" >&2
edgelet ms ls 2>&1 || true
edgelet system status 2>/dev/null | grep "runtime.engineReady:" || true
pgrep -af "edgelet|containerd-child" 2>/dev/null || true
exit 1'
