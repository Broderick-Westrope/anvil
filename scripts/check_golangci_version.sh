#!/bin/bash
# CI's golangci-lint-action and local runs (tools/golangci-lint.mod) must use
# the same golangci-lint, or a PR can pass locally and fail in CI.
set -euo pipefail

mod=$(awk '$1 == "github.com/golangci/golangci-lint/v2" { print $2 }' tools/golangci-lint.mod)
ci=$(sed -nE 's/^[[:space:]]*version:[[:space:]]*(v[0-9][^[:space:]]*).*/\1/p' .github/workflows/_lint.yml)

if [ -z "$mod" ] || [ -z "$ci" ] || [ "$mod" != "$ci" ]; then
  echo "❌ golangci-lint is ${mod:-missing} in tools/golangci-lint.mod but ${ci:-missing} in .github/workflows/_lint.yml. Set both to the same version."
  exit 1
fi
