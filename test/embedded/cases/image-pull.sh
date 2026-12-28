#!/usr/bin/env bash
# shellcheck shell=bash
# A missing image: a new microservice stays queued, a running controller stays up.
# Uses the script and the manifests of test/image-pull-failure. Sourced by vm-test.sh.

log_step "Image pull: a missing image"

assert_ok_verbose "a missing image starts nothing and stops nothing" \
    image_pull_failure_checks "${VM_NAME}"
