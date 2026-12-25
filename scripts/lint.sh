#!/bin/bash
# Lint script for Edgelet

set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

cd "$PROJECT_ROOT"

echo "Running linters..."

# make lint installs the pinned golangci-lint when the binary is missing or another version.
make lint

echo "Linting complete!"
