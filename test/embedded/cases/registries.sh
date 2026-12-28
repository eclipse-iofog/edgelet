#!/usr/bin/env bash
# shellcheck shell=bash
# Built-in registries can not be changed. User registries can.
# Sourced by vm-test.sh.

log_step "Registries: built-in and user registries"

assert_ok "registry ls includes docker.io, from_cache, and Hugging Face Hub" \
    R "set -e
out=\$(edgelet registry ls -o json)
echo \"\${out}\" | grep -q 'docker.io'
echo \"\${out}\" | grep -q 'from_cache'
echo \"\${out}\" | grep -q 'huggingface.co'
echo \"\${out}\" | grep -q '\"type\": \"hf\"'"

assert_ok "refuse remove built-in docker.io registry" \
    R "set -e
out=\$(edgelet registry rm 1 2>&1 || true)
echo \"\${out}\" | grep -q 'cannot be removed'"

assert_ok "refuse remove built-in from_cache registry" \
    R "set -e
out=\$(edgelet registry rm 2 2>&1 || true)
echo \"\${out}\" | grep -q 'cannot be removed'"

assert_ok "refuse remove built-in Hugging Face registry" \
    R "set -e
out=\$(edgelet registry rm 3 2>&1 || true)
echo \"\${out}\" | grep -q 'cannot be removed'"

assert_ok "create built-in registry edit probe manifest" \
    R "cat >/tmp/edgelet-builtin-hf-reg.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Registry
spec:
  id: 3
  type: hf
  url: https://huggingface.co
  private: false
EOF"

assert_ok "refuse deploy edit of built-in Hugging Face registry" \
    R "set -e
out=\$(edgelet deploy -f /tmp/edgelet-builtin-hf-reg.yaml 2>&1 || true)
echo \"\${out}\" | grep -q 'cannot be edited'"

assert_ok "create throwaway user registry manifest" \
    R "cat >/tmp/edgelet-user-reg.yaml <<'EOF'
apiVersion: edgelet.iofog.org/v1
kind: Registry
spec:
  id: 20
  type: oci
  url: registry.it.example
  private: false
EOF"

assert_contains "deploy throwaway user registry" "registry manifest applied successfully" \
    R "edgelet deploy -f /tmp/edgelet-user-reg.yaml"

assert_ok "remove throwaway user registry" \
    R "edgelet registry rm 20"

assert_ok "image pull rejects Hugging Face registry id" \
    R "set -e
out=\$(edgelet image pull docker.io/library/alpine:3.19 -r 3 2>&1 || true)
echo \"\${out}\" | grep -q 'oci'"
