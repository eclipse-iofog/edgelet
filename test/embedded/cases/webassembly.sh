#!/usr/bin/env bash
# shellcheck shell=bash
# RuntimeClass and the Spin and Edgelet WebAssembly shims. Downloads the shims.
# Sourced by vm-test.sh.

log_step "WebAssembly: RuntimeClass, shims and restarts"

assert_ok "download and install Spin + Edgelet shim binaries (${VM_CPU})" \
    R "set -e
shim_dir=/tmp/runtimeclass-shims
rm -rf \"\${shim_dir}\"
mkdir -p \"\${shim_dir}\"

spin_url='https://github.com/spinframework/containerd-shim-spin/releases/download/v0.24.0/containerd-shim-spin-v2-linux-${VM_CPU}.tar.gz'
edgelet_url='https://github.com/Datasance/containerd-shim-edgelet/releases/download/v0.1.1/containerd-shim-edgelet-wasm-v2-${VM_CPU}-linux-gnu.tar.gz'

curl -fsSL \"\${spin_url}\" -o \"\${shim_dir}/spin.tar.gz\"
curl -fsSL \"\${edgelet_url}\" -o \"\${shim_dir}/edgelet.tar.gz\"

mkdir -p \"\${shim_dir}/spin\" \"\${shim_dir}/edgelet\"
tar -xzf \"\${shim_dir}/spin.tar.gz\" -C \"\${shim_dir}/spin\"
tar -xzf \"\${shim_dir}/edgelet.tar.gz\" -C \"\${shim_dir}/edgelet\"

spin_bin=\$(find \"\${shim_dir}/spin\" -type f -name 'containerd-shim-spin*' | head -n1)
edgelet_bin=\$(find \"\${shim_dir}/edgelet\" -type f -name 'containerd-shim-edgelet-wasm-v2*' | head -n1)
test -n \"\${spin_bin}\"
test -n \"\${edgelet_bin}\"

install -m 0755 \"\${spin_bin}\" /usr/local/bin/containerd-shim-spin-v2
install -m 0755 \"\${edgelet_bin}\" /usr/local/bin/containerd-shim-edgelet-v2
test -x /usr/local/bin/containerd-shim-spin-v2
test -x /usr/local/bin/containerd-shim-edgelet-v2"

assert_ok "restart after shim install" \
    R "set -e
systemctl reset-failed edgelet
systemctl restart edgelet"
lima_wait_edgelet_api "${VM_NAME}" 180 || log_warn "engine not ready 180s after the restart"

assert_ok "create RuntimeClass manifest for spin" \
    R "cat >/tmp/runtimeclass-spin.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: RuntimeClass
metadata:
  name: spin
handler: spin
EOF"

assert_ok "create RuntimeClass manifest for edgelet-wasmtime" \
    R "cat >/tmp/runtimeclass-edgelet-wasmtime.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: RuntimeClass
metadata:
  name: edgelet-wasmtime
handler: edgelet-wasmtime
EOF"

assert_contains "apply RuntimeClass spin via CLI (DB row)" "runtimeclass manifest applied successfully" \
    R "test -S /run/edgelet/edgelet.sock && edgelet deploy -f /tmp/runtimeclass-spin.yaml"

assert_contains "apply RuntimeClass edgelet-wasmtime via CLI (DB row)" "runtimeclass manifest applied successfully" \
    R "test -S /run/edgelet/edgelet.sock && edgelet deploy -f /tmp/runtimeclass-edgelet-wasmtime.yaml"

assert_ok "runtimeclass ls lists spin and edgelet-wasmtime handlers" \
    R "set -e
out=\$(edgelet runtimeclass ls)
echo \"\${out}\" | grep -q spin
echo \"\${out}\" | grep -q edgelet-wasmtime"

assert_contains "validate RuntimeClass spin manifest" "manifest is valid" \
    R "test -S /run/edgelet/edgelet.sock && edgelet deploy -f /tmp/runtimeclass-spin.yaml --dry-run"

assert_contains "validate RuntimeClass edgelet-wasmtime manifest" "manifest is valid" \
    R "test -S /run/edgelet/edgelet.sock && edgelet deploy -f /tmp/runtimeclass-edgelet-wasmtime.yaml --dry-run"

assert_ok "create RuntimeClass apply/delete operation helper" \
    R "cat >/tmp/runtimeclass-ops.sh <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

runtimeclass_json_field() {
  local body=\"\${1}\" key=\"\${2}\"
  echo \"\${body}\" | sed -n \"s/.*\\\"\${key}\\\":\\\"\\([^\\\"]*\\\)\\\".*/\\1/p\" | head -1
}

runtimeclass_token_file() {
  if [ -f /etc/edgelet/edgelet-api ]; then
    echo /etc/edgelet/edgelet-api
    return 0
  fi
  return 1
}

runtimeclass_api() {
  local method=\"\${1}\"
  local path=\"\${2}\"
  shift 2
  local token_file
  token_file=\$(runtimeclass_token_file)
  local token
  token=\$(tr -d '\\n' <\"\${token_file}\")
  if [ \"\${method}\" = \"GET\" ]; then
    local attempt
    for attempt in \$(seq 1 5); do
      if curl -ksS -X \"\${method}\" \
        -H \"Authorization: Bearer \${token}\" \
        \"\$@\" \
        \"https://127.0.0.1:54321\${path}\"; then
        return 0
      fi
      sleep 1
    done
    return 1
  fi
  curl -ksS -X \"\${method}\" \
    -H \"Authorization: Bearer \${token}\" \
    \"\$@\" \
    \"https://127.0.0.1:54321\${path}\"
}

runtimeclass_wait_operation() {
  local kind=\"\${1}\"
  local operation_id=\"\${2}\"
  local endpoint=\"/v1/deploy/runtimeclasses:\${kind}/\${operation_id}\"
  for i in \$(seq 1 120); do
    body=\$(runtimeclass_api GET \"\${endpoint}\")
    echo \"\${body}\" | grep -q '\"success\":true'
    status=\$(runtimeclass_json_field \"\${body}\" status)
    if [ \"\${status}\" = \"succeeded\" ]; then
      return 0
    fi
    if [ \"\${status}\" = \"failed\" ]; then
      echo \"\${body}\" >&2
      return 1
    fi
    sleep 1
  done
  return 1
}

runtimeclass_apply_wait() {
  local manifest_path=\"\${1}\"
  local response_file
  response_file=\$(mktemp)
  local http_code
  http_code=\$(runtimeclass_api POST /v1/deploy/runtimeclasses:apply \
    -F \"manifest=@\${manifest_path}\" \
    -w '%{http_code}' \
    -o \"\${response_file}\")
  local body
  body=\$(cat \"\${response_file}\")
  rm -f \"\${response_file}\"
  echo \"\${body}\" | grep -q '\"success\":true'
  if [ \"\${http_code}\" = \"200\" ]; then
    status=\$(runtimeclass_json_field \"\${body}\" status)
    if [ \"\${status}\" = \"succeeded\" ]; then
      return 0
    fi
  fi
  if [ \"\${http_code}\" = \"202\" ] || [ \"\${http_code}\" = \"200\" ]; then
    operation_id=\$(runtimeclass_json_field \"\${body}\" operationId)
    test -n \"\${operation_id}\"
    runtimeclass_wait_operation apply \"\${operation_id}\"
    return 0
  fi
  echo \"\${body}\" >&2
  return 1
}

runtimeclass_delete_wait() {
  local runtime_name=\"\${1}\"
  local response_file
  response_file=\$(mktemp)
  local http_code
  http_code=\$(runtimeclass_api DELETE \"/v1/deploy/runtimeclasses/\${runtime_name}\" \
    -w '%{http_code}' \
    -o \"\${response_file}\")
  local body
  body=\$(cat \"\${response_file}\")
  rm -f \"\${response_file}\"
  echo \"\${body}\" | grep -q '\"success\":true'
  if [ \"\${http_code}\" = \"200\" ]; then
    status=\$(runtimeclass_json_field \"\${body}\" status)
    if [ \"\${status}\" = \"succeeded\" ]; then
      return 0
    fi
  fi
  if [ \"\${http_code}\" = \"202\" ] || [ \"\${http_code}\" = \"200\" ]; then
    operation_id=\$(runtimeclass_json_field \"\${body}\" operationId)
    test -n \"\${operation_id}\"
    runtimeclass_wait_operation delete \"\${operation_id}\"
    return 0
  fi
  echo \"\${body}\" >&2
  return 1
}

runtimeclass_delete_expect_in_use() {
  local runtime_name=\"\${1}\"
  local blocking_uuid=\"\${2}\"
  local response_file
  response_file=\$(mktemp)
  local http_code
  http_code=\$(runtimeclass_api DELETE \"/v1/deploy/runtimeclasses/\${runtime_name}\" \
    -w '%{http_code}' \
    -o \"\${response_file}\")
  local body
  body=\$(cat \"\${response_file}\")
  rm -f \"\${response_file}\"
  test \"\${http_code}\" = \"400\"
  echo \"\${body}\" | grep -q '\"success\":false'
  echo \"\${body}\" | grep -q '\"code\":\"INVALID_ARGUMENT\"'
  echo \"\${body}\" | grep -q \"\${blocking_uuid}\"
}

runtimeclass_expect_missing() {
  local runtime_name=\"\${1}\"
  local response_file
  response_file=\$(mktemp)
  local http_code
  http_code=\$(runtimeclass_api GET \"/v1/deploy/runtimeclasses/\${runtime_name}\" \
    -w '%{http_code}' \
    -o \"\${response_file}\")
  local body
  body=\$(cat \"\${response_file}\")
  rm -f \"\${response_file}\"
  test \"\${http_code}\" = \"404\"
  echo \"\${body}\" | grep -q '\"success\":false'
  echo \"\${body}\" | grep -q '\"code\":\"NOT_FOUND\"'
}
EOF
chmod +x /tmp/runtimeclass-ops.sh"

assert_ok "apply RuntimeClass spin succeeds without controlled containerd reconfigure" \
    R "set -e
test -S /run/edgelet/edgelet.sock
source /tmp/runtimeclass-ops.sh
since_ts=\$(date '+%Y-%m-%d %H:%M:%S')
runtimeclass_apply_wait /tmp/runtimeclass-spin.yaml
systemctl is-active --quiet edgelet
edgelet system status >/dev/null 2>&1
! journalctl -u edgelet --since \"\${since_ts}\" --no-pager | grep -q 'Starting controlled embedded containerd reconfigure'"

assert_ok "apply RuntimeClass edgelet-wasmtime succeeds without controlled containerd reconfigure" \
    R "set -e
test -S /run/edgelet/edgelet.sock
source /tmp/runtimeclass-ops.sh
since_ts=\$(date '+%Y-%m-%d %H:%M:%S')
runtimeclass_apply_wait /tmp/runtimeclass-edgelet-wasmtime.yaml
systemctl is-active --quiet edgelet
edgelet system status >/dev/null 2>&1
! journalctl -u edgelet --since \"\${since_ts}\" --no-pager | grep -q 'Starting controlled embedded containerd reconfigure'"

assert_ok "availableRuntimes includes RuntimeClass canonical entries" \
    R "set -e
ok=0
for i in \$(seq 1 60); do
  status=\$(edgelet system status || true)
  if echo \"\${status}\" | grep -q 'availableRuntimes' &&
     echo \"\${status}\" | grep -q 'spin' &&
     echo \"\${status}\" | grep -q 'edgelet-wasmtime' &&
     ! echo \"\${status}\" | grep -q 'spin-local' &&
     ! echo \"\${status}\" | grep -q 'edgelet-wasmtime-local'; then
    ok=1
    break
  fi
  sleep 1
done
test \"\${ok}\" -eq 1"

assert_ok "create runtime-pinned Spin workload manifest" \
    R "cat >/tmp/runtimeclass-ms-spin.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: runtime-spin-ms
spec:
  image: ghcr.io/spinframework/containerd-shim-spin/examples/spin-rust-hello:v0.22.0
  registry: 1
  container:
    hostNetworkMode: false
    isPrivileged: false
    platform: wasi/wasm
    runtime: spin
    ports:
      - internal: 80
        external: 8080
        protocol: tcp
    commands:
      - "/"
  schedule: 50
EOF"

assert_ok "create runtime-pinned Edgelet workload manifest" \
    R "cat >/tmp/runtimeclass-ms-edgelet.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: runtime-edgelet-ms
spec:
  image: ghcr.io/containerd/runwasi/wasi-demo-app:latest
  registry: 1
  container:
    hostNetworkMode: false
    isPrivileged: false
    platform: wasi/wasm
    runtime: edgelet-wasmtime
  schedule: 50
EOF"

assert_contains "deploy runtime-pinned Spin workload" "microservice manifest applied successfully" \
    R "test -S /run/edgelet/edgelet.sock && edgelet deploy -f /tmp/runtimeclass-ms-spin.yaml"

assert_contains "deploy runtime-pinned Edgelet workload" "microservice manifest applied successfully" \
    R "test -S /run/edgelet/edgelet.sock && edgelet deploy -f /tmp/runtimeclass-ms-edgelet.yaml"

assert_ok "runtime-pinned Spin workload reaches running state" \
    R "set -e
for i in \$(seq 1 60); do
  out=\$(edgelet ms ls || true)
  if echo \"\${out}\" | awk '\$3==\"runtime-spin-ms\" && tolower(\$4)==\"running\" {found=1} END{exit(found?0:1)}'; then
    exit 0
  fi
  sleep 2
done
exit 1"

assert_ok "runtime-pinned Edgelet workload reaches running state" \
    R "set -e
for i in \$(seq 1 60); do
  out=\$(edgelet ms ls || true)
  if echo \"\${out}\" | awk '\$3==\"runtime-edgelet-ms\" && tolower(\$4)==\"running\" {found=1} END{exit(found?0:1)}'; then
    exit 0
  fi
  sleep 2
done
exit 1"

assert_ok "Spin hostport sanity check succeeds on localhost:8080" \
    R "set -e
ok=0
for i in \$(seq 1 40); do
  if curl -fsS --max-time 3 http://127.0.0.1:8080/hello >/tmp/runtimeclass-spin-hostport.out 2>&1; then
    ok=1
    break
  fi
  sleep 2
done
test \"\${ok}\" -eq 1"

assert_ok "DNS sanity after RuntimeClass apply exposes expected listener health fields" \
    R "set -e
status=\$(edgelet system status)
echo \"\${status}\" | grep -q 'dnsHealth:'
echo \"\${status}\" | grep -q 'dnsScopeManagedListening'"

assert_ok "capture runtime-pinned workload UUIDs" \
    R "set -e
spin_uuid=''
edgelet_uuid=''
for i in \$(seq 1 60); do
  out=\$(edgelet ms ls || true)
  spin_uuid=\$(echo \"\${out}\" | awk '\$3==\"runtime-spin-ms\" {print \$1}' | head -n1)
  edgelet_uuid=\$(echo \"\${out}\" | awk '\$3==\"runtime-edgelet-ms\" {print \$1}' | head -n1)
  if [ -n \"\${spin_uuid}\" ] && [ -n \"\${edgelet_uuid}\" ]; then
    break
  fi
  sleep 1
done
test -n \"\${spin_uuid}\"
test -n \"\${edgelet_uuid}\"
printf 'RUNTIME_SPIN_UUID=%s\nRUNTIME_EDGELET_UUID=%s\n' \"\${spin_uuid}\" \"\${edgelet_uuid}\" >/tmp/runtimeclass-ms-uuids.env"

assert_ok "runtimeclass delete is rejected while dependent workload exists" \
    R "set -e
source /tmp/runtimeclass-ops.sh
source /tmp/runtimeclass-ms-uuids.env
runtimeclass_delete_expect_in_use spin \"\${RUNTIME_SPIN_UUID}\""

assert_ok "three restarts with WASM workloads: runtimes stay listed, workloads serve again" \
    R "set -e
source /tmp/runtimeclass-ms-uuids.env

containerd_ready() {
  local since_ts=\"\$1\"
  pgrep -f -- '[-]-edgelet-containerd-child' >/dev/null \
    && journalctl -u edgelet --since \"\${since_ts}\" --no-pager \
       | grep -q 'Embedded containerd is ready'
}

control_ready() {
  systemctl is-active --quiet edgelet \
    && test -S /run/edgelet/edgelet.sock \
    && edgelet system status >/dev/null 2>&1
}

catalog_runtimes_ok() {
  status=\$(edgelet system status || true)
  echo \"\${status}\" | grep -q 'spin' \
    && echo \"\${status}\" | grep -q 'edgelet-wasmtime' \
    && echo \"\${status}\" | grep -q 'runtime.engineReady: true'
}

workloads_running() {
  out=\$(edgelet ms ls || true)
  echo \"\${out}\" | awk '\$3==\"runtime-spin-ms\" && \$5!=\"\" {s=1}
                       \$3==\"runtime-edgelet-ms\" && \$5!=\"\" {e=1}
                       END{exit (s&&e)?0:1}'
  curl -fsS --max-time 5 http://127.0.0.1:8080/hello >/dev/null
}

ok=0
for j in \$(seq 1 30); do
  if control_ready && workloads_running; then
    ok=1
    break
  fi
  sleep 2
done
test \"\${ok}\" -eq 1

for i in \$(seq 1 3); do
  since_ts=\$(date '+%Y-%m-%d %H:%M:%S')
  control_ready
  workloads_running
  systemctl reset-failed edgelet
  systemctl restart edgelet
  ok=0
  for j in \$(seq 1 120); do
    if containerd_ready \"\${since_ts}\" && catalog_runtimes_ok && control_ready; then
      ok=1
      break
    fi
    sleep 2
  done
  test \"\${ok}\" -eq 1
  journal=\$(journalctl -u edgelet --since \"\${since_ts}\" --no-pager || true)
  ! echo \"\${journal}\" | grep -q 'rename extracted bundle: file exists'
  ! echo \"\${journal}\" | grep -q 'Preparing data dir'
  ok=0
  for j in \$(seq 1 90); do
    if workloads_running; then
      ok=1
      break
    fi
    sleep 2
  done
  test \"\${ok}\" -eq 1
  curl -fsS --max-time 5 http://127.0.0.1:8080/hello >/dev/null
done

systemctl is-active --quiet edgelet
test -S /run/edgelet/edgelet.sock
edgelet system status >/dev/null 2>&1"

assert_ok "remove runtime-pinned workloads before runtimeclass delete" \
    R "set -e
source /tmp/runtimeclass-ms-uuids.env
edgelet ms rm \"\${RUNTIME_SPIN_UUID}\" >/dev/null
edgelet ms rm \"\${RUNTIME_EDGELET_UUID}\" >/dev/null
ok=0
for i in \$(seq 1 60); do
  out=\$(edgelet ms ls || true)
  if ! echo \"\${out}\" | grep -q 'runtime-spin-ms' &&
     ! echo \"\${out}\" | grep -q 'runtime-edgelet-ms'; then
    ok=1
    break
  fi
  sleep 1
done
test \"\${ok}\" -eq 1"

assert_ok "delete RuntimeClass spin converges (sync or async path)" \
    R "set -e
source /tmp/runtimeclass-ops.sh
runtimeclass_delete_wait spin"

assert_ok "delete RuntimeClass edgelet-wasmtime converges (sync or async path)" \
    R "set -e
source /tmp/runtimeclass-ops.sh
runtimeclass_delete_wait edgelet-wasmtime"

assert_ok "deleted RuntimeClass entries are no longer retrievable via API" \
    R "set -e
source /tmp/runtimeclass-ops.sh
runtimeclass_expect_missing spin
runtimeclass_expect_missing edgelet-wasmtime"
