#!/bin/bash
# Fails when a tracked file names the maintainer's employer or its internal
# systems. Fixtures, examples and docs use fictional projects instead (tally,
# ferry, tidepool, studio-site). Internal names stay out of this public
# script: put them, one extended regex per line, in the untracked
# .git/info/work-terms, which local runs add to the check.
set -euo pipefail

patterns=(-e 'eucalyptus' -e 'juniper' -e '(^|[^[:alnum:]_])euc-[a-z]')

extra="$(git rev-parse --git-common-dir)/info/work-terms"
if [ -f "$extra" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    [ -n "$line" ] && patterns+=(-e "$line")
  done <"$extra"
fi

if git grep -n -I -i -E "${patterns[@]}" -- . ':!scripts/check_work_terms.sh'; then
  echo "❌ Work references found above. Replace them with fictional equivalents (tally, ferry, tidepool, studio-site)."
  exit 1
fi
