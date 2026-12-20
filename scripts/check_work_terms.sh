#!/bin/bash
# Fails when a tracked file names the maintainer's employer or its internal
# systems. Fixtures, examples and docs use fictional projects instead (tally,
# ferry, tidepool, studio-site). Internal names stay out of this public
# script: put them, one extended regex per line, in the untracked
# .git/info/work-terms, which local runs add to the check.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

patterns=(-e 'eucalyptus' -e 'juniper')

extra="$(git rev-parse --git-common-dir)/info/work-terms"
if [ -f "$extra" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'}
    case $line in
    '' | '#'* | ' '*) continue ;;
    esac
    patterns+=(-e "$line")
  done <"$extra"
fi

# -a reads files .gitattributes marks -diff, such as the cassettes, which
# -I would skip as binary; -o keeps their long lines out of the output.
search() {
  git grep -n -a -o -E "$@" -- . ':!scripts/check_work_terms.sh'
}

found=0
for run in insensitive sensitive; do
  rc=0
  if [ "$run" = insensitive ]; then
    search -i "${patterns[@]}" || rc=$?
  else
    # Lower case only, so charset names like EUC-JP don't match.
    search -e '(^|[^[:alnum:]_])euc-[a-z]' || rc=$?
  fi
  case $rc in
  0) found=1 ;;
  1) ;;
  *)
    echo "❌ git grep failed with status $rc." >&2
    exit "$rc"
    ;;
  esac
done

if [ "$found" = 1 ]; then
  echo "❌ Work references found above. Replace them with fictional equivalents (tally, ferry, tidepool, studio-site)." >&2
  exit 1
fi
