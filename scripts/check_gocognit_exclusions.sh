#!/bin/bash
# Functions over the gocognit limit are excluded by name in .golangci.yml.
# The list may only shrink: bring a new function under the limit with a
# different shape instead of excluding it. Lower max when you remove one.
set -euo pipefail

max=23

count=$(grep -E "^[[:space:]]*text: 'func \`" .golangci.yml | awk -F'|' '{ n += NF } END { print n + 0 }')

if [ "$count" -gt "$max" ]; then
  echo "❌ .golangci.yml excludes $count functions from gocognit; the cap is $max. Restructure the new function (a lookup table, a state machine, a type that owns the rules) instead of excluding it."
  exit 1
fi
if [ "$count" -lt "$max" ]; then
  echo "❌ .golangci.yml excludes $count functions from gocognit but the cap is $max. Lower max in $0 to $count."
  exit 1
fi
