#!/bin/bash
# goose never reruns a migration it has recorded, so editing or deleting a
# migration file that a build may already have applied leaves that
# database without the change. Compares HEAD with base, in CI the base
# parent of a pull request's merge commit, and fails on any migration
# that isn't new.
set -euo pipefail

base=${1:?usage: $0 <base-ref>}
changed=$(git diff --name-only --diff-filter=MDR "$base" HEAD -- internal/db/migrations)

if [ -n "$changed" ]; then
  echo "❌ These migrations already exist on the base branch, so a database may have applied them; add a new migration instead:"
  echo "$changed"
  exit 1
fi
